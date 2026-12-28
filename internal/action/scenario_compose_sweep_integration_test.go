//go:build integration

package action

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func TestScenarioComposeAndSweepPGStrictRLSIntegration(t *testing.T) {
	ownerPool, rlsPool := openStrictRLSPool(t)
	ctx := context.Background()
	ont := buildComposeSweepOntology(t)

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := ownerPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}

	orgID := "org-whatif-int"
	ctxOrg := tenant.WithOrg(ctx, orgID)
	store := objstore.New(rlsPool)
	if err := tenant.WithTx(ctxOrg, rlsPool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctxOrg, tx, ont, []objstore.Edit{
			{
				Op:  objstore.OpCreate,
				Ref: objstore.ObjectRef{Type: "DispatchPlan", PK: "P-100"},
				Changes: map[string]any{
					"planId": "P-100", "status": "DRAFT", "cost": 180.0, "throughput": 120.0, "owner": "seed",
				},
			},
		})
		return err
	}); err != nil {
		t.Fatalf("seed DispatchPlan: %v", err)
	}
	t.Cleanup(func() {
		_ = tenant.WithTx(ctxOrg, ownerPool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(ctxOrg, `DELETE FROM edits.approval_decision WHERE org_id = $1`, orgID)
			_, _ = tx.Exec(ctxOrg, `DELETE FROM edits.approval_request WHERE org_id = $1`, orgID)
			_, _ = tx.Exec(ctxOrg, `DELETE FROM edits.scenario WHERE org_id = $1`, orgID)
			_, _ = tx.Exec(ctxOrg, `DELETE FROM `+ont.ObjectTypes["DispatchPlan"].TableName+` WHERE _org_id = $1`, orgID)
			return nil
		})
	})

	pgScenarios := &objstore.PGScenarioStore{DB: rlsPool}
	pgApprovals := &PGApprovalStore{DB: rlsPool}
	pgCommitter := NewPGCommitter(rlsPool, store)
	eng := &Engine{
		Ontologies:     fakeOnt{o: ont},
		Objects:        store,
		Authz:          fakeAuthz{},
		Committer:      pgCommitter,
		Scenarios:      pgScenarios,
		Approvals:      pgApprovals,
		ApproverGroups: []string{"finance_approvers"},
	}

	alice := Actor{ID: "alice", OrgID: orgID, Kind: ActorUser, Groups: []string{"ops", "finance_approvers"}}
	bob := Actor{ID: "bob", OrgID: orgID, Kind: ActorUser, Groups: []string{"ops", "finance_approvers"}}
	charlie := Actor{ID: "charlie", OrgID: orgID, Kind: ActorUser, Groups: []string{"ops", "finance_approvers"}}
	diana := Actor{ID: "diana", OrgID: orgID, Kind: ActorUser, Groups: []string{"finance_approvers"}}

	// 1. Ephemeral parameter sweep on PG writes ZERO rows to edits.scenario!
	swRes, err := eng.SweepScenarioParameters(ctxOrg, "whatif", alice, ScenarioSweepRequest{
		ActionType:      "tunePlan",
		FixedParameters: map[string]any{"plan": "P-100"},
		GridParameters: []ScenarioSweepAxis{
			{Parameter: "cost", Values: []any{100.0, 200.0, 450.0}},
			{Parameter: "throughput", Values: []any{150.0, 220.0}},
		},
		Objectives: []ScenarioSweepObjective{
			{MetricID: "DispatchPlan.cost.sum", Direction: "minimize"},
			{MetricID: "DispatchPlan.throughput.sum", Direction: "maximize"},
		},
	})
	if err != nil {
		t.Fatalf("PG ephemeral sweep: %v", err)
	}
	if !swRes.Ephemeral || swRes.TotalVariants != 6 || swRes.ValidVariants != 4 {
		t.Fatalf("unexpected PG sweep summary: %+v", swRes)
	}
	var rowCount int
	if err := tenant.WithTx(ctxOrg, rlsPool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctxOrg, `SELECT count(*) FROM edits.scenario WHERE org_id = $1`, orgID).Scan(&rowCount)
	}); err != nil {
		t.Fatal(err)
	}
	if rowCount != 0 {
		t.Fatalf("ephemeral sweep polluted edits.scenario with %d rows", rowCount)
	}

	// 2. Materialize Pareto winner, create second scenario, compose with conflict resolution, and verify PG-persisted provenance + four-eyes approval!
	scA, err := eng.MaterializeScenarioSweep(ctxOrg, "whatif", alice, MaterializeScenarioSweepRequest{
		Name:       "Alpha Winner",
		Visibility: objstore.ScenarioVisibilityOrg,
		ActionType: "setCost",
		Parameters: map[string]any{"plan": "P-100", "cost": 110.0},
	})
	if err != nil {
		t.Fatalf("MaterializeScenarioSweep: %v", err)
	}
	scBMeta, err := eng.CreateScenario(ctxOrg, bob, CreateScenarioRequest{Name: "Beta Plan", Visibility: objstore.ScenarioVisibilityOrg})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctxOrg, ApplyRequest{
		ActionType: "setCost", ScenarioID: scBMeta.ScenarioID, Actor: bob,
		Parameters: map[string]any{"plan": "P-100", "cost": 90.0},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctxOrg, ApplyRequest{
		ActionType: "setOwnerAndThroughput", ScenarioID: scBMeta.ScenarioID, Actor: bob,
		Parameters: map[string]any{"plan": "P-100", "owner": "beta_ops", "throughput": 260.0},
	}); err != nil {
		t.Fatal(err)
	}

	comp, err := eng.ComposeScenarios(ctxOrg, "whatif", charlie, ComposeScenariosRequest{
		Name: "Composed PG Plan",
		Sources: []ComposeScenarioSource{
			{ScenarioID: scA.ScenarioID},
			{ScenarioID: scBMeta.ScenarioID},
		},
		ConflictResolutions: []ComposeConflictResolution{
			{ObjectType: "DispatchPlan", PK: "P-100", Property: "cost", WinnerScenarioID: scBMeta.ScenarioID},
		},
	})
	if err != nil {
		t.Fatalf("ComposeScenarios PG: %v", err)
	}
	// Reload from PostgreSQL to verify __provenance round-trips cleanly with zero schema migration.
	reloaded, err := eng.GetScenarioDetail(ctxOrg, "whatif", comp.Scenario.ScenarioID, charlie)
	if err != nil {
		t.Fatalf("GetScenarioDetail reloaded: %v", err)
	}
	if len(reloaded.Steps) != 3 || reloaded.Steps[0].SourceScenarioID != scA.ScenarioID || reloaded.Steps[1].SourceScenarioID != scBMeta.ScenarioID {
		t.Fatalf("expected persisted sourceScenarioId provenance after PG reload, got %+v", reloaded.Steps)
	}

	// Commit triggers approval; charlie, alice, and bob are ALL blocked from self-approving; diana succeeds and baseline updates!
	commitRes, err := eng.CommitScenario(ctxOrg, "whatif", reloaded.ScenarioID, charlie)
	if err != nil {
		t.Fatalf("CommitScenario PG: %v", err)
	}
	if commitRes.Commit == nil || commitRes.Commit.Status != StatusPendingApproval {
		t.Fatalf("expected PENDING_APPROVAL, got %+v", commitRes)
	}
	for _, blocked := range []Actor{charlie, alice, bob} {
		_, err := eng.DecideApproval(ctxOrg, "whatif", commitRes.Commit.ApprovalID, blocked, "APPROVE", "self")
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden {
			t.Fatalf("expected 403 no-self-approve for %s, got %v", blocked.ID, err)
		}
	}
	if _, err := eng.DecideApproval(ctxOrg, "whatif", commitRes.Commit.ApprovalID, diana, "APPROVE", "approved"); err != nil {
		t.Fatalf("independent approver diana failed: %v", err)
	}
	live, err := store.GetMany(ctxOrg, ont, []objstore.ObjectRef{{Type: "DispatchPlan", PK: "P-100"}})
	if err != nil {
		t.Fatal(err)
	}
	p100 := live[objstore.ObjectRef{Type: "DispatchPlan", PK: "P-100"}]
	if p100 == nil || p100.Props["cost"] != 90.0 || p100.Props["owner"] != "beta_ops" || p100.Props["throughput"] != 260.0 {
		t.Fatalf("expected committed composed baseline values, got %+v", p100)
	}
}
