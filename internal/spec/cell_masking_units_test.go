package spec_test

import (
	"math"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileInlineFiles(t *testing.T, m map[string]string) (*spec.CompiledOntology, spec.Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{}
	for k, v := range m {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	files, ld := spec.LoadFS(fsys, ".")
	ont, cd := spec.Compile(files)
	return ont, append(ld, cd...)
}

func TestCellMaskingPhysicalUnitsAndArrayStructCompile(t *testing.T) {
	ont, diags := compileInlineFiles(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: supply_chain
  displayName: Supply Chain
`,
		"value-types.yaml": `
valueTypes:
  - apiName: DistanceMeters
    baseType: double
    dimension: length
    unit: m
  - apiName: CabinTempC
    baseType: double
    dimension: temperature
    unit: C
`,
		"object-types.yaml": `
objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: id
    titleProperty: code
    search:
      enabled: true
      textFields: [code]
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      region: { type: string, required: true }
      unitCost:
        type: decimal(14,2)
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          bypassRoles: [finance_admin]
          rules:
            - "region == actor.attributes.region"
            - "'finance_auditor' IN actor.groups"
      contactEmail:
        type: string
        maskingPolicy:
          maskMode: EMAIL
          rules:
            - expr: "region == actor.attributes.region"
      distance: { type: double, valueType: DistanceMeters }
      tags: { type: "array<string>" }
      lineItems:
        type: "array<struct>"
        fields:
          sku: { type: string, required: true }
          qty: { type: integer, required: true }
          meta:
            type: struct
            fields:
              warehouse: string
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid spec, got errors: %v", diags)
	}
	vt := ont.ValueTypes["DistanceMeters"]
	if vt == nil || vt.Dimension != "length" || vt.Unit != "m" {
		t.Fatalf("unexpected ValueType: %+v", vt)
	}
	ot := ont.ObjectTypes["Shipment"]
	if ot.Properties["unitCost"].MaskingPolicy == nil || ot.Properties["unitCost"].MaskingPolicy.EffectiveCombine() != "ANY" {
		t.Fatalf("unexpected maskingPolicy: %+v", ot.Properties["unitCost"].MaskingPolicy)
	}
	if len(ot.Properties["lineItems"].Fields) != 3 {
		t.Fatalf("expected 3 array<struct> fields, got %d", len(ot.Properties["lineItems"].Fields))
	}

	// Negative cases: VT004 and OT046.
	_, badDiags := compileInlineFiles(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: supply_chain
  displayName: Supply Chain
`,
		"value-types.yaml": `
valueTypes:
  - apiName: BadDim
    baseType: double
    dimension: luminosity
    unit: cd
  - apiName: BadUnitMatch
    baseType: double
    dimension: length
    unit: kg
  - apiName: BadStringUnit
    baseType: string
    dimension: length
    unit: m
`,
		"object-types.yaml": `
objectTypes:
  - apiName: Order
    displayName: Order
    primaryKey: id
    titleProperty: title
    search:
      enabled: true
      textFields: [title]
    properties:
      id:
        type: string
        required: true
        maskingPolicy:
          maskMode: LAST4
          rules: ["region == 'CN'"]
      title:
        type: string
        required: true
        maskingPolicy:
          maskMode: LAST4
          rules: ["region == 'CN'"]
      region: string
      amount:
        type: double
        maskingPolicy:
          maskMode: LAST4
          rules: ["id == actor.id"]
`,
	})
	hasCode := func(code string) bool {
		for _, d := range badDiags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	if !hasCode("VT004") {
		t.Fatalf("expected VT004 diagnostics, got %v", badDiags)
	}
	if !hasCode("OT046") {
		t.Fatalf("expected OT046 diagnostics, got %v", badDiags)
	}
	var ot046Msgs []string
	for _, d := range badDiags {
		if d.Code == "OT046" {
			ot046Msgs = append(ot046Msgs, d.Message)
		}
	}
	joined := strings.Join(ot046Msgs, "\n")
	for _, want := range []string{"primaryKey", "search.textFields", "LAST4"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected OT046 mentioning %q, got:\n%s", want, joined)
		}
	}
}

func TestPhysicalUnitConversions(t *testing.T) {
	cases := []struct {
		val  float64
		from string
		to   string
		want float64
	}{
		{1000, "m", "km", 1},
		{1, "nm", "m", 1852},
		{0, "C", "F", 32},
		{100, "C", "F", 212},
		{0, "°C", "K", 273.15},
		{1, "bar", "Pa", 100000},
		{36, "km/h", "m_s", 10},
		{1, "m3", "L", 1000},
		{2, "h", "min", 120},
	}
	for _, tc := range cases {
		got, err := spec.ConvertUnit(tc.val, tc.from, tc.to)
		if err != nil {
			t.Fatalf("ConvertUnit(%v, %q, %q): %v", tc.val, tc.from, tc.to, err)
		}
		if math.Abs(got-tc.want) > 1e-6 {
			t.Fatalf("ConvertUnit(%v, %q, %q) = %v, want %v", tc.val, tc.from, tc.to, got, tc.want)
		}
	}
	if _, err := spec.ConvertUnit(10, "kg", "m"); err == nil {
		t.Fatalf("expected error for cross-dimension conversion")
	}
}
