package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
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
	ID            int64  `json:"id,omitempty"`
	RequestID     string `json:"requestId"`
	StageIndex    int    `json:"stageIndex"`
	ApproverID    string `json:"approverId"`
	ApproverName  string `json:"approverName,omitempty"`
	DelegatedFrom string `json:"delegatedFrom,omitempty"`
	Decision      string `json:"decision"` // APPROVE | REJECT | ESCALATE
	Comment       string `json:"comment,omitempty"`
	// Satisfies lists the stage requirements (see RequestStage.requirements) this approver meets.
	Satisfies []string  `json:"satisfies,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// RequestStage is a declared approval stage with what was resolved when the request was opened.
type RequestStage struct {
	spec.ApprovalStage
	// Object is the OpenFGA object ApproverRelation is checked on.
	Object string `json:"object,omitempty"`
	// ApproverUsers lists specific user IDs resolved dynamically from ApproverFromProperty when the request was opened.
	ApproverUsers []string `json:"approverUsers,omitempty"`
	// AllOf lists the groups that must each be represented when Mode is ALL. Groups a timeout escalation adds
	// to ApproverGroups stand in for any of them.
	AllOf []string `json:"allOf,omitempty"`
}

// requestStages resolves at's static approval stages for one set of parameters.
func requestStages(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, params map[string]any) []RequestStage {
	object := ""
	if at.Permission != nil {
		if rp, err := resolveParams(ont, at, params); err == nil {
			if ref, ok := rp.refs[spec.ParamRef(at.Permission.On)]; ok {
				if ot := ont.ObjectTypes[ref.Type]; ot != nil && ot.Authz != nil {
					object = authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK)
				}
			}
		}
	}
	out := make([]RequestStage, len(at.Approval.Stages))
	for i, st := range at.Approval.Stages {
		out[i].ApprovalStage = st
		out[i].ApproverGroups = slices.Clone(st.ApproverGroups)
		if st.ApproverRelation != "" {
			out[i].Object = object
		}
		if st.Mode == "ALL" {
			out[i].AllOf = slices.Clone(st.ApproverGroups)
		}
	}
	return out
}

// resolveRequestStages resolves static stages plus dynamic ApproverFromProperty (direct or 1-hop FK) targets.
func (e *Engine) resolveRequestStages(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, params map[string]any, known map[objstore.ObjectRef]*objstore.Object) ([]RequestStage, error) {
	stages := requestStages(ctx, ont, at, params)
	var rp *resolvedParams
	for i := range stages {
		path := strings.TrimSpace(stages[i].ApproverFromProperty)
		if path == "" {
			continue
		}
		if rp == nil {
			var err error
			rp, err = resolveParams(ont, at, params)
			if err != nil {
				return nil, err
			}
		}
		users, groups, err := e.resolveApproverFromPropertyPath(ctx, ont, rp, known, path)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			if !slices.Contains(stages[i].ApproverGroups, g) {
				stages[i].ApproverGroups = append(stages[i].ApproverGroups, g)
				if stages[i].Mode == "ALL" && !slices.Contains(stages[i].AllOf, g) {
					stages[i].AllOf = append(stages[i].AllOf, g)
				}
			}
		}
		for _, u := range users {
			if !slices.Contains(stages[i].ApproverUsers, u) {
				stages[i].ApproverUsers = append(stages[i].ApproverUsers, u)
			}
		}
		if len(stages[i].ApproverGroups) == 0 && stages[i].ApproverRelation == "" && len(stages[i].ApproverUsers) == 0 {
			return nil, apperr.New(http.StatusUnprocessableEntity, "APPROVAL_TARGET_EMPTY",
				"approverFromProperty %q on stage %q resolved to no approvers", path, stages[i].Name)
		}
	}
	return stages, nil
}

func (e *Engine) resolveApproverFromPropertyPath(ctx context.Context, ont *spec.CompiledOntology, rp *resolvedParams, known map[objstore.ObjectRef]*objstore.Object, path string) (users []string, groups []string, err error) {
	raw := strings.TrimSpace(path)
	if strings.HasPrefix(raw, "{{") && strings.HasSuffix(raw, "}}") {
		raw = strings.TrimSpace(raw[2 : len(raw)-2])
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 && len(parts) != 3 {
		return nil, nil, apperr.BadRequest("INVALID_APPROVER_PATH", "invalid approverFromProperty %q", path)
	}
	ref, ok := rp.refs[parts[0]]
	if !ok {
		return nil, nil, nil
	}
	obj := known[ref]
	if obj == nil && e.Objects != nil {
		if loaded, lerr := e.loader(ctx).GetMany(ctx, ont, []objstore.ObjectRef{ref}); lerr == nil {
			obj = loaded[ref]
		}
	}
	if obj == nil {
		return nil, nil, nil
	}
	var propVal any
	if len(parts) == 2 {
		propVal = obj.Props[parts[1]]
	} else {
		nav, ok := ont.Navigate(ref.Type, parts[1])
		if !ok || nav.Many || nav.Link == nil || nav.Link.ForeignKey == nil {
			return nil, nil, nil
		}
		fkRaw := obj.Props[nav.Link.ForeignKey.Property]
		if fkRaw == nil {
			return nil, nil, nil
		}
		targetPK := strings.TrimSpace(fmtPK(fkRaw))
		if targetPK == "" {
			return nil, nil, nil
		}
		targetRef := objstore.ObjectRef{Type: nav.Target, PK: targetPK}
		targetObj := known[targetRef]
		if targetObj == nil && e.Objects != nil {
			loaded, lerr := e.loader(ctx).GetMany(ctx, ont, []objstore.ObjectRef{targetRef})
			if lerr != nil {
				return nil, nil, lerr
			}
			targetObj = loaded[targetRef]
		}
		if targetObj == nil {
			return nil, nil, nil
		}
		propVal = targetObj.Props[parts[2]]
	}
	addVal := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if strings.HasPrefix(s, "group:") {
			if g := strings.TrimSpace(strings.TrimPrefix(s, "group:")); g != "" {
				groups = append(groups, g)
			}
			return
		}
		s = strings.TrimSpace(strings.TrimPrefix(s, "user:"))
		if s != "" {
			users = append(users, s)
		}
	}
	switch v := propVal.(type) {
	case string:
		for _, tok := range strings.Split(v, ",") {
			addVal(tok)
		}
	case []string:
		for _, s := range v {
			addVal(s)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				addVal(s)
			}
		}
	}
	return users, groups, nil
}

// requirements names everyone the stage asks for: its groups, resolved dynamic users, and, if declared, its relation.
func (st RequestStage) requirements() []string {
	groups := st.AllOf
	if groups == nil {
		for _, g := range st.ApproverGroups {
			if st.Mode != "ALL" || !slices.Contains(st.EscalateToGroups, g) {
				groups = append(groups, g)
			}
		}
	}
	var out []string
	for _, g := range groups {
		out = append(out, "group:"+g)
	}
	for _, u := range st.ApproverUsers {
		out = append(out, "user:"+u)
	}
	if st.ApproverRelation != "" {
		out = append(out, "relation:"+st.ApproverRelation)
	}
	return out
}

// satisfiedBy reports whether the approvals complete the stage: at least RequiredApprovals and, when Mode is
// ALL, a different person for every requirement.
func (st RequestStage) satisfiedBy(approvals []ApprovalDecision) bool {
	if len(approvals) < max(st.RequiredApprovals, 1) {
		return false
	}
	if st.Mode != "ALL" {
		return true
	}
	// Assign approvers to requirements, moving earlier assignments when that makes room.
	assigned := map[string]int{}
	var assign func(requirement string, tried map[int]bool) bool
	assign = func(requirement string, tried map[int]bool) bool {
		for i, d := range approvals {
			if tried[i] || !slices.Contains(d.Satisfies, requirement) {
				continue
			}
			tried[i] = true
			holder := ""
			for r, j := range assigned {
				if j == i {
					holder = r
				}
			}
			if holder == "" || assign(holder, tried) {
				assigned[requirement] = i
				return true
			}
		}
		return false
	}
	for _, r := range st.requirements() {
		if !assign(r, map[int]bool{}) {
			return false
		}
	}
	return true
}

// ApprovalRequest is a pending or completed multi-stage approval workflow for a governed ActionType.
type ApprovalRequest struct {
	ID               string             `json:"id"`
	RID              string             `json:"rid"`
	OrgID            string             `json:"orgId"`
	Ontology         string             `json:"ontology"`
	OntologyVersion  int64              `json:"ontologyVersion"`
	ActionType       string             `json:"actionType"`
	Status           string             `json:"status"`
	CurrentStage     int                `json:"currentStage"`
	Stages           []RequestStage     `json:"stages"`
	Parameters       KeptParameters     `json:"parameters"`
	Actor            Actor              `json:"actor"`
	BaselineVersions map[string]int64   `json:"baselineVersions,omitempty"`
	Summary          string             `json:"summary,omitempty"`
	AppliedActionRID string             `json:"appliedActionRid,omitempty"`
	ErrorMessage     string             `json:"errorMessage,omitempty"`
	ExpiresAt        *time.Time         `json:"expiresAt,omitempty"`
	CreatedAt        time.Time          `json:"createdAt"`
	UpdatedAt        time.Time          `json:"updatedAt"`
	Decisions        []ApprovalDecision `json:"decisions"`
	// CausalDepth is how many automations led to the request; carrying it out counts as the next link.
	CausalDepth int `json:"causalDepth,omitempty"`
	// RequestKey is the idempotency key of the call that opened the request, RequestHash what it asked for.
	RequestKey  string `json:"-"`
	RequestHash string `json:"-"`
}

// ApprovalDecisionResult is returned by POST /approvals/{id}/approve|reject.
type ApprovalDecisionResult struct {
	Request     *ApprovalRequest `json:"request"`
	ApplyResult *ApplyResult     `json:"applyResult,omitempty"`
}

// ApprovalStore persists multi-stage Action approval requests and decisions.
type ApprovalStore interface {
	// Create stores req. It returns ErrIdempotencyRace if the actor already opened a request with its RequestKey.
	Create(ctx context.Context, req *ApprovalRequest) error
	// FindByKey returns the request an actor opened with an idempotency key, or nil.
	FindByKey(ctx context.Context, ontology, actionType, actorID, key string) (*ApprovalRequest, error)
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
	paramsJSON, err := req.Parameters.storageJSON()
	if err != nil {
		return err
	}
	actorJSON, _ := json.Marshal(req.Actor)
	baseJSON, _ := json.Marshal(req.BaselineVersions)
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO edits.approval_request
  (id, rid, org_id, ontology, ontology_version, action_type, status, current_stage,
   stages, params, actor, baseline_versions, summary, expires_at, created_at, updated_at,
   causal_depth, request_key, request_hash)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
			req.ID, req.RID, req.OrgID, req.Ontology, req.OntologyVersion, req.ActionType,
			req.Status, req.CurrentStage, stagesJSON, paramsJSON, actorJSON, baseJSON,
			req.Summary, req.ExpiresAt, req.CreatedAt, req.UpdatedAt,
			req.CausalDepth, req.RequestKey, req.RequestHash)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.ConstraintName == "ux_edits_approval_request_key" {
			return ErrIdempotencyRace
		}
		return err
	})
}

func (s *PGApprovalStore) FindByKey(ctx context.Context, ontology, actionType, actorID, key string) (*ApprovalRequest, error) {
	var out *ApprovalRequest
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rec, err := scanApprovalRequest(tx.QueryRow(ctx, `SELECT `+approvalRequestCols+` FROM edits.approval_request
WHERE org_id = $1 AND ontology = $2 AND action_type = $3 AND actor->>'ID' = $4 AND request_key = $5 AND request_key <> ''`,
			tenant.OrgFrom(ctx), ontology, actionType, actorID, key))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		out = rec
		return err
	})
	return out, err
}

const approvalRequestCols = `id, rid, org_id, ontology, ontology_version, action_type, status, current_stage,
       stages, params, actor, baseline_versions, summary, applied_action_rid,
       error_message, expires_at, created_at, updated_at, causal_depth, request_key, request_hash`

func (s *PGApprovalStore) Get(ctx context.Context, ontology, id string) (*ApprovalRequest, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ApprovalRequest
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT `+approvalRequestCols+`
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
SELECT `+approvalRequestCols+`
FROM edits.approval_request
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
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
INSERT INTO edits.approval_decision (org_id, request_id, stage_index, approver_id, approver_name, delegated_from, decision, comment, created_at, satisfies)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			orgID, d.RequestID, d.StageIndex, d.ApproverID, d.ApproverName, d.DelegatedFrom, d.Decision, d.Comment, d.CreatedAt, append([]string{}, d.Satisfies...))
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
		&r.Summary, &r.AppliedActionRID, &r.ErrorMessage, &r.ExpiresAt, &r.CreatedAt, &r.UpdatedAt,
		&r.CausalDepth, &r.RequestKey, &r.RequestHash); err != nil {
		return nil, err
	}
	_ = json.Unmarshal(stagesB, &r.Stages)
	_ = exactjson.Unmarshal(paramsB, &r.Parameters)
	_ = json.Unmarshal(actorB, &r.Actor)
	_ = json.Unmarshal(baseB, &r.BaselineVersions)
	if r.Decisions == nil {
		r.Decisions = []ApprovalDecision{}
	}
	return &r, nil
}

func loadApprovalDecisions(ctx context.Context, tx pgx.Tx, orgID, reqID string) ([]ApprovalDecision, error) {
	rows, err := tx.Query(ctx, `
