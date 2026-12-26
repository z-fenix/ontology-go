package objstore

import (
	"context"
	"fmt"
	"strings"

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

// BatchBackfillResult reports one bounded batch of online migration backfill or property transformation.
type BatchBackfillResult struct {
	Scanned       int64
	Updated       int64
	SkippedEdited int64
	LastPK        string
	HasMore       bool
}

// EstimateObjectTableRows checks whether typ has more than syncLimit live rows in the active tenant
// without scanning the whole table, returning an estimated total count.
func EstimateObjectTableRows(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, syncLimit int64) (exceeds bool, estimated int64, err error) {
	m, err := meta(ont, typ)
	if err != nil {
		return false, 0, err
	}
	orgID := tenant.OrgFrom(ctx)
	var probe int64
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM (SELECT 1 FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" LIMIT $2) sub`, m.ident),
		orgID, syncLimit+1).Scan(&probe); err != nil {
		return false, 0, err
	}
	if probe <= syncLimit {
		return false, probe, nil
	}
	var relTuples float64
	_ = tx.QueryRow(ctx, `SELECT COALESCE(c.reltuples, 0) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'obj' AND c.relname = $1`,
		m.ot.TableName).Scan(&relTuples)
	est := int64(relTuples)
	if est < probe {
		est = probe
	}
	return true, est, nil
}

// BackfillPropertyBatch writes default value into prop for up to limit rows after afterPK where
// prop IS NULL and the property was not manually edited (`NOT (_edited_props ? prop)`).
func BackfillPropertyBatch(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, prop string, value any, afterPK string, limit int) (BatchBackfillResult, error) {
	var res BatchBackfillResult
	m, err := meta(ont, typ)
	if err != nil {
		return res, err
	}
	c, err := m.lookup(prop)
	if err != nil {
		return res, err
	}
	v, err := encodeValue(c.prop, value)
	if err != nil {
		return res, err
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT "_pk", COALESCE("_edited_props" ? $3::text, false), (%s IS NULL)
FROM %s
WHERE "_org_id" = $1 AND NOT "_deleted" AND "_pk" > $2
ORDER BY "_pk" ASC
LIMIT $4`, ident(c.name), m.ident), orgID, afterPK, prop, limit)
	if err != nil {
		return res, err
	}
	type candidate struct {
		pk     string
		edited bool
		isNull bool
	}
	var batch []candidate
	for rows.Next() {
		var cand candidate
		if err := rows.Scan(&cand.pk, &cand.edited, &cand.isNull); err != nil {
			rows.Close()
			return res, err
		}
		batch = append(batch, cand)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	res.Scanned = int64(len(batch))
	res.HasMore = len(batch) == limit
	col := ident(c.name)
	updateSQL := fmt.Sprintf(`UPDATE %s SET %s = %s, "_version" = "_version" + 1, "_updated_at" = now()
WHERE "_org_id" = $1 AND "_pk" = $2 AND %s IS NULL AND NOT COALESCE("_edited_props" ? $4::text, false)`,
		m.ident, col, placeholder(c.prop, 3), col)
	for _, cand := range batch {
		res.LastPK = cand.pk
		if cand.edited {
			res.SkippedEdited++
			continue
		}
		if !cand.isNull {
			continue
		}
		tag, err := tx.Exec(ctx, updateSQL, orgID, cand.pk, v, prop)
		if err != nil {
			return res, err
		}
		if tag.RowsAffected() == 0 {
			res.SkippedEdited++
		} else {
			res.Updated++
		}
	}
	return res, nil
}

// TransformPropertyBatch evaluates evalFn over persisted non-Cipher columns of up to limit rows
// after afterPK and writes the computed result into prop, strictly skipping any row where
// `_edited_props ? prop` is true so concurrent manual edits are never overwritten.
func TransformPropertyBatch(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, prop, afterPK string, limit int, evalFn func(props map[string]any) (any, error)) (BatchBackfillResult, error) {
	var res BatchBackfillResult
	m, err := meta(ont, typ)
	if err != nil {
		return res, err
	}
	targetCol, err := m.lookup(prop)
	if err != nil {
		return res, err
	}
	readCols := make([]column, 0, len(m.cols))
	selectParts := []string{`"_pk"`, `COALESCE("_edited_props" ? $3::text, false)`}
	for _, c := range m.cols {
		if c.prop.Cipher != nil {
			continue
		}
		readCols = append(readCols, c)
		selectParts = append(selectParts, exprCastForRead(ident(c.name), c.prop))
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT %s
FROM %s
WHERE "_org_id" = $1 AND NOT "_deleted" AND "_pk" > $2
ORDER BY "_pk" ASC
LIMIT $4`, strings.Join(selectParts, ", "), m.ident), orgID, afterPK, prop, limit)
	if err != nil {
		return res, err
	}
	type rowItem struct {
		pk     string
		edited bool
		props  map[string]any
	}
	var batch []rowItem
	for rows.Next() {
		var pk string
		var edited bool
		rawVals := make([]any, len(readCols))
		dest := make([]any, 0, len(readCols)+2)
		dest = append(dest, &pk, &edited)
		for i := range rawVals {
			dest = append(dest, &rawVals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return res, err
		}
		props := make(map[string]any, len(readCols))
		for i, c := range readCols {
			props[c.prop.APIName] = decodeValue(c.prop, rawVals[i])
		}
		batch = append(batch, rowItem{pk: pk, edited: edited, props: props})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	res.Scanned = int64(len(batch))
	res.HasMore = len(batch) == limit

	col := ident(targetCol.name)
	updateSQL := fmt.Sprintf(`UPDATE %s SET %s = %s, "_version" = "_version" + 1, "_updated_at" = now()
WHERE "_org_id" = $1 AND "_pk" = $2 AND NOT COALESCE("_edited_props" ? $4::text, false)`,
		m.ident, col, placeholder(targetCol.prop, 3))

	for _, item := range batch {
		res.LastPK = item.pk
		if item.edited {
			res.SkippedEdited++
			continue
		}
		outVal, err := evalFn(item.props)
		if err != nil {
			return res, fmt.Errorf("pk %s: %w", item.pk, err)
		}
		enc, err := encodeValue(targetCol.prop, outVal)
		if err != nil {
			return res, fmt.Errorf("pk %s encode %s: %w", item.pk, prop, err)
		}
		tag, err := tx.Exec(ctx, updateSQL, orgID, item.pk, enc, prop)
		if err != nil {
			return res, err
		}
		if tag.RowsAffected() == 0 {
			res.SkippedEdited++
		} else {
			res.Updated++
		}
	}
	return res, nil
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
