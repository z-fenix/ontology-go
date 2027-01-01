package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var (
	reBatchStepID  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
	reBatchStepRef = regexp.MustCompile(`\{\{\s*\$batch\.([A-Za-z_][A-Za-z0-9_-]{0,63})(?:\.([A-Za-z_][A-Za-z0-9_]*))?\s*\}\}`)
)

type batchStepPKRegistry struct {
	primary map[string]string
	byType  map[string]map[string]string
}

func newBatchStepPKRegistry() *batchStepPKRegistry {
	return &batchStepPKRegistry{
		primary: map[string]string{},
		byType:  map[string]map[string]string{},
	}
}

func (r *batchStepPKRegistry) recordEdits(stepID string, edits []objstore.Edit) string {
	stepID = strings.TrimSpace(stepID)
	if stepID == "" {
		return ""
	}
	if r.byType[stepID] == nil {
		r.byType[stepID] = map[string]string{}
	}
	var primaryPK string
	for _, ed := range edits {
		if ed.Op == objstore.OpCreate && ed.Ref.PK != "" {
			if primaryPK == "" {
				primaryPK = ed.Ref.PK
			}
			if _, exists := r.byType[stepID][ed.Ref.Type]; !exists {
				r.byType[stepID][ed.Ref.Type] = ed.Ref.PK
			}
		}
	}
	if primaryPK == "" {
		for _, ed := range edits {
			if ed.Op == objstore.OpModify && ed.Ref.PK != "" {
				primaryPK = ed.Ref.PK
				if _, exists := r.byType[stepID][ed.Ref.Type]; !exists {
					r.byType[stepID][ed.Ref.Type] = ed.Ref.PK
				}
				break
			}
		}
	}
	if primaryPK != "" {
		r.primary[stepID] = primaryPK
	}
	return primaryPK
}

func (r *batchStepPKRegistry) recordSummary(stepID string, sum EditSummary) string {
	stepID = strings.TrimSpace(stepID)
	if stepID == "" {
		return ""
	}
	if r.byType[stepID] == nil {
		r.byType[stepID] = map[string]string{}
	}
	var primaryPK string
	for _, c := range sum.Created {
		if c.PK != "" {
			if primaryPK == "" {
				primaryPK = c.PK
			}
			if _, exists := r.byType[stepID][c.Type]; !exists {
				r.byType[stepID][c.Type] = c.PK
			}
		}
	}
	if primaryPK == "" {
		for _, m := range sum.Modified {
			if m.PK != "" {
				primaryPK = m.PK
				if _, exists := r.byType[stepID][m.Type]; !exists {
					r.byType[stepID][m.Type] = m.PK
				}
				break
			}
		}
	}
	if primaryPK != "" {
		r.primary[stepID] = primaryPK
	}
	return primaryPK
}

func (r *batchStepPKRegistry) lookup(stepID, objType string) (string, bool) {
	if objType != "" {
		if m := r.byType[stepID]; m != nil {
			if pk, ok := m[objType]; ok && pk != "" {
				return pk, true
			}
		}
		return "", false
	}
	pk, ok := r.primary[stepID]
	return pk, ok && pk != ""
}

func (r *batchStepPKRegistry) resolveParams(in map[string]any) (map[string]any, error) {
	if len(in) == 0 {
		return map[string]any{}, nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		rv, err := r.resolveValue(v)
		if err != nil {
			return nil, err
		}
		out[k] = rv
	}
	return out, nil
}

func (r *batchStepPKRegistry) resolveValue(v any) (any, error) {
	switch tv := v.(type) {
	case string:
		if !strings.Contains(tv, "$batch.") {
			return tv, nil
		}
		var resolveErr error
		replaced := reBatchStepRef.ReplaceAllStringFunc(tv, func(match string) string {
			if resolveErr != nil {
				return match
			}
			sub := reBatchStepRef.FindStringSubmatch(match)
			stepID := sub[1]
			objType := ""
			if len(sub) > 2 {
				objType = sub[2]
			}
			pk, ok := r.lookup(stepID, objType)
			if !ok {
				target := stepID
				if objType != "" {
					target += "." + objType
				}
				resolveErr = apperr.BadRequest("UNRESOLVED_BATCH_STEP_REF",
					"symbolic batch reference %q does not match any primary key created by an earlier step", match).
					WithDetails(map[string]any{"stepId": stepID, "target": target})
				return match
			}
			return pk
		})
		if resolveErr != nil {
			return nil, resolveErr
		}
		return replaced, nil
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			rv, err := r.resolveValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = rv
		}
		return out, nil
	case []string:
		out := make([]string, len(tv))
		for i, item := range tv {
			rv, err := r.resolveValue(item)
			if err != nil {
				return nil, err
			}
			out[i], _ = rv.(string)
		}
		return out, nil
	case map[string]any:
		return r.resolveParams(tv)
	default:
		return v, nil
	}
}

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

