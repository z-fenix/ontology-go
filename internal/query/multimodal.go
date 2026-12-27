package query

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const aipMultimodalAuditChannel = "aip_multimodal"

// MultimodalResolveRequest configures governed inline multimodal block loading for AIP Logic and AgentType.
type MultimodalResolveRequest struct {
	MaxPages  int `json:"maxPages,omitempty"`  // 1..20 (default 20)
	MaxBlocks int `json:"maxBlocks,omitempty"` // 1..4 (default 4)
}

// MultimodalResolvedItem is one governed, base64-encoded image or PDF block (never an S3 presigned URL).
type MultimodalResolvedItem struct {
	SourceKind   string   `json:"sourceKind"` // mediaReference | attachment
	Property     string   `json:"property"`
	MediaSet     string   `json:"mediaSet,omitempty"`
	DocumentID   string   `json:"documentId,omitempty"`
	VersionNum   int      `json:"versionNum,omitempty"`
	AttachmentID string   `json:"attachmentId,omitempty"`
	Filename     string   `json:"filename"`
	MimeType     string   `json:"mimeType"`
	SizeBytes    int64    `json:"sizeBytes"`
	PageCount    int      `json:"pageCount,omitempty"`
	SHA256       string   `json:"sha256"`
	Markings     []string `json:"markings,omitempty"`
	DataBase64   string   `json:"dataBase64"`
}

// MultimodalResolveResponse returns governed inline multimodal media blocks for an object property.
type MultimodalResolveResponse struct {
	ObjectType      string                   `json:"objectType"`
	PK              string                   `json:"pk"`
	Property        string                   `json:"property"`
	OntologyVersion int64                    `json:"ontologyVersion"`
	Items           []MultimodalResolvedItem `json:"items"`
}

