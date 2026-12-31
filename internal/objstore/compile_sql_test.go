package objstore

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func compileDerivedSQLTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: mro
  actionLogs: true
  connectors:
    mro_db: { kind: postgres, dsnRef: env://DB }
`)},
		"iface.yaml": {Data: []byte(`interfaceType:
  apiName: StatusTracked
  properties:
    status: string
  links:
    - { apiName: workOrders, target: WorkOrder, cardinality: MANY }
`)},
		"aircraft.yaml": {Data: []byte(`objectType:
  apiName: Aircraft
  primaryKey: tailNumber
  titleProperty: tailNumber
  implements: [StatusTracked]
  authz:
    fgaType: aircraft
    tuples:
      - { relation: base, target: "base:{{baseAirport}}" }
  properties:
    tailNumber:  { type: string, required: true }
    status:      { type: string }
    baseAirport: { type: string }
    openOrders:
      type: long
      derived:
        aggregate:
          link: workOrders
          op: count
          where: { field: status, eq: OPEN }
  datasource:
    connector: mro_db
    table: public.aircraft
`)},
		"wo.yaml": {Data: []byte(`objectType:
  apiName: WorkOrder
  primaryKey: workOrderId
  titleProperty: workOrderId
  properties:
    workOrderId:  { type: string, required: true }
    status:       { type: string }
    priority:     { type: integer }
    tailNumber:   { type: string, required: true }
    technicianId: { type: string }
    aircraftBase:
      type: string
      derived:
        select: { link: aircraft, property: baseAirport }
  datasource:
    connector: mro_db
    table: public.work_orders
`)},
		"tech.yaml": {Data: []byte(`objectType:
  apiName: Technician
  primaryKey: technicianId
  titleProperty: name
  properties:
    technicianId: { type: string, required: true }
    name:         { type: string, required: true }
  datasource:
    connector: mro_db
    table: public.technicians
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: aircraftWorkOrders
    from: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }
    to:   { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }
    foreignKey: { on: WorkOrder, property: tailNumber }
  - apiName: workOrderTechnician
    from: { objectType: WorkOrder, apiName: technician, cardinality: ONE }
    to:   { objectType: Technician, apiName: workOrders, cardinality: MANY }
    foreignKey: { on: WorkOrder, property: technicianId }
`)},
		"action.yaml": {Data: []byte(`actionType:
  apiName: assignWorkOrder
  parameters:
    workOrder:  { type: objectRef<WorkOrder>, required: true }
    technician: { type: objectRef<Technician>, required: true }
  rules:
    - modifyObject:
        object: "{{workOrder}}"
        set: { technicianId: "{{technician}}" }
