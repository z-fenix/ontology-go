package oms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxCompassFolderDepth limits Compass folder nesting to 8 levels (depth 1 = root, depth 8 = deepest leaf).
	MaxCompassFolderDepth = 8
	// CompassTrashRetentionDays is the default retention window before trashed Compass folders are swept.
	CompassTrashRetentionDays = 30
)

var validProjectSlugRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,63}$`)

// ProjectMember assigns a role inside a Compass project space.
type ProjectMember struct {
	Principal string `json:"principal"` // username or group name
	Role      string `json:"role"`      // OWNER | EDITOR | VIEWER
}

// CompassProject is a governed enterprise workspace/folder grouping ontologies, pipelines, Workshop apps,
// workflows, and Media Sets with up to 8 levels of nesting and monotonic CBAC markings inheritance.
type CompassProject struct {
	ID                      string            `json:"id"`
	OrgID                   string            `json:"orgId"`
	ParentID                string            `json:"parentId,omitempty"`
	Slug                    string            `json:"slug"`
	DisplayName             string            `json:"displayName"`
	Description             string            `json:"description,omitempty"`
	Classification          string            `json:"classification"`          // own: PUBLIC | INTERNAL | CONFIDENTIAL | RESTRICTED
	EffectiveClassification string            `json:"effectiveClassification"` // monotonic max(ancestors, self)
	Markings                []string          `json:"markings"`                // own declared CBAC markings
	InheritedMarkings       []string          `json:"inheritedMarkings"`       // union(ancestors.markings)
	EffectiveMarkings       []string          `json:"effectiveMarkings"`       // monotonic union(ancestors.markings, self.markings)
	Depth                   int               `json:"depth"`                   // 1..8
	PathSlugs               []string          `json:"pathSlugs"`               // ["root-slug", ..., "self-slug"]
	Members                 []ProjectMember   `json:"members"`
	ResourceCount           int               `json:"resourceCount"`
	Resources               []ProjectResource `json:"resources,omitempty"`
	CreatedBy               string            `json:"createdBy,omitempty"`
	CreatedAt               time.Time         `json:"createdAt"`
	UpdatedAt               time.Time         `json:"updatedAt"`
	TrashedAt               *time.Time        `json:"trashedAt,omitempty"`
	TrashedBy               string            `json:"trashedBy,omitempty"`
	PurgeAfter              *time.Time        `json:"purgeAfter,omitempty"`
	DaysRemaining           int               `json:"daysRemaining,omitempty"`
}

// ProjectResource mounts one platform asset into a Compass project catalog.
type ProjectResource struct {
	ID           string         `json:"id"`
	OrgID        string         `json:"orgId"`
	ProjectID    string         `json:"projectId"`
	ResourceKind string         `json:"resourceKind"` // ONTOLOGY | PIPELINE | WORKSHOP_APP | AGENT_WORKFLOW | MEDIA_SET | QUIVER_ANALYSIS | LIVE_REPORT
	Ontology     string         `json:"ontology,omitempty"`
	ResourceID   string         `json:"resourceId"`
	DisplayName  string         `json:"displayName"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	AddedBy      string         `json:"addedBy,omitempty"`
	CreatedAt    time.Time      `json:"createdAt"`
	TrashedAt    *time.Time     `json:"trashedAt,omitempty"`
	TrashedBy    string         `json:"trashedBy,omitempty"`
	PurgeAfter   *time.Time     `json:"purgeAfter,omitempty"`
}

// CompassStore manages Compass project spaces and mounted resources in PostgreSQL with PG 19 RLS.
type CompassStore struct {
	Pool *pgxpool.Pool
}

// NewCompassStore constructs a PostgreSQL-backed CompassStore.
func NewCompassStore(pool *pgxpool.Pool) *CompassStore {
	return &CompassStore{Pool: pool}
}

// SetCompassStore attaches the Compass project space store to the OMS Handler.
func (h *Handler) SetCompassStore(cs *CompassStore) {
	h.compass = cs
}

func (h *Handler) requireCompass(w http.ResponseWriter, r *http.Request) bool {
	if h.compass == nil || h.compass.Pool == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "COMPASS_UNAVAILABLE", "Compass project store is not configured"))
		return false
	}
	return true
}

