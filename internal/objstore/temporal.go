package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// MaxAsOfScan bounds candidate objects reconstructed during one point-in-time asOf query.
const MaxAsOfScan = 50000

// ErrAsOfScanLimitExceeded is returned when an asOf point-in-time query exceeds MaxAsOfScan.
var ErrAsOfScanLimitExceeded = errors.New("asOf scan limit exceeded")

// LinkSnapshot is one immutable point-in-time join-table link mutation record in obj_history.link_snapshot.
type LinkSnapshot struct {
	ID          int64          `json:"id"`
	Ontology    string         `json:"ontology"`
	LinkType    string         `json:"linkType"`
	FromType    string         `json:"fromType"`
	FromPK      string         `json:"fromPk"`
	ToType      string         `json:"toType"`
	ToPK        string         `json:"toPk"`
	Op          string         `json:"op"`     // ADD | UPDATE | REMOVE | SYNC
	Source      string         `json:"source"` // ACTION | DATASOURCE | SCENARIO_COMMIT | ENTITY_MERGE
	Actor       string         `json:"actor"`
	ActionRID   string         `json:"actionRid,omitempty"`
	BeforeProps map[string]any `json:"beforeProps,omitempty"`
	AfterProps  map[string]any `json:"afterProps,omitempty"`
	RecordedAt  time.Time      `json:"recordedAt"`
}

// TemporalLinkEdge represents one many-to-many link edge reconstructed as of a historical timestamp.
type TemporalLinkEdge struct {
	FromPK string
	ToPK   string
	Props  map[string]any
}

// RecordLinkSnapshot appends one many-to-many link mutation snapshot into obj_history.link_snapshot inside tx.
func RecordLinkSnapshot(ctx context.Context, tx DB, snap LinkSnapshot) error {
	if tx == nil || strings.TrimSpace(snap.Ontology) == "" || strings.TrimSpace(snap.LinkType) == "" {
		return nil
	}
	return recordLinkSnapshots(ctx, tx, []LinkSnapshot{snap})
}

// recordLinkSnapshots appends the snapshots in the given order.
func recordLinkSnapshots(ctx context.Context, tx DB, snaps []LinkSnapshot) error {
	for part := range slices.Chunk(snaps, syncChunk) {
		if err := insertLinkSnapshots(ctx, tx, part); err != nil {
			return err
		}
	}
	return nil
}

func insertLinkSnapshots(ctx context.Context, tx DB, snaps []LinkSnapshot) error {
	n := len(snaps)
	ontologies, links := make([]string, n), make([]string, n)
	fromTypes, fromPKs, toTypes, toPKs := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	ops, sources, actors, actions := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	before, after := make([]*string, n), make([]*string, n)
	for i, snap := range snaps {
		if snap.Op == "" {
			snap.Op = "ADD"
		}
		if snap.Source == "" {
			snap.Source = "ACTION"
		}
		ontologies[i], links[i] = snap.Ontology, snap.LinkType
		fromTypes[i], fromPKs[i], toTypes[i], toPKs[i] = snap.FromType, snap.FromPK, snap.ToType, snap.ToPK
		ops[i], sources[i], actors[i], actions[i] = snap.Op, snap.Source, snap.Actor, snap.ActionRID
		var err error
		if before[i], err = propsJSON(snap.BeforeProps); err != nil {
			return err
		}
		if after[i], err = propsJSON(snap.AfterProps); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `
INSERT INTO obj_history.link_snapshot
  (org_id, ontology, link_type, from_type, from_pk, to_type, to_pk, op, source, actor, action_rid, before_props, after_props)
SELECT $1, n.ontology, n.link_type, n.from_type, n.from_pk, n.to_type, n.to_pk, n.op, n.source, n.actor, n.action_rid,
  n.before::jsonb, n.after::jsonb
FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[], $10::text[], $11::text[],
            $12::text[], $13::text[])
  WITH ORDINALITY AS n(ontology, link_type, from_type, from_pk, to_type, to_pk, op, source, actor, action_rid, before, after, position)
ORDER BY n.position`,
		tenant.OrgFrom(ctx), ontologies, links, fromTypes, fromPKs, toTypes, toPKs, ops, sources, actors, actions, before, after)
	return err
}

