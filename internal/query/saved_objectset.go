package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	SavedObjectSetKindDynamic = "DYNAMIC"
	SavedObjectSetKindStatic  = "STATIC"

	SavedVisibilityPrivate = "PRIVATE"
	SavedVisibilityShared  = "SHARED"
	SavedVisibilityOrg     = "ORG"

	SharePrincipalUser  = "USER"
	SharePrincipalGroup = "GROUP"

	ShareRoleViewer = "VIEWER"
	ShareRoleEditor = "EDITOR"
	ShareRoleOwner  = "OWNER"

	MaxStaticObjectSetPKs = 10000
)

// SavedObjectSetShare grants one user or group VIEWER, EDITOR, or OWNER access to a SavedObjectSet.
type SavedObjectSetShare struct {
	PrincipalKind string    `json:"principalKind"` // USER | GROUP
	PrincipalID   string    `json:"principalId"`
	Role          string    `json:"role"` // VIEWER | EDITOR | OWNER
	GrantedBy     string    `json:"grantedBy,omitempty"`
	CreatedAt     time.Time `json:"createdAt,omitempty"`
}

// SavedObjectSet is a permanent, shareable ObjectSet definition (DYNAMIC AST or STATIC PK list).
// Evaluating a SavedObjectSet always executes live under the requesting caller's own OpenFGA,
// Restricted View, sensitivity clearance, and CBAC Marking rules.
type SavedObjectSet struct {
	ID               string                 `json:"objectSetId"`
	OrgID            string                 `json:"orgId,omitempty"`
	Ontology         string                 `json:"ontology"`
	Name             string                 `json:"name"`
	Description      string                 `json:"description,omitempty"`
	Tags             []string               `json:"tags"`
	ProjectID        string                 `json:"projectId,omitempty"`
	Kind             string                 `json:"kind"` // DYNAMIC | STATIC
	ObjectSet        *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	StaticTargetType string                 `json:"staticTargetType,omitempty"`
	StaticPKs        []string               `json:"staticPks,omitempty"`
	StaticCount      int                    `json:"staticCount,omitempty"`
	ResultKind       objstore.SetTargetKind `json:"resultKind"`
	ResultType       string                 `json:"resultType"`
	Visibility       string                 `json:"visibility"` // PRIVATE | SHARED | ORG
	CreatedBy        string                 `json:"createdBy"`
	UpdatedBy        string                 `json:"updatedBy,omitempty"`
	CreatedAt        time.Time              `json:"createdAt"`
	UpdatedAt        time.Time              `json:"updatedAt"`
	MyRole           string                 `json:"myRole,omitempty"`
	Shares           []SavedObjectSetShare  `json:"shares,omitempty"`
}

// CreateSavedObjectSetRequest creates a permanent saved & shareable ObjectSet.
type CreateSavedObjectSetRequest struct {
	Name             string                 `json:"name"`
	Description      string                 `json:"description,omitempty"`
	Tags             []string               `json:"tags,omitempty"`
	ProjectID        string                 `json:"projectId,omitempty"`
	Kind             string                 `json:"kind,omitempty"` // DYNAMIC (default) | STATIC
	ObjectSet        *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	StaticTargetType string                 `json:"staticTargetType,omitempty"`
	StaticPKs        []string               `json:"staticPks,omitempty"`
	Visibility       string                 `json:"visibility,omitempty"` // PRIVATE (default) | SHARED | ORG
	Shares           []SavedObjectSetShare  `json:"shares,omitempty"`
	OntologyVersion  *int64                 `json:"ontologyVersion,omitempty"`
}

