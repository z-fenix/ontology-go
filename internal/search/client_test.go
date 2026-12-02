package search

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEnsureIndexCreatesOnceSkipsAfter(t *testing.T) {
	var puts, heads int
	exists := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			heads++
			if exists {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case http.MethodPut:
			puts++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["settings"] == nil || body["mappings"] == nil {
				t.Errorf("PUT body = %v", body)
			}
			exists = true
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL}
	if err := c.EnsureIndex(context.Background(), "onto-mro-work-order", map[string]any{"a": 1}, map[string]any{"properties": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureIndex(context.Background(), "onto-mro-work-order", nil, nil); err != nil {
		t.Fatal(err)
	}
	if puts != 1 || heads != 2 {
		t.Errorf("puts=%d heads=%d, want 1 and 2", puts, heads)
	}
}

func TestEnsureIndexToleratesConcurrentCreate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"type":"resource_already_exists_exception","reason":"index already exists"}}`))
		}
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL}
	if err := c.EnsureIndex(context.Background(), "x", map[string]any{}, map[string]any{}); err != nil {
		t.Fatalf("a concurrent create race must not surface as an error: %v", err)
	}
}

func TestEnsureIndexPropagatesOtherErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"mapper_parsing_exception","reason":"bad mapping"}}`))
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL}
	if err := c.EnsureIndex(context.Background(), "x", map[string]any{}, map[string]any{}); err == nil {
		t.Fatal("a real mapping error must not be swallowed")
	}
}

func TestBulkEncodesNDJSONAndParsesPerItemResults(t *testing.T) {
	var captured string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_bulk" || r.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Errorf("path=%s contentType=%s", r.URL.Path, r.Header.Get("Content-Type"))
		}
		buf, _ := io.ReadAll(r.Body)
		captured = string(buf)
		_, _ = w.Write([]byte(`{"items":[
			{"index":{"_id":"A-1","status":201}},
			{"index":{"_id":"A-2","status":400,"error":{"type":"mapper_parsing_exception","reason":"nope"}}},
			{"delete":{"_id":"A-3","status":200}}
		]}`))
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL}
	results, err := c.Bulk(context.Background(), []BulkOp{
		{Index: "idx", ID: "A-1", Doc: map[string]any{"tailNumber": "A-1"}},
		{Index: "idx", ID: "A-2", Doc: map[string]any{"tailNumber": "A-2"}},
		{Index: "idx", ID: "A-3", Delete: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(captured, "\n"), "\n")
	if len(lines) != 5 { // 2 lines per index op, 1 per delete op
		t.Fatalf("NDJSON lines = %d: %q", len(lines), captured)
	}
	if len(results) != 3 || results[1].Error == "" || results[0].Error != "" || results[2].ID != "A-3" {
		t.Fatalf("results = %+v", results)
	}
}

func TestBulkEmptyIsANoop(t *testing.T) {
	c := &Client{URL: "http://127.0.0.1:1"} // unreachable: Bulk must not even try
	results, err := c.Bulk(context.Background(), nil)
	if err != nil || results != nil {
		t.Errorf("results=%v err=%v", results, err)
	}
}

func TestSearchParsesHits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/onto-mro-work-order/_search" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"hits":{"total":{"value":2},"hits":[
			{"_id":"WO-1","_score":1.5,"_source":{"summary":"check"}},
			{"_id":"WO-2","_score":0.9,"_source":{"summary":"inspect"}}
		]}}`))
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL}
	hits, total, err := c.Search(context.Background(), "onto-mro-work-order", map[string]any{"query": map[string]any{"match_all": map[string]any{}}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(hits) != 2 || hits[0].ID != "WO-1" || hits[0].Source["summary"] != "check" {
		t.Errorf("hits=%+v total=%d", hits, total)
	}
}

func TestBasicAuthAndErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "admin" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"cluster_block_exception"}`))
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, Username: "admin", Password: "secret"}
	err := c.Ping(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	var ose *OpenSearchError
	if !errorsAs(err, &ose) || ose.Status != http.StatusInternalServerError {
		t.Errorf("err = %v", err)
	}
}

func errorsAs(err error, target **OpenSearchError) bool {
	e, ok := err.(*OpenSearchError)
	if ok {
		*target = e
	}
	return ok
}