// ReconstructObjectAt reconstructs a single object (typ, pk) as of asOf in O(1) indexed SQL queries,
// returning (nil, nil) when the object did not exist, was deleted at asOf, or was physically erased.
func (s *Store) ReconstructObjectAt(
	ctx context.Context,
	ont *spec.CompiledOntology,
	typ, pk string,
	asOf time.Time,
) (*Object, error) {
	if ont == nil {
		return nil, ErrUnknownType
	}
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownType, typ)
	}
	if !ot.HasMaterializedTable() {
		return nil, fmt.Errorf("%w: object type %q does not support point-in-time history", ErrUnsupported, typ)
	}
	m, err := meta(ont, typ)
	if err != nil {
		return nil, err
	}
	asOfUTC := asOf.UTC()
	orgID := tenant.OrgFrom(ctx)
	apiNames := ot.AllAPINames()
	var result *Object

	err = s.withReadDB(ctx, func(db DB) error {
		// 1. Exclude physically erased tombstones first.
		var erased bool
		if err := db.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM edits.erased_object
  WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = $4
)`, orgID, ont.APIName, apiNames, pk).Scan(&erased); err != nil {
			return err
		}
		if erased {
			return nil
		}

		// 2. Load current live/soft-deleted row (if any) for RID and marking floor.
		var live *Object
		liveRows, err := db.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = $2`, m.selectList(), m.ident), orgID, pk)
		if err != nil {
			return err
		}
		if liveRows.Next() {
			o, serr := m.scan(liveRows.Scan)
			liveRows.Close()
			if serr != nil {
				return serr
			}
			live = o
		} else {
			liveRows.Close()
		}
		rid := ""
		if live != nil {
			rid = live.RID
		}

		// 3. Latest snapshot recorded at or before asOf (O(1) via ix_obj_history_snapshot_asof_keyset).
		bRows, err := db.Query(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = $4 AND recorded_at <= $5
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID, ont.APIName, apiNames, pk, asOfUTC)
		if err != nil {
			return err
		}
		if bRows.Next() {
			sn, serr := scanObjectSnapshot(bRows)
			bRows.Close()
			if serr != nil {
				return serr
			}
			if sn.Op == "DELETE" {
				return nil
			}
			result = &Object{
				Ref:      ObjectRef{Type: typ, PK: pk},
				OrgID:    orgID,
				RID:      rid,
				Version:  sn.Version,
				Props:    normalizeSnapshotProps(ot, sn.AfterProps, pk),
				Markings: effectiveTemporalMarkings(ot, sn.AfterMarkings, live),
			}
			return nil
		}
		bRows.Close()

		// 4. Earliest snapshot > asOf to reconstruct pre-edit state.
		aRows, err := db.Query(ctx, `
SELECT id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = $4 AND recorded_at > $5
ORDER BY recorded_at ASC, id ASC
LIMIT 1`, orgID, ont.APIName, apiNames, pk, asOfUTC)
		if err != nil {
			return err
		}
		if aRows.Next() {
			snAfter, serr := scanObjectSnapshot(aRows)
			aRows.Close()
			if serr != nil {
				return serr
			}
			if snAfter.Op == "CREATE" || snAfter.BeforeProps == nil {
				return nil
			}
			result = &Object{
				Ref:      ObjectRef{Type: typ, PK: pk},
				OrgID:    orgID,
				RID:      rid,
				Version:  0,
				Props:    normalizeSnapshotProps(ot, snAfter.BeforeProps, pk),
				Markings: effectiveTemporalMarkings(ot, snAfter.BeforeMarkings, live),
			}
			return nil
		}
		aRows.Close()

		// 5. Legacy baseline seeded before snapshot tracking.
		if live != nil && !live.Deleted {
			cp := *live
			cp.Props = cloneMap(live.Props)
			cp.Markings = effectiveTemporalMarkings(ot, live.Markings, nil)
			result = &cp
		}
		return nil
	})
	return result, err
}

