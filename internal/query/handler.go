package query

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/tenant"
)

// Handler exposes the query API under /api/v1/ontologies/{ont}.
type Handler struct {
	Service           *Service
	Ontology          string          // default ontology apiName when single-ontology mode is used
	AllowedOntologies map[string]bool // optional allowlist for multi-ontology hosting
	AllowAnyOntology  bool            // when true, route any {ont} through omsclient.Registry
	Auth              auth.Authenticator
	ServiceToken      string          // internal service-to-service token (ONTO_IAM_SERVICE_TOKEN) for scheduled dispatch
	Usage             *usage.Recorder // optional lock-free daily asset usage telemetry recorder
}

// Routes mounts the endpoints.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(consistencyMiddleware)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r.Post("/internal/report-subscriptions/dispatch", h.dispatchInternalReportSubscriptions)
	wrap := func(fn http.HandlerFunc) http.HandlerFunc {
		return h.withOntologyAndScenario(fn)
	}
	r.Get("/api/v1/exports", h.listAllExportJobs)
	r.Route("/api/v1/ontologies/{ont}", func(r chi.Router) {
		r.Route("/objects", func(r chi.Router) {
			r.Post("/context", wrap(h.objectsContext))
			r.Post("/search/hybrid", wrap(h.multiObjectHybridSearch))
			r.Post("/suggest", wrap(h.suggestObjects))
			r.Route("/{type}", func(r chi.Router) {
				r.Post("/search", wrap(h.search))
				r.Post("/aggregate", wrap(h.aggregate))
				r.Post("/suggest", wrap(h.suggestObjectsOfType))
				r.Post("/duplicates", wrap(h.findDuplicates))
				r.Post("/duplicates/scan", wrap(h.scanDuplicates))
				r.Get("/duplicates/candidates", wrap(h.listDuplicateCandidates))
				r.Post("/duplicates/candidates/dismiss", wrap(h.dismissDuplicateCandidate))
				r.Post("/duplicates/preview-merge", wrap(h.previewEntityMerge))
				r.Post("/duplicates/propose-merges", wrap(h.proposeEntityMerges))
				r.Post("/export", wrap(h.exportObjects))
				r.Post("/search/text", wrap(h.textSearch))
				r.Post("/search/semantic", wrap(h.semanticSearch))
				r.Post("/search/hybrid", wrap(h.hybridSearch))
				r.Get("/{pk}", wrap(h.get))
				r.Get("/{pk}/history", wrap(h.getHistory))
				r.Get("/{pk}/provenance", wrap(h.getObjectProvenance))
				r.Get("/{pk}/comments", wrap(h.listObjectComments))
				r.Post("/{pk}/comments", wrap(h.createObjectComment))
				r.Patch("/{pk}/comments/{commentId}", wrap(h.updateObjectComment))
				r.Delete("/{pk}/comments/{commentId}", wrap(h.deleteObjectComment))
				r.Get("/{pk}/links/{link}", wrap(h.links))
				r.Get("/{pk}/timeseries/{prop}/points", wrap(h.timeseriesPoints))
				r.Get("/{pk}/media/{prop}", wrap(h.getObjectMediaReference))
				r.Post("/{pk}/multimodal/{prop}", wrap(h.resolveObjectMultimodal))
				r.Post("/{pk}/cipher/{prop}/decrypt", wrap(h.decryptObjectCipherProperty))
				r.Get("/{pk}/writeback-status", wrap(h.getObjectWritebackStatus))
			})
		})
		r.Post("/writeback-status/batch", wrap(h.batchObjectWritebackStatus))
		r.Route("/interfaces/{iface}", func(r chi.Router) {
			r.Post("/search", wrap(h.interfaceSearch))
			r.Post("/aggregate", wrap(h.interfaceAggregate))
			r.Post("/search/text", wrap(h.interfaceTextSearch))
			r.Post("/search/semantic", wrap(h.interfaceSemanticSearch))
			r.Post("/search/hybrid", wrap(h.interfaceHybridSearch))
		})
		r.Route("/objectSets", func(r chi.Router) {
			r.Post("/", wrap(h.createObjectSet))
			r.Post("/search", wrap(h.objectSetSearch))
			r.Post("/aggregate", wrap(h.objectSetAggregate))
			r.Post("/export", wrap(h.exportObjectSet))
			r.Post("/watch", wrap(h.watchObjectSetInline))
			r.Get("/{objectSetId}", wrap(h.getObjectSet))
			r.Post("/{objectSetId}/search", wrap(h.objectSetHandleSearch))
			r.Post("/{objectSetId}/aggregate", wrap(h.objectSetHandleAggregate))
			r.Post("/{objectSetId}/watch", wrap(h.watchObjectSetHandle))
		})
		r.Route("/savedObjectSets", func(r chi.Router) {
			r.Get("/", wrap(h.listSavedObjectSets))
			r.Post("/", wrap(h.createSavedObjectSet))
			r.Get("/{objectSetId}", wrap(h.getSavedObjectSet))
			r.Put("/{objectSetId}", wrap(h.updateSavedObjectSet))
			r.Delete("/{objectSetId}", wrap(h.deleteSavedObjectSet))
			r.Get("/{objectSetId}/shares", wrap(h.listSavedObjectSetShares))
			r.Put("/{objectSetId}/shares", wrap(h.replaceSavedObjectSetShares))
			r.Post("/{objectSetId}/search", wrap(h.savedObjectSetSearch))
			r.Post("/{objectSetId}/aggregate", wrap(h.savedObjectSetAggregate))
			r.Post("/{objectSetId}/export", wrap(h.exportSavedObjectSet))
		})
		r.Route("/exports", func(r chi.Router) {
			r.Get("/", wrap(h.listExportJobs))
			r.Get("/{jobId}", wrap(h.getExportJob))
			r.Post("/{jobId}/decide", wrap(h.decideExportJob))
			r.Get("/{jobId}/download", wrap(h.downloadApprovedExportJob))
		})
		r.Route("/quiverBoards", func(r chi.Router) {
			r.Get("/", wrap(h.listQuiverBoards))
			r.Post("/", wrap(h.createQuiverBoard))
			r.Get("/{boardId}", wrap(h.getQuiverBoard))
			r.Put("/{boardId}", wrap(h.updateQuiverBoard))
			r.Delete("/{boardId}", wrap(h.deleteQuiverBoard))
			r.Get("/{boardId}/shares", wrap(h.listQuiverBoardShares))
			r.Put("/{boardId}/shares", wrap(h.replaceQuiverBoardShares))
		})
		r.Route("/workshopSavedViews", func(r chi.Router) {
			r.Get("/", wrap(h.listWorkshopSavedViews))
			r.Post("/", wrap(h.createWorkshopSavedView))
			r.Get("/{viewId}", wrap(h.getWorkshopSavedView))
			r.Put("/{viewId}", wrap(h.updateWorkshopSavedView))
			r.Delete("/{viewId}", wrap(h.deleteWorkshopSavedView))
			r.Get("/{viewId}/shares", wrap(h.listWorkshopSavedViewShares))
			r.Put("/{viewId}/shares", wrap(h.replaceWorkshopSavedViewShares))
		})
		r.Route("/graph", func(r chi.Router) {
			r.Post("/shortestPath", wrap(h.graphShortestPath))
			r.Post("/timeline", wrap(h.graphTimeline))
			r.Post("/propagate", wrap(h.graphPropagate))
			r.Post("/analytics", wrap(h.graphAnalytics))
			r.Post("/motifs", wrap(h.graphMotifs))
		})
		r.Post("/timeseries/formula", wrap(h.timeseriesFormula))
		r.Post("/timeseries/rollup", wrap(h.timeseriesRollup))
		r.Post("/timeseries/batch-points", wrap(h.timeseriesBatchPoints))
		r.Post("/timeseries/correlate", wrap(h.timeseriesCorrelate))
		r.Post("/timeseries/events-overlay", wrap(h.timeseriesEventsOverlay))
		r.Post("/process/analyze", wrap(h.analyzeProcessFlow))
		r.Route("/graphViews", func(r chi.Router) {
			r.Get("/", wrap(h.listVertexGraphViews))
			r.Post("/", wrap(h.createVertexGraphView))
			r.Get("/{viewId}", wrap(h.getVertexGraphView))
			r.Put("/{viewId}", wrap(h.updateVertexGraphView))
			r.Delete("/{viewId}", wrap(h.deleteVertexGraphView))
			r.Get("/{viewId}/shares", wrap(h.listVertexGraphViewShares))
			r.Put("/{viewId}/shares", wrap(h.replaceVertexGraphViewShares))
		})
		r.Route("/reports", func(r chi.Router) {
			r.Get("/", wrap(h.listLiveReports))
			r.Post("/", wrap(h.createLiveReport))
			r.Get("/snapshots/{snapshotId}/download", wrap(h.downloadLiveReportSnapshot))
			r.Get("/{reportId}", wrap(h.getLiveReport))
			r.Put("/{reportId}", wrap(h.updateLiveReport))
			r.Delete("/{reportId}", wrap(h.deleteLiveReport))
			r.Get("/{reportId}/shares", wrap(h.listLiveReportShares))
			r.Put("/{reportId}/shares", wrap(h.replaceLiveReportShares))
			r.Post("/{reportId}/render", wrap(h.renderLiveReport))
			r.Post("/{reportId}/export-pdf", wrap(h.exportLiveReportPDF))
			r.Post("/{reportId}/generate-dossiers", wrap(h.generateLiveReportDossiers))
			r.Post("/{reportId}/dossier-deliveries", wrap(h.deliverReportDossiers))
			r.Get("/{reportId}/dossier-jobs", wrap(h.listLiveReportDossierJobs))
			r.Get("/{reportId}/subscriptions", wrap(h.listLiveReportSubscriptions))
			r.Post("/{reportId}/subscriptions", wrap(h.createLiveReportSubscription))
			r.Put("/{reportId}/subscriptions/{subscriptionId}", wrap(h.updateLiveReportSubscription))
			r.Delete("/{reportId}/subscriptions/{subscriptionId}", wrap(h.deleteLiveReportSubscription))
			r.Post("/{reportId}/subscriptions/{subscriptionId}/run", wrap(h.runLiveReportSubscription))
			r.Get("/{reportId}/snapshots", wrap(h.listLiveReportSnapshots))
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
			r.Put("/{mediaSetId}", wrap(h.updateMediaSetPolicy))
			r.Delete("/{mediaSetId}", wrap(h.deleteMediaSet))
			r.Get("/{mediaSetId}/s3-watch/cursors", wrap(h.listMediaS3WatchCursors))
			r.Post("/{mediaSetId}/s3-watch/sync", wrap(h.syncMediaS3Watch))
			r.Get("/{mediaSetId}/pipelines", wrap(h.listMediaPipelines))
			r.Post("/{mediaSetId}/pipelines", wrap(h.createMediaPipeline))
			r.Put("/{mediaSetId}/pipelines/{pipelineId}", wrap(h.updateMediaPipeline))
			r.Delete("/{mediaSetId}/pipelines/{pipelineId}", wrap(h.deleteMediaPipeline))
			r.Post("/{mediaSetId}/pipelines/{pipelineId}/run", wrap(h.runMediaPipeline))
			r.Route("/{mediaSetId}/evals", func(r chi.Router) {
				r.Get("/suites", wrap(h.listMediaEvalSuites))
				r.Post("/suites", wrap(h.createMediaEvalSuite))
				r.Put("/suites/{suiteId}", wrap(h.updateMediaEvalSuite))
				r.Delete("/suites/{suiteId}", wrap(h.deleteMediaEvalSuite))
				r.Get("/suites/{suiteId}/cases", wrap(h.listMediaEvalCases))
				r.Post("/suites/{suiteId}/cases", wrap(h.createMediaEvalCase))
				r.Delete("/suites/{suiteId}/cases/{caseId}", wrap(h.deleteMediaEvalCase))
				r.Post("/suites/{suiteId}/run", wrap(h.runMediaEvalSuite))
				r.Get("/runs", wrap(h.listMediaEvalRuns))
			})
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
		r.Post("/security/explain", wrap(h.explainObjectSecurity))
		r.Route("/event-subscriptions/{name}", func(r chi.Router) {
			r.Get("/stream", wrap(h.streamEventSubscription))
			r.Post("/pull", wrap(h.pullEventSubscription))
			r.Post("/ack", wrap(h.ackEventSubscription))
		})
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
			ac, err := h.authenticateRequest(r)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			c = ac
			ctx = withTrustedCaller(ctx, c)
		}
		if c.OrgID != "" {
			ctx = tenant.WithOrg(ctx, c.OrgID)
		}
		branch := strings.TrimSpace(r.Header.Get(tenant.BranchHeader))
		if branch == "" {
			branch = strings.TrimSpace(r.URL.Query().Get("branch"))
		}
		branch = tenant.NormalizeBranch(branch)
		ctx = tenant.WithBranch(ctx, branch)
		if branch != tenant.DefaultBranch {
			w.Header().Set(tenant.BranchHeader, branch)
			ctx = h.Service.withBranchMain(ctx)
		}
		if fnVer := strings.TrimSpace(r.Header.Get(tenant.FunctionVersionHeader)); fnVer != "" {
			ctx = tenant.WithFunctionVersion(ctx, fnVer)
		}
		if tgtBr := strings.TrimSpace(r.Header.Get(TargetBranchHeader)); tgtBr != "" {
			ctx = WithTargetBranches(ctx, tgtBr)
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
		rawAsOf := strings.TrimSpace(r.Header.Get(AsOfHeader))
		if rawAsOf == "" {
			rawAsOf = strings.TrimSpace(r.URL.Query().Get("asOf"))
		}
		if rawAsOf != "" {
			asOfTS, aerr := parseAsOfString(rawAsOf)
			if aerr != nil {
				httpx.WriteError(w, r, aerr)
				return
			}
			if objstore.ScenarioOverlayFromContext(ctx) != nil {
				httpx.WriteError(w, r, apperr.BadRequest("ASOF_SCENARIO_CONFLICT",
					"point-in-time asOf queries cannot be combined with a Copy-on-Write Scenario (X-Onto-Scenario)"))
				return
			}
			ctx = WithAsOf(ctx, *asOfTS)
			w.Header().Set("X-Time-Travel-AsOf", asOfTS.Format("2006-01-02T15:04:05.999999999Z07:00"))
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
	c, err := h.authenticateRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return Caller{}, false
	}
	return c, true
}

// HeaderSimulateCaller marks an internal service-to-service red-team evaluation request that
// evaluates permissions under the downgraded X-Actor* headers (strictly gated by X-IAM-Service-Token).
const HeaderSimulateCaller = "X-Simulate-Caller"

func (h *Handler) authenticateRequest(r *http.Request) (Caller, error) {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get(HeaderSimulateCaller)), "true") {
		tok := strings.TrimSpace(r.Header.Get(HeaderIAMServiceToken))
		if h.ServiceToken == "" || tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(h.ServiceToken)) != 1 {
			return Caller{}, apperr.New(http.StatusUnauthorized, "INVALID_SERVICE_TOKEN", "valid X-IAM-Service-Token is required for simulated caller evaluation")
		}
		actorID := strings.TrimSpace(r.Header.Get("X-Actor"))
		if actorID == "" {
			return Caller{}, apperr.BadRequest("MISSING_SIMULATED_ACTOR", "X-Actor is required for simulated caller evaluation")
		}
		orgID, err := tenant.NormalizeOrgID(r.Header.Get(tenant.OrgHeader))
		if err != nil {
			return Caller{}, apperr.BadRequest("INVALID_ORG", "%v", err)
		}
		reqPurpose := strings.TrimSpace(r.Header.Get(auth.HeaderPurpose))
		reqPurposes := auth.SplitList(reqPurpose)
		return Caller{
			ID:                 actorID,
			OrgID:              orgID,
			Kind:               "USER",
			Groups:             auth.SplitList(r.Header.Get("X-Actor-Groups")),
			Roles:              auth.SplitList(r.Header.Get("X-Actor-Roles")),
			Clearance:          strings.TrimSpace(r.Header.Get("X-Actor-Clearance")),
			Markings:           auth.SplitList(r.Header.Get("X-Actor-Markings")),
			DeclassifyMarkings: auth.SplitList(r.Header.Get("X-Actor-Declassify-Markings")),
			Purpose:            reqPurpose,
			AuthorizedPurposes: reqPurposes,
			RequestedPurpose:   reqPurpose,
			EmergencySessionID: strings.TrimSpace(r.Header.Get("X-Emergency-Session-Id")),
		}, nil
	}
	p, err := h.Auth.Authenticate(r)
	if err != nil {
		return Caller{}, err
	}
	return callerOf(p), nil
}

