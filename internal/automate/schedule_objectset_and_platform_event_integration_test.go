//go:build integration

package automate

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type recordingBatchApplier struct {
	mu            sync.Mutex
	singleCalls   []action.ApplyRequest
	atomicBatches [][]action.ApplyRequest
}

func (r *recordingBatchApplier) Apply(_ context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.singleCalls = append(r.singleCalls, req)
	return &action.ApplyResult{ActionRID: "act_single_" + req.ActionType, Status: action.StatusCommitted}, nil
}

func (r *recordingBatchApplier) ApplyBatchAtomic(_ context.Context, reqs []action.ApplyRequest) ([]*action.ApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.atomicBatches = append(r.atomicBatches, append([]action.ApplyRequest(nil), reqs...))
	out := make([]*action.ApplyResult, len(reqs))
	for i := range reqs {
		out[i] = &action.ApplyResult{ActionRID: "act_batch_ok", Status: action.StatusCommitted}
	}
	return out, nil
}

type recordingStepNotifier struct {
	mu       sync.Mutex
	messages []string
}

func (n *recordingStepNotifier) NotifyStep(_ context.Context, _, _ string, _ spec.AutomationNotifyStep, msg StepMessage) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messages = append(n.messages, msg.Subject+" | "+msg.Body)
	return nil
}

type schedTestOntSource struct{ ont *spec.CompiledOntology }

func (s schedTestOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestIntegrationScheduledObjectSetSweepAndPlatformEvents(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	mfs := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: auto_ops_it\n  displayName: Auto Ops IT\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Ticket
    displayName: Ticket
    primaryKey: id
    titleProperty: title
    properties:
      id:
        type: string
        required: true
      title:
        type: string
        required: true
      status:
        type: string
`)},
		"actions.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: triageTicket
    displayName: Triage Ticket
    parameters:
      ticket:
        type: objectRef<Ticket>
        required: true
      note:
        type: string
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            status: "'TRIAGED'"
`)},
		"automations.yaml": &fstest.MapFile{Data: []byte(`automationTypes:
  - apiName: sweepEachOpen
    displayName: Sweep Each Open Ticket
    trigger:
      schedule:
        cron: "0 * * * *"
        executionMode: FOR_EACH_OBJECT
        maxObjectsPerRun: 50
        objectSet:
          objectType: Ticket
          where:
            eq:
              field: status
              value: OPEN
    action:
      type: triageTicket
      parameters:
        ticket: "{{object.id}}"
        note: "for-each {{now}}"
  - apiName: sweepAtomicBatch
    displayName: Sweep Atomic Batch
    trigger:
      schedule:
        cron: "30 * * * *"
        executionMode: ATOMIC_BATCH
        maxObjectsPerRun: 50
        objectSet:
          objectType: Ticket
          condition: "object.status == 'OPEN'"
    action:
      type: triageTicket
      parameters:
        ticket: "{{object.id}}"
        note: "atomic {{now}}"
  - apiName: selfHealPlatformSignals
    displayName: Self Heal Platform Signals
    trigger:
      platformEvent:
        kinds: [DATA_HEALTH_VIOLATION, SCHEMA_DRIFT_DETECTED, FINOPS_BUDGET_THRESHOLD]
        minSeverity: WARNING
    effects:
      - id: alertOps
        kind: notify
        notify:
          channel: IN_APP
          recipients: ["alice"]
          subject: "{{event.kind}}:{{event.sourceId}}"
          body: "{{event.summary}}"
`)},
	}
	files, loadDiags := spec.LoadFS(mfs, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile failed: %v", diags)
	}

	osStore := objstore.New(pool)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec DDL: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM automate.schedule_object_run WHERE org_id = 'default' AND ontology = 'auto_ops_it'`)
		_, _ = pool.Exec(ctx, `DELETE FROM automate.schedule_tick WHERE org_id = 'default' AND ontology = 'auto_ops_it'`)
		_, _ = pool.Exec(ctx, `DELETE FROM automate.run WHERE org_id = 'default' AND ontology = 'auto_ops_it'`)
		_, _ = pool.Exec(ctx, `DELETE FROM ops.health_alert WHERE org_id = 'default' AND ontology = 'auto_ops_it'`)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.sync_run WHERE org_id = 'default' AND ontology = 'auto_ops_it'`)
		_, _ = pool.Exec(ctx, `DELETE FROM ops.finops_budget WHERE org_id = 'default' AND id = 'finops_it_auto'`)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.auto_ops_it_ticket CASCADE`)
	})

	// Seed 2 OPEN tickets + 1 CLOSED ticket.
	if _, err := osStore.ApplyEdits(ctx, pool, ont, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Ticket", PK: "TK-1"}, Changes: map[string]any{"id": "TK-1", "title": "Engine Oil", "status": "OPEN"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Ticket", PK: "TK-2"}, Changes: map[string]any{"id": "TK-2", "title": "Brake Pad", "status": "OPEN"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Ticket", PK: "TK-3"}, Changes: map[string]any{"id": "TK-3", "title": "Closed Item", "status": "CLOSED"}},
	}); err != nil {
		t.Fatalf("seed objects: %v", err)
	}

	applier := &recordingBatchApplier{}
	notifier := &recordingStepNotifier{}
	as := &Store{Pool: pool}
	sched := &Scheduler{
		Store:      as,
		Objects:    osStore,
		Ontologies: schedTestOntSource{ont},
		Applier:    applier,
		Notifier:   notifier,
	}

	// 1. FOR_EACH_OBJECT fires once per OPEN ticket and is idempotent on duplicate tick firing.
	tick1 := time.Now().UTC().Truncate(time.Minute)
	if err := sched.FireOnce(ctx, ont, ont.Automations["sweepEachOpen"], tick1); err != nil {
		t.Fatalf("FireOnce FOR_EACH_OBJECT: %v", err)
	}
	if len(applier.singleCalls) != 2 {
		t.Fatalf("FOR_EACH_OBJECT calls = %d, want 2", len(applier.singleCalls))
	}
	// Re-firing same tick must claim 0 duplicate rows via automate.schedule_object_run.
	if err := sched.FireOnce(ctx, ont, ont.Automations["sweepEachOpen"], tick1); err != nil {
		t.Fatalf("2nd FireOnce FOR_EACH_OBJECT: %v", err)
	}
	if len(applier.singleCalls) != 2 {
		t.Fatalf("idempotent re-fire produced extra calls: %d, want 2", len(applier.singleCalls))
	}

	// 2. ATOMIC_BATCH executes a single atomic batch with both OPEN tickets.
	tick2 := tick1.Add(time.Minute)
	if err := sched.FireOnce(ctx, ont, ont.Automations["sweepAtomicBatch"], tick2); err != nil {
		t.Fatalf("FireOnce ATOMIC_BATCH: %v", err)
	}
	if len(applier.atomicBatches) != 1 || len(applier.atomicBatches[0]) != 2 {
		t.Fatalf("ATOMIC_BATCH batches = %d (len0=%d), want 1 batch of 2", len(applier.atomicBatches), len(applier.atomicBatches[0]))
	}

	// 3. Seed DATA_HEALTH_VIOLATION + SCHEMA_DRIFT_DETECTED + FINOPS_BUDGET_THRESHOLD signals.
	_, err = pool.Exec(ctx, `
