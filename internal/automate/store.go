package automate

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/tenant"
)

// Defaults for partitioned outbox consumption.
const (
	DefaultPartitions    = 16
	DefaultLeaseDuration = 15 * time.Second
)

// Store persists outbox cursors (both legacy global watermark and leased partitions) and run history.
type Store struct {
	Pool *pgxpool.Pool
}

// Cursor returns the highest edits.outbox id processed (0 if automate has never run).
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

// AdvanceCursor records the new global watermark position.
func (s *Store) AdvanceCursor(ctx context.Context, id int64) error {
	_, err := s.Pool.Exec(ctx, `UPDATE automate.cursor SET last_outbox_id = GREATEST(last_outbox_id, $1), updated_at = now() WHERE id = 1`, id)
	return err
}

// OutboxTail returns the position of the ontology's latest committed change.
func (s *Store) OutboxTail(ctx context.Context, ontology string) (tail int64, err error) {
	err = tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) FROM edits.outbox WHERE org_id = $1 AND (ontology = $2 OR ontology = '')`,
			tenant.OrgFrom(ctx), ontology).Scan(&tail)
	})
	return tail, err
}

// EnsurePartitions seeds automate.partition_cursor (0..numPartitions-1) for one ontology at the outbox position
// tail on a fresh deployment, so that earlier changes are not replayed.
func (s *Store) EnsurePartitions(ctx context.Context, ontology string, numPartitions int, tail int64) error {
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO automate.partition_cursor (org_id, ontology, partition_id, last_outbox_id)
SELECT $1, $2, p, $4
FROM generate_series(0, $3 - 1) AS p
ON CONFLICT (org_id, ontology, partition_id) DO NOTHING`, tenant.OrgFrom(ctx), ontology, numPartitions, tail)
		return err
	})
}

// ClaimPartitions renews existing leases for owner within ontology and claims up to maxClaim free
// or expired partitions among 0..numPartitions-1. It returns the outbox position of every partition owner holds.
func (s *Store) ClaimPartitions(ctx context.Context, ontology, owner string, numPartitions, maxClaim int, leaseTTL time.Duration) (map[int]int64, error) {
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	if maxClaim <= 0 || maxClaim > numPartitions {
		maxClaim = numPartitions
	}
	if leaseTTL <= 0 {
		leaseTTL = DefaultLeaseDuration
	}
	orgID := tenant.OrgFrom(ctx)
	until := time.Now().UTC().Add(leaseTTL)
	owned := map[int]int64{}
	// Renew already-owned partitions first, then claim up to remaining capacity from free/expired ones.
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
WITH candidates AS (
  SELECT partition_id
  FROM automate.partition_cursor
  WHERE org_id = $1
    AND ontology = $2
    AND partition_id < $3
    AND (lease_owner = $4 OR lease_owner IS NULL OR lease_until < now())
  ORDER BY (lease_owner = $4) DESC, partition_id ASC
  LIMIT $5
  FOR UPDATE SKIP LOCKED
)
UPDATE automate.partition_cursor pc
SET lease_owner = $4, lease_until = $6, updated_at = now()
FROM candidates c
WHERE pc.org_id = $1 AND pc.ontology = $2 AND pc.partition_id = c.partition_id
RETURNING pc.partition_id, pc.last_outbox_id`, orgID, ontology, numPartitions, owner, maxClaim, until)
		if err != nil {
			return err
		}
		var partition int
		var position int64
		_, err = pgx.ForEachRow(rows, []any{&partition, &position}, func() error {
			owned[partition] = position
			return nil
		})
		return err
	})
	return owned, err
}

// AdvancePartitions moves leased partitions of ontology forward to the outbox position id.
func (s *Store) AdvancePartitions(ctx context.Context, ontology, owner string, partitions []int, id int64) error {
	if len(partitions) == 0 {
		return nil
	}
	if err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE automate.partition_cursor
SET last_outbox_id = $5, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND partition_id = ANY($3) AND lease_owner = $4 AND last_outbox_id < $5`,
			tenant.OrgFrom(ctx), ontology, partitions, owner, id)
		return err
	}); err != nil {
		return err
	}
	return s.AdvanceCursor(ctx, id)
}

