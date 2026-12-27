package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/authz"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func compileValidatorActionOnt(t *testing.T, timeoutMs int) *spec.CompiledOntology {
	t.Helper()
	tVal := ""
	if timeoutMs > 0 {
		tVal = "\n          timeoutMs: " + itoa(timeoutMs)
	}
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: hangar
  displayName: Hangar Ops
`)},
		"object-types.yaml": {Data: []byte(`
objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      scheduledStart: { type: string }
      bay: { type: string }
`)},
		"function-types.yaml": {Data: []byte(`
functionTypes:
  - apiName: validateScheduleCapacity
    displayName: Validate Schedule Capacity
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
      newStart: { type: string, required: true }
      bay: { type: string }
    output:
      type: struct
      fields:
        valid: { type: boolean, required: true }
        message: { type: string }
    function:
      runtime: python
      ref: validate_schedule_capacity
`)},
		"action-types.yaml": {Data: []byte(`
actionTypes:
  - apiName: rescheduleWorkOrder
    displayName: Reschedule Work Order
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
      scheduledStart: { type: string, required: true }
      bay: { type: string }
    submissionCriteria:
      - expr: "scheduledStart != ''"
        message: "scheduledStart must not be empty"
      - function:
          ref: validateScheduleCapacity
          params:
            workOrder: "{{params.workOrder}}"
            newStart: "{{params.scheduledStart}}"
            bay: "{{params.bay}}"` + tVal + `
        message: "hangar schedule capacity exceeded"
    rules:
      - modifyObject:
          object: "{{workOrder}}"
          set:
            scheduledStart: "{{scheduledStart}}"
            bay: "{{bay}}"
