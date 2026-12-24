//go:build integration

package indexer

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// planRecorder collects the plans that PostgreSQL reports for the statements of a pool.
type planRecorder struct {
	mu    sync.Mutex
	plans []string
}

func (r *planRecorder) of(table string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, p := range r.plans {
		if strings.Contains(p, table) {
			out = append(out, p)
		}
	}
	return out
}

// explainedPool returns a pool whose sessions send the plan of every statement that they run to the recorder.
func explainedPool(t *testing.T) (*pgxpool.Pool, *planRecorder) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("ONTO_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	rec := &planRecorder{}
	cfg.ConnConfig.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if strings.Contains(n.Message, "plan:") {
			rec.plans = append(rec.plans, n.Message)
		}
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `LOAD 'auto_explain'; SET auto_explain.log_level = 'notice'; SET auto_explain.log_min_duration = 0`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, rec
}

// The first full sync of a type can end before PostgreSQL has gathered any statistics on the new tables. The planner
// then expects one row where there are millions, and a nested loop over them takes time that grows with their square.
func TestFirstFullSyncReconcilesWithoutNestedLoop(t *testing.T) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `TRUNCATE indexer.sync_epoch_pk`)
	exec(t, pool, `ALTER TABLE obj.mro__work_order SET (autovacuum_enabled = false)`)
	exec(t, pool, `ALTER TABLE indexer.sync_epoch_pk SET (autovacuum_enabled = false)`)
	t.Cleanup(func() { exec(t, pool, `ALTER TABLE indexer.sync_epoch_pk RESET (autovacuum_enabled)`) })
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, summary) SELECT 'WO-' || i, 'inspection' FROM generate_series(1, 5000) i`)

	explained, rec := explainedPool(t)
	ix.DB, ix.FullBatchSize = explained, 5000
	res, err := ix.SyncObjectType(ctx, ont, "WorkOrder", false)
	if err != nil || res.Stats.Inserted != 5000 {
		t.Fatalf("first sync = %+v, %v", res, err)
	}
	var reconciled int
	for _, p := range rec.of("mro__work_order") {
		if !strings.Contains(p, "sync_epoch_pk") {
			continue
		}
		reconciled++
		if strings.Contains(p, "Nested Loop") {
			t.Errorf("the reconciliation must not compare every object with every key, plan:\n%s", p)
		}
	}
	if reconciled == 0 {
		t.Fatal("no plan of the reconciliation was recorded")
	}
}
