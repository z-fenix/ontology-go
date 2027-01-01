package query

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) requireMedia(w http.ResponseWriter, r *http.Request) bool {
	if h.Service == nil || h.Service.Media == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MEDIA_UNAVAILABLE", "Media Sets store is not configured on this service"))
		return false
	}
	return true
}

func (h *Handler) checkMediaSetCompass(ctx context.Context, w http.ResponseWriter, r *http.Request, c Caller, ont, mediaSetID string) bool {
	if h.Service == nil || h.Service.Compass == nil || strings.EqualFold(c.Kind, "SERVICE") || strings.TrimSpace(mediaSetID) == "" {
		return true
	}
	dec, err := h.Service.Compass.Evaluate(ctx, h.Service.compassSubject(c), compassguard.KindMediaSet, ont, mediaSetID, "")
	if err != nil {
		httpx.WriteError(w, r, err)
		return false
	}
	if !dec.Allowed {
		httpx.WriteError(w, r, dec.Err())
		return false
	}
	return true
}

func (h *Handler) listMediaSets(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	ctx := callerCtx(r.Context(), c)
	sets, err := h.Service.Media.ListMediaSets(ctx, ont, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.Service.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") {
		if snap, serr := h.Service.Compass.LoadSnapshot(ctx, compassguard.KindMediaSet); serr == nil {
			subj := h.Service.compassSubject(c)
			filtered := make([]media.MediaSet, 0, len(sets))
			for _, ms := range sets {
				if snap.Evaluate(subj, compassguard.KindMediaSet, ont, ms.ID, ms.APIName).Allowed {
					filtered = append(filtered, ms)
				}
			}
			sets = filtered
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"mediaSets": sets})
}

func (h *Handler) createMediaSet(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.CreateMediaSetRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ont := chi.URLParam(r, "ont")
	ms, err := h.Service.Media.CreateMediaSet(callerCtx(r.Context(), c), ont, c.ID, c.Markings, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, ms)
}

