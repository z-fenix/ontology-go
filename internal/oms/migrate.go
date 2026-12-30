package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// MigrationStep reports what a publish does (or, for a dry run, would do) with one declared
// migration.
type MigrationStep struct {
	Key                  string             `json:"key"`
	Type                 spec.MigrationKind `json:"type"`
	ObjectType           string             `json:"objectType,omitempty"`
	Status               string             `json:"status"`
	RequiresConfirmation bool               `json:"requiresConfirmation,omitempty"`
	Details              map[string]any     `json:"details,omitempty"`
}

// Migration step statuses: PENDING (dry run: would run), APPLIED (ran in this publish), SKIPPED
// (nothing to do: already in the active version, or no stored data yet), ALREADY_APPLIED (a
// dropAllEdits or transformProperty recorded by an earlier publish).
const (
	StepPending        = "PENDING"
	StepApplied        = "APPLIED"
	StepSkipped        = "SKIPPED"
	StepAlreadyApplied = "ALREADY_APPLIED"
)

// runsOnce reports whether m runs once however many versions keep it in their sources. The other kinds
// happen when the diff says so.
func runsOnce(m spec.Migration) bool {
	return m.Type == spec.MigDropAllEdits || m.Type == spec.MigTransformProperty
}

// recordKey is the oms.applied_migration key: the migration alone if it runs once, else with the version.
func recordKey(m spec.Migration, version int64) string {
	if runsOnce(m) {
		return m.Key()
	}
	return fmt.Sprintf("%s@%d", m.Key(), version)
}

// needsData reports whether a migration that runs once can find data to change: the object type existed in
// the active version. Declared together with a new object type it is recorded as SKIPPED.
func needsData(active *spec.CompiledOntology, m spec.Migration) bool {
	return active != nil && active.ObjectTypes[m.ObjectType] != nil
}

// planSteps lists every declared migration with what this publish does with it, and the object
// types whose dropAllEdits needs explicit confirmation.
func planSteps(active *spec.CompiledOntology, plan spec.MigrationPlan, done map[string]bool, confirmed []string) ([]MigrationStep, []string) {
	ok := map[string]bool{}
	for _, t := range confirmed {
		ok[t] = true
	}
	var steps []MigrationStep
	var unconfirmed []string
	for _, m := range plan.Apply {
		objType := m.ObjectType
		if objType == "" && m.Type == spec.MigRenameObjectType {
			objType = m.To
		}
		st := MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: objType, Status: StepPending}
		if m.Type == spec.MigRenameObjectType {
			st.Details = map[string]any{"from": m.From, "to": m.To}
		}
		switch {
		case !runsOnce(m):
		case done[m.Key()]:
			st.Status = StepAlreadyApplied
		case !needsData(active, m):
			st.Status = StepSkipped
		case m.Type == spec.MigDropAllEdits:
			st.RequiresConfirmation = true
			if !ok[m.ObjectType] {
				unconfirmed = append(unconfirmed, m.ObjectType)
			}
		}
		steps = append(steps, st)
	}
	for _, m := range plan.Skipped {
		objType := m.ObjectType
		if objType == "" && m.Type == spec.MigRenameObjectType {
			objType = m.To
		}
		steps = append(steps, MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: objType, Status: StepSkipped})
	}
	sort.Strings(unconfirmed)
	return steps, unconfirmed
}

// checkTransforms compares the transformProperty migrations of steps that ran before with what is declared now. One
// with a corrected expression goes on if its backfill failed, and is PENDING again. Otherwise a change would never
// take effect, so it is refused.
func (s *Service) checkTransforms(ctx context.Context, tx DB, ontology string, plan spec.MigrationPlan, steps []MigrationStep) error {
	for i, m := range plan.Apply {
		if m.Type != spec.MigTransformProperty || steps[i].Status != StepAlreadyApplied {
			continue
		}
		var same, failed bool
		if err := tx.QueryRow(ctx, `
SELECT COALESCE(a.object_type = $4 AND a.details->>'property' = $5 AND a.details->>'expr' = $6, false),
  COALESCE(j.status = 'FAILED' AND j.object_type = $4 AND j.property = $5, false)
FROM oms.applied_migration a
LEFT JOIN oms.migration_backfill_job j ON j.org_id = a.org_id AND j.ontology = a.ontology AND j.migration_key = a.migration_key
WHERE a.org_id = $1 AND a.ontology = $2 AND a.migration_key = $3`,
			tenant.OrgFrom(ctx), ontology, m.Key(), m.ObjectType, m.Property, m.Expr).Scan(&same, &failed); err != nil {
			return err
		}
		switch {
		case same:
		case failed:
			steps[i].Status = StepPending
		default:
			return apperr.Conflict("MIGRATION_CHANGED",
				"migration %s has already run and does not run again with its new content; give it another id to transform the data once more", m.Key()).
				WithDetails(map[string]any{"migration": m.Key(), "objectType": m.ObjectType, "property": m.Property})
		}
	}
	return nil
}

