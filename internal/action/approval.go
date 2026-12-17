package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	StatusPendingApproval = "PENDING_APPROVAL"
	ApprovalApproved      = "APPROVED"
	ApprovalRejected      = "REJECTED"
	ApprovalExpired       = "EXPIRED"
	ApprovalApplied       = "APPLIED"
	ApprovalConflict      = "CONFLICT"
	ApprovalFailed        = "FAILED"
)

// ApprovalDecision records one approver's vote on a stage of an ApprovalRequest.
type ApprovalDecision struct {
	ID           int64     `json:"id,omitempty"`
	RequestID    string    `json:"requestId"`
	StageIndex   int       `json:"stageIndex"`
	ApproverID   string    `json:"approverId"`
	ApproverName string    `json:"approverName,omitempty"`
	Decision     string    `json:"decision"` // APPROVE | REJECT | ESCALATE
	Comment      string    `json:"comment,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}

// ApprovalRequest is a pending or completed multi-stage approval workflow for a governed ActionType.
type ApprovalRequest struct {
	ID               string               `json:"id"`
	RID              string               `json:"rid"`
	OrgID            string               `json:"orgId"`
	Ontology         string               `json:"ontology"`
	OntologyVersion  int64                `json:"ontologyVersion"`
	ActionType       string               `json:"actionType"`
	Status           string               `json:"status"`
	CurrentStage     int                  `json:"currentStage"`
	Stages           []spec.ApprovalStage `json:"stages"`
	Parameters       map[string]any       `json:"parameters"`
	Actor            Actor                `json:"actor"`
	BaselineVersions map[string]int64     `json:"baselineVersions,omitempty"`
	Summary          string               `json:"summary,omitempty"`
	AppliedActionRID string               `json:"appliedActionRid,omitempty"`
	ErrorMessage     string               `json:"errorMessage,omitempty"`
	ExpiresAt        *time.Time           `json:"expiresAt,omitempty"`
	CreatedAt        time.Time            `json:"createdAt"`
	UpdatedAt        time.Time            `json:"updatedAt"`
	Decisions        []ApprovalDecision   `json:"decisions"`
}

// ApprovalDecisionResult is returned by POST /approvals/{id}/approve|reject.
type ApprovalDecisionResult struct {
	Request     *ApprovalRequest `json:"request"`
	ApplyResult *ApplyResult     `json:"applyResult,omitempty"`
}

// ApprovalStore persists multi-stage Action approval requests and decisions.
type ApprovalStore interface {
	Create(ctx context.Context, req *ApprovalRequest) error
	Get(ctx context.Context, ontology, id string) (*ApprovalRequest, error)
	List(ctx context.Context, ontology, status, actionType string, limit int) ([]*ApprovalRequest, error)
	AddDecision(ctx context.Context, d ApprovalDecision) error
	Update(ctx context.Context, req *ApprovalRequest) error
}

// PGApprovalStore implements ApprovalStore on PostgreSQL edits.approval_request / approval_decision.
type PGApprovalStore struct {
	DB *pgxpool.Pool
}

func (s *PGApprovalStore) Create(ctx context.Context, req *ApprovalRequest) error {
	stagesJSON, _ := json.Marshal(req.Stages)
	paramsJSON, _ := json.Marshal(req.Parameters)
	actorJSON, _ := json.Marshal(req.Actor)
	baseJSON, _ := json.Marshal(req.BaselineVersions)
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO edits.approval_request
  (id, rid, org_id, ontology, ontology_version, action_type, status, current_stage,
   stages, params, actor, baseline_versions, summary, expires_at, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			req.ID, req.RID, req.OrgID, req.Ontology, req.OntologyVersion, req.ActionType,
			req.Status, req.CurrentStage, stagesJSON, paramsJSON, actorJSON, baseJSON,
			req.Summary, req.ExpiresAt, req.CreatedAt, req.UpdatedAt)
		return err
	})
}

func (s *PGApprovalStore) Get(ctx context.Context, ontology, id string) (*ApprovalRequest, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ApprovalRequest
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, rid, org_id, ontology, ontology_version, action_type, status, current_stage,
       stages, params, actor, baseline_versions, summary, applied_action_rid,
       error_message, expires_at, created_at, updated_at
FROM edits.approval_request
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR rid = $3)`, orgID, ontology, id)
		rec, err := scanApprovalRequest(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		decs, err := loadApprovalDecisions(ctx, tx, orgID, rec.ID)
		if err != nil {
			return err
		}
		rec.Decisions = decs
		out = rec
		return nil
	})
	return out, err
}

