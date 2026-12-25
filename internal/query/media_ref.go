package query

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

func mediaRefDenied(format string, args ...any) *apperr.Error {
	return apperr.New(http.StatusForbidden, "MEDIA_REFERENCE_ACCESS_DENIED", format, args...)
}

func (h *Handler) recordMediaRefDenied(r *http.Request, c Caller, typ, pk, prop string, err error) {
	if h == nil || h.Service == nil || h.Service.ReadAudit == nil {
		return
	}
	evt := audit.ReadAuditEvent{
		OrgID:      c.OrgID,
		Ontology:   chi.URLParam(r, "ont"),
		Channel:    "media_reference",
		Operation:  "MEDIA_REFERENCE_READ",
		Actor:      c.ID,
		ActorRoles: append([]string(nil), c.Roles...),
		IPAddr:     requestClientIP(r),
		ObjectType: typ,
		ObjectPK:   pk,
		Outcome:    "DENIED",
		Metadata:   map[string]any{"property": prop, "error": err.Error()},
	}
	if typ != "" {
		schemaSens, schemaMarks := h.Service.schemaSensitivityAndMarkings(r, typ)
		evt.Sensitivity = schemaSens
		evt.Markings = schemaMarks
	}
	_, _ = h.Service.ReadAudit.RecordRead(r.Context(), evt)
}

