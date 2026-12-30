//go:build integration

package writeback

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

func TestIntegrationWritebackDriftReconciliationStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(admin.Close)

	const roleName = "onto_wb_reconcile_it"
	pool := tenanttest.ServicePool(t, admin, roleName, "obj", "edits", "oms", "obj_history")
	if _, err := admin.Exec(ctx, fmt.Sprintf(`GRANT onto_tenant_rls TO %s`, roleName)); err != nil {
		t.Fatalf("grant onto_tenant_rls: %v", err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ('org_wb_a', 'org_wb_a', 'WB A'), ('org_wb_b', 'org_wb_b', 'WB B') ON CONFLICT (id) DO UPDATE SET status = 'ACTIVE'`); err != nil {
		t.Fatalf("seed orgs: %v", err)
	}

	// Mock external REST system: ORD-1 drifted (CLOSED vs OPEN), ORD-2 missing (404).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/orders/ORD-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ORD-1", "status": "CLOSED"})
		case "/v1/orders/ORD-2":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	const ontName = "wb_reconcile_it"
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(fmt.Sprintf(`
ontology:
  apiName: %s
  displayName: Writeback Reconcile IT
  connectors:
    erp_rest:
      kind: rest
      baseUrl: "%s"
`, ontName, srv.URL))},
		"objects.yaml": {Data: []byte(`
objectType:
  apiName: Order
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
`)},
		"writeback.yaml": {Data: []byte(`
writebackSinks:
  - apiName: erpOrders
    objectType: Order
    connector: erp_rest
    endpoint: /v1/orders
    method: POST
    reconcile:
      endpoint: /v1/orders/{pk}
      method: GET
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile ontology: %v", cd)
	}
	ont.Version = 1

	stmts, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("objstore GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			t.Fatalf("apply DDL %s: %v", stmt, err)
		}
	}
	for _, ot := range ont.ObjectTypes {
		if _, err := admin.Exec(ctx, fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE %s TO %s`, ot.TableName, roleName)); err != nil {
			t.Fatalf("grant table %s: %v", ot.TableName, err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), fmt.Sprintf(`DELETE FROM edits.writeback_drift_report WHERE ontology = '%s'`, ontName))
		for _, ot := range ont.ObjectTypes {
			_, _ = admin.Exec(context.Background(), fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, ot.TableName))
		}
		_, _ = admin.Exec(context.Background(), `DELETE FROM iam.organization WHERE id IN ('org_wb_a', 'org_wb_b')`)
	})

	store := objstore.New(pool)
	ctxA := tenant.WithOrg(ctx, "org_wb_a")
	ctxB := tenant.WithOrg(ctx, "org_wb_b")

	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctxA, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Order", PK: "ORD-1"}, Changes: map[string]any{"status": "OPEN"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Order", PK: "ORD-2"}, Changes: map[string]any{"status": "OPEN"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed orgA orders: %v", err)
	}

	eng := NewEngine(pool, secrets.NewEgressStore(pool, "127.0.0.1", "localhost"), nil)
	report, err := eng.Reconcile(ctxA, ont, "erpOrders", ReconcileOptions{TriggeredBy: "alice"})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if report.Status != "DRIFT_DETECTED" || report.CheckedCount != 2 || report.DriftedCount != 1 || report.MissingExternalCount != 1 {
		t.Fatalf("unexpected drift report: %+v", report)
	}

	orgAReports, err := eng.ListDriftReports(ctxA, ontName, "erpOrders", 10)
	if err != nil {
		t.Fatalf("ListDriftReports orgA: %v", err)
	}
	if len(orgAReports) != 1 || orgAReports[0].ID != report.ID {
		t.Fatalf("expected 1 persisted drift report for orgA, got %+v", orgAReports)
	}

	// Cross-tenant RLS isolation check under FORCE ROW LEVEL SECURITY.
	orgBReports, err := eng.ListDriftReports(ctxB, ontName, "", 10)
	if err != nil {
		t.Fatalf("ListDriftReports orgB: %v", err)
	}
	if len(orgBReports) != 0 {
		t.Fatalf("RLS violation: org_wb_b saw %d drift reports from org_wb_a", len(orgBReports))
	}
}
