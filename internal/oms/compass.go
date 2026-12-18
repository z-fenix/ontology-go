package oms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

var validProjectSlugRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,63}$`)

// ProjectMember assigns a role inside a Compass project space.
type ProjectMember struct {
	Principal string `json:"principal"` // username or group name
	Role      string `json:"role"`      // OWNER | EDITOR | VIEWER
}

// CompassProject is a governed enterprise workspace grouping ontologies, pipelines, Workshop apps, workflows, and Media Sets.
type CompassProject struct {
	ID             string            `json:"id"`
	OrgID          string            `json:"orgId"`
	Slug           string            `json:"slug"`
	DisplayName    string            `json:"displayName"`
	Description    string            `json:"description,omitempty"`
	Classification string            `json:"classification"` // PUBLIC | INTERNAL | CONFIDENTIAL | RESTRICTED
	Markings       []string          `json:"markings"`
	Members        []ProjectMember   `json:"members"`
	ResourceCount  int               `json:"resourceCount"`
	Resources      []ProjectResource `json:"resources,omitempty"`
	CreatedBy      string            `json:"createdBy,omitempty"`
	CreatedAt      time.Time         `json:"createdAt"`
	UpdatedAt      time.Time         `json:"updatedAt"`
}

// ProjectResource mounts one platform asset into a Compass project catalog.
type ProjectResource struct {
	ID           string         `json:"id"`
	OrgID        string         `json:"orgId"`
	ProjectID    string         `json:"projectId"`
	ResourceKind string         `json:"resourceKind"` // ONTOLOGY | PIPELINE | WORKSHOP_APP | AGENT_WORKFLOW | MEDIA_SET | QUIVER_ANALYSIS
	Ontology     string         `json:"ontology,omitempty"`
	ResourceID   string         `json:"resourceId"`
	DisplayName  string         `json:"displayName"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	AddedBy      string         `json:"addedBy,omitempty"`
	CreatedAt    time.Time      `json:"createdAt"`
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
	saved, err := h.compass.UpsertProject(r.Context(), CompassProject{
		ID:             strings.TrimSpace(in.ID),
		Slug:           strings.TrimSpace(in.Slug),
		DisplayName:    strings.TrimSpace(in.DisplayName),
		Description:    strings.TrimSpace(in.Description),
		Classification: strings.ToUpper(strings.TrimSpace(in.Classification)),
		Markings:       in.Markings,
		Members:        in.Members,
		CreatedBy:      p.ID,
	}, p.Markings)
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
	id := chi.URLParam(r, "projectId")
	if err := h.compass.DeleteProject(r.Context(), id); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *Handler) listProjectResources(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	// Loading the project applies its markings: its resources are as restricted as the project.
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
	if ont := strings.TrimSpace(in.Ontology); ont != "" && !p.MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	saved, err := h.compass.MountResource(r.Context(), ProjectResource{
		ProjectID:    chi.URLParam(r, "projectId"),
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
	resID := chi.URLParam(r, "resourceRowId")
	if err := h.compass.UnmountResource(r.Context(), chi.URLParam(r, "projectId"), resID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": resID})
}

func (s *CompassStore) ListProjects(ctx context.Context, callerMarks []string) ([]CompassProject, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	out := []CompassProject{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT p.id, p.org_id, p.slug, p.display_name, p.description, p.classification, p.markings, p.members,
       p.created_by, p.created_at, p.updated_at,
       COALESCE((SELECT count(*) FROM oms.project_resource r WHERE r.project_id = p.id AND r.org_id = p.org_id), 0) AS res_count
FROM oms.project p
WHERE p.org_id = $1 AND p.markings <@ $2::text[]
ORDER BY p.updated_at DESC`, orgID, normMarks)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cp CompassProject
			var membersRaw []byte
			if err := rows.Scan(&cp.ID, &cp.OrgID, &cp.Slug, &cp.DisplayName, &cp.Description, &cp.Classification,
				&cp.Markings, &membersRaw, &cp.CreatedBy, &cp.CreatedAt, &cp.UpdatedAt, &cp.ResourceCount); err != nil {
				return err
			}
			_ = json.Unmarshal(membersRaw, &cp.Members)
			if cp.Members == nil {
				cp.Members = []ProjectMember{}
			}
			if cp.Markings == nil {
				cp.Markings = []string{}
			}
			out = append(out, cp)
		}
		return rows.Err()
	})
	return out, err
}

func (s *CompassStore) GetProject(ctx context.Context, idOrSlug string, callerMarks []string) (*CompassProject, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	var cp CompassProject
	var membersRaw []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, slug, display_name, description, classification, markings, members, created_by, created_at, updated_at
FROM oms.project
WHERE org_id = $1 AND (id = $2 OR slug = $2) AND markings <@ $3::text[]
LIMIT 1`, orgID, idOrSlug, normMarks).Scan(
			&cp.ID, &cp.OrgID, &cp.Slug, &cp.DisplayName, &cp.Description, &cp.Classification,
			&cp.Markings, &membersRaw, &cp.CreatedBy, &cp.CreatedAt, &cp.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("project %q not found", idOrSlug)
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(membersRaw, &cp.Members)
	if cp.Members == nil {
		cp.Members = []ProjectMember{}
	}
	if cp.Markings == nil {
		cp.Markings = []string{}
	}
	res, err := s.ListResources(ctx, cp.ID)
	if err != nil {
		return nil, err
	}
	cp.Resources = res
	cp.ResourceCount = len(res)
	return &cp, nil
}

func (s *CompassStore) UpsertProject(ctx context.Context, proj CompassProject, callerMarks []string) (*CompassProject, error) {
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
	marks := authz.NormalizeMarkings(proj.Markings)
	if len(marks) > 0 && !authz.SatisfiesMarkings(callerMarks, marks) {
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
	if proj.ID == "" {
		proj.ID = "proj_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}

	var out CompassProject
	var outMembers []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO oms.project
  (id, org_id, slug, display_name, description, classification, markings, members, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)
ON CONFLICT (org_id, slug) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  classification = EXCLUDED.classification,
  markings = EXCLUDED.markings,
  members = EXCLUDED.members,
  updated_at = now()
RETURNING id, org_id, slug, display_name, description, classification, markings, members, created_by, created_at, updated_at`,
			proj.ID, orgID, proj.Slug, proj.DisplayName, proj.Description, proj.Classification, marks, string(membersJSON), proj.CreatedBy,
		).Scan(&out.ID, &out.OrgID, &out.Slug, &out.DisplayName, &out.Description, &out.Classification,
			&out.Markings, &outMembers, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(outMembers, &out.Members)
	if out.Members == nil {
		out.Members = []ProjectMember{}
	}
	if out.Markings == nil {
		out.Markings = []string{}
	}
	return &out, nil
}

func (s *CompassStore) DeleteProject(ctx context.Context, idOrSlug string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM oms.project WHERE org_id = $1 AND (id = $2 OR slug = $2)`, orgID, idOrSlug)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("project %q not found", idOrSlug)
		}
		return nil
	})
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
	case "ONTOLOGY", "PIPELINE", "WORKSHOP_APP", "AGENT_WORKFLOW", "MEDIA_SET", "QUIVER_ANALYSIS":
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
		err := tx.QueryRow(ctx, `SELECT id FROM oms.project WHERE org_id = $1 AND (id = $2 OR slug = $2) LIMIT 1`,
			orgID, res.ProjectID).Scan(&resolvedProjID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("project %q not found", res.ProjectID)
		}
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
INSERT INTO oms.project_resource
  (id, org_id, project_id, resource_kind, ontology, resource_id, display_name, metadata, added_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)
ON CONFLICT (org_id, project_id, resource_kind, resource_id) DO UPDATE SET
  ontology = EXCLUDED.ontology,
  display_name = EXCLUDED.display_name,
  metadata = EXCLUDED.metadata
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
