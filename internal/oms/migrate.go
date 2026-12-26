package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/acme/ontology/internal/objstore"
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
// dropAllEdits recorded by an earlier publish).
const (
	StepPending        = "PENDING"
	StepApplied        = "APPLIED"
	StepSkipped        = "SKIPPED"
	StepAlreadyApplied = "ALREADY_APPLIED"
)

// recordKey is the oms.applied_migration key. dropAllEdits is keyed by the migration alone so it
// runs once however many versions keep it in their sources; the other kinds happen when the diff
// says so, and are recorded per version.
func recordKey(m spec.Migration, version int64) string {
	if m.Type == spec.MigDropAllEdits {
		return m.Key()
	}
	return fmt.Sprintf("%s@%d", m.Key(), version)
}

// needsData reports whether a dropAllEdits can find edits to drop: the object type existed in the
// active version. Declared together with a new object type it is recorded as SKIPPED.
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
		st := MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: m.ObjectType, Status: StepPending}
		if m.Type == spec.MigDropAllEdits {
			switch {
			case done[m.Key()]:
				st.Status = StepAlreadyApplied
			case !needsData(active, m):
				st.Status = StepSkipped
			default:
				st.RequiresConfirmation = true
				if !ok[m.ObjectType] {
					unconfirmed = append(unconfirmed, m.ObjectType)
				}
			}
		}
		steps = append(steps, st)
	}
	for _, m := range plan.Skipped {
		steps = append(steps, MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: m.ObjectType, Status: StepSkipped})
	}
	sort.Strings(unconfirmed)
	return steps, unconfirmed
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
		st := MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: m.ObjectType, Status: StepApplied}
		rec := AppliedMigration{Key: recordKey(m, next.Version), Type: string(m.Type), ObjectType: m.ObjectType,
			Version: next.Version, Status: MigrationApplied, AppliedBy: actor}
		if m.Type == spec.MigDropAllEdits && !needsData(active, m) {
			rec.Status, st.Status = MigrationSkipped, StepSkipped
		}
		fresh, err := s.store.RecordMigration(ctx, tx, next.APIName, rec)
		if err != nil {
			return nil, err
		}
		if !fresh {
			st.Status = StepAlreadyApplied
			steps = append(steps, st)
			continue
		}
		if st.Status == StepApplied {
			var asyncQueued bool
			if st.Details, asyncQueued, err = s.dataStep(ctx, tx, next, m, rec.Key, actor); err != nil {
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
		steps = append(steps, MigrationStep{Key: m.Key(), Type: m.Type, ObjectType: m.ObjectType, Status: StepSkipped})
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
func (s *Service) dataStep(ctx context.Context, tx DB, next *spec.CompiledOntology, m spec.Migration, migKey, actor string) (map[string]any, bool, error) {
	switch m.Type {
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
	}
	// dropProperty and dropObjectType keep their columns and tables (soft delete).
	return map[string]any{}, false, nil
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
