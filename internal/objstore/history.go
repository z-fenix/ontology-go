package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ObjectSnapshot is one immutable point-in-time version record in obj_history.object_snapshot.
type ObjectSnapshot struct {
	ID             int64          `json:"id"`
	Ontology       string         `json:"ontology"`
	ObjectType     string         `json:"objectType"`
	PK             string         `json:"pk"`
	Version        int64          `json:"version"`
	Op             string         `json:"op"`     // CREATE | MODIFY | DELETE | SYNC
	Source         string         `json:"source"` // ACTION | DATASOURCE | SCENARIO_COMMIT | MIGRATION
	Actor          string         `json:"actor"`
	ActionRID      string         `json:"actionRid,omitempty"`
	BeforeProps    map[string]any `json:"beforeProps,omitempty"`
	AfterProps     map[string]any `json:"afterProps,omitempty"`
	BeforeMarkings []string       `json:"beforeMarkings,omitempty"`
	AfterMarkings  []string       `json:"afterMarkings,omitempty"`
	ChangedFields  []string       `json:"changedFields"`
	RecordedAt     time.Time      `json:"recordedAt"`
}

// RecordObjectSnapshot appends a versioned before/after snapshot to obj_history.object_snapshot inside tx.
func RecordObjectSnapshot(ctx context.Context, tx DB, snap ObjectSnapshot) error {
	if tx == nil {
		return nil
	}
	return recordSnapshots(ctx, tx, []ObjectSnapshot{snap})
}

// recordSnapshots appends the snapshots in the given order. They are of different objects: the version of a snapshot
// follows from those that the table already holds.
func recordSnapshots(ctx context.Context, tx DB, snaps []ObjectSnapshot) error {
	for part := range slices.Chunk(snaps, syncChunk) {
		if err := insertSnapshots(ctx, tx, part); err != nil {
			return err
		}
	}
	return nil
}

