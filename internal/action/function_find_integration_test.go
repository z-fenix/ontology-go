//go:build integration

package action

import (
	"context"
	"fmt"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// compileInvoiceOntology has invoices with integer keys, whose order as numbers differs from that of their text.
func compileInvoiceOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	loaded, d := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology: { apiName: invoice_test, displayName: Invoices }\n")},
		"objects/invoice.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Invoice
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: long, required: true }
      unit: string
`)},
	}, "mem")
	if d.HasErrors(false) {
		t.Fatalf("load: %v", d)
	}
	ont, d := spec.Compile(loaded)
	if d.HasErrors(false) {
		t.Fatalf("compile: %v", d)
	}
	ont.Version = 1
	return ont
}

func TestIntegrationFunctionFindReturnsEveryMatchOrSaysSo(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ont := compileInvoiceOntology(t)
	ont.APIName = fmt.Sprintf("invoice_%d", time.Now().UnixNano())
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	store := objstore.New(pool)
	add := func(unit string, first, n int) {
		var edits []objstore.Edit
		for i := first; i < first+n; i++ {
			edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Invoice", PK: fmt.Sprint(i)},
				Changes: map[string]any{"unit": unit}})
		}
		if _, err := store.ApplyEdits(ctx, pool, ont, edits); err != nil {
			t.Fatal(err)
		}
	}
	add("some", 1, 1500)
	add("other", 100001, 1)

	eng := &Engine{Ontologies: fakeOnt{ont}, Objects: store, Authz: authz.AllowAll{}, Committer: NewPGCommitter(pool, store)}
	find := func(t *testing.T, ctx context.Context, unit string, limit int) (found map[string]bool, more bool, err error) {
		t.Helper()
		r := &scopedReader{ont: ont, loader: eng.loader(ctx), e: eng, actor: member("alice")}
		objs, more, err := r.Find(ctx, "Invoice", objstore.Filter{Eq: map[string]any{"unit": unit}}, limit)
		found = map[string]bool{}
		for _, o := range objs {
			if found[o.Ref.PK] {
				t.Errorf("invoice %s was returned twice", o.Ref.PK)
			}
			found[o.Ref.PK] = true
		}
		return found, more, err
	}

	for _, c := range []struct {
		unit  string
		limit int
		found int
		more  bool
	}{
		{"some", 10, 10, true},
		{"some", 1000, 1000, true},
		{"some", 1499, 1499, true},
		{"some", 1500, 1500, false},
		{"some", MaxFindResults, 1500, false},
		{"none", 10, 0, false},
	} {
		found, more, err := find(t, ctx, c.unit, c.limit)
		if err != nil || len(found) != c.found || more != c.more {
			t.Errorf("unit %s, limit %d: %d found, more=%v, err=%v; want %d, %v", c.unit, c.limit, len(found), more, err, c.found, c.more)
		}
	}

	t.Run("in a scenario", func(t *testing.T) {
		overlay := objstore.WithScenarioOverlay(ctx, &objstore.ScenarioOverlay{ScenarioID: "s"})
		found, more, err := find(t, overlay, "some", MaxFindResults)
		if err != nil || len(found) != 1500 || more {
			t.Errorf("%d of 1500 found, more=%v, err=%v", len(found), more, err)
		}
	})

	t.Run("in an atomic batch", func(t *testing.T) {
		overlay := newBatchOverlayLoader(store)
		ref := func(pk string) objstore.ObjectRef { return objstore.ObjectRef{Type: "Invoice", PK: pk} }
		known, err := store.GetMany(ctx, ont, []objstore.ObjectRef{ref("7"), ref("8"), ref("100001")})
		if err != nil {
			t.Fatal(err)
		}
		overlay.applyEdits(ont, []objstore.Edit{
			{Op: objstore.OpDelete, Ref: ref("6")},
			{Op: objstore.OpModify, Ref: ref("7"), Changes: map[string]any{"unit": "other"}},     // no longer matches
			{Op: objstore.OpModify, Ref: ref("8"), Changes: map[string]any{"unit": "some"}},      // still does
			{Op: objstore.OpModify, Ref: ref("100001"), Changes: map[string]any{"unit": "some"}}, // does now
			{Op: objstore.OpCreate, Ref: ref("5000"), Changes: map[string]any{"unit": "some"}},
			{Op: objstore.OpCreate, Ref: ref("5001"), Changes: map[string]any{"unit": "other"}},
		}, known)
		r := &scopedReader{ont: ont, loader: overlay, e: eng, actor: member("alice")}
		objs, more, err := r.Find(ctx, "Invoice", objstore.Filter{Eq: map[string]any{"unit": "some"}}, MaxFindResults)
		seen := map[string]int{}
		for _, o := range objs {
			seen[o.Ref.PK]++
		}
		if err != nil || more || len(objs) != 1500 {
			t.Errorf("%d objects, more=%v, err=%v; want 1500", len(objs), more, err)
		}
		for pk, n := range map[string]int{"6": 0, "7": 0, "8": 1, "100001": 1, "5000": 1, "5001": 0} {
			if seen[pk] != n {
				t.Errorf("invoice %s found %d times, want %d", pk, seen[pk], n)
			}
		}
	})
}
