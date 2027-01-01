package action

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// scenarioCommitAction is the action type recorded on the approval request and run of a scenario commit.
const scenarioCommitAction = "scenario.commit"

// scenarioApproval is a granted approval of a scenario commit.
type scenarioApproval struct {
	ContentDigest string // what the approvers decided on
	Approver      string // who gave the last approval
}

// scenarioContentDigest identifies the steps of a scenario and the ontology version they are adapted to.
func scenarioContentDigest(rec *objstore.ScenarioRecord) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s/%d", rec.Meta.ScenarioID, rec.Meta.BaseOntologyVer)
	for _, step := range rec.Actions {
		fmt.Fprintf(h, "/%s", step.ActionRID)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// scenarioStages merges the approval stages of every staged action that needs approval, in staging order.
// Stages that ask the same people about the same object appear once.
func (e *Engine) scenarioStages(ctx context.Context, ont *spec.CompiledOntology, rec *objstore.ScenarioRecord) ([]RequestStage, error) {
	var out []RequestStage
	for _, step := range rec.Actions {
		if step.RequiresApproval != nil && !*step.RequiresApproval {
			continue
		}
		if step.ActionType == notAnAction {
			groups := append([]string(nil), e.ApproverGroups...)
			if len(groups) == 0 {
				groups = []string{"platform_admin", "sys_admin"}
			}
			st := RequestStage{
				ApprovalStage: spec.ApprovalStage{
					Name:              "mdm-merge-review",
					ApproverGroups:    groups,
					RequiredApprovals: 1,
				},
			}
			known := false
			for _, o := range out {
				known = known || reflect.DeepEqual(o, st)
			}
			if !known {
				out = append(out, st)
			}
			continue
		}
		at := ont.ActionTypes[step.ActionType]
		if at == nil || at.Approval == nil || len(at.Approval.Stages) == 0 {
			if step.RequiresApproval == nil && at != nil {
				continue // never declared an approval
			}
			return nil, apperr.Conflict("SCENARIO_APPROVAL_UNRESOLVED",
				"step %d (%s) needs approval, but ontology v%d no longer says by whom", step.Seq, step.ActionType, ont.Version)
		}
		params, err := e.openParams(ctx, step.Parameters)
		if err != nil {
			return nil, err
		}
		stages, err := e.resolveRequestStages(ctx, ont, at, params, nil)
		if err != nil {
			return nil, err
		}
		for _, st := range stages {
			known := false
			for _, o := range out {
				known = known || reflect.DeepEqual(o, st)
			}
			if !known {
				out = append(out, st)
			}
		}
	}
	return out, nil
}

// requestScenarioApproval opens the approval request for committing a scenario, or returns the open one. It
// returns nil when no staged action needs approval. The scenario accepts no further actions meanwhile.
func (e *Engine) requestScenarioApproval(ctx context.Context, ont *spec.CompiledOntology, rec *objstore.ScenarioRecord, actor Actor, edits []objstore.Edit) (*CommitScenarioResult, error) {
	stages, err := e.scenarioStages(ctx, ont, rec)
	if err != nil || len(stages) == 0 {
		return nil, err
	}
	if e.Approvals == nil {
		return nil, apperr.New(http.StatusNotImplemented, "APPROVAL_STORE_UNAVAILABLE", "scenario %s needs approval but approval store is not configured", rec.Meta.ScenarioID)
	}
	pending := func(ar *ApprovalRequest, meta objstore.ScenarioMeta) *CommitScenarioResult {
		return &CommitScenarioResult{Scenario: meta, Commit: &ApplyResult{
			ScenarioID: meta.ScenarioID, Status: StatusPendingApproval, ApprovalID: ar.ID, ApprovalRID: ar.RID, CurrentStage: ar.CurrentStage,
			OntologyVersion: ont.Version, Validation: Validation{Result: StatusValid, Criteria: []CriterionResult{}}, Edits: summarize(edits),
		}}
	}
	open, err := e.ListApprovals(ctx, rec.Meta.Ontology, StatusPendingApproval, scenarioCommitAction, 200)
	if err != nil {
		return nil, err
	}
	for _, ar := range open {
		if ar.Status == StatusPendingApproval && ar.Parameters["scenarioId"] == rec.Meta.ScenarioID && ar.Parameters["contentDigest"] == scenarioContentDigest(rec) {
			return pending(ar, rec.Meta), nil
		}
	}

	// Freeze first, then describe: a step staged in between belongs to the request.
	meta, err := e.Scenarios.UpdateScenarioStatus(ctx, rec.Meta.Ontology, rec.Meta.ScenarioID,
		[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval}, objstore.ScenarioPendingApproval, "", "")
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	if rec, err = e.Scenarios.GetScenario(ctx, meta.Ontology, meta.ScenarioID); err != nil {
		return nil, mapScenarioErr(err)
	}
	if stages, err = e.scenarioStages(ctx, ont, rec); err != nil {
		return nil, err
	}
	steps := make([]any, 0, len(rec.Actions))
	for _, step := range rec.Actions {
		steps = append(steps, map[string]any{"actionType": step.ActionType, "actorId": step.ActorID, "parameters": step.Parameters})
	}
	now := e.nowTime()
	ar := &ApprovalRequest{
		ID: "apr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16], RID: "ri.approval-request." + uuid.NewString(),
		OrgID: tenant.OrgFrom(ctx), Ontology: ont.APIName, OntologyVersion: ont.Version,
		ActionType: scenarioCommitAction, Status: StatusPendingApproval, Stages: stages,
		Parameters: map[string]any{"scenarioId": meta.ScenarioID, "scenarioName": meta.Name, "contentDigest": scenarioContentDigest(rec), "steps": steps},
		Actor:      actor,
		Summary:    fmt.Sprintf("Commit of scenario %q (%d step(s)) submitted by %s (%d stage(s))", meta.Name, len(steps), actor.ID, len(stages)),
		ExpiresAt:  stageDeadline(now, stages[0].ApprovalStage), CreatedAt: now, UpdatedAt: now, Decisions: []ApprovalDecision{},
	}
	if err := e.Approvals.Create(ctx, ar); err != nil {
		e.reopenScenario(ctx, ar)
		return nil, apperr.New(http.StatusInternalServerError, "APPROVAL_CREATE_FAILED", "cannot create approval request").Wrap(err)
	}
	e.notifyApprovalStage(ctx, ar, 0, true)
	return pending(ar, *meta), nil
}

// requestLinkedScenarioApproval opens a unified approval request covering parent + all linked
// cross-ontology child scenarios when any staged step on either side requires approval.
func (e *Engine) requestLinkedScenarioApproval(
	ctx context.Context,
	parentOnt *spec.CompiledOntology,
	parentRec *objstore.ScenarioRecord,
	children []linkedChildState,
	actor Actor,
	allEdits []objstore.Edit,
	digest string,
) (*CommitScenarioResult, error) {
	stages, err := e.linkedScenarioStages(ctx, parentOnt, parentRec, children)
	if err != nil || len(stages) == 0 {
		return nil, err
	}
	if e.Approvals == nil {
		return nil, apperr.New(http.StatusNotImplemented, "APPROVAL_STORE_UNAVAILABLE", "scenario %s needs approval but approval store is not configured", parentRec.Meta.ScenarioID)
	}
	pending := func(ar *ApprovalRequest, meta objstore.ScenarioMeta) *CommitScenarioResult {
		return &CommitScenarioResult{Scenario: meta, Commit: &ApplyResult{
			ScenarioID: meta.ScenarioID, Status: StatusPendingApproval, ApprovalID: ar.ID, ApprovalRID: ar.RID, CurrentStage: ar.CurrentStage,
			OntologyVersion: parentOnt.Version, Validation: Validation{Result: StatusValid, Criteria: []CriterionResult{}}, Edits: summarize(allEdits),
		}}
	}
	open, err := e.ListApprovals(ctx, parentRec.Meta.Ontology, StatusPendingApproval, scenarioCommitAction, 200)
	if err != nil {
		return nil, err
	}
	for _, ar := range open {
		if ar.Status == StatusPendingApproval && ar.Parameters["scenarioId"] == parentRec.Meta.ScenarioID && ar.Parameters["contentDigest"] == digest {
			return pending(ar, parentRec.Meta), nil
		}
	}

	meta, err := e.Scenarios.UpdateScenarioStatus(ctx, parentRec.Meta.Ontology, parentRec.Meta.ScenarioID,
		[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval}, objstore.ScenarioPendingApproval, "", "")
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	for _, ch := range children {
		_, _ = e.Scenarios.UpdateScenarioStatus(ch.ctx, ch.ont.APIName, ch.rec.Meta.ScenarioID,
			[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval}, objstore.ScenarioPendingApproval, "", "")
	}
	steps := make([]any, 0, len(parentRec.Actions))
	for _, step := range parentRec.Actions {
		steps = append(steps, map[string]any{"ontology": parentOnt.APIName, "actionType": step.ActionType, "actorId": step.ActorID, "parameters": step.Parameters})
	}
	for _, ch := range children {
		for _, step := range ch.rec.Actions {
			steps = append(steps, map[string]any{"ontology": ch.ont.APIName, "actionType": step.ActionType, "actorId": step.ActorID, "parameters": step.Parameters})
		}
	}
	now := e.nowTime()
	ar := &ApprovalRequest{
		ID: "apr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16], RID: "ri.approval-request." + uuid.NewString(),
		OrgID: tenant.OrgFrom(ctx), Ontology: parentOnt.APIName, OntologyVersion: parentOnt.Version,
		ActionType: scenarioCommitAction, Status: StatusPendingApproval, Stages: stages,
		Parameters: map[string]any{"scenarioId": meta.ScenarioID, "scenarioName": meta.Name, "contentDigest": digest, "steps": steps},
		Actor:      actor,
		Summary:    fmt.Sprintf("Commit of cross-ontology scenario %q (%d step(s)) submitted by %s (%d stage(s))", meta.Name, len(steps), actor.ID, len(stages)),
		ExpiresAt:  stageDeadline(now, stages[0].ApprovalStage), CreatedAt: now, UpdatedAt: now, Decisions: []ApprovalDecision{},
	}
	if err := e.Approvals.Create(ctx, ar); err != nil {
		e.reopenScenario(ctx, ar)
		return nil, apperr.New(http.StatusInternalServerError, "APPROVAL_CREATE_FAILED", "cannot create approval request").Wrap(err)
	}
	e.notifyApprovalStage(ctx, ar, 0, true)
	return pending(ar, *meta), nil
}

// reopenScenario lets the author change a scenario again after its commit was not approved or not possible.
func (e *Engine) reopenScenario(ctx context.Context, ar *ApprovalRequest) {
	id, _ := ar.Parameters["scenarioId"].(string)
	if ar.ActionType != scenarioCommitAction || e.Scenarios == nil || id == "" {
		return
	}
	_, _ = e.Scenarios.UpdateScenarioStatus(ctx, ar.Ontology, id, []string{objstore.ScenarioPendingApproval}, objstore.ScenarioOpen, "", "")
	if children, err := e.Scenarios.ListCrossOntologyChildScenarios(ctx, ar.Ontology, id); err == nil {
		for _, ch := range children {
			_, _ = e.Scenarios.UpdateScenarioStatus(ctx, ch.Meta.Ontology, ch.Meta.ScenarioID, []string{objstore.ScenarioPendingApproval}, objstore.ScenarioOpen, "", "")
		}
	}
}

// requesters returns everyone who stands behind a request: the person who submitted it, the agent they used
// and, for a scenario, its owner and the authors of its steps. None of them may decide it.
func (e *Engine) requesters(ctx context.Context, ar *ApprovalRequest) (map[string]bool, error) {
	out := map[string]bool{ar.Actor.ID: true, person(ar.Actor): true}
	if ar.ActionType != scenarioCommitAction {
		return out, nil
	}
	st, err := e.requireScenarios()
	if err != nil {
		return nil, err
	}
	id, _ := ar.Parameters["scenarioId"].(string)
	rec, err := st.GetScenario(ctx, ar.Ontology, id)
	if err != nil {
		return nil, mapScenarioErr(err)
	}
	out[rec.Meta.CreatedBy] = true
	for _, step := range rec.Actions {
		out[step.ActorID] = true
		if step.OnBehalfOf != "" {
			out[step.OnBehalfOf] = true
		}
	}
	if children, cerr := st.ListCrossOntologyChildScenarios(ctx, ar.Ontology, id); cerr == nil {
		for _, crec := range children {
			if crec != nil {
				for _, step := range crec.Actions {
					out[step.ActorID] = true
					if step.OnBehalfOf != "" {
						out[step.OnBehalfOf] = true
					}
				}
			}
		}
	}
	return out, nil
}

// person is the human (or service) accountable for what an actor does: the user an agent acts for.
func person(a Actor) string {
	if a.OnBehalfOf != "" {
		return a.OnBehalfOf
	}
	return a.ID
}
