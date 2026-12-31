package automate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// maxPipelineRuns is how many scheduled pipelines of one ontology a process runs at the same time.
const maxPipelineRuns = 4

// PipelineScheduler runs the ACTIVE pipelines of an ontology at the times their scheduleCron names (in UTC), once
// per tick however many replicas there are.
type PipelineScheduler struct {
	Store          *Store
	Ontologies     OntologySource
	Pipelines      *pipeline.Executor
	CircuitBreaker pipeline.CircuitBreaker
	// Tick is how often the scheduler wakes to check (default 1m).
	Tick time.Duration

	once  sync.Once
	slots chan struct{}
	wg    sync.WaitGroup
}

// Run schedules until ctx is cancelled and then waits for the runs it started.
func (s *PipelineScheduler) Run(ctx context.Context) {
	everyTick(ctx, s.Tick, s.check)
	s.wg.Wait()
}

func (s *PipelineScheduler) check(ctx context.Context, from, to time.Time) error {
	s.once.Do(func() { s.slots = make(chan struct{}, maxPipelineRuns) })
	ont, err := s.Ontologies.Active(ctx)
	if err != nil {
		return err
	}
	defs, err := s.Pipelines.Store.ListDefinitions(ctx, ont.APIName)
	if err != nil {
		return err
	}
	var failed []error
	for _, def := range defs {
		if def.Status != "ACTIVE" || def.ScheduleCron == "" {
			continue
		}
		due, err := dueTimes(&spec.AutomationSchedule{Cron: def.ScheduleCron}, from, to)
		if err != nil {
			slog.WarnContext(ctx, "pipeline: invalid schedule", "pipeline", def.APIName, "scheduleCron", def.ScheduleCron, "err", err)
			continue
		}
		if len(due) == 0 {
			continue
		}
		// One run picks up everything that is new, so the latest of several missed ticks is enough.
		claimed, err := claimTick(ctx, s.Store.Pool, ont.APIName, "pipeline:"+def.ID, due[len(due)-1])
		if err != nil {
			failed = append(failed, err)
			continue
		}
		if claimed {
			s.wg.Go(func() { s.runPipeline(ctx, ont, &def) })
		}
	}
	return errors.Join(failed...)
}

func (s *PipelineScheduler) circuitBreaker() pipeline.CircuitBreaker {
	if s.CircuitBreaker != nil {
		return s.CircuitBreaker
	}
	if s.Store != nil && s.Store.Pool != nil {
		return pipeline.NewPGCircuitBreaker(s.Store.Pool)
	}
	return nil
}

func (s *PipelineScheduler) runPipeline(ctx context.Context, ont *spec.CompiledOntology, def *pipeline.PipelineDefinition) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return
	}
	if cb := s.circuitBreaker(); cb != nil {
		var mats []pipeline.MaterializationJob
		if s.Store != nil && s.Store.Pool != nil {
			mats, _ = pipeline.NewPGMaterializationStore(s.Store.Pool).ListJobs(ctx, ont.APIName)
		}
		upOTs := pipeline.ResolveUpstreamObjectTypesForPipeline(ont, def, mats)
		blk, cerr := cb.CheckAndConsume(ctx, ont.APIName, upOTs, pipeline.OrchestrationTargetPipeline, def.ID, "schedule:"+def.APIName)
		if cerr != nil {
			slog.WarnContext(ctx, "pipeline: circuit breaker check failed", "ontology", ont.APIName, "pipeline", def.APIName, "err", cerr)
		} else if blk.Blocked {
			metrics.CountPipelineCircuitOpenBlock(tenant.OrgFrom(ctx), ont.APIName, pipeline.OrchestrationTargetPipeline, def.APIName, blk.ObjectType)
			reason := fmt.Sprintf("data health circuit open on %s (%s): %s", blk.ObjectType, blk.CheckName, blk.Message)
			slog.WarnContext(ctx, "pipeline: scheduled run skipped because Data Health circuit is open",
				"ontology", ont.APIName, "pipeline", def.APIName, "objectType", blk.ObjectType, "check", blk.CheckName)
			if s.Store != nil && s.Store.Pool != nil {
				_, _ = pipeline.NewPGOrchestrationStore(s.Store.Pool).EnqueueEvent(ctx, pipeline.OrchestrationEvent{
					Ontology:           ont.APIName,
					UpstreamDataset:    "schedule:" + blk.ObjectType,
					UpstreamSnapshotID: pipeline.SnapshotID(time.Now().UTC().UnixNano()),
					TargetKind:         pipeline.OrchestrationTargetPipeline,
					TargetID:           def.ID,
					TargetName:         def.APIName,
					Status:             pipeline.OrchestrationEventSkippedCircuitOpen,
					Reason:             reason,
				})
			}
			return
		}
	}
	if s.Store != nil && s.Store.Pool != nil {
		if berr := checkScheduledPipelineFinOpsHardCap(ctx, s.Store.Pool, ont.APIName, def.ID, def.APIName); berr != nil {
			slog.WarnContext(ctx, "pipeline: scheduled run blocked by FinOps HARD_CAP budget",
				"ontology", ont.APIName, "pipeline", def.APIName, "err", berr)
			now := time.Now().UTC()
			_ = s.Pipelines.Store.InsertRun(ctx, pipeline.PipelineRun{
				ID: "prun_" + uuid.NewString()[:16], PipelineID: def.ID, Ontology: def.Ontology, PipelineName: def.APIName,
				Mode: "RUN", Status: "FAILED", TargetObjectType: def.TargetObjectType, WatermarkBefore: def.WatermarkValue,
				WatermarkAfter: def.WatermarkValue, ErrorMessage: "FINOPS_BUDGET_EXCEEDED: " + berr.Error(), TriggeredBy: "schedule", StartedAt: now, FinishedAt: &now,
			})
			return
		}
	}
	run, err := s.Pipelines.TryRun(ctx, ont, def, "schedule")
	switch {
	case errors.Is(err, pipeline.ErrRunning):
		slog.InfoContext(ctx, "pipeline: still running, scheduled run left out", "ontology", ont.APIName, "pipeline", def.APIName)
	case err != nil:
		slog.ErrorContext(ctx, "pipeline: scheduled run failed", "ontology", ont.APIName, "pipeline", def.APIName, "err", err)
		if run == nil { // the definition no longer fits the ontology; show that where the runs are listed
			now := time.Now().UTC()
			if err := s.Pipelines.Store.InsertRun(ctx, pipeline.PipelineRun{
				ID: "prun_" + uuid.NewString()[:16], PipelineID: def.ID, Ontology: def.Ontology, PipelineName: def.APIName,
				Mode: "RUN", Status: "FAILED", TargetObjectType: def.TargetObjectType, WatermarkBefore: def.WatermarkValue,
				WatermarkAfter: def.WatermarkValue, ErrorMessage: err.Error(), TriggeredBy: "schedule", StartedAt: now, FinishedAt: &now,
			}); err != nil {
				slog.ErrorContext(ctx, "pipeline: cannot record failed run", "pipeline", def.APIName, "err", err)
			}
		}
	default:
		slog.InfoContext(ctx, "pipeline: scheduled run finished", "ontology", ont.APIName, "pipeline", def.APIName,
			"status", run.Status, "input", run.InputRows, "inserted", run.InsertedRows, "updated", run.UpdatedRows, "quarantined", run.QuarantinedRows)
	}
}

