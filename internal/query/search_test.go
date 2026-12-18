package query

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

// fakeOpenSearchServer answers /_search with hitIDs, restricted to a "_pk" terms filter if the
// request's query is wrapped in one (as runSearch does for the pushdown strategy) — a real
// OpenSearch cluster would honour that filter, so the fake must too for a pushdown test to mean
// anything.
func fakeOpenSearchServer(t *testing.T, hitIDs []string, capture *map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if capture != nil {
			*capture = body
		}
		ids := hitIDs
		if allowed := pkTermsFilter(body); allowed != nil {
			var kept []string
			for _, id := range ids {
				if allowed[id] {
					kept = append(kept, id)
				}
			}
			ids = kept
		}
		var hits []map[string]any
		for i, id := range ids {
			hits = append(hits, map[string]any{"_id": id, "_score": float64(len(ids) - i), "_source": map[string]any{}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": map[string]any{"total": map[string]any{"value": len(hits)}, "hits": hits}})
	}))
}

// pkTermsFilter extracts query.bool.filter.terms._pk, if present, as a set.
func pkTermsFilter(body map[string]any) map[string]bool {
	q, _ := body["query"].(map[string]any)
	b, ok := q["bool"].(map[string]any)
	if !ok {
		return nil
	}
	f, _ := b["filter"].(map[string]any)
	terms, _ := f["terms"].(map[string]any)
	ids, ok := terms["_pk"].([]any)
	if !ok {
		return nil
	}
	out := map[string]bool{}
	for _, id := range ids {
		if s, ok := id.(string); ok {
			out[s] = true
		}
	}
	return out
}

// withSearch clones WorkOrder onto ont with search enabled (textFields: summary); WorkOrder
// already has a vector(1024)+derivedFrom property in examples/ontology (descriptionEmbedding),
// so this does not add another one — VectorProperties(ot) must stay a single-element slice for
// SemanticSearch's vecs[0] to be the right property.
func withSearch(ont *spec.CompiledOntology) {
	wo := *ont.ObjectTypes["WorkOrder"]
	wo.Search = &spec.SearchConfig{Enabled: true, TextFields: []string{"summary"}}
	ont.ObjectTypes["WorkOrder"] = &wo
}

// embedDim is descriptionEmbedding's declared dimension (vector(1024) in work-order.yaml); tests
// use it so FakeEmbedder's output size matches what BuildMapping/SemanticSearch expect.
const embedDim = 1024

func searchFixture(t *testing.T) (*Service, *httptest.Server) {
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	srv := fakeOpenSearchServer(t, []string{"WO-1", "WO-3"}, nil)
	t.Cleanup(srv.Close)
	s.OpenSearch = &search.Client{URL: srv.URL}
	s.Embedder = search.FakeEmbedder{Dim: embedDim}
	return s, srv
}

func TestTextSearchReturnsRedactedObjects(t *testing.T) {
	s, _ := searchFixture(t)
	page, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "brakes"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 2 || page.Data[0].PK != "WO-1" || page.Data[0].Score != 2 {
		t.Fatalf("page = %+v", page.Data)
	}
	for _, d := range page.Data {
		if len(d.Redacted) != 1 || d.Redacted[0] != "estimatedCost" {
			t.Errorf("redacted properties = %v, want [estimatedCost]", d.Redacted)
		}
	}
	finance := Caller{ID: "fin", Groups: []string{"finance"}}
	page2, err := s.TextSearch(context.Background(), finance, "WorkOrder", TextSearchRequest{Query: "brakes"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range page2.Data {
		if len(d.Redacted) != 0 || d.Properties["estimatedCost"] == nil {
			t.Errorf("finance view = %+v, want access to estimatedCost", d)
		}
	}
}

// The index of an organization is the one that the indexer fills for it.
func TestSearchAsksTheIndexOfTheOrganization(t *testing.T) {
	s, _ := searchFixture(t)
	for org, want := range map[string]string{"": "/onto-mro-work_order/_search", "acme": "/onto-acme.mro-work_order/_search"} {
		var asked []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.URL.Path)
			_, _ = w.Write([]byte(`{"hits":{"hits":[]}}`))
		}))
		s.OpenSearch = &search.Client{URL: srv.URL}
		_, err := s.TextSearch(context.Background(), Caller{ID: "alice", OrgID: org}, "WorkOrder", TextSearchRequest{Query: "brakes"})
		srv.Close()
		if err != nil || len(asked) != 1 || asked[0] != want {
			t.Errorf("organization %q: asked %v, %v, want %s", org, asked, err, want)
		}
	}
}

