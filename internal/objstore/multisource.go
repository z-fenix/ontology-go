package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// sourceStateEntry stores the last synchronized snapshot for one datasource binding on an object row.
type sourceStateEntry struct {
	TS    time.Time      `json:"ts"`
	Props map[string]any `json:"props"`
}

type multiSourceRowState struct {
	edited        map[string]time.Time
	editTS        *time.Time
	props         map[string]any
	deleted       bool
	sourceStates  map[string]sourceStateEntry
	pipelineIDs   []string
	pipelineProps map[string]any
}

func resolveDatasourceByID(ot *spec.ObjectType, sourceID string) (string, *spec.Datasource, error) {
	dss := ot.EffectiveDatasources()
	if len(dss) == 0 {
		return "", nil, fmt.Errorf("%w: object type %s has no datasource", ErrUnknownType, ot.APIName)
	}
	if sourceID == "" {
		if len(dss) == 1 {
			return dss[0].EffectiveID(0), dss[0], nil
		}
		return "", nil, fmt.Errorf("object type %s has multiple datasources; SyncOptions.SourceID is required", ot.APIName)
	}
	for i, ds := range dss {
		if ds.EffectiveID(i) == sourceID {
			return sourceID, ds, nil
		}
	}
	return "", nil, fmt.Errorf("object type %s has no datasource with id %q", ot.APIName, sourceID)
}

func datasourceIndex(ot *spec.ObjectType) map[string]*spec.Datasource {
	dss := ot.EffectiveDatasources()
	out := make(map[string]*spec.Datasource, len(dss))
	for i, ds := range dss {
		out[ds.EffectiveID(i)] = ds
	}
	return out
}

func decodeSourceStates(raw string) map[string]sourceStateEntry {
	out := map[string]sourceStateEntry{}
	if strings.TrimSpace(raw) == "" || raw == "{}" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		out = map[string]sourceStateEntry{}
	}
	return out
}