SELECT id, request_id, stage_index, approver_id, approver_name, delegated_from, decision, comment, created_at, satisfies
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
		if err := rows.Scan(&d.ID, &d.RequestID, &d.StageIndex, &d.ApproverID, &d.ApproverName, &d.DelegatedFrom, &d.Decision, &d.Comment, &d.CreatedAt, &d.Satisfies); err != nil {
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
	if m.byKey(req.OrgID, req.Ontology, req.ActionType, req.Actor.ID, req.RequestKey) != nil {
		return ErrIdempotencyRace
	}
	cp := cloneApprovalRequest(req)
	m.reqs[cp.OrgID+":"+cp.ID] = cp
	return nil
}

func (m *MemApprovalStore) byKey(org, ontology, actionType, actorID, key string) *ApprovalRequest {
	for _, r := range m.reqs {
		if key != "" && r.OrgID == org && r.Ontology == ontology && r.ActionType == actionType && r.Actor.ID == actorID && r.RequestKey == key {
			return r
		}
	}
	return nil
}

func (m *MemApprovalStore) FindByKey(ctx context.Context, ontology, actionType, actorID, key string) (*ApprovalRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.byKey(tenant.OrgFrom(ctx), ontology, actionType, actorID, key); r != nil {
		return cloneApprovalRequest(r), nil
	}
	return nil, nil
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
		if r.OrgID != orgID {
			continue
		}
		if ontology != "" && r.Ontology != ontology {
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
	_ = exactjson.Unmarshal(b, &cp)
	if cp.Decisions == nil {
		cp.Decisions = []ApprovalDecision{}
	}
	cp.Parameters = maps.Clone(r.Parameters) // JSON has only the masks of sealed values
	cp.RequestKey, cp.RequestHash = r.RequestKey, r.RequestHash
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
	return prg.EvalBool(conditionVars(vars))
}

// openedRequest returns the approval request that an earlier call with the same idempotency key opened, or nil.
func (e *Engine) openedRequest(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, req ApplyRequest, hash string) (*ApplyResult, error) {
	if at.Approval == nil {
		return nil, nil
	}
	return e.openedRequestOf(ctx, ont.APIName, req, hash)
}

// openedRequestOf is openedRequest without the definitions of the ontology.
func (e *Engine) openedRequestOf(ctx context.Context, ontology string, req ApplyRequest, hash string) (*ApplyResult, error) {
	if e.Approvals == nil {
		return nil, nil
	}
	ar, err := e.Approvals.FindByKey(ctx, ontology, req.ActionType, req.Actor.ID, req.IdempotencyKey)
	if err != nil || ar == nil {
		return nil, err
	}
	if ar.RequestHash != hash {
		return nil, idempotencyKeyReused()
	}
	res := &ApplyResult{Status: StatusPendingApproval, ApprovalID: ar.ID, ApprovalRID: ar.RID, CurrentStage: ar.CurrentStage,
		OntologyVersion: ar.OntologyVersion, Validation: Validation{Result: StatusValid, Criteria: []CriterionResult{}}}
	if req.ScheduledAt != nil {
		scheduled, err := e.scheduleOf(ctx, ar)
		if err != nil {
			return nil, err
		}
		if scheduled != nil {
			res.ScheduledActionID, res.ScheduledAt = scheduled.ID, &scheduled.ScheduledAt
		}
	}
	return res, nil
}

func (e *Engine) createApprovalRequest(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, req ApplyRequest, hash string, val Validation, edits []objstore.Edit, objs map[objstore.ObjectRef]*objstore.Object, sealedMasks map[string]string) (*ApplyResult, error) {
	if e.Approvals == nil {
		return nil, apperr.New(http.StatusNotImplemented, "APPROVAL_STORE_UNAVAILABLE", "action %s requires approval but approval store is not configured", at.APIName)
	}
	now := e.nowTime()
	id := "apr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	rid := "ri.approval-request." + uuid.NewString()

	baseline := captureTargetVersions(ont, objs, edits)

	stages, serr := e.resolveRequestStages(ctx, ont, at, req.Parameters, objs)
	if serr != nil {
		return nil, serr
	}
	params, err := e.keepParams(ctx, ont, at, req.Parameters, sealedMasks)
	if err != nil {
		return nil, err
	}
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
		Parameters:       params,
		Actor:            req.Actor,
		BaselineVersions: baseline,
		Summary:          fmt.Sprintf("%s submitted by %s (%d stage(s))", at.DisplayName, req.Actor.ID, len(stages)),
		ExpiresAt:        stageDeadline(now, stages[0].ApprovalStage),
		CreatedAt:        now,
		UpdatedAt:        now,
		Decisions:        []ApprovalDecision{},
		CausalDepth:      req.CausalDepth,
		RequestKey:       req.IdempotencyKey,
		RequestHash:      hash,
	}
	// The schedule comes first: a request without one would run the action as soon as it is approved, whereas a
	// schedule without a request never runs.
	res := &ApplyResult{}
	if req.ScheduledAt != nil {
		if res, err = e.createScheduledAction(ctx, ont, at, req, hash, val, edits, objs, sealedMasks, id, ScheduledStatusPendingApproval); err != nil {
			return nil, err
		}
	}
	if err := e.Approvals.Create(ctx, ar); err != nil {
		if req.ScheduledAt != nil {
			if cerr := e.ScheduledActions.CancelByApproval(ctx, ont.APIName, id, "system", "the approval request was not opened"); cerr != nil {
				slog.WarnContext(ctx, "schedule without an approval request not cancelled", "scheduledActionId", res.ScheduledActionID, "err", cerr)
			}
		}
		if errors.Is(err, ErrIdempotencyRace) {
			return e.openedRequest(ctx, ont, at, req, hash)
		}
		return nil, apperr.New(http.StatusInternalServerError, "APPROVAL_CREATE_FAILED", "cannot create approval request").Wrap(err)
	}
	e.notifyApprovalStage(ctx, ar, 0, false)
	return &ApplyResult{
		Status:          StatusPendingApproval,
		ApprovalID:      ar.ID,
		ApprovalRID:     ar.RID,
		CurrentStage:    ar.CurrentStage,
		OntologyVersion: ont.Version,
		Validation:      val,
		Edits:           summarize(edits),

		ScheduledActionID: res.ScheduledActionID,
		ScheduledAt:       res.ScheduledAt,
	}, nil
}