`)},
	}
	files, ld := spec.LoadFS(fs, "mem")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("compile: %v", d)
	}
	return ont
}

func TestCompileDerivedAndScopeSQL(t *testing.T) {
	ont := compileDerivedSQLTestOntology(t)
	// Derived properties must NOT appear in physical CREATE TABLE DDL, and virtual [Log] types must be skipped.
	stmts, err := GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	ddlJoined := strings.Join(stmts, "\n")
	if strings.Contains(ddlJoined, "open_orders") || strings.Contains(ddlJoined, "aircraft_base") {
		t.Fatalf("derived properties must not create physical columns:\n%s", ddlJoined)
	}
	if strings.Contains(ddlJoined, "assign_work_order_log") {
		t.Fatalf("virtual [Log] types must not create physical tables:\n%s", ddlJoined)
	}

	vis := VisMap{
		"Aircraft": TypeAccess{
			Scope: &RowScope{PropIn: &PropInScope{Property: "baseAirport", Values: []string{"SIN"}}},
		},
		"WorkOrder": TypeAccess{
			Scope: &RowScope{
				Or: []RowScope{
					{PropIn: &PropInScope{Property: "technicianId", Values: []string{"alice"}}},
					{Parent: &ParentScope{FKProperty: "tailNumber", ParentType: "Aircraft", Pred: RowScope{PropIn: &PropInScope{Property: "baseAirport", Values: []string{"SIN"}}}}},
				},
			},
		},
	}

	// Aircraft search weaves WorkOrder visibility into the `openOrders` derived subquery AND filters by openOrders > 0!
	sql, args, _, _, err := CompileSearchSQL(ont, "Aircraft", SearchQuery{
		Where: &Where{Gt: &Cmp{Field: "openOrders", Value: 0}},
		Vis:   vis,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "COALESCE((SELECT count(*)") || !strings.Contains(sql, `"technician_id" = ANY`) || !strings.Contains(sql, `"base_airport" = ANY`) {
		t.Fatalf("derived SQL lacks security-trimmed subquery:\nSQL: %s\nARGS: %v", sql, args)
	}

	// Virtual [Log] object search maps directly to edits.action_run and traverses virtual edits.object_edit links.
	logSQL, _, _, _, err := CompileSearchSQL(ont, "AssignWorkOrderLog", SearchQuery{
		Where: &Where{Link: &LinkCmp{Path: "editedWorkOrders", Where: &Where{Eq: &Cmp{Field: "status", Value: "OPEN"}}}},
		Vis:   vis,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logSQL, "FROM edits.action_run") || !strings.Contains(logSQL, "edits.object_edit") {
		t.Fatalf("virtual log SQL = %s", logSQL)
	}
}

func TestCompileInterfaceUnionAllAndObjectSetAlgebra(t *testing.T) {
	ont := compileDerivedSQLTestOntology(t)
	// ActionLog interface is implemented by AssignWorkOrderLog; test UNION ALL groupBy aggregation.
	aggSQL, _, groups, _, _, err := CompileInterfaceAggregateSQL(ont, "ActionLog", InterfaceAggQuery{
		Types:   []string{"AssignWorkOrderLog"},
		GroupBy: []string{"status"},
		Metrics: []Metric{{Op: "count"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || !strings.Contains(aggSQL, "GROUP BY 1 ORDER BY 1") {
		t.Fatalf("interface aggregate SQL = %s", aggSQL)
	}

	// 3-hop ObjectSet: Aircraft(baseAirport=SIN) -> searchAround(workOrders) -> filter(status=OPEN) -> searchAround(technician) -> searchAround(assignWorkOrderLogs)
	set := &ObjectSetDef{
		SearchAround: &SearchAroundObjectSet{
			Link: "assignWorkOrderLogs",
			From: ObjectSetDef{
				SearchAround: &SearchAroundObjectSet{
					Link: "technician",
					From: ObjectSetDef{
						Filter: &FilterObjectSet{
							Where: &Where{Eq: &Cmp{Field: "status", Value: "OPEN"}},
							From: ObjectSetDef{
								SearchAround: &SearchAroundObjectSet{
									Link: "workOrders",
									From: ObjectSetDef{
										Filter: &FilterObjectSet{
											Where: &Where{Eq: &Cmp{Field: "baseAirport", Value: "SIN"}},
											From:  ObjectSetDef{Base: &BaseObjectSet{ObjectType: "Aircraft"}},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	plan, err := InspectObjectSet(ont, set, []string{"createdAt"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Target.Kind != SetTargetObject || plan.Target.Name != "AssignWorkOrderLog" {
		t.Fatalf("ObjectSet plan target = %+v", plan.Target)
	}
	osSQL, _, _, _, err := CompileObjectSetSearchSQL(ont, ObjectSetSearchQuery{
		Set:     set,
		OrderBy: []OrderBy{{Field: "createdAt", Direction: "desc"}},
		Limit:   10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(osSQL, "edits.action_run") || !strings.Contains(osSQL, `"obj"."mro__technician"`) || !strings.Contains(osSQL, `"obj"."mro__work_order"`) || !strings.Contains(osSQL, `"obj"."mro__aircraft"`) {
		t.Fatalf("3-hop ObjectSet SQL = %s", osSQL)
	}

	// Set algebra: subtract incompatible types must fail.
	badSet := &ObjectSetDef{
		Subtract: &SubtractObjectSet{
			Left:  ObjectSetDef{Base: &BaseObjectSet{ObjectType: "Aircraft"}},
			Right: ObjectSetDef{Base: &BaseObjectSet{ObjectType: "WorkOrder"}},
		},
	}
	if _, err := InspectObjectSet(ont, badSet, nil); err == nil {
		t.Fatal("subtracting different object types must be rejected")
	}
}

func TestCompileSearchWithTenantAndMarkings(t *testing.T) {
	ont := compileDerivedSQLTestOntology(t)
	ont.ObjectTypes["WorkOrder"].Markings = []string{"COMPARTMENT:FINANCE"}
	ont.ObjectTypes["Aircraft"].TenantScope = spec.TenantScopeShared

	ctx := WithCallerMarkings(tenant.WithOrg(context.Background(), "acme"), []string{"COMPARTMENT:FINANCE"})
	sql, args, _, err := compileSearchSQL(ctx, ont, "WorkOrder", SearchQuery{}, KeyRange{}, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, `"_org_id" = `) || !strings.Contains(sql, `cardinality(`) || !strings.Contains(sql, `ORGANIZATION:%`) {
		t.Fatalf("expected _org_id and dual-mode _markings pushdown in SQL:\n%s\nargs=%v", sql, args)
	}

	ctxDenied := WithCallerMarkings(tenant.WithOrg(context.Background(), "acme"), []string{"COMPARTMENT:PII"})
	deniedSQL, _, _, err := compileSearchSQL(ctxDenied, ont, "WorkOrder", SearchQuery{}, KeyRange{}, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(deniedSQL, "(FALSE)") {
		t.Fatalf("expected FALSE short-circuit when missing object-type marking:\n%s", deniedSQL)
	}

	sharedSQL, _, _, err := compileSearchSQL(ctx, ont, "Aircraft", SearchQuery{}, KeyRange{}, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sharedSQL, `"t0"."_org_id" =`) {
		t.Fatalf("SHARED Aircraft should not restrict t0._org_id in WHERE:\n%s", sharedSQL)
	}
	if !strings.Contains(sharedSQL, `"t1"."_org_id" =`) {
		t.Fatalf("derived TENANT_ISOLATED WorkOrder subquery must still filter t1._org_id:\n%s", sharedSQL)
	}
	if !strings.Contains(sharedSQL, `cardinality("t0"."_markings") = 0`) || !strings.Contains(sharedSQL, `ORGANIZATION:%`) {
		t.Fatalf("SHARED Aircraft must still enforce dual-mode _markings CBAC:\n%s", sharedSQL)
	}
}
