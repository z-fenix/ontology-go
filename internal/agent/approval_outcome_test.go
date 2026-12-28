package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/tenant"
)

// inboxOf lists what a person was told about a resource, the latest first. rt has to have inboxes.
func inboxOf(t *testing.T, rt *Runtime, person, resourceID string) []notify.InboxItem {
	t.Helper()
	items, _, err := rt.Notify.Store.ListInbox(tenant.WithOrg(context.Background(), "default"), person, notify.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(items, func(it notify.InboxItem) bool { return it.ResourceID != resourceID })
}

// toolCallOf records the tool call that a pendingApproval was requested for.
func toolCallOf(t *testing.T, rt *Runtime, id string) {
	t.Helper()
	if err := rt.Store.SaveToolCall(t.Context(), &ToolCallRecord{SessionID: "ags-" + id, ToolName: "action_x", Status: "PENDING"}); err != nil {
		t.Fatal(err)
	}
}

func TestRequestersAreToldWhatCameOfTheirApproval(t *testing.T) {
	const secret = "shipment SHP-1 is held for customs"
	for name, tc := range map[string]struct {
		approve   bool
		answer    string // of the action service
		status    int
		tokens    *auth.RequesterTokens
		title     string
		severity  string
		execution string
		reason    string
	}{
		"carried out":       {true, `{"status":"COMMITTED"}`, 200, &auth.RequesterTokens{Unverified: true}, "APPROVED", notify.SeverityInfo, "SUCCEEDED", ""},
		"failed":            {true, `{"errorCode":"STALE_OBJECT","message":"` + secret + `"}`, 409, &auth.RequesterTokens{Unverified: true}, "已批准，但执行失败", notify.SeverityWarning, "FAILED", secret},
		"waits for them":    {true, ``, 200, &auth.RequesterTokens{}, "已批准，等您继续执行", notify.SeverityUrgent, "WAITING_FOR_REQUESTER", ""},
		"needs another one": {true, `{"status":"PENDING_APPROVAL","approvalId":"apr_9"}`, 202, &auth.RequesterTokens{Unverified: true}, "APPROVED", notify.SeverityInfo, "SUCCEEDED", ""},
		"rejected":          {false, ``, 200, &auth.RequesterTokens{Unverified: true}, "REJECTED", notify.SeverityWarning, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer backend.Close()
			rt, call := agentAPI(t, RuntimeConfig{ActionURL: backend.URL, QueryURL: backend.URL, HTTPClient: backend.Client()})
			rt.RequesterTokens = tc.tokens
			inboxes(t, rt)
			pendingApproval(t, rt, "x", "bob", "approvers")
			toolCallOf(t, rt, "x")
			note := ""
			if !tc.approve {
				note = "rejected in review"
			}
			if _, _, err := rt.DecideApproval(t.Context(), someone("sue", "approvers"), "apr-x", tc.approve, note, false); err != nil {
				t.Fatal(err)
			}

			told := inboxOf(t, rt, "bob", "apr-x")
			if len(told) != 1 || !strings.Contains(told[0].Title, tc.title) || told[0].Severity != tc.severity {
				t.Fatalf("bob was told %+v, want one message with %q", told, tc.title)
			}
			if strings.Contains(told[0].Body, secret) {
				t.Errorf("the notification repeats what the action service answered: %s", told[0].Body)
			}
			if waits := strings.Contains(told[0].Body, "全部审批通过后才会生效"); waits != (name == "needs another one") {
				t.Errorf("body = %q", told[0].Body)
			}
			_, out := call(someone("bob"), "GET", "/approvals?ontology=mro", "")
			listed := out["approvals"].([]any)[0].(map[string]any)
			if got, _ := listed["executionStatus"].(string); got != tc.execution {
				t.Errorf("executionStatus = %q, want %q", got, tc.execution)
			}
			if got, _ := listed["executionError"].(string); !strings.Contains(got, tc.reason) || (tc.reason == "") != (got == "") {
				t.Errorf("executionError = %q, want %q", got, tc.reason)
			}
		})
	}
}