func loadMultiSourceState(ctx context.Context, tx DB, m *tableMeta, pks []string) (map[string]*multiSourceRowState, error) {
	out := map[string]*multiSourceRowState{}
	if len(pks) == 0 {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	q := fmt.Sprintf(`SELECT "_edit_ts", "_source_states"::text, "_pipeline_ids", COALESCE("_pipeline_props"::text, '{}'), %s FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.selectList(), m.ident)
	rows, err := tx.Query(ctx, q, orgID, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var editTS *time.Time
		var rawStates, rawPipeProps string
		var pipeIDs []string
		var rowOrg, pk, rid, rawEdited string
		var rowMarkings []string
		var ver int64
		var deleted bool
		vals := make([]any, len(m.cols))
		dest := []any{&editTS, &rawStates, &pipeIDs, &rawPipeProps, &rowOrg, &pk, &rid, &ver, &rowMarkings, &rawEdited, &deleted}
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
		pipeProps := map[string]any{}
		if rawPipeProps != "" && rawPipeProps != "{}" {
			_ = json.Unmarshal([]byte(rawPipeProps), &pipeProps)
		}
		out[pk] = &multiSourceRowState{
			edited:        editedAt,
			editTS:        editTS,
			props:         props,
			deleted:       deleted,
			sourceStates:  decodeSourceStates(rawStates),
			pipelineIDs:   pipeIDs,
			pipelineProps: pipeProps,
		}
	}
	return out, rows.Err()
}

// filterDatasourceProps keeps only the stored properties contributed by ds (plus the primary key).
func filterDatasourceProps(m *tableMeta, ds *spec.Datasource, row SourceRow) (map[string]any, error) {
	out := make(map[string]any, len(row.Props)+1)
	for k, v := range row.Props {
		if _, stored := m.byProp[k]; !stored {
			continue
		}
		if _, ok := ds.ContributesProperty(m.ot, k); ok {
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

// resolveMultiSourceProps computes the winning materialized values across all active sources in
// states for every property in candidateProps, applying Priority / MOST_RECENT_VALUE arbitration
// and respecting _edited_props user-edit protection.
func resolveMultiSourceProps(m *tableMeta, dsByID map[string]*spec.Datasource, states map[string]sourceStateEntry,
	candidateProps []string, edited map[string]time.Time, editTS *time.Time, pipelineProps map[string]any) mergePlan {

	plan := mergePlan{write: map[string]any{}}
	// Deterministic source order for tie-breaking.
	sids := make([]string, 0, len(states))
	for sid := range states {
		sids = append(sids, sid)
	}
	sort.Strings(sids)

	for _, propName := range candidateProps {
		if propName == m.ot.PrimaryKey {
			continue
		}
		if _, ok := m.byProp[propName]; !ok {
			continue
		}
		var winSID string
		var winDS *spec.Datasource
		var winEntry sourceStateEntry
		var winVal any
		found := false

		for _, sid := range sids {
			ds := dsByID[sid]
			if ds == nil {
				continue
			}
			entry := states[sid]
			val, has := entry.Props[propName]
			if !has {
				continue
			}
			if !found {
				winSID, winDS, winEntry, winVal, found = sid, ds, entry, val, true
				continue
			}
			// Higher priority strictly wins; equal priority arbitrates by MOST_RECENT_VALUE timestamp.
			if ds.Priority > winDS.Priority {
				winSID, winDS, winEntry, winVal = sid, ds, entry, val
			} else if ds.Priority == winDS.Priority {
				if entry.TS.After(winEntry.TS) || (entry.TS.Equal(winEntry.TS) && sid > winSID) {
					winSID, winDS, winEntry, winVal = sid, ds, entry, val
				}
			}
		}

		// User edit protection against the winning datasource (or fallback when no source supplies the prop).
		if editAt, isEdited := edited[propName]; isEdited {
			if !found {
				continue // keep user-edited value even when all datasources dropped this property
			}
			if winDS.ConflictStrategy != spec.MostRecentValue {
				continue
			}
			ts := editAt
			if ts.IsZero() && editTS != nil {
				ts = *editTS
			}
			if ts.IsZero() || !winEntry.TS.After(ts) {
				continue
			}
			plan.clear = append(plan.clear, propName)
		}

		if found {
			plan.write[propName] = winVal
		} else if pv, ok := pipelineProps[propName]; ok {
			plan.write[propName] = pv
		} else {
			plan.write[propName] = nil
		}
	}
	sort.Strings(plan.clear)
	return plan
}

func maxSourceTS(states map[string]sourceStateEntry) *time.Time {
	var best *time.Time
	for _, st := range states {
		if st.TS.IsZero() {
			continue
		}
		if best == nil || st.TS.After(*best) {
			t := st.TS
			best = &t
		}
	}
	return best
}

func hasPrimarySource(states map[string]sourceStateEntry, dsByID map[string]*spec.Datasource) bool {
	for sid := range states {
		if ds := dsByID[sid]; ds != nil && ds.Lifecycle.Effective() == spec.DatasourceLifecyclePrimary {
			return true
		}
	}
	return false
}

// upsertMultiSource fuses a batch of rows from one named datasource into obj.* while preserving
// per-source snapshots in _source_states and arbitrating property overlaps deterministically.
func (s *Store) upsertMultiSource(ctx context.Context, tx DB, ont *spec.CompiledOntology, m *tableMeta, rows []SourceRow, opts SyncOptions) (SyncStats, error) {
	var st SyncStats
	sourceID, ds, err := resolveDatasourceByID(m.ot, opts.SourceID)
	if err != nil {
		return st, err
	}
	dsByID := datasourceIndex(m.ot)
	isEnrichment := ds.Lifecycle.Effective() == spec.DatasourceLifecycleEnrichment

	pks := make([]string, 0, len(rows))
	for _, r := range rows {
		pks = append(pks, r.PK)
	}
	cur, err := loadMultiSourceState(ctx, tx, m, pks)
	if err != nil {
		return st, err
	}
	erased, err := loadErasedPKs(ctx, tx, ont.APIName, m.ot.APIName, pks)
	if err != nil {
		return st, err
	}
	mergedSources, err := LoadActiveMergedSourcePKs(ctx, tx, ont.APIName, m.ot.APIName, pks)
	if err != nil {
		return st, err
	}
	originSrc, originActor := opts.origin()

	for _, r := range rows {
		if r.PK == "" || erased[r.PK] || mergedSources[r.PK] != "" {
			st.Skipped++
			continue
		}
		props, err := filterDatasourceProps(m, ds, r)
		if err != nil {
			return st, err
		}
		ts := r.TS
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		state := cur[r.PK]
		if state == nil {
			if isEnrichment {
				// ENRICHMENT sources never create standalone orphan objects without a PRIMARY record.
				st.Skipped++
				continue
			}
			states := map[string]sourceStateEntry{
				sourceID: {TS: ts, Props: storable(m, props)},
			}
			ok, err := insertMultiSourceRow(ctx, tx, m, r.PK, props, ts, states)
			if err != nil {
				return st, fmt.Errorf("%s/%s: %w", m.ot.APIName, r.PK, err)
			}
			if ok {
				st.Inserted++
				if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
					Ontology:      ont.APIName,
					ObjectType:    m.ot.APIName,
					PK:            r.PK,
					Op:            "SYNC",
					Source:        originSrc,
					Actor:         originActor,
					AfterProps:    cloneMap(props),
					ChangedFields: ChangedFields(nil, props),
				}); err != nil {
					return st, err
				}
				if opts.EmitOutbox {
					if err := opts.emit(ctx, tx, m.ot.APIName, r.PK, ObjectEditedPayload{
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
				cur[r.PK] = &multiSourceRowState{
					edited:       map[string]time.Time{},
					props:        cloneMap(props),
					sourceStates: states,
				}
			} else {
				st.Skipped++
			}
			continue
		}

		// Existing row.
		if state.deleted {
			if _, userDeleted := state.edited[UserDeletedMarker]; userDeleted || isEnrichment {
				st.Skipped++
				continue
			}
		}

		// Collect union of previous properties from this source and newly incoming properties.
		candSet := map[string]bool{}
		for k := range state.sourceStates[sourceID].Props {
			candSet[k] = true
		}
		for k := range props {
			candSet[k] = true
		}
		candidates := make([]string, 0, len(candSet))
		for k := range candSet {
			candidates = append(candidates, k)
		}
		sort.Strings(candidates)

		state.sourceStates[sourceID] = sourceStateEntry{TS: ts, Props: storable(m, props)}
		plan := resolveMultiSourceProps(m, dsByID, state.sourceStates, candidates, state.edited, state.editTS, state.pipelineProps)
		wasDeleted := state.deleted
		before := cloneMap(state.props)
		changed, err := updateMultiSourceRow(ctx, tx, m, r.PK, plan, state.sourceStates, maxSourceTS(state.sourceStates), false)
		if err != nil {
			return st, fmt.Errorf("%s/%s: %w", m.ot.APIName, r.PK, err)
		}
		if changed {
			st.Updated++
			state.deleted = false
			for _, clr := range plan.clear {
				delete(state.edited, clr)
			}
			if state.props == nil {
				state.props = map[string]any{}
			}
			for k, v := range plan.write {
				state.props[k] = v
			}
			afterSnap := cloneMap(state.props)
			if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
				Ontology:      ont.APIName,
				ObjectType:    m.ot.APIName,
				PK:            r.PK,
				Op:            "SYNC",
				Source:        originSrc,
				Actor:         originActor,
				BeforeProps:   before,
				AfterProps:    afterSnap,
				ChangedFields: ChangedFields(before, plan.write),
			}); err != nil {
				return st, err
			}
			if opts.EmitOutbox {
				if wasDeleted {
					if err := opts.emit(ctx, tx, m.ot.APIName, r.PK, ObjectEditedPayload{
						Ontology:        ont.APIName,
						Source:          OutboxSourceDatasource,
						Op:              OpCreate,
						OntologyVersion: ont.Version,
						InitialSync:     opts.InitialSync,
						ChangedFields:   ChangedFields(nil, afterSnap),
					}); err != nil {
						return st, err
					}
				} else if cf := ChangedFields(before, plan.write); len(cf) > 0 {
					if err := opts.emit(ctx, tx, m.ot.APIName, r.PK, ObjectEditedPayload{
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

func insertMultiSourceRow(ctx context.Context, tx DB, m *tableMeta, pk string, props map[string]any, ts time.Time, states map[string]sourceStateEntry) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	rawStates, err := json.Marshal(states)
	if err != nil {
		return false, err
	}
	cols := []string{`"_org_id"`, `"_pk"`, `"_rid"`, `"_source_ts"`, `"_source_states"`}
	vals := []string{"$1", "$2", "$3", "$4", "$5::jsonb"}
	args := []any{orgID, pk, newRID(), ts, string(rawStates)}
	for _, name := range propNames(props) {
		c := m.byProp[name]
		v, err := encodeValue(c.prop, props[name])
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
	err = tx.QueryRow(ctx, q, args...).Scan(&ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func updateMultiSourceRow(ctx context.Context, tx DB, m *tableMeta, pk string, plan mergePlan, states map[string]sourceStateEntry, latestTS *time.Time, softDelete bool) (bool, error) {
	clear := plan.clear
	if clear == nil {
		clear = []string{}
	}
	rawStates, err := json.Marshal(states)
	if err != nil {
		return false, err
	}
	orgID := tenant.OrgFrom(ctx)
	if softDelete {
		tag, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s
SET "_deleted" = true, "_source_states" = $3::jsonb, "_source_ts" = $4, "_version" = "_version" + 1, "_updated_at" = now()
WHERE "_org_id" = $1 AND "_pk" = $2 AND NOT "_deleted"`, m.ident), orgID, pk, string(rawStates), latestTS)
		if err != nil {
			return false, err
		}
		return tag.RowsAffected() > 0, nil
	}

	args := []any{orgID, pk, latestTS, clear, string(rawStates)}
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
		`"_source_states" = $5::jsonb`,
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
	// Persist updated _source_states / _source_ts even when winning materialized values did not change (no version bump).
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_source_states" = $3::jsonb, "_source_ts" = $4 WHERE "_org_id" = $1 AND "_pk" = $2 AND ("_source_states" IS DISTINCT FROM $3::jsonb OR "_source_ts" IS DISTINCT FROM $4)`, m.ident),
		orgID, pk, string(rawStates), latestTS); err != nil {
		return false, err
	}
	return false, nil
}

