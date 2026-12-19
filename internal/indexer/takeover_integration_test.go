//go:build integration

package indexer

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/lease"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// pausingSource stops after it has read changes, like a process that gets no processor time, until it may go on.
type pausingSource struct {
	PostgresSource
	read chan struct{}
	goOn chan struct{}
}

func (s *pausingSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.PostgresSource.ReadChanges(ctx, p, afterTS, afterPK, limit)
	s.read <- struct{}{}
	<-s.goOn
	return rows, err
}

// A replica reads a change of the source and is paused. Meanwhile another one takes over and gets a later change.
// When the first goes on, it must not bring the old value back, nor announce it, nor move the position back.
func TestIntegrationPausedReplicaDoesNotBringOldValuesBack(t *testing.T) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `TRUNCATE ops.work_lease, edits.outbox`)
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number, updated_at) VALUES ('WO-1', 'first', 'OPEN', 3, 'B-1', $1)`, base)
	if _, err := ix.SyncObjectType(ctx, ont, "WorkOrder", false); err != nil {
		t.Fatal(err)
	}
	change := func(summary string, after time.Duration) {
		exec(t, pool, `UPDATE public.work_orders SET summary = $1, updated_at = $2 WHERE work_order_id = 'WO-1'`, summary, base.Add(after))
	}
	replica := func(name string, work func(context.Context)) (stop func()) {
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			(&lease.Leases{DB: pool, Worker: "indexer", Holder: name, TTL: time.Second}).Run(rctx, "mro", work)
		}()
		stop = func() { cancel(); <-done }
		t.Cleanup(stop)
		return stop
	}

	change("second", time.Minute)
	source := &pausingSource{PostgresSource: PostgresSource{Q: pool}, read: make(chan struct{}, 1), goOn: make(chan struct{})}
	paused := &Indexer{DB: pool, Store: objstore.New(pool), RowSources: map[string]RowSource{"mro_db": source}}
	result := make(chan error, 1)
	replica("paused", func(ctx context.Context) {
		_, err := paused.SyncObjectType(ctx, ont, "WorkOrder", false)
		result <- err
		<-ctx.Done()
	})
	<-source.read
	// What its process would do if it were running: its lease is not renewed any more.
	exec(t, pool, `UPDATE ops.work_lease SET holder = 'next', token = token + 1, expires_at = now()`)

	change("third", 2*time.Minute)
	synced := make(chan error, 1)
	replica("next", func(ctx context.Context) {
		_, err := ix.SyncObjectType(ctx, ont, "WorkOrder", false)
		synced <- err
		<-ctx.Done()
	})
	if err := <-synced; err != nil {
		t.Fatal(err)
	}
	close(source.goOn)
	if err := <-result; !errors.Is(err, lease.ErrLost) && !errors.Is(err, context.Canceled) {
		t.Errorf("the replaced replica went on: %v", err)
	}

	if o := get(t, ix, ont, "WorkOrder", "WO-1"); o.Props["summary"] != "third" || o.Version != 2 {
		t.Errorf("summary = %v in version %d", o.Props["summary"], o.Version)
	}
	var position time.Time
	var failure *string
	if err := pool.QueryRow(ctx, `SELECT cursor_ts, last_error FROM indexer.sync_state WHERE source = 'object:WorkOrder'`).Scan(&position, &failure); err != nil ||
		!position.Equal(base.Add(2*time.Minute)) || failure != nil {
		t.Errorf("position = %s, failure = %v, err = %v", position, failure, err)
	}
	rows, err := pool.Query(ctx, `SELECT payload->>'op' FROM edits.outbox WHERE aggregate = 'WorkOrder' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for rows.Next() {
		var op string
		if err := rows.Scan(&op); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
	}
	if !slices.Equal(ops, []string{"CREATE", "MODIFY"}) {
		t.Errorf("announced %v", ops)
	}
}

// Somebody who asks for a turn does not have to wait for the next round.
func TestIntegrationRunEndsWhenSomebodyWaits(t *testing.T) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `TRUNCATE ops.work_lease`)
	rctx, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		(&lease.Leases{DB: pool, Worker: "indexer", Holder: "a", TTL: time.Second}).Run(rctx, "mro", func(ctx context.Context) {
			ix.Run(ctx, time.Hour, func(context.Context) (*spec.CompiledOntology, error) { return ont, nil })
		})
	}()
	t.Cleanup(func() { stop(); <-ended })
	eventuallyTrue(t, func() (ok bool) {
		_ = pool.QueryRow(ctx, `SELECT count(*) > 0 FROM indexer.sync_state WHERE source = 'object:WorkOrder' AND last_full_sync IS NOT NULL`).Scan(&ok)
		return ok
	})
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := (&lease.Leases{DB: pool, Worker: "indexer", Holder: "once", TTL: time.Second}).Once(wctx, "mro", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func eventuallyTrue(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}
