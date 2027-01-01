package automate

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	PlatformEventDataHealthViolation   = "DATA_HEALTH_VIOLATION"
	PlatformEventSchemaDriftDetected   = "SCHEMA_DRIFT_DETECTED"
	PlatformEventPipelineFailed        = "PIPELINE_FAILED"
	PlatformEventQuarantineSpike       = "QUARANTINE_SPIKE"
	PlatformEventFinOpsBudgetThreshold = "FINOPS_BUDGET_THRESHOLD"
)

// PlatformEventSignal represents one operational event extracted from authoritative PG tables.
type PlatformEventSignal struct {
	Kind       string
	SourceID   string
	Severity   string
	Ontology   string
	ObjectType string
	Pipeline   string
	Count      int
	Summary    string
	OccurredAt time.Time
}

// PlatformEventWatcher evaluates trigger.platformEvent self-healing automations (AU014).
type PlatformEventWatcher struct {
	Store           *Store
	Ontologies      OntologySource
	Applier         Applier
	AgentDispatcher *AgentTaskDispatcher
	Functions       FunctionInvoker
	Notifier        StepNotifier
	Interval        time.Duration
	LookbackWindow  time.Duration
}

// Run polls platform signals for the active ontology until ctx is cancelled.
func (w *PlatformEventWatcher) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := w.EvaluateOnce(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "automate: platformEvent evaluation failed", "err", err)
			}
		}
	}
}

func severityRank(s string) int {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "INFO":
		return 1
	case "WARN", "WARNING":
		return 2
	case "CRITICAL", "BREACH", "ERROR", "FAILED":
		return 3
	default:
		return 2
	}
}

func evalPlatformEventCondition(expr string, evMap map[string]any) (bool, error) {
	if strings.TrimSpace(expr) == "" {
		return true, nil
	}
	env, err := cel.NewEnv(cel.Variable("event", cel.MapType(cel.StringType, cel.DynType)))
	if err != nil {
		return false, err
	}
	astNode, iss := env.Compile(expr)
	if iss != nil && iss.Err() != nil {
		return false, iss.Err()
	}
	prg, err := env.Program(astNode)
	if err != nil {
		return false, err
	}
	out, _, err := prg.Eval(map[string]any{"event": evMap})
	if err != nil {
		return false, err
	}
	b, ok := out.Value().(bool)
	return ok && b, nil
}

// EvaluateOnce scans tenant-scoped operational tables and launches matching platformEvent automations
// with idempotent deduplication via cause = "platform_event:<kind>:<sourceId>".
func (w *PlatformEventWatcher) EvaluateOnce(ctx context.Context) (int, error) {
	if w == nil || w.Store == nil || w.Store.Pool == nil || w.Ontologies == nil {
		return 0, nil
	}
	ont, err := w.Ontologies.Active(ctx)
	if err != nil {
		return 0, err
	}
	var activeRules []*spec.AutomationType
	neededKinds := map[string]bool{}
	minQuarantine := 0
	for _, name := range slices.Sorted(maps.Keys(ont.Automations)) {
		at := ont.Automations[name]
		if at == nil || !at.Enabled || at.Trigger.PlatformEvent == nil {
			continue
		}
		activeRules = append(activeRules, at)
		for _, k := range at.Trigger.PlatformEvent.Kinds {
			neededKinds[k] = true
		}
		thr := at.Trigger.PlatformEvent.QuarantineThreshold
		if thr <= 0 {
			thr = 10
		}
		if minQuarantine == 0 || thr < minQuarantine {
			minQuarantine = thr
		}
	}
	if len(activeRules) == 0 {
		return 0, nil
	}

	lookback := w.LookbackWindow
	if lookback <= 0 {
		lookback = 24 * time.Hour
	}
	since := time.Now().UTC().Add(-lookback)
	signals, err := w.collectSignals(ctx, ont.APIName, neededKinds, since, minQuarantine)
	if err != nil {
		return 0, err
	}

	run := launcher{store: w.Store, applier: w.Applier, agents: w.AgentDispatcher, functions: w.Functions, notifier: w.Notifier}
	dispatched := 0
	for _, at := range activeRules {
		tr := at.Trigger.PlatformEvent
		qThr := tr.QuarantineThreshold
		if qThr <= 0 {
			qThr = 10
		}
		for _, sig := range signals {
			if !slices.Contains(tr.Kinds, sig.Kind) {
				continue
			}
			if tr.MinSeverity != "" && severityRank(sig.Severity) < severityRank(tr.MinSeverity) {
				continue
			}
			if tr.ObjectType != "" && sig.ObjectType != tr.ObjectType {
				continue
			}
			if tr.Pipeline != "" && sig.Pipeline != tr.Pipeline {
				continue
			}
			if sig.Kind == PlatformEventQuarantineSpike && sig.Count < qThr {
				continue
			}

			evMap := map[string]any{
				"kind":       sig.Kind,
				"sourceId":   sig.SourceID,
				"severity":   sig.Severity,
				"ontology":   sig.Ontology,
				"objectType": sig.ObjectType,
				"pipeline":   sig.Pipeline,
				"count":      sig.Count,
				"summary":    sig.Summary,
				"occurredAt": sig.OccurredAt.UTC().Format(time.RFC3339),
			}
			if tr.Condition != "" {
				ok, cerr := evalPlatformEventCondition(tr.Condition, evMap)
				if cerr != nil {
					slog.WarnContext(ctx, "automate: platformEvent condition error", "automation", at.APIName, "err", cerr)
					continue
				}
				if !ok {
					continue
				}
			}

			cause := fmt.Sprintf("platform_event:%s:%s", sig.Kind, sig.SourceID)
			if done, herr := w.Store.hasRun(ctx, ont.APIName, at.APIName, cause); herr != nil || done {
				continue
			}
			vars := map[string]any{
				"event":      evMap,
				"now":        time.Now().UTC().Format(time.RFC3339),
				"objectType": sig.ObjectType,
				"pk":         sig.SourceID,
			}
			if lerr := run.launch(ctx, ont, at, occasion{
				cause:       cause,
				trigger:     cause,
				triggerKind: "PLATFORM_EVENT",
				objectType:  sig.ObjectType,
				pk:          sig.SourceID,
				vars:        vars,
			}); lerr != nil {
				slog.ErrorContext(ctx, "automate: platformEvent launch failed", "ontology", ont.APIName, "automation", at.APIName, "cause", cause, "err", lerr)
			} else {
				dispatched++
			}
		}
	}
	return dispatched, nil
}

