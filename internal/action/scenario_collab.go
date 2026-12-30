package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// UpsertScenarioShareRequest adds or updates a collaborative share and/or scenario visibility.
type UpsertScenarioShareRequest struct {
	SubjectType string `json:"subjectType,omitempty"` // USER | GROUP
	SubjectID   string `json:"subjectId,omitempty"`
	Role        string `json:"role,omitempty"`       // VIEWER | CONTRIBUTOR | OWNER
	Visibility  string `json:"visibility,omitempty"` // PRIVATE | SHARED | ORG
}

// ForkScenarioRequest creates a deep-copied independent child scenario sandbox.
type ForkScenarioRequest struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Visibility  string `json:"visibility,omitempty"`
}

// RebaseResolution resolves one overlapping property or lifecycle conflict during 3-way scenario rebase.
type RebaseResolution struct {
	ObjectType string `json:"objectType"`
	ObjectPK   string `json:"objectPk"`
	Property   string `json:"property,omitempty"`
	Strategy   string `json:"strategy"` // KEEP_SCENARIO | TAKE_BASELINE | SET_VALUE
	Value      any    `json:"value,omitempty"`
}

// RebaseScenarioRequest triggers a 3-way property-level rebase of a Scenario onto current live baseline rows.
type RebaseScenarioRequest struct {
	Resolutions []RebaseResolution `json:"resolutions,omitempty"`
}

// RebaseConflict describes one overlapping property or object lifecycle conflict returned with 409 REBASE_CONFLICT.
type RebaseConflict struct {
	ObjectType    string `json:"objectType"`
	ObjectPK      string `json:"objectPk"`
	Property      string `json:"property"`
	Kind          string `json:"kind"` // PROPERTY_CONFLICT | DELETED_IN_BASELINE | MODIFIED_IN_BASELINE_DELETED_IN_SCENARIO | CONCURRENT_CREATE
	BaseVersion   int64  `json:"baseVersion"`
	LiveVersion   int64  `json:"liveVersion"`
	BaseValue     any    `json:"baseValue,omitempty"`
	BaselineValue any    `json:"baselineValue,omitempty"`
	ScenarioValue any    `json:"scenarioValue,omitempty"`
}

// RebaseScenarioResult summarizes a completed 3-way property rebase and full business re-evaluation.
type RebaseScenarioResult struct {
	Scenario                *ScenarioDetail `json:"scenario"`
	RebasedObjects          int             `json:"rebasedObjects"`
	FastForwardedProperties int             `json:"fastForwardedProperties"`
	ResolvedConflicts       int             `json:"resolvedConflicts"`
}

func isAdminActor(actor Actor) bool {
	return auth.HasAnyGroup(actorPrincipal(actor), []string{"platform_admin", "sys_admin"})
}

// scenarioRole computes actor's effective role ("", VIEWER, CONTRIBUTOR, OWNER) on meta.
func (e *Engine) scenarioRole(ctx context.Context, actor Actor, meta objstore.ScenarioMeta) (string, []objstore.ScenarioShare, error) {
	st, err := e.requireScenarios()
	if err != nil {
		return "", nil, err
	}
	shares, err := st.ListScenarioShares(ctx, meta.Ontology, meta.ScenarioID)
	if err != nil {
		shares = nil
	}
	userID := person(actor)
	if (userID != "" && meta.CreatedBy == userID) || (actor.ID != "" && meta.CreatedBy == actor.ID) || e.isScenarioApprover(actor) || isAdminActor(actor) {
		return objstore.ScenarioRoleOwner, shares, nil
	}
	bestRole := ""
	bestRank := 0
	if meta.Visibility == objstore.ScenarioVisibilityOrg && actor.ID != "" {
		bestRole = objstore.ScenarioRoleViewer
		bestRank = objstore.ScenarioRoleRank(bestRole)
	}
	for _, sh := range shares {
		matches := (sh.SubjectType == "USER" && (sh.SubjectID == userID || sh.SubjectID == actor.ID)) ||
			(sh.SubjectType == "GROUP" && slices.Contains(actor.Groups, sh.SubjectID))
		if !matches {
			continue
		}
		if r := objstore.ScenarioRoleRank(sh.Role); r > bestRank {
			bestRank = r
			bestRole = sh.Role
		}
	}
	return bestRole, shares, nil
}

func (e *Engine) requireScenarioRole(ctx context.Context, actor Actor, meta objstore.ScenarioMeta, minRole string) (string, []objstore.ScenarioShare, error) {
	role, shares, err := e.scenarioRole(ctx, actor, meta)
	if err != nil {
		return "", nil, err
	}
	if role == "" {
		return "", nil, apperr.New(http.StatusNotFound, "SCENARIO_NOT_FOUND", "scenario not found")
	}
	if objstore.ScenarioRoleRank(role) < objstore.ScenarioRoleRank(minRole) {
		return "", nil, apperr.New(http.StatusForbidden, "SCENARIO_PERMISSION_DENIED",
			"scenario %s requires role %s; caller has %s", meta.ScenarioID, minRole, role).
			WithDetails(map[string]any{
				"scenarioId":   meta.ScenarioID,
				"requiredRole": minRole,
				"callerRole":   role,
			})
	}
	return role, shares, nil
}

