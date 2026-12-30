package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// UserDeletedMarker is recorded in _edited_props when an action deletes an object, so a source
// row that still contains the object does not bring it back.
const UserDeletedMarker = "_deleted"

// SourceRow is one row read from an object type's datasource, keyed by property apiName.
type SourceRow struct {
	PK       string
	Props    map[string]any
	Markings []string  // optional CBAC markings inherited from policy/parents (strict union)
	TS       time.Time // value of the datasource timestampColumn, or the read time when there is none
}

// SyncOptions controls side effects of datasource synchronization (such as unified outbox events).
type SyncOptions struct {
	// EmitOutbox writes ObjectEdited events into edits.outbox inside the same transaction for
	// every inserted, effectively modified, resurrected, or soft-deleted row.
	EmitOutbox bool
	// InitialSync marks emitted outbox events as part of an object type's initial baseline load,
	// allowing automate-service to suppress historical event storms by default.
	InitialSync bool
	// HoldEvents keeps the events back until ReleaseHeldEvents; see HoldObjectEdited.
	HoldEvents bool
	// PipelineID is the pipeline that supplies the rows, and PipelineActor who started its run. Both are empty for
	// rows of the type's own datasource.
	PipelineID    string
	PipelineActor string
	// SourceID identifies which datasource entry in ObjectType.Datasources produced these rows.
	// Empty defaults to the single datasource binding.
	SourceID string
	// TrackSourceTS notes the timestamp of a row even when no value differs, which SkipOlder relies on.
	TrackSourceTS bool
	// SkipOlder leaves an object alone when the row is older than the one that the datasource supplied last. It is for
	// sources whose rows do not arrive in the order of their timestamps.
	SkipOlder bool
}

// origin names the source and actor that the history of an object shows for a synced row.
func (o SyncOptions) origin() (source, actor string) {
	if o.PipelineID != "" {
		return "PIPELINE", o.PipelineActor
	}
	return "DATASOURCE", "indexer"
}

// SyncStats counts what a sync did.
type SyncStats struct {
	Inserted           int `json:"inserted"`
	Updated            int `json:"updated"`
	Unchanged          int `json:"unchanged"`
	Skipped            int `json:"skipped"`
	Deleted            int `json:"deleted"`
	StateMachineDrifts int `json:"stateMachineDrifts,omitempty"`
	Quarantined        int `json:"quarantined,omitempty"`
}

// Add accumulates b into s.
func (s *SyncStats) Add(b SyncStats) {
	s.Inserted += b.Inserted
	s.Updated += b.Updated
	s.Unchanged += b.Unchanged
	s.Skipped += b.Skipped
	s.Deleted += b.Deleted
	s.StateMachineDrifts += b.StateMachineDrifts
	s.Quarantined += b.Quarantined
}

