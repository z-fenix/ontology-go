package objstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileLinkedFieldTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: sc_linked\n  displayName: SC Linked\n")},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    primaryKey: supplierId
    titleProperty: name
    properties:
      supplierId: { type: string, required: true }
      name: { type: string, required: true }
      country: { type: string }
      tier: { type: integer }
      secretMargin: { type: double, sensitivity: RESTRICTED }
  - apiName: Region
    primaryKey: regionId
    titleProperty: label
    properties:
      regionId: { type: string, required: true }
      label: { type: string, required: true }
  - apiName: Order
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      supplierId: { type: string }
      amount: { type: double }
      status: { type: string }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: orderSupplier
    from: { objectType: Order, apiName: supplier, cardinality: ONE }
    to: { objectType: Supplier, apiName: orders, cardinality: MANY }
    foreignKey: { on: Order, property: supplierId }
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
	return ont
}

func TestLinkedFieldSQLGenerationAndSecurityOnClause(t *testing.T) {
	ont := compileLinkedFieldTestOntology(t)

	// 1. Aggregate groupBy 1-hop single-valued FK emits LEFT JOIN with target visibility + markings inside ON.
	ctx := WithCallerMarkings(context.Background(), []string{"REGION:APAC"})
	vis := VisMap{"Supplier": {PKs: []string{"SUP-1"}}}
	sql, _, groups, _, _, err := compileAggregateSQL(ctx, ont, "Order", AggQuery{
		GroupBy: []string{"supplier.country"},
		Metrics: []Metric{{Op: "sum", Field: "amount"}},
		Vis:     vis,
	}, nil)
	if err != nil {
		t.Fatalf("compileAggregateSQL linked groupBy: %v", err)
	}
	if !strings.Contains(sql, "LEFT JOIN ") || !strings.Contains(sql, `cardinality(`) || !strings.Contains(sql, `ORGANIZATION:%`) || !strings.Contains(sql, `"_pk" = ANY(`) {
		t.Fatalf("expected LEFT JOIN with dual-mode markings & OpenFGA visibility inside ON clause, got SQL:\n%s", sql)
	}
	if len(groups) != 1 || groups[0].key != "supplier.country" {
		t.Fatalf("expected group key supplier.country, got %+v", groups)
	}

	// 2. Search orderBy 1-hop single-valued FK emits LEFT JOIN and ORDER BY joined column.
	searchSQL, _, _, err := compileSearchSQL(ctx, ont, "Order", SearchQuery{
		OrderBy: []OrderBy{{Field: "supplier.tier", Direction: "desc"}},
		Vis:     vis,
	}, KeyRange{}, 11, nil)
	if err != nil {
		t.Fatalf("compileSearchSQL linked orderBy: %v", err)
	}
	if !strings.Contains(searchSQL, "LEFT JOIN ") || !strings.Contains(searchSQL, "ORDER BY") {
		t.Fatalf("expected LEFT JOIN + ORDER BY in search SQL:\n%s", searchSQL)
	}

	// 3. ObjectSetAggregate supports 1-hop single-valued FK groupBy.
	osSQL, _, osGroups, _, _, err := compileObjectSetAggregateSQL(ctx, ont, ObjectSetAggQuery{
		Set:     &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "Order"}},
		GroupBy: []string{"supplier.country"},
		Metrics: []Metric{{Op: "count"}},
		Vis:     vis,
	}, nil)
	if err != nil {
		t.Fatalf("compileObjectSetAggregateSQL linked groupBy: %v", err)
	}
	if !strings.Contains(osSQL, "LEFT JOIN ") || len(osGroups) != 1 || osGroups[0].key != "supplier.country" {
		t.Fatalf("unexpected ObjectSetAggregate SQL:\n%s", osSQL)
	}

	// 4. QueryFields records target (Supplier, secretMargin) for field-level permission checks.
	fields, err := QueryFields(ont, "Order", nil, []string{"supplier.secretMargin"})
	if err != nil {
		t.Fatalf("QueryFields: %v", err)
	}
	foundTargetField := false
	for _, f := range fields {
		if f.Type == "Supplier" && f.Field == "secretMargin" {
			foundTargetField = true
		}
	}
	if !foundTargetField {
		t.Fatalf("expected QueryFields to include Supplier.secretMargin, got %+v", fields)
	}
}

func TestLinkedFieldRejectsMultiValuedAndMultiHop(t *testing.T) {
	ont := compileLinkedFieldTestOntology(t)

	// Multi-valued 1:N (Supplier.orders.amount) must fail with ErrInvalidLinkedField.
	if _, _, _, _, _, err := CompileAggregateSQL(ont, "Supplier", AggQuery{GroupBy: []string{"orders.status"}}); !errors.Is(err, ErrInvalidLinkedField) {
		t.Fatalf("expected ErrInvalidLinkedField for 1:N link, got %v", err)
	}
	// Multi-hop (Order.supplier.orders.status) must fail with ErrInvalidLinkedField.
	if _, _, _, _, _, err := CompileAggregateSQL(ont, "Order", AggQuery{GroupBy: []string{"supplier.orders.status"}}); !errors.Is(err, ErrInvalidLinkedField) {
		t.Fatalf("expected ErrInvalidLinkedField for 2-hop link, got %v", err)
	}
	// Unknown target property must fail with ErrInvalidLinkedField.
	if _, _, _, _, err := CompileSearchSQL(ont, "Order", SearchQuery{OrderBy: []OrderBy{{Field: "supplier.doesNotExist"}}}); !errors.Is(err, ErrInvalidLinkedField) {
		t.Fatalf("expected ErrInvalidLinkedField for unknown target prop, got %v", err)
	}
}