// scheduleOf returns the scheduled action that waits for the approval of ar, or nil if ar's action runs as soon as
// it is approved.
func (e *Engine) scheduleOf(ctx context.Context, ar *ApprovalRequest) (*ScheduledAction, error) {
	if e.ScheduledActions == nil {
		return nil, nil
	}
	sa, err := e.ScheduledActions.FindByApprovalID(ctx, ar.Ontology, ar.ID)
	if err != nil {
		return nil, scheduleUnavailable(ar, err)
	}
	return sa, nil
}

func scheduleUnavailable(ar *ApprovalRequest, err error) error {
	return apperr.New(http.StatusServiceUnavailable, "SCHEDULED_ACTION_UNAVAILABLE",
		"the schedule of approval request %s could not be read or changed; try again", ar.ID).Wrap(err)
}

// cancelSchedule withdraws what waits for ar, which will not be approved any more.
func (e *Engine) cancelSchedule(ctx context.Context, ar *ApprovalRequest, by, reason string) error {
	if e.ScheduledActions == nil {
		return nil
	}
	if err := e.ScheduledActions.CancelByApproval(ctx, ar.Ontology, ar.ID, by, reason); err != nil {
		return scheduleUnavailable(ar, err)
	}
	return nil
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
			ar.ExpiresAt = stageDeadline(now, st.ApprovalStage)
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
			e.notifyApprovalEscalated(ctx, ar, st.EscalateToGroups)
			return e.Approvals.Get(ctx, ar.Ontology, ar.ID)
		}
	}
	reason := fmt.Sprintf("stage %q timed out after %d minute(s)", st.Name, st.TimeoutMinutes)
	if err := e.cancelSchedule(ctx, ar, "system:timeout", reason); err != nil {
		return nil, err
	}
	ar.Status = ApprovalExpired
	ar.ErrorMessage = reason
	ar.UpdatedAt = now
	if err := e.Approvals.Update(ctx, ar); err != nil {
		return nil, err
	}
	e.reopenScenario(ctx, ar)
	return ar, nil
}

