//go:build integration

package indexer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
)

// failWhen makes writes to a table fail while cond holds for the new row, until the returned function is called.
func failWhen(t *testing.T, pool *pgxpool.Pool, table, cond string) (stop func()) {
	t.Helper()
	exec(t, pool, `CREATE OR REPLACE FUNCTION public.refuse_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused by the test'; END $$`)
	exec(t, pool, fmt.Sprintf(`CREATE TRIGGER refuse_write BEFORE INSERT OR UPDATE ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION public.refuse_write()`, table, cond))
	stop = func() { exec(t, pool, `DROP FUNCTION IF EXISTS public.refuse_write() CASCADE`) }
	t.Cleanup(stop)
	return stop
}

func setupBatches(t *testing.T) (context.Context, *pgxpool.Pool, func(full bool) (Result, error), *Indexer) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `TRUNCATE edits.outbox, obj_history.object_snapshot, indexer.sync_epoch_pk`)
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number, updated_at)
SELECT 'WO-' || lpad(i::text, 4, '0'), 'first', 'OPEN', 3, 'B-1', $1::timestamptz + i * interval '1 second' FROM generate_series(1, 1000) i`,
		time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	ix.BatchSize, ix.FullBatchSize = 400, 400
	return ctx, pool, func(full bool) (Result, error) { return ix.SyncObjectType(ctx, ont, "WorkOrder", full) }, ix
}

// state describes what the syncs have written: objects, their versions, history, events, and the position in the source.
func state(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT format('%s objects, version %s, %s snapshots, %s events, position %s, last page %s',
  (SELECT count(*) FROM obj.mro__work_order WHERE NOT "_deleted"), (SELECT max("_version") FROM obj.mro__work_order),
  (SELECT count(*) FROM obj_history.object_snapshot), (SELECT count(*) FROM edits.outbox WHERE event_type = 'ObjectEdited'),
  (SELECT cursor_pk FROM indexer.sync_state WHERE source = 'object:WorkOrder'),
  (SELECT full_sync_after_pk FROM indexer.sync_state WHERE source = 'object:WorkOrder'))`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInterruptedBatchIsReadAgainWithoutASecondVersion(t *testing.T) {
	_, pool, sync, _ := setupBatches(t)
	if _, err := sync(true); err != nil {
		t.Fatal(err)
	}
	if got, want := state(t, pool), "1000 objects, version 1, 1000 snapshots, 1000 events, position WO-1000, last page "; got != want {
		t.Fatalf("after the first sync: %s, want %s", got, want)
	}

	// The indexer stops after the objects of the second batch have been written, before it notes the position.
	exec(t, pool, `UPDATE public.work_orders SET summary = 'second', updated_at = updated_at + interval '1 day'`)
	goOn := failWhen(t, pool, "indexer.sync_state", "NEW.cursor_pk = 'WO-0800'")
	res, err := sync(false)
	if err == nil || res.Stats.Updated != 800 {
		t.Fatalf("interrupted sync = %+v, %v; want 800 updated objects and an error", res, err)
	}
	if got, want := state(t, pool), "1000 objects, version 2, 1800 snapshots, 1800 events, position WO-0400, last page "; got != want {
		t.Fatalf("after the interruption: %s, want %s", got, want)
	}

	goOn()
	res, err = sync(false)
	if want := (objstore.SyncStats{Updated: 200, Unchanged: 400}); err != nil || res.Stats != want {
		t.Fatalf("next sync = %+v, %v; want %+v", res, err, want)
	}
	if got, want := state(t, pool), "1000 objects, version 2, 2000 snapshots, 2000 events, position WO-1000, last page "; got != want {
		t.Errorf("in the end: %s, want %s", got, want)
	}
}

func TestInterruptedFullSyncGoesOnWithoutDeletingObjects(t *testing.T) {
	_, pool, sync, _ := setupBatches(t)
	goOn := failWhen(t, pool, "indexer.sync_state", "NEW.full_sync_after_pk = 'WO-0800'")
	if res, err := sync(true); err == nil || res.Stats.Inserted != 800 {
		t.Fatalf("interrupted sync = %+v, %v; want 800 new objects and an error", res, err)
	}
	if got, want := state(t, pool), "800 objects, version 1, 800 snapshots, 800 events, position , last page WO-0400"; got != want {
		t.Fatalf("after the interruption: %s, want %s", got, want)
	}
	goOn()
	res, err := sync(true)
	if want := (objstore.SyncStats{Inserted: 200, Unchanged: 400}); err != nil || res.Stats != want {
		t.Fatalf("next sync = %+v, %v; want %+v", res, err, want)
	}
	if got, want := state(t, pool), "1000 objects, version 1, 1000 snapshots, 1000 events, position WO-1000, last page "; got != want {
		t.Errorf("in the end: %s, want %s", got, want)
	}
}

// One transaction of a batch fails: what the others wrote stays, and the position does not move past the row that failed.
func TestFailedPartOfABatchKeepsThePosition(t *testing.T) {
	_, pool, sync, _ := setupBatches(t)
	goOn := failWhen(t, pool, "obj.mro__work_order", `NEW."_pk" = 'WO-0123'`)
	res, err := sync(true)
	if err == nil || !strings.Contains(err.Error(), "WorkOrder/WO-0123") {
		t.Fatalf("sync = %+v, %v; want an error about WO-0123", res, err)
	}
	if got := state(t, pool); !strings.HasSuffix(got, "position , last page ") {
		t.Errorf("after the failure: %s, want no position", got)
	}
	goOn()
	if _, err := sync(true); err != nil {
		t.Fatal(err)
	}
	if got, want := state(t, pool), "1000 objects, version 1, 1000 snapshots, 1000 events, position WO-1000, last page "; got != want {
		t.Errorf("in the end: %s, want %s", got, want)
	}
}

func TestSingleWriterCommitsABatchWithItsPosition(t *testing.T) {
	_, pool, sync, ix := setupBatches(t)
	ix.WriteConcurrency = 1
	failWhen(t, pool, "indexer.sync_state", "NEW.full_sync_after_pk = 'WO-0800'")
	if res, err := sync(true); err == nil || res.Stats.Inserted != 400 {
		t.Fatalf("interrupted sync = %+v, %v; want 400 new objects and an error", res, err)
	}
	if got, want := state(t, pool), "400 objects, version 1, 400 snapshots, 400 events, position , last page WO-0400"; got != want {
		t.Errorf("after the interruption: %s, want %s", got, want)
	}
}