// deleteMultiSourceArgs handles row disappearances for one named datasource.
// ENRICHMENT deletions never soft-delete objects; PRIMARY deletions only soft-delete when no
// other PRIMARY source (and no pipeline) still provides the object.
func (s *Store) deleteMultiSourceArgs(ctx context.Context, tx DB, ont *spec.CompiledOntology, m *tableMeta, cond string, condArgs []any, opts SyncOptions) (int, error) {
	sourceID, ds, err := resolveDatasourceByID(m.ot, opts.SourceID)
	if err != nil {
		return 0, err
	}
	dsByID := datasourceIndex(m.ot)
	isEnrichment := ds.Lifecycle.Effective() == spec.DatasourceLifecycleEnrichment
	orgID := tenant.OrgFrom(ctx)

	args := make([]any, 0, 2+len(condArgs))
	args = append(args, orgID)
	args = append(args, condArgs...)
	args = append(args, sourceID)
	sidPlaceholder := fmt.Sprintf("$%d", len(args))

	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT "_pk" FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" AND "_source_states" ? %s AND %s`, m.ident, sidPlaceholder, cond),
		args...)
	if err != nil {
		return 0, err
	}
	affectedPKs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	if len(affectedPKs) == 0 {
		return 0, nil
	}
	statesByPK, err := loadMultiSourceState(ctx, tx, m, affectedPKs)
	if err != nil {
		return 0, err
	}
	originSrc, originActor := opts.origin()
	deletedCount := 0

	for _, pk := range affectedPKs {
		st := statesByPK[pk]
		if st == nil {
			continue
		}
		removedEntry := st.sourceStates[sourceID]
		delete(st.sourceStates, sourceID)

		stillAlive := isEnrichment || hasPrimarySource(st.sourceStates, dsByID) || len(st.pipelineIDs) > 0
		if !stillAlive {
			changed, err := updateMultiSourceRow(ctx, tx, m, pk, mergePlan{}, st.sourceStates, maxSourceTS(st.sourceStates), true)
			if err != nil {
				return deletedCount, err
			}
			if changed {
				deletedCount++
				if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
					Ontology:      ont.APIName,
					ObjectType:    m.ot.APIName,
					PK:            pk,
					Op:            "DELETE",
					Source:        originSrc,
					Actor:         originActor,
					BeforeProps:   st.props,
					ChangedFields: propNames(st.props),
				}); err != nil {
					return deletedCount, err
				}
				if opts.EmitOutbox {
					if err := opts.emit(ctx, tx, m.ot.APIName, pk, ObjectEditedPayload{
						Ontology:        ont.APIName,
						Source:          OutboxSourceDatasource,
						Op:              OpDelete,
						OntologyVersion: ont.Version,
						InitialSync:     opts.InitialSync,
						Before:          st.props,
						ChangedFields:   propNames(st.props),
					}); err != nil {
						return deletedCount, err
					}
				}
			}
			continue
		}

		// Object survives (ENRICHMENT removal or another PRIMARY source / pipeline still holds it):
		// recompute every property that the removed source had supplied.
		candidates := make([]string, 0, len(removedEntry.Props))
		for k := range removedEntry.Props {
			candidates = append(candidates, k)
		}
		sort.Strings(candidates)
		plan := resolveMultiSourceProps(m, dsByID, st.sourceStates, candidates, st.edited, st.editTS, st.pipelineProps)
		before := cloneMap(st.props)
		changed, err := updateMultiSourceRow(ctx, tx, m, pk, plan, st.sourceStates, maxSourceTS(st.sourceStates), false)
		if err != nil {
			return deletedCount, err
		}
		if changed {
			after := cloneMap(before)
			for k, v := range plan.write {
				after[k] = v
			}
			cf := ChangedFields(before, plan.write)
			if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
				Ontology:      ont.APIName,
				ObjectType:    m.ot.APIName,
				PK:            pk,
				Op:            "SYNC",
				Source:        originSrc,
				Actor:         originActor,
				BeforeProps:   before,
				AfterProps:    after,
				ChangedFields: cf,
			}); err != nil {
				return deletedCount, err
			}
			if opts.EmitOutbox && len(cf) > 0 {
				if err := opts.emit(ctx, tx, m.ot.APIName, pk, ObjectEditedPayload{
					Ontology:        ont.APIName,
					Source:          OutboxSourceDatasource,
					Op:              OpModify,
					OntologyVersion: ont.Version,
					InitialSync:     opts.InitialSync,
					Before:          before,
					ChangedFields:   cf,
				}); err != nil {
					return deletedCount, err
				}
			}
		}
	}
	return deletedCount, nil
}

// CountSourcedForSource returns how many live objects of typ are currently supplied by sourceID.
// When sourceID is empty and typ has a single datasource, it delegates to CountSourced.
func (s *Store) CountSourcedForSource(ctx context.Context, db DB, ont *spec.CompiledOntology, typ, sourceID string) (int, error) {
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return 0, err
	}
	if sourceID == "" && !m.ot.IsMultiDatasource() {
		return s.CountSourced(ctx, db, ont, typ)
	}
	sid, _, err := resolveDatasourceByID(m.ot, sourceID)
	if err != nil {
		return 0, err
	}
	var n int
	err = db.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND "_source_states" ? $2 AND NOT "_deleted"`, m.ident),
		tenant.OrgFrom(ctx), sid).Scan(&n)
	return n, err
}
