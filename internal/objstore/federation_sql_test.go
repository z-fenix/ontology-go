package objstore

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileFederationSQLFixture(t *testing.T) (*spec.CompiledOntology, *spec.CompiledOntology) {
	t.Helper()
	coreFiles, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: enterprise_core
  displayName: Enterprise Core
  exports:
    interfaceTypes: [CostBearing]
    objectTypes: [CostCenter]
`)},
		"interfaces.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: CostBearing
    properties:
      costCenterId: { type: string, required: true }
      amount: { type: double }
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    implements: [CostBearing]
    restrictedView:
      combine: ALL
      rules:
        - "region == actor.attributes.region"
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string }
      costCenterId: { type: string, required: true }
      amount: { type: double }
      rebateRate:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          rules:
            - "'finance_auditor' IN actor.groups"
`)},
	}, "")
	coreOnt, d2 := spec.Compile(coreFiles)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("core compile errors: %s", append(d1, d2...))
	}
	coreOnt.Version = 2

	opsFiles, d3 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: supply_ops
  displayName: Supply Ops
  imports:
    - alias: core
      ontology: enterprise_core
      minVersion: 1
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: id
    titleProperty: id
    implements: [core.CostBearing]
    properties:
      id: { type: string, required: true }
      costCenterId: { type: string, required: true }
      amount: { type: double }
      costCenterName:
        type: string
        derived:
          select: { link: costCenter, property: name }
      costCenterRebate:
        type: double
        derived:
          select: { link: costCenter, property: rebateRate }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: orderCostCenter
    targetOntology: core
    from: { objectType: PurchaseOrder, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: purchaseOrders, cardinality: MANY }
    foreignKey: { on: from, property: costCenterId }
`)},
	}, "")
	opsOnt, d4 := spec.CompileWithOptions(opsFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"enterprise_core": coreOnt},
	})
	if append(d3, d4...).HasErrors(false) {
		t.Fatalf("ops compile errors: %s", append(d3, d4...))
	}
	opsOnt.Version = 1
	return coreOnt, opsOnt
}

func TestCrossOntologyDerivedSQLDualSideSecurityTrimming(t *testing.T) {
	coreOnt, opsOnt := compileFederationSQLFixture(t)
	ctx := WithFederatedOntologies(context.Background(), map[string]*spec.CompiledOntology{
		"enterprise_core": coreOnt,
	})
	ctx = WithRestrictedViewCompiler(ctx, func(ot *spec.ObjectType, colFn func(string) (string, *spec.Property, error), argFn func(any, string) string) (string, error) {
		if ot.APIName == "CostCenter" {
			col, _, err := colFn("region")
			if err != nil {
				return "", err
			}
			return col + " = " + argFn("APAC", "::text"), nil
		}
		return "TRUE", nil
	})
	ctx = WithPropertyMaskCompiler(ctx, func(ot *spec.ObjectType, prop *spec.Property, _ func(string) (string, *spec.Property, error), _ func(any, string) string) (string, error) {
		if ot.APIName == "CostCenter" && prop.APIName == "rebateRate" {
			return "FALSE", nil
		}
		return "TRUE", nil
	})

	sql, _, _, err := compileSearchSQL(ctx, opsOnt, "PurchaseOrder", SearchQuery{
		Where: &Where{Eq: &Cmp{Field: "costCenterName", Value: "APAC Ops"}},
		Vis: VisMap{
			FederatedVisKey("enterprise_core", "CostCenter"): {PKs: []string{"CC-1"}},
		},
	}, KeyRange{}, 20, nil)
	if err != nil {
		t.Fatalf("compileSearchSQL cross-ontology derived: %v", err)
	}
	for _, want := range []string{
		`"obj"."enterprise_core__cost_center"`,
		`"_pk" = ANY(`,
		`"region" = `,
		`NULL::DOUBLE PRECISION`,
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("expected SQL to contain %q:\n%s", want, sql)
		}
	}
}

func TestCompileFederatedSearchAroundAndPolymorphicInterfaceSQL(t *testing.T) {
	coreOnt, opsOnt := compileFederationSQLFixture(t)
	ctx := context.Background()

	// Reverse searchAround: CostCenter (enterprise_core) -> PurchaseOrder (supply_ops).
	revSQL, _, _, err := CompileFederatedSearchAroundSQL(ctx, FederatedSearchAroundQuery{
		SrcOnt:     coreOnt,
		SrcSet:     &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "CostCenter"}},
		SrcType:    "CostCenter",
		SrcVis:     VisMap{"CostCenter": {PKs: []string{"CC-1"}}},
		TgtOnt:     opsOnt,
		TgtType:    "PurchaseOrder",
		TgtVis:     VisMap{"PurchaseOrder": {PKs: []string{"PO-1", "PO-2"}}},
		Reverse:    true,
		FKProperty: "costCenterId",
		OuterWhere: &Where{Gte: &Cmp{Field: "amount", Value: 100.0}},
		Limit:      25,
	})
	if err != nil {
		t.Fatalf("CompileFederatedSearchAroundSQL reverse: %v", err)
	}
	for _, want := range []string{
		`"obj"."supply_ops__purchase_order"`,
		`"obj"."enterprise_core__cost_center"`,
		`EXISTS (SELECT 1 FROM`,
		`"cost_center_id"`,
	} {
		if !strings.Contains(revSQL, want) {
			t.Errorf("reverse federated searchAround SQL missing %q:\n%s", want, revSQL)
		}
	}

	// Cross-ontology polymorphic InterfaceSearch and InterfaceAggregate UNION ALL.
	it := coreOnt.InterfaceTypes["CostBearing"]
	members := []FederatedInterfaceMember{
		{OntologyName: "enterprise_core", Ontology: coreOnt, ObjectType: "CostCenter", Vis: VisMap{"CostCenter": {PKs: []string{"CC-1"}}}},
		{OntologyName: "supply_ops", Ontology: opsOnt, ObjectType: "PurchaseOrder", Vis: VisMap{"PurchaseOrder": {PKs: []string{"PO-1"}}}},
	}
	ifSQL, _, _, err := CompileFederatedInterfaceSearchSQL(ctx, FederatedInterfaceSearchQuery{
		Interface: it,
		Members:   members,
		OrderBy:   []OrderBy{{Field: "amount", Direction: "desc"}},
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("CompileFederatedInterfaceSearchSQL: %v", err)
	}
	if !strings.Contains(ifSQL, "UNION ALL") || !strings.Contains(ifSQL, `"obj"."enterprise_core__cost_center"`) || !strings.Contains(ifSQL, `"obj"."supply_ops__purchase_order"`) {
		t.Fatalf("unexpected federated interface search SQL:\n%s", ifSQL)
	}

	aggSQL, _, _, _, _, err := CompileFederatedInterfaceAggregateSQL(ctx, FederatedInterfaceAggQuery{
		Interface: it,
		Members:   members,
		GroupBy:   []string{"costCenterId"},
		Metrics: []Metric{
			{Op: "count", Name: "total"},
			{Op: "avg", Field: "amount", Name: "avgAmount"},
		},
		Limit: 50,
	})
	if err != nil {
		t.Fatalf("CompileFederatedInterfaceAggregateSQL: %v", err)
	}
	if !strings.Contains(aggSQL, "UNION ALL") || !strings.Contains(aggSQL, "avg(") || !strings.Contains(aggSQL, "GROUP BY") {
		t.Fatalf("unexpected federated interface aggregate SQL:\n%s", aggSQL)
	}
}
