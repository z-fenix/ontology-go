package action

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	MaxSweepGridAxes     = 3
	MaxSweepGridVariants = 12
)

// ScenarioSweepAxis defines one swept action parameter and the candidate values to explore.
type ScenarioSweepAxis struct {
	Parameter string `json:"parameter"`
	Values    []any  `json:"values"`
}

// ScenarioSweepObjective configures optimization direction ("maximize" or "minimize") for a KPI metric during Pareto ranking.
type ScenarioSweepObjective struct {
	MetricID  string `json:"metricId"`
	Direction string `json:"direction"` // maximize (default) | minimize
}

// ScenarioSweepRequest evaluates a bounded Cartesian parameter grid (1..3 axes, <= 12 variants) in memory by default.
type ScenarioSweepRequest struct {
	NamePrefix      string                      `json:"namePrefix,omitempty"`
	BaseScenarioID  string                      `json:"baseScenarioId,omitempty"`
	ActionType      string                      `json:"actionType"`
	FixedParameters map[string]any              `json:"fixedParameters,omitempty"`
	GridParameters  []ScenarioSweepAxis         `json:"gridParameters"`
	Metrics         []ScenarioCompareMetricSpec `json:"metrics,omitempty"`
	Objectives      []ScenarioSweepObjective    `json:"objectives,omitempty"`
	Ephemeral       *bool                       `json:"ephemeral,omitempty"` // default true (zero DB writes)
	PersistTopK     int                         `json:"persistTopK,omitempty"`
}

// ScenarioSweepVariant summarizes one evaluated parameter combination, its validation status, KPIs, and Pareto optimality.
type ScenarioSweepVariant struct {
	VariantIndex       int                   `json:"variantIndex"`
	Name               string                `json:"name"`
	GridValues         map[string]any        `json:"gridValues"`
	Parameters         map[string]any        `json:"parameters"`
	Valid              bool                  `json:"valid"`
	Validation         Validation            `json:"validation"`
	ViolatedCode       string                `json:"violatedCode,omitempty"`
	ErrorMessage       string                `json:"errorMessage,omitempty"`
	ScenarioID         string                `json:"scenarioId,omitempty"`
	Status             string                `json:"status"` // EPHEMERAL | OPEN | INVALID
	StepCount          int                   `json:"stepCount"`
	Summary            EditSummary           `json:"summary"`
	ImpactedByType     map[string]int        `json:"impactedByType"`
	PendingEffectCount int                   `json:"pendingEffectCount"`
	Metrics            []ScenarioMetricValue `json:"metrics"`
	IsParetoOptimal    bool                  `json:"isParetoOptimal"`
}

// ScenarioSweepResult is returned by POST /api/v1/ontologies/{ont}/scenarios/sweep and is isomorphic to CompareScenariosResult.
type ScenarioSweepResult struct {
	Ontology        string                      `json:"ontology"`
	OntologyVersion int64                       `json:"ontologyVersion"`
	BaseScenarioID  string                      `json:"baseScenarioId,omitempty"`
	ActionType      string                      `json:"actionType"`
	Ephemeral       bool                        `json:"ephemeral"`
	TotalVariants   int                         `json:"totalVariants"`
	ValidVariants   int                         `json:"validVariants"`
	Metrics         []ScenarioCompareMetricSpec `json:"metrics"`
	Variants        []ScenarioSweepVariant      `json:"variants"`
	Scenarios       []ScenarioCompareColumn     `json:"scenarios"`
	ObjectDiffs     []ScenarioObjectDiffRow     `json:"objectDiffs"`
}

// MaterializeScenarioSweepRequest promotes one ephemeral parameter-sweep combination into a persisted OPEN Scenario.
type MaterializeScenarioSweepRequest struct {
	Name           string         `json:"name"`
	Description    string         `json:"description,omitempty"`
	Visibility     string         `json:"visibility,omitempty"`
	BaseScenarioID string         `json:"baseScenarioId,omitempty"`
	ActionType     string         `json:"actionType"`
	Parameters     map[string]any `json:"parameters"`
}

type simulatedSweepRun struct {
	overlay    *objstore.ScenarioOverlay
	entry      objstore.ScenarioActionEntry
	validation Validation
	summary    EditSummary
	effects    []PlannedEffect
}

