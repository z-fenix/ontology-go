package iam

import (
	"context"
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

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

// DeclassifyGrant grants explicit per-marking CBAC declassification (removal) authority
// to a user, group, or role within one organization, optionally bounded by expiresAt.
type DeclassifyGrant struct {
	ID          string     `json:"id"`
	OrgID       string     `json:"orgId"`
	MarkingID   string     `json:"markingId"`
	SubjectType string     `json:"subjectType"` // user | group | role
	SubjectID   string     `json:"subjectId"`
	SubjectName string     `json:"subjectName,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	GrantedBy   string     `json:"grantedBy,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// DeclassifyGrantStore persists per-marking CBAC DECLASSIFY grants under strict tenant isolation.
type DeclassifyGrantStore interface {
	ListDeclassifyGrants(ctx context.Context, orgID, markingID, subjectID string) ([]DeclassifyGrant, error)
	GetDeclassifyGrant(ctx context.Context, orgID, id string) (*DeclassifyGrant, error)
	UpsertDeclassifyGrant(ctx context.Context, g DeclassifyGrant) (*DeclassifyGrant, error)
	DeleteDeclassifyGrant(ctx context.Context, orgID, id string) error
	ListDeclassifyMarkingsForPrincipal(ctx context.Context, orgID, userID, username string, groupIDs, groupNames, roleIDs, roleNames []string) ([]string, error)
}

// PGDeclassifyGrantStore is the PostgreSQL 19 strict-RLS implementation of DeclassifyGrantStore.
type PGDeclassifyGrantStore struct {
	Pool *pgxpool.Pool
}

func NewPGDeclassifyGrantStore(pool *pgxpool.Pool) *PGDeclassifyGrantStore {
	return &PGDeclassifyGrantStore{Pool: pool}
}

func scanDeclassifyGrant(row pgx.Row) (*DeclassifyGrant, error) {
	var g DeclassifyGrant
	if err := row.Scan(
		&g.ID, &g.OrgID, &g.MarkingID, &g.SubjectType, &g.SubjectID,
		&g.ExpiresAt, &g.GrantedBy, &g.CreatedAt, &g.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &g, nil
}

func (p *PGDeclassifyGrantStore) ListDeclassifyGrants(ctx context.Context, orgID, markingID, subjectID string) ([]DeclassifyGrant, error) {
	out := []DeclassifyGrant{}
	markingID = strings.ToUpper(strings.TrimSpace(markingID))
	subjectID = strings.TrimSpace(subjectID)
	if strings.TrimSpace(orgID) == "" {
		// Global snapshot read (used by RuntimePolicy across organizations under DB owner role).
		q := `SELECT id, org_id, marking_id, subject_type, subject_id, expires_at, granted_by, created_at, updated_at
FROM iam.marking_declassify_grant WHERE 1=1`
		var args []any
		if markingID != "" {
			args = append(args, markingID)
			q += fmt.Sprintf(" AND marking_id = $%d", len(args))
		}
		if subjectID != "" {
			args = append(args, subjectID)
			q += fmt.Sprintf(" AND subject_id = $%d", len(args))
		}
		q += " ORDER BY org_id, marking_id, subject_type, subject_id"
		rows, err := p.Pool.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanDeclassifyGrant(rows)
			if err != nil {
				return nil, err
			}
			out = append(out, *rec)
		}
		return out, rows.Err()
	}

	ctx = tenant.WithOrg(ctx, orgID)
	err := tenant.WithReadTx(ctx, p.Pool, func(tx pgx.Tx) error {
		q := `SELECT id, org_id, marking_id, subject_type, subject_id, expires_at, granted_by, created_at, updated_at
FROM iam.marking_declassify_grant WHERE org_id = $1`
		args := []any{orgID}
		if markingID != "" {
			args = append(args, markingID)
			q += fmt.Sprintf(" AND marking_id = $%d", len(args))
		}
		if subjectID != "" {
			args = append(args, subjectID)
			q += fmt.Sprintf(" AND subject_id = $%d", len(args))
		}
		q += " ORDER BY marking_id, subject_type, subject_id"
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanDeclassifyGrant(rows)
			if err != nil {
				return err
			}
			out = append(out, *rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGDeclassifyGrantStore) GetDeclassifyGrant(ctx context.Context, orgID, id string) (*DeclassifyGrant, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	var out *DeclassifyGrant
	err := tenant.WithReadTx(ctx, p.Pool, func(tx pgx.Tx) error {
		rec, err := scanDeclassifyGrant(tx.QueryRow(ctx, `
SELECT id, org_id, marking_id, subject_type, subject_id, expires_at, granted_by, created_at, updated_at
FROM iam.marking_declassify_grant
WHERE org_id = $1 AND id = $2`, orgID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = rec
		return nil
	})
	return out, err
}

func (p *PGDeclassifyGrantStore) UpsertDeclassifyGrant(ctx context.Context, g DeclassifyGrant) (*DeclassifyGrant, error) {
	if g.OrgID == "" {
		g.OrgID = tenant.DefaultOrgID
	}
	g.MarkingID = strings.ToUpper(strings.TrimSpace(g.MarkingID))
	g.SubjectType = strings.ToLower(strings.TrimSpace(g.SubjectType))
	g.SubjectID = strings.TrimSpace(g.SubjectID)
	if g.ID == "" {
		g.ID = "dcg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	ctx = tenant.WithOrg(ctx, g.OrgID)
	var out *DeclassifyGrant
	err := tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		rec, err := scanDeclassifyGrant(tx.QueryRow(ctx, `
INSERT INTO iam.marking_declassify_grant
  (id, org_id, marking_id, subject_type, subject_id, expires_at, granted_by)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (org_id, marking_id, subject_type, subject_id) DO UPDATE SET
  expires_at = EXCLUDED.expires_at,
  granted_by = EXCLUDED.granted_by,
  updated_at = now()
RETURNING id, org_id, marking_id, subject_type, subject_id, expires_at, granted_by, created_at, updated_at`,
			g.ID, g.OrgID, g.MarkingID, g.SubjectType, g.SubjectID, g.ExpiresAt, g.GrantedBy))
		if err != nil {
			return err
		}
		out = rec
		return nil
	})
	return out, err
}

func (p *PGDeclassifyGrantStore) DeleteDeclassifyGrant(ctx context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	return tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.marking_declassify_grant WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (p *PGDeclassifyGrantStore) ListDeclassifyMarkingsForPrincipal(
	ctx context.Context,
	orgID, userID, username string,
	groupIDs, groupNames, roleIDs, roleNames []string,
) ([]string, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	var out []string
	err := tenant.WithReadTx(ctx, p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT dg.marking_id
FROM iam.marking_declassify_grant dg
JOIN iam.marking m ON m.id = dg.marking_id
WHERE dg.org_id = $1
  AND (dg.expires_at IS NULL OR dg.expires_at > now())
  AND (
    (dg.subject_type = 'user' AND (dg.subject_id = $2 OR dg.subject_id = $3))
    OR (dg.subject_type = 'group' AND (dg.subject_id = ANY($4::text[]) OR dg.subject_id = ANY($5::text[])))
    OR (dg.subject_type = 'role' AND (dg.subject_id = ANY($6::text[]) OR dg.subject_id = ANY($7::text[])))
  )
ORDER BY dg.marking_id`,
			orgID, userID, username, nonNil(groupIDs), nonNil(groupNames), nonNil(roleIDs), nonNil(roleNames))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var mk string
			if err := rows.Scan(&mk); err != nil {
				return err
			}
			out = append(out, mk)
		}
		return rows.Err()
	})
	return authz.NormalizeMarkings(out), err
}

// MemDeclassifyGrantStore is the thread-safe in-memory implementation for unit tests.
type MemDeclassifyGrantStore struct {
	mu     sync.RWMutex
	grants map[string]DeclassifyGrant
}

func NewMemDeclassifyGrantStore() *MemDeclassifyGrantStore {
	return &MemDeclassifyGrantStore{grants: map[string]DeclassifyGrant{}}
}

func (m *MemDeclassifyGrantStore) ListDeclassifyGrants(_ context.Context, orgID, markingID, subjectID string) ([]DeclassifyGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	markingID = strings.ToUpper(strings.TrimSpace(markingID))
	subjectID = strings.TrimSpace(subjectID)
	out := []DeclassifyGrant{}
	for _, g := range m.grants {
		if orgID != "" && g.OrgID != orgID {
			continue
		}
		if markingID != "" && g.MarkingID != markingID {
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
		if out[i].MarkingID != out[j].MarkingID {
			return out[i].MarkingID < out[j].MarkingID
		}
		if out[i].SubjectType != out[j].SubjectType {
			return out[i].SubjectType < out[j].SubjectType
		}
		return out[i].SubjectID < out[j].SubjectID
	})
	return out, nil
}

func (m *MemDeclassifyGrantStore) GetDeclassifyGrant(_ context.Context, orgID, id string) (*DeclassifyGrant, error) {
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

func (m *MemDeclassifyGrantStore) UpsertDeclassifyGrant(_ context.Context, g DeclassifyGrant) (*DeclassifyGrant, error) {
	if g.OrgID == "" {
		g.OrgID = tenant.DefaultOrgID
	}
	g.MarkingID = strings.ToUpper(strings.TrimSpace(g.MarkingID))
	g.SubjectType = strings.ToLower(strings.TrimSpace(g.SubjectType))
	g.SubjectID = strings.TrimSpace(g.SubjectID)
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, existing := range m.grants {
		if existing.OrgID == g.OrgID && existing.MarkingID == g.MarkingID &&
			existing.SubjectType == g.SubjectType && existing.SubjectID == g.SubjectID {
			g.ID = id
			g.CreatedAt = existing.CreatedAt
			break
		}
	}
	if g.ID == "" {
		g.ID = "dcg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	g.UpdatedAt = now
	m.grants[g.ID] = g
	cp := g
	return &cp, nil
}

func (m *MemDeclassifyGrantStore) DeleteDeclassifyGrant(_ context.Context, orgID, id string) error {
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

func (m *MemDeclassifyGrantStore) ListDeclassifyMarkingsForPrincipal(
	_ context.Context,
	orgID, userID, username string,
	groupIDs, groupNames, roleIDs, roleNames []string,
) ([]string, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	now := time.Now().UTC()
	gSet := map[string]bool{}
	for _, g := range groupIDs {
		gSet[g] = true
	}
	for _, g := range groupNames {
		gSet[g] = true
	}
	rSet := map[string]bool{}
	for _, r := range roleIDs {
		rSet[r] = true
	}
	for _, r := range roleNames {
		rSet[r] = true
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for _, g := range m.grants {
		if g.OrgID != orgID {
			continue
		}
		if g.ExpiresAt != nil && !g.ExpiresAt.After(now) {
			continue
		}
		switch g.SubjectType {
		case "user":
			if g.SubjectID == userID || g.SubjectID == username {
				out = append(out, g.MarkingID)
			}
		case "group":
			if gSet[g.SubjectID] {
				out = append(out, g.MarkingID)
			}
		case "role":
			if rSet[g.SubjectID] {
				out = append(out, g.MarkingID)
			}
		}
	}
	return authz.NormalizeMarkings(out), nil
}

// ---------- Service Helper ----------

func (s *Service) declassifyStore() DeclassifyGrantStore {
	if s.DeclassifyGrants == nil {
		if pg, ok := s.Store.(*PGStore); ok && pg != nil && pg.Pool != nil {
			s.DeclassifyGrants = NewPGDeclassifyGrantStore(pg.Pool)
		} else {
			s.DeclassifyGrants = NewMemDeclassifyGrantStore()
		}
	}
	return s.DeclassifyGrants
}

// ---------- HTTP Handlers ----------

func (h *Handler) handleListDeclassifyGrants(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := strings.TrimSpace(r.URL.Query().Get("orgId"))
	if orgID == "" && cc != nil && cc.Identity != nil {
		orgID = cc.Identity.User.OrgID
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	if !requireOrg(w, cc, orgID) {
		return
	}
	markingID := strings.TrimSpace(r.URL.Query().Get("markingId"))
	subjectID := strings.TrimSpace(r.URL.Query().Get("subjectId"))
	grants, err := h.Svc.declassifyStore().ListDeclassifyGrants(r.Context(), orgID, markingID, subjectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	users, _ := h.Svc.Store.ListUsers(r.Context(), orgID)
	groups, _ := h.Svc.Store.ListGroups(r.Context(), orgID)
	roles, _ := h.Svc.Store.ListRoles(r.Context(), orgID)
	uMap := make(map[string]string, len(users))
	for _, u := range users {
		uMap[u.ID] = u.Username
		uMap[u.Username] = u.Username
	}
	gMap := make(map[string]string, len(groups))
	for _, g := range groups {
		gMap[g.ID] = g.Name
		gMap[g.Name] = g.Name
	}
	rMap := make(map[string]string, len(roles))
	for _, rl := range roles {
		rMap[rl.ID] = rl.Name
		rMap[rl.Name] = rl.Name
	}
	for i := range grants {
		switch grants[i].SubjectType {
		case "user":
			grants[i].SubjectName = uMap[grants[i].SubjectID]
		case "group":
			grants[i].SubjectName = gMap[grants[i].SubjectID]
		case "role":
			grants[i].SubjectName = rMap[grants[i].SubjectID]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (h *Handler) handleCreateDeclassifyGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		OrgID       string     `json:"orgId"`
		MarkingID   string     `json:"markingId"`
		SubjectType string     `json:"subjectType"` // user | group | role
		SubjectID   string     `json:"subjectId"`
		ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	markingID := strings.ToUpper(strings.TrimSpace(req.MarkingID))
	if markingID == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_MARKING", "markingId is required")
		return
	}
	mk, err := h.Svc.Store.GetMarking(r.Context(), markingID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "MARKING_NOT_FOUND", "marking not found")
		return
	}
	orgID := strings.TrimSpace(req.OrgID)
	if orgID == "" {
		orgID = mk.OrgID
	}
	if orgID != mk.OrgID {
		writeErr(w, http.StatusForbidden, "OUTSIDE_ORGANIZATION", "marking belongs to another organization")
		return
	}
	st := strings.ToLower(strings.TrimSpace(req.SubjectType))
	if st != "user" && st != "group" && st != "role" {
		writeErr(w, http.StatusBadRequest, "INVALID_SUBJECT_TYPE", "subjectType must be user, group, or role")
		return
	}
	sid := strings.TrimSpace(req.SubjectID)
	if sid == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_SUBJECT_ID", "subjectId is required")
		return
	}
	if !requireOrg(w, cc, orgID) || !h.administeredSubject(w, r, st, sid) {
		return
	}
	if req.ExpiresAt != nil && !req.ExpiresAt.After(time.Now().UTC()) {
		writeErr(w, http.StatusBadRequest, "INVALID_EXPIRES_AT", "expiresAt must be in the future")
		return
	}
	payload := map[string]any{
		"op":          "declassify_grant",
		"markingId":   mk.ID,
		"subjectType": st,
		"subjectId":   sid,
	}
	if req.ExpiresAt != nil {
		payload["expiresAt"] = req.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeMarkingPolicy, mk.ID, payload,
		fmt.Sprintf("Grant DECLASSIFY on marking %s to %s:%s", mk.ID, st, sid)) {
		return
	}
	saved, err := h.Svc.declassifyStore().UpsertDeclassifyGrant(r.Context(), DeclassifyGrant{
		OrgID:       orgID,
		MarkingID:   mk.ID,
		SubjectType: st,
		SubjectID:   sid,
		ExpiresAt:   req.ExpiresAt,
		GrantedBy:   cc.Identity.User.Username,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "marking.declassify.grant", "marking_declassify_grant", saved.ID, "SUCCESS",
		clientIP(r), r.UserAgent(), map[string]any{"markingId": saved.MarkingID, "subjectType": st, "subjectId": sid})
	h.Svc.notifyIAM(r.Context(), "declassify_grant_changed:"+saved.MarkingID)
	writeJSON(w, http.StatusCreated, map[string]any{"grant": saved})
}

func (h *Handler) handleDeleteDeclassifyGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_GRANT_ID", "grant id is required")
		return
	}
	orgID := strings.TrimSpace(r.URL.Query().Get("orgId"))
	if orgID == "" && cc != nil && cc.Identity != nil {
		orgID = cc.Identity.User.OrgID
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	if !requireOrg(w, cc, orgID) {
		return
	}
	cur, err := h.Svc.declassifyStore().GetDeclassifyGrant(r.Context(), orgID, id)
	if errors.Is(err, ErrNotFound) {
		writeErr(w, http.StatusNotFound, "DECLASSIFY_GRANT_NOT_FOUND", "declassify grant not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeMarkingPolicy, cur.MarkingID, map[string]any{
		"op":        "declassify_revoke",
		"grantId":   cur.ID,
		"markingId": cur.MarkingID,
	}, fmt.Sprintf("Revoke DECLASSIFY grant %s on marking %s", cur.ID, cur.MarkingID)) {
		return
	}
	if err := h.Svc.declassifyStore().DeleteDeclassifyGrant(r.Context(), orgID, cur.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "DELETE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "marking.declassify.revoke", "marking_declassify_grant", cur.ID, "SUCCESS",
		clientIP(r), r.UserAgent(), map[string]any{"markingId": cur.MarkingID, "subjectType": cur.SubjectType, "subjectId": cur.SubjectID})
	h.Svc.notifyIAM(r.Context(), "declassify_grant_revoked:"+cur.MarkingID)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": cur.ID})
}