func (h *Handler) deleteMediaSet(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ctx := callerCtx(r.Context(), c)
	if !h.checkMediaSetCompass(ctx, w, r, c, ont, msID) {
		return
	}
	if err := h.Service.Media.DeleteMediaSet(ctx, ont, msID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": msID})
}

func (h *Handler) updateMediaSetPolicy(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ctx := callerCtx(r.Context(), c)
	if !h.checkMediaSetCompass(ctx, w, r, c, ont, msID) {
		return
	}
	var req media.UpdateMediaSetPolicyRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ms, err := h.Service.Media.UpdateMediaSetPolicy(ctx, ont, msID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ms)
}

func (h *Handler) listMediaS3WatchCursors(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ctx := callerCtx(r.Context(), c)
	if !h.checkMediaSetCompass(ctx, w, r, c, ont, msID) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	cursors, err := h.Service.Media.ListS3WatchCursors(ctx, ont, msID, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cursors": cursors})
}

func (h *Handler) syncMediaS3Watch(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ctx := callerCtx(r.Context(), c)
	if !h.checkMediaSetCompass(ctx, w, r, c, ont, msID) {
		return
	}
	var pipelineResults []media.PipelineRunResult
	res, err := h.Service.Media.SyncS3WatchOnce(ctx, ont, msID, c.ID, c.Markings, func(cbCtx context.Context, doc *media.Document, raw []byte) error {
		pipelines, perr := h.Service.Media.ListEnabledIngestPipelines(cbCtx, ont, doc.MediaSetID)
		if perr != nil || len(pipelines) == 0 {
			return perr
		}
		compiled, cerr := h.Service.ontology(cbCtx, nil)
		if cerr != nil {
			return cerr
		}
		chunks, chkErr := h.Service.Media.ListChunks(cbCtx, ont, doc.ID, c.Markings)
		if chkErr != nil {
			return chkErr
		}
		for _, pipe := range pipelines {
			pr, rerr := h.executeExtractionPipeline(cbCtx, r, c, ont, compiled, &pipe, doc, chunks, raw, "")
			if rerr != nil {
				pipelineResults = append(pipelineResults, media.PipelineRunResult{
					PipelineID:   pipe.ID,
					PipelineName: pipe.Name,
					DocumentID:   doc.ID,
					Outcome:      "ERROR",
					Threshold:    pipe.AutoCommitThreshold,
					Error:        apperr.As(rerr).Message,
				})
				continue
			}
			pipelineResults = append(pipelineResults, *pr)
		}
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	type syncResp struct {
		*media.S3WatchSyncResult
		PipelineResults []media.PipelineRunResult `json:"pipelineResults,omitempty"`
	}
	httpx.WriteJSON(w, http.StatusOK, syncResp{
		S3WatchSyncResult: res,
		PipelineResults:   pipelineResults,
	})
}

// StartMediaS3WatchPoller runs a background ticker that polls Media Sets with s3Watch.enabled=true
// according to their configured pollIntervalSeconds and ingests new/changed objects incrementally.
func (h *Handler) StartMediaS3WatchPoller(ctx context.Context) {
	if h == nil || h.Service == nil || h.Service.Media == nil || h.Service.Media.Pool == nil {
		return
	}
	lastRun := map[string]time.Time{}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			sets, err := h.Service.Media.ListAllEnabledS3WatchMediaSets(ctx)
			if err != nil {
				continue
			}
			for _, ms := range sets {
				if ms.S3Watch == nil || !ms.S3Watch.Enabled {
					continue
				}
				interval := time.Duration(ms.S3Watch.PollIntervalSeconds) * time.Second
				if interval < 10*time.Second {
					interval = 60 * time.Second
				}
				if prev, ok := lastRun[ms.ID]; ok && now.Sub(prev) < interval {
					continue
				}
				lastRun[ms.ID] = now
				orgCtx := omsclient.WithOntology(tenant.WithOrg(ctx, ms.OrgID), ms.Ontology)
				sysCaller := Caller{ID: "s3-watch", Kind: "SERVICE", OrgID: ms.OrgID, Markings: ms.Markings}
				synReq, _ := http.NewRequestWithContext(orgCtx, http.MethodPost, "/", nil)
				synReq.Header.Set("X-Org-Id", ms.OrgID)
				synReq.Header.Set("X-Actor", sysCaller.ID)
				synReq.Header.Set("X-Actor-Kind", sysCaller.Kind)
				_, _ = h.Service.Media.SyncS3WatchOnce(orgCtx, ms.Ontology, ms.ID, sysCaller.ID, ms.Markings, func(cbCtx context.Context, doc *media.Document, raw []byte) error {
					pipelines, perr := h.Service.Media.ListEnabledIngestPipelines(cbCtx, ms.Ontology, doc.MediaSetID)
					if perr != nil || len(pipelines) == 0 {
						return perr
					}
					compiled, cerr := h.Service.ontology(cbCtx, nil)
					if cerr != nil {
						return cerr
					}
					chunks, chkErr := h.Service.Media.ListChunks(cbCtx, ms.Ontology, doc.ID, ms.Markings)
					if chkErr != nil {
						return chkErr
					}
					for _, pipe := range pipelines {
						_, _ = h.executeExtractionPipeline(cbCtx, synReq, sysCaller, ms.Ontology, compiled, &pipe, doc, chunks, raw, "")
					}
					return nil
				})
			}
		}
	}
}

func (h *Handler) listMediaDocuments(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ctx := callerCtx(r.Context(), c)
	if !h.checkMediaSetCompass(ctx, w, r, c, ont, msID) {
		return
	}
	objType := strings.TrimSpace(r.URL.Query().Get("objectType"))
	objPK := strings.TrimSpace(r.URL.Query().Get("objectPk"))
	docs, err := h.Service.Media.ListDocuments(ctx, ont, msID, objType, objPK, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"documents": docs})
}

func (h *Handler) ingestMediaDocument(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	if !h.checkMediaSetCompass(callerCtx(r.Context(), c), w, r, c, ont, msID) {
		return
	}
	embMode := strings.TrimSpace(r.Header.Get(media.EmbeddingModeHeader))

	req := media.IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    msID,
		EmbeddingMode: embMode,
		UploadedBy:    c.ID,
		CallerMarks:   c.Markings,
	}

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(media.MaxDocumentBytes + (1 << 20)); err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_MULTIPART", "failed to parse multipart upload: %v", err))
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("MISSING_FILE", "multipart field 'file' is required"))
			return
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, media.MaxDocumentBytes+1))
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("READ_FILE_FAILED", "read upload: %v", err))
			return
		}
		req.Filename = hdr.Filename
		if fn := strings.TrimSpace(r.FormValue("filename")); fn != "" {
			req.Filename = fn
		}
		req.LogicalDocKey = strings.TrimSpace(r.FormValue("logicalDocKey"))
		req.ChangeSummary = strings.TrimSpace(r.FormValue("changeSummary"))
		req.ContentType = hdr.Header.Get("Content-Type")
		req.Data = data
		req.ObjectType = strings.TrimSpace(r.FormValue("objectType"))
		req.ObjectPK = strings.TrimSpace(r.FormValue("objectPk"))
		if rawMarks := strings.TrimSpace(r.FormValue("markings")); rawMarks != "" {
			for _, m := range strings.Split(rawMarks, ",") {
				if m = strings.TrimSpace(m); m != "" {
					req.Markings = append(req.Markings, m)
				}
			}
		}
		if fm := strings.TrimSpace(r.FormValue("embeddingMode")); fm != "" {
			req.EmbeddingMode = fm
		}
	} else {
		var in struct {
			Filename      string         `json:"filename"`
			LogicalDocKey string         `json:"logicalDocKey,omitempty"`
			ChangeSummary string         `json:"changeSummary,omitempty"`
			ContentType   string         `json:"contentType,omitempty"`
			ContentBase64 string         `json:"contentBase64,omitempty"`
			TextContent   string         `json:"textContent,omitempty"`
			ObjectType    string         `json:"objectType,omitempty"`
			ObjectPK      string         `json:"objectPk,omitempty"`
			Markings      []string       `json:"markings,omitempty"`
			EmbeddingMode string         `json:"embeddingMode,omitempty"`
			Metadata      map[string]any `json:"metadata,omitempty"`
		}
		if err := httpx.DecodeJSON(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.Filename = in.Filename
		req.LogicalDocKey = in.LogicalDocKey
		req.ChangeSummary = in.ChangeSummary
		req.ContentType = in.ContentType
		req.ObjectType = in.ObjectType
		req.ObjectPK = in.ObjectPK
		req.Markings = in.Markings
		req.Metadata = in.Metadata
		if in.EmbeddingMode != "" {
			req.EmbeddingMode = in.EmbeddingMode
		}
		if in.ContentBase64 != "" {
			raw, err := base64.StdEncoding.DecodeString(in.ContentBase64)
			if err != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_BASE64", "contentBase64 is invalid: %v", err))
				return
			}
			req.Data = raw
		} else {
			req.Data = []byte(in.TextContent)
		}
	}

	// If bound to an ontology object, verify the caller can see that object first!
	if req.ObjectType != "" && req.ObjectPK != "" {
		visOK, verr := h.Service.isBoundObjectVisible(callerCtx(r.Context(), c), c, req.ObjectType, req.ObjectPK)
		if verr != nil {
			httpx.WriteError(w, r, verr)
			return
		}
		if !visOK {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "BOUND_OBJECT_FORBIDDEN",
				"caller is not permitted to bind media to %s/%s", req.ObjectType, req.ObjectPK))
			return
		}
	}

	ctx := callerCtx(r.Context(), c)
	doc, err := h.Service.Media.IngestDocument(ctx, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	// Execute enabled trigger-on-ingest Document-to-Object Extraction Pipelines if configured.
	pipelines, perr := h.Service.Media.ListEnabledIngestPipelines(ctx, ont, msID)
	if perr == nil && len(pipelines) > 0 {
		compiled, cerr := h.Service.ontology(ctx, nil)
		chunks, chkErr := h.Service.Media.ListChunks(ctx, ont, doc.ID, c.Markings)
		var results []media.PipelineRunResult
		for _, pipe := range pipelines {
			if cerr != nil {
				results = append(results, media.PipelineRunResult{
					PipelineID:   pipe.ID,
					PipelineName: pipe.Name,
					DocumentID:   doc.ID,
					Outcome:      "ERROR",
					Threshold:    pipe.AutoCommitThreshold,
					Error:        cerr.Error(),
				})
				continue
			}
			if chkErr != nil {
				results = append(results, media.PipelineRunResult{
					PipelineID:   pipe.ID,
					PipelineName: pipe.Name,
					DocumentID:   doc.ID,
					Outcome:      "ERROR",
					Threshold:    pipe.AutoCommitThreshold,
					Error:        chkErr.Error(),
				})
				continue
			}
			// Never silently fall back from live to replay: honor the pipeline's configured providerMode strictly.
			res, rerr := h.executeExtractionPipeline(ctx, r, c, ont, compiled, &pipe, doc, chunks, req.Data, "")
			if rerr != nil {
				results = append(results, media.PipelineRunResult{
					PipelineID:   pipe.ID,
					PipelineName: pipe.Name,
					DocumentID:   doc.ID,
					Outcome:      "ERROR",
					Threshold:    pipe.AutoCommitThreshold,
					Error:        apperr.As(rerr).Message,
				})
				continue
			}
			results = append(results, *res)
		}
		type ingestDocWithPipelines struct {
			*media.Document
			PipelineResults []media.PipelineRunResult `json:"pipelineResults,omitempty"`
		}
		httpx.WriteJSON(w, http.StatusCreated, ingestDocWithPipelines{
			Document:        doc,
			PipelineResults: results,
		})
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, doc)
}

func (h *Handler) listMediaChunks(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	docID := chi.URLParam(r, "docId")
	ctx := callerCtx(r.Context(), c)
	if h.Service.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") {
		if doc, derr := h.Service.Media.GetDocument(ctx, ont, docID, c.Markings); derr == nil && doc != nil {
			if !h.checkMediaSetCompass(ctx, w, r, c, ont, doc.MediaSetID) {
				return
			}
		}
	}
	chunks, err := h.Service.Media.ListChunks(ctx, ont, docID, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"chunks": chunks})
}

