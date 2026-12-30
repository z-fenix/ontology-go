package action

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// batchOverlayLoader wraps a base ObjectLoader with in-memory mutations from earlier requests
// inside an atomic applyBatch call so request k+1 reads objects created/modified/deleted by 0..k.
type batchOverlayLoader struct {
	base    ObjectLoader
	live    map[objstore.ObjectRef]*objstore.Object
	deleted map[objstore.ObjectRef]bool
}

func newBatchOverlayLoader(base ObjectLoader) *batchOverlayLoader {
	return &batchOverlayLoader{
		base:    base,
		live:    map[objstore.ObjectRef]*objstore.Object{},
		deleted: map[objstore.ObjectRef]bool{},
	}
}

func (l *batchOverlayLoader) GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := make(map[objstore.ObjectRef]*objstore.Object, len(refs))
	var missing []objstore.ObjectRef
	for _, ref := range refs {
		if l.deleted[ref] {
			continue
		}
		if o, ok := l.live[ref]; ok {
			out[ref] = liveCopy(o)
			continue
		}
		missing = append(missing, ref)
	}
	if len(missing) > 0 {
		found, err := l.base.GetMany(ctx, ont, missing)
		if err != nil {
			return nil, err
		}
		for ref, o := range found {
			out[ref] = o
		}
	}
	return out, nil
}

func (l *batchOverlayLoader) Find(ctx context.Context, ont *spec.CompiledOntology, typ string, f objstore.Filter, page objstore.Page) ([]*objstore.Object, string, error) {
	found, next, err := l.base.Find(ctx, ont, typ, f, page)
	if err != nil {
		return nil, "", err
	}
	out := make([]*objstore.Object, 0, len(found))
	for _, o := range found {
		if l.deleted[o.Ref] {
			continue
		}
		if changed, ok := l.live[o.Ref]; ok {
			if match, err := matches(ont, changed, f); err != nil {
				return nil, "", err
			} else if !match {
				continue
			}
			o = liveCopy(changed)
		}
		out = append(out, o)
	}
	if next != "" {
		return out, next, nil
	}
	// The last page also has the objects that match only because of the batch: created by it, or changed to match.
	var refs []objstore.ObjectRef
	for ref, o := range l.live {
		if ref.Type != typ {
			continue
		}
		if match, err := matches(ont, o, f); err != nil {
			return nil, "", err
		} else if match {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return out, "", nil
	}
	before, err := l.base.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, "", err
	}
	slices.SortFunc(refs, func(a, b objstore.ObjectRef) int { return strings.Compare(a.PK, b.PK) })
	for _, ref := range refs {
		if o := before[ref]; o != nil {
			if match, err := matches(ont, o, f); err != nil {
				return nil, "", err
			} else if match {
				continue // the base found it, on this page or an earlier one
			}
		}
		out = append(out, liveCopy(l.live[ref]))
	}
	return out, "", nil
}