func (h *Handler) recordAIPMultimodalDenied(r *http.Request, c Caller, typ, pk, prop string, err error) {
	if h == nil || h.Service == nil || h.Service.ReadAudit == nil {
		return
	}
	evt := audit.ReadAuditEvent{
		OrgID:      c.OrgID,
		Ontology:   chi.URLParam(r, "ont"),
		Channel:    aipMultimodalAuditChannel,
		Operation:  "AIP_MULTIMODAL_READ",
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

func mediaInputTooLarge(format string, args ...any) *apperr.Error {
	return apperr.New(http.StatusRequestEntityTooLarge, "MEDIA_INPUT_TOO_LARGE", format, args...)
}

// resolveObjectMultimodal implements POST /api/v1/ontologies/{ont}/objects/{type}/{pk}/multimodal/{prop}.
// It serves the governed internal channel for AIP Logic mediaInputs and AgentType inspect_object_media:
//   - Zero S3 presigned URLs: reads bytes directly from storage and returns base64 inline blocks only.
//   - Dual-gate intersection auth: host object visibility + property redaction AND MediaSet/Document or Attachment markings & Compass.
//   - Hard quotas: max 4 blocks per call, max 10 MiB per file, PDF pageCount <= maxPages (1..20).
//   - Fail-closed tamper-evident audit.read_log(channel='aip_multimodal') written synchronously before returning bytes.
func (h *Handler) resolveObjectMultimodal(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req MultimodalResolveRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	maxPages := req.MaxPages
	if maxPages == 0 {
		maxPages = media.DefaultMultimodalPDFMaxPages
	}
	if maxPages < media.MinMultimodalPDFMaxPages || maxPages > media.MaxMultimodalPDFMaxPages {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_MAX_PAGES",
			"maxPages must be between %d and %d (got %d)", media.MinMultimodalPDFMaxPages, media.MaxMultimodalPDFMaxPages, req.MaxPages))
		return
	}
	maxBlocks := req.MaxBlocks
	if maxBlocks == 0 {
		maxBlocks = media.MaxMultimodalBlocksPerCall
	}
	if maxBlocks < 0 || maxBlocks > media.MaxMultimodalBlocksPerCall {
		httpx.WriteError(w, r, mediaInputTooLarge("requested maxBlocks %d exceeds limit %d", req.MaxBlocks, media.MaxMultimodalBlocksPerCall))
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
	if !spec.IsMultimodalPropertyType(propDef.Type) {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_MULTIMODAL_PROPERTY",
			"property %s.%s has type %s; expected mediaReference, array<mediaReference>, or attachment", typ, propName, propDef.Type))
		return
	}

	// Gate 1: Verify host object visibility (Tenant RLS + OpenFGA + RestrictedView + host Markings + Compass + Scenario)
	// and verify property is not redacted by clearance / visibleToRelation / property Markings.
	objView, ver, gerr := h.Service.GetWithOptions(ctx, c, v, typ, pk, false)
	if gerr != nil {
		ae := apperr.As(gerr)
		if ae != nil && (ae.HTTPStatus == http.StatusForbidden || ae.Code == "OBJECT_NOT_FOUND") {
			if h.Service.rawObjectExists(ctx, compiled, ot, pk) {
				ferr := mediaRefDenied("caller lacks visibility to host object %s/%s", typ, pk)
				h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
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
		ferr := mediaRefDenied("multimodal property %s.%s is redacted for caller", typ, propName)
		h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
		httpx.WriteError(w, r, ferr)
		return
	}

	rawVal := objView.Properties[propName]
	if rawVal == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "MEDIA_REFERENCE_EMPTY", "property %s.%s on %s has no media value", typ, propName, pk))
		return
	}

	var (
		items       []MultimodalResolvedItem
		allMarkings = append([]string(nil), objView.Markings...)
		auditItems  []map[string]any
	)

	if propDef.Type.Base == spec.TAttachment {
		attID, _ := rawVal.(string)
		attID = strings.TrimSpace(attID)
		if attID == "" {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "MEDIA_REFERENCE_EMPTY", "property %s.%s on %s has empty attachment id", typ, propName, pk))
			return
		}
		if h.Service.Attachments == nil || h.Service.Attachments.Store == nil || h.Service.Attachments.Blobs == nil {
			httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachments are not configured on this service"))
			return
		}
		rec, aerr := h.Service.Attachments.Store.Get(ctx, ontName, attID)
		if aerr != nil {
			httpx.WriteError(w, r, aerr)
			return
		}
		if rec == nil || rec.Status == attachment.StatusDeleted {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ATTACHMENT_NOT_FOUND", "attachment %q not found", attID))
			return
		}
		if rec.Status != attachment.StatusBound || rec.BoundObjectType != typ || rec.BoundObjectPK != pk || rec.BoundProperty != propName {
			ferr := mediaRefDenied("attachment %q is not bound to %s/%s.%s", attID, typ, pk, propName)
			h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
			httpx.WriteError(w, r, ferr)
			return
		}
		if len(rec.Markings) > 0 && !authz.SatisfiesMarkings(c.Markings, rec.Markings) {
			ferr := mediaRefDenied("caller lacks required markings for attachment %q", attID)
			h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
			httpx.WriteError(w, r, ferr)
			return
		}
		if rec.SizeBytes > media.MaxMultimodalFileBytes {
			httpx.WriteError(w, r, mediaInputTooLarge("attachment %q size %d bytes exceeds limit %d bytes", rec.Filename, rec.SizeBytes, media.MaxMultimodalFileBytes))
			return
		}
		rawBytes, berr := h.Service.Attachments.Blobs.GetObject(ctx, rec.S3Key, media.MaxMultimodalFileBytes+1)
		if berr != nil {
			httpx.WriteError(w, r, apperr.New(http.StatusBadGateway, "ATTACHMENT_READ_FAILED", "read attachment %q bytes: %v", attID, berr))
			return
		}
		if int64(len(rawBytes)) > media.MaxMultimodalFileBytes {
			httpx.WriteError(w, r, mediaInputTooLarge("attachment %q size %d bytes exceeds limit %d bytes", rec.Filename, len(rawBytes), media.MaxMultimodalFileBytes))
			return
		}
		item, ierr := buildMultimodalItem("attachment", propName, "", "", 0, rec.AttachmentID, rec.Filename, rec.ContentType, rawBytes, rec.Markings, maxPages)
		if ierr != nil {
			httpx.WriteError(w, r, ierr)
			return
		}
		items = append(items, item)
		allMarkings = mergeStrings(allMarkings, rec.Markings)
		auditItems = append(auditItems, map[string]any{
			"sourceKind":   "attachment",
			"attachmentId": rec.AttachmentID,
			"filename":     item.Filename,
			"mimeType":     item.MimeType,
			"sizeBytes":    item.SizeBytes,
			"pageCount":    item.PageCount,
		})
	} else {
		if !h.requireMedia(w, r) {
			return
		}
		var rawRefs []any
		if propDef.Type.Base == spec.TArray {
			switch arr := rawVal.(type) {
			case []any:
				rawRefs = arr
			case []map[string]any:
				for _, x := range arr {
					rawRefs = append(rawRefs, x)
				}
			case []string:
				for _, x := range arr {
					rawRefs = append(rawRefs, x)
				}
			default:
				httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "INVALID_MEDIA_REFERENCE", "property %s.%s must be an array of mediaReference values", typ, propName))
				return
			}
			if len(rawRefs) == 0 {
				httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "MEDIA_REFERENCE_EMPTY", "property %s.%s on %s has no mediaReference items", typ, propName, pk))
				return
			}
		} else {
			rawRefs = []any{rawVal}
		}
		if len(rawRefs) > maxBlocks {
			httpx.WriteError(w, r, mediaInputTooLarge("property %s.%s has %d media blocks, exceeding maximum %d per call", typ, propName, len(rawRefs), maxBlocks))
			return
		}

		for _, rv := range rawRefs {
			ref, _, perr := objstore.ParseMediaReference(rv)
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
				h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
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
					h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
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
				h.recordAIPMultimodalDenied(r, c, typ, pk, propName, ferr)
				httpx.WriteError(w, r, ferr)
				return
			}
			if doc.ByteSize > media.MaxMultimodalFileBytes {
				httpx.WriteError(w, r, mediaInputTooLarge("media document %q size %d bytes exceeds limit %d bytes", doc.Filename, doc.ByteSize, media.MaxMultimodalFileBytes))
				return
			}
			content, cerr := h.Service.Media.GetDocumentContent(ctx, ontName, doc.ID, c.Markings)
			if cerr != nil {
				httpx.WriteError(w, r, cerr)
				return
			}
			if int64(len(content.Data)) > media.MaxMultimodalFileBytes {
				httpx.WriteError(w, r, mediaInputTooLarge("media document %q size %d bytes exceeds limit %d bytes", doc.Filename, len(content.Data), media.MaxMultimodalFileBytes))
				return
			}
			fname := content.Filename
			if fname == "" {
				fname = doc.Filename
			}
			ct := content.ContentType
			if ct == "" {
				ct = doc.ContentType
			}
			item, ierr := buildMultimodalItem("mediaReference", propName, ms.APIName, doc.ID, doc.VersionNum, "", fname, ct, content.Data, docMarks, maxPages)
			if ierr != nil {
				httpx.WriteError(w, r, ierr)
				return
			}
			items = append(items, item)
			allMarkings = mergeStrings(allMarkings, docMarks)
			auditItems = append(auditItems, map[string]any{
				"sourceKind": "mediaReference",
				"mediaSet":   ms.APIName,
				"documentId": doc.ID,
				"versionNum": doc.VersionNum,
				"filename":   item.Filename,
				"mimeType":   item.MimeType,
				"sizeBytes":  item.SizeBytes,
				"pageCount":  item.PageCount,
			})
		}
	}

	// Mandatory fail-closed read audit (channel = "aip_multimodal") BEFORE emitting base64 media bytes.
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:       aipMultimodalAuditChannel,
		Operation:     "AIP_MULTIMODAL_READ",
		ObjectType:    typ,
		ObjectPK:      pk,
		Sensitivity:   string(propDef.Sensitivity),
		Markings:      allMarkings,
		ReturnedCount: len(items),
		SamplePKs:     []string{pk},
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"property": propName,
			"maxPages": maxPages,
			"items":    auditItems,
		},
	}) {
		return
	}

	setVersion(w, ver)
	httpx.WriteJSON(w, http.StatusOK, MultimodalResolveResponse{
		ObjectType:      typ,
		PK:              pk,
		Property:        propName,
		OntologyVersion: ver,
		Items:           items,
	})
}

