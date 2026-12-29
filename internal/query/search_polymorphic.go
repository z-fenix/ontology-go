package query

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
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

// MultiObjectHybridSearchRequest searches across multiple (or all) search-capable ObjectTypes in one ontology
// with unified security-trimmed RRF fusion, optional reranking, dynamic _objectType/property facets, and highlights.
type MultiObjectHybridSearchRequest struct {
	Query           string          `json:"query"`
	ObjectTypes     []string        `json:"objectTypes,omitempty"`
	Mode            string          `json:"mode,omitempty"` // hybrid (default) | text | semantic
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

// InterfaceTextSearch runs a polymorphic full-text search across every search-capable implementing type of iface.
func (s *Service) InterfaceTextSearch(ctx context.Context, c Caller, iface string, req TextSearchRequest) (*SearchResultPage, error) {
	return s.interfaceMultiSearch(ctx, c, iface, "text", req.Query, req.Where, req.PageSize, 0, 1.0, 0.0, searchPageOptions{
		PageToken:  req.PageToken,
		Facets:     req.Facets,
		Rerank:     req.Rerank,
		RerankTopN: req.RerankTopN,
		Highlight:  req.Highlight,
	}, req.OntologyVersion)
}

// InterfaceSemanticSearch runs a polymorphic semantic vector search across every search-capable implementing type of iface.
func (s *Service) InterfaceSemanticSearch(ctx context.Context, c Caller, iface string, req SemanticSearchRequest) (*SearchResultPage, error) {
	size := req.PageSize
	if size <= 0 {
		size = req.K
	}
	return s.interfaceMultiSearch(ctx, c, iface, "semantic", req.Query, req.Where, size, req.K, 0.0, 1.0, searchPageOptions{
		PageToken:  req.PageToken,
		Facets:     req.Facets,
		Rerank:     req.Rerank,
		RerankTopN: req.RerankTopN,
		Highlight:  req.Highlight,
	}, req.OntologyVersion)
}

// InterfaceHybridSearch runs a polymorphic BM25 + vector RRF hybrid search across every search-capable implementing type of iface.
func (s *Service) InterfaceHybridSearch(ctx context.Context, c Caller, iface string, req HybridSearchRequest) (*SearchResultPage, error) {
	tw, vw, err := resolveHybridWeights(req.TextWeight, req.VectorWeight)
	if err != nil {
		return nil, err
	}
	size := req.PageSize
	if size <= 0 {
		size = req.K
	}
	return s.interfaceMultiSearch(ctx, c, iface, "hybrid", req.Query, req.Where, size, req.K, tw, vw, searchPageOptions{
		PageToken:  req.PageToken,
		Facets:     req.Facets,
		Rerank:     req.Rerank,
		RerankTopN: req.RerankTopN,
		Highlight:  req.Highlight,
	}, req.OntologyVersion)
}

// MultiObjectHybridSearch searches across specified objectTypes (or all search-capable types in the ontology)
// with unified security-trimmed scoring, optional _objectType / shared-property facets, and redaction-safe highlights.
func (s *Service) MultiObjectHybridSearch(ctx context.Context, c Caller, req MultiObjectHybridSearchRequest) (*SearchResultPage, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if strings.TrimSpace(req.Query) == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "hybrid"
	}
	if mode != "hybrid" && mode != "text" && mode != "semantic" {
		return nil, apperr.BadRequest("INVALID_QUERY", "mode must be hybrid, text, or semantic; got %q", req.Mode)
	}
	tw, vw := 1.0, 1.0
	if mode == "text" {
		tw, vw = 1.0, 0.0
	} else if mode == "semantic" {
		tw, vw = 0.0, 1.0
	} else {
		var err error
		tw, vw, err = resolveHybridWeights(req.TextWeight, req.VectorWeight)
		if err != nil {
			return nil, err
		}
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if s.OpenSearch == nil && s.PgVector == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "search is not configured on this service")
	}

	var types []string
	if len(req.ObjectTypes) > 0 {
		seen := make(map[string]bool, len(req.ObjectTypes))
		for _, raw := range req.ObjectTypes {
			t := strings.TrimSpace(raw)
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			ot, err := objectType(ont, t)
			if err != nil {
				return nil, err
			}
			if !s.typeSupportsSearchMode(ot, mode) {
				return nil, apperr.BadRequest("SEARCH_NOT_CONFIGURED", "object type %q is not configured for %s search", t, mode)
			}
			types = append(types, t)
		}
		sort.Strings(types)
	} else {
		for name, ot := range ont.ObjectTypes {
			if ot == nil || ot.IsVirtual() || ot.IsVirtualTable() {
				continue
			}
			if s.typeSupportsSearchMode(ot, mode) {
				types = append(types, name)
			}
		}
		sort.Strings(types)
	}
	if len(types) == 0 {
		return nil, apperr.BadRequest("SEARCH_NOT_CONFIGURED", "no object types in ontology %q are configured for %s search", ont.APIName, mode)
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
	scopeKey := "multi:" + strings.Join(types, ",")
	return s.runMultiTypeSearch(ctx, c, ont, types, scopeKey, mode, req.Query, req.Where, size, req.K, tw, vw, opts)
}

