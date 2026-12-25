package automate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// DefaultTTLArchiveCron runs declarative Object TTL cold-archive sweeps once per day at 02:00 UTC.
	DefaultTTLArchiveCron = "0 2 * * *"
	maxMaterializations   = 2
)

// MaterializationScheduler executes cron-scheduled Ontology -> Iceberg Materialization jobs
// and declarative ObjectType TTL auto-archiving sweeps with PostgreSQL advisory-lock mutual
// exclusion across automate-service replicas.
type MaterializationScheduler struct {
	Store            *Store
	Ontologies       OntologySource
	Materializations *pipeline.MaterializationExecutor
	CircuitBreaker   pipeline.CircuitBreaker
	Tick             time.Duration
	TTLArchiveCron   string

	once  sync.Once
	slots chan struct{}
	wg    sync.WaitGroup
}

// Run schedules materializations and TTL sweeps until ctx is cancelled.
func (s *MaterializationScheduler) Run(ctx context.Context) {
	if s.Materializations == nil || s.Materializations.Writer == nil {
		return
	}
	everyTick(ctx, s.Tick, s.check)
	s.wg.Wait()
}

func (s *MaterializationScheduler) check(ctx context.Context, from, to time.Time) error {
	s.once.Do(func() { s.slots = make(chan struct{}, maxMaterializations) })
	ont, err := s.Ontologies.Active(ctx)
	if err != nil {
		return err
	}

	var failed []error

	// 1. Scheduled Materialization jobs (oms.materialization_job).
	jobs, err := s.Materializations.Store.ListJobs(ctx, ont.APIName)
	if err != nil {
		failed = append(failed, err)
	} else {
		for _, job := range jobs {
			if job.Status != pipeline.MaterializationStatusActive || job.ScheduleCron == "" {
				continue
			}
			due, err := dueTimes(&spec.AutomationSchedule{Cron: job.ScheduleCron}, from, to)
			if err != nil {
				slog.WarnContext(ctx, "materialization: invalid scheduleCron", "job", job.ID, "cron", job.ScheduleCron, "err", err)
				continue
			}
			if len(due) == 0 {
				continue
			}
			claimed, err := claimTick(ctx, s.Store.Pool, ont.APIName, "mat:"+job.ID, due[len(due)-1])
			if err != nil {
				failed = append(failed, err)
				continue
			}
			if claimed {
				jobCopy := job
				s.wg.Go(func() { s.runJobLocked(ctx, ont, &jobCopy) })
			}
		}
	}

	// 2. Declarative ObjectType TTL Auto-Archive sweep.
	ttlCron := s.TTLArchiveCron
	if ttlCron == "" {
		ttlCron = DefaultTTLArchiveCron
	}
	dueTTL, err := dueTimes(&spec.AutomationSchedule{Cron: ttlCron}, from, to)
	if err != nil {
		slog.WarnContext(ctx, "ttl-archive: invalid cron", "cron", ttlCron, "err", err)
	} else if len(dueTTL) > 0 {
		var otNames []string
		for name, ot := range ont.ObjectTypes {
			if ot != nil && ot.Retention != nil && ot.Retention.TTLDays > 0 && ot.Retention.ArchiveDataset != "" {
				otNames = append(otNames, name)
			}
		}
		sort.Strings(otNames)
		for _, otName := range otNames {
			claimed, err := claimTick(ctx, s.Store.Pool, ont.APIName, "ttl:"+otName, dueTTL[len(dueTTL)-1])
			if err != nil {
				failed = append(failed, err)
				continue
			}
			if claimed {
				nameCopy := otName
				s.wg.Go(func() { s.runTTLLocked(ctx, ont, nameCopy) })
			}
		}
	}

	return errors.Join(failed...)
}

func (s *MaterializationScheduler) circuitBreaker() pipeline.CircuitBreaker {
	if s.CircuitBreaker != nil {
		return s.CircuitBreaker
	}
	if s.Store != nil && s.Store.Pool != nil {
		return pipeline.NewPGCircuitBreaker(s.Store.Pool)
	}
	return nil
}