// A scenario that could not be committed stays open for its author, and the agent does not go on in it.
func TestScenarioStaysOpenWhenItsCommitFails(t *testing.T) {
	var calls []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"errorCode":"STALE_OBJECT","message":"changed"}`))
	}))
	defer backend.Close()
	rt, _ := agentAPI(t, RuntimeConfig{ActionURL: backend.URL, QueryURL: backend.URL, HTTPClient: backend.Client()})
	sess := &Session{SessionID: "ags-1", Ontology: "mro", ActorID: "bob", ActiveScenarioID: "scn-1"}
	ctx := tenant.WithOrg(t.Context(), "default")
	if err := rt.Store.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	out := rt.carryOut(ctx, sess, &Approval{ApprovalID: "apr-1", Kind: ApprovalScenarioPromote, Payload: map[string]any{"scenarioId": "scn-1"}}, someone("bob"))
	if !out.failed || !slices.Equal(calls, []string{"POST commit"}) {
		t.Errorf("outcome %+v after %v, want a failed commit and nothing else", out, calls)
	}
	if got, err := rt.Store.GetSession(ctx, "ags-1"); err != nil || got.ActiveScenarioID != "" {
		t.Errorf("the session goes on in scenario %q, %v", got.ActiveScenarioID, err)
	}
}

func TestStartersAreToldWhenTheirApprovedWorkflowStops(t *testing.T) {
	for name, tc := range map[string]struct {
		tokens   *auth.RequesterTokens
		fail     bool
		status   string
		title    string
		severity string
	}{
		"waits for them": {&auth.RequesterTokens{}, false, waitingForRequester, "工作流等您继续执行", notify.SeverityUrgent},
		"failed":         {&auth.RequesterTokens{Unverified: true}, true, "FAILED", "工作流在审批后执行失败", notify.SeverityWarning},
		"finished":       {&auth.RequesterTokens{Unverified: true}, false, "SUCCEEDED", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			rt, call, id, _, fail := checkpointRun(t, "finance")
			inboxes(t, rt)
			rt.RequesterTokens, rt.paused, *fail = tc.tokens, nil, tc.fail
			if status, out := call(someone("carol", "finance"), "POST", "/workflows/runs/"+id+"/resume", `{"decision":"APPROVE"}`); status != 200 || out["status"] != tc.status {
				t.Fatalf("resume = %d %v, want %s", status, out, tc.status)
			}
			told := inboxOf(t, rt, "bob", id)
			decided := slices.ContainsFunc(told, func(it notify.InboxItem) bool { return strings.Contains(it.Title, "APPROVE") })
			told = slices.DeleteFunc(told, func(it notify.InboxItem) bool { return strings.Contains(it.Title, "APPROVE") })
			if !decided {
				t.Error("bob was not told of the decision")
			}
			if tc.title == "" {
				if len(told) != 0 {
					t.Errorf("bob was also told %+v", told)
				}
				return
			}
			if len(told) != 1 || !strings.Contains(told[0].Title, tc.title) || told[0].Severity != tc.severity {
				t.Errorf("bob was told %+v, want %q", told, tc.title)
			}
			if got := inboxOf(t, rt, "carol", id); len(got) != 0 {
				t.Errorf("the approver was told %+v", got)
			}
		})
	}
}

func TestStartersSeeTheFailureOfAnUnapprovedWorkflowThemselves(t *testing.T) {
	rt, _ := agentAPI(t, RuntimeConfig{})
	inboxes(t, rt)
	rt.notifyWorkflowStopped(t.Context(), &WorkflowRun{ID: "run-1", TriggeredBy: "bob", Status: "FAILED"})
	rt.notifyWorkflowStopped(t.Context(), &WorkflowRun{ID: "run-1", TriggeredBy: "bob", ResumedBy: "bob", Status: "FAILED"})
	if told := inboxOf(t, rt, "bob", "run-1"); len(told) != 0 {
		t.Errorf("bob, who watched the run fail, was told %+v", told)
	}
}

// slowWorker is Temporal with a worker that acts on a signal a moment after it was sent.
type slowWorker struct {
	WorkflowDispatcher
	act func(runID string)
}

func (d slowWorker) signalled(workflowID string) error {
	time.AfterFunc(150*time.Millisecond, func() { d.act(strings.TrimPrefix(workflowID, "agent-wf:")) })
	return nil
}

func (d slowWorker) SignalApproval(_ context.Context, workflowID, _ string, _ ApprovalSignalPayload) error {
	return d.signalled(workflowID)
}

func (d slowWorker) SignalContinue(_ context.Context, workflowID, _ string, _ ContinueSignalPayload) error {
	return d.signalled(workflowID)
}

func (d slowWorker) SignalRetryStep(_ context.Context, workflowID, _ string, _ RetryStepSignalPayload) error {
	return d.signalled(workflowID)
}

func TestSignalledWorkflowsAnswerWithTheirNewState(t *testing.T) {
	for name, tc := range map[string]struct {
		before, path, body string
		who                Caller
	}{
		"after an approval":          {"WAITING_APPROVAL", "/resume", `{"decision":"APPROVE"}`, someone("carol", "finance")},
		"after the requester's word": {waitingForRequester, "/continue", ``, someone("bob")},
		"after a retry":              {"FAILED", "/retry-step", `{}`, someone("bob")},
	} {
		t.Run(name, func(t *testing.T) {
			rt, call, id, _, _ := checkpointRun(t, "finance")
			ctx := tenant.WithOrg(context.Background(), "default")
			set := func(status, step string) {
				if _, err := rt.Workflows.ModifyWorkflowRun(ctx, id, func(run *WorkflowRun) error {
					run.Status, run.ExecutionEngine, run.TemporalWorkflowID = status, "TEMPORAL", "agent-wf:"+id
					st := run.NodeStates["exec"]
					st.Status = step
					run.NodeStates["exec"] = st
					return nil
				}); err != nil {
					t.Error(err)
				}
			}
			if tc.before != "WAITING_APPROVAL" {
				set(tc.before, tc.before)
			} else {
				set(tc.before, "PENDING")
			}
			rt.WorkflowRunner = slowWorker{act: func(string) {
				set("RUNNING", "RUNNING")
				time.Sleep(150 * time.Millisecond)
				set("SUCCEEDED", "SUCCEEDED")
			}}
			if status, out := call(tc.who, "POST", "/workflows/runs/"+id+tc.path, tc.body); status != 200 || out["status"] != "SUCCEEDED" {
				t.Errorf("%s = %d %v, want the state after the worker acted", tc.path, status, out)
			}
		})
	}
}

// The worker reports the same as the engine inside the service: that a run waits, and that it goes on again.
func TestWorkersReportThatARunWaitsAndGoesOn(t *testing.T) {
	rt, _, id, actors := waitingRun(t)
	inboxes(t, rt)
	ctx := tenant.WithOrg(t.Context(), "default")
	if out, err := rt.ExecuteWorkflowNodeActivity(ctx, id, "exec"); err != nil || !out.WaitingForRequester {
		t.Fatalf("step = %+v, %v, want it to wait for bob", out, err)
	}
	if told := inboxOf(t, rt, "bob", id); len(told) != 1 || told[0].Severity != notify.SeverityUrgent {
		t.Errorf("bob was told %+v, want one urgent message", told)
	}
	back := someone("bob")
	back.RawAuthHeader = jwtExpiring(time.Now().Add(time.Hour))
	rt.keepCaller(workflowCallerKey(id), back)
	carryOut(t, ctx, rt, id, "exec")
	run, err := rt.Workflows.GetWorkflowRun(ctx, id)
	if err != nil || run.Status != "RUNNING" || run.ErrorMessage != "" || len(*actors) != 1 {
		t.Errorf("run = %+v, %v after %d actions, want it to go on", run, err, len(*actors))
	}
}
