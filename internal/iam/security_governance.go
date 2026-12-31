package iam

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
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

const (
	SecChangeMarkingPolicy  = "MARKING_POLICY"
	SecChangeRestrictedView = "RESTRICTED_VIEW"
	SecChangeEgressPolicy   = "EGRESS_POLICY"
	SecChangeSCIMToken      = "SCIM_TOKEN"
	SecChangeAuditRetention = "AUDIT_RETENTION"
	SecChangeRoleBinding    = "ROLE_BINDING"
	SecChangeCipherLicense  = "CIPHER_LICENSE"
	// SecChangeServicePrincipalGrant lets the functions of an ontology read as a service account.
	SecChangeServicePrincipalGrant = "SERVICE_PRINCIPAL_GRANT"

	SecStatusPending   = "PENDING"
	SecStatusApproved  = "APPROVED"
	SecStatusRejected  = "REJECTED"
	SecStatusExecuted  = "EXECUTED"
	SecStatusCancelled = "CANCELLED"

	MinSecurityJustificationLen = 8
	HardExportMaxRows           = 50000
)

var validSecurityChangeKinds = map[string]bool{
	SecChangeMarkingPolicy:         true,
	SecChangeRestrictedView:        true,
	SecChangeEgressPolicy:          true,
	SecChangeSCIMToken:             true,
	SecChangeAuditRetention:        true,
	SecChangeRoleBinding:           true,
	SecChangeCipherLicense:         true,
	SecChangeServicePrincipalGrant: true,
}

// SecurityGovernancePolicy controls organization-wide Four-Eyes approval for high-risk
// security configuration changes and export compliance thresholds.
type SecurityGovernancePolicy struct {
	OrgID                          string    `json:"orgId"`
	RequireDualApprovalForSecurity bool      `json:"requireDualApprovalForSecurity"`
	ExportMaxRows                  int       `json:"exportMaxRows"`
	ExportApprovalThresholdRows    int       `json:"exportApprovalThresholdRows"`
	ExportRequire428OnSensitive    bool      `json:"exportRequire428OnSensitive"`
	UpdatedBy                      string    `json:"updatedBy,omitempty"`
	UpdatedAt                      time.Time `json:"updatedAt"`
}

func defaultSecurityGovernancePolicy(orgID string) SecurityGovernancePolicy {
	if orgID == "" {
		orgID = "default"
	}
	return SecurityGovernancePolicy{
		OrgID:                          orgID,
		RequireDualApprovalForSecurity: false,
		ExportMaxRows:                  HardExportMaxRows,
		ExportApprovalThresholdRows:    0,
		ExportRequire428OnSensitive:    true,
	}
}

// SecurityChangeRequest represents a Four-Eyes approval ticket for one of the 6 high-risk security config domains.
type SecurityChangeRequest struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"orgId"`
	ChangeKind    string         `json:"changeKind"`
	TargetID      string         `json:"targetId"`
	Payload       map[string]any `json:"payload"`
	DiffSummary   string         `json:"diffSummary"`
	RequestedBy   string         `json:"requestedBy"`
	Justification string         `json:"justification"`
	Status        string         `json:"status"`
	DecidedBy     string         `json:"decidedBy,omitempty"`
	DecisionNote  string         `json:"decisionNote,omitempty"`
	DecidedAt     *time.Time     `json:"decidedAt,omitempty"`
	ExecutedAt    *time.Time     `json:"executedAt,omitempty"`
	ErrorMessage  string         `json:"errorMessage,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// SecurityGovernanceStore persists per-org governance policy and security change requests.
type SecurityGovernanceStore interface {
	GetPolicy(ctx context.Context, orgID string) (*SecurityGovernancePolicy, error)
	UpsertPolicy(ctx context.Context, pol SecurityGovernancePolicy) (*SecurityGovernancePolicy, error)
	CreateChangeRequest(ctx context.Context, req SecurityChangeRequest) (*SecurityChangeRequest, error)
	GetChangeRequest(ctx context.Context, orgID, id string) (*SecurityChangeRequest, error)
	ListChangeRequests(ctx context.Context, orgID, status, kind string, limit int) ([]SecurityChangeRequest, error)
	UpdateChangeRequest(ctx context.Context, req SecurityChangeRequest) (*SecurityChangeRequest, error)
}

// PGSecurityGovernanceStore is the PostgreSQL 19 strict-RLS SecurityGovernanceStore.
type PGSecurityGovernanceStore struct {
	Pool *pgxpool.Pool
}

func NewPGSecurityGovernanceStore(pool *pgxpool.Pool) *PGSecurityGovernanceStore {
	return &PGSecurityGovernanceStore{Pool: pool}
}

