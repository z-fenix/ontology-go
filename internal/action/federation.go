package action

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func (e *Engine) checkCompassOntologyAccess(ctx context.Context, ontName string, actor Actor) error {
	if e.Compass == nil || ontName == "" || actor.Kind == ActorService {
		return nil
	}
	subj := compassguard.Subject{
		ID:       person(actor),
		Groups:   actor.Groups,
		Markings: actor.Markings,
		IsAdmin:  isAdminActor(actor),
	}
	dec, err := e.Compass.Evaluate(ctx, subj, compassguard.KindOntology, ontName, ontName, "")
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return dec.Err()
	}
	return nil
}

// resolveFederatedOntology loads the live active compiled schema for another same-organization
// ontology and returns a clean context scoped to that ontology on main branch.
func (e *Engine) resolveFederatedOntology(ctx context.Context, targetOnt string) (context.Context, *spec.CompiledOntology, error) {
	tctx := omsclient.WithOntology(ctx, targetOnt)
	tctx = objstore.WithScenarioOverlay(tctx, nil)
	tctx = objstore.WithMainCompiled(tctx, nil)
	tctx = tenant.WithBranch(tctx, tenant.DefaultBranch)

	var (
		ont *spec.CompiledOntology
		err error
	)
	switch {
	case e.OntologyResolver != nil:
		ont, err = e.OntologyResolver(tctx, targetOnt)
	default:
		if reg, ok := e.Ontologies.(*omsclient.Registry); ok {
			reg.Allow(targetOnt)
		}
		if e.Ontologies != nil {
			ont, err = e.Ontologies.Active(tctx)
		} else {
			err = errors.New("ontology source not configured")
		}
	}
	if err != nil || ont == nil {
		return nil, nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE",
			"federated provider ontology %q is unavailable", targetOnt).Wrap(err)
	}
	return e.withBranchMain(tctx), ont, nil
}

// resolveActionTarget resolves an actionName declared on callerOnt. For local actions it returns
// (ctx, callerOnt, at, false, nil). For federated `<alias>.<remoteAction>` actions it enforces
// bilateral Compass access, loads the live provider ontology, and re-verifies the provider's live
// ontology.exports.actionTypes allow-list (failing closed with 403 FEDERATED_EXPORT_REVOKED).
func (e *Engine) resolveActionTarget(
	ctx context.Context,
	callerOnt *spec.CompiledOntology,
	actionName string,
	actor Actor,
) (targetCtx context.Context, targetOnt *spec.CompiledOntology, targetAT *spec.ActionType, isFederated bool, err error) {
	at, ok := callerOnt.ActionTypes[actionName]
	if !ok || at == nil {
		return nil, nil, nil, false, apperr.New(http.StatusNotFound, "ACTION_TYPE_NOT_FOUND", "action type %q not found", actionName)
	}
	if !at.IsFederated() {
		return ctx, callerOnt, at, false, nil
	}

	// Bilateral zero-trust Compass check on both consumer and provider ontologies.
	if err := e.checkCompassOntologyAccess(ctx, callerOnt.APIName, actor); err != nil {
		return nil, nil, nil, true, err
	}
	if err := e.checkCompassOntologyAccess(ctx, at.SourceOntology, actor); err != nil {
		return nil, nil, nil, true, err
	}

	providerCtx, providerOnt, err := e.resolveFederatedOntology(ctx, at.SourceOntology)
	if err != nil {
		return nil, nil, nil, true, err
	}
	if providerOnt.Exports == nil || !slices.Contains(providerOnt.Exports.ActionTypes, at.RemoteAPIName) {
		return nil, nil, nil, true, apperr.New(http.StatusForbidden, "FEDERATED_EXPORT_REVOKED",
			"actionType %q is no longer exported by provider ontology %q", at.RemoteAPIName, providerOnt.APIName).
			WithDetails(map[string]any{
				"consumerOntology": callerOnt.APIName,
				"providerOntology": providerOnt.APIName,
				"actionType":       actionName,
				"remoteActionType": at.RemoteAPIName,
			})
	}
	remoteAT := providerOnt.ActionTypes[at.RemoteAPIName]
	if remoteAT == nil || remoteAT.IsFederated() {
		return nil, nil, nil, true, apperr.New(http.StatusForbidden, "FEDERATED_EXPORT_REVOKED",
			"exported actionType %q no longer exists on provider ontology %q", at.RemoteAPIName, providerOnt.APIName)
	}
	return providerCtx, providerOnt, remoteAT, true, nil
}