// ListScenarioShares lists explicit shares for a scenario visible to actor.
func (e *Engine) ListScenarioShares(ctx context.Context, ontology, scenarioID string, actor Actor) ([]objstore.ScenarioShare, string, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, "", err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, "", mapScenarioErr(err)
	}
	_, shares, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleViewer)
	if err != nil {
		return nil, "", err
	}
	if shares == nil {
		shares = []objstore.ScenarioShare{}
	}
	return shares, rec.Meta.Visibility, nil
}

// UpsertScenarioShare adds/updates a share and/or updates scenario visibility (requires OWNER).
func (e *Engine) UpsertScenarioShare(ctx context.Context, ontology, scenarioID string, actor Actor, req UpsertScenarioShareRequest) (*objstore.ScenarioMeta, []objstore.ScenarioShare, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, nil, err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, nil, mapScenarioErr(err)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleOwner); err != nil {
		return nil, nil, err
	}

	vis := strings.ToUpper(strings.TrimSpace(req.Visibility))
	if vis != "" {
		if vis != objstore.ScenarioVisibilityPrivate && vis != objstore.ScenarioVisibilityShared && vis != objstore.ScenarioVisibilityOrg {
			return nil, nil, apperr.BadRequest("INVALID_VISIBILITY", "visibility must be PRIVATE, SHARED, or ORG")
		}
		if _, err := st.UpdateScenarioVisibility(ctx, ontology, scenarioID, vis); err != nil {
			return nil, nil, mapScenarioErr(err)
		}
	}

	subType := strings.ToUpper(strings.TrimSpace(req.SubjectType))
	subID := strings.TrimSpace(req.SubjectID)
	role := strings.ToUpper(strings.TrimSpace(req.Role))
	if subType != "" || subID != "" || role != "" {
		if subType != "USER" && subType != "GROUP" {
			return nil, nil, apperr.BadRequest("INVALID_SHARE", "subjectType must be USER or GROUP")
		}
		if subID == "" {
			return nil, nil, apperr.BadRequest("INVALID_SHARE", "subjectId is required")
		}
		if role != objstore.ScenarioRoleViewer && role != objstore.ScenarioRoleContributor && role != objstore.ScenarioRoleOwner {
			return nil, nil, apperr.BadRequest("INVALID_SHARE", "role must be VIEWER, CONTRIBUTOR, or OWNER")
		}
		if _, err := st.UpsertScenarioShare(ctx, ontology, objstore.ScenarioShare{
			ScenarioID:  scenarioID,
			SubjectType: subType,
			SubjectID:   subID,
			Role:        role,
			GrantedBy:   person(actor),
		}); err != nil {
			return nil, nil, mapScenarioErr(err)
		}
	} else if vis == "" {
		return nil, nil, apperr.BadRequest("INVALID_SHARE", "provide share target (subjectType, subjectId, role) or visibility")
	}

	updated, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, nil, mapScenarioErr(err)
	}
	shares, err := st.ListScenarioShares(ctx, ontology, scenarioID)
	if err != nil {
		return nil, nil, mapScenarioErr(err)
	}
	if shares == nil {
		shares = []objstore.ScenarioShare{}
	}
	meta := updated.Meta
	return &meta, shares, nil
}

// DeleteScenarioShare revokes one collaborative share (requires OWNER).
func (e *Engine) DeleteScenarioShare(ctx context.Context, ontology, scenarioID, shareID string, actor Actor) error {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return mapScenarioErr(err)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleOwner); err != nil {
		return err
	}
	return mapScenarioErr(st.DeleteScenarioShare(ctx, ontology, scenarioID, shareID))
}

// ForkScenario deep-copies an existing scenario's overlays and steps into a fresh OPEN child scenario owned by actor.
func (e *Engine) ForkScenario(ctx context.Context, ontology, parentScenarioID string, actor Actor, req ForkScenarioRequest) (*objstore.ScenarioMeta, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	rec, err := st.GetScenario(ctx, ontology, parentScenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleViewer); err != nil {
		return nil, err
	}
	// Verify caller holds CBAC markings for all simulated overlays in the parent scenario before copying.
	if rec.Overlay != nil {
		for _, typ := range rec.Overlay.TouchedTypes() {
			for pk, item := range rec.Overlay.Objects[typ] {
				if len(item.Markings) > 0 && !authz.SatisfiesMarkings(actor.Markings, item.Markings) {
					missing := authz.MissingMarkings(actor.Markings, item.Markings)
					return nil, authz.MarkingForbiddenError("MARKING_REQUIRED",
						fmt.Sprintf("forking scenario %s requires CBAC markings %v on %s/%s", parentScenarioID, missing, typ, pk),
						missing, typ, pk)
				}
			}
		}
	}
	owner := person(actor)
	if owner == "" {
		owner = actor.ID
	}
	meta, err := st.ForkScenario(ctx, ontology, parentScenarioID, objstore.ScenarioMeta{
		Name:        strings.TrimSpace(req.Name),
		Description: strings.TrimSpace(req.Description),
		Visibility:  req.Visibility,
		CreatedBy:   owner,
	})
	return meta, mapScenarioErr(err)
}

func jsonValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	ab, aerr := json.Marshal(a)
	bb, berr := json.Marshal(b)
	if aerr != nil || berr != nil {
		return fmt.Sprint(a) == fmt.Sprint(b)
	}
	return string(ab) == string(bb)
}

// RebaseScenario performs a 3-way property-level merge (base_props, current live row, scenario props_delta),
// resolves conflicts via req.Resolutions (or returns 409 REBASE_CONFLICT), re-evaluates every step's
// submissionCriteria, stateMachine, writePolicy, and PlannedEffects payloads (returning 409 REBASE_CRITERIA_VIOLATED
// if baseline invalidated a precondition), and atomically persists the rebased Scenario.
func (e *Engine) RebaseScenario(ctx context.Context, ontology, scenarioID string, actor Actor, req RebaseScenarioRequest) (*RebaseScenarioResult, error) {
	baseCtx := e.withBranchMain(actorCtx(ctx, actor))
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	if actor.Kind == ActorAgent {
		return nil, apperr.New(http.StatusForbidden, "AGENT_REBASE_FORBIDDEN",
			"AI agents cannot rebase scenarios directly; explicit human confirmation is required")
	}
	rec, err := st.GetScenario(baseCtx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	role, shares, err := e.requireScenarioRole(baseCtx, actor, rec.Meta, objstore.ScenarioRoleOwner)
	if err != nil {
		return nil, err
	}
	if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
			"scenario %s is %s; only OPEN or PENDING_APPROVAL scenarios can be rebased", scenarioID, rec.Meta.Status)
	}
	scBranch := tenant.NormalizeBranch(rec.Meta.BranchName)
	baseCtx = tenant.WithBranch(baseCtx, scBranch)
	ont, err := e.resolveOntology(baseCtx, nil)
	if err != nil {
		return nil, err
	}
	if err := e.checkScenarioSchemaCompat(baseCtx, ont, rec); err != nil {
		return nil, err
	}

	// Index caller resolutions by (objectType, objectPk, property).
	type resKey struct{ typ, pk, prop string }
	resMap := make(map[resKey]RebaseResolution, len(req.Resolutions))
	for _, r := range req.Resolutions {
		strat := strings.ToUpper(strings.TrimSpace(r.Strategy))
		if strat != "KEEP_SCENARIO" && strat != "TAKE_BASELINE" && strat != "SET_VALUE" {
			return nil, apperr.BadRequest("INVALID_RESOLUTION",
				"resolution strategy must be KEEP_SCENARIO, TAKE_BASELINE, or SET_VALUE; got %q", r.Strategy)
		}
		r.Strategy = strat
		resMap[resKey{r.ObjectType, r.ObjectPK, r.Property}] = r
	}

	// Load current live baseline rows for all touched objects.
	var touchedRefs []objstore.ObjectRef
	if rec.Overlay != nil {
		for _, typ := range rec.Overlay.TouchedTypes() {
			for pk := range rec.Overlay.Objects[typ] {
				touchedRefs = append(touchedRefs, objstore.ObjectRef{Type: typ, PK: pk})
			}
		}
	}
	liveObjs, err := e.Objects.GetMany(baseCtx, ont, touchedRefs)
	if err != nil {
		return nil, err
	}

	// Step A: Per-object, per-property 3-way diff (base_snapshot, current_live_row, scenario_overlay_delta).
	var conflicts []RebaseConflict
	rebasedOverlay := &objstore.ScenarioOverlay{
		ScenarioID: scenarioID,
		Objects:    map[string]map[string]objstore.ScenarioObjectOverlay{},
		Links:      map[string][]objstore.ScenarioLinkOverlay{},
	}
	if rec.Overlay != nil {
		for lt, list := range rec.Overlay.Links {
			cp := make([]objstore.ScenarioLinkOverlay, len(list))
			copy(cp, list)
			rebasedOverlay.Links[lt] = cp
		}
	}

	// Track explicit user overrides per object property so Step B applies them consistently.
	resolvedOverrides := map[objstore.ObjectRef]map[string]any{} // property -> overridden value (or nil sentinel if TAKE_BASELINE)
	takeBaselineProps := map[objstore.ObjectRef]map[string]bool{}
	droppedOverlayRefs := map[objstore.ObjectRef]bool{}
	rebasedObjects := 0
	fastForwardedProps := 0
	resolvedCount := 0

	if rec.Overlay != nil {
		for _, typ := range rec.Overlay.TouchedTypes() {
			ot := ont.ObjectTypes[typ]
			if ot == nil {
				continue
			}
			pks := make([]string, 0, len(rec.Overlay.Objects[typ]))
			for pk := range rec.Overlay.Objects[typ] {
				pks = append(pks, pk)
			}
			sort.Strings(pks)

			for _, pk := range pks {
				item := rec.Overlay.Objects[typ][pk]
				ref := objstore.ObjectRef{Type: typ, PK: pk}
				live := liveObjs[ref]
				liveExists := live != nil && !live.Deleted

				// Baseline unchanged -> keep overlay as-is.
				if (item.BaseVersion == 0 && !liveExists) || (item.BaseVersion > 0 && liveExists && live.Version == item.BaseVersion) {
					if rebasedOverlay.Objects[typ] == nil {
						rebasedOverlay.Objects[typ] = map[string]objstore.ScenarioObjectOverlay{}
					}
					rebasedOverlay.Objects[typ][pk] = item
					continue
				}

				rebasedObjects++

				// Case 1: Concurrent PK creation in baseline vs OpCreate in scenario.
				if item.Op == objstore.OpCreate && item.BaseVersion == 0 && liveExists {
					mergedFull := cloneAnyMap(live.Props)
					mergedDelta := map[string]any{}
					for _, propName := range ot.PropertyOrder {
						if propName == ot.PrimaryKey {
							continue
						}
						scenVal, hasScen := item.FullProps[propName]
						liveVal := live.Props[propName]
						if !hasScen || jsonValuesEqual(scenVal, liveVal) {
							continue
						}
						res, hasRes := resMap[resKey{typ, pk, propName}]
						if !hasRes {
							conflicts = append(conflicts, RebaseConflict{
								ObjectType:    typ,
								ObjectPK:      pk,
								Property:      propName,
								Kind:          "CONCURRENT_CREATE",
								BaseVersion:   0,
								LiveVersion:   live.Version,
								BaseValue:     nil,
								BaselineValue: liveVal,
								ScenarioValue: scenVal,
							})
							continue
						}
						resolvedCount++
						switch res.Strategy {
						case "KEEP_SCENARIO":
							mergedDelta[propName] = scenVal
							mergedFull[propName] = scenVal
						case "TAKE_BASELINE":
							mergedFull[propName] = liveVal
							if takeBaselineProps[ref] == nil {
								takeBaselineProps[ref] = map[string]bool{}
							}
							takeBaselineProps[ref][propName] = true
						case "SET_VALUE":
							if err := checkProperty(ont, ot.Properties[propName], res.Value); err != nil {
								return nil, apperr.BadRequest("INVALID_RESOLUTION_VALUE", "%s.%s: %v", ref, propName, err)
							}
							mergedDelta[propName] = res.Value
							mergedFull[propName] = res.Value
							if resolvedOverrides[ref] == nil {
								resolvedOverrides[ref] = map[string]any{}
							}
							resolvedOverrides[ref][propName] = res.Value
						}
					}
					if len(mergedDelta) > 0 || item.MarkingsSet {
						if rebasedOverlay.Objects[typ] == nil {
							rebasedOverlay.Objects[typ] = map[string]objstore.ScenarioObjectOverlay{}
						}
						rebasedOverlay.Objects[typ][pk] = objstore.ScenarioObjectOverlay{
							ObjectType:  typ,
							ObjectPK:    pk,
							BaseVersion: live.Version,
							SimVersion:  max(item.SimVersion+1, live.Version+1),
							Op:          objstore.OpModify,
							BaseProps:   cloneAnyMap(live.Props),
							PropsDelta:  mergedDelta,
							FullProps:   mergedFull,
							Deleted:     false,
							Markings:    authz.UnionMarkings(live.Markings, item.Markings),
							MarkingsSet: item.MarkingsSet,
						}
					} else {
						droppedOverlayRefs[ref] = true
					}
					continue
				}

				// Case 2: Scenario deleted an existing object.
				if item.Deleted || item.Op == objstore.OpDelete {
					if !liveExists {
						// Already deleted in baseline -> redundant delete drops cleanly.
						droppedOverlayRefs[ref] = true
						continue
					}
					res, hasRes := resMap[resKey{typ, pk, "_deleted"}]
					if !hasRes {
						conflicts = append(conflicts, RebaseConflict{
							ObjectType:    typ,
							ObjectPK:      pk,
							Property:      "_deleted",
							Kind:          "MODIFIED_IN_BASELINE_DELETED_IN_SCENARIO",
							BaseVersion:   item.BaseVersion,
							LiveVersion:   live.Version,
							BaseValue:     item.EffectiveBaseProps(),
							BaselineValue: live.Props,
							ScenarioValue: true,
						})
						continue
					}
					resolvedCount++
					if res.Strategy == "TAKE_BASELINE" {
						droppedOverlayRefs[ref] = true
						continue
					}
					if rebasedOverlay.Objects[typ] == nil {
						rebasedOverlay.Objects[typ] = map[string]objstore.ScenarioObjectOverlay{}
					}
					rebasedOverlay.Objects[typ][pk] = objstore.ScenarioObjectOverlay{
						ObjectType:  typ,
						ObjectPK:    pk,
						BaseVersion: live.Version,
						SimVersion:  max(item.SimVersion+1, live.Version+1),
						Op:          objstore.OpDelete,
						BaseProps:   cloneAnyMap(live.Props),
						FullProps:   cloneAnyMap(live.Props),
						Deleted:     true,
						Markings:    slices.Clone(live.Markings),
					}
					continue
				}

				// Case 3: Scenario modified an object that baseline deleted.
				if !liveExists {
					res, hasRes := resMap[resKey{typ, pk, "_deleted"}]
					if !hasRes {
						conflicts = append(conflicts, RebaseConflict{
							ObjectType:    typ,
							ObjectPK:      pk,
							Property:      "_deleted",
							Kind:          "DELETED_IN_BASELINE",
							BaseVersion:   item.BaseVersion,
							LiveVersion:   0,
							BaseValue:     false,
							BaselineValue: true,
							ScenarioValue: false,
						})
						continue
					}
					resolvedCount++
					if res.Strategy == "TAKE_BASELINE" {
						droppedOverlayRefs[ref] = true
						continue
					}
					// KEEP_SCENARIO resurrects as OpCreate if PK reuse is permitted (verified in Step B).
					if rebasedOverlay.Objects[typ] == nil {
						rebasedOverlay.Objects[typ] = map[string]objstore.ScenarioObjectOverlay{}
					}
					rebasedOverlay.Objects[typ][pk] = objstore.ScenarioObjectOverlay{
						ObjectType:  typ,
						ObjectPK:    pk,
						BaseVersion: 0,
						SimVersion:  item.SimVersion + 1,
						Op:          objstore.OpCreate,
						PropsDelta:  cloneAnyMap(item.FullProps),
						FullProps:   cloneAnyMap(item.FullProps),
						Deleted:     false,
						Markings:    slices.Clone(item.Markings),
						MarkingsSet: item.MarkingsSet,
					}
					continue
				}

				// Case 4: Both baseline and scenario exist (OpModify vs updated live row) -> exact 3-way property diff!
				baseProps := item.EffectiveBaseProps()
				mergedFull := cloneAnyMap(live.Props)
				if mergedFull == nil {
					mergedFull = map[string]any{}
				}
				mergedDelta := map[string]any{}

				for _, propName := range ot.PropertyOrder {
					p := ot.Properties[propName]
					if p == nil || p.IsDerived() || propName == ot.PrimaryKey {
						continue
					}
					scenVal, scenTouched := item.PropsDelta[propName]
					baseVal := baseProps[propName]
					liveVal := live.Props[propName]
					baseChanged := !jsonValuesEqual(baseVal, liveVal)

					if !scenTouched {
						if baseChanged {
							fastForwardedProps++
						}
						mergedFull[propName] = liveVal
						continue
					}
					if !baseChanged {
						// Scenario-only change -> clean fast-forward onto new baseline version.
						fastForwardedProps++
						mergedDelta[propName] = scenVal
						mergedFull[propName] = scenVal
						continue
					}
					if jsonValuesEqual(liveVal, scenVal) {
						// Convergent change -> no delta needed.
						fastForwardedProps++
						mergedFull[propName] = liveVal
						continue
					}

					// Overlapping divergent property change -> require explicit resolution.
					res, hasRes := resMap[resKey{typ, pk, propName}]
					if !hasRes {
						conflicts = append(conflicts, RebaseConflict{
							ObjectType:    typ,
							ObjectPK:      pk,
							Property:      propName,
							Kind:          "PROPERTY_CONFLICT",
							BaseVersion:   item.BaseVersion,
							LiveVersion:   live.Version,
							BaseValue:     baseVal,
							BaselineValue: liveVal,
							ScenarioValue: scenVal,
						})
						continue
					}
					resolvedCount++
					switch res.Strategy {
					case "KEEP_SCENARIO":
						mergedDelta[propName] = scenVal
						mergedFull[propName] = scenVal
					case "TAKE_BASELINE":
						mergedFull[propName] = liveVal
						if takeBaselineProps[ref] == nil {
							takeBaselineProps[ref] = map[string]bool{}
						}
						takeBaselineProps[ref][propName] = true
					case "SET_VALUE":
						if err := checkProperty(ont, p, res.Value); err != nil {
							return nil, apperr.BadRequest("INVALID_RESOLUTION_VALUE", "%s.%s: %v", ref, propName, err)
						}
						mergedDelta[propName] = res.Value
						mergedFull[propName] = res.Value
						if resolvedOverrides[ref] == nil {
							resolvedOverrides[ref] = map[string]any{}
						}
						resolvedOverrides[ref][propName] = res.Value
					}
				}

				if len(mergedDelta) > 0 || item.MarkingsSet {
					if rebasedOverlay.Objects[typ] == nil {
						rebasedOverlay.Objects[typ] = map[string]objstore.ScenarioObjectOverlay{}
					}
					marks := slices.Clone(live.Markings)
					if item.MarkingsSet {
						marks = authz.UnionMarkings(live.Markings, item.Markings)
					}
					rebasedOverlay.Objects[typ][pk] = objstore.ScenarioObjectOverlay{
						ObjectType:  typ,
						ObjectPK:    pk,
						BaseVersion: live.Version,
						SimVersion:  max(item.SimVersion+1, live.Version+1),
						Op:          objstore.OpModify,
						BaseProps:   cloneAnyMap(live.Props),
						PropsDelta:  mergedDelta,
						FullProps:   mergedFull,
						Deleted:     false,
						Markings:    marks,
						MarkingsSet: item.MarkingsSet,
					}
				} else {
					droppedOverlayRefs[ref] = true
				}
			}
		}
	}

	if len(conflicts) > 0 {
		return nil, apperr.New(http.StatusConflict, "REBASE_CONFLICT",
			"scenario %s rebase detected %d conflicting change(s); supply resolutions[] to proceed", scenarioID, len(conflicts)).
			WithDetails(map[string]any{
				"scenarioId": scenarioID,
				"conflicts":  conflicts,
			})
	}

	// Step B: Full step-by-step re-evaluation of submissionCriteria, stateMachine, writePolicy,
	// markingInheritance, approval condition, and PlannedEffects re-rendering against new live baseline.
	runningOverlay := &objstore.ScenarioOverlay{
		ScenarioID: scenarioID,
		Objects:    map[string]map[string]objstore.ScenarioObjectOverlay{},
		Links:      map[string][]objstore.ScenarioLinkOverlay{},
	}
	rebasedSteps := make([]objstore.ScenarioActionEntry, 0, len(rec.Actions))

	// Determine the last step touching each (ref, prop) so SET_VALUE/TAKE_BASELINE overrides apply cleanly.
	lastStepForRef := map[objstore.ObjectRef]int{}
	for idx, step := range rec.Actions {
		for _, ed := range step.Edits {
			lastStepForRef[ed.Ref] = idx
		}
	}

	criteriaViolation := func(step objstore.ScenarioActionEntry, code, reason string, extra map[string]any) error {
		det := map[string]any{
			"scenarioId":   scenarioID,
			"stepSeq":      step.Seq,
			"actionType":   step.ActionType,
			"violatedCode": code,
			"reason":       reason,
		}
		for k, v := range extra {
			det[k] = v
		}
		return apperr.New(http.StatusConflict, "REBASE_CRITERIA_VIOLATED",
			"scenario rebase failed at step %d (%s): %s", step.Seq, step.ActionType, reason).WithDetails(det)
	}

	for idx, step := range rec.Actions {
		// Apply explicit conflict resolution overrides (TAKE_BASELINE / SET_VALUE) to the step's edits.
		adjust := func(stepEdits []objstore.Edit) []objstore.Edit {
			adjusted := make([]objstore.Edit, 0, len(stepEdits))
			for _, ed := range stepEdits {
				if droppedOverlayRefs[ed.Ref] {
					continue
				}
				if ed.Op == objstore.OpModify {
					ed.Changes = cloneAnyMap(ed.Changes)
					for prop := range takeBaselineProps[ed.Ref] {
						delete(ed.Changes, prop)
					}
					if lastStepForRef[ed.Ref] == idx {
						for prop, v := range resolvedOverrides[ed.Ref] {
							if ed.Changes == nil {
								ed.Changes = map[string]any{}
							}
							ed.Changes[prop] = v
						}
					}
					if len(ed.Changes) == 0 && !ed.SetMarkings {
						continue
					}
				}
				adjusted = append(adjusted, ed)
			}
			return adjusted
		}
		updStep, nextOv, err := e.restageStep(baseCtx, ont, actor, runningOverlay, step, droppedOverlayRefs, adjust, criteriaViolation)
		if err != nil {
			return nil, err
		}
		runningOverlay = nextOv
		rebasedSteps = append(rebasedSteps, updStep)
	}

	// Preserve link overlays and verify final coalesced overlay against current live baseline.
	finalOverlay := rebasedOverlay
	if len(rec.Actions) > 0 {
		// Merge any explicit resolved overlays from Step A onto runningOverlay to guarantee exact BaseVersion/BaseProps parity.
		finalOverlay = runningOverlay
		for lt, list := range rebasedOverlay.Links {
			if len(finalOverlay.Links[lt]) == 0 {
				finalOverlay.Links[lt] = list
			}
		}
	}
	coalesced := objstore.CoalesceScenarioEdits(ont, finalOverlay)
	if len(coalesced) > 0 {
		if _, _, _, verr := e.checkEditsDetailed(baseCtx, ont, nil, coalesced, liveObjs, actor); verr != nil {
			ae := apperr.As(verr)
			return nil, apperr.New(http.StatusConflict, "REBASE_CRITERIA_VIOLATED",
				"rebased scenario failed final validation: %s", ae.Message).WithDetails(map[string]any{
				"scenarioId":   scenarioID,
				"violatedCode": ae.Code,
				"reason":       ae.Message,
				"details":      ae.Details,
			})
		}
	}

	updatedRec, err := st.SaveRebasedScenario(baseCtx, ontology, scenarioID, rec.Meta.BaseOntologyVer, rebasedSteps, finalOverlay)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	det := buildScenarioDetail(ont, updatedRec)
	det.CallerRole = role
	det.Shares = shares
	return &RebaseScenarioResult{
		Scenario:                det,
		RebasedObjects:          rebasedObjects,
		FastForwardedProperties: fastForwardedProps,
		ResolvedConflicts:       resolvedCount,
	}, nil
}

