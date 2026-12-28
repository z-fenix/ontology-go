package spec

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// woV1 is the active version used by the migration tests.
const woV1 = `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    tailNo: { type: string }
    priority: { type: integer }
    cost: { type: "decimal(10,2)" }
  datasource: { connector: mro_db, table: public.wo }
`

// woV2 renames tailNo to tailNumber, widens priority and cost, and adds a required property.
const woV2 = `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    tailNumber: { type: string }
    priority: { type: long }
    cost: { type: "decimal(14,2)" }
    shift: { type: string, required: true }
  datasource:
    connector: mro_db
    table: public.wo
    columnMapping: { tailNumber: tail_no }
`

const migrationsV2 = `migrations:
  - { type: renameProperty, objectType: WorkOrder, from: tailNo, to: tailNumber }
  - { type: castProperty, objectType: WorkOrder, property: priority }
  - { type: castProperty, objectType: WorkOrder, property: cost }
  - { type: backfill, objectType: WorkOrder, property: shift, default: DAY }
  - { type: dropAllEdits, objectType: WorkOrder, id: reset-2026-11 }
`

func mustCompile(t *testing.T, files map[string]string) *CompiledOntology {
	t.Helper()
	ont, diags := compileMap(t, withOntology(files))
	if diags.HasErrors(false) {
		t.Fatalf("compile: %v", diags)
	}
	ont.Version = 1
	return ont
}

func TestMigrationsCompile(t *testing.T) {
	ont, diags := compileMap(t, withOntology(map[string]string{"wo.yaml": woV2, "migrations.yaml": migrationsV2}))
	if diags.HasErrors(false) || hasCode(diags, "MG003") {
		t.Fatalf("diagnostics: %v", diags)
	}
	if len(ont.Migrations) != 5 || ont.Migrations[0].Pos.Line == 0 {
		t.Fatalf("migrations = %+v", ont.Migrations)
	}
	if k := ont.Migrations[4].Key(); k != "id:reset-2026-11" {
		t.Errorf("key with id = %q", k)
	}
	if k := ont.Migrations[0].Key(); k != "renameProperty:WorkOrder::tailNo:tailNumber" {
		t.Errorf("key = %q", k)
	}
}

func TestMigrationCompileErrors(t *testing.T) {
	cases := map[string]string{
		"unknown type":         `{ type: renameColumn, objectType: WorkOrder }`,
		"missing objectType":   `{ type: dropProperty, property: x }`,
		"unknown object type":  `{ type: dropProperty, objectType: WorkOrdr, property: x }`,
		"rename target absent": `{ type: renameProperty, objectType: WorkOrder, from: tailNumber, to: tailNo }`,
		"rename source kept":   `{ type: renameProperty, objectType: WorkOrder, from: priority, to: tailNumber }`,
		"rename primary key":   `{ type: renameProperty, objectType: WorkOrder, from: woId, to: id }`,
		"drop still declared":  `{ type: dropProperty, objectType: WorkOrder, property: priority }`,
		"cast unknown":         `{ type: castProperty, objectType: WorkOrder, property: nope }`,
		"backfill no default":  `{ type: backfill, objectType: WorkOrder, property: shift }`,
		"backfill bad default": `{ type: backfill, objectType: WorkOrder, property: priority, default: high }`,
		"drop type still here": `{ type: dropObjectType, objectType: WorkOrder }`,
		"rename object type":   `{ type: renameObjectType, objectType: WorkOrder, from: A, to: B }`,
		"unknown field":        `{ type: dropProperty, objectType: WorkOrder, property: gone, propery: x }`,
	}
	for name, item := range cases {
		_, diags := compileMap(t, withOntology(map[string]string{"wo.yaml": woV2, "m.yaml": "migrations:\n  - " + item + "\n"}))
		want := "MG001"
		switch name {
		case "unknown field":
			want = "G005"
		case "rename object type":
			want = "MG005"
		}
		if !hasCode(diags, want) {
			t.Errorf("%s: want %s, got %v", name, want, diags.Codes())
		}
	}
	dup := "migrations:\n  - { type: dropProperty, objectType: WorkOrder, property: gone }\n  - { type: dropProperty, objectType: WorkOrder, property: gone }\n"
	if _, diags := compileMap(t, withOntology(map[string]string{"wo.yaml": woV2, "m.yaml": dup})); !hasCode(diags, "MG001") {
		t.Errorf("duplicate migration: %v", diags.Codes())
	}
	noSource := replace(woV2, "  datasource:\n    connector: mro_db\n    table: public.wo\n    columnMapping: { tailNumber: tail_no }\n", "")
	drop := "migrations:\n  - { type: dropAllEdits, objectType: WorkOrder }\n"
	if _, diags := compileMap(t, withOntology(map[string]string{"wo.yaml": noSource, "m.yaml": drop})); !hasCode(diags, "MG001") {
		t.Errorf("dropAllEdits without datasource: %v", diags.Codes())
	}
}