// applySchema runs the DDL and the data steps of the planned migrations in one transaction, and
// records each executed migration in oms.applied_migration (the audit record).
func (s *Service) applySchema(ctx context.Context, active, next *spec.CompiledOntology, plan spec.MigrationPlan, actor string) ([]MigrationStep, error) {
	stmts, err := objstore.PlanDDLWith(active, next, plan.Apply)
	if err != nil {
		return nil, err
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Bind tenant context for migration DML while keeping table-owner privilege for DDL.
	if err := tenant.ApplyTx(tenant.WithStrictRLS(ctx, false), tx); err != nil {
		return nil, err
	}
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return nil, fmt.Errorf("%w\n%s", err, stmt)
		}
	}
	var steps []MigrationStep
	enqueuedBackfill := false
	for _, m := range plan.Apply {
		objType := m.ObjectType
		if objType == "" && m.Type == spec.MigRenameObjectType {
			objType = m.To
		}
		st := MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: objType, Status: StepApplied}
		rec := AppliedMigration{Key: recordKey(m, next.Version), Type: string(m.Type), ObjectType: objType,
			Version: next.Version, Status: MigrationApplied, AppliedBy: actor}
		if runsOnce(m) && !needsData(active, m) {
			rec.Status, st.Status = MigrationSkipped, StepSkipped
		}
		if m.Type == spec.MigTransformProperty {
			rec.Details = map[string]any{"property": m.Property, "expr": m.Expr}
		}
		if m.Type == spec.MigRenameObjectType {
			rec.Details = map[string]any{"from": m.From, "to": m.To}
		}
		fresh, err := s.store.RecordMigration(ctx, tx, next.APIName, rec)
		if err != nil {
			return nil, err
		}
		if !fresh {
			st.Status = StepAlreadyApplied
			if m.Type == spec.MigTransformProperty {
				if st.Details, err = s.correctFailedTransform(ctx, tx, next, m); err != nil {
					return nil, err
				}
			}
			if st.Details != nil {
				st.Status, enqueuedBackfill = StepApplied, true
			}
			steps = append(steps, st)
			continue
		}
		if st.Status == StepApplied {
			var asyncQueued bool
			if st.Details, asyncQueued, err = s.dataStep(ctx, tx, active, next, m, rec.Key, actor); err != nil {
				return nil, fmt.Errorf("migration %s: %w", m.Key(), err)
			}
			if asyncQueued {
				enqueuedBackfill = true
			}
			if err := s.store.UpdateMigrationDetails(ctx, tx, next.APIName, rec.Key, st.Details); err != nil {
				return nil, err
			}
		}
		steps = append(steps, st)
	}
	for _, m := range plan.Skipped {
		objType := m.ObjectType
		if objType == "" && m.Type == spec.MigRenameObjectType {
			objType = m.To
		}
		steps = append(steps, MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: objType, Status: StepSkipped})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if enqueuedBackfill && s.backfillWorker != nil {
		s.backfillWorker.Wake()
	}
	return steps, nil
}

// dataStep runs the data part of one migration inside tx and returns what it changed.
func (s *Service) dataStep(ctx context.Context, tx DB, active, next *spec.CompiledOntology, m spec.Migration, migKey, actor string) (map[string]any, bool, error) {
	switch m.Type {
	case spec.MigRenameObjectType:
		details, err := migrateRenamedObjectTypeMetadata(ctx, tx, active, next, m)
		return details, false, err
	case spec.MigRenameProperty:
		markers, err := objstore.RenameEditedProperty(ctx, tx, next, m.ObjectType, m.From, m.To)
		if err != nil {
			return nil, false, err
		}
		history, err := renameEditHistory(ctx, tx, next.APIName, m.ObjectType, m.From, m.To)
		if err != nil {
			return nil, false, err
		}
		return map[string]any{"from": m.From, "to": m.To, "editMarkers": markers, "editHistory": history}, false, nil
	case spec.MigBackfill, spec.MigTransformProperty:
		return s.runOrEnqueueBackfill(ctx, tx, next, m, migKey, actor)
	case spec.MigDropAllEdits:
		details, err := dropAllEdits(ctx, tx, next, m)
		return details, false, err
	case spec.MigCastProperty:
		return map[string]any{"property": m.Property}, false, nil
	case spec.MigDropProperty:
		// dropProperty keeps its physical column (soft delete) until explicit storage reclamation.
		return map[string]any{"property": m.Property, "column": spec.ToSnake(m.Property)}, false, nil
	}
	// dropObjectType keeps its table (soft delete).
	return map[string]any{}, false, nil
}

