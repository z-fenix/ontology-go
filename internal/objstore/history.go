package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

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
	orgID := tenant.OrgFrom(ctx)
	if snap.Source == "" {
		snap.Source = "ACTION"
	}
	if snap.Op == "" {
		snap.Op = "MODIFY"
	}
	if snap.ChangedFields == nil {
		snap.ChangedFields = computeChangedFields(snap.BeforeProps, snap.AfterProps)
	}
	if snap.ChangedFields == nil { // an edit that set the values the object already had
		snap.ChangedFields = []string{}
	}
	var beforeJSON, afterJSON []byte
	var err error
	if snap.BeforeProps != nil {
		if beforeJSON, err = json.Marshal(snap.BeforeProps); err != nil {
			return err
		}
	}
	if snap.AfterProps != nil {
		if afterJSON, err = json.Marshal(snap.AfterProps); err != nil {
			return err
		}
	}
	beforeMarks := snap.BeforeMarkings
	if beforeMarks == nil {
		beforeMarks = []string{}
	}
	afterMarks := snap.AfterMarkings
	if afterMarks == nil {
		afterMarks = []string{}
	}
	_, err = tx.Exec(ctx, `
INSERT INTO obj_history.object_snapshot
  (org_id, ontology, object_type, pk, version, op, source, actor, action_rid, before_props, after_props, before_markings, after_markings, changed_fields)
VALUES (
  $1, $2, $3, $4,
  COALESCE((SELECT MAX(version) FROM obj_history.object_snapshot WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4), 0) + 1,
  $5, $6, $7, $8, $9, $10, $11, $12, $13
)`,
		orgID, snap.Ontology, snap.ObjectType, snap.PK,
		snap.Op, snap.Source, snap.Actor, snap.ActionRID,
		beforeJSON, afterJSON, beforeMarks, afterMarks, snap.ChangedFields,
	)
	return err
}

// ListObjectHistory returns newest-first version snapshots for one object in the current tenant.
func (s *Store) ListObjectHistory(ctx context.Context, ontology, objectType, pk string, limit int) ([]ObjectSnapshot, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4
ORDER BY recorded_at DESC, id DESC
LIMIT $5`, orgID, ontology, objectType, pk, limit)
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
	// 1. Latest snapshot recorded at or before asOf.
	row := s.db.QueryRow(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4 AND recorded_at <= $5
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID, ont.APIName, objectType, pk, asOf.UTC())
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
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = $4 AND recorded_at > $5
ORDER BY recorded_at ASC, id ASC
LIMIT 1`, orgID, ont.APIName, objectType, pk, asOf.UTC())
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
		_ = json.Unmarshal(rawBefore, &sn.BeforeProps)
	}
	if len(rawAfter) > 0 {
		_ = json.Unmarshal(rawAfter, &sn.AfterProps)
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