func resolveHybridWeights(textW, vecW *float64) (float64, float64, error) {
	tw, vw := 1.0, 1.0
	if textW != nil {
		tw = *textW
	}
	if vecW != nil {
		vw = *vecW
	}
	if tw < 0 || vw < 0 || tw+vw <= 0 {
		return 0, 0, apperr.BadRequest("INVALID_QUERY", "textWeight and vectorWeight must be >= 0 with a positive sum")
	}
	return tw, vw, nil
}

func (s *Service) typeSupportsSearchMode(ot *spec.ObjectType, mode string) bool {
	if ot == nil || !ot.HasMaterializedTable() {
		return false
	}
	if s.OpenSearch == nil && s.PgVector != nil {
		return true
	}
	if ot.Search == nil || !ot.Search.Enabled {
		return false
	}
	switch mode {
	case "text":
		return len(ot.Search.TextFields) > 0
	case "semantic":
		return len(search.VectorProperties(ot)) > 0
	default: // hybrid
		return len(ot.Search.TextFields) > 0 && len(search.VectorProperties(ot)) > 0
	}
}

func (s *Service) interfaceMultiSearch(
	ctx context.Context,
	c Caller,
	iface, mode, queryText string,
	where *objstore.Where,
	size, k int,
	tw, vw float64,
	opts searchPageOptions,
	version *int64,
) (*SearchResultPage, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if strings.TrimSpace(queryText) == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	it, allImpls, err := interfaceType(ont, iface)
	if err != nil {
		return nil, err
	}
	if err := checkInterfaceWhere(ont, it, where, nil); err != nil {
		return nil, err
	}
	// Validate facet fields belong to interface (or special _objectType).
	for _, f := range opts.Facets {
		field := strings.TrimSpace(f.Field)
		if field == "" {
			return nil, apperr.BadRequest("INVALID_QUERY", "facet field must not be empty")
		}
		if field == "_objectType" {
			continue
		}
		if it.Properties[field] == nil {
			return nil, apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
				"%q is not a property of interface %q; interface facets may only reference interface properties or _objectType", field, it.APIName)
		}
	}
	if s.OpenSearch == nil && s.PgVector == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "search is not configured on this service")
	}

	var types []string
	for _, t := range allImpls {
		if ot := ont.ObjectTypes[t]; s.typeSupportsSearchMode(ot, mode) {
			types = append(types, t)
		}
	}
	if len(types) == 0 {
		return nil, apperr.BadRequest("SEARCH_NOT_CONFIGURED", "no implementing object type of interface %q is configured for %s search", iface, mode)
	}
	return s.runMultiTypeSearch(ctx, c, ont, types, "interface:"+iface, mode, queryText, where, size, k, tw, vw, opts)
}

