package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/tenant"
)

// ObjectEraser executes physical object erasure and manages anti-resync tombstones.
type ObjectEraser interface {
	EraseObject(ctx context.Context, actor Actor, ontology, objectType, pk, justification string, suppressResync bool) (*audit.ErasureReceipt, error)
	ListTombstones(ctx context.Context, ontology, objectType string, limit int) ([]objstore.ErasedTombstone, error)
	ClearTombstone(ctx context.Context, ontology, objectType, pk string) error
}

// PGObjectEraser orchestrates full physical erasure across PostgreSQL, S3, OpenSearch, OpenFGA,
// Checkpoints (HTTP 428), and immutable iam.erasure_receipt.
type PGObjectEraser struct {
	Pool        *pgxpool.Pool
	Ontologies  OntologySource
	Store       *objstore.Store
	Attachments *attachment.Manager
	OpenSearch  *search.Client
	Authz       authz.Authorizer
}

// EraseObject enforces the DATA_ERASURE Checkpoint gate, deletes all physical footprints across
// PG/S3/OpenSearch/OpenFGA, writes the anti-resync tombstone, and persists an immutable receipt.
func (e *PGObjectEraser) EraseObject(
	ctx context.Context,
	actor Actor,
	ontology, objectType, pk, justification string,
	suppressResync bool,
) (*audit.ErasureReceipt, error) {
	if e == nil || e.Pool == nil || e.Store == nil || e.Ontologies == nil {
		return nil, apperr.New(http.StatusNotImplemented, "ERASURE_UNAVAILABLE", "physical data erasure is not configured")
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)

	// 1. Enforce DATA_ERASURE Checkpoint justification policy (>= 12 chars minimum floor).
	minLen, matchedPolicyID := audit.DataErasurePolicyRequirement(ctx, e.Pool, orgID)
	trimmedJust := strings.TrimSpace(justification)
	if len([]rune(trimmedJust)) < minLen {
		return nil, apperr.New(http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED",
			"mandatory compliance justification (X-Justification) must be at least %d characters for DATA_ERASURE", minLen)
	}

	// 2. Resolve active ontology and verify object type exists.
	ont, err := e.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "active ontology unavailable: %v", err)
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "object type %q not found in ontology %q", objectType, ont.APIName)
	}

	// 3. Record hash-chained Checkpoint event before mutating data.
	receiptID := "ers_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if err := audit.AppendDataErasureCheckpoint(
		ctx, e.Pool, orgID, matchedPolicyID, actor.ID, actor.Roles,
		objectType, pk, "physical_erase", trimmedJust,
		map[string]any{"ontology": ont.APIName, "suppressResync": suppressResync, "receiptId": receiptID},
	); err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "CHECKPOINT_RECORD_FAILED", "failed to record DATA_ERASURE checkpoint: %v", err)
	}

	// 4. Transactional PostgreSQL erasure + payload scrubbing + anti-resync tombstone.
	pgRes, err := e.Store.EraseObject(ctx, e.Pool, ont, objectType, pk, objstore.ErasureOptions{
		ReceiptID:      receiptID,
		Actor:          actor.ID,
		SuppressResync: suppressResync,
	})
	if err != nil {
		if errors.Is(err, objstore.ErrUnknownType) {
			return nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "%v", err)
		}
		if errors.Is(err, objstore.ErrUnsupported) {
			return nil, apperr.BadRequest("ERASURE_UNSUPPORTED", "%v", err)
		}
		return nil, apperr.New(http.StatusInternalServerError, "ERASURE_FAILED", "%v", err)
	}

	// 5. Purge bound S3 blobs.
	s3Deleted := 0
	var s3Warnings []string
	if e.Attachments != nil && e.Attachments.Blobs != nil {
		for _, key := range pgRes.AttachmentS3Keys {
			if derr := e.Attachments.Blobs.DeleteObject(ctx, key); derr != nil {
				slog.WarnContext(ctx, "erasure: failed to delete S3 attachment blob", "key", key, "err", derr)
				s3Warnings = append(s3Warnings, key)
			} else {
				s3Deleted++
			}
		}
	}

	// 6. Purge OpenSearch document if OpenSearch is configured.
	openSearchDeleted := false
	if e.OpenSearch != nil {
		idx := search.IndexName(orgID, ont.APIName, objectType)
		if _, berr := e.OpenSearch.Bulk(ctx, []search.BulkOp{{Index: idx, ID: pk, Delete: true}}); berr != nil {
			slog.WarnContext(ctx, "erasure: OpenSearch doc purge warning", "index", idx, "pk", pk, "err", berr)
		} else {
			openSearchDeleted = true
		}
	}

	// 7. Purge OpenFGA tuples targeting this object if OpenFGA is configured.
	fgaTuplesDeleted := 0
	if ot.Authz != nil {
		if fga, ok := e.Authz.(*authz.OpenFGA); ok && fga != nil {
			targetObj := authz.ObjectName(ctx, ot.Authz.FGAType, pk)
			storeID := fga.StoreOf(ont.APIName)
			var toDelete []authz.Tuple
			if eerr := fga.EachTuple(ctx, storeID, func(tp authz.Tuple) {
				if tp.Object == targetObj {
					toDelete = append(toDelete, tp)
				}
			}); eerr == nil && len(toDelete) > 0 {
				if werr := fga.WriteTuples(ctx, nil, toDelete); werr == nil {
					fgaTuplesDeleted = len(toDelete)
				} else {
					slog.WarnContext(ctx, "erasure: OpenFGA tuple delete warning", "object", targetObj, "err", werr)
				}
			}
		}
	}

	// 8. Record immutable ErasureReceipt with deterministic SHA-256 digest.
	summary := map[string]any{
		"objectsDeleted":          pgRes.ObjectsDeleted,
		"linksDeleted":            pgRes.LinksDeleted,
		"snapshotsDeleted":        pgRes.SnapshotsDeleted,
		"overlaysDeleted":         pgRes.OverlaysDeleted,
		"editsScrubbed":           pgRes.EditsScrubbed,
		"mergeRecordsScrubbed":    pgRes.MergeRecordsScrubbed,
		"outboxScrubbed":          pgRes.OutboxScrubbed,
		"attachmentsDeleted":      pgRes.AttachmentsDeleted,
		"s3BlobsDeleted":          s3Deleted,
		"mediaDocsDeleted":        pgRes.MediaDocsDeleted,
		"embeddingsDeleted":       pgRes.EmbeddingsDeleted,
		"domainMemoriesDeleted":   pgRes.DomainMemoriesDeleted,
		"episodicMemoriesDeleted": pgRes.EpisodicMemoriesDeleted,
		"commentsDeleted":         pgRes.CommentsDeleted,
		"openSearchDeleted":       openSearchDeleted,
		"fgaTuplesDeleted":        fgaTuplesDeleted,
		"tombstoneWritten":        pgRes.TombstoneWritten,
	}
	if len(s3Warnings) > 0 {
		summary["s3DeleteWarnings"] = s3Warnings
	}
	receipt, err := audit.InsertErasureReceipt(ctx, e.Pool, audit.ErasureReceipt{
		ID:             receiptID,
		OrgID:          orgID,
		TargetKind:     "OBJECT",
		Ontology:       ont.APIName,
		ObjectType:     objectType,
		TargetID:       pk,
		Actor:          actor.ID,
		Justification:  trimmedJust,
		SuppressResync: suppressResync,
		Summary:        summary,
		RecordedAt:     time.Now().UTC(),
	})
	if err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "RECEIPT_RECORD_FAILED", "erasure completed but failed to record receipt: %v", err)
	}
	return receipt, nil
}

