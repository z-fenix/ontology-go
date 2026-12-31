// Full-text, semantic (vector), and hybrid (RRF) search over OpenSearch (Spec 4.2).
package query

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// overFetchFactor is how many extra candidates a per_object search reads from OpenSearch per
// visible hit still needed, to absorb the ones a per-object Check rejects.
const overFetchFactor = 3

// maxSearchFetch bounds how many OpenSearch hits a single text/semantic/hybrid search reads.
const maxSearchFetch = 500

// defaultRRFK is the standard Reciprocal Rank Fusion smoothing constant.
const defaultRRFK = 60.0

// TextSearchRequest is a full-text query (Spec 4.2) with an optional scalar pre-filter, facets, cursor pagination, and reranking.
type TextSearchRequest struct {
	Query           string          `json:"query"`
	Where           *objstore.Where `json:"where,omitempty"`
	PageSize        int             `json:"pageSize,omitempty"`
	PageToken       string          `json:"pageToken,omitempty"`
	Facets          []FacetRequest  `json:"facets,omitempty"`
	Rerank          bool            `json:"rerank,omitempty"`
	RerankTopN      int             `json:"rerankTopN,omitempty"`
	Highlight       bool            `json:"highlight,omitempty"`
	OntologyVersion *int64          `json:"ontologyVersion,omitempty"`
}

// SemanticSearchRequest is a vector (k-NN) query with an optional scalar pre-filter, facets, cursor pagination, and reranking.
type SemanticSearchRequest struct {
	Query           string          `json:"query"`
	Where           *objstore.Where `json:"where,omitempty"`
	K               int             `json:"k,omitempty"`
	PageSize        int             `json:"pageSize,omitempty"`
	PageToken       string          `json:"pageToken,omitempty"`
	Facets          []FacetRequest  `json:"facets,omitempty"`
	Rerank          bool            `json:"rerank,omitempty"`
	RerankTopN      int             `json:"rerankTopN,omitempty"`
	Highlight       bool            `json:"highlight,omitempty"`
	OntologyVersion *int64          `json:"ontologyVersion,omitempty"`
}

// HybridSearchRequest combines full-text BM25 and vector k-NN via Reciprocal Rank Fusion (RRF),
// with optional facets, cursor pagination, and reranking.
type HybridSearchRequest struct {
	Query           string          `json:"query"`
	Where           *objstore.Where `json:"where,omitempty"`
	PageSize        int             `json:"pageSize,omitempty"`
	PageToken       string          `json:"pageToken,omitempty"`
	K               int             `json:"k,omitempty"`
	TextWeight      *float64        `json:"textWeight,omitempty"`
	VectorWeight    *float64        `json:"vectorWeight,omitempty"`
	Facets          []FacetRequest  `json:"facets,omitempty"`
	Rerank          bool            `json:"rerank,omitempty"`
	RerankTopN      int             `json:"rerankTopN,omitempty"`
	Highlight       bool            `json:"highlight,omitempty"`
	OntologyVersion *int64          `json:"ontologyVersion,omitempty"`
}

// SearchHit is one result: the object as Service.Search would return it (so the same redaction
// applies), plus the OpenSearch, RRF, or Reranker relevance score and optional redaction-safe highlights.
type SearchHit struct {
	ObjectView
	Score      float64             `json:"score"`
	Highlights map[string][]string `json:"highlights,omitempty"`
}

// SearchResultPage is a text/semantic/hybrid search result.
type SearchResultPage struct {
	Data            []SearchHit              `json:"data"`
	NextPageToken   string                   `json:"nextPageToken,omitempty"`
	TotalCount      int                      `json:"totalCount,omitempty"`
	Facets          map[string][]FacetBucket `json:"facets,omitempty"`
	Reranked        bool                     `json:"reranked,omitempty"`
	OntologyVersion int64                    `json:"ontologyVersion"`
	Visibility      string                   `json:"visibility,omitempty"`
	// IndexIncomplete reports that the built-in index is still being filled or brought up to date, so that hits may
	// be missing or ranked by an older text. The search continues to fill it; ask again later.
	IndexIncomplete bool `json:"indexIncomplete,omitempty"`
	// ScanLimited reports that a per-object search stopped after MaxScan candidates with fewer results than requested.
	ScanLimited bool `json:"scanLimited,omitempty"`
}