func cloneScenarioOverlayDeep(in *objstore.ScenarioOverlay) *objstore.ScenarioOverlay {
	out := &objstore.ScenarioOverlay{
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{},
		Links:   map[string][]objstore.ScenarioLinkOverlay{},
	}
	if in == nil {
		return out
	}
	out.ScenarioID = in.ScenarioID
	for typ, byPK := range in.Objects {
		out.Objects[typ] = make(map[string]objstore.ScenarioObjectOverlay, len(byPK))
		for pk, item := range byPK {
			cp := item
			cp.BaseProps = cloneAnyMap(item.BaseProps)
			cp.PropsDelta = cloneAnyMap(item.PropsDelta)
			cp.FullProps = cloneAnyMap(item.FullProps)
			cp.Markings = slices.Clone(item.Markings)
			out.Objects[typ][pk] = cp
		}
	}
	for lt, list := range in.Links {
		cpList := make([]objstore.ScenarioLinkOverlay, len(list))
		for i, lo := range list {
			cp := lo
			cp.Props = cloneAnyMap(lo.Props)
			cpList[i] = cp
		}
		out.Links[lt] = cpList
	}
	return out
}

// simulateActionInMemory evaluates one action invocation against a cloned ScenarioOverlay without touching DB tables.
func (e *Engine) simulateActionInMemory(
	baseCtx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	actor Actor,
	startOverlay *objstore.ScenarioOverlay,
	params map[string]any,
) (*simulatedSweepRun, error) {
	simOverlay := cloneScenarioOverlayDeep(startOverlay)
	simCtx := objstore.WithScenarioOverlay(baseCtx, simOverlay)

	rp, err := resolveParams(ont, at, params)
	if err != nil {
		return nil, err
	}
	env, criteria, err := e.compiledAction(ont, at)
	if err != nil {
		return nil, err
	}
	refs := rp.allRefs()
	objs, err := e.loader(simCtx).GetMany(simCtx, ont, refs)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		obj, ok := objs[ref]
		if !ok {
			return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
		}
		if ot := ont.ObjectTypes[ref.Type]; ot != nil {
			if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) || !authz.SatisfiesMarkings(actor.Markings, obj.Markings) {
				return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
			}
			if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
				if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
					return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
				}
			}
			if ot.Authz != nil {
				ok, aerr := e.allowed(simCtx, actor, "viewer", authz.ObjectName(simCtx, ot.Authz.FGAType, ref.PK))
				if aerr != nil {
					return nil, aerr
				}
				if !ok {
					return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
				}
			}
		}
	}

	if at.Permission != nil {
		ref := rp.refs[spec.ParamRef(at.Permission.On)]
		ot := ont.ObjectTypes[ref.Type]
		if ot == nil || ot.Authz == nil {
			return nil, apperr.New(http.StatusInternalServerError, "INTERNAL", "permission target %s has no authz binding", ref.Type)
		}
		ok, aerr := e.allowed(simCtx, actor, at.Permission.Relation, authz.ObjectName(simCtx, ot.Authz.FGAType, ref.PK))
		if aerr != nil {
			return nil, aerr
		}
		if !ok {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to run %s on %s", at.APIName, ref)
		}
	}

	vars := celVars(ont, at, rp, objs, actor)
	if err := e.attachLinks(simCtx, ont, at, actor, rp, objs, vars); err != nil {
		return nil, err
	}
	val, err := e.evalSubmissionCriteria(simCtx, ont, at, criteria, vars, rp, objs, actor)
	if err != nil {
		return nil, err
	}
	if val.Result != StatusValid {
		details := map[string]any{"criteria": val.Criteria}
		if len(val.ParameterErrors) > 0 {
			details["parameterErrors"] = val.ParameterErrors
		}
		return &simulatedSweepRun{validation: val}, apperr.New(http.StatusUnprocessableEntity, "SUBMISSION_CRITERIA_FAILED", "%s", firstFailure(val)).
			WithDetails(details)
	}

	edits, _, err := e.buildEdits(simCtx, ont, at, env, vars, rp, objs, actor)
	if err != nil {
		return nil, err
	}
	if !hasWriteback(at) {
		for _, ed := range edits {
			if ed.Op == objstore.OpCreate || ed.Op == objstore.OpModify || ed.Op == objstore.OpCreateOrModify || ed.Op == objstore.OpDelete {
				if ot := ont.ObjectTypes[ed.Ref.Type]; ot != nil && ot.IsVirtualTable() {
					return nil, apperr.Conflict("VIRTUAL_OBJECT_READ_ONLY",
						"virtual object type %q is read-only unless the action declares an external WRITEBACK effect", ot.APIName)
				}
			}
		}
	}
	if err := e.resolveUpsertEdits(simCtx, ont, at, edits, objs, actor); err != nil {
		return nil, err
	}
	if err := e.resolveObjectifiedLinkEdits(simCtx, ont, at, edits, objs, actor); err != nil {
		return nil, err
	}
	if err := e.resolveAutoIDs(simCtx, ont, edits, true); err != nil {
		return nil, err
	}
	if _, _, _, err := e.checkEditsDetailed(simCtx, ont, at, edits, objs, actor); err != nil {
		return nil, err
	}
	sealedMasks, err := e.sealCipherEdits(simCtx, ont, edits, objs, actor)
	if err != nil {
		return nil, err
	}
	keptParams, err := e.keepParams(simCtx, ont, at, params, sealedMasks)
	if err != nil {
		return nil, err
	}
	effects, err := planEffects(ont, at, env, vars)
	if err != nil {
		return nil, err
	}
	var effectsRaw json.RawMessage
	if len(effects) > 0 {
		effectsRaw, _ = json.Marshal(effects)
	}
	needApproval, err := e.shouldRequireApproval(ont, at, vars)
	if err != nil {
		return nil, err
	}

	foldRefs := make([]objstore.ObjectRef, 0, len(edits))
	for _, ed := range edits {
		foldRefs = append(foldRefs, ed.Ref)
		if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
			foldRefs = append(foldRefs, ed.Target)
		}
	}
	foldBase := map[objstore.ObjectRef]*objstore.Object{}
	if len(foldRefs) > 0 && e.Objects != nil {
		if lb, berr := e.Objects.GetMany(baseCtx, ont, foldRefs); berr != nil {
			return nil, berr
		} else {
			foldBase = lb
		}
	}
	_, _, nextOv, err := objstore.FoldScenarioEdits(ont, simOverlay, edits, foldBase)
	if err != nil {
		return nil, mapCommitErr(err)
	}

	entry := objstore.ScenarioActionEntry{
		ActionRID:        "ri.action.sim-" + uuid.NewString(),
		ActionType:       at.APIName,
		ActorID:          actor.ID,
		OnBehalfOf:       actor.OnBehalfOf,
		Parameters:       keptParams,
		Edits:            edits,
		PlannedEffects:   effectsRaw,
		RequiresApproval: &needApproval,
	}
	return &simulatedSweepRun{
		overlay:    nextOv,
		entry:      entry,
		validation: val,
		summary:    summarize(edits),
		effects:    effects,
	}, nil
}

