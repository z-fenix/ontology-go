package iam

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
)

// TupleRecord remembers which tuples IAM has written to which OpenFGA store. OpenFGA does not know who wrote a tuple, so
// without the record IAM could not tell its own, which it has to delete, from those that administrators wrote by hand.
type TupleRecord interface {
	// Lock waits until no other replica changes tuples, and keeps them from it until Release.
	Lock(ctx context.Context) (LockedTupleRecord, error)
	// Load returns the tuples of the stores, and for each whether it is confirmed.
	Load(ctx context.Context, stores []string) (map[string]map[authz.Tuple]bool, error)
	// Unconfirmed counts the tuples of the stores that may or may not be in OpenFGA.
	Unconfirmed(ctx context.Context, stores []string) (int, error)
	// Doubt records that the tuples may or may not be in OpenFGA.
	Doubt(ctx context.Context, store string, tuples []authz.Tuple) error
	// Converted returns the stores for which SetConverted was called.
	Converted(ctx context.Context, stores []string) (map[string]bool, error)
}

// LockedTupleRecord changes the record together with OpenFGA. A tuple is in doubt from before OpenFGA gets it until
// after it has answered. Whoever comes next finds out about every tuple that may exist.
type LockedTupleRecord interface {
	Doubt(ctx context.Context, store string, tuples []authz.Tuple) error
	// Confirm records that OpenFGA has the written tuples and no longer has the deleted ones.
	Confirm(ctx context.Context, store string, written, deleted []authz.Tuple) error
	// SetConverted records that the tuples written by hand have names with an organization (SeparateOrganizationNames).
	SetConverted(ctx context.Context, store string) error
	Release()
}

// pgTupleRecord keeps the record in authz.iam_tuple.
type pgTupleRecord struct{ pool *pgxpool.Pool }

// NewPGTupleRecord returns the record that all replicas share.
func NewPGTupleRecord(pool *pgxpool.Pool) TupleRecord { return pgTupleRecord{pool} }

const tupleRecordLock = "iam_tuple"

func (r pgTupleRecord) Lock(ctx context.Context) (LockedTupleRecord, error) {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, tupleRecordLock); err != nil {
		releaseClosed(conn) // it may have got the lock nevertheless
		return nil, fmt.Errorf("wait for other replicas: %w", err)
	}
	return &lockedPGTupleRecord{conn}, nil
}

func (r pgTupleRecord) Load(ctx context.Context, stores []string) (map[string]map[authz.Tuple]bool, error) {
	rows, err := r.pool.Query(ctx, `SELECT store_id, fga_user, relation, fga_object, confirmed FROM authz.iam_tuple WHERE store_id = ANY($1)`, stores)
	if err != nil {
		return nil, err
	}
	out := map[string]map[authz.Tuple]bool{}
	var store string
	var t authz.Tuple
	var confirmed bool
	_, err = pgx.ForEachRow(rows, []any{&store, &t.User, &t.Relation, &t.Object, &confirmed}, func() error {
		if out[store] == nil {
			out[store] = map[authz.Tuple]bool{}
		}
		out[store][t] = confirmed
		return nil
	})
	return out, err
}

func (r pgTupleRecord) Unconfirmed(ctx context.Context, stores []string) (n int, err error) {
	err = r.pool.QueryRow(ctx, `SELECT count(*) FROM authz.iam_tuple WHERE store_id = ANY($1) AND NOT confirmed`, stores).Scan(&n)
	return n, err
}

func (r pgTupleRecord) Doubt(ctx context.Context, store string, tuples []authz.Tuple) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error { return recordTuples(ctx, tx, store, tuples, false) })
}

func (r pgTupleRecord) Converted(ctx context.Context, stores []string) (map[string]bool, error) {
	rows, err := r.pool.Query(ctx, `SELECT store_id FROM authz.iam_store WHERE store_id = ANY($1)`, stores)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	var store string
	_, err = pgx.ForEachRow(rows, []any{&store}, func() error { out[store] = true; return nil })
	return out, err
}

// lockedPGTupleRecord changes the record on the connection that has the lock. If the connection is lost, another replica
// may have taken over, and nothing more is recorded.
type lockedPGTupleRecord struct{ conn *pgxpool.Conn }

func (r *lockedPGTupleRecord) Doubt(ctx context.Context, store string, tuples []authz.Tuple) error {
	return pgx.BeginFunc(ctx, r.conn, func(tx pgx.Tx) error { return recordTuples(ctx, tx, store, tuples, false) })
}