// ReconstructObjectsBatchAt reconstructs the next zero-OFFSET keyset batch of candidate objects
// (pk > afterPK ORDER BY pk ASC LIMIT batchSize) as of asOf without any whole-table scan ceiling.
// Returns (aliveObjectsInBatch, lastScannedRawPK, hasMoreRawCandidates, err).
func (s *Store) ReconstructObjectsBatchAt(
	ctx context.Context,
	ont *spec.CompiledOntology,
	typ, afterPK string,
	asOf time.Time,
	batchSize int,
) ([]*Object, string, bool, error) {
	if ont == nil {
		return nil, "", false, ErrUnknownType
	}
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, "", false, fmt.Errorf("%w: %s", ErrUnknownType, typ)
	}
	if !ot.HasMaterializedTable() {
		return nil, "", false, fmt.Errorf("%w: object type %q does not support point-in-time history", ErrUnsupported, typ)
	}
	m, err := meta(ont, typ)
	if err != nil {
		return nil, "", false, err
	}
	if batchSize <= 0 {
		batchSize = 500
	}
	if batchSize > 5000 {
		batchSize = 5000
	}
	asOfUTC := asOf.UTC()
	orgID := tenant.OrgFrom(ctx)
	apiNames := ot.AllAPINames()
	var reconstructed []*Object
	var lastRawPK string
	var hasMore bool

	err = s.withReadDB(ctx, func(db DB) error {
		// 1. Keyset scan next batchSize+1 distinct candidate PKs strictly greater than afterPK.
		var candSQL string
		var candArgs []any
		if afterPK == "" {
			candSQL = fmt.Sprintf(`
SELECT pk FROM (
  SELECT "_pk" AS pk FROM %s WHERE "_org_id" = $1
  UNION
  SELECT pk FROM obj_history.object_snapshot WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[])
) cand
WHERE NOT EXISTS (
  SELECT 1 FROM edits.erased_object e
  WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ANY($3::text[]) AND e.pk = cand.pk
)
ORDER BY pk ASC
LIMIT $4`, m.ident)
			candArgs = []any{orgID, ont.APIName, apiNames, batchSize + 1}
		} else {
			candSQL = fmt.Sprintf(`
SELECT pk FROM (
  SELECT "_pk" AS pk FROM %s WHERE "_org_id" = $1 AND "_pk" > $4
  UNION
  SELECT pk FROM obj_history.object_snapshot WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk > $4
) cand
WHERE NOT EXISTS (
  SELECT 1 FROM edits.erased_object e
  WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ANY($3::text[]) AND e.pk = cand.pk
)
ORDER BY pk ASC
LIMIT $5`, m.ident)
			candArgs = []any{orgID, ont.APIName, apiNames, afterPK, batchSize + 1}
		}

		candRows, err := db.Query(ctx, candSQL, candArgs...)
		if err != nil {
			return err
		}
		var pks []string
		for candRows.Next() {
			var pk string
			if err := candRows.Scan(&pk); err != nil {
				candRows.Close()
				return err
			}
			pks = append(pks, pk)
		}
		candRows.Close()
		if err := candRows.Err(); err != nil {
			return err
		}
		if len(pks) > batchSize {
			hasMore = true
			pks = pks[:batchSize]
		}
		if len(pks) == 0 {
			return nil
		}
		lastRawPK = pks[len(pks)-1]

		// 2. Load current rows for this batch.
		liveByPK := make(map[string]*Object, len(pks))
		liveRows, err := db.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.selectList(), m.ident), orgID, pks)
		if err != nil {
			return err
		}
		for liveRows.Next() {
			o, err := m.scan(liveRows.Scan)
			if err != nil {
				liveRows.Close()
				return err
			}
			liveByPK[o.Ref.PK] = o
		}
		liveRows.Close()
		if err := liveRows.Err(); err != nil {
			return err
		}

		// 3. Latest snapshot <= asOf for this batch.
		beforeByPK := make(map[string]ObjectSnapshot, len(pks))
		bRows, err := db.Query(ctx, `
SELECT DISTINCT ON (pk)
       id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = ANY($4) AND recorded_at <= $5
ORDER BY pk, recorded_at DESC, id DESC`, orgID, ont.APIName, apiNames, pks, asOfUTC)
		if err != nil {
			return err
		}
		for bRows.Next() {
			sn, err := scanObjectSnapshot(bRows)
			if err != nil {
				bRows.Close()
				return err
			}
			beforeByPK[sn.PK] = sn
		}
		bRows.Close()
		if err := bRows.Err(); err != nil {
			return err
		}

		// 4. Earliest snapshot > asOf for remaining PKs in this batch.
		var remaining []string
		for _, pk := range pks {
			if _, ok := beforeByPK[pk]; !ok {
				remaining = append(remaining, pk)
			}
		}
		afterByPK := make(map[string]ObjectSnapshot, len(remaining))
		if len(remaining) > 0 {
			aRows, err := db.Query(ctx, `
SELECT DISTINCT ON (pk)
       id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = ANY($4) AND recorded_at > $5
ORDER BY pk, recorded_at ASC, id ASC`, orgID, ont.APIName, apiNames, remaining, asOfUTC)
			if err != nil {
				return err
			}
			for aRows.Next() {
				sn, err := scanObjectSnapshot(aRows)
				if err != nil {
					aRows.Close()
					return err
				}
				afterByPK[sn.PK] = sn
			}
			aRows.Close()
			if err := aRows.Err(); err != nil {
				return err
			}
		}

		// 5. Assemble reconstructed alive objects in deterministic PK order.
		reconstructed = make([]*Object, 0, len(pks))
		for _, pk := range pks {
			live := liveByPK[pk]
			rid := ""
			if live != nil {
				rid = live.RID
			}
			if sn, ok := beforeByPK[pk]; ok {
				if sn.Op == "DELETE" {
					continue
				}
				reconstructed = append(reconstructed, &Object{
					Ref:      ObjectRef{Type: typ, PK: pk},
					OrgID:    orgID,
					RID:      rid,
					Version:  sn.Version,
					Props:    normalizeSnapshotProps(ot, sn.AfterProps, pk),
					Markings: effectiveTemporalMarkings(ot, sn.AfterMarkings, live),
				})
				continue
			}
			if snAfter, ok := afterByPK[pk]; ok {
				if snAfter.Op == "CREATE" || snAfter.BeforeProps == nil {
					continue
				}
				reconstructed = append(reconstructed, &Object{
					Ref:      ObjectRef{Type: typ, PK: pk},
					OrgID:    orgID,
					RID:      rid,
					Version:  0,
					Props:    normalizeSnapshotProps(ot, snAfter.BeforeProps, pk),
					Markings: effectiveTemporalMarkings(ot, snAfter.BeforeMarkings, live),
				})
				continue
			}
			if live != nil && !live.Deleted {
				cp := *live
				cp.Props = cloneMap(live.Props)
				cp.Markings = effectiveTemporalMarkings(ot, live.Markings, nil)
				reconstructed = append(reconstructed, &cp)
			}
		}
		return nil
	})
	return reconstructed, lastRawPK, hasMore, err
}