func expandSweepGrid(axes []ScenarioSweepAxis) []map[string]any {
	combos := []map[string]any{{}}
	for _, ax := range axes {
		next := make([]map[string]any, 0, len(combos)*len(ax.Values))
		for _, prev := range combos {
			for _, v := range ax.Values {
				cp := cloneAnyMap(prev)
				cp[ax.Parameter] = v
				next = append(next, cp)
			}
		}
		combos = next
	}
	return combos
}

func computeParetoOptimalVariants(variants []ScenarioSweepVariant, metrics []ScenarioCompareMetricSpec, objectives []ScenarioSweepObjective) {
	dirByMetric := map[string]string{}
	for _, o := range objectives {
		d := strings.ToLower(strings.TrimSpace(o.Direction))
		if d == "minimize" {
			dirByMetric[strings.TrimSpace(o.MetricID)] = "minimize"
		} else {
			dirByMetric[strings.TrimSpace(o.MetricID)] = "maximize"
		}
	}
	validIndices := make([]int, 0, len(variants))
	for i := range variants {
		if variants[i].Valid {
			validIndices = append(validIndices, i)
		}
	}
	if len(validIndices) == 0 {
		return
	}
	if len(metrics) == 0 {
		for _, idx := range validIndices {
			variants[idx].IsParetoOptimal = true
		}
		return
	}

	score := func(v ScenarioSweepVariant, mIdx int) float64 {
		if mIdx >= len(v.Metrics) {
			return 0
		}
		val := v.Metrics[mIdx].ScenarioVal
		if dirByMetric[metrics[mIdx].ID] == "minimize" {
			return -val
		}
		return val
	}

	const eps = 1e-9
	for _, i := range validIndices {
		dominated := false
		for _, j := range validIndices {
			if i == j {
				continue
			}
			allGE := true
			anyGT := false
			for mIdx := range metrics {
				si := score(variants[i], mIdx)
				sj := score(variants[j], mIdx)
				if sj < si-eps {
					allGE = false
					break
				}
				if sj > si+eps {
					anyGT = true
				}
			}
			if allGE && anyGT {
				dominated = true
				break
			}
		}
		variants[i].IsParetoOptimal = !dominated
	}
}

