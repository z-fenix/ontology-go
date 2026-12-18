package objstore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// UserDeletedMarker is recorded in _edited_props when an action deletes an object, so a source
// row that still contains the object does not bring it back.
const UserDeletedMarker = "_deleted"

// SourceRow is one row read from an object type's datasource, keyed by property apiName.
type SourceRow struct {
	PK    string
	Props map[string]any
	TS    time.Time // value of the datasource timestampColumn, or the read time when there is none
}

// SyncOptions controls side effects of datasource synchronization (such as unified outbox events).
type SyncOptions struct {
	// EmitOutbox writes ObjectEdited events into edits.outbox inside the same transaction for
	// every inserted, effectively modified, resurrected, or soft-deleted row.
	EmitOutbox bool
	// InitialSync marks emitted outbox events as part of an object type's initial baseline load,
	// allowing automate-service to suppress historical event storms by default.
	InitialSync bool
}

// SyncStats counts what a sync did.
type SyncStats struct {
	Inserted  int `json:"inserted"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped"`
	Deleted   int `json:"deleted"`
}

// Add accumulates b into s.
func (s *SyncStats) Add(b SyncStats) {
	s.Inserted += b.Inserted
	s.Updated += b.Updated
	s.Unchanged += b.Unchanged
	s.Skipped += b.Skipped
	s.Deleted += b.Deleted
}

type currentState struct {
	edited  map[string]time.Time
	editTS  *time.Time
	props   map[string]any
	deleted bool
}

type mergePlan struct {
	write map[string]any // properties the source may write
	clear []string       // edited markers to drop because the source value won
	skip  bool           // the row must not touch the object at all
}

// planMerge applies the object type's conflict strategy (Spec §5.2):
//
//	APPLY_USER_EDITS  — an edited property keeps the user's value; the source updates the rest.
//	MOST_RECENT_VALUE — for each property, when the source row is newer than that property's edit
//	                    timestamp (falling back to _edit_ts if unset), the source overwrites it
//	                    and clears its edit marker; properties edited more recently keep user values.
//
// An object deleted by a user stays deleted under both strategies.
func planMerge(strategy spec.ConflictStrategy, row SourceRow, cur *currentState) mergePlan {
	if cur == nil {
		return mergePlan{write: row.Props}
	}
	if cur.deleted {
		if _, userDeleted := cur.edited[UserDeletedMarker]; userDeleted {
			return mergePlan{skip: true}
		}
	}
	p := mergePlan{write: map[string]any{}}
	for k, v := range row.Props {
		editAt, isEdited := cur.edited[k]
		if isEdited {
			if strategy != spec.MostRecentValue {
				continue
			}
			ts := editAt
			if ts.IsZero() && cur.editTS != nil {
				ts = *cur.editTS
			}
			if ts.IsZero() || !row.TS.After(ts) {
				continue
			}
			p.clear = append(p.clear, k)
		}
		p.write[k] = v
	}
	sort.Strings(p.clear)
	return p
}

func sourceMeta(ont *spec.CompiledOntology, typ string) (*tableMeta, error) {
	m, err := meta(ont, typ)
	if err != nil {
		return nil, err
	}
	if m.ot.Datasource == nil {
		return nil, fmt.Errorf("%w: object type %s has no datasource", ErrUnknownType, typ)
	}
	return m, nil
}