func (s *Service) searchConfig(ont *spec.CompiledOntology, typ string) (*spec.ObjectType, error) {
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.Search == nil || !ot.Search.Enabled {
		if s.OpenSearch == nil && s.PgVector != nil {
			return ot, nil
		}
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has no search configuration", typ)
	}
	if s.OpenSearch == nil && s.PgVector == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "search is not configured on this service")
	}
	return ot, nil
}

func (s *Service) compileSearchWhere(c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, w *objstore.Where) (map[string]any, error) {
	if w == nil {
		return nil, nil
	}
	dsl, fields, err := search.CompileWhere(ot, w)
	// Always check field clearances first so an unauthorized caller gets 403 FIELD_NOT_PERMITTED
	// rather than learning whether a confidential field is indexed.
	if cerr := s.checkFields(c, ont, fields); cerr != nil {
		return nil, cerr
	}
	if err != nil {
		switch {
		case errors.Is(err, search.ErrUnsupportedFilter):
			return nil, apperr.BadRequest("UNSUPPORTED_SEARCH_FILTER", "%v", err)
		case errors.Is(err, search.ErrFieldNotIndexed):
			return nil, apperr.BadRequest("FIELD_NOT_INDEXED", "%v", err)
		default:
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
		}
	}
	return dsl, nil
}

// TextSearch runs a full-text query and returns the matching objects visible to c.
func (s *Service) TextSearch(ctx context.Context, c Caller, typ string, req TextSearchRequest) (*SearchResultPage, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := s.searchConfig(ont, typ)
	if err != nil {
		return nil, err
	}
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, err
	}
	if req.Query == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	opts := searchPageOptions{
		PageToken:  req.PageToken,
		Facets:     req.Facets,
		Rerank:     req.Rerank,
		RerankTopN: req.RerankTopN,
		Highlight:  req.Highlight,
	}
	if s.OpenSearch == nil && s.PgVector != nil {
		return s.pgVectorSearchObjects(ctx, c, ont, ot, typ, "text", req.Query, req.Where, req.PageSize, 1.0, 0.0, opts)
	}
	fields := ot.Search.TextFields
	if len(fields) == 0 {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has search.textFields empty", typ)
	}
	whereDSL, err := s.compileSearchWhere(c, ont, ot, req.Where)
	if err != nil {
		return nil, err
	}
	cur, qHash, err := s.validateSearchOptions(c, ont, ot, "text", typ, req.Query, req.Where, opts)
	if err != nil {
		return nil, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &SearchResultPage{
			Data:            []SearchHit{},
			Facets:          computeFacetsFromObjects(ot, nil, opts.Facets),
			Reranked:        opts.Rerank,
			OntologyVersion: ont.Version,
			Visibility:      VisibilityPushdown,
		}, nil
	}
	cols := make([]any, len(fields))
	for i, f := range fields {
		cols[i] = objstore.ColumnName(ot.Properties[f])
	}
	baseClause := map[string]any{"multi_match": map[string]any{"query": req.Query, "fields": cols}}
	return s.runSearch(ctx, c, ont, ot, typ, req.Query, baseClause, req.Where, whereDSL, "text", req.PageSize, opts, cur, qHash,
		func(hits []search.Hit, vis visibility) ([]search.Hit, error) {
			return s.patchTextSearchHits(ctx, c, ot, typ, hits, req.Where, req.Query, vis, false)
		})
}

