package oms

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) compassGuard() *compassguard.Guard {
	if h == nil || h.compass == nil || h.compass.Pool == nil {
		return nil
	}
	return compassguard.New(h.compass.Pool)
}

func (h *Handler) compassSubject(r *http.Request) compassguard.Subject {
	p := principalFrom(r)
	return compassguard.Subject{
		ID:       p.ID,
		Groups:   p.Groups,
		Markings: p.Markings,
		IsAdmin:  h.isOwner(r) || strings.EqualFold(p.Kind, "SERVICE"),
	}
}

func (h *Handler) listTrashedProjects(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	folders, resources, err := h.compass.ListTrashed(r.Context(), p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"projects":  folders,
		"resources": usableResources(p, resources),
	})
}

func (h *Handler) trashProject(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "projectId")
	trashedIDs, purgeAfter, err := h.compass.TrashProjectSubtree(r.Context(), id, p.ID, p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"trashed":    true,
		"projectIds": trashedIDs,
		"purgeAfter": purgeAfter,
	})
}

func (h *Handler) restoreProject(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "projectId")
	restored, err := h.compass.RestoreProject(r.Context(), id, p.Markings)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, restored)
}

func (h *Handler) trashProjectResource(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	projectID := chi.URLParam(r, "projectId")
	if _, err := h.compass.GetProject(r.Context(), projectID, p.Markings); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rowID := chi.URLParam(r, "resourceRowId")
	purgeAfter, err := h.compass.TrashResource(r.Context(), projectID, rowID, p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"trashed": true, "id": rowID, "purgeAfter": purgeAfter})
}

func (h *Handler) restoreProjectResource(w http.ResponseWriter, r *http.Request) {
	if !h.requireCompass(w, r) {
		return
	}
	p := principalFrom(r)
	projectID := chi.URLParam(r, "projectId")
	if _, err := h.compass.GetProject(r.Context(), projectID, p.Markings); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rowID := chi.URLParam(r, "resourceRowId")
	res, err := h.compass.RestoreResource(r.Context(), projectID, rowID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func collectSubtreeIDs(rootID string, all []CompassProject) []string {
	children := map[string][]string{}
	for _, p := range all {
		if p.ParentID != "" {
			children[p.ParentID] = append(children[p.ParentID], p.ID)
		}
	}
	var out []string
	seen := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
		for _, ch := range children[id] {
			walk(ch)
		}
	}
	walk(rootID)
	return out
}

// SoftDeleteLeafProject moves a leaf Compass folder (with zero active children) into the 30-day Trash.
func (s *CompassStore) SoftDeleteLeafProject(ctx context.Context, idOrSlug, actor string) (time.Time, error) {
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	purgeAfter := now.Add(CompassTrashRetentionDays * 24 * time.Hour)
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var resolvedID string
		err := tx.QueryRow(ctx, `
SELECT id FROM oms.project
WHERE org_id = $1 AND (id = $2 OR slug = $2) AND trashed_at IS NULL
LIMIT 1`, orgID, idOrSlug).Scan(&resolvedID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("project %q not found", idOrSlug)
		}
		if err != nil {
			return err
		}
		var hasActiveChildren bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM oms.project WHERE org_id = $1 AND parent_id = $2 AND trashed_at IS NULL)`,
			orgID, resolvedID).Scan(&hasActiveChildren); err != nil {
			return err
		}
		if hasActiveChildren {
			return apperr.Conflict("FOLDER_NOT_EMPTY", "cannot delete Compass folder %q while it contains active child folders", idOrSlug)
		}
		if _, err := tx.Exec(ctx, `
UPDATE oms.project
SET trashed_at = $3, trashed_by = $4, purge_after = $5, updated_at = $3
WHERE org_id = $1 AND id = $2`, orgID, resolvedID, now, actor, purgeAfter); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
UPDATE oms.project_resource
SET trashed_at = $3, trashed_by = $4, purge_after = $5
WHERE org_id = $1 AND project_id = $2 AND trashed_at IS NULL`, orgID, resolvedID, now, actor, purgeAfter)
		return err
	})
	return purgeAfter, err
}

