//go:build integration

package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const searchOntologyYAML = `ontology:
  apiName: search_it
  displayName: Search integration test
`

const searchTicketYAML = `objectType:
  apiName: Ticket
  primaryKey: ticketId
  titleProperty: ticketId
  search: { enabled: true, textFields: [summary] }
  properties:
    ticketId: { type: string, required: true }
    summary: { type: string }
    secretNote: { type: string, sensitivity: CONFIDENTIAL }
    priority: integer
    summaryEmbedding: { type: vector(8), derivedFrom: summary }
`

func loadSearchOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(searchOntologyYAML)},
		"ticket.yaml":   &fstest.MapFile{Data: []byte(searchTicketYAML)},
	}
	files, ld := spec.LoadFS(fsys, "mem")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("search_it ontology: %v", d.Codes())
	}
	ont.Version = 1
	return ont
}

// fakeOpenSearch records every bulk request it receives and answers index creation / bulk /
// search with the minimum a real cluster would.
type fakeOpenSearch struct {
	mu      sync.Mutex
	indices map[string]bool
	docs    map[string]map[string]map[string]any // index -> id -> doc
}

func newFakeOpenSearch() *httptest.Server {
	srv, _ := recordingOpenSearch()
	return srv
}

func recordingOpenSearch() (*httptest.Server, *fakeOpenSearch) {
	f := &fakeOpenSearch{indices: map[string]bool{}, docs: map[string]map[string]map[string]any{}}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodHead:
			if f.indices[r.URL.Path[1:]] {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodPut:
			f.indices[r.URL.Path[1:]] = true
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/_bulk":
			f.handleBulk(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})), f
}

func (f *fakeOpenSearch) handleBulk(w http.ResponseWriter, r *http.Request) {
	dec := json.NewDecoder(r.Body)
	var items []map[string]any
	for {
		var action map[string]map[string]string
		if err := dec.Decode(&action); err != nil {
			break
		}
		for kind, meta := range action {
			index, id := meta["_index"], meta["_id"]
			if f.docs[index] == nil {
				f.docs[index] = map[string]map[string]any{}
			}
			if kind == "delete" {
				delete(f.docs[index], id)
				items = append(items, map[string]any{"delete": map[string]any{"_id": id, "status": 200}})
				continue
			}
			var doc map[string]any
			_ = dec.Decode(&doc)
			f.docs[index][id] = doc
			items = append(items, map[string]any{"index": map[string]any{"_id": id, "status": 201}})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}

func searchPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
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
	if _, err := pool.Exec(ctx, `TRUNCATE indexer.search_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS obj.ticket`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestIntegrationSinkSyncAndDelete(t *testing.T) {
	pool := searchPool(t)
	ont := loadSearchOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, s := range ddl {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	store := objstore.New(pool)
	seed := []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Ticket", PK: "T-1"},
			Changes: map[string]any{"summary": "brakes need checking", "secretNote": "vip customer", "priority": int64(1)}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Ticket", PK: "T-2"},
			Changes: map[string]any{"summary": "tire replacement", "priority": int64(2)}},
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := store.ApplyEdits(ctx, tx, ont, seed); return err }); err != nil {
		t.Fatal(err)
	}

	srv := newFakeOpenSearch()
	defer srv.Close()
	sink := &Sink{DB: pool, Client: &Client{URL: srv.URL}, Embedder: FakeEmbedder{Dim: 8}, BatchSize: 1}

	res, err := sink.SyncObjectType(ctx, ont, "Ticket")
	if err != nil {
		t.Fatal(err)
	}
	if res.Indexed != 2 {
		t.Fatalf("result = %+v", res)
	}

	// Second run with no changes must index nothing more (the cursor advanced).
	res2, err := sink.SyncObjectType(ctx, ont, "Ticket")
	if err != nil || res2.Indexed != 0 {
		t.Fatalf("second run = %+v, %v", res2, err)
	}

	// Delete propagates.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "Ticket", PK: "T-2"}, ExpectedVersion: 1}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res3, err := sink.SyncObjectType(ctx, ont, "Ticket")
	if err != nil || res3.Deleted != 1 {
		t.Fatalf("delete sync = %+v, %v", res3, err)
	}
}

// Two organizations may have an object with the same key. Neither may overwrite or delete the other one's document.
func TestIntegrationOrganizationsHaveTheirOwnIndex(t *testing.T) {
	pool := searchPool(t)
	ont := loadSearchOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	drop := `DROP TABLE IF EXISTS ` + ont.ObjectTypes["Ticket"].TableName
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), drop) })
	for _, s := range append([]string{drop}, ddl...) {
		if _, err := pool.Exec(context.Background(), s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	srv, cluster := recordingOpenSearch()
	defer srv.Close()
	store := objstore.New(pool)
	sink := &Sink{DB: pool, Client: &Client{URL: srv.URL}}
	ref := objstore.ObjectRef{Type: "Ticket", PK: "T-1"}
	apply := func(org string, e objstore.Edit) {
		t.Helper()
		ctx := tenant.WithOrg(context.Background(), org)
		if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{e})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := sink.SyncObjectType(ctx, ont, "Ticket"); err != nil {
			t.Fatal(err)
		}
	}
	apply("default", objstore.Edit{Op: objstore.OpCreate, Ref: ref, Changes: map[string]any{"summary": "brakes"}})
	apply("acme", objstore.Edit{Op: objstore.OpCreate, Ref: ref, Changes: map[string]any{"summary": "engine"}})
	summary := func(org string) any { return cluster.docs[IndexName(org, "search_it", "Ticket")]["T-1"]["summary"] }
	if summary("default") != "brakes" || summary("acme") != "engine" {
		t.Fatalf("indexed: default %v, acme %v", summary("default"), summary("acme"))
	}
	apply("acme", objstore.Edit{Op: objstore.OpDelete, Ref: ref, ExpectedVersion: 1})
	if summary("default") != "brakes" || summary("acme") != nil {
		t.Fatalf("after acme's deletion: default %v, acme %v", summary("default"), summary("acme"))
	}
}

