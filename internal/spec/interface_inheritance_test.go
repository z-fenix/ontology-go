package spec

import (
	"slices"
	"testing"
)

func TestInterfaceInheritanceDAG(t *testing.T) {
	t.Run("diamond multiple inheritance, covariant narrowing, and transitive implements", func(t *testing.T) {
		ont, diags := compileMap(t, withOntology(map[string]string{
			"interfaces/all.yaml": `interfaceTypes:
  - apiName: Asset
    properties:
      serialNumber: { type: string, required: true }
      status: string
    links:
      - apiName: owner
        target: "@Party"
        cardinality: ONE
  - apiName: Party
    properties:
      displayLabel: { type: string, required: true }
  - apiName: OrganizationParty
    extends: [Party]
    properties:
      orgCode: { type: string, required: true }
  - apiName: Trackable
    extends: [Asset]
    properties:
      location: string
  - apiName: MaintainedAsset
    extends: [Asset, Trackable]
    properties:
      status: { type: string, required: true }
      nextServiceDate: date
    links:
      - apiName: owner
        target: "@OrganizationParty"
        cardinality: ONE
`,
			"objects/all.yaml": `objectTypes:
  - apiName: Department
    primaryKey: id
    titleProperty: displayLabel
    implements: [OrganizationParty]
    properties:
      id: { type: string, required: true }
      displayLabel: { type: string, required: true }
      orgCode: { type: string, required: true }
  - apiName: Aircraft
    primaryKey: tailNumber
    titleProperty: tailNumber
    implements: [MaintainedAsset]
    properties:
      tailNumber: { type: string, required: true }
      serialNumber: { type: string, required: true }
      status: { type: string, required: true }
      location: string
      nextServiceDate: date
      ownerId: string
`,
			"links/all.yaml": `linkTypes:
  - apiName: aircraftOwner
    from: { objectType: Aircraft, apiName: owner, cardinality: ONE }
    to: { objectType: Department, apiName: aircrafts, cardinality: MANY }
    foreignKey: { on: Aircraft, property: ownerId }
`,
		}))
		if diags.HasErrors(false) {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		ma := ont.InterfaceTypes["MaintainedAsset"]
		if !ma.ExtendsInterface("Asset") || !ma.ExtendsInterface("Trackable") {
			t.Fatalf("expected MaintainedAsset ancestors [Asset, Trackable], got %v", ma.Ancestors)
		}
		if ma.Properties["serialNumber"] == nil || ma.Properties["serialNumber"].InheritedFrom != "Asset" {
			t.Fatalf("expected serialNumber inherited from Asset, got %+v", ma.Properties["serialNumber"])
		}
		if ma.Properties["location"] == nil || ma.Properties["location"].InheritedFrom != "Trackable" {
			t.Fatalf("expected location inherited from Trackable, got %+v", ma.Properties["location"])
		}
		if !ma.Properties["status"].Required || ma.Properties["status"].InheritedFrom != "" {
			t.Fatalf("expected covariant narrowed status required=true on MaintainedAsset, got %+v", ma.Properties["status"])
		}
		ac := ont.ObjectTypes["Aircraft"]
		for _, wantIf := range []string{"MaintainedAsset", "Asset", "Trackable"} {
			if !ac.ImplementsInterface(wantIf) {
				t.Fatalf("expected Aircraft to transitively implement %s, got implements=%v", wantIf, ac.Implements)
			}
		}
		if !slices.Equal(ac.DirectImplements, []string{"MaintainedAsset"}) {
			t.Fatalf("expected DirectImplements=[MaintainedAsset], got %v", ac.DirectImplements)
		}
		// Verify lineage EXTENDS edges.
		foundExt := false
		for _, e := range ont.Lineage.Edges {
			if e.From == "iface:Asset" && e.To == "iface:MaintainedAsset" && e.Relation == "EXTENDS" {
				foundExt = true
			}
		}
		if !foundExt {
			t.Fatal("missing EXTENDS lineage edge iface:Asset -> iface:MaintainedAsset")
		}
	})

	t.Run("detects circular inheritance (IF005)", func(t *testing.T) {
		_, diags := compileMap(t, withOntology(map[string]string{
			"interfaces/cycle.yaml": `interfaceTypes:
  - apiName: Alpha
    extends: [Beta]
    properties: { a: string }
  - apiName: Beta
    extends: [Alpha]
    properties: { b: string }
`,
		}))
		if !hasCode(diags, "IF005") {
			t.Fatalf("expected IF005 for circular inheritance, got %v", diags)
		}
	})

	t.Run("detects property type conflict and required relaxation (IF006)", func(t *testing.T) {
		_, diags := compileMap(t, withOntology(map[string]string{
			"interfaces/conflict.yaml": `interfaceTypes:
  - apiName: BaseA
    properties:
      code: { type: string, required: true }
      score: integer
  - apiName: BaseB
    properties:
      score: double
  - apiName: BadChild
    extends: [BaseA, BaseB]
    properties:
      code: { type: string, required: false }
`,
		}))
		if !hasCode(diags, "IF006") {
			t.Fatalf("expected IF006 for type conflict and required relaxation, got %v", diags)
		}
	})
}
