package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// WorkshopSavedViewShare grants one user or group VIEWER or EDITOR access to a WorkshopSavedView.
type WorkshopSavedViewShare struct {
	GranteeKind string    `json:"granteeKind"` // USER | GROUP
	GranteeID   string    `json:"granteeId"`
	Role        string    `json:"role"` // VIEWER | EDITOR
	CreatedAt   time.Time `json:"createdAt,omitempty"`
}

// WorkshopSavedViewState stores purely declarative filter, geofence, triage-lane, and scalar variable
// state. It MUST NEVER cache object primary keys or row data.
type WorkshopSavedViewState struct {
	Filters         map[string]map[string]string `json:"filters,omitempty"`         // variableName -> fieldName -> value
	SearchTexts     map[string]string            `json:"searchTexts,omitempty"`     // variableName -> search string
	Geofences       map[string]map[string]any    `json:"geofences,omitempty"`       // variableName -> declarative spatial bounds/polygon
	QueueFilter     map[string]any               `json:"queueFilter,omitempty"`     // triage lane / SLA status filter state
	ScalarVariables map[string]any               `json:"scalarVariables,omitempty"` // scalar variableName -> scalar value
}

// WorkshopSavedView represents one row of query.workshop_saved_view plus runtime schema evolution diagnostics.
type WorkshopSavedView struct {
	ID                     string                   `json:"viewId"`
	OrgID                  string                   `json:"orgId,omitempty"`
	Ontology               string                   `json:"ontology"`
	AppName                string                   `json:"appName"`
	PageID                 string                   `json:"pageId,omitempty"`
	Name                   string                   `json:"name"`
	Description            string                   `json:"description,omitempty"`
	Visibility             string                   `json:"visibility"` // PRIVATE | SHARED | ORG
	OwnerID                string                   `json:"ownerId"`
	IsDefault              bool                     `json:"isDefault"`
	OntologyVersion        int64                    `json:"ontologyVersion"`
	CurrentOntologyVersion int64                    `json:"currentOntologyVersion,omitempty"`
	State                  WorkshopSavedViewState   `json:"state"`
	StaleProperties        []string                 `json:"staleProperties,omitempty"`
	SchemaOutdated         bool                     `json:"schemaOutdated,omitempty"`
	MyRole                 string                   `json:"myRole,omitempty"`
	Shares                 []WorkshopSavedViewShare `json:"shares,omitempty"`
	CreatedAt              time.Time                `json:"createdAt"`
	UpdatedAt              time.Time                `json:"updatedAt"`
}

// CreateWorkshopSavedViewRequest creates a zero-cache saved view for a WorkshopApp page.
type CreateWorkshopSavedViewRequest struct {
	AppName     string                   `json:"appName"`
	PageID      string                   `json:"pageId,omitempty"`
	Name        string                   `json:"name"`
	Description string                   `json:"description,omitempty"`
	Visibility  string                   `json:"visibility,omitempty"` // PRIVATE (default) | SHARED | ORG
	IsDefault   bool                     `json:"isDefault,omitempty"`
	State       json.RawMessage          `json:"state"`
	Shares      []WorkshopSavedViewShare `json:"shares,omitempty"`
}

// UpdateWorkshopSavedViewRequest updates a saved view's metadata, default flag, or declarative state.
type UpdateWorkshopSavedViewRequest struct {
	Name        *string          `json:"name,omitempty"`
	Description *string          `json:"description,omitempty"`
	Visibility  *string          `json:"visibility,omitempty"`
	IsDefault   *bool            `json:"isDefault,omitempty"`
	State       *json.RawMessage `json:"state,omitempty"`
}

// WorkshopSavedViewFilter filters saved views listed for the requesting user.
type WorkshopSavedViewFilter struct {
	AppName string
	PageID  string
}

