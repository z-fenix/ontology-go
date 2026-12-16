package schemacheck

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func validator(t *testing.T) *Validator {
	t.Helper()
	v, err := New()
	if err != nil {
		t.Fatalf("compile schemas: %v", err)
	}
	return v
}

func TestExamplesConform(t *testing.T) {
	v := validator(t)
	for _, dir := range []string{"../../examples/ontology", "../../loadtest/ontology-overlay"} {
		files, diags := spec.LoadFS(os.DirFS(dir), dir)
		if diags.HasErrors(false) || len(files) == 0 {
			t.Fatalf("%s: %v (%d files)", dir, diags, len(files))
		}
		for _, d := range v.Check(files) {
			t.Errorf("%s", d)
		}
	}
}

func check(t *testing.T, body string) spec.Diagnostics {
	t.Helper()
	files, diags := spec.LoadFS(fstest.MapFS{"f.yaml": {Data: []byte(body)}}, "mem")
	if diags.HasErrors(false) {
		t.Fatalf("load: %v", diags)
	}
	return validator(t).Check(files)
}

func TestViolations(t *testing.T) {
	cases := []struct {
		name, body string
		line       int
		path       string
	}{
		{"unknown field", "objectType:\n  apiName: WorkOrder\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: string\n  pkReus: allow\n", 1, "objectType"},
		{"bad property type", "objectType:\n  apiName: WorkOrder\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: { type: strng, required: true }\n", 6, "objectType.properties.id.type"},
		{"lowercase type name", "objectType:\n  apiName: workOrder\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: string\n", 2, "objectType.apiName"},
		{"two kinds", "webhooks: []\nmigrations: []\n", 1, ""},
		{"rules and function", "actionType:\n  apiName: doIt\n  rules:\n    - deleteObject: { object: \"{{x}}\" }\n  function: { runtime: go, ref: f }\n", 1, "actionType"},
		{"rename without to", "migrations:\n  - { type: renameProperty, objectType: WorkOrder, from: tailNo }\n", 2, "migrations.0"},
		{"plain secret", "webhooks:\n  - name: w\n    method: POST\n    url: https://x\n    auth: { type: bearer, secretRef: plain }\n", 5, "webhooks.0.auth.secretRef"},
		{"pkReuse value", "objectType:\n  apiName: WorkOrder\n  primaryKey: id\n  titleProperty: id\n  pkReuse: sometimes\n  properties:\n    id: string\n", 5, "objectType.pkReuse"},
	}
	for _, tc := range cases {
		diags := check(t, tc.body)
		if len(diags) == 0 {
			t.Errorf("%s: no violation reported", tc.name)
			continue
		}
		found := false
		for _, d := range diags {
			if d.Code != Code || d.Severity != spec.SevError || d.Pos.File != "mem/f.yaml" {
				t.Errorf("%s: diagnostic %+v", tc.name, d)
			}
			if d.Path == tc.path && d.Pos.Line == tc.line {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: want a violation at %q line %d, got %v", tc.name, tc.path, tc.line, diags)
		}
	}
}

func TestYAML11BooleansStayStrings(t *testing.T) {
	// `on` is a key in permission and foreignKey; it must not become a boolean.
	body := "linkTypes:\n  - apiName: aircraftWorkOrders\n    from: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }\n" +
		"    to: { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }\n    foreignKey: { on: WorkOrder, property: tailNumber }\n"
	if diags := check(t, body); len(diags) != 0 {
		t.Errorf("diagnostics = %v", diags)
	}
}

func TestMessagesAreReadable(t *testing.T) {
	diags := check(t, "objectTyp: {}\n")
	if len(diags) == 0 || !strings.Contains(strings.ToLower(diags[0].Message), "objecttyp") {
		t.Errorf("diagnostics = %v", diags)
	}
}

func TestSharedPropertiesInterfaceLinksAndDerivedSchemas(t *testing.T) {
	valid := []string{
		"sharedProperties:\n  - { apiName: baseAirport, type: string, sensitivity: INTERNAL }\n",
		"interfaceType:\n  apiName: BaseAsset\n  properties:\n    baseAirport: { sharedProperty: baseAirport, required: true }\n  links:\n    - { apiName: orders, target: WorkOrder, cardinality: MANY }\n",
		"objectType:\n  apiName: Aircraft\n  primaryKey: tailNumber\n  titleProperty: tailNumber\n  properties:\n    tailNumber: { type: string, required: true }\n    baseAirport: { sharedProperty: baseAirport }\n    secret: { type: string, sensitivity: CONFIDENTIAL, visibleToRelation: can_ground }\n    cnt:\n      type: long\n      derived:\n        aggregate: { link: orders, op: count, where: { field: status, eq: OPEN } }\n",
		"actionType:\n  apiName: closeOrder\n  actionLog: true\n  rules:\n    - deleteObject: { object: \"{{wo}}\" }\n",
	}
	for i, doc := range valid {
		if diags := check(t, doc); len(diags) != 0 {
			t.Errorf("valid #%d failed schema check: %v", i, diags)
		}
	}
}

func TestFunctionTypesStructAndDatasourceSchemas(t *testing.T) {
	valid := []string{
		"ontology:\n  apiName: mro\n  connectors:\n    cdc: { kind: kafka, dsnRef: env://KAFKA, topic: mro.events, group: ix }\n    lake: { kind: s3_parquet, bucket: mro, prefix: p/, region: us-east-1 }\n",
		"objectType:\n  apiName: ManualDoc\n  primaryKey: docId\n  titleProperty: docId\n  properties:\n    docId: { type: string, required: true }\n    meta:\n      type: struct\n      fields:\n        hangar: { type: string, required: true }\n        coords: geopoint\n",
		"functionType:\n  apiName: calcDelay\n  description: Compute delay\n  webhooks: [weather]\n  ai: { exposeToAgents: true }\n  parameters:\n    docs: { type: \"objectSet<ManualDoc>\", required: true }\n  output:\n    type: struct\n    fields:\n      minutes: { type: integer, required: true }\n  function: { runtime: python, ref: calc_delay }\n",
	}
	for i, doc := range valid {
		if diags := check(t, doc); len(diags) != 0 {
			t.Errorf("function/struct/datasource valid #%d failed schema check: %v", i, diags)
		}
	}
}
