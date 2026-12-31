package objstore

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestSearchAroundEdgeWhereMaskingAndDerivedEdgeAggregateSQL(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: supply\n  displayName: Supply\n  connectors:\n    erp: { kind: postgres, dsnRef: env://ERP_DSN }\n")},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    displayName: Supplier
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      totalWeight:
        type: double
        derived:
          aggregate:
            link: suppliedParts
            op: sum
            edgeProperty: weight
  - apiName: Part
    displayName: Part
    primaryKey: id
    titleProperty: code
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: supplierPart
    displayName: Supplier Part
    from: { objectType: Supplier, apiName: suppliedParts, cardinality: MANY }
    to: { objectType: Part, apiName: suppliers, cardinality: MANY }
    joinTable:
      connector: erp
      table: supplier_parts
      fromColumn: supplier_id
      toColumn: part_id
    properties:
      region: { type: string }
      weight:
        type: double
        maskingPolicy:
          combine: ALL
          maskMode: NULL
          rules:
            - "region == actor.attributes.region"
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
		return col + " = " + argFn("APAC", "::text"), nil
	})

	// 1. SearchAround with EdgeWhere wraps masked edge column inside CASE WHEN ... THEN col ELSE NULL END
	b := newBuilder(ctx, ont, nil)
	def := &ObjectSetDef{
		SearchAround: &SearchAroundObjectSet{
			From: ObjectSetDef{Base: &BaseObjectSet{ObjectType: "Supplier"}},
			Link: "suppliedParts",
			EdgeWhere: &Where{
				Gte: &Cmp{Field: "weight", Value: 10.0},
			},
		},
	}
	sql, target, err := compileSetKeysSQL(b, def, 0, nil)
	if err != nil {
		t.Fatalf("compileSetKeysSQL with edgeWhere failed: %v", err)
	}
	if target.Name != "Part" {
		t.Fatalf("expected target Part, got %+v", target)
	}
	for _, want := range []string{"CASE WHEN", "ELSE NULL::DOUBLE PRECISION END", `"weight"`, "APAC"} {
		if !strings.Contains(sql, want) && !strings.Contains(strings.Join(stringifyArgs(b.args), " "), want) {
			t.Fatalf("expected edgeWhere SQL/args to include %q:\nSQL: %s\nArgs: %v", want, sql, b.args)
		}
	}

	// 2. Dotted multi-hop link with EdgeWhere is strictly rejected
	badDef := &ObjectSetDef{
		SearchAround: &SearchAroundObjectSet{
			From:      ObjectSetDef{Base: &BaseObjectSet{ObjectType: "Supplier"}},
			Link:      "suppliedParts.suppliers",
			EdgeWhere: &Where{Gte: &Cmp{Field: "weight", Value: 1.0}},
		},
	}
	if _, _, err := compileSetKeysSQL(b, badDef, 0, nil); err == nil {
		t.Fatalf("expected dotted multi-hop searchAround with edgeWhere to be rejected")
	}

	// 3. Derived aggregate over edgeProperty compiles SUM(edge_col) with masking CASE WHEN protection
	searchSQL, _, _, err := compileSearchSQL(ctx, ont, "Supplier", SearchQuery{Limit: 10}, KeyRange{Next: NextAny}, 11, nil)
	if err != nil {
		t.Fatalf("compileSearchSQL with derived edgeProperty failed: %v", err)
	}
	for _, want := range []string{"sum(", "CASE WHEN", `"weight"`} {
		if !strings.Contains(searchSQL, want) {
			t.Fatalf("expected derived edge aggregate SQL to contain %q:\n%s", want, searchSQL)
		}
	}
}

func stringifyArgs(args []any) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if s, ok := a.(string); ok {
			out[i] = s
		}
	}
	return out
}