func (w *PlatformEventWatcher) collectSignals(ctx context.Context, ontology string, kinds map[string]bool, since time.Time, minQuarantine int) ([]PlatformEventSignal, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []PlatformEventSignal
	err := tenant.WithReadTx(ctx, w.Store.Pool, func(tx pgx.Tx) error {
		if kinds[PlatformEventDataHealthViolation] {
			rows, err := tx.Query(ctx, `
SELECT id::text, object_type, severity, check_name, message, created_at
FROM ops.health_alert
WHERE org_id = $1 AND ontology = $2 AND status = 'OPEN' AND created_at >= $3
ORDER BY created_at DESC LIMIT 100`, orgID, ontology, since)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, ot, sev, checkName, msg string
				var ts time.Time
				if err := rows.Scan(&id, &ot, &sev, &checkName, &msg, &ts); err != nil {
					rows.Close()
					return err
				}
				summary := msg
				if summary == "" {
					summary = fmt.Sprintf("Data health violation %s on %s", checkName, ot)
				}
				out = append(out, PlatformEventSignal{
					Kind:       PlatformEventDataHealthViolation,
					SourceID:   id,
					Severity:   sev,
					Ontology:   ontology,
					ObjectType: ot,
					Summary:    summary,
					OccurredAt: ts,
				})
			}
			rows.Close()
		}

		if kinds[PlatformEventSchemaDriftDetected] {
			rows, err := tx.Query(ctx, `
SELECT id, object_type, connector, error_message, started_at
FROM oms.sync_run
WHERE org_id = $1 AND ontology = $2 AND started_at >= $3
  AND (status = 'DRIFT_DETECTED' OR COALESCE(schema_drift->>'detected', 'false') = 'true')
ORDER BY started_at DESC LIMIT 100`, orgID, ontology, since)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, ot, conn, errMsg string
				var ts time.Time
				if err := rows.Scan(&id, &ot, &conn, &errMsg, &ts); err != nil {
					rows.Close()
					return err
				}
				summary := errMsg
				if summary == "" {
					summary = fmt.Sprintf("Schema drift detected during sync %s on %s (%s)", id, ot, conn)
				}
				out = append(out, PlatformEventSignal{
					Kind:       PlatformEventSchemaDriftDetected,
					SourceID:   id,
					Severity:   "WARNING",
					Ontology:   ontology,
					ObjectType: ot,
					Summary:    summary,
					OccurredAt: ts,
				})
			}
			rows.Close()
		}

		if kinds[PlatformEventPipelineFailed] {
			rows, err := tx.Query(ctx, `
SELECT id, pipeline_name, target_object_type, status, started_at
FROM pipeline.run
WHERE org_id = $1 AND ontology = $2 AND started_at >= $3
  AND status IN ('FAILED', 'BLOCKED_BY_QUALITY')
ORDER BY started_at DESC LIMIT 100`, orgID, ontology, since)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, pipeName, ot, st string
				var ts time.Time
				if err := rows.Scan(&id, &pipeName, &ot, &st, &ts); err != nil {
					rows.Close()
					return err
				}
				out = append(out, PlatformEventSignal{
					Kind:       PlatformEventPipelineFailed,
					SourceID:   id,
					Severity:   "CRITICAL",
					Ontology:   ontology,
					ObjectType: ot,
					Pipeline:   pipeName,
					Summary:    fmt.Sprintf("Pipeline %s run %s ended with status %s", pipeName, id, st),
					OccurredAt: ts,
				})
			}
			rows.Close()
		}

		if kinds[PlatformEventQuarantineSpike] {
			hourBucket := time.Now().UTC().Truncate(time.Hour).Format("20060102T15")
			// Pipeline quarantine counts grouped by (pipeline_name, target_object_type).
			pRows, err := tx.Query(ctx, `
SELECT pipeline_name, target_object_type, COUNT(*)::int, MAX(created_at)
FROM pipeline.quarantine_row
WHERE org_id = $1 AND ontology = $2 AND status = 'QUARANTINED' AND created_at >= $3
GROUP BY pipeline_name, target_object_type
HAVING COUNT(*) >= $4`, orgID, ontology, since, minQuarantine)
			if err != nil {
				return err
			}
			for pRows.Next() {
				var pipeName, ot string
				var cnt int
				var ts time.Time
				if err := pRows.Scan(&pipeName, &ot, &cnt, &ts); err != nil {
					pRows.Close()
					return err
				}
				out = append(out, PlatformEventSignal{
					Kind:       PlatformEventQuarantineSpike,
					SourceID:   fmt.Sprintf("pipeline:%s:%s:%s", pipeName, ot, hourBucket),
					Severity:   "WARNING",
					Ontology:   ontology,
					ObjectType: ot,
					Pipeline:   pipeName,
					Count:      cnt,
					Summary:    fmt.Sprintf("Pipeline quarantine spike on %s (%s): %d quarantined rows", pipeName, ot, cnt),
					OccurredAt: ts,
				})
			}
			pRows.Close()

			// Sync quarantine counts grouped by object_type.
			sRows, err := tx.Query(ctx, `
SELECT object_type, COUNT(*)::int, MAX(created_at)
FROM indexer.sync_quarantine
WHERE org_id = $1 AND ontology = $2 AND status = 'QUARANTINED' AND created_at >= $3
GROUP BY object_type
HAVING COUNT(*) >= $4`, orgID, ontology, since, minQuarantine)
			if err != nil {
				return err
			}
			for sRows.Next() {
				var ot string
				var cnt int
				var ts time.Time
				if err := sRows.Scan(&ot, &cnt, &ts); err != nil {
					sRows.Close()
					return err
				}
				out = append(out, PlatformEventSignal{
					Kind:       PlatformEventQuarantineSpike,
					SourceID:   fmt.Sprintf("sync:%s:%s", ot, hourBucket),
					Severity:   "WARNING",
					Ontology:   ontology,
					ObjectType: ot,
					Count:      cnt,
					Summary:    fmt.Sprintf("Sync quarantine spike on %s: %d quarantined rows", ot, cnt),
					OccurredAt: ts,
				})
			}
			sRows.Close()
		}

		if kinds[PlatformEventFinOpsBudgetThreshold] {
			rows, err := tx.Query(ctx, `
SELECT a.id, a.severity, b.name, b.metric, a.used_value, a.limit_value, a.notified_at
FROM ops.finops_budget_alert a
JOIN ops.finops_budget b ON b.org_id = a.org_id AND b.id = a.budget_id
WHERE a.org_id = $1
  AND a.notified_at >= $2
  AND (
    b.scope_kind = 'ORGANIZATION'
    OR (b.scope_kind = 'ONTOLOGY' AND (b.scope_id = '*' OR b.scope_id = $3))
  )
ORDER BY a.notified_at DESC LIMIT 100`, orgID, since, ontology)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id, sev, bName, metric string
				var used, limitVal float64
				var ts time.Time
				if err := rows.Scan(&id, &sev, &bName, &metric, &used, &limitVal, &ts); err != nil {
					rows.Close()
					return err
				}
				out = append(out, PlatformEventSignal{
					Kind:       PlatformEventFinOpsBudgetThreshold,
					SourceID:   id,
					Severity:   sev,
					Ontology:   ontology,
					Summary:    fmt.Sprintf("FinOps budget %q (%s) reached %s: %.4g / %.4g", bName, metric, sev, used, limitVal),
					OccurredAt: ts,
				})
			}
			rows.Close()
		}
		return nil
	})
	return out, err
}