func (s *MaterializationScheduler) runJobLocked(ctx context.Context, ont *spec.CompiledOntology, job *pipeline.MaterializationJob) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return
	}
	lockKey := "onto_mat:" + tenant.OrgFrom(ctx) + ":" + ont.APIName + ":" + job.ID
	unlock, ok := s.tryAdvisoryLock(ctx, lockKey)
	if !ok {
		return
	}
	defer unlock()

	if cb := s.circuitBreaker(); cb != nil {
		var mats []pipeline.MaterializationJob
		if s.Materializations != nil && s.Materializations.Store != nil {
			mats, _ = s.Materializations.Store.ListJobs(ctx, ont.APIName)
		}
		upOTs := pipeline.ResolveUpstreamObjectTypesForMaterialization(ont, job, mats)
		blk, cerr := cb.CheckAndConsume(ctx, ont.APIName, upOTs, pipeline.OrchestrationTargetMaterialization, job.ID, "schedule:"+job.ID)
		if cerr != nil {
			slog.WarnContext(ctx, "materialization: circuit breaker check failed", "ontology", ont.APIName, "job", job.ID, "err", cerr)
		} else if blk.Blocked {
			targetName := job.ObjectType + "->" + job.DatasetName
			metrics.CountPipelineCircuitOpenBlock(tenant.OrgFrom(ctx), ont.APIName, pipeline.OrchestrationTargetMaterialization, targetName, blk.ObjectType)
			reason := fmt.Sprintf("data health circuit open on %s (%s): %s", blk.ObjectType, blk.CheckName, blk.Message)
			slog.WarnContext(ctx, "materialization: scheduled run skipped because Data Health circuit is open",
				"ontology", ont.APIName, "job", job.ID, "objectType", blk.ObjectType, "check", blk.CheckName)
			if s.Store != nil && s.Store.Pool != nil {
				_, _ = pipeline.NewPGOrchestrationStore(s.Store.Pool).EnqueueEvent(ctx, pipeline.OrchestrationEvent{
					Ontology:           ont.APIName,
					UpstreamDataset:    "schedule:" + blk.ObjectType,
					UpstreamSnapshotID: pipeline.SnapshotID(time.Now().UTC().UnixNano()),
					TargetKind:         pipeline.OrchestrationTargetMaterialization,
					TargetID:           job.ID,
					TargetName:         targetName,
					Status:             pipeline.OrchestrationEventSkippedCircuitOpen,
					Reason:             reason,
				})
			}
			return
		}
	}

	run, err := s.Materializations.RunJob(ctx, ont, job, "schedule")
	if err != nil {
		slog.ErrorContext(ctx, "materialization: scheduled run failed", "ontology", ont.APIName, "job", job.ID, "dataset", job.DatasetName, "err", err)
		return
	}
	slog.InfoContext(ctx, "materialization: scheduled run finished", "ontology", ont.APIName, "job", job.ID,
		"dataset", job.DatasetName, "snapshotId", run.SnapshotID, "exportedRows", run.ExportedRows)
}

func (s *MaterializationScheduler) runTTLLocked(ctx context.Context, ont *spec.CompiledOntology, objectType string) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return
	}
	lockKey := "onto_ttl:" + tenant.OrgFrom(ctx) + ":" + ont.APIName + ":" + objectType
	unlock, ok := s.tryAdvisoryLock(ctx, lockKey)
	if !ok {
		return
	}
	defer unlock()

	run, err := s.Materializations.RunTTLArchive(ctx, ont, objectType, "schedule:ttl")
	if err != nil {
		slog.ErrorContext(ctx, "ttl-archive: scheduled run failed", "ontology", ont.APIName, "objectType", objectType, "err", err)
		return
	}
	slog.InfoContext(ctx, "ttl-archive: scheduled run finished", "ontology", ont.APIName, "objectType", objectType,
		"dataset", run.DatasetName, "snapshotId", run.SnapshotID, "exportedRows", run.ExportedRows,
		"prunedRows", run.PrunedRows, "skippedReferenced", run.SkippedReferencedRows, "skippedActive", run.SkippedActiveRows)
}

func (s *MaterializationScheduler) tryAdvisoryLock(ctx context.Context, lockKey string) (func(), bool) {
	if s.Store == nil || s.Store.Pool == nil {
		return func() {}, true
	}
	conn, err := s.Store.Pool.Acquire(ctx)
	if err != nil {
		return nil, false
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, lockKey).Scan(&locked); err != nil || !locked {
		conn.Release()
		return nil, false
	}
	return func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext($1))`, lockKey)
		conn.Release()
	}, true
}
