package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// UndoRequest requests reverting a previously committed action run.
type UndoRequest struct {
	ActionRID     string
	Reason        string
	Force         bool // admin-only: bypass optimistic version conflict check
	SkipWriteback bool // admin-only: skip external writeback compensation and revert local DB only
	Actor         Actor
	IsAdmin       bool
}

// UndoConflict identifies one touched object whose live state diverged after the original run committed.
type UndoConflict struct {
	ObjectType      string `json:"objectType"`
	PK              string `json:"pk"`
	ExpectedVersion int64  `json:"expectedVersion"`
	CurrentVersion  int64  `json:"currentVersion"`
	CurrentDeleted  bool   `json:"currentDeleted"`
	Reason          string `json:"reason"`
}

// UndoResult is returned by POST /api/v1/ontologies/{ont}/actionRuns/{rid}/undo.
type UndoResult struct {
	UndoActionRID         string      `json:"undoActionRid"`
	RevertedActionRID     string      `json:"revertedActionRid"`
	Status                string      `json:"status"`
	OntologyVersion       int64       `json:"ontologyVersion"`
	Edits                 EditSummary `json:"edits"`
	ConsistencyToken      string      `json:"consistencyToken,omitempty"`
	CompensatedWritebacks []string    `json:"compensatedWritebacks,omitempty"`
	Notices               []string    `json:"notices,omitempty"`
}

type planLoader interface {
	LoadPlan(ctx context.Context, actionRID string) (*Plan, error)
}

