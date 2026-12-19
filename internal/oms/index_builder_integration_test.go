//go:build integration

package oms

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

const priorityIndex = `  indexes:
    - fields: [{ field: priority, direction: desc }]
`

func withPriority(indexes string) []SourceFile {
	return files(strings.Replace(woYAML("    priority: { type: integer }\n    note: { type: string }\n"), "  datasource:", indexes+"  datasource:", 1))
}

func indexSetup(t *testing.T) (context.Context, *pgxpool.Pool, *Service, *Store, *IndexBuilder) {
	t.Helper()
	ctx, pool, svc, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE oms.object_index`); err != nil {
		t.Fatal(err)
	}
	b := NewIndexBuilder(pool)
	svc.SetIndexBuilder(b)
	return ctx, pool, svc, store, b
}

func publish(t *testing.T, ctx context.Context, svc *Service, commit string, src []SourceFile) *PublishResult {
	t.Helper()
	res, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: commit, Actor: "u", Files: src})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	return res
}

// statuses returns the declared indexes of the active version, and fails unless there are n.
func statuses(t *testing.T, ctx context.Context, store *Store, n int) []IndexStatus {
	t.Helper()
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	list, err := store.ListIndexes(ctx, ont)
	if err != nil || len(list) != n {
		t.Fatalf("indexes = %+v, %v; want %d", list, err, n)
	}
	return list
}

// physical returns the declared-index names in the database, and whether each is complete.
func physical(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT c.relname, i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
WHERE c.relnamespace = 'obj'::regnamespace AND c.relname LIKE 'qx%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		var valid bool
		if err := rows.Scan(&name, &valid); err != nil {
			t.Fatal(err)
		}
		out[name] = valid
	}
	return out
}

func reconcile(t *testing.T, ctx context.Context, b *IndexBuilder) {
	t.Helper()
	if _, err := b.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("timed out waiting until %s", what)
}

func TestIntegrationDeclaredIndexLifecycle(t *testing.T) {
	ctx, pool, svc, store, b := indexSetup(t)
	publish(t, ctx, svc, "c1", withPriority(priorityIndex))
	// The publish leaves the index to the builder, and wakes it.
	st := statuses(t, ctx, store, 1)[0]
	if st.Status != IndexPending || st.ObjectType != "WorkOrder" || len(physical(t, ctx, pool)) != 0 || len(b.wake) != 1 {
		t.Fatalf("after the publish: %+v, %v", st, physical(t, ctx, pool))
	}
	reconcile(t, ctx, b)
	ready := statuses(t, ctx, store, 1)[0]
	if ready.Status != IndexReady || ready.Attempts != 1 || ready.FinishedAt == nil || !physical(t, ctx, pool)[ready.Name] {
		t.Fatalf("after the build: %+v, %v", ready, physical(t, ctx, pool))
	}

	// Another definition replaces it.
	publish(t, ctx, svc, "c2", withPriority(strings.Replace(priorityIndex, "field: priority", "field: status }, { field: priority", 1)))
	reconcile(t, ctx, b)
	next := statuses(t, ctx, store, 1)[0]
	if got := physical(t, ctx, pool); next.Status != IndexReady || next.Name == ready.Name || len(got) != 1 || !got[next.Name] {
		t.Fatalf("after the change: %+v, %v", next, got)
	}

	// Going back to the first version brings its index back; declaring none removes it.
	if err := svc.ActivateVersion(ctx, "mro", 1); err != nil {
		t.Fatal(err)
	}
	reconcile(t, ctx, b)
	if got := physical(t, ctx, pool); len(got) != 1 || !got[ready.Name] {
		t.Fatalf("after the rollback: %v", got)
	}
	publish(t, ctx, svc, "c3", withPriority(""))
	reconcile(t, ctx, b)
	statuses(t, ctx, store, 0)
	if got := physical(t, ctx, pool); len(got) != 0 {
		t.Fatalf("after the removal: %v", got)
	}
}

func TestIntegrationIndexesOfAllOrganizations(t *testing.T) {
	ctx, pool, svc, _, b := indexSetup(t)
	if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ('acme', 'acme', 'Acme') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = 'acme'`) })
	publish(t, ctx, svc, "c1", withPriority(priorityIndex))
	publish(t, tenant.WithOrg(ctx, "acme"), svc, "c1", withPriority("  indexes: [{ fields: [{ field: status }] }]\n"))
	reconcile(t, ctx, b)
	if got := physical(t, ctx, pool); len(got) != 2 {
		t.Fatalf("both organizations use the table, but it has %v", got)
	}
	publish(t, ctx, svc, "c2", withPriority(""))
	reconcile(t, ctx, b)
	if got := physical(t, ctx, pool); len(got) != 1 {
		t.Fatalf("the index of the other organization is gone: %v", got)
	}
}

