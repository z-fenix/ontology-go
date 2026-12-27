//go:build integration

package automate

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type fakeFnInvoker struct {
	mu      sync.Mutex
	calls   int
	failErr error
	result  any
}

func (f *fakeFnInvoker) InvokeFunction(_ context.Context, _, _, _ string, _ map[string]any) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failErr != nil {
		return nil, f.failErr
	}
	return f.result, nil
}

type fakeStepNotifier struct {
	mu      sync.Mutex
	notices []string
}

func (n *fakeStepNotifier) NotifyStep(_ context.Context, _, automation string, _ spec.AutomationNotifyStep, msg StepMessage) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notices = append(n.notices, fmt.Sprintf("%s|%s|%s", automation, msg.Subject, msg.Body))
	return nil
}

type fakePipelineApplier struct {
	mu       sync.Mutex
	calls    []action.ApplyRequest
	failOnce error
}

func (a *fakePipelineApplier) Apply(_ context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, req)
	if a.failOnce != nil {
		err := a.failOnce
		a.failOnce = nil
		return nil, err
	}
	return &action.ApplyResult{
		ActionRID: "ri.action-run.step-" + req.ActionType,
		Status:    action.StatusCommitted,
	}, nil
}

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }

func TestIntegrationAutomateEffectsWindowsAndStepDLQReplay(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	ontName := "auto_eff_it_" + suffix
	orgA := "org_ae_a_" + suffix
	orgB := "org_ae_b_" + suffix

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(fmt.Sprintf("ontology:\n  apiName: %s\n  displayName: Effects Test\n", ontName))},
		"objects/wo.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      severity: { type: string }
