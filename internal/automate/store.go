package automate

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Store persists the outbox cursor and a run history (for audits and metrics).
type Store struct {
	Pool *pgxpool.Pool
}

// Cursor returns the last edits.outbox id processed (0 if automate has never run).
func (s *Store) Cursor(ctx context.Context) (int64, error) {
	var id int64
	err := s.Pool.QueryRow(ctx, `SELECT last_outbox_id FROM automate.cursor WHERE id = 1`).Scan(&id)
	if err != nil {
		// No row yet: seed it from the current outbox tail, so a fresh deployment does not
		// replay every edit ever made (the same reasoning as the indexer's initial cursor).
		if execErr := s.Pool.QueryRow(ctx, `
INSERT INTO automate.cursor (id, last_outbox_id) VALUES (1, COALESCE((SELECT max(id) FROM edits.outbox), 0))
ON CONFLICT (id) DO NOTHING RETURNING last_outbox_id`).Scan(&id); execErr != nil {
			return 0, err // the original SELECT's error is the more informative one when both fail
		}
	}
	return id, nil
}

// AdvanceCursor records the new cursor position.
func (s *Store) AdvanceCursor(ctx context.Context, id int64) error {
	_, err := s.Pool.Exec(ctx, `UPDATE automate.cursor SET last_outbox_id = $1, updated_at = now() WHERE id = 1`, id)
	return err
}

// RunOutcome is one automation invocation, for automate.run.
type RunOutcome struct {
	Automation string
	Trigger    string // "event:<objectType>:<pk>:<op>" | "schedule"
	ActionRID  string
	Status     string // COMMITTED | PENDING | FAILED | SKIPPED
	Error      string
}

// RecordRun appends to automate.run.
func (s *Store) RecordRun(ctx context.Context, o RunOutcome) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO automate.run (automation, trigger, action_rid, status, error) VALUES ($1,$2,$3,$4,$5)`,
		o.Automation, o.Trigger, nullable(o.ActionRID), o.Status, nullable(o.Error))
	return err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// outboxRow is one candidate edit read from edits.outbox, joined to its object_edit for the op.
type outboxRow struct {
	ID         int64
	ObjectType string
	PK         string
	Op         string
}

// PollOutbox returns outbox rows after cursor, in order, up to limit, restricted to the object
// types any enabled event-triggered automation cares about (so a busy, automation-irrelevant
// object type does not slow the poll).
func (s *Store) PollOutbox(ctx context.Context, cursor int64, objectTypes []string, limit int) ([]outboxRow, error) {
	if len(objectTypes) == 0 {
		return nil, nil
	}
	rows, err := s.Pool.Query(ctx, `
SELECT o.id, o.aggregate, o.aggregate_id, e.op
FROM edits.outbox o
JOIN edits.object_edit e ON e.edit_id = (o.payload->>'editId')::bigint
WHERE o.id > $1 AND o.event_type = 'ObjectEdited' AND o.aggregate = ANY($2::text[])
ORDER BY o.id LIMIT $3`, cursor, objectTypes, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		if err := rows.Scan(&r.ID, &r.ObjectType, &r.PK, &r.Op); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
