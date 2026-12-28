package action

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// RemoveScenarioStep takes one staged action out of a scenario, as if it had never been staged. The steps after it are
// evaluated again without it. If one of them needs it, or may have used what it changed, nothing is removed and the
// answer is 409 SCENARIO_STEP_IN_USE. Owners may remove any step, contributors their own as long as nobody else staged
// one after it.
func (e *Engine) RemoveScenarioStep(ctx context.Context, ontology, scenarioID, actionRID string, actor Actor) (*ScenarioDetail, error) {
	ctx = e.withBranchMain(actorCtx(ctx, actor))
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	idx := -1
	expect := make([]int64, len(rec.Actions))
	for i, step := range rec.Actions {
		expect[i] = step.Seq
		if step.ActionRID == actionRID {
			idx = i
		}
	}
	minRole := objstore.ScenarioRoleContributor
	for i := max(idx, 0); i < len(rec.Actions); i++ {
		if !stagedBy(rec.Actions[i], actor) {
			minRole = objstore.ScenarioRoleOwner
		}
	}
	role, shares, err := e.requireScenarioRole(ctx, actor, rec.Meta, minRole)
	if err != nil {
		return nil, err
	}
	if idx < 0 {
		return nil, apperr.New(http.StatusNotFound, "SCENARIO_STEP_NOT_FOUND", "scenario %s has no step %s", scenarioID, actionRID)
	}
	if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
			"scenario %s is %s; steps can only be removed from OPEN or PENDING_APPROVAL scenarios", scenarioID, rec.Meta.Status)
	}
	ctx = tenant.WithBranch(ctx, tenant.NormalizeBranch(rec.Meta.BranchName))
	ont, err := e.resolveOntology(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := e.checkScenarioSchemaCompat(ctx, ont, rec); err != nil {
		return nil, err
	}

	inUse := func(step objstore.ScenarioActionEntry, code, reason string, extra map[string]any) error {
		det := map[string]any{"scenarioId": scenarioID, "actionRid": actionRID, "stepSeq": step.Seq, "actionType": step.ActionType, "violatedCode": code, "reason": reason}
		for k, v := range extra {
			det[k] = v
		}
		return apperr.New(http.StatusConflict, "SCENARIO_STEP_IN_USE",
			"step %s cannot be removed: step %d (%s) was staged after it and does not hold without it: %s", actionRID, step.Seq, step.ActionType, reason).WithDetails(det)
	}

	removed := rec.Actions[idx]
	kept := append(append([]objstore.ScenarioActionEntry(nil), rec.Actions[:idx]...), rec.Actions[idx+1:]...)
	if ref, ok := changeWithoutStep(rec); ok {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_STEP_IN_USE",
			"step %s cannot be removed: scenario %s also changes %s, which none of its steps does", actionRID, scenarioID, ref)
	}
	baseline, err := e.unchangedBaseline(ctx, ont, rec, kept)
	if err != nil {
		return nil, err
	}

	running := &objstore.ScenarioOverlay{ScenarioID: scenarioID}
	for _, step := range rec.Actions[:idx] {
		if _, _, running, err = objstore.FoldScenarioEdits(ont, running, step.Edits, baseline); err != nil {
			return nil, mapScenarioErr(err)
		}
	}
	later := make([]objstore.ScenarioActionEntry, 0, len(rec.Actions)-idx-1)
	for _, step := range rec.Actions[idx+1:] {
		// What a function returned is stored, not computed again, and it may have read what the removed step changed.
		if at := ont.ActionTypes[step.ActionType]; at != nil && at.Function != nil {
			return nil, inUse(step, "FUNCTION_RESULT", "its edits come from a function that may have read the removed change", nil)
		}
		var again objstore.ScenarioActionEntry
		if again, running, err = e.restageStep(ctx, ont, actor, running, step, nil, nil, inUse); err != nil {
			return nil, err
		}
		later = append(later, again)
	}
	updated, err := st.RemoveScenarioAction(ctx, ontology, scenarioID, removed.Seq, expect, later, running)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	det := buildScenarioDetail(ont, updated)
	det.CallerRole = role
	det.Shares = shares
	return det, nil
}

// stagedBy reports whether the step was staged by the actor or by an agent of the same person.
func stagedBy(step objstore.ScenarioActionEntry, actor Actor) bool {
	who := step.ActorID
	if step.OnBehalfOf != "" {
		who = step.OnBehalfOf
	}
	return who != "" && who == person(actor)
}

// changeWithoutStep finds a change of the scenario that no step accounts for, so that it would get lost if the
// scenario were built from its steps again.
func changeWithoutStep(rec *objstore.ScenarioRecord) (string, bool) {
	objects, links := map[objstore.ObjectRef]bool{}, map[string]bool{}
	for _, step := range rec.Actions {
		for _, ed := range step.Edits {
			objects[ed.Ref], objects[ed.Target] = true, true
			links[ed.LinkType+"|"+ed.Ref.PK+"|"+ed.Target.PK] = true
		}
	}
	for _, typ := range rec.Overlay.TouchedTypes() {
		for pk := range rec.Overlay.Objects[typ] {
			if ref := (objstore.ObjectRef{Type: typ, PK: pk}); !objects[ref] {
				return ref.String(), true
			}
		}
	}
	for _, lt := range rec.Overlay.TouchedLinks() {
		for _, l := range rec.Overlay.Links[lt] {
			if !links[lt+"|"+l.FromPK+"|"+l.ToPK] {
				return lt + " " + l.FromPK + " -> " + l.ToPK, true
			}
		}
	}
	return "", false
}

// unchangedBaseline loads the objects that steps edit. It refuses when one of them has changed outside the scenario
// since it was staged: building the scenario again would adopt that change unasked, which is what a rebase is for.
func (e *Engine) unchangedBaseline(ctx context.Context, ont *spec.CompiledOntology, rec *objstore.ScenarioRecord, steps []objstore.ScenarioActionEntry) (map[objstore.ObjectRef]*objstore.Object, error) {
	var refs []objstore.ObjectRef
	seen := map[objstore.ObjectRef]bool{{}: true}
	for _, step := range steps {
		for _, ed := range step.Edits {
			for _, ref := range []objstore.ObjectRef{ed.Ref, ed.Target} {
				if !seen[ref] {
					seen[ref] = true
					refs = append(refs, ref)
				}
			}
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	baseline, err := e.Objects.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		item, touched := rec.Overlay.Objects[ref.Type][ref.PK]
		if !touched {
			continue
		}
		var version int64
		if o := baseline[ref]; o != nil && !o.Deleted {
			version = o.Version
		}
		if version != item.BaseVersion {
			return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
				"object %s changed outside scenario %s (expected version %d, actual %d); rebase the scenario first", ref, rec.Meta.ScenarioID, item.BaseVersion, version).
				WithDetails(map[string]any{"object": ref.String(), "expectedVersion": item.BaseVersion, "actualVersion": version})
		}
	}
	return baseline, nil
}

func (h *Handler) removeScenarioStep(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	det, err := h.Engine.RemoveScenarioStep(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), chi.URLParam(r, "actionRid"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, det)
}
