package action

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	MinComposeScenarioSources = 2
	MaxComposeScenarioSources = 6
)

// ComposeScenarioSource selects one source Scenario and optionally specific step actionRids to cherry-pick.
type ComposeScenarioSource struct {
	ScenarioID string   `json:"scenarioId"`
	ActionRIDs []string `json:"actionRids,omitempty"`
}

// ComposeConflictResolution picks a winning source scenario for a conflicting object or property.
type ComposeConflictResolution struct {
	ObjectType       string `json:"objectType"`
	PK               string `json:"pk"`
	Property         string `json:"property,omitempty"`
	WinnerScenarioID string `json:"winnerScenarioId"`
}

// ComposeConflictCandidate describes one source scenario's proposed value or operation on a conflicting item.
type ComposeConflictCandidate struct {
	ScenarioID   string `json:"scenarioId"`
	ScenarioName string `json:"scenarioName"`
	Op           string `json:"op"`
	Value        any    `json:"value,omitempty"`
}

// ComposeConflictItem reports one unresolved cross-scenario mutation conflict returned on 409 SCENARIO_COMPOSE_CONFLICT.
type ComposeConflictItem struct {
	ObjectType string                     `json:"objectType"`
	PK         string                     `json:"pk"`
	Property   string                     `json:"property,omitempty"`
	Kind       string                     `json:"kind"` // PROPERTY_VALUE | DELETE_VS_MODIFY | DUPLICATE_CREATE | LINK_CONFLICT
	Baseline   any                        `json:"baseline,omitempty"`
	Candidates []ComposeConflictCandidate `json:"candidates"`
}

// ComposeScenariosRequest composes 2..6 same-branch CoW Scenarios into a fresh OPEN Scenario via deterministic replay.
type ComposeScenariosRequest struct {
	Name                string                      `json:"name"`
	Description         string                      `json:"description,omitempty"`
	Visibility          string                      `json:"visibility,omitempty"`
	Sources             []ComposeScenarioSource     `json:"sources"`
	ConflictResolutions []ComposeConflictResolution `json:"conflictResolutions,omitempty"`
}

// ComposeScenariosResult is returned by POST /api/v1/ontologies/{ont}/scenarios/compose.
type ComposeScenariosResult struct {
	Scenario          *ScenarioDetail `json:"scenario"`
	SourceScenarioIDs []string        `json:"sourceScenarioIds"`
	ReplayedSteps     int             `json:"replayedSteps"`
	ResolvedConflicts int             `json:"resolvedConflicts"`
}

type composeSourceLoaded struct {
	src       ComposeScenarioSource
	rec       *objstore.ScenarioRecord
	steps     []objstore.ScenarioActionEntry
	isolated  *objstore.ScenarioOverlay
	stepIndex map[string]int
}

type composeStepPlan struct {
	sourceScenarioID string
	sourceActionRID  string
	entry            objstore.ScenarioActionEntry
}

