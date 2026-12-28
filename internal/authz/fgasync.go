package authz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/lease"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/outbox"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// DesiredTuples renders an object type's authz templates against one object. Deleted objects
// and templates referencing a null property yield no tuples. ot belongs to ont, the object to the organization of ctx.
func DesiredTuples(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, pk string, props map[string]any, deleted bool) []Tuple {
	if ot.Authz == nil || deleted {
		return nil
	}
	object := ObjectName(ctx, ot.Authz.FGAType, pk)
	seen := map[Tuple]bool{}
	var out []Tuple
	for _, t := range ot.Authz.Tuples {
		user, ok := spec.RenderTuple(t.Target, props)
		if !ok || !strings.Contains(user, ":") {
			continue
		}
		tu := Tuple{User: tupleTarget(ctx, ont, user), Relation: t.Relation, Object: object}
		if !seen[tu] {
			seen[tu] = true
			out = append(out, tu)
		}
	}
	return out
}

// DiffTuples returns what to write and delete to go from have to want.
func DiffTuples(have, want []Tuple) (writes, deletes []Tuple) {
	h := map[Tuple]bool{}
	for _, t := range have {
		h[t] = true
	}
	w := map[Tuple]bool{}
	for _, t := range want {
		w[t] = true
		if !h[t] {
			writes = append(writes, t)
		}
	}
	for _, t := range have {
		if !w[t] {
			deletes = append(deletes, t)
		}
	}
	less := func(s []Tuple) {
		sort.Slice(s, func(i, j int) bool {
			return s[i].Object+s[i].Relation+s[i].User < s[j].Object+s[j].Relation+s[j].User
		})
	}
	less(writes)
	less(deletes)
	return writes, deletes
}

// FGASync keeps OpenFGA tuples in line with object data (Spec §8.3). authz.derived_tuple records
// what was written, so a removed or changed property deletes exactly the tuples it produced and
// tuples managed elsewhere (group memberships, manual grants) are never touched.
//
// Replicas may take over from each other at any time (see package lease). A change is therefore recorded as
// unconfirmed before OpenFGA gets it, and confirmed afterwards: whoever comes next finds out about every tuple that
// may exist, also if the object has changed again in the meantime.
type FGASync struct {
	DB     *pgxpool.Pool
	Store  *objstore.Store
	Writer TupleWriter
}

// ErrNoAuthz means the object type has no authz block.
var ErrNoAuthz = errors.New("object type has no authz block")

