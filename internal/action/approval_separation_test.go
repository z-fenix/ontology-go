package action

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func member(id string, groups ...string) Actor {
	return Actor{ID: id, OrgID: "default", Kind: ActorUser, Groups: groups}
}

func delegate(agent, user string, groups ...string) Actor {
	return Actor{ID: agent, OrgID: "default", Kind: ActorAgent, OnBehalfOf: user, Groups: groups}
}

func requestBudget(t *testing.T, eng *Engine, requester Actor) string {
	t.Helper()
	res, err := eng.Apply(context.Background(), ApplyRequest{ActionType: "updateBudget",
		Parameters: map[string]any{"wo": "WO-1", "cost": "85000.00"}, Actor: requester})
	if err != nil || res.Status != StatusPendingApproval {
		t.Fatalf("request: %+v, %v", res, err)
	}
	return res.ApprovalID
}

func TestRequesterNeverDecidesTheirOwnApproval(t *testing.T) {
	ctx := context.Background()
	for name, pair := range map[string][2]Actor{
		"approver group member":            {member("bob", "managers"), member("bob", "managers")},
		"platform administrator":           {member("root", "sys_admin"), member("root", "sys_admin")},
		"agent acting for the requester":   {member("bob", "managers"), delegate("agent-1", "bob", "managers")},
		"user behind the requesting agent": {delegate("agent-1", "bob", "managers"), member("bob", "managers")},
	} {
		eng, ms, _, _ := approvalTestFixture(t)
		id := requestBudget(t, eng, pair[0])
		for _, decision := range []string{"APPROVE", "REJECT"} {
			if _, err := eng.DecideApproval(ctx, "mro", id, pair[1], decision, ""); apperr.As(err).Code != "SELF_APPROVAL_FORBIDDEN" {
				t.Errorf("%s: %s: err = %v, want SELF_APPROVAL_FORBIDDEN", name, decision, err)
			}
		}
		if ar, _ := eng.GetApproval(ctx, "mro", id); ar.CurrentStage != 0 || len(ar.Decisions) != 0 {
			t.Errorf("%s: the request advanced: %+v", name, ar)
		}
		if ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Version != 1 {
			t.Errorf("%s: the action ran", name)
		}
	}
}

