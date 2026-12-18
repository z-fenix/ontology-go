package query

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// Handler exposes the query API under /api/v1/ontologies/{ont}.
type Handler struct {
	Service           *Service
	Ontology          string          // default ontology apiName when single-ontology mode is used
	AllowedOntologies map[string]bool // optional allowlist for multi-ontology hosting
	AllowAnyOntology  bool            // when true, route any {ont} through omsclient.Registry
	Auth              auth.Authenticator
}

// Routes mounts the endpoints.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(consistencyMiddleware)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	wrap := func(fn http.HandlerFunc) http.HandlerFunc {
		return h.withOntologyAndScenario(fn)
	}
	r.Route("/api/v1/ontologies/{ont}", func(r chi.Router) {
		r.Route("/objects", func(r chi.Router) {
			r.Post("/context", wrap(h.objectsContext))
			r.Route("/{type}", func(r chi.Router) {
				r.Post("/search", wrap(h.search))
				r.Post("/aggregate", wrap(h.aggregate))
				r.Post("/search/text", wrap(h.textSearch))
				r.Post("/search/semantic", wrap(h.semanticSearch))
				r.Post("/search/hybrid", wrap(h.hybridSearch))
				r.Get("/{pk}", wrap(h.get))
				r.Get("/{pk}/history", wrap(h.getHistory))
				r.Get("/{pk}/links/{link}", wrap(h.links))
				r.Get("/{pk}/timeseries/{prop}/points", wrap(h.timeseriesPoints))
			})
		})
		r.Route("/interfaces/{iface}", func(r chi.Router) {
			r.Post("/search", wrap(h.interfaceSearch))
			r.Post("/aggregate", wrap(h.interfaceAggregate))
		})
		r.Route("/objectSets", func(r chi.Router) {
			r.Post("/", wrap(h.createObjectSet))
			r.Post("/search", wrap(h.objectSetSearch))
			r.Post("/aggregate", wrap(h.objectSetAggregate))
			r.Post("/watch", wrap(h.watchObjectSetInline))
			r.Get("/{objectSetId}", wrap(h.getObjectSet))
			r.Post("/{objectSetId}/search", wrap(h.objectSetHandleSearch))
			r.Post("/{objectSetId}/aggregate", wrap(h.objectSetHandleAggregate))
			r.Post("/{objectSetId}/watch", wrap(h.watchObjectSetHandle))
		})
		r.Route("/attachments", func(r chi.Router) {
			r.Post("/upload", wrap(h.uploadAttachment))
			r.Get("/{attachmentId}", wrap(h.getAttachment))
			r.Get("/{attachmentId}/download", wrap(h.downloadAttachment))
		})
		r.Route("/media-sets", func(r chi.Router) {
			r.Get("/", wrap(h.listMediaSets))
			r.Post("/", wrap(h.createMediaSet))
			r.Post("/search", wrap(h.searchMediaSets))
			r.Post("/extract", wrap(h.extractMediaDraft))
			r.Get("/drafts", wrap(h.listMediaDrafts))
			r.Get("/drafts/{draftId}", wrap(h.getMediaDraft))
			r.Patch("/drafts/{draftId}", wrap(h.updateMediaDraft))
			r.Post("/drafts/{draftId}/commit", wrap(h.commitMediaDraft))
			r.Delete("/{mediaSetId}", wrap(h.deleteMediaSet))
			r.Get("/{mediaSetId}/documents", wrap(h.listMediaDocuments))
			r.Post("/{mediaSetId}/documents", wrap(h.ingestMediaDocument))
			r.Get("/{mediaSetId}/documents/{docId}/chunks", wrap(h.listMediaChunks))
			r.Get("/{mediaSetId}/documents/{docId}/content", wrap(h.getMediaDocumentContent))
			r.Get("/{mediaSetId}/documents/{docId}/versions", wrap(h.listMediaDocumentVersions))
			r.Get("/{mediaSetId}/documents/{docId}/diff", wrap(h.diffMediaDocumentVersions))
			r.Delete("/{mediaSetId}/documents/{docId}", wrap(h.deleteMediaDocument))
		})
		r.Post("/functions/{function}/execute", wrap(h.executeFunction))
		r.Post("/restricted-views/simulate", wrap(h.simulateRestrictedView))
	})
	return r
}

