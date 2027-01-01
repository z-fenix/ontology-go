package objstore

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func buildExtendedDerivedTestOntology() *spec.CompiledOntology {
	ot := &spec.ObjectType{
		APIName:       "Ticket",
		PrimaryKey:    "ticketId",
		TitleProperty: "title",
		TableName:     "obj.slas__ticket",
		Properties: map[string]*spec.Property{
			"ticketId":  {APIName: "ticketId", Type: spec.TypeRef{Base: spec.TString}},
			"title":     {APIName: "title", Type: spec.TypeRef{Base: spec.TString}},
			"severity":  {APIName: "severity", Type: spec.TypeRef{Base: spec.TString}},
			"cost":      {APIName: "cost", Type: spec.TypeRef{Base: spec.TDouble}},
			"budget":    {APIName: "budget", Type: spec.TypeRef{Base: spec.TDouble}},
			"delta":     {APIName: "delta", Type: spec.TypeRef{Base: spec.TDouble}},
			"createdAt": {APIName: "createdAt", Type: spec.TypeRef{Base: spec.TTimestamp}},
			"dueAt":     {APIName: "dueAt", Type: spec.TypeRef{Base: spec.TTimestamp}},
			"slaBand": {
				APIName: "slaBand",
				Type:    spec.TypeRef{Base: spec.TString},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op: "case",
						Cases: []spec.DerivedCaseBranch{
							{
								When: spec.DerivedCaseCond{Property: "severity", Op: "in", Values: []any{"P0", "P1"}},
								Then: spec.DerivedOperand{Literal: "URGENT"},
							},
							{
								When: spec.DerivedCaseCond{Property: "cost", Op: "gt", Value: 1000.0},
								Then: spec.DerivedOperand{Literal: "HIGH_VALUE"},
							},
						},
						Else: &spec.DerivedOperand{Literal: "STANDARD"},
					},
				},
			},
			"ageHours": {
				APIName: "ageHours",
				Type:    spec.TypeRef{Base: spec.TDouble},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "dateDiff",
						Unit: "hour",
						Args: []spec.DerivedOperand{{Property: "dueAt"}, {Property: "createdAt"}},
					},
				},
			},
			"graceDueAt": {
				APIName: "graceDueAt",
				Type:    spec.TypeRef{Base: spec.TTimestamp},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "dateAdd",
						Unit: "day",
						Args: []spec.DerivedOperand{{Property: "dueAt"}, {Literal: 2}},
					},
				},
			},
			"absDelta": {
				APIName: "absDelta",
				Type:    spec.TypeRef{Base: spec.TDouble},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "abs",
						Args: []spec.DerivedOperand{{Property: "delta"}},
					},
				},
			},
			"roundedCost": {
				APIName: "roundedCost",
				Type:    spec.TypeRef{Base: spec.TDouble},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "round",
						Args: []spec.DerivedOperand{{Property: "cost"}, {Literal: 2}},
					},
				},
			},
			"minSpend": {
				APIName: "minSpend",
				Type:    spec.TypeRef{Base: spec.TDouble},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "least",
						Args: []spec.DerivedOperand{{Property: "cost"}, {Property: "budget"}},
					},
				},
			},
			"maxSpend": {
				APIName: "maxSpend",
				Type:    spec.TypeRef{Base: spec.TDouble},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "greatest",
						Args: []spec.DerivedOperand{{Property: "cost"}, {Property: "budget"}},
					},
				},
			},
			"nonZeroCost": {
				APIName: "nonZeroCost",
				Type:    spec.TypeRef{Base: spec.TDouble},
				Derived: &spec.DerivedSpec{
					Expr: &spec.DerivedExpr{
						Op:   "nullif",
						Args: []spec.DerivedOperand{{Property: "cost"}, {Literal: 0.0}},
					},
				},
			},
		},
		PropertyOrder: []string{
			"ticketId", "title", "severity", "cost", "budget", "delta", "createdAt", "dueAt",
			"slaBand", "ageHours", "graceDueAt", "absDelta", "roundedCost", "minSpend", "maxSpend", "nonZeroCost",
		},
	}
	return &spec.CompiledOntology{
		APIName:     "slas",
		ObjectTypes: map[string]*spec.ObjectType{"Ticket": ot},
	}
}

