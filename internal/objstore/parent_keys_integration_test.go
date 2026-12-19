//go:build integration

package objstore

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ownOrAtBase is the permission of an engineer: work orders assigned to them, and those of aircraft at their base.
func ownOrAtBase(base string) RowScope {
	return RowScope{Or: []RowScope{
		{PropIn: &PropInScope{Property: "technicianId", Values: []string{"T-1"}}},
		{Parent: &ParentScope{FKProperty: "tailNumber", ParentType: "Aircraft", Pred: RowScope{PropIn: &PropInScope{Property: "baseAirport", Values: []string{base}}}}},
	}}
}

func TestIntegrationPermissionByParent(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	for _, stmt := range []string{
		`INSERT INTO obj.mro__aircraft ("_org_id", "_pk", "_rid", "tail_number", "base_airport", "_deleted") VALUES
  ('default', 'B-1', 'r1', 'B-1', 'SIN', false), ('default', 'B-2', 'r2', 'B-2', 'PEK', false), ('default', 'B-3', 'r3', 'B-3', 'SIN', true),
  ('acme', 'B-2', 'r4', 'B-2', 'SIN', false)`,
		`INSERT INTO obj.mro__work_order ("_pk", "_rid", "work_order_id", "tail_number", "technician_id", "status", "priority") VALUES
  ('W-1', 'r1', 'W-1', 'B-1', NULL, 'OPEN', 1), ('W-2', 'r2', 'W-2', 'B-2', NULL, 'OPEN', 2), ('W-3', 'r3', 'W-3', 'B-3', NULL, 'OPEN', 3),
  ('W-4', 'r4', 'W-4', NULL, NULL, 'OPEN', 4), ('W-5', 'r5', 'W-5', 'B-2', 'T-1', 'OPEN', 5), ('W-6', 'r6', 'W-6', 'B-1', 'T-1', 'OPEN', 5)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	wo := ont.ObjectTypes["WorkOrder"]
	wo.Properties["base"] = &spec.Property{APIName: "base", Type: spec.TypeRef{Base: spec.TString}, Derived: &spec.DerivedSpec{Select: &spec.DerivedSelect{Link: "aircraft", Property: "baseAirport"}}}
	wo.PropertyOrder = append(wo.PropertyOrder, "base")
	engineer := ownOrAtBase("SIN")
	nobody := ownOrAtBase("XXX").Or[1]
	for name, tc := range map[string]struct {
		scope RowScope
		want  []string
	}{
		// The aircraft B-2 of another organization is in Singapore, the one of this organization is not.
		"own or at the base": {engineer, []string{"W-1", "W-5", "W-6"}},
		"neither":            {RowScope{Not: &engineer}, []string{"W-2", "W-3", "W-4"}},
		"both":               {RowScope{And: engineer.Or}, []string{"W-6"}},
		"no such parent":     {nobody, nil},
	} {
		check := func(how string, got []string, err error) {
			t.Helper()
			slices.Sort(got)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("%s, %s: %v, %v; want %v", name, how, got, err, tc.want)
			}
		}
		keys := func(objs []*Object) (out []string) {
			for _, o := range objs {
				out = append(out, o.Ref.PK)
			}
			return out
		}
		vis := VisMap{"WorkOrder": {Scope: &tc.scope}}
		objs, _, err := s.Search(ctx, ont, "WorkOrder", SearchQuery{Scope: &tc.scope})
		check("search", keys(objs), err)
		objs, _, err = s.Search(ctx, ont, "WorkOrder", SearchQuery{Vis: vis})
		check("search by the visibility map", keys(objs), err)
		objs, _, err = s.ObjectSetSearch(ctx, ont, ObjectSetSearchQuery{Set: &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "WorkOrder"}}, Vis: vis})
		check("object set", keys(objs), err)
		objs, _, err = s.InterfaceSearch(ctx, ont, "StatusTracked", InterfaceSearchQuery{Types: []string{"WorkOrder"}, Vis: vis})
		check("interface", keys(objs), err)

		count := func(rows []AggRow, _ bool, err error) {
			t.Helper()
			if err != nil || len(rows) != 1 || fmt.Sprint(rows[0].Metrics["count"]) != fmt.Sprint(len(tc.want)) {
				t.Errorf("%s: count %v, %v; want %d", name, rows, err, len(tc.want))
			}
		}
		metrics := []Metric{{Op: "count"}}
		count(s.Aggregate(ctx, ont, "WorkOrder", AggQuery{Metrics: metrics, Vis: vis}))
		count(s.Aggregate(ctx, ont, "WorkOrder", AggQuery{Metrics: metrics, Scope: &tc.scope}))
		// With an index for one of the alternatives they are counted one after another, and W-6 meets both.
		withIndexes(ont, "WorkOrder", []spec.IndexField{{Field: "tailNumber"}})
		count(s.Aggregate(ctx, ont, "WorkOrder", AggQuery{Metrics: metrics, Scope: &tc.scope}))
		// The subqueries provide what a field computed from the linked aircraft needs, too.
		groups, _, err := s.Aggregate(ctx, ont, "WorkOrder", AggQuery{GroupBy: []string{"status", "base"}, Scope: &tc.scope,
			Metrics: []Metric{{Op: "count"}, {Op: "max", Field: "priority"}, {Op: "sum", Field: "estimatedCost"}}})
		total := 0
		for _, g := range groups {
			total += int(g.Metrics["count"].(int64))
		}
		if err != nil || total != len(tc.want) {
			t.Errorf("%s: groups %v, %v", name, groups, err)
		}
		withIndexes(ont, "WorkOrder")
		count(s.ObjectSetAggregate(ctx, ont, ObjectSetAggQuery{Set: &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "WorkOrder"}}, Metrics: metrics, Vis: vis}))
		count(s.InterfaceAggregate(ctx, ont, "StatusTracked", InterfaceAggQuery{Types: []string{"WorkOrder"}, Metrics: metrics, Vis: vis}))
	}

	// The organization that has its aircraft there sees its own work orders only.
	objs, _, err := s.Search(tenant.WithOrg(ctx, "acme"), ont, "WorkOrder", SearchQuery{Scope: &engineer})
	if err != nil || len(objs) != 0 {
		t.Errorf("work orders of another organization: %v, %v", objs, err)
	}

	// More parents than fit into a list.
	if _, err := pool.Exec(ctx, `INSERT INTO obj.mro__aircraft ("_pk", "_rid", "tail_number", "base_airport")
SELECT 'X-' || i, 'x' || i, 'X-' || i, 'SIN' FROM generate_series(0, $1) i`, maxParentKeys); err != nil {
		t.Fatal(err)
	}
	if objs, _, err := s.Search(ctx, ont, "WorkOrder", SearchQuery{Scope: &engineer}); err != nil || len(objs) != 3 {
		t.Errorf("with %d parents: %d objects, %v", maxParentKeys+2, len(objs), err)
	}
}

// A permission by parent reads the objects it allows through an index, and not even those if a declared index has all
// fields. The role of strict row-level security may only use operators that cannot leak, so it is checked as well.
func TestIntegrationPermissionByParentUsesIndexes(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	for _, stmt := range []string{
		`INSERT INTO obj.mro__aircraft ("_pk", "_rid", "tail_number", "base_airport") SELECT 'B-' || i, 'r' || i, 'B-' || i, 'Q' || i % 50 FROM generate_series(1, 500) i`,
		`INSERT INTO obj.mro__work_order ("_pk", "_rid", "work_order_id", "tail_number", "technician_id", "status", "priority")
SELECT 'W' || i, 'r' || i, 'W' || i, 'B-' || 1 + i % 500, 'T-' || i % 1000, 'OPEN', i % 5 FROM generate_series(1, 50000) i`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	ctx = WithCallerMarkings(ctx, nil)
	plan := func(strict bool) string {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := tenant.ApplyTx(tenant.WithStrictRLS(ctx, strict), tx); err != nil {
			t.Fatal(err)
		}
		scope := ownOrAtBase("Q7")
		q := AggQuery{GroupBy: []string{"status"}, Metrics: []Metric{{Op: "count"}, {Op: "avg", Field: "priority"}}, Scope: &scope}
		if err := rootByKeys(ctx, tx, ont, "WorkOrder", nil, &q.Scope, &q.Vis); err != nil {
			t.Fatal(err)
		}
		if scope.Or[1].Parent == nil {
			t.Fatal("the caller's scope was changed; it is cached and must follow the parents")
		}
		sql, args, _, _, _, err := compileAggregateSQL(ctx, ont, "WorkOrder", q, nil)
		if err != nil {
			t.Fatal(err)
		}
		return explain(t, ctx, tx, sql, args)
	}
	withIndexes(ont, "WorkOrder")
	for _, strict := range []bool{false, true} {
		if _, err := pool.Exec(ctx, `VACUUM ANALYZE obj.mro__aircraft, obj.mro__work_order`); err != nil {
			t.Fatal(err)
		}
		if p := plan(strict); strings.Contains(p, "Seq Scan") || !strings.Contains(p, "ix_mro__work_order_tail_number") {
			t.Errorf("strict %v, foreign key index:\n%s", strict, p)
		}
	}
	withIndexes(ont, "WorkOrder", []spec.IndexField{{Field: "tailNumber"}, {Field: "status"}, {Field: "priority"}})
	list, err := DeclaredIndexes(ont)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, list[0].Create); err != nil {
		t.Fatal(err)
	}
	for _, strict := range []bool{false, true} {
		if p := plan(strict); !strings.Contains(p, "Index Only Scan using "+list[0].Name) {
			t.Errorf("strict %v, declared index:\n%s", strict, p)
		}
	}
}