type currentState struct {
	edited  map[string]time.Time
	editTS  *time.Time
	props   map[string]any
	deleted bool
	sourced bool // the datasource supplies this object, or did until it deleted it
	// sourceTS is the timestamp of the row that it supplied last, if sourced.
	sourceTS *time.Time
	// unsourced are the properties that it does not supply, sorted.
	unsourced []string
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
	if len(m.ot.EffectiveDatasources()) == 0 {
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
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT "_pk", "_edited_props"::text, "_edit_ts", "_deleted", "_source_ts", "_unsourced_props" FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.ident), orgID, pks)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var pk, rawEdited string
			st := &currentState{}
			if err := rows.Scan(&pk, &rawEdited, &st.editTS, &st.deleted, &st.sourceTS, &st.unsourced); err != nil {
				return nil, err
			}
			st.sourced = st.sourceTS != nil
			_, st.edited = decodeEditedProps(rawEdited)
			out[pk] = st
		}
		return out, rows.Err()
	}

	q := fmt.Sprintf(`SELECT "_edit_ts", "_source_ts", "_unsourced_props", %s FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.selectList(), m.ident)
	rows, err := tx.Query(ctx, q, orgID, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var editTS, sourceTS *time.Time
		vals := make([]any, len(m.cols))
		var rowOrg, pk, rid, rawEdited string
		var rowMarkings []string
		var ver int64
		var deleted bool
		var unsourced []string
		dest := []any{&editTS, &sourceTS, &unsourced, &rowOrg, &pk, &rid, &ver, &rowMarkings, &rawEdited, &deleted}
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
			edited:    editedAt,
			editTS:    editTS,
			props:     props,
			deleted:   deleted,
			sourced:   sourceTS != nil,
			sourceTS:  sourceTS,
			unsourced: unsourced,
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

const cipherEnvelopePrefix = "CIPHER::v1::"

// sealSourceCipherProps encrypts the values of props that belong in encrypted properties. stored has the values that a
// row of this source would replace; where nothing changed, their ciphertext stays, so that the row is no update.
func (s *Store) sealSourceCipherProps(ctx context.Context, m *tableMeta, props, stored map[string]any) error {
	if m == nil || len(props) == 0 {
		return nil
	}
	for k, v := range props {
		if v == nil {
			continue
		}
		p := m.ot.Properties[k]
		if p == nil || p.Cipher == nil {
			continue
		}
		str, ok := v.(string)
		if !ok {
			str = fmt.Sprintf("%v", v)
		}
		if str == "" {
			continue
		}
		if strings.HasPrefix(str, cipherEnvelopePrefix+p.Cipher.Channel+"::") {
			continue
		}
		if s.CipherSealer == nil {
			return fmt.Errorf("%w: cipher property %s.%s (channel %q) cannot be synced without a configured CipherSealer",
				ErrInvalidEdit, m.ot.APIName, k, p.Cipher.Channel)
		}
		current, _ := stored[k].(string)
		sealed, err := s.CipherSealer(ctx, p.Cipher.Channel, p.Cipher.EffectiveMaskPattern(), str, current)
		if err != nil {
			return fmt.Errorf("seal cipher property %s.%s: %w", m.ot.APIName, k, err)
		}
		props[k] = sealed
	}
	return nil
}

// UpsertFromSource merges datasource rows into the object table inside tx without emitting outbox
// events (for direct store callers). Indexer uses UpsertFromSourceWith with EmitOutbox: true.
func (s *Store) UpsertFromSource(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, rows []SourceRow) (SyncStats, error) {
	return s.UpsertFromSourceWith(ctx, tx, ont, typ, rows, SyncOptions{})
}

// UpsertFromSourceWith merges datasource rows into the object table inside tx, or those of a pipeline. A changed
// object gets a new _version, so actions that read it earlier fail with STALE_OBJECT and re-read; an
// object whose values did not change keeps its version.
func (s *Store) UpsertFromSourceWith(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ string, rows []SourceRow, opts SyncOptions) (SyncStats, error) {
	var st SyncStats
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return st, err
	}
	if opts.PipelineID == "" && (m.ot.IsMultiDatasource() || opts.SourceID != "") {
		return s.upsertMultiSource(ctx, tx, ont, m, rows, opts)
	}
	strategy := m.ot.EffectiveDatasources()[0].ConflictStrategy
	pks := make([]string, 0, len(rows))
	for _, r := range rows {
		pks = append(pks, r.PK)
	}
	cur, err := loadState(ctx, tx, m, pks, opts.EmitOutbox || m.ot.StateMachine != nil || m.encrypted())
	if err != nil {
		return st, err
	}
	var driftSamples []StateMachineDriftSample
	var quarantineRows []StateMachineDriftSample
	erased, err := loadErasedPKs(ctx, tx, ont.APIName, typ, pks)
	if err != nil {
		return st, err
	}
	mergedSources, err := LoadActiveMergedSourcePKs(ctx, tx, ont.APIName, typ, pks)
	if err != nil {
		return st, err
	}
	source, actor := opts.origin()
	fromPipeline := opts.PipelineID != ""
	supplied := map[string]map[string]any{} // by a pipeline
	unsourced := map[string][]string{}      // objects by the properties the datasource does not supply, where that is new
	note := func(pk string, props map[string]any, known []string) {
		if fromPipeline {
			supplied[pk] = props
		} else if names := m.unsourced(props); !slices.Equal(names, known) {
			key := strings.Join(names, ",")
			unsourced[key] = append(unsourced[key], pk)
		}
	}
	for part := range distinctChunks(rows, syncChunk) {
		var writes []rowWrite
		var pending []pendingWrite
		for _, r := range part {
			if r.PK == "" || erased[r.PK] || mergedSources[r.PK] != "" {
				st.Skipped++
				continue
			}
			props, err := storedProps(m, r)
			if err != nil {
				return st, err
			}
			var stored map[string]any
			if state := cur[r.PK]; state != nil {
				stored = state.props
			}
			if err := s.sealSourceCipherProps(ctx, m, props, stored); err != nil {
				return st, err
			}
			next := pendingWrite{row: SourceRow{PK: r.PK, Props: props, TS: r.TS}, state: cur[r.PK]}
			var w rowWrite
			if state := next.state; state == nil {
				if violated, fromSt, toSt, reason := CheckStateMachineSyncTransition(m.ot, nil, false, true, props); violated {
					sample := StateMachineDriftSample{PK: r.PK, FromState: fromSt, ToState: toSt, Reason: reason, Payload: props}
					if len(driftSamples) < 10 {
						driftSamples = append(driftSamples, sample)
					}
					if m.ot.StateMachine.EffectiveEnforceOnSync() == "BLOCK" {
						st.Skipped++
						st.Quarantined++
						if !fromPipeline {
							quarantineRows = append(quarantineRows, sample)
						}
						continue
					}
					st.StateMachineDrifts++
				}
				w, err = insertSource(ctx, m, next.row, !fromPipeline)
			} else {
				if opts.SkipOlder && !state.deleted && state.sourced && r.TS.Before(*state.sourceTS) {
					st.Skipped++
					continue
				}
				next.plan = planMerge(strategy, next.row, state)
				if next.plan.skip {
					st.Skipped++
					continue
				}
				switch {
				case !fromPipeline || !state.sourced:
				case state.deleted: // nothing is left of what the datasource supplied
					for _, name := range m.unsourced(props) {
						if _, edited := state.edited[name]; !edited {
							next.plan.write[name] = nil
						}
					}
					state.sourced = false
				default:
					next.plan.only(state.unsourced)
				}
				if violated, fromSt, toSt, reason := CheckStateMachineSyncTransition(m.ot, state.props, state.deleted, false, next.plan.write); violated {
					sample := StateMachineDriftSample{PK: r.PK, FromState: fromSt, ToState: toSt, Reason: reason, Payload: props}
					if len(driftSamples) < 10 {
						driftSamples = append(driftSamples, sample)
					}
					if m.ot.StateMachine.EffectiveEnforceOnSync() == "BLOCK" {
						st.Skipped++
						st.Quarantined++
						if !fromPipeline {
							quarantineRows = append(quarantineRows, sample)
						}
						continue
					}
					st.StateMachineDrifts++
				}
				note(r.PK, props, state.unsourced)
				next.trackTS = !fromPipeline && (strategy == spec.MostRecentValue || !state.sourced || opts.TrackSourceTS)
				w, err = updateSource(ctx, m, next.row, next.plan, fromPipeline)
			}
			if err != nil {
				return st, fmt.Errorf("%s/%s: %w", typ, r.PK, err)
			}
			writes, pending = append(writes, w), append(pending, next)
		}
		written, err := writeRows(ctx, tx, typ, writes)
		if err != nil {
			return st, err
		}

		var log changeLog
		var timestamps []rowWrite // of objects that stay as they are
		for i, w := range pending {
			pk, props, state := w.row.PK, w.row.Props, w.state
			switch {
			case state == nil && !written[i]:
				st.Skipped++ // created concurrently (e.g. by an action); merged on the next run
				continue
			case !written[i]:
				st.Unchanged++
				if w.trackTS {
					timestamps = append(timestamps, trackSourceTS(ctx, m, w.row))
				}
				continue
			}
			snap := ObjectSnapshot{Ontology: ont.APIName, ObjectType: typ, PK: pk, Op: "SYNC", Source: source, Actor: actor}
			event := ObjectEditedPayload{
				Ontology:        ont.APIName,
				Source:          OutboxSourceDatasource,
				Op:              OpCreate,
				OntologyVersion: ont.Version,
				InitialSync:     opts.InitialSync,
			}
			if state == nil {
				st.Inserted++
				snap.AfterProps, snap.ChangedFields = props, ChangedFields(nil, props)
				event.After, event.ChangedFields = props, snap.ChangedFields
				cur[pk] = &currentState{edited: map[string]time.Time{}, props: props, sourced: !fromPipeline, sourceTS: &w.row.TS}
				note(pk, props, nil)
			} else {
				st.Updated++
				for _, clr := range w.plan.clear {
					delete(state.edited, clr)
				}
				before, after := state.props, w.plan.write
				if before != nil {
					after = cloneMap(before)
					maps.Copy(after, w.plan.write)
					state.props = after
				}
				snap.BeforeProps, snap.AfterProps, snap.ChangedFields = before, after, ChangedFields(before, w.plan.write)
				if state.deleted {
					event.After, event.ChangedFields = after, ChangedFields(nil, state.props)
				} else {
					event.Op, event.Before, event.After, event.ChangedFields = OpModify, before, after, snap.ChangedFields
				}
				state.deleted = false
			}
			log.snapshots = append(log.snapshots, snap)
			if opts.EmitOutbox && (event.Op == OpCreate || len(event.ChangedFields) > 0) {
				log.events = append(log.events, objectEvent{pk, event})
			}
		}
		if _, err := writeRows(ctx, tx, typ, timestamps); err != nil {
			return st, err
		}
		if err := log.write(ctx, tx, typ, opts); err != nil {
			return st, err
		}
	}
	if len(quarantineRows) > 0 {
		if err := insertSyncQuarantineRows(ctx, tx, ont.APIName, typ, opts.SourceID, quarantineRows); err != nil {
			return st, err
		}
	}
	if st.StateMachineDrifts > 0 || st.Quarantined > 0 {
		if err := RecordStateMachineDriftAlert(ctx, tx, ont.APIName, m.ot, st.StateMachineDrifts, st.Quarantined, driftSamples); err != nil {
			return st, err
		}
	}
	for names, pks := range unsourced {
		props := []string{}
		if names != "" {
			props = strings.Split(names, ",")
		}
		if err := noteUnsourced(ctx, tx, m, props, pks); err != nil {
			return st, err
		}
	}
	return st, noteSupplied(ctx, tx, m, opts.PipelineID, supplied)
}

// pendingWrite is a source row whose write is on its way to the database.
type pendingWrite struct {
	row     SourceRow
	state   *currentState // nil for a new object
	plan    mergePlan     // for an existing one
	trackTS bool          // whether to note the timestamp of the row even when no value differs
}

// insertSource creates the object of a row, unless it exists by now. sourced says whether the datasource itself
// delivered it.
func insertSource(ctx context.Context, m *tableMeta, row SourceRow, sourced bool) (rowWrite, error) {
	orgID := tenant.OrgFrom(ctx)
	cols := []string{`"_org_id"`, `"_pk"`, `"_rid"`, `"_source_ts"`}
	vals := []string{"$1", "$2", "$3", "$4"}
	args := []any{orgID, row.PK, newRID(), nil}
	if sourced {
		args[3] = row.TS
	}
	if len(row.Markings) > 0 {
		args = append(args, row.Markings)
		cols = append(cols, `"_markings"`)
		vals = append(vals, fmt.Sprintf("$%d::text[]", len(args)))
	}
	for _, name := range propNames(row.Props) {
		c := m.byProp[name]
		v, err := encodeValue(c.prop, row.Props[name])
		if err != nil {
			return rowWrite{}, err
		}
		args = append(args, v)
		cols = append(cols, ident(c.name))
		vals = append(vals, placeholder(c.prop, len(args)))
	}
	return rowWrite{row.PK, fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT ("_org_id", "_pk") DO NOTHING`,
		m.ident, strings.Join(cols, ", "), strings.Join(vals, ", ")), args}, nil
}