// stepViolation describes why a staged step does not hold any more.
type stepViolation func(step objstore.ScenarioActionEntry, code, reason string, extra map[string]any) error

// restageStep evaluates a staged step again on top of running: its submission criteria, state machine, write policy,
// approval condition and effects. It returns the step as it is now and running with its edits. dropped names objects
// that the scenario gave up; adjust, if set, changes what the step edits.
func (e *Engine) restageStep(baseCtx context.Context, ont *spec.CompiledOntology, actor Actor, running *objstore.ScenarioOverlay,
	step objstore.ScenarioActionEntry, dropped map[objstore.ObjectRef]bool, adjust func([]objstore.Edit) []objstore.Edit,
	violation stepViolation) (objstore.ScenarioActionEntry, *objstore.ScenarioOverlay, error) {

	at := ont.ActionTypes[step.ActionType]
	if at == nil {
		return step, nil, violation(step, "ACTION_TYPE_NOT_FOUND",
			fmt.Sprintf("action type %q no longer exists in ontology v%d", step.ActionType, ont.Version), nil)
	}
	stepActor := actor
	if step.ActorID != "" {
		stepActor.ID = step.ActorID
	}
	if step.OnBehalfOf != "" {
		stepActor.OnBehalfOf = step.OnBehalfOf
	}
	stepCtx := objstore.WithScenarioOverlay(baseCtx, running)

	params, err := e.openParams(baseCtx, step.Parameters)
	if err != nil {
		return step, nil, err
	}
	rp, err := resolveParams(ont, at, params)
	if err != nil {
		ae := apperr.As(err)
		return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
	}
	env, criteria, err := e.compiledAction(ont, at)
	if err != nil {
		return step, nil, violation(step, "COMPILE_ERROR", err.Error(), nil)
	}
	refs := rp.allRefs()
	stepObjs, err := e.loader(stepCtx).GetMany(stepCtx, ont, refs)
	if err != nil {
		return step, nil, err
	}
	for _, ref := range refs {
		if dropped[ref] && stepObjs[ref] == nil {
			continue
		}
		obj, ok := stepObjs[ref]
		if !ok {
			return step, nil, violation(step, "OBJECT_NOT_FOUND",
				fmt.Sprintf("referenced object %s no longer exists in baseline", ref), map[string]any{"object": ref.String()})
		}
		if ot := ont.ObjectTypes[ref.Type]; ot != nil {
			if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) || !authz.SatisfiesMarkings(actor.Markings, obj.Markings) {
				return step, nil, violation(step, "MARKING_REQUIRED",
					fmt.Sprintf("object %s now requires markings not held by caller", ref), map[string]any{"object": ref.String()})
			}
			if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
				if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
					return step, nil, violation(step, "OBJECT_NOT_FOUND",
						fmt.Sprintf("object %s is no longer visible under restrictedView", ref), map[string]any{"object": ref.String()})
				}
			}
		}
	}

	vars := celVars(ont, at, rp, stepObjs, stepActor)
	if err := e.attachLinks(stepCtx, ont, at, stepActor, rp, stepObjs, vars); err != nil {
		ae := apperr.As(err)
		return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
	}
	val, err := e.evalSubmissionCriteria(stepCtx, ont, at, criteria, vars, rp, stepObjs, stepActor)
	if err != nil {
		return step, nil, err
	}
	if val.Result != StatusValid {
		extra := map[string]any{"criteria": val.Criteria}
		if len(val.ParameterErrors) > 0 {
			extra["parameterErrors"] = val.ParameterErrors
		}
		return step, nil, violation(step, "SUBMISSION_CRITERIA_FAILED", firstFailure(val), extra)
	}

	// Re-compute/adjust step edits against rebased state.
	var stepEdits []objstore.Edit
	if at.Function == nil {
		stepEdits, _, err = expandRules(ont, at, env, vars, rp, stepObjs, func(ref objstore.ObjectRef) (*objstore.Object, error) {
			return e.lookupUpsertTarget(stepCtx, ont, at, ref, stepActor)
		})
		if err != nil {
			ae := apperr.As(err)
			return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
		}
		// Preserve previously generated PKs on OpCreate rules so later steps referencing them remain consistent.
		for i := range stepEdits {
			if stepEdits[i].Op == objstore.OpCreate && i < len(step.Edits) && step.Edits[i].Op == objstore.OpCreate && step.Edits[i].Ref.PK != "" {
				stepEdits[i].Ref.PK = step.Edits[i].Ref.PK
			}
		}
		if err := e.resolveUpsertEdits(stepCtx, ont, at, stepEdits, stepObjs, stepActor); err != nil {
			ae := apperr.As(err)
			return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
		}
		if err := e.resolveObjectifiedLinkEdits(stepCtx, ont, at, stepEdits, stepObjs, stepActor); err != nil {
			ae := apperr.As(err)
			return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
		}
	} else {
		stepEdits = make([]objstore.Edit, len(step.Edits))
		for i, ed := range step.Edits {
			ed.Changes = cloneAnyMap(ed.Changes)
			stepEdits[i] = ed
		}
	}

	adjusted := stepEdits
	if adjust != nil {
		adjusted = adjust(stepEdits)
	}

	// Re-verify stateMachine (OT040), writePolicy (OT038), markingInheritance, and property constraints!
	if len(adjusted) > 0 {
		if _, _, _, verr := e.checkEditsDetailed(stepCtx, ont, at, adjusted, stepObjs, stepActor); verr != nil {
			ae := apperr.As(verr)
			return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
		}
	}

	// The caller stages these values anew, from opened parameters or as resolutions of conflicts.
	if _, err := e.sealCipherEdits(stepCtx, ont, adjusted, stepObjs, actor); err != nil {
		return step, nil, err
	}

	// Re-render PlannedEffects webhooks against the fresh rebased vars so no stale payload can ever be sent!
	freshEffects, err := planEffects(ont, at, env, vars)
	if err != nil {
		return step, nil, violation(step, "EFFECT_RENDER_FAILED", err.Error(), nil)
	}
	var effectsRaw json.RawMessage
	if len(freshEffects) > 0 {
		b, merr := json.Marshal(freshEffects)
		if merr != nil {
			return step, nil, merr
		}
		effectsRaw = b
	}
	needApproval, aerr := e.shouldRequireApproval(ont, at, vars)
	if aerr != nil {
		return step, nil, violation(step, "APPROVAL_EVAL_FAILED", aerr.Error(), nil)
	}

	// Fold adjusted edits onto running against current live baseline.
	if len(adjusted) > 0 {
		var foldRefs []objstore.ObjectRef
		for _, ed := range adjusted {
			foldRefs = append(foldRefs, ed.Ref)
			if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
				foldRefs = append(foldRefs, ed.Target)
			}
		}
		foldBase, berr := e.Objects.GetMany(baseCtx, ont, foldRefs)
		if berr != nil {
			return step, nil, berr
		}
		_, _, nextOv, ferr := objstore.FoldScenarioEdits(ont, running, adjusted, foldBase)
		if ferr != nil {
			ae := apperr.As(mapCommitErr(ferr))
			return step, nil, violation(step, ae.Code, ae.Message, ae.Details)
		}
		running = nextOv
	}

	updStep := step
	updStep.Edits = adjusted
	updStep.PlannedEffects = effectsRaw
	updStep.RequiresApproval = &needApproval
	return updStep, running, nil
}

func cloneAnyMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ---------- HTTP Handlers for Collaborative Scenarios ----------

func (h *Handler) listScenarioShares(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	shares, vis, err := h.Engine.ListScenarioShares(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"visibility": vis, "shares": shares})
}

func (h *Handler) upsertScenarioShare(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req UpsertScenarioShareRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	meta, shares, err := h.Engine.UpsertScenarioShare(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"scenario": meta, "visibility": meta.Visibility, "shares": shares})
}

func (h *Handler) deleteScenarioShare(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if err := h.Engine.DeleteScenarioShare(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), chi.URLParam(r, "shareId"), actor); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *Handler) forkScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req ForkScenarioRequest
	if r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	meta, err := h.Engine.ForkScenario(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, meta)
}

func (h *Handler) rebaseScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req RebaseScenarioRequest
	if r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	res, err := h.Engine.RebaseScenario(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
