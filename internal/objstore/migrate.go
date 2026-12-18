package objstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Data steps of ontology migrations (Spec §3.6). OMS runs them in the same transaction as the
// DDL from PlanDDLWith, after it.

// RenameEditedProperty renames the property in the edited-property markers of typ, so user edits
// keep protecting their values from the datasource under the new name. It returns the number of
// objects updated. The values themselves move with the column (PlanDDLWith renames it).
func RenameEditedProperty(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, from, to string) (int64, error) {
	m, err := meta(ont, typ)
	if err != nil {
		return 0, err
	}
	orgID := tenant.OrgFrom(ctx)
	tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_edited_props" = ("_edited_props" - $2::text) || jsonb_build_object($3::text, "_edited_props" -> $2::text)
WHERE "_org_id" = $1 AND "_edited_props" ? $2::text`, m.ident), orgID, from, to)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), renameSupplied(ctx, tx, m, from, to)
}

// BackfillProperty writes value into prop of every object of typ where it is NULL (backfill
// migration for a new required property) and returns the number of objects changed. Changed
// objects get a new version, like any other write.
func BackfillProperty(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, prop string, value any) (int64, error) {
	m, err := meta(ont, typ)
	if err != nil {
		return 0, err
	}
	c, err := m.lookup(prop)
	if err != nil {
		return 0, err
	}
	v, err := encodeValue(c.prop, value)
	if err != nil {
		return 0, err
	}
	col := ident(c.name)
	orgID := tenant.OrgFrom(ctx)
	tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = %s, "_version" = "_version" + 1, "_updated_at" = now() WHERE "_org_id" = $1 AND %s IS NULL`,
		m.ident, col, placeholder(c.prop, 2), col), orgID, v)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DropEditsResult reports what DropAllEdits removed.
type DropEditsResult struct {
	// Deleted lists the primary keys of objects that existed only because actions created them.
	Deleted []string `json:"-"`
	// DeletedCount is len(Deleted).
	DeletedCount int `json:"deleted"`
	// Reverted counts source-backed objects whose edit markers were cleared.
	Reverted int64 `json:"reverted"`
	// LinkRows counts many-to-many rows written by actions that were removed.
	LinkRows int64 `json:"linkRows"`
}

// DropAllEdits discards every user edit of typ so its objects follow the datasource again
// (dropAllEdits migration):
//
//   - objects created by actions and never supplied by the datasource or a pipeline are deleted;
//   - the edit markers of the other objects are cleared and their versions bumped, so the next
//     full sync of the indexer overwrites edited values, and brings back objects deleted by users
//     that the datasource still contains; what pipelines supply is restored right away;
//   - rows written by actions in many-to-many link tables touching typ are deleted, so the next
//     join-table sync restores the datasource rows.
//
// The edit history in edits.object_edit is kept. The caller must make the indexer run a full sync
// of typ afterwards (OMS resets its sync state in the same transaction).
func DropAllEdits(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string) (DropEditsResult, error) {
	var res DropEditsResult
	m, err := meta(ont, typ)
	if err != nil {
		return res, err
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := tx.Query(ctx, fmt.Sprintf(`DELETE FROM %s WHERE "_org_id" = $1 AND "_source_ts" IS NULL AND "_pipeline_ids" = '{}' RETURNING "_pk"`, m.ident), orgID)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var pk string
		if err := rows.Scan(&pk); err != nil {
			rows.Close()
			return res, err
		}
		res.Deleted = append(res.Deleted, pk)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	res.DeletedCount = len(res.Deleted)
	rows, err = tx.Query(ctx, fmt.Sprintf(`UPDATE %s SET "_edited_props" = '{}'::jsonb, "_edit_ts" = NULL,
  "_version" = "_version" + 1, "_updated_at" = now()
WHERE "_org_id" = $1 AND ("_edited_props" <> '{}'::jsonb OR "_edit_ts" IS NOT NULL)
RETURNING "_pk", "_pipeline_ids" <> '{}'`, m.ident), orgID)
	if err != nil {
		return res, err
	}
	var supplied []string
	var pk string
	var byPipeline bool
	tag, err := pgx.ForEachRow(rows, []any{&pk, &byPipeline}, func() error {
		if byPipeline {
			supplied = append(supplied, pk)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	res.Reverted = tag.RowsAffected()
	if err := New(tx).applySupplied(ctx, tx, ont, m, supplied, SyncOptions{EmitOutbox: true, InitialSync: true}, "MIGRATION", "system"); err != nil {
		return res, err
	}
	for _, name := range sortedKeys(ont.LinkTypes) {
		lt := ont.LinkTypes[name]
		if !isManyToMany(lt) || (lt.From.ObjectType != typ && lt.To.ObjectType != typ) {
			continue
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE "_org_id" = $1 AND "_source" = 'EDIT'`, tableIdent(LinkTableName(lt))), orgID)
		if err != nil {
			return res, err
		}
		res.LinkRows += tag.RowsAffected()
	}
	return res, nil
}

// LinkTypesTouching returns the many-to-many link types with typ on either side, sorted.
func LinkTypesTouching(ont *spec.CompiledOntology, typ string) []string {
	var out []string
	for _, name := range sortedKeys(ont.LinkTypes) {
		lt := ont.LinkTypes[name]
		if isManyToMany(lt) && (lt.From.ObjectType == typ || lt.To.ObjectType == typ) {
			out = append(out, name)
		}
	}
	return out
}
