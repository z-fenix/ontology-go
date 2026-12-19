package objstore

import (
	"context"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// onlyTail is a restricted view hook that limits work orders to one aircraft.
func onlyTail(tail string) RestrictedViewCompiler {
	return func(_ *spec.ObjectType, col func(string) (string, *spec.Property, error), arg func(any, string) string) (string, error) {
		c, _, err := col("tailNumber")
		return c + " = " + arg(tail, "::text"), err
	}
}

func TestRestrictedViewIsPartOfEveryObjectQuery(t *testing.T) {
	ont := compileDerivedSQLTestOntology(t)
	ont.ObjectTypes["WorkOrder"].RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "tailNumber == actor.attributes.tail"}}}
	ctx := WithRestrictedViewCompiler(context.Background(), onlyTail("B-1"))
	const predicate = `"t0"."tail_number" = $`

	for name, access := range map[string]TypeAccess{
		"unrestricted": {}, "visible keys": {PKs: []string{"WO-1"}},
		"relational scope": {Scope: &RowScope{PropIn: &PropInScope{Property: "status", Values: []string{"OPEN"}}}},
	} {
		sql, args, _, err := compileSearchSQL(ctx, ont, "WorkOrder", SearchQuery{RestrictPKs: access.PKs, Scope: access.Scope}, KeyRange{}, 11, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(sql, predicate) != 1 || !containsArg(args, "B-1") {
			t.Errorf("%s: search SQL lacks the restricted view: %s", name, sql)
		}
		sql, args, _, _, _, err = compileAggregateSQL(ctx, ont, "WorkOrder", AggQuery{RestrictPKs: access.PKs, Scope: access.Scope}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(sql, predicate) != 1 || !containsArg(args, "B-1") {
			t.Errorf("%s: aggregate SQL lacks the restricted view: %s", name, sql)
		}
	}
}

func containsArg(args []any, want any) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// A relational scope may be a disjunction; it must not weaken the tenant and marking conditions next to it.
func TestScopeDisjunctionKeepsMandatoryConditions(t *testing.T) {
	ont := compileDerivedSQLTestOntology(t)
	m, err := meta(ont, "WorkOrder")
	if err != nil {
		t.Fatal(err)
	}
	either := &RowScope{Or: []RowScope{
		{PropIn: &PropInScope{Property: "status", Values: []string{"OPEN"}}},
		{PropIn: &PropInScope{Property: "tailNumber", Values: []string{"B-1"}}},
	}}
	ctx := WithCallerMarkings(tenant.WithOrg(context.Background(), "acme"), nil)
	b := newBuilder(ctx, ont, VisMap{"WorkOrder": {PKs: []string{"WO-1"}, Scope: either}})
	cond, err := b.accessCond(m, "t0")
	if err != nil {
		t.Fatal(err)
	}
	depth := 0
	for i, r := range cond {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 && strings.HasPrefix(cond[i:], " OR ") {
			t.Fatalf("a row matching only part of the scope skips the other conditions: %s", cond)
		}
	}
}
