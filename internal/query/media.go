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
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
)

func (h *Handler) requireMedia(w http.ResponseWriter, r *http.Request) bool {
	if h.Service == nil || h.Service.Media == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MEDIA_UNAVAILABLE", "Media Sets store is not configured on this service"))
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
	sets, err := h.Service.Media.ListMediaSets(callerCtx(r.Context(), c), ont, c.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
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
	if err := h.Service.Media.DeleteMediaSet(callerCtx(r.Context(), c), ont, msID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": msID})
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
	objType := strings.TrimSpace(r.URL.Query().Get("objectType"))
	objPK := strings.TrimSpace(r.URL.Query().Get("objectPk"))
	docs, err := h.Service.Media.ListDocuments(callerCtx(r.Context(), c), ont, msID, objType, objPK, c.Markings)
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

	doc, err := h.Service.Media.IngestDocument(callerCtx(r.Context(), c), req)
	if err != nil {
		httpx.WriteError(w, r, err)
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
	chunks, err := h.Service.Media.ListChunks(callerCtx(r.Context(), c), ont, docID, c.Markings)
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
		Ontology:         ont,
		MediaSetID:       doc.MediaSetID,
		DocumentID:       doc.ID,
		DocumentVersion:  doc.VersionNum,
		TargetObjectType: out.TargetObjectType,
		TargetActionType: out.TargetActionType,
		ProviderMode:     out.ProviderMode,
		ProviderName:     out.ProviderName,
		ModelName:        out.ModelName,
		Instructions:     strings.TrimSpace(req.Instructions),
		ExtractedFields:  out.Fields,
		FieldCitations:   out.Citations,
		Warnings:         out.Warnings,
		Status:           "PENDING_REVIEW",
		CreatedBy:        c.ID,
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
	if draft.Status == "SUBMITTED" {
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
		Parameters  map[string]any `json:"parameters,omitempty"`
		ReviewNotes string         `json:"reviewNotes,omitempty"`
	}
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	params := map[string]any{}
	for k, v := range draft.ExtractedFields {
		params[k] = v
	}
	for k, v := range body.Parameters {
		params[k] = v
	}

	// Strictly execute target Action through standard action-service (preserving OpenFGA, Markings, Approvals, Code Rules & Audit).
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/%s/apply",
		actionBase, url.PathEscape(ont), url.PathEscape(draft.TargetActionType))
	reqPayload, _ := json.Marshal(map[string]any{"parameters": params})
	outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqPayload))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	outReq.Header.Set("Content-Type", "application/json")
	outReq.Header.Set("X-Idempotency-Key", "draft-"+draft.ID)
	for _, hdr := range []string{
		"Authorization", "X-Actor", "X-Org-Id", "X-Actor-Kind", "X-On-Behalf-Of",
		"X-Actor-Groups", "X-Actor-Roles", "X-Actor-Clearance", "X-Actor-Markings", "X-Onto-Scenario",
	} {
		if v := r.Header.Get(hdr); v != "" {
			outReq.Header.Set(hdr, v)
		}
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(outReq)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusBadGateway, "ACTION_SERVICE_CALL_FAILED", "call action-service: %v", err))
		return
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	if resp.StatusCode >= 400 {
		// Propagate exact action-service validation / permission / marking error without mutating draft.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respRaw)
		return
	}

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

	updated, err := h.Service.Media.MarkDraftSubmitted(ctx, ont, draft.ID, c.ID, body.ReviewNotes, actionRID, params, actionResp)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"draft":        updated,
		"actionResult": actionResp,
	})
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
	resp, err := h.Service.Media.SearchChunks(ctx, req, func(vctx context.Context, objType, objPK string) (bool, error) {
		return h.Service.isBoundObjectVisible(vctx, c, objType, objPK)
	})
	if err != nil {
		h.recordDeniedRead(r, c, "MEDIA_SEARCH", "MediaSet", "", err)
		httpx.WriteError(w, r, err)
		return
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
