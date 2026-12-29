package objstore

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestCellMaskingSQLPushdownElemMatchAndArrayUnnest(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: logistics\n  displayName: Logistics\n")},
		"object-types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: id
    titleProperty: code
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      region: { type: string, required: true }
      unitCost:
        type: double
        maskingPolicy:
          maskMode: NULL
          rules:
            - "region == actor.attributes.region"
      tags: { type: "array<string>" }
      items:
        type: "array<struct>"
        fields:
          sku: { type: string, required: true }
          qty: { type: integer, required: true }
`)},
	}, ".")
	ont, cd := spec.Compile(files)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("compile failed: %v", diags)
	}

	ctx := WithPropertyMaskCompiler(context.Background(), func(
		ot *spec.ObjectType,
		prop *spec.Property,
		colFn func(string) (string, *spec.Property, error),
		argFn func(any, string) string,
	) (string, error) {
		col, _, err := colFn("region")
		if err != nil {
			return "", err
		}
		return col + " = " + argFn("CN", "::text"), nil
	})

	// 1. Search WHERE + ORDER BY wraps masked column in CASE WHEN (...) THEN col ELSE NULL END, and isNull guards with predicate.
	sql, _, _, err := compileSearchSQL(ctx, ont, "Shipment", SearchQuery{
		Where: &Where{And: []Where{
			{Gt: &Cmp{Field: "unitCost", Value: 100.0}},
			{Not: &Where{IsNull: &FieldRef{Field: "unitCost"}}},
			{ElemMatch: &ElemMatchCmp{
				Field: "items",
				Where: &Where{And: []Where{
					{Eq: &Cmp{Field: "sku", Value: "SKU-1"}},
					{Gte: &Cmp{Field: "qty", Value: 5}},
				}},
			}},
		}},
		OrderBy: []OrderBy{{Field: "unitCost", Direction: "desc"}},
		Limit:   10,
	}, KeyRange{Next: NextAny}, 11, nil)
	if err != nil {
		t.Fatalf("compileSearchSQL failed: %v", err)
	}
	for _, want := range []string{"CASE WHEN", "ELSE NULL::DOUBLE PRECISION END", "jsonb_array_elements", "IS NULL"} {
		if !strings.Contains(sql, want) {
			t.Fatalf("expected SQL to contain %q, got:\n%s", want, sql)
		}
	}

	// 2. Aggregate arrayUnnest + SUM on masked column pushes CASE WHEN and CROSS JOIN LATERAL.
	aggSQL, _, groups, _, _, err := compileAggregateSQL(ctx, ont, "Shipment", AggQuery{
		GroupByBuckets: []GroupBucket{{Field: "tags", Kind: "arrayUnnest", Name: "tag"}},
		Metrics:        []Metric{{Op: "count"}, {Op: "sum", Field: "unitCost"}},
	}, nil)
	if err != nil {
		t.Fatalf("compileAggregateSQL failed: %v", err)
	}
	if len(groups) != 1 || groups[0].key != "tag" {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	for _, want := range []string{"CROSS JOIN LATERAL jsonb_array_elements_text", "CASE WHEN", "sum("} {
		if !strings.Contains(aggSQL, want) {
			t.Fatalf("expected aggSQL to contain %q, got:\n%s", want, aggSQL)
		}
	}

	// 3. In-memory EvalWhereWithMask supports elemMatch and blocks masked cell comparisons + isNull.
	ot := ont.ObjectTypes["Shipment"]
	props := map[string]any{
		"id":       "S-1",
		"region":   "US",
		"unitCost": 500.0,
		"items": []any{
			map[string]any{"sku": "SKU-1", "qty": int64(2)},
			map[string]any{"sku": "SKU-2", "qty": int64(10)},
		},
	}
	okMatch, err := EvalWhere(ot, props, &Where{ElemMatch: &ElemMatchCmp{
		Field: "items",
		Where: &Where{And: []Where{
			{Eq: &Cmp{Field: "sku", Value: "SKU-1"}},
			{Gte: &Cmp{Field: "qty", Value: 5}},
		}},
	}})
	if err != nil || okMatch {
		t.Fatalf("elemMatch must require same element to satisfy both conditions; got ok=%t err=%v", okMatch, err)
	}
	okMatch2, err := EvalWhere(ot, props, &Where{ElemMatch: &ElemMatchCmp{
		Field: "items",
		Where: &Where{And: []Where{
			{Eq: &Cmp{Field: "sku", Value: "SKU-2"}},
			{Gte: &Cmp{Field: "qty", Value: 5}},
		}},
	}})
	if err != nil || !okMatch2 {
		t.Fatalf("elemMatch should match SKU-2 with qty=10; got ok=%t err=%v", okMatch2, err)
	}
	maskAll := func(p string) (bool, error) { return p == "unitCost", nil }
	if ok, _ := EvalWhereWithMask(ot, props, &Where{Gt: &Cmp{Field: "unitCost", Value: 100.0}}, maskAll); ok {
		t.Fatalf("masked cell must not match gt predicate")
	}
	if ok, _ := EvalWhereWithMask(ot, props, &Where{IsNull: &FieldRef{Field: "unitCost"}}, maskAll); ok {
		t.Fatalf("masked cell must not match isNull predicate")
	}
}
