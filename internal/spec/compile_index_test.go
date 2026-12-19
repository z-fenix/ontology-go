package spec

import (
	"strings"
	"testing"
)

const indexedType = `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true, constraints: { maxLength: 40 } }
    status: { type: string, valueType: Status }
    note: string
    code: { type: string, constraints: { maxLength: 400 } }
    ref: { type: string, constraints: { maxLength: 201 } }
    priority: integer
    cost: "decimal(14,2)"
    closed: boolean
    dueAt: timestamp
    tags: "array<string>"
    place: geopoint
    emb: { type: vector(8), derivedFrom: note }
    total: { type: integer, derived: { expr: { op: add, args: [{ property: priority }, { literal: 1 }] } } }
  datasource: { connector: mro_db, table: public.wo }
`

func compileIndexes(t *testing.T, indexes string) (*CompiledOntology, Diagnostics) {
	t.Helper()
	return compileMap(t, withOntology(map[string]string{
		"vt.yaml": "valueTypes:\n  - { apiName: Status, baseType: string, constraints: { enum: [OPEN, CLOSED] } }\n",
		"wo.yaml": indexedType + "  indexes:\n" + indexes,
	}))
}

func TestDeclaredIndexesCompile(t *testing.T) {
	ont, diags := compileIndexes(t, `    - fields: [{ field: status }, { field: priority, direction: desc }]
    - fields: [{ field: status }, { field: priority, direction: asc }]
    - { fields: [{ field: closed }, { field: cost }, { field: dueAt }, { field: code }] }
`)
	if len(diags) != 0 {
		t.Fatalf("diagnostics: %v", diags)
	}
	var got []string
	for _, ix := range ont.ObjectTypes["WorkOrder"].Indexes {
		got = append(got, ix.String())
	}
	if want := "status, priority desc | status, priority | closed, cost, dueAt, code"; strings.Join(got, " | ") != want {
		t.Errorf("indexes = %s, want %s", strings.Join(got, " | "), want)
	}
}

func TestInvalidIndexDeclarations(t *testing.T) {
	for name, tc := range map[string]struct{ indexes, code, message string }{
		"no fields":         {"    - fields: []\n", "OT031", "1 to 8 fields"},
		"too many fields":   {"    - fields: [" + strings.Repeat("{ field: status }, ", 9) + "]\n", "OT031", "1 to 8 fields"},
		"unknown field":     {"    - fields: [{ field: priorty }]\n", "OT031", "priority"},
		"field twice":       {"    - fields: [{ field: status }, { field: status, direction: desc }]\n", "OT031", "more than once"},
		"computed field":    {"    - fields: [{ field: total }]\n", "OT031", "computed"},
		"vector":            {"    - fields: [{ field: emb }]\n", "OT031", "cannot sort by"},
		"array":             {"    - fields: [{ field: tags }]\n", "OT031", "cannot sort by"},
		"geopoint":          {"    - fields: [{ field: place }]\n", "OT031", "cannot sort by"},
		"direction":         {"    - fields: [{ field: status, direction: down }]\n", "OT031", "asc or desc"},
		"same index twice":  {"    - fields: [{ field: status }]\n    - fields: [{ field: status, direction: asc }]\n", "OT031", "already has"},
		"misspelled key":    {"    - fields: [{ field: status, order: desc }]\n", "G005", "order"},
		"key and unbounded": {"    - fields: [{ field: id }, { field: note }]\n", "OT032", "note has no maxLength"},
		"unbounded string":  {"    - fields: [{ field: note }]\n", "OT032", "note has no maxLength"},
		"too long together": {"    - fields: [{ field: code }, { field: ref }]\n", "OT032", "601 characters"},
	} {
		t.Run(name, func(t *testing.T) {
			_, diags := compileIndexes(t, tc.indexes)
			if len(diags) != 1 || diags[0].Code != tc.code || !strings.Contains(diags[0].Message, tc.message) {
				t.Fatalf("diagnostics = %v, want one %s with %q", diags, tc.code, tc.message)
			}
			if !strings.HasSuffix(diags[0].Pos.File, "wo.yaml") || diags[0].Pos.Line < 21 {
				t.Errorf("position = %v, want the index", diags[0].Pos)
			}
			if blocks := diags.HasErrors(false); blocks != (tc.code != "OT032") {
				t.Errorf("blocks publishing: %v", blocks)
			}
		})
	}
	_, diags := compileMap(t, withOntology(map[string]string{
		"a.yaml": replace(aircraftOK, "table: public.aircraft", "table: public.aircraft\n    mode: VIRTUAL") + "  indexes: [{ fields: [{ field: baseAirport }] }]\n"}))
	if !hasCode(diags, "OT031") {
		t.Errorf("index on a virtual table: %v", diags)
	}
}

func TestDiffDeclaredIndexes(t *testing.T) {
	compile := func(indexes string) *CompiledOntology {
		ont, diags := compileIndexes(t, indexes)
		if diags.HasErrors(false) {
			t.Fatal(diags)
		}
		return ont
	}
	v1 := compile("    - fields: [{ field: status }]\n    - fields: [{ field: priority }]\n")
	v2 := compile("    - fields: [{ field: priority, direction: desc }]\n    - fields: [{ field: status }]\n")
	cs := Diff(v1, v2)
	if len(cs.Changes) != 2 || cs.HasBreaking() {
		t.Fatalf("changes = %+v", cs.Changes)
	}
	if k := kinds(cs); !strings.Contains(k[AddIndex].Detail, "priority desc") || k[DropIndex].Path != "objectTypes.WorkOrder.indexes" {
		t.Errorf("changes = %+v", cs.Changes)
	}
	if first := kinds(Diff(nil, v1)); first[AddIndex].Kind == "" {
		t.Error("the first publish does not mention its indexes")
	}
}