func (h *Handler) deleteMediaDocument(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	docID := chi.URLParam(r, "docId")
	if err := h.Service.Media.DeleteDocument(callerCtx(r.Context(), c), ont, docID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": docID})
}

func (h *Handler) getMediaDocumentContent(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	docID := chi.URLParam(r, "docId")
	ctx := callerCtx(r.Context(), c)

	doc, err := h.Service.Media.GetDocument(ctx, ont, docID, c.Markings)
	if err != nil {
		h.recordDeniedRead(r, c, "MEDIA_DOWNLOAD", "MediaDocument", docID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.checkMediaSetCompass(ctx, w, r, c, ont, doc.MediaSetID) {
		return
	}
	if doc.ObjectType != "" && doc.ObjectPK != "" {
		visOK, verr := h.Service.isBoundObjectVisible(ctx, c, doc.ObjectType, doc.ObjectPK)
		if verr != nil {
			httpx.WriteError(w, r, verr)
			return
		}
		if !visOK {
			ferr := apperr.New(http.StatusForbidden, "BOUND_OBJECT_FORBIDDEN", "caller is not permitted to view media bound to %s/%s", doc.ObjectType, doc.ObjectPK)
			h.recordDeniedRead(r, c, "MEDIA_DOWNLOAD", doc.ObjectType, doc.ObjectPK, ferr)
			httpx.WriteError(w, r, ferr)
			return
		}
	}
	content, err := h.Service.Media.GetDocumentContent(ctx, ont, docID, c.Markings)
	if err != nil {
		h.recordDeniedRead(r, c, "MEDIA_DOWNLOAD", "MediaDocument", docID, err)
		httpx.WriteError(w, r, err)
		return
	}
	objType, objPK := doc.ObjectType, doc.ObjectPK
	if objType == "" {
		objType = "MediaDocument"
		objPK = docID
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "MEDIA_DOWNLOAD",
		ObjectType:    objType,
		ObjectPK:      objPK,
		Markings:      doc.Markings,
		ReturnedCount: 1,
		SamplePKs:     []string{docID},
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"docId": docID, "filename": content.Filename},
	}) {
		return
	}
	ct := content.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", content.Filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(content.Data)
}

func (h *Handler) listMediaDocumentVersions(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	docID := chi.URLParam(r, "docId")
	versions, err := h.Service.Media.ListDocumentVersions(callerCtx(r.Context(), c), ont, docID, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

func (h *Handler) diffMediaDocumentVersions(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	docID := chi.URLParam(r, "docId")
	parseVer := func(raw string) int {
		raw = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(raw), "v"))
		if raw == "" {
			return 0
		}
		n, _ := strconv.Atoi(raw)
		return n
	}
	fromVer := parseVer(r.URL.Query().Get("from"))
	toVer := parseVer(r.URL.Query().Get("to"))
	diff, err := h.Service.Media.DiffDocumentVersions(callerCtx(r.Context(), c), ont, docID, fromVer, toVer, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, diff)
}

func (h *Handler) extractMediaDraft(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.ExtractDraftRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.ProviderMode == "" {
		req.ProviderMode = strings.TrimSpace(r.Header.Get(media.HeaderAIProviderMode))
	}
	ont := chi.URLParam(r, "ont")
	ctx := callerCtx(r.Context(), c)

	compiled, err := h.Service.ontology(ctx, nil)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	doc, err := h.Service.Media.GetDocument(ctx, ont, strings.TrimSpace(req.DocumentID), c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if doc.ObjectType != "" && doc.ObjectPK != "" {
		visOK, verr := h.Service.isBoundObjectVisible(ctx, c, doc.ObjectType, doc.ObjectPK)
		if verr != nil {
			httpx.WriteError(w, r, verr)
			return
		}
		if !visOK {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "BOUND_OBJECT_FORBIDDEN", "caller is not permitted to extract from media bound to %s/%s", doc.ObjectType, doc.ObjectPK))
			return
		}
	}
	chunks, err := h.Service.Media.ListChunks(ctx, ont, doc.ID, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var rawBytes []byte
	switch content, cerr := h.Service.Media.GetDocumentContent(ctx, ont, doc.ID, c.Markings); {
	case cerr == nil && content != nil:
		rawBytes = content.Data
	case cerr != nil && apperr.As(cerr).HTTPStatus != http.StatusNotFound:
		httpx.WriteError(w, r, cerr)
		return
	}

	visionExec := h.Service.Vision
	if visionExec == nil {
		visionExec = &media.VisionExtractor{Provider: "openai"}
	}
	out, err := visionExec.Extract(ctx, compiled, doc, chunks, rawBytes, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	draft, err := h.Service.Media.CreateExtractionDraft(ctx, media.ExtractionDraft{
		Ontology:            ont,
		MediaSetID:          doc.MediaSetID,
		DocumentID:          doc.ID,
		DocumentVersion:     doc.VersionNum,
		TargetObjectType:    out.TargetObjectType,
		TargetActionType:    out.TargetActionType,
		ExtractionMode:      out.ExtractionMode,
		ProviderMode:        out.ProviderMode,
		ProviderName:        out.ProviderName,
		ModelName:           out.ModelName,
		Instructions:        strings.TrimSpace(req.Instructions),
		ExtractedFields:     out.Fields,
		FieldCitations:      out.Citations,
		SubgraphPayload:     out.SubgraphPayload,
		ChildCitationBBoxes: out.ChildCitationBBoxes,
		MinConfidence:       media.ComputeSubgraphMinConfidence(out.Citations, out.SubgraphPayload),
		Warnings:            out.Warnings,
		Status:              "PENDING_REVIEW",
		CreatedBy:           c.ID,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set(media.HeaderAIProviderMode, draft.ProviderMode)
	httpx.WriteJSON(w, http.StatusCreated, draft)
}

func (h *Handler) listMediaDrafts(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := strings.TrimSpace(r.URL.Query().Get("mediaSetId"))
	docID := strings.TrimSpace(r.URL.Query().Get("documentId"))
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	drafts, err := h.Service.Media.ListExtractionDrafts(callerCtx(r.Context(), c), ont, msID, docID, status, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"drafts": drafts})
}

func (h *Handler) getMediaDraft(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	draftID := chi.URLParam(r, "draftId")
	draft, err := h.Service.Media.GetExtractionDraft(callerCtx(r.Context(), c), ont, draftID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, draft)
}

func (h *Handler) updateMediaDraft(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.UpdateDraftRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ont := chi.URLParam(r, "ont")
	draftID := chi.URLParam(r, "draftId")
	updated, err := h.Service.Media.UpdateExtractionDraft(callerCtx(r.Context(), c), ont, draftID, c.ID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, updated)
}

func (h *Handler) commitMediaDraft(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	actionBase := strings.TrimRight(strings.TrimSpace(h.Service.ActionServiceURL), "/")
	if actionBase == "" {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "ACTION_SERVICE_UNAVAILABLE",
			"ONTO_ACTION_URL is not configured on query-service; extraction drafts MUST commit strictly through action-service"))
		return
	}
	ont := chi.URLParam(r, "ont")
	draftID := chi.URLParam(r, "draftId")
	ctx := callerCtx(r.Context(), c)

	draft, err := h.Service.Media.GetExtractionDraft(ctx, ont, draftID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if draft.Status == "SUBMITTED" || draft.Status == "AUTO_COMMITTED" {
		httpx.WriteError(w, r, apperr.New(http.StatusConflict, "DRAFT_ALREADY_SUBMITTED",
			"extraction draft %q was already committed (actionRid=%s)", draftID, draft.SubmittedActionRID))
		return
	}
	if draft.Status == "REJECTED" {
		httpx.WriteError(w, r, apperr.New(http.StatusConflict, "DRAFT_REJECTED",
			"extraction draft %q has been rejected and cannot be committed", draftID))
		return
	}

	var body struct {
		Parameters      map[string]any                   `json:"parameters,omitempty"`
		SubgraphPayload *media.SubgraphExtractionPayload `json:"subgraphPayload,omitempty"`
		ReviewNotes     string                           `json:"reviewNotes,omitempty"`
		StageInScenario bool                             `json:"stageInScenario,omitempty"`
		ScenarioID      string                           `json:"scenarioId,omitempty"`
		ScenarioName    string                           `json:"scenarioName,omitempty"`
	}
	if r.ContentLength != 0 { // -1 when the length is not known: skipping such a body would lose stageInScenario
		if err := httpx.DecodeJSON(r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	scenarioID, scenarioName := strings.TrimSpace(body.ScenarioID), strings.TrimSpace(body.ScenarioName)
	if scenarioID != "" && !body.StageInScenario {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_SCENARIO_STAGING",
			"scenarioId needs stageInScenario: true"))
		return
	}
	if scenarioID != "" && scenarioName != "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_SCENARIO_STAGING",
			"scenarioName names a new scenario and cannot be combined with scenarioId"))
		return
	}
	staging := body.StageInScenario
	if active := strings.TrimSpace(r.Header.Get(ScenarioHeader)); active != "" && !staging {
		// The caller works in a scenario, where every write goes. The draft is not committed by that.
		staging, scenarioID = true, active
	}
	params := map[string]any{}
	for k, v := range draft.ExtractedFields {
		params[k] = v
	}
	for k, v := range body.Parameters {
		params[k] = v
	}
	subgraphPayload := draft.SubgraphPayload
	if body.SubgraphPayload != nil {
		subgraphPayload = body.SubgraphPayload
	}
	if draft.ExtractionMode == media.ExtractionModeSubgraph && subgraphPayload != nil && len(subgraphPayload.Children) > media.MaxSubgraphChildRows {
		httpx.WriteError(w, r, apperr.BadRequest("SUBGRAPH_TOO_MANY_ROWS",
			"a draft commits at most %d child rows with its root object; this one has %d", media.MaxSubgraphChildRows, len(subgraphPayload.Children)))
		return
	}

	// Automatically stage and bind the source provenance document as an attachment if the target ActionType
	// declares an attachment parameter and the caller has not already supplied one.
	boundAttachmentID := draft.BoundAttachmentID
	if compiled, cerr := h.Service.ontology(ctx, nil); cerr == nil && compiled != nil {
		if at := compiled.ActionTypes[draft.TargetActionType]; at != nil {
			explicitAttParam := ""
			if draft.PipelineID != "" {
				if pipe, perr := h.Service.Media.GetExtractionPipeline(ctx, ont, draft.MediaSetID, draft.PipelineID); perr == nil && pipe != nil {
					explicitAttParam = pipe.AttachmentParam
				}
			}
			if attParam := findProvenanceAttachmentParam(compiled, at, explicitAttParam); attParam != "" && isEmptyParamValue(params[attParam]) {
				if doc, derr := h.Service.Media.GetDocument(ctx, ont, draft.DocumentID, c.Markings); derr == nil && doc != nil {
					var rawBytes []byte
					if content, cerr := h.Service.Media.GetDocumentContent(ctx, ont, doc.ID, c.Markings); cerr == nil && content != nil {
						rawBytes = content.Data
					}
					chunks, _ := h.Service.Media.ListChunks(ctx, ont, doc.ID, c.Markings)
					attID, serr := h.stageProvenanceAttachment(ctx, ont, c, doc, chunks, rawBytes, compiled, at, explicitAttParam, params)
					if serr != nil {
						httpx.WriteError(w, r, serr)
						return
					}
					if attID != "" {
						boundAttachmentID = attID
					}
				}
			}
		}
	}

	if draft.ExtractionMode != media.ExtractionModeSubgraph {
		subgraphPayload = nil
	}
	if staging {
		staged, serr := h.stageDraftActions(ctx, r, actionBase, ont, draft.ID, scenarioID, scenarioName,
			buildSubgraphBatchRequests(draft.TargetActionType, params, subgraphPayload))
		if serr != nil {
			httpx.WriteError(w, r, serr)
			return
		}
		updated, uerr := h.Service.Media.SaveDraftScenarioStaged(ctx, ont, draft.ID, c.ID, body.ReviewNotes, boundAttachmentID, params, subgraphPayload, staged.draftResponse())
		if uerr != nil {
			httpx.WriteError(w, r, uerr)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, staged.commitResponse(updated))
		return
	}

	if draft.ExtractionMode == media.ExtractionModeSubgraph {
		batchReqs := buildSubgraphBatchRequests(draft.TargetActionType, params, subgraphPayload)
		if body.SubgraphPayload != nil {
			_, _ = h.Service.Media.UpdateExtractionDraft(ctx, ont, draft.ID, c.ID, media.UpdateDraftRequest{
				ExtractedFields: params,
				SubgraphPayload: subgraphPayload,
				ReviewNotes:     body.ReviewNotes,
			})
		}
		statusCode, respRaw, batchResp, actionRID, callErr := h.invokeActionServiceBatch(ctx, r, actionBase, ont, true, "", batchReqs)
		if callErr != nil {
			httpx.WriteError(w, r, callErr)
			return
		}
		if statusCode >= 400 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(statusCode)
			_, _ = w.Write(respRaw)
			return
		}
		updated, err := h.Service.Media.MarkDraftCommitResult(ctx, ont, draft.ID, "SUBMITTED", c.ID, body.ReviewNotes, actionRID, boundAttachmentID, params, batchResp)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"draft":        updated,
			"actionResult": batchResp,
		})
		return
	}

	// Strictly execute target Action through standard action-service (preserving OpenFGA, Markings, Approvals, Code Rules & Audit).
	statusCode, respRaw, actionResp, actionRID, callErr := h.invokeActionService(ctx, r, actionBase, ont, draft.TargetActionType, "draft-"+draft.ID, params)
	if callErr != nil {
		httpx.WriteError(w, r, callErr)
		return
	}
	if statusCode >= 400 {
		// Propagate exact action-service validation / permission / marking error without mutating draft.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusCode)
		_, _ = w.Write(respRaw)
		return
	}

	updated, err := h.Service.Media.MarkDraftCommitResult(ctx, ont, draft.ID, "SUBMITTED", c.ID, body.ReviewNotes, actionRID, boundAttachmentID, params, actionResp)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"draft":        updated,
		"actionResult": actionResp,
	})
}