func (s *Service) runMultiTypeSearch(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	types []string,
	scopeKey, mode, queryText string,
	where *objstore.Where,
	size, k int,
	tw, vw float64,
	opts searchPageOptions,
) (*SearchResultPage, error) {
	if opts.Rerank && !isRerankerConfigured(s.Reranker) {
		return nil, apperr.New(http.StatusServiceUnavailable, "RERANK_NOT_CONFIGURED",
			"rerank was requested, but no reranker is configured on this service (set ONTO_RERANK_URL)")
	}
	if opts.RerankTopN < 0 {
		return nil, apperr.BadRequest("INVALID_QUERY", "rerankTopN must be >= 0")
	}
	if len(opts.Facets) > maxFacetRequests {
		return nil, apperr.BadRequest("INVALID_QUERY", "at most %d facets may be requested at once", maxFacetRequests)
	}

	// Validate where & facet field permissions across every target type before running queries.
	var extraFacetFields []string
	for _, f := range opts.Facets {
		field := strings.TrimSpace(f.Field)
		if field == "" {
			return nil, apperr.BadRequest("INVALID_QUERY", "facet field must not be empty")
		}
		if f.Size < 0 {
			return nil, apperr.BadRequest("INVALID_QUERY", "facet size for %s must be >= 0", field)
		}
		if field == "_objectType" {
			continue
		}
		extraFacetFields = append(extraFacetFields, field)
		for i, rb := range f.Ranges {
			if rb.From == nil && rb.To == nil {
				return nil, apperr.BadRequest("INVALID_QUERY", "range facet %s[%d] must set from or to", field, i)
			}
			if rb.From != nil && rb.To != nil && *rb.From >= *rb.To {
				return nil, apperr.BadRequest("INVALID_QUERY", "range facet %s[%d] requires from < to", field, i)
			}
		}
	}
	for _, typ := range types {
		ot := ont.ObjectTypes[typ]
		if where != nil {
			qFields, err := objstore.QueryFields(ont, typ, where, nil)
			if err != nil {
				return nil, queryErr(err)
			}
			if err := s.checkFields(c, ont, qFields); err != nil {
				return nil, err
			}
		}
		var facetQFields []objstore.QueryField
		for _, ff := range extraFacetFields {
			if ot.Properties[ff] != nil {
				if ot.Properties[ff].Type.Base == spec.TVector {
					return nil, apperr.BadRequest("INVALID_QUERY", "facet property %s.%s cannot be a vector", typ, ff)
				}
				facetQFields = append(facetQFields, objstore.QueryField{Type: typ, Field: ff})
			}
		}
		if len(facetQFields) > 0 {
			if err := s.checkFields(c, ont, facetQFields); err != nil {
				return nil, err
			}
		}
	}

	qHash := searchQueryHash(mode, scopeKey, queryText, where, opts.Rerank, opts.RerankTopN)
	cur, err := s.pageTokens().decodeSearchCursor(opts.PageToken, ont.Version, qHash)
	if err != nil {
		return nil, err
	}

	if size <= 0 {
		size = 10
	}
	if size > 100 {
		size = 100
	}
	perTypeFetch := max(size*2, k)
	if perTypeFetch < 30 {
		perTypeFetch = 30
	}
	if len(opts.Facets) > 0 || opts.Rerank || cur != nil {
		perTypeFetch = max(perTypeFetch, 200)
	}
	if perTypeFetch > maxSearchFetch {
		perTypeFetch = maxSearchFetch
	}

	usePgVector := s.OpenSearch == nil && s.PgVector != nil
	var emb search.Embedder
	var embMode string
	var qVec []float32
	if mode == "semantic" || mode == "hybrid" {
		if usePgVector {
			if emb, embMode, err = s.resolvePgVectorEmbedder(ctx); err != nil {
				return nil, err
			}
		} else {
			if s.Embedder == nil {
				return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "no embedder is configured; semantic/hybrid search is unavailable")
			}
			emb = s.Embedder
		}
		embStart := time.Now()
		vecs, eerr := emb.Embed(ctx, []string{queryText})
		metrics.ObserveEmbedding(eerr, time.Since(embStart))
		if eerr != nil {
			return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding the query failed").Wrap(eerr)
		}
		qVec = vecs[0]
	}

	type typeCandidate struct {
		ref      objstore.ObjectRef
		obj      *objstore.Object
		textNorm float64
		hasText  bool
		vecScore float64
		hasVec   bool
	}

	allCands := make([]*typeCandidate, 0)
	indexIncomplete := false
	scanLimited := false

	for _, typ := range types {
		ot := ont.ObjectTypes[typ]
		if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
			continue
		}
		tHits, vHits, incomplete, limited, err := s.fetchTypeSearchHits(
			ctx, c, ont, ot, typ, mode, queryText, where, usePgVector, emb, embMode, qVec, perTypeFetch,
		)
		if err != nil {
			return nil, err
		}
		if incomplete {
			indexIncomplete = true
		}
		if limited {
			scanLimited = true
		}
		if len(tHits) == 0 && len(vHits) == 0 {
			continue
		}

		// Normalize lexical scores within each object type index so differing table sizes / IDF scales compare fairly.
		maxText := 0.0
		for _, h := range tHits {
			if h.Score > maxText {
				maxText = h.Score
			}
		}
		byPK := map[string]*typeCandidate{}
		orderPKs := make([]string, 0, len(tHits)+len(vHits))
		getOrCreate := func(pk string) *typeCandidate {
			if tc, ok := byPK[pk]; ok {
				return tc
			}
			tc := &typeCandidate{ref: objstore.ObjectRef{Type: typ, PK: pk}}
			byPK[pk] = tc
			orderPKs = append(orderPKs, pk)
			return tc
		}
		for _, h := range tHits {
			tc := getOrCreate(h.ID)
			norm := h.Score
			if maxText > 0 {
				norm = h.Score / maxText
			}
			if !tc.hasText || norm > tc.textNorm {
				tc.textNorm = norm
				tc.hasText = true
			}
		}
		for _, h := range vHits {
			tc := getOrCreate(h.ID)
			if !tc.hasVec || h.Score > tc.vecScore {
				tc.vecScore = h.Score
				tc.hasVec = true
			}
		}

		refs := make([]objstore.ObjectRef, 0, len(orderPKs))
		for _, pk := range orderPKs {
			refs = append(refs, objstore.ObjectRef{Type: typ, PK: pk})
		}
		objs, err := s.storeFor(ctx).GetMany(ctx, ont, refs)
		if err != nil {
			return nil, queryErr(err)
		}
		vis := s.sqlVisibilityFor(ctx, c, ont, ot)
		for _, pk := range orderPKs {
			ref := objstore.ObjectRef{Type: typ, PK: pk}
			o := objs[ref]
			if o == nil {
				continue
			}
			var ok bool
			if vis.strategy == VisibilityPerObject {
				ok, err = s.visibleObject(ctx, c, ot, o)
			} else {
				ok, err = s.permitted(c, ot, o)
			}
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			tc := byPK[pk]
			tc.obj = o
			allCands = append(allCands, tc)
		}
	}

	// Unified cross-type ranking:
	// - "text": normalized lexical score
	// - "semantic": vector cosine score
	// - "hybrid": global RRF over cross-type ranked text & vector lists!
	scores := make(map[objstore.ObjectRef]float64, len(allCands))
	switch mode {
	case "text":
		for _, tc := range allCands {
			scores[tc.ref] = tc.textNorm
		}
	case "semantic":
		for _, tc := range allCands {
			scores[tc.ref] = tc.vecScore
		}
	default: // hybrid RRF
		var textRanked, vecRanked []*typeCandidate
		for _, tc := range allCands {
			if tc.hasText {
				textRanked = append(textRanked, tc)
			}
			if tc.hasVec {
				vecRanked = append(vecRanked, tc)
			}
		}
		sort.Slice(textRanked, func(i, j int) bool {
			if textRanked[i].textNorm != textRanked[j].textNorm {
				return textRanked[i].textNorm > textRanked[j].textNorm
			}
			if textRanked[i].ref.Type != textRanked[j].ref.Type {
				return textRanked[i].ref.Type < textRanked[j].ref.Type
			}
			return textRanked[i].ref.PK < textRanked[j].ref.PK
		})
		sort.Slice(vecRanked, func(i, j int) bool {
			if vecRanked[i].vecScore != vecRanked[j].vecScore {
				return vecRanked[i].vecScore > vecRanked[j].vecScore
			}
			if vecRanked[i].ref.Type != vecRanked[j].ref.Type {
				return vecRanked[i].ref.Type < vecRanked[j].ref.Type
			}
			return vecRanked[i].ref.PK < vecRanked[j].ref.PK
		})
		if tw > 0 {
			for rank, tc := range textRanked {
				scores[tc.ref] += tw / (defaultRRFK + float64(rank+1))
			}
		}
		if vw > 0 {
			for rank, tc := range vecRanked {
				scores[tc.ref] += vw / (defaultRRFK + float64(rank+1))
			}
		}
	}

	visibleObjs := make([]*objstore.Object, 0, len(allCands))
	for _, tc := range allCands {
		visibleObjs = append(visibleObjs, tc.obj)
	}
	sortMultiScoredObjects(visibleObjs, scores)

	page := &SearchResultPage{
		Data:            []SearchHit{},
		TotalCount:      len(visibleObjs),
		Reranked:        opts.Rerank,
		OntologyVersion: ont.Version,
		Visibility:      VisibilityScatter,
		IndexIncomplete: indexIncomplete,
		ScanLimited:     scanLimited,
	}

	effectiveFacets := opts.Facets
	if len(effectiveFacets) == 0 && len(visibleObjs) > 0 {
		effectiveFacets = []FacetRequest{{Field: "_objectType"}}
	}
	if len(effectiveFacets) > 0 {
		page.Facets = computeMultiTypeFacets(ont, c.ActorContext(), visibleObjs, effectiveFacets)
	}

	if opts.Rerank && len(visibleObjs) > 0 {
		visibleObjs, err = s.applyMultiTypeRerank(ctx, c, ont, queryText, visibleObjs, scores, size, opts.RerankTopN)
		if err != nil {
			return nil, err
		}
		if opts.RerankTopN > 0 && len(visibleObjs) < page.TotalCount {
			page.TotalCount = len(visibleObjs)
		}
	}

	pageObjs, hasMore := sliceMultiSearchPage(visibleObjs, scores, cur, size)
	if hasMore && len(pageObjs) > 0 {
		last := pageObjs[len(pageObjs)-1]
		page.NextPageToken = s.pageTokens().encodeSearchCursor(searchCursor{
			Score: scores[last.Ref],
			Type:  last.Ref.Type,
			PK:    last.Ref.PK,
		}, ont.Version, qHash)
	}

	views, err := s.views(ctx, c, ont, pageObjs)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		hit := SearchHit{
			ObjectView: v,
			Score:      scores[objstore.ObjectRef{Type: v.Type, PK: v.PK}],
		}
		if opts.Highlight {
			hit.Highlights = buildSafeSearchHighlights(ont.ObjectTypes[v.Type], v, queryText)
		}
		page.Data = append(page.Data, hit)
	}
	return page, nil
}