func (s *PGApprovalStore) List(ctx context.Context, ontology, status, actionType string, limit int) ([]*ApprovalRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalRequest
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, rid, org_id, ontology, ontology_version, action_type, status, current_stage,
       stages, params, actor, baseline_versions, summary, applied_action_rid,
       error_message, expires_at, created_at, updated_at
FROM edits.approval_request
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR status = $3)
  AND ($4 = '' OR action_type = $4)
ORDER BY created_at DESC LIMIT $5`, orgID, ontology, status, actionType, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanApprovalRequest(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, rec := range out {
			decs, derr := loadApprovalDecisions(ctx, tx, orgID, rec.ID)
			if derr != nil {
				return derr
			}
			rec.Decisions = decs
		}
		return nil
	})
	return out, err
}

func (s *PGApprovalStore) AddDecision(ctx context.Context, d ApprovalDecision) error {
	orgID := tenant.OrgFrom(ctx)
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO edits.approval_decision (org_id, request_id, stage_index, approver_id, approver_name, decision, comment, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			orgID, d.RequestID, d.StageIndex, d.ApproverID, d.ApproverName, d.Decision, d.Comment, d.CreatedAt)
		return err
	})
}

func (s *PGApprovalStore) Update(ctx context.Context, req *ApprovalRequest) error {
	orgID := tenant.OrgFrom(ctx)
	stagesJSON, _ := json.Marshal(req.Stages)
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
UPDATE edits.approval_request
SET status = $1, current_stage = $2, stages = $3, applied_action_rid = $4,
    error_message = $5, expires_at = $6, updated_at = $7
WHERE org_id = $8 AND id = $9`,
			req.Status, req.CurrentStage, stagesJSON, req.AppliedActionRID,
			req.ErrorMessage, req.ExpiresAt, req.UpdatedAt, orgID, req.ID)
		return err
	})
}

