package query

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

func TestSearchRerankFailClosedAndReordering(t *testing.T) {
	s, _ := searchFixture(t)

	// Without Reranker configured, rerank=true MUST fail closed with 503 RERANK_NOT_CONFIGURED.
	_, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query:  "brakes",
		Rerank: true,
	})
	var ae *apperr.Error
	if !isCode(err, "RERANK_NOT_CONFIGURED") {
		t.Fatalf("expected RERANK_NOT_CONFIGURED, got %v", err)
	}
	if ok := errors.As(err, &ae); !ok || ae.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503, got %v", err)
	}

	// Wire HTTP Reranker that reverses candidate order (promotes WO-3 above WO-1) and verifies
	// confidential property values are never sent to the external rerank service.
	var capturedDocs []string
	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string   `json:"query"`
			Documents []string `json:"documents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		capturedDocs = body.Documents
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"index": 1, "relevance_score": 0.99},
				{"index": 0, "relevance_score": 0.25},
			},
		})
	}))
	defer rerankSrv.Close()
	s.Reranker = &search.HTTPReranker{URL: rerankSrv.URL}

	page, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query:  "brakes",
		Rerank: true,
	})
	if err != nil {
		t.Fatalf("TextSearch with rerank failed: %v", err)
	}
	if !page.Reranked {
		t.Fatalf("expected page.Reranked = true")
	}
	if len(page.Data) != 2 || page.Data[0].PK != "WO-3" || page.Data[0].Score != 0.99 || page.Data[1].PK != "WO-1" {
		t.Fatalf("expected WO-3 promoted above WO-1, got %+v", page.Data)
	}
	for _, doc := range capturedDocs {
		if strings.Contains(doc, "12000") {
			t.Fatalf("confidential field value leaked to external reranker: %q", doc)
		}
	}
}

func TestSearchFacetsSecurityTrimmedAndConfidentialGuard(t *testing.T) {
	s, st := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	// Add a third visible object so status facets have multiple buckets and costs span ranges.
	st.objs = append(st.objs, &objstore.Object{
		Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-4"},
		RID:     "ri.object.4",
		Version: 1,
		Props: map[string]any{
			"id":            "WO-4",
			"summary":       "brakes hydraulic check",
			"status":        "OPEN",
			"priority":      1,
			"estimatedCost": 5000.0,
		},
	})
	srv := fakeOpenSearchServer(t, []string{"WO-1", "WO-3", "WO-4"}, nil)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}

	// 1. Unauthorized caller requesting facet on CONFIDENTIAL estimatedCost gets 403 FIELD_NOT_PERMITTED.
	_, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query:  "brakes",
		Facets: []FacetRequest{{Field: "estimatedCost"}},
	})
	if !isCode(err, "FIELD_NOT_PERMITTED") {
		t.Fatalf("expected FIELD_NOT_PERMITTED on confidential facet, got %v", err)
	}

	// 2. Per-object authorization denying WO-1 MUST security-trim facets so WO-1 is NOT counted.
	s.Authz = denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-1": true}}
	page, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query:    "brakes",
		PageSize: 1,
		Facets:   []FacetRequest{{Field: "status"}},
	})
	if err != nil {
		t.Fatalf("faceted TextSearch failed: %v", err)
	}
	if page.TotalCount != 2 {
		t.Fatalf("TotalCount = %d, want 2 (WO-3 and WO-4 only)", page.TotalCount)
	}
	if len(page.Data) != 1 || page.NextPageToken == "" {
		t.Fatalf("expected 1 hit + nextPageToken, got len=%d token=%q", len(page.Data), page.NextPageToken)
	}
	statusBuckets := page.Facets["status"]
	totalFacetCount := int64(0)
	for _, b := range statusBuckets {
		totalFacetCount += b.Count
	}
	if totalFacetCount != 2 {
		t.Fatalf("security-trimmed facet sum = %d, want 2 (buckets=%+v)", totalFacetCount, statusBuckets)
	}

	// 3. Finance caller can compute numeric range facets on CONFIDENTIAL estimatedCost.
	finance := Caller{ID: "fin", Groups: []string{"finance"}}
	s.Authz = authz.AllowAll{}
	lo, mid, hi := 0.0, 6000.0, 20000.0
	pageFin, err := s.TextSearch(context.Background(), finance, "WorkOrder", TextSearchRequest{
		Query: "brakes",
		Facets: []FacetRequest{{
			Field: "estimatedCost",
			Ranges: []objstore.RangeBucket{
				{Label: "under-6k", From: &lo, To: &mid},
				{Label: "6k-plus", From: &mid, To: &hi},
			},
		}},
	})
	if err != nil {
		t.Fatalf("finance range facet failed: %v", err)
	}
	if len(pageFin.Facets["estimatedCost"]) == 0 {
		t.Fatalf("expected numeric range facet buckets, got %+v", pageFin.Facets)
	}
}

func TestSearchCursorPaginationStableDisjoint(t *testing.T) {
	s, st := fixture(t)
	withSearch(s.Ontologies.(fakeOnt).o)
	st.objs = append(st.objs,
		&objstore.Object{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-4"}, RID: "ri.object.4", Version: 1, Props: map[string]any{"id": "WO-4", "summary": "brakes 4", "status": "OPEN"}},
		&objstore.Object{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-5"}, RID: "ri.object.5", Version: 1, Props: map[string]any{"id": "WO-5", "summary": "brakes 5", "status": "CLOSED"}},
	)
	var lastCaptured map[string]any
	srv := fakeOpenSearchServer(t, []string{"WO-1", "WO-3", "WO-4", "WO-5"}, &lastCaptured)
	defer srv.Close()
	s.OpenSearch = &search.Client{URL: srv.URL}
	s.Visible = &authz.VisibleSets{Lister: &fakeLister{allowed: map[string][]string{"user:alice": {"WO-1", "WO-3", "WO-4", "WO-5"}}}}

	p1, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "brakes", PageSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(p1.Data) != 2 || p1.Data[0].PK != "WO-1" || p1.Data[1].PK != "WO-3" || p1.NextPageToken == "" {
		t.Fatalf("page 1 = %+v token=%q", p1.Data, p1.NextPageToken)
	}

	p2, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query:     "brakes",
		PageSize:  2,
		PageToken: p1.NextPageToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	if lastCaptured["search_after"] == nil {
		t.Fatalf("expected OpenSearch search_after on page 2, got %v", lastCaptured)
	}
	if len(p2.Data) != 2 || p2.Data[0].PK != "WO-4" || p2.Data[1].PK != "WO-5" {
		t.Fatalf("page 2 = %+v, want [WO-4, WO-5]", p2.Data)
	}

	// Tampered page token -> 400 INVALID_PAGE_TOKEN.
	if _, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query: "brakes", PageToken: "s1.not-valid-token",
	}); !isCode(err, "INVALID_PAGE_TOKEN") {
		t.Fatalf("expected INVALID_PAGE_TOKEN for tampered token, got %v", err)
	}

	// Token bound to a different query -> 400 INVALID_PAGE_TOKEN.
	if _, err := s.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{
		Query: "different-query", PageToken: p1.NextPageToken,
	}); !isCode(err, "INVALID_PAGE_TOKEN") {
		t.Fatalf("expected INVALID_PAGE_TOKEN for mismatched query, got %v", err)
	}
}

func TestScenarioCreatedObjectSearchFusionUnderVisibilityPushdown(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"wo.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: title
  authz:
    fgaType: work_order
  search:
    enabled: true
    textFields: [title]
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
    status: { type: string, required: true }
    titleVec: { type: "vector(3)", derivedFrom: title }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1

	baseStore := &fakeStore{objs: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-BASE"}, RID: "ri.object.base", Version: 1, Props: map[string]any{"id": "WO-BASE", "title": "Baseline turbine inspection", "status": "OPEN"}},
		{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-DENIED"}, RID: "ri.object.denied", Version: 1, Props: map[string]any{"id": "WO-DENIED", "title": "Secret turbine", "status": "OPEN"}},
	}}
	osSrv := fakeOpenSearchServer(t, []string{"WO-BASE", "WO-DENIED"}, nil)
	defer osSrv.Close()

	scenarios := objstore.NewMemScenarioStore()
	scMeta, err := scenarios.CreateScenario(context.Background(), objstore.ScenarioMeta{
		Ontology:        "mro",
		BaseOntologyVer: 1,
		Name:            "NewObjectSearchTest",
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inside Scenario:
	// - WO-NEW: newly created (OpCreate) — NOT present in OpenFGA vis.set!
	// - WO-MARKED: newly created (OpCreate) with CBAC marking "TOP_SECRET" that Alice lacks!
	// - WO-DENIED: modified baseline object that Alice cannot view in OpenFGA!
	_, err = scenarios.AppendScenarioAction(context.Background(), "mro", scMeta.ScenarioID,
		objstore.ScenarioActionEntry{ActionRID: "ri.action-run.s1", ActionType: "create", ActorID: "alice"},
		[]objstore.ScenarioObjectOverlay{
			{
				ObjectType: "WorkOrder", ObjectPK: "WO-NEW", BaseVersion: 0, SimVersion: 1, Op: objstore.OpCreate,
				FullProps: map[string]any{"id": "WO-NEW", "title": "Quantum turbine blade replacement", "status": "DRAFT"},
			},
			{
				ObjectType: "WorkOrder", ObjectPK: "WO-MARKED", BaseVersion: 0, SimVersion: 1, Op: objstore.OpCreate,
				FullProps: map[string]any{"id": "WO-MARKED", "title": "Quantum turbine classified", "status": "DRAFT"},
				Markings:  []string{"TOP_SECRET"}, MarkingsSet: true,
			},
			{
				ObjectType: "WorkOrder", ObjectPK: "WO-DENIED", BaseVersion: 1, SimVersion: 2, Op: objstore.OpModify,
				FullProps: map[string]any{"id": "WO-DENIED", "title": "Quantum turbine unauthorized modify", "status": "OPEN"},
			},
		}, nil)
	if err != nil {
		t.Fatal(err)
	}

	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      baseStore,
		Authz:      denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-DENIED": true}},
		// OpenFGA ListObjects returns ONLY baseline WO-BASE (neither WO-NEW nor WO-DENIED!).
		Visible:    &authz.VisibleSets{Lister: &fakeLister{allowed: map[string][]string{"user:alice": {"WO-BASE"}}}},
		OpenSearch: &search.Client{URL: osSrv.URL},
		Embedder:   keywordEmbedder{},
		Scenarios:  scenarios,
	}

	scCtx, err := svc.WithScenario(context.Background(), "mro", scMeta.ScenarioID, alice)
	if err != nil {
		t.Fatal(err)
	}

	// TextSearch inside Scenario MUST find WO-NEW (despite VisibilityPushdown lacking WO-NEW),
	// MUST block WO-MARKED (missing marking) and WO-DENIED (baseline denied), AND include WO-NEW in facets!
	textPage, err := svc.TextSearch(scCtx, alice, "WorkOrder", TextSearchRequest{
		Query:  "quantum turbine",
		Facets: []FacetRequest{{Field: "status"}},
	})
	if err != nil {
		t.Fatalf("Scenario TextSearch failed: %v", err)
	}
	foundNew := false
	for _, h := range textPage.Data {
		if h.PK == "WO-NEW" {
			foundNew = true
		}
		if h.PK == "WO-MARKED" || h.PK == "WO-DENIED" {
			t.Fatalf("unauthorized object %s leaked into scenario search", h.PK)
		}
	}
	if !foundNew {
		t.Fatalf("expected Scenario-created WO-NEW in TextSearch under VisibilityPushdown, got %+v", textPage.Data)
	}
	foundDraftFacet := false
	for _, b := range textPage.Facets["status"] {
		if b.Value == "DRAFT" && b.Count == 1 {
			foundDraftFacet = true
		}
	}
	if !foundDraftFacet {
		t.Fatalf("expected DRAFT=1 in scenario search facets, got %+v", textPage.Facets)
	}

	// SemanticSearch and HybridSearch inside Scenario MUST also find WO-NEW!
	semPage, err := svc.SemanticSearch(scCtx, alice, "WorkOrder", SemanticSearchRequest{Query: "turbine", K: 5})
	if err != nil {
		t.Fatalf("Scenario SemanticSearch failed: %v", err)
	}
	if !containsHit(semPage.Data, "WO-NEW") || containsHit(semPage.Data, "WO-MARKED") || containsHit(semPage.Data, "WO-DENIED") {
		t.Fatalf("Scenario SemanticSearch hits = %+v", semPage.Data)
	}

	hybPage, err := svc.HybridSearch(scCtx, alice, "WorkOrder", HybridSearchRequest{Query: "quantum turbine", PageSize: 5})
	if err != nil {
		t.Fatalf("Scenario HybridSearch failed: %v", err)
	}
	if !containsHit(hybPage.Data, "WO-NEW") || containsHit(hybPage.Data, "WO-MARKED") || containsHit(hybPage.Data, "WO-DENIED") {
		t.Fatalf("Scenario HybridSearch hits = %+v", hybPage.Data)
	}

	// Baseline search (without Scenario) MUST NOT see WO-NEW!
	basePage, err := svc.TextSearch(context.Background(), alice, "WorkOrder", TextSearchRequest{Query: "quantum"})
	if err != nil {
		t.Fatal(err)
	}
	if containsHit(basePage.Data, "WO-NEW") {
		t.Fatalf("Scenario-created WO-NEW leaked into baseline search")
	}
}

func containsHit(hits []SearchHit, pk string) bool {
	for _, h := range hits {
		if h.PK == pk {
			return true
		}
	}
	return false
}