func (s *Service) fetchTypeSearchHits(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	typ, mode, queryText string,
	where *objstore.Where,
	usePgVector bool,
	emb search.Embedder,
	embMode string,
	qVec []float32,
	fetch int,
) (textHits, vecHits []search.Hit, indexIncomplete, scanLimited bool, err error) {
	hasScen := hasScenarioOverlay(ctx, typ)
	if usePgVector {
		ix := search.PgVectorIndex{Ontology: ont.APIName, ObjectType: typ, Mode: search.IndexModeText}
		if mode == "semantic" || mode == "hybrid" {
			ix.Mode = embMode
		}
		indexed, uerr := s.updateSearchIndex(ctx, ont, ix, emb)
		if uerr != nil {
			return nil, nil, false, false, uerr
		}
		indexIncomplete = !indexed

		visMap, verr := s.linkedVisFor(ctx, c, ont, ot, where, nil)
		if verr != nil {
			return nil, nil, false, false, queryErr(verr)
		}
		vis := s.sqlVisibilityFor(ctx, c, ont, ot)
		sq, none := vis.restrict(typ, objstore.SearchQuery{Where: where, Vis: visMap})
		var filter search.KeyFilter
		if !none {
			if filter.SQL, filter.Args, err = objstore.CompileKeysSQL(ctx, ont, typ, sq); err != nil {
				return nil, nil, false, false, queryErr(err)
			}
			if mode == "text" || mode == "hybrid" {
				textHits, err = s.PgVector.Text(ctx, ix, queryText, filter, fetch)
				if err != nil {
					return nil, nil, false, false, apperr.New(http.StatusInternalServerError, "PGVECTOR_SEARCH_FAILED", "pgvector search failed").Wrap(err)
				}
			}
			if mode == "semantic" || mode == "hybrid" {
				vecHits, err = s.PgVector.Semantic(ctx, ix, qVec, filter, fetch)
				if err != nil {
					return nil, nil, false, false, apperr.New(http.StatusInternalServerError, "PGVECTOR_SEARCH_FAILED", "pgvector search failed").Wrap(err)
				}
			}
		}
		if hasScen {
			if mode == "text" || mode == "hybrid" {
				textHits, err = s.patchTextSearchHits(ctx, c, ot, typ, textHits, where, queryText, vis, true)
				if err != nil {
					return nil, nil, false, false, queryErr(err)
				}
			}
			if mode == "semantic" || mode == "hybrid" {
				vecHits, err = s.patchVectorSearchHits(ctx, c, ont, ot, typ, vecHits, where, nil, emb, qVec, vis)
				if err != nil {
					return nil, nil, false, false, queryErr(err)
				}
			}
		}
		return textHits, vecHits, indexIncomplete, false, nil
	}

	// OpenSearch path.
	whereDSL, err := s.compileSearchWhere(c, ont, ot, where)
	if err != nil {
		return nil, nil, false, false, err
	}
	vis := s.visibilityFor(ctx, c, ot)
	if where != nil && whereTouchesMaskedProp(ot, where) {
		vis, err = s.restrictVisByMaskedWhereSQL(ctx, c, ont, ot, typ, where, vis)
		if err != nil {
			return nil, nil, false, false, err
		}
		if vis.strategy == VisibilityPushdown && len(vis.ids()) == 0 && !hasScen {
			return nil, nil, false, false, nil
		}
	}
	index := search.IndexName(tenant.OrgFrom(ctx), ont.APIName, typ)
	vecs := search.VectorProperties(ot)

	var textErr, vecErr error
	var wg sync.WaitGroup
	if mode == "text" || mode == "hybrid" {
		cols := make([]any, len(ot.Search.TextFields))
		for i, f := range ot.Search.TextFields {
			cols[i] = objstore.ColumnName(ot.Properties[f])
		}
		tq := buildFilteredQuery(map[string]any{"multi_match": map[string]any{"query": queryText, "fields": cols}}, whereDSL, vis, fetch)
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := time.Now()
			textHits, _, textErr = s.OpenSearch.Search(ctx, index, tq)
			metrics.ObserveSearch("multi_"+mode+"_text", textErr, time.Since(st))
		}()
	}
	if mode == "semantic" || mode == "hybrid" {
		vecCol := objstore.ColumnName(vecs[0])
		vq := buildFilteredQuery(map[string]any{"knn": map[string]any{vecCol: map[string]any{"vector": qVec, "k": fetch}}}, whereDSL, vis, fetch)
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := time.Now()
			vecHits, _, vecErr = s.OpenSearch.Search(ctx, index, vq)
			metrics.ObserveSearch("multi_"+mode+"_vector", vecErr, time.Since(st))
		}()
	}
	wg.Wait()
	if textErr != nil {
		return nil, nil, false, false, apperr.New(http.StatusBadGateway, "SEARCH_FAILED", "search failed").Wrap(textErr)
	}
	if vecErr != nil {
		return nil, nil, false, false, apperr.New(http.StatusBadGateway, "SEARCH_FAILED", "search failed").Wrap(vecErr)
	}
	if hasScen {
		if mode == "text" || mode == "hybrid" {
			textHits, err = s.patchTextSearchHits(ctx, c, ot, typ, textHits, where, queryText, vis, false)
			if err != nil {
				return nil, nil, false, false, queryErr(err)
			}
		}
		if mode == "semantic" || mode == "hybrid" {
			vecHits, err = s.patchVectorSearchHits(ctx, c, ont, ot, typ, vecHits, where, vecs[0], emb, qVec, vis)
			if err != nil {
				return nil, nil, false, false, queryErr(err)
			}
		}
	}
	return textHits, vecHits, false, false, nil
}

