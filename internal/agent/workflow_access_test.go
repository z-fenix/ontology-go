package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

// checkpointRun starts a workflow of bob that pauses for role before it runs an action. actors collects who the
// action service saw.
func checkpointRun(t *testing.T, role string) (rt *Runtime, call func(Caller, string, string, string) (int, map[string]any), runID string, actors *[]string, fail *bool) {
	t.Helper()
	actors, fail = &[]string{}, new(bool)
	actionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*actors = append(*actors, r.Header.Get("X-Actor")+r.Header.Get("Authorization"))
		if *fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"status":"COMMITTED"}`))
	}))
	t.Cleanup(actionSrv.Close)
	rt, call = agentAPI(t, RuntimeConfig{ActionURL: actionSrv.URL, HTTPClient: actionSrv.Client()})
	def, err := rt.Workflows.UpsertWorkflowDef(tenant.WithOrg(context.Background(), "default"), WorkflowDef{
		Ontology: "mro", APIName: "release", CreatedBy: "bob",
		Nodes: []WorkflowNode{
			{ID: "start", Kind: WFNodeStart, Label: "Start"},
			{ID: "check", Kind: WFNodeHumanApproval, Label: "Check", Config: WorkflowNodeConfig{ApproverRole: role}},
			{ID: "exec", Kind: WFNodeActionExec, Label: "Run", Config: WorkflowNodeConfig{ActionType: "release", ActionParams: map[string]any{"amount": "{{amount}}"}}},
		},
		Edges: []WorkflowEdge{{ID: "e1", Source: "start", Target: "check"}, {ID: "e2", Source: "check", Target: "exec", Branch: "approved"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, run := call(someone("bob", "finance"), "POST", "/workflows/"+def.ID+"/run", `{"inputs":{"amount":5}}`)
	if status != 200 || run["status"] != "WAITING_APPROVAL" {
		t.Fatalf("run = %d %v", status, run)
	}
	return rt, call, run["id"].(string), actors, fail
}

func TestWorkflowCheckpointNeedsItsApproverRole(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		who        Caller
		body       string
		status     int
	}{
		{"stranger", "finance", someone("mallory"), `{"decision":"APPROVE"}`, 403},
		{"stranger rejects", "finance", someone("mallory"), `{"decision":"REJECT"}`, 403},
		{"whoever started it", "finance", someone("bob", "finance"), `{"decision":"APPROVE"}`, 403},
		{"whoever started it, as administrator", "finance", someone("bob", "sys_admin"), `{"decision":"APPROVE"}`, 403},
		{"whoever started it withdraws", "finance", someone("bob"), `{"decision":"REJECT"}`, 200},
		{"approver changing the inputs", "finance", someone("carol", "finance"), `{"decision":"APPROVE","overrides":{"amount":9}}`, 403},
		{"approver", "finance", someone("carol", "finance"), `{"decision":"APPROVE"}`, 200},
		{"no role: stranger", "", someone("mallory"), `{"decision":"APPROVE"}`, 403},
		{"no role: whoever started it", "", someone("bob"), `{"decision":"APPROVE","overrides":{"amount":9}}`, 200},
	} {
		_, call, id, actors, _ := checkpointRun(t, tc.role)
		status, out := call(tc.who, "POST", "/workflows/runs/"+id+"/resume", tc.body)
		if status != tc.status {
			t.Errorf("%s: %d %v, want %d", tc.name, status, out, tc.status)
		}
		for _, a := range *actors {
			if a != "bob" {
				t.Errorf("%s: the action ran as %s, want whoever started the run", tc.name, a)
			}
		}
		if ran := len(*actors) > 0; ran != (tc.status == 200 && out["status"] == "SUCCEEDED") {
			t.Errorf("%s: action ran = %v, run = %v", tc.name, ran, out["status"])
		}
	}
}

func TestApprovedWorkflowRunsWhatWasApproved(t *testing.T) {
	// The definition changes while the approver decides.
	rt, call, id, actors, _ := checkpointRun(t, "finance")
	ctx := tenant.WithOrg(context.Background(), "default")
	edit := func() {
		def, err := rt.Workflows.GetWorkflowDef(ctx, "release")
		if err != nil {
			t.Fatal(err)
		}
		def.Nodes[2].Config.ActionType = "wipe"
		if _, err := rt.Workflows.UpsertWorkflowDef(ctx, *def); err != nil {
			t.Fatal(err)
		}
	}
	edit()
	if status, out := call(someone("carol", "finance"), "POST", "/workflows/runs/"+id+"/resume", `{"decision":"APPROVE"}`); status != 409 || len(*actors) != 0 {
		t.Errorf("approving a changed workflow = %d %v (actions %v), want 409", status, out, *actors)
	}

	// Retrying after the approval may not change the approved inputs or definition either.
	rt, call, id, actors, fail := checkpointRun(t, "finance")
	*fail = true
	if _, out := call(someone("carol", "finance"), "POST", "/workflows/runs/"+id+"/resume", `{"decision":"APPROVE"}`); out["status"] != "FAILED" {
		t.Fatalf("run = %v, want FAILED", out)
	}
	*fail = false
	retry := "/workflows/runs/" + id + "/retry-step"
	if status, _ := call(someone("carol", "finance"), "POST", retry, `{}`); status != 403 {
		t.Errorf("the approver retries: %d, want 403", status)
	}
	if status, _ := call(someone("bob"), "POST", retry, `{"inputOverrides":{"amount":900}}`); status != 403 {
		t.Errorf("retrying with other inputs: %d, want 403", status)
	}
	*actors = nil
	if status, out := call(someone("bob"), "POST", retry, `{}`); status != 200 || out["status"] != "SUCCEEDED" || len(*actors) != 1 {
		t.Errorf("retrying as approved: %d %v", status, out)
	}
	if status, _ := call(someone("bob"), "POST", retry, `{"nodeId":"exec"}`); status == 200 {
		t.Error("a step that succeeded ran again")
	}
	_ = rt
}

func TestWorkflowRunsAreVisibleToTheirPeople(t *testing.T) {
	_, call, id, _, _ := checkpointRun(t, "finance")
	for _, tc := range []struct {
		who  Caller
		want bool
	}{
		{someone("bob"), true}, {someone("carol", "finance"), true}, {someone("ann", "auditors"), true}, {someone("mallory"), false},
	} {
		status, _ := call(tc.who, "GET", "/workflows/runs/"+id, "")
		_, list := call(tc.who, "GET", "/workflows/runs", "")
		runs, _ := list["runs"].([]any)
		if (status == 200) != tc.want || (len(runs) == 1) != tc.want {
			b, _ := json.Marshal(list)
			t.Errorf("%s: get = %d, list = %s; visible = %v wanted", tc.who.ID, status, b, tc.want)
		}
	}
}
