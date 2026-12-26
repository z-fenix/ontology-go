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
    scores: array<double>
    flags: array<boolean>
    days: array<date>
    slots: array<timestamp>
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
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-1"}, Changes: map[string]any{
			"owner": "a", "level": int64(1), "pages": int64(1), "score": 1.5, "sealed": true, "day": "2026-01-15", "openedAt": "2026-01-15T00:00:00Z",
			"tags": []any{"a", "b"}, "codes": []any{int64(1), int64(2)}, "scores": []any{1.0, 1.5}, "flags": []any{true}, "days": []any{"2026-01-15"}, "slots": []any{"2026-01-15T00:00:00Z"}}},
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-2"}, Changes: map[string]any{}},
		// The elements of an array are not checked when they are written.
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-3"}, Changes: map[string]any{
			"owner": "1000000", "level": int64(1000000), "pages": int64(612345678901234567), "score": 1e6, "sealed": false, "day": "2026-01-16",
			"tags": []any{int64(1000000), 1.5, true, nil}, "codes": []any{"1000000", "1", int64(612345678901234567), nil}, "scores": []any{1000000, "1.5"}, "flags": []any{"false", "true"}, "days": []any{"soon", nil}}},
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-4"}, Changes: map[string]any{
			"owner": "[1]", "level": int64(2), "score": 0.1, "tags": []any{}, "codes": []any{[]any{int64(1)}}, "scores": []any{0.1}, "flags": []any{nil}}},
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-5"}, Changes: map[string]any{"tags": []any{"a", nil}, "codes": []any{int64(1)}, "day": "2026-01-15", "days": []any{"2026-01-15T00:00:00Z"}}},
	}
	for i := range docs {
		docs[i].Op = objstore.OpCreate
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

	properties := []string{"owner", "level", "pages", "score", "sealed", "day", "openedAt", "tags", "codes", "scores", "flags", "days", "slots"}
	operands := append([]string{"'a'", "'1'", "'1.0'", "'1.5'", "'TRUE'", "'2026-01-15'", "1", "1.5", "1000000", "612345678901234567", "true", "null", "('a', 'b')", "(1, 2)",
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
		// Counting is left to the database, while a search checks its rows again in memory.
		res, err := s.Aggregate(ctx, caller, "Doc", AggregateRequest{})
		if want := int64(strings.Count(memory, "D-")); err != nil || res.Groups[0].Metrics["count"] != want {
			t.Errorf("%s: aggregate = %+v, %v, in memory = %s", expr, res, err, memory)
		}
	}
	for _, prop := range properties {
		for _, op := range []string{"==", "!=", ">", ">=", "<", "<=", "IN", "CONTAINS", "STARTS_WITH"} {
			for _, operand := range operands {
				rules := []string{prop + " " + op + " " + operand}
				if !strings.HasPrefix(operand, "(") { // a rule cannot begin with a list
					rules = append(rules, operand+" "+op+" "+prop)
				}
				for _, rule := range rules {
					check(rule)
					check("NOT (" + rule + ")")
				}
			}
		}
	}
	if ran == 0 || refused == 0 {
		t.Errorf("%d rules ran, %d were refused", ran, refused)
	}
	t.Logf("%d rules ran, %d were refused", ran, refused)
}