// UpdateSavedObjectSetRequest modifies a saved ObjectSet's metadata, AST, or static PK list.
type UpdateSavedObjectSetRequest struct {
	Name             *string                `json:"name,omitempty"`
	Description      *string                `json:"description,omitempty"`
	Tags             *[]string              `json:"tags,omitempty"`
	ProjectID        *string                `json:"projectId,omitempty"`
	ObjectSet        *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	StaticTargetType *string                `json:"staticTargetType,omitempty"`
	StaticPKs        *[]string              `json:"staticPks,omitempty"`
	AddPKs           []string               `json:"addPks,omitempty"`
	RemovePKs        []string               `json:"removePks,omitempty"`
	Visibility       *string                `json:"visibility,omitempty"`
	OntologyVersion  *int64                 `json:"ontologyVersion,omitempty"`
}

// SavedObjectSetFilter filters saved ObjectSets visible to the caller.
type SavedObjectSetFilter struct {
	Search     string
	Kind       string
	Visibility string
	ProjectID  string
}

// SavedObjectSetStore persists permanent SavedObjectSets and their share ACL entries.
type SavedObjectSetStore interface {
	CreateSavedObjectSet(ctx context.Context, rec SavedObjectSet, shares []SavedObjectSetShare) error
	GetSavedObjectSet(ctx context.Context, ontology, id string) (*SavedObjectSet, []SavedObjectSetShare, error)
	ListSavedObjectSets(ctx context.Context, ontology string) ([]SavedObjectSet, map[string][]SavedObjectSetShare, error)
	UpdateSavedObjectSet(ctx context.Context, rec SavedObjectSet) error
	DeleteSavedObjectSet(ctx context.Context, ontology, id string) error
	ReplaceSavedObjectSetShares(ctx context.Context, ontology, id string, shares []SavedObjectSetShare) error
}

func newSavedObjectSetID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "sos_" + hex.EncodeToString(b[:])
}

func (s *Service) savedObjectSetStore() SavedObjectSetStore {
	if st, ok := s.objectSetStore().(SavedObjectSetStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

// ---------- In-memory SavedObjectSetStore implementation on MemObjectSetStore ----------

func (m *MemObjectSetStore) ensureSavedMaps() {
	if m.saved == nil {
		m.saved = map[string]SavedObjectSet{}
	}
	if m.savedShares == nil {
		m.savedShares = map[string][]SavedObjectSetShare{}
	}
}

func (m *MemObjectSetStore) CreateSavedObjectSet(ctx context.Context, rec SavedObjectSet, shares []SavedObjectSetShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedMaps()
	key := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	m.saved[key] = rec
	m.savedShares[key] = append([]SavedObjectSetShare(nil), shares...)
	return nil
}

func (m *MemObjectSetStore) GetSavedObjectSet(ctx context.Context, ontology, id string) (*SavedObjectSet, []SavedObjectSetShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedMaps()
	key := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	rec, ok := m.saved[key]
	if !ok {
		return nil, nil, nil
	}
	cp := rec
	return &cp, append([]SavedObjectSetShare(nil), m.savedShares[key]...), nil
}

func (m *MemObjectSetStore) ListSavedObjectSets(ctx context.Context, ontology string) ([]SavedObjectSet, map[string][]SavedObjectSetShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var out []SavedObjectSet
	sharesByID := map[string][]SavedObjectSetShare{}
	for k, rec := range m.saved {
		if strings.HasPrefix(k, prefix) {
			out = append(out, rec)
			sharesByID[rec.ID] = append([]SavedObjectSetShare(nil), m.savedShares[k]...)
		}
	}
	slices.SortFunc(out, func(a, b SavedObjectSet) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if a.UpdatedAt.Before(b.UpdatedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, sharesByID, nil
}

func (m *MemObjectSetStore) UpdateSavedObjectSet(ctx context.Context, rec SavedObjectSet) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedMaps()
	key := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	if _, ok := m.saved[key]; !ok {
		return apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", rec.ID)
	}
	m.saved[key] = rec
	return nil
}

func (m *MemObjectSetStore) DeleteSavedObjectSet(ctx context.Context, ontology, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedMaps()
	key := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	delete(m.saved, key)
	delete(m.savedShares, key)
	return nil
}

func (m *MemObjectSetStore) ReplaceSavedObjectSetShares(ctx context.Context, ontology, id string, shares []SavedObjectSetShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedMaps()
	key := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.saved[key]; !ok {
		return apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
	}
	m.savedShares[key] = append([]SavedObjectSetShare(nil), shares...)
	return nil
}

// ---------- PostgreSQL SavedObjectSetStore implementation on PGObjectSetStore ----------

func (p *PGObjectSetStore) withTx(ctx context.Context, readOnly bool, fn func(db objstore.DB) error) error {
	if pool, ok := p.DB.(*pgxpool.Pool); ok {
		if readOnly {
			return tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error { return fn(tx) })
		}
		return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error { return fn(tx) })
	}
	return fn(p.DB)
}

func (p *PGObjectSetStore) CreateSavedObjectSet(ctx context.Context, rec SavedObjectSet, shares []SavedObjectSetShare) error {
	orgID := tenant.OrgFrom(ctx)
	var defJSON any
	if rec.ObjectSet != nil {
		raw, err := json.Marshal(rec.ObjectSet)
		if err != nil {
			return err
		}
		defJSON = string(raw)
	}
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	pks := rec.StaticPKs
	if pks == nil {
		pks = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		if _, err := db.Exec(ctx, `
INSERT INTO query.saved_object_set (
  id, org_id, ontology, name, description, tags, project_id, kind, definition,
  static_target_type, static_pks, result_kind, result_type, visibility,
  created_by, updated_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
			rec.ID, orgID, rec.Ontology, rec.Name, rec.Description, tags, rec.ProjectID, rec.Kind, defJSON,
			rec.StaticTargetType, pks, string(rec.ResultKind), rec.ResultType, rec.Visibility,
			rec.CreatedBy, rec.UpdatedBy, rec.CreatedAt, rec.UpdatedAt); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.saved_object_set_acl (org_id, object_set_id, principal_kind, principal_id, role, granted_by)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (org_id, object_set_id, principal_kind, principal_id) DO UPDATE SET role = EXCLUDED.role, granted_by = EXCLUDED.granted_by`,
				orgID, rec.ID, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy); err != nil {
				return err
			}
		}
		return nil
	})
}