func classificationRank(c string) int {
	switch strings.ToUpper(strings.TrimSpace(c)) {
	case "PUBLIC":
		return 0
	case "", "INTERNAL":
		return 1
	case "CONFIDENTIAL":
		return 2
	case "RESTRICTED":
		return 3
	default:
		return 1
	}
}

func maxClassification(a, b string) string {
	if classificationRank(b) > classificationRank(a) {
		return strings.ToUpper(strings.TrimSpace(b))
	}
	if strings.TrimSpace(a) == "" {
		return "INTERNAL"
	}
	return strings.ToUpper(strings.TrimSpace(a))
}

func (h *Handler) listProjects(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	projects, err := h.compass.ListProjects(r.Context(), p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (h *Handler) upsertProject(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	var in struct {
		ID             string          `json:"id"`
		ParentID       string          `json:"parentId"`
		Slug           string          `json:"slug"`
		DisplayName    string          `json:"displayName"`
		Description    string          `json:"description"`
		Classification string          `json:"classification"`
		Markings       []string        `json:"markings"`
		Members        []ProjectMember `json:"members"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	just := requestJustificationHeader(r)
	saved, err := h.compass.UpsertProjectWithPrincipal(r.Context(), CompassProject{
		ID:             strings.TrimSpace(in.ID),
		ParentID:       strings.TrimSpace(in.ParentID),
		Slug:           strings.TrimSpace(in.Slug),
		DisplayName:    strings.TrimSpace(in.DisplayName),
		Description:    strings.TrimSpace(in.Description),
		Classification: strings.ToUpper(strings.TrimSpace(in.Classification)),
		Markings:       in.Markings,
		Members:        in.Members,
		CreatedBy:      p.ID,
	}, p, just)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) updateProject(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	projectRef := chi.URLParam(r, "projectId")
	p := principalFrom(r)
	existing, err := h.compass.GetProject(r.Context(), projectRef, p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in struct {
		ParentID       *string          `json:"parentId"`
		Slug           *string          `json:"slug"`
		DisplayName    *string          `json:"displayName"`
		Description    *string          `json:"description"`
		Classification *string          `json:"classification"`
		Markings       *[]string        `json:"markings"`
		Members        *[]ProjectMember `json:"members"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	next := *existing
	if in.ParentID != nil {
		next.ParentID = strings.TrimSpace(*in.ParentID)
	}
	if in.Slug != nil && strings.TrimSpace(*in.Slug) != "" {
		next.Slug = strings.TrimSpace(*in.Slug)
	}
	if in.DisplayName != nil {
		next.DisplayName = strings.TrimSpace(*in.DisplayName)
	}
	if in.Description != nil {
		next.Description = strings.TrimSpace(*in.Description)
	}
	if in.Classification != nil {
		next.Classification = strings.ToUpper(strings.TrimSpace(*in.Classification))
	}
	if in.Markings != nil {
		next.Markings = *in.Markings
	}
	if in.Members != nil {
		next.Members = *in.Members
	}
	saved, err := h.compass.UpsertProjectWithPrincipal(r.Context(), next, p, requestJustificationHeader(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) getProject(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	proj, err := h.compass.GetProject(r.Context(), chi.URLParam(r, "projectId"), p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	proj.Resources = usableResources(p, proj.Resources)
	proj.ResourceCount = len(proj.Resources)
	httpx.WriteJSON(w, http.StatusOK, proj)
}

func (h *Handler) deleteProject(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "projectId")
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("permanent")), "true") {
		just := audit.JustificationFromHeaders(r.Header)
		if err := h.compass.PermanentPurgeProject(r.Context(), id, p.ID, just, p.Roles, p.Markings); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id, "permanent": true})
		return
	}
	// Caller must satisfy effectiveMarkings across the entire ancestor chain before moving to trash.
	if _, err := h.compass.GetProject(r.Context(), id, p.Markings); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	purgeAfter, err := h.compass.SoftDeleteLeafProject(r.Context(), id, p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"deleted":    id,
		"trashed":    true,
		"purgeAfter": purgeAfter,
	})
}

func (h *Handler) listProjectResources(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	// Loading the project enforces effectiveMarkings across the full ancestor chain.
	proj, err := h.compass.GetProject(r.Context(), chi.URLParam(r, "projectId"), p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"resources": usableResources(p, proj.Resources)})
}

// usableResources drops the resources of ontologies that the caller's application may not use.
func usableResources(p auth.Principal, list []ProjectResource) []ProjectResource {
	return slices.DeleteFunc(list, func(res ProjectResource) bool { return res.Ontology != "" && !p.MayUseOntology(res.Ontology) })
}