func (h *Handler) listMediaPipelines(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	pipelines, err := h.Service.Media.ListExtractionPipelines(callerCtx(r.Context(), c), ont, msID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"pipelines": pipelines})
}

func (h *Handler) createMediaPipeline(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.UpsertExtractionPipelineRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ctx := callerCtx(r.Context(), c)

	// Validate targetActionType (and optional attachmentParam / SUBGRAPH blueprint) against active compiled ontology.
	if compiled, err := h.Service.ontology(ctx, nil); err == nil && compiled != nil {
		at := compiled.ActionTypes[strings.TrimSpace(req.TargetActionType)]
		if at == nil {
			httpx.WriteError(w, r, apperr.BadRequest("ACTION_TYPE_NOT_FOUND", "targetActionType %q not found in ontology %q", req.TargetActionType, ont))
			return
		}
		if attParam := strings.TrimSpace(req.AttachmentParam); attParam != "" {
			p := at.Parameters[attParam]
			if p == nil || (p.Type.Base != spec.TAttachment && p.Type.Base != spec.TString) {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_ATTACHMENT_PARAM",
					"attachmentParam %q must reference an attachment or string parameter on action %q", attParam, at.APIName))
				return
			}
		}
		extMode, merr := media.NormalizeExtractionMode(req.ExtractionMode)
		if merr != nil {
			httpx.WriteError(w, r, merr)
			return
		}
		if extMode == media.ExtractionModeSubgraph {
			normBP, berr := media.ValidateSubgraphBlueprint(compiled, req.SubgraphBlueprint)
			if berr != nil {
				httpx.WriteError(w, r, berr)
				return
			}
			req.SubgraphBlueprint = normBP
		}
	}

	created, err := h.Service.Media.CreateExtractionPipeline(ctx, ont, msID, c.ID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, created)
}

