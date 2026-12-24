//go:build integration

package objstore

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationLinkedFieldGroupByOrderByAndVisibilityIsolation(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: linked_it\n  displayName: Linked IT\n")},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Vendor
    primaryKey: vendorId
    titleProperty: name
    properties:
      vendorId: { type: string, required: true }
      name: { type: string, required: true }
      country: { type: string }
      tier: { type: integer }
  - apiName: PurchaseOrder
    primaryKey: poId
    titleProperty: poId
    properties:
      poId: { type: string, required: true }
      vendorId: { type: string }
      amount: { type: double }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: poVendor
    from: { objectType: PurchaseOrder, apiName: vendor, cardinality: ONE }
    to: { objectType: Vendor, apiName: orders, cardinality: MANY }
    foreignKey: { on: PurchaseOrder, property: vendorId }
`)},
	}
	files, diags := spec.LoadFS(fsys, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile: %v", cdiags)
	}

	dropTables := func() {
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, ont.ObjectTypes["PurchaseOrder"].TableName))
		_, _ = pool.Exec(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, ont.ObjectTypes["Vendor"].TableName))
	}
	dropTables()
	t.Cleanup(dropTables)

	stmts, err := GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec DDL %s: %v", stmt, err)
		}
	}

	orgCtx := tenant.WithOrg(ctx, "linked_it_org")
	store := New(pool)

	if _, err := apply(orgCtx, pool, store, ont,
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "Vendor", PK: "V-CN"}, Changes: map[string]any{"vendorId": "V-CN", "name": "Shenzhen Chip", "country": "CN", "tier": 1}},
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "Vendor", PK: "V-DE"}, Changes: map[string]any{"vendorId": "V-DE", "name": "Munich Optics", "country": "DE", "tier": 2}},
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "PurchaseOrder", PK: "PO-1"}, Changes: map[string]any{"poId": "PO-1", "vendorId": "V-CN", "amount": 100.0}},
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "PurchaseOrder", PK: "PO-2"}, Changes: map[string]any{"poId": "PO-2", "vendorId": "V-CN", "amount": 150.0}},
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "PurchaseOrder", PK: "PO-3"}, Changes: map[string]any{"poId": "PO-3", "vendorId": "V-DE", "amount": 300.0}},
	); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// 1. Caller can see both vendors -> CN=250, DE=300.
	rows, _, err := store.Aggregate(orgCtx, ont, "PurchaseOrder", AggQuery{
		GroupBy: []string{"vendor.country"},
		Metrics: []Metric{{Op: "sum", Field: "amount"}},
	})
	if err != nil {
		t.Fatalf("Aggregate full visibility: %v", err)
	}
	byCountry := map[any]float64{}
	for _, r := range rows {
		byCountry[r.Group["vendor.country"]] = r.Metrics["sum_amount"].(float64)
	}
	if byCountry["CN"] != 250 || byCountry["DE"] != 300 {
		t.Fatalf("expected CN=250 DE=300, got %+v", byCountry)
	}

	// 2. Caller can ONLY see V-CN (V-DE restricted via OpenFGA VisMap):
	//    PO-3 MUST NOT be dropped or leak "DE" — it falls cleanly into the NULL bucket (300)!
	trimmedRows, _, err := store.Aggregate(orgCtx, ont, "PurchaseOrder", AggQuery{
		GroupBy: []string{"vendor.country"},
		Metrics: []Metric{{Op: "sum", Field: "amount"}},
		Vis:     VisMap{"Vendor": {PKs: []string{"V-CN"}}},
	})
	if err != nil {
		t.Fatalf("Aggregate restricted vendor visibility: %v", err)
	}
	trimmedByCountry := map[any]float64{}
	for _, r := range trimmedRows {
		trimmedByCountry[r.Group["vendor.country"]] = r.Metrics["sum_amount"].(float64)
	}
	if trimmedByCountry["CN"] != 250 || trimmedByCountry[nil] != 300 || len(trimmedByCountry) != 2 {
		t.Fatalf("expected CN=250 and NULL=300 with zero DE leakage, got %+v", trimmedByCountry)
	}

	// 3. OrderBy vendor.tier DESC puts PO-3 (tier 2) before PO-1/PO-2 (tier 1).
	sorted, _, err := store.Search(orgCtx, ont, "PurchaseOrder", SearchQuery{
		OrderBy: []OrderBy{{Field: "vendor.tier", Direction: "desc"}},
	})
	if err != nil {
		t.Fatalf("Search orderBy vendor.tier DESC: %v", err)
	}
	if len(sorted) != 3 || sorted[0].Ref.PK != "PO-3" {
		t.Fatalf("expected PO-3 first when ordered by vendor.tier DESC, got %+v", sorted)
	}

	// 4. ObjectSetAggregate carries 1-hop linked groupBy identically!
	osRows, _, err := store.ObjectSetAggregate(orgCtx, ont, ObjectSetAggQuery{
		Set:     &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "PurchaseOrder"}},
		GroupBy: []string{"vendor.country"},
		Metrics: []Metric{{Op: "count"}},
		Vis:     VisMap{"Vendor": {PKs: []string{"V-CN"}}},
	})
	if err != nil {
		t.Fatalf("ObjectSetAggregate linked groupBy: %v", err)
	}
	if len(osRows) != 2 {
		t.Fatalf("expected 2 buckets (CN and NULL), got %+v", osRows)
	}
}