func (r *lockedPGTupleRecord) Confirm(ctx context.Context, store string, written, deleted []authz.Tuple) error {
	return pgx.BeginFunc(ctx, r.conn, func(tx pgx.Tx) error {
		if err := recordTuples(ctx, tx, store, written, true); err != nil {
			return err
		}
		if len(deleted) == 0 {
			return nil
		}
		b := &pgx.Batch{}
		for _, t := range deleted {
			b.Queue(`DELETE FROM authz.iam_tuple WHERE store_id = $1 AND fga_user = $2 AND relation = $3 AND fga_object = $4`, store, t.User, t.Relation, t.Object)
		}
		return tx.SendBatch(ctx, b).Close()
	})
}

func (r *lockedPGTupleRecord) SetConverted(ctx context.Context, store string) error {
	_, err := r.conn.Exec(ctx, `INSERT INTO authz.iam_store (store_id) VALUES ($1) ON CONFLICT DO NOTHING`, store)
	return err
}

func (r *lockedPGTupleRecord) Release() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := r.conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, tupleRecordLock); err != nil {
		releaseClosed(r.conn)
		return
	}
	r.conn.Release()
}

// releaseClosed closes the connection, so that it does not go back to the pool with the lock.
func releaseClosed(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = conn.Conn().Close(ctx)
	conn.Release()
}

func recordTuples(ctx context.Context, tx pgx.Tx, store string, tuples []authz.Tuple, confirmed bool) error {
	if len(tuples) == 0 {
		return nil
	}
	users, relations, objects := make([]string, len(tuples)), make([]string, len(tuples)), make([]string, len(tuples))
	for i, t := range tuples {
		users[i], relations[i], objects[i] = t.User, t.Relation, t.Object
	}
	_, err := tx.Exec(ctx, `INSERT INTO authz.iam_tuple (store_id, fga_user, relation, fga_object, confirmed)
SELECT $1, t.*, $5 FROM unnest($2::text[], $3::text[], $4::text[]) AS t
ON CONFLICT (store_id, fga_user, relation, fga_object) DO UPDATE SET confirmed = EXCLUDED.confirmed, updated_at = now()`,
		store, users, relations, objects, confirmed)
	return err
}

// memTupleRecord is the record of a service without a database.
type memTupleRecord struct {
	lock      sync.Mutex
	mu        sync.Mutex
	tuples    map[string]map[authz.Tuple]bool
	converted map[string]bool
}

// NewMemTupleRecord returns a record that lives as long as the process, as MemStore does.
func NewMemTupleRecord() TupleRecord {
	return &memTupleRecord{tuples: map[string]map[authz.Tuple]bool{}, converted: map[string]bool{}}
}

func (r *memTupleRecord) Lock(context.Context) (LockedTupleRecord, error) {
	r.lock.Lock()
	return lockedMemTupleRecord{r}, nil
}

func (r *memTupleRecord) Load(_ context.Context, stores []string) (map[string]map[authz.Tuple]bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]map[authz.Tuple]bool{}
	for _, store := range stores {
		out[store] = map[authz.Tuple]bool{}
		for t, confirmed := range r.tuples[store] {
			out[store][t] = confirmed
		}
	}
	return out, nil
}

func (r *memTupleRecord) Unconfirmed(ctx context.Context, stores []string) (n int, err error) {
	recorded, err := r.Load(ctx, stores)
	for _, tuples := range recorded {
		for _, confirmed := range tuples {
			if !confirmed {
				n++
			}
		}
	}
	return n, err
}

func (r *memTupleRecord) Doubt(_ context.Context, store string, tuples []authz.Tuple) error {
	r.set(store, tuples, false)
	return nil
}

func (r *memTupleRecord) set(store string, tuples []authz.Tuple, confirmed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tuples[store] == nil {
		r.tuples[store] = map[authz.Tuple]bool{}
	}
	for _, t := range tuples {
		r.tuples[store][t] = confirmed
	}
}

func (r *memTupleRecord) Converted(context.Context, []string) (map[string]bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.converted), nil
}

type lockedMemTupleRecord struct{ *memTupleRecord }

func (r lockedMemTupleRecord) Confirm(_ context.Context, store string, written, deleted []authz.Tuple) error {
	r.set(store, written, true)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range deleted {
		delete(r.tuples[store], t)
	}
	return nil
}

func (r lockedMemTupleRecord) SetConverted(_ context.Context, store string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.converted[store] = true
	return nil
}

func (r lockedMemTupleRecord) Release() { r.lock.Unlock() }
