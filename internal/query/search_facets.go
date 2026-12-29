package query

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

const (
	maxFacetRequests = 20
	defaultFacetSize = 20
	maxFacetSize     = 100
	maxRerankPool    = 50
)

// FacetRequest asks a search query to return value-count buckets for one property.
type FacetRequest struct {
	Field  string                 `json:"field"`
	Size   int                    `json:"size,omitempty"`
	Ranges []objstore.RangeBucket `json:"ranges,omitempty"`
}

// FacetBucket is one value-count bucket returned by a faceted search.
type FacetBucket struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

type searchPageOptions struct {
	PageToken  string
	Facets     []FacetRequest
	Rerank     bool
	RerankTopN int
	Highlight  bool
}

func isRerankerConfigured(r search.Reranker) bool {
	if r == nil {
		return false
	}
	if hr, ok := r.(*search.HTTPReranker); ok && hr == nil {
		return false
	}
	return true
}

func (s *Service) validateSearchOptions(c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, mode, typ, queryText string, where *objstore.Where, opts searchPageOptions) (*searchCursor, string, error) {
	if opts.Rerank && !isRerankerConfigured(s.Reranker) {
		return nil, "", apperr.New(http.StatusServiceUnavailable, "RERANK_NOT_CONFIGURED",
			"rerank was requested, but no reranker is configured on this service (set ONTO_RERANK_URL)")
	}
	if opts.RerankTopN < 0 {
		return nil, "", apperr.BadRequest("INVALID_QUERY", "rerankTopN must be >= 0")
	}
	if len(opts.Facets) > maxFacetRequests {
		return nil, "", apperr.BadRequest("INVALID_QUERY", "at most %d facets may be requested at once", maxFacetRequests)
	}
	if len(opts.Facets) > 0 {
		facetFields := make([]objstore.QueryField, 0, len(opts.Facets))
		for _, f := range opts.Facets {
			if strings.TrimSpace(f.Field) == "" {
				return nil, "", apperr.BadRequest("INVALID_QUERY", "facet field must not be empty")
			}
			if ot.Properties[f.Field] == nil {
				return nil, "", apperr.BadRequest("INVALID_QUERY", "unknown facet property %s.%s", ot.APIName, f.Field)
			}
			facetFields = append(facetFields, objstore.QueryField{Type: ot.APIName, Field: f.Field})
		}
		// Enforce field clearance and CBAC Markings BEFORE revealing type/indexing details.
		if err := s.checkFields(c, ont, facetFields); err != nil {
			return nil, "", err
		}
		for _, f := range opts.Facets {
			p := ot.Properties[f.Field]
			if p.Type.Base == spec.TVector {
				return nil, "", apperr.BadRequest("INVALID_QUERY", "facet property %s.%s cannot be a vector", ot.APIName, f.Field)
			}
			if f.Size < 0 {
				return nil, "", apperr.BadRequest("INVALID_QUERY", "facet size for %s must be >= 0", f.Field)
			}
			if len(f.Ranges) > 0 {
				if !isNumericBase(p.Type.Base) {
					return nil, "", apperr.BadRequest("INVALID_QUERY", "range facet %s.%s requires a numeric property", ot.APIName, f.Field)
				}
				for i, rb := range f.Ranges {
					if rb.From == nil && rb.To == nil {
						return nil, "", apperr.BadRequest("INVALID_QUERY", "range facet %s[%d] must set from or to", f.Field, i)
					}
					if rb.From != nil && rb.To != nil && *rb.From >= *rb.To {
						return nil, "", apperr.BadRequest("INVALID_QUERY", "range facet %s[%d] requires from < to", f.Field, i)
					}
				}
			}
		}
	}
	hash := searchQueryHash(mode, typ, queryText, where, opts.Rerank, opts.RerankTopN)
	cur, err := s.pageTokens().decodeSearchCursor(opts.PageToken, ont.Version, hash)
	if err != nil {
		return nil, "", err
	}
	return cur, hash, nil
}

