//go:build integration

package lease

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

const testTTL = 1500 * time.Millisecond

// replicas returns a pool with a login that row-level security applies to, and a function that makes replicas.
func replicas(t *testing.T) (*pgxpool.Pool, func(name string) *Leases) {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	admin, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(context.Background(), `TRUNCATE ops.work_lease`); err != nil {
		t.Fatal(err)
	}
	pool := tenanttest.ServicePool(t, admin, "lease_test", "ops")
	return pool, func(name string) *Leases {
		return &Leases{DB: pool, Worker: "test", Holder: name, TTL: testTTL}
	}
}

// worker runs a replica until stop is called. started receives the context of every turn it gets.
func worker(t *testing.T, ctx context.Context, l *Leases) (started chan context.Context, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	started, done := make(chan context.Context, 10), make(chan struct{})
	go func() {
		defer close(done)
		l.Run(ctx, "mro", func(ctx context.Context) {
			started <- ctx
			select {
			case <-ctx.Done():
			case <-Requested(ctx):
			}
		})
	}()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return started, stop
}

func turn(t *testing.T, started chan context.Context, within time.Duration) context.Context {
	t.Helper()
	select {
	case ctx := <-started:
		return ctx
	case <-time.After(within):
		t.Fatalf("no turn within %s", within)
		return nil
	}
}

func noTurn(t *testing.T, started chan context.Context, during time.Duration) {
	t.Helper()
	select {
	case <-started:
		t.Fatal("two replicas work at the same time")
	case <-time.After(during):
	}
}

func TestIntegrationReplicaTakesOverWhenTheOtherStops(t *testing.T) {
	_, replica := replicas(t)
	first, stopFirst := worker(t, t.Context(), replica("a"))
	turn(t, first, testTTL)
	second, _ := worker(t, t.Context(), replica("b"))
	noTurn(t, second, 2*testTTL) // the lease is renewed
	stopFirst()
	turn(t, second, testTTL/2) // sooner than the lease would have run out
}

func TestIntegrationLeasesOfOrganizationsAndOntologiesAreSeparate(t *testing.T) {
	_, replica := replicas(t)
	home, _ := worker(t, t.Context(), replica("a"))
	turn(t, home, testTTL)
	acme, _ := worker(t, tenant.WithOrg(t.Context(), "acme"), replica("b"))
	turn(t, acme, testTTL)
	if token, _, err := replica("b").acquire(t.Context(), "supply_chain", false); err != nil || token != 1 {
		t.Errorf("lease of another ontology = %d %v", token, err)
	}
}

// A replica that is paused does not know that it has been replaced. It must not write any more.
func TestIntegrationReplacedReplicaCannotWrite(t *testing.T) {
	pool, replica := replicas(t)
	paused := replica("a")
	token, _, err := paused.acquire(t.Context(), "mro", false)
	if err != nil || token != 1 {
		t.Fatalf("token = %d %v", token, err)
	}
	var lost atomic.Bool
	ctx := context.WithValue(t.Context(), heldKey{}, &held{org: "default", worker: "test", ontology: "mro", token: token, lose: func() { lost.Store(true) }})
	guarded := func() error { return InTx(ctx, pool, func(pgx.Tx) error { return nil }) }
	if err := guarded(); err != nil {
		t.Fatalf("the holder is refused: %v", err)
	}
	next, _ := worker(t, t.Context(), replica("b"))
	noTurn(t, next, testTTL/2)
	turn(t, next, 2*testTTL)
	if err := guarded(); !errors.Is(err, ErrLost) || !lost.Load() {
		t.Errorf("the replaced replica may still write: %v", err)
	}
}

// What a replica has begun to write ends before the next one starts, and does not keep it from renewing its lease.
func TestIntegrationOpenTransactionHoldsBackTheNextReplica(t *testing.T) {
	pool, replica := replicas(t)
	first, stopFirst := worker(t, t.Context(), replica("a"))
	ctx := turn(t, first, testTTL)
	tx, err := pool.Begin(context.WithoutCancel(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := Guard(ctx, tx); err != nil {
		t.Fatal(err)
	}
	second, _ := worker(t, t.Context(), replica("b"))
	noTurn(t, second, 2*testTTL)
	if ctx.Err() != nil {
		t.Fatal("the lease was not renewed while a transaction was open")
	}
	stopFirst()
	noTurn(t, second, testTTL)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	turn(t, second, testTTL)
}

// The work ends when the lease cannot be renewed, before another replica may start.
func TestIntegrationWorkEndsWithTheLease(t *testing.T) {
	pool, replica := replicas(t)
	alone := replica("a")
	alone.DB = samePool(t, pool)
	started, _ := worker(t, t.Context(), alone)
	ctx := turn(t, started, testTTL)
	begin := time.Now()
	alone.DB.Close()
	select {
	case <-ctx.Done():
	case <-time.After(2 * testTTL):
		t.Fatal("the work goes on without a lease")
	}
	if took := time.Since(begin); !errors.Is(context.Cause(ctx), ErrLost) || took > testTTL+testTTL/3 {
		t.Errorf("ended after %s: %v", took, context.Cause(ctx))
	}
}

func samePool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A single run gets its turn although a replica works all the time, and the replica goes on afterwards.
func TestIntegrationSingleRunGetsItsTurn(t *testing.T) {
	pool, replica := replicas(t)
	started, _ := worker(t, t.Context(), replica("a"))
	turn(t, started, testTTL)
	ran := false
	if err := replica("once").Once(t.Context(), "mro", func(ctx context.Context) error {
		ran = true
		noTurn(t, started, testTTL)
		return InTx(ctx, pool, func(pgx.Tx) error { return nil })
	}); err != nil || !ran {
		t.Fatalf("ran = %v, err = %v", ran, err)
	}
	turn(t, started, testTTL)

	boom := errors.New("boom")
	if err := replica("once").Once(t.Context(), "supply_chain", func(context.Context) error { return boom }); err != boom {
		t.Errorf("error of the run = %v", err)
	}
}