func (h *Handler) updateMediaPipeline(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.UpsertExtractionPipelineRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	pipelineID := chi.URLParam(r, "pipelineId")
	ctx := callerCtx(r.Context(), c)

	if strings.TrimSpace(req.TargetActionType) != "" || strings.TrimSpace(req.ExtractionMode) != "" || req.SubgraphBlueprint != nil {
		if compiled, err := h.Service.ontology(ctx, nil); err == nil && compiled != nil {
			if strings.TrimSpace(req.TargetActionType) != "" {
				at := compiled.ActionTypes[strings.TrimSpace(req.TargetActionType)]
				if at == nil {
					httpx.WriteError(w, r, apperr.BadRequest("ACTION_TYPE_NOT_FOUND", "targetActionType %q not found in ontology %q", req.TargetActionType, ont))
					return
				}
				if attParam := strings.TrimSpace(req.AttachmentParam); attParam != "" {
					p := at.Parameters[attParam]
					if p == nil || (p.Type.Base != spec.TAttachment && p.Type.Base != spec.TString) {
						httpx.WriteError(w, r, apperr.BadRequest("INVALID_ATTACHMENT_PARAM",
							"attachmentParam %q must reference an attachment or string parameter on action %q", attParam, at.APIName))
						return
					}
				}
			}
			extMode, merr := media.NormalizeExtractionMode(req.ExtractionMode)
			if merr != nil {
				httpx.WriteError(w, r, merr)
				return
			}
			if extMode == media.ExtractionModeSubgraph || req.SubgraphBlueprint != nil {
				normBP, berr := media.ValidateSubgraphBlueprint(compiled, req.SubgraphBlueprint)
				if berr != nil {
					httpx.WriteError(w, r, berr)
					return
				}
				req.SubgraphBlueprint = normBP
			}
		}
	}

	updated, err := h.Service.Media.UpdateExtractionPipeline(ctx, ont, msID, pipelineID, c.ID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, updated)
}