func sortMultiScoredObjects(objs []*objstore.Object, scores map[objstore.ObjectRef]float64) {
	sort.Slice(objs, func(i, j int) bool {
		si, sj := scores[objs[i].Ref], scores[objs[j].Ref]
		if si != sj {
			return si > sj
		}
		if objs[i].Ref.Type != objs[j].Ref.Type {
			return objs[i].Ref.Type < objs[j].Ref.Type
		}
		return objs[i].Ref.PK < objs[j].Ref.PK
	})
}

func afterMultiSearchCursor(score float64, ref objstore.ObjectRef, cur *searchCursor) bool {
	if cur == nil {
		return true
	}
	if score != cur.Score {
		return score < cur.Score
	}
	if cur.Type != "" && ref.Type != cur.Type {
		return ref.Type > cur.Type
	}
	return ref.PK > cur.PK
}

func sliceMultiSearchPage(objs []*objstore.Object, scores map[objstore.ObjectRef]float64, cur *searchCursor, size int) ([]*objstore.Object, bool) {
	if size <= 0 {
		size = 10
	}
	filtered := objs
	if cur != nil {
		filtered = make([]*objstore.Object, 0, len(objs))
		for _, o := range objs {
			if afterMultiSearchCursor(scores[o.Ref], o.Ref, cur) {
				filtered = append(filtered, o)
			}
		}
	}
	if len(filtered) > size {
		return filtered[:size], true
	}
	return filtered, false
}