// ReconstructObjectsAt reconstructs every alive object of typ as of asOf using batched SQL against
// obj.<tableName>, obj_history.object_snapshot, and edits.erased_object.
// Physically erased objects are strictly excluded; exceeding maxScan fails closed with ErrAsOfScanLimitExceeded.
func (s *Store) ReconstructObjectsAt(
	ctx context.Context,
	ont *spec.CompiledOntology,
	typ string,
	asOf time.Time,
	maxScan int,
) ([]*Object, error) {
	if ont == nil {
		return nil, ErrUnknownType
	}
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownType, typ)
	}
	if !ot.HasMaterializedTable() {
		return nil, fmt.Errorf("%w: object type %q does not support point-in-time history", ErrUnsupported, typ)
	}
	m, err := meta(ont, typ)
	if err != nil {
		return nil, err
	}
	if maxScan <= 0 {
		maxScan = MaxAsOfScan
	}
	asOfUTC := asOf.UTC()
	orgID := tenant.OrgFrom(ctx)
	apiNames := ot.AllAPINames()
	var reconstructed []*Object

	err = s.withReadDB(ctx, func(db DB) error {
		// 1. Collect distinct candidate PKs (live/soft-deleted + historical snapshots), excluding erased tombstones.
		candRows, err := db.Query(ctx, fmt.Sprintf(`
SELECT pk FROM (
  SELECT "_pk" AS pk FROM %s WHERE "_org_id" = $1
  UNION
  SELECT pk FROM obj_history.object_snapshot WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[])
) cand
WHERE NOT EXISTS (
  SELECT 1 FROM edits.erased_object e
  WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ANY($3::text[]) AND e.pk = cand.pk
)
ORDER BY pk ASC
LIMIT $4`, m.ident), orgID, ont.APIName, apiNames, maxScan+1)
		if err != nil {
			return err
		}
		var pks []string
		for candRows.Next() {
			var pk string
			if err := candRows.Scan(&pk); err != nil {
				candRows.Close()
				return err
			}
			pks = append(pks, pk)
		}
		candRows.Close()
		if err := candRows.Err(); err != nil {
			return err
		}
		if len(pks) > maxScan {
			return fmt.Errorf("%w: object type %s has more than %d candidate objects", ErrAsOfScanLimitExceeded, typ, maxScan)
		}
		if len(pks) == 0 {
			return nil
		}

		// 2. Load current rows (including soft-deleted rows) for baseline fallback, RID, and marking floor.
		liveByPK := make(map[string]*Object, len(pks))
		liveRows, err := db.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.selectList(), m.ident), orgID, pks)
		if err != nil {
			return err
		}
		for liveRows.Next() {
			o, err := m.scan(liveRows.Scan)
			if err != nil {
				liveRows.Close()
				return err
			}
			liveByPK[o.Ref.PK] = o
		}
		liveRows.Close()
		if err := liveRows.Err(); err != nil {
			return err
		}

		// 3. Latest snapshot recorded at or before asOf per PK.
		beforeByPK := make(map[string]ObjectSnapshot, len(pks))
		bRows, err := db.Query(ctx, `
SELECT DISTINCT ON (pk)
       id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = ANY($4) AND recorded_at <= $5
ORDER BY pk, recorded_at DESC, id DESC`, orgID, ont.APIName, apiNames, pks, asOfUTC)
		if err != nil {
			return err
		}
		for bRows.Next() {
			sn, err := scanObjectSnapshot(bRows)
			if err != nil {
				bRows.Close()
				return err
			}
			beforeByPK[sn.PK] = sn
		}
		bRows.Close()
		if err := bRows.Err(); err != nil {
			return err
		}

		// 4. For PKs without any snapshot <= asOf, fetch earliest snapshot > asOf to reconstruct pre-edit state.
		var remaining []string
		for _, pk := range pks {
			if _, ok := beforeByPK[pk]; !ok {
				remaining = append(remaining, pk)
			}
		}
		afterByPK := make(map[string]ObjectSnapshot, len(remaining))
		if len(remaining) > 0 {
			aRows, err := db.Query(ctx, `
SELECT DISTINCT ON (pk)
       id, ontology, object_type, pk, version, op, source, actor, action_rid,
       before_props, after_props, before_markings, after_markings, changed_fields, recorded_at
FROM obj_history.object_snapshot
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[]) AND pk = ANY($4) AND recorded_at > $5
ORDER BY pk, recorded_at ASC, id ASC`, orgID, ont.APIName, apiNames, remaining, asOfUTC)
			if err != nil {
				return err
			}
			for aRows.Next() {
				sn, err := scanObjectSnapshot(aRows)
				if err != nil {
					aRows.Close()
					return err
				}
				afterByPK[sn.PK] = sn
			}
			aRows.Close()
			if err := aRows.Err(); err != nil {
				return err
			}
		}

		// 5. Assemble reconstructed point-in-time objects in deterministic PK order.
		reconstructed = make([]*Object, 0, len(pks))
		for _, pk := range pks {
			live := liveByPK[pk]
			rid := ""
			if live != nil {
				rid = live.RID
			}
			if sn, ok := beforeByPK[pk]; ok {
				if sn.Op == "DELETE" {
					continue
				}
				props := normalizeSnapshotProps(ot, sn.AfterProps, pk)
				reconstructed = append(reconstructed, &Object{
					Ref:      ObjectRef{Type: typ, PK: pk},
					OrgID:    orgID,
					RID:      rid,
					Version:  sn.Version,
					Props:    props,
					Markings: effectiveTemporalMarkings(ot, sn.AfterMarkings, live),
				})
				continue
			}
			if snAfter, ok := afterByPK[pk]; ok {
				if snAfter.Op == "CREATE" || snAfter.BeforeProps == nil {
					continue
				}
				props := normalizeSnapshotProps(ot, snAfter.BeforeProps, pk)
				reconstructed = append(reconstructed, &Object{
					Ref:      ObjectRef{Type: typ, PK: pk},
					OrgID:    orgID,
					RID:      rid,
					Version:  0,
					Props:    props,
					Markings: effectiveTemporalMarkings(ot, snAfter.BeforeMarkings, live),
				})
				continue
			}
			// No snapshot rows exist at all (legacy baseline seeded before snapshot tracking).
			if live != nil && !live.Deleted {
				cp := *live
				cp.Props = cloneMap(live.Props)
				cp.Markings = effectiveTemporalMarkings(ot, live.Markings, nil)
				reconstructed = append(reconstructed, &cp)
			}
		}
		return nil
	})
	return reconstructed, err
}