func isNumericBase(b spec.BaseType) bool {
	return b == spec.TInteger || b == spec.TLong || b == spec.TDouble || b == spec.TDecimal
}

func facetRangeLabel(rb objstore.RangeBucket, idx int) string {
	if s := strings.TrimSpace(rb.Label); s != "" {
		return s
	}
	switch {
	case rb.From != nil && rb.To != nil:
		return fmt.Sprintf("%g-%g", *rb.From, *rb.To)
	case rb.From != nil:
		return fmt.Sprintf(">=%g", *rb.From)
	case rb.To != nil:
		return fmt.Sprintf("<%g", *rb.To)
	default:
		return fmt.Sprintf("range_%d", idx)
	}
}

func openSearchFacetField(ot *spec.ObjectType, p *spec.Property) (string, bool) {
	if p == nil || !p.Indexable() || (p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0) {
		return "", false
	}
	switch p.Type.Base {
	case spec.TVector, spec.TArray, spec.TStruct, spec.TGeoPoint, spec.TGeoShape:
		return "", false
	}
	col := objstore.ColumnName(p)
	if (p.Type.Base == spec.TString || p.Type.Base == spec.TAttachment) && ot.Search != nil {
		for _, tf := range ot.Search.TextFields {
			if tf == p.APIName {
				col += ".keyword"
				break
			}
		}
	}
	return col, true
}

func buildOpenSearchAggs(ot *spec.ObjectType, facets []FacetRequest) (map[string]any, bool) {
	if len(facets) == 0 {
		return nil, false
	}
	aggs := make(map[string]any, len(facets))
	for _, f := range facets {
		col, ok := openSearchFacetField(ot, ot.Properties[f.Field])
		if !ok {
			return nil, false
		}
		if len(f.Ranges) > 0 {
			ranges := make([]map[string]any, 0, len(f.Ranges))
			for i, rb := range f.Ranges {
				entry := map[string]any{"key": facetRangeLabel(rb, i)}
				if rb.From != nil {
					entry["from"] = *rb.From
				}
				if rb.To != nil {
					entry["to"] = *rb.To
				}
				ranges = append(ranges, entry)
			}
			aggs[f.Field] = map[string]any{
				"range": map[string]any{"field": col, "ranges": ranges},
			}
			continue
		}
		sz := f.Size
		if sz <= 0 {
			sz = defaultFacetSize
		}
		if sz > maxFacetSize {
			sz = maxFacetSize
		}
		aggs[f.Field] = map[string]any{
			"terms": map[string]any{"field": col, "size": sz},
		}
	}
	return aggs, true
}

func parseOpenSearchAggs(rawAggs map[string]json.RawMessage, facets []FacetRequest) (map[string][]FacetBucket, bool) {
	if len(facets) == 0 || len(rawAggs) == 0 {
		return nil, false
	}
	out := make(map[string][]FacetBucket, len(facets))
	for _, f := range facets {
		raw, ok := rawAggs[f.Field]
		if !ok {
			return nil, false
		}
		var agg struct {
			Buckets []struct {
				Key         any    `json:"key"`
				KeyAsString string `json:"key_as_string"`
				DocCount    int64  `json:"doc_count"`
			} `json:"buckets"`
		}
		if err := json.Unmarshal(raw, &agg); err != nil {
			return nil, false
		}
		buckets := make([]FacetBucket, 0, len(agg.Buckets))
		for _, b := range agg.Buckets {
			if b.DocCount <= 0 {
				continue
			}
			val := b.KeyAsString
			if val == "" {
				val = formatFacetValue(b.Key)
			}
			buckets = append(buckets, FacetBucket{Value: val, Count: b.DocCount})
		}
		out[f.Field] = buckets
	}
	return out, true
}