// updateSource writes the plan only when a value actually differs (compared in SQL, so numeric
// scale and JSON key order never cause spurious version bumps), or to undo a source deletion. A row of a pipeline
// leaves the source timestamp alone; an object that it brings back after the datasource dropped it no longer counts as
// delivered by the datasource.
func updateSource(ctx context.Context, m *tableMeta, row SourceRow, plan mergePlan, fromPipeline bool) (rowWrite, error) {
	clear := plan.clear
	if clear == nil {
		clear = []string{}
	}
	orgID := tenant.OrgFrom(ctx)
	args := []any{orgID, row.PK, row.TS, clear}
	sourceTS := `"_source_ts" = $3`
	if fromPipeline {
		args[2] = nil
		sourceTS = `"_source_ts" = CASE WHEN "_deleted" THEN $3::timestamptz ELSE "_source_ts" END,
  "_unsourced_props" = CASE WHEN "_deleted" THEN '{}' ELSE "_unsourced_props" END`
	}
	var sets, diffs []string
	for _, name := range propNames(plan.write) {
		if name == m.ot.PrimaryKey {
			continue
		}
		c := m.byProp[name]
		v, err := encodeValue(c.prop, plan.write[name])
		if err != nil {
			return rowWrite{}, err
		}
		args = append(args, v)
		ph := placeholder(c.prop, len(args))
		sets = append(sets, ident(c.name)+" = "+ph)
		diffs = append(diffs, ident(c.name)+" IS DISTINCT FROM "+ph)
	}
	if len(row.Markings) > 0 {
		args = append(args, row.Markings)
		mph := fmt.Sprintf("$%d::text[]", len(args))
		sets = append(sets, fmt.Sprintf(`"_markings" = ARRAY(SELECT DISTINCT m FROM unnest(COALESCE("_markings", '{}'::text[]) || %s) AS m ORDER BY m)`, mph))
		diffs = append(diffs, fmt.Sprintf(`NOT (COALESCE("_markings", '{}'::text[]) @> %s)`, mph))
	}
	diffs = append(diffs, `"_deleted"`, `EXISTS (SELECT 1 FROM unnest($4::text[]) AS k WHERE "_edited_props" ? k)`)
	sets = append(sets,
		sourceTS,
		`"_deleted" = false`,
		`"_version" = "_version" + 1`,
		`"_updated_at" = now()`,
		`"_edited_props" = "_edited_props" - $4::text[]`,
	)
	return rowWrite{row.PK, fmt.Sprintf(`UPDATE %s SET %s WHERE "_org_id" = $1 AND "_pk" = $2 AND (%s)`,
		m.ident, strings.Join(sets, ", "), strings.Join(diffs, " OR ")), args}, nil
}