// ReconstructM2MLinksAt reconstructs all active many-to-many edges for lt as of asOf using
// obj_history.link_snapshot with live join-table baseline fallback, excluding physically erased endpoints.
func (s *Store) ReconstructM2MLinksAt(
	ctx context.Context,
	ont *spec.CompiledOntology,
	lt *spec.LinkType,
	asOf time.Time,
) ([]TemporalLinkEdge, error) {
	if ont == nil || lt == nil || !isManyToMany(lt) {
		return nil, fmt.Errorf("%w: link is not many-to-many", ErrUnsupported)
	}
	orgID := tenant.OrgFrom(ctx)
	asOfUTC := asOf.UTC()
	var edges []TemporalLinkEdge

	err := s.withReadDB(ctx, func(db DB) error {
		type liveEdge struct {
			deleted bool
			props   map[string]any
		}
		liveMap := map[[2]string]liveEdge{}
		pairs := map[[2]string]bool{}

		// Load edge property columns if declared.
		var edgeCols []column
		var exprs []string
		for _, pn := range lt.PropertyOrder {
			if p := lt.Properties[pn]; p != nil && Stored(p) {
				c := column{prop: p, name: ColumnName(p)}
				edgeCols = append(edgeCols, c)
				exprs = append(exprs, selectExpr(c))
			}
		}
		selectCols := `"from_pk", "to_pk", "_deleted"`
		if len(exprs) > 0 {
			selectCols += ", " + strings.Join(exprs, ", ")
		}
		lRows, err := db.Query(ctx, fmt.Sprintf(`
SELECT %s FROM %s l
WHERE l."_org_id" = $1
  AND NOT EXISTS (SELECT 1 FROM edits.erased_object e WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = $3 AND e.pk = l."from_pk")
  AND NOT EXISTS (SELECT 1 FROM edits.erased_object e WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = $4 AND e.pk = l."to_pk")`,
			selectCols, tableIdent(LinkTableName(lt))), orgID, ont.APIName, lt.From.ObjectType, lt.To.ObjectType)
		if err != nil {
			return err
		}
		for lRows.Next() {
			var fp, tp string
			var deleted bool
			vals := make([]any, len(edgeCols))
			dest := []any{&fp, &tp, &deleted}
			for i := range vals {
				dest = append(dest, &vals[i])
			}
			if err := lRows.Scan(dest...); err != nil {
				lRows.Close()
				return err
			}
			var props map[string]any
			if len(edgeCols) > 0 {
				props = make(map[string]any, len(edgeCols))
				for i, c := range edgeCols {
					if v := decodeValue(c.prop, vals[i]); v != nil {
						props[c.prop.APIName] = v
					}
				}
			}
			k := [2]string{fp, tp}
			liveMap[k] = liveEdge{deleted: deleted, props: props}
			pairs[k] = true
		}
		lRows.Close()
		if err := lRows.Err(); err != nil {
			return err
		}

		// Latest link snapshot <= asOf per (from_pk, to_pk).
		beforeMap := map[[2]string]LinkSnapshot{}
		bRows, err := db.Query(ctx, `
SELECT DISTINCT ON (from_pk, to_pk)
       from_pk, to_pk, op, before_props, after_props
FROM obj_history.link_snapshot ls
WHERE ls.org_id = $1 AND ls.ontology = $2 AND ls.link_type = $3 AND ls.recorded_at <= $4
  AND NOT EXISTS (SELECT 1 FROM edits.erased_object e WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ls.from_type AND e.pk = ls.from_pk)
  AND NOT EXISTS (SELECT 1 FROM edits.erased_object e WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ls.to_type AND e.pk = ls.to_pk)
ORDER BY from_pk, to_pk, recorded_at DESC, id DESC`, orgID, ont.APIName, lt.APIName, asOfUTC)
		if err != nil {
			return err
		}
		for bRows.Next() {
			var sn LinkSnapshot
			var rawB, rawA []byte
			if err := bRows.Scan(&sn.FromPK, &sn.ToPK, &sn.Op, &rawB, &rawA); err != nil {
				bRows.Close()
				return err
			}
			if len(rawB) > 0 {
				_ = exactjson.Unmarshal(rawB, &sn.BeforeProps)
			}
			if len(rawA) > 0 {
				_ = exactjson.Unmarshal(rawA, &sn.AfterProps)
			}
			k := [2]string{sn.FromPK, sn.ToPK}
			beforeMap[k] = sn
			pairs[k] = true
		}
		bRows.Close()
		if err := bRows.Err(); err != nil {
			return err
		}

		// Earliest link snapshot > asOf per (from_pk, to_pk).
		afterMap := map[[2]string]LinkSnapshot{}
		aRows, err := db.Query(ctx, `
SELECT DISTINCT ON (from_pk, to_pk)
       from_pk, to_pk, op, before_props, after_props
FROM obj_history.link_snapshot ls
WHERE ls.org_id = $1 AND ls.ontology = $2 AND ls.link_type = $3 AND ls.recorded_at > $4
  AND NOT EXISTS (SELECT 1 FROM edits.erased_object e WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ls.from_type AND e.pk = ls.from_pk)
  AND NOT EXISTS (SELECT 1 FROM edits.erased_object e WHERE e.org_id = $1 AND e.ontology = $2 AND e.object_type = ls.to_type AND e.pk = ls.to_pk)
ORDER BY from_pk, to_pk, recorded_at ASC, id ASC`, orgID, ont.APIName, lt.APIName, asOfUTC)
		if err != nil {
			return err
		}
		for aRows.Next() {
			var sn LinkSnapshot
			var rawB, rawA []byte
			if err := aRows.Scan(&sn.FromPK, &sn.ToPK, &sn.Op, &rawB, &rawA); err != nil {
				aRows.Close()
				return err
			}
			if len(rawB) > 0 {
				_ = exactjson.Unmarshal(rawB, &sn.BeforeProps)
			}
			if len(rawA) > 0 {
				_ = exactjson.Unmarshal(rawA, &sn.AfterProps)
			}
			k := [2]string{sn.FromPK, sn.ToPK}
			afterMap[k] = sn
			pairs[k] = true
		}
		aRows.Close()
		if err := aRows.Err(); err != nil {
			return err
		}

		sortedPairs := make([][2]string, 0, len(pairs))
		for k := range pairs {
			sortedPairs = append(sortedPairs, k)
		}
		sort.Slice(sortedPairs, func(i, j int) bool {
			if sortedPairs[i][0] != sortedPairs[j][0] {
				return sortedPairs[i][0] < sortedPairs[j][0]
			}
			return sortedPairs[i][1] < sortedPairs[j][1]
		})
		for _, k := range sortedPairs {
			if sn, ok := beforeMap[k]; ok {
				if sn.Op == "REMOVE" {
					continue
				}
				edges = append(edges, TemporalLinkEdge{FromPK: k[0], ToPK: k[1], Props: cloneMap(sn.AfterProps)})
				continue
			}
			if snAfter, ok := afterMap[k]; ok {
				if snAfter.Op == "ADD" || snAfter.Op == "SYNC" {
					continue
				}
				edges = append(edges, TemporalLinkEdge{FromPK: k[0], ToPK: k[1], Props: cloneMap(snAfter.BeforeProps)})
				continue
			}
			if le, ok := liveMap[k]; ok && !le.deleted {
				edges = append(edges, TemporalLinkEdge{FromPK: k[0], ToPK: k[1], Props: cloneMap(le.props)})
			}
		}
		return nil
	})
	return edges, err
}