func loadState(ctx context.Context, tx DB, m *tableMeta, pks []string, withProps bool) (map[string]*currentState, error) {
	out := map[string]*currentState{}
	if len(pks) == 0 {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	if !withProps {
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT "_pk", "_edited_props"::text, "_edit_ts", "_deleted" FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.ident), orgID, pks)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var pk, rawEdited string
			st := &currentState{}
			if err := rows.Scan(&pk, &rawEdited, &st.editTS, &st.deleted); err != nil {
				return nil, err
			}
			_, st.edited = decodeEditedProps(rawEdited)
			out[pk] = st
		}
		return out, rows.Err()
	}

	q := fmt.Sprintf(`SELECT "_edit_ts", %s FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.selectList(), m.ident)
	rows, err := tx.Query(ctx, q, orgID, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var editTS *time.Time
		vals := make([]any, len(m.cols))
		var rowOrg, pk, rid, rawEdited string
		var rowMarkings []string
		var ver int64
		var deleted bool
		dest := []any{&editTS, &rowOrg, &pk, &rid, &ver, &rowMarkings, &rawEdited, &deleted}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		_, editedAt := decodeEditedProps(rawEdited)
		props := make(map[string]any, len(m.cols))
		for i, c := range m.cols {
			props[c.prop.APIName] = decodeValue(c.prop, vals[i])
		}
		out[pk] = &currentState{
			edited:  editedAt,
			editTS:  editTS,
			props:   props,
			deleted: deleted,
		}
	}
	return out, rows.Err()
}

// storedProps keeps the properties materialized in PostgreSQL and sets the primary key.
func storedProps(m *tableMeta, row SourceRow) (map[string]any, error) {
	out := make(map[string]any, len(row.Props)+1)
	for k, v := range row.Props {
		if _, ok := m.byProp[k]; ok {
			out[k] = v
		}
	}
	pk, err := pkToValue(m.ot.Properties[m.ot.PrimaryKey], row.PK)
	if err != nil {
		return nil, err
	}
	out[m.ot.PrimaryKey] = pk
	return out, nil
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// UpsertFromSource merges datasource rows into the object table inside tx without emitting outbox
// events (for direct store callers). Indexer uses UpsertFromSourceWith with EmitOutbox: true.
func (s *Store) UpsertFromSource(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, rows []SourceRow) (SyncStats, error) {
	return s.UpsertFromSourceWith(ctx, tx, ont, typ, rows, SyncOptions{})
}

// UpsertFromSourceWith merges datasource rows into the object table inside tx. A changed object
// gets a new _version, so actions that read it earlier fail with STALE_OBJECT and re-read; an
// object whose values did not change keeps its version.
func (s *Store) UpsertFromSourceWith(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, rows []SourceRow, opts SyncOptions) (SyncStats, error) {
	var st SyncStats
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return st, err
	}
	strategy := m.ot.Datasource.ConflictStrategy
	pks := make([]string, 0, len(rows))
	for _, r := range rows {
		pks = append(pks, r.PK)
	}
	cur, err := loadState(ctx, tx, m, pks, opts.EmitOutbox)
	if err != nil {
		return st, err
	}
	for _, r := range rows {
		if r.PK == "" {
			st.Skipped++
			continue
		}
		props, err := storedProps(m, r)
		if err != nil {
			return st, err
		}
		row := SourceRow{PK: r.PK, Props: props, TS: r.TS}
		state := cur[r.PK]
		if state == nil {
			ok, err := insertSource(ctx, tx, m, row)
			if err != nil {
				return st, fmt.Errorf("%s/%s: %w", typ, r.PK, err)
			}
			if ok {
				st.Inserted++
				if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
					Ontology:      ont.APIName,
					ObjectType:    typ,
					PK:            r.PK,
					Op:            "SYNC",
					Source:        "DATASOURCE",
					Actor:         "indexer",
					AfterProps:    cloneMap(props),
					ChangedFields: ChangedFields(nil, props),
				}); err != nil {
					return st, err
				}
				if opts.EmitOutbox {
					if err := EmitObjectEdited(ctx, tx, typ, r.PK, ObjectEditedPayload{
						Ontology:        ont.APIName,
						Source:          OutboxSourceDatasource,
						Op:              OpCreate,
						OntologyVersion: ont.Version,
						InitialSync:     opts.InitialSync,
						ChangedFields:   ChangedFields(nil, props),
					}); err != nil {
						return st, err
					}
				}
				cur[r.PK] = &currentState{edited: map[string]time.Time{}, props: cloneMap(props)}
			} else {
				st.Skipped++ // created concurrently (e.g. by an action); merged on the next run
			}
			continue
		}
		plan := planMerge(strategy, row, state)
		if plan.skip {
			st.Skipped++
			continue
		}
		wasDeleted := state.deleted
		before := cloneMap(state.props)
		changed, err := updateSource(ctx, tx, m, row, plan, strategy == spec.MostRecentValue)
		if err != nil {
			return st, fmt.Errorf("%s/%s: %w", typ, r.PK, err)
		}
		if changed {
			st.Updated++
			state.deleted = false
			for _, clr := range plan.clear {
				delete(state.edited, clr)
			}
			if state.props != nil {
				for k, v := range plan.write {
					state.props[k] = v
				}
			}
			afterSnap := cloneMap(state.props)
			if afterSnap == nil {
				afterSnap = cloneMap(plan.write)
			}
			if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
				Ontology:      ont.APIName,
				ObjectType:    typ,
				PK:            r.PK,
				Op:            "SYNC",
				Source:        "DATASOURCE",
				Actor:         "indexer",
				BeforeProps:   before,
				AfterProps:    afterSnap,
				ChangedFields: ChangedFields(before, plan.write),
			}); err != nil {
				return st, err
			}
			if opts.EmitOutbox {
				if wasDeleted {
					if err := EmitObjectEdited(ctx, tx, typ, r.PK, ObjectEditedPayload{
						Ontology:        ont.APIName,
						Source:          OutboxSourceDatasource,
						Op:              OpCreate,
						OntologyVersion: ont.Version,
						InitialSync:     opts.InitialSync,
						ChangedFields:   ChangedFields(nil, state.props),
					}); err != nil {
						return st, err
					}
				} else if cf := ChangedFields(before, plan.write); len(cf) > 0 {
					if err := EmitObjectEdited(ctx, tx, typ, r.PK, ObjectEditedPayload{
						Ontology:        ont.APIName,
						Source:          OutboxSourceDatasource,
						Op:              OpModify,
						OntologyVersion: ont.Version,
						InitialSync:     opts.InitialSync,
						Before:          before,
						ChangedFields:   cf,
					}); err != nil {
						return st, err
					}
				}
			}
		} else {
			st.Unchanged++
		}
	}
	return st, nil
}

func insertSource(ctx context.Context, tx DB, m *tableMeta, row SourceRow) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	cols := []string{`"_org_id"`, `"_pk"`, `"_rid"`, `"_source_ts"`}
	vals := []string{"$1", "$2", "$3", "$4"}
	args := []any{orgID, row.PK, newRID(), row.TS}
	for _, name := range propNames(row.Props) {
		c := m.byProp[name]
		v, err := encodeValue(c.prop, row.Props[name])
		if err != nil {
			return false, err
		}
		args = append(args, v)
		cols = append(cols, ident(c.name))
		vals = append(vals, placeholder(c.prop, len(args)))
	}
	q := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT ("_org_id", "_pk") DO NOTHING RETURNING "_version"`,
		m.ident, strings.Join(cols, ", "), strings.Join(vals, ", "))
	var ver int64
	err := tx.QueryRow(ctx, q, args...).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// updateSource writes the plan only when a value actually differs (compared in SQL, so numeric
