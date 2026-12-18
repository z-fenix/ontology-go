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
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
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

func (s *Service) ensurePgVectorIndexed(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, emb search.Embedder, embMode string) error {
	if s.PgVector == nil || s.Store == nil || !ot.HasMaterializedTable() {
		return nil
	}
	n, err := s.PgVector.CountIndexed(ctx, ont.APIName, ot.APIName)
	if err != nil || n > 0 {
		return err
	}
	// Backfill up to 500 live objects of this type for the current tenant into obj_vector.object_embedding.
	// The index is shared, so it must not depend on what the caller who happens to come first may see.
	ctx, cancel := tenantContext(ctx)
	defer cancel()
	objs, _, err := s.Store.Search(ctx, ont, ot.APIName, objstore.SearchQuery{Limit: 500})
	if err != nil || len(objs) == 0 {
		return err
	}
	texts := make([]string, len(objs))
	for i, o := range objs {
		texts[i] = objectSearchableText(ot, o)
	}
	var vecs [][]float32
	if emb != nil {
		vecs, err = emb.Embed(ctx, texts)
		if err != nil {
			return apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding objects failed: %v", err)
		}
	}
	docs := make([]search.PgVectorDoc, len(objs))
	for i, o := range objs {
		var v []float32
		if i < len(vecs) {
			v = vecs[i]
		}
		docs[i] = search.PgVectorDoc{
			PK:            o.Ref.PK,
			PropertyName:  "_default",
			SourceText:    texts[i],
			Vector:        v,
			EmbeddingMode: embMode,
		}
	}
	return s.PgVector.UpsertObjects(ctx, ont.APIName, ot.APIName, docs)
}

// tenantContext keeps only the tenant of ctx: no caller markings, Restricted Views or scenario overlay.
func tenantContext(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(tenant.WithOrg(context.Background(), tenant.OrgFrom(ctx)))
	stop := context.AfterFunc(ctx, cancel)
	return out, func() { stop(); cancel() }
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
		if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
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

func (s *Service) pgVectorSearchObjects(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ, mode, queryText string, where *objstore.Where, limit int, textWeight, vecWeight float64) (*SearchResultPage, error) {
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &SearchResultPage{Data: []SearchHit{}, OntologyVersion: ont.Version, Visibility: VisibilityPushdown}, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	var emb search.Embedder
	embMode := media.EmbeddingModeLive
	var qVec []float32
	if mode == "semantic" || mode == "hybrid" {
		var err error
		emb, embMode, err = s.resolvePgVectorEmbedder(ctx)
		if err != nil {
			return nil, err
		}
		vecs, err := emb.Embed(ctx, []string{queryText})
		if err != nil {
			return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "embedding the query failed").Wrap(err)
		}
		qVec = vecs[0]
	}
	if err := s.ensurePgVectorIndexed(ctx, ont, ot, emb, embMode); err != nil {
		return nil, err
	}

	fetch := limit * overFetchFactor
	if fetch < 30 {
		fetch = 30
	}
	var rawHits []search.Hit
	var err error
	switch mode {
	case "semantic":
		rawHits, err = s.PgVector.SearchSemantic(ctx, ont.APIName, typ, qVec, fetch)
	case "text":
		rawHits, err = s.PgVector.SearchText(ctx, ont.APIName, typ, queryText, fetch)
	default:
		rawHits, err = s.PgVector.SearchHybrid(ctx, ont.APIName, typ, queryText, qVec, textWeight, vecWeight, fetch)
	}
	if err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "PGVECTOR_SEARCH_FAILED", "pgvector search failed").Wrap(err)
	}
	if len(rawHits) == 0 {
		return &SearchResultPage{Data: []SearchHit{}, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}, nil
	}

	refs := make([]objstore.ObjectRef, len(rawHits))
	for i, h := range rawHits {
		refs[i] = objstore.ObjectRef{Type: typ, PK: h.ID}
	}
	objs, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}

	var visibleObjs []*objstore.Object
	scoresByPK := map[string]float64{}
	for _, h := range rawHits {
		o := objs[objstore.ObjectRef{Type: typ, PK: h.ID}]
		if o == nil {
			continue
		}
		ok, verr := s.visibleObject(ctx, c, ot, o)
		if verr != nil {
			return nil, verr
		}
		if !ok {
			continue
		}
		visibleObjs = append(visibleObjs, o)
		scoresByPK[o.Ref.PK] = h.Score
		if len(visibleObjs) >= limit {
			break
		}
	}
	_ = where
	views, err := s.views(ctx, c, ont, visibleObjs)
	if err != nil {
		return nil, err
	}
	out := make([]SearchHit, len(views))
	for i, v := range views {
		out[i] = SearchHit{ObjectView: v, Score: scoresByPK[v.PK]}
	}
	return &SearchResultPage{
		Data:            out,
		OntologyVersion: ont.Version,
		Visibility:      VisibilityPerObject,
	}, nil
}