func (h *Handler) mountProjectResource(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	var in struct {
		ResourceKind string         `json:"resourceKind"`
		Ontology     string         `json:"ontology"`
		ResourceID   string         `json:"resourceId"`
		DisplayName  string         `json:"displayName"`
		Metadata     map[string]any `json:"metadata"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	projectID := chi.URLParam(r, "projectId")
	if _, err := h.compass.GetProject(r.Context(), projectID, p.Markings); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if ont := strings.TrimSpace(in.Ontology); ont != "" && !p.MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	saved, err := h.compass.MountResource(r.Context(), ProjectResource{
		ProjectID:    projectID,
		ResourceKind: strings.ToUpper(strings.TrimSpace(in.ResourceKind)),
		Ontology:     strings.TrimSpace(in.Ontology),
		ResourceID:   strings.TrimSpace(in.ResourceID),
		DisplayName:  strings.TrimSpace(in.DisplayName),
		Metadata:     in.Metadata,
		AddedBy:      p.ID,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, saved)
}

func (h *Handler) unmountProjectResource(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	projectID := chi.URLParam(r, "projectId")
	if _, err := h.compass.GetProject(r.Context(), projectID, p.Markings); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	resID := chi.URLParam(r, "resourceRowId")
	if err := h.compass.UnmountResource(r.Context(), projectID, resID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": resID})
}

func loadAllTenantProjectsTx(ctx context.Context, tx pgx.Tx, orgID string, forUpdate bool) ([]CompassProject, error) {
	return loadTenantProjectsTx(ctx, tx, orgID, forUpdate, false)
}

func loadTenantProjectsTx(ctx context.Context, tx pgx.Tx, orgID string, forUpdate, includeTrashed bool) ([]CompassProject, error) {
	whereTrash := "AND p.trashed_at IS NULL"
	if includeTrashed {
		whereTrash = ""
	}
	q := `
SELECT p.id, p.org_id, COALESCE(p.parent_id, ''), p.slug, p.display_name, p.description, p.classification,
       p.markings, p.members, p.created_by, p.created_at, p.updated_at, p.trashed_at, p.trashed_by, p.purge_after,
       COALESCE((SELECT count(*) FROM oms.project_resource r WHERE r.project_id = p.id AND r.org_id = p.org_id AND r.trashed_at IS NULL), 0) AS res_count
FROM oms.project p
WHERE p.org_id = $1 ` + whereTrash + `
ORDER BY p.updated_at DESC`
	if forUpdate {
		q = `
SELECT p.id, p.org_id, COALESCE(p.parent_id, ''), p.slug, p.display_name, p.description, p.classification,
       p.markings, p.members, p.created_by, p.created_at, p.updated_at, p.trashed_at, p.trashed_by, p.purge_after, 0 AS res_count
FROM oms.project p
WHERE p.org_id = $1 ` + whereTrash + `
FOR UPDATE`
	}
	rows, err := tx.Query(ctx, q, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CompassProject, 0)
	for rows.Next() {
		var cp CompassProject
		var membersRaw []byte
		if err := rows.Scan(&cp.ID, &cp.OrgID, &cp.ParentID, &cp.Slug, &cp.DisplayName, &cp.Description, &cp.Classification,
			&cp.Markings, &membersRaw, &cp.CreatedBy, &cp.CreatedAt, &cp.UpdatedAt,
			&cp.TrashedAt, &cp.TrashedBy, &cp.PurgeAfter, &cp.ResourceCount); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(membersRaw, &cp.Members)
		if cp.Members == nil {
			cp.Members = []ProjectMember{}
		}
		cp.Markings = authz.NormalizeMarkings(cp.Markings)
		if cp.Markings == nil {
			cp.Markings = []string{}
		}
		out = append(out, cp)
	}
	return out, rows.Err()
}

// enrichProjectHierarchy resolves depth, pathSlugs, inheritedMarkings, monotonic union effectiveMarkings,
// and monotonic max effectiveClassification for every project in the tenant tree.
func enrichProjectHierarchy(projects []CompassProject) map[string]CompassProject {
	byID := make(map[string]CompassProject, len(projects))
	for _, p := range projects {
		byID[p.ID] = p
	}
	resolved := make(map[string]CompassProject, len(projects))
	var resolve func(id string, visiting map[string]bool) (CompassProject, bool)
	resolve = func(id string, visiting map[string]bool) (CompassProject, bool) {
		if done, ok := resolved[id]; ok {
			return done, true
		}
		p, ok := byID[id]
		if !ok || visiting[id] {
			return CompassProject{}, false
		}
		visiting[id] = true
		defer delete(visiting, id)

		p.InheritedMarkings = []string{}
		p.EffectiveMarkings = authz.NormalizeMarkings(p.Markings)
		if p.EffectiveMarkings == nil {
			p.EffectiveMarkings = []string{}
		}
		p.EffectiveClassification = maxClassification("PUBLIC", p.Classification)
		p.Depth = 1
		p.PathSlugs = []string{p.Slug}

		if p.ParentID != "" {
			anc, aok := resolve(p.ParentID, visiting)
			if !aok {
				return CompassProject{}, false
			}
			p.Depth = anc.Depth + 1
			p.PathSlugs = append(append([]string(nil), anc.PathSlugs...), p.Slug)
			p.InheritedMarkings = append([]string(nil), anc.EffectiveMarkings...)
			if p.InheritedMarkings == nil {
				p.InheritedMarkings = []string{}
			}
			combined := make([]string, 0, len(anc.EffectiveMarkings)+len(p.Markings))
			combined = append(combined, anc.EffectiveMarkings...)
			combined = append(combined, p.Markings...)
			p.EffectiveMarkings = authz.NormalizeMarkings(combined)
			if p.EffectiveMarkings == nil {
				p.EffectiveMarkings = []string{}
			}
			p.EffectiveClassification = maxClassification(anc.EffectiveClassification, p.Classification)
		}
		resolved[id] = p
		return p, true
	}

	for _, p := range projects {
		_, _ = resolve(p.ID, map[string]bool{})
	}
	return resolved
}

func maxSubtreeHeightBelow(nodeID string, byID map[string]CompassProject) int {
	children := map[string][]string{}
	for _, p := range byID {
		if p.ParentID != "" {
			children[p.ParentID] = append(children[p.ParentID], p.ID)
		}
	}
	var walk func(id string, seen map[string]bool) int
	walk = func(id string, seen map[string]bool) int {
		if seen[id] {
			return 0
		}
		seen[id] = true
		defer delete(seen, id)
		best := 0
		for _, ch := range children[id] {
			h := 1 + walk(ch, seen)
			if h > best {
				best = h
			}
		}
		return best
	}
	return walk(nodeID, map[string]bool{})
}

func (s *CompassStore) ListProjects(ctx context.Context, callerMarks []string) ([]CompassProject, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	var raw []CompassProject
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var lerr error
		raw, lerr = loadAllTenantProjectsTx(ctx, tx, orgID, false)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	resolved := enrichProjectHierarchy(raw)
	out := make([]CompassProject, 0, len(raw))
	for _, item := range raw {
		cp, ok := resolved[item.ID]
		if !ok {
			continue
		}
		if !authz.SatisfiesMarkings(normMarks, cp.EffectiveMarkings) {
			continue
		}
		out = append(out, cp)
	}
	// Sort by hierarchical path so parent folders precede children deterministically.
	sort.Slice(out, func(i, j int) bool {
		pi := strings.Join(out[i].PathSlugs, "/")
		pj := strings.Join(out[j].PathSlugs, "/")
		if pi != pj {
			return pi < pj
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

func (s *CompassStore) GetProject(ctx context.Context, idOrSlug string, callerMarks []string) (*CompassProject, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	var raw []CompassProject
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var lerr error
		raw, lerr = loadAllTenantProjectsTx(ctx, tx, orgID, false)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	resolved := enrichProjectHierarchy(raw)
	var found *CompassProject
	for _, item := range raw {
		if item.ID == idOrSlug || item.Slug == idOrSlug {
			if cp, ok := resolved[item.ID]; ok {
				cpCopy := cp
				found = &cpCopy
			}
			break
		}
	}
	if found == nil || !authz.SatisfiesMarkings(normMarks, found.EffectiveMarkings) {
		return nil, apperr.NotFound("project %q not found", idOrSlug)
	}
	res, err := s.ListResources(ctx, found.ID)
	if err != nil {
		return nil, err
	}
	found.Resources = res
	found.ResourceCount = len(res)
	return found, nil
}

func requestJustificationHeader(r *http.Request) string {
	if r == nil {
		return ""
	}
	if j := strings.TrimSpace(r.Header.Get(auth.HeaderJustification)); j != "" {
		return j
	}
	return strings.TrimSpace(r.Header.Get(audit.HeaderJustification))
}

func (s *CompassStore) UpsertProject(ctx context.Context, proj CompassProject, callerMarks []string) (*CompassProject, error) {
	return s.UpsertProjectWithPrincipal(ctx, proj, auth.Principal{ID: proj.CreatedBy, Markings: callerMarks}, "")
}

func (s *CompassStore) UpsertProjectWithPrincipal(ctx context.Context, proj CompassProject, principal auth.Principal, justification string) (*CompassProject, error) {
	callerMarks := principal.Markings
	if !validProjectSlugRe.MatchString(proj.Slug) {
		return nil, apperr.BadRequest("INVALID_PROJECT_SLUG", "slug %q must match %s", proj.Slug, validProjectSlugRe.String())
	}
	if proj.DisplayName == "" {
		proj.DisplayName = proj.Slug
	}
	switch proj.Classification {
	case "", "INTERNAL":
		proj.Classification = "INTERNAL"
	case "PUBLIC", "CONFIDENTIAL", "RESTRICTED":
	default:
		return nil, apperr.BadRequest("INVALID_CLASSIFICATION", "classification must be PUBLIC, INTERNAL, CONFIDENTIAL, or RESTRICTED")
	}
	normCaller := authz.NormalizeMarkings(callerMarks)
	marks := authz.NormalizeMarkings(proj.Markings)
	if len(marks) > 0 && !authz.SatisfiesMarkings(normCaller, marks) {
		return nil, apperr.New(http.StatusForbidden, "MARKING_NOT_HELD", "caller lacks required markings %v", marks)
	}
	if marks == nil {
		marks = []string{}
	}
	members := proj.Members
	if len(members) == 0 && proj.CreatedBy != "" {
		members = []ProjectMember{{Principal: proj.CreatedBy, Role: "OWNER"}}
	}
	if members == nil {
		members = []ProjectMember{}
	}
	membersJSON, _ := json.Marshal(members)
	orgID := tenant.OrgFrom(ctx)
	var savedID string

	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		existingRows, lerr := loadAllTenantProjectsTx(ctx, tx, orgID, true)
		if lerr != nil {
			return lerr
		}
		resolved := enrichProjectHierarchy(existingRows)
		byID := make(map[string]CompassProject, len(existingRows))
		bySlug := make(map[string]CompassProject, len(existingRows))
		for _, row := range existingRows {
			byID[row.ID] = row
			bySlug[row.Slug] = row
		}

		// Determine if we are updating an existing node (matched by ID or org_id+slug).
		var existingTarget *CompassProject
		if proj.ID != "" {
			if cur, ok := byID[proj.ID]; ok {
				cp := cur
				existingTarget = &cp
			}
		}
		if existingTarget == nil {
			if cur, ok := bySlug[proj.Slug]; ok {
				cp := cur
				existingTarget = &cp
			}
		}
		targetID := proj.ID
		var removedMarks []string
		if existingTarget != nil {
			targetID = existingTarget.ID
			if resolvedCur, ok := resolved[existingTarget.ID]; ok {
				if !authz.SatisfiesMarkings(normCaller, resolvedCur.EffectiveMarkings) {
					return apperr.NotFound("project %q not found", proj.Slug)
				}
			}
			var derr error
			removedMarks, derr = authz.CheckDeclassificationAuthority(principal, existingTarget.Markings, marks, justification)
			if derr != nil {
				return derr
			}
		}
		if targetID == "" {
			targetID = "proj_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		}

		// Validate parentId (existence, caller clearance over ancestor chain, cycle detection, and <=8 depth).
		var resolvedParentID *string
		if parentRef := strings.TrimSpace(proj.ParentID); parentRef != "" {
			var parentNode *CompassProject
			if cur, ok := byID[parentRef]; ok {
				cp := cur
				parentNode = &cp
			} else if cur, ok := bySlug[parentRef]; ok {
				cp := cur
				parentNode = &cp
			}
			if parentNode == nil {
				return apperr.NotFound("parent project %q not found", parentRef)
			}
			resolvedParent, ok := resolved[parentNode.ID]
			if !ok || !authz.SatisfiesMarkings(normCaller, resolvedParent.EffectiveMarkings) {
				return apperr.NotFound("parent project %q not found", parentRef)
			}

			// Walk ancestor chain of parentNode to detect cycles (A -> ... -> targetID -> ... -> parentNode).
			if parentNode.ID == targetID {
				return apperr.BadRequest("FOLDER_CYCLE_DETECTED", "folder %q cannot be its own parent", proj.Slug)
			}
			curID := parentNode.ParentID
			visited := map[string]bool{parentNode.ID: true}
			for curID != "" {
				if curID == targetID {
					return apperr.BadRequest("FOLDER_CYCLE_DETECTED", "moving folder %q under %q would create a cycle", proj.Slug, parentNode.Slug)
				}
				if visited[curID] {
					break
				}
				visited[curID] = true
				anc, exists := byID[curID]
				if !exists {
					break
				}
				curID = anc.ParentID
			}

			// Depth check including any subtree already attached under targetID.
			subtreeHeight := 0
			if existingTarget != nil {
				subtreeHeight = maxSubtreeHeightBelow(targetID, byID)
			}
			if resolvedParent.Depth+1+subtreeHeight > MaxCompassFolderDepth {
				return apperr.BadRequest("FOLDER_DEPTH_EXCEEDED",
					"Compass folder hierarchy depth %d exceeds maximum allowed depth of %d levels",
					resolvedParent.Depth+1+subtreeHeight, MaxCompassFolderDepth)
			}

			// Caller must hold union(parent.EffectiveMarkings, self.Markings).
			unionMarks := append(append([]string(nil), resolvedParent.EffectiveMarkings...), marks...)
			if !authz.SatisfiesMarkings(normCaller, authz.NormalizeMarkings(unionMarks)) {
				return apperr.New(http.StatusForbidden, "MARKING_NOT_HELD", "caller lacks required inherited markings %v", unionMarks)
			}
			pid := parentNode.ID
			resolvedParentID = &pid
		}

		if existingTarget != nil {
			err := tx.QueryRow(ctx, `
UPDATE oms.project
SET parent_id = $3,
    slug = $4,
    display_name = $5,
    description = $6,
    classification = $7,
    markings = $8,
    members = $9::jsonb,
    updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id`,
				orgID, targetID, resolvedParentID, proj.Slug, proj.DisplayName, proj.Description,
				proj.Classification, marks, string(membersJSON),
			).Scan(&savedID)
			if err != nil {
				if isUniqueViolation(err) {
					return apperr.Conflict("PROJECT_SLUG_EXISTS", "project slug %q already exists", proj.Slug)
				}
				return err
			}
			if len(removedMarks) > 0 {
				if _, cerr := audit.AppendCheckpointEventTx(ctx, tx, audit.CheckpointEventInput{
					OrgID:         orgID,
					ScopeKind:     "MARKING_DECLASSIFY",
					Actor:         principal.ID,
					ActorRoles:    principal.Roles,
					ResourceType:  "CompassProject",
					ResourceID:    savedID,
					ActionName:    "compass.project.declassify",
					Justification: strings.TrimSpace(justification),
					Outcome:       "ALLOWED",
					Metadata: map[string]any{
						"eventType":       "MARKING_DECLASSIFY",
						"projectSlug":     proj.Slug,
						"beforeMarkings":  authz.NormalizeMarkings(existingTarget.Markings),
						"afterMarkings":   marks,
						"removedMarkings": removedMarks,
					},
				}); cerr != nil {
					return cerr
				}
			}
			return nil
		}

		err := tx.QueryRow(ctx, `
INSERT INTO oms.project
  (id, org_id, parent_id, slug, display_name, description, classification, markings, members, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10)
ON CONFLICT (org_id, slug) WHERE trashed_at IS NULL DO UPDATE SET
  parent_id = EXCLUDED.parent_id,
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  classification = EXCLUDED.classification,
  markings = EXCLUDED.markings,
  members = EXCLUDED.members,
  updated_at = now()
RETURNING id`,
			targetID, orgID, resolvedParentID, proj.Slug, proj.DisplayName, proj.Description,
			proj.Classification, marks, string(membersJSON), proj.CreatedBy,
		).Scan(&savedID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetProject(ctx, savedID, normCaller)
}

func (s *CompassStore) DeleteProject(ctx context.Context, idOrSlug string) error {
	_, err := s.SoftDeleteLeafProject(ctx, idOrSlug, "")
	return err
}

func (s *CompassStore) ListResources(ctx context.Context, projectID string) ([]ProjectResource, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []ProjectResource{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT r.id, r.org_id, r.project_id, r.resource_kind, r.ontology, r.resource_id, r.display_name, r.metadata, r.added_by, r.created_at
FROM oms.project_resource r
JOIN oms.project p ON p.id = r.project_id AND p.org_id = r.org_id
WHERE r.org_id = $1 AND (r.project_id = $2 OR p.slug = $2)
  AND r.trashed_at IS NULL AND p.trashed_at IS NULL
ORDER BY r.created_at DESC`, orgID, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pr ProjectResource
			var metaRaw []byte
			if err := rows.Scan(&pr.ID, &pr.OrgID, &pr.ProjectID, &pr.ResourceKind, &pr.Ontology, &pr.ResourceID,
				&pr.DisplayName, &metaRaw, &pr.AddedBy, &pr.CreatedAt); err != nil {
				return err
			}
			if len(metaRaw) > 0 && string(metaRaw) != "{}" {
				_ = json.Unmarshal(metaRaw, &pr.Metadata)
			}
			out = append(out, pr)
		}
		return rows.Err()
	})
	return out, err
}