// scale and JSON key order never cause spurious version bumps), or to undo a source deletion.
func updateSource(ctx context.Context, tx DB, m *tableMeta, row SourceRow, plan mergePlan, trackTS bool) (bool, error) {
	clear := plan.clear
	if clear == nil {
		clear = []string{}
	}
	orgID := tenant.OrgFrom(ctx)
	args := []any{orgID, row.PK, row.TS, clear}
	var sets, diffs []string
	for _, name := range propNames(plan.write) {
		if name == m.ot.PrimaryKey {
			continue
		}
		c := m.byProp[name]
		v, err := encodeValue(c.prop, plan.write[name])
		if err != nil {
			return false, err
		}
		args = append(args, v)
		ph := placeholder(c.prop, len(args))
		sets = append(sets, ident(c.name)+" = "+ph)
		diffs = append(diffs, ident(c.name)+" IS DISTINCT FROM "+ph)
	}
	diffs = append(diffs, `"_deleted"`, `EXISTS (SELECT 1 FROM unnest($4::text[]) AS k WHERE "_edited_props" ? k)`)
	sets = append(sets,
		`"_source_ts" = $3`,
		`"_deleted" = false`,
		`"_version" = "_version" + 1`,
		`"_updated_at" = now()`,
		`"_edited_props" = "_edited_props" - $4::text[]`,
	)
	q := fmt.Sprintf(`UPDATE %s SET %s WHERE "_org_id" = $1 AND "_pk" = $2 AND (%s)`, m.ident, strings.Join(sets, ", "), strings.Join(diffs, " OR "))
	tag, err := tx.Exec(ctx, q, args...)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		return true, nil
	}
	if trackTS { // keep the source timestamp current without bumping the version
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_source_ts" = $3 WHERE "_org_id" = $1 AND "_pk" = $2 AND "_source_ts" IS DISTINCT FROM $3`, m.ident), orgID, row.PK, row.TS); err != nil {
			return false, err
		}
	}
	return false, nil
}

const deleteFromSource = `UPDATE %s SET "_deleted" = true, "_version" = "_version" + 1, "_updated_at" = now()
WHERE "_org_id" = $1 AND "_source_ts" IS NOT NULL AND NOT "_deleted" AND %s`

// DeleteFromSource soft-deletes objects whose source rows were deleted. Objects created only by
// actions (no source timestamp) are never touched.
func (s *Store) DeleteFromSource(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, pks []string) (int, error) {
	return s.DeleteFromSourceWith(ctx, tx, ont, typ, pks, SyncOptions{})
}

// DeleteFromSourceWith soft-deletes objects whose source rows were deleted, optionally emitting
// unified ObjectEdited(DELETE) outbox events with before snapshots.
func (s *Store) DeleteFromSourceWith(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, pks []string, opts SyncOptions) (int, error) {
	return s.deleteWhere(ctx, tx, ont, typ, `"_pk" = ANY($2::text[])`, pks, opts)
}