// approverStanding returns the stage requirements an approver meets; none means they may not decide the stage.
// Administrators and escalation groups may stand in for any one requirement.
func (e *Engine) approverStanding(ctx context.Context, approver Actor, stage RequestStage) ([]string, error) {
	all := stage.requirements()
	principal := actorPrincipal(approver)
	if auth.HasAnyGroup(principal, []string{"platform_admin", "sys_admin"}) {
		return all, nil
	}
	var met []string
	for _, g := range stage.ApproverGroups {
		if !auth.HasAnyGroup(principal, []string{g}) {
			continue
		}
		if !slices.Contains(all, "group:"+g) {
			return all, nil // added by an escalation
		}
		met = append(met, "group:"+g)
	}
	voter := person(approver)
	for _, u := range stage.ApproverUsers {
		if u == voter || u == approver.ID {
			met = append(met, "user:"+u)
		}
	}
	if stage.ApproverRelation != "" && stage.Object != "" && e.Authz != nil {
		ok, err := e.allowed(ctx, approver, stage.ApproverRelation, stage.Object)
		if err != nil {
			return nil, err
		}
		if ok {
			met = append(met, "relation:"+stage.ApproverRelation)
		}
	}
	return met, nil
}

// delegatedStanding evaluates single-hop active vacation delegations for approver on ar/stage.
// It NEVER chains delegations and rejects delegators in requesters or already voted on this stage.
func (e *Engine) delegatedStanding(ctx context.Context, ar *ApprovalRequest, approver Actor, stage RequestStage, requesters map[string]bool) (standing []string, delegatedFrom string, blockedBySelfApproval bool, err error) {
	if e.Delegations == nil {
		return nil, "", false, nil
	}
	voter := person(approver)
	dels, err := e.Delegations.FindActiveForDelegate(ctx, voter, ar.Ontology, ar.ActionType, e.nowTime())
	if err != nil || len(dels) == 0 {
		return nil, "", false, err
	}
	for _, del := range dels {
		// Prevent duplicate vote on behalf of the same delegator on the current stage.
		alreadyUsed := false
		for _, d := range ar.Decisions {
			if d.StageIndex == ar.CurrentStage && (d.ApproverID == del.DelegatorID || d.DelegatedFrom == del.DelegatorID) {
				alreadyUsed = true
				break
			}
		}
		if alreadyUsed {
			continue
		}
		groups, active, rerr := e.Delegations.ResolveUserGroups(ctx, del.DelegatorID, del.DelegatorGroups)
		if rerr != nil {
			return nil, "", false, rerr
		}
		if !active {
			continue
		}
		// Platform administrator privileges can never be delegated; only the delegator's approval groups and direct stage assignments transfer.
		groups = stripPlatformAdminGroups(groups)
		delegatorActor := Actor{
			ID:     del.DelegatorID,
			OrgID:  approver.OrgID,
			Kind:   ActorUser,
			Groups: groups,
		}
		st, serr := e.approverStanding(ctx, delegatorActor, stage)
		if serr != nil {
			return nil, "", false, serr
		}
		if len(st) == 0 {
			continue
		}
		// Strict anti-self-approval: delegator must NEVER be a requester on this request!
		if requesters != nil && requesters[del.DelegatorID] {
			blockedBySelfApproval = true
			continue
		}
		return st, del.DelegatorID, false, nil
	}
	return nil, "", blockedBySelfApproval, nil
}