func (h *Handler) deleteMediaPipeline(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	pipelineID := chi.URLParam(r, "pipelineId")
	if err := h.Service.Media.DeleteExtractionPipeline(callerCtx(r.Context(), c), ont, msID, pipelineID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": pipelineID})
}

func (h *Handler) runMediaPipeline(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.RunExtractionPipelineRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.DocumentID) == "" {
		httpx.WriteError(w, r, apperr.BadRequest("MISSING_DOCUMENT_ID", "documentId is required"))
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	pipelineID := chi.URLParam(r, "pipelineId")
	ctx := callerCtx(r.Context(), c)

	pipe, err := h.Service.Media.GetExtractionPipeline(ctx, ont, msID, pipelineID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	compiled, err := h.Service.ontology(ctx, nil)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	doc, err := h.Service.Media.GetDocument(ctx, ont, strings.TrimSpace(req.DocumentID), c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if doc.MediaSetID != msID {
		httpx.WriteError(w, r, apperr.BadRequest("DOCUMENT_MEDIA_SET_MISMATCH",
			"document %q does not belong to media set %q", doc.ID, msID))
		return
	}
	if doc.ObjectType != "" && doc.ObjectPK != "" {
		visOK, verr := h.Service.isBoundObjectVisible(ctx, c, doc.ObjectType, doc.ObjectPK)
		if verr != nil {
			httpx.WriteError(w, r, verr)
			return
		}
		if !visOK {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "BOUND_OBJECT_FORBIDDEN",
				"caller is not permitted to extract from media bound to %s/%s", doc.ObjectType, doc.ObjectPK))
			return
		}
	}
	chunks, err := h.Service.Media.ListChunks(ctx, ont, doc.ID, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var rawBytes []byte
	switch content, cerr := h.Service.Media.GetDocumentContent(ctx, ont, doc.ID, c.Markings); {
	case cerr == nil && content != nil:
		rawBytes = content.Data
	case cerr != nil && apperr.As(cerr).HTTPStatus != http.StatusNotFound:
		httpx.WriteError(w, r, cerr)
		return
	}

	modeOverride := strings.TrimSpace(req.ProviderMode)
	if modeOverride == "" {
		modeOverride = strings.TrimSpace(r.Header.Get(media.HeaderAIProviderMode))
	}
	res, err := h.executeExtractionPipeline(ctx, r, c, ont, compiled, pipe, doc, chunks, rawBytes, modeOverride)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if res.Draft != nil {
		w.Header().Set(media.HeaderAIProviderMode, res.Draft.ProviderMode)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) executeExtractionPipeline(
	ctx context.Context,
	r *http.Request,
	c Caller,
	ont string,
	compiled *spec.CompiledOntology,
	pipe *media.ExtractionPipeline,
	doc *media.Document,
	chunks []media.ChunkRecord,
	rawBytes []byte,
	modeOverride string,
) (*media.PipelineRunResult, error) {
	mode := strings.ToLower(strings.TrimSpace(modeOverride))
	if mode == "" {
		mode = pipe.ProviderMode
	}
	if mode == "" {
		mode = media.VisionModeLive
	}
	visionExec := h.Service.Vision
	if visionExec == nil {
		visionExec = &media.VisionExtractor{Provider: "openai"}
	}
	out, err := visionExec.Extract(ctx, compiled, doc, chunks, rawBytes, media.ExtractDraftRequest{
		MediaSetID:        doc.MediaSetID,
		DocumentID:        doc.ID,
		TargetObjectType:  pipe.TargetObjectType,
		TargetActionType:  pipe.TargetActionType,
		ExtractionMode:    pipe.ExtractionMode,
		SubgraphBlueprint: pipe.SubgraphBlueprint,
		ProviderMode:      mode,
		Model:             pipe.ModelName,
		Instructions:      pipe.Instructions,
	})
	if err != nil {
		return nil, err
	}

	minConf := media.ComputeSubgraphMinConfidence(out.Citations, out.SubgraphPayload)
	draft, err := h.Service.Media.CreateExtractionDraft(ctx, media.ExtractionDraft{
		Ontology:            ont,
		MediaSetID:          doc.MediaSetID,
		DocumentID:          doc.ID,
		DocumentVersion:     doc.VersionNum,
		PipelineID:          pipe.ID,
		TargetObjectType:    out.TargetObjectType,
		TargetActionType:    out.TargetActionType,
		ExtractionMode:      out.ExtractionMode,
		ProviderMode:        out.ProviderMode,
		ProviderName:        out.ProviderName,
		ModelName:           out.ModelName,
		Instructions:        pipe.Instructions,
		ExtractedFields:     out.Fields,
		FieldCitations:      out.Citations,
		SubgraphPayload:     out.SubgraphPayload,
		ChildCitationBBoxes: out.ChildCitationBBoxes,
		MinConfidence:       minConf,
		Warnings:            out.Warnings,
		Status:              "PENDING_REVIEW",
		CreatedBy:           c.ID,
	})
	if err != nil {
		return nil, err
	}

	res := &media.PipelineRunResult{
		PipelineID:    pipe.ID,
		PipelineName:  pipe.Name,
		DocumentID:    doc.ID,
		Outcome:       "PENDING_REVIEW",
		MinConfidence: minConf,
		Threshold:     pipe.AutoCommitThreshold,
		MinEvalF1:     pipe.MinEvalF1,
		Draft:         draft,
	}

	// Dual-track confidence + MediaEval minEvalF1 quality gate:
	// auto-commit ONLY when enabled, minConfidence >= threshold, zero warnings, AND latest golden eval F1 >= minEvalF1.
	evalGateOK := true
	if pipe.AutoCommitEnabled && pipe.MinEvalF1 > 0 {
		latestRun, eerr := h.Service.Media.LatestPassingEvalRun(ctx, ont, doc.MediaSetID, pipe.ID, pipe.EvalSuiteID)
		if eerr != nil {
			evalGateOK = false
			res.EvalGateBlocked = true
			if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
				fmt.Sprintf("auto-commit blocked by minEvalF1 gate: cannot check latest eval run (%v)", eerr)); werr == nil && updated != nil {
				res.Draft = updated
			}
		} else if latestRun == nil {
			evalGateOK = false
			res.EvalGateBlocked = true
			if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
				fmt.Sprintf("auto-commit blocked by minEvalF1 gate: no completed golden extraction eval run meets required F1 %.3f", pipe.MinEvalF1)); werr == nil && updated != nil {
				res.Draft = updated
			}
		} else {
			f1 := latestRun.OverallF1
			res.LatestEvalF1 = &f1
			if latestRun.OverallF1 < pipe.MinEvalF1 {
				evalGateOK = false
				res.EvalGateBlocked = true
				if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
					fmt.Sprintf("auto-commit blocked by minEvalF1 gate: latest eval F1 %.3f is below required %.3f", latestRun.OverallF1, pipe.MinEvalF1)); werr == nil && updated != nil {
					res.Draft = updated
				}
			}
		}
	}
	if pipe.AutoCommitEnabled && evalGateOK && minConf >= pipe.AutoCommitThreshold && len(out.Warnings) == 0 {
		actionBase := strings.TrimRight(strings.TrimSpace(h.Service.ActionServiceURL), "/")
		if active := strings.TrimSpace(r.Header.Get(ScenarioHeader)); active != "" {
			// A pipeline commits to production, which a caller who works in a scenario does not write to.
			if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
				fmt.Sprintf("auto-commit deferred: the document was processed while scenario %s was active", active)); werr == nil && updated != nil {
				res.Draft = updated
			}
		} else if actionBase == "" {
			if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
				"auto-commit deferred: ONTO_ACTION_URL is not configured on query-service"); werr == nil && updated != nil {
				res.Draft = updated
			}
		} else {
			params := map[string]any{}
			for k, v := range draft.ExtractedFields {
				params[k] = v
			}
			at := compiled.ActionTypes[draft.TargetActionType]
			boundAttID, serr := h.stageProvenanceAttachment(ctx, ont, c, doc, chunks, rawBytes, compiled, at, pipe.AttachmentParam, params)
			if serr != nil {
				if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
					fmt.Sprintf("auto-commit provenance attachment failed: %v", apperr.As(serr).Message)); werr == nil && updated != nil {
					res.Draft = updated
				}
			} else {
				var (
					statusCode int
					respRaw    []byte
					actionResp map[string]any
					actionRID  string
					callErr    error
				)
				if draft.ExtractionMode == media.ExtractionModeSubgraph {
					batchReqs := buildSubgraphBatchRequests(draft.TargetActionType, params, draft.SubgraphPayload)
					statusCode, respRaw, actionResp, actionRID, callErr = h.invokeActionServiceBatch(
						ctx, r, actionBase, ont, true, "", batchReqs,
					)
				} else {
					statusCode, respRaw, actionResp, actionRID, callErr = h.invokeActionService(
						ctx, r, actionBase, ont, draft.TargetActionType, "pipe-"+draft.ID, params,
					)
				}
				if callErr != nil {
					if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
						fmt.Sprintf("auto-commit call failed: %v", apperr.As(callErr).Message)); werr == nil && updated != nil {
						res.Draft = updated
					}
				} else if statusCode >= 400 {
					errMsg := extractErrorMessage(respRaw, statusCode)
					if updated, werr := h.Service.Media.AppendDraftWarning(ctx, ont, draft.ID,
						fmt.Sprintf("auto-commit rejected by action-service (%d): %s", statusCode, errMsg)); werr == nil && updated != nil {
						res.Draft = updated
					}
				} else {
					reviewNote := fmt.Sprintf("Auto-committed by pipeline %q (minConfidence=%.2f >= %.2f)", pipe.Name, minConf, pipe.AutoCommitThreshold)
					updated, merr := h.Service.Media.MarkDraftCommitResult(
						ctx, ont, draft.ID, "AUTO_COMMITTED", c.ID, reviewNote, actionRID, boundAttID, params, actionResp,
					)
					if merr != nil {
						return nil, merr
					}
					res.Outcome = "AUTO_COMMITTED"
					res.BoundAttachmentID = boundAttID
					res.Draft = updated
					res.ActionResult = actionResp
					return res, nil
				}
			}
		}
	}

	// Low-confidence / warnings / blocked auto-commit → notify configured reviewers via Notification Center.
	res.NotifiedCount = h.emitExtractionReviewNotification(ctx, ont, pipe, doc, res.Draft, c.ID)
	return res, nil
}

func findProvenanceAttachmentParam(compiled *spec.CompiledOntology, at *spec.ActionType, explicitParam string) string {
	if at == nil {
		return ""
	}
	if explicitParam = strings.TrimSpace(explicitParam); explicitParam != "" {
		if p := at.Parameters[explicitParam]; p != nil && (p.Type.Base == spec.TAttachment || p.Type.Base == spec.TString) {
			return explicitParam
		}
	}
	for _, name := range at.ParamOrder {
		if p := at.Parameters[name]; p != nil && p.Type.Base == spec.TAttachment {
			return name
		}
	}
	if compiled != nil {
		for _, rule := range at.Rules {
			otName := rule.ObjectType
			if otName == "" && rule.Object != "" {
				refName := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(rule.Object), "{{"), "}}"))
				if ap := at.Parameters[refName]; ap != nil {
					otName = ap.Type.ObjectType
				}
			}
			ot := compiled.ObjectTypes[otName]
			if ot == nil {
				continue
			}
			for propName, tmpl := range rule.Set {
				prop := ot.Properties[propName]
				if prop == nil || prop.Type.Base != spec.TAttachment {
					continue
				}
				trimmed := strings.TrimSpace(tmpl)
				if strings.HasPrefix(trimmed, "{{") && strings.HasSuffix(trimmed, "}}") {
					paramName := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
					if p := at.Parameters[paramName]; p != nil && (p.Type.Base == spec.TAttachment || p.Type.Base == spec.TString) {
						return paramName
					}
				}
			}
		}
	}
	return ""
}