// MarkMissingFromSource soft-deletes source-backed objects absent from a full snapshot.
func (s *Store) MarkMissingFromSource(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, present []string) (int, error) {
	return s.MarkMissingFromSourceWith(ctx, tx, ont, typ, present, SyncOptions{})
}

// MarkMissingFromSourceWith soft-deletes source-backed objects absent from a full snapshot,
// optionally emitting unified ObjectEdited(DELETE) outbox events with before snapshots.
func (s *Store) MarkMissingFromSourceWith(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, present []string, opts SyncOptions) (int, error) {
	if present == nil {
		present = []string{}
	}
	return s.deleteWhere(ctx, tx, ont, typ, `NOT ("_pk" = ANY($2::text[]))`, present, opts)
}

func (s *Store) deleteWhere(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, cond string, pks []string, opts SyncOptions) (int, error) {
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return 0, err
	}
	orgID := tenant.OrgFrom(ctx)
	if !opts.EmitOutbox {
		tag, err := tx.Exec(ctx, fmt.Sprintf(deleteFromSource, m.ident, cond), orgID, pks)
		if err != nil {
			return 0, err
		}
		return int(tag.RowsAffected()), nil
	}
	q := fmt.Sprintf(deleteFromSource+" RETURNING %s", m.ident, cond, m.selectList())
	rows, err := tx.Query(ctx, q, orgID, pks)
	if err != nil {
		return 0, err
	}
	var deleted []*Object
	for rows.Next() {
		o, err := m.scan(rows.Scan)
		if err != nil {
			rows.Close()
			return 0, err
		}
		deleted = append(deleted, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, o := range deleted {
		if err := EmitObjectEdited(ctx, tx, typ, o.Ref.PK, ObjectEditedPayload{
			Ontology:        ont.APIName,
			Source:          OutboxSourceDatasource,
			Op:              OpDelete,
			OntologyVersion: ont.Version,
			InitialSync:     opts.InitialSync,
			Before:          o.Props,
			ChangedFields:   propNames(o.Props),
		}); err != nil {
			return 0, err
		}
	}
	return len(deleted), nil
}

// CountSourced returns how many live objects of typ came from the datasource.
func (s *Store) CountSourced(ctx context.Context, db DB, ont *spec.CompiledOntology, typ string) (int, error) {
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return 0, err
	}
	var n int
	err = db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND "_source_ts" IS NOT NULL AND NOT "_deleted"`, m.ident), tenant.OrgFrom(ctx)).Scan(&n)
	return n, err
}

// SyncLinkPairs merges a many-to-many link's join-table rows. Rows changed by actions
// (_source = 'EDIT', including user unlinks) are never overwritten. With full=true, datasource
// rows absent from pairs are soft-deleted.
func (s *Store) SyncLinkPairs(ctx context.Context, tx DB, lt *spec.LinkType, from, to []string, full bool) (SyncStats, error) {
	var st SyncStats
	if !isManyToMany(lt) {
		return st, fmt.Errorf("%w: link %s is not many-to-many", ErrUnknownType, lt.APIName)
	}
	if len(from) != len(to) {
		return st, fmt.Errorf("%w: from/to length mismatch", ErrInvalidEdit)
	}
	seen := map[[2]string]bool{}
	f, t := []string{}, []string{}
	for i := range from {
		k := [2]string{from[i], to[i]}
		if from[i] == "" || to[i] == "" || seen[k] {
			continue
		}
		seen[k] = true
		f, t = append(f, from[i]), append(t, to[i])
	}
	orgID := tenant.OrgFrom(ctx)
	table := tableIdent(LinkTableName(lt))
	tag, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO %s AS l ("_org_id", "from_pk", "to_pk", "_source", "_deleted")
SELECT $1, s.f, s.t, 'DATASOURCE', false FROM unnest($2::text[], $3::text[]) AS s(f, t)
ON CONFLICT ("_org_id", "from_pk", "to_pk") DO UPDATE SET "_deleted" = false, "_updated_at" = now()
WHERE l."_source" = 'DATASOURCE' AND l."_deleted"`, table), orgID, f, t)
	if err != nil {
		return st, err
	}
	st.Inserted = int(tag.RowsAffected())
	if full {
		tag, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE %s AS l SET "_deleted" = true, "_updated_at" = now()
WHERE l."_org_id" = $1 AND l."_source" = 'DATASOURCE' AND NOT l."_deleted"
  AND NOT EXISTS (SELECT 1 FROM unnest($2::text[], $3::text[]) AS s(f, t) WHERE s.f = l."from_pk" AND s.t = l."to_pk")`, table), orgID, f, t)
		if err != nil {
			return st, err
		}
		st.Deleted = int(tag.RowsAffected())
	}
	return st, nil
}