// authorizeVote returns the requirements of the current stage that approver meets (directly or via single-hop delegation),
// plus delegatedFrom when acting under a vacation delegation.
func (e *Engine) authorizeVote(ctx context.Context, ar *ApprovalRequest, approver Actor, stage *RequestStage) ([]string, string, error) {
	// Opened before the object was recorded, or before its name included the organization.
	if stage.ApproverRelation != "" && !authz.NamesOwnObject(ctx, stage.Object) {
		if err := e.resolveStageObject(ctx, ar, stage); err != nil {
			return nil, "", err
		}
	}
	requesters, err := e.requesters(ctx, ar)
	if err != nil {
		return nil, "", err
	}
	voter := person(approver)
	standing, err := e.approverStanding(ctx, approver, *stage)
	if err != nil {
		return nil, "", err
	}
	delegatedFrom := ""
	if len(standing) == 0 {
		delStanding, delFrom, blockedSelf, derr := e.delegatedStanding(ctx, ar, approver, *stage, requesters)
		if derr != nil {
			return nil, "", derr
		}
		if len(delStanding) == 0 {
			if blockedSelf {
				return nil, "", apperr.New(http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN",
					"cannot use vacation delegation from requester on stage %q", stage.Name)
			}
			return nil, "", apperr.New(http.StatusForbidden, "APPROVAL_FORBIDDEN", "actor %q is not authorized to decide stage %q", approver.ID, stage.Name)
		}
		standing = delStanding
		delegatedFrom = delFrom
	}
	if requesters[voter] || requesters[approver.ID] {
		return nil, "", apperr.New(http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN", "%q took part in this request; another approver must decide it", voter)
	}
	for _, d := range ar.Decisions {
		if d.StageIndex == ar.CurrentStage {
			if d.ApproverID == voter || d.DelegatedFrom == voter {
				return nil, "", apperr.Conflict("ALREADY_DECIDED", "%q has already voted on stage %q", voter, stage.Name)
			}
			if delegatedFrom != "" && (d.ApproverID == delegatedFrom || d.DelegatedFrom == delegatedFrom) {
				return nil, "", apperr.Conflict("ALREADY_DECIDED", "%q has already voted on stage %q", delegatedFrom, stage.Name)
			}
		}
	}
	return standing, delegatedFrom, nil
}

func stageAssigneeLabels(st RequestStage) []string {
	var out []string
	for _, g := range st.ApproverGroups {
		if g = strings.TrimSpace(g); g != "" && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	for _, u := range st.ApproverUsers {
		if u = strings.TrimSpace(u); u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	if st.ApproverRelation != "" {
		out = append(out, st.ApproverRelation)
	}
	return out
}

// ApprovalView is a request as one caller sees it.
type ApprovalView struct {
	*ApprovalRequest
	// CanDecide tells whether the caller may approve or reject the current stage.
	CanDecide bool `json:"canDecide"`
	// CannotDecideCode is the primary error code that a decision of the caller on a pending request would be refused with.
	CannotDecideCode string `json:"cannotDecideCode,omitempty"`
	// CannotDecideReasons lists all reasons preventing the caller from deciding the current stage, ordered with self-approval first.
	CannotDecideReasons []string `json:"cannotDecideReasons,omitempty"`
	// CurrentStageAssignees lists groups, users, or relations assigned to decide the current stage.
	CurrentStageAssignees []string `json:"currentStageAssignees,omitempty"`
	// ActingFor identifies the delegator when CanDecide is satisfied via an active vacation delegation.
	ActingFor string `json:"actingFor,omitempty"`
	// CanExecute tells whether the approved request waits for the caller to have it carried out.
	CanExecute bool `json:"canExecute"`
}

// viewFor tells actor, who may see the request, what they can do about it.
func (e *Engine) viewFor(ctx context.Context, actor Actor, ar *ApprovalRequest) ApprovalView {
	view := ApprovalView{ApprovalRequest: ar}
	if mayExecute(actor, ar) == nil {
		sa, err := e.scheduleOf(ctx, ar)
		view.CanExecute = err == nil && sa == nil
	}
	if ar.CurrentStage >= 0 && ar.CurrentStage < len(ar.Stages) {
		view.CurrentStageAssignees = stageAssigneeLabels(ar.Stages[ar.CurrentStage])
	}
	if ar.Status != StatusPendingApproval || ar.CurrentStage < 0 || ar.CurrentStage >= len(ar.Stages) {
		return view
	}
	stage := ar.Stages[ar.CurrentStage]
	actCtx := actorCtx(ctx, actor)
	_, delegatedFrom, err := e.authorizeVote(actCtx, ar, actor, &stage)
	if err == nil {
		view.CanDecide = true
		view.ActingFor = delegatedFrom
		return view
	}
	// Collect all blocking reasons in deterministic priority order: self-initiated first.
	voter := person(actor)
	var reasons []string
	addReason := func(code string) {
		if code != "" && !slices.Contains(reasons, code) {
			reasons = append(reasons, code)
		}
	}
	requesters, _ := e.requesters(actCtx, ar)
	if requesters[voter] || requesters[actor.ID] {
		addReason("SELF_APPROVAL_FORBIDDEN")
	}
	for _, d := range ar.Decisions {
		if d.StageIndex == ar.CurrentStage && (d.ApproverID == voter || d.DelegatedFrom == voter) {
			addReason("ALREADY_DECIDED")
		}
	}
	primary := apperr.As(err).Code
	if primary == "APPROVAL_FORBIDDEN" {
		addReason("STAGE_NOT_ASSIGNED")
	} else {
		addReason(primary)
	}
	if len(reasons) > 0 {
		view.CannotDecideCode = primary
		view.CannotDecideReasons = reasons
	}
	return view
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

// canSeeApproval tells who may read a request and its parameters: whoever stands behind it, the approvers
// (or their active single-hop vacation delegates) of any of its stages, auditors and administrators.
func (e *Engine) canSeeApproval(ctx context.Context, actor Actor, ar *ApprovalRequest) (bool, error) {
	if person(actor) == person(ar.Actor) || auth.HasAnyGroup(actorPrincipal(actor), []string{"auditors"}) {
		return true, nil
	}
	voter := person(actor)
	for _, d := range ar.Decisions {
		if d.ApproverID == voter || d.DelegatedFrom == voter {
			return true, nil
		}
	}
	for _, stage := range ar.Stages {
		if standing, err := e.approverStanding(ctx, actor, stage); err != nil || len(standing) > 0 {
			return err == nil, err
		}
		if delStanding, _, _, err := e.delegatedStanding(ctx, ar, actor, stage, nil); err != nil || len(delStanding) > 0 {
			return err == nil, err
		}
	}
	return false, nil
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

// approvalsOf returns the votes for the current stage of ar.
func approvalsOf(ar *ApprovalRequest) []ApprovalDecision {
	var out []ApprovalDecision
	for _, d := range ar.Decisions {
		if d.StageIndex == ar.CurrentStage && d.Decision == "APPROVE" {
			out = append(out, d)
		}
	}
	return out
}

// DecideApproval records an APPROVE or REJECT vote on the current stage and, when the final stage
// reaches quorum, executes the queued action with optimistic baseline version checks, or lets it wait for the time
// it is scheduled for. After an error the approver can decide again: what was recorded by then is completed.
func (e *Engine) DecideApproval(ctx context.Context, ontology, id string, approver Actor, decision, comment string) (*ApprovalDecisionResult, error) {
	ctx = actorCtx(ctx, approver)
	if decision != "APPROVE" && decision != "REJECT" {
		return nil, apperr.BadRequest("INVALID_DECISION", "decision must be APPROVE or REJECT")
	}
	unlock := e.lockApproval(tenant.OrgFrom(ctx) + ":" + ontology + ":" + id)
	defer unlock()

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
	stage := ar.Stages[ar.CurrentStage]
	voter := person(approver)
	scheduled, err := e.scheduleOf(ctx, ar)
	if err != nil {
		return nil, err
	}

	now := e.nowTime()
	ar.UpdatedAt = now
	// The deciding vote of this approver was recorded, but not what follows from it.
	unfinished := slices.ContainsFunc(ar.Decisions, func(d ApprovalDecision) bool {
		return d.StageIndex == ar.CurrentStage && d.ApproverID == voter && d.Decision == decision
	}) && (decision == "REJECT" || stage.satisfiedBy(approvalsOf(ar)))
	if !unfinished {
		standing, delegatedFrom, err := e.authorizeVote(ctx, ar, approver, &stage)
		if err != nil {
			return nil, err
		}
		trimmedComment := strings.TrimSpace(comment)
		commentRunes := utf8.RuneCountInString(trimmedComment)
		if commentRunes > 500 {
			return nil, apperr.BadRequest("COMMENT_TOO_LONG", "approval comment must not exceed 500 characters (got %d)", commentRunes)
		}
		if decision == "REJECT" && commentRunes == 0 {
			return nil, apperr.BadRequest("REJECTION_COMMENT_REQUIRED", "rejection comment is required")
		}
		comment = trimmedComment
		if decision == "REJECT" {
			if err := e.cancelSchedule(ctx, ar, voter, comment); err != nil {
				return nil, err
			}
		}
		dec := ApprovalDecision{
			RequestID:     ar.ID,
			StageIndex:    ar.CurrentStage,
			ApproverID:    voter,
			ApproverName:  approver.ID,
			DelegatedFrom: delegatedFrom,
			Decision:      decision,
			Comment:       comment,
			Satisfies:     standing,
			CreatedAt:     now,
		}
		if err := e.Approvals.AddDecision(ctx, dec); err != nil {
			return nil, apperr.Conflict("ALREADY_DECIDED", "could not record approval decision: %v", err)
		}
		ar.Decisions = append(ar.Decisions, dec)
	}

	if decision == "REJECT" {
		ar.Status = ApprovalRejected
		ar.ErrorMessage = comment
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		e.reopenScenario(ctx, ar)
		e.notifyApprovalDecided(ctx, ar, voter, ApprovalRejected, comment)
		return &ApprovalDecisionResult{Request: ar}, nil
	}

	if !stage.satisfiedBy(approvalsOf(ar)) {
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		e.notifyApprovalStage(ctx, ar, ar.CurrentStage, false)
		return &ApprovalDecisionResult{Request: ar}, nil
	}

	// Stage satisfied: advance to next stage or execute action on final approval.
	if ar.CurrentStage+1 < len(ar.Stages) {
		ar.CurrentStage++
		ar.ExpiresAt = stageDeadline(now, ar.Stages[ar.CurrentStage].ApprovalStage)
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		e.notifyApprovalStage(ctx, ar, ar.CurrentStage, false)
		return &ApprovalDecisionResult{Request: ar}, nil
	}

	// A scheduled action waits for its time; approving it never carries it out. The schedule is activated before the
	// request leaves PENDING_APPROVAL, so that the approver can decide again if either fails.
	if scheduled != nil {
		if err := e.activateSchedule(ctx, ar, scheduled); err != nil {
			return nil, err
		}
	}
	ar.Status = ApprovalApproved
	ar.ExpiresAt = nil
	if err := e.Approvals.Update(ctx, ar); err != nil {
		return nil, err
	}
	if scheduled != nil {
		e.notifyApprovalDecided(context.WithoutCancel(ctx), ar, voter, ar.Status, comment)
		return &ApprovalDecisionResult{
			Request: ar,
			ApplyResult: &ApplyResult{
				Status:            StatusScheduled,
				ApprovalID:        ar.ID,
				ApprovalRID:       ar.RID,
				ScheduledActionID: scheduled.ID,
				ScheduledAt:       &scheduled.ScheduledAt,
				OntologyVersion:   ar.OntologyVersion,
			},
		}, nil
	}
	res, err := e.finishApproved(ctx, ar, voter, "")
	e.notifyApprovalDecided(context.WithoutCancel(ctx), ar, voter, ar.Status, comment)
	return res, err
}

// activateSchedule lets the scheduled action of ar run at its time. If it was withdrawn meanwhile, ar is closed.
func (e *Engine) activateSchedule(ctx context.Context, ar *ApprovalRequest, scheduled *ScheduledAction) error {
	active, err := e.ScheduledActions.ActivateAfterApproval(ctx, ar.Ontology, ar.ID)
	if err != nil {
		return scheduleUnavailable(ar, err)
	}
	if active != nil {
		return nil
	}
	now, err := e.ScheduledActions.Get(ctx, ar.Ontology, scheduled.ID)
	if err != nil {
		return scheduleUnavailable(ar, err)
	}
	if now != nil && now.Status != ScheduledStatusCancelled {
		return nil // activated by an earlier attempt
	}
	ar.Status = ApprovalRejected
	ar.ErrorMessage = "the scheduled action was withdrawn"
	if err := e.Approvals.Update(ctx, ar); err != nil {
		return err
	}
	return apperr.Conflict("SCHEDULED_ACTION_CANCELLED", "scheduled action %s was withdrawn before it was approved", scheduled.ID)
}

// ExecuteApproved carries out an approved request that waits for its requester's credentials, with those of the
// requester who calls it.
func (e *Engine) ExecuteApproved(ctx context.Context, ontology, id string, actor Actor) (*ApprovalDecisionResult, error) {
	ctx = actorCtx(ctx, actor)
	ar, err := e.GetApproval(ctx, ontology, id)
	if err != nil {
		return nil, err
	}
	if err := mayExecute(actor, ar); err != nil {
		return nil, err
	}
	if sa, err := e.scheduleOf(ctx, ar); err != nil {
		return nil, err
	} else if sa != nil {
		return nil, apperr.Conflict("ACTION_SCHEDULED", "approval request %s is for scheduled action %s, which runs at %s",
			ar.ID, sa.ID, sa.ScheduledAt.UTC().Format(time.RFC3339))
	}
	return e.finishApproved(ctx, ar, ar.Decisions[len(ar.Decisions)-1].ApproverID, actor.RawAuthHeader)
}

// mayExecute returns why actor cannot have a request carried out, or nil.
func mayExecute(actor Actor, ar *ApprovalRequest) error {
	if person(actor) != person(ar.Actor) {
		return apperr.New(http.StatusForbidden, "REQUESTER_ONLY", "only %q can have approval request %s carried out", person(ar.Actor), ar.ID)
	}
	if ar.Status != ApprovalApproved || len(ar.Decisions) == 0 {
		return apperr.Conflict("APPROVAL_NOT_WAITING", "approval request %s is %s and not waiting to be carried out", ar.ID, ar.Status)
	}
	return nil
}

// finishApproved carries out an approved request and records the outcome. Without credentials the action needs, the
// request stays approved until its requester calls ExecuteApproved.
func (e *Engine) finishApproved(ctx context.Context, ar *ApprovalRequest, approver, requesterAuth string) (*ApprovalDecisionResult, error) {
	requesterAuth, applyErr := e.requesterAuth(ctx, ar, requesterAuth)
	if applyErr != nil && !errors.Is(applyErr, auth.ErrRequesterRefused) {
		slog.InfoContext(ctx, "approved request waits for its requester", "approvalId", ar.ID, "reason", applyErr)
		ar.UpdatedAt = e.nowTime()
		ar.ErrorMessage = fmt.Sprintf("approved; waits until %s signs in and has it carried out", person(ar.Actor))
		if err := e.Approvals.Update(ctx, ar); err != nil {
			return nil, err
		}
		return &ApprovalDecisionResult{Request: ar}, nil
	}
	var applyRes *ApplyResult
	if applyErr != nil {
		applyErr = apperr.New(http.StatusForbidden, "REQUESTER_NOT_PERMITTED", "%v", applyErr)
	} else {
		applyRes, applyErr = e.executeApproved(ctx, ar, approver, requesterAuth)
	}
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
		e.reopenScenario(ctx, ar)
		return nil, applyErr
	}
	ar.Status = ApprovalApplied
	ar.ErrorMessage = ""
	ar.AppliedActionRID = applyRes.ActionRID
	_ = e.Approvals.Update(ctx, ar)
	return &ApprovalDecisionResult{Request: ar, ApplyResult: applyRes}, nil
}

// requesterAuth returns the credentials a remote function of the approved action reads objects with: those given, or
// a token for the requester, whose own has usually expired by now. Other actions need none, and automations have none
// when their actions take effect at once either.
func (e *Engine) requesterAuth(ctx context.Context, ar *ApprovalRequest, given string) (string, error) {
	if given != "" || e.RequesterToken == nil || ar.ActionType == scenarioCommitAction || isAutomation(ar.Actor) {
		return given, nil
	}
	ont, err := e.resolveOntology(ctx, &ar.OntologyVersion)
	if err != nil {
		return "", nil // executing the request reports it
	}
	if at := ont.ActionTypes[ar.ActionType]; at == nil || at.Function == nil {
		return "", nil
	}
	return e.RequesterToken(ctx, ar.ID)
}

// executeApproved runs an approved request as its requester, with the requester's markings rather than those of
// the approver, and checks that nothing it was approved for has changed.
func (e *Engine) executeApproved(ctx context.Context, ar *ApprovalRequest, approver, requesterAuth string) (*ApplyResult, error) {
	ctx = objstore.WithCallerMarkings(ctx, ar.Actor.Markings)
	if ar.ActionType == scenarioCommitAction {
		id, _ := ar.Parameters["scenarioId"].(string)
		digest, _ := ar.Parameters["contentDigest"].(string)
		res, err := e.commitScenario(ctx, ar.Ontology, id, ar.Actor, &scenarioApproval{ContentDigest: digest, Approver: approver})
		if err != nil {
			return nil, err
		}
		return res.Commit, nil
	}
	params, err := e.openParams(ctx, ar.Parameters)
	if err != nil {
		return nil, err
	}
	ver := ar.OntologyVersion
	actor := ar.Actor
	actor.RawAuthHeader = requesterAuth
	return e.Apply(ctx, ApplyRequest{
		ActionType:               ar.ActionType,
		Parameters:               params,
		OntologyVersion:          &ver,
		Actor:                    actor,
		Mode:                     ModeApply,
		IdempotencyKey:           "approval:" + ar.ID,
		BypassApproval:           true,
		ExpectedBaselineVersions: ar.BaselineVersions,
		CausalDepth:              ar.CausalDepth,
	})
}

// resolveStageObject fills in the object of a relation stage from the request's parameters.
func (e *Engine) resolveStageObject(ctx context.Context, ar *ApprovalRequest, stage *RequestStage) error {
	stage.Object = ""
	ont, err := e.resolveOntology(ctx, &ar.OntologyVersion)
	if err != nil {
		if ont, err = e.resolveOntology(ctx, nil); err != nil {
			return err
		}
	}
	if at := ont.ActionTypes[ar.ActionType]; at != nil && at.Approval != nil {
		params, err := e.openParams(ctx, ar.Parameters)
		if err != nil {
			return err
		}
		for _, st := range requestStages(ctx, ont, at, params) {
			if st.Name == stage.Name {
				stage.Object = st.Object
			}
		}
	}
	return nil
}

// HTTP handlers mounted on action.Handler.

func (h *Handler) listApprovals(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	actionType := strings.TrimSpace(r.URL.Query().Get("actionType"))
	list, err := h.Engine.ListApprovals(r.Context(), h.requestOntology(r), status, actionType, 100)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	visible := []ApprovalView{}
	for _, ar := range list {
		ok, err := h.Engine.canSeeApproval(r.Context(), actor, ar)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if ok {
			visible = append(visible, h.Engine.viewFor(r.Context(), actor, ar))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"approvals": visible, "total": len(visible)})
}

func (h *Handler) listAllApprovals(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepareActor(w, r)
	if !ok {
		return
	}
	ontology := strings.TrimSpace(r.URL.Query().Get("ontology"))
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	actionType := strings.TrimSpace(r.URL.Query().Get("actionType"))
	list, err := h.Engine.ListApprovals(r.Context(), ontology, status, actionType, 200)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := actorPrincipal(actor)
	visible := []ApprovalView{}
	for _, ar := range list {
		if ar.Ontology != "" && !p.MayUseOntology(ar.Ontology) {
			continue
		}
		canSee, err := h.Engine.canSeeApproval(r.Context(), actor, ar)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if canSee {
			visible = append(visible, h.Engine.viewFor(r.Context(), actor, ar))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"approvals": visible, "total": len(visible)})
}

func (h *Handler) getApproval(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	ar, err := h.Engine.GetApproval(r.Context(), h.requestOntology(r), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	visible, err := h.Engine.canSeeApproval(r.Context(), actor, ar)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !visible {
		httpx.WriteError(w, r, apperr.NotFound("approval request %q not found", id))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, h.Engine.viewFor(r.Context(), actor, ar))
}

func (h *Handler) approveRequest(w http.ResponseWriter, r *http.Request) {
	h.decideApprovalHTTP(w, r, "APPROVE")
}

func (h *Handler) rejectRequest(w http.ResponseWriter, r *http.Request) {
	h.decideApprovalHTTP(w, r, "REJECT")
}

func (h *Handler) executeApprovedRequest(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	res, err := h.Engine.ExecuteApproved(r.Context(), h.requestOntology(r), chi.URLParam(r, "id"), actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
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