func TestRenameWarnsAboutSourceColumn(t *testing.T) {
	noMapping := replace(woV2, "    columnMapping: { tailNumber: tail_no }\n", "")
	_, diags := compileMap(t, withOntology(map[string]string{"wo.yaml": noMapping, "m.yaml": migrationsV2}))
	if diags.HasErrors(false) || !hasCode(diags, "MG003") {
		t.Errorf("want only an MG003 warning, got %v", diags)
	}
}

func TestPlanMigrations(t *testing.T) {
	v1 := mustCompile(t, map[string]string{"wo.yaml": woV1})
	v2 := mustCompile(t, map[string]string{"wo.yaml": woV2, "m.yaml": migrationsV2})

	missing := MigrationCoverage(Diff(v1, v2), v2.Migrations)
	if len(missing) != 0 {
		t.Fatalf("rename/cast/backfill should cover every breaking change, missing %+v", missing)
	}
	plan := PlanMigrations(v1, v2)
	if len(plan.Diagnostics) != 0 || len(plan.Apply) != 5 {
		t.Fatalf("plan = %+v", plan)
	}

	// Publishing the same sources again on top of v2: everything but dropAllEdits is done.
	again := PlanMigrations(v2, v2)
	if len(again.Apply) != 1 || again.Apply[0].Type != MigDropAllEdits || len(again.Skipped) != 4 {
		t.Fatalf("re-plan = %+v", again)
	}
	if again.Diagnostics.HasErrors(false) || len(again.Diagnostics) != 4 || again.Diagnostics[0].Code != "MG002" {
		t.Errorf("re-plan diagnostics = %v", again.Diagnostics)
	}

	// First publish: nothing is stored yet.
	if first := PlanMigrations(nil, v2); len(first.Apply) != 1 || len(first.Skipped) != 4 {
		t.Errorf("first publish = %+v", first)
	}
}

func TestPlanMigrationsRejectsMismatches(t *testing.T) {
	// A rename whose source does not exist in the active version.
	v1 := mustCompile(t, map[string]string{"wo.yaml": woV1})
	v2 := mustCompile(t, map[string]string{"wo.yaml": woV2,
		"m.yaml": "migrations:\n  - { type: renameProperty, objectType: WorkOrder, from: tailNum, to: tailNumber }\n"})
	if plan := PlanMigrations(v1, v2); !plan.Diagnostics.HasErrors(false) || plan.Diagnostics[0].Code != "MG001" {
		t.Errorf("rename of a missing property: %v", plan.Diagnostics)
	}

	// A cast that narrows (string -> integer).
	active := replace(woV1, "priority: { type: integer }", "priority: { type: string }")
	next := replace(woV1, "priority: { type: integer }", "priority: { type: integer }\n    note: { type: string }")
	v1 = mustCompile(t, map[string]string{"wo.yaml": active})
	v2 = mustCompile(t, map[string]string{"wo.yaml": next,
		"m.yaml": "migrations:\n  - { type: castProperty, objectType: WorkOrder, property: priority }\n"})
	if plan := PlanMigrations(v1, v2); !plan.Diagnostics.HasErrors(false) || plan.Diagnostics[0].Code != "MG001" {
		t.Errorf("narrowing cast: %v", plan.Diagnostics)
	}
}