func buildMultimodalItem(
	sourceKind, propName, mediaSet, docID string,
	versionNum int,
	attID, filename, rawMIME string,
	data []byte,
	markings []string,
	maxPages int,
) (MultimodalResolvedItem, error) {
	if int64(len(data)) > media.MaxMultimodalFileBytes {
		return MultimodalResolvedItem{}, mediaInputTooLarge("media file %q size %d bytes exceeds limit %d bytes", filename, len(data), media.MaxMultimodalFileBytes)
	}
	normMIME, ok := media.NormalizeMultimodalMIME(rawMIME, filename, data)
	if !ok {
		return MultimodalResolvedItem{}, apperr.New(http.StatusUnprocessableEntity, "UNSUPPORTED_MULTIMODAL_MIME",
			"file %q (%q) is not a supported multimodal format (supported: image/png, image/jpeg, image/webp, image/gif, application/pdf)", filename, rawMIME)
	}
	pageCount := 0
	if normMIME == "application/pdf" {
		pages, err := media.InspectPDFPages(data)
		if err != nil {
			return MultimodalResolvedItem{}, apperr.New(http.StatusUnprocessableEntity, "INVALID_PDF_DOCUMENT", "inspect PDF pages for %q: %v", filename, err)
		}
		if pages > maxPages {
			return MultimodalResolvedItem{}, mediaInputTooLarge("PDF document %q has %d pages, exceeding maxPages limit %d", filename, pages, maxPages)
		}
		pageCount = pages
	}
	sum := sha256.Sum256(data)
	return MultimodalResolvedItem{
		SourceKind:   sourceKind,
		Property:     propName,
		MediaSet:     mediaSet,
		DocumentID:   docID,
		VersionNum:   versionNum,
		AttachmentID: attID,
		Filename:     filename,
		MimeType:     normMIME,
		SizeBytes:    int64(len(data)),
		PageCount:    pageCount,
		SHA256:       hex.EncodeToString(sum[:]),
		Markings:     append([]string(nil), markings...),
		DataBase64:   base64.StdEncoding.EncodeToString(data),
	}, nil
}
