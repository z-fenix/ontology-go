package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestEntityResolutionCompileOT039(t *testing.T) {
	goodFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mdm_good
  displayName: MDM Good
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: name
    entityResolution:
      enabled: true
      threshold: 0.72
      matchFields:
        - property: code
          weight: 0.5
          matcher: exact
        - property: name
          weight: 0.4
        - property: taxId
          weight: 0.1
          matcher: levenshtein
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      name: { type: string, required: true }
      taxId: string
`)},
	}
	files, diags := spec.LoadFS(goodFS, ".")
	if diags.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", diags)
	}
	compiled, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", cdiags)
	}
	er := compiled.ObjectTypes["Supplier"].EntityResolution
	if er == nil || !er.Enabled || er.Threshold != 0.72 || len(er.MatchFields) != 3 {
		t.Fatalf("unexpected entityResolution: %+v", er)
	}
	if er.MatchFields[1].Matcher != "trigram" {
		t.Fatalf("expected default matcher trigram for string property, got %q", er.MatchFields[1].Matcher)
	}

	badFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mdm_bad
  displayName: MDM Bad
  connectors:
    ext_db:
      type: postgres
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: VirtualVendor
    primaryKey: id
    titleProperty: name
    datasource:
      connector: ext_db
      mode: VIRTUAL
      table: vendors
    entityResolution:
      enabled: true
      threshold: 1.5
      matchFields:
        - property: unknownProp
          weight: 0
          matcher: bogus
        - property: count
          weight: 0.5
          matcher: trigram
        - property: tags
          weight: 0.5
          matcher: exact
    properties:
      id: { type: string, required: true }
      name: string
      count: integer
      tags: array<string>
`)},
	}
	badFiles, badLoad := spec.LoadFS(badFS, ".")
	if badLoad.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", badLoad)
	}
	_, badDiags := spec.Compile(badFiles)
	ot039 := 0
	for _, d := range badDiags {
		if d.Code == "OT039" && d.Severity == spec.SevError {
			ot039++
		}
	}
	if ot039 < 5 {
		t.Fatalf("expected >=5 OT039 diagnostics, got %d: %v", ot039, badDiags)
	}
}
