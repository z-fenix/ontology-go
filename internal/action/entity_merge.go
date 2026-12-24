package action

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const maxMergeSources = 20

// MergeObjectsRequest requests an atomic governed master-data entity merge.
type MergeObjectsRequest struct {
	TargetPK         string         `json:"targetPk"`
	SourcePKs        []string       `json:"sourcePks"`
	FieldResolutions map[string]any `json:"fieldResolutions,omitempty"`
	Reason           string         `json:"reason"`
}

// UnmergeObjectsRequest reverses an active entity merge with optimistic locking.
type UnmergeObjectsRequest struct {
	Reason string `json:"reason,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

// EntityMerger executes governed master-data merge, ledger listing, and optimistic-locked unmerge.
type EntityMerger interface {
	ListMerges(ctx context.Context, actor Actor, ontology, objectType, status string, limit int) ([]objstore.MergeLedgerRecord, error)
	MergeObjects(ctx context.Context, actor Actor, ontology, objectType string, req MergeObjectsRequest) (*objstore.MergeLedgerRecord, error)
	UnmergeObjects(ctx context.Context, actor Actor, ontology, mergeID string, req UnmergeObjectsRequest) (*objstore.MergeLedgerRecord, error)
}

// PGEntityMerger implements EntityMerger on PostgreSQL 19 with OpenFGA, RestrictedView, WritePolicy, and Markings enforcement.
type PGEntityMerger struct {
	Pool        *pgxpool.Pool
	Ontologies  OntologySource
	Store       *objstore.Store
	Authz       authz.Authorizer
	AuditGroups []string
}

func (m *PGEntityMerger) isAdmin(a Actor) bool {
	for _, r := range a.Roles {
		if r == "sys_admin" || r == "platform_admin" || r == "org_admin" {
			return true
		}
	}
	for _, g := range a.Groups {
		if g == "sys_admin" || g == "platform_admin" || slices.Contains(m.AuditGroups, g) {
			return true
		}
	}
	return false
}

func (m *PGEntityMerger) actorContext(a Actor) authz.ActorContext {
	id := a.ID
	if a.OnBehalfOf != "" {
		id = a.OnBehalfOf
	}
	return authz.ActorContext{
		ID:         id,
		OrgID:      a.OrgID,
		Email:      a.Email,
		Department: a.Department,
		Groups:     a.Groups,
		Roles:      a.Roles,
		Attributes: a.Attributes,
	}
}

func (m *PGEntityMerger) checkCanAccessObject(ctx context.Context, a Actor, ot *spec.ObjectType, o *objstore.Object) error {
	if !authz.ObjectTypePermittedByMarkings(ot, a.Markings) || !authz.SatisfiesMarkings(a.Markings, o.Markings) {
		return apperr.New(http.StatusForbidden, "MISSING_MARKING", "caller lacks required CBAC markings for %s/%s", ot.APIName, o.Ref.PK)
	}
	if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
		ok, _, _, err := authz.MatchRestrictedView(ot, m.actorContext(a), o.Props)
		if err != nil {
			return apperr.New(http.StatusInternalServerError, "RESTRICTED_VIEW_ERROR", "%v", err)
		}
		if !ok {
			return apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "object %s/%s not found", ot.APIName, o.Ref.PK)
		}
	}
	if ot.Authz != nil && m.Authz != nil {
		person := a.ID
		if a.Kind == ActorAgent {
			person = a.OnBehalfOf
		}
		if person == "" {
			return apperr.New(http.StatusForbidden, "FORBIDDEN", "agent without on-behalf-of user cannot merge protected objects")
		}
		ok, err := m.Authz.Check(ctx, "user:"+person, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, o.Ref.PK))
		if err != nil {
			return apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed: %v", err)
		}
		if !ok {
			return apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "object %s/%s not found", ot.APIName, o.Ref.PK)
		}
	}
	return nil
}

// ListMerges lists entity merge ledger entries in the caller's tenant.
func (m *PGEntityMerger) ListMerges(ctx context.Context, actor Actor, ontology, objectType, status string, limit int) ([]objstore.MergeLedgerRecord, error) {
	if m == nil || m.Pool == nil {
		return nil, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured")
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	var out []objstore.MergeLedgerRecord
	err := tenant.WithReadTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var lerr error
		out, lerr = objstore.ListMergeLedger(ctx, tx, ontology, objectType, status, limit)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	if !m.isAdmin(actor) {
		filtered := make([]objstore.MergeLedgerRecord, 0, len(out))
		for _, rec := range out {
			if rec.Actor == actor.ID {
				filtered = append(filtered, rec)
			}
		}
		out = filtered
	}
	return out, nil
}

// MergeObjects atomically merges duplicate source objects into targetPk with full governance checks.
func (m *PGEntityMerger) MergeObjects(ctx context.Context, actor Actor, ontology, objectType string, req MergeObjectsRequest) (*objstore.MergeLedgerRecord, error) {
	if m == nil || m.Pool == nil || m.Store == nil || m.Ontologies == nil {
		return nil, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured")
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)

	req.TargetPK = strings.TrimSpace(req.TargetPK)
	if req.TargetPK == "" {
		return nil, apperr.BadRequest("INVALID_MERGE", "targetPk is required")
	}
	if len(req.SourcePKs) == 0 {
		return nil, apperr.BadRequest("INVALID_MERGE", "at least one sourcePk is required")
	}
	if len(req.SourcePKs) > maxMergeSources {
		return nil, apperr.BadRequest("INVALID_MERGE", "at most %d source objects may be merged at once", maxMergeSources)
	}
	if len([]rune(strings.TrimSpace(req.Reason))) < 4 {
		return nil, apperr.BadRequest("MERGE_REASON_REQUIRED", "merge reason must be at least 4 characters")
	}

	ont, err := m.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "active ontology unavailable: %v", err)
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "object type %q not found", objectType)
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED", "object type %q does not have entityResolution enabled", objectType)
	}

	// Pre-check object visibility, CBAC markings, RestrictedView, and WritePolicy.
	refs := make([]objstore.ObjectRef, 0, 1+len(req.SourcePKs))
	refs = append(refs, objstore.ObjectRef{Type: objectType, PK: req.TargetPK})
	for _, spk := range req.SourcePKs {
		if spk = strings.TrimSpace(spk); spk != "" {
			refs = append(refs, objstore.ObjectRef{Type: objectType, PK: spk})
		}
	}
	found, err := m.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	targetObj := found[objstore.ObjectRef{Type: objectType, PK: req.TargetPK}]
	if targetObj == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "target object %s/%s not found", objectType, req.TargetPK)
	}
	if err := m.checkCanAccessObject(ctx, actor, ot, targetObj); err != nil {
		return nil, err
	}
	mergedTargetProps := make(map[string]any, len(targetObj.Props)+len(req.FieldResolutions))
	for k, v := range targetObj.Props {
		mergedTargetProps[k] = v
	}
	for k, v := range req.FieldResolutions {
		mergedTargetProps[k] = v
	}
	if ot.WritePolicy != nil {
		allowed, _, failedExpr, werr := authz.MatchWritePolicy(ot, "MODIFY", m.actorContext(actor), mergedTargetProps)
		if werr != nil {
			return nil, apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "%v", werr)
		}
		if !allowed {
			return nil, apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED", "write policy denied merge target update: %s", failedExpr)
		}
	}
	for _, raw := range req.SourcePKs {
		spk := strings.TrimSpace(raw)
		if spk == "" {
			continue
		}
		so := found[objstore.ObjectRef{Type: objectType, PK: spk}]
		if so == nil {
			return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "source object %s/%s not found", objectType, spk)
		}
		if err := m.checkCanAccessObject(ctx, actor, ot, so); err != nil {
			return nil, err
		}
		if ot.WritePolicy != nil {
			allowed, _, failedExpr, werr := authz.MatchWritePolicy(ot, "DELETE", m.actorContext(actor), so.Props)
			if werr != nil {
				return nil, apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "%v", werr)
			}
			if !allowed {
				return nil, apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED", "write policy denied merging source %s/%s: %s", objectType, spk, failedExpr)
			}
		}
	}

	var rec *objstore.MergeLedgerRecord
	err = tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var merr error
		rec, merr = objstore.ExecuteEntityMergeTx(ctx, tx, m.Store, ont, objstore.EntityMergeTxInput{
			ObjectType:       objectType,
			TargetPK:         req.TargetPK,
			SourcePKs:        req.SourcePKs,
			FieldResolutions: req.FieldResolutions,
			Actor:            actor.ID,
			Reason:           req.Reason,
		})
		return merr
	})
	if err != nil {
		return nil, mapMergeErr(err)
	}
	return rec, nil
}

// UnmergeObjects atomically reverses an ACTIVE merge ledger record with optimistic version conflict checking.
func (m *PGEntityMerger) UnmergeObjects(ctx context.Context, actor Actor, ontology, mergeID string, req UnmergeObjectsRequest) (*objstore.MergeLedgerRecord, error) {
	if m == nil || m.Pool == nil || m.Store == nil || m.Ontologies == nil {
		return nil, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured")
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	if req.Force && !m.isAdmin(actor) {
		return nil, apperr.New(http.StatusForbidden, "FORCE_UNMERGE_FORBIDDEN", "only administrators may force unmerge after concurrent edits")
	}

	ont, err := m.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "active ontology unavailable: %v", err)
	}

	var rec *objstore.MergeLedgerRecord
	err = tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var uerr error
		rec, uerr = objstore.ExecuteEntityUnmergeTx(ctx, tx, m.Store, ont, objstore.EntityUnmergeTxInput{
			MergeID: strings.TrimSpace(mergeID),
			Actor:   actor.ID,
			Reason:  req.Reason,
			Force:   req.Force,
		})
		return uerr
	})
	if err != nil {
		return nil, mapMergeErr(err)
	}
	return rec, nil
}

func mapMergeErr(err error) error {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae
	}
	var uc *objstore.UnmergeConflictError
	if errors.As(err, &uc) {
		return apperr.New(http.StatusConflict, "UNMERGE_CONFLICT", "%v", uc).WithDetails(map[string]any{
			"targetPk":        uc.TargetPK,
			"expectedVersion": uc.ExpectedVersion,
			"currentVersion":  uc.CurrentVersion,
		})
	}
	switch {
	case errors.Is(err, objstore.ErrNotFound):
		return apperr.New(http.StatusNotFound, "MERGE_NOT_FOUND", "%v", err)
	case errors.Is(err, objstore.ErrAlreadyUnmerged):
		return apperr.New(http.StatusConflict, "MERGE_ALREADY_UNMERGED", "%v", err)
	case errors.Is(err, objstore.ErrObjectPhysicallyErased):
		return apperr.New(http.StatusConflict, "OBJECT_PHYSICALLY_ERASED", "%v", err)
	case errors.Is(err, objstore.ErrMergeConflict):
		return apperr.New(http.StatusConflict, "MERGE_CONFLICT", "%v", err)
	case errors.Is(err, objstore.ErrInvalidEdit):
		return apperr.BadRequest("INVALID_MERGE", "%v", err)
	case errors.Is(err, objstore.ErrStale):
		return apperr.New(http.StatusConflict, "STALE_OBJECT", "%v", err)
	}
	return err
}

func (h *Handler) listMerges(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.Merger == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured"))
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.Merger.ListMerges(r.Context(), actor, h.requestOntology(r), r.URL.Query().Get("objectType"), r.URL.Query().Get("status"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"merges": items})
}

func (h *Handler) mergeObjects(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.Merger == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured"))
		return
	}
	var req MergeObjectsRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Merger.MergeObjects(r.Context(), actor, h.requestOntology(r), chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) unmergeObjects(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.Merger == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured"))
		return
	}
	var req UnmergeObjectsRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	rec, err := h.Merger.UnmergeObjects(r.Context(), actor, h.requestOntology(r), chi.URLParam(r, "mergeId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}