// trackSourceTS keeps the source timestamp of an object current without giving it a new version.
func trackSourceTS(ctx context.Context, m *tableMeta, row SourceRow) rowWrite {
	return rowWrite{row.PK, fmt.Sprintf(`UPDATE %s SET "_source_ts" = $3 WHERE "_org_id" = $1 AND "_pk" = $2 AND "_source_ts" IS DISTINCT FROM $3`, m.ident),
		[]any{tenant.OrgFrom(ctx), row.PK, row.TS}}
}

const deleteFromSource = `UPDATE %s SET "_deleted" = true, "_version" = "_version" + 1, "_updated_at" = now()
WHERE "_org_id" = $1 AND "_source_ts" IS NOT NULL AND NOT "_deleted" AND "_pipeline_ids" = '{}' AND %s`

// DeleteFromSource soft-deletes objects whose source rows were deleted. Objects created only by
// actions (no source timestamp) are never touched; those that a pipeline supplies too stay, with its values.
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

const missingNotInEpochCond = `NOT EXISTS (
  SELECT 1 FROM indexer.sync_epoch_pk s
  WHERE s.org_id = $1 AND s.ontology = $2 AND s.source = $3 AND s.epoch = $4 AND s.pk = "_pk"
)`

// MarkMissingNotInEpochWith soft-deletes source-backed objects whose primary keys were not recorded
// in indexer.sync_epoch_pk for (org_id, ont.APIName, sourceKey, epoch). It handles single-source,
// pipeline-backed, and multi-datasource types identically to MarkMissingFromSourceWith without
// binding an unbounded PK slice in process memory.
func (s *Store) MarkMissingNotInEpochWith(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, sourceKey string, epoch int64, opts SyncOptions) (int, error) {
	return s.deleteWhereArgs(ctx, tx, ont, typ, missingNotInEpochCond, []any{ont.APIName, sourceKey, epoch}, opts)
}

