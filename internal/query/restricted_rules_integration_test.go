//go:build integration

package query

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Whatever a rule compares, it either fails to compile, or runs in the database with the result that it has in memory.
func TestIntegrationRestrictedViewRulesThatCompileRun(t *testing.T) {
	if os.Getenv("ONTO_TEST_DSN") == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	compile := func(rules string) (*spec.CompiledOntology, spec.Diagnostics) {
		t.Helper()
		files, diags := spec.LoadFS(fstest.MapFS{
			"ontology.yaml": {Data: []byte("ontology: { apiName: archive, displayName: Archive }")},
			"doc.yaml": {Data: []byte(`objectType:
  apiName: Doc
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    owner: string
    level: integer
    pages: long
    score: double
    sealed: boolean
    day: date
    openedAt: timestamp
    tags: array<string>
    codes: array<integer>
` + rules)},
		}, ".")
		if diags.HasErrors(false) {
			t.Fatal(diags)
		}
		return spec.Compile(files)
	}
	ont, diags := compile("")
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ctx, pool, doc := context.Background(), testPool(t), ont.ObjectTypes["Doc"]
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	docs := []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Doc", PK: "D-1"}, Changes: map[string]any{
			"owner": "a", "level": int64(1), "pages": int64(1), "score": 1.5, "sealed": true, "day": "2026-01-15", "openedAt": "2026-01-15T00:00:00Z",
			"tags": []any{"a", "b"}, "codes": []any{int64(1), int64(2)}}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Doc", PK: "D-2"}, Changes: map[string]any{}},
	}
	store := objstore.New(pool)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, docs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s := &Service{Ontologies: fakeOnt{ont}, Store: store, Authz: authz.AllowAll{}}
	caller := Caller{ID: "a", Department: "ab", Groups: []string{"a", "b"}, Attributes: map[string]any{"teams": []any{"a", "b"}}}

	properties := []string{"owner", "level", "pages", "score", "sealed", "day", "openedAt", "tags", "codes"}
	operands := append([]string{"'a'", "'5'", "'2026-01-15'", "1", "1.5", "true", "null", "('a', 'b')", "(1, 2)",
		"actor.id", "actor.department", "actor.groups", "actor.attributes.teams", "actor.attributes.none"}, properties...)
	ran, refused := 0, 0
	check := func(expr string) {
		_, diags := compile(fmt.Sprintf("  restrictedView: { rules: [{ expr: %q }] }\n", expr))
		if diags.HasErrors(false) {
			if codes := strings.Join(diags.Codes(), " "); !strings.Contains(codes, "RV004") {
				t.Errorf("%s: %v", expr, diags)
			}
			refused++
			return
		}
		ran++
		doc.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
		memory := ""
		for _, d := range docs {
			ok, _, _, err := authz.MatchRestrictedView(doc, caller.ActorContext(), d.Changes)
			if err != nil {
				t.Errorf("%s: %v", expr, err)
			}
			if ok {
				memory += d.Ref.PK + " "
			}
		}
		page, err := s.Search(ctx, caller, "Doc", SearchRequest{})
		if err != nil {
			t.Errorf("%s: %v", expr, err)
		} else if got := pksOf(page.Data); got != memory {
			t.Errorf("%s: search = %s, in memory = %s", expr, got, memory)
		}
	}
	for _, prop := range properties {
		for _, op := range []string{"==", "!=", ">", ">=", "<", "<=", "IN", "CONTAINS", "STARTS_WITH"} {
			if (op == "CONTAINS" || op == "STARTS_WITH") && (prop == "score" || prop == "openedAt") {
				continue // compiles, but the database does not search the text of these types
			}
			for _, operand := range operands {
				check(prop + " " + op + " " + operand)
				if !strings.HasPrefix(operand, "(") { // a rule cannot begin with a list
					check(operand + " " + op + " " + prop)
				}
			}
		}
	}
	if ran == 0 || refused == 0 {
		t.Errorf("%d rules ran, %d were refused", ran, refused)
	}
	t.Logf("%d rules ran, %d were refused", ran, refused)
}