// SweepScenarioParameters evaluates a bounded What-If parameter grid (1..3 axes, <= 12 Cartesian combinations)
// in memory by default (`ephemeral: true`), computing KPIs, object diffs, and multi-objective Pareto optimality.
func (e *Engine) SweepScenarioParameters(ctx context.Context, ontology string, actor Actor, req ScenarioSweepRequest) (*ScenarioSweepResult, error) {
	baseCtx := actorCtx(ctx, actor)
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	actionName := strings.TrimSpace(req.ActionType)
	if actionName == "" {
		return nil, apperr.BadRequest("INVALID_SWEEP_GRID", "actionType is required")
	}
	if len(req.GridParameters) == 0 {
		return nil, apperr.BadRequest("INVALID_SWEEP_GRID", "gridParameters must define 1..3 parameter axes")
	}
	if len(req.GridParameters) > MaxSweepGridAxes {
		return nil, apperr.New(http.StatusUnprocessableEntity, "SWEEP_GRID_TOO_LARGE",
			"parameter sweep supports at most %d grid axes; got %d", MaxSweepGridAxes, len(req.GridParameters))
	}
	if req.PersistTopK < 0 || req.PersistTopK > MaxSweepGridVariants {
		return nil, apperr.BadRequest("INVALID_SWEEP_GRID", "persistTopK must be between 0 and %d", MaxSweepGridVariants)
	}

	ephemeral := true
	if req.Ephemeral != nil {
		ephemeral = *req.Ephemeral
	}

	var baseRec *objstore.ScenarioRecord
	branch := tenant.BranchFrom(baseCtx)
	if baseID := strings.TrimSpace(req.BaseScenarioID); baseID != "" {
		st, err := e.requireScenarios()
		if err != nil {
			return nil, err
		}
		rec, err := st.GetScenario(e.withBranchMain(baseCtx), ontology, baseID)
		if err != nil {
			return nil, mapScenarioErr(err)
		}
		if _, _, err := e.requireScenarioRole(e.withBranchMain(baseCtx), actor, rec.Meta, objstore.ScenarioRoleViewer); err != nil {
			return nil, err
		}
		if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
				"base scenario %s is %s; only OPEN or PENDING_APPROVAL scenarios can be swept", baseID, rec.Meta.Status)
		}
		if rec.Overlay != nil {
			for _, typ := range rec.Overlay.TouchedTypes() {
				for pk, item := range rec.Overlay.Objects[typ] {
					if len(item.Markings) > 0 && !authz.SatisfiesMarkings(actor.Markings, item.Markings) {
						missing := authz.MissingMarkings(actor.Markings, item.Markings)
						return nil, authz.MarkingForbiddenError("MARKING_REQUIRED",
							fmt.Sprintf("sweeping base scenario %s requires CBAC markings %v on %s/%s", baseID, missing, typ, pk),
							missing, typ, pk)
					}
				}
			}
		}
		baseRec = rec
		branch = tenant.NormalizeBranch(rec.Meta.BranchName)
	}
	branchCtx := tenant.WithBranch(baseCtx, branch)
	ont, err := e.resolveOntology(branchCtx, nil)
	if err != nil {
		return nil, err
	}
	if baseRec != nil {
		if err := e.checkScenarioSchemaCompat(branchCtx, ont, baseRec); err != nil {
			return nil, err
		}
	}

	at := ont.ActionTypes[actionName]
	if at == nil {
		return nil, apperr.New(http.StatusNotFound, "ACTION_NOT_FOUND", "unknown action type %q", actionName)
	}
	if !e.actorMayRunAction(actor, at) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to invoke action %q", actionName)
	}

	// Validate axes & enforce Cartesian product hard guardrail <= 12.
	seenAxis := map[string]bool{}
	totalVariants := 1
	for i, ax := range req.GridParameters {
		pname := strings.TrimSpace(ax.Parameter)
		if pname == "" {
			return nil, apperr.BadRequest("INVALID_SWEEP_GRID", "gridParameters[%d].parameter is required", i)
		}
		if seenAxis[pname] {
			return nil, apperr.BadRequest("INVALID_SWEEP_GRID", "duplicate grid parameter %q", pname)
		}
		if _, ok := at.Parameters[pname]; !ok {
			return nil, apperr.BadRequest("UNKNOWN_PARAMETER", "grid parameter %q is not declared on action %q", pname, actionName)
		}
		if len(ax.Values) == 0 {
			return nil, apperr.BadRequest("INVALID_SWEEP_GRID", "grid parameter %q must provide at least 1 value", pname)
		}
		seenAxis[pname] = true
		if totalVariants > MaxSweepGridVariants/len(ax.Values) && totalVariants*len(ax.Values) > MaxSweepGridVariants {
			return nil, apperr.New(http.StatusUnprocessableEntity, "SWEEP_GRID_TOO_LARGE",
				"parameter sweep Cartesian grid exceeds maxVariants = %d", MaxSweepGridVariants).WithDetails(map[string]any{
				"maxVariants": MaxSweepGridVariants,
			})
		}
		totalVariants *= len(ax.Values)
		if totalVariants > MaxSweepGridVariants {
			return nil, apperr.New(http.StatusUnprocessableEntity, "SWEEP_GRID_TOO_LARGE",
				"parameter sweep Cartesian grid produces %d variants, exceeding maxVariants = %d",
				totalVariants, MaxSweepGridVariants).WithDetails(map[string]any{
				"requestedVariants": totalVariants,
				"maxVariants":       MaxSweepGridVariants,
			})
		}
	}

	combos := expandSweepGrid(req.GridParameters)
	prefix := strings.TrimSpace(req.NamePrefix)
	if prefix == "" {
		prefix = actionName
	}

	var startOverlay *objstore.ScenarioOverlay
	baseStepCount := 0
	if baseRec != nil {
		startOverlay = baseRec.Overlay
		baseStepCount = len(baseRec.Actions)
	}

	runs := make([]*simulatedSweepRun, len(combos))
	variants := make([]ScenarioSweepVariant, len(combos))
	refSet := map[objstore.ObjectRef]bool{}
	touchedFieldsByRef := map[objstore.ObjectRef]map[string]bool{}
	overlayByVariant := make([]map[objstore.ObjectRef]objstore.ScenarioObjectOverlay, len(combos))
	validCount := 0

	for i, gv := range combos {
		merged := cloneAnyMap(req.FixedParameters)
		if merged == nil {
			merged = map[string]any{}
		}
		labelParts := make([]string, 0, len(req.GridParameters))
		for _, ax := range req.GridParameters {
			v := gv[ax.Parameter]
			merged[ax.Parameter] = v
			labelParts = append(labelParts, fmt.Sprintf("%s=%v", ax.Parameter, v))
		}
		vName := fmt.Sprintf("%s [%s]", prefix, strings.Join(labelParts, ", "))

		sim, serr := e.simulateActionInMemory(branchCtx, ont, at, actor, startOverlay, merged)
		if serr != nil {
			ae := apperr.As(serr)
			// System / authorization failures abort the whole sweep cleanly.
			if ae.HTTPStatus == http.StatusForbidden || ae.HTTPStatus == http.StatusUnauthorized || ae.HTTPStatus >= 500 {
				return nil, serr
			}
			val := Validation{Result: "INVALID", Criteria: []CriterionResult{}}
			if sim != nil && len(sim.validation.Criteria) > 0 {
				val = sim.validation
			}
			variants[i] = ScenarioSweepVariant{
				VariantIndex:   i,
				Name:           vName,
				GridValues:     gv,
				Parameters:     merged,
				Valid:          false,
				Validation:     val,
				ViolatedCode:   ae.Code,
				ErrorMessage:   ae.Message,
				Status:         "INVALID",
				StepCount:      baseStepCount,
				ImpactedByType: map[string]int{},
				Metrics:        []ScenarioMetricValue{},
			}
			continue
		}

		validCount++
		runs[i] = sim
		ovMap := map[objstore.ObjectRef]objstore.ScenarioObjectOverlay{}
		byType := map[string]int{}
		if sim.overlay != nil {
			for _, typ := range sim.overlay.TouchedTypes() {
				for pk, item := range sim.overlay.Objects[typ] {
					ref := objstore.ObjectRef{Type: typ, PK: pk}
					ovMap[ref] = item
					refSet[ref] = true
					byType[typ]++
					if touchedFieldsByRef[ref] == nil {
						touchedFieldsByRef[ref] = map[string]bool{}
					}
					for k := range item.PropsDelta {
						touchedFieldsByRef[ref][k] = true
					}
					if item.Op == objstore.OpCreate {
						for k := range item.FullProps {
							touchedFieldsByRef[ref][k] = true
						}
					}
				}
			}
		}
		overlayByVariant[i] = ovMap
		variants[i] = ScenarioSweepVariant{
			VariantIndex:       i,
			Name:               vName,
			GridValues:         gv,
			Parameters:         merged,
			Valid:              true,
			Validation:         sim.validation,
			Status:             "EPHEMERAL",
			StepCount:          baseStepCount + 1,
			Summary:            sim.summary,
			ImpactedByType:     byType,
			PendingEffectCount: len(sim.effects),
		}
	}

	refs := make([]objstore.ObjectRef, 0, len(refSet))
	for r := range refSet {
		refs = append(refs, r)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Type != refs[j].Type {
			return refs[i].Type < refs[j].Type
		}
		return refs[i].PK < refs[j].PK
	})
	baselineMap := map[objstore.ObjectRef]*objstore.Object{}
	if len(refs) > 0 && e.Objects != nil {
		loaded, lerr := e.Objects.GetMany(branchCtx, ont, refs)
		if lerr != nil {
			return nil, lerr
		}
		baselineMap = loaded
	}

	metrics := req.Metrics
	if len(metrics) == 0 {
		metrics = inferCompareMetrics(ont, refs, touchedFieldsByRef)
	}
	for i := range metrics {
		if metrics[i].Op == "" {
			metrics[i].Op = "sum"
		}
		if metrics[i].ID == "" {
			metrics[i].ID = metrics[i].ObjectType + "." + metrics[i].Property + "." + metrics[i].Op
		}
		if metrics[i].Label == "" {
			metrics[i].Label = metrics[i].ObjectType + "." + metrics[i].Property
		}
	}

	for i := range variants {
		if !variants[i].Valid {
			continue
		}
		ovMap := overlayByVariant[i]
		mvals := make([]ScenarioMetricValue, 0, len(metrics))
		for _, m := range metrics {
			baseVal := evalCohortMetric(m, refs, baselineMap, nil)
			scenVal := evalCohortMetric(m, refs, baselineMap, ovMap)
			delta := scenVal - baseVal
			mv := ScenarioMetricValue{
				MetricID:    m.ID,
				Label:       m.Label,
				ObjectType:  m.ObjectType,
				Property:    m.Property,
				Op:          m.Op,
				Baseline:    roundMetric(baseVal),
				ScenarioVal: roundMetric(scenVal),
				Delta:       roundMetric(delta),
			}
			if math.Abs(baseVal) > 1e-9 {
				pct := roundMetric((delta / math.Abs(baseVal)) * 100.0)
				mv.DeltaPercent = &pct
			}
			mvals = append(mvals, mv)
		}
		variants[i].Metrics = mvals
	}

	computeParetoOptimalVariants(variants, metrics, req.Objectives)

	// Optional persistence when ephemeral == false or persistTopK > 0.
	if !ephemeral || req.PersistTopK > 0 {
		toPersist := make([]int, 0, validCount)
		if !ephemeral {
			for i := range variants {
				if variants[i].Valid {
					toPersist = append(toPersist, i)
				}
			}
		} else {
			// Pareto-optimal variants first, then remaining valid variants in order, up to PersistTopK.
			for i := range variants {
				if variants[i].Valid && variants[i].IsParetoOptimal {
					toPersist = append(toPersist, i)
				}
			}
			for i := range variants {
				if variants[i].Valid && !variants[i].IsParetoOptimal {
					toPersist = append(toPersist, i)
				}
			}
			if len(toPersist) > req.PersistTopK {
				toPersist = toPersist[:req.PersistTopK]
			}
		}
		for _, idx := range toPersist {
			det, perr := e.persistSimulatedSweep(branchCtx, ont, branch, actor, baseRec, variants[idx].Name,
				fmt.Sprintf("Materialized from parameter sweep of %s", actionName), "", runs[idx])
			if perr != nil {
				return nil, perr
			}
			variants[idx].ScenarioID = det.ScenarioID
			variants[idx].Status = det.Status
		}
	}

	// Build CompareScenariosResult-isomorphic columns & object diff rows for valid variants.
	cols := make([]ScenarioCompareColumn, 0, validCount)
	variantKeys := make([]string, len(variants))
	for i := range variants {
		if !variants[i].Valid {
			continue
		}
		key := variants[i].ScenarioID
		if key == "" {
			key = fmt.Sprintf("variant-%d", i)
		}
		variantKeys[i] = key
		cols = append(cols, ScenarioCompareColumn{
			ScenarioID:         key,
			Name:               variants[i].Name,
			Status:             variants[i].Status,
			BaseOntologyVer:    ont.Version,
			StepCount:          variants[i].StepCount,
			Summary:            variants[i].Summary,
			ImpactedByType:     variants[i].ImpactedByType,
			PendingEffectCount: variants[i].PendingEffectCount,
			Metrics:            variants[i].Metrics,
		})
	}

	diffRows := make([]ScenarioObjectDiffRow, 0, len(refs))
	for _, ref := range refs {
		fset := touchedFieldsByRef[ref]
		fields := make([]string, 0, len(fset))
		for f := range fset {
			fields = append(fields, f)
		}
		sort.Strings(fields)
		baseObj := baselineMap[ref]
		baseProps := map[string]any{}
		if baseObj != nil {
			for _, f := range fields {
				if v, ok := baseObj.Props[f]; ok {
					baseProps[f] = v
				}
			}
		}
		byScen := make(map[string]ScenarioObjectCell, validCount)
		for i := range variants {
			if !variants[i].Valid {
				continue
			}
			key := variantKeys[i]
			ov, exists := overlayByVariant[i][ref]
			if !exists {
				byScen[key] = ScenarioObjectCell{Op: "UNCHANGED", Props: baseProps}
				continue
			}
			cellProps := map[string]any{}
			if !ov.Deleted {
				for _, f := range fields {
					if v, ok := ov.FullProps[f]; ok {
						cellProps[f] = v
					} else if v, ok := ov.PropsDelta[f]; ok {
						cellProps[f] = v
					} else if baseObj != nil {
						if v, ok := baseObj.Props[f]; ok {
							cellProps[f] = v
						}
					}
				}
			}
			changed := make([]string, 0, len(ov.PropsDelta))
			for k := range ov.PropsDelta {
				changed = append(changed, k)
			}
			sort.Strings(changed)
			byScen[key] = ScenarioObjectCell{Op: string(ov.Op), ChangedFields: changed, Props: cellProps}
		}
		diffRows = append(diffRows, ScenarioObjectDiffRow{
			ObjectType:    ref.Type,
			PK:            ref.PK,
			TouchedFields: fields,
			BaselineProps: baseProps,
			ByScenario:    byScen,
		})
	}

	return &ScenarioSweepResult{
		Ontology:        ont.APIName,
		OntologyVersion: ont.Version,
		BaseScenarioID:  strings.TrimSpace(req.BaseScenarioID),
		ActionType:      actionName,
		Ephemeral:       ephemeral && req.PersistTopK == 0,
		TotalVariants:   len(variants),
		ValidVariants:   validCount,
		Metrics:         metrics,
		Variants:        variants,
		Scenarios:       cols,
		ObjectDiffs:     diffRows,
	}, nil
}

