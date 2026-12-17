package spec

import (
	"testing"
)

func TestCompileMarkingsTenantScopeAndDerivedPropagation(t *testing.T) {
	files := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: cbac_demo
  displayName: CBAC Demo
`,
		"shared-properties.yaml": `
sharedProperties:
  - apiName: sensitiveCost
    type: double
    sensitivity: CONFIDENTIAL
    markings:
      - COMPARTMENT:FINANCE
`,
		"object-types/items.yaml": `
objectTypes:
  - apiName: Airport
    displayName: Airport
    primaryKey: code
    titleProperty: code
    tenantScope: SHARED
    properties:
      code: { type: string, required: true }
  - apiName: Ledger
    displayName: Ledger
    primaryKey: id
    titleProperty: title
    tenantScope: TENANT_ISOLATED
    markings:
      - EXPORT_CONTROL:CN_ONLY
    properties:
      id: { type: string, required: true }
      title: { type: string }
      cost: { sharedProperty: sensitiveCost }
  - apiName: Summary
    displayName: Summary
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      ledgerId: { type: string }
      pulledCost:
        type: double
        derived:
          select:
            link: ledger
            property: cost
`,
		"link-types/links.yaml": `
linkTypes:
  - apiName: summaryLedger
    from: { objectType: Summary, apiName: ledger, cardinality: ONE }
    to: { objectType: Ledger, apiName: summaries, cardinality: MANY }
    foreignKey: { on: Summary, property: ledgerId }
`,
	}
	ont, diags := compileMap(t, files)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v (%v)", diags.Codes(), diags)
	}
	if ont.ObjectTypes["Airport"].TenantScope != TenantScopeShared {
		t.Fatalf("Airport.TenantScope = %q, want SHARED", ont.ObjectTypes["Airport"].TenantScope)
	}
	ledger := ont.ObjectTypes["Ledger"]
	if len(ledger.Markings) != 1 || ledger.Markings[0] != "EXPORT_CONTROL:CN_ONLY" {
		t.Fatalf("Ledger.Markings = %v", ledger.Markings)
	}
	if cost := ledger.Properties["cost"]; len(cost.Markings) != 1 || cost.Markings[0] != "COMPARTMENT:FINANCE" || cost.Indexable() {
		t.Fatalf("Ledger.cost should inherit COMPARTMENT:FINANCE and not be indexable: %+v", cost)
	}
	pulled := ont.ObjectTypes["Summary"].Properties["pulledCost"]
	if len(pulled.Markings) != 2 || pulled.Markings[0] != "COMPARTMENT:FINANCE" || pulled.Markings[1] != "EXPORT_CONTROL:CN_ONLY" {
		t.Fatalf("Derived property pulledCost should inherit union of target type + source property markings, got %v", pulled.Markings)
	}
}