func (p *PGSecurityGovernanceStore) GetPolicy(ctx context.Context, orgID string) (*SecurityGovernancePolicy, error) {
	pol := defaultSecurityGovernancePolicy(orgID)
	err := tenant.WithReadTx(tenant.WithOrg(ctx, pol.OrgID), p.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT require_dual_approval_for_security, export_max_rows, export_approval_threshold_rows,
       export_require_428_on_sensitive, updated_by, updated_at
FROM iam.security_governance_policy
WHERE org_id = $1`, pol.OrgID)
		if err := row.Scan(
			&pol.RequireDualApprovalForSecurity, &pol.ExportMaxRows, &pol.ExportApprovalThresholdRows,
			&pol.ExportRequire428OnSensitive, &pol.UpdatedBy, &pol.UpdatedAt,
		); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		return nil
	})
	return &pol, err
}

func (p *PGSecurityGovernanceStore) UpsertPolicy(ctx context.Context, pol SecurityGovernancePolicy) (*SecurityGovernancePolicy, error) {
	if pol.OrgID == "" {
		pol.OrgID = "default"
	}
	if pol.ExportMaxRows <= 0 || pol.ExportMaxRows > HardExportMaxRows {
		pol.ExportMaxRows = HardExportMaxRows
	}
	if pol.ExportApprovalThresholdRows < 0 {
		pol.ExportApprovalThresholdRows = 0
	}
	pol.UpdatedAt = time.Now().UTC()
	err := tenant.WithTx(tenant.WithOrg(ctx, pol.OrgID), p.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO iam.security_governance_policy (
  org_id, require_dual_approval_for_security, export_max_rows,
  export_approval_threshold_rows, export_require_428_on_sensitive, updated_by, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (org_id) DO UPDATE SET
  require_dual_approval_for_security = EXCLUDED.require_dual_approval_for_security,
  export_max_rows = EXCLUDED.export_max_rows,
  export_approval_threshold_rows = EXCLUDED.export_approval_threshold_rows,
  export_require_428_on_sensitive = EXCLUDED.export_require_428_on_sensitive,
  updated_by = EXCLUDED.updated_by,
  updated_at = EXCLUDED.updated_at`,
			pol.OrgID, pol.RequireDualApprovalForSecurity, pol.ExportMaxRows,
			pol.ExportApprovalThresholdRows, pol.ExportRequire428OnSensitive, pol.UpdatedBy, pol.UpdatedAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &pol, nil
}

func scanSecurityChangeRequest(row pgx.Row) (*SecurityChangeRequest, error) {
	var r SecurityChangeRequest
	var payloadRaw []byte
	if err := row.Scan(
		&r.ID, &r.OrgID, &r.ChangeKind, &r.TargetID, &payloadRaw, &r.DiffSummary,
		&r.RequestedBy, &r.Justification, &r.Status, &r.DecidedBy, &r.DecisionNote,
		&r.DecidedAt, &r.ExecutedAt, &r.ErrorMessage, &r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(payloadRaw) > 0 {
		_ = json.Unmarshal(payloadRaw, &r.Payload)
	}
	if r.Payload == nil {
		r.Payload = map[string]any{}
	}
	return &r, nil
}

func (p *PGSecurityGovernanceStore) CreateChangeRequest(ctx context.Context, req SecurityChangeRequest) (*SecurityChangeRequest, error) {
	if req.ID == "" {
		req.ID = "secchg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if req.OrgID == "" {
		req.OrgID = "default"
	}
	now := time.Now().UTC()
	if req.CreatedAt.IsZero() {
		req.CreatedAt = now
	}
	req.UpdatedAt = now
	if req.Status == "" {
		req.Status = SecStatusPending
	}
	payloadRaw, _ := json.Marshal(req.Payload)
	if len(payloadRaw) == 0 || string(payloadRaw) == "null" {
		payloadRaw = []byte("{}")
	}
	err := tenant.WithTx(tenant.WithOrg(ctx, req.OrgID), p.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO iam.security_change_request (
  id, org_id, change_kind, target_id, payload_json, diff_summary, requested_by,
  justification, status, decided_by, decision_note, decided_at, executed_at, error_message, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			req.ID, req.OrgID, req.ChangeKind, req.TargetID, payloadRaw, req.DiffSummary,
			req.RequestedBy, req.Justification, req.Status, req.DecidedBy, req.DecisionNote,
			req.DecidedAt, req.ExecutedAt, req.ErrorMessage, req.CreatedAt, req.UpdatedAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &req, nil
}

func (p *PGSecurityGovernanceStore) GetChangeRequest(ctx context.Context, orgID, id string) (*SecurityChangeRequest, error) {
	if orgID == "" {
		orgID = "default"
	}
	var out *SecurityChangeRequest
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, change_kind, target_id, payload_json, diff_summary, requested_by,
       justification, status, decided_by, decision_note, decided_at, executed_at, error_message, created_at, updated_at
FROM iam.security_change_request
WHERE org_id = $1 AND id = $2`, orgID, id)
		rec, err := scanSecurityChangeRequest(row)
		if err != nil {
			return err
		}
		out = rec
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return out, err
}

func (p *PGSecurityGovernanceStore) ListChangeRequests(ctx context.Context, orgID, status, kind string, limit int) ([]SecurityChangeRequest, error) {
	if orgID == "" {
		orgID = "default"
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := []SecurityChangeRequest{}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, change_kind, target_id, payload_json, diff_summary, requested_by,
       justification, status, decided_by, decision_note, decided_at, executed_at, error_message, created_at, updated_at
FROM iam.security_change_request
WHERE org_id = $1
  AND ($2 = '' OR status = $2)
  AND ($3 = '' OR change_kind = $3)
ORDER BY created_at DESC LIMIT $4`, orgID, status, kind, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanSecurityChangeRequest(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGSecurityGovernanceStore) UpdateChangeRequest(ctx context.Context, req SecurityChangeRequest) (*SecurityChangeRequest, error) {
	req.UpdatedAt = time.Now().UTC()
	err := tenant.WithTx(tenant.WithOrg(ctx, req.OrgID), p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE iam.security_change_request
SET status = $3, decided_by = $4, decision_note = $5, decided_at = $6, executed_at = $7,
    error_message = $8, updated_at = $9
WHERE org_id = $1 AND id = $2`,
			req.OrgID, req.ID, req.Status, req.DecidedBy, req.DecisionNote,
			req.DecidedAt, req.ExecutedAt, req.ErrorMessage, req.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &req, nil
}

// MemSecurityGovernanceStore is an in-memory SecurityGovernanceStore for unit tests.
type MemSecurityGovernanceStore struct {
	mu       sync.Mutex
	policies map[string]SecurityGovernancePolicy
	reqs     map[string]SecurityChangeRequest
}

func NewMemSecurityGovernanceStore() *MemSecurityGovernanceStore {
	return &MemSecurityGovernanceStore{
		policies: map[string]SecurityGovernancePolicy{},
		reqs:     map[string]SecurityChangeRequest{},
	}
}

func (m *MemSecurityGovernanceStore) GetPolicy(_ context.Context, orgID string) (*SecurityGovernancePolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = "default"
	}
	if p, ok := m.policies[orgID]; ok {
		cp := p
		return &cp, nil
	}
	p := defaultSecurityGovernancePolicy(orgID)
	return &p, nil
}

func (m *MemSecurityGovernanceStore) UpsertPolicy(_ context.Context, pol SecurityGovernancePolicy) (*SecurityGovernancePolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pol.OrgID == "" {
		pol.OrgID = "default"
	}
	if pol.ExportMaxRows <= 0 || pol.ExportMaxRows > HardExportMaxRows {
		pol.ExportMaxRows = HardExportMaxRows
	}
	pol.UpdatedAt = time.Now().UTC()
	m.policies[pol.OrgID] = pol
	cp := pol
	return &cp, nil
}

func (m *MemSecurityGovernanceStore) CreateChangeRequest(_ context.Context, req SecurityChangeRequest) (*SecurityChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if req.ID == "" {
		req.ID = "secchg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if req.OrgID == "" {
		req.OrgID = "default"
	}
	now := time.Now().UTC()
	req.CreatedAt = now
	req.UpdatedAt = now
	if req.Status == "" {
		req.Status = SecStatusPending
	}
	m.reqs[req.OrgID+"\x00"+req.ID] = req
	cp := req
	return &cp, nil
}

func (m *MemSecurityGovernanceStore) GetChangeRequest(_ context.Context, orgID, id string) (*SecurityChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = "default"
	}
	r, ok := m.reqs[orgID+"\x00"+id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := r
	return &cp, nil
}

func (m *MemSecurityGovernanceStore) ListChangeRequests(_ context.Context, orgID, status, kind string, limit int) ([]SecurityChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = "default"
	}
	out := []SecurityChangeRequest{}
	for _, r := range m.reqs {
		if r.OrgID != orgID {
			continue
		}
		if status != "" && r.Status != status {
			continue
		}
		if kind != "" && r.ChangeKind != kind {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemSecurityGovernanceStore) UpdateChangeRequest(_ context.Context, req SecurityChangeRequest) (*SecurityChangeRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := req.OrgID + "\x00" + req.ID
	if _, ok := m.reqs[k]; !ok {
		return nil, ErrNotFound
	}
	req.UpdatedAt = time.Now().UTC()
	m.reqs[k] = req
	cp := req
	return &cp, nil
}

// ---------- Service-Level Four-Eyes Enforcement & Execution ----------

func (s *Service) securityGovStore() SecurityGovernanceStore {
	if s.SecurityGovernance != nil {
		return s.SecurityGovernance
	}
	s.SecurityGovernance = NewMemSecurityGovernanceStore()
	return s.SecurityGovernance
}

func (s *Service) recordSecurityCheckpoint(ctx context.Context, actor *ResolvedIdentity, kind, targetID, actionName, justification string, meta map[string]any) {
	if s.Compliance == nil || actor == nil {
		return
	}
	_, _ = s.Compliance.AppendCheckpointEvent(tenant.WithOrg(ctx, actor.User.OrgID), CheckpointEvent{
		OrgID:         actor.User.OrgID,
		ScopeKind:     "SECURITY_CONFIG_CHANGE",
		Actor:         actor.User.Username,
		ActorRoles:    append([]string(nil), actor.Roles...),
		ResourceType:  kind,
		ResourceID:    targetID,
		ActionName:    actionName,
		Justification: justification,
		Outcome:       "ALLOWED",
		Metadata:      meta,
	})
}

// GuardSecurityConfigChange enforces organization Four-Eyes governance on high-risk security mutations.
// Returns (pendingReq, queued=true, 0, "", nil) when the mutation must pause in PENDING approval (HTTP 202).
// Returns (nil, false, 428, "SECURITY_JUSTIFICATION_REQUIRED", err) when justification is missing.
func (s *Service) GuardSecurityConfigChange(
	ctx context.Context,
	actor *ResolvedIdentity,
	orgID, changeKind, targetID string,
	payload map[string]any,
	diffSummary, justification, ip, ua string,
) (*SecurityChangeRequest, bool, int, string, error) {
	if orgID == "" && actor != nil {
		orgID = actor.User.OrgID
	}
	if orgID == "" {
		orgID = "default"
	}
	pol, err := s.securityGovStore().GetPolicy(ctx, orgID)
	if err != nil {
		return nil, false, http.StatusInternalServerError, "GOVERNANCE_POLICY_ERROR", err
	}
	just := strings.TrimSpace(justification)
	if !pol.RequireDualApprovalForSecurity {
		if just != "" {
			s.recordSecurityCheckpoint(ctx, actor, changeKind, targetID, "direct_apply", just, payload)
		}
		return nil, false, 0, "", nil
	}
	if len([]rune(just)) < MinSecurityJustificationLen {
		return nil, false, http.StatusPreconditionRequired, "SECURITY_JUSTIFICATION_REQUIRED",
			fmt.Errorf("%s change requires X-Onto-Checkpoint-Justification (>= %d characters) when Four-Eyes security governance is enabled",
				changeKind, MinSecurityJustificationLen)
	}
	req, err := s.securityGovStore().CreateChangeRequest(ctx, SecurityChangeRequest{
		OrgID:         orgID,
		ChangeKind:    changeKind,
		TargetID:      targetID,
		Payload:       payload,
		DiffSummary:   diffSummary,
		RequestedBy:   actor.User.Username,
		Justification: just,
		Status:        SecStatusPending,
	})
	if err != nil {
		return nil, false, http.StatusInternalServerError, "CHANGE_REQUEST_CREATE_FAILED", err
	}
	s.recordSecurityCheckpoint(ctx, actor, changeKind, req.ID, "request_dual_approval", just, map[string]any{
		"targetId":    targetID,
		"diffSummary": diffSummary,
	})
	s.audit(ctx, orgID, actor.User.Username, "security_change.requested", changeKind, req.ID, "PENDING_APPROVAL", ip, ua, map[string]any{
		"targetId":      targetID,
		"diffSummary":   diffSummary,
		"justification": just,
	})
	if s.Notify != nil {
		_, _ = s.Notify.Emit(tenant.WithOrg(ctx, orgID), notify.Event{
			Ontology:        "platform",
			Category:        "ACTION_APPROVAL",
			Severity:        "WARNING",
			Title:           fmt.Sprintf("Security Four-Eyes approval required: %s (%s)", changeKind, targetID),
			Body:            fmt.Sprintf("%s requested %s on %s: %s. Justification: %s", actor.User.Username, changeKind, targetID, diffSummary, just),
			DeepLink:        fmt.Sprintf("?page=approvals&id=%s", req.ID),
			ResourceKind:    "SECURITY_CHANGE_REQUEST",
			ResourceID:      req.ID,
			RequesterID:     actor.User.Username,
			ExcludeActorID:  actor.User.Username,
			RecipientGroups: []string{"sys_admin", "platform_admin", "org_admin"},
		})
	}
	return req, true, http.StatusAccepted, "", nil
}

// SubmitSecurityChangeRequest explicitly submits a high-risk security configuration change request.
// Always requires >= 8-char justification (HTTP 428). Executes immediately if dual approval is off,
// or queues PENDING (202) if dual approval is enabled.
func (s *Service) SubmitSecurityChangeRequest(
	ctx context.Context,
	actor *ResolvedIdentity,
	orgID, changeKind, targetID string,
	payload map[string]any,
	diffSummary, justification, ip, ua string,
) (*SecurityChangeRequest, map[string]any, int, string, error) {
	changeKind = strings.ToUpper(strings.TrimSpace(changeKind))
	if !validSecurityChangeKinds[changeKind] {
		return nil, nil, http.StatusBadRequest, "INVALID_CHANGE_KIND", fmt.Errorf("unsupported security change kind %q", changeKind)
	}
	just := strings.TrimSpace(justification)
	if len([]rune(just)) < MinSecurityJustificationLen {
		return nil, nil, http.StatusPreconditionRequired, "SECURITY_JUSTIFICATION_REQUIRED",
			fmt.Errorf("security configuration change requires justification (>= %d characters)", MinSecurityJustificationLen)
	}
	if orgID == "" {
		orgID = actor.User.OrgID
	}
	pol, err := s.securityGovStore().GetPolicy(ctx, orgID)
	if err != nil {
		return nil, nil, http.StatusInternalServerError, "GOVERNANCE_POLICY_ERROR", err
	}
	if pol.RequireDualApprovalForSecurity {
		req, _, st, code, gerr := s.GuardSecurityConfigChange(ctx, actor, orgID, changeKind, targetID, payload, diffSummary, just, ip, ua)
		if gerr != nil {
			return nil, nil, st, code, gerr
		}
		return req, nil, http.StatusAccepted, "", nil
	}

	// Single-admin mode with mandatory 428 checkpoint: create record, execute immediately, mark EXECUTED.
	req, err := s.securityGovStore().CreateChangeRequest(ctx, SecurityChangeRequest{
		OrgID:         orgID,
		ChangeKind:    changeKind,
		TargetID:      targetID,
		Payload:       payload,
		DiffSummary:   diffSummary,
		RequestedBy:   actor.User.Username,
		Justification: just,
		Status:        SecStatusApproved,
		DecidedBy:     actor.User.Username,
		DecisionNote:  "auto-executed (dual approval disabled)",
	})
	if err != nil {
		return nil, nil, http.StatusInternalServerError, "CHANGE_REQUEST_CREATE_FAILED", err
	}
	execRes, execErr := s.executeSecurityChange(ctx, actor, req, ip, ua)
	now := time.Now().UTC()
	if execErr != nil {
		req.Status = SecStatusRejected
		req.ErrorMessage = execErr.Error()
		req.DecidedAt = &now
		_, _ = s.securityGovStore().UpdateChangeRequest(ctx, *req)
		return req, nil, http.StatusBadRequest, "SECURITY_CHANGE_EXECUTION_FAILED", execErr
	}
	req.Status = SecStatusExecuted
	req.DecidedAt = &now
	req.ExecutedAt = &now
	updated, _ := s.securityGovStore().UpdateChangeRequest(ctx, *req)
	s.recordSecurityCheckpoint(ctx, actor, changeKind, req.ID, "execute_direct", just, execRes)
	return updated, execRes, http.StatusOK, "", nil
}

// DecideSecurityChangeRequest approves (and atomically executes) or rejects a PENDING Four-Eyes ticket.
// Strictly blocks self-approval with HTTP 403 SELF_APPROVAL_FORBIDDEN.
func (s *Service) DecideSecurityChangeRequest(
	ctx context.Context,
	approver *ResolvedIdentity,
	orgID, id string,
	approve bool,
	note, ip, ua string,
) (*SecurityChangeRequest, map[string]any, int, string, error) {
	if orgID == "" {
		orgID = approver.User.OrgID
	}
	req, err := s.securityGovStore().GetChangeRequest(ctx, orgID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil, http.StatusNotFound, "CHANGE_REQUEST_NOT_FOUND", fmt.Errorf("security change request %q not found", id)
		}
		return nil, nil, http.StatusInternalServerError, "STORE_ERROR", err
	}
	if req.Status != SecStatusPending {
		return nil, nil, http.StatusConflict, "CHANGE_REQUEST_NOT_PENDING", fmt.Errorf("request %q already has status %s", id, req.Status)
	}
	// STRICT FOUR-EYES SEPARATION OF DUTIES: requester can NEVER approve or decide their own security change!
	if strings.EqualFold(req.RequestedBy, approver.User.Username) || strings.EqualFold(req.RequestedBy, approver.User.ID) {
		s.audit(ctx, orgID, approver.User.Username, "security_change.self_approval_blocked", req.ChangeKind, req.ID, "DENIED", ip, ua, nil)
		return nil, nil, http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN",
			errors.New("four-eyes separation of duties: requesters cannot approve or reject their own security configuration change")
	}

	trimmedNote, noteCode, noteErr := validateApprovalComment(approve, false, note)
	if noteErr != nil {
		return nil, nil, http.StatusBadRequest, noteCode, noteErr
	}

	now := time.Now().UTC()
	req.DecidedBy = approver.User.Username
	req.DecisionNote = trimmedNote
	req.DecidedAt = &now

	if !approve {
		req.Status = SecStatusRejected
		updated, uerr := s.securityGovStore().UpdateChangeRequest(ctx, *req)
		if uerr != nil {
			return nil, nil, http.StatusInternalServerError, "UPDATE_FAILED", uerr
		}
		s.recordSecurityCheckpoint(ctx, approver, req.ChangeKind, req.ID, "reject_dual_approval", firstNonEmpty(req.DecisionNote, "rejected"), nil)
		s.audit(ctx, orgID, approver.User.Username, "security_change.rejected", req.ChangeKind, req.ID, "SUCCESS", ip, ua, map[string]any{
			"requestedBy": req.RequestedBy,
			"note":        req.DecisionNote,
		})
		s.notifySecurityChangeDecided(ctx, updated, approver.User.Username, false, req.DecisionNote)
		return updated, nil, http.StatusOK, "", nil
	}

	execRes, execErr := s.executeSecurityChange(ctx, approver, req, ip, ua)
	if execErr != nil {
		req.ErrorMessage = execErr.Error()
		_, _ = s.securityGovStore().UpdateChangeRequest(ctx, *req)
		return req, nil, http.StatusBadRequest, "SECURITY_CHANGE_EXECUTION_FAILED", execErr
	}
	execAt := time.Now().UTC()
	req.Status = SecStatusExecuted
	req.ExecutedAt = &execAt
	updated, uerr := s.securityGovStore().UpdateChangeRequest(ctx, *req)
	if uerr != nil {
		return nil, nil, http.StatusInternalServerError, "UPDATE_FAILED", uerr
	}
	s.recordSecurityCheckpoint(ctx, approver, req.ChangeKind, req.ID, "approve_and_execute", firstNonEmpty(req.DecisionNote, req.Justification), map[string]any{
		"requestedBy": req.RequestedBy,
		"targetId":    req.TargetID,
	})
	s.audit(ctx, orgID, approver.User.Username, "security_change.executed", req.ChangeKind, req.ID, "SUCCESS", ip, ua, map[string]any{
		"requestedBy": req.RequestedBy,
		"targetId":    req.TargetID,
		"diffSummary": req.DiffSummary,
	})
	s.notifySecurityChangeDecided(ctx, updated, approver.User.Username, true, req.DecisionNote)
	return updated, execRes, http.StatusOK, "", nil
}

func validateApprovalComment(approve, isRequester bool, note string) (string, string, error) {
	trimmed := strings.TrimSpace(note)
	n := utf8.RuneCountInString(trimmed)
	if n > 500 {
		return "", "COMMENT_TOO_LONG", fmt.Errorf("approval comment must not exceed 500 characters (got %d)", n)
	}
	if !approve && !isRequester && n == 0 {
		return "", "REJECTION_COMMENT_REQUIRED", errors.New("rejection comment is required")
	}
	return trimmed, "", nil
}

func (s *Service) notifySecurityChangeDecided(ctx context.Context, req *SecurityChangeRequest, decider string, approved bool, note string) {
	if s.Notify == nil || req == nil || strings.TrimSpace(req.RequestedBy) == "" {
		return
	}
	title := fmt.Sprintf("安全变更已驳回：%s", req.ChangeKind)
	body := fmt.Sprintf("管理员 %s 驳回了安全变更 %s。", decider, req.TargetID)
	sev := notify.SeverityWarning
	if approved {
		sev = notify.SeverityInfo
		title = fmt.Sprintf("安全变更已批准：%s", req.ChangeKind)
		if req.ChangeKind == SecChangeSCIMToken {
			body = fmt.Sprintf("管理员 %s 已批准同步令牌申请。打开变更单领取令牌，24 小时内有效。", decider)
		} else {
			body = fmt.Sprintf("管理员 %s 已批准并执行安全变更 %s。", decider, req.TargetID)
		}
	}
	if strings.TrimSpace(note) != "" {
		body += " 意见：" + strings.TrimSpace(note)
	}
	_, _ = s.Notify.Emit(tenant.WithOrg(ctx, req.OrgID), notify.Event{
		Category:       notify.CategoryActionApproval,
		Severity:       sev,
		Title:          title,
		Body:           body,
		DeepLink:       fmt.Sprintf("?page=approvals&id=%s", req.ID),
		ResourceKind:   "SecurityChangeRequest",
		ResourceID:     req.ID,
		RequesterID:    decider,
		ExcludeActorID: decider,
		RecipientUsers: []string{req.RequestedBy},
		DedupeKey:      fmt.Sprintf("sec-change-decided:%s:%s", req.ID, req.Status),
	})
}

func strFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func (s *Service) executeSecurityChange(ctx context.Context, approver *ResolvedIdentity, req *SecurityChangeRequest, ip, ua string) (map[string]any, error) {
	op := strings.ToLower(strFromMap(req.Payload, "op"))
	orgID := req.OrgID
	switch req.ChangeKind {
	case SecChangeMarkingPolicy:
		switch op {
		case "delete":
			if err := s.Store.DeleteMarking(ctx, req.TargetID); err != nil {
				return nil, err
			}
			s.notifyIAM(ctx, "marking_deleted:"+req.TargetID)
			return map[string]any{"deleted": req.TargetID}, nil
		case "assign":
			a := MarkingAssignment{
				MarkingID:   req.TargetID,
				OrgID:       orgID,
				SubjectType: strFromMap(req.Payload, "subjectType"),
				SubjectID:   strFromMap(req.Payload, "subjectId"),
				GrantedBy:   approver.User.Username,
			}
			if err := s.Store.AddMarkingAssignment(ctx, a); err != nil {
				return nil, err
			}
			s.notifyIAM(ctx, "marking_assigned:"+req.TargetID)
			return map[string]any{"assignment": a}, nil
		case "unassign":
			if err := s.Store.RemoveMarkingAssignment(ctx, req.TargetID, strFromMap(req.Payload, "subjectType"), strFromMap(req.Payload, "subjectId")); err != nil {
				return nil, err
			}
			s.notifyIAM(ctx, "marking_unassigned:"+req.TargetID)
			return map[string]any{"unassigned": req.TargetID}, nil
		case "declassify_grant":
			var exp *time.Time
			if raw := strFromMap(req.Payload, "expiresAt"); raw != "" {
				if parsed, perr := time.Parse(time.RFC3339, raw); perr == nil {
					exp = &parsed
				}
			}
			saved, derr := s.declassifyStore().UpsertDeclassifyGrant(ctx, DeclassifyGrant{
				OrgID:       orgID,
				MarkingID:   firstNonEmpty(strFromMap(req.Payload, "markingId"), req.TargetID),
				SubjectType: strFromMap(req.Payload, "subjectType"),
				SubjectID:   strFromMap(req.Payload, "subjectId"),
				ExpiresAt:   exp,
				GrantedBy:   approver.User.Username,
			})
			if derr != nil {
				return nil, derr
			}
			s.notifyIAM(ctx, "declassify_grant_changed:"+saved.MarkingID)
			return map[string]any{"grant": saved}, nil
		case "declassify_revoke":
			gid := strFromMap(req.Payload, "grantId")
			if derr := s.declassifyStore().DeleteDeclassifyGrant(ctx, orgID, gid); derr != nil {
				return nil, derr
			}
			s.notifyIAM(ctx, "declassify_grant_revoked:"+req.TargetID)
			return map[string]any{"deleted": gid}, nil
		default:
			cat := strFromMap(req.Payload, "category")
			name := strFromMap(req.Payload, "name")
			if cat == "" && name == "" && strings.Contains(req.TargetID, ":") {
				cat, name, _ = strings.Cut(req.TargetID, ":")
			}
			canonID, c, n, err := CanonicalMarkingID(cat, name)
			if err != nil {
				return nil, err
			}
			mk := &Marking{
				ID:          canonID,
				OrgID:       orgID,
				Category:    c,
				Name:        n,
				DisplayName: firstNonEmpty(strFromMap(req.Payload, "displayName"), canonID),
				Description: strFromMap(req.Payload, "description"),
				Color:       firstNonEmpty(strFromMap(req.Payload, "color"), defaultMarkingColor(c)),
			}
			if err := s.Store.UpsertMarking(ctx, mk); err != nil {
				return nil, err
			}
			s.notifyIAM(ctx, "marking_changed:"+mk.ID)
			return map[string]any{"marking": mk}, nil
		}

	case SecChangeRoleBinding:
		st := strFromMap(req.Payload, "subjectType")
		sid := strFromMap(req.Payload, "subjectId")
		if op == "unassign" || op == "remove" {
			if err := s.Store.RemoveRoleAssignment(ctx, req.TargetID, st, sid); err != nil {
				return nil, err
			}
			s.updateOpenFGA(ctx)
			return map[string]any{"status": "REMOVED", "roleId": req.TargetID, "subject": st + ":" + sid}, nil
		}
		if err := s.Store.AddRoleAssignment(ctx, RoleAssignment{RoleID: req.TargetID, SubjectType: st, SubjectID: sid}); err != nil {
			return nil, err
		}
		s.updateOpenFGA(ctx)
		return map[string]any{"status": "ASSIGNED", "roleId": req.TargetID, "subject": st + ":" + sid}, nil

	case SecChangeSCIMToken:
		if op == "revoke" || op == "delete" {
			if err := s.RevokeSCIMToken(ctx, orgID, req.TargetID, approver.User.Username, ip, ua); err != nil {
				return nil, err
			}
			return map[string]any{"status": "REVOKED", "id": req.TargetID}, nil
		}
		expDays := 0
		if f, ok := req.Payload["expiresInDays"].(float64); ok {
			expDays = int(f)
		}
		tok, raw, err := s.CreateSCIMToken(ctx, orgID, firstNonEmpty(strFromMap(req.Payload, "name"), req.TargetID), strFromMap(req.Payload, "description"), approver.User.Username, expDays, ip, ua)
		if err != nil {
			return nil, err
		}
		return map[string]any{"token": tok, "secret": raw}, nil

	case SecChangeAuditRetention:
		if s.Compliance == nil {
			return nil, errors.New("compliance store unavailable")
		}
		rawBytes, _ := json.Marshal(req.Payload)
		var pol AuditRetentionPolicy
		if err := json.Unmarshal(rawBytes, &pol); err != nil {
			return nil, err
		}
		pol.OrgID = orgID
		pol.UpdatedBy = approver.User.Username
		if pol.RetentionDays < audit.MinRetentionDays {
			return nil, fmt.Errorf("retentionDays must be >= %d", audit.MinRetentionDays)
		}
		if pol.ReadAuditMode == "" {
			pol.ReadAuditMode = audit.ModeSensitive
		}
		saved, err := s.Compliance.UpsertRetentionPolicy(tenant.WithOrg(ctx, orgID), pol)
		if err != nil {
			return nil, err
		}
		return map[string]any{"policy": saved}, nil

	case SecChangeEgressPolicy:
		pg, ok := s.Store.(*PGStore)
		if !ok || pg == nil || pg.Pool == nil {
			return map[string]any{"status": "APPROVED_IN_MEMORY", "payload": req.Payload}, nil
		}
		rawBytes, _ := json.Marshal(req.Payload)
		var ep secrets.EgressPolicy
		if err := json.Unmarshal(rawBytes, &ep); err != nil {
			return nil, err
		}
		egStore := secrets.NewEgressStore(pg.Pool)
		saved, err := egStore.UpsertPolicy(tenant.WithOrg(ctx, orgID), approver.User.Username, ep)
		if err != nil {
			return nil, err
		}
		return map[string]any{"egressPolicy": saved}, nil

	case SecChangeRestrictedView:
		return map[string]any{"status": "APPROVED", "targetId": req.TargetID, "policy": req.Payload}, nil
	case SecChangeCipherLicense:
		return s.executeCipherLicenseSecurityChange(ctx, approver, req)
	case SecChangeServicePrincipalGrant:
		return s.executeServicePrincipalGrant(ctx, approver, req)
	default:
		return nil, fmt.Errorf("unsupported change kind %q", req.ChangeKind)
	}
}

// ---------- HTTP Handlers for Security Governance Policy & Four-Eyes Queue ----------

func (h *Handler) handleGetSecurityGovernancePolicy(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	pol, err := h.Svc.securityGovStore().GetPolicy(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "GOVERNANCE_POLICY_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": pol})
}

func (h *Handler) handleUpdateSecurityGovernancePolicy(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var body struct {
		OrgID                          string `json:"orgId"`
		RequireDualApprovalForSecurity *bool  `json:"requireDualApprovalForSecurity"`
		ExportMaxRows                  *int   `json:"exportMaxRows"`
		ExportApprovalThresholdRows    *int   `json:"exportApprovalThresholdRows"`
		ExportRequire428OnSensitive    *bool  `json:"exportRequire428OnSensitive"`
		Justification                  string `json:"justification"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	cur, err := h.Svc.securityGovStore().GetPolicy(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "GOVERNANCE_POLICY_ERROR", err.Error())
		return
	}
	next := *cur
	next.OrgID = orgID
	next.UpdatedBy = cc.Identity.User.Username
	if body.RequireDualApprovalForSecurity != nil {
		next.RequireDualApprovalForSecurity = *body.RequireDualApprovalForSecurity
	}
	if body.ExportMaxRows != nil {
		if *body.ExportMaxRows <= 0 || *body.ExportMaxRows > HardExportMaxRows {
			writeErr(w, http.StatusBadRequest, "INVALID_EXPORT_MAX_ROWS",
				fmt.Sprintf("exportMaxRows must be between 1 and %d", HardExportMaxRows))
			return
		}
		next.ExportMaxRows = *body.ExportMaxRows
	}
	if body.ExportApprovalThresholdRows != nil {
		if *body.ExportApprovalThresholdRows < 0 {
			writeErr(w, http.StatusBadRequest, "INVALID_EXPORT_THRESHOLD", "exportApprovalThresholdRows must be >= 0")
			return
		}
		next.ExportApprovalThresholdRows = *body.ExportApprovalThresholdRows
	}
	if body.ExportRequire428OnSensitive != nil {
		next.ExportRequire428OnSensitive = *body.ExportRequire428OnSensitive
	}

	// Weakening security posture (disabling Four-Eyes or disabling 428 export justification) strictly requires HTTP 428 justification!
	weakening := (cur.RequireDualApprovalForSecurity && !next.RequireDualApprovalForSecurity) ||
		(cur.ExportRequire428OnSensitive && !next.ExportRequire428OnSensitive)
	just := firstNonEmpty(strings.TrimSpace(body.Justification), audit.JustificationFromHeaders(r.Header))
	if weakening && len([]rune(just)) < MinSecurityJustificationLen {
		writeErr(w, http.StatusPreconditionRequired, "SECURITY_JUSTIFICATION_REQUIRED",
			fmt.Sprintf("disabling Four-Eyes governance or sensitive export 428 gate requires justification (>= %d chars)", MinSecurityJustificationLen))
		return
	}
	saved, err := h.Svc.securityGovStore().UpsertPolicy(r.Context(), next)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SAVE_ERROR", err.Error())
		return
	}
	if just != "" {
		h.Svc.recordSecurityCheckpoint(r.Context(), cc.Identity, "SECURITY_GOVERNANCE_POLICY", orgID, "update_policy", just, map[string]any{
			"requireDualApprovalForSecurity": saved.RequireDualApprovalForSecurity,
			"exportMaxRows":                  saved.ExportMaxRows,
			"exportApprovalThresholdRows":    saved.ExportApprovalThresholdRows,
			"exportRequire428OnSensitive":    saved.ExportRequire428OnSensitive,
		})
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "security_governance.policy_updated", "security_governance_policy", orgID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"requireDualApprovalForSecurity": saved.RequireDualApprovalForSecurity,
		"exportMaxRows":                  saved.ExportMaxRows,
		"exportApprovalThresholdRows":    saved.ExportApprovalThresholdRows,
		"exportRequire428OnSensitive":    saved.ExportRequire428OnSensitive,
	})
	writeJSON(w, http.StatusOK, map[string]any{"policy": saved})
}

func (h *Handler) handleListSecurityChangeRequests(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	kind := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("changeKind")))
	list, err := h.Svc.securityGovStore().ListChangeRequests(r.Context(), orgID, status, kind, 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	type securityChangeRequestView struct {
		SecurityChangeRequest
		CanDecide             bool     `json:"canDecide"`
		CannotDecideReasons   []string `json:"cannotDecideReasons,omitempty"`
		CurrentStageAssignees []string `json:"currentStageAssignees,omitempty"`
	}
	callerIsAdmin := h.isAdmin(r.Context())
	views := make([]securityChangeRequestView, 0, len(list))
	for _, item := range list {
		v := securityChangeRequestView{
			SecurityChangeRequest: item,
			CurrentStageAssignees: []string{"platform_admin", "org_admin"},
		}
		if item.Status == SecStatusPending {
			var reasons []string
			if strings.EqualFold(item.RequestedBy, cc.Identity.User.Username) || strings.EqualFold(item.RequestedBy, cc.Identity.User.ID) {
				reasons = append(reasons, "SELF_APPROVAL_FORBIDDEN")
			}
			if !callerIsAdmin {
				reasons = append(reasons, "STAGE_NOT_ASSIGNED")
			}
			v.CannotDecideReasons = reasons
			v.CanDecide = len(reasons) == 0
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": views, "total": len(views)})
}

func (h *Handler) handleSubmitSecurityChangeRequest(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var body struct {
		OrgID         string         `json:"orgId"`
		ChangeKind    string         `json:"changeKind"`
		TargetID      string         `json:"targetId"`
		Payload       map[string]any `json:"payload"`
		DiffSummary   string         `json:"diffSummary"`
		Justification string         `json:"justification"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	just := firstNonEmpty(strings.TrimSpace(body.Justification), audit.JustificationFromHeaders(r.Header))
	req, execRes, st, code, err := h.Svc.SubmitSecurityChangeRequest(
		r.Context(), cc.Identity, orgID, body.ChangeKind, body.TargetID, body.Payload,
		body.DiffSummary, just, clientIP(r), r.UserAgent(),
	)
	if err != nil {
		writeErr(w, st, code, err.Error())
		return
	}
	writeJSON(w, st, map[string]any{
		"status":          req.Status,
		"changeRequest":   req,
		"executionResult": execRes,
	})
}

func (h *Handler) handleDecideSecurityChangeRequest(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var body struct {
		OrgID   string `json:"orgId"`
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	updated, execRes, st, code, err := h.Svc.DecideSecurityChangeRequest(
		r.Context(), cc.Identity, orgID, id, body.Approve, body.Note, clientIP(r), r.UserAgent(),
	)
	if err != nil {
		writeErr(w, st, code, err.Error())
		return
	}
	writeJSON(w, st, map[string]any{
		"changeRequest":   updated,
		"executionResult": execRes,
	})
}

func (h *Handler) handleCancelSecurityChangeRequest(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	req, err := h.Svc.securityGovStore().GetChangeRequest(r.Context(), orgID, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "CHANGE_REQUEST_NOT_FOUND", "security change request not found")
		return
	}
	if req.Status != SecStatusPending {
		writeErr(w, http.StatusConflict, "CHANGE_REQUEST_NOT_PENDING", "only PENDING requests can be cancelled")
		return
	}
	now := time.Now().UTC()
	req.Status = SecStatusCancelled
	req.DecidedBy = cc.Identity.User.Username
	req.DecidedAt = &now
	updated, err := h.Svc.securityGovStore().UpdateChangeRequest(r.Context(), *req)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "UPDATE_FAILED", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "security_change.cancelled", req.ChangeKind, req.ID, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]any{"changeRequest": updated})
}

// maybeGuardSecurityChange intercepts direct IAM admin handlers when Four-Eyes dual approval is enabled.
// Returns true if the request was handled (either 428 rejected or 202 queued for approval).
func (h *Handler) maybeGuardSecurityChange(
	w http.ResponseWriter, r *http.Request, orgID, changeKind, targetID string,
	payload map[string]any, diffSummary string,
) bool {
	cc := callerFrom(r.Context())
	just := audit.JustificationFromHeaders(r.Header)
	req, queued, st, code, err := h.Svc.GuardSecurityConfigChange(
		r.Context(), cc.Identity, orgID, changeKind, targetID, payload, diffSummary, just, clientIP(r), r.UserAgent(),
	)
	if err != nil {
		writeErr(w, st, code, err.Error())
		return true
	}
	if queued {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":          "PENDING_APPROVAL",
			"changeRequestId": req.ID,
			"changeRequest":   req,
		})
		return true
	}
	return false
}