func isEmptyParamValue(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) == ""
	}
	return false
}

func (h *Handler) stageProvenanceAttachment(
	ctx context.Context,
	ont string,
	c Caller,
	doc *media.Document,
	chunks []media.ChunkRecord,
	rawBytes []byte,
	compiled *spec.CompiledOntology,
	at *spec.ActionType,
	explicitParam string,
	params map[string]any,
) (string, error) {
	attParam := findProvenanceAttachmentParam(compiled, at, explicitParam)
	if attParam == "" || !isEmptyParamValue(params[attParam]) {
		return "", nil
	}
	if h.Service.Attachments == nil {
		return "", nil
	}
	payload := rawBytes
	contentType := doc.ContentType
	if len(payload) == 0 && len(chunks) > 0 {
		var sb strings.Builder
		for i, ch := range chunks {
			if i > 0 {
				sb.WriteString("\n\n")
			}
			sb.WriteString(ch.Content)
		}
		payload = []byte(sb.String())
		if contentType == "" || contentType == "application/octet-stream" {
			contentType = "text/plain; charset=utf-8"
		}
	}
	if len(payload) == 0 {
		return "", nil
	}
	rec, err := h.Service.Attachments.StageDirect(ctx, ont, c.ID, doc.Filename, contentType, payload, doc.Markings)
	if err != nil {
		return "", err
	}
	params[attParam] = rec.AttachmentID
	return rec.AttachmentID, nil
}