// SemanticSearch runs a k-NN query over ot's vector(N)+derivedFrom property and returns the
// matching objects visible to c.
func (s *Service) SemanticSearch(ctx context.Context, c Caller, typ string, req SemanticSearchRequest) (*SearchResultPage, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := s.searchConfig(ont, typ)
	if err != nil {
		return nil, err
	}
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, err
	}
	if req.Query == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	opts := searchPageOptions{
		PageToken:  req.PageToken,
		Facets:     req.Facets,
		Rerank:     req.Rerank,
		RerankTopN: req.RerankTopN,
		Highlight:  req.Highlight,
	}
	size := req.PageSize
	if size <= 0 {
		size = req.K
	}
	if s.OpenSearch == nil && s.PgVector != nil {
		return s.pgVectorSearchObjects(ctx, c, ont, ot, typ, "semantic", req.Query, req.Where, size, 0.0, 1.0, opts)
	}
	if s.Embedder == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "no embedder is configured; semantic search is unavailable")
	}
	vecs := search.VectorProperties(ot)
	if len(vecs) == 0 {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has no vector(N)+derivedFrom property", typ)
	}
	whereDSL, err := s.compileSearchWhere(c, ont, ot, req.Where)
	if err != nil {
		return nil, err
	}
	cur, qHash, err := s.validateSearchOptions(c, ont, ot, "semantic", typ, req.Query, req.Where, opts)
	if err != nil {
		return nil, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &SearchResultPage{
			Data:            []SearchHit{},
			Facets:          computeFacetsFromObjects(ot, nil, opts.Facets),
			Reranked:        opts.Rerank,
			OntologyVersion: ont.Version,
			Visibility:      VisibilityPushdown,
		}, nil
	}
	embStart := time.Now()
	vectors, err := s.Embedder.Embed(ctx, []string{req.Query})
	metrics.ObserveEmbedding(err, time.Since(embStart))
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding the query failed").Wrap(err)
	}
	k := req.K
	if k <= 0 {
		k = 10
	}
	if size <= 0 {
		size = k
	}
	knnK := k
	if opts.Rerank {
		pool := opts.RerankTopN
		if pool <= 0 {
			pool = max(size*3, 20)
		}
		if pool > maxRerankPool {
			pool = maxRerankPool
		}
		if pool > knnK {
			knnK = pool
		}
	}
	if len(opts.Facets) > 0 || cur != nil {
		if knnK < size*overFetchFactor {
			knnK = min(max(size*overFetchFactor, 50), maxSearchFetch)
		}
	}
	col := objstore.ColumnName(vecs[0])
	baseClause := map[string]any{"knn": map[string]any{col: map[string]any{"vector": vectors[0], "k": knnK}}}
	return s.runSearch(ctx, c, ont, ot, typ, req.Query, baseClause, req.Where, whereDSL, "semantic", size, opts, cur, qHash,
		func(hits []search.Hit, vis visibility) ([]search.Hit, error) {
			return s.patchVectorSearchHits(ctx, c, ont, ot, typ, hits, req.Where, vecs[0], s.Embedder, vectors[0], vis)
		})
}