// stored returns the recorded tuples by object, and apart from them those that may or may not exist.
func (s *FGASync) stored(ctx context.Context, ontology, typ string, pks []string) (exist, doubtful map[string][]Tuple, err error) {
	exist, doubtful = map[string][]Tuple{}, map[string][]Tuple{}
	err = tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT object_pk, fga_user, relation, fga_object, confirmed FROM authz.derived_tuple
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = ANY($4::text[])`, tenant.OrgFrom(ctx), ontology, typ, pks)
		if err != nil {
			return err
		}
		var pk string
		var t Tuple
		var confirmed bool
		_, err = pgx.ForEachRow(rows, []any{&pk, &t.User, &t.Relation, &t.Object, &confirmed}, func() error {
			if confirmed {
				exist[pk] = append(exist[pk], t)
			} else {
				doubtful[pk] = append(doubtful[pk], t)
			}
			return nil
		})
		return err
	})
	return exist, doubtful, err
}

// tupleChanges are the tuples to write and delete for objects of one type.
type tupleChanges struct {
	ontology, typ   string
	writes, deletes []Tuple
	// The objects they belong to, at the same positions.
	writePKs, deletePKs []string
}

func (c *tupleChanges) add(pk string, writes, deletes []Tuple) {
	for _, t := range writes {
		c.writes, c.writePKs = append(c.writes, t), append(c.writePKs, pk)
	}
	for _, t := range deletes {
		c.deletes, c.deletePKs = append(c.deletes, t), append(c.deletePKs, pk)
	}
}

// renames reports whether a tuple takes the place of one that differs only in the name of the object, as after a
// change of the type's fgaType. There is room for one record of the two.
func (c *tupleChanges) renames() bool {
	type key struct{ pk, user, relation string }
	gone := map[key]bool{}
	for i, t := range c.deletes {
		gone[key{c.deletePKs[i], t.User, t.Relation}] = true
	}
	for i, t := range c.writes {
		if gone[key{c.writePKs[i], t.User, t.Relation}] {
			return true
		}
	}
	return false
}

// record notes for every tuple whether it is known to exist.
//
// This and confirm find each row by its whole key. A join with the table would be shorter, but until PostgreSQL has
// statistics, as during the first load, it may compare every tuple with every row.
func (c *tupleChanges) record(ctx context.Context, tx pgx.Tx, pks []string, tuples []Tuple, confirmed bool) error {
	users, relations, objects := make([]string, len(tuples)), make([]string, len(tuples)), make([]string, len(tuples))
	for i, t := range tuples {
		users[i], relations[i], objects[i] = t.User, t.Relation, t.Object
	}
	_, err := tx.Exec(ctx, `INSERT INTO authz.derived_tuple (org_id, ontology, object_type, object_pk, fga_user, relation, fga_object, confirmed)
SELECT $1, $2, $3, t.*, $8 FROM unnest($4::text[], $5::text[], $6::text[], $7::text[]) AS t
ON CONFLICT (org_id, ontology, object_type, object_pk, fga_user, relation)
DO UPDATE SET confirmed = EXCLUDED.confirmed, fga_object = EXCLUDED.fga_object`,
		tenant.OrgFrom(ctx), c.ontology, c.typ, pks, users, relations, objects, confirmed)
	return err
}

// doubt records that the tuples may or may not exist.
func (c *tupleChanges) doubt(ctx context.Context, tx pgx.Tx) error {
	return c.record(ctx, tx, slices.Concat(c.writePKs, c.deletePKs), slices.Concat(c.writes, c.deletes), false)
}

// confirm records that OpenFGA has applied the changes.
func (c *tupleChanges) confirm(ctx context.Context, tx pgx.Tx) error {
	if err := c.record(ctx, tx, c.writePKs, c.writes, true); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for i, t := range c.deletes {
		batch.Queue(`DELETE FROM authz.derived_tuple WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = $4
AND fga_user = $5 AND relation = $6 AND fga_object = $7`, tenant.OrgFrom(ctx), c.ontology, c.typ, c.deletePKs[i], t.User, t.Relation, t.Object)
	}
	return tx.SendBatch(ctx, batch).Close()
}

// write runs fn in a transaction, unless another replica has taken over.
func (s *FGASync) write(ctx context.Context, fn func(pgx.Tx) error) error {
	return tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		if err := lease.Guard(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// apply writes the changes to OpenFGA and records them.
func (s *FGASync) apply(ctx context.Context, c *tupleChanges, fgaType string) error {
	if err := s.write(ctx, func(tx pgx.Tx) error { return c.doubt(ctx, tx) }); err != nil {
		return err
	}
	// The transaction stays open meanwhile, so that no other replica writes to OpenFGA at the same time.
	sent := false
	err := s.write(ctx, func(tx pgx.Tx) error {
		sent = true
		if err := s.Writer.WriteTuples(ctx, c.writes, c.deletes); err != nil {
			return err
		}
		if err := c.confirm(ctx, tx); err != nil {
			return err
		}
		// Delivered on commit: services caching visible sets (VisibleSets) drop them.
		_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, TuplesChannel, fgaType)
		return err
	})
	if err != nil && sent {
		// PostgreSQL may have ended the transaction before the tuples were written, and another replica may have
		// confirmed something else. It has to look again.
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if derr := tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error { return c.doubt(ctx, tx) }); derr != nil {
			slog.ErrorContext(ctx, "fga sync: cannot record that tuples are in doubt", "objectType", c.typ, "err", derr)
		}
	}
	return err
}

// SyncObjects reconciles the tuples of the given objects. Objects that no longer exist (or are
// soft-deleted) lose their derived tuples.
func (s *FGASync) SyncObjects(ctx context.Context, ont *spec.CompiledOntology, typ string, pks []string) (writes, deletes int, err error) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return 0, 0, fmt.Errorf("unknown object type %q", typ)
	}
	if ot.Authz == nil {
		return 0, 0, ErrNoAuthz
	}
	if len(pks) == 0 {
		return 0, 0, nil
	}
	pks = slices.Compact(slices.Sorted(slices.Values(pks)))
	refs := make([]objstore.ObjectRef, len(pks))
	for i, pk := range pks {
		refs[i] = objstore.ObjectRef{Type: typ, PK: pk}
	}
	live, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return 0, 0, err
	}
	exist, doubtful, err := s.stored(ctx, ont.APIName, typ, pks)
	if err != nil {
		return 0, 0, err
	}
	changes := &tupleChanges{ontology: ont.APIName, typ: typ}
	for _, pk := range pks {
		var want []Tuple
		if o := live[objstore.ObjectRef{Type: typ, PK: pk}]; o != nil {
			want = DesiredTuples(ctx, ont, ot, pk, o.Props, false)
		}
		w, d := DiffTuples(exist[pk], want)
		_, unwanted := DiffTuples(doubtful[pk], want) // the wanted ones are written again
		changes.add(pk, w, append(d, unwanted...))
	}
	if len(changes.writes) == 0 && len(changes.deletes) == 0 {
		return 0, 0, nil
	}
	writes, deletes = len(changes.writes), len(changes.deletes)
	if changes.renames() {
		first := *changes
		first.writes, first.writePKs = nil, nil
		changes.deletes, changes.deletePKs = nil, nil
		if err := s.apply(ctx, &first, ot.Authz.FGAType); err != nil {
			return 0, 0, err
		}
	}
	if err := s.apply(ctx, changes, ot.Authz.FGAType); err != nil {
		return 0, 0, err
	}
	return writes, deletes, nil
}

// TupleReader is optionally implemented by TupleWriter backends (such as *OpenFGA) so
// fga-sync can atomically migrate direct (non-derived) object grants across renameObjectType.
type TupleReader interface {
	StoreOf(ontology string) string
	EachTuple(ctx context.Context, storeID string, fn func(Tuple)) error
}

// MigrateRenamedObjectTypes reconciles derived and direct OpenFGA tuples for any ObjectType
// carrying PreviousAPINames from a zero-table-lock renameObjectType migration (MG005).
// New tuples are always written before obsolete old-type tuples are deleted so active callers
// experience zero authorization gaps during rollout.
func (s *FGASync) MigrateRenamedObjectTypes(ctx context.Context, ont *spec.CompiledOntology) (writes, deletes int, err error) {
	if ont == nil {
		return 0, 0, nil
	}
	orgID := tenant.OrgFrom(ctx)
	for _, typ := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[typ]
		if ot == nil || ot.Authz == nil || len(ot.PreviousAPINames) == 0 {
			continue
		}
		// 1. Reconcile any lingering authz.derived_tuple rows still keyed under previous API names.
		if s.DB != nil {
			if err := s.write(ctx, func(tx pgx.Tx) error {
				_, execErr := tx.Exec(ctx, `
UPDATE authz.derived_tuple
SET object_type = $4,
    confirmed = CASE WHEN split_part(fga_object, ':', 1) <> $5 THEN false ELSE confirmed END
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3::text[])`,
					orgID, ont.APIName, ot.PreviousAPINames, typ, ot.Authz.FGAType)
				return execErr
			}); err != nil {
				return writes, deletes, fmt.Errorf("migrate derived_tuple for %s: %w", typ, err)
			}
		}

		// 2. Migrate direct (manual) OpenFGA tuples when the FGA type prefix changed across rename.
		reader, ok := s.Writer.(TupleReader)
		if !ok {
			continue
		}
		oldFGATypes := map[string]bool{}
		for _, prev := range ot.PreviousAPINames {
			for _, candidate := range []string{prev, spec.ToSnake(prev), strings.ToLower(prev)} {
				if candidate != "" && candidate != ot.Authz.FGAType {
					oldFGATypes[candidate] = true
				}
			}
		}
		if len(oldFGATypes) == 0 {
			continue
		}
		derivedSet := map[Tuple]bool{}
		if s.DB != nil {
			_ = tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
				rows, qerr := tx.Query(ctx, `