func scanSavedObjectSet(scan func(dest ...any) error) (SavedObjectSet, error) {
	var rec SavedObjectSet
	var defRaw *string
	var kind string
	err := scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Name, &rec.Description, &rec.Tags, &rec.ProjectID,
		&rec.Kind, &defRaw, &rec.StaticTargetType, &rec.StaticPKs, &kind, &rec.ResultType,
		&rec.Visibility, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		return rec, err
	}
	rec.ResultKind = objstore.SetTargetKind(kind)
	if rec.Tags == nil {
		rec.Tags = []string{}
	}
	if rec.StaticPKs == nil {
		rec.StaticPKs = []string{}
	}
	rec.StaticCount = len(rec.StaticPKs)
	if defRaw != nil && *defRaw != "" {
		var def objstore.ObjectSetDef
		if err := json.Unmarshal([]byte(*defRaw), &def); err != nil {
			return rec, err
		}
		rec.ObjectSet = &def
	}
	return rec, nil
}

func (p *PGObjectSetStore) GetSavedObjectSet(ctx context.Context, ontology, id string) (*SavedObjectSet, []SavedObjectSetShare, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *SavedObjectSet
	var shares []SavedObjectSetShare
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rec, err := scanSavedObjectSet(db.QueryRow(ctx, `
SELECT id, org_id, ontology, name, description, tags, project_id, kind, definition::text,
  static_target_type, static_pks, result_kind, result_type, visibility,
  created_by, updated_by, created_at, updated_at
FROM query.saved_object_set WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id).Scan)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = &rec
		rows, err := db.Query(ctx, `
SELECT principal_kind, principal_id, role, granted_by, created_at
FROM query.saved_object_set_acl WHERE org_id = $1 AND object_set_id = $2 ORDER BY principal_kind, principal_id`, orgID, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sh SavedObjectSetShare
			if err := rows.Scan(&sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			shares = append(shares, sh)
		}
		return rows.Err()
	})
	return out, shares, err
}

func (p *PGObjectSetStore) ListSavedObjectSets(ctx context.Context, ontology string) ([]SavedObjectSet, map[string][]SavedObjectSetShare, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []SavedObjectSet
	sharesByID := map[string][]SavedObjectSetShare{}
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, name, description, tags, project_id, kind, definition::text,
  static_target_type, static_pks, result_kind, result_type, visibility,
  created_by, updated_by, created_at, updated_at
FROM query.saved_object_set WHERE org_id = $1 AND ontology = $2 ORDER BY updated_at DESC, id`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			rec, err := scanSavedObjectSet(rows.Scan)
			if err != nil {
				return err
			}
			out = append(out, rec)
			ids = append(ids, rec.ID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		arows, err := db.Query(ctx, `
SELECT object_set_id, principal_kind, principal_id, role, granted_by, created_at
FROM query.saved_object_set_acl WHERE org_id = $1 AND object_set_id = ANY($2::text[])
ORDER BY object_set_id, principal_kind, principal_id`, orgID, ids)
		if err != nil {
			return err
		}
		defer arows.Close()
		for arows.Next() {
			var osID string
			var sh SavedObjectSetShare
			if err := arows.Scan(&osID, &sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			sharesByID[osID] = append(sharesByID[osID], sh)
		}
		return arows.Err()
	})
	return out, sharesByID, err
}

func (p *PGObjectSetStore) UpdateSavedObjectSet(ctx context.Context, rec SavedObjectSet) error {
	orgID := tenant.OrgFrom(ctx)
	var defJSON any
	if rec.ObjectSet != nil {
		raw, err := json.Marshal(rec.ObjectSet)
		if err != nil {
			return err
		}
		defJSON = string(raw)
	}
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	pks := rec.StaticPKs
	if pks == nil {
		pks = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
UPDATE query.saved_object_set
SET name = $4, description = $5, tags = $6, project_id = $7, definition = $8::jsonb,
    static_target_type = $9, static_pks = $10, result_kind = $11, result_type = $12,
    visibility = $13, updated_by = $14, updated_at = $15
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, rec.Ontology, rec.ID, rec.Name, rec.Description, tags, rec.ProjectID, defJSON,
			rec.StaticTargetType, pks, string(rec.ResultKind), rec.ResultType,
			rec.Visibility, rec.UpdatedBy, rec.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", rec.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteSavedObjectSet(ctx context.Context, ontology, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `DELETE FROM query.saved_object_set WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		return err
	})
}

func (p *PGObjectSetStore) ReplaceSavedObjectSetShares(ctx context.Context, ontology, id string, shares []SavedObjectSetShare) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		var exists bool
		if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM query.saved_object_set WHERE org_id = $1 AND ontology = $2 AND id = $3)`,
			orgID, ontology, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
		}
		if _, err := db.Exec(ctx, `DELETE FROM query.saved_object_set_acl WHERE org_id = $1 AND object_set_id = $2`, orgID, id); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.saved_object_set_acl (org_id, object_set_id, principal_kind, principal_id, role, granted_by)
VALUES ($1,$2,$3,$4,$5,$6)`,
				orgID, id, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy); err != nil {
				return err
			}
		}
		if _, err := db.Exec(ctx, `UPDATE query.saved_object_set SET updated_at = now() WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id); err != nil {
			return err
		}
		return nil
	})
}

// ---------- Service ACL & Evaluation Logic ----------

func roleRank(role string) int {
	switch role {
	case ShareRoleOwner:
		return 3
	case ShareRoleEditor:
		return 2
	case ShareRoleViewer:
		return 1
	default:
		return 0
	}
}

func (s *Service) isSavedSetAdmin(c Caller) bool {
	return slices.Contains(c.Groups, "sys_admin") || slices.Contains(c.Groups, "platform_admin")
}

// auditorRole is what auditors hold on every shareable resource: they see it, and who it is shared with, but do not
// change it.
func (s *Service) auditorRole(c Caller) string {
	if c.ID != "" && s.isAuditor(c) {
		return ShareRoleViewer
	}
	return ""
}

// seesShares tells whether a caller with this role learns who else a resource is shared with.
func (s *Service) seesShares(role string, c Caller) bool {
	return role == ShareRoleOwner || s.auditorRole(c) != ""
}

func (s *Service) effectiveSavedRole(rec *SavedObjectSet, shares []SavedObjectSetShare, c Caller) string {
	if rec == nil {
		return ""
	}
	if c.ID != "" && (c.ID == rec.CreatedBy || s.isSavedSetAdmin(c)) {
		return ShareRoleOwner
	}
	best := s.auditorRole(c)
	for _, sh := range shares {
		matched := false
		switch sh.PrincipalKind {
		case SharePrincipalUser:
			matched = c.ID != "" && sh.PrincipalID == c.ID
		case SharePrincipalGroup:
			matched = slices.Contains(c.Groups, sh.PrincipalID)
		}
		if matched && roleRank(sh.Role) > roleRank(best) {
			best = sh.Role
		}
	}
	if best != "" {
		return best
	}
	if rec.Visibility == SavedVisibilityOrg {
		return ShareRoleViewer
	}
	return ""
}

func normalizeShares(in []SavedObjectSetShare, grantedBy string) ([]SavedObjectSetShare, error) {
	if len(in) == 0 {
		return []SavedObjectSetShare{}, nil
	}
	seen := map[string]int{}
	var out []SavedObjectSetShare
	for _, sh := range in {
		pk := strings.ToUpper(strings.TrimSpace(sh.PrincipalKind))
		pid := strings.TrimSpace(sh.PrincipalID)
		role := strings.ToUpper(strings.TrimSpace(sh.Role))
		if pk != SharePrincipalUser && pk != SharePrincipalGroup {
			return nil, apperr.BadRequest("INVALID_SHARE", "principalKind must be USER or GROUP; got %q", sh.PrincipalKind)
		}
		if pid == "" {
			return nil, apperr.BadRequest("INVALID_SHARE", "principalId is required")
		}
		if role != ShareRoleViewer && role != ShareRoleEditor && role != ShareRoleOwner {
			return nil, apperr.BadRequest("INVALID_SHARE", "role must be VIEWER, EDITOR, or OWNER; got %q", sh.Role)
		}
		norm := SavedObjectSetShare{
			PrincipalKind: pk,
			PrincipalID:   pid,
			Role:          role,
			GrantedBy:     grantedBy,
		}
		key := pk + ":" + pid
		if idx, dup := seen[key]; dup {
			out[idx] = norm
		} else {
			seen[key] = len(out)
			out = append(out, norm)
		}
	}
	return out, nil
}

func normalizeVisibility(vis string, hasShares bool) (string, error) {
	v := strings.ToUpper(strings.TrimSpace(vis))
	if v == "" {
		if hasShares {
			return SavedVisibilityShared, nil
		}
		return SavedVisibilityPrivate, nil
	}
	if v != SavedVisibilityPrivate && v != SavedVisibilityShared && v != SavedVisibilityOrg {
		return "", apperr.BadRequest("INVALID_VISIBILITY", "visibility must be PRIVATE, SHARED, or ORG; got %q", vis)
	}
	return v, nil
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func savedObjectSetToAST(rec *SavedObjectSet) (*objstore.ObjectSetDef, error) {
	if rec == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet not found")
	}
	if rec.Kind == SavedObjectSetKindStatic {
		return &objstore.ObjectSetDef{
			Base: &objstore.BaseObjectSet{
				ObjectType: rec.StaticTargetType,
				Static:     true,
				StaticPKs:  append([]string(nil), rec.StaticPKs...),
			},
		}, nil
	}
	if rec.ObjectSet == nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "saved objectSet %q has no AST definition", rec.ID)
	}
	cp := *rec.ObjectSet
	return &cp, nil
}

func (s *Service) validateSavedSetDef(ctx context.Context, c Caller, ont *spec.CompiledOntology, kind string, ast *objstore.ObjectSetDef, staticType string, staticPKs []string) (objstore.SetTargetKind, string, *objstore.ObjectSetDef, []string, error) {
	switch kind {
	case SavedObjectSetKindDynamic:
		if ast == nil {
			return "", "", nil, nil, apperr.BadRequest("INVALID_QUERY", "objectSet AST is required for DYNAMIC saved objectSets")
		}
		expanded, err := s.expandObjectSet(ctx, ont.APIName, c, ast, 0, nil)
		if err != nil {
			return "", "", nil, nil, err
		}
		plan, err := objstore.InspectObjectSet(ont, expanded, nil)
		if err != nil {
			return "", "", nil, nil, queryErr(err)
		}
		return plan.Target.Kind, plan.Target.Name, ast, nil, nil
	case SavedObjectSetKindStatic:
		st := strings.TrimSpace(staticType)
		if st == "" {
			return "", "", nil, nil, apperr.BadRequest("INVALID_QUERY", "staticTargetType is required for STATIC saved objectSets")
		}
		if _, ok := ont.ObjectTypes[st]; !ok {
			return "", "", nil, nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "object type %q not found", st)
		}
		pks := dedupeStrings(staticPKs)
		if len(pks) > MaxStaticObjectSetPKs {
			return "", "", nil, nil, apperr.BadRequest("INVALID_QUERY", "staticPks exceeds maximum limit of %d", MaxStaticObjectSetPKs)
		}
		return objstore.SetTargetObject, st, nil, pks, nil
	default:
		return "", "", nil, nil, apperr.BadRequest("INVALID_QUERY", "kind must be DYNAMIC or STATIC; got %q", kind)
	}
}

// CreateSavedObjectSet creates a permanent saved & shareable ObjectSet owned by caller c.
func (s *Service) CreateSavedObjectSet(ctx context.Context, c Caller, req CreateSavedObjectSetRequest) (*SavedObjectSet, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, apperr.BadRequest("INVALID_BODY", "name is required")
	}
	kind := strings.ToUpper(strings.TrimSpace(req.Kind))
	if kind == "" {
		if req.StaticTargetType != "" {
			kind = SavedObjectSetKindStatic
		} else {
			kind = SavedObjectSetKindDynamic
		}
	}
	shares, err := normalizeShares(req.Shares, c.ID)
	if err != nil {
		return nil, err
	}
	vis, err := normalizeVisibility(req.Visibility, len(shares) > 0)
	if err != nil {
		return nil, err
	}
	resKind, resType, def, pks, err := s.validateSavedSetDef(ctx, c, ont, kind, req.ObjectSet, req.StaticTargetType, req.StaticPKs)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	rec := SavedObjectSet{
		ID:               newSavedObjectSetID(),
		OrgID:            tenant.OrgFrom(ctx),
		Ontology:         ont.APIName,
		Name:             name,
		Description:      strings.TrimSpace(req.Description),
		Tags:             dedupeStrings(req.Tags),
		ProjectID:        strings.TrimSpace(req.ProjectID),
		Kind:             kind,
		ObjectSet:        def,
		StaticTargetType: strings.TrimSpace(req.StaticTargetType),
		StaticPKs:        pks,
		StaticCount:      len(pks),
		ResultKind:       resKind,
		ResultType:       resType,
		Visibility:       vis,
		CreatedBy:        c.ID,
		UpdatedBy:        c.ID,
		CreatedAt:        now,
		UpdatedAt:        now,
		MyRole:           ShareRoleOwner,
		Shares:           shares,
	}
	if err := s.savedObjectSetStore().CreateSavedObjectSet(ctx, rec, shares); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListSavedObjectSets returns all saved ObjectSets visible to caller c on the current ontology.
func (s *Service) ListSavedObjectSets(ctx context.Context, c Caller, f SavedObjectSetFilter) ([]SavedObjectSet, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	all, sharesByID, err := s.savedObjectSetStore().ListSavedObjectSets(ctx, ont.APIName)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(f.Search))
	wantKind := strings.ToUpper(strings.TrimSpace(f.Kind))
	wantVis := strings.ToUpper(strings.TrimSpace(f.Visibility))
	wantProj := strings.TrimSpace(f.ProjectID)
	out := make([]SavedObjectSet, 0, len(all))
	for _, rec := range all {
		shares := sharesByID[rec.ID]
		role := s.effectiveSavedRole(&rec, shares, c)
		if role == "" {
			continue
		}
		if wantKind != "" && rec.Kind != wantKind {
			continue
		}
		if wantVis != "" && rec.Visibility != wantVis {
			continue
		}
		if wantProj != "" && rec.ProjectID != wantProj {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(rec.Name), q) &&
			!strings.Contains(strings.ToLower(rec.Description), q) &&
			!strings.Contains(strings.ToLower(rec.ResultType), q) {
			continue
		}
		rec.MyRole = role
		if s.seesShares(role, c) {
			rec.Shares = shares
		}
		out = append(out, rec)
	}
	return out, nil
}

// GetSavedObjectSet loads one saved ObjectSet visible to caller c.
func (s *Service) GetSavedObjectSet(ctx context.Context, c Caller, id string) (*SavedObjectSet, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.savedObjectSetStore().GetSavedObjectSet(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveSavedRole(rec, shares, c)
	if rec == nil || role == "" {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
	}
	rec.MyRole = role
	if s.seesShares(role, c) {
		rec.Shares = shares
	}
	return rec, nil
}

// UpdateSavedObjectSet modifies a saved ObjectSet (requires EDITOR or OWNER role).
func (s *Service) UpdateSavedObjectSet(ctx context.Context, c Caller, id string, req UpdateSavedObjectSetRequest) (*SavedObjectSet, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.savedObjectSetStore().GetSavedObjectSet(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveSavedRole(rec, shares, c)
	if rec == nil || role == "" {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleEditor) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "editing saved objectSet %q requires EDITOR or OWNER role", id)
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return nil, apperr.BadRequest("INVALID_BODY", "name cannot be empty")
		}
		rec.Name = n
	}
	if req.Description != nil {
		rec.Description = strings.TrimSpace(*req.Description)
	}
	if req.Tags != nil {
		rec.Tags = dedupeStrings(*req.Tags)
	}
	if req.ProjectID != nil {
		rec.ProjectID = strings.TrimSpace(*req.ProjectID)
	}
	if req.Visibility != nil {
		if role != ShareRoleOwner {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "changing saved objectSet visibility requires OWNER role")
		}
		vis, verr := normalizeVisibility(*req.Visibility, len(shares) > 0)
		if verr != nil {
			return nil, verr
		}
		rec.Visibility = vis
	}
	if rec.Kind == SavedObjectSetKindDynamic && req.ObjectSet != nil {
		resKind, resType, def, _, verr := s.validateSavedSetDef(ctx, c, ont, rec.Kind, req.ObjectSet, "", nil)
		if verr != nil {
			return nil, verr
		}
		rec.ObjectSet = def
		rec.ResultKind = resKind
		rec.ResultType = resType
	}
	if rec.Kind == SavedObjectSetKindStatic {
		if req.StaticTargetType != nil {
			rec.StaticTargetType = strings.TrimSpace(*req.StaticTargetType)
		}
		pks := append([]string(nil), rec.StaticPKs...)
		if req.StaticPKs != nil {
			pks = append([]string(nil), (*req.StaticPKs)...)
		}
		if len(req.AddPKs) > 0 {
			pks = append(pks, req.AddPKs...)
		}
		if len(req.RemovePKs) > 0 {
			rm := make(map[string]bool, len(req.RemovePKs))
			for _, k := range req.RemovePKs {
				rm[strings.TrimSpace(k)] = true
			}
			filtered := pks[:0]
			for _, k := range pks {
				if !rm[k] {
					filtered = append(filtered, k)
				}
			}
			pks = filtered
		}
		resKind, resType, _, cleanPKs, verr := s.validateSavedSetDef(ctx, c, ont, rec.Kind, nil, rec.StaticTargetType, pks)
		if verr != nil {
			return nil, verr
		}
		rec.StaticPKs = cleanPKs
		rec.StaticCount = len(cleanPKs)
		rec.ResultKind = resKind
		rec.ResultType = resType
	}
	rec.UpdatedBy = c.ID
	rec.UpdatedAt = time.Now().UTC()
	if err := s.savedObjectSetStore().UpdateSavedObjectSet(ctx, *rec); err != nil {
		return nil, err
	}
	rec.MyRole = role
	if s.seesShares(role, c) {
		rec.Shares = shares
	}
	return rec, nil
}

// DeleteSavedObjectSet permanently deletes a saved ObjectSet (requires OWNER role).
func (s *Service) DeleteSavedObjectSet(ctx context.Context, c Caller, id string) error {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return err
	}
	rec, shares, err := s.savedObjectSetStore().GetSavedObjectSet(ctx, ont.APIName, id)
	if err != nil {
		return err
	}
	role := s.effectiveSavedRole(rec, shares, c)
	if rec == nil || role == "" {
		return apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
	}
	if role != ShareRoleOwner {
		return apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "deleting saved objectSet %q requires OWNER role", id)
	}
	return s.savedObjectSetStore().DeleteSavedObjectSet(ctx, ont.APIName, id)
}

// ListSavedObjectSetShares returns the ACL list of a saved ObjectSet (requires OWNER role).
func (s *Service) ListSavedObjectSetShares(ctx context.Context, c Caller, id string) ([]SavedObjectSetShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.savedObjectSetStore().GetSavedObjectSet(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveSavedRole(rec, shares, c)
	if rec == nil || role == "" {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
	}
	if !s.seesShares(role, c) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "managing shares of saved objectSet %q requires OWNER role", id)
	}
	if shares == nil {
		shares = []SavedObjectSetShare{}
	}
	return shares, nil
}

// ReplaceSavedObjectSetShares atomically replaces the share ACL of a saved ObjectSet (requires OWNER role).
func (s *Service) ReplaceSavedObjectSetShares(ctx context.Context, c Caller, id string, shares []SavedObjectSetShare, visibility string) ([]SavedObjectSetShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, existing, err := s.savedObjectSetStore().GetSavedObjectSet(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveSavedRole(rec, existing, c)
	if rec == nil || role == "" {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", id)
	}
	if role != ShareRoleOwner {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "managing shares of saved objectSet %q requires OWNER role", id)
	}
	norm, err := normalizeShares(shares, c.ID)
	if err != nil {
		return nil, err
	}
	if err := s.savedObjectSetStore().ReplaceSavedObjectSetShares(ctx, ont.APIName, id, norm); err != nil {
		return nil, err
	}
	if strings.TrimSpace(visibility) != "" {
		vis, verr := normalizeVisibility(visibility, len(norm) > 0)
		if verr != nil {
			return nil, verr
		}
		rec.Visibility = vis
		rec.UpdatedBy = c.ID
		rec.UpdatedAt = time.Now().UTC()
		if err := s.savedObjectSetStore().UpdateSavedObjectSet(ctx, *rec); err != nil {
			return nil, err
		}
	} else if len(norm) > 0 && rec.Visibility == SavedVisibilityPrivate {
		rec.Visibility = SavedVisibilityShared
		rec.UpdatedBy = c.ID
		rec.UpdatedAt = time.Now().UTC()
		_ = s.savedObjectSetStore().UpdateSavedObjectSet(ctx, *rec)
	}
	return norm, nil
}