// HybridSearch runs BM25 full-text and k-NN vector search concurrently and fuses rankings via RRF.
func (s *Service) HybridSearch(ctx context.Context, c Caller, typ string, req HybridSearchRequest) (*SearchResultPage, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := s.searchConfig(ont, typ)
	if err != nil {
		return nil, err
	}
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, err
	}
	if req.Query == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	opts := searchPageOptions{
		PageToken:  req.PageToken,
		Facets:     req.Facets,
		Rerank:     req.Rerank,
		RerankTopN: req.RerankTopN,
		Highlight:  req.Highlight,
	}
	if s.OpenSearch == nil && s.PgVector != nil {
		tw, vw := 1.0, 1.0
		if req.TextWeight != nil {
			tw = *req.TextWeight
		}
		if req.VectorWeight != nil {
			vw = *req.VectorWeight
		}
		if tw < 0 || vw < 0 || tw+vw <= 0 {
			return nil, apperr.BadRequest("INVALID_QUERY", "textWeight and vectorWeight must be >= 0 with a positive sum")
		}
		size := req.PageSize
		if size <= 0 {
			size = req.K
		}
		return s.pgVectorSearchObjects(ctx, c, ont, ot, typ, "hybrid", req.Query, req.Where, size, tw, vw, opts)
	}
	if len(ot.Search.TextFields) == 0 {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has search.textFields empty", typ)
	}
	vecs := search.VectorProperties(ot)
	if len(vecs) == 0 {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has no vector(N)+derivedFrom property", typ)
	}
	if s.Embedder == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "no embedder is configured; hybrid search is unavailable")
	}
	tw, vw := 1.0, 1.0
	if req.TextWeight != nil {
		tw = *req.TextWeight
	}
	if req.VectorWeight != nil {
		vw = *req.VectorWeight
	}
	if tw < 0 || vw < 0 || tw+vw <= 0 {
		return nil, apperr.BadRequest("INVALID_QUERY", "textWeight and vectorWeight must be >= 0 with a positive sum")
	}
	whereDSL, err := s.compileSearchWhere(c, ont, ot, req.Where)
	if err != nil {
		return nil, err
	}
	cur, qHash, err := s.validateSearchOptions(c, ont, ot, "hybrid", typ, req.Query, req.Where, opts)
	if err != nil {
		return nil, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &SearchResultPage{
			Data:            []SearchHit{},
			Facets:          computeFacetsFromObjects(ot, nil, opts.Facets),
			Reranked:        opts.Rerank,
			OntologyVersion: ont.Version,
			Visibility:      VisibilityPushdown,
		}, nil
	}

	embStart := time.Now()
	vectors, err := s.Embedder.Embed(ctx, []string{req.Query})
	metrics.ObserveEmbedding(err, time.Since(embStart))
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding the query failed").Wrap(err)
	}

	size := req.PageSize
	if size <= 0 {
		size = 10
	}
	candK := req.K
	if candK < size*2 {
		candK = size * 2
	}
	vis := s.visibilityFor(ctx, c, ot)
	if req.Where != nil && whereTouchesMaskedProp(ot, req.Where) {
		vis, err = s.restrictVisByMaskedWhereSQL(ctx, c, ont, ot, typ, req.Where, vis)
		if err != nil {
			return nil, err
		}
	}
	metrics.CountQueryVisibility("hybrid", vis.strategy)
	hasScen := hasScenarioOverlay(ctx, typ)
	fetch := candK
	if vis.strategy == VisibilityPerObject && fetch < size*overFetchFactor {
		fetch = size * overFetchFactor
	}
	if len(opts.Facets) > 0 || opts.Rerank || cur != nil || hasScen {
		if fetch < 200 {
			fetch = 200
		}
	}
	if fetch > maxSearchFetch {
		fetch = maxSearchFetch
	}

	cols := make([]any, len(ot.Search.TextFields))
	for i, f := range ot.Search.TextFields {
		cols[i] = objstore.ColumnName(ot.Properties[f])
	}
	textQuery := buildFilteredQuery(map[string]any{"multi_match": map[string]any{"query": req.Query, "fields": cols}}, whereDSL, vis, fetch)
	vecCol := objstore.ColumnName(vecs[0])
	vecQuery := buildFilteredQuery(map[string]any{"knn": map[string]any{vecCol: map[string]any{"vector": vectors[0], "k": fetch}}}, whereDSL, vis, fetch)

	index := search.IndexName(tenant.OrgFrom(ctx), ont.APIName, typ)
	var textHits, vecHits []search.Hit
	var textErr, vecErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		st := time.Now()
		textHits, _, textErr = s.OpenSearch.Search(ctx, index, textQuery)
		metrics.ObserveSearch("hybrid_text", textErr, time.Since(st))
	}()
	go func() {
		defer wg.Done()
		st := time.Now()
		vecHits, _, vecErr = s.OpenSearch.Search(ctx, index, vecQuery)
		metrics.ObserveSearch("hybrid_vector", vecErr, time.Since(st))
	}()
	wg.Wait()
	if textErr != nil {
		return nil, apperr.New(http.StatusBadGateway, "SEARCH_FAILED", "search failed").Wrap(textErr)
	}
	if vecErr != nil {
		return nil, apperr.New(http.StatusBadGateway, "SEARCH_FAILED", "search failed").Wrap(vecErr)
	}

	textHits, err = s.patchTextSearchHits(ctx, c, ot, typ, textHits, req.Where, req.Query, vis, false)
	if err != nil {
		return nil, queryErr(err)
	}
	vecHits, err = s.patchVectorSearchHits(ctx, c, ont, ot, typ, vecHits, req.Where, vecs[0], s.Embedder, vectors[0], vis)
	if err != nil {
		return nil, queryErr(err)
	}
	fused := rrfFuse(textHits, vecHits, tw, vw)
	return s.hydrateSearchHits(ctx, c, ont, ot, typ, req.Query, fused, vis, size, opts, cur, qHash, len(fused), nil, false, hasScen, false)
}

