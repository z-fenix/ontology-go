// Package lease lets the replicas of a background service take over from each other: for every ontology of every
// organization one replica works, and the others wait until it stops or is gone.
//
// A replica can lose its lease without noticing, because it was paused or cut off from the database. So every
// transaction that writes calls Guard, which refuses a replica that has been replaced.
package lease

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// DefaultTTL is how long a replica that is gone without a word keeps its leases.
const DefaultTTL = 30 * time.Second

// minTTL leaves a few attempts at renewing a lease before it runs out.
const minTTL = time.Second

// ErrLost means that another replica has taken over.
var ErrLost = errors.New("another replica has taken over this work")

// Leases are those of one replica of a service.
type Leases struct {
	// DB should not be the pool that the work uses: the work could keep every connection busy, and the lease could
	// not be renewed.
	DB     *pgxpool.Pool
	Worker string // the service
	Holder string // the replica
	TTL    time.Duration
}

// New returns the leases of this process. A ttl of 0 means DefaultTTL.
func New(db *pgxpool.Pool, worker string, ttl time.Duration) *Leases {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	host, _ := os.Hostname()
	return &Leases{DB: db, Worker: worker, Holder: host + "/" + uuid.NewString()[:8], TTL: max(ttl, minTTL)}
}

type held struct {
	org, worker, ontology string
	token                 int64
	requested             chan struct{}
	lose                  func()
}

type heldKey struct{}

