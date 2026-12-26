package spec_test

import (
	"fmt"
	"strings"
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

// docFiles is an ontology with one object type, Doc, which has expr as the only rule of policy. datasource is the
// YAML of its datasource, if it has one.
func docFiles(policy, expr, datasource string) map[string]string {
	return map[string]string{
		"ontology.yaml": "ontology:\n  apiName: archive\n  displayName: Archive\n  connectors:\n    files_db: { kind: postgres, dsnRef: vault://files/db }\n",
		"doc.yaml": fmt.Sprintf(`objectType:
  apiName: Doc
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    owner: string
    approver: string
    level: integer
    pages: long
    score: double
    sealed: boolean
    signed: boolean
    day: date
    openedAt: timestamp
    tags: array<string>
    labels: array<string>
    codes: array<integer>
    flags: array<boolean>
    days: array<date>
    slots: array<timestamp>
  %s:
    rules:
      - expr: %q
%s`, policy, expr, datasource),
	}
}

// rulesThatCannotRun maps rules that the database cannot evaluate for the platform's own tables to what is reported.
var rulesThatCannotRun = map[string]string{
	// An array is no single value, and has neither an order nor a beginning.
	"tags == 'a'":                    `"tags" with a single value`,
	"tags != 'a'":                    `"tags" with a single value`,
	"'a' == tags":                    `"tags" with a single value`,
	"tags == 5":                      `"tags" with a single value`,
	"tags == actor.id":               `"tags" with a single value`,
	"actor.department != tags":       `"tags" with a single value`,
	"tags IN ('a')":                  `array property "tags" on its left-hand side`,
	"tags IN actor.groups":           `array property "tags" on its left-hand side`,
	"tags STARTS_WITH 'a'":           `array property "tags"`,
	"tags > 'a'":                     `array property "tags"`,
	"tags >= 'a'":                    `array property "tags"`,
	"tags < actor.id":                `array property "tags"`,
	"tags <= 'a'":                    `array property "tags"`,
	"'a' < tags":                     `array property "tags"`,
	"tags > labels":                  `array property "tags"`,
	"id == 'x' OR NOT (tags == 'a')": `"tags" with a single value`,

	// Only an array can be searched for another property, and only for one of the type of its elements.
	"owner CONTAINS approver":  `property "approver" on its right-hand side`,
	"owner STARTS_WITH id":     `property "id" on its right-hand side`,
	"tags STARTS_WITH owner":   `property "owner" on its right-hand side`,
	"owner IN approver":        `property "owner" in property "approver", which is no array`,
	"actor.id CONTAINS owner":  `property "owner" on its right-hand side`,
	"'ab' STARTS_WITH owner":   `property "owner" on its right-hand side`,
	"actor.groups CONTAINS id": `property "id" on its right-hand side`,
	"level IN tags":            `property "level" (integer) in property "tags" (array<string>)`,
	"codes CONTAINS owner":     `property "owner" (string) in property "codes" (array<integer>)`,
	"sealed IN codes":          `property "sealed" (boolean) in property "codes" (array<integer>)`,
	"tags IN labels":           `property "tags" (array<string>) in property "labels" (array<string>)`,
	"day IN slots":             `property "day" (date) in property "slots" (array<timestamp>)`,
	"openedAt IN slots":        `timestamp property "openedAt"`,
	"slots CONTAINS openedAt":  `timestamp property "openedAt"`,
	"days CONTAINS openedAt":   `property "openedAt" (timestamp) in property "days" (array<date>)`,

	// Properties of types that have nothing in common.
	"level == owner":     `"level" (integer) with property "owner" (string)`,
	"sealed == level":    `"sealed" (boolean) with property "level" (integer)`,
	"owner != day":       `"owner" (string) with property "day" (date)`,
	"openedAt > pages":   `"openedAt" (timestamp) with property "pages" (long)`,
	"tags == owner":      `"tags" (array<string>) with property "owner" (string)`,
	"score <= sealed":    `"score" (double) with property "sealed" (boolean)`,
	"NOT (day == level)": `"day" (date) with property "level" (integer)`,
}

func TestRestrictedViewRulesThatCannotRunInSQL(t *testing.T) {
	for expr, want := range rulesThatCannotRun {
		_, diags := compileMap(t, docFiles("restrictedView", expr, ""))
		var found spec.Diagnostics
		for _, d := range diags {
			if d.Severity == spec.SevError {
				found = append(found, d)
			}
		}
		if len(found) != 1 || found[0].Code != "RV004" || found[0].Path != "objectTypes.Doc.restrictedView.rules[0].expr" || !strings.Contains(found[0].Message, want) {
			t.Errorf("%s: got %v, want one RV004 with %s", expr, found, want)
		}
	}

	// Each comparison of a rule is reported.
	_, diags := compileMap(t, docFiles("restrictedView", "owner IN approver OR (level == owner AND id == actor.id)", ""))
	if got := strings.Count(strings.Join(diags.Codes(), " "), "RV004"); got != 2 {
		t.Errorf("a rule with two such comparisons: RV004 reported %d times: %v", got, diags)
	}
}

func TestRestrictedViewRulesThatRunInSQL(t *testing.T) {
	for _, expr := range []string{
		"tags CONTAINS 'a'",
		"tags CONTAINS actor.department",
		"NOT (tags CONTAINS 'a')",
		"'a' IN tags",
		"actor.id IN tags",
		"tags == null",
		"tags != null",
		"null == tags",
		"tags == ('a', 'b')",
		"tags != actor.groups",
		"actor.roles == tags",
		"tags == actor.attributes.teams", // may be a list
		"owner IN tags",
		"NOT (tags CONTAINS owner)",
		"level IN codes",
		"codes CONTAINS pages",
		"score IN codes",
		"sealed IN flags",
		"days CONTAINS day",
		"'1' IN codes",
		"tags == labels",
		"tags != labels",

		"owner == approver",
		"owner > approver",
		"level < pages",
		"level == score",
		"score >= pages",
		"day <= openedAt",
		"openedAt != day",
		"sealed == signed",

		"owner CONTAINS actor.department",
		"owner STARTS_WITH 'a'",
		"level STARTS_WITH 1",
		"owner IN ('a', 'b')",
		"level IN actor.attributes.levels",
		"level == '15'",
		"owner == 5",
		"actor.attributes.level >= level",
		"actor.department CONTAINS 'a'", // the same for all rows
		"actor.id IN actor.groups",
	} {
		if _, diags := compileMap(t, docFiles("restrictedView", expr, "")); diags.HasErrors(false) {
			t.Errorf("%s: %v", expr, diags)
		}
	}

	// Rules on virtual tables and write policies are evaluated in memory, which can do them all.
	for expr := range rulesThatCannotRun {
		if _, diags := compileMap(t, docFiles("restrictedView", expr, "  datasource: { connector: files_db, table: public.doc, mode: VIRTUAL }\n")); diags.HasErrors(false) {
			t.Errorf("on a virtual table, %s: %v", expr, diags)
		}
		if _, diags := compileMap(t, docFiles("writePolicy", expr, "")); diags.HasErrors(false) {
			t.Errorf("as a write policy, %s: %v", expr, diags)
		}
	}
	// A synchronized table is the platform's own.
	if _, diags := compileMap(t, docFiles("restrictedView", "tags == 'a'", "  datasource: { connector: files_db, table: public.doc }\n")); !strings.Contains(strings.Join(diags.Codes(), " "), "RV004") {
		t.Errorf("on a synchronized table: %v", diags)
	}
}