func checkScheduledPipelineFinOpsHardCap(ctx context.Context, pool *pgxpool.Pool, ontology, pipelineID, pipelineName string) error {
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	return tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT name, scope_kind, scope_id, period, metric, limit_value, override_limit_value, override_expires_at
FROM ops.finops_budget
WHERE org_id = $1
  AND enabled = true
  AND enforcement_mode = 'HARD_CAP'
  AND metric IN ('PIPELINE_DURATION_MS', 'COMPUTE_SECONDS')
  AND (
    scope_kind = 'ORGANIZATION'
    OR (scope_kind = 'ONTOLOGY' AND (scope_id = '*' OR scope_id = $2))
    OR (scope_kind = 'PIPELINE' AND (scope_id = '*' OR scope_id = $3 OR ($4 <> '' AND scope_id = $4)))
  )`, orgID, ontology, pipelineID, pipelineName)
		if err != nil {
			return nil
		}
		type brow struct {
			name, scopeKind, scopeID, period, metric string
			limitVal                                 float64
			ovLimit                                  *float64
			ovExp                                    *time.Time
		}
		var list []brow
		for rows.Next() {
			var b brow
			if serr := rows.Scan(&b.name, &b.scopeKind, &b.scopeID, &b.period, &b.metric, &b.limitVal, &b.ovLimit, &b.ovExp); serr != nil {
				rows.Close()
				return serr
			}
			list = append(list, b)
		}
		rows.Close()
		for _, b := range list {
			eff := b.limitVal
			if b.ovLimit != nil && *b.ovLimit > 0 && b.ovExp != nil && b.ovExp.After(now) {
				eff = *b.ovLimit
			}
			since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
			if b.period == "MONTHLY" {
				since = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
			}
			var durMs float64
			switch b.scopeKind {
			case "ORGANIZATION":
				_ = tx.QueryRow(ctx, `SELECT COALESCE(SUM(duration_ms), 0)::double precision FROM pipeline.run WHERE org_id = $1 AND started_at >= $2`, orgID, since).Scan(&durMs)
			case "ONTOLOGY":
				_ = tx.QueryRow(ctx, `SELECT COALESCE(SUM(duration_ms), 0)::double precision FROM pipeline.run WHERE org_id = $1 AND started_at >= $2 AND ($3 = '*' OR ontology = $3)`, orgID, since, b.scopeID).Scan(&durMs)
			case "PIPELINE":
				_ = tx.QueryRow(ctx, `SELECT COALESCE(SUM(duration_ms), 0)::double precision FROM pipeline.run WHERE org_id = $1 AND started_at >= $2 AND ($3 = '*' OR pipeline_id = $3 OR pipeline_name = $3)`, orgID, since, b.scopeID).Scan(&durMs)
			}
			used := durMs
			if b.metric == "COMPUTE_SECONDS" {
				used = durMs / 1000.0
			}
			if eff > 0 && used >= eff {
				return fmt.Errorf("budget %q (%s %s) exceeded: used %.4g >= limit %.4g", b.name, b.period, b.metric, used, eff)
			}
		}
		return nil
	})
}