// CountMissingNotInEpoch returns how many live sourced objects of typ (for sourceID when multi-datasource)
// are absent from indexer.sync_epoch_pk for the given epoch. Used by the indexer's mass-delete guard.
func (s *Store) CountMissingNotInEpoch(ctx context.Context, db DB, ont *spec.CompiledOntology, typ, sourceKey string, epoch int64, sourceID string) (int, error) {
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return 0, err
	}
	orgID := tenant.OrgFrom(ctx)
	if sourceID != "" || m.ot.IsMultiDatasource() {
		sid, ds, err := resolveDatasourceByID(m.ot, sourceID)
		if err != nil {
			return 0, err
		}
		if ds.Lifecycle.Effective() == spec.DatasourceLifecycleEnrichment {
			return 0, nil
		}
		var n int
		err = db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" AND "_source_states" ? $5 AND %s`, m.ident, missingNotInEpochCond),
			orgID, ont.APIName, sourceKey, epoch, sid).Scan(&n)
		return n, err
	}
	var n int
	err = db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND "_source_ts" IS NOT NULL AND NOT "_deleted" AND %s`, m.ident, missingNotInEpochCond),
		orgID, ont.APIName, sourceKey, epoch).Scan(&n)
	return n, err
}

func (s *Store) deleteWhere(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, cond string, pks []string, opts SyncOptions) (int, error) {
	return s.deleteWhereArgs(ctx, tx, ont, typ, cond, []any{pks}, opts)
}

func (s *Store) deleteWhereArgs(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, cond string, condArgs []any, opts SyncOptions) (int, error) {
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return 0, err
	}
	if m.ot.IsMultiDatasource() || opts.SourceID != "" {
		return s.deleteMultiSourceArgs(ctx, tx, ont, m, cond, condArgs, opts)
	}
	if err := s.keepSuppliedArgs(ctx, tx, ont, m, cond, condArgs, opts); err != nil {
		return 0, err
	}
	orgID := tenant.OrgFrom(ctx)
	args := make([]any, 0, 1+len(condArgs))
	args = append(args, orgID)
	args = append(args, condArgs...)
	if !opts.EmitOutbox {
		tag, err := tx.Exec(ctx, fmt.Sprintf(deleteFromSource, m.ident, cond), args...)
		if err != nil {
			return 0, err
		}
		return int(tag.RowsAffected()), nil
	}
	q := fmt.Sprintf(deleteFromSource+" RETURNING %s", m.ident, cond, m.selectList())
	rows, err := tx.Query(ctx, q, args...)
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
	var log changeLog
	for _, o := range deleted {
		log.events = append(log.events, objectEvent{o.Ref.PK, ObjectEditedPayload{
			Ontology:        ont.APIName,
			Source:          OutboxSourceDatasource,
			Op:              OpDelete,
			OntologyVersion: ont.Version,
			InitialSync:     opts.InitialSync,
			Before:          o.Props,
			BeforeMarkings:  o.Markings,
			ChangedFields:   propNames(o.Props),
		}})
	}
	if err := log.write(ctx, tx, typ, opts); err != nil {
		return 0, err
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

// LinkRow is one row of a many-to-many link's join table. Props holds the edge properties that the link's
// columnMapping reads from the source.
type LinkRow struct {
	From, To string
	Props    map[string]any
}

const linkBatch = 5000

// SyncLinks merges the rows of a many-to-many link's join table. What actions changed wins, as with objects whose
// conflict strategy is APPLY_USER_EDITS: a link that a user removed stays removed, and an edge property that an
// action set keeps its value, while the source fills in the others. With full=true, datasource links absent from
// rows are soft-deleted; links an action changed are not.
func (s *Store) SyncLinks(ctx context.Context, tx DB, lt *spec.LinkType, rows []LinkRow, full bool) (SyncStats, error) {
	return s.SyncLinksWithOntology(ctx, tx, "", lt, rows, full)
}

// SyncLinksWithOntology merges many-to-many link rows and, when ontology is non-empty, appends
// point-in-time snapshots to obj_history.link_snapshot for newly synced, updated, and removed edges.
func (s *Store) SyncLinksWithOntology(ctx context.Context, tx DB, ontology string, lt *spec.LinkType, rows []LinkRow, full bool) (SyncStats, error) {
	var st SyncStats
	if !isManyToMany(lt) {
		return st, fmt.Errorf("%w: link %s is not many-to-many", ErrUnknownType, lt.APIName)
	}
	var props []*spec.Property
	for _, pn := range lt.PropertyOrder {
		if p := lt.Properties[pn]; Stored(p) && lt.JoinTable.ColumnMapping[pn] != "" {
			props = append(props, p)
		}
	}
	// Each link once. When the join table lists a pair with different values, the same row wins whatever order the
	// source returns them in, so that the values do not change from sync to sync.
	at := make(map[[2]string]int, len(rows))
	encoded := make([]json.RawMessage, 0, len(rows))
	edgePropsByPair := make(map[[2]string]map[string]any, len(rows))
	from, to := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for _, r := range rows {
		if r.From == "" || r.To == "" {
			continue
		}
		raw, err := encodeLinkRow(r, props)
		if err != nil {
			return st, fmt.Errorf("link %s %s -> %s: %w", lt.APIName, r.From, r.To, err)
		}
		k := [2]string{r.From, r.To}
		if i, dup := at[k]; dup {
			if bytes.Compare(raw, encoded[i]) < 0 {
				encoded[i] = raw
				edgePropsByPair[k] = cloneMap(r.Props)
			}
			continue
		}
		at[k] = len(encoded)
		encoded, from, to = append(encoded, raw), append(from, r.From), append(to, r.To)
		edgePropsByPair[k] = cloneMap(r.Props)
	}

	orgID := tenant.OrgFrom(ctx)
	merge, err := mergeLinksSQL(lt, props)
	if err != nil {
		return st, err
	}
	for chunk := range slices.Chunk(encoded, linkBatch) {
		raw, err := json.Marshal(chunk)
		if err != nil {
			return st, err
		}
		qRows, err := tx.Query(ctx, merge, orgID, string(raw))
		if err != nil {
			return st, err
		}
		var chunkInserted, chunkUpdated int
		type syncedEdge struct {
			fromPK string
			toPK   string
			wasNew bool
		}
		var changed []syncedEdge
		for qRows.Next() {
			var fp, tp string
			var wasNew bool
			if err := qRows.Scan(&fp, &tp, &wasNew); err != nil {
				qRows.Close()
				return st, err
			}
			if wasNew {
				chunkInserted++
			} else {
				chunkUpdated++
			}
			changed = append(changed, syncedEdge{fromPK: fp, toPK: tp, wasNew: wasNew})
		}
		qRows.Close()
		if err := qRows.Err(); err != nil {
			return st, err
		}
		st.Inserted += chunkInserted
		st.Updated += chunkUpdated
		st.Unchanged += len(chunk) - chunkInserted - chunkUpdated
		if ontology != "" {
			snaps := make([]LinkSnapshot, 0, len(changed))
			for _, ce := range changed {
				op := "UPDATE"
				if ce.wasNew {
					op = "SYNC"
				}
				snaps = append(snaps, LinkSnapshot{
					Ontology:   ontology,
					LinkType:   lt.APIName,
					FromType:   lt.From.ObjectType,
					FromPK:     ce.fromPK,
					ToType:     lt.To.ObjectType,
					ToPK:       ce.toPK,
					Op:         op,
					Source:     "DATASOURCE",
					Actor:      "indexer",
					AfterProps: edgePropsByPair[[2]string{ce.fromPK, ce.toPK}],
				})
			}
			if err := recordLinkSnapshots(ctx, tx, snaps); err != nil {
				return st, err
			}
		}
	}
	if full {
		delRows, err := tx.Query(ctx, fmt.Sprintf(`UPDATE %s AS l SET "_deleted" = true, "_updated_at" = now()