func TestOnePersonVotesOnceWhateverIdentityTheyUse(t *testing.T) {
	eng, _, _, _ := approvalTestFixture(t)
	ctx := context.Background()
	id := requestBudget(t, eng, member("bob"))
	if _, err := eng.DecideApproval(ctx, "mro", id, member("eve", "managers"), "APPROVE", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApproval(ctx, "mro", id, member("carol", "finance"), "APPROVE", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApproval(ctx, "mro", id, delegate("agent-7", "carol", "finance"), "APPROVE", ""); apperr.As(err).Code != "ALREADY_DECIDED" {
		t.Errorf("second vote of carol through an agent: err = %v, want ALREADY_DECIDED", err)
	}
}

// approveAll has every approver vote in turn and returns the request status after each vote.
func approveAll(t *testing.T, eng *Engine, id string, approvers ...Actor) string {
	t.Helper()
	var states []string
	for _, a := range approvers {
		res, err := eng.DecideApproval(context.Background(), "mro", id, a, "APPROVE", "")
		if err != nil {
			t.Fatalf("%s: %v", a.ID, err)
		}
		states = append(states, res.Request.Status)
	}
	return strings.Join(states, " ")
}

func TestApprovalModeAllNeedsEveryGroup(t *testing.T) {
	const pending, applied = StatusPendingApproval, ApprovalApplied
	stage := func(mode string, required int) []spec.ApprovalStage {
		return []spec.ApprovalStage{{Name: "sign_off", Mode: mode, RequiredApprovals: required, ApproverGroups: []string{"finance", "safety"}}}
	}
	for name, tc := range map[string]struct {
		stages    []spec.ApprovalStage
		approvers []Actor
		want      string
	}{
		"ANY: one approval is enough":          {stage("ANY", 1), []Actor{member("carol", "finance")}, applied},
		"ALL: both groups":                     {stage("ALL", 1), []Actor{member("carol", "finance"), member("sam", "safety")}, pending + " " + applied},
		"ALL: two of the same group":           {stage("ALL", 2), []Actor{member("carol", "finance"), member("dave", "finance"), member("sam", "safety")}, pending + " " + pending + " " + applied},
		"ALL: one person in both groups":       {stage("ALL", 1), []Actor{member("carol", "finance", "safety"), member("sam", "safety")}, pending + " " + applied},
		"ALL: votes are assigned to fit":       {stage("ALL", 1), []Actor{member("carol", "finance", "safety"), member("dave", "finance")}, pending + " " + applied},
		"ALL: an administrator stands in once": {stage("ALL", 1), []Actor{member("root", "sys_admin"), member("sam", "safety")}, pending + " " + applied},
	} {
		eng, _, _, _ := approvalTestFixture(t)
		ont, _ := eng.Ontologies.Active(context.Background())
		ont.ActionTypes["updateBudget"].Approval.Stages = tc.stages
		if got := approveAll(t, eng, requestBudget(t, eng, member("bob")), tc.approvers...); got != tc.want {
			t.Errorf("%s: states %q, want %q", name, got, tc.want)
		}
	}
}

func TestApprovalRequestsKeepNoCredentials(t *testing.T) {
	eng, _, store, _ := approvalTestFixture(t)
	requester := member("bob")
	requester.RawAuthHeader = "Bearer secret-token"
	id := requestBudget(t, eng, requester)
	ar, err := eng.GetApproval(context.Background(), "mro", id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ar)
	if strings.Contains(string(raw), "secret-token") || ar.Actor.RawAuthHeader != "" {
		t.Errorf("the requester's token is readable through the approval: %s", raw)
	}
	_ = store
}

// approvalScenario stages one over-budget change in a scenario of bob.
func approvalScenario(t *testing.T) (*Engine, *fakeObjects, string) {
	t.Helper()
	eng, ms, _, _ := approvalTestFixture(t)
	ctx := context.Background()
	eng.Scenarios = objstore.NewMemScenarioStore()
	eng.ApproverGroups = []string{"scenario_approvers"}
	sc, err := eng.CreateScenario(ctx, member("bob"), CreateScenarioRequest{Name: "overhaul"})
	if err != nil {
		t.Fatal(err)
	}
	for _, cost := range []string{"900.00", "85000.00"} {
		res, err := eng.Apply(ctx, ApplyRequest{ActionType: "updateBudget", ScenarioID: sc.ScenarioID,
			Parameters: map[string]any{"wo": "WO-1", "cost": cost}, Actor: member("bob")})
		if err != nil || res.Status != StatusScenarioApplied {
			t.Fatalf("stage %s: %+v, %v", cost, res, err)
		}
	}
	return eng, ms, sc.ScenarioID
}

func TestScenarioCommitWaitsForTheApprovalsOfItsActions(t *testing.T) {
	eng, ms, id := approvalScenario(t)
	ctx := context.Background()
	wo := ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}]

	// Whoever commits, the author included, opens one request instead of writing to the baseline.
	res, err := eng.CommitScenario(ctx, "mro", id, member("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Commit.Status != StatusPendingApproval || res.Commit.ApprovalID == "" || res.Scenario.Status != objstore.ScenarioPendingApproval || wo.Version != 1 {
		t.Fatalf("commit = %+v (scenario %s, work order v%d), want a pending approval", res.Commit, res.Scenario.Status, wo.Version)
	}
	again, err := eng.CommitScenario(ctx, "mro", id, member("sue", "scenario_approvers"))
	if err != nil || again.Commit.ApprovalID != res.Commit.ApprovalID {
		t.Errorf("second commit = %+v, %v, want the open request", again, err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{ActionType: "updateBudget", ScenarioID: id,
		Parameters: map[string]any{"wo": "WO-1", "cost": "999999.00"}, Actor: member("bob")}); apperr.As(err).Code != "SCENARIO_NOT_OPEN" {
		t.Errorf("staging while approvers decide: err = %v, want SCENARIO_NOT_OPEN", err)
	}

	ar, err := eng.GetApproval(ctx, "mro", res.Commit.ApprovalID)
	if err != nil || len(ar.Stages) != 2 {
		t.Fatalf("request = %+v, %v, want the two stages of updateBudget", ar, err)
	}
	if got := approveAll(t, eng, ar.ID, member("eve", "managers"), member("carol", "finance"), member("dave", "finance")); got != "PENDING_APPROVAL PENDING_APPROVAL APPLIED" {
		t.Errorf("states = %s", got)
	}
	if !strings.HasPrefix(fmt.Sprint(wo.Props["estimatedCost"]), "85000") || wo.Version != 2 {
		t.Errorf("work order after approval = %+v", wo)
	}
	if rec, _ := eng.Scenarios.GetScenario(ctx, "mro", id); rec.Meta.Status != objstore.ScenarioCommitted {
		t.Errorf("scenario is %s, want COMMITTED", rec.Meta.Status)
	}
}

func TestScenarioAuthorsCannotApproveItsCommit(t *testing.T) {
	eng, _, id := approvalScenario(t)
	ctx := context.Background()
	// Another approver commits bob's scenario: neither of them may approve it.
	res, err := eng.CommitScenario(ctx, "mro", id, member("sue", "scenario_approvers", "managers"))
	if err != nil || res.Commit.Status != StatusPendingApproval {
		t.Fatalf("commit = %+v, %v", res, err)
	}
	for _, a := range []Actor{member("sue", "managers"), member("bob", "managers"), delegate("agent-1", "bob", "managers")} {
		if _, err := eng.DecideApproval(ctx, "mro", res.Commit.ApprovalID, a, "APPROVE", ""); apperr.As(err).Code != "SELF_APPROVAL_FORBIDDEN" {
			t.Errorf("%s approves: err = %v, want SELF_APPROVAL_FORBIDDEN", a.ID, err)
		}
	}
}

func TestRejectedScenarioCommitReopensTheScenario(t *testing.T) {
	eng, ms, id := approvalScenario(t)
	ctx := context.Background()
	res, err := eng.CommitScenario(ctx, "mro", id, member("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApproval(ctx, "mro", res.Commit.ApprovalID, member("eve", "managers"), "REJECT", "too expensive"); err != nil {
		t.Fatal(err)
	}
	rec, _ := eng.Scenarios.GetScenario(ctx, "mro", id)
	if rec.Meta.Status != objstore.ScenarioOpen || ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Version != 1 {
		t.Errorf("scenario is %s after the rejection, want OPEN and nothing written", rec.Meta.Status)
	}
	if res, err = eng.CommitScenario(ctx, "mro", id, member("bob")); err != nil || res.Commit.Status != StatusPendingApproval {
		t.Errorf("committing again = %+v, %v, want a new request", res, err)
	}
}

// Steps staged before the need for approval was recorded, or adapted to a newer ontology, count as needing it.
func TestScenarioStepsWithUnknownApprovalNeedNeedIt(t *testing.T) {
	eng, _, _, _ := approvalTestFixture(t)
	ctx := context.Background()
	st := objstore.NewMemScenarioStore()
	eng.Scenarios = st
	sc, err := eng.CreateScenario(ctx, member("bob"), CreateScenarioRequest{})
	if err != nil {
		t.Fatal(err)
	}
	ref := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	if _, err := st.AppendScenarioAction(ctx, "mro", sc.ScenarioID, objstore.ScenarioActionEntry{ActionType: "updateBudget", ActorID: "bob",
		Parameters: map[string]any{"wo": "WO-1", "cost": "85000.00"}, Edits: []objstore.Edit{{Op: objstore.OpModify, Ref: ref, Changes: map[string]any{"estimatedCost": "85000.00"}}}},
		[]objstore.ScenarioObjectOverlay{{ObjectType: "WorkOrder", ObjectPK: "WO-1", BaseVersion: 1, SimVersion: 2, Op: objstore.OpModify, PropsDelta: map[string]any{"estimatedCost": "85000.00"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if res, err := eng.CommitScenario(ctx, "mro", sc.ScenarioID, member("bob")); err != nil || res.Commit.Status != StatusPendingApproval {
		t.Errorf("commit = %+v, %v, want a pending approval", res, err)
	}
}

func TestApprovalRequestsAreReadByTheirPeople(t *testing.T) {
	eng, _, _, _ := approvalTestFixture(t)
	id := requestBudget(t, eng, member("bob"))
	var who Actor
	srv := httptest.NewServer((&Handler{Engine: eng, Ontology: "mro", Identity: func(*http.Request) (Actor, error) { return who, nil }}).Routes())
	defer srv.Close()
	for _, tc := range []struct {
		who  Actor
		want bool
	}{
		{member("bob"), true}, {delegate("agent-1", "bob"), true}, {member("eve", "managers"), true}, {member("carol", "finance"), true},
		{member("ann", "auditors"), true}, {member("root", "sys_admin"), true}, {member("mallory", "operators"), false},
	} {
		who = tc.who
		for _, path := range []string{"", "/" + id} {
			resp, err := http.Get(srv.URL + "/api/v1/ontologies/mro/approvals" + path)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if got := strings.Contains(string(body), "85000"); got != tc.want {
				t.Errorf("%s reads approvals%s: %v (%d), want %v", tc.who.ID, path, got, resp.StatusCode, tc.want)
			}
		}
	}
}
