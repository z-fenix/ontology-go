package action

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

var _ SweepStore = (*PGCommitter)(nil)

// StuckRuns returns write-back runs and committed runs with pending side effects that have not been
// updated for olderThan, oldest first (at most limit of each kind and organization).
func (c *PGCommitter) StuckRuns(ctx context.Context, olderThan time.Duration, limit int) ([]StuckRun, error) {
	orgs, err := tenant.Organizations(ctx, c.Pool)
	if err != nil {
		return nil, err
	}
	var out []StuckRun
	var failed []error
	for _, org := range orgs {
		err := tenant.WithReadTx(tenant.WithOrg(ctx, org), c.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
(SELECT action_rid, 'writeback', org_id FROM edits.action_run
  WHERE org_id = $3 AND status IN ('WRITEBACK_PENDING', 'COMPENSATING') AND updated_at < now() - make_interval(secs => $1)
  ORDER BY updated_at LIMIT $2)
UNION ALL
(SELECT s.action_rid, 'side_effects', $3 FROM edits.side_effect_run s
  JOIN edits.action_run r ON r.action_rid = s.action_rid
  WHERE r.org_id = $3 AND r.status = 'COMMITTED' AND s.mode = 'SIDE_EFFECT' AND s.status = 'PENDING'
    AND s.updated_at < now() - make_interval(secs => $1)
  GROUP BY s.action_rid ORDER BY min(s.updated_at) LIMIT $2)
UNION ALL
(SELECT s.batch_id, 'batch_writeback', $3 FROM edits.side_effect_run s
  WHERE s.org_id = $3 AND s.batch_id IS NOT NULL AND s.mode = 'WRITEBACK' AND s.status = 'PENDING'
    AND s.updated_at < now() - make_interval(secs => $1)
  GROUP BY s.batch_id ORDER BY min(s.updated_at) LIMIT $2)`, olderThan.Seconds(), limit, org)
			if err != nil {
				return err
			}
			out, err = pgx.AppendRows(out, rows, pgx.RowToStructByPos[StuckRun])
			return err
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("organization %s: %w", org, err))
		}
	}
	return out, errors.Join(failed...)
}

// TouchRun bumps updated_at of a stuck run (or of its pending side-effect rows).
func (c *PGCommitter) TouchRun(ctx context.Context, r StuckRun) error {
	var q string
	switch r.Kind {
	case SweepWriteback:
		q = `UPDATE edits.action_run SET updated_at = now()
WHERE action_rid = $1 AND status IN ('WRITEBACK_PENDING', 'COMPENSATING')`
	case SweepSideEffects:
		q = `UPDATE edits.side_effect_run SET updated_at = now()
WHERE action_rid = $1 AND mode = 'SIDE_EFFECT' AND status = 'PENDING'`
	case SweepBatchWriteback:
		q = `UPDATE edits.side_effect_run SET updated_at = now()
WHERE batch_id = $1 AND mode = 'WRITEBACK' AND status = 'PENDING'`
	default:
		return fmt.Errorf("unknown sweep kind %q", r.Kind)
	}
	_, err := c.Pool.Exec(ctx, q, r.ActionRID)
	return err
}