func computeFacetsFromObjects(ot *spec.ObjectType, objs []*objstore.Object, facets []FacetRequest) map[string][]FacetBucket {
	return computeFacetsFromObjectsForActor(ot, authz.ActorContext{}, false, objs, facets)
}

func computeFacetsFromObjectsForActor(ot *spec.ObjectType, actor authz.ActorContext, enforceMask bool, objs []*objstore.Object, facets []FacetRequest) map[string][]FacetBucket {
	if len(facets) == 0 {
		return nil
	}
	out := make(map[string][]FacetBucket, len(facets))
	for _, f := range facets {
		if len(f.Ranges) > 0 {
			counts := make([]int64, len(f.Ranges))
			for _, o := range objs {
				if enforceMask && isFacetCellMasked(ot, actor, o, f.Field) {
					continue
				}
				v, ok := numericValue(o.Props[f.Field])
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
			out[f.Field] = buckets
			continue
		}

		counts := map[string]int64{}
		for _, o := range objs {
			if enforceMask && isFacetCellMasked(ot, actor, o, f.Field) {
				continue
			}
			raw, exists := o.Props[f.Field]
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
		sz := f.Size
		if sz <= 0 {
			sz = defaultFacetSize
		}
		if sz > maxFacetSize {
			sz = maxFacetSize
		}
		if len(buckets) > sz {
			buckets = buckets[:sz]
		}
		out[f.Field] = buckets
	}
	return out
}

func numericValue(v any) (float64, bool) {
	if f, ok := asFloat(v); ok {
		return f, true
	}
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func formatFacetValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	case float64:
		if math.Trunc(x) == x && !math.IsInf(x, 0) && !math.IsNaN(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func (s *Service) objectSearchableTextForCaller(c Caller, ot *spec.ObjectType, o *objstore.Object) string {
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	redactedProps, _ := authz.RedactWithMarkings(ot, o.Props, level, c.Markings, nil)
	actor := c.ActorContext()
	for pn, p := range ot.Properties {
		if p == nil {
			continue
		}
		if p.Cipher != nil {
			redactedProps[pn] = nil
			continue
		}
		if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
			if unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, actor, o.Props); err != nil || !unmasked {
				redactedProps[pn] = nil
			}
		}
	}
	safeObj := &objstore.Object{Ref: o.Ref, Props: redactedProps}
	return objectSearchableText(ot, safeObj)
}

func (s *Service) applyRerank(ctx context.Context, c Caller, ot *spec.ObjectType, queryText string, objs []*objstore.Object, scores map[string]float64, limit, topN int) ([]*objstore.Object, error) {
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
		docs[i] = s.objectSearchableTextForCaller(c, ot, o)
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
		scores[o.Ref.PK] = r.Score
		out = append(out, o)
	}
	sortScoredObjects(out, scores)
	return out, nil
}

func sortScoredObjects(objs []*objstore.Object, scores map[string]float64) {
	sort.Slice(objs, func(i, j int) bool {
		si, sj := scores[objs[i].Ref.PK], scores[objs[j].Ref.PK]
		if si != sj {
			return si > sj
		}
		return objs[i].Ref.PK < objs[j].Ref.PK
	})
}

func afterSearchCursor(score float64, pk string, cur *searchCursor) bool {
	if cur == nil {
		return true
	}
	if score != cur.Score {
		return score < cur.Score
	}
	return pk > cur.PK
}

func sliceSearchPage(objs []*objstore.Object, scores map[string]float64, cur *searchCursor, size int, externalMore bool) (page []*objstore.Object, hasMore bool) {
	if size <= 0 {
		size = 10
	}
	filtered := objs
	if cur != nil {
		filtered = make([]*objstore.Object, 0, len(objs))
		for _, o := range objs {
			if afterSearchCursor(scores[o.Ref.PK], o.Ref.PK, cur) {
				filtered = append(filtered, o)
			}
		}
	}
	if len(filtered) > size {
		return filtered[:size], true
	}
	return filtered, externalMore && len(filtered) == size
}