func insertSnapshots(ctx context.Context, tx DB, snaps []ObjectSnapshot) error {
	n := len(snaps)
	ontologies, types, pks := make([]string, n), make([]string, n), make([]string, n)
	ops, sources, actors, actions := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	before, after := make([]*string, n), make([]*string, n)
	beforeMarks, afterMarks, changed := make([]string, n), make([]string, n), make([]string, n)
	for i, snap := range snaps {
		if snap.Source == "" {
			snap.Source = "ACTION"
		}
		if snap.Op == "" {
			snap.Op = "MODIFY"
		}
		if snap.ChangedFields == nil {
			snap.ChangedFields = computeChangedFields(snap.BeforeProps, snap.AfterProps)
		}
		ontologies[i], types[i], pks[i] = snap.Ontology, snap.ObjectType, snap.PK
		ops[i], sources[i], actors[i], actions[i] = snap.Op, snap.Source, snap.Actor, snap.ActionRID
		var err error
		if before[i], err = propsJSON(snap.BeforeProps); err != nil {
			return err
		}
		if after[i], err = propsJSON(snap.AfterProps); err != nil {
			return err
		}
		for _, list := range []struct {
			to   []string
			from []string
		}{{beforeMarks, snap.BeforeMarkings}, {afterMarks, snap.AfterMarkings}, {changed, snap.ChangedFields}} {
			if list.to[i], err = listJSON(list.from); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec(ctx, `
INSERT INTO obj_history.object_snapshot
  (org_id, ontology, object_type, pk, version, op, source, actor, action_rid, before_props, after_props, before_markings, after_markings, changed_fields)
SELECT $1, n.ontology, n.object_type, n.pk,
  COALESCE((SELECT MAX(s.version) FROM obj_history.object_snapshot s
            WHERE s.org_id = $1 AND s.ontology = n.ontology AND s.object_type = n.object_type AND s.pk = n.pk), 0) + 1,
  n.op, n.source, n.actor, n.action_rid, n.before::jsonb, n.after::jsonb,
  ARRAY(SELECT jsonb_array_elements_text(n.before_marks::jsonb)), ARRAY(SELECT jsonb_array_elements_text(n.after_marks::jsonb)),
  ARRAY(SELECT jsonb_array_elements_text(n.changed::jsonb))
FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[], $11::text[],
            $12::text[], $13::text[])
  WITH ORDINALITY AS n(ontology, object_type, pk, op, source, actor, action_rid, before, after, before_marks, after_marks, changed, position)
ORDER BY n.position`,
		tenant.OrgFrom(ctx), ontologies, types, pks, ops, sources, actors, actions, before, after,
		beforeMarks, afterMarks, changed)
	return err
}

// propsJSON returns props as JSON, or nil when there are none.
func propsJSON(props map[string]any) (*string, error) {
	if props == nil {
		return nil, nil
	}
	raw, err := json.Marshal(props)
	if err != nil {
		return nil, err
	}
	text := string(raw)
	return &text, nil
}

// listJSON returns list as a JSON array.
func listJSON(list []string) (string, error) {
	if len(list) == 0 { // a nil slice would become null
		return "[]", nil
	}
	raw, err := json.Marshal(list)
	return string(raw), err
}

// ListObjectHistory returns newest-first version snapshots for one object in the current tenant.
func (s *Store) ListObjectHistory(ctx context.Context, ontology, objectType, pk string, limit int) ([]ObjectSnapshot, error) {
	return s.ListObjectHistoryForTypes(ctx, ontology, []string{objectType}, pk, limit)
}

// ListObjectHistoryForTypes returns newest-first version snapshots for one object across its current
// and historical apiNames (zero-rewrite renameObjectType continuity).
func (s *Store) ListObjectHistoryForTypes(ctx context.Context, ontology string, objectTypes []string, pk string, limit int) ([]ObjectSnapshot, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(objectTypes) == 0 {
		return []ObjectSnapshot{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = $4
ORDER BY recorded_at DESC, id DESC
LIMIT $5`, orgID, ontology, objectTypes, pk, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]ObjectSnapshot, 0)
	for rows.Next() {
		sn, err := scanObjectSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

// GetObjectAtTimestamp reconstructs the object's state as of asOf using obj_history.object_snapshot.
// Returns (nil, snap, nil) if the object was deleted at asOf, or (nil, nil, nil) if it did not exist yet.
func (s *Store) GetObjectAtTimestamp(ctx context.Context, ont *spec.CompiledOntology, objectType, pk string, asOf time.Time) (*Object, *ObjectSnapshot, error) {
	orgID := tenant.OrgFrom(ctx)
	apiNames := []string{objectType}
	if ont != nil && ont.ObjectTypes[objectType] != nil {
		apiNames = ont.ObjectTypes[objectType].AllAPINames()
	}
	// 1. Latest snapshot recorded at or before asOf.
	row := s.db.QueryRow(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = $4 AND recorded_at <= $5
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID, ont.APIName, apiNames, pk, asOf.UTC())
	sn, err := scanObjectSnapshot(row)
	if err == nil {
		if sn.Op == "DELETE" {
			return nil, &sn, nil
		}
		props := cloneMap(sn.AfterProps)
		if props == nil {
			props = map[string]any{}
		}
		return &Object{
			Ref:      ObjectRef{Type: objectType, PK: pk},
			Version:  sn.Version,
			Props:    props,
			Markings: append([]string(nil), sn.AfterMarkings...),
		}, &sn, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}

	// 2. No snapshot <= asOf; check the earliest snapshot after asOf. If it was a MODIFY/SYNC with beforeProps,
	//    we can faithfully reconstruct the pre-edit historical state!
	rowAfter := s.db.QueryRow(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = $4 AND recorded_at > $5
ORDER BY recorded_at ASC, id ASC
LIMIT 1`, orgID, ont.APIName, apiNames, pk, asOf.UTC())
	snAfter, errAfter := scanObjectSnapshot(rowAfter)
	if errAfter == nil {
		if snAfter.Op == "CREATE" || snAfter.BeforeProps == nil {
			return nil, nil, nil // created after asOf
		}
		baseline := ObjectSnapshot{
			Ontology:      ont.APIName,
			ObjectType:    objectType,
			PK:            pk,
			Version:       0,
			Op:            "SYNC",
			Source:        "DATASOURCE",
			AfterProps:    cloneMap(snAfter.BeforeProps),
			AfterMarkings: append([]string(nil), snAfter.BeforeMarkings...),
			RecordedAt:    asOf.UTC(),
		}
		return &Object{
			Ref:      ObjectRef{Type: objectType, PK: pk},
			Version:  0,
			Props:    cloneMap(snAfter.BeforeProps),
			Markings: append([]string(nil), snAfter.BeforeMarkings...),
		}, &baseline, nil
	}
	if !errors.Is(errAfter, pgx.ErrNoRows) {
		return nil, nil, errAfter
	}

	// 3. No history rows exist at all (baseline row seeded before snapshot tracking): fall back to live row.
	objs, gerr := s.GetMany(ctx, ont, []ObjectRef{{Type: objectType, PK: pk}})
	if gerr != nil {
		return nil, nil, gerr
	}
	cur := objs[ObjectRef{Type: objectType, PK: pk}]
	if cur == nil {
		return nil, nil, nil
	}
	return cur, nil, nil
}

type snapshotScanner interface {
	Scan(dest ...any) error
}

func scanObjectSnapshot(sc snapshotScanner) (ObjectSnapshot, error) {
	var sn ObjectSnapshot
	var rawBefore, rawAfter []byte
	err := sc.Scan(
		&sn.ID, &sn.Ontology, &sn.ObjectType, &sn.PK, &sn.Version,
		&sn.Op, &sn.Source, &sn.Actor, &sn.ActionRID,
		&rawBefore, &rawAfter, &sn.BeforeMarkings, &sn.AfterMarkings, &sn.ChangedFields, &sn.RecordedAt,
	)
	if err != nil {
		return ObjectSnapshot{}, err
	}
	if len(rawBefore) > 0 {
		_ = exactjson.Unmarshal(rawBefore, &sn.BeforeProps)
	}
	if len(rawAfter) > 0 {
		_ = exactjson.Unmarshal(rawAfter, &sn.AfterProps)
	}
	if sn.ChangedFields == nil {
		sn.ChangedFields = []string{}
	}
	return sn, nil
}

func computeChangedFields(before, after map[string]any) []string {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		bv, bok := before[k]
		av, aok := after[k]
		if bok != aok {
			out = append(out, k)
			continue
		}
		bj, _ := json.Marshal(bv)
		aj, _ := json.Marshal(av)
		if string(bj) != string(aj) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
