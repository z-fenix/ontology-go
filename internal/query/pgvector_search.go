package query

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

type embeddingModeCtxKey struct{}

func withEmbeddingMode(ctx context.Context, mode string) context.Context {
	if strings.TrimSpace(mode) == "" {
		return ctx
	}
	return context.WithValue(ctx, embeddingModeCtxKey{}, strings.TrimSpace(mode))
}

func embeddingModeFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(embeddingModeCtxKey{}).(string)
	return v
}

func (s *Service) resolvePgVectorEmbedder(ctx context.Context) (search.Embedder, string, error) {
	if s.EmbedderRouter != nil {
		return s.EmbedderRouter.Resolve(embeddingModeFrom(ctx))
	}
	if s.Embedder != nil {
		return s.Embedder, media.EmbeddingModeLive, nil
	}
	return nil, "", apperr.New(http.StatusServiceUnavailable, "EMBEDDING_PROVIDER_NOT_CONFIGURED",
		"live embedding provider is not configured (set ONTO_EMBEDDING_URL or pass X-Embedding-Mode: deterministic)")
}

func objectSearchableText(ot *spec.ObjectType, o *objstore.Object) string {
	var parts []string
	seen := map[string]bool{}
	if ot.Search != nil {
		for _, f := range ot.Search.TextFields {
			if v, ok := o.Props[f]; ok && v != nil {
				parts = append(parts, fmt.Sprint(v))
				seen[f] = true
			}
		}
	}
	for _, pn := range ot.PropertyOrder {
		if seen[pn] {
			continue
		}
		p := ot.Properties[pn]
		if p == nil || p.IsDerived() || p.Type.Base != spec.TString {
			continue
		}
		if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted || len(p.Markings) > 0 {
			continue
		}
		if v, ok := o.Props[pn]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) == 0 {
		return o.Ref.PK
	}
	return strings.Join(parts, " ")
}