func (h *Handler) servesOntology(ont string) bool {
	if ont == "" {
		return false
	}
	if h.AllowAnyOntology {
		return true
	}
	if len(h.AllowedOntologies) > 0 {
		return h.AllowedOntologies[ont]
	}
	return ont == h.Ontology
}

func (h *Handler) withOntologyAndScenario(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ont := chi.URLParam(r, "ont")
		if !h.servesOntology(ont) {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ONTOLOGY_NOT_FOUND", "ontology %q is not served here", ont))
			return
		}
		ctx := omsclient.WithOntology(r.Context(), ont)
		var c Caller
		if tc, ok := trustedCallerFromContext(ctx); ok {
			c = tc
		} else {
			p, err := h.Auth.Authenticate(r)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			c = Caller{
				ID:         p.ID,
				OrgID:      p.OrgID,
				Kind:       p.Kind,
				OnBehalfOf: p.OnBehalfOf,
				Groups:     p.Groups,
				Roles:      p.Roles,
				Clearance:  p.Clearance,
				Markings:   p.Markings,
				Email:      p.Email,
				Department: p.Department,
				Attributes: p.Attributes,
			}
			ctx = withTrustedCaller(ctx, c)
		}
		if c.OrgID != "" {
			ctx = tenant.WithOrg(ctx, c.OrgID)
		}
		ctx = objstore.WithCallerMarkings(ctx, c.Markings)
		if embMode := r.Header.Get(media.EmbeddingModeHeader); embMode != "" {
			ctx = withEmbeddingMode(ctx, embMode)
		}
		if sc := r.Header.Get(ScenarioHeader); sc != "" {
			sctx, serr := h.Service.WithScenario(ctx, ont, sc, c)
			if serr != nil {
				httpx.WriteError(w, r, serr)
				return
			}
			ctx = sctx
		}
		next(w, r.WithContext(ctx))
	}
}

func (h *Handler) caller(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	if tc, ok := trustedCallerFromContext(r.Context()); ok {
		return tc, true
	}
	ont := chi.URLParam(r, "ont")
	if !h.servesOntology(ont) {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ONTOLOGY_NOT_FOUND", "ontology %q is not served here", ont))
		return Caller{}, false
	}
	p, err := h.Auth.Authenticate(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return Caller{}, false
	}
	return Caller{
		ID:         p.ID,
		OrgID:      p.OrgID,
		Kind:       p.Kind,
		OnBehalfOf: p.OnBehalfOf,
		Groups:     p.Groups,
		Roles:      p.Roles,
		Clearance:  p.Clearance,
		Markings:   p.Markings,
		Email:      p.Email,
		Department: p.Department,
		Attributes: p.Attributes,
	}, true
}

func versionParam(r *http.Request) (*int64, error) {
	s := r.URL.Query().Get("ontologyVersion")
	if s == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_VERSION", "ontologyVersion must be an integer")
	}
	return &v, nil
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, 1<<20)); err != nil {
		return apperr.BadRequest("INVALID_BODY", "cannot read body: %v", err)
	}
	if buf.Len() == 0 {
		return nil // an empty body means "no filter"
	}
	dec := json.NewDecoder(&buf)
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apperr.BadRequest("INVALID_BODY", "invalid request body: %v", err)
	}
	return nil
}

