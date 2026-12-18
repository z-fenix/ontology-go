package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestRestrictedViewCompileAndSchemaValidation(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: rv_test\n  displayName: RV Test\n")},
		"object-types/order.yaml": {Data: []byte(`objectType:
  apiName: SupplyOrder
  primaryKey: orderId
  titleProperty: orderId
  properties:
    orderId: { type: string, required: true }
    region: { type: string }
    ownerId: { type: string }
    riskScore: { type: integer }
  restrictedView:
    combine: ALL
    bypassRoles: [sys_admin, platform_admin]
    rules:
      - expr: "region == actor.attributes.region OR region IN actor.groups OR ownerId == actor.id"
        description: "Scope rows by region or ownership"
`)},
	}
	files, ldiags := spec.LoadFS(fsys, ".")
	if len(ldiags) != 0 {
		t.Fatalf("LoadFS: %+v", ldiags)
	}
	chk, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := chk.Check(files); len(sdiags) != 0 {
		t.Fatalf("schema check failed: %+v", sdiags)
	}
	ont, diags := spec.Compile(files)
	for _, d := range diags {
		if d.Severity == spec.SevError {
			t.Fatalf("unexpected error diagnostic: %+v", d)
		}
	}
	ot := ont.ObjectTypes["SupplyOrder"]
	if ot == nil || ot.RestrictedView == nil || len(ot.RestrictedView.Rules) != 1 {
		t.Fatalf("expected compiled restrictedView on SupplyOrder")
	}
	foundEdge := false
	for _, e := range ont.Lineage.Edges {
		if e.Relation == "RESTRICTED_VIEW_GOVERNS" && e.From == "prop:SupplyOrder.region" && e.To == "ot:SupplyOrder" {
			foundEdge = true
			break
		}
	}
	if !foundEdge {
		t.Fatalf("expected RESTRICTED_VIEW_GOVERNS lineage edge")
	}

	// Unknown property -> RV002; unknown actor path -> RV003
	badFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: rv_bad\n  displayName: RV Bad\n")},
		"object-types/order.yaml": {Data: []byte(`objectType:
  apiName: SupplyOrder
  primaryKey: orderId
  titleProperty: orderId
  properties:
    orderId: { type: string, required: true }
    region: { type: string }
  restrictedView:
    rules:
      - expr: "nonexistentProp == actor.secretField"
`)},
	}
	badFiles, _ := spec.LoadFS(badFS, ".")
	_, badDiags := spec.Compile(badFiles)
	hasRV002, hasRV003 := false, false
	for _, d := range badDiags {
		if d.Code == "RV002" {
			hasRV002 = true
		}
		if d.Code == "RV003" {
			hasRV003 = true
		}
	}
	if !hasRV002 || !hasRV003 {
		t.Fatalf("expected RV002 and RV003 diagnostics, got: %+v", badDiags)
	}
}