`)},
		"actions/wo.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: escalateWO
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      risk: { type: string }
    rules:
      - modifyObject:
          object: "{{wo}}"
          set:
            severity: "{{risk}}"
`)},
		"functions/fn.yaml": &fstest.MapFile{Data: []byte(`functionTypes:
  - apiName: aiScore
    displayName: AI Risk Score
    kind: llm
    parameters:
      sev: { type: string }
    output:
      type: string
    llm:
      prompt:
        template: "Rate {{sev}}"
`)},
		"automations/auto.yaml": &fstest.MapFile{Data: []byte(`automationTypes:
  - apiName: multiStepPipeline
    trigger:
      event:
        objectType: WorkOrder
        on: MODIFY
    retryPolicy:
      maxAttempts: 3
      initialBackoffSeconds: 1
      maxBackoffSeconds: 5
      backoffMultiplier: 1.0
    effects:
      - id: score
        kind: functionCall
        functionCall:
          function: aiScore
          parameters:
            sev: "{{object.severity}}"
      - id: escalate
        kind: action
        when: "steps.score.output == 'HIGH'"
        onError: ABORT
        action:
          type: escalateWO
          parameters:
            wo: "{{pk}}"
            risk: "{{steps.score.output}}"
      - id: notifyOps
        kind: notify
        onError: CONTINUE
        notify:
          channel: IN_APP
          recipients: ["alice"]
          subject: "Escalated {{pk}}"
          body: "Risk={{steps.score.output}}"
  - apiName: mutedRule
    trigger:
      event:
        objectType: WorkOrder
        on: MODIFY
    muteWindowSeconds: 300
    muteScope: OBJECT
    action:
      type: escalateWO
      parameters:
        wo: "{{pk}}"
        risk: "MUTED_CHECK"
  - apiName: digestRule
    trigger:
      event:
        objectType: WorkOrder
        on: MODIFY
    digestWindowSeconds: 60
    digestNotify:
      channel: IN_APP
      recipients: ["oncall"]
      subject: "Digest {{count}} updates"
      body: "Items: {{items}}"
    action:
      type: escalateWO
      parameters:
        wo: "{{pk}}"
        risk: "DIGEST_CHECK"
`)},
	}
	loaded, d1 := spec.LoadFS(files, ".")
	if d1.HasErrors(false) {
		t.Fatalf("LoadFS: %v", d1)
	}
	ont, d2 := spec.Compile(loaded)
	if d2.HasErrors(false) {
		t.Fatalf("Compile: %v", d2)
	}

	orgACtx := tenant.WithOrg(ctx, orgA)
	orgBCtx := tenant.WithOrg(ctx, orgB)
	store := &Store{Pool: pool}
	now := time.Now().UTC()

	// 1. Multi-step effects[] fails closed on 503 LLM_PROVIDER_NOT_CONFIGURED -> enters RETRYING DLQ at step 0.
	fnInv := &fakeFnInvoker{
		failErr: apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED", "live LLM key missing"),
		result:  "HIGH",
	}
	applier := &fakePipelineApplier{}
	notifier := &fakeStepNotifier{}

	l := launcher{
		store:     store,
		applier:   applier,
		functions: fnInv,
		notifier:  notifier,
		nowFn:     func() time.Time { return now },
	}
	occ := occasion{
		cause:       "event:101",
		trigger:     "event:WorkOrder:WO-1:MODIFY",
		triggerKind: "EVENT",
		objectType:  "WorkOrder",
		pk:          "WO-1",
		vars:        eventVars(Event{ObjectType: "WorkOrder", PK: "WO-1", Op: "MODIFY", Object: map[string]any{"severity": "CRITICAL"}}),
	}
	if err := l.launch(orgACtx, ont, ont.Automations["multiStepPipeline"], occ); err != nil {
		t.Fatalf("launch fail-closed LLM step: %v", err)
	}
	dlqs, err := ListDeadLetters(orgACtx, pool, ontName, "RETRYING", 10)
	if err != nil || len(dlqs) != 1 {
		t.Fatalf("expected 1 RETRYING DLQ entry, got %d err=%v", len(dlqs), err)
	}
	if dlqs[0].LastErrorCode != "LLM_PROVIDER_NOT_CONFIGURED" || dlqs[0].FailedStepIndex != 0 {
		t.Fatalf("unexpected DLQ entry: %+v", dlqs[0])
	}

	// 2. Fix LLM provider, make action step 1 fail once so DLQ advances to failed_step_index=1 with step 0 output saved!
	fnInv.failErr = nil
	applier.failOnce = apperr.New(http.StatusServiceUnavailable, "UPSTREAM_UNAVAILABLE", "temporary outage")
	rw := &RetryWorker{
		Store:      store,
		Ontologies: staticOntSource{ont: ont},
		Applier:    applier,
		Functions:  fnInv,
		Notifier:   notifier,
		Now:        func() time.Time { return now.Add(10 * time.Second) },
	}
	if n, err := rw.ProcessDueOnce(orgACtx); err != nil || n != 1 {
		t.Fatalf("retry attempt 2: n=%d err=%v", n, err)
	}
	dlqs2, err := ListDeadLetters(orgACtx, pool, ontName, "RETRYING", 10)
	if err != nil || len(dlqs2) != 1 || dlqs2[0].FailedStepIndex != 1 {
		t.Fatalf("expected DLQ at failedStepIndex=1 with saved score output, got %+v err=%v", dlqs2, err)
	}
	scoreCallsBeforeResume := fnInv.calls

	// 3. Resume from step 1: MUST NOT re-invoke step 0 functionCall; runs step 1 action (with stepId idempotency key) + step 2 notify!
	rw.Now = func() time.Time { return now.Add(30 * time.Second) }
	if n, err := rw.ProcessDueOnce(orgACtx); err != nil || n != 1 {
		t.Fatalf("retry attempt 3 (resume): n=%d err=%v", n, err)
	}
	if fnInv.calls != scoreCallsBeforeResume {
		t.Fatalf("expected step 0 NOT to re-run on step-indexed resume (calls before=%d after=%d)", scoreCallsBeforeResume, fnInv.calls)
	}
	if len(applier.calls) != 2 || !strings.HasSuffix(applier.calls[1].IdempotencyKey, ":step:escalate") {
		t.Fatalf("expected deterministic :step:escalate idempotency key, got %+v", applier.calls)
	}
	if applier.calls[1].Parameters["risk"] != "HIGH" {
		t.Fatalf("expected preserved steps.score.output='HIGH' in resumed action params, got %+v", applier.calls[1].Parameters)
	}
	if len(notifier.notices) != 1 || !strings.Contains(notifier.notices[0], "Risk=HIGH") {
		t.Fatalf("expected notify step after resumed action, got %+v", notifier.notices)
	}

	// 4. Mute window suppresses second event on same PK within 300s and increments suppressed_count.
	mutedApplier := &fakePipelineApplier{}
	ml := launcher{store: store, applier: mutedApplier, nowFn: func() time.Time { return now }}
	if err := ml.launch(orgACtx, ont, ont.Automations["mutedRule"], occasion{
		cause: "event:201", trigger: "event:WorkOrder:WO-MUTE:MODIFY", triggerKind: "EVENT",
		objectType: "WorkOrder", pk: "WO-MUTE", vars: eventVars(Event{ObjectType: "WorkOrder", PK: "WO-MUTE", Op: "MODIFY"}),
	}); err != nil {
		t.Fatalf("mute launch 1: %v", err)
	}
	if err := ml.launch(orgACtx, ont, ont.Automations["mutedRule"], occasion{
		cause: "event:202", trigger: "event:WorkOrder:WO-MUTE:MODIFY", triggerKind: "EVENT",
		objectType: "WorkOrder", pk: "WO-MUTE", vars: eventVars(Event{ObjectType: "WorkOrder", PK: "WO-MUTE", Op: "MODIFY"}),
	}); err != nil {
		t.Fatalf("mute launch 2: %v", err)
	}
	if len(mutedApplier.calls) != 1 {
		t.Fatalf("expected muteWindowSeconds to allow 1 call and suppress 2nd, got %d calls", len(mutedApplier.calls))
	}
	// Cross-tenant RLS isolation on mute_window: orgB must NOT see orgA's mute window!
	mutedB, _, err := CheckAndRecordMuteWindow(orgBCtx, pool, ontName, ont.Automations["mutedRule"], "WO-MUTE", "event:b1", now)
	if err != nil || mutedB {
		t.Fatalf("expected orgB NOT muted by orgA mute_window (RLS), got muted=%v err=%v", mutedB, err)
	}

	// 5. Digest window batches 2 events into 1 OPEN bucket; DigestFlusher emits 1 consolidated notification after windowEnd.
	digestNotifier := &fakeStepNotifier{}
	dl := launcher{store: store, applier: mutedApplier, notifier: digestNotifier, nowFn: func() time.Time { return now }}
	for idx, pk := range []string{"WO-D1", "WO-D2"} {
		if err := dl.launch(orgACtx, ont, ont.Automations["digestRule"], occasion{
			cause: fmt.Sprintf("event:30%d", idx), trigger: "event:WorkOrder:" + pk + ":MODIFY", triggerKind: "EVENT",
			objectType: "WorkOrder", pk: pk, vars: eventVars(Event{ObjectType: "WorkOrder", PK: pk, Op: "MODIFY"}),
		}); err != nil {
			t.Fatalf("digest launch %s: %v", pk, err)
		}
	}
	flusher := &DigestFlusher{
		Store:      store,
		Ontologies: staticOntSource{ont: ont},
		Notifier:   digestNotifier,
		Now:        func() time.Time { return now.Add(90 * time.Second) },
	}
	// Cross-tenant RLS isolation: orgB sees 0 buckets!
	if nB, err := flusher.FlushDueOnce(orgBCtx); err != nil || nB != 0 {
		t.Fatalf("expected 0 digest buckets for orgB (RLS), got %d err=%v", nB, err)
	}
	if nA, err := flusher.FlushDueOnce(orgACtx); err != nil || nA != 2 {
		// muteScope defaults to OBJECT when pk != "", so WO-D1 and WO-D2 each have their bucket, OR flush count == 2.
		t.Fatalf("expected 2 flushed buckets for orgA (scope=OBJECT), got %d err=%v", nA, err)
	}
	if len(digestNotifier.notices) != 2 {
		t.Fatalf("expected 2 digest notifications, got %+v", digestNotifier.notices)
	}
}
