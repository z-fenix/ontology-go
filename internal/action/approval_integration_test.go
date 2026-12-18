//go:build integration

package action

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// The approval request, what each vote stands for and the scenario's need for approval survive a round trip
// through PostgreSQL, and the approved scenario reaches the baseline as one commit.
func TestIntegrationScenarioCommitApproval(t *testing.T) {
	ctx, pool, e, store := integrationEngine(t)
	if _, err := pool.Exec(ctx, `TRUNCATE edits.approval_decision, edits.approval_request, edits.scenario CASCADE`); err != nil {
		t.Fatal(err)
	}
	e.Scenarios = &objstore.PGScenarioStore{DB: pool}
	e.Approvals = &PGApprovalStore{DB: pool}
	ont := loadOntology(t)
	ont.ActionTypes["assignLocal"].Approval = &spec.ActionApproval{Stages: []spec.ApprovalStage{
		{Name: "sign_off", Mode: "ALL", RequiredApprovals: 1, ApproverGroups: []string{"finance", "safety"}}}}
	e.Ontologies = fakeOnt{ont}

	requester := member("bob")
	requester.RawAuthHeader = "Bearer secret-token"
	sc, err := e.CreateScenario(ctx, requester, CreateScenarioRequest{Name: "overhaul"})
	if err != nil {
		t.Fatal(err)
	}
	req := assign("WO-1")
	req.Actor, req.ScenarioID = requester, sc.ScenarioID
	if res, err := e.Apply(ctx, req); err != nil || res.Status != StatusScenarioApplied {
		t.Fatalf("stage: %+v, %v", res, err)
	}
	rec, err := e.Scenarios.GetScenario(ctx, "mro", sc.ScenarioID)
	if err != nil || len(rec.Actions) != 1 || rec.Actions[0].RequiresApproval == nil || !*rec.Actions[0].RequiresApproval {
		t.Fatalf("stored step = %+v, %v, want it to need approval", rec, err)
	}

	res, err := e.CommitScenario(ctx, "mro", sc.ScenarioID, requester)
	if err != nil || res.Commit.Status != StatusPendingApproval {
		t.Fatalf("commit: %+v, %v", res, err)
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT actor::text FROM edits.approval_request WHERE id=$1`, res.Commit.ApprovalID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if got := approveAll(t, e, res.Commit.ApprovalID, member("carol", "finance", "safety"), member("dave", "finance")); got != "PENDING_APPROVAL APPLIED" {
		t.Errorf("states = %s", got)
	}
	o, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"})
	if err != nil || o.Props["status"] != "IN_PROGRESS" {
		t.Errorf("work order = %+v, %v", o, err)
	}
	if rec, _ = e.Scenarios.GetScenario(ctx, "mro", sc.ScenarioID); rec.Meta.Status != objstore.ScenarioCommitted || rec.Meta.ApprovedBy != "dave" {
		t.Errorf("scenario = %+v", rec.Meta)
	}
	if strings.Contains(stored, "secret-token") {
		t.Errorf("stored actor keeps the bearer token: %s", stored)
	}
}
