//go:build integration

package agent

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/tenant"
)

// Requires ONTO_TEST_DSN with migrations applied (make dev-up).
func TestIntegrationApprovalListingVisibility(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `TRUNCATE agent.session, agent.approval, agent.domain_memory CASCADE`); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(NewPGStore(pool), nil, nil, RuntimeConfig{})
	pendingApproval(t, rt, "gated", "bob", "approvers")
	pendingApproval(t, rt, "private", "bob", "")
	pendingApproval(t, rt, "marked", "bob", "approvers")
	sess, err := rt.Store.GetSession(ctx, "ags-marked")
	if err != nil {
		t.Fatal(err)
	}
	sess.Markings = []string{"COMPARTMENT:FINANCE"}
	if err := rt.Store.UpdateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		who  *ApprovalViewer
		want []string
	}{
		{"everything", nil, []string{"apr-gated", "apr-marked", "apr-private"}},
		{"stranger", &ApprovalViewer{IDs: []string{"mallory"}}, nil},
		{"requester", &ApprovalViewer{IDs: []string{"bob"}}, []string{"apr-gated", "apr-private"}},
		{"role", &ApprovalViewer{IDs: []string{"sue"}, Groups: []string{"approvers"}}, []string{"apr-gated"}},
		{"any role with marking", &ApprovalViewer{IDs: []string{"sam"}, AnyRole: true, Markings: []string{"COMPARTMENT:FINANCE"}}, []string{"apr-gated", "apr-marked"}},
		{"auditor", &ApprovalViewer{IDs: []string{"ann"}, All: true}, []string{"apr-gated", "apr-private"}},
	} {
		list, err := rt.Store.ListApprovals(ctx, ApprovalFilter{VisibleTo: tc.who})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, a := range list {
			got = append(got, a.ApprovalID)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	for id, callStatus := range map[string]string{"gated": "PENDING", "private": "SUCCEEDED"} {
		callID := "call-" + id
		if err := rt.Store.SaveToolCall(ctx, &ToolCallRecord{CallID: callID, SessionID: "ags-" + id, ToolName: "action_x", Decision: "PENDING_APPROVAL", Status: callStatus}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE agent.approval SET call_id = $1, status = 'APPROVED' WHERE approval_id = $2`, callID, "apr-"+id); err != nil {
			t.Fatal(err)
		}
	}
	for who, want := range map[string]int{"bob": 1, "sue": 0} {
		list, err := rt.Store.ListApprovals(ctx, ApprovalFilter{WaitingFor: who})
		if err != nil || len(list) != want || want == 1 && list[0].ApprovalID != "apr-gated" {
			t.Errorf("%d approvals wait for %s (%v), want %d", len(list), who, err, want)
		}
	}
	for _, tc := range []struct{ id, callStatus, want, wantError string }{
		{"apr-gated", "PENDING", waitingForRequester, ""},
		{"apr-gated", "FAILED", ExecutionFailed, "held for customs"},
		{"apr-private", "SUCCEEDED", ExecutionSucceeded, ""},
		{"apr-marked", "", "", ""}, // not decided
	} {
		if tc.callStatus == "FAILED" {
			if err := rt.Store.SaveToolCall(ctx, &ToolCallRecord{CallID: "call-gated", SessionID: "ags-gated", ToolName: "action_x", Decision: "APPROVED", Status: "FAILED", ResultSummary: tc.wantError}); err != nil {
				t.Fatal(err)
			}
		}
		if a, err := rt.Store.GetApproval(ctx, tc.id); err != nil || a.ExecutionStatus != tc.want || a.ExecutionError != tc.wantError {
			t.Errorf("%s with a %q call = %+v, %v, want %q %q", tc.id, tc.callStatus, a, err, tc.want, tc.wantError)
		}
	}

	m, err := rt.DomainGov.UpsertDomainMemory(ctx, DomainMemory{Ontology: "mro", Title: "t", Content: "c", CreatedBy: "bob"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rt.DomainGov.GetDomainMemory(ctx, m.ID); err != nil || got.CreatedBy != "bob" {
		t.Errorf("memory = %+v, %v", got, err)
	}
	other := tenant.WithOrg(ctx, "acme")
	if _, err := rt.DomainGov.GetDomainMemory(other, m.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another organization reads the memory: %v", err)
	}
	if _, err := rt.DomainGov.UpsertDomainMemory(other, DomainMemory{ID: m.ID, Ontology: "mro", Title: "x", Content: "x"}, nil); err == nil {
		t.Error("another organization overwrote the memory")
	}
}

func TestIntegrationMemorySearchComparesVectorsOfOneEmbedder(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `TRUNCATE agent.domain_memory`); err != nil {
		t.Fatal(err)
	}
	store := NewPGDomainGovernanceStore(pool)
	same := make([]float32, media.DefaultEmbeddingDim)
	same[0] = 1
	save := func(id, title, mode string, vec []float32) {
		t.Helper()
		if _, err := store.UpsertDomainMemory(ctx, DomainMemory{ID: id, Ontology: "mro", Title: title, Content: "c", EmbeddingMode: mode, CreatedBy: "bob"}, vec); err != nil {
			t.Fatal(err)
		}
	}
	find := func(query string, vec QueryVector) (titles []string) {
		t.Helper()
		hits, err := store.SearchDomainMemories(ctx, "mro", query, vec, "", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			titles = append(titles, h.Title)
		}
		slices.Sort(titles)
		return titles
	}
	save("m1", "embedded", "live", same)
	save("m2", "hashed", "deterministic", same)
	save("m3", "no vector", "live", nil)
	live := QueryVector{Values: same, Mode: "live"}
	if got := find("anything", live); !slices.Equal(got, []string{"embedded"}) {
		t.Errorf("by meaning: %v, want only embedded", got)
	}
	if got := find("hashed", live); !slices.Equal(got, []string{"embedded", "hashed"}) {
		t.Errorf("by meaning or word: %v", got)
	}
	if got := find("no vector", QueryVector{}); !slices.Equal(got, []string{"no vector"}) {
		t.Errorf("by word alone: %v", got)
	}
	// A memory saved again without a vector loses the one of its former text.
	save("m1", "embedded", "live", nil)
	if got := find("anything", live); len(got) != 0 {
		t.Errorf("after saving without a vector: %v, want nothing", got)
	}
}

func TestIntegrationWaitingWorkflowRunIsClaimedOnce(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := NewPGWorkflowStore(pool)
	def, err := store.UpsertWorkflowDef(ctx, WorkflowDef{Ontology: "mro", APIName: "waitingRuns", DisplayName: "Waiting runs"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DeleteWorkflowDef(ctx, def.ID) })
	for id, who := range map[string]string{"wfrun-bob": "bob", "wfrun-ann": "ann"} {
		if _, err := store.CreateWorkflowRun(ctx, WorkflowRun{ID: id, WorkflowID: def.ID, Ontology: "mro", Status: waitingForRequester, TriggeredBy: who}); err != nil {
			t.Fatal(err)
		}
	}
	mine := WorkflowRunFilter{Ontology: "mro", Status: waitingForRequester, TriggeredBy: "bob"}
	if runs, err := store.ListWorkflowRuns(ctx, mine, 0); err != nil || len(runs) != 1 || runs[0].ID != "wfrun-bob" {
		t.Fatalf("runs waiting for bob = %+v, %v", runs, err)
	}
	if claimed, err := store.ClaimWorkflowRun(tenant.WithOrg(ctx, "org_other"), "wfrun-bob", waitingForRequester); err != nil || claimed {
		t.Errorf("another organization claimed the run: %v, %v", claimed, err)
	}
	for i, want := range []bool{true, false} {
		if claimed, err := store.ClaimWorkflowRun(ctx, "wfrun-bob", waitingForRequester); err != nil || claimed != want {
			t.Errorf("claim %d = %v, %v, want %v", i+1, claimed, err, want)
		}
	}
	if run, err := store.GetWorkflowRun(ctx, "wfrun-bob"); err != nil || run.Status != "RUNNING" {
		t.Errorf("claimed run = %+v, %v", run, err)
	}
}

func TestIntegrationListsOfOneSandboxAndOneTrigger(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `TRUNCATE agent.session, agent.approval, agent.autonomous_run CASCADE`); err != nil {
		t.Fatal(err)
	}
	rt := NewRuntime(NewPGStore(pool), nil, nil, RuntimeConfig{})
	sess := &Session{SessionID: "ags-1", Ontology: "mro", ActorID: "bob", Surface: SurfaceWebConsole, ToolDomain: DomainBusiness, PermissionMode: ModeDefault, Status: SessionWaitingApproval}
	if err := rt.Store.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	for id, sandbox := range map[string]string{"apr-1": "scn-1", "apr-2": "scn-2", "apr-3": "scn-1", "apr-4": ""} {
		if err := rt.Store.CreateApproval(ctx, &Approval{ApprovalID: id, SessionID: "ags-1", Ontology: "mro", RequesterID: "bob", Kind: ApprovalScenarioPromote,
			Payload: map[string]any{"scenarioId": sandbox, "actionName": "x", "stepRid": id}, Status: ApprovalPending}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rt.Store.DecideApproval(ctx, "apr-3", ApprovalRejected, "sue", ""); err != nil {
		t.Fatal(err)
	}
	list, err := rt.Store.ListApprovals(ctx, ApprovalFilter{Ontology: "mro", ScenarioID: "scn-1", Status: ApprovalRejected})
	if err != nil || len(list) != 1 || list[0].stagedStep() != "apr-3" {
		t.Errorf("rejected in scn-1: %v, %v, want only apr-3", list, err)
	}

	for id, by := range map[string]string{"r1": "bob", "r2": "carol", "r3": "automate:nightly"} {
		if _, err := rt.DomainGov.SaveAutonomousRun(ctx, AutonomousRun{ID: id, OrgID: "default", Ontology: "mro", AutomationName: "x", TriggerKind: "MANUAL", GuardrailMode: "READ_ONLY", Status: "SUCCEEDED", TriggeredBy: by}); err != nil {
			t.Fatal(err)
		}
	}
	for want, by := range map[int][]string{3: nil, 1: {"agent:planner", "bob"}, 0: {}} {
		if runs, err := rt.DomainGov.ListAutonomousRuns(ctx, "mro", "", by, 10); err != nil || len(runs) != want {
			t.Errorf("%d runs triggered by %v, %v; want %d", len(runs), by, err, want)
		}
	}
}
