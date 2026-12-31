//go:build integration

package action

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

func TestIntegrationScenarioAtomicSavepointInvariantsWritebackSagaAndCollaborativeCartRLS(t *testing.T) {
	ownerPool, rlsPool := openStrictRLSPool(t)
	ctx := context.Background()

	var (
		mu         sync.Mutex
		calls      []string
		failSecond bool
	)
	wbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.Path)
		shouldFail := failSecond && r.URL.Path == "/wb2"
		mu.Unlock()
		if shouldFail {
			http.Error(w, "permanent reject", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer wbSrv.Close()

	ont := testBatchSagaOntology(t, "ops_batch_it", wbSrv.URL+"/wb1", wbSrv.URL+"/wb1-comp", wbSrv.URL+"/wb2")

	// Create materialized tables for the integration test ontology.
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := ownerPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("apply DDL: %v\n%s", err, stmt)
		}
	}
	_, _ = ownerPool.Exec(ctx, `
INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT DO NOTHING;
INSERT INTO iam.organization (id, name, display_name) VALUES ('org-cart-b', 'org-cart-b', 'Org Cart B') ON CONFLICT DO NOTHING;
GRANT USAGE ON SCHEMA obj TO onto_tenant_rls;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA obj TO onto_tenant_rls;`)
	t.Cleanup(func() {
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.workshop_action_cart WHERE ontology = 'ops_batch_it'`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.object_writeback_status WHERE ontology = 'ops_batch_it'`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.scenario WHERE ontology = 'ops_batch_it'`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.side_effect_run WHERE action_rid IN (SELECT action_rid FROM edits.action_run WHERE ontology = 'ops_batch_it')`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.object_edit WHERE ontology = 'ops_batch_it'`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.action_run WHERE ontology = 'ops_batch_it'`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM edits.outbox WHERE ontology = 'ops_batch_it'`)
		_, _ = ownerPool.Exec(ctx, `DELETE FROM iam.organization WHERE id = 'org-cart-b'`)
	})

	store := objstore.New(rlsPool)
	comm := NewPGCommitter(rlsPool, store)
	scStore := &objstore.PGScenarioStore{DB: rlsPool}
	cartStore := &PGWorkshopCartStore{Pool: rlsPool}
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    store,
		Authz:      authz.AllowAll{},
		Committer:  comm,
		Scenarios:  scStore,
		Webhooks:   webhook.NewExecutor(nil, []string{"127.0.0.1", "localhost"}),
	}

	orgCtx := tenant.WithOrg(ctx, "default")
	actor := Actor{ID: "alice", OrgID: "default", Kind: ActorUser}

	// 1. CoW Scenario SAVEPOINT rollback: valid step 1 + invalid step 2 must leave 0 actions/overlays in PG.
	sc, err := eng.CreateScenario(orgCtx, actor, CreateScenarioRequest{Name: "PG Savepoint Test"})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	_, err = eng.ApplyBatchAtomic(orgCtx, []ApplyRequest{
		{ActionType: "createOrder", StepID: "ord", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"orderId": "PG-ORD-ROLLBACK", "title": "Must Rollback"}},
		{ActionType: "addLine", StepID: "ln", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"lineId": "PG-LN-ROLLBACK", "orderId": "{{$batch.ord}}"}},
	})
	if err == nil {
		t.Fatalf("expected error on invalid step 2")
	}
	rec, err := scStore.GetScenario(orgCtx, ont.APIName, sc.ScenarioID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Actions) != 0 || len(rec.Overlay.Objects["Order"]) != 0 {
		t.Fatalf("PG savepoint rollback failed: actions=%d overlays=%+v", len(rec.Actions), rec.Overlay.Objects)
	}

	// 2. Stage Order only -> SQL-pushed HC006 invariant blocks CommitScenario with 422 SCENARIO_INVARIANT_VIOLATED.
	_, err = eng.ApplyBatchAtomic(orgCtx, []ApplyRequest{
		{ActionType: "createOrder", StepID: "ord", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"orderId": "PG-ORD-1", "title": "PG Order"}},
	})
	if err != nil {
		t.Fatalf("stage PG-ORD-1: %v", err)
	}
	invRes, err := eng.ValidateScenarioInvariants(orgCtx, ont.APIName, sc.ScenarioID, actor)
	if err != nil || invRes.Valid || invRes.CriticalViolations != 1 {
		t.Fatalf("expected SQL-pushed critical violation, got res=%+v err=%v", invRes, err)
	}
	_, err = eng.CommitScenario(orgCtx, ont.APIName, sc.ScenarioID, actor)
	if ae := apperr.As(err); err == nil || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "SCENARIO_INVARIANT_VIOLATED" {
		t.Fatalf("expected 422 SCENARIO_INVARIANT_VIOLATED on PG commit, got %v", err)
	}
	// Stage line item -> invariant passes and CommitScenario commits cleanly to PG obj.*.
	_, err = eng.ApplyBatchAtomic(orgCtx, []ApplyRequest{
		{ActionType: "addLine", StepID: "ln", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"lineId": "PG-LN-1", "orderId": "PG-ORD-1", "sku": "SKU-PG"}},
	})
	if err != nil {
		t.Fatalf("stage PG-LN-1: %v", err)
	}
	if _, err := eng.CommitScenario(orgCtx, ont.APIName, sc.ScenarioID, actor); err != nil {
		t.Fatalf("CommitScenario after adding line: %v", err)
	}

	// 3. Atomic batch WRITEBACK outbox saga + reverse compensation verified in PG edits.side_effect_run & edits.object_writeback_status.
	failSecond = true
	calls = nil
	resWB, err := eng.ApplyBatchAtomic(orgCtx, []ApplyRequest{
		{ActionType: "createOrderWB", StepID: "ord", Actor: actor, Parameters: map[string]any{"orderId": "PG-WB-1", "title": "PG Saga Order"}},
		{ActionType: "addLineWB", StepID: "ln", Actor: actor, Parameters: map[string]any{"lineId": "PG-WB-LN-1", "orderId": "{{$batch.ord}}", "sku": "SKU-WB"}},
	})
	if err != nil {
		t.Fatalf("ApplyBatchAtomic with WRITEBACK: %v", err)
	}
	if got := strings.Join(calls, ","); got != "/wb1,/wb2,/wb1-comp" {
		t.Fatalf("expected [/wb1,/wb2,/wb1-comp], got [%s]", got)
	}
	var ordWBStatus, lnWBStatus string
	if err := ownerPool.QueryRow(ctx, `SELECT status FROM edits.object_writeback_status WHERE org_id='default' AND ontology='ops_batch_it' AND object_type='Order' AND pk='PG-WB-1' AND sink_name='webhook:erpCreateOrder'`).Scan(&ordWBStatus); err != nil {
		t.Fatalf("query order writeback status: %v", err)
	}
	if err := ownerPool.QueryRow(ctx, `SELECT status FROM edits.object_writeback_status WHERE org_id='default' AND ontology='ops_batch_it' AND object_type='OrderLine' AND pk='PG-WB-LN-1' AND sink_name='webhook:erpCreateLine'`).Scan(&lnWBStatus); err != nil {
		t.Fatalf("query line writeback status: %v", err)
	}
	if ordWBStatus != "COMPENSATED" || lnWBStatus != "FAILED" {
		t.Fatalf("expected Order=COMPENSATED and OrderLine=FAILED, got %q and %q", ordWBStatus, lnWBStatus)
	}
	steps, err := comm.LoadBatchWritebacks(orgCtx, resWB[0].BatchID)
	if err != nil || len(steps) != 2 || steps[0].Status != "COMPENSATED" || steps[0].CompensationStatus != "SUCCEEDED" || steps[1].Status != "FAILED" {
		t.Fatalf("unexpected PG batch writeback rows: %+v err=%v", steps, err)
	}

	// 4. PGWorkshopCartStore strict RLS isolation & optimistic version lock.
	saved, _, err := cartStore.UpsertCart(orgCtx, WorkshopActionCart{
		Ontology:      "ops_batch_it",
		Branch:        "main",
		AppAPIName:    "opsApp",
		OwnerID:       "alice",
		Collaborators: []string{"bob"},
		Items:         []WorkshopCartItem{{ID: "c1", ActionType: "createOrder", Parameters: map[string]any{"orderId": "X", "title": "Y"}}},
	}, nil)
	if err != nil || saved.Version != 1 {
		t.Fatalf("UpsertCart v1: saved=%+v err=%v", saved, err)
	}
	// Another org under strict RLS must NOT see Alice's cart.
	orgBCtx := tenant.WithOrg(ctx, "org-cart-b")
	if _, gerr := cartStore.GetCartByID(orgBCtx, "ops_batch_it", "main", "opsApp", saved.ID); gerr != ErrCartNotFound {
		t.Fatalf("expected ErrCartNotFound across org RLS boundary, got %v", gerr)
	}
	// Stale expectedVersion must return ErrCartVersionConflict.
	v0 := int64(99)
	if _, _, cerr := cartStore.UpsertCart(orgCtx, *saved, &v0); cerr != ErrCartVersionConflict {
		t.Fatalf("expected ErrCartVersionConflict, got %v", cerr)
	}
}
