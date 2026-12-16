package action

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

type multiVerOnt struct {
	mu       sync.Mutex
	active   int64
	versions map[int64]*spec.CompiledOntology
}

func (m *multiVerOnt) Active(context.Context) (*spec.CompiledOntology, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.versions[m.active], nil
}

func (m *multiVerOnt) Get(_ context.Context, v int64) (*spec.CompiledOntology, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.versions[v]
	if !ok {
		return nil, errors.New("no such ontology version")
	}
	return o, nil
}

func buildScenarioOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: erp_sync
    method: POST
    url: "{{erpUrl}}"
    auth: { type: none }
    body:
      woId: "{{workOrder.id}}"
      priority: "{{priority}}"
    timeoutMs: 3000
    retry: { max: 1 }
    compensate:
      method: POST
      url: "{{erpCompensateUrl}}"
      body:
        woId: "{{workOrder.id}}"
`)},
		"objects.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
    priority: { type: integer, required: true }
    assignedTech: string
`)},
		"actions.yaml": {Data: []byte(`
actionType:
  apiName: reprioritizeWorkOrder
  parameters:
    workOrder: { type: objectRef<WorkOrder>, required: true }
    priority: { type: integer, required: true }
    erpUrl: { type: string, required: true }
    erpCompensateUrl: { type: string, required: true }
  submissionCriteria:
    - expr: 'workOrder.status != "CLOSED"'
      message: cannot reprioritize closed work order
  rules:
    - modifyObject:
        object: "{{workOrder}}"
        set:
          priority: "{{priority}}"
          status: ASSIGNED
  sideEffects:
    - { webhook: erp_sync, mode: WRITEBACK }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology: %v", ld)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile ontology: %v", cdiags)
	}
	ont.Version = 1
	return ont
}

func TestScenarioThreeWritebacksInterceptedAndReplayedOnCommit(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var failOnCall int // 1-based writeback call index to fail; 0 disables
	erpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.URL.Path+":"+body["woId"].(string))
		if r.URL.Path == "/sync" && failOnCall > 0 && len(calls) == failOnCall {
			http.Error(w, "erp outage", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer erpSrv.Close()

	ont := buildScenarioOntology(t)
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "WorkOrder", PK: "WO-1"}: {Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, Version: 3, Props: map[string]any{"id": "WO-1", "status": "OPEN", "priority": int64(1)}},
		{Type: "WorkOrder", PK: "WO-2"}: {Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"}, Version: 5, Props: map[string]any{"id": "WO-2", "status": "OPEN", "priority": int64(1)}},
	}}
	committer := &fakeCommitter{}
	scenarios := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies:     fakeOnt{o: ont},
		Objects:        objs,
		Authz:          fakeAuthz{},
		Committer:      committer,
		Scenarios:      scenarios,
		ApproverGroups: []string{"approvers"},
		Webhooks:       webhook.NewExecutor(webhook.Secrets{}, []string{"127.0.0.1", "localhost"}),
	}
	h := &Handler{
		Engine:    eng,
		Committer: committer,
		Ontology:  "mro",
		Identity:  HeaderIdentity,
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doJSON := func(method, path, actor, kind, groups, scenarioID string, payload any) (*http.Response, map[string]any) {
		t.Helper()
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Actor", actor)
		if kind != "" {
			req.Header.Set("X-Actor-Kind", kind)
			if kind == "AGENT" {
				req.Header.Set("X-On-Behalf-Of", "alice")
			}
		}
		if groups != "" {
			req.Header.Set("X-Actor-Groups", groups)
		}
		if scenarioID != "" {
			req.Header.Set(ScenarioHeader, scenarioID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Create scenario via HTTP POST /scenarios.
	resp, created := doJSON(http.MethodPost, "/api/v1/ontologies/mro/scenarios", "alice", "USER", "", "",
		map[string]any{"name": "Q4 Fleet Replan", "description": "3-step reprioritization"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create scenario status = %d, body = %v", resp.StatusCode, created)
	}
	scID := created["scenarioId"].(string)

	// 2. Run 3 consecutive WRITEBACK actions inside the scenario.
	// Step 1: WO-1 priority -> 2; Step 2: WO-1 priority -> 5 (chains on Step 1!); Step 3: WO-2 priority -> 4.
	steps := []struct {
		wo   string
		prio int
	}{
		{"WO-1", 2},
		{"WO-1", 5},
		{"WO-2", 4},
	}
	for i, st := range steps {
		r, res := doJSON(http.MethodPost, "/api/v1/ontologies/mro/actions/reprioritizeWorkOrder/apply",
			"alice", "USER", "", scID, map[string]any{
				"parameters": map[string]any{
					"workOrder":        st.wo,
					"priority":         st.prio,
					"erpUrl":           erpSrv.URL + "/sync",
					"erpCompensateUrl": erpSrv.URL + "/compensate",
				},
			})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("step %d status = %d, body = %v", i+1, r.StatusCode, res)
		}
		if res["status"] != StatusScenarioApplied {
			t.Fatalf("step %d status = %v, want %s", i+1, res["status"], StatusScenarioApplied)
		}
	}

	// Verify ZERO external HTTP calls and ZERO baseline commits happened!
	mu.Lock()
	if len(calls) != 0 {
		t.Fatalf("expected 0 external webhook calls during scenario simulation, got %v", calls)
	}
	mu.Unlock()
	if len(committer.commits) != 0 {
		t.Fatalf("expected 0 baseline commits during scenario simulation, got %d", len(committer.commits))
	}

	// Inspect GET /scenarios/{id}: 3 steps, 2 coalesced object overlays (WO-1 baseVersion=3 priority=5, WO-2 baseVersion=5 priority=4), 3 queued writebacks.
	r, detail := doJSON(http.MethodGet, "/api/v1/ontologies/mro/scenarios/"+scID, "alice", "USER", "", "", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("get scenario status = %d, body = %v", r.StatusCode, detail)
	}
	if got := len(detail["steps"].([]any)); got != 3 {
		t.Fatalf("detail steps = %d, want 3", got)
	}
	if got := len(detail["pendingEffects"].([]any)); got != 3 {
		t.Fatalf("detail pendingEffects = %d, want 3", got)
	}

	// 3. Agent proposes scenario (OPEN -> PENDING_APPROVAL), then agent direct commit is rejected (403 AGENT_COMMIT_FORBIDDEN).
	r, propRes := doJSON(http.MethodPost, "/api/v1/ontologies/mro/scenarios/"+scID+"/propose", "planner-bot", "AGENT", "", "", nil)
	if r.StatusCode != http.StatusOK || propRes["status"] != objstore.ScenarioPendingApproval {
		t.Fatalf("propose status = %d, body = %v", r.StatusCode, propRes)
	}
	r, agentCommit := doJSON(http.MethodPost, "/api/v1/ontologies/mro/scenarios/"+scID+"/commit", "planner-bot", "AGENT", "", "", nil)
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for agent commit, got %d (%v)", r.StatusCode, agentCommit)
	}

	// 4. Test reverse compensation when the 3rd writeback fails during commit!
	mu.Lock()
	failOnCall = 3
	mu.Unlock()
	r, failCommit := doJSON(http.MethodPost, "/api/v1/ontologies/mro/scenarios/"+scID+"/commit", "bob", "USER", "approvers", "", nil)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 compensated failure when 3rd writeback fails, got %d (%v)", r.StatusCode, failCommit)
	}
	mu.Lock()
	wantCallsAfterFail := []string{"/sync:WO-1", "/sync:WO-1", "/sync:WO-2", "/compensate:WO-1", "/compensate:WO-1"}
	if len(calls) != len(wantCallsAfterFail) {
		t.Fatalf("calls after failed 3rd writeback = %v, want %v", calls, wantCallsAfterFail)
	}
	for i := range wantCallsAfterFail {
		if calls[i] != wantCallsAfterFail[i] {
			t.Fatalf("call[%d] = %q, want %q (all=%v)", i, calls[i], wantCallsAfterFail[i], calls)
		}
	}
	calls = nil
	failOnCall = 0
	mu.Unlock()
	if len(committer.commits) != 0 {
		t.Fatalf("baseline must remain uncommitted after failed writeback, got %d commits", len(committer.commits))
	}

	// 5. Clean commit by human approver: replays all 3 writebacks and commits coalesced edits with ExpectedVersion = BaseVersion!
	r, okCommit := doJSON(http.MethodPost, "/api/v1/ontologies/mro/scenarios/"+scID+"/commit", "bob", "USER", "approvers", "", nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("commit scenario status = %d, body = %v", r.StatusCode, okCommit)
	}
	mu.Lock()
	if len(calls) != 3 {
		t.Fatalf("expected 3 external writeback calls on commit, got %v", calls)
	}
	mu.Unlock()
	if len(committer.commits) != 1 {
		t.Fatalf("expected 1 atomic baseline commit, got %d", len(committer.commits))
	}
	committedEdits := committer.commits[0].Edits
	if len(committedEdits) != 2 {
		t.Fatalf("expected 2 coalesced object edits (WO-1 and WO-2), got %+v", committedEdits)
	}
	if committedEdits[0].Ref.PK != "WO-1" || committedEdits[0].ExpectedVersion != 3 || committedEdits[0].Changes["priority"] != float64(5) && committedEdits[0].Changes["priority"] != int64(5) {
		t.Fatalf("unexpected coalesced WO-1 edit: %+v", committedEdits[0])
	}
	if committedEdits[1].Ref.PK != "WO-2" || committedEdits[1].ExpectedVersion != 5 {
		t.Fatalf("unexpected coalesced WO-2 edit: %+v", committedEdits[1])
	}
}

func TestScenarioStaleObjectAndSchemaCompatibility(t *testing.T) {
	ctx := context.Background()
	v1 := buildScenarioOntology(t)
	v1.Version = 1

	// v2Additive adds an optional property to WorkOrder -> should roll forward transparently!
	v2Additive := buildScenarioOntology(t)
	v2Additive.Version = 2
	v2Additive.ObjectTypes["WorkOrder"].Properties["notes"] = &spec.Property{
		APIName: "notes",
		Type:    spec.TypeRef{Base: spec.TString},
	}
	v2Additive.ObjectTypes["WorkOrder"].PropertyOrder = append(v2Additive.ObjectTypes["WorkOrder"].PropertyOrder, "notes")

	// v3Breaking drops property assignedTech / runs migration on WorkOrder -> must return 409 SCENARIO_SCHEMA_OUTDATED!
	v3Breaking := buildScenarioOntology(t)
	v3Breaking.Version = 3
	delete(v3Breaking.ObjectTypes["WorkOrder"].Properties, "assignedTech")
	v3Breaking.Migrations = []spec.Migration{{Type: spec.MigDropProperty, ObjectType: "WorkOrder", Property: "assignedTech"}}

	ontSrc := &multiVerOnt{
		active: 1,
		versions: map[int64]*spec.CompiledOntology{
			1: v1,
			2: v2Additive,
			3: v3Breaking,
		},
	}
	woRef := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-9"}
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		woRef: {Ref: woRef, Version: 1, Props: map[string]any{"id": "WO-9", "status": "OPEN", "priority": int64(1)}},
	}}
	committer := &fakeCommitter{}
	scenarios := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies: ontSrc,
		Objects:    objs,
		Authz:      fakeAuthz{},
		Committer:  committer,
		Scenarios:  scenarios,
		Webhooks:   webhook.NewExecutor(webhook.Secrets{}, []string{"127.0.0.1"}),
	}
	alice := Actor{ID: "alice", Kind: ActorUser}

	// Case A: Additive v1 -> v2 rolls forward transparently on Commit!
	sc1, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Additive roll-forward"})
	if err != nil {
		t.Fatal(err)
	}
	// Add a local non-writeback action on v1/v2/v3 to isolate commit tests.
	for _, o := range []*spec.CompiledOntology{v1, v2Additive, v3Breaking} {
		cp := *o.ActionTypes["reprioritizeWorkOrder"]
		cp.APIName = "localReprioritize"
		cp.SideEffects = nil
		cp.Parameters = map[string]*spec.ActionParam{
			"workOrder": o.ActionTypes["reprioritizeWorkOrder"].Parameters["workOrder"],
			"priority":  o.ActionTypes["reprioritizeWorkOrder"].Parameters["priority"],
		}
		cp.ParamOrder = []string{"workOrder", "priority"}
		o.ActionTypes["localReprioritize"] = &cp
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "localReprioritize",
		Parameters: map[string]any{"workOrder": "WO-9", "priority": 3},
		ScenarioID: sc1.ScenarioID,
		Actor:      alice,
	}); err != nil {
		t.Fatal(err)
	}
	ontSrc.active = 2
	// Case A: Even additive v1 -> v2 must NOT silently roll forward; Commit is blocked with 409 SCENARIO_VERSION_CHANGED
	// until the user explicitly confirms adaptation via UpgradeScenario.
	_, err = eng.CommitScenario(ctx, "mro", sc1.ScenarioID, alice)
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "SCENARIO_VERSION_CHANGED" {
		t.Fatalf("expected 409 SCENARIO_VERSION_CHANGED before explicit user confirmation, got %v", err)
	}
	// AI agent cannot silently call UpgradeScenario on behalf of the user.
	if _, err := eng.UpgradeScenario(ctx, "mro", sc1.ScenarioID, Actor{ID: "bot", Kind: ActorAgent, OnBehalfOf: "alice"}); apperr.As(err) == nil || apperr.As(err).Code != "AGENT_UPGRADE_FORBIDDEN" {
		t.Fatalf("expected 403 AGENT_UPGRADE_FORBIDDEN for agent upgrade, got %v", err)
	}
	// User explicitly confirms adapting sc1 to v2.
	upgraded, err := eng.UpgradeScenario(ctx, "mro", sc1.ScenarioID, alice)
	if err != nil || upgraded.BaseOntologyVer != 2 {
		t.Fatalf("UpgradeScenario = %+v, err=%v", upgraded, err)
	}
	commitRes, err := eng.CommitScenario(ctx, "mro", sc1.ScenarioID, alice)
	if err != nil {
		t.Fatalf("expected commit to succeed after explicit UpgradeScenario to v2, got err: %v", err)
	}
	if commitRes.Commit.OntologyVersion != 2 {
		t.Fatalf("committed at ontologyVersion %d, want 2", commitRes.Commit.OntologyVersion)
	}

	// Case B: Concurrent baseline modification -> 409 STALE_OBJECT!
	sc2, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Stale baseline"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "localReprioritize",
		Parameters: map[string]any{"workOrder": "WO-9", "priority": 7},
		ScenarioID: sc2.ScenarioID,
		Actor:      alice,
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate concurrent baseline write bumping WO-9 from version 1 -> 2.
	objs.objs[woRef].Version = 2
	_, err = eng.CommitScenario(ctx, "mro", sc2.ScenarioID, alice)
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "STALE_OBJECT" {
		t.Fatalf("expected 409 STALE_OBJECT, got %v", err)
	}

	// Case C: Breaking ontology migration v2 -> v3 -> 409 SCENARIO_SCHEMA_OUTDATED!
	sc3, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Breaking migration"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "localReprioritize",
		Parameters: map[string]any{"workOrder": "WO-9", "priority": 9},
		ScenarioID: sc3.ScenarioID,
		Actor:      alice,
	}); err != nil {
		t.Fatal(err)
	}
	ontSrc.active = 3
	_, err = eng.CommitScenario(ctx, "mro", sc3.ScenarioID, alice)
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "SCENARIO_SCHEMA_OUTDATED" {
		t.Fatalf("expected 409 SCENARIO_SCHEMA_OUTDATED, got %v", err)
	}
	detail, err := eng.GetScenarioDetail(ctx, "mro", sc3.ScenarioID, alice)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != objstore.ScenarioSchemaOutdated {
		t.Fatalf("expected scenario status %s, got %s", objstore.ScenarioSchemaOutdated, detail.Status)
	}
}