func (s *Service) applyMultiTypeRerank(ctx context.Context, c Caller, ont *spec.CompiledOntology, queryText string, objs []*objstore.Object, scores map[objstore.ObjectRef]float64, limit, topN int) ([]*objstore.Object, error) {
	if len(objs) == 0 {
		return objs, nil
	}
	poolLimit := topN
	if poolLimit <= 0 {
		poolLimit = max(limit*3, 20)
	}
	if poolLimit > maxRerankPool {
		poolLimit = maxRerankPool
	}
	if poolLimit > len(objs) {
		poolLimit = len(objs)
	}
	pool := objs[:poolLimit]
	docs := make([]string, len(pool))
	for i, o := range pool {
		ot := ont.ObjectTypes[o.Ref.Type]
		if ot != nil {
			docs[i] = s.objectSearchableTextForCaller(c, ot, o)
		} else {
			docs[i] = fmt.Sprintf("%s %s", o.Ref.Type, o.Ref.PK)
		}
	}
	reqTopN := topN
	if reqTopN <= 0 || reqTopN > len(pool) {
		reqTopN = len(pool)
	}
	results, err := s.Reranker.Rerank(ctx, queryText, docs, reqTopN)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "RERANK_FAILED", "rerank provider call failed").Wrap(err)
	}
	seen := make(map[int]bool, len(results))
	out := make([]*objstore.Object, 0, len(results))
	for _, r := range results {
		if r.Index < 0 || r.Index >= len(pool) || seen[r.Index] {
			continue
		}
		seen[r.Index] = true
		o := pool[r.Index]
		scores[o.Ref] = r.Score
		out = append(out, o)
	}
	sortMultiScoredObjects(out, scores)
	return out, nil
}