// WorkshopSavedViewStore persists Workshop saved views and their share ACL entries.
type WorkshopSavedViewStore interface {
	CreateWorkshopSavedView(ctx context.Context, rec WorkshopSavedView, shares []WorkshopSavedViewShare) error
	GetWorkshopSavedView(ctx context.Context, ontology, id string) (*WorkshopSavedView, []WorkshopSavedViewShare, error)
	ListWorkshopSavedViews(ctx context.Context, ontology, appName, pageID string) ([]WorkshopSavedView, map[string][]WorkshopSavedViewShare, error)
	UpdateWorkshopSavedView(ctx context.Context, rec WorkshopSavedView) error
	DeleteWorkshopSavedView(ctx context.Context, ontology, id string) error
	ReplaceWorkshopSavedViewShares(ctx context.Context, ontology, id string, shares []WorkshopSavedViewShare) error
}

var forbiddenSavedViewCacheKeys = map[string]bool{
	"rows":               true,
	"items":              true,
	"objects":            true,
	"pks":                true,
	"staticpks":          true,
	"primarykeys":        true,
	"selectedobjectdata": true,
	"cachedresults":      true,
	"records":            true,
}

func newWorkshopSavedViewID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "wsview_" + hex.EncodeToString(b[:])
}

func (s *Service) workshopSavedViewStore() WorkshopSavedViewStore {
	if st, ok := s.objectSetStore().(WorkshopSavedViewStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

// parseAndValidateSavedViewState enforces zero row/PK caching before persisting state_json.
func parseAndValidateSavedViewState(raw json.RawMessage) (WorkshopSavedViewState, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return WorkshopSavedViewState{}, nil
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return WorkshopSavedViewState{}, apperr.BadRequest("INVALID_SAVED_VIEW_STATE", "state must be valid JSON: %v", err)
	}
	if badKey := findForbiddenCacheKey(generic); badKey != "" {
		return WorkshopSavedViewState{}, apperr.BadRequest("SAVED_VIEW_FORBIDDEN_ROW_CACHE",
			"saved view state must only store declarative filter/geofence/scalar state; forbidden data-caching key %q rejected", badKey)
	}
	var st WorkshopSavedViewState
	if err := json.Unmarshal(raw, &st); err != nil {
		return WorkshopSavedViewState{}, apperr.BadRequest("INVALID_SAVED_VIEW_STATE", "invalid saved view state: %v", err)
	}
	return st, nil
}

func findForbiddenCacheKey(v any) string {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if forbiddenSavedViewCacheKeys[strings.ToLower(strings.TrimSpace(k))] {
				return k
			}
			if nested := findForbiddenCacheKey(val); nested != "" {
				return nested
			}
		}
	case []any:
		for _, item := range x {
			if nested := findForbiddenCacheKey(item); nested != "" {
				return nested
			}
		}
	}
	return ""
}

func normalizeSavedViewShares(in []WorkshopSavedViewShare) ([]WorkshopSavedViewShare, error) {
	if len(in) == 0 {
		return []WorkshopSavedViewShare{}, nil
	}
	seen := map[string]bool{}
	out := make([]WorkshopSavedViewShare, 0, len(in))
	for _, sh := range in {
		kind := strings.ToUpper(strings.TrimSpace(sh.GranteeKind))
		if kind != SharePrincipalUser && kind != SharePrincipalGroup {
			return nil, apperr.BadRequest("INVALID_SHARE", "granteeKind must be USER or GROUP")
		}
		id := strings.TrimSpace(sh.GranteeID)
		if id == "" {
			return nil, apperr.BadRequest("INVALID_SHARE", "granteeId is required")
		}
		role := strings.ToUpper(strings.TrimSpace(sh.Role))
		if role == "" {
			role = ShareRoleViewer
		}
		if role != ShareRoleViewer && role != ShareRoleEditor {
			return nil, apperr.BadRequest("INVALID_SHARE", "share role must be VIEWER or EDITOR")
		}
		k := kind + ":" + id
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, WorkshopSavedViewShare{
			GranteeKind: kind,
			GranteeID:   id,
			Role:        role,
			CreatedAt:   sh.CreatedAt,
		})
	}
	return out, nil
}