func TestTextSearchRequestShape(t *testing.T) {
	var captured map[string]any
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	srv := fakeOpenSearchServer(t, []string{"WO-1"}, &captured)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	if _, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "brakes", PageSize: 5}); err != nil {
		t.Fatal(err)
	}
	q, _ := captured["query"].(map[string]any)
	mm, _ := q["multi_match"].(map[string]any)
	if mm["query"] != "brakes" {
		t.Errorf("query = %v", captured)
	}
	fields, _ := mm["fields"].([]any)
	if len(fields) != 1 || fields[0] != "summary" {
		t.Errorf("fields = %v", fields)
	}
}

func TestSemanticSearchEmbedsQueryAndBuildsKNN(t *testing.T) {
	var captured map[string]any
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	srv := fakeOpenSearchServer(t, []string{"WO-3"}, &captured)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	s.Embedder = search.FakeEmbedder{Dim: embedDim}
	page, err := s.SemanticSearch(context.Background(), alice, "WorkOrder", SemanticSearchRequest{Query: "needs brakes", K: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0].PK != "WO-3" {
		t.Fatalf("page = %+v", page.Data)
	}
	q, _ := captured["query"].(map[string]any)
	knn, _ := q["knn"].(map[string]any)
	field, _ := knn["description_embedding"].(map[string]any)
	vec, _ := field["vector"].([]any)
	if field["k"].(float64) != 3 || len(vec) != embedDim {
		t.Errorf("knn = %v", knn)
	}
}

func TestSearchNotConfigured(t *testing.T) {
	s, _ := fixture(t) // WorkOrder has no search config here
	srv := fakeOpenSearchServer(t, nil, nil)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	if _, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "x"}); !isCode(err, "SEARCH_NOT_CONFIGURED") {
		t.Errorf("err = %v", err)
	}
}

func TestSearchUnavailableWithoutOpenSearch(t *testing.T) {
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	if _, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "x"}); !isCode(err, "SEARCH_UNAVAILABLE") {
		t.Errorf("err = %v", err)
	}
}

func TestSemanticSearchWithoutEmbedder(t *testing.T) {
	s, _ := searchFixture(t)
	s.Embedder = nil
	if _, err := s.SemanticSearch(context.Background(), alice, "WorkOrder", SemanticSearchRequest{Query: "x"}); !isCode(err, "SEARCH_UNAVAILABLE") {
		t.Errorf("err = %v", err)
	}
}

func TestTextSearchEmptyQuery(t *testing.T) {
	s, _ := searchFixture(t)
	if _, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: ""}); !isCode(err, "INVALID_QUERY") {
		t.Errorf("err = %v", err)
	}
}

func TestTextSearchPushdownFiltersByVisibleSet(t *testing.T) {
	s, _ := searchFixture(t)
	s.Authz = denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-1": true}}
	fl := &fakeLister{allowed: map[string][]string{"user:alice": {"WO-3", "WO-5"}}}
	s.Visible = &authz.VisibleSets{Lister: fl}
	srv := fakeOpenSearchServer(t, []string{"WO-1", "WO-3"}, nil)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	page, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Visibility != VisibilityPushdown || len(page.Data) != 1 || page.Data[0].PK != "WO-3" {
		t.Fatalf("page = %+v (visibility %s)", page.Data, page.Visibility)
	}
}