func computeMultiTypeFacets(ont *spec.CompiledOntology, actor authz.ActorContext, objs []*objstore.Object, facets []FacetRequest) map[string][]FacetBucket {
	if len(facets) == 0 {
		return nil
	}
	out := make(map[string][]FacetBucket, len(facets))
	for _, f := range facets {
		field := strings.TrimSpace(f.Field)
		if field == "_objectType" {
			counts := map[string]int64{}
			for _, o := range objs {
				counts[o.Ref.Type]++
			}
			out[field] = sortedFacetBuckets(counts, f.Size)
			continue
		}
		if len(f.Ranges) > 0 {
			counts := make([]int64, len(f.Ranges))
			for _, o := range objs {
				if isFacetCellMasked(ont.ObjectTypes[o.Ref.Type], actor, o, field) {
					continue
				}
				v, ok := numericValue(o.Props[field])
				if !ok {
					continue
				}
				for i, rb := range f.Ranges {
					if rb.From != nil && v < *rb.From {
						continue
					}
					if rb.To != nil && v >= *rb.To {
						continue
					}
					counts[i]++
					break
				}
			}
			buckets := make([]FacetBucket, 0, len(f.Ranges))
			for i, rb := range f.Ranges {
				if counts[i] > 0 {
					buckets = append(buckets, FacetBucket{Value: facetRangeLabel(rb, i), Count: counts[i]})
				}
			}
			out[field] = buckets
			continue
		}
		counts := map[string]int64{}
		for _, o := range objs {
			if isFacetCellMasked(ont.ObjectTypes[o.Ref.Type], actor, o, field) {
				continue
			}
			raw, exists := o.Props[field]
			if !exists || raw == nil {
				continue
			}
			switch arr := raw.(type) {
			case []any:
				for _, elem := range arr {
					if elem != nil {
						counts[formatFacetValue(elem)]++
					}
				}
			case []string:
				for _, elem := range arr {
					if elem != "" {
						counts[elem]++
					}
				}
			default:
				val := formatFacetValue(raw)
				if val != "" {
					counts[val]++
				}
			}
		}
		out[field] = sortedFacetBuckets(counts, f.Size)
	}
	return out
}

