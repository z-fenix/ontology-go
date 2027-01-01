package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// ScenarioHeader selects a Copy-on-Write Scenario sandbox on action and query requests.
const ScenarioHeader = "X-Onto-Scenario"

// CreateScenarioRequest creates a new OPEN Copy-on-Write Scenario sandbox.
type CreateScenarioRequest struct {
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	BranchName      string `json:"branchName,omitempty"`
	Visibility      string `json:"visibility,omitempty"` // PRIVATE (default) | SHARED | ORG
	OntologyVersion *int64 `json:"ontologyVersion,omitempty"`
}

// ScenarioStepView summarizes one simulated action step inside a Scenario.
type ScenarioStepView struct {
	Seq              int64           `json:"seq"`
	ActionRID        string          `json:"actionRid"`
	ActionType       string          `json:"actionType"`
	ActorID          string          `json:"actorId"`
	Parameters       KeptParameters  `json:"parameters"`
	Edits            EditSummary     `json:"edits"`
	PlannedEffects   []PlannedEffect `json:"plannedEffects,omitempty"`
	SourceScenarioID string          `json:"sourceScenarioId,omitempty"`
	SourceActionRID  string          `json:"sourceActionRid,omitempty"`
	// RequiresApproval tells that committing the scenario waits for this action's approvers.
	RequiresApproval bool      `json:"requiresApproval,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

// ScenarioDetail returns full Scenario state, simulated steps, coalesced overlays, shares, linked cross-ontology
// child scenarios, and queued side effects.
type ScenarioDetail struct {
	objstore.ScenarioMeta
	CallerRole      string                           `json:"callerRole,omitempty"`
	Shares          []objstore.ScenarioShare         `json:"shares,omitempty"`
	LinkedScenarios []objstore.ScenarioMeta          `json:"linkedScenarios,omitempty"`
	Steps           []ScenarioStepView               `json:"steps"`
	Objects         []objstore.ScenarioObjectOverlay `json:"objects"`
	Links           []objstore.ScenarioLinkOverlay   `json:"links"`
	Summary         EditSummary                      `json:"summary"`
	PendingEffects  []PlannedEffect                  `json:"pendingEffects,omitempty"`
}

// CommitScenarioResult is returned when a Scenario is atomically committed to baseline obj.*.
type CommitScenarioResult struct {
	Scenario      objstore.ScenarioMeta   `json:"scenario"`
	Commit        *ApplyResult            `json:"commit"`
	LinkedCommits map[string]*ApplyResult `json:"linkedCommits,omitempty"`
}

func (e *Engine) requireScenarios() (objstore.ScenarioStore, error) {
	if e.Scenarios == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCENARIOS_UNAVAILABLE", "scenarios are not configured on this service")
	}
	return e.Scenarios, nil
}

func (e *Engine) isScenarioApprover(actor Actor) bool {
	for _, g := range actor.Groups {
		for _, ag := range e.ApproverGroups {
			if g == ag {
				return true
			}
		}
	}
	return false
}

func (e *Engine) canAccessScenario(actor Actor, meta objstore.ScenarioMeta) bool {
	if actor.ID != "" && meta.CreatedBy == actor.ID {
		return true
	}
	if actor.Kind == ActorAgent && actor.OnBehalfOf != "" && meta.CreatedBy == actor.OnBehalfOf {
		return true
	}
	return e.isScenarioApprover(actor)
}

func mapScenarioErr(err error) error {
	if err == nil {
		return nil
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, objstore.ErrScenarioNotFound) {
		return apperr.New(http.StatusNotFound, "SCENARIO_NOT_FOUND", "scenario not found")
	}
	if errors.Is(err, objstore.ErrScenarioState) {
		return apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT", "%v", err)
	}
	return mapCommitErr(err)
}

// CreateScenario opens a new Copy-on-Write Scenario sandbox pinned to the current (or requested) ontology version and branch.
func (e *Engine) CreateScenario(ctx context.Context, actor Actor, req CreateScenarioRequest) (*objstore.ScenarioMeta, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	branch := tenant.BranchFrom(ctx)
	if reqBranch := strings.TrimSpace(req.BranchName); reqBranch != "" {
		norm := tenant.NormalizeBranch(reqBranch)
		if branch != tenant.DefaultBranch && norm != branch {
			return nil, apperr.BadRequest("INVALID_BRANCH", "request body branchName %q conflicts with %s header %q", norm, tenant.BranchHeader, branch)
		}
		branch = norm
		ctx = tenant.WithBranch(ctx, branch)
	}
	ont, err := e.resolveOntology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	owner := actor.ID
	if actor.Kind == ActorAgent && actor.OnBehalfOf != "" {
		owner = actor.OnBehalfOf
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Scenario"
	}
	return st.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        ont.APIName,
		BranchName:      branch,
		Visibility:      req.Visibility,
		BaseOntologyVer: ont.Version,
		Name:            name,
		Description:     strings.TrimSpace(req.Description),
		Status:          objstore.ScenarioOpen,
		CreatedBy:       owner,
	})
}

// ListScenarios returns scenarios visible to actor (approvers/admins see all; others see owned, shared, and ORG-visible).
func (e *Engine) ListScenarios(ctx context.Context, ontology string, actor Actor) ([]objstore.ScenarioMeta, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	userID := person(actor)
	includeAll := e.isScenarioApprover(actor) || isAdminActor(actor)
	return st.ListVisibleScenarios(ctx, ontology, userID, actor.Groups, includeAll)
}

// GetScenarioDetail loads full Scenario metadata, steps, object/link diffs, shares, and pending side effects.
func (e *Engine) GetScenarioDetail(ctx context.Context, ontology, scenarioID string, actor Actor) (*ScenarioDetail, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	role, shares, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleViewer)
	if err != nil {
		return nil, err
	}
	ont, err := e.Ontologies.Active(ctx)
	if err != nil {
		ont, err = e.Ontologies.Get(ctx, rec.Meta.BaseOntologyVer)
		if err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "ontology unavailable").Wrap(err)
		}
	}
	det := buildScenarioDetail(ont, rec)
	det.CallerRole = role
	det.Shares = shares
	if !rec.Meta.IsCrossOntologyChild {
		if children, cerr := st.ListCrossOntologyChildScenarios(ctx, rec.Meta.Ontology, rec.Meta.ScenarioID); cerr == nil && len(children) > 0 {
			metas := make([]objstore.ScenarioMeta, 0, len(children))
			for _, ch := range children {
				metas = append(metas, ch.Meta)
			}
			det.LinkedScenarios = metas
		}
	}
	return det, nil
}

func buildScenarioDetail(ont *spec.CompiledOntology, rec *objstore.ScenarioRecord) *ScenarioDetail {
	steps := make([]ScenarioStepView, 0, len(rec.Actions))
	var pending []PlannedEffect
	for _, a := range rec.Actions {
		var efs []PlannedEffect
		if len(a.PlannedEffects) > 0 {
			_ = exactjson.Unmarshal(a.PlannedEffects, &efs)
		}
		pending = append(pending, efs...)
		srcScen, srcRID := extractStepProvenance(a.Parameters)
		steps = append(steps, ScenarioStepView{
			Seq:              a.Seq,
			ActionRID:        a.ActionRID,
			ActionType:       a.ActionType,
			ActorID:          a.ActorID,
			Parameters:       a.Parameters,
			Edits:            summarize(a.Edits),
			PlannedEffects:   efs,
			SourceScenarioID: srcScen,
			SourceActionRID:  srcRID,

			RequiresApproval: a.RequiresApproval != nil && *a.RequiresApproval,
			CreatedAt:        a.CreatedAt,
		})
	}
	var objs []objstore.ScenarioObjectOverlay
	if rec.Overlay != nil {
		for _, typ := range rec.Overlay.TouchedTypes() {
			byPK := rec.Overlay.Objects[typ]
			pks := make([]string, 0, len(byPK))
			for pk := range byPK {
				pks = append(pks, pk)
			}
			sort.Strings(pks)
			for _, pk := range pks {
				objs = append(objs, byPK[pk])
			}
		}
	}
	if objs == nil {
		objs = []objstore.ScenarioObjectOverlay{}
	}
	var links []objstore.ScenarioLinkOverlay
	if rec.Overlay != nil {
		for _, lt := range rec.Overlay.TouchedLinks() {
			links = append(links, rec.Overlay.Links[lt]...)
		}
	}
	if links == nil {
		links = []objstore.ScenarioLinkOverlay{}
	}
	coalesced := objstore.CoalesceScenarioEdits(ont, rec.Overlay)
	return &ScenarioDetail{
		ScenarioMeta:   rec.Meta,
		Steps:          steps,
		Objects:        objs,
		Links:          links,
		Summary:        summarize(coalesced),
		PendingEffects: pending,
	}
}

// ProposeScenario transitions an OPEN scenario to PENDING_APPROVAL for human review.
func (e *Engine) ProposeScenario(ctx context.Context, ontology, scenarioID string, actor Actor) (*objstore.ScenarioMeta, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if rec.Meta.IsCrossOntologyChild {
		return nil, linkedChildScenarioError(rec.Meta)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleOwner); err != nil {
		return nil, err
	}
	meta, err := st.UpdateScenarioStatus(ctx, ontology, scenarioID, []string{objstore.ScenarioOpen}, objstore.ScenarioPendingApproval, "", "")
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if children, cerr := st.ListCrossOntologyChildScenarios(ctx, ontology, scenarioID); cerr == nil {
		for _, ch := range children {
			_, _ = st.UpdateScenarioStatus(ctx, ch.Meta.Ontology, ch.Meta.ScenarioID, []string{objstore.ScenarioOpen}, objstore.ScenarioPendingApproval, "", "")
		}
	}
	return meta, nil
}

// DiscardScenario discards an uncommitted Scenario without mutating baseline data or external systems.
func (e *Engine) DiscardScenario(ctx context.Context, ontology, scenarioID string, actor Actor) (*objstore.ScenarioMeta, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if rec.Meta.IsCrossOntologyChild {
		return nil, linkedChildScenarioError(rec.Meta)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleOwner); err != nil {
		return nil, err
	}
	meta, err := st.UpdateScenarioStatus(ctx, ontology, scenarioID,
		[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval, objstore.ScenarioSchemaOutdated, objstore.ScenarioBranchMerged},
		objstore.ScenarioDiscarded, "", "")
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if children, cerr := st.ListCrossOntologyChildScenarios(ctx, ontology, scenarioID); cerr == nil {
		for _, ch := range children {
			_, _ = st.UpdateScenarioStatus(ctx, ch.Meta.Ontology, ch.Meta.ScenarioID,
				[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval, objstore.ScenarioSchemaOutdated, objstore.ScenarioBranchMerged},
				objstore.ScenarioDiscarded, "", "")
		}
	}
	return meta, nil
}

// inspectScenarioSchemaCompat checks whether breaking changes or destructive migrations between
// baseOntologyVer and activeOnt touched any ObjectType or LinkType in rec.Overlay.
func (e *Engine) inspectScenarioSchemaCompat(ctx context.Context, activeOnt *spec.CompiledOntology, rec *objstore.ScenarioRecord) ([]string, error) {
	fromMergedBranch := rec.Meta.Status == objstore.ScenarioBranchMerged
	if !fromMergedBranch && (activeOnt.Version == rec.Meta.BaseOntologyVer || rec.Overlay == nil) {
		return nil, nil
	}
	if rec.Overlay == nil {
		return nil, nil
	}
	touchedTypes := map[string]bool{}
	for _, t := range rec.Overlay.TouchedTypes() {
		touchedTypes[t] = true
	}
	touchedLinks := map[string]bool{}
	for _, l := range rec.Overlay.TouchedLinks() {
		touchedLinks[l] = true
	}
	if len(touchedTypes) == 0 && len(touchedLinks) == 0 {
		return nil, nil
	}

	var conflicts []string
	if !fromMergedBranch {
		baseOnt, err := e.Ontologies.Get(ctx, rec.Meta.BaseOntologyVer)
		if err != nil {
			_, _ = e.Scenarios.UpdateScenarioStatus(ctx, rec.Meta.Ontology, rec.Meta.ScenarioID,
				[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval}, objstore.ScenarioSchemaOutdated, "", "")
			return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
				"base ontology version %d is no longer available", rec.Meta.BaseOntologyVer).Wrap(err)
		}

		cs := spec.Diff(baseOnt, activeOnt)
		for _, ch := range cs.Changes {
			if !ch.Breaking {
				continue
			}
			if strings.HasPrefix(ch.Path, "objectTypes.") {
				rest := strings.TrimPrefix(ch.Path, "objectTypes.")
				typ, _, _ := strings.Cut(rest, ".")
				if touchedTypes[typ] {
					conflicts = append(conflicts, fmt.Sprintf("%s (%s)", ch.Path, ch.Kind))
				}
			} else if strings.HasPrefix(ch.Path, "linkTypes.") {
				rest := strings.TrimPrefix(ch.Path, "linkTypes.")
				lt, _, _ := strings.Cut(rest, ".")
				if touchedLinks[lt] {
					conflicts = append(conflicts, fmt.Sprintf("%s (%s)", ch.Path, ch.Kind))
				}
			} else if strings.HasPrefix(ch.Path, "valueTypes.") {
				vt := strings.TrimPrefix(ch.Path, "valueTypes.")
				for typ := range touchedTypes {
					if ot := baseOnt.ObjectTypes[typ]; ot != nil {
						for _, p := range ot.Properties {
							if p.ValueType == vt {
								conflicts = append(conflicts, fmt.Sprintf("%s used by %s.%s", ch.Path, typ, p.APIName))
							}
						}
					}
				}
			}
		}
		for _, mig := range activeOnt.Migrations {
			if mig.ObjectType != "" && touchedTypes[mig.ObjectType] {
				conflicts = append(conflicts, fmt.Sprintf("migration %s on %s", mig.Type, mig.ObjectType))
			}
			if mig.Type == spec.MigRenameObjectType && (touchedTypes[mig.From] || touchedTypes[mig.To]) {
				conflicts = append(conflicts, fmt.Sprintf("migration renameObjectType %s -> %s", mig.From, mig.To))
			}
		}
	}
	for ltName := range touchedLinks {
		if activeOnt.LinkTypes[ltName] == nil {
			conflicts = append(conflicts, fmt.Sprintf("linkType %s removed", ltName))
		}
	}
	// Verify every touched property in PropsDelta still exists with compatible type on activeOnt.
	for typ := range touchedTypes {
		activeOT := activeOnt.ObjectTypes[typ]
		if activeOT == nil {
			conflicts = append(conflicts, fmt.Sprintf("objectType %s removed", typ))
			continue
		}
		for _, item := range rec.Overlay.Objects[typ] {
			if item.Deleted {
				continue
			}
			for propName, val := range item.PropsDelta {
				p := activeOT.Properties[propName]
				if p == nil || p.IsDerived() {
					conflicts = append(conflicts, fmt.Sprintf("%s.%s removed", typ, propName))
					continue
				}
				if err := checkProperty(activeOnt, p, val); err != nil {
					conflicts = append(conflicts, fmt.Sprintf("%s.%s incompatible: %v", typ, propName, err))
				}
			}
		}
	}
	return conflicts, nil
}

// checkScenarioSchemaCompat enforces that a Scenario's baseOntologyVer matches activeOnt.Version.
// Breaking changes transition the Scenario to SCHEMA_OUTDATED; compatible version drift blocks with
// 409 SCENARIO_VERSION_CHANGED until the user explicitly confirms adaptation via UpgradeScenario.
func (e *Engine) checkScenarioSchemaCompat(ctx context.Context, activeOnt *spec.CompiledOntology, rec *objstore.ScenarioRecord) error {
	if activeOnt.Version == rec.Meta.BaseOntologyVer {
		return nil
	}
	conflicts, err := e.inspectScenarioSchemaCompat(ctx, activeOnt, rec)
	if err != nil {
		return err
	}
	if len(conflicts) > 0 {
		_, _ = e.Scenarios.UpdateScenarioStatus(ctx, rec.Meta.Ontology, rec.Meta.ScenarioID,
			[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval}, objstore.ScenarioSchemaOutdated, "", "")
		return apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
			"ontology advanced from v%d to v%d with breaking changes on scenario types: %s",
			rec.Meta.BaseOntologyVer, activeOnt.Version, strings.Join(conflicts, "; "))
	}
	return apperr.New(http.StatusConflict, "SCENARIO_VERSION_CHANGED",
		"scenario %s was created on ontology v%d while active version is v%d; explicit user confirmation via POST /scenarios/%s/upgrade is required before adapting to v%d",
		rec.Meta.ScenarioID, rec.Meta.BaseOntologyVer, activeOnt.Version, rec.Meta.ScenarioID, activeOnt.Version).
		WithDetails(map[string]any{
			"scenarioId":            rec.Meta.ScenarioID,
			"baseOntologyVersion":   rec.Meta.BaseOntologyVer,
			"activeOntologyVersion": activeOnt.Version,
			"compatible":            true,
		})
}

// UpgradeScenario explicitly adapts an OPEN or PENDING_APPROVAL Scenario to the active ontology version
// after verifying non-destructive schema compatibility. Direct AI agent calls are rejected so version
// adaptation always requires explicit human confirmation.
func (e *Engine) UpgradeScenario(ctx context.Context, ontology, scenarioID string, actor Actor) (*objstore.ScenarioMeta, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	if actor.Kind == ActorAgent {
		return nil, apperr.New(http.StatusForbidden, "AGENT_UPGRADE_FORBIDDEN",
			"adapting a scenario to a new ontology version requires explicit human confirmation")
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if rec.Meta.IsCrossOntologyChild {
		return nil, linkedChildScenarioError(rec.Meta)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleOwner); err != nil {
		return nil, err
	}
	if rec.Meta.Status == objstore.ScenarioSchemaOutdated {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
			"scenario %s is outdated due to breaking ontology schema changes", scenarioID)
	}
	if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval && rec.Meta.Status != objstore.ScenarioBranchMerged {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
			"scenario %s is %s; only OPEN, PENDING_APPROVAL, or BRANCH_MERGED scenarios can be upgraded", scenarioID, rec.Meta.Status)
	}
	upgradeCtx := ctx
	if rec.Meta.Status == objstore.ScenarioBranchMerged {
		// Upgrading a merged-branch scenario always targets active main.
		upgradeCtx = tenant.WithBranch(ctx, tenant.DefaultBranch)
	}
	activeOnt, err := e.resolveOntology(upgradeCtx, nil)
	if err != nil {
		return nil, err
	}
	children, cerr := e.loadLinkedChildStates(upgradeCtx, ontology, scenarioID, actor)
	if cerr != nil {
		return nil, cerr
	}
	for _, ch := range children {
		if ch.rec.Meta.Status == objstore.ScenarioSchemaOutdated {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
				"linked child scenario %s (%s) is outdated due to breaking ontology schema changes", ch.rec.Meta.ScenarioID, ch.ont.APIName)
		}
		if ch.ont.Version != ch.rec.Meta.BaseOntologyVer {
			childConflicts, cerr := e.inspectScenarioSchemaCompat(ch.ctx, ch.ont, ch.rec)
			if cerr != nil {
				return nil, cerr
			}
			if len(childConflicts) > 0 {
				_, _ = st.UpdateScenarioStatus(ch.ctx, ch.ont.APIName, ch.rec.Meta.ScenarioID,
					[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval, objstore.ScenarioBranchMerged}, objstore.ScenarioSchemaOutdated, "", "")
				return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
					"linked ontology %s advanced from v%d to v%d with breaking changes: %s",
					ch.ont.APIName, ch.rec.Meta.BaseOntologyVer, ch.ont.Version, strings.Join(childConflicts, "; "))
			}
		}
	}
	var updated *objstore.ScenarioMeta
	if rec.Meta.Status != objstore.ScenarioBranchMerged && activeOnt.Version == rec.Meta.BaseOntologyVer {
		cp := rec.Meta
		updated = &cp
	} else {
		conflicts, err := e.inspectScenarioSchemaCompat(upgradeCtx, activeOnt, rec)
		if err != nil {
			return nil, err
		}
		if len(conflicts) > 0 {
			_, _ = st.UpdateScenarioStatus(ctx, rec.Meta.Ontology, rec.Meta.ScenarioID,
				[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval, objstore.ScenarioBranchMerged}, objstore.ScenarioSchemaOutdated, "", "")
			return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
				"ontology advanced from v%d to v%d with breaking changes on scenario types: %s",
				rec.Meta.BaseOntologyVer, activeOnt.Version, strings.Join(conflicts, "; "))
		}
		updated, err = st.UpdateScenarioBaseVersion(ctx, ontology, scenarioID, rec.Meta.BaseOntologyVer, activeOnt.Version)
		if err != nil {
			return nil, mapScenarioErr(err)
		}
	}
	for _, ch := range children {
		if ch.ont.Version != ch.rec.Meta.BaseOntologyVer {
			if _, uerr := st.UpdateScenarioBaseVersion(ch.ctx, ch.ont.APIName, ch.rec.Meta.ScenarioID, ch.rec.Meta.BaseOntologyVer, ch.ont.Version); uerr != nil {
				return nil, mapScenarioErr(uerr)
			}
		}
	}
	return updated, nil
}

// CommitScenario validates schema compatibility and baseline _version optimistic locks, replays
// queued WRITEBACK webhooks (with reverse compensation on failure), atomically commits coalesced
// edits to obj.* + edits.outbox, binds staged attachments, and marks the Scenario COMMITTED.
// When a staged action needs approval it opens one approval request instead (Commit.Status is
// PENDING_APPROVAL); the final approval then commits as actor.
func (e *Engine) CommitScenario(ctx context.Context, ontology, scenarioID string, actor Actor) (*CommitScenarioResult, error) {
	return e.commitScenario(ctx, ontology, scenarioID, actor, nil)
}

func (e *Engine) commitScenario(ctx context.Context, ontology, scenarioID string, actor Actor, approved *scenarioApproval) (*CommitScenarioResult, error) {
	ctx = actorCtx(ctx, actor)
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	if actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	if actor.Kind == ActorAgent {
		return nil, apperr.New(http.StatusForbidden, "AGENT_COMMIT_FORBIDDEN",
			"AI agents must propose scenarios for human approval rather than committing directly")
	}
	rec, err := st.GetScenario(ctx, ontology, scenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if rec.Meta.IsCrossOntologyChild {
		return nil, linkedChildScenarioError(rec.Meta)
	}
	if _, _, err := e.requireScenarioRole(ctx, actor, rec.Meta, objstore.ScenarioRoleOwner); err != nil {
		return nil, err
	}
	if rec.Meta.Status == objstore.ScenarioBranchMerged {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MERGED",
			"scenario %s belonged to branch %q which has been merged into main; explicitly confirm adaptation via POST /scenarios/%s/upgrade before committing",
			scenarioID, tenant.NormalizeBranch(rec.Meta.BranchName), scenarioID)
	}
	if scBranch := tenant.NormalizeBranch(rec.Meta.BranchName); scBranch != tenant.DefaultBranch {
		return nil, apperr.New(http.StatusConflict, "BRANCH_SCENARIO_COMMIT_FORBIDDEN",
			"cannot commit scenario %s directly from non-main branch %q; merge ontology branch %q into main first, then upgrade and commit the scenario",
			scenarioID, scBranch, scBranch).
			WithDetails(map[string]any{"scenarioId": scenarioID, "branchName": scBranch})
	}
	if rec.Meta.Status == objstore.ScenarioSchemaOutdated {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
			"scenario %s is outdated due to breaking ontology schema changes", scenarioID)
	}
	if rec.Meta.Status != objstore.ScenarioOpen && rec.Meta.Status != objstore.ScenarioPendingApproval {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
			"scenario %s is %s; only OPEN or PENDING_APPROVAL scenarios can be committed", scenarioID, rec.Meta.Status)
	}

	activeOnt, err := e.resolveOntology(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := e.checkScenarioSchemaCompat(ctx, activeOnt, rec); err != nil {
		return nil, err
	}
	if children, cerr := e.loadLinkedChildStates(ctx, ontology, scenarioID, actor); cerr != nil {
		return nil, cerr
	} else if len(children) > 0 {
		return e.commitLinkedScenarios(ctx, activeOnt, rec, children, actor, approved)
	}

	// Load untouched baseline objects (guaranteeing no scenario overlay on baseCtx).
	var touchedRefs []objstore.ObjectRef
	for _, typ := range rec.Overlay.TouchedTypes() {
		for pk := range rec.Overlay.Objects[typ] {
			touchedRefs = append(touchedRefs, objstore.ObjectRef{Type: typ, PK: pk})
		}
	}
	baselineObjs, err := e.Objects.GetMany(ctx, activeOnt, touchedRefs)
	if err != nil {
		return nil, err
	}

	// Optimistic concurrency check: every touched object's baseline _version must match BaseVersion.
	for _, typ := range rec.Overlay.TouchedTypes() {
		for pk, item := range rec.Overlay.Objects[typ] {
			ref := objstore.ObjectRef{Type: typ, PK: pk}
			base := baselineObjs[ref]
			if item.BaseVersion == 0 {
				if base != nil && !base.Deleted {
					return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
						"object %s was created concurrently in baseline (version %d)", ref, base.Version).
						WithDetails(map[string]any{"object": ref.String(), "expectedVersion": 0, "actualVersion": base.Version})
				}
			} else {
				if base == nil || base.Deleted {
					return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
						"object %s was deleted concurrently in baseline (expected version %d)", ref, item.BaseVersion).
						WithDetails(map[string]any{"object": ref.String(), "expectedVersion": item.BaseVersion})
				}
				if base.Version != item.BaseVersion {
					return nil, apperr.New(http.StatusConflict, "STALE_OBJECT",
						"object %s changed concurrently in baseline (expected version %d, actual %d)",
						ref, item.BaseVersion, base.Version).
						WithDetails(map[string]any{"object": ref.String(), "expectedVersion": item.BaseVersion, "actualVersion": base.Version})
				}
			}
		}
	}

	edits := objstore.CoalesceScenarioEdits(activeOnt, rec.Overlay)
	if approved == nil {
		if res, err := e.requestScenarioApproval(ctx, activeOnt, rec, actor, edits); res != nil || err != nil {
			return res, err
		}
	} else if approved.ContentDigest != scenarioContentDigest(rec) {
		return nil, apperr.Conflict("APPROVAL_VERSION_CONFLICT", "scenario %s changed while awaiting approval", scenarioID)
	}
	approver := actor.ID
	if approved != nil {
		approver = approved.Approver
	}
	commitRID := newActionRID()
	if len(edits) == 0 && len(rec.Actions) == 0 {
		meta, err := st.UpdateScenarioStatus(ctx, ontology, scenarioID,
			[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval},
			objstore.ScenarioCommitted, approver, commitRID)
		if err != nil {
			return nil, mapScenarioErr(err)
		}
		return &CommitScenarioResult{
			Scenario: *meta,
			Commit: &ApplyResult{
				ActionRID:       commitRID,
				ScenarioID:      scenarioID,
				Status:          StatusCommitted,
				OntologyVersion: activeOnt.Version,
				Validation:      Validation{Result: StatusValid, Criteria: []CriterionResult{}},
				Edits:           summarize(nil),
			},
		}, nil
	}

	before, beforeVers, beforeMarks, err := e.checkEditsDetailed(ctx, activeOnt, nil, edits, baselineObjs, actor)
	if err != nil {
		return nil, err
	}
	if e.Attachments != nil {
		if err := e.Attachments.ValidateEdits(ctx, activeOnt, rec.Meta.CreatedBy, edits); err != nil {
			return nil, err
		}
	}

	// Enforce all CRITICAL cross-object conservation invariants (HC006) against the Scenario overlay
	// before opening approvals, executing external WRITEBACK webhooks, or writing to baseline.
	invChecks, err := e.evaluateScenarioInvariants(ctx, activeOnt, rec.Overlay, actor, true)
	if err != nil {
		return nil, err
	}
	var failedInvariants []ScenarioInvariantCheckResult
	for _, chk := range invChecks {
		if !chk.Passed {
			failedInvariants = append(failedInvariants, chk)
		}
	}
	if len(failedInvariants) > 0 {
		return nil, scenarioInvariantError(failedInvariants)
	}

	// Collect ordered writebacks, post-commit side effects, and staged MDM merge audit entries.
	var writebacks, postEffects []PlannedEffect
	var scenarioMerges []ScenarioMergeLedgerStep
	for _, step := range rec.Actions {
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
			} else if rawStrs, ok := step.Parameters["sourcePks"].([]string); ok {
				sourcePKs = append(sourcePKs, rawStrs...)
			}
			fieldRes, _ := step.Parameters["fieldResolutions"].(map[string]any)
			if otName != "" && targetPK != "" && len(sourcePKs) > 0 {
				scenarioMerges = append(scenarioMerges, ScenarioMergeLedgerStep{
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
			return nil, fmt.Errorf("decode scenario step %d effects: %w", step.Seq, err)
		}
		for _, ef := range stepEffects {
			ef.Name = fmt.Sprintf("step%d:%s", step.Seq, ef.Name)
			if ef.Mode == ModeWriteback {
				writebacks = append(writebacks, ef)
			} else {
				postEffects = append(postEffects, ef)
			}
		}
	}

	_, isPG := e.Committer.(*PGCommitter)
	var promoted map[string]string
	if !isPG && e.CodeGen != nil {
		var perr error
		promoted, perr = promoteDraftEdits(ctx, nil, activeOnt, e.CodeGen, edits)
		if perr != nil {
			return nil, perr
		}
	}

	actionTypeName := scenarioCommitAction
	if len(rec.Actions) == 1 {
		actionTypeName = rec.Actions[0].ActionType
	}
	res := &ApplyResult{
		ActionRID:       commitRID,
		ScenarioID:      scenarioID,
		Status:          StatusCommitted,
		OntologyVersion: activeOnt.Version,
		Validation:      Validation{Result: StatusValid, Criteria: []CriterionResult{}},
		Edits:           summarize(edits),
		PromotedCodes:   promoted,
	}
	params := map[string]any{"scenarioId": scenarioID, "steps": len(rec.Actions)}
	in := &CommitInput{
		Ontology:       activeOnt,
		ActionRID:      commitRID,
		ActionType:     actionTypeName,
		Actor:          actor,
		RequestHash:    requestHash(actionTypeName, params, nil),
		Parameters:     params,
		Edits:          edits,
		Before:         before,
		BeforeVersions: beforeVers,
		BeforeMarkings: beforeMarks,
		Effects:        postEffects,
		Result:         res,
		ScenarioID:     scenarioID,
		ScenarioActor:  approver,
		ScenarioMerges: scenarioMerges,
	}

	var committed *ApplyResult
	switch {
	case len(writebacks) > 0 && e.Dispatcher != nil:
		allEffects := make([]PlannedEffect, 0, len(writebacks)+len(postEffects))
		allEffects = append(allEffects, writebacks...)
		allEffects = append(allEffects, postEffects...)
		in.Effects = allEffects
		committed, err = e.applyWriteback(ctx, in)
		if err != nil {
			return nil, mapCommitErr(err)
		}

	case len(writebacks) > 0 && e.Webhooks != nil:
		// Synchronous replay fallback when Temporal dispatcher is not configured (e.g. unit tests).
		if err := e.replayScenarioWritebacks(ctx, commitRID, writebacks); err != nil {
			return nil, err
		}
		committed, err = e.Committer.Commit(ctx, in)
		if err != nil {
			compErr := e.compensateScenarioWritebacks(ctx, commitRID, writebacks)
			mapped := mapCommitErr(err)
			if compErr != nil {
				return nil, apperr.New(http.StatusConflict, "WRITEBACK_INCONSISTENT",
					"commit failed (%v) and compensation failed (%v)", mapped, compErr)
			}
			return nil, mapped
		}
		e.dispatchSideEffects(ctx, committed.ActionRID, len(postEffects))

	case len(writebacks) > 0:
		return nil, apperr.New(http.StatusNotImplemented, "WRITEBACK_NOT_SUPPORTED",
			"scenario %s has %d queued WRITEBACK webhook(s) but no webhook executor or workflow dispatcher is configured",
			scenarioID, len(writebacks))

	default:
		committed, err = e.Committer.Commit(ctx, in)
		if err != nil {
			return nil, mapCommitErr(err)
		}
		e.dispatchSideEffects(ctx, committed.ActionRID, len(postEffects))
	}

	committed.ScenarioID = scenarioID
	if !isPG && e.Attachments != nil {
		_ = e.Attachments.BindEdits(ctx, activeOnt, rec.Meta.CreatedBy, edits)
	}
	var meta *objstore.ScenarioMeta
	if isPG {
		if latest, gerr := st.GetScenario(ctx, ontology, scenarioID); gerr == nil && latest != nil && latest.Meta.Status == objstore.ScenarioCommitted {
			m := latest.Meta
			meta = &m
		}
	}
	if meta == nil {
		meta, err = st.UpdateScenarioStatus(ctx, ontology, scenarioID,
			[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval},
			objstore.ScenarioCommitted, approver, committed.ActionRID)
		if err != nil {
			return nil, mapScenarioErr(err)
		}
	}
	return &CommitScenarioResult{Scenario: *meta, Commit: committed}, nil
}

func (e *Engine) replayScenarioWritebacks(ctx context.Context, commitRID string, writebacks []PlannedEffect) error {
	for i, wb := range writebacks {
		if wb.Request == nil {
			continue
		}
		_, err := doWebhookWithRetry(ctx, e.Webhooks, *wb.Request, commitRID+":"+wb.Name+":WRITEBACK")
		if err != nil {
			compErr := e.compensateScenarioWritebacks(ctx, commitRID, writebacks[:i])
			if compErr != nil {
				return apperr.New(http.StatusConflict, "WRITEBACK_INCONSISTENT",
					"write-back %s failed (%v) and compensation failed (%v)", wb.Name, err, compErr)
			}
			if i > 0 {
				return apperr.New(http.StatusConflict, "WRITEBACK_FAILED",
					"write-back %s failed (%v); %d earlier write-back(s) were compensated", wb.Name, err, i).
					WithDetails(map[string]any{"actionRid": commitRID, "status": StatusCompensated})
			}
			return apperr.New(http.StatusFailedDependency, "WRITEBACK_FAILED",
				"write-back %s failed: %v", wb.Name, err).
				WithDetails(map[string]any{"actionRid": commitRID})
		}
	}
	return nil
}

func (e *Engine) compensateScenarioWritebacks(ctx context.Context, commitRID string, completed []PlannedEffect) error {
	for i := len(completed) - 1; i >= 0; i-- {
		wb := completed[i]
		if wb.Compensate == nil {
			return fmt.Errorf("effect %s has no compensate call", wb.Name)
		}
		if _, err := doWebhookWithRetry(ctx, e.Webhooks, *wb.Compensate, commitRID+":"+wb.Name+":COMPENSATE"); err != nil {
			return fmt.Errorf("compensate %s: %w", wb.Name, err)
		}
	}
	return nil
}

func doWebhookWithRetry(ctx context.Context, exec *webhook.Executor, req webhook.Request, idemKey string) (*webhook.Response, error) {
	maxAttempts := req.Retry.Max
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		resp, err := exec.Do(ctx, req, idemKey)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if webhook.IsPermanent(err) {
			return resp, err
		}
	}
	return nil, lastErr
}

// overlayObjectLoader wraps a non-SQL ObjectLoader so in-memory tests merge ScenarioOverlay reads.
type overlayObjectLoader struct {
	base ObjectLoader
	ov   *objstore.ScenarioOverlay
}

func (e *Engine) loaderForOverlay(ov *objstore.ScenarioOverlay) ObjectLoader {
	if ov == nil {
		return e.Objects
	}
	if _, isPG := e.Objects.(*objstore.Store); isPG {
		return e.Objects // *objstore.Store reads ScenarioOverlay directly from ctx in SQL
	}
	return &overlayObjectLoader{base: e.Objects, ov: ov}
}

func (l *overlayObjectLoader) GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	base, err := l.base.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	return objstore.OverlayGetMany(base, l.ov, refs), nil
}

func (l *overlayObjectLoader) Find(ctx context.Context, ont *spec.CompiledOntology, typ string, f objstore.Filter, page objstore.Page) ([]*objstore.Object, string, error) {
	// Fetch unfiltered baseline objects of typ and apply overlay + filter in memory.
	var all []*objstore.Object
	tok := ""
	for {
		chunk, next, err := l.base.Find(ctx, ont, typ, objstore.Filter{}, objstore.Page{Size: 1000, Token: tok})
		if err != nil {
			return nil, "", err
		}
		all = append(all, chunk...)
		if next == "" {
			break
		}
		tok = next
	}
	merged := objstore.OverlaySlice(all, l.ov, typ)
	ot := ont.ObjectTypes[typ]
	var conds []objstore.Where
	for k, v := range f.Eq {
		conds = append(conds, objstore.Where{Eq: &objstore.Cmp{Field: k, Value: v}})
	}
	for k, vs := range f.In {
		conds = append(conds, objstore.Where{In: &objstore.InCmp{Field: k, Values: vs}})
	}
	var w *objstore.Where
	if len(conds) == 1 {
		w = &conds[0]
	} else if len(conds) > 1 {
		w = &objstore.Where{And: conds}
	}
	size := page.Size
	if size <= 0 {
		size = 100
	}
	var matched []*objstore.Object
	for _, o := range merged {
		if page.Token != "" && o.Ref.PK <= page.Token {
			continue
		}
		if w != nil && ot != nil {
			ok, err := objstore.EvalWhere(ot, o.Props, w)
			if err != nil {
				return nil, "", err
			}
			if !ok {
				continue
			}
		}
		matched = append(matched, o)
	}
	nextTok := ""
	if len(matched) > size {
		matched = matched[:size]
		nextTok = matched[size-1].Ref.PK
	}
	return matched, nextTok, nil
}

func (e *Engine) loadScenarioForApply(ctx context.Context, ont *spec.CompiledOntology, req ApplyRequest) (*objstore.ScenarioRecord, error) {
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	rec, err := st.GetScenario(ctx, ont.APIName, req.ScenarioID)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	minRole := objstore.ScenarioRoleContributor
	if req.Mode == ModeValidate {
		minRole = objstore.ScenarioRoleViewer
	}
	if _, _, err := e.requireScenarioRole(ctx, req.Actor, rec.Meta, minRole); err != nil {
		return nil, err
	}
	reqBranch := tenant.BranchFrom(ctx)
	scBranch := tenant.NormalizeBranch(rec.Meta.BranchName)
	if rec.Meta.Status == objstore.ScenarioBranchMerged {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MERGED",
			"scenario %s belonged to branch %q which has been merged into main; upgrade it via POST /scenarios/%s/upgrade or discard it",
			req.ScenarioID, scBranch, req.ScenarioID)
	}
	if scBranch != reqBranch {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MISMATCH",
			"scenario %s belongs to branch %q, not %q", req.ScenarioID, scBranch, reqBranch).
			WithDetails(map[string]any{"scenarioId": req.ScenarioID, "scenarioBranch": scBranch, "requestBranch": reqBranch})
	}
	if req.Mode == ModeApply && rec.Meta.Status != objstore.ScenarioOpen {
		if rec.Meta.Status == objstore.ScenarioSchemaOutdated {
			return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
				"scenario %s is outdated due to breaking ontology schema changes", req.ScenarioID)
		}
		return nil, apperr.New(http.StatusConflict, "SCENARIO_NOT_OPEN",
			"scenario %s is %s; only OPEN scenarios accept actions", req.ScenarioID, rec.Meta.Status)
	}
	if err := e.checkScenarioSchemaCompat(ctx, ont, rec); err != nil {
		return nil, err
	}
	return rec, nil
}

func (e *Engine) applyToScenario(baseCtx context.Context, ont *spec.CompiledOntology, at *spec.ActionType,
	req ApplyRequest, rec *objstore.ScenarioRecord, val Validation, edits []objstore.Edit, effects []PlannedEffect, needsApproval bool, sealedMasks map[string]string) (*ApplyResult, error) {

	// Collect all referenced baseline objects so AppendScenarioActionSerial can fold under FOR UPDATE
	// even if concurrent contributors touched objects since rec was initially read.
	var refs []objstore.ObjectRef
	seen := map[objstore.ObjectRef]bool{}
	note := func(r objstore.ObjectRef) {
		if r.Type == "" || r.PK == "" || seen[r] {
			return
		}
		seen[r] = true
		refs = append(refs, r)
	}
	for _, ed := range edits {
		note(ed.Ref)
		if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
			note(ed.Target)
		}
	}
	var baseline map[objstore.ObjectRef]*objstore.Object
	if len(refs) > 0 {
		loaded, err := e.Objects.GetMany(baseCtx, ont, refs)
		if err != nil {
			return nil, err
		}
		baseline = loaded
	}

	var effectsRaw json.RawMessage
	if len(effects) > 0 {
		b, err := json.Marshal(effects)
		if err != nil {
			return nil, err
		}
		effectsRaw = b
	}
	params, err := e.keepParams(baseCtx, ont, at, req.Parameters, sealedMasks)
	if err != nil {
		return nil, err
	}
	actionRID := newActionRID()
	entry := objstore.ScenarioActionEntry{
		ScenarioID:     req.ScenarioID,
		ActionRID:      actionRID,
		ActionType:     at.APIName,
		ActorID:        req.Actor.ID,
		OnBehalfOf:     req.Actor.OnBehalfOf,
		Parameters:     params,
		Edits:          edits,
		PlannedEffects: effectsRaw,

		RequiresApproval: &needsApproval,
	}
	if _, err := e.Scenarios.AppendScenarioActionSerial(baseCtx, ont, req.ScenarioID, entry, baseline); err != nil {
		return nil, mapScenarioErr(err)
	}
	return &ApplyResult{
		ActionRID:       actionRID,
		ScenarioID:      req.ScenarioID,
		Status:          StatusScenarioApplied,
		OntologyVersion: ont.Version,
		Validation:      val,
		Edits:           summarize(edits),
	}, nil
}

// ---------- Scenario HTTP Handlers ----------

func (h *Handler) createScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var req CreateScenarioRequest
	if r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	meta, err := h.Engine.CreateScenario(r.Context(), actor, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, meta)
}

func (h *Handler) listScenarios(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	list, err := h.Engine.ListScenarios(r.Context(), h.requestOntology(r), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (h *Handler) getScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	detail, err := h.Engine.GetScenarioDetail(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) proposeScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	meta, err := h.Engine.ProposeScenario(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, meta)
}

func (h *Handler) commitScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	res, err := h.Engine.CommitScenario(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	status := http.StatusOK
	if res.Commit != nil && res.Commit.Status == StatusPendingApproval {
		status = http.StatusAccepted
	}
	httpx.WriteJSON(w, status, res)
}

func (h *Handler) discardScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	meta, err := h.Engine.DiscardScenario(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, meta)
}

func (h *Handler) upgradeScenario(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	meta, err := h.Engine.UpgradeScenario(r.Context(), h.requestOntology(r), chi.URLParam(r, "scenarioId"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, meta)
}
