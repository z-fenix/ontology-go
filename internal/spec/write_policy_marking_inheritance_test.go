package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestMarkingInheritanceAndWritePolicyCompileOT038(t *testing.T) {
	validFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: gov_demo
  displayName: Governance Demo
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: ParentCase
    primaryKey: id
    titleProperty: id
    markings: ["COMPARTMENT:FINANCE"]
    properties:
      id: { type: string, required: true }
      department: string
  - apiName: ChildNote
    primaryKey: id
    titleProperty: id
    markingInheritance:
      defaultMarkings: ["COMPARTMENT:PII"]
      inheritFromLinks: ["parentCase"]
    writePolicy:
      combine: ALL
      bypassRoles: ["sys_admin"]
      rules:
        - operations: ["CREATE", "MODIFY"]
          expr: "department == actor.department"
          description: "Only members of the same department may create or modify notes"
        - operations: ["DELETE"]
          expr: "'approvers' IN actor.groups"
    properties:
      id: { type: string, required: true }
      caseId: string
      department: string
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: childNoteToParentCase
    from: { objectType: ChildNote, apiName: parentCase, cardinality: ONE }
    to: { objectType: ParentCase, apiName: notes, cardinality: MANY }
    foreignKey: { on: ChildNote, property: caseId }
`)},
	}
	files, loadDiags := spec.LoadFS(validFS, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	sc, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := sc.Check(files); sdiags.HasErrors(false) {
		t.Fatalf("unexpected schema errors: %v", sdiags)
	}
	ot := ont.ObjectTypes["ChildNote"]
	if ot.MarkingInheritance == nil || len(ot.MarkingInheritance.DefaultMarkings) != 1 || ot.MarkingInheritance.DefaultMarkings[0] != "COMPARTMENT:PII" {
		t.Fatalf("unexpected normalized defaultMarkings: %+v", ot.MarkingInheritance)
	}
	if len(ot.MarkingInheritance.InheritFromLinks) != 1 || ot.MarkingInheritance.InheritFromLinks[0] != "parentCase" {
		t.Fatalf("unexpected inheritFromLinks: %+v", ot.MarkingInheritance)
	}
	if ot.WritePolicy == nil || len(ot.WritePolicy.Rules) != 2 || ot.WritePolicy.Rules[0].Operations[0] != "CREATE" {
		t.Fatalf("unexpected normalized writePolicy: %+v", ot.WritePolicy)
	}

	// Negative case: invalid marking token, unknown link, invalid writePolicy operation, unknown property, invalid actor attribute.
	badFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: gov_bad
  displayName: Governance Bad
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: ChildNote
    primaryKey: id
    titleProperty: id
    markingInheritance:
      defaultMarkings: ["INVALID_TOKEN"]
      inheritFromLinks: ["missingLink"]
    writePolicy:
      combine: INVALID
      rules:
        - operations: ["UPSERT"]
          expr: "unknownProp == actor.secretField"
    properties:
      id: { type: string, required: true }
`)},
	}
	badFiles, badLoadDiags := spec.LoadFS(badFS, ".")
	if badLoadDiags.HasErrors(false) {
		t.Fatalf("LoadFS bad: %v", badLoadDiags)
	}
	_, badDiags := spec.Compile(badFiles)
	ot038Count := 0
	for _, d := range badDiags {
		if d.Code == "OT038" && d.Severity == spec.SevError {
			ot038Count++
		}
	}
	if ot038Count < 5 {
		t.Fatalf("expected >=5 OT038 diagnostics, got %d: %v", ot038Count, badDiags)
	}
}
