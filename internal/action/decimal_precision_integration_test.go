//go:build integration

package action

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
)

// Every way an action can reach the database, including those that keep its parameters or edits as JSON for a while,
// stores the decimals and long integers that were submitted.
func TestIntegrationStoredActionsKeepEveryDigit(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ont := compileMoneyOntology(t)
	ont.APIName = fmt.Sprintf("money_%d", time.Now().UnixNano())
	ddl, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+ont.ObjectTypes["Account"].TableName+" CASCADE")
	})

	now := time.Now().UTC()
	store, committer := objstore.New(pool), (*PGCommitter)(nil)
	committer = NewPGCommitter(pool, store)
	eng := &Engine{Ontologies: staticOntForSched{ont: ont}, Objects: store, Authz: authz.AllowAll{}, Committer: committer,
		Approvals: &PGApprovalStore{DB: pool}, ScheduledActions: &PGScheduledActionStore{DB: pool},
		Scenarios: &objstore.PGScenarioStore{DB: pool}, Now: func() time.Time { return now }}
	alice, eve := member("alice"), member("eve", "approvers")

	apply := func(t *testing.T, action string, params map[string]any, change ...func(*ApplyRequest)) *ApplyResult {
		t.Helper()
		req := ApplyRequest{ActionType: action, Actor: alice, Mode: ModeApply, Parameters: params}
		for _, c := range change {
			c(&req)
		}
		res, err := eng.Apply(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return res
	}
	open := func(t *testing.T, id string) {
		t.Helper()
		apply(t, "openAccount", map[string]any{"id": id, "amount": json.Number(hugeAmount), "units": json.Number(largeCount)})
	}
	wantBalance := func(t *testing.T, id, want string) {
		t.Helper()
		o, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "Account", PK: id})
		if err != nil {
			t.Fatal(err)
		}
		wantDecimal(t, o.Props["balance"], want)
		if got := fmt.Sprint(o.Props["units"]); got != largeCount {
			t.Errorf("units = %s, want %s", got, largeCount)
		}
	}

	t.Run("direct", func(t *testing.T) {
		open(t, "direct")
		wantBalance(t, "direct", hugeAmount)
	})
	t.Run("approval", func(t *testing.T) {
		open(t, "approval")
		res := apply(t, "setBalanceApproved", map[string]any{"account": "approval", "amount": json.Number(largeAmount)})
		if _, err := eng.DecideApproval(ctx, ont.APIName, res.ApprovalID, eve, "APPROVE", ""); err != nil {
			t.Fatal(err)
		}
		wantBalance(t, "approval", largeAmount)
	})
	t.Run("scheduled", func(t *testing.T) {
		open(t, "scheduled")
		at := now.Add(time.Hour)
		apply(t, "setBalance", map[string]any{"account": "scheduled", "amount": json.Number(largeAmount)}, func(r *ApplyRequest) { r.ScheduledAt = &at })
		worker := &ScheduledActionWorker{Engine: eng, Ontology: ont.APIName, Now: func() time.Time { return now.Add(2 * time.Hour) },
			Requester: PresentRequester(&auth.RequesterTokens{Unverified: true})}
		if n, err := worker.ProcessDueOnce(ctx); err != nil || n != 1 {
			t.Fatalf("processed %d actions: %v", n, err)
		}
		wantBalance(t, "scheduled", largeAmount)
	})
	t.Run("scenario", func(t *testing.T) {
		open(t, "scenario")
		sc, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "what if"})
		if err != nil {
			t.Fatal(err)
		}
		inScenario := func(r *ApplyRequest) { r.ScenarioID = sc.ScenarioID }
		apply(t, "setBalance", map[string]any{"account": "scenario", "amount": json.Number(largeAmount)}, inScenario)
		// The second step reads what the first one left in the scenario.
		apply(t, "withdraw", map[string]any{"account": "scenario", "amount": json.Number("0.01")}, inScenario, func(r *ApplyRequest) {
			ont.ActionTypes["withdraw"].SubmissionCriteria[0].Expr = "amount <= account.balance"
		})
		if _, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, alice); err != nil {
			t.Fatal(err)
		}
		wantBalance(t, "scenario", "99999999999999.98")
	})
	t.Run("parameter sweep", func(t *testing.T) {
		open(t, "sweep")
		swept, err := eng.SweepScenarioParameters(ctx, ont.APIName, alice, ScenarioSweepRequest{ActionType: "setBalance",
			FixedParameters: map[string]any{"account": "sweep"},
			GridParameters:  []ScenarioSweepAxis{{Parameter: "amount", Values: []any{json.Number(largeAmount), json.Number("1.00")}}}})
		if err != nil {
			t.Fatal(err)
		}
		if swept.ValidVariants != 2 {
			t.Fatalf("variants = %+v", swept.Variants)
		}
		sc, err := eng.MaterializeScenarioSweep(ctx, ont.APIName, alice, MaterializeScenarioSweepRequest{Name: "chosen",
			ActionType: "setBalance", Parameters: swept.Variants[0].Parameters})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, alice); err != nil {
			t.Fatal(err)
		}
		wantBalance(t, "sweep", largeAmount)
	})
	t.Run("undo", func(t *testing.T) {
		open(t, "undo")
		changed := apply(t, "setBalance", map[string]any{"account": "undo", "amount": json.Number("1.00")})
		if _, err := eng.Undo(ctx, committer, UndoRequest{ActionRID: changed.ActionRID, Actor: alice}); err != nil {
			t.Fatal(err)
		}
		wantBalance(t, "undo", hugeAmount)
		closed := apply(t, "closeAccount", map[string]any{"account": "undo"})
		if _, err := eng.Undo(ctx, committer, UndoRequest{ActionRID: closed.ActionRID, Actor: alice}); err != nil {
			t.Fatal(err)
		}
		wantBalance(t, "undo", hugeAmount)
	})
	t.Run("audit record", func(t *testing.T) {
		res := apply(t, "openAccount", map[string]any{"id": "audit", "amount": json.Number(hugeAmount), "units": json.Number(largeCount)})
		edits, err := committer.ListEdits(ctx, res.ActionRID)
		if err != nil || len(edits) != 1 {
			t.Fatalf("edits = %+v, %v", edits, err)
		}
		wantDecimal(t, edits[0].Changes["balance"], hugeAmount)
		if got := fmt.Sprint(edits[0].Changes["units"]); got != largeCount {
			t.Errorf("units = %s, want %s", got, largeCount)
		}
	})
	t.Run("point in time", func(t *testing.T) {
		open(t, "history")
		past, err := store.ReconstructObjectsAt(ctx, ont, "Account", time.Now().Add(time.Second), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range past {
			if o.Ref.PK != "history" {
				continue
			}
			wantDecimal(t, o.Props["balance"], hugeAmount)
			if got := fmt.Sprint(o.Props["units"]); got != largeCount {
				t.Errorf("units = %s, want %s", got, largeCount)
			}
			return
		}
		t.Error("the account is missing")
	})
	t.Run("write-back plan", func(t *testing.T) {
		rid := newActionRID()
		if err := committer.Reserve(ctx, &CommitInput{Ontology: ont, ActionRID: rid, ActionType: "setBalance", Actor: alice, Result: &ApplyResult{},
			Edits: []objstore.Edit{{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Account", PK: "direct"},
				Changes: map[string]any{"balance": json.Number(hugeAmount), "units": json.Number(largeCount)}}}}); err != nil {
			t.Fatal(err)
		}
		plan, err := committer.LoadPlan(ctx, rid)
		if err != nil {
			t.Fatal(err)
		}
		wantDecimal(t, plan.Edits[0].Changes["balance"], hugeAmount)
		if got := fmt.Sprint(plan.Edits[0].Changes["units"]); got != largeCount {
			t.Errorf("units = %s, want %s", got, largeCount)
		}
	})
}
