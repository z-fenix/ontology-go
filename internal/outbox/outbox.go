// Package outbox helps the consumers of edits.outbox read every change exactly in the order it was numbered.
package outbox

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultSettleWait is how long WaitForWriters waits when the caller names no other time.
const DefaultSettleWait = 2 * time.Second

// WaitForWriters waits until every transaction that may have written a change by now has ended. Changes are
// numbered before they are committed, so a number seen now may be preceded by one that is still invisible;
// moving a cursor past it would lose that change. Transactions that start writing later get higher numbers, so a
// consumer reads the highest number first, waits, and then reads up to that number.
// It reports false if a transaction is still open after wait; the consumer's next run tries again.
func WaitForWriters(ctx context.Context, pool *pgxpool.Pool, wait time.Duration) (bool, error) {
	if wait <= 0 {
		wait = DefaultSettleWait
	}
	deadline := time.Now().Add(wait)
	var writers []string // of the first look; nil until then
	for {
		var now []string
		if err := pool.QueryRow(ctx, `
SELECT COALESCE(array_agg(DISTINCT virtualtransaction), '{}')
FROM pg_locks
WHERE locktype = 'relation' AND mode = 'RowExclusiveLock' AND granted
  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND relation = (SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'edits' AND c.relname = 'outbox')
  AND ($1::text[] IS NULL OR virtualtransaction = ANY($1))`, writers).Scan(&now); err != nil {
			return false, err
		}
		switch {
		case len(now) == 0:
			return true, nil
		case time.Now().After(deadline):
			slog.InfoContext(ctx, "outbox: waiting for open transactions before reading past their changes", "transactions", len(now))
			return false, nil
		}
		writers = now
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
