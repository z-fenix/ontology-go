package action

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGRateLimitStore implements Store on top of PostgreSQL, so a deployment that has no Redis can
// still share rate limits across Action Service replicas without adding a component. It uses an
// UNLOGGED table (migrations/000006_rate_limit): losing its rows on a crash just resets every
// bucket to full, which is a safe failure mode for a rate limiter.
//
// Each check is a short transaction with a row lock (SELECT ... FOR UPDATE then UPDATE), not a
// single statement: the straightforward single-statement UPSERT can either consume tokens it
// has not actually verified are available, or (if written as two statements without a lock)
// race with a concurrent check on the same key. The row lock makes this correct at the cost of
// an extra round trip per check; brand-new keys have a narrow unlocked window (see the "最可能出
// problems" note in VERIFY_CHECKLIST.md) where two simultaneous first requests to the same new
// key can each be admitted up to capacity.
type PGRateLimitStore struct {
	Pool *pgxpool.Pool
}

// Take implements Store.
func (s *PGRateLimitStore) Take(ctx context.Context, key string, capacity, ratePerSecond, need float64, ttl time.Duration) (time.Duration, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var tokens float64
	var updatedAt time.Time
	err = tx.QueryRow(ctx, `SELECT tokens, updated_at FROM ratelimit.bucket WHERE key = $1 FOR UPDATE`, key).
		Scan(&tokens, &updatedAt)
	now := time.Now()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		tokens, updatedAt = capacity, now
	case err != nil:
		return 0, err
	}

	refilled := tokens + now.Sub(updatedAt).Seconds()*ratePerSecond
	if refilled > capacity {
		refilled = capacity
	}
	var wait time.Duration
	left := refilled
	if refilled >= need {
		left = refilled - need
	} else {
		wait = time.Duration((need - refilled) / ratePerSecond * float64(time.Second))
	}

	if _, err := tx.Exec(ctx, `INSERT INTO ratelimit.bucket (key, tokens, updated_at) VALUES ($1, $2, $3)
ON CONFLICT (key) DO UPDATE SET tokens = EXCLUDED.tokens, updated_at = EXCLUDED.updated_at`,
		key, left, now); err != nil {
		return 0, err
	}
	return wait, tx.Commit(ctx)
}