func TestIntegrationFailedIndexIsRebuilt(t *testing.T) {
	ctx, pool, svc, store, b := indexSetup(t)
	publish(t, ctx, svc, "c1", withPriority(""))
	// Random, so that it does not compress below the limit of an index entry.
	if _, err := pool.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "id", "note")
SELECT 'W1', 'r1', 'W1', string_agg(md5(random()::text), '') FROM generate_series(1, 300)`); err != nil {
		t.Fatal(err)
	}
	publish(t, ctx, svc, "c2", withPriority("  indexes: [{ fields: [{ field: note }] }]\n"))
	reconcile(t, ctx, b)
	st := statuses(t, ctx, store, 1)[0]
	if st.Status != IndexFailed || st.Error == nil || !strings.Contains(*st.Error, "index row") || st.NextAttemptAt == nil || st.Attempts != 1 {
		t.Fatalf("after the failure: %+v", st)
	}
	if wait := time.Until(*st.NextAttemptAt); wait < 20*time.Second || wait > 31*time.Second {
		t.Errorf("next attempt in %s, want 30s", wait)
	}
	if got := physical(t, ctx, pool); len(got) != 0 {
		t.Errorf("the incomplete index is still there: %v", got)
	}
	if _, err := pool.Exec(ctx, `UPDATE obj.mro__work_order SET "note" = 'short'`); err != nil {
		t.Fatal(err)
	}
	reconcile(t, ctx, b) // not due yet
	if st := statuses(t, ctx, store, 1)[0]; st.Status != IndexFailed {
		t.Fatalf("tried again too early: %+v", st)
	}
	if st, err := svc.RetryIndex(ctx, "mro", st.Name); err != nil || st.Status != IndexPending || st.Error != nil {
		t.Fatalf("retry: %+v, %v", st, err)
	}
	reconcile(t, ctx, b)
	if st := statuses(t, ctx, store, 1)[0]; st.Status != IndexReady || st.Attempts != 2 || !physical(t, ctx, pool)[st.Name] {
		t.Fatalf("after the retry: %+v", st)
	}
	if _, err := svc.RetryIndex(ctx, "mro", "ix_other"); errCode(err) != "NOT_FOUND" {
		t.Errorf("retry of an unknown index: %v", err)
	}
}

// An open transaction keeps CREATE INDEX CONCURRENTLY waiting, which gives the tests time to look at a running build.
func TestIntegrationIndexBuildGivesWayToPublish(t *testing.T) {
	ctx, pool, svc, store, b := indexSetup(t)
	publish(t, ctx, svc, "c1", withPriority(""))
	publish(t, ctx, svc, "c2", withPriority(priorityIndex))
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx) //nolint:errcheck
	if _, err := writer.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "id") VALUES ('W1', 'r1', 'W1')`); err != nil {
		t.Fatal(err)
	}
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { b.Run(run); close(done) }()
	defer func() { stop(); <-done }()
	eventually(t, "the build waits for the writer", func() bool {
		st := statuses(t, ctx, store, 1)[0]
		return st.Status == IndexBuilding && st.Progress != nil && strings.HasPrefix(st.Progress.Phase, "waiting for writers")
	})

	// Writes go on during the build.
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := pool.Exec(wctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "id") VALUES ('W2', 'r2', 'W2')`); err != nil {
		t.Fatalf("write during the build: %v", err)
	}

	// The writer ends as soon as the publish waits for the table as well, so that only the build can be in its way.
	published := make(chan error, 1)
	go func() {
		src := files(strings.Replace(woYAML("    priority: { type: integer }\n    note: { type: string }\n    extra: { type: string }\n"), "  datasource:", priorityIndex+"  datasource:", 1))
		_, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c3", Actor: "u", Files: src})
		published <- err
	}()
	eventually(t, "the build gave way", func() bool { return statuses(t, ctx, store, 1)[0].Status == IndexPending })
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-published; err != nil {
		t.Fatalf("publish during the build: %v", err)
	}
	eventually(t, "the index is ready", func() bool { return statuses(t, ctx, store, 1)[0].Status == IndexReady })
	if st := statuses(t, ctx, store, 1)[0]; st.Attempts != 1 || !physical(t, ctx, pool)[st.Name] {
		t.Errorf("after the publish: %+v", st)
	}
}

func TestIntegrationInterruptedIndexBuildIsRepeated(t *testing.T) {
	ctx, pool, svc, store, b := indexSetup(t)
	publish(t, ctx, svc, "c1", withPriority(""))
	publish(t, ctx, svc, "c2", withPriority(priorityIndex))
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx) //nolint:errcheck
	if _, err := writer.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "id") VALUES ('W1', 'r1', 'W1')`); err != nil {
		t.Fatal(err)
	}
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { b.Run(run); close(done) }()
	eventually(t, "the build is running", func() bool { return statuses(t, ctx, store, 1)[0].Progress != nil })

	// Only one replica builds.
	if _, err := NewIndexBuilder(pool).Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if st := statuses(t, ctx, store, 1)[0]; st.Status != IndexBuilding || st.Attempts != 1 {
		t.Errorf("a second builder interfered: %+v", st)
	}
	stop()
	<-done
	eventually(t, "PostgreSQL has ended the build", func() bool {
		var running bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE query LIKE 'CREATE INDEX CONCURRENTLY%' AND state = 'active')`).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return !running
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	name := statuses(t, ctx, store, 1)[0].Name
	if valid, exists := physical(t, ctx, pool)[name]; !exists || valid {
		t.Fatalf("the stopped build should leave an incomplete index: %v", physical(t, ctx, pool))
	}
	eventually(t, "another replica has repeated the build", func() bool {
		reconcile(t, ctx, NewIndexBuilder(pool))
		return physical(t, ctx, pool)[name]
	})
	if st := statuses(t, ctx, store, 1)[0]; st.Status != IndexReady {
		t.Errorf("status = %+v", st)
	}

	// Somebody dropped it by hand.
	if _, err := pool.Exec(ctx, `DROP INDEX obj."`+name+`"`); err != nil {
		t.Fatal(err)
	}
	reconcile(t, ctx, b)
	if !physical(t, ctx, pool)[name] {
		t.Error("the dropped index did not come back")
	}
}

// A process that is killed, or cut off, says no goodbye to PostgreSQL. The build must not go on without it: nobody
// would make it give way to a publish.
func TestIntegrationBuildEndsWithItsProcess(t *testing.T) {
	ctx, pool, svc, store, _ := indexSetup(t)
	publish(t, ctx, svc, "c1", withPriority(""))
	publish(t, ctx, svc, "c2", withPriority(priorityIndex))
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx) //nolint:errcheck
	if _, err := writer.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "id") VALUES ('W1', 'r1', 'W1')`); err != nil {
		t.Fatal(err)
	}

	cfg := pool.Config()
	var mu sync.Mutex
	var conns []net.Conn
	dead := false
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if dead {
			return nil, errors.New("the process is gone")
		}
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		conns = append(conns, c)
		return c, err
	}
	killed, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer killed.Close()
	done := make(chan error, 1)
	go func() { _, err := NewIndexBuilder(killed).Reconcile(ctx); done <- err }()
	eventually(t, "the build is running", func() bool { return statuses(t, ctx, store, 1)[0].Progress != nil })
	mu.Lock()
	dead = true
	for _, c := range conns {
		c.Close()
	}
	mu.Unlock()
	if err := <-done; err == nil {
		t.Error("the builder went on without its session")
	}
	eventually(t, "PostgreSQL has ended the build", func() bool {
		var running bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE query LIKE 'CREATE INDEX CONCURRENTLY%' AND state = 'active')`).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return !running
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "another replica has repeated the build", func() bool {
		reconcile(t, ctx, NewIndexBuilder(pool))
		return statuses(t, ctx, store, 1)[0].Status == IndexReady
	})
}

// With the session gone the lock is gone, too: the builder must not go on to the next index and mark it as failed.
func TestIntegrationLostSessionEndsTheRound(t *testing.T) {
	ctx, pool, svc, store, b := indexSetup(t)
	publish(t, ctx, svc, "c1", withPriority(""))
	publish(t, ctx, svc, "c2", withPriority(priorityIndex+"    - fields: [{ field: priority }]\n"))
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx) //nolint:errcheck
	if _, err := writer.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "id") VALUES ('W1', 'r1', 'W1')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := b.Reconcile(ctx); done <- err }()
	count := func(status string) (n int) {
		for _, st := range statuses(t, ctx, store, 2) {
			if st.Status == status {
				n++
			}
		}
		return n
	}
	eventually(t, "a build is running", func() bool { return count(IndexBuilding) == 1 })
	eventually(t, "its session has ended", func() bool {
		var ended bool
		if err := pool.QueryRow(ctx, `SELECT coalesce(bool_or(pg_terminate_backend(pid)), false) FROM pg_stat_activity
WHERE query LIKE 'CREATE INDEX CONCURRENTLY%' AND state = 'active'`).Scan(&ended); err != nil {
			t.Fatal(err)
		}
		return ended
	})
	if err := <-done; err == nil {
		t.Error("the builder went on without its session")
	}
	if count(IndexFailed) != 1 || count(IndexPending) != 1 {
		t.Errorf("statuses = %+v", statuses(t, ctx, store, 2))
	}
}