SELECT fga_user, relation, fga_object FROM authz.derived_tuple
WHERE org_id = $1 AND ontology = $2 AND object_type = $3`, orgID, ont.APIName, typ)
				if qerr != nil {
					return qerr
				}
				var t Tuple
				_, qerr = pgx.ForEachRow(rows, []any{&t.User, &t.Relation, &t.Object}, func() error {
					derivedSet[t] = true
					return nil
				})
				return qerr
			})
		}
		storeID := reader.StoreOf(ont.APIName)
		var toWrite, toDelete []Tuple
		if err := reader.EachTuple(ctx, storeID, func(t Tuple) {
			if derivedSet[t] {
				return
			}
			fgaTyp, id, hasSep := strings.Cut(t.Object, ":")
			if !hasSep || !oldFGATypes[fgaTyp] {
				return
			}
			pk, own := objectPK(ctx, id)
			if !own {
				return
			}
			migrated := Tuple{
				User:     t.User,
				Relation: t.Relation,
				Object:   ObjectName(ctx, ot.Authz.FGAType, pk),
			}
			toWrite = append(toWrite, migrated)
			toDelete = append(toDelete, t)
		}); err != nil {
			return writes, deletes, fmt.Errorf("scan direct tuples for %s: %w", typ, err)
		}
		if len(toWrite) == 0 {
			continue
		}
		// Write new tuples first so callers retain uninterrupted access, then delete old tuples.
		if err := s.Writer.WriteTuples(ctx, toWrite, nil); err != nil {
			return writes, deletes, fmt.Errorf("write migrated direct tuples for %s: %w", typ, err)
		}
		if err := s.Writer.WriteTuples(ctx, nil, toDelete); err != nil {
			return writes, deletes, fmt.Errorf("delete superseded direct tuples for %s: %w", typ, err)
		}
		writes += len(toWrite)
		deletes += len(toDelete)
		if s.DB != nil {
			_ = s.write(ctx, func(tx pgx.Tx) error {
				_, nerr := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, TuplesChannel, ot.Authz.FGAType)
				return nerr
			})
		}
	}
	return writes, deletes, nil
}

// Settle finishes what a replica had begun when it stopped, up to limit tuples.
func (s *FGASync) Settle(ctx context.Context, ont *spec.CompiledOntology, limit int) error {
	if _, _, err := s.MigrateRenamedObjectTypes(ctx, ont); err != nil {
		return err
	}
	var bound []string
	for _, typ := range sortedKeys(ont.ObjectTypes) {
		if ont.ObjectTypes[typ].Authz != nil {
			bound = append(bound, typ)
		}
	}
	byType := map[string][]string{}
	if err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT object_type, object_pk FROM authz.derived_tuple
WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3) AND NOT confirmed LIMIT $4`, tenant.OrgFrom(ctx), ont.APIName, bound, limit)
		if err != nil {
			return err
		}
		var typ, pk string
		_, err = pgx.ForEachRow(rows, []any{&typ, &pk}, func() error {
			byType[typ] = append(byType[typ], pk)
			return nil
		})
		return err
	}); err != nil {
		return err
	}
	for _, typ := range sortedKeys(byType) {
		if _, _, err := s.SyncObjects(ctx, ont, typ, byType[typ]); err != nil {
			return fmt.Errorf("settle %s: %w", typ, err)
		}
	}
	return nil
}

