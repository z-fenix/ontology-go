package agent

import (
	"context"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestAuditorsDoNotCancelWorkflows(t *testing.T) {
	for _, tc := range []struct {
		who  Caller
		want bool
	}{
		{someone("ann", "auditors"), false}, {someone("mallory"), false},
		{someone("bob"), true}, {someone("carol", "finance"), true}, {someone("root", "sys_admin"), true},
		{someone("bob", "auditors"), true}, // audits, but started it
	} {
		_, call, id, _, _ := checkpointRun(t, "finance")
		status, out := call(tc.who, "POST", "/workflows/runs/"+id+"/cancel", "")
		_, run := call(someone("root", "sys_admin"), "GET", "/workflows/runs/"+id, "")
		if cancelled := run["status"] == "CANCELLED"; (status == http.StatusOK) != tc.want || cancelled != tc.want {
			t.Errorf("%s cancels: %d %v, the run is %v", tc.who.ID, status, out, run["status"])
		}
	}
}

type oneTrace struct {
	TraceStore
	trace ExecutionTrace
}

func (s oneTrace) GetTrace(context.Context, string, string) (*TraceDetail, error) {
	return &TraceDetail{Trace: s.trace}, nil
}

func TestAuditorsDoNotReplayExecutions(t *testing.T) {
	rt, _ := agentAPI(t, RuntimeConfig{})
	rt.Traces = oneTrace{trace: ExecutionTrace{ID: "tr-1", Ontology: "mro", ActorID: "bob"}}
	for _, tc := range []struct {
		who  Caller
		read bool
		code string // why the replay is refused; the mode is invalid, which is checked next
	}{
		{someone("ann", "auditors"), true, "AUDITOR_READ_ONLY"},
		{someone("mallory"), false, "TRACE_ACCESS_DENIED"},
		{someone("bob"), true, "INVALID_PROVIDER_MODE"},
		{someone("root", "sys_admin", "auditors"), true, "INVALID_PROVIDER_MODE"},
	} {
		if _, err := rt.GetOntologyTrace(t.Context(), tc.who, "mro", "tr-1"); (err == nil) != tc.read {
			t.Errorf("%s reads the execution: %v", tc.who.ID, err)
		}
		_, err := rt.ReplayOntologyTrace(t.Context(), tc.who, "mro", "tr-1", TraceReplayRequest{ProviderMode: "none"})
		if le, _ := err.(*LogicError); le == nil || le.Code != tc.code {
			t.Errorf("%s replays the execution: %v, want %s", tc.who.ID, err, tc.code)
		}
	}
}

func TestAuditorsDoNotVerifyMemories(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{})
	for _, tc := range []struct {
		who  Caller
		want int
	}{
		{someone("ann", "auditors"), http.StatusForbidden}, {someone("sue", "approvers"), http.StatusOK},
	} {
		m, err := rt.DomainGov.UpsertDomainMemory(tenant.WithOrg(t.Context(), "default"), DomainMemory{Ontology: "mro", Title: "x", Content: "x", CreatedBy: "bob", VerificationStatus: MemoryStatusProposed}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if status, out := call(tc.who, "POST", "/domain-memory/"+m.ID+"/verify", `{"status":"VERIFIED"}`); status != tc.want {
			t.Errorf("%s verifies a memory: %d %v, want %d", tc.who.ID, status, out, tc.want)
		}
	}
}

func TestAutonomousRunsAreListedForWhoTriggeredThem(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{})
	ctx := tenant.WithOrg(t.Context(), "default")
	for i, by := range []string{"bob", "carol", "automate:nightly", "carol", "carol"} { // more of others than the limit
		if _, err := rt.DomainGov.SaveAutonomousRun(ctx, AutonomousRun{ID: string(rune('a' + i)), OrgID: "default", Ontology: "mro", AutomationName: "x", Status: "SUCCEEDED", TriggeredBy: by}); err != nil {
			t.Fatal(err)
		}
	}
	agentOfBob := Caller{ID: "agent:planner", OrgID: "default", Kind: "AGENT", OnBehalfOf: "bob"}
	for _, tc := range []struct {
		who     Caller
		runs    int
		ownOnly bool
	}{
		{someone("bob"), 1, true}, {agentOfBob, 1, true}, {someone("mallory", "approvers"), 0, true},
		{someone("ann", "auditors"), 2, false}, {someone("root", "sys_admin"), 2, false},
	} {
		status, out := call(tc.who, "GET", "/autonomous/runs?ontology=mro&limit=2", "")
		runs, _ := out["runs"].([]any)
		if status != http.StatusOK || len(runs) != tc.runs || out["ownOnly"] != tc.ownOnly {
			t.Errorf("%s gets %d runs, ownOnly %v (%d); want %d and %v", tc.who.ID, len(runs), out["ownOnly"], status, tc.runs, tc.ownOnly)
		}
	}
}