// RunOutcome is one automation invocation, for automate.run.
type RunOutcome struct {
	Ontology   string
	Automation string
	Trigger    string // "event:<objectType>:<pk>:<op>" | "schedule:<ts>"
	ActionRID  string
	ApprovalID string // the request a PENDING_APPROVAL run opened
	Status     string // COMMITTED | PENDING | PENDING_APPROVAL | FAILED | SKIPPED
	Error      string
	// Cause identifies what the automation ran for ("event:<outboxId>" or "episode:<n>:<pk>"). An automation
	// runs at most once for a cause, also when its event is read again after a failure.
	Cause string
}

// RecordRun appends to automate.run.
func (s *Store) RecordRun(ctx context.Context, o RunOutcome) error {
	return s.recordOutcome(ctx, o, nil, nil)
}

// recordOutcome stores a run together with its history entry and, for a failed one, its dead letter: either all
// of them are kept or none.
func (s *Store) recordOutcome(ctx context.Context, o RunOutcome, history *RunHistoryEntry, dead *DeadLetterEntry) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO automate.run (org_id, ontology, automation, trigger, action_rid, status, error, cause) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (org_id, ontology, automation, cause) WHERE cause IS NOT NULL DO NOTHING`,
			tenant.OrgFrom(ctx), o.Ontology, o.Automation, o.Trigger, nullable(o.ActionRID), o.Status, nullable(o.Error), nullable(o.Cause))
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if history != nil {
			if err := insertRunHistory(ctx, tx, *history); err != nil {
				return err
			}
		}
		if dead != nil {
			return insertDeadLetter(ctx, tx, dead)
		}
		return nil
	})
}

// hasRun reports whether the automation already ran for cause.
func (s *Store) hasRun(ctx context.Context, ontology, automation, cause string) (done bool, err error) {
	err = tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM automate.run WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND cause = $4)`,
			tenant.OrgFrom(ctx), ontology, automation, cause).Scan(&done)
	})
	return done, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// outboxRow is one candidate edit read from edits.outbox (supporting both ACTION and DATASOURCE events).
type outboxRow struct {
	ID            int64
	PartitionID   int
	ObjectType    string
	PK            string
	Op            string
	Source        string
	InitialSync   bool
	CausalDepth   int
	Before        map[string]any
	ChangedFields []string
}

func decodeOutboxPayload(raw []byte, r *outboxRow) {
	if len(raw) == 0 {
		return
	}
	var p objstore.ObjectEditedPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return
	}
	r.Op = string(p.Op)
	r.Source = p.Source
	if r.Source == "" {
		r.Source = objstore.OutboxSourceAction
	}
	r.InitialSync = p.InitialSync
	r.CausalDepth = p.CausalDepth
	r.Before = p.Before
	r.ChangedFields = p.ChangedFields
}

// PollPartitionedOutbox returns outbox rows for ontology belonging to partitions currently leased by owner,
// up to the outbox position tail, except those in skip, strictly ordered by outbox id so per-object causal order is preserved across replicas.
func (s *Store) PollPartitionedOutbox(ctx context.Context, ontology, owner string, numPartitions int, objectTypes []string, skip []int, tail int64, limit int) ([]outboxRow, error) {
	if len(objectTypes) == 0 {
		return nil, nil
	}
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	orgID := tenant.OrgFrom(ctx)
	var out []outboxRow
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT o.id,
       mod(abs(hashtext(o.aggregate || ':' || o.aggregate_id)::bigint), $4)::int AS part_id,
       o.aggregate,
       o.aggregate_id,
       o.payload
FROM edits.outbox o
JOIN automate.partition_cursor pc
  ON pc.org_id = $1
 AND pc.ontology = $2
 AND pc.partition_id = mod(abs(hashtext(o.aggregate || ':' || o.aggregate_id)::bigint), $4)::int
WHERE o.org_id = $1
  AND pc.lease_owner = $3
  AND pc.lease_until > now()
  AND pc.partition_id <> ALL($8::int[])
  AND o.id > pc.last_outbox_id
  AND o.id <= $7
  AND (o.ontology = $2 OR o.ontology = '')
  AND o.event_type = 'ObjectEdited'
  AND o.aggregate = ANY($5::text[])
ORDER BY o.id
LIMIT $6`, orgID, ontology, owner, numPartitions, objectTypes, limit, tail, skip)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r outboxRow
			var raw []byte
			if err := rows.Scan(&r.ID, &r.PartitionID, &r.ObjectType, &r.PK, &raw); err != nil {
				return err
			}
			decodeOutboxPayload(raw, &r)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}