// FullSync reconciles every object of an authz-bound type (initial load, or `ontoctl fga sync`).
func (s *FGASync) FullSync(ctx context.Context, ont *spec.CompiledOntology, typ string, batch int) (writes, deletes int, err error) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return 0, 0, fmt.Errorf("unknown object type %q", typ)
	}
	if ot.Authz == nil {
		return 0, 0, ErrNoAuthz
	}
	if batch <= 0 {
		batch = 500
	}
	table := ot.TableName
	if !strings.Contains(table, ".") {
		table = "obj." + table
	}
	schema, name, _ := strings.Cut(table, ".")
	orgID := tenant.OrgFrom(ctx)
	q := fmt.Sprintf(`SELECT pk FROM (
  SELECT "_pk" AS pk FROM %s WHERE "_org_id" = $1
  UNION SELECT object_pk FROM authz.derived_tuple WHERE org_id = $1 AND ontology = $2 AND object_type = $3
) all_pks WHERE pk > $4 ORDER BY pk LIMIT %d`, pgx.Identifier{schema, name}.Sanitize(), batch)
	after := ""
	for {
		var pks []string
		err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, q, orgID, ont.APIName, typ, after)
			if err != nil {
				return err
			}
			pks, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			return writes, deletes, err
		}
		if len(pks) == 0 {
			return writes, deletes, nil
		}
		w, d, err := s.SyncObjects(ctx, ont, typ, pks)
		writes, deletes = writes+w, deletes+d
		if err != nil {
			return writes, deletes, err
		}
		after = pks[len(pks)-1]
		if len(pks) < batch {
			return writes, deletes, nil
		}
	}
}