func TestExtendedDerivedExprSQLAndInMemoryEval(t *testing.T) {
	ont := buildExtendedDerivedTestOntology()
	ot := ont.ObjectTypes["Ticket"]

	// 1. Verify SQL pushdown compilation for every new operator.
	b := newBuilder(context.Background(), ont, nil)
	m, err := meta(ont, "Ticket")
	if err != nil {
		t.Fatal(err)
	}
	wantFragments := map[string]string{
		"slaBand":     "CASE WHEN",
		"ageHours":    "EXTRACT(EPOCH FROM",
		"graceDueAt":  "INTERVAL '1 day'",
		"absDelta":    "ABS(",
		"roundedCost": "ROUND(",
		"minSpend":    "LEAST(",
		"maxSpend":    "GREATEST(",
		"nonZeroCost": "NULLIF(",
	}
	for prop, want := range wantFragments {
		sqlExpr, _, err := b.propExpr(m, "t0", prop)
		if err != nil {
			t.Fatalf("compile derived %s: %v", prop, err)
		}
		if !strings.Contains(sqlExpr, want) {
			t.Fatalf("derived %s SQL %q missing expected fragment %q", prop, sqlExpr, want)
		}
	}

	// 2. Verify in-memory evaluation parity (for CoW Scenario overlays).
	props := map[string]any{
		"ticketId":  "T-1",
		"title":     "Pump Alert",
		"severity":  "P2",
		"cost":      1234.567,
		"budget":    900.0,
		"delta":     -42.5,
		"createdAt": "2026-06-01T00:00:00Z",
		"dueAt":     "2026-06-01T12:00:00Z",
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["slaBand"]); err != nil || v != "HIGH_VALUE" {
		t.Fatalf("slaBand = %v, %v; want HIGH_VALUE", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["ageHours"]); err != nil || math.Abs(v.(float64)-12.0) > 1e-6 {
		t.Fatalf("ageHours = %v, %v; want 12.0", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["graceDueAt"]); err != nil || v != "2026-06-03T12:00:00Z" {
		t.Fatalf("graceDueAt = %v, %v; want 2026-06-03T12:00:00Z", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["absDelta"]); err != nil || v != 42.5 {
		t.Fatalf("absDelta = %v, %v; want 42.5", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["roundedCost"]); err != nil || v != 1234.57 {
		t.Fatalf("roundedCost = %v, %v; want 1234.57", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["minSpend"]); err != nil || v != 900.0 {
		t.Fatalf("minSpend = %v, %v; want 900.0", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["maxSpend"]); err != nil || v != 1234.567 {
		t.Fatalf("maxSpend = %v, %v; want 1234.567", v, err)
	}
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["nonZeroCost"]); err != nil || v != 1234.567 {
		t.Fatalf("nonZeroCost = %v, %v; want 1234.567", v, err)
	}
	props["cost"] = 0.0
	if v, err := EvalDerivedExpr(ot, props, ot.Properties["nonZeroCost"]); err != nil || v != nil {
		t.Fatalf("nonZeroCost(0) = %v, %v; want nil", v, err)
	}

	// 3. Verify EvalWhere filters on derived.expr properties cleanly via lookupEvalProp.
	props["cost"] = 1500.0
	ok, err := EvalWhere(ot, props, &Where{Eq: &Cmp{Field: "slaBand", Value: "HIGH_VALUE"}})
	if err != nil || !ok {
		t.Fatalf("EvalWhere on derived slaBand failed: ok=%v err=%v", ok, err)
	}
}
