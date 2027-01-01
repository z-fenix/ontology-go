package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func normalizeScenarioVisibility(v string) string {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case ScenarioVisibilityShared:
		return ScenarioVisibilityShared
	case ScenarioVisibilityOrg:
		return ScenarioVisibilityOrg
	default:
		return ScenarioVisibilityPrivate
	}
}

// ScenarioRoleRank maps scenario share roles to a monotonic permission level.
func ScenarioRoleRank(role string) int {
	switch strings.ToUpper(strings.TrimSpace(role)) {
	case ScenarioRoleViewer:
		return 1
	case ScenarioRoleContributor:
		return 2
	case ScenarioRoleOwner:
		return 3
	default:
		return 0
	}
}

// ---------- PostgreSQL Collaborative ScenarioStore Methods ----------

// ListVisibleScenarios returns all scenarios in ontology visible to userID / groups
// (or all scenarios when includeAll is true).
func (s *PGScenarioStore) ListVisibleScenarios(ctx context.Context, ontology, userID string, groups []string, includeAll bool) ([]ScenarioMeta, error) {
	if includeAll {
		return s.ListScenarios(ctx, ontology, "")
	}
	orgID := tenant.OrgFrom(ctx)
	if groups == nil {
		groups = []string{}
	}
	rows, err := s.DB.Query(ctx, `
		SELECT s.scenario_id, s.ontology, s.branch_name, s.parent_scenario_id, s.parent_ontology, s.is_cross_ontology_child, s.visibility,
		       s.base_ontology_ver, s.name, s.description, s.status, s.created_by,
		       s.approved_by, s.commit_action_rid, s.created_at, s.updated_at, s.committed_at
		FROM edits.scenario s
		WHERE s.org_id = $1 AND s.ontology = $2 AND s.is_cross_ontology_child = FALSE
		  AND (
		    s.created_by = $3
		    OR s.visibility = 'ORG'
		    OR EXISTS (
		      SELECT 1 FROM edits.scenario_share sh
		      WHERE sh.org_id = s.org_id AND sh.scenario_id = s.scenario_id
		        AND ((sh.subject_type = 'USER' AND sh.subject_id = $3)
		          OR (sh.subject_type = 'GROUP' AND sh.subject_id = ANY($4::text[])))
		    )
		  )
		ORDER BY s.created_at DESC`, orgID, ontology, userID, groups)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScenarioMeta{}
	for rows.Next() {
		m, err := scanScenarioMeta(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListScenarioShares returns all explicit USER/GROUP shares granted on scenarioID.
func (s *PGScenarioStore) ListScenarioShares(ctx context.Context, ontology, scenarioID string) ([]ScenarioShare, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.DB.Query(ctx, `
		SELECT sh.id, sh.org_id, sh.scenario_id, sh.subject_type, sh.subject_id, sh.role, sh.granted_by, sh.created_at
		FROM edits.scenario_share sh
		JOIN edits.scenario s ON s.org_id = sh.org_id AND s.scenario_id = sh.scenario_id
		WHERE sh.org_id = $1 AND s.ontology = $2 AND sh.scenario_id = $3
		ORDER BY sh.created_at ASC, sh.id ASC`, orgID, ontology, scenarioID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScenarioShare{}
	for rows.Next() {
		var item ScenarioShare
		if err := rows.Scan(&item.ID, &item.OrgID, &item.ScenarioID, &item.SubjectType, &item.SubjectID, &item.Role, &item.GrantedBy, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// UpsertScenarioShare adds or updates one USER/GROUP share and promotes visibility from PRIVATE to SHARED.
func (s *PGScenarioStore) UpsertScenarioShare(ctx context.Context, ontology string, share ScenarioShare) (*ScenarioShare, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var curVis string
	err = tx.QueryRow(ctx, `SELECT visibility FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 FOR UPDATE`,
		orgID, ontology, share.ScenarioID).Scan(&curVis)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	if share.ID == "" {
		share.ID = "sh_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	share.OrgID = orgID
	err = tx.QueryRow(ctx, `
		INSERT INTO edits.scenario_share (id, org_id, scenario_id, subject_type, subject_id, role, granted_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (org_id, scenario_id, subject_type, subject_id) DO UPDATE SET
			role = EXCLUDED.role,
			granted_by = EXCLUDED.granted_by
		RETURNING id, created_at`,
		share.ID, orgID, share.ScenarioID, share.SubjectType, share.SubjectID, share.Role, share.GrantedBy,
	).Scan(&share.ID, &share.CreatedAt)
	if err != nil {
		return nil, err
	}
	if curVis == ScenarioVisibilityPrivate {
		if _, err := tx.Exec(ctx, `UPDATE edits.scenario SET visibility = 'SHARED', updated_at = now() WHERE org_id = $1 AND scenario_id = $2`,
			orgID, share.ScenarioID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &share, nil
}

// DeleteScenarioShare revokes one share record from scenarioID.
func (s *PGScenarioStore) DeleteScenarioShare(ctx context.Context, ontology, scenarioID, shareID string) error {
	orgID := tenant.OrgFrom(ctx)
	tag, err := s.DB.Exec(ctx, `
		DELETE FROM edits.scenario_share sh
		USING edits.scenario s
		WHERE sh.org_id = $1 AND sh.scenario_id = $2 AND sh.id = $3
		  AND s.org_id = sh.org_id AND s.scenario_id = sh.scenario_id AND s.ontology = $4`,
		orgID, scenarioID, shareID, ontology)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrScenarioNotFound
	}
	return nil
}

// UpdateScenarioVisibility sets a scenario's visibility (PRIVATE | SHARED | ORG).
func (s *PGScenarioStore) UpdateScenarioVisibility(ctx context.Context, ontology, scenarioID, visibility string) (*ScenarioMeta, error) {
	orgID := tenant.OrgFrom(ctx)
	vis := normalizeScenarioVisibility(visibility)
	meta, err := scanScenarioMeta(s.DB.QueryRow(ctx, `
		UPDATE edits.scenario
		SET visibility = $4, updated_at = now()
		WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3
		RETURNING scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
		          approved_by, commit_action_rid, created_at, updated_at, committed_at`,
		orgID, ontology, scenarioID, vis).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

// AppendScenarioActionSerial locks edits.scenario FOR UPDATE, reloads current overlays under the lock,
// folds entry.Edits against the latest state, appends the action entry, and upserts dirty overlays.
func (s *PGScenarioStore) AppendScenarioActionSerial(ctx context.Context, ont *spec.CompiledOntology, scenarioID string, entry ScenarioActionEntry, baseline map[ObjectRef]*Object) (*ScenarioActionEntry, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 FOR UPDATE`,
		orgID, ont.APIName, scenarioID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != ScenarioOpen {
		return nil, fmt.Errorf("%w: scenario is %s, want OPEN", ErrScenarioState, status)
	}

	lockedOverlay, err := loadScenarioOverlayTx(ctx, tx, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	dirtyObjs, dirtyLinks, _, err := FoldScenarioEdits(ont, lockedOverlay, entry.Edits, baseline)
	if err != nil {
		return nil, err
	}

	paramsJSON, err := json.Marshal(nonNilMap(entry.Parameters))
	if err != nil {
		return nil, err
	}
	editsJSON, err := json.Marshal(entry.Edits)
	if err != nil {
		return nil, err
	}
	effectsJSON := []byte("[]")
	if len(entry.PlannedEffects) > 0 {
		effectsJSON = entry.PlannedEffects
	}
	entry.ScenarioID = scenarioID
	err = tx.QueryRow(ctx, `
		INSERT INTO edits.scenario_action (org_id, scenario_id, action_rid, action_type, actor_id, parameters, edits, planned_effects, on_behalf_of, requires_approval)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8::jsonb, $9, $10)
		RETURNING seq, created_at`,
		orgID, scenarioID, entry.ActionRID, entry.ActionType, entry.ActorID, string(paramsJSON), string(editsJSON), string(effectsJSON), entry.OnBehalfOf, entry.RequiresApproval,
	).Scan(&entry.Seq, &entry.CreatedAt)
	if err != nil {
		return nil, err
	}
	if err := upsertScenarioOverlaysTx(ctx, tx, orgID, scenarioID, dirtyObjs, dirtyLinks); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE edits.scenario SET updated_at = now() WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &entry, nil
}

// AppendScenarioBatchSerial locks edits.scenario FOR UPDATE, establishes a PostgreSQL SAVEPOINT,
// folds every entry's edits sequentially against the latest scenario overlay, inserts all action
// rows, and upserts all dirty overlays atomically. Any error rolls back to the savepoint and aborts
// the transaction so zero steps or overlay changes are persisted.
func (s *PGScenarioStore) AppendScenarioBatchSerial(ctx context.Context, ont *spec.CompiledOntology, scenarioID string, entries []ScenarioActionEntry, baseline map[ObjectRef]*Object) ([]ScenarioActionEntry, error) {
	if len(entries) == 0 {
		return []ScenarioActionEntry{}, nil
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var status string
	var baseVer int64
	err = tx.QueryRow(ctx, `SELECT status, base_ontology_ver FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 FOR UPDATE`,
		orgID, ont.APIName, scenarioID).Scan(&status, &baseVer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != ScenarioOpen {
		return nil, fmt.Errorf("%w: scenario is %s, want OPEN", ErrScenarioState, status)
	}
	if baseVer != ont.Version {
		return nil, fmt.Errorf("%w: scenario base version %d != active version %d", ErrScenarioState, baseVer, ont.Version)
	}

	if _, err := tx.Exec(ctx, `SAVEPOINT scenario_atomic_batch`); err != nil {
		return nil, err
	}
	rollbackSavepoint := func(cause error) ([]ScenarioActionEntry, error) {
		_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT scenario_atomic_batch`)
		return nil, cause
	}

	curOverlay, err := loadScenarioOverlayTx(ctx, tx, orgID, scenarioID)
	if err != nil {
		return rollbackSavepoint(err)
	}

	dirtyObjMap := map[ObjectRef]ScenarioObjectOverlay{}
	dirtyLinkMap := map[string]ScenarioLinkOverlay{}
	out := make([]ScenarioActionEntry, 0, len(entries))

	for _, entry := range entries {
		dirtyObjs, dirtyLinks, nextOv, ferr := FoldScenarioEdits(ont, curOverlay, entry.Edits, baseline)
		if ferr != nil {
			return rollbackSavepoint(ferr)
		}
		curOverlay = nextOv
		for _, item := range dirtyObjs {
			dirtyObjMap[ObjectRef{Type: item.ObjectType, PK: item.ObjectPK}] = item
		}
		for _, lov := range dirtyLinks {
			dirtyLinkMap[lov.LinkType+"|"+lov.FromPK+"|"+lov.ToPK] = lov
		}

		paramsJSON, merr := json.Marshal(nonNilMap(entry.Parameters))
		if merr != nil {
			return rollbackSavepoint(merr)
		}
		editsJSON, merr := json.Marshal(entry.Edits)
		if merr != nil {
			return rollbackSavepoint(merr)
		}
		effectsJSON := []byte("[]")
		if len(entry.PlannedEffects) > 0 {
			effectsJSON = entry.PlannedEffects
		}
		entry.ScenarioID = scenarioID
		if qerr := tx.QueryRow(ctx, `
			INSERT INTO edits.scenario_action (org_id, scenario_id, action_rid, action_type, actor_id, parameters, edits, planned_effects, on_behalf_of, requires_approval)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8::jsonb, $9, $10)
			RETURNING seq, created_at`,
			orgID, scenarioID, entry.ActionRID, entry.ActionType, entry.ActorID, string(paramsJSON), string(editsJSON), string(effectsJSON), entry.OnBehalfOf, entry.RequiresApproval,
		).Scan(&entry.Seq, &entry.CreatedAt); qerr != nil {
			return rollbackSavepoint(qerr)
		}
		out = append(out, entry)
	}

	dirtyObjs := make([]ScenarioObjectOverlay, 0, len(dirtyObjMap))
	for _, item := range dirtyObjMap {
		dirtyObjs = append(dirtyObjs, item)
	}
	sort.Slice(dirtyObjs, func(i, j int) bool {
		if dirtyObjs[i].ObjectType != dirtyObjs[j].ObjectType {
			return dirtyObjs[i].ObjectType < dirtyObjs[j].ObjectType
		}
		return dirtyObjs[i].ObjectPK < dirtyObjs[j].ObjectPK
	})
	dirtyLinks := make([]ScenarioLinkOverlay, 0, len(dirtyLinkMap))
	for _, lov := range dirtyLinkMap {
		dirtyLinks = append(dirtyLinks, lov)
	}
	sort.Slice(dirtyLinks, func(i, j int) bool {
		if dirtyLinks[i].LinkType != dirtyLinks[j].LinkType {
			return dirtyLinks[i].LinkType < dirtyLinks[j].LinkType
		}
		if dirtyLinks[i].FromPK != dirtyLinks[j].FromPK {
			return dirtyLinks[i].FromPK < dirtyLinks[j].FromPK
		}
		return dirtyLinks[i].ToPK < dirtyLinks[j].ToPK
	})

	if err := upsertScenarioOverlaysTx(ctx, tx, orgID, scenarioID, dirtyObjs, dirtyLinks); err != nil {
		return rollbackSavepoint(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE edits.scenario SET updated_at = now() WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID); err != nil {
		return rollbackSavepoint(err)
	}
	if _, err := tx.Exec(ctx, `RELEASE SAVEPOINT scenario_atomic_batch`); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// ForkScenario deep-copies an existing scenario's overlays and action history into a new OPEN child scenario.
func (s *PGScenarioStore) ForkScenario(ctx context.Context, ontology, parentScenarioID string, childMeta ScenarioMeta) (*ScenarioMeta, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	parentMeta, err := scanScenarioMeta(tx.QueryRow(ctx, `
		SELECT scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
		       approved_by, commit_action_rid, created_at, updated_at, committed_at
		FROM edits.scenario
		WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3
		FOR SHARE`, orgID, ontology, parentScenarioID).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}

	if childMeta.ScenarioID == "" {
		childMeta.ScenarioID = NewScenarioID()
	}
	childMeta.Ontology = parentMeta.Ontology
	childMeta.BranchName = parentMeta.BranchName
	childMeta.BaseOntologyVer = parentMeta.BaseOntologyVer
	childMeta.ParentScenarioID = parentMeta.ScenarioID
	childMeta.Status = ScenarioOpen
	childMeta.Visibility = normalizeScenarioVisibility(childMeta.Visibility)
	if strings.TrimSpace(childMeta.Name) == "" {
		childMeta.Name = parentMeta.Name + " (Fork)"
	}

	var approvedBy, commitRID *string
	err = tx.QueryRow(ctx, `
		INSERT INTO edits.scenario (org_id, scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, FALSE, $7, $8, $9, $10, $11, $12)
		RETURNING created_at, updated_at, approved_by, commit_action_rid, committed_at`,
		orgID, childMeta.ScenarioID, childMeta.Ontology, childMeta.BranchName, childMeta.ParentScenarioID, "",
		childMeta.Visibility, childMeta.BaseOntologyVer, childMeta.Name, childMeta.Description, childMeta.Status, childMeta.CreatedBy,
	).Scan(&childMeta.CreatedAt, &childMeta.UpdatedAt, &approvedBy, &commitRID, &childMeta.CommittedAt)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO edits.scenario_action (org_id, scenario_id, action_rid, action_type, actor_id, parameters, edits, planned_effects, on_behalf_of, requires_approval, created_at)
		SELECT org_id, $3, action_rid, action_type, actor_id, parameters, edits, planned_effects, on_behalf_of, requires_approval, created_at
		FROM edits.scenario_action
		WHERE org_id = $1 AND scenario_id = $2
		ORDER BY seq ASC`, orgID, parentScenarioID, childMeta.ScenarioID); err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO edits.scenario_object_overlay
			(org_id, scenario_id, object_type, object_pk, base_version, sim_version, op, base_props, props_delta, full_props, deleted, markings, markings_set, updated_at)
		SELECT org_id, $3, object_type, object_pk, base_version, sim_version, op, base_props, props_delta, full_props, deleted, markings, markings_set, now()
		FROM edits.scenario_object_overlay
		WHERE org_id = $1 AND scenario_id = $2`, orgID, parentScenarioID, childMeta.ScenarioID); err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO edits.scenario_link_overlay (org_id, scenario_id, link_type, from_pk, to_pk, op, props, updated_at)
		SELECT org_id, $3, link_type, from_pk, to_pk, op, props, now()
		FROM edits.scenario_link_overlay
		WHERE org_id = $1 AND scenario_id = $2`, orgID, parentScenarioID, childMeta.ScenarioID); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &childMeta, nil
}

// SaveRebasedScenario atomically persists rebased overlays and re-evaluated step payloads under a FOR UPDATE lock.
func (s *PGScenarioStore) SaveRebasedScenario(ctx context.Context, ontology, scenarioID string, expectBaseOntVer int64, steps []ScenarioActionEntry, overlay *ScenarioOverlay) (*ScenarioRecord, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var status string
	var baseVer int64
	err = tx.QueryRow(ctx, `
		SELECT status, base_ontology_ver
		FROM edits.scenario
		WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3
		FOR UPDATE`, orgID, ontology, scenarioID).Scan(&status, &baseVer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != ScenarioOpen && status != ScenarioPendingApproval {
		return nil, fmt.Errorf("%w: scenario is %s", ErrScenarioState, status)
	}
	if expectBaseOntVer > 0 && baseVer != expectBaseOntVer {
		return nil, fmt.Errorf("%w: base ontology version changed concurrently (%d != %d)", ErrScenarioState, baseVer, expectBaseOntVer)
	}

	if err := replaceScenarioContentTx(ctx, tx, orgID, scenarioID, steps, overlay); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetScenario(ctx, ontology, scenarioID)
}

// replaceScenarioContentTx replaces the overlays of a scenario and the edits and effects of steps, and opens it.
func replaceScenarioContentTx(ctx context.Context, tx pgx.Tx, orgID, scenarioID string, steps []ScenarioActionEntry, overlay *ScenarioOverlay) error {
	if _, err := tx.Exec(ctx, `DELETE FROM edits.scenario_object_overlay WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM edits.scenario_link_overlay WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID); err != nil {
		return err
	}

	var objs []ScenarioObjectOverlay
	var links []ScenarioLinkOverlay
	if overlay != nil {
		for _, typ := range overlay.TouchedTypes() {
			for _, item := range overlay.Objects[typ] {
				objs = append(objs, item)
			}
		}
		for _, lt := range overlay.TouchedLinks() {
			links = append(links, overlay.Links[lt]...)
		}
	}
	if err := upsertScenarioOverlaysTx(ctx, tx, orgID, scenarioID, objs, links); err != nil {
		return err
	}

	for _, step := range steps {
		editsJSON, err := json.Marshal(step.Edits)
		if err != nil {
			return err
		}
		effectsJSON := []byte("[]")
		if len(step.PlannedEffects) > 0 {
			effectsJSON = step.PlannedEffects
		}
		if _, err := tx.Exec(ctx, `
			UPDATE edits.scenario_action
			SET edits = $4::jsonb, planned_effects = $5::jsonb, requires_approval = $6
			WHERE org_id = $1 AND scenario_id = $2 AND seq = $3`,
			orgID, scenarioID, step.Seq, string(editsJSON), string(effectsJSON), step.RequiresApproval); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE edits.scenario
		SET status = 'OPEN', updated_at = now()
		WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID); err != nil {
		return err
	}
	return nil
}

// RemoveScenarioAction implements ScenarioStore.
func (s *PGScenarioStore) RemoveScenarioAction(ctx context.Context, ontology, scenarioID string, seq int64, expect []int64, later []ScenarioActionEntry, overlay *ScenarioOverlay) (*ScenarioRecord, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 FOR UPDATE`,
		orgID, ontology, scenarioID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT seq FROM edits.scenario_action WHERE org_id = $1 AND scenario_id = $2 ORDER BY seq`, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	if err := checkStepRemoval(status, seq, expect, present); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM edits.scenario_action WHERE org_id = $1 AND scenario_id = $2 AND seq = $3`, orgID, scenarioID, seq); err != nil {
		return nil, err
	}
	if err := replaceScenarioContentTx(ctx, tx, orgID, scenarioID, later, overlay); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetScenario(ctx, ontology, scenarioID)
}

// checkStepRemoval makes sure that nothing happened to a scenario since the removal of a step was worked out.
func checkStepRemoval(status string, seq int64, expect, present []int64) error {
	if status != ScenarioOpen && status != ScenarioPendingApproval {
		return fmt.Errorf("%w: scenario is %s", ErrScenarioState, status)
	}
	if !slices.Equal(expect, present) || !slices.Contains(present, seq) {
		return fmt.Errorf("%w: the steps of the scenario changed concurrently", ErrScenarioState)
	}
	return nil
}

func loadScenarioOverlayTx(ctx context.Context, tx pgx.Tx, orgID, scenarioID string) (*ScenarioOverlay, error) {
	ov := &ScenarioOverlay{
		ScenarioID: scenarioID,
		Objects:    map[string]map[string]ScenarioObjectOverlay{},
		Links:      map[string][]ScenarioLinkOverlay{},
	}
	orows, err := tx.Query(ctx, `
		SELECT object_type, object_pk, base_version, sim_version, op, base_props::text, props_delta::text, full_props::text, deleted, markings, markings_set
		FROM edits.scenario_object_overlay
		WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	for orows.Next() {
		var item ScenarioObjectOverlay
		var opStr, rawBase, rawDelta, rawFull string
		if err := orows.Scan(&item.ObjectType, &item.ObjectPK, &item.BaseVersion, &item.SimVersion, &opStr, &rawBase, &rawDelta, &rawFull, &item.Deleted, &item.Markings, &item.MarkingsSet); err != nil {
			orows.Close()
			return nil, err
		}
		item.Op = EditOp(opStr)
		if rawBase != "" && rawBase != "{}" {
			_ = exactjson.Unmarshal([]byte(rawBase), &item.BaseProps)
		}
		_ = exactjson.Unmarshal([]byte(rawDelta), &item.PropsDelta)
		_ = exactjson.Unmarshal([]byte(rawFull), &item.FullProps)
		if ov.Objects[item.ObjectType] == nil {
			ov.Objects[item.ObjectType] = map[string]ScenarioObjectOverlay{}
		}
		ov.Objects[item.ObjectType][item.ObjectPK] = item
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		return nil, err
	}

	lrows, err := tx.Query(ctx, `
		SELECT link_type, from_pk, to_pk, op, props
		FROM edits.scenario_link_overlay
		WHERE org_id = $1 AND scenario_id = $2
		ORDER BY link_type, from_pk, to_pk`, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var item ScenarioLinkOverlay
		var opStr string
		var propsRaw []byte
		if err := lrows.Scan(&item.LinkType, &item.FromPK, &item.ToPK, &opStr, &propsRaw); err != nil {
			lrows.Close()
			return nil, err
		}
		item.Op = EditOp(opStr)
		if len(propsRaw) > 0 && string(propsRaw) != "{}" && string(propsRaw) != "null" {
			_ = exactjson.Unmarshal(propsRaw, &item.Props)
		}
		ov.Links[item.LinkType] = append(ov.Links[item.LinkType], item)
	}
	lrows.Close()
	return ov, lrows.Err()
}

func upsertScenarioOverlaysTx(ctx context.Context, tx pgx.Tx, orgID, scenarioID string, objOverlays []ScenarioObjectOverlay, linkOverlays []ScenarioLinkOverlay) error {
	for _, item := range objOverlays {
		baseJSON, err := json.Marshal(nonNilMap(item.BaseProps))
		if err != nil {
			return err
		}
		deltaJSON, err := json.Marshal(nonNilMap(item.PropsDelta))
		if err != nil {
			return err
		}
		fullJSON, err := json.Marshal(nonNilMap(item.FullProps))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO edits.scenario_object_overlay
				(org_id, scenario_id, object_type, object_pk, base_version, sim_version, op, base_props, props_delta, full_props, deleted, markings, markings_set, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::jsonb, $11, $12, $13, now())
			ON CONFLICT (scenario_id, object_type, object_pk) DO UPDATE SET
				base_version = EXCLUDED.base_version,
				sim_version  = EXCLUDED.sim_version,
				op           = EXCLUDED.op,
				base_props   = EXCLUDED.base_props,
				props_delta  = EXCLUDED.props_delta,
				full_props   = EXCLUDED.full_props,
				deleted      = EXCLUDED.deleted,
				markings     = EXCLUDED.markings,
				markings_set = EXCLUDED.markings_set,
				updated_at   = now()`,
			orgID, scenarioID, item.ObjectType, item.ObjectPK, item.BaseVersion, item.SimVersion,
			string(item.Op), string(baseJSON), string(deltaJSON), string(fullJSON), item.Deleted, nonNilStrings(item.Markings), item.MarkingsSet)
		if err != nil {
			return err
		}
	}
	for _, lov := range linkOverlays {
		propsJSON, _ := json.Marshal(lov.Props)
		if len(propsJSON) == 0 || string(propsJSON) == "null" {
			propsJSON = []byte("{}")
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO edits.scenario_link_overlay (org_id, scenario_id, link_type, from_pk, to_pk, op, props, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, now())
			ON CONFLICT (scenario_id, link_type, from_pk, to_pk) DO UPDATE SET
				op = EXCLUDED.op, props = EXCLUDED.props, updated_at = now()`,
			orgID, scenarioID, lov.LinkType, lov.FromPK, lov.ToPK, string(lov.Op), string(propsJSON))
		if err != nil {
			return err
		}
	}
	return nil
}

// ---------- In-Memory Collaborative ScenarioStore Methods ----------

func (m *MemScenarioStore) ListVisibleScenarios(_ context.Context, ontology, userID string, groups []string, includeAll bool) ([]ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []ScenarioMeta{}
	for _, r := range m.records {
		if r.Meta.Ontology != ontology || r.Meta.IsCrossOntologyChild {
			continue
		}
		visible := includeAll || r.Meta.CreatedBy == userID || r.Meta.Visibility == ScenarioVisibilityOrg
		if !visible {
			for _, sh := range m.shares[r.Meta.ScenarioID] {
				if (sh.SubjectType == "USER" && sh.SubjectID == userID) ||
					(sh.SubjectType == "GROUP" && slices.Contains(groups, sh.SubjectID)) {
					visible = true
					break
				}
			}
		}
		if visible {
			out = append(out, r.Meta)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ScenarioID < out[j].ScenarioID
	})
	return out, nil
}

func (m *MemScenarioStore) ListScenarioShares(_ context.Context, ontology, scenarioID string) ([]ScenarioShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	out := make([]ScenarioShare, len(m.shares[scenarioID]))
	copy(out, m.shares[scenarioID])
	return out, nil
}

func (m *MemScenarioStore) UpsertScenarioShare(ctx context.Context, ontology string, share ScenarioShare) (*ScenarioShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[share.ScenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	list := m.shares[share.ScenarioID]
	for i := range list {
		if list[i].SubjectType == share.SubjectType && list[i].SubjectID == share.SubjectID {
			list[i].Role = share.Role
			list[i].GrantedBy = share.GrantedBy
			m.shares[share.ScenarioID] = list
			cp := list[i]
			return &cp, nil
		}
	}
	if share.ID == "" {
		share.ID = "sh_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	share.OrgID = tenant.OrgFrom(ctx)
	share.CreatedAt = time.Now().UTC()
	m.shares[share.ScenarioID] = append(list, share)
	if r.Meta.Visibility == ScenarioVisibilityPrivate {
		r.Meta.Visibility = ScenarioVisibilityShared
	}
	r.Meta.UpdatedAt = time.Now().UTC()
	cp := share
	return &cp, nil
}

func (m *MemScenarioStore) DeleteScenarioShare(_ context.Context, ontology, scenarioID, shareID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return ErrScenarioNotFound
	}
	list := m.shares[scenarioID]
	for i, sh := range list {
		if sh.ID == shareID {
			m.shares[scenarioID] = append(list[:i], list[i+1:]...)
			return nil
		}
	}
	return ErrScenarioNotFound
}

func (m *MemScenarioStore) UpdateScenarioVisibility(_ context.Context, ontology, scenarioID, visibility string) (*ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	r.Meta.Visibility = normalizeScenarioVisibility(visibility)
	r.Meta.UpdatedAt = time.Now().UTC()
	cp := r.Meta
	return &cp, nil
}

func (m *MemScenarioStore) AppendScenarioActionSerial(_ context.Context, ont *spec.CompiledOntology, scenarioID string, entry ScenarioActionEntry, baseline map[ObjectRef]*Object) (*ScenarioActionEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ont.APIName {
		return nil, ErrScenarioNotFound
	}
	if r.Meta.Status != ScenarioOpen {
		return nil, fmt.Errorf("%w: scenario is %s, want OPEN", ErrScenarioState, r.Meta.Status)
	}
	_, _, nextOv, err := FoldScenarioEdits(ont, r.Overlay, entry.Edits, baseline)
	if err != nil {
		return nil, err
	}
	m.nextSeq++
	entry.Seq = m.nextSeq
	entry.ScenarioID = scenarioID
	entry.CreatedAt = time.Now().UTC()
	entryCp := entry
	entryCp.Parameters = cloneProps(entry.Parameters)
	entryCp.Edits = append([]Edit(nil), entry.Edits...)
	if len(entry.PlannedEffects) > 0 {
		entryCp.PlannedEffects = append(json.RawMessage(nil), entry.PlannedEffects...)
	}
	r.Actions = append(r.Actions, entryCp)
	r.Overlay = nextOv
	r.Meta.UpdatedAt = entry.CreatedAt
	return &entry, nil
}

func (m *MemScenarioStore) AppendScenarioBatchSerial(_ context.Context, ont *spec.CompiledOntology, scenarioID string, entries []ScenarioActionEntry, baseline map[ObjectRef]*Object) ([]ScenarioActionEntry, error) {
	if len(entries) == 0 {
		return []ScenarioActionEntry{}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ont.APIName {
		return nil, ErrScenarioNotFound
	}
	if r.Meta.Status != ScenarioOpen {
		return nil, fmt.Errorf("%w: scenario is %s, want OPEN", ErrScenarioState, r.Meta.Status)
	}
	if r.Meta.BaseOntologyVer != ont.Version {
		return nil, fmt.Errorf("%w: scenario base version %d != active version %d", ErrScenarioState, r.Meta.BaseOntologyVer, ont.Version)
	}
	curOv := r.Overlay.Clone()
	staged := make([]ScenarioActionEntry, 0, len(entries))
	for _, entry := range entries {
		_, _, nextOv, err := FoldScenarioEdits(ont, curOv, entry.Edits, baseline)
		if err != nil {
			return nil, err
		}
		curOv = nextOv
		entryCp := entry
		entryCp.ScenarioID = scenarioID
		entryCp.Parameters = cloneProps(entry.Parameters)
		entryCp.Edits = append([]Edit(nil), entry.Edits...)
		if len(entry.PlannedEffects) > 0 {
			entryCp.PlannedEffects = append(json.RawMessage(nil), entry.PlannedEffects...)
		}
		staged = append(staged, entryCp)
	}
	now := time.Now().UTC()
	out := make([]ScenarioActionEntry, 0, len(staged))
	for i := range staged {
		m.nextSeq++
		staged[i].Seq = m.nextSeq
		staged[i].CreatedAt = now
		r.Actions = append(r.Actions, staged[i])
		out = append(out, staged[i])
	}
	r.Overlay = curOv
	r.Meta.UpdatedAt = now
	return out, nil
}

func (m *MemScenarioStore) ForkScenario(_ context.Context, ontology, parentScenarioID string, childMeta ScenarioMeta) (*ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	parent := m.records[parentScenarioID]
	if parent == nil || parent.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	if childMeta.ScenarioID == "" {
		childMeta.ScenarioID = NewScenarioID()
	}
	now := time.Now().UTC()
	childMeta.Ontology = parent.Meta.Ontology
	childMeta.BranchName = parent.Meta.BranchName
	childMeta.BaseOntologyVer = parent.Meta.BaseOntologyVer
	childMeta.ParentScenarioID = parent.Meta.ScenarioID
	childMeta.Status = ScenarioOpen
	childMeta.Visibility = normalizeScenarioVisibility(childMeta.Visibility)
	if strings.TrimSpace(childMeta.Name) == "" {
		childMeta.Name = parent.Meta.Name + " (Fork)"
	}
	childMeta.CreatedAt = now
	childMeta.UpdatedAt = now

	actions := make([]ScenarioActionEntry, len(parent.Actions))
	for i, a := range parent.Actions {
		m.nextSeq++
		a.Seq = m.nextSeq
		a.ScenarioID = childMeta.ScenarioID
		a.Parameters = cloneProps(a.Parameters)
		a.Edits = append([]Edit(nil), a.Edits...)
		if len(a.PlannedEffects) > 0 {
			a.PlannedEffects = append(json.RawMessage(nil), a.PlannedEffects...)
		}
		actions[i] = a
	}
	ov := parent.Overlay.Clone()
	ov.ScenarioID = childMeta.ScenarioID
	m.records[childMeta.ScenarioID] = &ScenarioRecord{
		Meta:    childMeta,
		Actions: actions,
		Overlay: ov,
	}
	cp := childMeta
	return &cp, nil
}

func (m *MemScenarioStore) SaveRebasedScenario(_ context.Context, ontology, scenarioID string, expectBaseOntVer int64, steps []ScenarioActionEntry, overlay *ScenarioOverlay) (*ScenarioRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	if r.Meta.Status != ScenarioOpen && r.Meta.Status != ScenarioPendingApproval {
		return nil, fmt.Errorf("%w: scenario is %s", ErrScenarioState, r.Meta.Status)
	}
	if expectBaseOntVer > 0 && r.Meta.BaseOntologyVer != expectBaseOntVer {
		return nil, fmt.Errorf("%w: base ontology version changed concurrently (%d != %d)", ErrScenarioState, r.Meta.BaseOntologyVer, expectBaseOntVer)
	}
	bySeq := make(map[int64]ScenarioActionEntry, len(steps))
	for _, st := range steps {
		bySeq[st.Seq] = st
	}
	for i := range r.Actions {
		if upd, ok := bySeq[r.Actions[i].Seq]; ok {
			r.Actions[i].Edits = append([]Edit(nil), upd.Edits...)
			if len(upd.PlannedEffects) > 0 {
				r.Actions[i].PlannedEffects = append(json.RawMessage(nil), upd.PlannedEffects...)
			} else {
				r.Actions[i].PlannedEffects = nil
			}
			r.Actions[i].RequiresApproval = upd.RequiresApproval
		}
	}
	if overlay != nil {
		ov := overlay.Clone()
		ov.ScenarioID = scenarioID
		r.Overlay = ov
	}
	r.Meta.Status = ScenarioOpen
	r.Meta.UpdatedAt = time.Now().UTC()

	actions := make([]ScenarioActionEntry, len(r.Actions))
	for i, a := range r.Actions {
		a.Parameters = cloneProps(a.Parameters)
		a.Edits = append([]Edit(nil), a.Edits...)
		if len(a.PlannedEffects) > 0 {
			a.PlannedEffects = append(json.RawMessage(nil), a.PlannedEffects...)
		}
		actions[i] = a
	}
	return &ScenarioRecord{
		Meta:    r.Meta,
		Actions: actions,
		Overlay: r.Overlay.Clone(),
	}, nil
}

// RemoveScenarioAction implements ScenarioStore.
func (m *MemScenarioStore) RemoveScenarioAction(ctx context.Context, ontology, scenarioID string, seq int64, expect []int64, later []ScenarioActionEntry, overlay *ScenarioOverlay) (*ScenarioRecord, error) {
	m.mu.Lock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		m.mu.Unlock()
		return nil, ErrScenarioNotFound
	}
	present := make([]int64, len(r.Actions))
	for i, a := range r.Actions {
		present[i] = a.Seq
	}
	if err := checkStepRemoval(r.Meta.Status, seq, expect, present); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	r.Actions = slices.DeleteFunc(r.Actions, func(a ScenarioActionEntry) bool { return a.Seq == seq })
	m.mu.Unlock()
	return m.SaveRebasedScenario(ctx, ontology, scenarioID, 0, later, overlay)
}

// ---------- Cross-Ontology Linked Child Scenarios ----------

// EnsureCrossOntologyChildScenario atomically looks up or creates the 1:1 linked child scenario on
// targetOntology for a parent scenario, inheriting visibility, creator, and shares.
func (s *PGScenarioStore) EnsureCrossOntologyChildScenario(ctx context.Context, parent ScenarioMeta, targetOntology string, targetBaseVer int64) (*ScenarioRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	targetOntology = strings.TrimSpace(targetOntology)
	if parent.ScenarioID == "" || targetOntology == "" {
		return nil, ErrScenarioNotFound
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	candidateID := NewScenarioID()
	name := strings.TrimSpace(parent.Name)
	if name == "" {
		name = "Scenario"
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO edits.scenario
			(org_id, scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by)
		VALUES ($1, $2, $3, 'main', $4, $5, TRUE, $6, $7, $8, $9, 'OPEN', $10)
		ON CONFLICT (org_id, parent_scenario_id, ontology)
		WHERE parent_scenario_id IS NOT NULL AND is_cross_ontology_child = TRUE
		DO NOTHING`,
		orgID, candidateID, targetOntology, parent.ScenarioID, parent.Ontology,
		normalizeScenarioVisibility(parent.Visibility), targetBaseVer, name+" ("+targetOntology+")", parent.Description, parent.CreatedBy,
	)
	if err != nil {
		return nil, err
	}
	var childID string
	err = tx.QueryRow(ctx, `
		SELECT scenario_id FROM edits.scenario
		WHERE org_id = $1 AND parent_scenario_id = $2 AND ontology = $3 AND is_cross_ontology_child = TRUE`,
		orgID, parent.ScenarioID, targetOntology).Scan(&childID)
	if err != nil {
		return nil, err
	}
	// Sync explicit shares from parent to linked child so collaborators see the linked overlay cleanly.
	_, _ = tx.Exec(ctx, `
		INSERT INTO edits.scenario_share (id, org_id, scenario_id, subject_type, subject_id, role, granted_by)
		SELECT 'sh_' || substr(md5($2 || ':' || subject_type || ':' || subject_id), 1, 16),
		       org_id, $2, subject_type, subject_id, role, granted_by
		FROM edits.scenario_share
		WHERE org_id = $1 AND scenario_id = $3
		ON CONFLICT (org_id, scenario_id, subject_type, subject_id) DO UPDATE SET role = EXCLUDED.role`,
		orgID, childID, parent.ScenarioID)
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetScenario(ctx, targetOntology, childID)
}

// ListCrossOntologyChildScenarios loads all linked cross-ontology child scenarios for parentScenarioID ordered by ontology.
func (s *PGScenarioStore) ListCrossOntologyChildScenarios(ctx context.Context, parentOntology, parentScenarioID string) ([]*ScenarioRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.DB.Query(ctx, `
		SELECT scenario_id, ontology
		FROM edits.scenario
		WHERE org_id = $1 AND parent_scenario_id = $2 AND ($3 = '' OR parent_ontology = $3) AND is_cross_ontology_child = TRUE
		ORDER BY ontology ASC`, orgID, parentScenarioID, parentOntology)
	if err != nil {
		return nil, err
	}
	type pair struct{ id, ont string }
	var pairs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.id, &p.ont); err != nil {
			rows.Close()
			return nil, err
		}
		pairs = append(pairs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*ScenarioRecord, 0, len(pairs))
	for _, p := range pairs {
		rec, err := s.GetScenario(ctx, p.ont, p.id)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// GetCrossOntologyChildScenario resolves the linked child scenario on targetOntology for parentScenarioID.
func (s *PGScenarioStore) GetCrossOntologyChildScenario(ctx context.Context, parentScenarioID, targetOntology string) (*ScenarioRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	var childID string
	err := s.DB.QueryRow(ctx, `
		SELECT scenario_id FROM edits.scenario
		WHERE org_id = $1 AND parent_scenario_id = $2 AND ontology = $3 AND is_cross_ontology_child = TRUE`,
		orgID, parentScenarioID, targetOntology).Scan(&childID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetScenario(ctx, targetOntology, childID)
}

func (m *MemScenarioStore) EnsureCrossOntologyChildScenario(_ context.Context, parent ScenarioMeta, targetOntology string, targetBaseVer int64) (*ScenarioRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.records {
		if r.Meta.IsCrossOntologyChild && r.Meta.ParentScenarioID == parent.ScenarioID && r.Meta.Ontology == targetOntology {
			return cloneMemScenarioRecord(r), nil
		}
	}
	now := time.Now().UTC()
	childID := NewScenarioID()
	name := strings.TrimSpace(parent.Name)
	if name == "" {
		name = "Scenario"
	}
	meta := ScenarioMeta{
		ScenarioID:           childID,
		Ontology:             targetOntology,
		BranchName:           tenant.DefaultBranch,
		ParentScenarioID:     parent.ScenarioID,
		ParentOntology:       parent.Ontology,
		IsCrossOntologyChild: true,
		Visibility:           normalizeScenarioVisibility(parent.Visibility),
		BaseOntologyVer:      targetBaseVer,
		Name:                 name + " (" + targetOntology + ")",
		Description:          parent.Description,
		Status:               ScenarioOpen,
		CreatedBy:            parent.CreatedBy,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	rec := &ScenarioRecord{
		Meta: meta,
		Overlay: &ScenarioOverlay{
			ScenarioID: childID,
			Objects:    map[string]map[string]ScenarioObjectOverlay{},
			Links:      map[string][]ScenarioLinkOverlay{},
		},
	}
	m.records[childID] = rec
	if sh := m.shares[parent.ScenarioID]; len(sh) > 0 {
		cp := make([]ScenarioShare, len(sh))
		for i, item := range sh {
			item.ScenarioID = childID
			cp[i] = item
		}
		m.shares[childID] = cp
	}
	return cloneMemScenarioRecord(rec), nil
}

func (m *MemScenarioStore) ListCrossOntologyChildScenarios(_ context.Context, parentOntology, parentScenarioID string) ([]*ScenarioRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*ScenarioRecord
	for _, r := range m.records {
		if !r.Meta.IsCrossOntologyChild || r.Meta.ParentScenarioID != parentScenarioID {
			continue
		}
		if parentOntology != "" && r.Meta.ParentOntology != parentOntology {
			continue
		}
		out = append(out, cloneMemScenarioRecord(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Meta.Ontology < out[j].Meta.Ontology })
	return out, nil
}

func (m *MemScenarioStore) GetCrossOntologyChildScenario(_ context.Context, parentScenarioID, targetOntology string) (*ScenarioRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.records {
		if r.Meta.IsCrossOntologyChild && r.Meta.ParentScenarioID == parentScenarioID && r.Meta.Ontology == targetOntology {
			return cloneMemScenarioRecord(r), nil
		}
	}
	return nil, ErrScenarioNotFound
}

func cloneMemScenarioRecord(r *ScenarioRecord) *ScenarioRecord {
	actions := make([]ScenarioActionEntry, len(r.Actions))
	for i, a := range r.Actions {
		a.Parameters = cloneProps(a.Parameters)
		a.Edits = append([]Edit(nil), a.Edits...)
		if len(a.PlannedEffects) > 0 {
			a.PlannedEffects = append(json.RawMessage(nil), a.PlannedEffects...)
		}
		actions[i] = a
	}
	return &ScenarioRecord{
		Meta:    r.Meta,
		Actions: actions,
		Overlay: r.Overlay.Clone(),
	}
}
