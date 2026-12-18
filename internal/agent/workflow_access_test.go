package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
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

// After an approval the run goes on as whoever started it, with credentials the identity service issues for the
// decided run when the kept ones have run out, also after a restart.
func TestApprovedWorkflowsRunWithCredentialsOfTheirStarter(t *testing.T) {
	expired, live := jwtExpiring(time.Now().Add(-time.Minute)), jwtExpiring(time.Now().Add(time.Hour))
	for name, tc := range map[string]struct {
		kept    string // "-" after a restart
		status  int    // of the identity service; 0 without one
		answer  string
		actor   string
		outcome string
	}{
		"kept credentials still good": {live, 500, `{}`, live, "SUCCEEDED"},
		"expired":                     {expired, 200, `{"access_token":"fresh"}`, "Bearer fresh", "SUCCEEDED"},
		"restarted":                   {"-", 200, `{"access_token":"fresh"}`, "Bearer fresh", "SUCCEEDED"},
		"account disabled":            {expired, 403, `{"message":"disabled"}`, "", "FAILED"},
		"identity service down":       {expired, 502, `{}`, "", "WAITING_FOR_REQUESTER"},
		"other identity provider":     {expired, 0, ``, "", "WAITING_FOR_REQUESTER"},
	} {
		t.Run(name, func(t *testing.T) {
			rt, call, id, actors, _ := checkpointRun(t, "finance")
			ctx := tenant.WithOrg(t.Context(), "default")
			iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var asked map[string]string
				_ = json.NewDecoder(r.Body).Decode(&asked)
				run, err := rt.Workflows.GetWorkflowRun(ctx, id)
				if err != nil {
					t.Error(err)
					return
				}
				decided, _ := run.NodeStates["check"].Output.(map[string]any)
				if asked["kind"] != auth.ApprovalOfWorkflow || asked["approvalId"] != id || run.Status != "WAITING_APPROVAL" || decided["decision"] != "APPROVE" || decided["reviewedBy"] != "carol" {
					t.Errorf("asked for %v while the stored run is %s with %v", asked, run.Status, decided)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer iam.Close()
			rt.RequesterTokens = &auth.RequesterTokens{HTTP: iam.Client()}
			if tc.status != 0 {
				rt.RequesterTokens.IAMURL, rt.RequesterTokens.ServiceToken = iam.URL, "service"
			}
			if bob := someone("bob", "finance"); tc.kept == "-" {
				rt.paused = nil
			} else {
				bob.RawAuthHeader = tc.kept
				rt.keepCaller(workflowCallerKey(id), bob)
			}

			status, out := call(someone("carol", "finance"), "POST", "/workflows/runs/"+id+"/resume", `{"decision":"APPROVE"}`)
			if status != 200 || out["status"] != tc.outcome {
				t.Fatalf("resume = %d %v, want %s", status, out, tc.outcome)
			}
			if got := strings.Join(*actors, ","); got != tc.actor {
				t.Errorf("the action ran as %q, want %q", got, tc.actor)
			}
			if tc.outcome == "SUCCEEDED" {
				return
			}
			step, _ := out["nodeStates"].(map[string]any)["exec"].(map[string]any)
			msg, _ := out["errorMessage"].(string)
			if !strings.Contains(msg, "bob") || step["status"] != tc.outcome {
				t.Errorf("message = %q and step %v, want them to say who the run waits for", msg, step)
			}
			again := "/retry-step"
			if tc.outcome == "WAITING_FOR_REQUESTER" {
				again = "/continue"
				if out["finishedAt"] != nil || step["attempts"] != 0.0 {
					t.Errorf("a waiting run is finished at %v after %v attempts", out["finishedAt"], step["attempts"])
				}
				for who, want := range map[string]int{"bob": 1, "carol": 0} {
					_, list := call(someone(who, "finance"), "GET", "/workflows/runs?mine=true&status=WAITING_FOR_REQUESTER", "")
					if runs, _ := list["runs"].([]any); len(runs) != want {
						t.Errorf("%d runs wait for %s, want %d", len(runs), who, want)
					}
				}
				if status, _ := call(someone("carol", "finance"), "POST", "/workflows/runs/"+id+again, ""); status != 403 || len(*actors) != 0 {
					t.Errorf("the approver continues: %d, want 403", status)
				}
			}
			// Coming back, bob continues with credentials of their own.
			if status, out := call(someone("bob"), "POST", "/workflows/runs/"+id+again, `{}`); status != 200 || out["status"] != "SUCCEEDED" {
				t.Errorf("%s = %d %v", again, status, out)
			}
			if status, out := call(someone("bob"), "POST", "/workflows/runs/"+id+"/continue", ""); status != 200 || out["status"] != "SUCCEEDED" {
				t.Errorf("continuing once more = %d %v, want the finished run", status, out)
			}
			if got := strings.Join(*actors, ","); got != "bob" {
				t.Errorf("the action ran as %q, want bob once", got)
			}
		})
	}
}

// waitingRun is a checkpointRun of bob that carol has approved and that waits for bob.
func waitingRun(t *testing.T) (rt *Runtime, call func(Caller, string, string, string) (int, map[string]any), runID string, actors *[]string) {
	t.Helper()
	rt, call, id, actors, _ := checkpointRun(t, "finance")
	rt.RequesterTokens, rt.paused = &auth.RequesterTokens{}, nil
	if _, out := call(someone("carol", "finance"), "POST", "/workflows/runs/"+id+"/resume", `{"decision":"APPROVE"}`); out["status"] != "WAITING_FOR_REQUESTER" {
		t.Fatalf("run = %v, want it to wait for bob", out)
	}
	return rt, call, id, actors
}

func TestWaitingWorkflowGoesOnOnce(t *testing.T) {
	_, call, id, actors := waitingRun(t)
	var wg sync.WaitGroup
	for range 5 { // pages that bob has open
		wg.Go(func() {
			if status, out := call(someone("bob"), "POST", "/workflows/runs/"+id+"/continue", ""); status != 200 {
				t.Errorf("continue = %d %v", status, out)
			}
		})
	}
	wg.Wait()
	if len(*actors) != 1 {
		t.Errorf("the approved action ran %d times, want once", len(*actors))
	}
}

func TestWaitingWorkflowEndsWhenItsDefinitionChanged(t *testing.T) {
	rt, call, id, actors := waitingRun(t)
	ctx := tenant.WithOrg(t.Context(), "default")
	def, err := rt.Workflows.GetWorkflowDef(ctx, "release")
	if err != nil {
		t.Fatal(err)
	}
	def.Nodes = slices.Clone(def.Nodes)
	def.Nodes[2].Config.ActionType = "somethingElse"
	if _, err := rt.Workflows.UpsertWorkflowDef(ctx, *def); err != nil {
		t.Fatal(err)
	}
	status, out := call(someone("bob"), "POST", "/workflows/runs/"+id+"/continue", "")
	if msg, _ := out["errorMessage"].(string); status != 200 || out["status"] != "FAILED" || !strings.Contains(msg, "definition changed") || len(*actors) != 0 {
		t.Errorf("continue = %d %v, actions %v; want the run to fail", status, out, *actors)
	}
}

// A run that an agent started for a person goes on as that agent, not with all the rights of the person.
func TestApprovedWorkflowsOfAnAgentStayItsOwn(t *testing.T) {
	rt, _, id, _, _ := checkpointRun(t, "finance")
	ctx := tenant.WithOrg(t.Context(), "default")
	def, err := rt.Workflows.GetWorkflowDef(ctx, "release")
	if err != nil {
		t.Fatal(err)
	}
	helper := Caller{ID: "agent:helper", OrgID: "default", Kind: auth.KindAgent, OnBehalfOf: "bob"}
	run, err := rt.StartWorkflowRun(ctx, helper, def, map[string]any{"amount": 1}, "")
	if err != nil || run.TriggeredBy != "bob" || run.StartedVia != "agent:helper" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	if got := run.starter(ctx); got.ID != helper.ID || got.OnBehalfOf != "bob" || got.Kind != auth.KindAgent {
		t.Errorf("the run goes on as %+v, want %+v", got, helper)
	}
	own, err := rt.Workflows.GetWorkflowRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := own.starter(ctx); got.ID != "bob" || got.OnBehalfOf != "" {
		t.Errorf("a run of bob goes on as %+v", got)
	}
}