WHERE l."_org_id" = $1 AND l."_source" = 'DATASOURCE' AND NOT l."_deleted"
  AND NOT EXISTS (SELECT 1 FROM unnest($2::text[], $3::text[]) AS s(f, t) WHERE s.f = l."from_pk" AND s.t = l."to_pk")
RETURNING l."from_pk", l."to_pk"`,
			tableIdent(LinkTableName(lt))), orgID, from, to)
		if err != nil {
			return st, err
		}
		var removed [][2]string
		for delRows.Next() {
			var fp, tp string
			if err := delRows.Scan(&fp, &tp); err != nil {
				delRows.Close()
				return st, err
			}
			removed = append(removed, [2]string{fp, tp})
		}
		delRows.Close()
		if err := delRows.Err(); err != nil {
			return st, err
		}
		st.Deleted = len(removed)
		if ontology != "" {
			snaps := make([]LinkSnapshot, 0, len(removed))
			for _, pair := range removed {
				snaps = append(snaps, LinkSnapshot{
					Ontology: ontology,
					LinkType: lt.APIName,
					FromType: lt.From.ObjectType,
					FromPK:   pair[0],
					ToType:   lt.To.ObjectType,
					ToPK:     pair[1],
					Op:       "REMOVE",
					Source:   "DATASOURCE",
					Actor:    "indexer",
				})
			}
			if err := recordLinkSnapshots(ctx, tx, snaps); err != nil {
				return st, err
			}
		}
	}
	return st, nil
}

// encodeLinkRow returns r as the JSON object that mergeLinksSQL reads.
func encodeLinkRow(r LinkRow, props []*spec.Property) (json.RawMessage, error) {
	cols := map[string]any{"from_pk": r.From, "to_pk": r.To}
	for _, p := range props {
		v, err := encodeValue(p, r.Props[p.APIName])
		if err != nil {
			return nil, err
		}
		if text, ok := v.(string); ok && isJSONType(p.Type) {
			v = json.RawMessage(text)
		}
		cols[ColumnName(p)] = v
	}
	return json.Marshal(cols)
}

// mergeLinksSQL merges a JSON array ($2) of rows into the link table of one organization ($1) and returns how many
// links are new and how many have changed.
func mergeLinksSQL(lt *spec.LinkType, props []*spec.Property) (string, error) {
	fields := []string{`"from_pk" TEXT`, `"to_pk" TEXT`}
	var cols, vals, sets, changed strings.Builder
	for _, p := range props {
		c, val := ident(ColumnName(p)), ""
		typ, err := PGType(p.Type)
		if err != nil {
			return "", fmt.Errorf("link %s.%s: %w", lt.APIName, p.APIName, err)
		}
		if val = "s." + c; p.Type.Base == spec.TGeoPoint {
			typ, val = "TEXT", "ST_GeogFromText("+val+")"
		} else if p.Type.Base == spec.TGeoShape {
			typ, val = "TEXT", "ST_SetSRID(ST_GeomFromGeoJSON("+val+"), 4326)"
		}
		fields = append(fields, c+" "+typ)
		edited := fmt.Sprintf(`l."_edited_props" ? '%s'`, ColumnName(p)) // a snake_case identifier
		fmt.Fprintf(&cols, ", %s", c)
		fmt.Fprintf(&vals, ", %s", val)
		fmt.Fprintf(&sets, ", %s = CASE WHEN %s THEN l.%s ELSE EXCLUDED.%s END", c, edited, c, c)
		fmt.Fprintf(&changed, " OR (NOT %s AND l.%s IS DISTINCT FROM EXCLUDED.%s)", edited, c, c)
	}
	return fmt.Sprintf(`WITH s AS MATERIALIZED (
  SELECT * FROM jsonb_to_recordset($2::text::jsonb) AS r(%[2]s)
), live AS MATERIALIZED (
  SELECT l."from_pk", l."to_pk" FROM %[1]s l JOIN s USING ("from_pk", "to_pk") WHERE l."_org_id" = $1 AND NOT l."_deleted"
), merged AS (
  INSERT INTO %[1]s AS l ("_org_id", "from_pk", "to_pk", "_source", "_deleted"%[3]s)
  SELECT $1, s."from_pk", s."to_pk", 'DATASOURCE', false%[4]s FROM s
  ON CONFLICT ("_org_id", "from_pk", "to_pk") DO UPDATE SET "_deleted" = false, "_updated_at" = now()%[5]s
  WHERE (l."_source" = 'DATASOURCE' OR NOT l."_deleted") AND (l."_deleted"%[6]s)
  RETURNING l."from_pk", l."to_pk"
)
SELECT merged."from_pk", merged."to_pk", live."from_pk" IS NULL
FROM merged LEFT JOIN live USING ("from_pk", "to_pk")`,
		tableIdent(LinkTableName(lt)), strings.Join(fields, ", "), cols.String(), vals.String(), sets.String(), changed.String()), nil
}