func (s *CompassStore) MountResource(ctx context.Context, res ProjectResource) (*ProjectResource, error) {
	switch res.ResourceKind {
	case compassguard.KindOntology, compassguard.KindPipeline, compassguard.KindWorkshopApp,
		compassguard.KindAgentWorkflow, compassguard.KindMediaSet, compassguard.KindQuiverAnalysis,
		compassguard.KindLiveReport:
	default:
		return nil, apperr.BadRequest("INVALID_RESOURCE_KIND", "unsupported resourceKind %q", res.ResourceKind)
	}
	if res.ResourceID == "" {
		return nil, apperr.BadRequest("MISSING_RESOURCE_ID", "resourceId is required")
	}
	if res.DisplayName == "" {
		res.DisplayName = res.ResourceID
	}
	metaJSON := []byte("{}")
	if len(res.Metadata) > 0 {
		if b, err := json.Marshal(res.Metadata); err == nil {
			metaJSON = b
		}
	}
	orgID := tenant.OrgFrom(ctx)
	rowID := "pres_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	var out ProjectResource
	var outMeta []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var resolvedProjID string
		err := tx.QueryRow(ctx, `SELECT id FROM oms.project WHERE org_id = $1 AND (id = $2 OR slug = $2) AND trashed_at IS NULL LIMIT 1`,
			orgID, res.ProjectID).Scan(&resolvedProjID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("project %q not found", res.ProjectID)
		}
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
INSERT INTO oms.project_resource
  (id, org_id, project_id, resource_kind, ontology, resource_id, display_name, metadata, added_by, trashed_at, trashed_by, purge_after)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, NULL, '', NULL)
