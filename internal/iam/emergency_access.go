package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

const (
	EmergencyStatusActive   = "ACTIVE"
	EmergencyStatusExpired  = "EXPIRED"
	EmergencyStatusRevoked  = "REVOKED"
	EmergencyStatusReviewed = "REVIEWED"

	MinEmergencyDurationMinutes = 15
	MaxEmergencyDurationMinutes = 120
	MinEmergencyJustRunes       = 12
)

// EmergencyAccessSession records one strictly time-bounded Break-Glass emergency access session.
type EmergencyAccessSession struct {
	ID                string     `json:"id"`
	OrgID             string     `json:"orgId"`
	ResponderID       string     `json:"responderId"`
	ResponderUsername string     `json:"responderUsername"`
	IncidentTicket    string     `json:"incidentTicket"`
	Justification     string     `json:"justification"`
	GrantedMarkings   []string   `json:"grantedMarkings"`
	GrantedRoles      []string   `json:"grantedRoles"`
	GrantedPurposes   []string   `json:"grantedPurposes"`
	DurationMinutes   int        `json:"durationMinutes"`
	ExpiresAt         time.Time  `json:"expiresAt"`
	RemainingSeconds  int        `json:"remainingSeconds,omitempty"`
	Status            string     `json:"status"` // ACTIVE | EXPIRED | REVOKED | REVIEWED
	RevokedBy         string     `json:"revokedBy,omitempty"`
	RevokedReason     string     `json:"revokedReason,omitempty"`
	RevokedAt         *time.Time `json:"revokedAt,omitempty"`
	ReviewerID        string     `json:"reviewerId,omitempty"`
	ReviewerUsername  string     `json:"reviewerUsername,omitempty"`
	ReviewNote        string     `json:"reviewNote,omitempty"`
	ReviewedAt        *time.Time `json:"reviewedAt,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

// EmergencyAccessAuditSummary summarizes reads and actions executed under one Break-Glass session.
type EmergencyAccessAuditSummary struct {
	AuditedReadCount   int64            `json:"auditedReadCount"`
	AuditedActionCount int64            `json:"auditedActionCount"`
	RecentReads        []map[string]any `json:"recentReads,omitempty"`
	RecentActions      []map[string]any `json:"recentActions,omitempty"`
}

// ActivateEmergencyAccessInput requests a Break-Glass emergency access session.
type ActivateEmergencyAccessInput struct {
	IncidentTicket  string   `json:"incidentTicket"`
	Justification   string   `json:"justification"`
	MFACode         string   `json:"mfaCode"`
	DurationMinutes int      `json:"durationMinutes"`
	GrantedMarkings []string `json:"grantedMarkings,omitempty"`
	GrantedRoles    []string `json:"grantedRoles,omitempty"`
	GrantedPurposes []string `json:"grantedPurposes,omitempty"`
}

// EmergencyAccessStore persists Break-Glass sessions under strict tenant isolation.
type EmergencyAccessStore interface {
	ListEmergencySessions(ctx context.Context, orgID string) ([]EmergencyAccessSession, error)
	ListActiveEmergencySessions(ctx context.Context, orgID string, now time.Time) ([]EmergencyAccessSession, error)
	GetEmergencySession(ctx context.Context, orgID, id string) (*EmergencyAccessSession, error)
	CreateEmergencySession(ctx context.Context, sess EmergencyAccessSession) (*EmergencyAccessSession, error)
	RevokeEmergencySession(ctx context.Context, orgID, id, revokedBy, reason string, at time.Time) (*EmergencyAccessSession, error)
	ReviewEmergencySession(ctx context.Context, orgID, id, reviewerID, reviewerUsername, note string, at time.Time) (*EmergencyAccessSession, error)
	ExpireDueEmergencySessions(ctx context.Context, orgID string, now time.Time) ([]EmergencyAccessSession, error)
}

// PGEmergencyAccessStore is the PostgreSQL 19 FORCE RLS store for iam.emergency_access_session.
type PGEmergencyAccessStore struct {
	Pool *pgxpool.Pool
}

func NewPGEmergencyAccessStore(pool *pgxpool.Pool) *PGEmergencyAccessStore {
	return &PGEmergencyAccessStore{Pool: pool}
}

const emergencySessionCols = `
id, org_id, responder_id, responder_username, incident_ticket, justification,
granted_markings, granted_roles, granted_purposes, duration_minutes, expires_at,
status, revoked_by, revoked_reason, revoked_at,
reviewer_id, reviewer_username, review_note, reviewed_at, created_at, updated_at`

func scanEmergencySession(row pgx.Row) (*EmergencyAccessSession, error) {
	var s EmergencyAccessSession
	if err := row.Scan(
		&s.ID, &s.OrgID, &s.ResponderID, &s.ResponderUsername, &s.IncidentTicket, &s.Justification,
		&s.GrantedMarkings, &s.GrantedRoles, &s.GrantedPurposes, &s.DurationMinutes, &s.ExpiresAt,
		&s.Status, &s.RevokedBy, &s.RevokedReason, &s.RevokedAt,
		&s.ReviewerID, &s.ReviewerUsername, &s.ReviewNote, &s.ReviewedAt, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if s.GrantedMarkings == nil {
		s.GrantedMarkings = []string{}
	}
	if s.GrantedRoles == nil {
		s.GrantedRoles = []string{}
	}
	if s.GrantedPurposes == nil {
		s.GrantedPurposes = []string{}
	}
	if s.Status == EmergencyStatusActive {
		if rem := int(time.Until(s.ExpiresAt).Seconds()); rem > 0 {
			s.RemainingSeconds = rem
		}
	}
	return &s, nil
}

func (p *PGEmergencyAccessStore) ListEmergencySessions(ctx context.Context, orgID string) ([]EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	out := []EmergencyAccessSession{}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+emergencySessionCols+`
FROM iam.emergency_access_session
WHERE org_id = $1
ORDER BY created_at DESC LIMIT 200`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanEmergencySession(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGEmergencyAccessStore) ListActiveEmergencySessions(ctx context.Context, orgID string, now time.Time) ([]EmergencyAccessSession, error) {
	out := []EmergencyAccessSession{}
	if strings.TrimSpace(orgID) == "" {
		rows, err := p.Pool.Query(ctx, `
SELECT `+emergencySessionCols+`
FROM iam.emergency_access_session
WHERE status = 'ACTIVE' AND expires_at > $1
ORDER BY created_at DESC`, now)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanEmergencySession(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, *rec)
		}
		return out, rows.Err()
	}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+emergencySessionCols+`
FROM iam.emergency_access_session
WHERE org_id = $1 AND status = 'ACTIVE' AND expires_at > $2
ORDER BY created_at DESC`, orgID, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanEmergencySession(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGEmergencyAccessStore) GetEmergencySession(ctx context.Context, orgID, id string) (*EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var out *EmergencyAccessSession
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanEmergencySession(tx.QueryRow(ctx, `
SELECT `+emergencySessionCols+`
FROM iam.emergency_access_session
WHERE org_id = $1 AND id = $2`, orgID, id))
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

func (p *PGEmergencyAccessStore) CreateEmergencySession(ctx context.Context, s EmergencyAccessSession) (*EmergencyAccessSession, error) {
	if s.OrgID == "" {
		s.OrgID = tenant.DefaultOrgID
	}
	if s.ID == "" {
		s.ID = "emg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if s.GrantedMarkings == nil {
		s.GrantedMarkings = []string{}
	}
	if s.GrantedRoles == nil {
		s.GrantedRoles = []string{}
	}
	if s.GrantedPurposes == nil {
		s.GrantedPurposes = []string{}
	}
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	var saved *EmergencyAccessSession
	err := tenant.WithTx(tenant.WithOrg(ctx, s.OrgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanEmergencySession(tx.QueryRow(ctx, `
INSERT INTO iam.emergency_access_session (
  id, org_id, responder_id, responder_username, incident_ticket, justification,
  granted_markings, granted_roles, granted_purposes, duration_minutes, expires_at,
  status, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
RETURNING `+emergencySessionCols,
			s.ID, s.OrgID, s.ResponderID, s.ResponderUsername, s.IncidentTicket, s.Justification,
			s.GrantedMarkings, s.GrantedRoles, s.GrantedPurposes, s.DurationMinutes, s.ExpiresAt,
			s.Status, s.CreatedAt, s.UpdatedAt))
		if err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, err
}

func (p *PGEmergencyAccessStore) RevokeEmergencySession(ctx context.Context, orgID, id, revokedBy, reason string, at time.Time) (*EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var saved *EmergencyAccessSession
	err := tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanEmergencySession(tx.QueryRow(ctx, `
UPDATE iam.emergency_access_session
SET status = 'REVOKED', revoked_by = $3, revoked_reason = $4, revoked_at = $5, updated_at = $5
WHERE org_id = $1 AND id = $2 AND status = 'ACTIVE'
RETURNING `+emergencySessionCols, orgID, id, revokedBy, reason, at))
		if err != nil {
			return err
		}
		saved = rec
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return saved, err
}

func (p *PGEmergencyAccessStore) ReviewEmergencySession(ctx context.Context, orgID, id, reviewerID, reviewerUsername, note string, at time.Time) (*EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var saved *EmergencyAccessSession
	err := tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanEmergencySession(tx.QueryRow(ctx, `
UPDATE iam.emergency_access_session
SET status = 'REVIEWED', reviewer_id = $3, reviewer_username = $4, review_note = $5, reviewed_at = $6, updated_at = $6
WHERE org_id = $1 AND id = $2 AND status IN ('EXPIRED', 'REVOKED')
RETURNING `+emergencySessionCols, orgID, id, reviewerID, reviewerUsername, note, at))
		if err != nil {
			return err
		}
		saved = rec
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return saved, err
}

func (p *PGEmergencyAccessStore) ExpireDueEmergencySessions(ctx context.Context, orgID string, now time.Time) ([]EmergencyAccessSession, error) {
	out := []EmergencyAccessSession{}
	run := func(q interface {
		Query(context.Context, string, ...any) (pgx.Rows, error)
	}) error {
		rows, err := q.Query(ctx, `
UPDATE iam.emergency_access_session
SET status = 'EXPIRED', updated_at = $1
WHERE status = 'ACTIVE' AND expires_at <= $1
  AND ($2 = '' OR org_id = $2)
RETURNING `+emergencySessionCols, now, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanEmergencySession(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	}
	if strings.TrimSpace(orgID) == "" {
		if err := run(p.Pool); err != nil {
			return nil, err
		}
		return out, nil
	}
	err := tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		return run(tx)
	})
	return out, err
}

// MemEmergencyAccessStore is an in-memory EmergencyAccessStore for unit tests.
type MemEmergencyAccessStore struct {
	mu   sync.RWMutex
	rows map[string]EmergencyAccessSession
}

func NewMemEmergencyAccessStore() *MemEmergencyAccessStore {
	return &MemEmergencyAccessStore{rows: map[string]EmergencyAccessSession{}}
}

func copyEmergencySession(s EmergencyAccessSession) EmergencyAccessSession {
	s.GrantedMarkings = slices.Clone(s.GrantedMarkings)
	s.GrantedRoles = slices.Clone(s.GrantedRoles)
	s.GrantedPurposes = slices.Clone(s.GrantedPurposes)
	if s.Status == EmergencyStatusActive {
		if rem := int(time.Until(s.ExpiresAt).Seconds()); rem > 0 {
			s.RemainingSeconds = rem
		} else {
			s.RemainingSeconds = 0
		}
	}
	return s
}

func (m *MemEmergencyAccessStore) ListEmergencySessions(_ context.Context, orgID string) ([]EmergencyAccessSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []EmergencyAccessSession{}
	for _, s := range m.rows {
		if orgID != "" && s.OrgID != orgID {
			continue
		}
		out = append(out, copyEmergencySession(s))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemEmergencyAccessStore) ListActiveEmergencySessions(_ context.Context, orgID string, now time.Time) ([]EmergencyAccessSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []EmergencyAccessSession{}
	for _, s := range m.rows {
		if orgID != "" && s.OrgID != orgID {
			continue
		}
		if s.Status == EmergencyStatusActive && s.ExpiresAt.After(now) {
			out = append(out, copyEmergencySession(s))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemEmergencyAccessStore) GetEmergencySession(_ context.Context, orgID, id string) (*EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.rows[id]
	if !ok || s.OrgID != orgID {
		return nil, ErrNotFound
	}
	cp := copyEmergencySession(s)
	return &cp, nil
}

func (m *MemEmergencyAccessStore) CreateEmergencySession(_ context.Context, s EmergencyAccessSession) (*EmergencyAccessSession, error) {
	if s.OrgID == "" {
		s.OrgID = tenant.DefaultOrgID
	}
	if s.ID == "" {
		s.ID = "emg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	s.UpdatedAt = now
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[s.ID] = copyEmergencySession(s)
	cp := copyEmergencySession(s)
	return &cp, nil
}

func (m *MemEmergencyAccessStore) RevokeEmergencySession(_ context.Context, orgID, id, revokedBy, reason string, at time.Time) (*EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.rows[id]
	if !ok || s.OrgID != orgID || s.Status != EmergencyStatusActive {
		return nil, ErrNotFound
	}
	s.Status = EmergencyStatusRevoked
	s.RevokedBy = revokedBy
	s.RevokedReason = reason
	s.RevokedAt = &at
	s.UpdatedAt = at
	s.RemainingSeconds = 0
	m.rows[id] = s
	cp := copyEmergencySession(s)
	return &cp, nil
}

func (m *MemEmergencyAccessStore) ReviewEmergencySession(_ context.Context, orgID, id, reviewerID, reviewerUsername, note string, at time.Time) (*EmergencyAccessSession, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.rows[id]
	if !ok || s.OrgID != orgID || (s.Status != EmergencyStatusExpired && s.Status != EmergencyStatusRevoked) {
		return nil, ErrNotFound
	}
	s.Status = EmergencyStatusReviewed
	s.ReviewerID = reviewerID
	s.ReviewerUsername = reviewerUsername
	s.ReviewNote = note
	s.ReviewedAt = &at
	s.UpdatedAt = at
	m.rows[id] = s
	cp := copyEmergencySession(s)
	return &cp, nil
}

func (m *MemEmergencyAccessStore) ExpireDueEmergencySessions(_ context.Context, orgID string, now time.Time) ([]EmergencyAccessSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var expired []EmergencyAccessSession
	for id, s := range m.rows {
		if orgID != "" && s.OrgID != orgID {
			continue
		}
		if s.Status == EmergencyStatusActive && !s.ExpiresAt.After(now) {
			s.Status = EmergencyStatusExpired
			s.UpdatedAt = now
			s.RemainingSeconds = 0
			m.rows[id] = s
			expired = append(expired, copyEmergencySession(s))
		}
	}
	return expired, nil
}

func (s *Service) emergencyStore() EmergencyAccessStore {
	if s.EmergencyAccess != nil {
		return s.EmergencyAccess
	}
	if pg, ok := s.Store.(*PGStore); ok && pg != nil && pg.Pool != nil {
		s.EmergencyAccess = NewPGEmergencyAccessStore(pg.Pool)
		return s.EmergencyAccess
	}
	s.EmergencyAccess = NewMemEmergencyAccessStore()
	return s.EmergencyAccess
}

func (s *Service) activeEmergencySessionForUser(ctx context.Context, orgID, userID, username string, now time.Time) (*EmergencyAccessSession, error) {
	sessions, err := s.emergencyStore().ListActiveEmergencySessions(ctx, orgID, now)
	if err != nil {
		return nil, err
	}
	for i := range sessions {
		if sessions[i].ResponderID == userID || strings.EqualFold(sessions[i].ResponderUsername, username) {
			cp := sessions[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *Service) isEmergencyResponder(ctx context.Context, u *User, effGroups, baselineRoles []string) bool {
	if u == nil {
		return false
	}
	if u.Attributes != nil {
		if flag, ok := u.Attributes["emergency_responder"].(bool); ok && flag {
			return true
		}
		if raw, ok := u.Attributes["emergency_responder"].(string); ok && strings.EqualFold(strings.TrimSpace(raw), "true") {
			return true
		}
	}
	for _, r := range baselineRoles {
		if strings.EqualFold(strings.TrimSpace(r), "emergency_responder") {
			return true
		}
	}
	for _, g := range effGroups {
		gl := strings.ToLower(strings.TrimSpace(g))
		if gl == "emergency_responder" || gl == "emergency_responders" {
			return true
		}
	}
	return false
}

// Emergency access domain errors.
var (
	ErrEmergencyResponderRequired     = errors.New("only pre-designated emergency_responder accounts may activate Break-Glass emergency access")
	ErrEmergencyMFAEnrollmentRequired = errors.New("MFA/TOTP must be enrolled on your account before activating Break-Glass emergency access")
	ErrEmergencyInvalidDuration       = errors.New("Break-Glass emergency durationMinutes must be between 15 and 120")
	ErrEmergencySessionAlreadyActive  = errors.New("an active Break-Glass emergency session already exists; revoke it instead of extending")
	ErrEmergencySessionStillActive    = errors.New("active Break-Glass sessions must expire or be revoked before post-incident review")
	ErrEmergencyAlreadyReviewed       = errors.New("Break-Glass session has already completed post-incident review")
	ErrEmergencyTicketRequired        = errors.New("incidentTicket is required for Break-Glass emergency access")
	ErrEmergencyScopeRequired         = errors.New("at least one of grantedMarkings, grantedRoles, or grantedPurposes is required")
	ErrEmergencyJustificationShort    = errors.New("Break-Glass justification must be at least 12 characters")
)

// ActivateEmergencyAccess verifies responder eligibility, MFA/TOTP, ticket, >=12-rune justification,
// and hard 15..120m cap, activates the Break-Glass session, syncs OpenFGA/RuntimePolicy, and immediately
// dispatches high-priority SIEM + multi-channel alerts + Prometheus metric.
func (s *Service) ActivateEmergencyAccess(ctx context.Context, responderID string, in ActivateEmergencyAccessInput, ip, ua string) (*EmergencyAccessSession, error) {
	u, err := s.Store.GetUser(ctx, responderID)
	if err != nil {
		return nil, ErrNotFound
	}
	if u.Status != UserStatusActive {
		return nil, ErrAccountDisabled
	}
	orgID := u.OrgID
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}

	// Expire any past-due Break-Glass sessions first.
	now := time.Now().UTC()
	_, _ = s.emergencyStore().ExpireDueEmergencySessions(ctx, orgID, now)

	// Evaluate baseline groups & roles (without emergency elevation) to verify pre-designated emergency_responder status.
	res, err := s.ResolveIdentity(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	baseRoles := []string{}
	if rs, rerr := s.Store.ListRolesForUser(ctx, u.ID, res.EffectiveGroupIDs); rerr == nil {
		for _, r := range rs {
			baseRoles = append(baseRoles, r.Name)
		}
	}
	if !s.isEmergencyResponder(ctx, u, res.EffectiveGroups, baseRoles) {
		s.audit(ctx, orgID, u.Username, "emergency_access.denied", "emergency_access", u.ID, "DENIED", ip, ua, map[string]any{"reason": "not_emergency_responder"})
		return nil, ErrEmergencyResponderRequired
	}

	// Mandatory MFA/TOTP verification.
	if !u.MFAEnabled || len(u.MFASecretEnc) == 0 {
		s.audit(ctx, orgID, u.Username, "emergency_access.denied", "emergency_access", u.ID, "DENIED", ip, ua, map[string]any{"reason": "mfa_not_enrolled"})
		return nil, ErrEmergencyMFAEnrollmentRequired
	}
	if strings.TrimSpace(in.MFACode) == "" {
		return nil, ErrInvalidMFA
	}
	if !s.verifySecondFactor(u, in.MFACode) {
		metrics.CountIAMMFAVerification(false)
		s.audit(ctx, orgID, u.Username, "emergency_access.denied", "emergency_access", u.ID, "DENIED", ip, ua, map[string]any{"reason": "invalid_mfa"})
		return nil, ErrInvalidMFA
	}
	_ = s.Store.UpsertUser(ctx, u)
	metrics.CountIAMMFAVerification(true)

	ticket := strings.TrimSpace(in.IncidentTicket)
	if ticket == "" {
		return nil, ErrEmergencyTicketRequired
	}
	just := strings.TrimSpace(in.Justification)
	if len([]rune(just)) < MinEmergencyJustRunes {
		return nil, ErrEmergencyJustificationShort
	}
	if in.DurationMinutes < MinEmergencyDurationMinutes || in.DurationMinutes > MaxEmergencyDurationMinutes {
		return nil, ErrEmergencyInvalidDuration
	}

	// Prevent cap-bypass via overlapping/chained Break-Glass activation.
	if existing, _ := s.activeEmergencySessionForUser(ctx, orgID, u.ID, u.Username, now); existing != nil {
		return nil, ErrEmergencySessionAlreadyActive
	}

	markings := authz.NormalizeMarkings(in.GrantedMarkings)
	if markings == nil {
		markings = []string{}
	}
	roles := []string{}
	for _, r := range in.GrantedRoles {
		if t := strings.TrimSpace(r); t != "" && !slices.Contains(roles, t) {
			roles = append(roles, t)
		}
	}
	sort.Strings(roles)
	purposes := []string{}
	for _, p := range in.GrantedPurposes {
		if t := strings.TrimSpace(p); t != "" && !slices.Contains(purposes, t) {
			purposes = append(purposes, t)
		}
	}
	sort.Strings(purposes)
	if len(markings) == 0 && len(roles) == 0 && len(purposes) == 0 {
		return nil, ErrEmergencyScopeRequired
	}
	// Ensure requested purposes exist and are ACTIVE in the organization.
	for _, pcode := range purposes {
		ap, perr := s.purposeStore().GetAccessPurpose(ctx, orgID, pcode)
		if perr != nil || !strings.EqualFold(ap.Status, "ACTIVE") {
			return nil, fmt.Errorf("purpose %q is not an ACTIVE compliance purpose in organization %q", pcode, orgID)
		}
	}

	expiresAt := now.Add(time.Duration(in.DurationMinutes) * time.Minute)
	created, err := s.emergencyStore().CreateEmergencySession(ctx, EmergencyAccessSession{
		OrgID:             orgID,
		ResponderID:       u.ID,
		ResponderUsername: u.Username,
		IncidentTicket:    ticket,
		Justification:     just,
		GrantedMarkings:   markings,
		GrantedRoles:      roles,
		GrantedPurposes:   purposes,
		DurationMinutes:   in.DurationMinutes,
		ExpiresAt:         expiresAt,
		Status:            EmergencyStatusActive,
		CreatedAt:         now,
		UpdatedAt:         now,
	})
	if err != nil {
		return nil, err
	}

	// Immediately synchronize OpenFGA tuples & RuntimePolicy across microservices.
	s.updateOpenFGA(ctx)
	s.notifyIAM(ctx, "emergency_access_activated:"+created.ID)

	// Record highest-priority immutable audit event and immediately drain SIEM sinks.
	s.audit(ctx, orgID, u.Username, "emergency_access.activated", "emergency_access_session", created.ID, "SUCCESS", ip, ua, map[string]any{
		"severity":        "CRITICAL",
		"priority":        "EMERGENCY",
		"incidentTicket":  created.IncidentTicket,
		"justification":   created.Justification,
		"durationMinutes": created.DurationMinutes,
		"expiresAt":       created.ExpiresAt.Format(time.RFC3339),
		"grantedMarkings": created.GrantedMarkings,
		"grantedRoles":    created.GrantedRoles,
		"grantedPurposes": created.GrantedPurposes,
		"cipherBypass":    false,
	})
	if s.SIEM != nil {
		_, _ = s.SIEM.DrainOrgOnce(tenant.WithOrg(ctx, orgID), orgID)
	}
	if s.Notify != nil {
		_, _ = s.Notify.Emit(tenant.WithOrg(ctx, orgID), notify.Event{
			Category:        notify.CategoryActionApproval,
			Severity:        notify.SeverityUrgent,
			Title:           fmt.Sprintf("[CRITICAL] Break-Glass 紧急破窗已激活：%s (%s)", u.Username, created.IncidentTicket),
			Body:            fmt.Sprintf("响应员 %s 激活了 %d 分钟紧急破窗会话（单号 %s），授权角色=%v、标签=%v、事由=%v。理由：%s。到期/熔断后须由另一名安全管理员完成事后复盘签字。", u.Username, created.DurationMinutes, created.IncidentTicket, created.GrantedRoles, created.GrantedMarkings, created.GrantedPurposes, created.Justification),
			DeepLink:        fmt.Sprintf("?page=compliance-governance&tab=purpose-breakglass&emergencyId=%s", created.ID),
			ResourceKind:    "EmergencyAccessSession",
			ResourceID:      created.ID,
			RequesterID:     u.Username,
			RecipientGroups: []string{"sys_admin", "platform_admin", "org_admin", "auditors"},
			DedupeKey:       "emergency-access-activated:" + created.ID,
		})
	}
	metrics.CountEmergencyAccessActivated(orgID)
	return created, nil
}

// RevokeEmergencyAccess immediately terminates an ACTIVE Break-Glass session (kill switch).
func (s *Service) RevokeEmergencyAccess(ctx context.Context, orgID, id, actor, reason, ip, ua string) (*EmergencyAccessSession, error) {
	now := time.Now().UTC()
	_, _ = s.emergencyStore().ExpireDueEmergencySessions(ctx, orgID, now)
	cur, err := s.emergencyStore().GetEmergencySession(ctx, orgID, id)
	if err != nil {
		return nil, err
	}
	if cur.Status != EmergencyStatusActive {
		return cur, nil
	}
	revoked, err := s.emergencyStore().RevokeEmergencySession(ctx, orgID, id, actor, strings.TrimSpace(reason), now)
	if err != nil {
		return nil, err
	}
	s.updateOpenFGA(ctx)
	s.notifyIAM(ctx, "emergency_access_revoked:"+id)
	s.audit(ctx, orgID, actor, "emergency_access.revoked", "emergency_access_session", id, "SUCCESS", ip, ua, map[string]any{
		"responder":      revoked.ResponderUsername,
		"incidentTicket": revoked.IncidentTicket,
		"reason":         revoked.RevokedReason,
	})
	if s.SIEM != nil {
		_, _ = s.SIEM.DrainOrgOnce(tenant.WithOrg(ctx, orgID), orgID)
	}
	return revoked, nil
}

// ReviewEmergencyAccess records mandatory post-incident security sign-off by a DIFFERENT security administrator.
func (s *Service) ReviewEmergencyAccess(ctx context.Context, orgID, id string, reviewer *ResolvedIdentity, note, ip, ua string) (*EmergencyAccessSession, error) {
	now := time.Now().UTC()
	_, _ = s.emergencyStore().ExpireDueEmergencySessions(ctx, orgID, now)
	cur, err := s.emergencyStore().GetEmergencySession(ctx, orgID, id)
	if err != nil {
		return nil, err
	}
	if cur.Status == EmergencyStatusActive {
		return nil, ErrEmergencySessionStillActive
	}
	if cur.Status == EmergencyStatusReviewed {
		return nil, ErrEmergencyAlreadyReviewed
	}
	if reviewer == nil || reviewer.User == nil {
		return nil, ErrNotFound
	}
	if cur.ResponderID == reviewer.User.ID || strings.EqualFold(cur.ResponderUsername, reviewer.User.Username) {
		s.audit(ctx, orgID, reviewer.User.Username, "emergency_access.review_denied", "emergency_access_session", id, "DENIED", ip, ua, map[string]any{"reason": "self_review_forbidden"})
		return nil, errSelfReviewForbidden
	}
	trimmed := strings.TrimSpace(note)
	if len([]rune(trimmed)) < MinEmergencyJustRunes {
		return nil, ErrEmergencyJustificationShort
	}
	reviewed, err := s.emergencyStore().ReviewEmergencySession(ctx, orgID, id, reviewer.User.ID, reviewer.User.Username, trimmed, now)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, orgID, reviewer.User.Username, "emergency_access.reviewed", "emergency_access_session", id, "SUCCESS", ip, ua, map[string]any{
		"responder":      reviewed.ResponderUsername,
		"incidentTicket": reviewed.IncidentTicket,
		"reviewNote":     reviewed.ReviewNote,
	})
	return reviewed, nil
}

// EmergencySessionAuditSummary loads read_log and action_run counts + recent entries stamped with emergency_session_id.
func (s *Service) EmergencySessionAuditSummary(ctx context.Context, orgID, sessionID string) EmergencyAccessAuditSummary {
	out := EmergencyAccessAuditSummary{RecentReads: []map[string]any{}, RecentActions: []map[string]any{}}
	pg, ok := s.Store.(*PGStore)
	if !ok || pg == nil || pg.Pool == nil {
		return out
	}
	_ = tenant.WithReadTx(tenant.WithOrg(ctx, orgID), pg.Pool, func(tx pgx.Tx) error {
		_ = tx.QueryRow(ctx, `SELECT count(*) FROM audit.read_log WHERE org_id = $1 AND emergency_session_id = $2`, orgID, sessionID).Scan(&out.AuditedReadCount)
		_ = tx.QueryRow(ctx, `SELECT count(*) FROM edits.action_run WHERE org_id = $1 AND emergency_session_id = $2`, orgID, sessionID).Scan(&out.AuditedActionCount)
		if rrows, err := tx.Query(ctx, `
SELECT id, ontology, channel, operation, object_type, object_pk, purpose_id, outcome, recorded_at
FROM audit.read_log
WHERE org_id = $1 AND emergency_session_id = $2
ORDER BY recorded_at DESC LIMIT 20`, orgID, sessionID); err == nil {
			defer rrows.Close()
			for rrows.Next() {
				var id, ont, ch, op, ot, pk, outcome string
				var purpose *string
				var ts time.Time
				if rrows.Scan(&id, &ont, &ch, &op, &ot, &pk, &purpose, &outcome, &ts) == nil {
					item := map[string]any{
						"id": id, "ontology": ont, "channel": ch, "operation": op,
						"objectType": ot, "objectPk": pk, "outcome": outcome, "recordedAt": ts,
					}
					if purpose != nil {
						item["purposeId"] = *purpose
					}
					out.RecentReads = append(out.RecentReads, item)
				}
			}
		}
		if arows, err := tx.Query(ctx, `
SELECT action_rid, ontology, action_type, status, purpose_id, created_at
FROM edits.action_run
WHERE org_id = $1 AND emergency_session_id = $2
ORDER BY created_at DESC LIMIT 20`, orgID, sessionID); err == nil {
			defer arows.Close()
			for arows.Next() {
				var rid, ont, at, status string
				var purpose *string
				var ts time.Time
				if arows.Scan(&rid, &ont, &at, &status, &purpose, &ts) == nil {
					item := map[string]any{
						"actionRid": rid, "ontology": ont, "actionType": at,
						"status": status, "createdAt": ts,
					}
					if purpose != nil {
						item["purposeId"] = *purpose
					}
					out.RecentActions = append(out.RecentActions, item)
				}
			}
		}
		return nil
	})
	return out
}

// ---------- HTTP Handlers for Break-Glass Emergency Access ----------

func (h *Handler) handleListEmergencySessions(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	now := time.Now().UTC()
	_, _ = h.Svc.emergencyStore().ExpireDueEmergencySessions(r.Context(), orgID, now)
	list, err := h.Svc.emergencyStore().ListEmergencySessions(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "EMERGENCY_LIST_ERROR", err.Error())
		return
	}
	isAdmin := h.Svc.IsPlatformAdmin(r.Context(), cc.Identity)
	if !isAdmin {
		filtered := make([]EmergencyAccessSession, 0, len(list))
		for _, s := range list {
			if s.ResponderID == cc.Identity.User.ID || strings.EqualFold(s.ResponderUsername, cc.Identity.User.Username) {
				filtered = append(filtered, s)
			}
		}
		list = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (h *Handler) handleGetEmergencySession(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	_, _ = h.Svc.emergencyStore().ExpireDueEmergencySessions(r.Context(), orgID, time.Now().UTC())
	sess, err := h.Svc.emergencyStore().GetEmergencySession(r.Context(), orgID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "EMERGENCY_SESSION_NOT_FOUND", "emergency access session not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "EMERGENCY_GET_ERROR", err.Error())
		return
	}
	isAdmin := h.Svc.IsPlatformAdmin(r.Context(), cc.Identity)
	if !isAdmin && sess.ResponderID != cc.Identity.User.ID && !strings.EqualFold(sess.ResponderUsername, cc.Identity.User.Username) {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "only administrators or the responder may inspect this emergency session")
		return
	}
	auditSummary := h.Svc.EmergencySessionAuditSummary(r.Context(), orgID, sess.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"session": sess,
		"audit":   auditSummary,
	})
}

func (h *Handler) handleActivateEmergencyAccess(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req ActivateEmergencyAccessInput
	if err := dec.Decode(&req); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "cipher") {
			writeErr(w, http.StatusForbidden, "CIPHER_BYPASS_FORBIDDEN", "Break-Glass emergency access cannot grant or bypass Cipher encryption/decryption licenses")
			return
		}
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	sess, err := h.Svc.ActivateEmergencyAccess(r.Context(), cc.Identity.User.ID, req, clientIP(r), r.UserAgent())
	if err != nil {
		switch {
		case errors.Is(err, ErrEmergencyResponderRequired):
			writeErr(w, http.StatusForbidden, "EMERGENCY_RESPONDER_REQUIRED", err.Error())
		case errors.Is(err, ErrEmergencyMFAEnrollmentRequired):
			writeErr(w, http.StatusForbidden, "MFA_ENROLLMENT_REQUIRED", err.Error())
		case errors.Is(err, ErrInvalidMFA):
			writeErr(w, http.StatusUnauthorized, "INVALID_MFA_CODE", "6-digit TOTP MFA verification failed")
		case errors.Is(err, ErrEmergencyJustificationShort):
			writeErr(w, http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED", err.Error())
		case errors.Is(err, ErrEmergencyInvalidDuration):
			writeErr(w, http.StatusUnprocessableEntity, "INVALID_EMERGENCY_DURATION", err.Error())
		case errors.Is(err, ErrEmergencySessionAlreadyActive):
			writeErr(w, http.StatusConflict, "EMERGENCY_SESSION_ALREADY_ACTIVE", err.Error())
		case errors.Is(err, ErrEmergencyTicketRequired), errors.Is(err, ErrEmergencyScopeRequired):
			writeErr(w, http.StatusBadRequest, "INVALID_EMERGENCY_REQUEST", err.Error())
		default:
			writeErr(w, http.StatusBadRequest, "EMERGENCY_ACTIVATE_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"session": sess})
}

func (h *Handler) handleRevokeEmergencyAccess(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	cur, err := h.Svc.emergencyStore().GetEmergencySession(r.Context(), orgID, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "EMERGENCY_SESSION_NOT_FOUND", "emergency access session not found")
		return
	}
	isAdmin := h.Svc.IsPlatformAdmin(r.Context(), cc.Identity)
	if !isAdmin && cur.ResponderID != cc.Identity.User.ID && !strings.EqualFold(cur.ResponderUsername, cc.Identity.User.Username) {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "only an administrator or the emergency responder may revoke this session")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = decodeJSON(r, &body)
	revoked, err := h.Svc.RevokeEmergencyAccess(r.Context(), orgID, id, cc.Identity.User.Username, body.Reason, clientIP(r), r.UserAgent())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "EMERGENCY_REVOKE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": revoked})
}

func (h *Handler) handleReviewEmergencyAccess(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var body struct {
		ReviewNote string `json:"reviewNote"`
		Note       string `json:"note"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	note := firstNonEmpty(strings.TrimSpace(body.ReviewNote), strings.TrimSpace(body.Note))
	reviewed, err := h.Svc.ReviewEmergencyAccess(r.Context(), orgID, id, cc.Identity, note, clientIP(r), r.UserAgent())
	if err != nil {
		switch {
		case errors.Is(err, errSelfReviewForbidden):
			writeErr(w, http.StatusForbidden, "SELF_REVIEW_FORBIDDEN", "another security administrator must review and sign off your Break-Glass emergency session")
		case errors.Is(err, ErrEmergencySessionStillActive):
			writeErr(w, http.StatusConflict, "EMERGENCY_SESSION_STILL_ACTIVE", err.Error())
		case errors.Is(err, ErrEmergencyAlreadyReviewed):
			writeErr(w, http.StatusConflict, "EMERGENCY_SESSION_ALREADY_REVIEWED", err.Error())
		case errors.Is(err, ErrEmergencyJustificationShort):
			writeErr(w, http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED", "post-incident reviewNote must be at least 12 characters")
		case errors.Is(err, ErrNotFound):
			writeErr(w, http.StatusNotFound, "EMERGENCY_SESSION_NOT_FOUND", "emergency access session not found")
		default:
			writeErr(w, http.StatusBadRequest, "EMERGENCY_REVIEW_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": reviewed})
}