// TrashProjectSubtree soft-deletes a Compass folder and its entire active descendant subtree + resource mounts into 30-day Trash.
func (s *CompassStore) TrashProjectSubtree(ctx context.Context, idOrSlug, actor string, callerMarks []string) ([]string, time.Time, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	now := time.Now().UTC()
	purgeAfter := now.Add(CompassTrashRetentionDays * 24 * time.Hour)
	var trashedIDs []string
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		all, err := loadTenantProjectsTx(ctx, tx, orgID, true, true)
		if err != nil {
			return err
		}
		resolved := enrichProjectHierarchy(all)
		var target *CompassProject
		for _, p := range all {
			if p.TrashedAt == nil && (p.ID == idOrSlug || p.Slug == idOrSlug) {
				cp := resolved[p.ID]
				target = &cp
				break
			}
		}
		if target == nil || !authz.SatisfiesMarkings(normMarks, target.EffectiveMarkings) {
			return apperr.NotFound("project %q not found", idOrSlug)
		}
		// Only trash active nodes inside target's subtree.
		activeOnly := make([]CompassProject, 0, len(all))
		for _, p := range all {
			if p.TrashedAt == nil {
				activeOnly = append(activeOnly, p)
			}
		}
		trashedIDs = collectSubtreeIDs(target.ID, activeOnly)
		if _, err := tx.Exec(ctx, `
UPDATE oms.project
SET trashed_at = $3, trashed_by = $4, purge_after = $5, updated_at = $3
WHERE org_id = $1 AND id = ANY($2)`, orgID, trashedIDs, now, actor, purgeAfter); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
UPDATE oms.project_resource
SET trashed_at = $3, trashed_by = $4, purge_after = $5
WHERE org_id = $1 AND project_id = ANY($2) AND trashed_at IS NULL`, orgID, trashedIDs, now, actor, purgeAfter)
		return err
	})
	return trashedIDs, purgeAfter, err
}

// RestoreProject restores a trashed Compass folder (and descendants trashed together with it).
func (s *CompassStore) RestoreProject(ctx context.Context, idOrSlug string, callerMarks []string) (*CompassProject, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	var restoredID string
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		all, err := loadTenantProjectsTx(ctx, tx, orgID, true, true)
		if err != nil {
			return err
		}
		resolved := enrichProjectHierarchy(all)
		byID := make(map[string]CompassProject, len(all))
		activeSlugs := make(map[string]bool)
		for _, p := range all {
			byID[p.ID] = p
			if p.TrashedAt == nil {
				activeSlugs[p.Slug] = true
			}
		}
		var target *CompassProject
		for _, p := range all {
			if p.TrashedAt != nil && (p.ID == idOrSlug || p.Slug == idOrSlug) {
				cp := resolved[p.ID]
				cp.TrashedAt = p.TrashedAt
				target = &cp
				break
			}
		}
		if target == nil || !authz.SatisfiesMarkings(normMarks, target.EffectiveMarkings) {
			return apperr.NotFound("trashed project %q not found", idOrSlug)
		}
		// Ensure parent folder (if any) is active before restoring child.
		if target.ParentID != "" {
			if parent, ok := byID[target.ParentID]; !ok || parent.TrashedAt != nil {
				return apperr.Conflict("PARENT_IN_TRASH", "restore parent Compass folder before restoring %q", target.Slug)
			}
		}
		subtreeIDs := collectSubtreeIDs(target.ID, all)
		restoreIDs := make([]string, 0, len(subtreeIDs))
		for _, sid := range subtreeIDs {
			node := byID[sid]
			if node.TrashedAt == nil {
				continue
			}
			// Restore target itself plus descendants trashed at/after target's trash timestamp.
			if sid == target.ID || !node.TrashedAt.Before(*target.TrashedAt) {
				if activeSlugs[node.Slug] {
					return apperr.Conflict("SLUG_CONFLICT", "cannot restore folder %q because an active folder with slug %q already exists", node.DisplayName, node.Slug)
				}
				restoreIDs = append(restoreIDs, sid)
			}
		}
		if _, err := tx.Exec(ctx, `
UPDATE oms.project
SET trashed_at = NULL, trashed_by = '', purge_after = NULL, updated_at = now()
WHERE org_id = $1 AND id = ANY($2)`, orgID, restoreIDs); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
UPDATE oms.project_resource
SET trashed_at = NULL, trashed_by = '', purge_after = NULL
WHERE org_id = $1 AND project_id = ANY($2) AND trashed_at >= $3`, orgID, restoreIDs, *target.TrashedAt)
		if err != nil {
			return err
		}
		restoredID = target.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.GetProject(ctx, restoredID, normMarks)
}