func setVersion(w http.ResponseWriter, v int64) {
	w.Header().Set("X-Ontology-Version", strconv.FormatInt(v, 10))
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	asOf, err := parseAsOfParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if asOf != nil {
		obj, ver, err := h.Service.GetAt(r.Context(), c, v, chi.URLParam(r, "type"), chi.URLParam(r, "pk"), *asOf)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		setVersion(w, ver)
		w.Header().Set("X-Time-Travel-AsOf", asOf.Format("2006-01-02T15:04:05.999999999Z07:00"))
		httpx.WriteJSON(w, http.StatusOK, obj)
		return
	}
	obj, ver, err := h.Service.Get(r.Context(), c, v, chi.URLParam(r, "type"), chi.URLParam(r, "pk"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, ver)
	httpx.WriteJSON(w, http.StatusOK, obj)
}

func (h *Handler) links(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
	page, err := h.Service.Links(r.Context(), c, v, chi.URLParam(r, "type"), chi.URLParam(r, "pk"), chi.URLParam(r, "link"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req SearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.Search(r.Context(), c, chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) aggregate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req AggregateRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.Aggregate(r.Context(), c, chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) textSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TextSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.TextSearch(r.Context(), c, chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) semanticSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req SemanticSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.SemanticSearch(r.Context(), c, chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) hybridSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req HybridSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.HybridSearch(r.Context(), c, chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) interfaceSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req SearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.InterfaceSearch(r.Context(), c, chi.URLParam(r, "iface"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) interfaceAggregate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req AggregateRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.InterfaceAggregate(r.Context(), c, chi.URLParam(r, "iface"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) createObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateObjectSetRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := h.Service.CreateObjectSet(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, out.OntologyVersion)
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func (h *Handler) getObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := h.Service.GetObjectSet(r.Context(), c, v, chi.URLParam(r, "objectSetId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, out.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (h *Handler) objectSetSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ObjectSetSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.ObjectSetSearch(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) objectSetAggregate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ObjectSetAggregateRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.ObjectSetAggregate(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) objectSetHandleSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		OrderBy         []objstore.OrderBy `json:"orderBy,omitempty"`
		PageSize        int                `json:"pageSize,omitempty"`
		PageToken       string             `json:"pageToken,omitempty"`
		OntologyVersion *int64             `json:"ontologyVersion,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.ObjectSetSearch(r.Context(), c, ObjectSetSearchRequest{
		ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: chi.URLParam(r, "objectSetId")}},
		OrderBy:         body.OrderBy,
		PageSize:        body.PageSize,
		PageToken:       body.PageToken,
		OntologyVersion: body.OntologyVersion,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) objectSetHandleAggregate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		GroupBy         []string          `json:"groupBy,omitempty"`
		Metrics         []objstore.Metric `json:"metrics,omitempty"`
		Limit           int               `json:"limit,omitempty"`
		OntologyVersion *int64            `json:"ontologyVersion,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.ObjectSetAggregate(r.Context(), c, ObjectSetAggregateRequest{
		ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: chi.URLParam(r, "objectSetId")}},
		GroupBy:         body.GroupBy,
		Metrics:         body.Metrics,
		Limit:           body.Limit,
		OntologyVersion: body.OntologyVersion,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req attachment.UploadRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, ver, err := h.Service.InitiateAttachmentUpload(r.Context(), c, v, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, ver)
	httpx.WriteJSON(w, http.StatusCreated, res)
}

func (h *Handler) getAttachment(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, ver, err := h.Service.GetAttachment(r.Context(), c, v, chi.URLParam(r, "attachmentId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, ver)
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) downloadAttachment(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, ver, err := h.Service.DownloadAttachment(r.Context(), c, v, chi.URLParam(r, "attachmentId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, ver)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) executeFunction(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ExecuteFunctionRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.ProviderMode == "" {
		if hdrMode := strings.TrimSpace(r.Header.Get(HeaderAIProviderMode)); hdrMode != "" {
			req.ProviderMode = hdrMode
		}
	}
	ctx := withForwardAuth(r.Context(), r.Header.Get("Authorization"))
	res, err := h.Service.ExecuteFunction(ctx, c, chi.URLParam(r, "function"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	if res.ProviderMode != "" {
		w.Header().Set(HeaderAIProviderMode, res.ProviderMode)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) objectsContext(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ContextRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.ObjectsContext(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