// ProcessOutbox reconciles objects named by new ObjectEdited outbox events, up to limit of them, and returns how many
// it read. Progress is stored in authz.sync_cursor under name. It reads nothing while a transaction that writes
// changes is still open: such a change has a number already, and moving past it would lose it.
func (s *FGASync) ProcessOutbox(ctx context.Context, ont *spec.CompiledOntology, name string, limit int) (int, error) {
	if limit <= 0 {
		limit = 1000
	}
	orgID := tenant.OrgFrom(ctx)
	const due = `org_id = $1 AND (ontology = $2 OR ontology = '') AND event_type = 'ObjectEdited'`
	var last, tail int64
	if err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COALESCE((SELECT last_id FROM authz.sync_cursor WHERE org_id = $1 AND name = $3), 0),
  COALESCE((SELECT max(id) FROM edits.outbox WHERE `+due+`), 0)`, orgID, ont.APIName, name).Scan(&last, &tail)
	}); err != nil || tail <= last {
		return 0, err
	}
	if settled, err := outbox.WaitForWriters(ctx, s.DB, 0); err != nil || !settled {
		return 0, err
	}
	byType := map[string][]string{}
	n := 0
	if err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, aggregate, aggregate_id FROM edits.outbox
WHERE `+due+` AND id > $3 AND id <= $4 ORDER BY id LIMIT $5`, orgID, ont.APIName, last, tail, limit)
		if err != nil {
			return err
		}
		var typ, pk string
		_, err = pgx.ForEachRow(rows, []any{&last, &typ, &pk}, func() error {
			n++
			if !slices.Contains(byType[typ], pk) {
				byType[typ] = append(byType[typ], pk)
			}
			return nil
		})
		return err
	}); err != nil || n == 0 {
		return 0, err
	}
	for _, typ := range sortedKeys(byType) {
		ot := ont.ObjectTypes[typ]
		if ot == nil || ot.Authz == nil {
			continue
		}
		if _, _, err := s.SyncObjects(ctx, ont, typ, byType[typ]); err != nil {
			return 0, fmt.Errorf("sync %s: %w", typ, err) // cursor not advanced: retried next round
		}
	}
	return n, s.write(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO authz.sync_cursor (org_id, name, last_id) VALUES ($1, $2, $3)
ON CONFLICT (org_id, name) DO UPDATE SET last_id = EXCLUDED.last_id, updated_at = now()`, orgID, name, last)
		return err
	})
}

// lastFull returns when every object was last compared, the zero time if never.
func (s *FGASync) lastFull(ctx context.Context, cursorName string) (time.Time, error) {
	var at *time.Time
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT last_full_at FROM authz.sync_cursor WHERE org_id = $1 AND name = $2`, tenant.OrgFrom(ctx), cursorName).Scan(&at)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// fullSyncAll compares every object of every type, and records when that was if nothing failed.
func (s *FGASync) fullSyncAll(ctx context.Context, ont *spec.CompiledOntology, cursorName string) {
	failed := false
	for _, typ := range sortedKeys(ont.ObjectTypes) {
		if ont.ObjectTypes[typ].Authz == nil || ctx.Err() != nil {
			continue
		}
		w, d, err := s.FullSync(ctx, ont, typ, 0)
		if err != nil && ctx.Err() == nil {
			metrics.CountFGASyncError("full")
			slog.ErrorContext(ctx, "fga sync: full sync failed", "objectType", typ, "err", err)
		}
		failed = failed || err != nil
		if w+d > 0 {
			slog.InfoContext(ctx, "fga sync: reconciled", "objectType", typ, "writes", w, "deletes", d)
		}
	}
	if failed || ctx.Err() != nil {
		return
	}
	if err := s.write(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO authz.sync_cursor (org_id, name, last_full_at) VALUES ($1, $2, now())
ON CONFLICT (org_id, name) DO UPDATE SET last_full_at = now()`, tenant.OrgFrom(ctx), cursorName)
		return err
	}); err != nil {
		slog.WarnContext(ctx, "fga sync: cannot record the full sync", "err", err)
	}
}

// Run processes the outbox continuously and does a full sync every fullInterval, until ctx is cancelled or somebody
// else asks for a turn (see lease.Requested). It starts where the last run stopped, also if that was another replica's.
func (s *FGASync) Run(ctx context.Context, interval, fullInterval time.Duration, ontologyFn func(context.Context) (*spec.CompiledOntology, error)) {
	var lastFull time.Time
	var lastOntology string
	resumed := false
	t := time.NewTicker(interval)
	defer t.Stop()
	defer func() {
		if lastOntology != "" {
			metrics.ForgetFGASync(tenant.OrgFrom(ctx), lastOntology)
		}
	}()
	for {
		if ont, err := ontologyFn(ctx); err != nil {
			if ctx.Err() == nil {
				metrics.CountFGASyncError("ontology")
			}
			slog.WarnContext(ctx, "fga sync: no ontology", "err", err)
		} else {
			lastOntology = ont.APIName
			cursorName := "fga:" + ont.APIName
			if !resumed {
				if lastFull, err = s.lastFull(ctx, cursorName); err != nil {
					slog.WarnContext(ctx, "fga sync: cannot read when the last full sync was", "err", err)
				}
				resumed = err == nil
			}
			if err := s.Settle(ctx, ont, 1000); err != nil && ctx.Err() == nil {
				metrics.CountFGASyncError("settle")
				slog.ErrorContext(ctx, "fga sync: unfinished changes", "err", err)
			}
			if time.Since(lastFull) >= fullInterval {
				s.fullSyncAll(ctx, ont, cursorName)
				lastFull = time.Now()
			}
			for {
				n, err := s.ProcessOutbox(ctx, ont, cursorName, 1000)
				if err != nil && ctx.Err() == nil {
					metrics.CountFGASyncError("outbox")
					slog.ErrorContext(ctx, "fga sync: outbox", "err", err)
				}
				if err != nil || n < 1000 {
					break
				}
			}
			s.observeUnconfirmedBacklog(ctx, ont.APIName)
		}
		select {
		case <-ctx.Done():
			return
		case <-lease.Requested(ctx):
			return
		case <-t.C:
		}
	}
}

func (s *FGASync) observeUnconfirmedBacklog(ctx context.Context, ontology string) {
	if s.DB == nil {
		return
	}
	orgID := tenant.OrgFrom(ctx)
	var backlog int
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COUNT(*) FROM authz.derived_tuple WHERE org_id = $1 AND ontology = $2 AND NOT confirmed`, orgID, ontology).Scan(&backlog)
	})
	if err == nil {
		metrics.SetFGASyncUnconfirmed(orgID, ontology, backlog)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