func callerOf(p auth.Principal) Caller {
	return Caller{
		ID:                 p.ID,
		OrgID:              p.OrgID,
		Kind:               p.Kind,
		OnBehalfOf:         p.OnBehalfOf,
		Groups:             p.Groups,
		Roles:              p.Roles,
		Clearance:          p.Clearance,
		Markings:           p.Markings,
		DeclassifyMarkings: p.DeclassifyMarkings,
		Purpose:            p.Purpose,
		AuthorizedPurposes: p.AuthorizedPurposes,
		PurposeOntologies:  p.PurposeOntologies,
		RequestedPurpose:   p.RequestedPurpose,
		EmergencySessionID: p.EmergencySessionID,
		Email:              p.Email,
		Department:         p.Department,
		Attributes:         p.Attributes,
	}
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
	typ, pk := chi.URLParam(r, "type"), chi.URLParam(r, "pk")
	if asOf != nil {
		obj, ver, err := h.Service.GetAt(r.Context(), c, v, typ, pk, *asOf)
		if err != nil {
			h.recordDeniedRead(r, c, "HISTORY", typ, pk, err)
			httpx.WriteError(w, r, err)
			return
		}
		if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
			Operation:      "HISTORY",
			ObjectType:     typ,
			ObjectPK:       pk,
			Markings:       obj.Markings,
			ReturnedCount:  1,
			SamplePKs:      []string{obj.PK},
			RedactedFields: obj.Redacted,
			Outcome:        "ALLOWED",
			Metadata:       map[string]any{"asOf": asOf.Format("2006-01-02T15:04:05Z")},
		}) {
			return
		}
		setVersion(w, ver)
		w.Header().Set("X-Time-Travel-AsOf", asOf.Format("2006-01-02T15:04:05.999999999Z07:00"))
		h.emitAndRecordObjectRead(w, r, ver, typ, nil)
		httpx.WriteJSON(w, http.StatusOK, obj)
		return
	}
	followMerge := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("followMerge")), "true")
	obj, ver, err := h.Service.GetWithOptions(r.Context(), c, v, typ, pk, followMerge)
	if err != nil {
		h.recordUsageError(r, usage.KindObjectType, typ)
		h.recordDeniedRead(r, c, "GET", typ, pk, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "GET",
		ObjectType:     typ,
		ObjectPK:       pk,
		Markings:       obj.Markings,
		ReturnedCount:  1,
		SamplePKs:      []string{obj.PK},
		RedactedFields: obj.Redacted,
		Outcome:        "ALLOWED",
	}) {
		return
	}
	setVersion(w, ver)
	h.emitAndRecordObjectRead(w, r, ver, typ, nil)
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
	typ, pk, link := chi.URLParam(r, "type"), chi.URLParam(r, "pk"), chi.URLParam(r, "link")
	page, err := h.Service.Links(r.Context(), c, v, typ, pk, link, limit)
	if err != nil {
		h.recordDeniedRead(r, c, "LINKS", typ, pk, err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "LINKS",
		ObjectType:     typ,
		ObjectPK:       pk,
		Markings:       marks,
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"link": link},
	}) {
		return
	}
	setVersion(w, page.OntologyVersion)
	h.emitAndRecordLinkRead(w, r, page.OntologyVersion, typ, link)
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
	typ := chi.URLParam(r, "type")
	page, err := h.Service.Search(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     typ,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
	}) {
		return
	}
	if req.AsOf != "" {
		w.Header().Set("X-Time-Travel-AsOf", req.AsOf)
	}
	setVersion(w, page.OntologyVersion)
	if ont := h.compiledForTelemetry(r, page.OntologyVersion); ont != nil {
		h.emitAndRecordObjectRead(w, r, page.OntologyVersion, typ, collectSearchProps(ont.ObjectTypes[typ], req))
	}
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
	typ := chi.URLParam(r, "type")
	res, err := h.Service.Aggregate(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "AGGREGATE", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "AGGREGATE",
		ObjectType:    typ,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Groups),
		Outcome:       "ALLOWED",
	}) {
		return
	}
	if req.AsOf != "" {
		w.Header().Set("X-Time-Travel-AsOf", req.AsOf)
	}
	setVersion(w, res.OntologyVersion)
	if ont := h.compiledForTelemetry(r, res.OntologyVersion); ont != nil {
		h.emitAndRecordObjectRead(w, r, res.OntologyVersion, typ, collectAggregateProps(ont.ObjectTypes[typ], req))
	}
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
	typ := chi.URLParam(r, "type")
	page, err := h.Service.TextSearch(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     typ,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "text"},
	}) {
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
	typ := chi.URLParam(r, "type")
	page, err := h.Service.SemanticSearch(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     typ,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "semantic"},
	}) {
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
	typ := chi.URLParam(r, "type")
	page, err := h.Service.HybridSearch(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     typ,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "hybrid"},
	}) {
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
	iface := chi.URLParam(r, "iface")
	page, err := h.Service.InterfaceSearch(r.Context(), c, iface, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", iface, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     iface,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "interface"},
	}) {
		return
	}
	setVersion(w, page.OntologyVersion)
	var ifaceProps []string
	if ont := h.compiledForTelemetry(r, page.OntologyVersion); ont != nil {
		ifaceProps = collectInterfaceSearchProps(ont.InterfaceTypes[iface], req)
	}
	h.emitAndRecordInterfaceRead(w, r, page.OntologyVersion, iface, ifaceProps)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) getObjectProvenance(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	typ, pk := chi.URLParam(r, "type"), chi.URLParam(r, "pk")
	res, err := h.Service.GetObjectProvenance(r.Context(), c, v, typ, pk)
	if err != nil {
		h.recordDeniedRead(r, c, "PROVENANCE", typ, pk, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "PROVENANCE",
		ObjectType:    typ,
		ObjectPK:      pk,
		ReturnedCount: 1,
		SamplePKs:     []string{pk},
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"channel": "object_provenance"},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) multiObjectHybridSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req MultiObjectHybridSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.MultiObjectHybridSearch(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", "*", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     "*",
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "multi_hybrid"},
	}) {
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) interfaceTextSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TextSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	iface := chi.URLParam(r, "iface")
	page, err := h.Service.InterfaceTextSearch(r.Context(), c, iface, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", iface, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     iface,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "interface_text"},
	}) {
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) interfaceSemanticSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req SemanticSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	iface := chi.URLParam(r, "iface")
	page, err := h.Service.InterfaceSemanticSearch(r.Context(), c, iface, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", iface, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     iface,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "interface_semantic"},
	}) {
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) interfaceHybridSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req HybridSearchRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	iface := chi.URLParam(r, "iface")
	page, err := h.Service.InterfaceHybridSearch(r.Context(), c, iface, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", iface, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectSearchPageAudit(page)
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "SEARCH",
		ObjectType:     iface,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"searchKind": "interface_hybrid"},
	}) {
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
	iface := chi.URLParam(r, "iface")
	res, err := h.Service.InterfaceAggregate(r.Context(), c, iface, req)
	if err != nil {
		h.recordDeniedRead(r, c, "AGGREGATE", iface, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "AGGREGATE",
		ObjectType:    iface,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Groups),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"aggregateKind": "interface"},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	h.emitAndRecordInterfaceRead(w, r, res.OntologyVersion, iface, req.GroupBy)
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
		h.recordDeniedRead(r, c, "OBJECT_SET", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectPageAudit(page)
	objType := ""
	if len(page.Data) > 0 {
		objType = page.Data[0].Type
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "OBJECT_SET",
		ObjectType:     objType,
		Markings:       marks,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
	}) {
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
		h.recordDeniedRead(r, c, "OBJECT_SET", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "OBJECT_SET",
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Groups),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "aggregate"},
	}) {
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
		AsOf            string             `json:"asOf,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	osID := chi.URLParam(r, "objectSetId")
	page, err := h.Service.ObjectSetSearch(r.Context(), c, ObjectSetSearchRequest{
		ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: osID}},
		OrderBy:         body.OrderBy,
		PageSize:        body.PageSize,
		PageToken:       body.PageToken,
		OntologyVersion: body.OntologyVersion,
		AsOf:            body.AsOf,
	})
	if err != nil {
		h.recordDeniedRead(r, c, "OBJECT_SET", "", osID, err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectPageAudit(page)
	objType := ""
	if len(page.Data) > 0 {
		objType = page.Data[0].Type
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "OBJECT_SET",
		ObjectType:     objType,
		ObjectPK:       osID,
		Markings:       marks,
		QueryHash:      audit.QueryHash(body),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
	}) {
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
		GroupBy         []string               `json:"groupBy,omitempty"`
		GroupByBuckets  []objstore.GroupBucket `json:"groupByBuckets,omitempty"`
		Metrics         []objstore.Metric      `json:"metrics,omitempty"`
		Limit           int                    `json:"limit,omitempty"`
		OntologyVersion *int64                 `json:"ontologyVersion,omitempty"`
		AsOf            string                 `json:"asOf,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	osID := chi.URLParam(r, "objectSetId")
	res, err := h.Service.ObjectSetAggregate(r.Context(), c, ObjectSetAggregateRequest{
		ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: osID}},
		GroupBy:         body.GroupBy,
		GroupByBuckets:  body.GroupByBuckets,
		Metrics:         body.Metrics,
		Limit:           body.Limit,
		OntologyVersion: body.OntologyVersion,
		AsOf:            body.AsOf,
	})
	if err != nil {
		h.recordDeniedRead(r, c, "OBJECT_SET", "", osID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "OBJECT_SET",
		ObjectPK:      osID,
		QueryHash:     audit.QueryHash(body),
		ReturnedCount: len(res.Groups),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "aggregate"},
	}) {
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
	attID := chi.URLParam(r, "attachmentId")
	res, ver, err := h.Service.DownloadAttachment(r.Context(), c, v, attID)
	if err != nil {
		h.recordDeniedRead(r, c, "ATTACHMENT_DOWNLOAD", "Attachment", attID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "ATTACHMENT_DOWNLOAD",
		ObjectType:    "Attachment",
		ObjectPK:      attID,
		ReturnedCount: 1,
		SamplePKs:     []string{attID},
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"filename": res.Filename},
	}) {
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
	fnName := chi.URLParam(r, "function")
	res, err := h.Service.ExecuteFunction(ctx, c, fnName, req)
	if err != nil {
		h.recordUsageError(r, usage.KindFunctionType, fnName)
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, res.OntologyVersion)
	if res.ProviderMode != "" {
		w.Header().Set(HeaderAIProviderMode, res.ProviderMode)
	}
	h.emitAndRecordFunctionRead(w, r, res.OntologyVersion, fnName)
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
		h.recordDeniedRead(r, c, "CONTEXT", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "CONTEXT",
		Markings:      res.Markings,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Nodes),
		Outcome:       "ALLOWED",
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