func sortedFacetBuckets(counts map[string]int64, size int) []FacetBucket {
	buckets := make([]FacetBucket, 0, len(counts))
	for k, cnt := range counts {
		buckets = append(buckets, FacetBucket{Value: k, Count: cnt})
	}
	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].Count != buckets[j].Count {
			return buckets[i].Count > buckets[j].Count
		}
		return buckets[i].Value < buckets[j].Value
	})
	sz := size
	if sz <= 0 {
		sz = defaultFacetSize
	}
	if sz > maxFacetSize {
		sz = maxFacetSize
	}
	if len(buckets) > sz {
		buckets = buckets[:sz]
	}
	return buckets
}

func isFacetCellMasked(ot *spec.ObjectType, actor authz.ActorContext, o *objstore.Object, field string) bool {
	if ot == nil || o == nil {
		return false
	}
	p := ot.Properties[field]
	if p == nil || p.MaskingPolicy == nil || len(p.MaskingPolicy.Rules) == 0 {
		return false
	}
	unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, actor, o.Props)
	return err != nil || !unmasked
}

func whereTouchesMaskedProp(ot *spec.ObjectType, w *objstore.Where) bool {
	if ot == nil || w == nil {
		return false
	}
	hasMasked := func(field string) bool {
		root := field
		if head, _, dotted := strings.Cut(field, "."); dotted {
			root = head
		}
		p := ot.Properties[root]
		return p != nil && p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0
	}
	for i := range w.And {
		if whereTouchesMaskedProp(ot, &w.And[i]) {
			return true
		}
	}
	for i := range w.Or {
		if whereTouchesMaskedProp(ot, &w.Or[i]) {
			return true
		}
	}
	if whereTouchesMaskedProp(ot, w.Not) {
		return true
	}
	for _, c := range []*objstore.Cmp{w.Eq, w.Gt, w.Gte, w.Lt, w.Lte, w.Contains, w.StartsWith} {
		if c != nil && hasMasked(c.Field) {
			return true
		}
	}
	if w.In != nil && hasMasked(w.In.Field) {
		return true
	}
	if w.IsNull != nil && hasMasked(w.IsNull.Field) {
		return true
	}
	if w.ElemMatch != nil && hasMasked(w.ElemMatch.Field) {
		return true
	}
	return false
}

// restrictVisByMaskedWhereSQL evaluates a maskingPolicy-aware WHERE predicate via objstore.Search (which pushes
// CASE WHEN (<unmask>) THEN col ELSE NULL END down to PostgreSQL) so OpenSearch never leaks masked values via filters.
func (s *Service) restrictVisByMaskedWhereSQL(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ string, where *objstore.Where, vis visibility) (visibility, error) {
	sq := objstore.SearchQuery{Where: where, Limit: MaxScan}
	if vis.strategy == VisibilityPushdown {
		if vis.set != nil {
			sq.RestrictPKs = vis.ids()
		}
		if vis.scope != nil {
			sq.Scope = vis.scope
		}
	}
	objs, _, err := s.storeForObjectType(ctx, ot).Search(ctx, ont, typ, sq)
	if err != nil {
		return visibility{}, queryErr(err)
	}
	pks := make([]string, 0, len(objs))
	for _, o := range objs {
		pks = append(pks, o.Ref.PK)
	}
	return visibility{strategy: VisibilityPushdown, set: authz.NewVisible(pks)}, nil
}