// ApplyBatchAtomic validates and executes a batch of action invocations (homogeneous or heterogeneous
// ActionTypes with optional symbolic {{$batch.<stepId>}} primary key references) atomically:
//   - When targeting baseline (ScenarioID == ""), executes in a single PostgreSQL ACID transaction
//     (including PRE_COMMIT validation and ordered post-commit WRITEBACK outbox saga with reverse compensation).
//   - When targeting a Copy-on-Write Scenario (ScenarioID != ""), executes inside a PostgreSQL SAVEPOINT
//     via AppendScenarioBatchSerial so any failing step rolls back the entire batch with zero partial steps.
func (e *Engine) ApplyBatchAtomic(ctx context.Context, reqs []ApplyRequest) ([]*ApplyResult, error) {
	if len(reqs) == 0 {
		return nil, apperr.BadRequest("INVALID_BATCH", "batch requests must not be empty")
	}
	first := reqs[0]
	scenarioID := strings.TrimSpace(first.ScenarioID)
	for idx, req := range reqs {
		if sid := strings.TrimSpace(req.ScenarioID); sid != "" && sid != scenarioID {
			return nil, apperr.BadRequest("INVALID_BATCH", "batch[%d]: mixed scenarioId %q in atomic batch targeting %q", idx, sid, scenarioID).
				WithDetails(map[string]any{"batchIndex": idx})
		}
	}
	ctx = e.withBranchMain(actorCtx(ctx, first.Actor))
	if branch := tenant.BranchFrom(ctx); branch != tenant.DefaultBranch && scenarioID == "" {
		return nil, apperr.New(http.StatusConflict, "BRANCH_WRITE_REQUIRES_SCENARIO",
			"direct writes on non-main branch %q are forbidden; create a Scenario sandbox on branch %q and pass %s",
			branch, branch, ScenarioHeader).
			WithDetails(map[string]any{"branch": branch, "header": ScenarioHeader})
	}
	var bc BatchCommitter
	if scenarioID == "" {
		var ok bool
		bc, ok = e.Committer.(BatchCommitter)
		if !ok {
			return nil, apperr.New(http.StatusNotImplemented, "ATOMIC_BATCH_UNSUPPORTED",
				"configured committer does not support single-transaction atomic batches")
		}
	}
	if first.Actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	callerOnt, err := e.resolveOntology(ctx, first.OntologyVersion)
	if err != nil {
		return nil, err
	}

	var parentScenarioRec *objstore.ScenarioRecord
	baseCtx := ctx
	if scenarioID != "" {
		rec, serr := e.loadScenarioForApply(baseCtx, callerOnt, ApplyRequest{
			ScenarioID: scenarioID,
			Actor:      first.Actor,
			Mode:       ModeApply,
		})
		if serr != nil {
			return nil, serr
		}
		parentScenarioRec = rec
	}

	type compiledEntry struct {
		targetCtx   context.Context
		targetOnt   *spec.CompiledOntology
		at          *spec.ActionType
		env         *expr.Env
		criteria    []*expr.Program
		isFederated bool
	}
	compiledByAction := map[string]compiledEntry{}
	seenStepIDs := map[string]int{}
	anyWriteback := false
	for idx, req := range reqs {
		actName := strings.TrimSpace(req.ActionType)
		if actName == "" {
			return nil, apperr.BadRequest("INVALID_BATCH", "batch[%d]: actionType is required", idx).
				WithDetails(map[string]any{"batchIndex": idx})
		}
		if sid := strings.TrimSpace(req.StepID); sid != "" {
			if !reBatchStepID.MatchString(sid) {
				return nil, apperr.BadRequest("INVALID_BATCH_STEP_ID",
					"batch[%d]: stepId %q must match %s", idx, sid, reBatchStepID.String()).
					WithDetails(map[string]any{"batchIndex": idx, "stepId": sid})
			}
			if prev, dup := seenStepIDs[sid]; dup {
				return nil, apperr.BadRequest("DUPLICATE_BATCH_STEP_ID",
					"batch[%d]: duplicate stepId %q (already used at batch[%d])", idx, sid, prev).
					WithDetails(map[string]any{"batchIndex": idx, "stepId": sid, "previousIndex": prev})
			}
			seenStepIDs[sid] = idx
		}
		if _, cached := compiledByAction[actName]; !cached {
			tCtx, tOnt, at, isFed, terr := e.resolveActionTarget(baseCtx, callerOnt, actName, first.Actor)
			if terr != nil {
				ae := apperr.As(terr)
				return nil, apperr.New(ae.HTTPStatus, ae.Code, "%s", ae.Message).
					WithDetails(map[string]any{"batchIndex": idx})
			}
			if hasWriteback(at) {
				anyWriteback = true
			}
			env, criteria, err := e.compiledAction(tOnt, at)
			if err != nil {
				return nil, err
			}
			compiledByAction[actName] = compiledEntry{
				targetCtx:   tCtx,
				targetOnt:   tOnt,
				at:          at,
				env:         env,
				criteria:    criteria,
				isFederated: isFed,
			}
		}
	}

	if scenarioID == "" && anyWriteback && e.Dispatcher == nil && e.Webhooks == nil {
		return nil, apperr.New(http.StatusNotImplemented, "WRITEBACK_NOT_SUPPORTED",
			"atomic batch contains WRITEBACK webhook action(s) but neither a workflow dispatcher nor webhook executor is configured")
	}

	if scenarioID == "" {
		if prior, err := e.batchAnsweredBefore(baseCtx, reqs); prior != nil || err != nil {
			return prior, err
		}
	}

	type ontBatchState struct {
		baseCtx      context.Context
		workCtx      context.Context
		ont          *spec.CompiledOntology
		scenarioRec  *objstore.ScenarioRecord
		overlay      *batchOverlayLoader
		staged       *Engine
		entries      []objstore.ScenarioActionEntry
		baselineRefs map[objstore.ObjectRef]bool
	}
	ontStates := map[string]*ontBatchState{}
	ontStateOrder := []string{}
	getOntState := func(entry compiledEntry) (*ontBatchState, error) {
		name := entry.targetOnt.APIName
		if st, ok := ontStates[name]; ok {
			return st, nil
		}
		var scRec *objstore.ScenarioRecord
		wCtx := entry.targetCtx
		if parentScenarioRec != nil {
			if entry.isFederated {
				childRec, cerr := e.loadOrProvisionChildScenarioForApply(parentScenarioRec, entry.targetCtx, entry.targetOnt, ModeApply)
				if cerr != nil {
					return nil, cerr
				}
				scRec = childRec
			} else {
				scRec = parentScenarioRec
			}
			wCtx = objstore.WithScenarioOverlay(entry.targetCtx, scRec.Overlay)
		}
		baseLoader := e.loader(wCtx)
		if scRec != nil {
			baseLoader = e.loaderForOverlay(scRec.Overlay)
		}
		ov := newBatchOverlayLoader(baseLoader)
		st := &ontBatchState{
			baseCtx:      entry.targetCtx,
			workCtx:      wCtx,
			ont:          entry.targetOnt,
			scenarioRec:  scRec,
			overlay:      ov,
			staged:       e.withObjects(ov),
			baselineRefs: map[objstore.ObjectRef]bool{},
		}
		ontStates[name] = st
		ontStateOrder = append(ontStateOrder, name)
		return st, nil
	}

	stepPKs := newBatchStepPKRegistry()

	var batchID string
	if scenarioID == "" && anyWriteback {
		batchID = "batch_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}

	inputs := make([]*CommitInput, 0, len(reqs))
	scenarioResults := make([]*ApplyResult, 0, len(reqs))
	stepOnts := make([]*ontBatchState, len(reqs))
	totalTouched := map[string]bool{}

	for idx, req := range reqs {
		failAt := func(err error) error {
			ae := apperr.As(err)
			details := map[string]any{"batchIndex": idx}
			if strings.TrimSpace(req.StepID) != "" {
				details["stepId"] = strings.TrimSpace(req.StepID)
			}
			for k, v := range ae.Details {
				details[k] = v
			}
			return apperr.New(ae.HTTPStatus, ae.Code, "batch[%d]: %s", idx, ae.Message).WithDetails(details)
		}

		entry := compiledByAction[strings.TrimSpace(req.ActionType)]
		st, serr := getOntState(entry)
		if serr != nil {
			return nil, failAt(serr)
		}
		stepOnts[idx] = st
		ont, at, env, criteria := entry.targetOnt, entry.at, entry.env, entry.criteria
		workCtx, overlay, staged, scenarioRec := st.workCtx, st.overlay, st.staged, st.scenarioRec

		if err := staged.checkActionPurpose(ont, at, req.Actor); err != nil {
			return nil, failAt(err)
		}

		resolvedInputParams, err := stepPKs.resolveParams(req.Parameters)
		if err != nil {
			return nil, failAt(err)
		}

		rp, err := resolveParams(ont, at, resolvedInputParams)
		if err != nil {
			return nil, failAt(err)
		}
		expandedOS, err := staged.expandObjectSetParams(workCtx, ont, at, rp, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		refs := rp.allRefs()
		objs, err := overlay.GetMany(workCtx, ont, refs)
		if err != nil {
			return nil, failAt(err)
		}
		phase1Versions := map[objstore.ObjectRef]int64{}
		for _, ref := range refs {
			obj, ok := objs[ref]
			if !ok {
				return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
			}
			if _, fromBatch := overlay.live[ref]; !fromBatch && obj.Version > 0 {
				phase1Versions[ref] = obj.Version
			}
			if ot := ont.ObjectTypes[ref.Type]; ot != nil {
				if !authz.ObjectTypePermittedByMarkings(ot, req.Actor.Markings) || !authz.SatisfiesMarkings(req.Actor.Markings, obj.Markings) {
					return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
				}
				if okPurpose, _ := authz.ObjectTypePermittedByPurpose(ot, req.Actor.AuthorizedPurposesForOntology(ont.APIName)); !okPurpose {
					return nil, failAt(apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
						"object type %q requires an authorized compliance purpose header (%s)", ot.APIName, auth.HeaderPurpose).
						WithDetails(map[string]any{"objectType": ot.APIName, "allowedPurposes": ot.AllowedPurposes}))
				}
				if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
					if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, req.Actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
						return nil, failAt(apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref))
					}
				}
				if ot.Authz != nil {
					allowed, aerr := staged.allowed(workCtx, req.Actor, "viewer", authz.ObjectName(workCtx, ot.Authz.FGAType, ref.PK))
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
			allowed, aerr := staged.allowed(workCtx, req.Actor, at.Permission.Relation, authz.ObjectName(workCtx, ot.Authz.FGAType, ref.PK))
			if aerr != nil {
				return nil, failAt(aerr)
			}
			if !allowed {
				return nil, failAt(apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to run %s on %s", at.APIName, ref))
			}
		}

		vars := celVars(ont, at, rp, objs, req.Actor)
		if err := staged.attachLinks(workCtx, ont, at, req.Actor, rp, objs, vars); err != nil {
			return nil, failAt(err)
		}
		val, cerr := staged.evalSubmissionCriteria(workCtx, ont, at, criteria, vars, rp, objs, req.Actor)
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

		needsApproval := false
		if !req.BypassApproval && at.Approval != nil && len(at.Approval.Stages) > 0 {
			need, aerr := staged.shouldRequireApproval(ont, at, vars)
			if aerr != nil {
				return nil, failAt(aerr)
			}
			needsApproval = need
			if need && scenarioRec == nil {
				return nil, failAt(apperr.Conflict("ATOMIC_BATCH_APPROVAL_REQUIRED",
					"action %q requires multi-stage approval and cannot commit directly in atomic batch mode", at.APIName))
			}
		}

		actionRID := newActionRID()
		var preCommitEffect *PlannedEffect
		simulatedWebhook := false
		if pe := at.PreCommitEffect(); pe != nil {
			if scenarioRec != nil {
				mockVals, merr := buildPreCommitMockValues(pe, req.SimulatedWebhookResponse, true)
				if merr != nil {
					return nil, failAt(merr)
				}
				vars["webhookResponse"] = mockVals
				simulatedWebhook = true
				preCommitEffect = &PlannedEffect{Kind: EffectWebhook, Name: pe.Webhook, Mode: "SIMULATED_WEBHOOK"}
			} else {
				idemKey := req.IdempotencyKey
				if idemKey == "" {
					idemKey = "precommit:" + actionRID
				}
				respVals, perr := e.executePreCommitWebhook(workCtx, ont, pe, env, vars, idemKey)
				if perr != nil {
					return nil, failAt(perr)
				}
				vars["webhookResponse"] = respVals
				preCommitEffect = &PlannedEffect{Kind: EffectWebhook, Name: pe.Webhook, Mode: string(spec.WebhookPreCommit)}
			}
		}

		edits, skippedRules, err := staged.buildEdits(workCtx, ont, at, env, vars, rp, objs, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		if err := staged.resolveUpsertEdits(workCtx, ont, at, edits, objs, req.Actor); err != nil {
			return nil, failAt(mapCommitErr(err))
		}
		if err := staged.resolveObjectifiedLinkEdits(workCtx, ont, at, edits, objs, req.Actor); err != nil {
			return nil, failAt(err)
		}
		if err := staged.resolveAutoIDs(workCtx, ont, edits, scenarioRec != nil); err != nil {
			return nil, failAt(err)
		}
		before, beforeVers, beforeMarks, err := staged.checkEditsDetailed(workCtx, ont, at, edits, objs, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		if e.Attachments != nil {
			if err := e.Attachments.ValidateEdits(workCtx, ont, req.Actor.ID, edits); err != nil {
				return nil, failAt(err)
			}
		}
		if e.MediaRefs != nil {
			if err := e.MediaRefs.ValidateMediaReferenceEdits(workCtx, ont, req.Actor, edits); err != nil {
				return nil, failAt(err)
			}
		}
		sealedMasks, err := staged.sealCipherEdits(workCtx, ont, edits, objs, req.Actor)
		if err != nil {
			return nil, failAt(err)
		}
		auditParams := maskCipherAuditParams(ont, at, resolvedInputParams, sealedMasks)
		if len(expandedOS) > 0 {
			auditParams = cloneMapShallow(auditParams)
			auditParams["_expandedObjectSets"] = expandedOS
		}
		var unknown []objstore.ObjectRef // objects that a function edits without being parameters
		for i := range edits {
			totalTouched[ont.APIName+":"+edits[i].Ref.String()] = true
			st.baselineRefs[edits[i].Ref] = true
			if edits[i].Op == objstore.OpLink || edits[i].Op == objstore.OpUpdateLink || edits[i].Op == objstore.OpUnlink {
				totalTouched[ont.APIName+":"+edits[i].Target.String()] = true
				st.baselineRefs[edits[i].Target] = true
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

		summary := summarize(edits)
		summary.SkippedRules = skippedRules

		if scenarioRec != nil {
			stepEffects := effects
			if simulatedWebhook && preCommitEffect != nil {
				stepEffects = append([]PlannedEffect{*preCommitEffect}, stepEffects...)
			}
			var effectsRaw json.RawMessage
			if len(stepEffects) > 0 {
				b, merr := json.Marshal(stepEffects)
				if merr != nil {
					return nil, failAt(merr)
				}
				effectsRaw = b
			}
			keptParams, kerr := e.keepParams(st.baseCtx, ont, at, resolvedInputParams, sealedMasks)
			if kerr != nil {
				return nil, failAt(kerr)
			}
			needCopy := needsApproval
			st.entries = append(st.entries, objstore.ScenarioActionEntry{
				ScenarioID:       scenarioRec.Meta.ScenarioID,
				ActionRID:        actionRID,
				ActionType:       at.APIName,
				ActorID:          req.Actor.ID,
				OnBehalfOf:       req.Actor.OnBehalfOf,
				Parameters:       keptParams,
				Edits:            edits,
				PlannedEffects:   effectsRaw,
				RequiresApproval: &needCopy,
			})
			scenarioResults = append(scenarioResults, &ApplyResult{
				ActionRID:        actionRID,
				ScenarioID:       scenarioID,
				Status:           StatusScenarioApplied,
				OntologyVersion:  ont.Version,
				Validation:       val,
				Edits:            summary,
				SimulatedWebhook: simulatedWebhook,
			})
		} else {
			hash := requestHash(at.APIName, req.Parameters, nil)
			res := &ApplyResult{
				Status:          StatusCommitted,
				BatchID:         batchID,
				OntologyVersion: ont.Version,
				Validation:      val,
				Edits:           summary,
			}
			var phase1Check map[objstore.ObjectRef]int64
			if preCommitEffect != nil && preCommitEffect.Mode == string(spec.WebhookPreCommit) {
				phase1Check = phase1Versions
			}
			inputs = append(inputs, &CommitInput{
				Ontology:           ont,
				ActionRID:          actionRID,
				ActionType:         at.APIName,
				Actor:              req.Actor,
				IdempotencyKey:     req.IdempotencyKey,
				RequestHash:        hash,
				Parameters:         auditParams,
				Edits:              edits,
				Before:             before,
				BeforeVersions:     beforeVers,
				BeforeMarkings:     beforeMarks,
				Phase1ReadVersions: phase1Check,
				PreCommitEffect:    preCommitEffect,
				Effects:            effects,
				Result:             res,
				CausalDepth:        req.CausalDepth,
				BatchID:            batchID,
				BatchStepIndex:     idx,
			})
		}
		if len(unknown) > 0 {
			found, err := overlay.GetMany(workCtx, ont, unknown)
			if err != nil {
				return nil, failAt(err)
			}
			maps.Copy(objs, found)
		}
		overlay.applyEdits(ont, edits, objs)
		stepPKs.recordEdits(req.StepID, edits)
	}

	if parentScenarioRec != nil {
		for _, ontName := range ontStateOrder {
			st := ontStates[ontName]
			if len(st.entries) == 0 || st.scenarioRec == nil {
				continue
			}
			baselineRefList := make([]objstore.ObjectRef, 0, len(st.baselineRefs))
			for ref := range st.baselineRefs {
				if ref.Type != "" && ref.PK != "" {
					baselineRefList = append(baselineRefList, ref)
				}
			}
			var baseline map[objstore.ObjectRef]*objstore.Object
			if len(baselineRefList) > 0 {
				loaded, lerr := e.Objects.GetMany(st.baseCtx, st.ont, baselineRefList)
				if lerr != nil {
					return nil, lerr
				}
				baseline = loaded
			}
			if _, err := e.Scenarios.AppendScenarioBatchSerial(st.baseCtx, st.ont, st.scenarioRec.Meta.ScenarioID, st.entries, baseline); err != nil {
				return nil, mapScenarioErr(err)
			}
		}
		if slices.ContainsFunc(reqs, func(r ApplyRequest) bool { return r.ReturnEdits }) {
			afterOverlayByOnt := map[string]*objstore.ScenarioOverlay{}
			for _, ontName := range ontStateOrder {
				st := ontStates[ontName]
				if st.scenarioRec != nil {
					if recAfter, lerr := e.Scenarios.GetScenario(st.baseCtx, st.ont.APIName, st.scenarioRec.Meta.ScenarioID); lerr == nil && recAfter != nil {
						afterOverlayByOnt[ontName] = recAfter.Overlay
					}
				}
			}
			for i, res := range scenarioResults {
				if reqs[i].ReturnEdits && stepOnts[i] != nil {
					scCtx := objstore.WithScenarioOverlay(stepOnts[i].baseCtx, afterOverlayByOnt[stepOnts[i].ont.APIName])
					_ = e.populateReturnedEdits(scCtx, stepOnts[i].ont, reqs[i].Actor, res)
				}
			}
		}
		return scenarioResults, nil
	}

	results, err := bc.CommitBatch(baseCtx, inputs)
	if errors.Is(err, ErrIdempotencyRace) {
		if prior, perr := e.batchAnsweredBefore(baseCtx, reqs); prior != nil || perr != nil {
			return prior, perr
		}
	}
	if err != nil {
		return nil, mapCommitErr(err)
	}
	if batchID != "" {
		if bd, ok := e.Dispatcher.(BatchWritebackDispatcher); ok && bd != nil {
			wait := e.SyncWait
			if wait <= 0 {
				wait = 10 * time.Second
			}
			if derr := bd.StartBatchWriteback(baseCtx, batchID, wait); derr != nil {
				slog.WarnContext(baseCtx, "atomic batch writeback saga dispatch failed (sweeper will retry)", "batchId", batchID, "err", derr)
			}
		} else if e.Webhooks != nil {
			if serr := e.ExecuteBatchWritebackSaga(baseCtx, batchID); serr != nil {
				slog.WarnContext(baseCtx, "atomic batch writeback saga inline execution failed", "batchId", batchID, "err", serr)
			}
		}
	}
	for i, res := range results {
		nonWB := 0
		for _, ef := range inputs[i].Effects {
			if ef.Mode != ModeWriteback {
				nonWB++
			}
		}
		stepCtx := baseCtx
		stepOnt := callerOnt
		if stepOnts[i] != nil {
			stepCtx = stepOnts[i].baseCtx
			stepOnt = stepOnts[i].ont
		}
		e.dispatchSideEffects(stepCtx, res.ActionRID, nonWB)
		if reqs[i].ReturnEdits {
			if perr := e.populateReturnedEdits(stepCtx, stepOnt, reqs[i].Actor, res); perr != nil {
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