func TestTextSearchPerObjectFiltersOutDenied(t *testing.T) {
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	s.Authz = denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-1": true}}
	srv := fakeOpenSearchServer(t, []string{"WO-1", "WO-3"}, nil)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	page, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Visibility != VisibilityPerObject || len(page.Data) != 1 || page.Data[0].PK != "WO-3" {
		t.Fatalf("page = %+v (visibility %s)", page.Data, page.Visibility)
	}
}

func TestSearchHitWithNoLongerExistingObjectIsSkipped(t *testing.T) {
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	srv := fakeOpenSearchServer(t, []string{"WO-1", "WO-999"}, nil) // WO-999 was indexed, then deleted
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	page, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0].PK != "WO-1" {
		t.Fatalf("page = %+v", page.Data)
	}
}

func isCode(err error, code string) bool {
	var ae *apperr.Error
	return errors.As(err, &ae) && ae.Code == code
}

func TestSearchWherePreFilterAndClearanceGuard(t *testing.T) {
	var captured map[string]any
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	srv := fakeOpenSearchServer(t, []string{"WO-1"}, &captured)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}

	// Unauthorized caller filtering on CONFIDENTIAL estimatedCost must receive 403 FIELD_NOT_PERMITTED.
	_, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query: "brakes",
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "estimatedCost", Value: 100}},
	})
	if !isCode(err, "FIELD_NOT_PERMITTED") {
		t.Fatalf("expected FIELD_NOT_PERMITTED on confidential filter, got %v", err)
	}

	// Authorized finance caller filtering on CONFIDENTIAL estimatedCost gets 400 FIELD_NOT_INDEXED.
	finance := Caller{ID: "fin", Groups: []string{"finance"}}
	_, err = s.TextSearch(context.Background(), finance, "WorkOrder", TextSearchRequest{
		Query: "brakes",
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "estimatedCost", Value: 100}},
	})
	if !isCode(err, "FIELD_NOT_INDEXED") {
		t.Fatalf("expected FIELD_NOT_INDEXED for unindexed confidential field, got %v", err)
	}

	// Valid scalar Where pushes down into OpenSearch bool.filter.
	_, err = s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query: "brakes",
		Where: &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "OPEN"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := captured["query"].(map[string]any)
	b, _ := q["bool"].(map[string]any)
	if b["filter"] == nil || b["must"] == nil {
		t.Fatalf("expected bool.must + bool.filter, got %v", captured)
	}
}

func TestHybridSearchRRFFusion(t *testing.T) {
	s, _ := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	s.Embedder = search.FakeEmbedder{Dim: embedDim}
	// Fake server returning different orders for multi_match vs knn:
	// text: [WO-1, WO-3]
	// knn:  [WO-3]
	// -> WO-3 appears in BOTH (rank 2 in text + rank 1 in knn) so RRF puts WO-3 ahead of WO-1!
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		var hits []map[string]any
		if string(raw) != "" && containsJSONKey(string(raw), `"knn"`) {
			hits = []map[string]any{{"_id": "WO-3", "_score": 0.95, "_source": map[string]any{}}}
		} else {
			hits = []map[string]any{
				{"_id": "WO-1", "_score": 5.0, "_source": map[string]any{}},
				{"_id": "WO-3", "_score": 3.0, "_source": map[string]any{}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": map[string]any{"total": map[string]any{"value": len(hits)}, "hits": hits}})
	}))
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}

	page, err := s.HybridSearch(context.Background(), alice, "WorkOrder", HybridSearchRequest{Query: "brake vibration", PageSize: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 2 || page.Data[0].PK != "WO-3" || page.Data[1].PK != "WO-1" {
		t.Fatalf("expected RRF to rank WO-3 above WO-1, got %+v", page.Data)
	}
	if page.Data[0].Score <= page.Data[1].Score {
		t.Errorf("scores not descending: %v vs %v", page.Data[0].Score, page.Data[1].Score)
	}
}

func containsJSONKey(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
