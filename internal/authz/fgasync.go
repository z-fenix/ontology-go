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

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/outbox"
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
type FGASync struct {
	DB     *pgxpool.Pool
	Store  *objstore.Store
	Writer TupleWriter
}

// ErrNoAuthz means the object type has no authz block.
var ErrNoAuthz = errors.New("object type has no authz block")

func (s *FGASync) stored(ctx context.Context, ontology, typ string, pks []string) (map[string][]Tuple, error) {
	out := map[string][]Tuple{}
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT object_pk, fga_user, relation, fga_object FROM authz.derived_tuple
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = ANY($4::text[])`, tenant.OrgFrom(ctx), ontology, typ, pks)
		if err != nil {
			return err
		}
		var pk string
		var t Tuple
		_, err = pgx.ForEachRow(rows, []any{&pk, &t.User, &t.Relation, &t.Object}, func() error {
			out[pk] = append(out[pk], t)
			return nil
		})
		return err
	})
	return out, err
}

// SyncObjects reconciles the tuples of the given objects. Objects that no longer exist (or are
// soft-deleted) lose their derived tuples. OpenFGA is written before the record is updated, so
// a crash in between is repaired by the next run (writes and deletes are idempotent).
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
	refs := make([]objstore.ObjectRef, len(pks))
	for i, pk := range pks {
		refs[i] = objstore.ObjectRef{Type: typ, PK: pk}
	}
	live, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return 0, 0, err
	}
	have, err := s.stored(ctx, ont.APIName, typ, pks)
	if err != nil {
		return 0, 0, err
	}
	var allW, allD []Tuple
	want := map[string][]Tuple{}
	for _, pk := range pks {
		o := live[objstore.ObjectRef{Type: typ, PK: pk}]
		if o != nil {
			want[pk] = DesiredTuples(ctx, ont, ot, pk, o.Props, false)
		}
		w, d := DiffTuples(have[pk], want[pk])
		allW, allD = append(allW, w...), append(allD, d...)
	}
	if len(allW) == 0 && len(allD) == 0 {
		return 0, 0, nil
	}
	if err := s.Writer.WriteTuples(ctx, allW, allD); err != nil {
		return 0, 0, err
	}
	orgID := tenant.OrgFrom(ctx)
	err = tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM authz.derived_tuple WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND object_pk = ANY($4::text[])`, orgID, ont.APIName, typ, pks); err != nil {
			return err
		}
		for pk, ts := range want {
			for _, t := range ts {
				if _, err := tx.Exec(ctx, `INSERT INTO authz.derived_tuple (org_id, ontology, object_type, object_pk, fga_user, relation, fga_object)
VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, orgID, ont.APIName, typ, pk, t.User, t.Relation, t.Object); err != nil {
					return err
				}
			}
		}
		// Delivered on commit: services caching visible sets (VisibleSets) drop them.
		_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, TuplesChannel, ot.Authz.FGAType)
		return err
	})
	return len(allW), len(allD), err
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
	return n, tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO authz.sync_cursor (org_id, name, last_id) VALUES ($1, $2, $3)
ON CONFLICT (org_id, name) DO UPDATE SET last_id = EXCLUDED.last_id, updated_at = now()`, orgID, name, last)
		return err
	})
}

// Run processes the outbox continuously and does a full sync every fullInterval (which also
// covers objects changed by the indexer, since it writes object tables without outbox events).
func (s *FGASync) Run(ctx context.Context, interval, fullInterval time.Duration, ontologyFn func(context.Context) (*spec.CompiledOntology, error)) {
	var lastFull time.Time
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if ont, err := ontologyFn(ctx); err != nil {
			slog.WarnContext(ctx, "fga sync: no ontology", "err", err)
		} else {
			if time.Since(lastFull) >= fullInterval {
				for _, typ := range sortedKeys(ont.ObjectTypes) {
					if ont.ObjectTypes[typ].Authz == nil {
						continue
					}
					w, d, err := s.FullSync(ctx, ont, typ, 0)
					if err != nil {
						slog.ErrorContext(ctx, "fga sync: full sync failed", "objectType", typ, "err", err)
						continue
					}
					if w+d > 0 {
						slog.InfoContext(ctx, "fga sync: reconciled", "objectType", typ, "writes", w, "deletes", d)
					}
				}
				lastFull = time.Now()
			}
			cursorName := "fga:" + ont.APIName
			for {
				n, err := s.ProcessOutbox(ctx, ont, cursorName, 1000)
				if err != nil {
					slog.ErrorContext(ctx, "fga sync: outbox", "err", err)
				}
				if err != nil || n < 1000 {
					break
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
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