// ComposeScenarios detects cross-scenario conflicts, replays selected steps in order against live baseline
// (enforcing submissionCriteria, stateMachine, writePolicy, and approval rules), and creates a new OPEN Scenario
// preserving step provenance and original step authors so four-eyes approval cannot be bypassed.
func (e *Engine) ComposeScenarios(ctx context.Context, ontology string, actor Actor, req ComposeScenariosRequest) (*ComposeScenariosResult, error) {
	baseCtx := e.withBranchMain(actorCtx(ctx, actor))
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	if len(req.Sources) < MinComposeScenarioSources || len(req.Sources) > MaxComposeScenarioSources {
		return nil, apperr.BadRequest("INVALID_COMPOSE_SOURCES",
			"sources must contain between %d and %d distinct scenarios; got %d",
			MinComposeScenarioSources, MaxComposeScenarioSources, len(req.Sources))
	}

	reqBranch := tenant.BranchFrom(ctx)
	seenSrc := map[string]bool{}
	loaded := make([]*composeSourceLoaded, 0, len(req.Sources))
	sourceIDs := make([]string, 0, len(req.Sources))
	var commonBranch string

	for i, src := range req.Sources {
		sid := strings.TrimSpace(src.ScenarioID)
		if sid == "" {
			return nil, apperr.BadRequest("INVALID_COMPOSE_SOURCES", "sources[%d].scenarioId is required", i)
		}
		if seenSrc[sid] {
			return nil, apperr.BadRequest("INVALID_COMPOSE_SOURCES", "duplicate source scenarioId %q", sid)
		}
		seenSrc[sid] = true

		rec, gerr := st.GetScenario(baseCtx, ontology, sid)
		if gerr != nil {
			return nil, mapScenarioErr(gerr)
		}
		if _, _, rerr := e.requireScenarioRole(baseCtx, actor, rec.Meta, objstore.ScenarioRoleViewer); rerr != nil {
			return nil, rerr
		}
		if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
				"source scenario %s is %s; only OPEN or PENDING_APPROVAL scenarios can be composed", sid, rec.Meta.Status)
		}
		scBranch := tenant.NormalizeBranch(rec.Meta.BranchName)
		if commonBranch == "" {
			commonBranch = scBranch
		} else if scBranch != commonBranch {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MISMATCH",
				"source scenario %s belongs to branch %q, expected %q", sid, scBranch, commonBranch)
		}
		if reqBranch != tenant.DefaultBranch && reqBranch != scBranch {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MISMATCH",
				"source scenario %s belongs to branch %q, conflicting with requested branch %q", sid, scBranch, reqBranch)
		}
		if rec.Overlay != nil {
			for _, typ := range rec.Overlay.TouchedTypes() {
				for pk, item := range rec.Overlay.Objects[typ] {
					if len(item.Markings) > 0 && !authz.SatisfiesMarkings(actor.Markings, item.Markings) {
						missing := authz.MissingMarkings(actor.Markings, item.Markings)
						return nil, authz.MarkingForbiddenError("MARKING_REQUIRED",
							fmt.Sprintf("composing scenario %s requires CBAC markings %v on %s/%s", sid, missing, typ, pk),
							missing, typ, pk)
					}
				}
			}
		}

		// Select all steps or cherry-picked actionRids preserving source staging order.
		var selected []objstore.ScenarioActionEntry
		if len(src.ActionRIDs) == 0 {
			if ref, ok := changeWithoutStep(rec); ok {
				return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
					"source scenario %s has overlay change on %s without a backing action step", sid, ref)
			}
			selected = append(selected, rec.Actions...)
		} else {
			wantRIDs := map[string]bool{}
			for _, rawRID := range src.ActionRIDs {
				rid := strings.TrimSpace(rawRID)
				if rid == "" {
					return nil, apperr.BadRequest("INVALID_COMPOSE_SOURCES", "sources[%d].actionRids contains an empty actionRid", i)
				}
				wantRIDs[rid] = true
			}
			foundRIDs := map[string]bool{}
			for _, step := range rec.Actions {
				if wantRIDs[step.ActionRID] {
					selected = append(selected, step)
					foundRIDs[step.ActionRID] = true
				}
			}
			for rid := range wantRIDs {
				if !foundRIDs[rid] {
					return nil, apperr.New(http.StatusNotFound, "SCENARIO_STEP_NOT_FOUND",
						"source scenario %s has no step %s", sid, rid)
				}
			}
		}
		if len(selected) == 0 {
			return nil, apperr.BadRequest("INVALID_COMPOSE_SOURCES", "source scenario %s has no selected steps to compose", sid)
		}

		loaded = append(loaded, &composeSourceLoaded{
			src:   src,
			rec:   rec,
			steps: selected,
		})
		sourceIDs = append(sourceIDs, sid)
	}

	branchCtx := tenant.WithBranch(baseCtx, commonBranch)
	ont, err := e.resolveOntology(branchCtx, nil)
	if err != nil {
		return nil, err
	}

	// Verify ontology version compatibility and live baseline freshness on every source, then compute
	// each source's isolated effective overlay from its selected steps.
	allRefsSet := map[objstore.ObjectRef]bool{}
	for _, item := range loaded {
		if err := e.checkScenarioSchemaCompat(branchCtx, ont, item.rec); err != nil {
			return nil, err
		}
		if _, err := e.unchangedBaseline(branchCtx, ont, item.rec, item.steps); err != nil {
			return nil, err
		}
		iso := &objstore.ScenarioOverlay{
			ScenarioID: item.rec.Meta.ScenarioID,
			Objects:    map[string]map[string]objstore.ScenarioObjectOverlay{},
			Links:      map[string][]objstore.ScenarioLinkOverlay{},
		}
		srcViolation := func(step objstore.ScenarioActionEntry, code, reason string, extra map[string]any) error {
			det := map[string]any{
				"sourceScenarioId": item.rec.Meta.ScenarioID,
				"sourceActionRid":  step.ActionRID,
				"stepSeq":          step.Seq,
				"actionType":       step.ActionType,
				"violatedCode":     code,
				"reason":           reason,
			}
			for k, v := range extra {
				det[k] = v
			}
			return apperr.New(http.StatusConflict, "SCENARIO_COMPOSE_CRITERIA_VIOLATED",
				"selected step %s (%s) from scenario %s failed replay: %s",
				step.ActionRID, step.ActionType, item.rec.Meta.ScenarioID, reason).WithDetails(det)
		}
		for _, step := range item.steps {
			_, nextIso, rerr := e.restageStep(branchCtx, ont, actor, iso, step, nil, nil, srcViolation)
			if rerr != nil {
				return nil, rerr
			}
			iso = nextIso
		}
		item.isolated = iso
		for _, typ := range iso.TouchedTypes() {
			for pk := range iso.Objects[typ] {
				allRefsSet[objstore.ObjectRef{Type: typ, PK: pk}] = true
			}
		}
	}

	allRefs := make([]objstore.ObjectRef, 0, len(allRefsSet))
	for ref := range allRefsSet {
		allRefs = append(allRefs, ref)
	}
	sort.Slice(allRefs, func(i, j int) bool {
		if allRefs[i].Type != allRefs[j].Type {
			return allRefs[i].Type < allRefs[j].Type
		}
		return allRefs[i].PK < allRefs[j].PK
	})
	liveBase := map[objstore.ObjectRef]*objstore.Object{}
	if len(allRefs) > 0 && e.Objects != nil {
		if lb, berr := e.Objects.GetMany(branchCtx, ont, allRefs); berr != nil {
			return nil, berr
		} else {
			liveBase = lb
		}
	}

	// Index caller-provided conflict resolutions.
	type resKey struct{ typ, pk, prop string }
	resMap := make(map[resKey]string, len(req.ConflictResolutions))
	for _, r := range req.ConflictResolutions {
		typ := strings.TrimSpace(r.ObjectType)
		pk := strings.TrimSpace(r.PK)
		prop := strings.TrimSpace(r.Property)
		if prop == "*" {
			prop = ""
		}
		winner := strings.TrimSpace(r.WinnerScenarioID)
		if typ == "" || pk == "" || winner == "" {
			return nil, apperr.BadRequest("INVALID_RESOLUTION", "conflict resolution requires objectType, pk, and winnerScenarioId")
		}
		if !seenSrc[winner] {
			return nil, apperr.BadRequest("INVALID_RESOLUTION",
				"conflict resolution winnerScenarioId %q is not among the composed sources", winner)
		}
		resMap[resKey{typ, pk, prop}] = winner
	}

	lookupWinner := func(typ, pk, prop string, validSources map[string]bool) (string, bool, error) {
		if w, ok := resMap[resKey{typ, pk, prop}]; ok {
			if !validSources[w] {
				return "", false, apperr.BadRequest("INVALID_RESOLUTION",
					"winnerScenarioId %q did not touch %s/%s (%s)", w, typ, pk, prop)
			}
			return w, true, nil
		}
		if prop != "" {
			if w, ok := resMap[resKey{typ, pk, ""}]; ok {
				if !validSources[w] {
					return "", false, apperr.BadRequest("INVALID_RESOLUTION",
						"winnerScenarioId %q did not touch %s/%s", w, typ, pk)
				}
				return w, true, nil
			}
		}
		return "", false, nil
	}

	// Detect cross-source object & property conflicts and collect winning decisions.
	var conflicts []ComposeConflictItem
	resolvedConflicts := 0
	deleteWinners := map[objstore.ObjectRef]string{} // object -> winnerScenarioId for DELETE_VS_MODIFY
	propWinners := map[resKey]string{}               // (typ, pk, prop) -> winnerScenarioId
	propWinnerValues := map[resKey]any{}             // (typ, pk, prop) -> winning value
	multiCreateRefs := map[objstore.ObjectRef]bool{}

	for _, ref := range allRefs {
		type touchedSrc struct {
			item *composeSourceLoaded
			ov   objstore.ScenarioObjectOverlay
		}
		var touchers []touchedSrc
		touchSet := map[string]bool{}
		hasDelete, hasNonDelete := false, false
		createCount := 0
		for _, item := range loaded {
			if ov, ok := item.isolated.Objects[ref.Type][ref.PK]; ok {
				touchers = append(touchers, touchedSrc{item: item, ov: ov})
				touchSet[item.rec.Meta.ScenarioID] = true
				if ov.Deleted {
					hasDelete = true
				} else {
					hasNonDelete = true
					if ov.Op == objstore.OpCreate {
						createCount++
					}
				}
			}
		}
		if len(touchers) < 2 {
			continue
		}
		if createCount >= 2 {
			multiCreateRefs[ref] = true
		}

		// 1. Delete vs Modify/Create conflict on the same object.
		if hasDelete && hasNonDelete {
			w, ok, rerr := lookupWinner(ref.Type, ref.PK, "", touchSet)
			if rerr != nil {
				return nil, rerr
			}
			if !ok {
				cands := make([]ComposeConflictCandidate, 0, len(touchers))
				for _, tc := range touchers {
					var val any
					if !tc.ov.Deleted {
						val = tc.ov.FullProps
					}
					cands = append(cands, ComposeConflictCandidate{
						ScenarioID:   tc.item.rec.Meta.ScenarioID,
						ScenarioName: tc.item.rec.Meta.Name,
						Op:           string(tc.ov.Op),
						Value:        val,
					})
				}
				var baseVal any
				if live := liveBase[ref]; live != nil {
					baseVal = live.Props
				}
				conflicts = append(conflicts, ComposeConflictItem{
					ObjectType: ref.Type,
					PK:         ref.PK,
					Kind:       "DELETE_VS_MODIFY",
					Baseline:   baseVal,
					Candidates: cands,
				})
				continue
			}
			deleteWinners[ref] = w
			resolvedConflicts++
			// If winner deleted the object, no property-level merge needed.
			winnerDeleted := false
			for _, tc := range touchers {
				if tc.item.rec.Meta.ScenarioID == w && tc.ov.Deleted {
					winnerDeleted = true
				}
			}
			if winnerDeleted {
				continue
			}
		}

		// 2. Property-level value conflict across non-deleted touchers.
		ot := ont.ObjectTypes[ref.Type]
		if ot == nil {
			continue
		}
		for _, propName := range ot.PropertyOrder {
			if propName == ot.PrimaryKey {
				continue
			}
			type propCandidate struct {
				item *composeSourceLoaded
				ov   objstore.ScenarioObjectOverlay
				val  any
			}
			var writers []propCandidate
			writerSet := map[string]bool{}
			for _, tc := range touchers {
				if tc.ov.Deleted {
					continue
				}
				var v any
				var touched bool
				if tc.ov.Op == objstore.OpCreate {
					v, touched = tc.ov.FullProps[propName]
				} else {
					v, touched = tc.ov.PropsDelta[propName]
				}
				if touched {
					writers = append(writers, propCandidate{item: tc.item, ov: tc.ov, val: v})
					writerSet[tc.item.rec.Meta.ScenarioID] = true
				}
			}
			if len(writers) < 2 {
				continue
			}
			// Check whether all writers agree on the same value.
			allEqual := true
			for _, wr := range writers[1:] {
				if !jsonValuesEqual(writers[0].val, wr.val) {
					allEqual = false
					break
				}
			}
			if allEqual {
				continue
			}
			w, ok, rerr := lookupWinner(ref.Type, ref.PK, propName, writerSet)
			if rerr != nil {
				return nil, rerr
			}
			if !ok {
				cands := make([]ComposeConflictCandidate, 0, len(writers))
				for _, wr := range writers {
					cands = append(cands, ComposeConflictCandidate{
						ScenarioID:   wr.item.rec.Meta.ScenarioID,
						ScenarioName: wr.item.rec.Meta.Name,
						Op:           string(wr.ov.Op),
						Value:        wr.val,
					})
				}
				var baseVal any
				if live := liveBase[ref]; live != nil {
					baseVal = live.Props[propName]
				}
				kind := "PROPERTY_VALUE"
				if createCount >= 2 {
					kind = "DUPLICATE_CREATE"
				}
				conflicts = append(conflicts, ComposeConflictItem{
					ObjectType: ref.Type,
					PK:         ref.PK,
					Property:   propName,
					Kind:       kind,
					Baseline:   baseVal,
					Candidates: cands,
				})
				continue
			}
			rk := resKey{ref.Type, ref.PK, propName}
			propWinners[rk] = w
			for _, wr := range writers {
				if wr.item.rec.Meta.ScenarioID == w {
					propWinnerValues[rk] = wr.val
					break
				}
			}
			resolvedConflicts++
		}
	}

	// Check link overlay conflicts (LINK vs UNLINK or distinct link edge properties on same pair).
	type linkKey struct{ lt, from, to string }
	linkSet := map[linkKey]bool{}
	for _, item := range loaded {
		for _, lt := range item.isolated.TouchedLinks() {
			for _, lo := range item.isolated.Links[lt] {
				linkSet[linkKey{lt, lo.FromPK, lo.ToPK}] = true
			}
		}
	}
	linkKeys := make([]linkKey, 0, len(linkSet))
	for lk := range linkSet {
		linkKeys = append(linkKeys, lk)
	}
	sort.Slice(linkKeys, func(i, j int) bool {
		if linkKeys[i].lt != linkKeys[j].lt {
			return linkKeys[i].lt < linkKeys[j].lt
		}
		if linkKeys[i].from != linkKeys[j].from {
			return linkKeys[i].from < linkKeys[j].from
		}
		return linkKeys[i].to < linkKeys[j].to
	})
	linkWinners := map[linkKey]string{}
	for _, lk := range linkKeys {
		type ltCand struct {
			item *composeSourceLoaded
			lo   objstore.ScenarioLinkOverlay
		}
		var cands []ltCand
		validSet := map[string]bool{}
		for _, item := range loaded {
			for _, lo := range item.isolated.Links[lk.lt] {
				if lo.FromPK == lk.from && lo.ToPK == lk.to {
					cands = append(cands, ltCand{item: item, lo: lo})
					validSet[item.rec.Meta.ScenarioID] = true
				}
			}
		}
		if len(cands) < 2 {
			continue
		}
		allSame := true
		for _, c := range cands[1:] {
			if c.lo.Op != cands[0].lo.Op || !jsonValuesEqual(c.lo.Props, cands[0].lo.Props) {
				allSame = false
				break
			}
		}
		if allSame {
			continue
		}
		pkLabel := lk.from + "->" + lk.to
		w, ok, rerr := lookupWinner(lk.lt, pkLabel, "", validSet)
		if rerr != nil {
			return nil, rerr
		}
		if !ok {
			outCands := make([]ComposeConflictCandidate, 0, len(cands))
			for _, c := range cands {
				outCands = append(outCands, ComposeConflictCandidate{
					ScenarioID:   c.item.rec.Meta.ScenarioID,
					ScenarioName: c.item.rec.Meta.Name,
					Op:           string(c.lo.Op),
					Value:        c.lo.Props,
				})
			}
			conflicts = append(conflicts, ComposeConflictItem{
				ObjectType: lk.lt,
				PK:         pkLabel,
				Kind:       "LINK_CONFLICT",
				Candidates: outCands,
			})
			continue
		}
		linkWinners[lk] = w
		resolvedConflicts++
	}

	if len(conflicts) > 0 {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_COMPOSE_CONFLICT",
			"composing %d scenarios detected %d conflict(s); supply conflictResolutions[] to proceed",
			len(loaded), len(conflicts)).WithDetails(map[string]any{
			"sourceScenarioIds": sourceIDs,
			"conflicts":         conflicts,
		})
	}

	// Build ordered replay sequence across sources[0..k-1].
	plans := make([]composeStepPlan, 0)
	for _, item := range loaded {
		for _, step := range item.steps {
			plans = append(plans, composeStepPlan{
				sourceScenarioID: item.rec.Meta.ScenarioID,
				sourceActionRID:  step.ActionRID,
				entry:            step,
			})
		}
	}

	// Determine whether a DELETE_VS_MODIFY resolution ended up choosing a DELETE winner.
	deletedByWinner := map[objstore.ObjectRef]bool{}
	for ref, winnerID := range deleteWinners {
		for _, item := range loaded {
			if item.rec.Meta.ScenarioID == winnerID {
				if ov, ok := item.isolated.Objects[ref.Type][ref.PK]; ok && ov.Deleted {
					deletedByWinner[ref] = true
				}
			}
		}
	}

	// Track last plan index touching each ref so resolved property winners land cleanly on the composed overlay.
	lastPlanForRef := map[objstore.ObjectRef]int{}
	for idx, pl := range plans {
		for _, ed := range pl.entry.Edits {
			lastPlanForRef[ed.Ref] = idx
		}
	}

	// Deterministic step-by-step replay onto a clean running overlay using e.restageStep.
	running := &objstore.ScenarioOverlay{
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{},
		Links:   map[string][]objstore.ScenarioLinkOverlay{},
	}
	createdSoFar := map[objstore.ObjectRef]bool{}
	composedSteps := make([]objstore.ScenarioActionEntry, 0, len(plans))

	for idx, pl := range plans {
		srcID := pl.sourceScenarioID
		srcRID := pl.sourceActionRID
		composeViolation := func(step objstore.ScenarioActionEntry, code, reason string, extra map[string]any) error {
			det := map[string]any{
				"sourceScenarioId": srcID,
				"sourceActionRid":  srcRID,
				"stepIndex":        idx + 1,
				"actionType":       step.ActionType,
				"violatedCode":     code,
				"reason":           reason,
			}
			for k, v := range extra {
				det[k] = v
			}
			return apperr.New(http.StatusConflict, "SCENARIO_COMPOSE_CRITERIA_VIOLATED",
				"composed replay failed at step %d (%s from %s): %s", idx+1, step.ActionType, srcID, reason).WithDetails(det)
		}

		adjust := func(stepEdits []objstore.Edit) []objstore.Edit {
			out := make([]objstore.Edit, 0, len(stepEdits))
			for _, ed := range stepEdits {
				if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
					lk := linkKey{ed.LinkType, ed.Ref.PK, ed.Target.PK}
					if w, ok := linkWinners[lk]; ok && w != srcID {
						continue
					}
					out = append(out, ed)
					continue
				}
				if w, ok := deleteWinners[ed.Ref]; ok {
					if deletedByWinner[ed.Ref] && srcID != w {
						continue
					}
					if !deletedByWinner[ed.Ref] && ed.Op == objstore.OpDelete && srcID != w {
						continue
					}
				}
				ed.Changes = cloneAnyMap(ed.Changes)
				if ed.Op == objstore.OpCreate && multiCreateRefs[ed.Ref] && createdSoFar[ed.Ref] {
					ed.Op = objstore.OpModify
					if ot := ont.ObjectTypes[ed.Ref.Type]; ot != nil {
						delete(ed.Changes, ot.PrimaryKey)
					}
				}
				for prop := range ed.Changes {
					rk := resKey{ed.Ref.Type, ed.Ref.PK, prop}
					if w, ok := propWinners[rk]; ok && w != srcID {
						delete(ed.Changes, prop)
					}
				}
				if lastPlanForRef[ed.Ref] == idx {
					for rk, winVal := range propWinnerValues {
						if rk.typ == ed.Ref.Type && rk.pk == ed.Ref.PK && !deletedByWinner[ed.Ref] {
							if ed.Changes == nil {
								ed.Changes = map[string]any{}
							}
							ed.Changes[rk.prop] = winVal
						}
					}
				}
				if ed.Op == objstore.OpModify && len(ed.Changes) == 0 && !ed.SetMarkings {
					continue
				}
				if ed.Op == objstore.OpCreate {
					createdSoFar[ed.Ref] = true
				}
				out = append(out, ed)
			}
			return out
		}

		updStep, nextOv, rerr := e.restageStep(branchCtx, ont, actor, running, pl.entry, deletedByWinner, adjust, composeViolation)
		if rerr != nil {
			return nil, rerr
		}
		running = nextOv
		updStep.ActionRID = "ri.action.sim-" + uuid.NewString()
		// Preserve original step author (ActorID, OnBehalfOf) and provenance metadata so commit approval
		// enforces four-eyes separation against BOTH the composer and every original step author.
		updStep.ActorID = pl.entry.ActorID
		updStep.OnBehalfOf = pl.entry.OnBehalfOf
		updStep.Parameters = withStepProvenance(updStep.Parameters, srcID, srcRID)
		composedSteps = append(composedSteps, updStep)
	}

	// Final coalesced overlay sanity check against live baseline.
	coalesced := objstore.CoalesceScenarioEdits(ont, running)
	if len(coalesced) > 0 {
		if _, _, _, verr := e.checkEditsDetailed(branchCtx, ont, nil, coalesced, liveBase, actor); verr != nil {
			ae := apperr.As(verr)
			return nil, apperr.New(http.StatusConflict, "SCENARIO_COMPOSE_CRITERIA_VIOLATED",
				"composed scenario failed final validation: %s", ae.Message).WithDetails(map[string]any{
				"violatedCode": ae.Code,
				"reason":       ae.Message,
				"details":      ae.Details,
			})
		}
	}

	// Persist new OPEN Scenario with composed steps & coalesced overlays.
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = fmt.Sprintf("Composed Scenario (%d sources)", len(loaded))
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = fmt.Sprintf("Composed from scenarios: %s", strings.Join(sourceIDs, ", "))
	}
	owner := person(actor)
	if owner == "" {
		owner = actor.ID
	}
	meta, err := st.CreateScenario(branchCtx, objstore.ScenarioMeta{
		Ontology:        ont.APIName,
		BranchName:      commonBranch,
		Visibility:      req.Visibility,
		BaseOntologyVer: ont.Version,
		Name:            name,
		Description:     desc,
		Status:          objstore.ScenarioOpen,
		CreatedBy:       owner,
	})
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	running.ScenarioID = meta.ScenarioID
	objOverlays, linkOverlays := flattenScenarioOverlay(running)
	for i := range composedSteps {
		composedSteps[i].ScenarioID = meta.ScenarioID
		var objs []objstore.ScenarioObjectOverlay
		var links []objstore.ScenarioLinkOverlay
		if i == len(composedSteps)-1 {
			objs = objOverlays
			links = linkOverlays
		}
		if _, err := st.AppendScenarioAction(branchCtx, ont.APIName, meta.ScenarioID, composedSteps[i], objs, links); err != nil {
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
	return &ComposeScenariosResult{
		Scenario:          det,
		SourceScenarioIDs: sourceIDs,
		ReplayedSteps:     len(composedSteps),
		ResolvedConflicts: resolvedConflicts,
	}, nil
}

func flattenScenarioOverlay(ov *objstore.ScenarioOverlay) ([]objstore.ScenarioObjectOverlay, []objstore.ScenarioLinkOverlay) {
	if ov == nil {
		return nil, nil
	}
	var objs []objstore.ScenarioObjectOverlay
	for _, typ := range ov.TouchedTypes() {
		pks := make([]string, 0, len(ov.Objects[typ]))
		for pk := range ov.Objects[typ] {
			pks = append(pks, pk)
		}
		sort.Strings(pks)
		for _, pk := range pks {
			objs = append(objs, ov.Objects[typ][pk])
		}
	}
	var links []objstore.ScenarioLinkOverlay
	lts := make([]string, 0, len(ov.Links))
	for lt := range ov.Links {
		lts = append(lts, lt)
	}
	sort.Strings(lts)
	for _, lt := range lts {
		links = append(links, ov.Links[lt]...)
	}
	return objs, links
}

func (h *Handler) composeScenarios(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req ComposeScenariosRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Engine.ComposeScenarios(r.Context(), h.requestOntology(r), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
