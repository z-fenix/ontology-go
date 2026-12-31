package iam

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// AccessPurpose defines one tenant-scoped PBAC compliance purpose (iam.access_purpose).
type AccessPurpose struct {
	OrgID             string    `json:"orgId"`
	Code              string    `json:"code"`
	DisplayName       string    `json:"displayName"`
	Description       string    `json:"description,omitempty"`
	AllowedOntologies []string  `json:"allowedOntologies"`
	AllowedMarkings   []string  `json:"allowedMarkings"`
	Status            string    `json:"status"` // ACTIVE | DISABLED
	CreatedBy         string    `json:"createdBy,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

// PurposeGrant binds a user or group to a compliance purpose with optional expiration and approval reference.
type PurposeGrant struct {
	ID          string     `json:"id"`
	OrgID       string     `json:"orgId"`
	PurposeCode string     `json:"purposeCode"`
	SubjectType string     `json:"subjectType"` // user | group
	SubjectID   string     `json:"subjectId"`
	SubjectName string     `json:"subjectName,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	ApprovalRef string     `json:"approvalRef,omitempty"`
	GrantedBy   string     `json:"grantedBy,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// PurposeStore persists PBAC access purposes and time-bounded purpose grants under strict tenant isolation.
type PurposeStore interface {
	ListAccessPurposes(ctx context.Context, orgID string) ([]AccessPurpose, error)
	GetAccessPurpose(ctx context.Context, orgID, code string) (*AccessPurpose, error)
	UpsertAccessPurpose(ctx context.Context, p AccessPurpose) (*AccessPurpose, error)
	DeleteAccessPurpose(ctx context.Context, orgID, code string) error
	ListPurposeGrants(ctx context.Context, orgID, purposeCode, subjectID string) ([]PurposeGrant, error)
	GetPurposeGrant(ctx context.Context, orgID, id string) (*PurposeGrant, error)
	UpsertPurposeGrant(ctx context.Context, g PurposeGrant) (*PurposeGrant, error)
	DeletePurposeGrant(ctx context.Context, orgID, id string) error
}

// PGPurposeStore is the PostgreSQL 19 strict-RLS implementation of PurposeStore.
type PGPurposeStore struct {
	Pool *pgxpool.Pool
}

func NewPGPurposeStore(pool *pgxpool.Pool) *PGPurposeStore {
	return &PGPurposeStore{Pool: pool}
}

func scanAccessPurpose(row pgx.Row) (*AccessPurpose, error) {
	var p AccessPurpose
	if err := row.Scan(
		&p.OrgID, &p.Code, &p.DisplayName, &p.Description,
		&p.AllowedOntologies, &p.AllowedMarkings, &p.Status,
		&p.CreatedBy, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if p.AllowedOntologies == nil {
		p.AllowedOntologies = []string{}
	}
	if p.AllowedMarkings == nil {
		p.AllowedMarkings = []string{}
	}
	return &p, nil
}

func scanPurposeGrant(row pgx.Row) (*PurposeGrant, error) {
	var g PurposeGrant
	if err := row.Scan(
		&g.ID, &g.OrgID, &g.PurposeCode, &g.SubjectType, &g.SubjectID,
		&g.ExpiresAt, &g.ApprovalRef, &g.GrantedBy, &g.CreatedAt, &g.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &g, nil
}

func (p *PGPurposeStore) ListAccessPurposes(ctx context.Context, orgID string) ([]AccessPurpose, error) {
	out := []AccessPurpose{}
	if strings.TrimSpace(orgID) == "" {
		// Global snapshot read (used by RuntimePolicy across organizations under DB owner role).
		rows, err := p.Pool.Query(ctx, `
SELECT org_id, code, display_name, description, allowed_ontologies, allowed_markings, status, created_by, created_at, updated_at
FROM iam.access_purpose
ORDER BY org_id, code`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanAccessPurpose(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, *rec)
		}
		return out, rows.Err()
	}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT org_id, code, display_name, description, allowed_ontologies, allowed_markings, status, created_by, created_at, updated_at
FROM iam.access_purpose
WHERE org_id = $1
ORDER BY code`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanAccessPurpose(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGPurposeStore) GetAccessPurpose(ctx context.Context, orgID, code string) (*AccessPurpose, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var out *AccessPurpose
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanAccessPurpose(tx.QueryRow(ctx, `
SELECT org_id, code, display_name, description, allowed_ontologies, allowed_markings, status, created_by, created_at, updated_at
FROM iam.access_purpose
WHERE org_id = $1 AND code = $2`, orgID, code))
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

func (p *PGPurposeStore) UpsertAccessPurpose(ctx context.Context, ap AccessPurpose) (*AccessPurpose, error) {
	if ap.OrgID == "" {
		ap.OrgID = tenant.DefaultOrgID
	}
	if ap.AllowedOntologies == nil {
		ap.AllowedOntologies = []string{}
	}
	if ap.AllowedMarkings == nil {
		ap.AllowedMarkings = []string{}
	}
	if ap.Status == "" {
		ap.Status = "ACTIVE"
	}
	now := time.Now().UTC()
	if ap.CreatedAt.IsZero() {
		ap.CreatedAt = now
	}
	ap.UpdatedAt = now
	var saved *AccessPurpose
	err := tenant.WithTx(tenant.WithOrg(ctx, ap.OrgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanAccessPurpose(tx.QueryRow(ctx, `
INSERT INTO iam.access_purpose (
  org_id, code, display_name, description, allowed_ontologies, allowed_markings, status, created_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
ON CONFLICT (org_id, code) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  allowed_ontologies = EXCLUDED.allowed_ontologies,
  allowed_markings = EXCLUDED.allowed_markings,
  status = EXCLUDED.status,
  updated_at = EXCLUDED.updated_at
RETURNING org_id, code, display_name, description, allowed_ontologies, allowed_markings, status, created_by, created_at, updated_at`,
			ap.OrgID, ap.Code, ap.DisplayName, ap.Description,
			ap.AllowedOntologies, ap.AllowedMarkings, ap.Status,
			ap.CreatedBy, ap.CreatedAt, ap.UpdatedAt))
		if err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, err
}

func (p *PGPurposeStore) DeleteAccessPurpose(ctx context.Context, orgID, code string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.access_purpose WHERE org_id = $1 AND code = $2`, orgID, code)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (p *PGPurposeStore) ListPurposeGrants(ctx context.Context, orgID, purposeCode, subjectID string) ([]PurposeGrant, error) {
	out := []PurposeGrant{}
	if strings.TrimSpace(orgID) == "" {
		rows, err := p.Pool.Query(ctx, `
SELECT id, org_id, purpose_code, subject_type, subject_id, expires_at, approval_ref, granted_by, created_at, updated_at
FROM iam.purpose_grant
WHERE ($1 = '' OR purpose_code = $1)
  AND ($2 = '' OR subject_id = $2)
ORDER BY org_id, purpose_code, subject_type, subject_id`, strings.TrimSpace(purposeCode), strings.TrimSpace(subjectID))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanPurposeGrant(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, *rec)
		}
		return out, rows.Err()
	}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, purpose_code, subject_type, subject_id, expires_at, approval_ref, granted_by, created_at, updated_at
FROM iam.purpose_grant
WHERE org_id = $1
  AND ($2 = '' OR purpose_code = $2)
  AND ($3 = '' OR subject_id = $3)
ORDER BY purpose_code, subject_type, subject_id`, orgID, strings.TrimSpace(purposeCode), strings.TrimSpace(subjectID))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanPurposeGrant(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGPurposeStore) GetPurposeGrant(ctx context.Context, orgID, id string) (*PurposeGrant, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var out *PurposeGrant
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanPurposeGrant(tx.QueryRow(ctx, `
SELECT id, org_id, purpose_code, subject_type, subject_id, expires_at, approval_ref, granted_by, created_at, updated_at
FROM iam.purpose_grant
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

func (p *PGPurposeStore) UpsertPurposeGrant(ctx context.Context, g PurposeGrant) (*PurposeGrant, error) {
	if g.OrgID == "" {
		g.OrgID = tenant.DefaultOrgID
	}
	if g.ID == "" {
		g.ID = "pgr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	now := time.Now().UTC()
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	g.UpdatedAt = now
	var saved *PurposeGrant
	err := tenant.WithTx(tenant.WithOrg(ctx, g.OrgID), p.Pool, func(tx pgx.Tx) error {
		rec, err := scanPurposeGrant(tx.QueryRow(ctx, `
INSERT INTO iam.purpose_grant (
  id, org_id, purpose_code, subject_type, subject_id, expires_at, approval_ref, granted_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
ON CONFLICT (org_id, purpose_code, subject_type, subject_id) DO UPDATE SET
  expires_at = EXCLUDED.expires_at,
  approval_ref = EXCLUDED.approval_ref,
  granted_by = EXCLUDED.granted_by,
  updated_at = EXCLUDED.updated_at
RETURNING id, org_id, purpose_code, subject_type, subject_id, expires_at, approval_ref, granted_by, created_at, updated_at`,
			g.ID, g.OrgID, g.PurposeCode, g.SubjectType, g.SubjectID,
			g.ExpiresAt, g.ApprovalRef, g.GrantedBy, g.CreatedAt, g.UpdatedAt))
		if err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, err
}

func (p *PGPurposeStore) DeletePurposeGrant(ctx context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.purpose_grant WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// MemPurposeStore is an in-memory PurposeStore for unit tests.
type MemPurposeStore struct {
	mu       sync.RWMutex
	purposes map[string]AccessPurpose // orgID + "\x00" + code
	grants   map[string]PurposeGrant  // id
}

func NewMemPurposeStore() *MemPurposeStore {
	return &MemPurposeStore{
		purposes: map[string]AccessPurpose{},
		grants:   map[string]PurposeGrant{},
	}
}

func memPurposeKey(orgID, code string) string {
	return orgID + "\x00" + code
}

func (m *MemPurposeStore) ListAccessPurposes(_ context.Context, orgID string) ([]AccessPurpose, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []AccessPurpose{}
	for _, p := range m.purposes {
		if orgID != "" && p.OrgID != orgID {
			continue
		}
		cp := p
		cp.AllowedOntologies = slices.Clone(p.AllowedOntologies)
		cp.AllowedMarkings = slices.Clone(p.AllowedMarkings)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OrgID != out[j].OrgID {
			return out[i].OrgID < out[j].OrgID
		}
		return out[i].Code < out[j].Code
	})
	return out, nil
}

func (m *MemPurposeStore) GetAccessPurpose(_ context.Context, orgID, code string) (*AccessPurpose, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.purposes[memPurposeKey(orgID, code)]
	if !ok {
		return nil, ErrNotFound
	}
	cp := p
	cp.AllowedOntologies = slices.Clone(p.AllowedOntologies)
	cp.AllowedMarkings = slices.Clone(p.AllowedMarkings)
	return &cp, nil
}

func (m *MemPurposeStore) UpsertAccessPurpose(_ context.Context, ap AccessPurpose) (*AccessPurpose, error) {
	if ap.OrgID == "" {
		ap.OrgID = tenant.DefaultOrgID
	}
	if ap.Status == "" {
		ap.Status = "ACTIVE"
	}
	if ap.AllowedOntologies == nil {
		ap.AllowedOntologies = []string{}
	}
	if ap.AllowedMarkings == nil {
		ap.AllowedMarkings = []string{}
	}
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	key := memPurposeKey(ap.OrgID, ap.Code)
	if prev, ok := m.purposes[key]; ok {
		ap.CreatedAt = prev.CreatedAt
		if ap.CreatedBy == "" {
			ap.CreatedBy = prev.CreatedBy
		}
	} else {
		ap.CreatedAt = now
	}
	ap.UpdatedAt = now
	ap.AllowedOntologies = slices.Clone(ap.AllowedOntologies)
	ap.AllowedMarkings = slices.Clone(ap.AllowedMarkings)
	m.purposes[key] = ap
	cp := ap
	return &cp, nil
}

func (m *MemPurposeStore) DeleteAccessPurpose(_ context.Context, orgID, code string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := memPurposeKey(orgID, code)
	if _, ok := m.purposes[key]; !ok {
		return ErrNotFound
	}
	delete(m.purposes, key)
	for id, g := range m.grants {
		if g.OrgID == orgID && g.PurposeCode == code {
			delete(m.grants, id)
		}
	}
	return nil
}

func (m *MemPurposeStore) ListPurposeGrants(_ context.Context, orgID, purposeCode, subjectID string) ([]PurposeGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []PurposeGrant{}
	for _, g := range m.grants {
		if orgID != "" && g.OrgID != orgID {
			continue
		}
		if purposeCode != "" && g.PurposeCode != purposeCode {
			continue
		}
		if subjectID != "" && g.SubjectID != subjectID {
			continue
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OrgID != out[j].OrgID {
			return out[i].OrgID < out[j].OrgID
		}
		if out[i].PurposeCode != out[j].PurposeCode {
			return out[i].PurposeCode < out[j].PurposeCode
		}
		return out[i].SubjectID < out[j].SubjectID
	})
	return out, nil
}

func (m *MemPurposeStore) GetPurposeGrant(_ context.Context, orgID, id string) (*PurposeGrant, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	g, ok := m.grants[id]
	if !ok || g.OrgID != orgID {
		return nil, ErrNotFound
	}
	cp := g
	return &cp, nil
}

func (m *MemPurposeStore) UpsertPurposeGrant(_ context.Context, g PurposeGrant) (*PurposeGrant, error) {
	if g.OrgID == "" {
		g.OrgID = tenant.DefaultOrgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.purposes[memPurposeKey(g.OrgID, g.PurposeCode)]; !ok {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	for id, existing := range m.grants {
		if existing.OrgID == g.OrgID && existing.PurposeCode == g.PurposeCode &&
			existing.SubjectType == g.SubjectType && existing.SubjectID == g.SubjectID {
			g.ID = id
			g.CreatedAt = existing.CreatedAt
			break
		}
	}
	if g.ID == "" {
		g.ID = "pgr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	g.UpdatedAt = now
	m.grants[g.ID] = g
	cp := g
	return &cp, nil
}

func (m *MemPurposeStore) DeletePurposeGrant(_ context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok || g.OrgID != orgID {
		return ErrNotFound
	}
	delete(m.grants, id)
	return nil
}

func (s *Service) purposeStore() PurposeStore {
	if s.Purposes != nil {
		return s.Purposes
	}
	if pg, ok := s.Store.(*PGStore); ok && pg != nil && pg.Pool != nil {
		s.Purposes = NewPGPurposeStore(pg.Pool)
		return s.Purposes
	}
	s.Purposes = NewMemPurposeStore()
	return s.Purposes
}

// EffectivePurposesForUser returns active, unexpired compliance purpose codes granted to u (directly or via groups)
// unioned with any active Break-Glass emergency session purposes.
func (s *Service) EffectivePurposesForUser(ctx context.Context, orgID, userID, username string, groupIDs, groupNames []string) []string {
	now := time.Now().UTC()
	purposes, err := s.purposeStore().ListAccessPurposes(ctx, orgID)
	if err != nil {
		return nil
	}
	activeCatalog := make(map[string]bool, len(purposes))
	for _, p := range purposes {
		if strings.EqualFold(p.Status, "ACTIVE") {
			activeCatalog[p.Code] = true
		}
	}
	grants, err := s.purposeStore().ListPurposeGrants(ctx, orgID, "", "")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, g := range grants {
		if !activeCatalog[g.PurposeCode] {
			continue
		}
		if g.ExpiresAt != nil && !g.ExpiresAt.After(now) {
			continue
		}
		switch g.SubjectType {
		case "user":
			if g.SubjectID == userID || strings.EqualFold(g.SubjectID, username) {
				seen[g.PurposeCode] = true
			}
		case "group":
			if slices.Contains(groupIDs, g.SubjectID) || slices.Contains(groupNames, g.SubjectID) {
				seen[g.PurposeCode] = true
			}
		}
	}
	if sess, err := s.activeEmergencySessionForUser(ctx, orgID, userID, username, now); err == nil && sess != nil {
		for _, code := range sess.GrantedPurposes {
			if activeCatalog[code] {
				seen[code] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for code := range seen {
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// ---------- HTTP Handlers for PBAC Purposes & Grants ----------

func (h *Handler) handleListAccessPurposes(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	items, err := h.Svc.purposeStore().ListAccessPurposes(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PURPOSE_LIST_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purposes": items})
}

func (h *Handler) handleGetMyAccessPurposes(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := cc.Identity.User.OrgID
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	now := time.Now().UTC()
	all, err := h.Svc.purposeStore().ListAccessPurposes(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PURPOSE_LIST_ERROR", err.Error())
		return
	}
	byCode := make(map[string]AccessPurpose, len(all))
	for _, p := range all {
		byCode[p.Code] = p
	}
	codes := h.Svc.EffectivePurposesForUser(
		r.Context(), orgID, cc.Identity.User.ID, cc.Identity.User.Username,
		cc.Identity.EffectiveGroupIDs, cc.Identity.EffectiveGroups,
	)
	granted := make([]AccessPurpose, 0, len(codes))
	for _, c := range codes {
		if p, ok := byCode[c]; ok {
			granted = append(granted, p)
		}
	}
	emg, _ := h.Svc.activeEmergencySessionForUser(r.Context(), orgID, cc.Identity.User.ID, cc.Identity.User.Username, now)
	resp := map[string]any{
		"purposes": granted,
		"codes":    codes,
	}
	if emg != nil {
		resp["emergencySession"] = emg
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) handleUpsertAccessPurpose(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var body struct {
		OrgID             string   `json:"orgId"`
		Code              string   `json:"code"`
		DisplayName       string   `json:"displayName"`
		Description       string   `json:"description"`
		AllowedOntologies []string `json:"allowedOntologies"`
		AllowedMarkings   []string `json:"allowedMarkings"`
		Status            string   `json:"status"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	code := firstNonEmpty(strings.TrimSpace(chi.URLParam(r, "code")), strings.TrimSpace(body.Code))
	if !spec.RePurposeCode.MatchString(code) {
		writeErr(w, http.StatusBadRequest, "INVALID_PURPOSE_CODE",
			fmt.Sprintf("purpose code %q must match %s", code, spec.RePurposeCode))
		return
	}
	displayName := strings.TrimSpace(body.DisplayName)
	if displayName == "" {
		displayName = code
	}
	status := strings.ToUpper(strings.TrimSpace(body.Status))
	if status == "" {
		status = "ACTIVE"
	}
	if status != "ACTIVE" && status != "DISABLED" {
		writeErr(w, http.StatusBadRequest, "INVALID_PURPOSE_STATUS", "status must be ACTIVE or DISABLED")
		return
	}
	onts := []string{}
	for _, o := range body.AllowedOntologies {
		if t := strings.TrimSpace(o); t != "" && !slices.Contains(onts, t) {
			onts = append(onts, t)
		}
	}
	sort.Strings(onts)
	marks := authz.NormalizeMarkings(body.AllowedMarkings)
	if marks == nil {
		marks = []string{}
	}
	saved, err := h.Svc.purposeStore().UpsertAccessPurpose(r.Context(), AccessPurpose{
		OrgID:             orgID,
		Code:              code,
		DisplayName:       displayName,
		Description:       strings.TrimSpace(body.Description),
		AllowedOntologies: onts,
		AllowedMarkings:   marks,
		Status:            status,
		CreatedBy:         cc.Identity.User.Username,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PURPOSE_SAVE_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "purpose_upserted:"+code)
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "purpose.upserted", "access_purpose", code, "SUCCESS",
		clientIP(r), r.UserAgent(), map[string]any{"status": saved.Status, "allowedOntologies": saved.AllowedOntologies})
	writeJSON(w, http.StatusOK, map[string]any{"purpose": saved})
}

func (h *Handler) handleDeleteAccessPurpose(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	code := strings.TrimSpace(chi.URLParam(r, "code"))
	if err := h.Svc.purposeStore().DeleteAccessPurpose(r.Context(), orgID, code); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "PURPOSE_NOT_FOUND", "access purpose not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "PURPOSE_DELETE_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "purpose_deleted:"+code)
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "purpose.deleted", "access_purpose", code, "SUCCESS",
		clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "code": code})
}

func (h *Handler) handleListPurposeGrants(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	purposeCode := strings.TrimSpace(r.URL.Query().Get("purposeCode"))
	subjectID := strings.TrimSpace(r.URL.Query().Get("subjectId"))
	items, err := h.Svc.purposeStore().ListPurposeGrants(r.Context(), orgID, purposeCode, subjectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PURPOSE_GRANT_LIST_ERROR", err.Error())
		return
	}
	// Resolve friendly subject names when available.
	users, _ := h.Svc.Store.ListUsers(r.Context(), orgID)
	groups, _ := h.Svc.Store.ListGroups(r.Context(), orgID)
	uNames := map[string]string{}
	for _, u := range users {
		uNames[u.ID] = u.Username
		uNames[u.Username] = u.Username
	}
	gNames := map[string]string{}
	for _, g := range groups {
		gNames[g.ID] = g.Name
		gNames[g.Name] = g.Name
	}
	for i := range items {
		if items[i].SubjectType == "user" {
			items[i].SubjectName = uNames[items[i].SubjectID]
		} else {
			items[i].SubjectName = gNames[items[i].SubjectID]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": items})
}

func (h *Handler) handleCreatePurposeGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var body struct {
		OrgID       string     `json:"orgId"`
		PurposeCode string     `json:"purposeCode"`
		SubjectType string     `json:"subjectType"` // user | group
		SubjectID   string     `json:"subjectId"`
		ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
		ApprovalRef string     `json:"approvalRef,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	code := strings.TrimSpace(body.PurposeCode)
	subType := strings.ToLower(strings.TrimSpace(body.SubjectType))
	subID := strings.TrimSpace(body.SubjectID)
	if subType != "user" && subType != "group" {
		writeErr(w, http.StatusBadRequest, "INVALID_SUBJECT_TYPE", "subjectType must be user or group")
		return
	}
	if code == "" || subID == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_PURPOSE_GRANT", "purposeCode and subjectId are required")
		return
	}
	if _, err := h.Svc.purposeStore().GetAccessPurpose(r.Context(), orgID, code); err != nil {
		writeErr(w, http.StatusNotFound, "PURPOSE_NOT_FOUND", "access purpose not found in organization")
		return
	}
	// Resolve user/group to canonical ID when possible (allowing username/groupName input).
	if subType == "user" {
		if u, err := h.Svc.Store.GetUser(r.Context(), subID); err == nil && u.OrgID == orgID {
			subID = u.ID
		} else if u, err := h.Svc.Store.GetUserByUsername(r.Context(), subID); err == nil && u.OrgID == orgID {
			subID = u.ID
		} else if !strings.HasPrefix(subID, "automate:") {
			writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", "target user not found in organization")
			return
		}
	} else {
		if g, err := h.Svc.Store.GetGroup(r.Context(), subID); err == nil && g.OrgID == orgID {
			subID = g.ID
		} else {
			groups, _ := h.Svc.Store.ListGroups(r.Context(), orgID)
			found := false
			for _, g := range groups {
				if g.Name == subID {
					subID = g.ID
					found = true
					break
				}
			}
			if !found {
				writeErr(w, http.StatusNotFound, "GROUP_NOT_FOUND", "target group not found in organization")
				return
			}
		}
	}
	if body.ExpiresAt != nil && !body.ExpiresAt.After(time.Now().UTC()) {
		writeErr(w, http.StatusBadRequest, "INVALID_EXPIRES_AT", "expiresAt must be in the future")
		return
	}
	saved, err := h.Svc.purposeStore().UpsertPurposeGrant(r.Context(), PurposeGrant{
		OrgID:       orgID,
		PurposeCode: code,
		SubjectType: subType,
		SubjectID:   subID,
		ExpiresAt:   body.ExpiresAt,
		ApprovalRef: strings.TrimSpace(body.ApprovalRef),
		GrantedBy:   cc.Identity.User.Username,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PURPOSE_GRANT_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "purpose_grant_created:"+saved.ID)
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "purpose.grant_created", "purpose_grant", saved.ID, "SUCCESS",
		clientIP(r), r.UserAgent(), map[string]any{
			"purposeCode": saved.PurposeCode,
			"subject":     saved.SubjectType + ":" + saved.SubjectID,
			"expiresAt":   saved.ExpiresAt,
			"approvalRef": saved.ApprovalRef,
		})
	writeJSON(w, http.StatusCreated, map[string]any{"grant": saved})
}

func (h *Handler) handleRevokePurposeGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := h.Svc.purposeStore().DeletePurposeGrant(r.Context(), orgID, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "PURPOSE_GRANT_NOT_FOUND", "purpose grant not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "PURPOSE_GRANT_DELETE_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "purpose_grant_revoked:"+id)
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "purpose.grant_revoked", "purpose_grant", id, "SUCCESS",
		clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