`)},
	}
	files, diags := spec.LoadFS(fsys, ".")
	ont, more := spec.Compile(files)
	if diags = append(diags, more...); diags.HasErrors(false) {
		t.Fatalf("compile ontology failed: %v", diags)
	}
	return ont
}

func itoa(v int) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type validatorStaticOnt struct{ ont *spec.CompiledOntology }

func (s validatorStaticOnt) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}
func (s validatorStaticOnt) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type validatorMemLoader struct {
	objs map[objstore.ObjectRef]*objstore.Object
}

func (l *validatorMemLoader) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := make(map[objstore.ObjectRef]*objstore.Object, len(refs))
	for _, r := range refs {
		if o, ok := l.objs[r]; ok {
			cp := *o
			cp.Props = clonePropMap(o.Props)
			out[r] = &cp
		}
	}
	return out, nil
}

func (l *validatorMemLoader) Find(_ context.Context, _ *spec.CompiledOntology, typ string, _ objstore.Filter, _ objstore.Page) ([]*objstore.Object, string, error) {
	var out []*objstore.Object
	for _, o := range l.objs {
		if o.Ref.Type == typ {
			cp := *o
			cp.Props = clonePropMap(o.Props)
			out = append(out, &cp)
		}
	}
	return out, "", nil
}

type validatorBatchCommitter struct {
	runs map[string]*RunRecord
}

func (f *validatorBatchCommitter) FindByIdempotency(context.Context, string, string, string) (*PriorRun, error) {
	return nil, nil
}

func (f *validatorBatchCommitter) Commit(_ context.Context, in *CommitInput) (*ApplyResult, error) {
	res := *in.Result
	res.ActionRID = in.ActionRID
	res.Status = StatusCommitted
	f.runs[in.ActionRID] = &RunRecord{ActionRID: in.ActionRID, ActionType: in.ActionType, Status: StatusCommitted, Result: &res}
	return &res, nil
}

func (f *validatorBatchCommitter) Reserve(context.Context, *CommitInput) error { return nil }
func (f *validatorBatchCommitter) MarkRun(context.Context, string, string, string, string) error {
	return nil
}
func (f *validatorBatchCommitter) GetRun(_ context.Context, rid string) (*RunRecord, error) {
	return f.runs[rid], nil
}

func (f *validatorBatchCommitter) CommitBatch(ctx context.Context, inputs []*CommitInput) ([]*ApplyResult, error) {
	out := make([]*ApplyResult, 0, len(inputs))
	for _, in := range inputs {
		res, err := f.Commit(ctx, in)
		if err != nil {
			return nil, err
		}
		out = append(out, res)
	}
	return out, nil
}

func newValidatorTestEngine(t *testing.T, ont *spec.CompiledOntology, rtHandler http.HandlerFunc) (*Engine, *validatorMemLoader, *objstore.MemScenarioStore) {
	t.Helper()
	cbs := NewFunctionCallbacks()
	cbSrv := httptest.NewServer(http.StripPrefix("/internal/function-reads", cbs.Handler()))
	t.Cleanup(cbSrv.Close)

	rtSrv := httptest.NewServer(rtHandler)
	t.Cleanup(rtSrv.Close)

	loader := &validatorMemLoader{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "WorkOrder", PK: "WO-1"}: {
			Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			Version: 1,
			Props:   map[string]any{"id": "WO-1", "title": "Engine Check", "scheduledStart": "2026-12-27T08:00:00Z", "bay": "BAY-A"},
		},
		{Type: "WorkOrder", PK: "WO-2"}: {
			Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"},
			Version: 1,
			Props:   map[string]any{"id": "WO-2", "title": "Wing Check", "scheduledStart": "2026-12-27T10:00:00Z", "bay": "BAY-B"},
		},
	}}
	scStore := objstore.NewMemScenarioStore()
	committer := &validatorBatchCommitter{runs: map[string]*RunRecord{}}
	eng := &Engine{
		Ontologies: validatorStaticOnt{ont},
		Objects:    loader,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		Scenarios:  scStore,
		Runtimes: map[string]*RemoteRuntime{
			"python": {
				Name:        "python",
				URL:         rtSrv.URL,
				CallbackURL: cbSrv.URL,
				Callbacks:   cbs,
				Timeout:     5 * time.Second,
			},
		},
	}
	return eng, loader, scStore
}

func TestFunctionSubmissionCriterionPassRejectParameterErrorsAndScenarioForwarding(t *testing.T) {
	ont := compileValidatorActionOnt(t, 2000)

	var seenScenario string
	var seenBranch string
	var seenBayInReader string

	eng, _, scStore := newValidatorTestEngine(t, ont, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Ref        string                 `json:"ref"`
			Kind       string                 `json:"kind"`
			ScenarioID string                 `json:"scenarioId"`
			Params     map[string]any         `json:"params"`
			Objects    map[string]*wireObject `json:"objects"`
			Reader     wireReader             `json:"reader"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		seenScenario = req.ScenarioID
		if req.Objects["workOrder"] != nil {
			if b, ok := req.Objects["workOrder"].Props["bay"].(string); ok {
				seenBayInReader = b
			}
		}

		// Return per-field parameterErrors when bay == "OVERLOADED"
		if req.Params["bay"] == "OVERLOADED" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"valid":   false,
					"message": "Bay OVERLOADED has no free slots",
					"parameterErrors": map[string]string{
						"bay":            "Bay OVERLOADED is at 100% capacity",
						"scheduledStart": "Choose a start time after 14:00Z",
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"output": map[string]any{"valid": true},
		})
	})

	// Also verify RuntimeSelector receives X-Onto-Branch
	baseRT := eng.Runtimes["python"]
	eng.RuntimeSelector = func(_ context.Context, rc RuntimeRouteContext) *RemoteRuntime {
		seenBranch = rc.Branch
		return baseRT
	}

	ctx := tenant.WithBranch(tenant.WithOrg(context.Background(), "org-test"), "feature-schedule")
	actor := Actor{ID: "alice", OrgID: "org-test", Kind: ActorUser}

	// 1. Validate returns 422 SUBMISSION_CRITERIA_FAILED with structured parameterErrors
	_, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "rescheduleWorkOrder",
		Parameters: map[string]any{"workOrder": "WO-1", "scheduledStart": "2026-12-27T09:00:00Z", "bay": "OVERLOADED"},
		Actor:      actor,
		Mode:       ModeValidate,
	})
	if err == nil {
		t.Fatal("expected 422 SUBMISSION_CRITERIA_FAILED")
	}
	ae := apperr.As(err)
	if ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "SUBMISSION_CRITERIA_FAILED" {
		t.Fatalf("unexpected error: %+v", ae)
	}
	if seenBranch != "feature-schedule" {
		t.Fatalf("expected branch forwarded to RuntimeSelector, got %q", seenBranch)
	}
	pe, ok := ae.Details["parameterErrors"].(map[string]string)
	if !ok || pe["bay"] == "" || pe["scheduledStart"] == "" {
		t.Fatalf("expected structured parameterErrors in details, got %#v", ae.Details)
	}

	// 2. Scenario forwarding: stage a Scenario edit changing WO-1 bay to "BAY-SCENARIO",
	// then invoke a second action inside the same Scenario and confirm the validation function
	// receives ScenarioID AND sees the CoW Scenario overlay property ("BAY-SCENARIO")!
	scMeta, err := scStore.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "hangar",
		BranchName:      "feature-schedule",
		BaseOntologyVer: ont.Version,
		Name:            "Schedule Simulation",
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatalf("create scenario: %v", err)
	}
	res1, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "rescheduleWorkOrder",
		Parameters: map[string]any{"workOrder": "WO-1", "scheduledStart": "2026-12-27T11:00:00Z", "bay": "BAY-SCENARIO"},
		ScenarioID: scMeta.ScenarioID,
		Actor:      actor,
		Mode:       ModeApply,
	})
	if err != nil || res1.Status != StatusScenarioApplied {
		t.Fatalf("stage scenario step 1 failed: res=%+v err=%v", res1, err)
	}
	res2, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "rescheduleWorkOrder",
		Parameters: map[string]any{"workOrder": "WO-1", "scheduledStart": "2026-12-27T12:00:00Z", "bay": "BAY-FINAL"},
		ScenarioID: scMeta.ScenarioID,
		Actor:      actor,
		Mode:       ModeValidate,
	})
	if err != nil || res2.Status != StatusValid {
		t.Fatalf("validate scenario step 2 failed: res=%+v err=%v", res2, err)
	}
	if seenScenario != scMeta.ScenarioID {
		t.Fatalf("expected validation function to receive scenarioId=%q, got %q", scMeta.ScenarioID, seenScenario)
	}
	if seenBayInReader != "BAY-SCENARIO" {
		t.Fatalf("expected validation function to see Scenario overlay bay=BAY-SCENARIO, got %q", seenBayInReader)
	}

	// 3. ApplyBatchAtomic also executes function validators and rejects batch with parameterErrors
	mainCtx := tenant.WithOrg(context.Background(), "org-test")
	_, err = eng.ApplyBatchAtomic(mainCtx, []ApplyRequest{
		{ActionType: "rescheduleWorkOrder", Parameters: map[string]any{"workOrder": "WO-1", "scheduledStart": "2026-12-27T13:00:00Z", "bay": "BAY-A"}, Actor: actor},
		{ActionType: "rescheduleWorkOrder", Parameters: map[string]any{"workOrder": "WO-2", "scheduledStart": "2026-12-27T14:00:00Z", "bay": "OVERLOADED"}, Actor: actor},
	})
	if err == nil {
		t.Fatal("expected atomic batch to fail on item 1 validation")
	}
	bae := apperr.As(err)
	if bae.HTTPStatus != http.StatusUnprocessableEntity || bae.Code != "SUBMISSION_CRITERIA_FAILED" {
		t.Fatalf("unexpected batch error: %+v", bae)
	}
	if bae.Details["batchIndex"] != 1 {
		t.Fatalf("expected batchIndex=1, got %#v", bae.Details)
	}
	if bpe, _ := bae.Details["parameterErrors"].(map[string]string); len(bpe) != 2 {
		t.Fatalf("expected batch parameterErrors, got %#v", bae.Details)
	}
}