func linkedChildScenarioError(meta objstore.ScenarioMeta) error {
	return apperr.Conflict("LINKED_CHILD_SCENARIO",
		"scenario %s is a managed cross-ontology child of parent scenario %s (%s); propose, upgrade, commit, or discard via the parent scenario",
		meta.ScenarioID, meta.ParentScenarioID, meta.ParentOntology).
		WithDetails(map[string]any{
			"scenarioId":       meta.ScenarioID,
			"parentScenarioId": meta.ParentScenarioID,
			"parentOntology":   meta.ParentOntology,
		})
}

func (e *Engine) loadOrProvisionChildScenarioForApply(
	parentRec *objstore.ScenarioRecord,
	targetCtx context.Context,
	targetOnt *spec.CompiledOntology,
	mode Mode,
) (*objstore.ScenarioRecord, error) {
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if mode == ModeValidate {
		rec, err := st.GetCrossOntologyChildScenario(targetCtx, parentRec.Meta.ScenarioID, targetOnt.APIName)
		if errors.Is(err, objstore.ErrScenarioNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, mapScenarioErr(err)
		}
		if err := e.checkScenarioSchemaCompat(targetCtx, targetOnt, rec); err != nil {
			return nil, err
		}
		return rec, nil
	}
	childRec, err := st.EnsureCrossOntologyChildScenario(targetCtx, parentRec.Meta, targetOnt.APIName, targetOnt.Version)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if childRec.Meta.Status != objstore.ScenarioOpen {
		if childRec.Meta.Status == objstore.ScenarioSchemaOutdated {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
				"linked child scenario %s (%s) is outdated due to breaking ontology schema changes",
				childRec.Meta.ScenarioID, childRec.Meta.Ontology)
		}
		return nil, apperr.New(http.StatusConflict, "SCENARIO_NOT_OPEN",
			"linked child scenario %s (%s) is %s; only OPEN scenarios accept actions",
			childRec.Meta.ScenarioID, childRec.Meta.Ontology, childRec.Meta.Status)
	}
	if err := e.checkScenarioSchemaCompat(targetCtx, targetOnt, childRec); err != nil {
		return nil, err
	}
	return childRec, nil
}

type linkedChildState struct {
	ctx  context.Context
	ont  *spec.CompiledOntology
	rec  *objstore.ScenarioRecord
	meta objstore.ScenarioMeta
}