func rrfFuse(textHits, vecHits []search.Hit, textWeight, vecWeight float64) []search.Hit {
	scores := map[string]float64{}
	if textWeight > 0 {
		for rank, h := range textHits {
			scores[h.ID] += textWeight / (defaultRRFK + float64(rank+1))
		}
	}
	if vecWeight > 0 {
		for rank, h := range vecHits {
			scores[h.ID] += vecWeight / (defaultRRFK + float64(rank+1))
		}
	}
	out := make([]search.Hit, 0, len(scores))
	for id, sc := range scores {
		out = append(out, search.Hit{ID: id, Score: sc})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func buildFilteredQuery(baseClause, whereDSL map[string]any, vis visibility, fetch int) map[string]any {
	var pkTerms map[string]any
	if vis.strategy == VisibilityPushdown {
		pkTerms = map[string]any{"terms": map[string]any{"_pk": anySlice(vis.ids())}}
	}
	q := baseClause
	switch {
	case whereDSL == nil && pkTerms != nil:
		// Preserve single-object filter shape for compatibility with single-filter readers.
		q = map[string]any{"bool": map[string]any{"must": baseClause, "filter": pkTerms}}
	case whereDSL != nil && pkTerms == nil:
		q = map[string]any{"bool": map[string]any{"must": baseClause, "filter": whereDSL}}
	case whereDSL != nil && pkTerms != nil:
		q = map[string]any{"bool": map[string]any{"must": baseClause, "filter": []any{whereDSL, pkTerms}}}
	}
	return map[string]any{"size": fetch, "query": q}
}

func (s *Service) runSearch(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ, queryText string,
	baseClause map[string]any, rawWhere *objstore.Where, whereDSL map[string]any, mode string, wantSize int, opts searchPageOptions, cur *searchCursor, qHash string,
	patch func([]search.Hit, visibility) ([]search.Hit, error)) (*SearchResultPage, error) {
	size := wantSize
	if size <= 0 {
		size = 10
	}
	vis := s.visibilityFor(ctx, c, ot)
	if rawWhere != nil && whereTouchesMaskedProp(ot, rawWhere) {
		var err error
		vis, err = s.restrictVisByMaskedWhereSQL(ctx, c, ont, ot, typ, rawWhere, vis)
		if err != nil {
			return nil, err
		}
	}
	metrics.CountQueryVisibility(mode, vis.strategy)
	hasScen := hasScenarioOverlay(ctx, typ)

	var aggs map[string]any
	useNativeAggs := len(opts.Facets) > 0 && !hasScen && vis.strategy != VisibilityPerObject && !hasRestrictedView(ot)
	if useNativeAggs {
		var ok bool
		if aggs, ok = buildOpenSearchAggs(ot, opts.Facets); !ok {
			useNativeAggs = false
		}
	}
	useSearchAfter := cur != nil && !hasScen && !opts.Rerank && vis.strategy != VisibilityPerObject && !hasRestrictedView(ot)

	fetch := size + 1
	if vis.strategy == VisibilityPerObject || hasRestrictedView(ot) {
		fetch = max(fetch, size*overFetchFactor)
	}
	if opts.Rerank {
		pool := opts.RerankTopN
		if pool <= 0 {
			pool = max(size*3, 20)
		}
		if pool > maxRerankPool {
			pool = maxRerankPool
		}
		fetch = max(fetch, pool)
	}
	if len(opts.Facets) > 0 && !useNativeAggs {
		fetch = max(fetch, 200)
	}
	if cur != nil && !useSearchAfter {
		fetch = maxSearchFetch
	}
	if hasScen {
		fetch = max(fetch, size*3)
	}
	if fetch > maxSearchFetch {
		fetch = maxSearchFetch
	}

	query := buildFilteredQuery(baseClause, whereDSL, vis, fetch)
	query["sort"] = []any{
		map[string]any{"_score": "desc"},
		map[string]any{"_pk": "asc"},
	}
	if useSearchAfter {
		query["search_after"] = []any{cur.Score, cur.PK}
	}
	if useNativeAggs {
		query["aggs"] = aggs
	}

	index := search.IndexName(tenant.OrgFrom(ctx), ont.APIName, typ)
	st := time.Now()
	hits, osTotal, rawAggs, err := s.OpenSearch.SearchWithAggs(ctx, index, query)
	metrics.ObserveSearch(mode, err, time.Since(st))
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "SEARCH_FAILED", "search failed").Wrap(err)
	}
	osMore := len(hits) >= fetch
	if patch != nil {
		hits, err = patch(hits, vis)
		if err != nil {
			return nil, queryErr(err)
		}
	}
	return s.hydrateSearchHits(ctx, c, ont, ot, typ, queryText, hits, vis, size, opts, cur, qHash, osTotal, rawAggs, useNativeAggs, hasScen, osMore)
}