// Undo reverts a committed action run in reverse edit order inside a single atomic transaction,
// enforcing strict optimistic concurrency (409 UNDO_CONFLICT) and writeback compensation rules.
func (e *Engine) Undo(ctx context.Context, audit AuditStore, req UndoRequest) (*UndoResult, error) {
	ctx = e.withBranchMain(actorCtx(ctx, req.Actor))
	if branch := tenant.BranchFrom(ctx); branch != tenant.DefaultBranch {
		return nil, apperr.Conflict("UNDO_BRANCH_FORBIDDEN",
			"action undo can only run on main production branch (current branch: %q)", branch)
	}
	if req.Actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	if req.ActionRID == "" {
		return nil, apperr.BadRequest("INVALID_ACTION_RID", "actionRid is required")
	}
	if (req.Force || req.SkipWriteback) && !req.IsAdmin {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"force and skipWriteback are only for scenario approvers and platform administrators")
	}
	if audit == nil {
		return nil, apperr.New(http.StatusNotImplemented, "AUDIT_UNAVAILABLE", "audit store is required for action undo")
	}

	origRun, err := e.Committer.GetRun(ctx, req.ActionRID)
	if err != nil {
		return nil, err
	}
	ont, err := e.resolveOntology(ctx, nil)
	if err != nil {
		return nil, err
	}
	user, hasUser := permissionsOf(req.Actor)
	canSee := req.IsAdmin || (hasUser && origRun != nil && (origRun.ActorID == user || origRun.OnBehalfOf == user))
	if origRun == nil || (origRun.Ontology != "" && origRun.Ontology != ont.APIName) || !canSee {
		return nil, apperr.New(http.StatusNotFound, "ACTION_RUN_NOT_FOUND", "action run not found")
	}
	if origRun.Status == StatusUndone || origRun.UndoneByRID != "" {
		return nil, apperr.Conflict("ALREADY_UNDONE", "action run %s has already been undone by %s", origRun.ActionRID, origRun.UndoneByRID).
			WithDetails(map[string]any{"actionRid": origRun.ActionRID, "undoneByRid": origRun.UndoneByRID})
	}
	if origRun.Status != StatusCommitted {
		return nil, apperr.Conflict("ACTION_RUN_NOT_COMMITTED", "only COMMITTED runs can be undone (current status: %s)", origRun.Status)
	}
	if at, ok := ont.ActionTypes[origRun.ActionType]; ok && !at.IsUndoable() {
		return nil, apperr.Conflict("ACTION_NOT_UNDOABLE", "action type %q disables undo (undoable: false)", origRun.ActionType)
	}

	origEdits, err := audit.ListEdits(ctx, origRun.ActionRID)
	if err != nil {
		return nil, err
	}

	// Inspect side effects & writebacks recorded on the original run.
	var notices []string
	var undoWritebacks []PlannedEffect
	var compensatedNames []string
	hasSideEffect := false
	writebackNames := []string{}
	for _, se := range origRun.SideEffects {
		switch se.Mode {
		case ModeWriteback:
			writebackNames = append(writebackNames, se.Name)
		case ModeSideEffect:
			hasSideEffect = true
		}
	}
	if hasSideEffect {
		notices = append(notices, "original action triggered non-transactional SIDE_EFFECT webhooks/notifications that cannot be automatically recalled")
	}
	if len(writebackNames) > 0 {
		var origPlan *Plan
		if pl, ok := e.Committer.(planLoader); ok {
			origPlan, _ = pl.LoadPlan(ctx, origRun.ActionRID)
		}
		for _, wbName := range writebackNames {
			var compReq *PlannedEffect
			if origPlan != nil {
				if ef, reqObj, perr := origPlan.Effect(wbName, ModeCompensate); perr == nil && reqObj != nil {
					cp := *reqObj
					compReq = &PlannedEffect{
						Kind:    EffectWebhook,
						Name:    "undo:" + ef.Name,
						Mode:    ModeWriteback,
						Request: &cp,
					}
				}
			}
			if compReq == nil {
				if !req.SkipWriteback {
					return nil, apperr.Conflict("UNDO_WRITEBACK_UNSUPPORTED",
						"action run %s executed WRITEBACK webhook %q with no compensate definition; pass skipWriteback=true (admin only) to revert local ontology edits only",
						origRun.ActionRID, wbName).WithDetails(map[string]any{"webhook": wbName})
				}
				notices = append(notices, fmt.Sprintf("skipped external writeback compensation for webhook %q", wbName))
				continue
			}
			if req.SkipWriteback {
				notices = append(notices, fmt.Sprintf("skipped external writeback compensation for webhook %q by administrator override", wbName))
				continue
			}
			undoWritebacks = append(undoWritebacks, *compReq)
			compensatedNames = append(compensatedNames, wbName)
		}
	}

	if len(origEdits) == 0 && len(undoWritebacks) == 0 {
		return nil, apperr.Conflict("ACTION_RUN_NO_EDITS", "action run %s has no reversible edits or writebacks", origRun.ActionRID)
	}

	// Collect all touched object references and verify physical erasure tombstones.
	touchedSet := map[objstore.ObjectRef]bool{}
	var touchedRefs []objstore.ObjectRef
	addRef := func(r objstore.ObjectRef) {
		if r.Type == "" || r.PK == "" || touchedSet[r] {
			return
		}
		touchedSet[r] = true
		touchedRefs = append(touchedRefs, r)
	}
	for _, ed := range origEdits {
		addRef(objstore.ObjectRef{Type: ed.ObjectType, PK: ed.ObjectPK})
		if tgt := extractLinkTarget(ed.Changes); tgt.Type != "" && tgt.PK != "" {
			addRef(tgt)
		}
	}
	if pgc, ok := e.Committer.(*PGCommitter); ok && len(touchedRefs) > 0 {
		erased, eerr := findErasedTombstones(ctx, pgc, ont.APIName, touchedRefs)
		if eerr != nil {
			return nil, eerr
		}
		if len(erased) > 0 {
			return nil, apperr.Conflict("OBJECT_ERASED",
				"cannot undo action %s because object %s has been physically erased", origRun.ActionRID, erased[0]).
				WithDetails(map[string]any{"erasedObjects": erased})
		}
	}

	// Load current live and soft-deleted states for every touched object.
	liveObjs, err := e.loader(ctx).GetMany(ctx, ont, touchedRefs)
	if err != nil {
		return nil, err
	}
	deletedObjs := map[objstore.ObjectRef]*objstore.Object{}
	if dl, ok := e.Objects.(DeletedLoader); ok && len(touchedRefs) > 0 {
		deletedObjs, err = dl.GetDeleted(ctx, ont, touchedRefs)
		if err != nil {
			return nil, err
		}
	}

	// Enforce caller permissions on every touched object (admins bypass object-level ownership).
	if !req.IsAdmin {
		for _, ref := range touchedRefs {
			ot := ont.ObjectTypes[ref.Type]
			if ot == nil {
				continue
			}
			if !authz.ObjectTypePermittedByMarkings(ot, req.Actor.Markings) {
				return nil, apperr.New(http.StatusForbidden, "MARKING_REQUIRED",
					"missing required markings to undo edits on %s", ref)
			}
			cur := liveObjs[ref]
			if cur == nil {
				cur = deletedObjs[ref]
			}
			if cur != nil {
				if !authz.SatisfiesMarkings(req.Actor.Markings, cur.Markings) {
					return nil, apperr.New(http.StatusForbidden, "MARKING_REQUIRED",
						"missing required object markings to undo %s", ref)
				}
				if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
					if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, req.Actor.ActorContext(), cur.Props); rerr != nil || !rvOK {
						return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
							"not permitted by restricted view to undo %s", ref)
					}
				}
			}
			if ot.Authz != nil {
				allowed, aerr := e.allowed(ctx, req.Actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
				if aerr != nil {
					return nil, aerr
				}
				if !allowed {
					return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
						"not allowed to undo edits on %s", ref)
				}
			}
		}
	}

	// Determine the expected final version & deleted status of each object immediately after origRun.
	expectedFinalVersion := map[objstore.ObjectRef]int64{}
	expectedFinalDeleted := map[objstore.ObjectRef]bool{}
	for _, ed := range origEdits {
		ref := objstore.ObjectRef{Type: ed.ObjectType, PK: ed.ObjectPK}
		switch objstore.EditOp(ed.Op) {
		case objstore.OpCreate, objstore.OpModify:
			if ed.AfterVersion > 0 {
				expectedFinalVersion[ref] = ed.AfterVersion
			}
			expectedFinalDeleted[ref] = false
		case objstore.OpDelete:
			if ed.AfterVersion > 0 {
				expectedFinalVersion[ref] = ed.AfterVersion
			}
			expectedFinalDeleted[ref] = true
		case objstore.OpLink, objstore.OpUnlink:
			if ed.AfterVersion > 0 {
				if lt := ont.LinkTypes[ed.LinkType]; lt != nil && lt.ForeignKey != nil {
					holder := ref
					if lt.ForeignKey.On == lt.To.ObjectType && lt.From.ObjectType != lt.To.ObjectType {
						holder = extractLinkTarget(ed.Changes)
					}
					if holder.Type != "" && holder.PK != "" {
						expectedFinalVersion[holder] = ed.AfterVersion
						expectedFinalDeleted[holder] = false
					}
				}
			}
		}
	}

	// Strict optimistic conflict detection against concurrent modifications.
	var conflicts []UndoConflict
	for ref, expVer := range expectedFinalVersion {
		if expVer <= 0 {
			continue
		}
		expDel := expectedFinalDeleted[ref]
		cur := liveObjs[ref]
		if cur == nil {
			cur = deletedObjs[ref]
		}
		if cur == nil {
			conflicts = append(conflicts, UndoConflict{
				ObjectType: ref.Type, PK: ref.PK, ExpectedVersion: expVer,
				Reason: "object no longer exists in database",
			})
			continue
		}
		if cur.Version != expVer || cur.Deleted != expDel {
			reason := fmt.Sprintf("object version advanced from %d to %d", expVer, cur.Version)
			if cur.Deleted != expDel {
				reason = fmt.Sprintf("object deletion state changed (deleted=%v, version=%d)", cur.Deleted, cur.Version)
			}
			conflicts = append(conflicts, UndoConflict{
				ObjectType: ref.Type, PK: ref.PK, ExpectedVersion: expVer,
				CurrentVersion: cur.Version, CurrentDeleted: cur.Deleted, Reason: reason,
			})
		}
	}
	if len(conflicts) > 0 && !req.Force {
		return nil, apperr.Conflict("UNDO_CONFLICT",
			"cannot undo action %s: %d touched object(s) were modified after this run", origRun.ActionRID, len(conflicts)).
			WithDetails(map[string]any{"actionRid": origRun.ActionRID, "conflicts": conflicts})
	}

	// Build reverse edits in reverse chronological order.
	var revEdits []objstore.Edit
	beforeProps := map[objstore.ObjectRef]map[string]any{}
	beforeVers := map[objstore.ObjectRef]int64{}
	beforeMarks := map[objstore.ObjectRef][]string{}
	for _, ref := range touchedRefs {
		if cur := liveObjs[ref]; cur != nil {
			beforeProps[ref] = objectMap(cur)
			beforeVers[ref] = cur.Version
			if len(cur.Markings) > 0 {
				beforeMarks[ref] = append([]string(nil), cur.Markings...)
			}
		} else if del := deletedObjs[ref]; del != nil {
			beforeProps[ref] = objectMap(del)
			beforeVers[ref] = del.Version
			if len(del.Markings) > 0 {
				beforeMarks[ref] = append([]string(nil), del.Markings...)
			}
		}
	}

	for i := len(origEdits) - 1; i >= 0; i-- {
		ed := origEdits[i]
		ref := objstore.ObjectRef{Type: ed.ObjectType, PK: ed.ObjectPK}
		var expVer int64
		if !req.Force {
			expVer = expectedFinalVersion[ref]
		}
		switch objstore.EditOp(ed.Op) {
		case objstore.OpCreate:
			// If the original CREATE reused a previously soft-deleted row, deleting it restores deleted state.
			revEdits = append(revEdits, objstore.Edit{
				Op:              objstore.OpDelete,
				Ref:             ref,
				ExpectedVersion: expVer,
			})
		case objstore.OpDelete:
			ot := ont.ObjectTypes[ref.Type]
			if ot == nil {
				return nil, apperr.Conflict("UNDO_SCHEMA_INCOMPATIBLE", "object type %q no longer exists in active ontology", ref.Type)
			}
			restored, cerr := coerceStoredProps(ot, ed.Before)
			if cerr != nil {
				return nil, apperr.Conflict("UNDO_SCHEMA_INCOMPATIBLE", "cannot restore %s: %v", ref, cerr)
			}
			revEdits = append(revEdits, objstore.Edit{
				Op:              objstore.OpCreate,
				Ref:             ref,
				Changes:         restored,
				Markings:        ed.BeforeMarkings,
				SetMarkings:     len(ed.BeforeMarkings) > 0,
				Restore:         true,
				ExpectedVersion: expVer,
			})
		case objstore.OpModify:
			ot := ont.ObjectTypes[ref.Type]
			if ot == nil {
				return nil, apperr.Conflict("UNDO_SCHEMA_INCOMPATIBLE", "object type %q no longer exists in active ontology", ref.Type)
			}
			revChanges := make(map[string]any, len(ed.Changes))
			for k := range ed.Changes {
				if k == ot.PrimaryKey {
					continue
				}
				p := ot.Properties[k]
				if p == nil || p.IsDerived() {
					continue
				}
				val, ok := ed.Before[k]
				if !ok || val == nil {
					revChanges[k] = nil
					continue
				}
				cv, cerr := coerceStoredProp(p, val)
				if cerr != nil {
					return nil, apperr.Conflict("UNDO_SCHEMA_INCOMPATIBLE", "cannot restore %s.%s: %v", ref, k, cerr)
				}
				revChanges[k] = cv
			}
			marksChanged := !slices.Equal(ed.BeforeMarkings, ed.AfterMarkings)
			if len(revChanges) == 0 && !marksChanged {
				continue
			}
			revEdits = append(revEdits, objstore.Edit{
				Op:              objstore.OpModify,
				Ref:             ref,
				Changes:         revChanges,
				Markings:        ed.BeforeMarkings,
				SetMarkings:     marksChanged,
				ExpectedVersion: expVer,
			})
		case objstore.OpLink:
			tgt := extractLinkTarget(ed.Changes)
			revEdits = append(revEdits, objstore.Edit{
				Op:       objstore.OpUnlink,
				LinkType: ed.LinkType,
				Ref:      ref,
				Target:   tgt,
			})
		case objstore.OpUnlink:
			tgt := extractLinkTarget(ed.Changes)
			lt := ont.LinkTypes[ed.LinkType]
			linkProps, cerr := coerceStoredLinkProps(lt, ed.BeforeLinkProps)
			if cerr != nil {
				return nil, apperr.Conflict("UNDO_SCHEMA_INCOMPATIBLE", "cannot restore link %s: %v", ed.LinkType, cerr)
			}
			revEdits = append(revEdits, objstore.Edit{
				Op:       objstore.OpLink,
				LinkType: ed.LinkType,
				Ref:      ref,
				Target:   tgt,
				Changes:  linkProps,
			})
		case objstore.OpUpdateLink:
			tgt := extractLinkTarget(ed.Changes)
			lt := ont.LinkTypes[ed.LinkType]
			linkProps, cerr := coerceStoredLinkProps(lt, ed.BeforeLinkProps)
			if cerr != nil {
				return nil, apperr.Conflict("UNDO_SCHEMA_INCOMPATIBLE", "cannot restore link %s: %v", ed.LinkType, cerr)
			}
			if len(linkProps) > 0 {
				revEdits = append(revEdits, objstore.Edit{
					Op:       objstore.OpUpdateLink,
					LinkType: ed.LinkType,
					Ref:      ref,
					Target:   tgt,
					Changes:  linkProps,
				})
			}
		}
	}

	// Enforce controlled CBAC declassification when an undo removes markings from live objects.
	undoPrincipal := actorPrincipal(req.Actor)
	for _, ed := range revEdits {
		if !ed.SetMarkings || ed.Op != objstore.OpModify {
			continue
		}
		var curMarks []string
		if cur := liveObjs[ed.Ref]; cur != nil {
			curMarks = cur.Markings
		} else if del := deletedObjs[ed.Ref]; del != nil {
			curMarks = del.Markings
		}
		if len(authz.RemovedMarkings(curMarks, ed.Markings)) > 0 {
			if _, derr := authz.ValidateMarkingDeclassification(undoPrincipal, curMarks, ed.Markings, req.Actor.Justification); derr != nil {
				return nil, derr
			}
		}
	}

	undoRID := newActionRID()
	params := map[string]any{
		"revertedActionRid": origRun.ActionRID,
		"reason":            strings.TrimSpace(req.Reason),
		"force":             req.Force,
		"skipWriteback":     req.SkipWriteback,
	}
	res := &ApplyResult{
		ActionRID:       undoRID,
		Status:          StatusCommitted,
		OntologyVersion: ont.Version,
		Validation:      Validation{Result: StatusValid, Criteria: []CriterionResult{}},
		Edits:           summarize(revEdits),
	}
	in := &CommitInput{
		Ontology:         ont,
		ActionRID:        undoRID,
		ActionType:       "undo:" + origRun.ActionType,
		Actor:            req.Actor,
		RequestHash:      requestHash("undo:"+origRun.ActionType, params, nil),
		Parameters:       params,
		Edits:            revEdits,
		Before:           beforeProps,
		BeforeVersions:   beforeVers,
		BeforeMarkings:   beforeMarks,
		Effects:          undoWritebacks,
		Result:           res,
		RevertsActionRID: origRun.ActionRID,
		UndoReason:       strings.TrimSpace(req.Reason),
	}

	var committed *ApplyResult
	if len(undoWritebacks) > 0 {
		if e.Dispatcher != nil {
			committed, err = e.applyWriteback(ctx, in)
		} else if e.Webhooks != nil {
			// Execute compensating webhooks synchronously when no Temporal dispatcher is wired.
			for _, ef := range undoWritebacks {
				if _, werr := e.Webhooks.Do(ctx, *ef.Request, undoRID+":"+ef.Name); werr != nil {
					return nil, apperr.New(http.StatusFailedDependency, "UNDO_WRITEBACK_FAILED",
						"compensating webhook %s failed: %v", ef.Name, werr)
				}
			}
			in.Effects = nil
			committed, err = e.Committer.Commit(ctx, in)
		} else {
			return nil, apperr.New(http.StatusNotImplemented, "WRITEBACK_NOT_SUPPORTED",
				"undo requires writeback compensation but neither workflow dispatcher nor webhook executor is configured")
		}
	} else {
		committed, err = e.Committer.Commit(ctx, in)
	}
	if err != nil {
		if errors.Is(err, ErrAlreadyUndone) {
			return nil, apperr.Conflict("ALREADY_UNDONE", "action run %s has already been undone", origRun.ActionRID)
		}
		if errors.Is(err, objstore.ErrStale) {
			return nil, apperr.Conflict("UNDO_CONFLICT", "an object changed concurrently during undo; retry or inspect conflicts")
		}
		return nil, mapCommitErr(err)
	}

	return &UndoResult{
		UndoActionRID:         committed.ActionRID,
		RevertedActionRID:     origRun.ActionRID,
		Status:                committed.Status,
		OntologyVersion:       ont.Version,
		Edits:                 committed.Edits,
		ConsistencyToken:      committed.ConsistencyToken,
		CompensatedWritebacks: compensatedNames,
		Notices:               notices,
	}, nil
}