// Guard makes sure that the replica still holds the lease of ctx, and that no other one gets it before tx ends.
// Without a lease in ctx there is nothing to check.
func Guard(ctx context.Context, tx pgx.Tx) error {
	h, ok := ctx.Value(heldKey{}).(*held)
	if !ok {
		return nil
	}
	// Renewing the lease does not change its key, so it does not have to wait for this lock. acquire does.
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM ops.work_lease WHERE org_id = $1 AND worker = $2 AND ontology = $3 AND token = $4 FOR KEY SHARE`,
		h.org, h.worker, h.ontology, h.token).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		h.lose() // nothing else of this work may be written, not even that it failed
		return ErrLost
	}
	if err != nil {
		return fmt.Errorf("check the lease: %w", err)
	}
	return nil
}

// InTx runs fn in a transaction that is guarded, see Guard.
func InTx(ctx context.Context, db *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if err := Guard(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// Requested is closed when somebody waits for a turn. Work that goes on forever returns as soon as it can.
func Requested(ctx context.Context) <-chan struct{} {
	if h, ok := ctx.Value(heldKey{}).(*held); ok {
		return h.requested
	}
	return nil
}

// Run calls work whenever this replica gets the lease of the ontology, until ctx ends. The context of work ends when
// the lease is lost. The organization is that of ctx.
func (l *Leases) Run(ctx context.Context, ontology string, work func(context.Context)) {
	org := tenant.OrgFrom(ctx)
	metrics.SetWorkLease(l.Worker, org, ontology, false)
	defer metrics.ForgetWorkLease(l.Worker, org, ontology)
	waiting := false
	for ctx.Err() == nil {
		token, since, err := l.acquire(ctx, ontology, false)
		switch {
		case err != nil && ctx.Err() == nil:
			slog.WarnContext(ctx, "lease: cannot ask for the work", "worker", l.Worker, "org", org, "ontology", ontology, "err", err)
		case token != 0:
			slog.InfoContext(ctx, "lease: this replica does the work", "worker", l.Worker, "org", org, "ontology", ontology, "holder", l.Holder)
			waiting = false
			metrics.SetWorkLease(l.Worker, org, ontology, true)
			l.hold(ctx, ontology, token, since, work)
			metrics.SetWorkLease(l.Worker, org, ontology, false)
		case !waiting:
			slog.InfoContext(ctx, "lease: another replica does the work; waiting", "worker", l.Worker, "org", org, "ontology", ontology)
			waiting = true
		}
		// Cap standby polling at 2s so graceful SIGTERM release during a RollingUpdate hands over quickly
		// even when TTL is at its 30s default.
		sleep(ctx, min(l.TTL/6, 2*time.Second))
	}
}

// Once calls work once, as soon as the replica that holds the lease has finished what it is doing.
func (l *Leases) Once(ctx context.Context, ontology string, work func(context.Context) error) error {
	org := tenant.OrgFrom(ctx)
	for told := false; ; {
		token, since, err := l.acquire(ctx, ontology, true)
		if err != nil {
			return fmt.Errorf("get the lease of %s: %w", ontology, err)
		}
		if token != 0 {
			var result error
			if lost := l.hold(ctx, ontology, token, since, func(ctx context.Context) { result = work(ctx) }); lost {
				return errors.Join(ErrLost, result)
			}
			return result
		}
		var holder string
		err = l.DB.QueryRow(ctx, `UPDATE ops.work_lease SET requested_until = now() + $4::interval
WHERE org_id = $1 AND worker = $2 AND ontology = $3 RETURNING holder`, org, l.Worker, ontology, l.TTL).Scan(&holder)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("ask for the lease of %s: %w", ontology, err)
		}
		if !told {
			told = true
			slog.InfoContext(ctx, "lease: waiting for another replica to finish its round", "worker", l.Worker, "org", org, "ontology", ontology, "holder", holder)
		}
		if sleep(ctx, l.TTL/30); ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// acquire returns the token of the lease, 0 if another replica has it, and from when the lease counts.
func (l *Leases) acquire(ctx context.Context, ontology string, requested bool) (token int64, since time.Time, err error) {
	org := tenant.OrgFrom(ctx)
	since = time.Now()
	err = l.DB.QueryRow(ctx, `INSERT INTO ops.work_lease (org_id, worker, ontology, holder, expires_at)
VALUES ($1, $2, $3, $4, now() + $5::interval) ON CONFLICT DO NOTHING RETURNING token`, org, l.Worker, ontology, l.Holder, l.TTL).Scan(&token)
	if !errors.Is(err, pgx.ErrNoRows) {
		return token, since, err
	}
	// The lock is refused while a transaction of the last holder is still open, see Guard.
	since = time.Now()
	err = l.DB.QueryRow(ctx, `
WITH free AS (
  SELECT 1 FROM ops.work_lease
  WHERE org_id = $1 AND worker = $2 AND ontology = $3 AND expires_at <= now() AND ($6 OR requested_until IS NULL OR requested_until <= now())
  FOR UPDATE SKIP LOCKED
)
UPDATE ops.work_lease SET holder = $4, token = token + 1, acquired_at = now(), expires_at = now() + $5::interval, requested_until = NULL
WHERE org_id = $1 AND worker = $2 AND ontology = $3 AND EXISTS (SELECT 1 FROM free) RETURNING token`,
		org, l.Worker, ontology, l.Holder, l.TTL, requested).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, since, nil
	}
	return token, since, err
}

// hold calls work and renews the lease until work returns, then gives it up. It reports whether the lease was lost.
func (l *Leases) hold(ctx context.Context, ontology string, token int64, since time.Time, work func(context.Context)) (lost bool) {
	org := tenant.OrgFrom(ctx)
	wctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	h := &held{org: org, worker: l.Worker, ontology: ontology, token: token, requested: make(chan struct{}),
		lose: func() { cancel(ErrLost) }}
	done := make(chan struct{})
	go func() {
		defer close(done)
		work(context.WithValue(wctx, heldKey{}, h))
	}()
	l.renew(wctx, h, since.Add(l.TTL), done)
	<-done
	if lost = errors.Is(context.Cause(wctx), ErrLost); lost {
		slog.WarnContext(ctx, "lease: lost to another replica, or not renewed in time", "worker", l.Worker, "org", org, "ontology", ontology)
		return true
	}
	rctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if _, err := l.DB.Exec(rctx, `UPDATE ops.work_lease SET expires_at = now() WHERE org_id = $1 AND worker = $2 AND ontology = $3 AND token = $4`,
		org, l.Worker, ontology, token); err != nil {
		slog.WarnContext(ctx, "lease: cannot give it up; it runs out by itself", "worker", l.Worker, "org", org, "ontology", ontology, "err", err)
	}
	return false
}

// renew keeps the lease until done or ctx ends, and ends the work when the lease can no longer be relied on.
func (l *Leases) renew(ctx context.Context, h *held, until time.Time, done <-chan struct{}) {
	t := time.NewTicker(l.TTL / 3)
	defer t.Stop()
	requested := false
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-t.C:
		}
		since := time.Now()
		rctx, stop := context.WithDeadline(ctx, until)
		var wanted bool
		err := l.DB.QueryRow(rctx, `UPDATE ops.work_lease SET expires_at = now() + $5::interval
WHERE org_id = $1 AND worker = $2 AND ontology = $3 AND token = $4 RETURNING COALESCE(requested_until > now(), false)`,
			h.org, h.worker, h.ontology, h.token, l.TTL).Scan(&wanted)
		stop()
		switch {
		case err == nil:
			until = since.Add(l.TTL)
			if wanted && !requested {
				requested = true
				close(h.requested)
			}
		case errors.Is(err, pgx.ErrNoRows), !time.Now().Before(until):
			h.lose()
			return
		case ctx.Err() == nil:
			slog.WarnContext(ctx, "lease: cannot renew it; trying again", "worker", h.worker, "org", h.org, "ontology", h.ontology, "err", err)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