// migrateRenamedObjectTypeMetadata carries forward indexer sync cursors, pgvector embeddings,
// and derived OpenFGA tuple metadata without locking or rewriting the physical obj.* table
// or historical obj_history.object_snapshot rows.
func migrateRenamedObjectTypeMetadata(ctx context.Context, tx DB, active, next *spec.CompiledOntology, m spec.Migration) (map[string]any, error) {
	orgID := tenant.OrgFrom(ctx)
	var oldFGAType, newFGAType, storageTable string
	if active != nil && active.ObjectTypes[m.From] != nil && active.ObjectTypes[m.From].Authz != nil {
		oldFGAType = active.ObjectTypes[m.From].Authz.FGAType
	}
	if next != nil && next.ObjectTypes[m.To] != nil {
		storageTable = next.ObjectTypes[m.To].TableName
		if next.ObjectTypes[m.To].Authz != nil {
			newFGAType = next.ObjectTypes[m.To].Authz.FGAType
		}
	}

	// 1. Carry forward indexer datasource watermarks so large tables do not trigger full re-imports.
	syncTag, err := tx.Exec(ctx, `
UPDATE indexer.sync_state
SET source = CASE
  WHEN source = 'object:' || $3 THEN 'object:' || $4
  WHEN source = $3 THEN $4
  ELSE 'object:' || $4 || substring(source from length('object:' || $3) + 1)
END
WHERE org_id = $1 AND ontology = $2
  AND (source = 'object:' || $3 OR source = $3 OR source LIKE 'object:' || $3 || ':%')`,
		orgID, next.APIName, m.From, m.To)
	if err != nil {
		return nil, err
	}

	// 2. Re-key pgvector embeddings cleanly (metadata column update; no re-embedding needed).
	embTag, err := tx.Exec(ctx, `
UPDATE obj_vector.object_embedding
SET object_type = $4, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND object_type = $3`,
		orgID, next.APIName, m.From, m.To)
	if err != nil {
		return nil, err
	}

	// 3. Migrate derived OpenFGA tuple records; when fgaType changed, mark confirmed = false so
	//    fga-sync atomically writes new tuples and cleans up old ones on its next settle tick.
	fgaTypeChanged := oldFGAType != newFGAType
	fgaTag, err := tx.Exec(ctx, `
UPDATE authz.derived_tuple
SET object_type = $4,
    confirmed = CASE WHEN $5::boolean THEN false ELSE confirmed END
WHERE org_id = $1 AND ontology = $2 AND object_type = $3`,
		orgID, next.APIName, m.From, m.To, fgaTypeChanged)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"from":                  m.From,
		"to":                    m.To,
		"storageTable":          storageTable,
		"syncStatesMigrated":    syncTag.RowsAffected(),
		"embeddingsMigrated":    embTag.RowsAffected(),
		"derivedTuplesMigrated": fgaTag.RowsAffected(),
		"fgaTypeChanged":        fgaTypeChanged,
	}, nil
}

// renameEditHistory renames the property in the stored edit records (changes and before) of typ,
// so the audit trail reads with the current names.
func renameEditHistory(ctx context.Context, tx DB, ontology, typ, from, to string) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	tag, err := tx.Exec(ctx, `UPDATE edits.object_edit SET
  changes = CASE WHEN changes ? $4::text THEN (changes - $4::text) || jsonb_build_object($5::text, changes -> $4::text) ELSE changes END,
  before = CASE WHEN before IS NOT NULL AND before ? $4::text THEN (before - $4::text) || jsonb_build_object($5::text, before -> $4::text) ELSE before END
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND (changes ? $4::text OR (before IS NOT NULL AND before ? $4::text))`, orgID, ontology, typ, from, to)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// dropAllEdits discards the user edits of an object type (objstore.DropAllEdits), tells fga-sync
// about deleted objects through the outbox, and makes the indexer resync the type from scratch.
func dropAllEdits(ctx context.Context, tx DB, next *spec.CompiledOntology, m spec.Migration) (map[string]any, error) {
	orgID := tenant.OrgFrom(ctx)
	res, err := objstore.DropAllEdits(ctx, tx, next, m.ObjectType)
	if err != nil {
		return nil, err
	}
	if len(res.Deleted) > 0 {
		payload, _ := json.Marshal(map[string]any{
			"source":          objstore.OutboxSourceDatasource,
			"op":              "DELETE",
			"initialSync":     true,
			"migration":       m.Key(),
			"ontologyVersion": next.Version,
		})
		if _, err := tx.Exec(ctx, `INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
SELECT $1, $2, $3, pk, 'ObjectEdited', $4::jsonb FROM unnest($5::text[]) AS pk`, orgID, next.APIName, m.ObjectType, payload, res.Deleted); err != nil {
			return nil, err
		}
	}
	sources := []string{"object:" + m.ObjectType}
	for _, lt := range objstore.LinkTypesTouching(next, m.ObjectType) {
		sources = append(sources, "link:"+lt)
	}
	tag, err := tx.Exec(ctx, `UPDATE indexer.sync_state
SET last_full_sync = NULL, full_sync_after_pk = NULL, full_sync_started_at = NULL, full_sync_seen = 0, full_sync_max_ts = NULL, full_sync_max_pk = NULL
WHERE org_id = $1 AND ontology = $2 AND source = ANY($3::text[])`,
		orgID, next.APIName, sources)
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": res.DeletedCount, "reverted": res.Reverted, "linkRows": res.LinkRows,
		"indexerSourcesReset": tag.RowsAffected()}, nil
}
