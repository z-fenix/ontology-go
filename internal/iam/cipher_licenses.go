package iam

import (
	"context"
	"encoding/json"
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

	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// CipherLicense grants one user or group ENCRYPT and/or DECRYPT access to a named CipherChannel
// inside an ontology and organization.
type CipherLicense struct {
	ID            string     `json:"id"`
	OrgID         string     `json:"orgId"`
	Ontology      string     `json:"ontology"`
	Channel       string     `json:"channel"`
	PrincipalKind string     `json:"principalKind"` // USER | GROUP
	PrincipalID   string     `json:"principalId"`
	Permissions   []string   `json:"permissions"` // ENCRYPT | DECRYPT
	Description   string     `json:"description,omitempty"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	GrantedBy     string     `json:"grantedBy,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

// CipherLicenseStore persists tenant-isolated Cipher channel licenses.
type CipherLicenseStore interface {
	ListCipherLicenses(ctx context.Context, orgID, ontology, channel string) ([]CipherLicense, error)
	GetCipherLicense(ctx context.Context, orgID, id string) (*CipherLicense, error)
	UpsertCipherLicense(ctx context.Context, lic CipherLicense) (*CipherLicense, error)
	DeleteCipherLicense(ctx context.Context, orgID, id string) error
}

func normalizeCipherPermissions(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("permissions must include ENCRYPT and/or DECRYPT")
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range raw {
		up := strings.ToUpper(strings.TrimSpace(p))
		if up != secrets.CipherPermEncrypt && up != secrets.CipherPermDecrypt {
			return nil, fmt.Errorf("invalid cipher permission %q (must be ENCRYPT or DECRYPT)", p)
		}
		if !seen[up] {
			seen[up] = true
			out = append(out, up)
		}
	}
	sort.Strings(out)
	return out, nil
}

// PGCipherLicenseStore is the PostgreSQL 19 strict-RLS implementation of CipherLicenseStore.
type PGCipherLicenseStore struct {
	Pool *pgxpool.Pool
}

func NewPGCipherLicenseStore(pool *pgxpool.Pool) *PGCipherLicenseStore {
	return &PGCipherLicenseStore{Pool: pool}
}

func scanCipherLicense(row pgx.Row) (*CipherLicense, error) {
	var l CipherLicense
	if err := row.Scan(
		&l.ID, &l.OrgID, &l.Ontology, &l.Channel, &l.PrincipalKind, &l.PrincipalID,
		&l.Permissions, &l.Description, &l.ExpiresAt, &l.GrantedBy, &l.CreatedAt, &l.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if l.Permissions == nil {
		l.Permissions = []string{}
	}
	return &l, nil
}

func (p *PGCipherLicenseStore) ListCipherLicenses(ctx context.Context, orgID, ontology, channel string) ([]CipherLicense, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	out := []CipherLicense{}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, channel, principal_kind, principal_id, permissions,
       description, expires_at, granted_by, created_at, updated_at
FROM iam.cipher_license
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR channel = $3)
ORDER BY ontology, channel, principal_kind, principal_id`, orgID, strings.TrimSpace(ontology), strings.TrimSpace(channel))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanCipherLicense(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGCipherLicenseStore) GetCipherLicense(ctx context.Context, orgID, id string) (*CipherLicense, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var out *CipherLicense
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, channel, principal_kind, principal_id, permissions,
       description, expires_at, granted_by, created_at, updated_at
FROM iam.cipher_license
WHERE org_id = $1 AND id = $2`, orgID, id)
		rec, err := scanCipherLicense(row)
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

func (p *PGCipherLicenseStore) UpsertCipherLicense(ctx context.Context, lic CipherLicense) (*CipherLicense, error) {
	if lic.OrgID == "" {
		lic.OrgID = tenant.DefaultOrgID
	}
	if lic.ID == "" {
		lic.ID = "clic_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	now := time.Now().UTC()
	if lic.CreatedAt.IsZero() {
		lic.CreatedAt = now
	}
	lic.UpdatedAt = now
	var saved *CipherLicense
	err := tenant.WithTx(tenant.WithOrg(ctx, lic.OrgID), p.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO iam.cipher_license (
  id, org_id, ontology, channel, principal_kind, principal_id, permissions,
  description, expires_at, granted_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
ON CONFLICT (org_id, ontology, channel, principal_kind, principal_id) DO UPDATE SET
  permissions = EXCLUDED.permissions,
  description = EXCLUDED.description,
  expires_at = EXCLUDED.expires_at,
  granted_by = EXCLUDED.granted_by,
  updated_at = EXCLUDED.updated_at
RETURNING id, org_id, ontology, channel, principal_kind, principal_id, permissions,
          description, expires_at, granted_by, created_at, updated_at`,
			lic.ID, lic.OrgID, lic.Ontology, lic.Channel, lic.PrincipalKind, lic.PrincipalID,
			lic.Permissions, lic.Description, lic.ExpiresAt, lic.GrantedBy, lic.CreatedAt, lic.UpdatedAt)
		rec, err := scanCipherLicense(row)
		if err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, err
}

func (p *PGCipherLicenseStore) DeleteCipherLicense(ctx context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.cipher_license WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// MemCipherLicenseStore is an in-memory CipherLicenseStore for unit tests.
type MemCipherLicenseStore struct {
	mu   sync.RWMutex
	rows map[string]CipherLicense
}

func NewMemCipherLicenseStore() *MemCipherLicenseStore {
	return &MemCipherLicenseStore{rows: map[string]CipherLicense{}}
}

func (m *MemCipherLicenseStore) ListCipherLicenses(_ context.Context, orgID, ontology, channel string) ([]CipherLicense, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []CipherLicense{}
	for _, r := range m.rows {
		if r.OrgID != orgID {
			continue
		}
		if ontology != "" && r.Ontology != ontology {
			continue
		}
		if channel != "" && r.Channel != channel {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Ontology != out[j].Ontology {
			return out[i].Ontology < out[j].Ontology
		}
		if out[i].Channel != out[j].Channel {
			return out[i].Channel < out[j].Channel
		}
		return out[i].PrincipalID < out[j].PrincipalID
	})
	return out, nil
}

func (m *MemCipherLicenseStore) GetCipherLicense(_ context.Context, orgID, id string) (*CipherLicense, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.rows[id]
	if !ok || rec.OrgID != orgID {
		return nil, ErrNotFound
	}
	cp := rec
	cp.Permissions = slices.Clone(rec.Permissions)
	return &cp, nil
}

func (m *MemCipherLicenseStore) UpsertCipherLicense(_ context.Context, lic CipherLicense) (*CipherLicense, error) {
	if lic.OrgID == "" {
		lic.OrgID = tenant.DefaultOrgID
	}
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, existing := range m.rows {
		if existing.OrgID == lic.OrgID && existing.Ontology == lic.Ontology && existing.Channel == lic.Channel &&
			existing.PrincipalKind == lic.PrincipalKind && existing.PrincipalID == lic.PrincipalID {
			lic.ID = id
			lic.CreatedAt = existing.CreatedAt
			break
		}
	}
	if lic.ID == "" {
		lic.ID = "clic_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if lic.CreatedAt.IsZero() {
		lic.CreatedAt = now
	}
	lic.UpdatedAt = now
	lic.Permissions = slices.Clone(lic.Permissions)
	m.rows[lic.ID] = lic
	cp := lic
	return &cp, nil
}

func (m *MemCipherLicenseStore) DeleteCipherLicense(_ context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.rows[id]
	if !ok || rec.OrgID != orgID {
		return ErrNotFound
	}
	delete(m.rows, id)
	return nil
}

func (s *Service) cipherLicenseStore() CipherLicenseStore {
	if s.CipherLicenses != nil {
		return s.CipherLicenses
	}
	if pg, ok := s.Store.(*PGStore); ok && pg != nil && pg.Pool != nil {
		s.CipherLicenses = NewPGCipherLicenseStore(pg.Pool)
		return s.CipherLicenses
	}
	s.CipherLicenses = NewMemCipherLicenseStore()
	return s.CipherLicenses
}

// ---------- HTTP Handlers for Cipher Licenses (with Four-Eyes Dual Approval) ----------

func (h *Handler) handleListCipherLicenses(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	ontology := strings.TrimSpace(r.URL.Query().Get("ontology"))
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	items, err := h.Svc.cipherLicenseStore().ListCipherLicenses(r.Context(), orgID, ontology, channel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "CIPHER_LICENSE_LIST_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"licenses": items})
}

func (h *Handler) handleGrantCipherLicense(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var body struct {
		OrgID         string     `json:"orgId"`
		Ontology      string     `json:"ontology"`
		Channel       string     `json:"channel"`
		PrincipalKind string     `json:"principalKind"`
		PrincipalID   string     `json:"principalId"`
		Permissions   []string   `json:"permissions"`
		Description   string     `json:"description"`
		ExpiresAt     *time.Time `json:"expiresAt"`
		Justification string     `json:"justification"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(strings.TrimSpace(body.OrgID), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	ont := strings.TrimSpace(body.Ontology)
	ch := strings.TrimSpace(body.Channel)
	pKind := strings.ToUpper(strings.TrimSpace(body.PrincipalKind))
	pID := strings.TrimSpace(body.PrincipalID)
	if ont == "" || ch == "" || pID == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_CIPHER_LICENSE", "ontology, channel, and principalId are required")
		return
	}
	if pKind != "USER" && pKind != "GROUP" {
		writeErr(w, http.StatusBadRequest, "INVALID_CIPHER_LICENSE", "principalKind must be USER or GROUP")
		return
	}
	perms, err := normalizeCipherPermissions(body.Permissions)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_CIPHER_LICENSE", err.Error())
		return
	}

	payload := map[string]any{
		"op":            "grant",
		"ontology":      ont,
		"channel":       ch,
		"principalKind": pKind,
		"principalId":   pID,
		"permissions":   perms,
		"description":   strings.TrimSpace(body.Description),
	}
	if body.ExpiresAt != nil {
		payload["expiresAt"] = body.ExpiresAt.UTC().Format(time.RFC3339)
	}
	targetID := fmt.Sprintf("%s/%s/%s:%s", ont, ch, pKind, pID)
	diffSummary := fmt.Sprintf("Grant Cipher license [%s] on %s.%s to %s:%s", strings.Join(perms, ","), ont, ch, pKind, pID)

	// Honor organization Four-Eyes Security Governance policy (returns 202 PENDING_APPROVAL when dual approval is enabled).
	just := firstNonEmpty(strings.TrimSpace(r.Header.Get("X-Checkpoint-Justification")), strings.TrimSpace(body.Justification))
	if just != "" && r.Header.Get("X-Checkpoint-Justification") == "" {
		r.Header.Set("X-Checkpoint-Justification", just)
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeCipherLicense, targetID, payload, diffSummary) {
		return
	}

	saved, err := h.Svc.cipherLicenseStore().UpsertCipherLicense(r.Context(), CipherLicense{
		OrgID:         orgID,
		Ontology:      ont,
		Channel:       ch,
		PrincipalKind: pKind,
		PrincipalID:   pID,
		Permissions:   perms,
		Description:   strings.TrimSpace(body.Description),
		ExpiresAt:     body.ExpiresAt,
		GrantedBy:     cc.Identity.User.Username,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "CIPHER_LICENSE_SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "cipher_license.grant", "cipher_license", saved.ID, "SUCCESS", clientIP(r), r.UserAgent(), payload)
	writeJSON(w, http.StatusCreated, map[string]any{"license": saved})
}

func (h *Handler) handleRevokeCipherLicense(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	orgID := firstNonEmpty(strings.TrimSpace(r.URL.Query().Get("orgId")), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	existing, err := h.Svc.cipherLicenseStore().GetCipherLicense(r.Context(), orgID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "CIPHER_LICENSE_NOT_FOUND", "cipher license not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "CIPHER_LICENSE_GET_ERROR", err.Error())
		return
	}
	payload := map[string]any{
		"op":            "revoke",
		"licenseId":     existing.ID,
		"ontology":      existing.Ontology,
		"channel":       existing.Channel,
		"principalKind": existing.PrincipalKind,
		"principalId":   existing.PrincipalID,
	}
	diffSummary := fmt.Sprintf("Revoke Cipher license %s (%s.%s %s:%s)", existing.ID, existing.Ontology, existing.Channel, existing.PrincipalKind, existing.PrincipalID)
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeCipherLicense, existing.ID, payload, diffSummary) {
		return
	}
	if err := h.Svc.cipherLicenseStore().DeleteCipherLicense(r.Context(), orgID, existing.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "CIPHER_LICENSE_DELETE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "cipher_license.revoke", "cipher_license", existing.ID, "SUCCESS", clientIP(r), r.UserAgent(), payload)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": existing.ID})
}

func (s *Service) executeCipherLicenseSecurityChange(ctx context.Context, approver *ResolvedIdentity, req *SecurityChangeRequest) (map[string]any, error) {
	op := strings.ToLower(strFromMap(req.Payload, "op"))
	if op == "revoke" || op == "delete" {
		id := firstNonEmpty(strFromMap(req.Payload, "licenseId"), req.TargetID)
		if err := s.cipherLicenseStore().DeleteCipherLicense(ctx, req.OrgID, id); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": id}, nil
	}
	rawBytes, _ := json.Marshal(req.Payload)
	var p struct {
		Ontology      string     `json:"ontology"`
		Channel       string     `json:"channel"`
		PrincipalKind string     `json:"principalKind"`
		PrincipalID   string     `json:"principalId"`
		Permissions   []string   `json:"permissions"`
		Description   string     `json:"description"`
		ExpiresAt     *time.Time `json:"expiresAt"`
	}
	if err := json.Unmarshal(rawBytes, &p); err != nil {
		return nil, err
	}
	perms, err := normalizeCipherPermissions(p.Permissions)
	if err != nil {
		return nil, err
	}
	saved, err := s.cipherLicenseStore().UpsertCipherLicense(ctx, CipherLicense{
		OrgID:         req.OrgID,
		Ontology:      strings.TrimSpace(p.Ontology),
		Channel:       strings.TrimSpace(p.Channel),
		PrincipalKind: strings.ToUpper(strings.TrimSpace(p.PrincipalKind)),
		PrincipalID:   strings.TrimSpace(p.PrincipalID),
		Permissions:   perms,
		Description:   strings.TrimSpace(p.Description),
		ExpiresAt:     p.ExpiresAt,
		GrantedBy:     approver.User.Username,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"license": saved}, nil
}