// PermanentPurgeProject enforces the mandatory HTTP 428 DATA_ERASURE Checkpoint gate and physically deletes
// a Compass folder and its descendant subtree deepest-first.
func (s *CompassStore) PermanentPurgeProject(ctx context.Context, idOrSlug, actor, justification string, roles, callerMarks []string) error {
	orgID := tenant.OrgFrom(ctx)
	minLen, matchedPolicyID := audit.DataErasurePolicyRequirement(ctx, s.Pool, orgID)
	trimmedJust := strings.TrimSpace(justification)
	if len([]rune(trimmedJust)) < minLen {
		return apperr.New(http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED",
			"mandatory compliance justification (X-Justification) must be at least %d characters to permanently purge a Compass folder", minLen)
	}
	normMarks := authz.NormalizeMarkings(callerMarks)
	var targetSlug string
	var purgeIDs []string
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		all, err := loadTenantProjectsTx(ctx, tx, orgID, true, true)
		if err != nil {
			return err
		}
		resolved := enrichProjectHierarchy(all)
		var target *CompassProject
		for _, p := range all {
			if p.ID == idOrSlug || p.Slug == idOrSlug {
				cp := resolved[p.ID]
				target = &cp
				break
			}
		}
		if target == nil || !authz.SatisfiesMarkings(normMarks, target.EffectiveMarkings) {
			return apperr.NotFound("project %q not found", idOrSlug)
		}
		targetSlug = target.Slug
		purgeIDs = collectSubtreeIDs(target.ID, all)
		// Sort deepest-first so ON DELETE RESTRICT on parent_id succeeds cleanly.
		sort.Slice(purgeIDs, func(i, j int) bool {
			return resolved[purgeIDs[i]].Depth > resolved[purgeIDs[j]].Depth
		})
		for _, pid := range purgeIDs {
			if _, err := tx.Exec(ctx, `DELETE FROM oms.project WHERE org_id = $1 AND id = $2`, orgID, pid); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_ = audit.AppendDataErasureCheckpoint(
		ctx, s.Pool, orgID, matchedPolicyID, actor, roles,
		"CompassProject", targetSlug, "compass_permanent_purge", trimmedJust,
		map[string]any{"purgedFolderIds": purgeIDs},
	)
	return nil
}

// ListTrashed returns trashed Compass folders and trashed mounted resources visible to callerMarks.
func (s *CompassStore) ListTrashed(ctx context.Context, callerMarks []string) ([]CompassProject, []ProjectResource, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	var all []CompassProject
	var trashedRes []ProjectResource
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var lerr error
		all, lerr = loadTenantProjectsTx(ctx, tx, orgID, false, true)
		if lerr != nil {
			return lerr
		}
		rows, rerr := tx.Query(ctx, `
SELECT r.id, r.org_id, r.project_id, r.resource_kind, r.ontology, r.resource_id, r.display_name,
       r.metadata, r.added_by, r.created_at, r.trashed_at, r.trashed_by, r.purge_after
FROM oms.project_resource r
WHERE r.org_id = $1 AND r.trashed_at IS NOT NULL
ORDER BY r.trashed_at DESC`, orgID)
		if rerr != nil {
			return rerr
		}
		defer rows.Close()
		for rows.Next() {
			var pr ProjectResource
			var metaRaw []byte
			if err := rows.Scan(&pr.ID, &pr.OrgID, &pr.ProjectID, &pr.ResourceKind, &pr.Ontology, &pr.ResourceID,
				&pr.DisplayName, &metaRaw, &pr.AddedBy, &pr.CreatedAt, &pr.TrashedAt, &pr.TrashedBy, &pr.PurgeAfter); err != nil {
				return err
			}
			if len(metaRaw) > 0 && string(metaRaw) != "{}" {
				_ = json.Unmarshal(metaRaw, &pr.Metadata)
			}
			trashedRes = append(trashedRes, pr)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	resolved := enrichProjectHierarchy(all)
	now := time.Now().UTC()
	folders := make([]CompassProject, 0)
	for _, p := range all {
		if p.TrashedAt == nil {
			continue
		}
		cp, ok := resolved[p.ID]
		if !ok || !authz.SatisfiesMarkings(normMarks, cp.EffectiveMarkings) {
			continue
		}
		cp.TrashedAt = p.TrashedAt
		cp.TrashedBy = p.TrashedBy
		cp.PurgeAfter = p.PurgeAfter
		if cp.PurgeAfter != nil {
			rem := cp.PurgeAfter.Sub(now)
			if rem > 0 {
				cp.DaysRemaining = int(math.Ceil(rem.Hours() / 24.0))
			}
		}
		folders = append(folders, cp)
	}
	filteredRes := make([]ProjectResource, 0, len(trashedRes))
	for _, pr := range trashedRes {
		if cp, ok := resolved[pr.ProjectID]; ok && authz.SatisfiesMarkings(normMarks, cp.EffectiveMarkings) {
			filteredRes = append(filteredRes, pr)
		}
	}
	return folders, filteredRes, nil
}

// TrashResource soft-deletes a single mounted resource record into 30-day Trash.
func (s *CompassStore) TrashResource(ctx context.Context, projectID, rowID, actor string) (time.Time, error) {
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	purgeAfter := now.Add(CompassTrashRetentionDays * 24 * time.Hour)
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE oms.project_resource
SET trashed_at = $4, trashed_by = $5, purge_after = $6
WHERE org_id = $1 AND id = $2
  AND project_id IN (SELECT id FROM oms.project WHERE org_id = $1 AND (id = $3 OR slug = $3))`,
			orgID, rowID, projectID, now, actor, purgeAfter)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.NotFound("project resource %q not found", rowID)
		}
		return nil
	})
	return purgeAfter, err
}

// RestoreResource restores a trashed mounted resource record back into its active Compass folder.
func (s *CompassStore) RestoreResource(ctx context.Context, projectID, rowID string) (*ProjectResource, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ProjectResource
	var metaRaw []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE oms.project_resource
SET trashed_at = NULL, trashed_by = '', purge_after = NULL
WHERE org_id = $1 AND id = $2
  AND project_id IN (SELECT id FROM oms.project WHERE org_id = $1 AND (id = $3 OR slug = $3) AND trashed_at IS NULL)
RETURNING id, org_id, project_id, resource_kind, ontology, resource_id, display_name, metadata, added_by, created_at`,
			orgID, rowID, projectID,
		).Scan(&out.ID, &out.OrgID, &out.ProjectID, &out.ResourceKind, &out.Ontology, &out.ResourceID,
			&out.DisplayName, &metaRaw, &out.AddedBy, &out.CreatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("trashed project resource %q not found", rowID)
	}
	if err != nil {
		return nil, err
	}
	if len(metaRaw) > 0 && string(metaRaw) != "{}" {
		_ = json.Unmarshal(metaRaw, &out.Metadata)
	}
	return &out, nil
}

// PurgeExpiredTrash physically deletes Compass trash rows whose 30-day retention window has elapsed.
// Invoked periodically per active organization by automate-service.
func PurgeExpiredTrash(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	if pool == nil {
		return 0, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var total int64
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM oms.project_resource
WHERE org_id = $1 AND trashed_at IS NOT NULL AND purge_after IS NOT NULL AND purge_after <= now()`, orgID)
		if err != nil {
			return err
		}
		total += tag.RowsAffected()

		// Delete expired trashed leaf folders iteratively deepest-first to respect ON DELETE RESTRICT.
		for i := 0; i < MaxCompassFolderDepth+2; i++ {
			ptag, perr := tx.Exec(ctx, `
DELETE FROM oms.project p
WHERE p.org_id = $1
  AND p.trashed_at IS NOT NULL
  AND p.purge_after IS NOT NULL
  AND p.purge_after <= now()
  AND NOT EXISTS (
    SELECT 1 FROM oms.project c WHERE c.org_id = p.org_id AND c.parent_id = p.id
  )`, orgID)
			if perr != nil {
				return perr
			}
			n := ptag.RowsAffected()
			total += n
			if n == 0 {
				break
			}
		}
		return nil
	})
	return total, err
}