// matches reports whether o satisfies f.
func matches(ont *spec.CompiledOntology, o *objstore.Object, f objstore.Filter) (bool, error) {
	ot := ont.ObjectTypes[o.Ref.Type]
	if ot == nil {
		return false, nil
	}
	for prop, v := range f.Eq {
		w := objstore.Where{Eq: &objstore.Cmp{Field: prop, Value: v}}
		if v == nil {
			w = objstore.Where{IsNull: &objstore.FieldRef{Field: prop}}
		}
		if ok, err := objstore.EvalWhere(ot, o.Props, &w); err != nil || !ok {
			return false, err
		}
	}
	for prop, vs := range f.In {
		if len(vs) == 0 {
			return false, nil
		}
		if ok, err := objstore.EvalWhere(ot, o.Props, &objstore.Where{In: &objstore.InCmp{Field: prop, Values: vs}}); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func liveCopy(o *objstore.Object) *objstore.Object {
	cp := *o
	cp.Props = clonePropMap(o.Props)
	return &cp
}

func (l *batchOverlayLoader) applyEdits(ont *spec.CompiledOntology, edits []objstore.Edit, known map[objstore.ObjectRef]*objstore.Object) {
	for _, ed := range edits {
		ed, _ = objstore.ForeignKeyEdit(ont, ed)
		switch ed.Op {
		case objstore.OpCreate:
			props := clonePropMap(ed.Changes)
			if ot := ont.ObjectTypes[ed.Ref.Type]; ot != nil {
				props[ot.PrimaryKey] = ed.Ref.PK
			}
			l.live[ed.Ref] = &objstore.Object{
				Ref:      ed.Ref,
				Version:  1,
				Props:    props,
				Markings: append([]string(nil), ed.Markings...),
			}
			delete(l.deleted, ed.Ref)
		case objstore.OpModify:
			cur := l.live[ed.Ref]
			if cur == nil {
				cur = known[ed.Ref]
			}
			if cur == nil {
				continue
			}
			next := *cur
			next.Props = clonePropMap(cur.Props)
			for k, v := range ed.Changes {
				next.Props[k] = v
			}
			if ed.SetMarkings {
				next.Markings = append([]string(nil), ed.Markings...)
			}
			next.Version++
			l.live[ed.Ref] = &next
		case objstore.OpDelete:
			delete(l.live, ed.Ref)
			l.deleted[ed.Ref] = true
		}
	}
}

func clonePropMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ApplyBatchAtomic validates and executes a batch of invocations of the same ActionType inside a
// single atomic PostgreSQL transaction. If any item fails validation, authorization, criteria, or
// commit constraints, the entire batch fails and zero mutations are persisted.
func (e *Engine) ApplyBatchAtomic(ctx context.Context, reqs []ApplyRequest) ([]*ApplyResult, error) {
	if len(reqs) == 0 {
		return nil, apperr.BadRequest("INVALID_BATCH", "batch requests must not be empty")
	}
	first := reqs[0]
	ctx = e.withBranchMain(actorCtx(ctx, first.Actor))
	if branch := tenant.BranchFrom(ctx); branch != tenant.DefaultBranch && first.ScenarioID == "" {
		return nil, apperr.New(http.StatusConflict, "BRANCH_WRITE_REQUIRES_SCENARIO",
			"direct writes on non-main branch %q are forbidden; create a Scenario sandbox on branch %q and pass %s",
			branch, branch, ScenarioHeader).
			WithDetails(map[string]any{"branch": branch, "header": ScenarioHeader})
	}
	if first.ScenarioID != "" {
		return nil, apperr.BadRequest("ATOMIC_BATCH_SCENARIO_UNSUPPORTED",
			"atomic batch mode targets baseline production commits; omit atomic for scenario simulation")
	}
	bc, ok := e.Committer.(BatchCommitter)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "ATOMIC_BATCH_UNSUPPORTED",
			"configured committer does not support single-transaction atomic batches")
	}
	ont, err := e.resolveOntology(ctx, first.OntologyVersion)
	if err != nil {
		return nil, err
	}
	at, ok := ont.ActionTypes[first.ActionType]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "ACTION_TYPE_NOT_FOUND", "action type %q not found", first.ActionType)
	}
	if hasWriteback(at) {
		return nil, apperr.BadRequest("ATOMIC_BATCH_WRITEBACK_UNSUPPORTED",
			"action %q declares a WRITEBACK webhook and cannot run in atomic batch mode", at.APIName)
	}
	if first.Actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	if prior, err := e.batchAnsweredBefore(ctx, reqs); prior != nil || err != nil {
		return prior, err
	}
	env, criteria, err := e.compiledAction(ont, at)
	if err != nil {
		return nil, err
	}

	overlay := newBatchOverlayLoader(e.loader(ctx))
	staged := e.withObjects(overlay)

	inputs := make([]*CommitInput, 0, len(reqs))
	totalTouched := map[objstore.ObjectRef]bool{}

	for idx, req := range reqs {
		failAt := func(err error) error {
			ae := apperr.As(err)
			details := map[string]any{"batchIndex": idx}
			for k, v := range ae.Details {
				details[k] = v
			}
			return apperr.New(ae.HTTPStatus, ae.Code, "batch[%d]: %s", idx, ae.Message).WithDetails(details)
		}

		rp, err := resolveParams(ont, at, req.Parameters)
		if err != nil {
			return nil, failAt(err)
		}
		expandedOS, err := staged.expandObjectSetParams(ctx, ont, at, rp, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		refs := rp.allRefs()
		objs, err := overlay.GetMany(ctx, ont, refs)
		if err != nil {
			return nil, failAt(err)
		}
		for _, ref := range refs {
			obj, ok := objs[ref]
			if !ok {
				return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
			}
			if ot := ont.ObjectTypes[ref.Type]; ot != nil {
				if !authz.ObjectTypePermittedByMarkings(ot, req.Actor.Markings) || !authz.SatisfiesMarkings(req.Actor.Markings, obj.Markings) {
					return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
				}
				if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
					if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, req.Actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
						return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
					}
				}
				if ot.Authz != nil {
					allowed, aerr := staged.allowed(ctx, req.Actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
					if aerr != nil {
						return nil, failAt(aerr)
					}
					if !allowed {
						return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
					}
				}
			}
		}
		if at.Permission != nil {
			ref := rp.refs[spec.ParamRef(at.Permission.On)]
			ot := ont.ObjectTypes[ref.Type]
			if ot == nil || ot.Authz == nil {
				return nil, failAt(apperr.New(http.StatusInternalServerError, "INTERNAL", "permission target %s has no authz binding", ref.Type))
			}
			allowed, aerr := staged.allowed(ctx, req.Actor, at.Permission.Relation, authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
			if aerr != nil {
				return nil, failAt(aerr)
			}
			if !allowed {
				return nil, failAt(apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to run %s on %s", at.APIName, ref))
			}
		}

		vars := celVars(ont, at, rp, objs, req.Actor)
		if err := staged.attachLinks(ctx, ont, at, req.Actor, rp, objs, vars); err != nil {
			return nil, failAt(err)
		}
		val, cerr := staged.evalSubmissionCriteria(ctx, ont, at, criteria, vars, rp, objs, req.Actor)
		if cerr != nil {
			return nil, failAt(cerr)
		}
		if val.Result != StatusValid {
			details := map[string]any{"criteria": val.Criteria}
			if len(val.ParameterErrors) > 0 {
				details["parameterErrors"] = val.ParameterErrors
			}
			return nil, failAt(apperr.New(http.StatusUnprocessableEntity, "SUBMISSION_CRITERIA_FAILED", "%s", firstFailure(val)).
				WithDetails(details))
		}

		if !req.BypassApproval && at.Approval != nil && len(at.Approval.Stages) > 0 {
			need, aerr := staged.shouldRequireApproval(ont, at, vars)
			if aerr != nil {
				return nil, failAt(aerr)
			}
			if need {
				return nil, failAt(apperr.Conflict("ATOMIC_BATCH_APPROVAL_REQUIRED",
					"action %q requires multi-stage approval and cannot commit directly in atomic batch mode", at.APIName))
			}
		}

		edits, skippedRules, err := staged.buildEdits(ctx, ont, at, env, vars, rp, objs, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		if err := staged.resolveUpsertEdits(ctx, ont, at, edits, objs, req.Actor); err != nil {
			return nil, failAt(mapCommitErr(err))
		}
		if err := staged.resolveObjectifiedLinkEdits(ctx, ont, at, edits, objs, req.Actor); err != nil {
			return nil, failAt(err)
		}
		if err := staged.resolveAutoIDs(ctx, ont, edits, false); err != nil {
			return nil, failAt(err)
		}
		before, beforeVers, beforeMarks, err := staged.checkEditsDetailed(ctx, ont, at, edits, objs, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		if e.Attachments != nil {
			if err := e.Attachments.ValidateEdits(ctx, ont, req.Actor.ID, edits); err != nil {
				return nil, failAt(err)
			}
		}
		sealedMasks, err := staged.sealCipherEdits(ctx, ont, edits, objs, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		auditParams := maskCipherAuditParams(ont, at, req.Parameters, sealedMasks)
		if len(expandedOS) > 0 {
			auditParams = cloneMapShallow(auditParams)
			auditParams["_expandedObjectSets"] = expandedOS
		}
		var unknown []objstore.ObjectRef // objects that a function edits without being parameters
		for i := range edits {
			totalTouched[edits[i].Ref] = true
			if edits[i].Op == objstore.OpLink || edits[i].Op == objstore.OpUpdateLink || edits[i].Op == objstore.OpUnlink {
				totalTouched[edits[i].Target] = true
			}
			ref := objstore.EditedObject(ont, edits[i])
			if _, ok := objs[ref]; !ok && edits[i].Op != objstore.OpCreate {
				unknown = append(unknown, ref)
			}
			// An object that an earlier run of the batch changed is locked by the transaction, and its version there may
			// differ from the one counted here. So the version is checked now and not again with the commit.
			if prior, ok := overlay.live[ref]; ok && edits[i].ExpectedVersion > 0 {
				if edits[i].ExpectedVersion != prior.Version {
					return nil, failAt(mapCommitErr(fmt.Errorf("%w: %s", objstore.ErrStale, ref)))
				}
				edits[i].ExpectedVersion = 0
			}
		}
		if len(totalTouched) > MaxEditedObjects {
			return nil, apperr.New(http.StatusRequestEntityTooLarge, "TOO_MANY_EDITS",
				"atomic batch edits %d objects; the limit is %d", len(totalTouched), MaxEditedObjects)
		}
		effects, err := planEffects(ont, at, env, vars)
		if err != nil {
			return nil, failAt(err)
		}

		hash := requestHash(req.ActionType, req.Parameters, nil)
		summary := summarize(edits)
		summary.SkippedRules = skippedRules
		res := &ApplyResult{Status: StatusCommitted, OntologyVersion: ont.Version, Validation: val, Edits: summary}
		inputs = append(inputs, &CommitInput{
			Ontology:       ont,
			ActionRID:      newActionRID(),
			ActionType:     at.APIName,
			Actor:          req.Actor,
			IdempotencyKey: req.IdempotencyKey,
			RequestHash:    hash,
			Parameters:     auditParams,
			Edits:          edits,
			Before:         before,
			BeforeVersions: beforeVers,
			BeforeMarkings: beforeMarks,
			Effects:        effects,
			Result:         res,
			CausalDepth:    req.CausalDepth,
		})
		if len(unknown) > 0 {
			found, err := overlay.GetMany(ctx, ont, unknown)
			if err != nil {
				return nil, failAt(err)
			}
			maps.Copy(objs, found)
		}
		overlay.applyEdits(ont, edits, objs)
	}

	results, err := bc.CommitBatch(ctx, inputs)
	if errors.Is(err, ErrIdempotencyRace) {
		if prior, perr := e.batchAnsweredBefore(ctx, reqs); prior != nil || perr != nil {
			return prior, perr
		}
	}
	if err != nil {
		return nil, mapCommitErr(err)
	}
	for i, res := range results {
		e.dispatchSideEffects(ctx, res.ActionRID, len(inputs[i].Effects))
		if reqs[i].ReturnEdits {
			if perr := e.populateReturnedEdits(ctx, ont, reqs[i].Actor, res); perr != nil {
				return nil, perr
			}
		}
	}
	return results, nil
}

// batchAnsweredBefore returns the answers to an earlier atomic batch with the same idempotency keys, or (nil, nil) when
// there was none. The runs of a batch are committed together, so either all of them are found or none.
func (e *Engine) batchAnsweredBefore(ctx context.Context, reqs []ApplyRequest) ([]*ApplyResult, error) {
	var out []*ApplyResult
	for _, req := range reqs {
		if req.IdempotencyKey == "" {
			return nil, nil
		}
		res, err := e.replay(ctx, req, requestHash(req.ActionType, req.Parameters, nil))
		switch {
		case err != nil:
			return nil, err
		case res == nil && len(out) > 0:
			return nil, idempotencyKeyReused()
		case res == nil:
			return nil, nil
		}
		out = append(out, res)
	}
	return out, nil
}
