package objstore

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func renameSummary(t *testing.T) (*spec.CompiledOntology, *spec.CompiledOntology) {
	t.Helper()
	old, cur := loadExample(t), loadExample(t)
	wo := cur.ObjectTypes["WorkOrder"]
	p := wo.Properties["summary"]
	delete(wo.Properties, "summary")
	p.APIName = "headline"
	wo.Properties["headline"] = p
	for i, name := range wo.PropertyOrder {
		if name == "summary" {
			wo.PropertyOrder[i] = "headline"
		}
	}
	return old, cur
}

func TestPlanDDLRenameProperty(t *testing.T) {
	old, cur := renameSummary(t)
	rename := spec.Migration{Type: spec.MigRenameProperty, ObjectType: "WorkOrder", From: "summary", To: "headline"}
	stmts, err := PlanDDLWith(old, cur, []spec.Migration{rename})
	if err != nil {
		t.Fatal(err)
	}
	stmt := findStmt(stmts, "RENAME COLUMN")
	for _, want := range []string{
		`ALTER TABLE "obj"."mro__work_order" RENAME COLUMN "summary" TO "headline"`,
		`table_name = 'mro__work_order' AND column_name = 'summary'`,
		`NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'obj' AND table_name = 'mro__work_order' AND column_name = 'headline')`,
	} {
		if !strings.Contains(stmt, want) {
			t.Errorf("rename statement lacks %q:\n%s", want, stmt)
		}
	}
	if findStmt(stmts, `ADD COLUMN IF NOT EXISTS "headline"`) != "" {
		t.Error("a renamed property must not get a new empty column")
	}

	// Without the migration the new name is just a new (empty) column.
	plain, err := PlanDDL(old, cur)
	if err != nil {
		t.Fatal(err)
	}
	if findStmt(plain, "RENAME COLUMN") != "" || findStmt(plain, `ADD COLUMN IF NOT EXISTS "headline" TEXT`) == "" {
		t.Errorf("plain plan = %v", plain)
	}
}

func TestPlanDDLCastProperty(t *testing.T) {
	old, cur := loadExample(t), loadExample(t)
	cur.ObjectTypes["WorkOrder"].Properties["priority"].Type = spec.TypeRef{Base: spec.TLong}
	if _, err := PlanDDL(old, cur); err == nil {
		t.Fatal("a type change without castProperty must fail")
	}
	cast := spec.Migration{Type: spec.MigCastProperty, ObjectType: "WorkOrder", Property: "priority"}
	stmts, err := PlanDDLWith(old, cur, []spec.Migration{cast})
	if err != nil {
		t.Fatal(err)
	}
	want := `ALTER TABLE "obj"."mro__work_order" ALTER COLUMN "priority" TYPE BIGINT USING "priority"::BIGINT`
	if findStmt(stmts, want) == "" {
		t.Errorf("missing %q in %v", want, stmts)
	}
}

func TestSQLLiteralEscapes(t *testing.T) {
	if got := sqlLiteral("it's"); got != `'it''s'` {
		t.Errorf("sqlLiteral = %s", got)
	}
}