func TestFunctionSubmissionCriterionFailClosedOnTimeoutErrorAndMissingRuntime(t *testing.T) {
	actor := Actor{ID: "alice", OrgID: "org-test", Kind: ActorUser}
	ctx := tenant.WithOrg(context.Background(), "org-test")
	req := ApplyRequest{
		ActionType: "rescheduleWorkOrder",
		Parameters: map[string]any{"workOrder": "WO-1", "scheduledStart": "2026-12-27T11:00:00Z", "bay": "BAY-A"},
		Actor:      actor,
		Mode:       ModeApply,
	}

	t.Run("timeout fails closed with 503", func(t *testing.T) {
		ont := compileValidatorActionOnt(t, 120)
		var hit atomic.Int32
		eng, _, _ := newValidatorTestEngine(t, ont, func(w http.ResponseWriter, r *http.Request) {
			hit.Add(1)
			select {
			case <-r.Context().Done():
			case <-time.After(600 * time.Millisecond):
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"valid": true}})
		})
		_, err := eng.Apply(ctx, req)
		ae := apperr.As(err)
		if ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VALIDATION_FUNCTION_UNAVAILABLE" {
			t.Fatalf("expected 503 VALIDATION_FUNCTION_UNAVAILABLE on timeout, got %+v (hit=%d)", ae, hit.Load())
		}
	})

	t.Run("runtime 500 fails closed with 503", func(t *testing.T) {
		ont := compileValidatorActionOnt(t, 1000)
		eng, _, _ := newValidatorTestEngine(t, ont, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"errorCode":"CRASH","message":"oom"}`, http.StatusInternalServerError)
		})
		_, err := eng.Apply(ctx, req)
		ae := apperr.As(err)
		if ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VALIDATION_FUNCTION_UNAVAILABLE" {
			t.Fatalf("expected 503 VALIDATION_FUNCTION_UNAVAILABLE on 500, got %+v", ae)
		}
	})

	t.Run("malformed payload without bool valid fails closed with 503", func(t *testing.T) {
		ont := compileValidatorActionOnt(t, 1000)
		eng, _, _ := newValidatorTestEngine(t, ont, func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"ok": true}})
		})
		_, err := eng.Apply(ctx, req)
		ae := apperr.As(err)
		if ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VALIDATION_FUNCTION_UNAVAILABLE" {
			t.Fatalf("expected 503 VALIDATION_FUNCTION_UNAVAILABLE on malformed output, got %+v", ae)
		}
	})

	t.Run("missing runtime fails closed with 503", func(t *testing.T) {
		ont := compileValidatorActionOnt(t, 1000)
		eng, _, _ := newValidatorTestEngine(t, ont, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
		eng.Runtimes = nil
		_, err := eng.Apply(ctx, req)
		ae := apperr.As(err)
		if ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VALIDATION_FUNCTION_UNAVAILABLE" || !strings.Contains(ae.Message, "not configured") {
			t.Fatalf("expected 503 VALIDATION_FUNCTION_UNAVAILABLE when runtime missing, got %+v", ae)
		}
	})
}

func TestRebaseScenarioAsksFunctionSubmissionCriteriaAgain(t *testing.T) {
	ont := compileValidatorActionOnt(t, 2000)
	var full, broken atomic.Bool
	eng, _, scenarios := newValidatorTestEngine(t, ont, func(w http.ResponseWriter, _ *http.Request) {
		switch {
		case broken.Load():
			http.Error(w, "out of memory", http.StatusInternalServerError)
		case full.Load():
			_ = json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"valid": false, "message": "no free slot",
				"parameterErrors": map[string]string{"bay": "BAY-C is full"}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"valid": true}})
		}
	})
	ctx := tenant.WithOrg(context.Background(), "org-test")
	alice := Actor{ID: "alice", OrgID: "org-test", Kind: ActorUser}
	sc, err := scenarios.CreateScenario(ctx, objstore.ScenarioMeta{Ontology: "hangar", BaseOntologyVer: ont.Version, Name: "Plan", CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{ActionType: "rescheduleWorkOrder", ScenarioID: sc.ScenarioID, Actor: alice, Mode: ModeApply,
		Parameters: map[string]any{"workOrder": "WO-1", "scheduledStart": "2026-12-27T11:00:00Z", "bay": "BAY-C"}}); err != nil {
		t.Fatal(err)
	}

	rebase := func() error {
		_, err := eng.RebaseScenario(ctx, "hangar", sc.ScenarioID, alice, RebaseScenarioRequest{})
		return err
	}
	full.Store(true)
	ae := apperr.As(rebase())
	if ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "REBASE_CRITERIA_VIOLATED" {
		t.Fatalf("rejected by the function: %+v", ae)
	}
	if pe, _ := ae.Details["parameterErrors"].(map[string]string); pe["bay"] != "BAY-C is full" {
		t.Errorf("details: %+v", ae.Details)
	}
	broken.Store(true)
	if ae = apperr.As(rebase()); ae == nil || ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VALIDATION_FUNCTION_UNAVAILABLE" {
		t.Errorf("without an answer: %+v", ae)
	}
	broken.Store(false)
	full.Store(false)
	if err := rebase(); err != nil {
		t.Errorf("accepted by the function: %v", err)
	}
}