func scanApprovalRequest(row pgx.Row) (*ApprovalRequest, error) {
	var r ApprovalRequest
	var stagesB, paramsB, actorB, baseB []byte
	if err := row.Scan(&r.ID, &r.RID, &r.OrgID, &r.Ontology, &r.OntologyVersion, &r.ActionType,
		&r.Status, &r.CurrentStage, &stagesB, &paramsB, &actorB, &baseB,
		&r.Summary, &r.AppliedActionRID, &r.ErrorMessage, &r.ExpiresAt, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(stagesB, &r.Stages)
	_ = json.Unmarshal(paramsB, &r.Parameters)
	_ = json.Unmarshal(actorB, &r.Actor)
	_ = json.Unmarshal(baseB, &r.BaselineVersions)
	if r.Decisions == nil {
		r.Decisions = []ApprovalDecision{}
	}
	return &r, nil
}

func loadApprovalDecisions(ctx context.Context, tx pgx.Tx, orgID, reqID string) ([]ApprovalDecision, error) {
	rows, err := tx.Query(ctx, `
SELECT id, request_id, stage_index, approver_id, approver_name, decision, comment, created_at
FROM edits.approval_decision
WHERE org_id = $1 AND request_id = $2
ORDER BY created_at ASC, id ASC`, orgID, reqID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ApprovalDecision{}
	for rows.Next() {
		var d ApprovalDecision
		if err := rows.Scan(&d.ID, &d.RequestID, &d.StageIndex, &d.ApproverID, &d.ApproverName, &d.Decision, &d.Comment, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MemApprovalStore is an in-memory ApprovalStore for unit tests.
type MemApprovalStore struct {
	mu   sync.Mutex
	reqs map[string]*ApprovalRequest
}

func NewMemApprovalStore() *MemApprovalStore {
	return &MemApprovalStore{reqs: map[string]*ApprovalRequest{}}
}

func (m *MemApprovalStore) Create(ctx context.Context, req *ApprovalRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneApprovalRequest(req)
	m.reqs[cp.OrgID+":"+cp.ID] = cp
	return nil
}

func (m *MemApprovalStore) Get(ctx context.Context, ontology, id string) (*ApprovalRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for _, r := range m.reqs {
		if r.OrgID == orgID && r.Ontology == ontology && (r.ID == id || r.RID == id) {
			return cloneApprovalRequest(r), nil
		}
	}
	return nil, nil
}

func (m *MemApprovalStore) List(ctx context.Context, ontology, status, actionType string, limit int) ([]*ApprovalRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var out []*ApprovalRequest
	for _, r := range m.reqs {
		if r.OrgID != orgID || r.Ontology != ontology {
			continue
		}
		if status != "" && r.Status != status {
			continue
		}
		if actionType != "" && r.ActionType != actionType {
			continue
		}
		out = append(out, cloneApprovalRequest(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemApprovalStore) AddDecision(ctx context.Context, d ApprovalDecision) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	r := m.reqs[orgID+":"+d.RequestID]
	if r == nil {
		return errors.New("approval request not found")
	}
	for _, existing := range r.Decisions {
		if existing.StageIndex == d.StageIndex && existing.ApproverID == d.ApproverID {
			return errors.New("duplicate decision")
		}
	}
	d.ID = int64(len(r.Decisions) + 1)
	r.Decisions = append(r.Decisions, d)
	return nil
}

func (m *MemApprovalStore) Update(ctx context.Context, req *ApprovalRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	existing := m.reqs[orgID+":"+req.ID]
	if existing == nil {
		return errors.New("approval request not found")
	}
	cp := cloneApprovalRequest(req)
	cp.Decisions = append([]ApprovalDecision(nil), existing.Decisions...)
	m.reqs[orgID+":"+req.ID] = cp
	return nil
}

func cloneApprovalRequest(r *ApprovalRequest) *ApprovalRequest {
	b, _ := json.Marshal(r)
	var cp ApprovalRequest
	_ = json.Unmarshal(b, &cp)
	if cp.Decisions == nil {
		cp.Decisions = []ApprovalDecision{}
	}
	return &cp
}

func (e *Engine) nowTime() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func stageDeadline(now time.Time, st spec.ApprovalStage) *time.Time {
	if st.TimeoutMinutes <= 0 {
		return nil
	}
	t := now.Add(time.Duration(st.TimeoutMinutes) * time.Minute)
	return &t
}

// shouldRequireApproval evaluates at.Approval.When (if set) against CEL vars.
func (e *Engine) shouldRequireApproval(ont *spec.CompiledOntology, at *spec.ActionType, vars map[string]any) (bool, error) {
	if at == nil || at.Approval == nil || len(at.Approval.Stages) == 0 {
		return false, nil
	}
	if strings.TrimSpace(at.Approval.When) == "" {
		return true, nil
	}
	env, _, err := e.compiledAction(ont, at)
	if err != nil {
		return false, err
	}
	prg, err := env.Compile(at.Approval.When)
	if err != nil {
		return false, fmt.Errorf("approval.when does not compile: %w", err)
	}
	return prg.EvalBool(vars)
}

func (e *Engine) createApprovalRequest(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, req ApplyRequest, val Validation, edits []objstore.Edit, objs map[objstore.ObjectRef]*objstore.Object) (*ApplyResult, error) {
	if e.Approvals == nil {
		return nil, apperr.New(http.StatusNotImplemented, "APPROVAL_STORE_UNAVAILABLE", "action %s requires approval but approval store is not configured", at.APIName)
	}
	now := e.nowTime()
	id := "apr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	rid := "ri.approval-request." + uuid.NewString()

	baseline := map[string]int64{}
	for ref, o := range objs {
		if o != nil {
			baseline[ref.Type+":"+ref.PK] = o.Version
		}
	}
	for _, ed := range edits {
		if ed.ExpectedVersion > 0 {
			baseline[ed.Ref.Type+":"+ed.Ref.PK] = ed.ExpectedVersion
		}
	}

	stages := make([]spec.ApprovalStage, len(at.Approval.Stages))
	copy(stages, at.Approval.Stages)
	orgID := tenant.OrgFrom(ctx)
	ar := &ApprovalRequest{
		ID:               id,
		RID:              rid,
		OrgID:            orgID,
		Ontology:         ont.APIName,
		OntologyVersion:  ont.Version,
		ActionType:       at.APIName,
		Status:           StatusPendingApproval,
		CurrentStage:     0,
		Stages:           stages,
		Parameters:       req.Parameters,
		Actor:            req.Actor,
		BaselineVersions: baseline,
		Summary:          fmt.Sprintf("%s submitted by %s (%d stage(s))", at.DisplayName, req.Actor.ID, len(stages)),
		ExpiresAt:        stageDeadline(now, stages[0]),
		CreatedAt:        now,
		UpdatedAt:        now,
		Decisions:        []ApprovalDecision{},
	}
	if err := e.Approvals.Create(ctx, ar); err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "APPROVAL_CREATE_FAILED", "cannot create approval request").Wrap(err)
	}
	return &ApplyResult{
		Status:          StatusPendingApproval,
		ApprovalID:      ar.ID,
		ApprovalRID:     ar.RID,
		CurrentStage:    ar.CurrentStage,
		OntologyVersion: ont.Version,
		Validation:      val,
		Edits:           summarize(edits),
	}, nil
}

// refreshApprovalTimeout applies EXPIRE or ESCALATE transitions if a pending stage has timed out.
func (e *Engine) refreshApprovalTimeout(ctx context.Context, ar *ApprovalRequest) (*ApprovalRequest, error) {
	if ar == nil || ar.Status != StatusPendingApproval || ar.ExpiresAt == nil {
		return ar, nil
	}
	now := e.nowTime()
	if !now.After(*ar.ExpiresAt) {
		return ar, nil
	}
	if ar.CurrentStage < 0 || ar.CurrentStage >= len(ar.Stages) {
		ar.Status = ApprovalExpired
		ar.UpdatedAt = now
		return ar, e.Approvals.Update(ctx, ar)
	}
	st := &ar.Stages[ar.CurrentStage]
	if st.OnTimeout == "ESCALATE" && len(st.EscalateToGroups) > 0 {
		// Check if already escalated for this stage.
		alreadyEscalated := false
		for _, d := range ar.Decisions {
			if d.StageIndex == ar.CurrentStage && d.Decision == "ESCALATE" {
				alreadyEscalated = true
				break
			}
		}
		if !alreadyEscalated {
			groupSet := map[string]bool{}
			for _, g := range st.ApproverGroups {
				groupSet[g] = true
			}
			for _, g := range st.EscalateToGroups {
				if !groupSet[g] {
					st.ApproverGroups = append(st.ApproverGroups, g)
					groupSet[g] = true
				}
			}
			ar.ExpiresAt = stageDeadline(now, *st)
			ar.UpdatedAt = now
			_ = e.Approvals.AddDecision(ctx, ApprovalDecision{
				RequestID:    ar.ID,
				StageIndex:   ar.CurrentStage,
				ApproverID:   "system:timeout",
				ApproverName: "Timeout Escalation",
				Decision:     "ESCALATE",
				Comment:      fmt.Sprintf("escalated to groups %v after %dm timeout", st.EscalateToGroups, st.TimeoutMinutes),
				CreatedAt:    now,
			})
			if err := e.Approvals.Update(ctx, ar); err != nil {
				return nil, err
			}
			return e.Approvals.Get(ctx, ar.Ontology, ar.ID)
		}
	}
	ar.Status = ApprovalExpired
	ar.ErrorMessage = fmt.Sprintf("stage %q timed out after %d minute(s)", st.Name, st.TimeoutMinutes)
	ar.UpdatedAt = now
	if err := e.Approvals.Update(ctx, ar); err != nil {
		return nil, err
	}
	return ar, nil
}

func (e *Engine) canApproveStage(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, ar *ApprovalRequest, approver Actor, stage spec.ApprovalStage) (bool, error) {
	if auth.HasAnyGroup(actorPrincipal(approver), []string{"platform_admin", "sys_admin"}) {
		return true, nil
	}
	if len(stage.ApproverGroups) > 0 && auth.HasAnyGroup(actorPrincipal(approver), stage.ApproverGroups) {
		return true, nil
	}
	if stage.ApproverRelation != "" && at != nil && at.Permission != nil && e.Authz != nil {
		rp, err := resolveParams(ont, at, ar.Parameters)
		if err == nil {
			if ref, ok := rp.refs[spec.ParamRef(at.Permission.On)]; ok {
				if ot := ont.ObjectTypes[ref.Type]; ot != nil && ot.Authz != nil {
					ok, err := e.allowed(ctx, approver, stage.ApproverRelation, ot.Authz.FGAType+":"+ref.PK)
					if err != nil {
						return false, err
					}
					if ok {
						return true, nil
					}
				}
			}
		}
	}
	return false, nil
}

// ListApprovals returns approval requests for ontology (evaluating any overdue timeouts first).
func (e *Engine) ListApprovals(ctx context.Context, ontology, status, actionType string, limit int) ([]*ApprovalRequest, error) {
	if e.Approvals == nil {
		return nil, apperr.New(http.StatusNotImplemented, "APPROVAL_STORE_UNAVAILABLE", "approval store is not configured")
	}
	list, err := e.Approvals.List(ctx, ontology, status, actionType, limit)
	if err != nil {
		return nil, err
	}
	for i, ar := range list {
		if refreshed, rerr := e.refreshApprovalTimeout(ctx, ar); rerr == nil && refreshed != nil {
			list[i] = refreshed
		}
	}
	if list == nil {
		list = []*ApprovalRequest{}
	}
	return list, nil
}

// GetApproval returns one approval request by ID or RID.
func (e *Engine) GetApproval(ctx context.Context, ontology, id string) (*ApprovalRequest, error) {
	if e.Approvals == nil {
		return nil, apperr.New(http.StatusNotImplemented, "APPROVAL_STORE_UNAVAILABLE", "approval store is not configured")
	}
	ar, err := e.Approvals.Get(ctx, ontology, id)
	if err != nil {
		return nil, err
	}
	if ar == nil {
		return nil, apperr.NotFound("approval request %q not found", id)
	}
	return e.refreshApprovalTimeout(ctx, ar)
}

// DecideApproval records an APPROVE or REJECT vote on the current stage and, when the final stage
// reaches quorum, executes the queued action with optimistic baseline version checks.
func (e *Engine) DecideApproval(ctx context.Context, ontology, id string, approver Actor, decision, comment string) (*ApprovalDecisionResult, error) {
	ctx = actorCtx(ctx, approver)
	if decision != "APPROVE" && decision != "REJECT" {
		return nil, apperr.BadRequest("INVALID_DECISION", "decision must be APPROVE or REJECT")
	}
	ar, err := e.GetApproval(ctx, ontology, id)
	if err != nil {
		return nil, err
	}
	if ar.Status != StatusPendingApproval {
		return nil, apperr.Conflict("APPROVAL_NOT_PENDING", "approval request %s is already %s", ar.ID, ar.Status)
	}
	if ar.CurrentStage < 0 || ar.CurrentStage >= len(ar.Stages) {
		return nil, apperr.New(http.StatusInternalServerError, "INVALID_STAGE", "invalid approval stage index %d", ar.CurrentStage)
	}
	ont, err := e.resolveOntology(ctx, &ar.OntologyVersion)
	if err != nil {
		ont, err = e.resolveOntology(ctx, nil)
		if err != nil {
			return nil, err
		}
	}
	at := ont.ActionTypes[ar.ActionType]
	stage := ar.Stages[ar.CurrentStage]

	ok, err := e.canApproveStage(ctx, ont, at, ar, approver, stage)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apperr.New(http.StatusForbidden, "APPROVAL_FORBIDDEN", "actor %q is not authorized to decide stage %q", approver.ID, stage.Name)
	}
	for _, d := range ar.Decisions {
		if d.StageIndex == ar.CurrentStage && d.ApproverID == approver.ID {
			return nil, apperr.Conflict("ALREADY_DECIDED", "actor %q has already voted on stage %q", approver.ID, stage.Name)
		}
	}

	now := e.nowTime()
	dec := ApprovalDecision{
		RequestID:    ar.ID,
		StageIndex:   ar.CurrentStage,
		ApproverID:   approver.ID,
		ApproverName: approver.ID,
		Decision:     decision,
		Comment:      comment,
		CreatedAt:    now,
	}
	if err := e.Approvals.AddDecision(ctx, dec); err != nil {
		return nil, apperr.Conflict("ALREADY_DECIDED", "could not record approval decision: %v", err)
	}
	ar.Decisions = append(ar.Decisions, dec)
	ar.UpdatedAt = now

	if decision == "REJECT" {
		ar.Status = ApprovalRejected
		ar.ErrorMessage = comment
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		return &ApprovalDecisionResult{Request: ar}, nil
	}

	// Count approvals on current stage.
	stageApprovals := 0
	for _, d := range ar.Decisions {
		if d.StageIndex == ar.CurrentStage && d.Decision == "APPROVE" {
			stageApprovals++
		}
	}
	needed := stage.RequiredApprovals
	if needed <= 0 {
		needed = 1
	}
	if stageApprovals < needed {
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		return &ApprovalDecisionResult{Request: ar}, nil
	}

	// Stage satisfied: advance to next stage or execute action on final approval.
	if ar.CurrentStage+1 < len(ar.Stages) {
		ar.CurrentStage++
		ar.ExpiresAt = stageDeadline(now, ar.Stages[ar.CurrentStage])
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		return &ApprovalDecisionResult{Request: ar}, nil
	}

	ar.Status = ApprovalApproved
	ar.ExpiresAt = nil
	if err := e.Approvals.Update(ctx, ar); err != nil {
		return nil, err
	}

	// Execute the originally requested action as the original requester with optimistic baseline version check.
	ver := ar.OntologyVersion
	applyRes, applyErr := e.Apply(ctx, ApplyRequest{
		ActionType:               ar.ActionType,
		Parameters:               ar.Parameters,
		OntologyVersion:          &ver,
		Actor:                    ar.Actor,
		Mode:                     ModeApply,
		BypassApproval:           true,
		ExpectedBaselineVersions: ar.BaselineVersions,
	})
	ar.UpdatedAt = e.nowTime()
	if applyErr != nil {
		ae := apperr.As(applyErr)
		if ae.Code == "APPROVAL_VERSION_CONFLICT" || ae.Code == "STALE_OBJECT" {
			ar.Status = ApprovalConflict
		} else {
			ar.Status = ApprovalFailed
		}
		ar.ErrorMessage = ae.Message
		_ = e.Approvals.Update(ctx, ar)
		return nil, applyErr
	}
	ar.Status = ApprovalApplied
	ar.AppliedActionRID = applyRes.ActionRID
	_ = e.Approvals.Update(ctx, ar)
	return &ApprovalDecisionResult{Request: ar, ApplyResult: applyRes}, nil
}

// HTTP handlers mounted on action.Handler.

func (h *Handler) listApprovals(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.prepare(w, r); !ok {
		return
	}
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	actionType := strings.TrimSpace(r.URL.Query().Get("actionType"))
	list, err := h.Engine.ListApprovals(r.Context(), h.requestOntology(r), status, actionType, 100)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"approvals": list})
}

func (h *Handler) getApproval(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.prepare(w, r); !ok {
		return
	}
	ar, err := h.Engine.GetApproval(r.Context(), h.requestOntology(r), chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ar)
}

func (h *Handler) approveRequest(w http.ResponseWriter, r *http.Request) {
	h.decideApprovalHTTP(w, r, "APPROVE")
}

func (h *Handler) rejectRequest(w http.ResponseWriter, r *http.Request) {
	h.decideApprovalHTTP(w, r, "REJECT")
}

func (h *Handler) decideApprovalHTTP(w http.ResponseWriter, r *http.Request, decision string) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var body struct {
		Comment string `json:"comment"`
	}
	if r.ContentLength > 0 {
		if err := decode(w, r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	res, err := h.Engine.DecideApproval(r.Context(), h.requestOntology(r), chi.URLParam(r, "id"), actor, decision, body.Comment)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