func callerMatchesWorkshopPolicy(pol *spec.WorkshopAccessPolicy, c Caller) bool {
	if pol == nil || !pol.IsRestricted() {
		return true
	}
	if len(pol.AllowedGroups) > 0 {
		matched := false
		for _, g := range pol.AllowedGroups {
			if slices.Contains(c.Groups, g) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(pol.AllowedRoles) > 0 {
		matched := false
		for _, r := range pol.AllowedRoles {
			if slices.Contains(c.Roles, r) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(pol.RequiredMarkings) > 0 {
		for _, m := range pol.RequiredMarkings {
			if !slices.Contains(c.Markings, m) {
				return false
			}
		}
	}
	return true
}

func (s *Service) checkWorkshopSavedViewAppAccess(ctx context.Context, ont *spec.CompiledOntology, appName, pageID string, c Caller) error {
	if ont != nil && ont.WorkshopApps != nil {
		if app := ont.WorkshopApps[appName]; app != nil {
			if !callerMatchesWorkshopPolicy(app.Access, c) {
				return apperr.New(http.StatusForbidden, "APP_ACCESS_DENIED", "caller is not authorized to access workshop app %q", appName)
			}
			if pageID != "" {
				for _, pg := range app.Pages {
					if pg.ID == pageID && !callerMatchesWorkshopPolicy(pg.Access, c) {
						return apperr.New(http.StatusForbidden, "PAGE_ACCESS_DENIED", "caller is not authorized to access workshop page %q", pageID)
					}
				}
			}
		}
	}
	if s.Compass != nil && ont != nil {
		dec, err := s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindWorkshopApp, ont.APIName, appName, appName)
		if err != nil {
			return err
		}
		if !dec.Allowed {
			return dec.Err()
		}
	}
	return nil
}

func (s *Service) effectiveSavedViewRole(rec *WorkshopSavedView, shares []WorkshopSavedViewShare, c Caller) string {
	if rec == nil {
		return ""
	}
	if c.ID != "" && (c.ID == rec.OwnerID || s.isSavedSetAdmin(c)) {
		return ShareRoleOwner
	}
	best := s.auditorRole(c)
	for _, sh := range shares {
		matched := false
		switch sh.GranteeKind {
		case SharePrincipalUser:
			matched = c.ID != "" && sh.GranteeID == c.ID
		case SharePrincipalGroup:
			matched = slices.Contains(c.Groups, sh.GranteeID)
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

// sanitizeSavedViewAgainstOntology strips removed/renamed filter properties non-blockingly so opening
// a saved view across ontology upgrades never crashes the UI, returning staleProperties for a bilingual banner.
func sanitizeSavedViewAgainstOntology(rec *WorkshopSavedView, ont *spec.CompiledOntology) {
	if rec == nil || ont == nil {
		return
	}
	rec.CurrentOntologyVersion = ont.Version
	app := ont.WorkshopApps[rec.AppName]
	if app == nil || len(rec.State.Filters) == 0 {
		rec.SchemaOutdated = rec.OntologyVersion > 0 && ont.Version > 0 && rec.OntologyVersion != ont.Version
		return
	}
	varByName := map[string]spec.WorkshopVariable{}
	for _, v := range app.Variables {
		varByName[v.Name] = v
	}

	var stale []string
	cleanFilters := make(map[string]map[string]string, len(rec.State.Filters))
	for varName, fieldMap := range rec.State.Filters {
		v, ok := varByName[varName]
		var allowedProps map[string]*spec.Property
		if ok {
			if v.ObjectType != "" {
				if ot := ont.ObjectTypes[v.ObjectType]; ot != nil {
					allowedProps = ot.Properties
				}
			} else if v.InterfaceType != "" {
				if it := ont.InterfaceTypes[v.InterfaceType]; it != nil {
					allowedProps = it.Properties
				}
			}
		}
		if allowedProps == nil {
			// Also allow matching against any objectType if variable was renamed/untyped
			cleanFilters[varName] = fieldMap
			continue
		}
		kept := map[string]string{}
		for fieldName, val := range fieldMap {
			if allowedProps[fieldName] == nil {
				stale = append(stale, varName+"."+fieldName)
				continue
			}
			kept[fieldName] = val
		}
		if len(kept) > 0 {
			cleanFilters[varName] = kept
		}
	}
	sort.Strings(stale)
	rec.State.Filters = cleanFilters
	rec.StaleProperties = stale
	rec.SchemaOutdated = len(stale) > 0 || (rec.OntologyVersion > 0 && ont.Version > 0 && rec.OntologyVersion != ont.Version)
}

// ---------- In-memory WorkshopSavedViewStore on MemObjectSetStore ----------

func (m *MemObjectSetStore) ensureSavedViewMaps() {
	if m.savedViews == nil {
		m.savedViews = map[string]WorkshopSavedView{}
	}
	if m.savedViewShares == nil {
		m.savedViewShares = map[string][]WorkshopSavedViewShare{}
	}
}

func (m *MemObjectSetStore) CreateWorkshopSavedView(ctx context.Context, rec WorkshopSavedView, shares []WorkshopSavedViewShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedViewMaps()
	orgID := tenant.OrgFrom(ctx)
	if rec.IsDefault {
		for k, ex := range m.savedViews {
			if ex.OrgID == orgID && ex.Ontology == rec.Ontology && ex.AppName == rec.AppName && ex.PageID == rec.PageID && ex.OwnerID == rec.OwnerID && ex.IsDefault {
				ex.IsDefault = false
				m.savedViews[k] = ex
			}
		}
	}
	k := orgID + "\x00" + rec.Ontology + "\x00" + rec.ID
	m.savedViews[k] = rec
	m.savedViewShares[k] = append([]WorkshopSavedViewShare(nil), shares...)
	return nil
}

func (m *MemObjectSetStore) GetWorkshopSavedView(ctx context.Context, ontology, id string) (*WorkshopSavedView, []WorkshopSavedViewShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	rec, ok := m.savedViews[k]
	if !ok {
		return nil, nil, apperr.New(http.StatusNotFound, "SAVED_VIEW_NOT_FOUND", "workshop saved view %q not found", id)
	}
	cp := rec
	return &cp, append([]WorkshopSavedViewShare(nil), m.savedViewShares[k]...), nil
}

func (m *MemObjectSetStore) ListWorkshopSavedViews(ctx context.Context, ontology, appName, pageID string) ([]WorkshopSavedView, map[string][]WorkshopSavedViewShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedViewMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var out []WorkshopSavedView
	sharesMap := map[string][]WorkshopSavedViewShare{}
	for k, rec := range m.savedViews {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if appName != "" && rec.AppName != appName {
			continue
		}
		if pageID != "" && rec.PageID != pageID {
			continue
		}
		out = append(out, rec)
		sharesMap[rec.ID] = append([]WorkshopSavedViewShare(nil), m.savedViewShares[k]...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, sharesMap, nil
}

func (m *MemObjectSetStore) UpdateWorkshopSavedView(ctx context.Context, rec WorkshopSavedView) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedViewMaps()
	orgID := tenant.OrgFrom(ctx)
	k := orgID + "\x00" + rec.Ontology + "\x00" + rec.ID
	if _, ok := m.savedViews[k]; !ok {
		return apperr.New(http.StatusNotFound, "SAVED_VIEW_NOT_FOUND", "workshop saved view %q not found", rec.ID)
	}
	if rec.IsDefault {
		for ek, ex := range m.savedViews {
			if ek != k && ex.OrgID == orgID && ex.Ontology == rec.Ontology && ex.AppName == rec.AppName && ex.PageID == rec.PageID && ex.OwnerID == rec.OwnerID && ex.IsDefault {
				ex.IsDefault = false
				m.savedViews[ek] = ex
			}
		}
	}
	m.savedViews[k] = rec
	return nil
}

func (m *MemObjectSetStore) DeleteWorkshopSavedView(ctx context.Context, ontology, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	delete(m.savedViews, k)
	delete(m.savedViewShares, k)
	return nil
}

func (m *MemObjectSetStore) ReplaceWorkshopSavedViewShares(ctx context.Context, ontology, id string, shares []WorkshopSavedViewShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureSavedViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.savedViews[k]; !ok {
		return apperr.New(http.StatusNotFound, "SAVED_VIEW_NOT_FOUND", "workshop saved view %q not found", id)
	}
	m.savedViewShares[k] = append([]WorkshopSavedViewShare(nil), shares...)
	return nil
}

// ---------- PostgreSQL WorkshopSavedViewStore on PGObjectSetStore ----------

func (p *PGObjectSetStore) CreateWorkshopSavedView(ctx context.Context, rec WorkshopSavedView, shares []WorkshopSavedViewShare) error {
	orgID := tenant.OrgFrom(ctx)
	stateRaw, err := json.Marshal(rec.State)
	if err != nil {
		return err
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		if rec.IsDefault {
			if _, err := db.Exec(ctx, `
UPDATE query.workshop_saved_view
SET is_default = FALSE, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND app_name = $3 AND page_id = $4 AND owner_id = $5 AND is_default = TRUE`,
				orgID, rec.Ontology, rec.AppName, rec.PageID, rec.OwnerID); err != nil {
				return err
			}
		}
		if _, err := db.Exec(ctx, `
INSERT INTO query.workshop_saved_view (
  id, org_id, ontology, app_name, page_id, name, description, visibility,
  owner_id, is_default, ontology_version, state_json, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14)`,
			rec.ID, orgID, rec.Ontology, rec.AppName, rec.PageID, rec.Name, rec.Description, rec.Visibility,
			rec.OwnerID, rec.IsDefault, rec.OntologyVersion, string(stateRaw), rec.CreatedAt, rec.UpdatedAt); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.workshop_saved_view_share (view_id, org_id, grantee_kind, grantee_id, role)
VALUES ($1,$2,$3,$4,$5)`,
				rec.ID, orgID, sh.GranteeKind, sh.GranteeID, sh.Role); err != nil {
				return err
			}
		}
		return nil
	})
}

func scanWorkshopSavedViewRow(scan func(dest ...any) error) (WorkshopSavedView, error) {
	var rec WorkshopSavedView
	var stateRaw []byte
	if err := scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.AppName, &rec.PageID, &rec.Name, &rec.Description,
		&rec.Visibility, &rec.OwnerID, &rec.IsDefault, &rec.OntologyVersion, &stateRaw,
		&rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return rec, err
	}
	if len(stateRaw) > 0 {
		_ = json.Unmarshal(stateRaw, &rec.State)
	}
	return rec, nil
}

func (p *PGObjectSetStore) GetWorkshopSavedView(ctx context.Context, ontology, id string) (*WorkshopSavedView, []WorkshopSavedViewShare, error) {
	orgID := tenant.OrgFrom(ctx)
	var rec WorkshopSavedView
	var shares []WorkshopSavedViewShare
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		row := db.QueryRow(ctx, `
SELECT id, org_id, ontology, app_name, page_id, name, description, visibility,
       owner_id, is_default, ontology_version, state_json, created_at, updated_at
FROM query.workshop_saved_view
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		var serr error
		rec, serr = scanWorkshopSavedViewRow(row.Scan)
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "SAVED_VIEW_NOT_FOUND", "workshop saved view %q not found", id)
		}
		if serr != nil {
			return serr
		}
		rows, qerr := db.Query(ctx, `
SELECT grantee_kind, grantee_id, role, created_at
FROM query.workshop_saved_view_share
WHERE org_id = $1 AND view_id = $2
ORDER BY grantee_kind, grantee_id`, orgID, id)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var sh WorkshopSavedViewShare
			if err := rows.Scan(&sh.GranteeKind, &sh.GranteeID, &sh.Role, &sh.CreatedAt); err != nil {
				return err
			}
			shares = append(shares, sh)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	return &rec, shares, nil
}

func (p *PGObjectSetStore) ListWorkshopSavedViews(ctx context.Context, ontology, appName, pageID string) ([]WorkshopSavedView, map[string][]WorkshopSavedViewShare, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []WorkshopSavedView
	sharesMap := map[string][]WorkshopSavedViewShare{}
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, app_name, page_id, name, description, visibility,
       owner_id, is_default, ontology_version, state_json, created_at, updated_at
FROM query.workshop_saved_view
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR app_name = $3)
  AND ($4 = '' OR page_id = $4)
ORDER BY is_default DESC, updated_at DESC`, orgID, ontology, appName, pageID)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			rec, serr := scanWorkshopSavedViewRow(rows.Scan)
			if serr != nil {
				return serr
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
		srows, err := db.Query(ctx, `
SELECT view_id, grantee_kind, grantee_id, role, created_at
FROM query.workshop_saved_view_share
WHERE org_id = $1 AND view_id = ANY($2)
ORDER BY grantee_kind, grantee_id`, orgID, ids)
		if err != nil {
			return err
		}
		defer srows.Close()
		for srows.Next() {
			var vid string
			var sh WorkshopSavedViewShare
			if err := srows.Scan(&vid, &sh.GranteeKind, &sh.GranteeID, &sh.Role, &sh.CreatedAt); err != nil {
				return err
			}
			sharesMap[vid] = append(sharesMap[vid], sh)
		}
		return srows.Err()
	})
	return out, sharesMap, err
}

func (p *PGObjectSetStore) UpdateWorkshopSavedView(ctx context.Context, rec WorkshopSavedView) error {
	orgID := tenant.OrgFrom(ctx)
	stateRaw, err := json.Marshal(rec.State)
	if err != nil {
		return err
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		if rec.IsDefault {
			if _, err := db.Exec(ctx, `
UPDATE query.workshop_saved_view
SET is_default = FALSE, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND app_name = $3 AND page_id = $4 AND owner_id = $5 AND id <> $6 AND is_default = TRUE`,
				orgID, rec.Ontology, rec.AppName, rec.PageID, rec.OwnerID, rec.ID); err != nil {
				return err
			}
		}
		tag, err := db.Exec(ctx, `
UPDATE query.workshop_saved_view
SET name = $4, description = $5, visibility = $6, is_default = $7,
    ontology_version = $8, state_json = $9::jsonb, updated_at = $10
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, rec.Ontology, rec.ID, rec.Name, rec.Description, rec.Visibility, rec.IsDefault,
			rec.OntologyVersion, string(stateRaw), rec.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "SAVED_VIEW_NOT_FOUND", "workshop saved view %q not found", rec.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteWorkshopSavedView(ctx context.Context, ontology, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `DELETE FROM query.workshop_saved_view WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		return err
	})
}

func (p *PGObjectSetStore) ReplaceWorkshopSavedViewShares(ctx context.Context, ontology, id string, shares []WorkshopSavedViewShare) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		if _, err := db.Exec(ctx, `DELETE FROM query.workshop_saved_view_share WHERE org_id = $1 AND view_id = $2`, orgID, id); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.workshop_saved_view_share (view_id, org_id, grantee_kind, grantee_id, role)
VALUES ($1,$2,$3,$4,$5)`,
				id, orgID, sh.GranteeKind, sh.GranteeID, sh.Role); err != nil {
				return err
			}
		}
		_, err := db.Exec(ctx, `UPDATE query.workshop_saved_view SET updated_at = now() WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		return err
	})
}

// ---------- Service Business Methods ----------

// CreateWorkshopSavedView persists a zero-cache saved view for a WorkshopApp page.
func (s *Service) CreateWorkshopSavedView(ctx context.Context, c Caller, req CreateWorkshopSavedViewRequest) (*WorkshopSavedView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	appName := strings.TrimSpace(req.AppName)
	name := strings.TrimSpace(req.Name)
	if appName == "" {
		return nil, apperr.BadRequest("INVALID_SAVED_VIEW", "appName is required")
	}
	if name == "" {
		return nil, apperr.BadRequest("INVALID_SAVED_VIEW", "name is required")
	}
	pageID := strings.TrimSpace(req.PageID)
	if err := s.checkWorkshopSavedViewAppAccess(ctx, ont, appName, pageID, c); err != nil {
		return nil, err
	}
	state, err := parseAndValidateSavedViewState(req.State)
	if err != nil {
		return nil, err
	}
	shares, err := normalizeSavedViewShares(req.Shares)
	if err != nil {
		return nil, err
	}
	vis, err := normalizeVisibility(req.Visibility, len(shares) > 0)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	rec := WorkshopSavedView{
		ID:                     newWorkshopSavedViewID(),
		OrgID:                  tenant.OrgFrom(ctx),
		Ontology:               ont.APIName,
		AppName:                appName,
		PageID:                 pageID,
		Name:                   name,
		Description:            strings.TrimSpace(req.Description),
		Visibility:             vis,
		OwnerID:                c.ID,
		IsDefault:              req.IsDefault,
		OntologyVersion:        ont.Version,
		CurrentOntologyVersion: ont.Version,
		State:                  state,
		MyRole:                 ShareRoleOwner,
		Shares:                 shares,
		CreatedAt:              now,
		UpdatedAt:              now,
	}
	if err := s.workshopSavedViewStore().CreateWorkshopSavedView(ctx, rec, shares); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListWorkshopSavedViews lists saved views visible to the caller, filtered by WorkshopApp access policy.
func (s *Service) ListWorkshopSavedViews(ctx context.Context, c Caller, f WorkshopSavedViewFilter) ([]WorkshopSavedView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	appName := strings.TrimSpace(f.AppName)
	pageID := strings.TrimSpace(f.PageID)
	if appName != "" {
		if err := s.checkWorkshopSavedViewAppAccess(ctx, ont, appName, pageID, c); err != nil {
			return nil, err
		}
	}
	all, sharesMap, err := s.workshopSavedViewStore().ListWorkshopSavedViews(ctx, ont.APIName, appName, pageID)
	if err != nil {
		return nil, err
	}
	out := make([]WorkshopSavedView, 0, len(all))
	for _, rec := range all {
		if err := s.checkWorkshopSavedViewAppAccess(ctx, ont, rec.AppName, rec.PageID, c); err != nil {
			continue
		}
		sh := sharesMap[rec.ID]
		role := s.effectiveSavedViewRole(&rec, sh, c)
		if role == "" {
			continue
		}
		rec.MyRole = role
		if s.seesShares(role, c) {
			rec.Shares = sh
		}
		sanitizeSavedViewAgainstOntology(&rec, ont)
		out = append(out, rec)
	}
	return out, nil
}

// GetWorkshopSavedView resolves one saved view by ID with live viewer authorization & non-blocking schema sanitization.
func (s *Service) GetWorkshopSavedView(ctx context.Context, c Caller, id string) (*WorkshopSavedView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, sh, err := s.workshopSavedViewStore().GetWorkshopSavedView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	if err := s.checkWorkshopSavedViewAppAccess(ctx, ont, rec.AppName, rec.PageID, c); err != nil {
		return nil, err
	}
	role := s.effectiveSavedViewRole(rec, sh, c)
	if role == "" {
		return nil, apperr.New(http.StatusForbidden, "SAVED_VIEW_FORBIDDEN", "caller does not have permission to view saved view %q", id)
	}
	rec.MyRole = role
	if s.seesShares(role, c) {
		rec.Shares = sh
	}
	sanitizeSavedViewAgainstOntology(rec, ont)
	return rec, nil
}

// UpdateWorkshopSavedView updates a saved view's metadata or declarative filter state (owner or EDITOR).
func (s *Service) UpdateWorkshopSavedView(ctx context.Context, c Caller, id string, req UpdateWorkshopSavedViewRequest) (*WorkshopSavedView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, sh, err := s.workshopSavedViewStore().GetWorkshopSavedView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	if err := s.checkWorkshopSavedViewAppAccess(ctx, ont, rec.AppName, rec.PageID, c); err != nil {
		return nil, err
	}
	role := s.effectiveSavedViewRole(rec, sh, c)
	if roleRank(role) < roleRank(ShareRoleEditor) {
		return nil, apperr.New(http.StatusForbidden, "SAVED_VIEW_FORBIDDEN", "EDITOR or OWNER role required to update saved view %q", id)
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return nil, apperr.BadRequest("INVALID_SAVED_VIEW", "name cannot be empty")
		}
		rec.Name = n
	}
	if req.Description != nil {
		rec.Description = strings.TrimSpace(*req.Description)
	}
	if req.Visibility != nil {
		if role != ShareRoleOwner {
			return nil, apperr.New(http.StatusForbidden, "SAVED_VIEW_FORBIDDEN", "only OWNER may change saved view visibility")
		}
		vis, verr := normalizeVisibility(*req.Visibility, len(sh) > 0)
		if verr != nil {
			return nil, verr
		}
		rec.Visibility = vis
	}
	if req.IsDefault != nil {
		rec.IsDefault = *req.IsDefault
	}
	if req.State != nil {
		st, serr := parseAndValidateSavedViewState(*req.State)
		if serr != nil {
			return nil, serr
		}
		rec.State = st
		rec.OntologyVersion = ont.Version
	}
	rec.UpdatedAt = time.Now().UTC()
	if err := s.workshopSavedViewStore().UpdateWorkshopSavedView(ctx, *rec); err != nil {
		return nil, err
	}
	rec.MyRole = role
	if s.seesShares(role, c) {
		rec.Shares = sh
	}
	sanitizeSavedViewAgainstOntology(rec, ont)
	return rec, nil
}

// DeleteWorkshopSavedView deletes a saved view (owner or admin only).
func (s *Service) DeleteWorkshopSavedView(ctx context.Context, c Caller, id string) error {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return err
	}
	rec, sh, err := s.workshopSavedViewStore().GetWorkshopSavedView(ctx, ont.APIName, id)
	if err != nil {
		return err
	}
	if s.effectiveSavedViewRole(rec, sh, c) != ShareRoleOwner {
		return apperr.New(http.StatusForbidden, "SAVED_VIEW_FORBIDDEN", "only OWNER or admin may delete saved view %q", id)
	}
	return s.workshopSavedViewStore().DeleteWorkshopSavedView(ctx, ont.APIName, id)
}

// ListWorkshopSavedViewShares lists ACL shares for a saved view (owner only).
func (s *Service) ListWorkshopSavedViewShares(ctx context.Context, c Caller, id string) ([]WorkshopSavedViewShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, sh, err := s.workshopSavedViewStore().GetWorkshopSavedView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	if !s.seesShares(s.effectiveSavedViewRole(rec, sh, c), c) {
		return nil, apperr.New(http.StatusForbidden, "SAVED_VIEW_FORBIDDEN", "only OWNER may inspect shares of saved view %q", id)
	}
	if sh == nil {
		sh = []WorkshopSavedViewShare{}
	}
	return sh, nil
}

// ReplaceWorkshopSavedViewShares replaces ACL shares and optionally updates visibility (owner only).
func (s *Service) ReplaceWorkshopSavedViewShares(ctx context.Context, c Caller, id string, shares []WorkshopSavedViewShare, visibility string) ([]WorkshopSavedViewShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, existing, err := s.workshopSavedViewStore().GetWorkshopSavedView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	if s.effectiveSavedViewRole(rec, existing, c) != ShareRoleOwner {
		return nil, apperr.New(http.StatusForbidden, "SAVED_VIEW_FORBIDDEN", "only OWNER may modify shares of saved view %q", id)
	}
	norm, err := normalizeSavedViewShares(shares)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(visibility) != "" {
		vis, verr := normalizeVisibility(visibility, len(norm) > 0)
		if verr != nil {
			return nil, verr
		}
		rec.Visibility = vis
		rec.UpdatedAt = time.Now().UTC()
		if err := s.workshopSavedViewStore().UpdateWorkshopSavedView(ctx, *rec); err != nil {
			return nil, err
		}
	}
	if err := s.workshopSavedViewStore().ReplaceWorkshopSavedViewShares(ctx, ont.APIName, id, norm); err != nil {
		return nil, err
	}
	return norm, nil
}

// ---------- HTTP Handlers ----------

func (h *Handler) listWorkshopSavedViews(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := h.Service.ListWorkshopSavedViews(r.Context(), c, WorkshopSavedViewFilter{
		AppName: q.Get("appName"),
		PageID:  q.Get("pageId"),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) createWorkshopSavedView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateWorkshopSavedViewRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.CreateWorkshopSavedView(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) getWorkshopSavedView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	rec, err := h.Service.GetWorkshopSavedView(r.Context(), c, chi.URLParam(r, "viewId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) updateWorkshopSavedView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req UpdateWorkshopSavedViewRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.UpdateWorkshopSavedView(r.Context(), c, chi.URLParam(r, "viewId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) deleteWorkshopSavedView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteWorkshopSavedView(r.Context(), c, chi.URLParam(r, "viewId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listWorkshopSavedViewShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	shares, err := h.Service.ListWorkshopSavedViewShares(r.Context(), c, chi.URLParam(r, "viewId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) replaceWorkshopSavedViewShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		Shares     []WorkshopSavedViewShare `json:"shares"`
		Visibility string                   `json:"visibility,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	shares, err := h.Service.ReplaceWorkshopSavedViewShares(r.Context(), c, chi.URLParam(r, "viewId"), body.Shares, body.Visibility)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}