func effectiveTemporalMarkings(ot *spec.ObjectType, snapMarks []string, live *Object) []string {
	seen := map[string]bool{}
	var out []string
	add := func(list []string) {
		for _, m := range list {
			m = strings.TrimSpace(m)
			if m != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	if ot != nil {
		add(ot.Markings)
	}
	add(snapMarks)
	// Legacy snapshots created before before_markings/after_markings existed have empty snapMarks:
	// preserve the live row's stricter markings so temporal reads never weaken classification.
	if len(snapMarks) == 0 && live != nil && len(live.Markings) > 0 {
		add(live.Markings)
	}
	sort.Strings(out)
	return out
}

func normalizeSnapshotProps(ot *spec.ObjectType, raw map[string]any, pk string) map[string]any {
	out := make(map[string]any, len(raw)+1)
	for k, v := range raw {
		if ot != nil {
			if prop := ot.Properties[k]; prop != nil {
				v = normalizeSnapshotValue(prop.Type, v)
			}
		}
		out[k] = v
	}
	if ot != nil && ot.PrimaryKey != "" {
		if _, exists := out[ot.PrimaryKey]; !exists {
			if v, err := pkToValue(ot.Properties[ot.PrimaryKey], pk); err == nil {
				out[ot.PrimaryKey] = v
			} else {
				out[ot.PrimaryKey] = pk
			}
		}
	}
	return out
}

func normalizeSnapshotValue(t spec.TypeRef, v any) any {
	if v == nil || t.Base == spec.TArray {
		return v
	}
	switch t.Base {
	case spec.TInteger, spec.TLong:
		switch x := v.(type) {
		case float64:
			if x == math.Trunc(x) && !math.IsInf(x, 0) && !math.IsNaN(x) {
				return int64(x)
			}
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n
			}
		case string:
			if n, err := strconv.ParseInt(x, 10, 64); err == nil {
				return n
			}
		}
	case spec.TDouble:
		switch x := v.(type) {
		case json.Number:
			if f, err := x.Float64(); err == nil {
				return f
			}
		}
	}
	return v
}