func (h *Handler) invokeActionService(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, actionType, idempotencyKey string,
	params map[string]any,
) (int, []byte, map[string]any, string, error) {
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/%s/apply",
		actionBase, url.PathEscape(ont), url.PathEscape(actionType))
	reqPayload, _ := json.Marshal(map[string]any{"parameters": params})
	outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqPayload))
	if err != nil {
		return 0, nil, nil, "", err
	}
	outReq.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		outReq.Header.Set("Idempotency-Key", idempotencyKey)
		outReq.Header.Set("X-Idempotency-Key", idempotencyKey)
	}
	for _, hdr := range []string{
		"Authorization", "X-Actor", "X-Org-Id", "X-Actor-Kind", "X-On-Behalf-Of",
		"X-Actor-Groups", "X-Actor-Roles", "X-Actor-Clearance", "X-Actor-Markings",
		"X-Onto-Scenario", "X-Onto-Branch", "X-Onto-Function-Version",
		"X-Onto-Purpose", "X-Actor-Purposes", "X-Emergency-Session-Id",
	} {
		if v := r.Header.Get(hdr); v != "" {
			outReq.Header.Set(hdr, v)
		}
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(outReq)
	if err != nil {
		return 0, nil, nil, "", apperr.New(http.StatusBadGateway, "ACTION_SERVICE_CALL_FAILED", "call action-service: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var actionResp map[string]any
	if len(respRaw) > 0 {
		_ = json.Unmarshal(respRaw, &actionResp)
	}
	actionRID := ""
	for _, k := range []string{"actionRid", "rid", "approvalId", "id"} {
		if s, ok := actionResp[k].(string); ok && strings.TrimSpace(s) != "" {
			actionRID = strings.TrimSpace(s)
			break
		}
	}
	return resp.StatusCode, respRaw, actionResp, actionRID, nil
}

func buildSubgraphBatchRequests(rootActionType string, rootParams map[string]any, payload *media.SubgraphExtractionPayload) []map[string]any {
	rootStepID := media.DefaultSubgraphRootStepID
	if payload != nil && strings.TrimSpace(payload.RootStepID) != "" {
		rootStepID = strings.TrimSpace(payload.RootStepID)
	}
	reqs := []map[string]any{{
		"stepId":      rootStepID,
		"actionType":  rootActionType,
		"parameters":  rootParams,
		"returnEdits": true,
	}}
	if payload != nil {
		for idx, ch := range payload.Children {
			stepID := strings.TrimSpace(ch.StepID)
			if stepID == "" {
				stepID = fmt.Sprintf("child_%d", idx+1)
			}
			fields := ch.Fields
			if fields == nil {
				fields = map[string]any{}
			}
			reqs = append(reqs, map[string]any{
				"stepId":      stepID,
				"actionType":  ch.TargetActionType,
				"parameters":  fields,
				"returnEdits": true,
			})
		}
	}
	return reqs
}

func (h *Handler) invokeActionServiceBatch(
	ctx context.Context,
	r *http.Request,
	actionBase, ont string,
	atomic bool,
	scenarioID string,
	requests []map[string]any,
) (int, []byte, map[string]any, string, error) {
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/applyBatch",
		actionBase, url.PathEscape(ont))
	reqPayload, _ := json.Marshal(map[string]any{
		"atomic":      atomic,
		"returnEdits": true,
		"requests":    requests,
	})
	outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqPayload))
	if err != nil {
		return 0, nil, nil, "", err
	}
	outReq.Header.Set("Content-Type", "application/json")
	for _, hdr := range []string{
		"Authorization", "X-Actor", "X-Org-Id", "X-Actor-Kind", "X-On-Behalf-Of",
		"X-Actor-Groups", "X-Actor-Roles", "X-Actor-Clearance", "X-Actor-Markings",
		"X-Onto-Scenario", "X-Onto-Branch", "X-Onto-Function-Version",
		"X-Onto-Purpose", "X-Actor-Purposes", "X-Emergency-Session-Id",
	} {
		if v := r.Header.Get(hdr); v != "" {
			outReq.Header.Set(hdr, v)
		}
	}
	if strings.TrimSpace(scenarioID) != "" {
		outReq.Header.Set("X-Onto-Scenario", strings.TrimSpace(scenarioID))
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(outReq)
	if err != nil {
		return 0, nil, nil, "", apperr.New(http.StatusBadGateway, "ACTION_SERVICE_CALL_FAILED", "call action-service batch: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var batchResp map[string]any
	if len(respRaw) > 0 {
		_ = json.Unmarshal(respRaw, &batchResp)
	}
	actionRID := ""
	if results, ok := batchResp["results"].([]any); ok && len(results) > 0 {
		if firstItem, ok := results[0].(map[string]any); ok {
			if resObj, ok := firstItem["result"].(map[string]any); ok {
				if rid, ok := resObj["actionRid"].(string); ok {
					actionRID = strings.TrimSpace(rid)
				}
			}
		}
	}
	return resp.StatusCode, respRaw, batchResp, actionRID, nil
}

func (h *Handler) createActionServiceScenario(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, name, description string,
) (string, map[string]any, error) {
	status, respRaw, out, err := h.postActionServiceScenario(ctx, r, actionBase, ont, "", map[string]any{
		"name":        name,
		"description": description,
	})
	if err != nil {
		return "", nil, err
	}
	if status >= 400 {
		return "", nil, apperr.New(status, "SCENARIO_CREATE_FAILED", "%s", extractErrorMessage(respRaw, status))
	}
	scnID, _ := out["scenarioId"].(string)
	if strings.TrimSpace(scnID) == "" {
		scnID, _ = out["id"].(string)
	}
	if strings.TrimSpace(scnID) == "" {
		return "", nil, apperr.New(http.StatusBadGateway, "SCENARIO_CREATE_FAILED", "action-service returned empty scenarioId")
	}
	return strings.TrimSpace(scnID), out, nil
}

// postActionServiceScenario calls action-service as the caller; path is relative to the scenarios of the ontology.
func (h *Handler) postActionServiceScenario(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, path string,
	body map[string]any,
) (int, []byte, map[string]any, error) {
	reqPayload, _ := json.Marshal(body)
	outReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/api/v1/ontologies/%s/scenarios%s", actionBase, url.PathEscape(ont), path), bytes.NewReader(reqPayload))
	if err != nil {
		return 0, nil, nil, err
	}
	outReq.Header.Set("Content-Type", "application/json")
	for _, hdr := range []string{
		"Authorization", "X-Actor", "X-Org-Id", "X-Actor-Kind", "X-On-Behalf-Of",
		"X-Actor-Groups", "X-Actor-Roles", "X-Actor-Clearance", "X-Actor-Markings",
		"X-Onto-Branch", "X-Onto-Function-Version",
	} {
		if v := r.Header.Get(hdr); v != "" {
			outReq.Header.Set(hdr, v)
		}
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(outReq)
	if err != nil {
		return 0, nil, nil, apperr.New(http.StatusBadGateway, "ACTION_SERVICE_CALL_FAILED", "call scenarios of action-service: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var out map[string]any
	if len(respRaw) > 0 {
		_ = json.Unmarshal(respRaw, &out)
	}
	return resp.StatusCode, respRaw, out, nil
}

func extractErrorMessage(raw []byte, statusCode int) string {
	var parsed struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if strings.TrimSpace(parsed.Message) != "" {
			return strings.TrimSpace(parsed.Message)
		}
		if strings.TrimSpace(parsed.Error.Message) != "" {
			return strings.TrimSpace(parsed.Error.Message)
		}
	}
	return fmt.Sprintf("HTTP %d", statusCode)
}

func (h *Handler) emitExtractionReviewNotification(
	ctx context.Context,
	ont string,
	pipe *media.ExtractionPipeline,
	doc *media.Document,
	draft *media.ExtractionDraft,
	actorID string,
) int {
	if h.Service == nil || h.Service.Notify == nil || draft == nil {
		return 0
	}
	users := append([]string(nil), pipe.ReviewerUsers...)
	groups := append([]string(nil), pipe.ReviewerGroups...)
	if len(users) == 0 && len(groups) == 0 && strings.TrimSpace(actorID) != "" {
		users = []string{actorID}
	}
	if len(users) == 0 && len(groups) == 0 {
		return 0
	}
	severity := notify.SeverityWarning
	if len(draft.Warnings) > 0 {
		severity = notify.SeverityUrgent
	}
	deepLink := fmt.Sprintf("?page=media-sets&ontology=%s&mediaSetId=%s&draftId=%s",
		url.QueryEscape(ont), url.QueryEscape(doc.MediaSetID), url.QueryEscape(draft.ID))
	body := fmt.Sprintf("Pipeline %q extracted draft %s from %q for action %s (minConfidence=%.2f, threshold=%.2f, warnings=%d).",
		pipe.Name, draft.ID, doc.Filename, draft.TargetActionType, draft.MinConfidence, pipe.AutoCommitThreshold, len(draft.Warnings))
	res, err := h.Service.Notify.Emit(ctx, notify.Event{
		Ontology:        ont,
		Category:        notify.CategoryExtractionReview,
		Severity:        severity,
		Title:           fmt.Sprintf("Review document extraction: %s (%s)", doc.Filename, pipe.Name),
		Body:            body,
		DeepLink:        deepLink,
		ResourceKind:    "ExtractionDraft",
		ResourceID:      draft.ID,
		RequesterID:     actorID,
		RecipientUsers:  users,
		RecipientGroups: groups,
		SummaryFields: map[string]string{
			"pipeline":      pipe.Name,
			"document":      doc.Filename,
			"actionType":    draft.TargetActionType,
			"minConfidence": fmt.Sprintf("%.2f", draft.MinConfidence),
			"threshold":     fmt.Sprintf("%.2f", pipe.AutoCommitThreshold),
		},
		DedupeKey: "extraction-review:" + draft.ID,
	})
	if err != nil {
		return 0
	}
	return res.InboxCreated
}

func (h *Handler) searchMediaSets(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req media.SearchRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req.Ontology = chi.URLParam(r, "ont")
	req.CallerMarks = c.Markings
	if req.EmbeddingMode == "" {
		req.EmbeddingMode = strings.TrimSpace(r.Header.Get(media.EmbeddingModeHeader))
	}
	if rawK := strings.TrimSpace(r.URL.Query().Get("topK")); rawK != "" && req.TopK == 0 {
		if n, err := strconv.Atoi(rawK); err == nil && n > 0 {
			req.TopK = n
		}
	}
	ctx := callerCtx(r.Context(), c)
	if req.MediaSetID != "" && !h.checkMediaSetCompass(ctx, w, r, c, req.Ontology, req.MediaSetID) {
		return
	}
	resp, err := h.Service.Media.SearchChunks(ctx, req, func(vctx context.Context, objType, objPK string) (bool, error) {
		return h.Service.isBoundObjectVisible(vctx, c, objType, objPK)
	})
	if err != nil {
		h.recordDeniedRead(r, c, "MEDIA_SEARCH", "MediaSet", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if h.Service.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") && len(resp.Hits) > 0 {
		if snap, serr := h.Service.Compass.LoadSnapshot(ctx, compassguard.KindMediaSet); serr == nil {
			subj := h.Service.compassSubject(c)
			filtered := make([]media.ChunkHit, 0, len(resp.Hits))
			for _, hit := range resp.Hits {
				if snap.Evaluate(subj, compassguard.KindMediaSet, req.Ontology, hit.MediaSetID, hit.MediaSetName).Allowed {
					filtered = append(filtered, hit)
				}
			}
			resp.Hits = filtered
		}
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "MEDIA_SEARCH",
		ObjectType:    "MediaSet",
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(resp.Hits),
		Outcome:       "ALLOWED",
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// isBoundObjectVisible checks OpenFGA, CBAC Markings, and Restricted Views on a bound ontology object.
func (s *Service) isBoundObjectVisible(ctx context.Context, c Caller, objType, objPK string) (bool, error) {
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return false, err
	}
	ot := ont.ObjectTypes[objType]
	if ot == nil {
		return false, nil
	}
	if s.Store == nil {
		return false, nil
	}
	objs, err := s.Store.GetMany(ctx, ont, []objstore.ObjectRef{{Type: objType, PK: objPK}})
	if err != nil {
		return false, err
	}
	o := objs[objstore.ObjectRef{Type: objType, PK: objPK}]
	if o == nil {
		return false, nil
	}
	return s.visibleObject(ctx, c, ot, o)
}