// pgVectorSearchObjects answers a text, semantic or hybrid search from the built-in index, with the field checks of
// the OpenSearch path. Filter and permissions are part of the SQL, or, where OpenFGA has to be asked about each
// object, more candidates are read until the page is full. Supports security-trimmed facets, cursor pagination,
// pluggable reranking, and Copy-on-Write Scenario overlay fusion.
func (s *Service) pgVectorSearchObjects(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ, mode, queryText string, where *objstore.Where, limit int, textWeight, vecWeight float64, opts searchPageOptions) (*SearchResultPage, error) {
	if !ot.HasMaterializedTable() {
		return nil, apperr.BadRequest("SEARCH_NOT_CONFIGURED", "the objects of %q are not stored here, so there is no search index for them", typ)
	}
	fields, err := objstore.QueryFields(ont, typ, where, nil)
	if err != nil {
		return nil, queryErr(err)
	}
	if err := s.checkFields(c, ont, fields); err != nil {
		return nil, err
	}
	cur, qHash, err := s.validateSearchOptions(c, ont, ot, mode, typ, queryText, where, opts)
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
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	ix := search.PgVectorIndex{Ontology: ont.APIName, ObjectType: typ, Mode: search.IndexModeText}
	var emb search.Embedder
	var qVec []float32
	if mode == "semantic" || mode == "hybrid" {
		if emb, ix.Mode, err = s.resolvePgVectorEmbedder(ctx); err != nil {
			return nil, err
		}
		vecs, err := emb.Embed(ctx, []string{queryText})
		if err != nil {
			return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding the query failed").Wrap(err)
		}
		qVec = vecs[0]
	}
	indexed, err := s.updateSearchIndex(ctx, ont, ix, emb)
	if err != nil {
		return nil, err
	}
	page := &SearchResultPage{
		Data:            []SearchHit{},
		OntologyVersion: ont.Version,
		IndexIncomplete: !indexed,
		Reranked:        opts.Rerank,
	}

	visMap, err := s.linkedVisFor(ctx, c, ont, ot, where, nil)
	if err != nil {
		return nil, queryErr(err)
	}
	vis := s.sqlVisibilityFor(ctx, c, ont, ot)
	page.Visibility = vis.strategy
	metrics.CountQueryVisibility(mode, vis.strategy)
	hasScen := hasScenarioOverlay(ctx, typ)
	sq, none := vis.restrict(typ, objstore.SearchQuery{Where: where, Vis: visMap})
	if none && !hasScen {
		if len(opts.Facets) > 0 {
			page.Facets = computeFacetsFromObjects(ot, nil, opts.Facets)
		}
		return page, nil
	}
	var filter search.KeyFilter
	if !none {
		if filter.SQL, filter.Args, err = objstore.CompileKeysSQL(ctx, ont, typ, sq); err != nil {
			return nil, queryErr(err)
		}
	}

	needFullWindow := len(opts.Facets) > 0 || opts.Rerank || cur != nil || hasScen
	fetch := limit + 1
	if vis.strategy == VisibilityPerObject {
		fetch = max(fetch, (limit+1)*overFetchFactor)
	}
	if needFullWindow {
		fetch = max(fetch, maxSearchFetch)
	}
	if fetch > MaxScan {
		fetch = MaxScan
	}

	known := map[string]*objstore.Object{} // the candidates seen so far, nil if the caller may not see them
	var visible []*objstore.Object
	scores := map[string]float64{}
	var more bool
	for {
		var hits []search.Hit
		more = false
		if !none {
			switch {
			case mode == "hybrid" && hasScen:
				textHits, terr := s.PgVector.Text(ctx, ix, queryText, filter, fetch)
				if terr != nil {
					return nil, apperr.New(http.StatusInternalServerError, "PGVECTOR_SEARCH_FAILED", "pgvector search failed").Wrap(terr)
				}
				vecHits, verr := s.PgVector.Semantic(ctx, ix, qVec, filter, fetch)
				if verr != nil {
					return nil, apperr.New(http.StatusInternalServerError, "PGVECTOR_SEARCH_FAILED", "pgvector search failed").Wrap(verr)
				}
				more = len(textHits) == fetch || len(vecHits) == fetch
				if textHits, err = s.patchTextSearchHits(ctx, c, ot, typ, textHits, where, queryText, vis, true); err != nil {
					return nil, queryErr(err)
				}
				if vecHits, err = s.patchVectorSearchHits(ctx, c, ont, ot, typ, vecHits, where, nil, emb, qVec, vis); err != nil {
					return nil, queryErr(err)
				}
				hits = rrfFuse(textHits, vecHits, textWeight, vecWeight)
			case mode == "semantic":
				hits, err = s.PgVector.Semantic(ctx, ix, qVec, filter, fetch)
				more = len(hits) == fetch
			case mode == "text":
				hits, err = s.PgVector.Text(ctx, ix, queryText, filter, fetch)
				more = len(hits) == fetch
			default:
				hits, more, err = s.PgVector.Hybrid(ctx, ix, queryText, qVec, filter, textWeight, vecWeight, fetch)
			}
			if err != nil {
				return nil, apperr.New(http.StatusInternalServerError, "PGVECTOR_SEARCH_FAILED", "pgvector search failed").Wrap(err)
			}
		}
		if hasScen && !(mode == "hybrid" && !none) {
			switch mode {
			case "text":
				hits, err = s.patchTextSearchHits(ctx, c, ot, typ, hits, where, queryText, vis, true)
			case "semantic":
				hits, err = s.patchVectorSearchHits(ctx, c, ont, ot, typ, hits, where, nil, emb, qVec, vis)
			default: // hybrid when none == true (only Scenario-created objects)
				var textHits, vecHits []search.Hit
				if textHits, err = s.patchTextSearchHits(ctx, c, ot, typ, nil, where, queryText, vis, true); err == nil {
					vecHits, err = s.patchVectorSearchHits(ctx, c, ont, ot, typ, nil, where, nil, emb, qVec, vis)
				}
				if err == nil {
					hits = rrfFuse(textHits, vecHits, textWeight, vecWeight)
				}
			}
			if err != nil {
				return nil, queryErr(err)
			}
		}

		var unseen []objstore.ObjectRef
		seenUnseen := map[string]bool{}
		for _, h := range hits {
			scores[h.ID] = h.Score
			if _, seen := known[h.ID]; !seen && !seenUnseen[h.ID] {
				seenUnseen[h.ID] = true
				unseen = append(unseen, objstore.ObjectRef{Type: typ, PK: h.ID})
			}
		}
		var objs map[objstore.ObjectRef]*objstore.Object
		if len(unseen) > 0 {
			objs, err = s.storeFor(ctx).GetMany(ctx, ont, unseen)
			if err != nil {
				return nil, queryErr(err)
			}
		}
		visible = visible[:0]
		seenVisible := make(map[string]bool, len(hits))
		for _, h := range hits {
			if seenVisible[h.ID] {
				continue
			}
			o, seen := known[h.ID]
			if !seen {
				if o = objs[objstore.ObjectRef{Type: typ, PK: h.ID}]; o != nil {
					check := s.permitted
					if vis.strategy == VisibilityPerObject {
						check = func(c Caller, ot *spec.ObjectType, o *objstore.Object) (bool, error) {
							return s.visibleObject(ctx, c, ot, o)
						}
					}
					if ok, err := check(c, ot, o); err != nil {
						return nil, err
					} else if !ok {
						o = nil
					}
				}
				known[h.ID] = o
			}
			if o != nil {
				seenVisible[h.ID] = true
				visible = append(visible, o)
				if !needFullWindow && len(visible) >= limit+1 {
					break
				}
			}
		}
		if needFullWindow || len(visible) >= limit+1 || !more {
			break
		}
		if fetch >= MaxScan {
			page.ScanLimited = len(visible) < limit
			break
		}
		fetch = min(fetch*4, MaxScan)
	}
	metrics.ObserveQueryScan(mode, typ, len(known))

	sortScoredObjects(visible, scores)
	page.TotalCount = len(visible)
	if len(opts.Facets) > 0 {
		page.Facets = computeFacetsFromObjectsForActor(ot, c.ActorContext(), true, visible, opts.Facets)
	}
	if opts.Rerank {
		visible, err = s.applyRerank(ctx, c, ot, queryText, visible, scores, limit, opts.RerankTopN)
		if err != nil {
			return nil, err
		}
		if opts.RerankTopN > 0 && len(visible) < page.TotalCount {
			page.TotalCount = len(visible)
		}
	}

	pageObjs, hasMore := sliceSearchPage(visible, scores, cur, limit, more && !needFullWindow)
	if hasMore && len(pageObjs) > 0 {
		last := pageObjs[len(pageObjs)-1]
		page.NextPageToken = s.pageTokens().encodeSearchCursor(searchCursor{Score: scores[last.Ref.PK], PK: last.Ref.PK}, ont.Version, qHash)
	}

	views, err := s.views(ctx, c, ont, pageObjs)
	if err != nil {
		return nil, err
	}
	for _, v := range views {
		hit := SearchHit{ObjectView: v, Score: scores[v.PK]}
		if opts.Highlight {
			hit.Highlights = buildSafeSearchHighlights(ot, v, queryText)
		}
		page.Data = append(page.Data, hit)
	}
	return page, nil
}