func TestRenameWithTypeChangeIsRejected(t *testing.T) {
	v1 := mustCompile(t, map[string]string{"wo.yaml": woV1})
	wo := replace(woV2, "tailNumber: { type: string }", "tailNumber: { type: long }")
	v2 := mustCompile(t, map[string]string{"wo.yaml": wo,
		"m.yaml": "migrations:\n  - { type: renameProperty, objectType: WorkOrder, from: tailNo, to: tailNumber }\n"})
	if plan := PlanMigrations(v1, v2); !plan.Diagnostics.HasErrors(false) {
		t.Errorf("a rename that changes the type must be MG001: %+v", plan)
	}
}

func TestWideningCast(t *testing.T) {
	dec := func(p, s int) TypeRef { return TypeRef{Base: TDecimal, Precision: p, Scale: s} }
	for _, tc := range []struct {
		from, to TypeRef
		want     bool
	}{
		{TypeRef{Base: TInteger}, TypeRef{Base: TLong}, true},
		{TypeRef{Base: TLong}, TypeRef{Base: TInteger}, false},
		{dec(10, 2), dec(14, 2), true},
		{dec(10, 2), dec(10, 4), false},
		{dec(10, 2), dec(14, 4), true},
		{TypeRef{Base: TString}, TypeRef{Base: TInteger}, false},
	} {
		if got := WideningCast(tc.from, tc.to); got != tc.want {
			t.Errorf("%s -> %s = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestPKReuseSetting(t *testing.T) {
	forbid := replace(woV1, "  titleProperty: id\n", "  titleProperty: id\n  pkReuse: forbid\n")
	ont := mustCompile(t, map[string]string{"wo.yaml": forbid})
	if ont.ObjectTypes["WorkOrder"].AllowsPKReuse() {
		t.Error("pkReuse: forbid not compiled")
	}
	if ont := mustCompile(t, map[string]string{"wo.yaml": woV1}); !ont.ObjectTypes["WorkOrder"].AllowsPKReuse() {
		t.Error("the default must allow reuse")
	}
	bad := replace(woV1, "  titleProperty: id\n", "  titleProperty: id\n  pkReuse: never\n")
	if _, diags := compileMap(t, withOntology(map[string]string{"wo.yaml": bad})); !hasCode(diags, "OT016") {
		t.Errorf("invalid pkReuse: %v", diags.Codes())
	}
}

// TestEveryCodeHasARule keeps DiagRules (SARIF metadata, README) in sync with the codes in use.
func TestEveryCodeHasARule(t *testing.T) {
	known := map[string]bool{}
	for _, r := range DiagRules {
		if known[r.Code] {
			t.Errorf("duplicate rule %s", r.Code)
		}
		known[r.Code] = true
	}
	re := regexp.MustCompile(`"([A-Z]{1,3}\d{3})"`)
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			if !known[m[1]] {
				t.Errorf("%s uses %s, which has no entry in DiagRules", e.Name(), m[1])
			}
		}
	}
}

// TestReadmeListsEveryRule keeps the rule table of the README in sync with DiagRules.
func TestReadmeListsEveryRule(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range DiagRules {
		level := "错误"
		if r.Severity == SevWarning {
			level = "警告"
		}
		row := fmt.Sprintf("| %s | %s | %s：%s |\n", r.Code, level, r.Title, r.Description)
		if !strings.Contains(string(readme), row) {
			t.Errorf("README.md lacks the row\n%s", row)
		}
	}
}