ON CONFLICT (org_id, project_id, resource_kind, resource_id) DO UPDATE SET
  ontology = EXCLUDED.ontology,
  display_name = EXCLUDED.display_name,
  metadata = EXCLUDED.metadata,
  trashed_at = NULL,
  trashed_by = '',
  purge_after = NULL
RETURNING id, org_id, project_id, resource_kind, ontology, resource_id, display_name, metadata, added_by, created_at`,
			rowID, orgID, resolvedProjID, res.ResourceKind, res.Ontology, res.ResourceID, res.DisplayName, string(metaJSON), res.AddedBy,
		).Scan(&out.ID, &out.OrgID, &out.ProjectID, &out.ResourceKind, &out.Ontology, &out.ResourceID,
			&out.DisplayName, &outMeta, &out.AddedBy, &out.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(outMeta) > 0 && string(outMeta) != "{}" {
		_ = json.Unmarshal(outMeta, &out.Metadata)
	}
	return &out, nil
}

func (s *CompassStore) UnmountResource(ctx context.Context, projectID, resourceRowID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM oms.project_resource
WHERE org_id = $1 AND id = $2
  AND project_id IN (SELECT id FROM oms.project WHERE org_id = $1 AND (id = $3 OR slug = $3))`,
			orgID, resourceRowID, projectID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("project resource %q not found", resourceRowID)
		}
		return nil
	})
}