func (e *PGObjectEraser) ListTombstones(ctx context.Context, ontology, objectType string, limit int) ([]objstore.ErasedTombstone, error) {
	if e == nil || e.Pool == nil {
		return []objstore.ErasedTombstone{}, nil
	}
	return objstore.ListErasedTombstones(ctx, e.Pool, ontology, objectType, limit)
}

func (e *PGObjectEraser) ClearTombstone(ctx context.Context, ontology, objectType, pk string) error {
	if e == nil || e.Pool == nil {
		return apperr.New(http.StatusNotImplemented, "ERASURE_UNAVAILABLE", "physical data erasure is not configured")
	}
	if err := objstore.ClearErasedTombstone(ctx, e.Pool, ontology, objectType, pk); err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return apperr.New(http.StatusNotFound, "TOMBSTONE_NOT_FOUND", "erasure tombstone %s/%s not found", objectType, pk)
		}
		return err
	}
	return nil
}

func (h *Handler) canErase(a Actor) bool {
	adminTokens := []string{"sys_admin", "org_admin", "platform_admin"}
	for _, role := range a.Roles {
		if slices.Contains(adminTokens, role) {
			return true
		}
	}
	for _, g := range a.Groups {
		if slices.Contains(adminTokens, g) {
			return true
		}
	}
	return false
}

func (h *Handler) eraseObject(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if !h.canErase(actor) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "ERASURE_FORBIDDEN", "platform or organization administrator privileges are required for physical data erasure"))
		return
	}
	if h.Eraser == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ERASURE_UNAVAILABLE", "physical data erasure is not configured"))
		return
	}
	var body struct {
		Justification  string `json:"justification"`
		SuppressResync *bool  `json:"suppressResync"`
	}
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "cannot read body: %v", err))
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "invalid JSON: %v", err))
				return
			}
		}
	}
	just := strings.TrimSpace(body.Justification)
	if just == "" {
		just = strings.TrimSpace(r.Header.Get(audit.HeaderJustification))
	}
	suppressResync := true
	if body.SuppressResync != nil {
		suppressResync = *body.SuppressResync
	}
	receipt, err := h.Eraser.EraseObject(
		r.Context(), actor, h.requestOntology(r), chi.URLParam(r, "type"), chi.URLParam(r, "pk"), just, suppressResync,
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, receipt)
}

func (h *Handler) listErasureTombstones(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if !h.canErase(actor) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "ERASURE_FORBIDDEN", "administrator privileges are required to list erasure tombstones"))
		return
	}
	if h.Eraser == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"tombstones": []objstore.ErasedTombstone{}})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	objType := strings.TrimSpace(r.URL.Query().Get("objectType"))
	list, err := h.Eraser.ListTombstones(r.Context(), h.requestOntology(r), objType, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"tombstones": list})
}

func (h *Handler) clearErasureTombstone(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if !h.canErase(actor) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "ERASURE_FORBIDDEN", "administrator privileges are required to clear erasure tombstones"))
		return
	}
	if h.Eraser == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ERASURE_UNAVAILABLE", "physical data erasure is not configured"))
		return
	}
	typ, pk := chi.URLParam(r, "type"), chi.URLParam(r, "pk")
	if err := h.Eraser.ClearTombstone(r.Context(), h.requestOntology(r), typ, pk); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cleared": fmt.Sprintf("%s/%s", typ, pk)})
}