func extractLinkTarget(changes map[string]any) objstore.ObjectRef {
	raw, ok := changes["target"]
	if !ok || raw == nil {
		return objstore.ObjectRef{}
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return objstore.ObjectRef{}
	}
	typ, _ := m["type"].(string)
	pk, _ := m["pk"].(string)
	return objstore.ObjectRef{Type: typ, PK: pk}
}

func coerceStoredProps(ot *spec.ObjectType, raw map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if strings.HasPrefix(k, "_") {
			continue
		}
		p := ot.Properties[k]
		if p == nil || p.IsDerived() {
			continue
		}
		if v == nil {
			out[k] = nil
			continue
		}
		cv, err := coerceStoredProp(p, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = cv
	}
	return out, nil
}

func coerceStoredLinkProps(lt *spec.LinkType, raw map[string]any) (map[string]any, error) {
	if lt == nil || len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		p := lt.Properties[k]
		if p == nil {
			continue
		}
		if v == nil {
			out[k] = nil
			continue
		}
		cv, err := coerceStoredProp(p, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = cv
	}
	return out, nil
}

func coerceStoredProp(p *spec.Property, v any) (any, error) {
	if v == nil || !scalarBase(p.Type.Base) {
		return v, nil
	}
	// JSON unmarshaling into map[string]any turns numbers into float64; convert via json.Number for exact coerce.
	if f, ok := v.(float64); ok {
		b, _ := json.Marshal(f)
		v = json.Number(string(b))
	}
	return coerce(p.Type.Base, v)
}

func findErasedTombstones(ctx context.Context, pgc *PGCommitter, ontology string, refs []objstore.ObjectRef) ([]string, error) {
	if pgc == nil || pgc.Pool == nil || len(refs) == 0 {
		return nil, nil
	}
	types := make([]string, len(refs))
	pks := make([]string, len(refs))
	for i, r := range refs {
		types[i], pks[i] = r.Type, r.PK
	}
	rows, err := pgc.Pool.Query(ctx, `
SELECT e.object_type, e.pk
FROM edits.erased_object e
JOIN unnest($3::text[], $4::text[]) AS t(object_type, pk)
  ON e.object_type = t.object_type AND e.pk = t.pk
WHERE e.org_id = $1 AND e.ontology = $2`, tenant.OrgFrom(ctx), ontology, types, pks)
	if err != nil {
		// Graceful fallback if an isolated unit schema lacks edits.erased_object.
		if strings.Contains(err.Error(), "erased_object") && strings.Contains(err.Error(), "does not exist") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var typ, pk string
		if err := rows.Scan(&typ, &pk); err != nil {
			return nil, err
		}
		out = append(out, typ+"/"+pk)
	}
	return out, rows.Err()
}
