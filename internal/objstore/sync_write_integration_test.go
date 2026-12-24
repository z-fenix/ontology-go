//go:build integration

package objstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// roundTrips counts the requests to the database.
type roundTrips struct {
	pgx.Tx
	n int
}

func (c *roundTrips) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.n++
	return c.Tx.Exec(ctx, sql, args...)
}

func (c *roundTrips) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.n++
	return c.Tx.Query(ctx, sql, args...)
}

func (c *roundTrips) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.n++
	return c.Tx.QueryRow(ctx, sql, args...)
}

func (c *roundTrips) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	c.n++
	return c.Tx.SendBatch(ctx, b)
}

func setupSync(t *testing.T) (context.Context, *pgxpool.Pool, func(rows []SourceRow) (SyncStats, int, error)) {
	t.Helper()
	ctx, pool, ont, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE edits.outbox, obj_history.object_snapshot`); err != nil {
		t.Fatal(err)
	}
	return ctx, pool, func(rows []SourceRow) (st SyncStats, trips int, err error) {
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			db := &roundTrips{Tx: tx}
			st, err = store.UpsertFromSourceWith(ctx, db, ont, "WorkOrder", rows, SyncOptions{EmitOutbox: true})
			trips = db.n
			return err
		})
		return st, trips, err
	}
}

func sourceWO(pk, summary string) SourceRow {
	return SourceRow{PK: pk, TS: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Props: map[string]any{
		"workOrderId": pk, "summary": summary, "status": "OPEN", "priority": 2, "tailNumber": "B-1234",
	}}
}

func texts(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sql string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSyncWritesManyObjectsPerRoundTrip(t *testing.T) {
	_, _, sync := setupSync(t)
	batch := func(n int, summary string) (rows []SourceRow) {
		for i := range n {
			rows = append(rows, sourceWO(fmt.Sprintf("WO-%d-%04d", n, i), summary))
		}
		return rows
	}
	trips := map[int][]int{}
	for _, n := range []int{10, syncChunk} {
		for _, step := range []struct {
			summary string
			want    SyncStats
		}{{"new", SyncStats{Inserted: n}}, {"changed", SyncStats{Updated: n}}, {"changed", SyncStats{Unchanged: n}}} {
			st, count, err := sync(batch(n, step.summary))
			if err != nil || st != step.want {
				t.Fatalf("%d objects: %+v, %v; want %+v", n, st, err, step.want)
			}
			trips[n] = append(trips[n], count)
		}
	}
	if !slices.Equal(trips[10], trips[syncChunk]) {
		t.Errorf("creating, changing and keeping objects took %v requests for 10 objects and %v for %d", trips[10], trips[syncChunk], syncChunk)
	}
}

// Objects are recorded in the order of the source rows, also when a sync creates some, changes others and spans
// several chunks.
func TestSyncRecordsChangesInSourceOrder(t *testing.T) {
	ctx, pool, sync := setupSync(t)
	var known, all []SourceRow
	var want []string
	for i := range 2*syncChunk + 10 {
		pk := fmt.Sprintf("WO-%05d", (i*7919)%100003)
		all = append(all, sourceWO(pk, "second"))
		op := "CREATE"
		if i%3 == 0 {
			known = append(known, sourceWO(pk, "first"))
			op = "MODIFY"
		}
		want = append(want, op+" "+pk)
	}
	if _, _, err := sync(known); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE edits.outbox`); err != nil {
		t.Fatal(err)
	}
	if st, _, err := sync(all); err != nil || st.Updated != len(known) || st.Inserted != len(all)-len(known) {
		t.Fatalf("sync = %+v, %v", st, err)
	}
	if got := texts(ctx, t, pool, `SELECT payload->>'op' || ' ' || aggregate_id FROM edits.outbox ORDER BY id`); !slices.Equal(got, want) {
		t.Errorf("events are not in the order of the source: %d events, first %v, want %v", len(got), got[:min(3, len(got))], want[:3])
	}
	versions := texts(ctx, t, pool, `SELECT version || ':' || count(*) FROM obj_history.object_snapshot GROUP BY version ORDER BY version`)
	if w := []string{fmt.Sprintf("1:%d", len(all)), fmt.Sprintf("2:%d", len(known))}; !slices.Equal(versions, w) {
		t.Errorf("history versions = %v, want %v", versions, w)
	}
}

func TestSyncAppliesRepeatedRowsOneAfterTheOther(t *testing.T) {
	ctx, pool, sync := setupSync(t)
	st, _, err := sync([]SourceRow{sourceWO("WO-1", "a"), sourceWO("WO-2", "x"), sourceWO("WO-1", "b"), sourceWO("WO-1", "b"), sourceWO("WO-1", "c")})
	if want := (SyncStats{Inserted: 2, Updated: 2, Unchanged: 1}); err != nil || st != want {
		t.Fatalf("sync = %+v, %v; want %+v", st, err, want)
	}
	got := texts(ctx, t, pool, `SELECT version || ' ' || COALESCE(before_props->>'summary', '-') || '>' || (after_props->>'summary')
FROM obj_history.object_snapshot WHERE pk = 'WO-1' ORDER BY id`)
	if want := []string{"1 ->a", "2 a>b", "3 b>c"}; !slices.Equal(got, want) {
		t.Errorf("history = %v, want %v", got, want)
	}
}

func TestSyncErrorNamesTheObject(t *testing.T) {
	ctx, pool, sync := setupSync(t)
	rows := []SourceRow{sourceWO("WO-1", "a"), sourceWO("WO-2", "a"), sourceWO("WO-3", "a")}
	rows[1].Props["estimatedCost"] = "123456789012345678.00" // more digits than the column holds
	_, _, err := sync(rows)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "22003" || !strings.Contains(err.Error(), "WorkOrder/WO-2") {
		t.Fatalf("error = %v, want one about WorkOrder/WO-2", err)
	}
	if left := texts(ctx, t, pool, `SELECT "_pk" FROM obj.mro__work_order`); len(left) > 0 {
		t.Errorf("a failed sync left %v", left)
	}
}

func TestSyncRecordsLinkHistoryPerRoundTrip(t *testing.T) {
	ctx, pool, ont, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE obj_history.link_snapshot`); err != nil {
		t.Fatal(err)
	}
	trips := map[int][]int{}
	for _, n := range []int{10, syncChunk} {
		links := make([]LinkRow, n)
		for i := range links {
			links[i] = LinkRow{From: "B-1", To: fmt.Sprintf("P-%d-%04d", n, i)}
		}
		for _, rows := range [][]LinkRow{links, nil} { // all of them appear, then all of them disappear
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				db := &roundTrips{Tx: tx}
				st, err := store.SyncLinksWithOntology(ctx, db, ont.APIName, ont.LinkTypes["aircraftParts"], rows, true)
				if want := (SyncStats{Inserted: len(rows), Deleted: n - len(rows)}); err == nil && st != want {
					t.Errorf("%d links: %+v, want %+v", n, st, want)
				}
				trips[n] = append(trips[n], db.n)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Equal(trips[10], trips[syncChunk]) {
		t.Errorf("adding and removing links took %v requests for 10 links and %v for %d", trips[10], trips[syncChunk], syncChunk)
	}
	got := texts(ctx, t, pool, `SELECT op || ':' || count(*) FROM obj_history.link_snapshot GROUP BY op ORDER BY op`)
	if want := []string{fmt.Sprintf("REMOVE:%d", 10+syncChunk), fmt.Sprintf("SYNC:%d", 10+syncChunk)}; !slices.Equal(got, want) {
		t.Errorf("link history = %v, want %v", got, want)
	}
}
