// Full-text and semantic (vector) search over OpenSearch (Spec 4.2). These two queries are kept
// separate from Service.Search (which reads obj.* directly and supports exact filters, sorting
// and pagination): OpenSearch answers "what matches this text/meaning", obj.* then supplies the
// authoritative, redacted object for every hit that survives the permission check, so a search
// result is never more exposed than an ordinary read of the same object would be.
package query

import (
	"context"
	"net/http"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

// overFetchFactor is how many extra candidates a per_object search reads from OpenSearch per
// visible hit still needed, to absorb the ones a per-object Check rejects.
const overFetchFactor = 3

// maxSearchFetch bounds how many OpenSearch hits a single text/semantic search reads.
const maxSearchFetch = 500

// TextSearchRequest is a full-text query (Spec 4.2). Query is matched against the object type's
// search.textFields, analyzed the way the index was built.
type TextSearchRequest struct {
	Query           string `json:"query"`
	PageSize        int    `json:"pageSize,omitempty"`
	OntologyVersion *int64 `json:"ontologyVersion,omitempty"`
}

// SemanticSearchRequest is a vector (k-NN) query: Query is embedded with the same Embedder the
// indexer used, then matched against the object type's vector(N)+derivedFrom property.
type SemanticSearchRequest struct {
	Query           string `json:"query"`
	K               int    `json:"k,omitempty"`
	OntologyVersion *int64 `json:"ontologyVersion,omitempty"`
}

// SearchHit is one result: the object as Service.Search would return it (so the same redaction
// applies), plus the OpenSearch relevance score.
type SearchHit struct {
	ObjectView
	Score float64 `json:"score"`
}

// SearchResultPage is a text/semantic search result. There is no pagination token in this
// version: a search returns up to PageSize/K hits in one page (see README's "没有做的部分").
type SearchResultPage struct {
	Data            []SearchHit `json:"data"`
	OntologyVersion int64       `json:"ontologyVersion"`
	Visibility      string      `json:"visibility,omitempty"`
}

func (s *Service) searchConfig(ont *spec.CompiledOntology, typ string) (*spec.ObjectType, error) {
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.Search == nil || !ot.Search.Enabled {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has no search configuration", typ)
	}
	if s.OpenSearch == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "search is not configured on this service")
	}
	return ot, nil
}

// TextSearch runs a full-text query and returns the matching objects visible to c.
func (s *Service) TextSearch(ctx context.Context, c Caller, typ string, req TextSearchRequest) (*SearchResultPage, error) {
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := s.searchConfig(ont, typ)
	if err != nil {
		return nil, err
	}
	if req.Query == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	fields := ot.Search.TextFields
	if len(fields) == 0 {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has search.textFields empty", typ)
	}
	cols := make([]any, len(fields))
	for i, f := range fields {
		cols[i] = objstore.ColumnName(ot.Properties[f])
	}
	query := map[string]any{"query": map[string]any{"multi_match": map[string]any{"query": req.Query, "fields": cols}}}
	return s.runSearch(ctx, c, ont, ot, typ, query, "text", req.PageSize)
}

// SemanticSearch runs a k-NN query over ot's vector(N)+derivedFrom property and returns the
// matching objects visible to c.
func (s *Service) SemanticSearch(ctx context.Context, c Caller, typ string, req SemanticSearchRequest) (*SearchResultPage, error) {
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := s.searchConfig(ont, typ)
	if err != nil {
		return nil, err
	}
	if req.Query == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	if s.Embedder == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "no embedder is configured; semantic search is unavailable")
	}
	vecs := search.VectorProperties(ot)
	if len(vecs) == 0 {
		return nil, apperr.New(http.StatusBadRequest, "SEARCH_NOT_CONFIGURED", "object type %q has no vector(N)+derivedFrom property", typ)
	}
	vectors, err := s.Embedder.Embed(ctx, []string{req.Query})
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding the query failed").Wrap(err)
	}
	k := req.K
	if k <= 0 {
		k = 10
	}
	col := objstore.ColumnName(vecs[0])
	query := map[string]any{"size": k, "query": map[string]any{"knn": map[string]any{col: map[string]any{"vector": vectors[0], "k": k}}}}
	return s.runSearch(ctx, c, ont, ot, typ, query, "semantic", k)
}

// runSearch applies permission filtering to OpenSearch hits and resolves surviving ones to
// redacted ObjectViews, same as Service.Search would.
func (s *Service) runSearch(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ string,
	query map[string]any, mode string, wantSize int) (*SearchResultPage, error) {
	size := wantSize
	if size <= 0 {
		size = 10
	}
	vis := s.visibilityFor(ctx, c, ot)
	metrics.CountQueryVisibility(mode, vis.strategy)
	fetch := size
	switch vis.strategy {
	case VisibilityPushdown:
		if q, ok := query["query"].(map[string]any); ok {
			query["query"] = map[string]any{"bool": map[string]any{"must": q, "filter": map[string]any{"terms": map[string]any{"_pk": anySlice(vis.ids())}}}}
		}
	case VisibilityPerObject:
		fetch = size * overFetchFactor
	}
	if fetch > maxSearchFetch {
		fetch = maxSearchFetch
	}
	query["size"] = fetch
	index := search.IndexName(ont.APIName, typ)
	hits, _, err := s.OpenSearch.Search(ctx, index, query)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "SEARCH_FAILED", "search failed").Wrap(err)
	}

	page := &SearchResultPage{Data: []SearchHit{}, OntologyVersion: ont.Version, Visibility: vis.strategy}
	var refs []objstore.ObjectRef
	order := map[string]int{}
	scores := map[string]float64{}
	for i, h := range hits {
		if vis.strategy == VisibilityPerObject {
			ok, verr := s.visible(ctx, c, ot, h.ID)
			if verr != nil {
				return nil, verr
			}
			if !ok {
				continue
			}
		}
		refs = append(refs, objstore.ObjectRef{Type: typ, PK: h.ID})
		order[h.ID] = i
		scores[h.ID] = h.Score
		if len(refs) == size {
			break
		}
	}
	if len(refs) == 0 {
		return page, nil
	}
	objs, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		o, ok := objs[ref]
		if !ok {
			continue // indexed but no longer in obj.* (deleted since the last search sync); skip rather than error
		}
		view := s.view(c, ot, o)
		page.Data = append(page.Data, SearchHit{ObjectView: view, Score: scores[ref.PK]})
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