// getObjectMediaReference implements GET /api/v1/ontologies/{ont}/objects/{type}/{pk}/media/{prop}.
// It enforces fail-closed dual-gate intersection authorization:
//
//	Gate 1: Caller must have row visibility on host object (OpenFGA + RestrictedView + host Markings)
//	        AND property `prop` must not be redacted by clearance/relation/property Markings.
//	Gate 2: Caller must have Compass space access AND CBAC Markings for target MediaSet & Document.
//
// Any gate failure immediately returns HTTP 403 MEDIA_REFERENCE_ACCESS_DENIED.
// Before emitting metadata or streaming bytes (with RFC 7233 Range support), it writes a mandatory
// fail-closed read audit entry with channel="media_reference".
func (h *Handler) getObjectMediaReference(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ontName := chi.URLParam(r, "ont")
	typ := chi.URLParam(r, "type")
	pk := chi.URLParam(r, "pk")
	propName := chi.URLParam(r, "prop")
	ctx := callerCtx(r.Context(), c)

	compiled, err := h.Service.ontology(ctx, v)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ot, err := objectType(compiled, typ)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	propDef := ot.Properties[propName]
	if propDef == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "PROPERTY_NOT_FOUND", "property %q not found on %s", propName, typ))
		return
	}
	if propDef.Type.Base != spec.TMediaReference {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_MEDIA_REFERENCE_PROPERTY", "property %s.%s has type %s, expected mediaReference", typ, propName, propDef.Type))
		return
	}

	// Gate 1: Verify host object visibility (OpenFGA + RestrictedView + host Markings) and property redaction.
	objView, ver, gerr := h.Service.GetWithOptions(ctx, c, v, typ, pk, false)
	if gerr != nil {
		ae := apperr.As(gerr)
		if ae != nil && (ae.HTTPStatus == http.StatusForbidden || ae.Code == "OBJECT_NOT_FOUND") {
			// Check whether the object genuinely exists in storage; if so, visibility/markings denied Gate 1.
			if h.Service.rawObjectExists(ctx, compiled, ot, pk) {
				ferr := mediaRefDenied("caller lacks visibility to host object %s/%s", typ, pk)
				h.recordMediaRefDenied(r, c, typ, pk, propName, ferr)
				httpx.WriteError(w, r, ferr)
				return
			}
			httpx.WriteError(w, r, gerr)
			return
		}
		httpx.WriteError(w, r, gerr)
		return
	}
	if slices.Contains(objView.Redacted, propName) {
		ferr := mediaRefDenied("mediaReference property %s.%s is redacted for caller", typ, propName)
		h.recordMediaRefDenied(r, c, typ, pk, propName, ferr)
		httpx.WriteError(w, r, ferr)
		return
	}

	rawVal := objView.Properties[propName]
	if rawVal == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "MEDIA_REFERENCE_EMPTY", "property %s.%s on %s has no mediaReference value", typ, propName, pk))
		return
	}
	ref, canon, perr := objstore.ParseMediaReference(rawVal)
	if perr != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "INVALID_MEDIA_REFERENCE", "%v", perr))
		return
	}
	if ref.Erased {
		httpx.WriteError(w, r, apperr.New(http.StatusGone, "MEDIA_REFERENCE_ERASED", "referenced media document was tombstoned by compliance erasure"))
		return
	}

	// Gate 2: Verify target MediaSet & Document Compass space role and CBAC Markings.
	ms, mserr := h.Service.Media.GetMediaSet(ctx, ontName, ref.MediaSet)
	if mserr != nil {
		httpx.WriteError(w, r, mserr)
		return
	}
	if len(ms.Markings) > 0 && !authz.SatisfiesMarkings(c.Markings, ms.Markings) {
		ferr := mediaRefDenied("caller lacks required markings for mediaSet %q", ms.APIName)
		h.recordMediaRefDenied(r, c, typ, pk, propName, ferr)
		httpx.WriteError(w, r, ferr)
		return
	}
	if h.Service.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") {
		dec, cerr := h.Service.Compass.Evaluate(ctx, h.Service.compassSubject(c), compassguard.KindMediaSet, ontName, ms.ID, ms.APIName)
		if cerr != nil {
			httpx.WriteError(w, r, cerr)
			return
		}
		if !dec.Allowed {
			ferr := mediaRefDenied("caller is not permitted by Compass policy to access mediaSet %q", ms.APIName)
			h.recordMediaRefDenied(r, c, typ, pk, propName, ferr)
			httpx.WriteError(w, r, ferr)
			return
		}
	}

	doc, derr := h.Service.Media.GetDocumentUnchecked(ctx, ontName, ref.DocumentID)
	if derr != nil {
		httpx.WriteError(w, r, derr)
		return
	}
	if doc.MediaSetID != ms.ID {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q does not belong to mediaSet %q", ref.DocumentID, ms.APIName))
		return
	}
	docMarks := authz.UnionMarkings(ms.Markings, doc.Markings)
	if len(docMarks) > 0 && !authz.SatisfiesMarkings(c.Markings, docMarks) {
		ferr := mediaRefDenied("caller lacks required markings for media document %q", doc.ID)
		h.recordMediaRefDenied(r, c, typ, pk, propName, ferr)
		httpx.WriteError(w, r, ferr)
		return
	}

	wantMeta := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("meta")), "true") ||
		strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "metadata")
	mode := "stream"
	if wantMeta {
		mode = "metadata"
	}

	// Mandatory fail-closed read audit (channel = "media_reference") before emitting any payload.
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:       "media_reference",
		Operation:     "MEDIA_REFERENCE_READ",
		ObjectType:    typ,
		ObjectPK:      pk,
		Sensitivity:   string(propDef.Sensitivity),
		Markings:      mergeStrings(objView.Markings, docMarks),
		ReturnedCount: 1,
		SamplePKs:     []string{pk},
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"property":   propName,
			"mediaSet":   ms.APIName,
			"documentId": doc.ID,
			"versionNum": doc.VersionNum,
			"mode":       mode,
		},
	}) {
		return
	}

	setVersion(w, ver)
	if wantMeta {
		chunks, _ := h.Service.Media.ListChunks(ctx, ontName, doc.ID, c.Markings)
		if chunks == nil {
			chunks = []media.ChunkRecord{}
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"objectType": typ,
			"pk":         pk,
			"property":   propName,
			"reference":  canon,
			"mediaSet":   ms,
			"document":   doc,
			"chunks":     chunks,
			"contentUrl": fmt.Sprintf("/api/v1/ontologies/%s/objects/%s/%s/media/%s", ontName, typ, pk, propName),
		})
		return
	}

	content, cerr := h.Service.Media.GetDocumentContent(ctx, ontName, doc.ID, c.Markings)
	if cerr != nil {
		httpx.WriteError(w, r, cerr)
		return
	}
	ct := content.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", content.Filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, content.Filename, doc.UpdatedAt, bytes.NewReader(content.Data))
}

func (s *Service) rawObjectExists(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, pk string) bool {
	if s == nil || ont == nil || ot == nil || pk == "" {
		return false
	}
	// Query storage directly without caller markings/RestrictedView restrictions to distinguish
	// truly nonexistent objects (404) from hidden objects (403 MEDIA_REFERENCE_ACCESS_DENIED).
	rawCtx := objstore.WithoutCallerMarkings(ctx)
	rawCtx = objstore.WithoutRestrictedViewCompiler(rawCtx)
	rawCtx = context.WithValue(rawCtx, virtualActorCtxKey{}, nil)
	ref := objstore.ObjectRef{Type: ot.APIName, PK: pk}
	st := s.storeForObjectType(rawCtx, ot)
	if st == nil {
		return false
	}
	objs, err := st.GetMany(rawCtx, ont, []objstore.ObjectRef{ref})
	if err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) && ae.HTTPStatus == http.StatusForbidden {
			return true
		}
		return false
	}
	o := objs[ref]
	return o != nil && !o.Deleted
}