func (e *Engine) persistSimulatedSweep(
	branchCtx context.Context,
	ont *spec.CompiledOntology,
	branch string,
	actor Actor,
	baseRec *objstore.ScenarioRecord,
	name, description, visibility string,
	sim *simulatedSweepRun,
) (*ScenarioDetail, error) {
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	owner := person(actor)
	if owner == "" {
		owner = actor.ID
	}
	parentID := ""
	if baseRec != nil {
		parentID = baseRec.Meta.ScenarioID
	}
	meta, err := st.CreateScenario(branchCtx, objstore.ScenarioMeta{
		Ontology:         ont.APIName,
		BranchName:       branch,
		ParentScenarioID: parentID,
		Visibility:       visibility,
		BaseOntologyVer:  ont.Version,
		Name:             strings.TrimSpace(name),
		Description:      strings.TrimSpace(description),
		Status:           objstore.ScenarioOpen,
		CreatedBy:        owner,
	})
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	steps := make([]objstore.ScenarioActionEntry, 0, 1)
	if baseRec != nil {
		for _, bs := range baseRec.Actions {
			cp := bs
			cp.ScenarioID = meta.ScenarioID
			cp.ActionRID = "ri.action.sim-" + uuid.NewString()
			cp.Parameters = withStepProvenance(bs.Parameters, baseRec.Meta.ScenarioID, bs.ActionRID)
			steps = append(steps, cp)
		}
	}
	step := sim.entry
	step.ScenarioID = meta.ScenarioID
	steps = append(steps, step)

	ov := cloneScenarioOverlayDeep(sim.overlay)
	ov.ScenarioID = meta.ScenarioID
	objOverlays, linkOverlays := flattenScenarioOverlay(ov)
	for i := range steps {
		steps[i].ScenarioID = meta.ScenarioID
		var objs []objstore.ScenarioObjectOverlay
		var links []objstore.ScenarioLinkOverlay
		if i == len(steps)-1 {
			objs = objOverlays
			links = linkOverlays
		}
		if _, err := st.AppendScenarioAction(branchCtx, ont.APIName, meta.ScenarioID, steps[i], objs, links); err != nil {
			_, _ = st.UpdateScenarioStatus(branchCtx, ont.APIName, meta.ScenarioID, []string{objstore.ScenarioOpen}, objstore.ScenarioDiscarded, "", "")
			return nil, mapScenarioErr(err)
		}
	}
	saved, err := st.GetScenario(branchCtx, ont.APIName, meta.ScenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	det := buildScenarioDetail(ont, saved)
	det.CallerRole = objstore.ScenarioRoleOwner
	return det, nil
}

// MaterializeScenarioSweep promotes one chosen ephemeral sweep parameter combination into a persisted OPEN Scenario.
func (e *Engine) MaterializeScenarioSweep(ctx context.Context, ontology string, actor Actor, req MaterializeScenarioSweepRequest) (*ScenarioDetail, error) {
	baseCtx := actorCtx(ctx, actor)
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	actionName := strings.TrimSpace(req.ActionType)
	if actionName == "" {
		return nil, apperr.BadRequest("INVALID_REQUEST", "actionType is required")
	}
	var baseRec *objstore.ScenarioRecord
	branch := tenant.BranchFrom(baseCtx)
	if baseID := strings.TrimSpace(req.BaseScenarioID); baseID != "" {
		st, err := e.requireScenarios()
		if err != nil {
			return nil, err
		}
		rec, err := st.GetScenario(e.withBranchMain(baseCtx), ontology, baseID)
		if err != nil {
			return nil, mapScenarioErr(err)
		}
		if _, _, err := e.requireScenarioRole(e.withBranchMain(baseCtx), actor, rec.Meta, objstore.ScenarioRoleViewer); err != nil {
			return nil, err
		}
		if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
				"base scenario %s is %s; only OPEN or PENDING_APPROVAL scenarios can be materialized from", baseID, rec.Meta.Status)
		}
		baseRec = rec
		branch = tenant.NormalizeBranch(rec.Meta.BranchName)
	}
	branchCtx := tenant.WithBranch(baseCtx, branch)
	ont, err := e.resolveOntology(branchCtx, nil)
	if err != nil {
		return nil, err
	}
	if baseRec != nil {
		if err := e.checkScenarioSchemaCompat(branchCtx, ont, baseRec); err != nil {
			return nil, err
		}
	}
	at := ont.ActionTypes[actionName]
	if at == nil {
		return nil, apperr.New(http.StatusNotFound, "ACTION_NOT_FOUND", "unknown action type %q", actionName)
	}
	if !e.actorMayRunAction(actor, at) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to invoke action %q", actionName)
	}
	var startOv *objstore.ScenarioOverlay
	if baseRec != nil {
		startOv = baseRec.Overlay
	}
	params := req.Parameters
	if params == nil {
		params = map[string]any{}
	}
	sim, err := e.simulateActionInMemory(branchCtx, ont, at, actor, startOv, params)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = fmt.Sprintf("Sweep: %s", actionName)
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = fmt.Sprintf("Materialized from What-If parameter sweep of %s", actionName)
	}
	return e.persistSimulatedSweep(branchCtx, ont, branch, actor, baseRec, name, desc, req.Visibility, sim)
}

func (e *Engine) actorMayRunAction(actor Actor, at *spec.ActionType) bool {
	if at == nil {
		return false
	}
	if actor.Kind == ActorAgent && !at.AI.ExposeToAgents {
		return false
	}
	return true
}

func (h *Handler) sweepScenarioParameters(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req ScenarioSweepRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Engine.SweepScenarioParameters(r.Context(), h.requestOntology(r), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) materializeScenarioSweep(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req MaterializeScenarioSweepRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	det, err := h.Engine.MaterializeScenarioSweep(r.Context(), h.requestOntology(r), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, det)
}