func TestIntegrationSinkSkipsDisabledType(t *testing.T) {
	pool := searchPool(t)
	ont := loadSearchOntology(t)
	ont.ObjectTypes["Ticket"].Search.Enabled = false
	sink := &Sink{DB: pool, Client: &Client{URL: "http://127.0.0.1:1"}} // unreachable: must not be called
	res, err := sink.SyncObjectType(context.Background(), ont, "Ticket")
	if err != nil || res.Indexed != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// Objects carry the time at which the transaction that changed them began. One that takes long, like the run of a
// pipeline, ends when the index has long been past that time.
func TestIntegrationSinkFindsTheChangesOfLongTransactions(t *testing.T) {
	pool := searchPool(t)
	ont := loadSearchOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, s := range append([]string{`DROP TABLE IF EXISTS ` + ont.ObjectTypes["Ticket"].TableName}, ddl...) {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	srv, cluster := recordingOpenSearch()
	defer srv.Close()
	store := objstore.New(pool)
	create := func(tx pgx.Tx, pk string) {
		t.Helper()
		if _, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Ticket", PK: pk},
			Changes: map[string]any{"summary": pk}}}); err != nil {
			t.Fatal(err)
		}
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	commit := func(tx pgx.Tx) {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sink := &Sink{DB: pool, Client: &Client{URL: srv.URL}, BatchSize: 1}
	index := func(s *Sink, want int) {
		t.Helper()
		if res, err := s.SyncObjectType(ctx, ont, "Ticket"); err != nil || res.Indexed != want {
			t.Fatalf("indexed %d %v, want %d", res.Indexed, err, want)
		}
	}

	long := begin() // has not written anything yet, so that nothing tells what it is going to change
	short := begin()
	create(short, "T-short")
	commit(short)
	index(sink, 1)
	index(sink, 0) // once is enough, although the long transaction is still open
	create(long, "T-long")
	commit(long)
	index(sink, 1)
	index(sink, 0)
	docs := cluster.docs[IndexName("default", "search_it", "Ticket")]
	if docs["T-long"] == nil || docs["T-short"] == nil {
		t.Fatalf("indexed %v", docs)
	}

	// Another replica does not know what has been indexed past the stored position. It indexes that again.
	if _, err := pool.Exec(ctx, `UPDATE indexer.search_state SET cursor_ts = NULL, cursor_pk = NULL`); err != nil {
		t.Fatal(err)
	}
	index(&Sink{DB: pool, Client: &Client{URL: srv.URL}}, 2)
}