INSERT INTO ops.health_alert (id, org_id, ontology, object_type, check_name, check_kind, severity, status, message)
VALUES ('ha_it_1', 'default', 'auto_ops_it', 'Ticket', 'freshness', 'FRESHNESS', 'CRITICAL', 'OPEN', 'Ticket sync stale')`)
	if err != nil {
		t.Fatalf("seed ops.health_alert: %v", err)
	}
	_, err = pool.Exec(ctx, `
INSERT INTO oms.sync_run (id, org_id, ontology, object_type, connector, mode, status, schema_drift, error_message)
VALUES ('sync_drift_it_1', 'default', 'auto_ops_it', 'Ticket', 'erp_pg', 'INCREMENTAL', 'DRIFT_DETECTED', '{"detected":true}'::jsonb, 'Column added')`)
	if err != nil {
		t.Fatalf("seed oms.sync_run: %v", err)
	}
	_, err = pool.Exec(ctx, `
INSERT INTO ops.finops_budget (id, org_id, name, scope_kind, scope_id, period, metric, limit_value, warn_percent, enforcement_mode, enabled)
VALUES ('finops_it_auto', 'default', 'Ops Compute Cap', 'ONTOLOGY', 'auto_ops_it', 'DAILY', 'COMPUTE_SECONDS', 100, 80, 'WARN_ONLY', true)`)
	if err != nil {
		t.Fatalf("seed ops.finops_budget: %v", err)
	}
	_, err = pool.Exec(ctx, `
INSERT INTO ops.finops_budget_alert (id, org_id, budget_id, period_key, severity, used_value, limit_value, utilization_ratio)
VALUES ('fbalert_it_1', 'default', 'finops_it_auto', '2027-01-01', 'BREACH', 120, 100, 1.2)`)
	if err != nil {
		t.Fatalf("seed ops.finops_budget_alert: %v", err)
	}

	watcher := &PlatformEventWatcher{
		Store:      as,
		Ontologies: schedTestOntSource{ont},
		Applier:    applier,
		Notifier:   notifier,
	}
	n1, err := watcher.EvaluateOnce(ctx)
	if err != nil {
		t.Fatalf("EvaluateOnce #1: %v", err)
	}
	if n1 != 3 || len(notifier.messages) != 3 {
		t.Fatalf("dispatched = %d, notifications = %d, want 3 (%v)", n1, len(notifier.messages), notifier.messages)
	}
	// Second sweep must deduplicate all 3 via cause="platform_event:<kind>:<sourceId>".
	n2, err := watcher.EvaluateOnce(ctx)
	if err != nil {
		t.Fatalf("EvaluateOnce #2: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("expected 0 duplicate dispatches on 2nd sweep, got %d", n2)
	}
}
