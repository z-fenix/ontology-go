//go:build integration

package query

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

// indexedService serves 1200 technicians and some work orders from the built-in search index.
func indexedService(t *testing.T) (s *Service, az *setAuthz, apply func(...objstore.Edit)) {
	t.Helper()
	s, az = integrationService(t)
	pool, ctx := testPool(t), context.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM obj_vector.object_embedding; DELETE FROM edits.outbox`); err != nil {
		t.Fatal(err)
	}
	ont, store := s.Ontologies.(fakeOnt).o, s.Store.(*objstore.Store)
	apply = func(edits ...objstore.Edit) { // as a committed action: the change is logged with the edit
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := store.ApplyEdits(ctx, tx, ont, edits); err != nil {
				return err
			}
			for _, ed := range edits {
				if _, err := tx.Exec(ctx, `INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
VALUES ('default', $1, $2, $3, 'ObjectEdited', jsonb_build_object('op', $4::text))`, ont.APIName, ed.Ref.Type, ed.Ref.PK, string(ed.Op)); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	s.PgVector = search.NewPgVectorSink(pool, 0)
	s.EmbedderRouter = &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic}
	return s, az, apply
}

func technician(i int, name, email string) objstore.Edit {
	return objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Technician", PK: fmt.Sprintf("X-%04d", i)}, Changes: map[string]any{"name": name, "email": email}}
}

func hitPKs(page *SearchResultPage) string {
	var pks []string
	for _, h := range page.Data {
		pks = append(pks, h.PK)
	}
	slices.Sort(pks)
	return strings.Join(pks, ",")
}

func TestIntegrationBuiltInSearchCoversAllObjects(t *testing.T) {
	s, _, apply := indexedService(t)
	ctx := context.Background()
	var edits []objstore.Edit
	for i := range 1200 {
		edits = append(edits, technician(i, "mechanic", fmt.Sprintf("m%d@example.com", i)))
	}
	edits[1150].Changes["name"] = "welder"
	apply(edits...)

	find := func(mode, query string) string {
		t.Helper()
		var page *SearchResultPage
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			var err error
			switch mode {
			case "text":
				page, err = s.TextSearch(ctx, alice, "Technician", TextSearchRequest{Query: query, PageSize: 3})
			case "semantic":
				page, err = s.SemanticSearch(ctx, alice, "Technician", SemanticSearchRequest{Query: query, K: 1})
			default:
				page, err = s.HybridSearch(ctx, alice, "Technician", HybridSearchRequest{Query: query, PageSize: 1})
			}
			if err != nil {
				t.Fatal(err)
			}
			if !page.IndexIncomplete || time.Now().After(deadline) {
				return hitPKs(page)
			}
		}
	}
	eventually := func(what, query, want string) {
		t.Helper()
		got := ""
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if got = find("text", query); got == want {
				return
			}
		}
		t.Errorf("%s: %q finds %q, want %q", what, query, got, want)
	}
	for _, mode := range []string{"text", "semantic", "hybrid"} { // the object is far behind the first 500
		if got := find(mode, "welder"); got != "X-1150" {
			t.Errorf("%s search finds %q, want X-1150", mode, got)
		}
	}
	apply(technician(5000, "glazier", "g@example.com"))
	eventually("created later", "glazier", "X-5000")
	ref := objstore.ObjectRef{Type: "Technician", PK: "X-0007"}
	apply(objstore.Edit{Op: objstore.OpModify, Ref: ref, Changes: map[string]any{"name": "painter"}})
	eventually("changed later", "painter", "X-0007")
	apply(objstore.Edit{Op: objstore.OpDelete, Ref: ref})
	eventually("deleted", "painter", "")
	ix := search.PgVectorIndex{Ontology: s.Ontologies.(fakeOnt).o.APIName, ObjectType: "Technician", Mode: search.IndexModeText}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		indexed, err := s.PgVector.Indexed(ctx, ix, []string{"X-0007"})
		if err != nil {
			t.Fatal(err)
		}
		if len(indexed) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a deleted object is still indexed")
		}
		find("text", "painter")
	}

	// A deletion that the change log does not tell is found by the next pass over all objects.
	if _, err := testPool(t).Exec(ctx, `UPDATE obj.mro__technician SET _deleted = true WHERE _pk = 'X-0008'`); err != nil {
		t.Fatal(err)
	}
	index := s.searchIndexes.get(searchIndexKey{"default", ix}, s.Store.(*objstore.Store), s.PgVector)
	if err := index.indexAll(ctx, s.Ontologies.(fakeOnt).o); err != nil {
		t.Fatal(err)
	}
	if indexed, err := s.PgVector.Indexed(ctx, ix, []string{"X-0008", "X-0009"}); err != nil || len(indexed) != 1 {
		t.Errorf("after a full pass: %v, %v", indexed, err)
	}
}

func TestIntegrationBuiltInSearchFiltersBeforeItCutsThePage(t *testing.T) {
	s, az, apply := indexedService(t)
	ctx := context.Background()
	// 400 equally good matches, of which the filter or the permissions leave the last ten.
	var edits []objstore.Edit
	az.visible["user:alice"] = map[string]bool{}
	for i := range 400 {
		status := "OPEN"
		pk := fmt.Sprintf("Y-%03d", i)
		if i >= 390 {
			status = "DONE"
			az.visible["user:alice"][pk] = true
		}
		edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk},
			Changes: map[string]any{"summary": "hydraulic leak", "status": status, "tailNumber": "B-1234", "priority": int64(1)}})
	}
	apply(edits...)
	done := &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "DONE"}}
	searches := map[string]func(c Caller, w *objstore.Where) (*SearchResultPage, error){
		"text": func(c Caller, w *objstore.Where) (*SearchResultPage, error) {
			return s.TextSearch(ctx, c, "WorkOrder", TextSearchRequest{Query: "hydraulic", Where: w, PageSize: 10})
		},
		"semantic": func(c Caller, w *objstore.Where) (*SearchResultPage, error) {
			return s.SemanticSearch(ctx, c, "WorkOrder", SemanticSearchRequest{Query: "hydraulic leak", Where: w, K: 10})
		},
		"hybrid": func(c Caller, w *objstore.Where) (*SearchResultPage, error) {
			return s.HybridSearch(ctx, c, "WorkOrder", HybridSearchRequest{Query: "hydraulic leak", Where: w, PageSize: 10})
		},
	}
	want := "Y-390,Y-391,Y-392,Y-393,Y-394,Y-395,Y-396,Y-397,Y-398,Y-399"
	for name, find := range searches {
		s.Authz = authz.AllowAll{}
		page, err := find(alice, done)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := hitPKs(page); got != want {
			t.Errorf("%s search with a filter = %s", name, got)
		}
		s.Authz = az
		if page, err = find(alice, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := hitPKs(page); got != want {
			t.Errorf("%s search with ten visible objects = %s", name, got)
		}
		// A filter on a field the caller may not read tells its value.
		_, err = find(alice, &objstore.Where{Gt: &objstore.Cmp{Field: "estimatedCost", Value: "1"}})
		if err == nil || code(t, err) != "FIELD_NOT_PERMITTED" {
			t.Errorf("%s search filtered on a confidential field: %v", name, err)
		}
	}
	if ot := s.Ontologies.(fakeOnt).o.ObjectTypes["WorkOrder"]; !authz.NeedsRedaction(ot.Properties["estimatedCost"], spec.SensInternal) {
		t.Error("estimatedCost is not confidential")
	}
}
