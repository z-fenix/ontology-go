package query

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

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
		httpx.WriteError(w, r, err)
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