func (s *Service) hydrateSearchHits(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ, queryText string,
	hits []search.Hit, vis visibility, size int, opts searchPageOptions, cur *searchCursor, qHash string,
	osTotal int, rawAggs map[string]json.RawMessage, useNativeAggs, hasScen, osMore bool) (*SearchResultPage, error) {
	page := &SearchResultPage{
		Data:            []SearchHit{},
		OntologyVersion: ont.Version,
		Visibility:      vis.strategy,
		Reranked:        opts.Rerank,
	}
	if len(hits) == 0 {
		if len(opts.Facets) > 0 {
			page.Facets = computeFacetsFromObjects(ot, nil, opts.Facets)
		}
		return page, nil
	}

	refs := make([]objstore.ObjectRef, 0, len(hits))
	scores := make(map[string]float64, len(hits))
	seenRef := make(map[string]bool, len(hits))
	for _, h := range hits {
		if seenRef[h.ID] {
			continue
		}
		seenRef[h.ID] = true
		refs = append(refs, objstore.ObjectRef{Type: typ, PK: h.ID})
		scores[h.ID] = h.Score
	}
	objs, err := s.storeFor(ctx).GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}

	needFullWindow := len(opts.Facets) > 0 || opts.Rerank || cur != nil
	var visibleObjs []*objstore.Object
	rejectedByPermitted := 0
	for _, ref := range refs {
		o := objs[ref]
		if o == nil {
			continue
		}
		var ok bool
		if vis.strategy == VisibilityPerObject {
			ok, err = s.visibleObject(ctx, c, ot, o)
		} else {
			ok, err = s.permitted(c, ot, o)
			if err == nil && !ok {
				rejectedByPermitted++
			}
		}
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		visibleObjs = append(visibleObjs, o)
		if !needFullWindow && len(visibleObjs) >= size+1 {
			break
		}
	}

	sortScoredObjects(visibleObjs, scores)
	page.TotalCount = len(visibleObjs)
	if !hasScen && vis.strategy != VisibilityPerObject && !hasRestrictedView(ot) && rejectedByPermitted == 0 && cur == nil && osTotal > len(visibleObjs) {
		page.TotalCount = osTotal
	}

	if len(opts.Facets) > 0 {
		if useNativeAggs && rejectedByPermitted == 0 {
			if parsed, ok := parseOpenSearchAggs(rawAggs, opts.Facets); ok {
				page.Facets = parsed
			}
		}
		if page.Facets == nil {
			page.Facets = computeFacetsFromObjectsForActor(ot, c.ActorContext(), true, visibleObjs, opts.Facets)
		}
	}

	if opts.Rerank {
		visibleObjs, err = s.applyRerank(ctx, c, ot, queryText, visibleObjs, scores, size, opts.RerankTopN)
		if err != nil {
			return nil, err
		}
		if opts.RerankTopN > 0 && len(visibleObjs) < page.TotalCount {
			page.TotalCount = len(visibleObjs)
		}
	}

	pageObjs, hasMore := sliceSearchPage(visibleObjs, scores, cur, size, osMore && !opts.Rerank && !hasScen && len(opts.Facets) == 0)
	if hasMore && len(pageObjs) > 0 {
		last := pageObjs[len(pageObjs)-1]
		page.NextPageToken = s.pageTokens().encodeSearchCursor(searchCursor{Score: scores[last.Ref.PK], PK: last.Ref.PK}, ont.Version, qHash)
	}

	views, err := s.views(ctx, c, ont, pageObjs)
	if err != nil {
		return nil, err
	}
	for _, view := range views {
		hit := SearchHit{ObjectView: view, Score: scores[view.PK]}
		if opts.Highlight {
			hit.Highlights = buildSafeSearchHighlights(ot, view, queryText)
		}
		page.Data = append(page.Data, hit)
	}
	return page, nil
}

func anySlice(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