func (e *Engine) loadLinkedChildStates(ctx context.Context, parentOntology, parentScenarioID string, actor Actor) ([]linkedChildState, error) {
	if e.Scenarios == nil {
		return nil, nil
	}
	children, err := e.Scenarios.ListCrossOntologyChildScenarios(ctx, parentOntology, parentScenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if len(children) == 0 {
		return nil, nil
	}
	sort.Slice(children, func(i, j int) bool {
		if children[i].Meta.Ontology != children[j].Meta.Ontology {
			return children[i].Meta.Ontology < children[j].Meta.Ontology
		}
		return children[i].Meta.ScenarioID < children[j].Meta.ScenarioID
	})
	states := make([]linkedChildState, 0, len(children))
	for _, crec := range children {
		if err := e.checkCompassOntologyAccess(ctx, crec.Meta.Ontology, actor); err != nil {
			return nil, err
		}
		cctx, cOnt, err := e.resolveFederatedOntology(ctx, crec.Meta.Ontology)
		if err != nil {
			return nil, err
		}
		states = append(states, linkedChildState{
			ctx:  cctx,
			ont:  cOnt,
			rec:  crec,
			meta: crec.Meta,
		})
	}
	return states, nil
}

func linkedScenarioContentDigest(parent *objstore.ScenarioRecord, children []linkedChildState) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s/%d", parent.Meta.ScenarioID, parent.Meta.BaseOntologyVer)
	for _, step := range parent.Actions {
		fmt.Fprintf(h, "/%s", step.ActionRID)
	}
	for _, ch := range children {
		fmt.Fprintf(h, "|%s:%s/%d", ch.meta.Ontology, ch.rec.Meta.ScenarioID, ch.rec.Meta.BaseOntologyVer)
		for _, step := range ch.rec.Actions {
			fmt.Fprintf(h, "/%s", step.ActionRID)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (e *Engine) linkedScenarioStages(ctx context.Context, parentOnt *spec.CompiledOntology, parentRec *objstore.ScenarioRecord, children []linkedChildState) ([]RequestStage, error) {
	stages, err := e.scenarioStages(ctx, parentOnt, parentRec)
	if err != nil {
		return nil, err
	}
	for _, ch := range children {
		childStages, err := e.scenarioStages(ch.ctx, ch.ont, ch.rec)
		if err != nil {
			return nil, err
		}
		for _, st := range childStages {
			known := false
			for _, o := range stages {
				known = known || reflect.DeepEqual(o, st)
			}
			if !known {
				stages = append(stages, st)
			}
		}
	}
	return stages, nil
}

// commitLinkedScenarios atomically commits a parent Scenario and all its 1:1 cross-ontology child
// Scenarios in a single PostgreSQL transaction (enforcing schema compatibility, optimistic _version
// locks, merged approvals, WRITEBACK replay/compensation, and bilateral CRITICAL invariants).
func (e *Engine) commitLinkedScenarios(
	ctx context.Context,
	parentOnt *spec.CompiledOntology,
	parentRec *objstore.ScenarioRecord,
	children []linkedChildState,
	actor Actor,
	approved *scenarioApproval,
) (*CommitScenarioResult, error) {
	st := e.Scenarios

	type preparedUnit struct {
		ctx      context.Context
		ont      *spec.CompiledOntology
		rec      *objstore.ScenarioRecord
		edits    []objstore.Edit
		before   map[objstore.ObjectRef]map[string]any
		beforeV  map[objstore.ObjectRef]int64
		beforeM  map[objstore.ObjectRef][]string
		merges   []ScenarioMergeLedgerStep
		effects  []PlannedEffect
		wbs      []PlannedEffect
		promoted map[string]string
		actionID string
	}

	units := make([]preparedUnit, 0, 1+len(children))
	fedOverlays := make(map[string]*objstore.ScenarioOverlay, 1+len(children))
	fedOverlays[parentOnt.APIName] = parentRec.Overlay
	for _, ch := range children {
		fedOverlays[ch.ont.APIName] = ch.rec.Overlay
	}

	allPairs := make([]struct {
		ctx context.Context
		ont *spec.CompiledOntology
		rec *objstore.ScenarioRecord
	}, 0, 1+len(children))
	allPairs = append(allPairs, struct {
		ctx context.Context
		ont *spec.CompiledOntology
		rec *objstore.ScenarioRecord
	}{ctx: ctx, ont: parentOnt, rec: parentRec})
	for _, ch := range children {
		if ch.rec.Meta.Status == objstore.ScenarioSchemaOutdated {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
				"linked child scenario %s (%s) is outdated due to breaking ontology schema changes",
				ch.rec.Meta.ScenarioID, ch.ont.APIName)
		}
		if ch.rec.Meta.Status != objstore.ScenarioOpen && ch.rec.Meta.Status != objstore.ScenarioPendingApproval {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
				"linked child scenario %s (%s) is %s; only OPEN or PENDING_APPROVAL scenarios can be committed",
				ch.rec.Meta.ScenarioID, ch.ont.APIName, ch.rec.Meta.Status)
		}
		if err := e.checkScenarioSchemaCompat(ch.ctx, ch.ont, ch.rec); err != nil {
			return nil, err
		}
		allPairs = append(allPairs, struct {
			ctx context.Context
			ont *spec.CompiledOntology
			rec *objstore.ScenarioRecord
		}{ctx: ch.ctx, ont: ch.ont, rec: ch.rec})
	}

	var allEditsForSummary []objstore.Edit
	var allWritebacks []PlannedEffect
	_, isPG := e.Committer.(*PGCommitter)

	for _, pair := range allPairs {
		var touchedRefs []objstore.ObjectRef
		if pair.rec.Overlay != nil {
			for _, typ := range pair.rec.Overlay.TouchedTypes() {
				for pk := range pair.rec.Overlay.Objects[typ] {
					touchedRefs = append(touchedRefs, objstore.ObjectRef{Type: typ, PK: pk})
				}
			}
		}
		baselineObjs, err := e.Objects.GetMany(pair.ctx, pair.ont, touchedRefs)
		if err != nil {
			return nil, err
		}
		if pair.rec.Overlay != nil {
			for _, typ := range pair.rec.Overlay.TouchedTypes() {
				for pk, item := range pair.rec.Overlay.Objects[typ] {
					ref := objstore.ObjectRef{Type: typ, PK: pk}
					base := baselineObjs[ref]
					if item.BaseVersion == 0 {
						if base != nil && !base.Deleted {
							return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
								"object %s.%s was created concurrently in baseline (version %d)", pair.ont.APIName, ref, base.Version).
								WithDetails(map[string]any{"ontology": pair.ont.APIName, "object": ref.String(), "expectedVersion": 0, "actualVersion": base.Version})
						}
					} else {
						if base == nil || base.Deleted {
							return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
								"object %s.%s was deleted concurrently in baseline (expected version %d)", pair.ont.APIName, ref, item.BaseVersion).
								WithDetails(map[string]any{"ontology": pair.ont.APIName, "object": ref.String(), "expectedVersion": item.BaseVersion})
						}
						if base.Version != item.BaseVersion {
							return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
								"object %s.%s changed concurrently in baseline (expected version %d, actual %d)",
								pair.ont.APIName, ref, item.BaseVersion, base.Version).
								WithDetails(map[string]any{"ontology": pair.ont.APIName, "object": ref.String(), "expectedVersion": item.BaseVersion, "actualVersion": base.Version})
						}
					}
				}
			}
		}
		edits := objstore.CoalesceScenarioEdits(pair.ont, pair.rec.Overlay)
		allEditsForSummary = append(allEditsForSummary, edits...)

		var before map[objstore.ObjectRef]map[string]any
		var beforeVers map[objstore.ObjectRef]int64
		var beforeMarks map[objstore.ObjectRef][]string
		if len(edits) > 0 {
			before, beforeVers, beforeMarks, err = e.checkEditsDetailed(pair.ctx, pair.ont, nil, edits, baselineObjs, actor)
			if err != nil {
				return nil, err
			}
			if e.Attachments != nil {
				if err := e.Attachments.ValidateEdits(pair.ctx, pair.ont, pair.rec.Meta.CreatedBy, edits); err != nil {
					return nil, err
				}
			}
		}

		var wbs, postEffects []PlannedEffect
		var merges []ScenarioMergeLedgerStep
		for _, step := range pair.rec.Actions {
			if step.ActionType == notAnAction {
				otName, _ := step.Parameters["objectType"].(string)
				targetPK, _ := step.Parameters["targetPk"].(string)
				reason, _ := step.Parameters["reason"].(string)
				var sourcePKs []string
				if rawSrc, ok := step.Parameters["sourcePks"].([]any); ok {
					for _, x := range rawSrc {
						if s := strings.TrimSpace(fmt.Sprint(x)); s != "" {
							sourcePKs = append(sourcePKs, s)
						}
					}
				}
				fieldRes, _ := step.Parameters["fieldResolutions"].(map[string]any)
				if otName != "" && targetPK != "" && len(sourcePKs) > 0 {
					merges = append(merges, ScenarioMergeLedgerStep{
						ObjectType:       otName,
						TargetPK:         targetPK,
						SourcePKs:        sourcePKs,
						Reason:           reason,
						FieldResolutions: fieldRes,
					})
				}
			}
			if len(step.PlannedEffects) == 0 {
				continue
			}
			var stepEffects []PlannedEffect
			if err := exactjson.Unmarshal(step.PlannedEffects, &stepEffects); err != nil {
				return nil, fmt.Errorf("decode scenario %s step %d effects: %w", pair.rec.Meta.ScenarioID, step.Seq, err)
			}
			for _, ef := range stepEffects {
				ef.Name = fmt.Sprintf("%s:step%d:%s", pair.ont.APIName, step.Seq, ef.Name)
				if ef.Mode == ModeWriteback {
					wbs = append(wbs, ef)
				} else {
					postEffects = append(postEffects, ef)
				}
			}
		}
		allWritebacks = append(allWritebacks, wbs...)

		var promoted map[string]string
		if !isPG && e.CodeGen != nil && len(edits) > 0 {
			promoted, err = promoteDraftEdits(pair.ctx, nil, pair.ont, e.CodeGen, edits)
			if err != nil {
				return nil, err
			}
		}
		units = append(units, preparedUnit{
			ctx:      pair.ctx,
			ont:      pair.ont,
			rec:      pair.rec,
			edits:    edits,
			before:   before,
			beforeV:  beforeVers,
			beforeM:  beforeMarks,
			merges:   merges,
			effects:  postEffects,
			wbs:      wbs,
			promoted: promoted,
			actionID: newActionRID(),
		})
	}

	// Unified multi-ontology approval check.
	digest := linkedScenarioContentDigest(parentRec, children)
	if approved == nil {
		if res, err := e.requestLinkedScenarioApproval(ctx, parentOnt, parentRec, children, actor, allEditsForSummary, digest); res != nil || err != nil {
			return res, err
		}
	} else if approved.ContentDigest != digest {
		return nil, apperr.Conflict("APPROVAL_VERSION_CONFLICT", "scenario %s (or linked child scenario) changed while awaiting approval", parentRec.Meta.ScenarioID)
	}
	approver := actor.ID
	if approved != nil {
		approver = approved.Approver
	}

	// Evaluate CRITICAL cross-object invariants across parent + every linked child ontology with federated overlays.
	var failedInvariants []ScenarioInvariantCheckResult
	for _, u := range units {
		uCtx := objstore.WithFederatedScenarioOverlays(u.ctx, fedOverlays)
		invChecks, err := e.evaluateScenarioInvariants(uCtx, u.ont, u.rec.Overlay, actor, true)
		if err != nil {
			return nil, err
		}
		for _, chk := range invChecks {
			if !chk.Passed {
				failedInvariants = append(failedInvariants, chk)
			}
		}
	}
	if len(failedInvariants) > 0 {
		return nil, scenarioInvariantError(failedInvariants)
	}

	if len(allWritebacks) > 0 {
		if e.Webhooks == nil {
			return nil, apperr.New(http.StatusNotImplemented, "WRITEBACK_NOT_SUPPORTED",
				"linked scenario %s has %d queued WRITEBACK webhook(s) but no webhook executor is configured",
				parentRec.Meta.ScenarioID, len(allWritebacks))
		}
		if err := e.replayScenarioWritebacks(ctx, units[0].actionID, allWritebacks); err != nil {
			return nil, err
		}
	}

	inputs := make([]*CommitInput, 0, len(units))
	for _, u := range units {
		actTypeName := scenarioCommitAction
		if len(u.rec.Actions) == 1 {
			actTypeName = u.rec.Actions[0].ActionType
		}
		params := map[string]any{
			"scenarioId":       u.rec.Meta.ScenarioID,
			"parentScenarioId": parentRec.Meta.ScenarioID,
			"steps":            len(u.rec.Actions),
		}
		res := &ApplyResult{
			ActionRID:       u.actionID,
			ScenarioID:      u.rec.Meta.ScenarioID,
			Status:          StatusCommitted,
			OntologyVersion: u.ont.Version,
			Validation:      Validation{Result: StatusValid, Criteria: []CriterionResult{}},
			Edits:           summarize(u.edits),
			PromotedCodes:   u.promoted,
		}
		inputs = append(inputs, &CommitInput{
			Ontology:       u.ont,
			ActionRID:      u.actionID,
			ActionType:     actTypeName,
			Actor:          actor,
			RequestHash:    requestHash(actTypeName, params, nil),
			Parameters:     params,
			Edits:          u.edits,
			Before:         u.before,
			BeforeVersions: u.beforeV,
			BeforeMarkings: u.beforeM,
			Effects:        u.effects,
			Result:         res,
			ScenarioID:     u.rec.Meta.ScenarioID,
			ScenarioActor:  approver,
			ScenarioMerges: u.merges,
		})
	}

	var results []*ApplyResult
	var commitErr error
	if bc, ok := e.Committer.(BatchCommitter); ok {
		results, commitErr = bc.CommitBatch(ctx, inputs)
	} else {
		results = make([]*ApplyResult, 0, len(inputs))
		for _, in := range inputs {
			r, err := e.Committer.Commit(ctx, in)
			if err != nil {
				commitErr = err
				break
			}
			results = append(results, r)
		}
	}
	if commitErr != nil {
		if len(allWritebacks) > 0 && e.Webhooks != nil {
			compErr := e.compensateScenarioWritebacks(ctx, units[0].actionID, allWritebacks)
			mapped := mapCommitErr(commitErr)
			if compErr != nil {
				return nil, apperr.New(http.StatusConflict, "WRITEBACK_INCONSISTENT",
					"commit failed (%v) and compensation failed (%v)", mapped, compErr)
			}
			return nil, mapped
		}
		return nil, mapCommitErr(commitErr)
	}

	for i, res := range results {
		e.dispatchSideEffects(units[i].ctx, res.ActionRID, len(units[i].effects))
		if !isPG && e.Attachments != nil && len(units[i].edits) > 0 {
			_ = e.Attachments.BindEdits(units[i].ctx, units[i].ont, units[i].rec.Meta.CreatedBy, units[i].edits)
		}
	}

	var parentMeta *objstore.ScenarioMeta
	if isPG {
		if latest, gerr := st.GetScenario(ctx, parentOnt.APIName, parentRec.Meta.ScenarioID); gerr == nil && latest != nil && latest.Meta.Status == objstore.ScenarioCommitted {
			m := latest.Meta
			parentMeta = &m
		}
	}
	if parentMeta == nil {
		var uerr error
		parentMeta, uerr = st.UpdateScenarioStatus(ctx, parentOnt.APIName, parentRec.Meta.ScenarioID,
			[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval},
			objstore.ScenarioCommitted, approver, results[0].ActionRID)
		if uerr != nil {
			return nil, mapScenarioErr(uerr)
		}
		for i := 1; i < len(units); i++ {
			_, _ = st.UpdateScenarioStatus(units[i].ctx, units[i].ont.APIName, units[i].rec.Meta.ScenarioID,
				[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval},
				objstore.ScenarioCommitted, approver, results[i].ActionRID)
		}
	}

	linkedCommits := make(map[string]*ApplyResult, len(children))
	for i := 1; i < len(results); i++ {
		results[i].ScenarioID = units[i].rec.Meta.ScenarioID
		linkedCommits[units[i].ont.APIName] = results[i]
	}
	results[0].ScenarioID = parentRec.Meta.ScenarioID
	return &CommitScenarioResult{
		Scenario:      *parentMeta,
		Commit:        results[0],
		LinkedCommits: linkedCommits,
	}, nil
}
