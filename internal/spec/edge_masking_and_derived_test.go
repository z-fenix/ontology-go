package spec_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestLinkPropertyMaskingPolicyAndDerivedEdgeAggregateCompilation(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: supply\n  displayName: Supply Chain\n  connectors:\n    erp: { kind: postgres, dsnRef: env://ERP_DSN }\n")},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    displayName: Supplier
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      totalAllocation:
        type: double
        derived:
          aggregate:
            link: suppliedParts
            op: sum
            edgeProperty: allocationRatio
      secretMarginSum:
        type: double
        derived:
          aggregate:
            link: suppliedParts
            op: sum
            edgeProperty: marginPct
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
      allocationRatio: { type: double }
      marginPct:
        type: double
        sensitivity: CONFIDENTIAL
        markings: [COMPARTMENT:FINANCE]
        maskingPolicy:
          combine: ALL
          maskMode: NULL
          rules:
            - "region == actor.attributes.region"
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load failed: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile failed: %v", cd)
	}

	lt := ont.LinkTypes["supplierPart"]
	if lt == nil || lt.Properties["marginPct"] == nil || lt.Properties["marginPct"].MaskingPolicy == nil {
		t.Fatalf("expected maskingPolicy compiled on supplierPart.marginPct")
	}

	supplier := ont.ObjectTypes["Supplier"]
	marginSum := supplier.Properties["secretMarginSum"]
	if marginSum == nil {
		t.Fatalf("expected secretMarginSum derived property")
	}
	if !slices.Contains(marginSum.Markings, "COMPARTMENT:FINANCE") {
		t.Fatalf("expected COMPARTMENT:FINANCE marking propagated from edge property, got %v", marginSum.Markings)
	}
	if lt.Properties["marginPct"].Sensitivity != spec.SensConfidential {
		t.Fatalf("expected CONFIDENTIAL sensitivity on edge property, got %s", lt.Properties["marginPct"].Sensitivity)
	}
	refs, _ := ont.DerivedSources("Supplier", "secretMarginSum")
	if len(refs) != 1 || refs[0].Type != "link:supplierPart" || refs[0].Field != "marginPct" {
		t.Fatalf("unexpected DerivedSources: %+v", refs)
	}
}

func TestLinkPropertyMaskingPolicyAndDerivedEdgeAggregateErrors(t *testing.T) {
	// 1. LT010: LAST4 maskMode on non-string edge property + invalid combine
	files, _ := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: supply\n  displayName: Supply\n  connectors:\n    erp: { kind: postgres, dsnRef: env://ERP_DSN }\n")},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: A
    displayName: A
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      badDerived:
        type: double
        derived:
          aggregate:
            link: bs
            op: sum
            property: id
            edgeProperty: weight
  - apiName: B
    displayName: B
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: abLink
    displayName: AB
    from: { objectType: A, apiName: bs, cardinality: MANY }
    to: { objectType: B, apiName: as, cardinality: MANY }
    joinTable:
      connector: erp
      table: ab_join
      fromColumn: a_id
      toColumn: b_id
    properties:
      weight:
        type: double
        maskingPolicy:
          combine: ALL
          maskMode: LAST4
          rules:
            - "'admin' IN actor.groups"
`)},
	}, "mem")
	_, cd := spec.Compile(files)
	var codes []string
	for _, d := range cd {
		codes = append(codes, d.Code)
	}
	if !slices.Contains(codes, "LT010") {
		t.Fatalf("expected LT010 diagnostic for LAST4 on numeric edge property, got %v", codes)
	}
	if !slices.Contains(codes, "OT019") {
		t.Fatalf("expected OT019 diagnostic for mutually exclusive property + edgeProperty, got %v", codes)
	}

	// 2. LT010: unknown edge property referenced in maskingPolicy expression
	files2, _ := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: supply\n  displayName: Supply\n  connectors:\n    erp: { kind: postgres, dsnRef: env://ERP_DSN }\n")},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: A
    displayName: A
    primaryKey: id
    titleProperty: id
    properties: { id: { type: string, required: true } }
  - apiName: B
    displayName: B
    primaryKey: id
    titleProperty: id
    properties: { id: { type: string, required: true } }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: abLink
    displayName: AB
    from: { objectType: A, apiName: bs, cardinality: MANY }
    to: { objectType: B, apiName: as, cardinality: MANY }
    joinTable:
      connector: erp
      table: ab_join
      fromColumn: a_id
      toColumn: b_id
    properties:
      note:
        type: string
        maskingPolicy:
          combine: ALL
          maskMode: NULL
          rules:
            - "missingCol == 'x'"
`)},
	}, "mem")
	_, cd2 := spec.Compile(files2)
	foundLT010 := false
	for _, d := range cd2 {
		if d.Code == "LT010" && strings.Contains(d.Message, "missingCol") {
			foundLT010 = true
		}
	}
	if !foundLT010 {
		t.Fatalf("expected LT010 diagnostic mentioning missingCol, got %v", cd2)
	}
}
