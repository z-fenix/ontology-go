package automate

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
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

// EnsurePartitions seeds automate.partition_cursor (0..numPartitions-1) from the existing
// automate.cursor watermark (or current edits.outbox tail on a fresh deployment).
func (s *Store) EnsurePartitions(ctx context.Context, numPartitions int) (int64, error) {
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	seed, err := s.Cursor(ctx)
	if err != nil {
		return 0, err
	}
	_, err = s.Pool.Exec(ctx, `
INSERT INTO automate.partition_cursor (partition_id, last_outbox_id)
SELECT p, $2
FROM generate_series(0, $1 - 1) AS p
ON CONFLICT (partition_id) DO NOTHING`, numPartitions, seed)
	return seed, err
}

// ClaimPartitions renews existing leases for owner and claims up to maxClaim free or expired
// partitions among 0..numPartitions-1, returning the sorted partition IDs now owned by owner.
func (s *Store) ClaimPartitions(ctx context.Context, owner string, numPartitions, maxClaim int, leaseTTL time.Duration) ([]int, error) {
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	if maxClaim <= 0 || maxClaim > numPartitions {
		maxClaim = numPartitions
	}
	if leaseTTL <= 0 {
		leaseTTL = DefaultLeaseDuration
	}
	until := time.Now().UTC().Add(leaseTTL)
	// Renew already-owned partitions first, then claim up to remaining capacity from free/expired ones.
	rows, err := s.Pool.Query(ctx, `
WITH candidates AS (
  SELECT partition_id
  FROM automate.partition_cursor
  WHERE partition_id < $1
    AND (lease_owner = $2 OR lease_owner IS NULL OR lease_until < now())
  ORDER BY (lease_owner = $2) DESC, partition_id ASC
  LIMIT $3
  FOR UPDATE SKIP LOCKED
)
UPDATE automate.partition_cursor pc
SET lease_owner = $2, lease_until = $4, updated_at = now()
FROM candidates c
WHERE pc.partition_id = c.partition_id
RETURNING pc.partition_id`, numPartitions, owner, maxClaim, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owned []int
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		owned = append(owned, p)
	}
	return owned, rows.Err()
}

// AdvancePartitionCursor moves one leased partition's cursor forward and updates the global watermark.
func (s *Store) AdvancePartitionCursor(ctx context.Context, owner string, partitionID int, id int64) error {
	if _, err := s.Pool.Exec(ctx, `
UPDATE automate.partition_cursor
SET last_outbox_id = GREATEST(last_outbox_id, $3), updated_at = now()
WHERE partition_id = $1 AND lease_owner = $2`, partitionID, owner, id); err != nil {
		return err
	}
	return s.AdvanceCursor(ctx, id)
}

// RunOutcome is one automation invocation, for automate.run.
type RunOutcome struct {
	Automation string
	Trigger    string // "event:<objectType>:<pk>:<op>" | "schedule:<ts>"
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

// PollPartitionedOutbox returns outbox rows belonging to partitions currently leased by owner,
// strictly ordered by outbox id so per-object causal order is preserved across replicas.
func (s *Store) PollPartitionedOutbox(ctx context.Context, owner string, numPartitions int, objectTypes []string, limit int) ([]outboxRow, error) {
	if len(objectTypes) == 0 {
		return nil, nil
	}
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	rows, err := s.Pool.Query(ctx, `
SELECT o.id,
       mod(abs(hashtext(o.aggregate || ':' || o.aggregate_id)::bigint), $2)::int AS part_id,
       o.aggregate,
       o.aggregate_id,
       o.payload
FROM edits.outbox o
JOIN automate.partition_cursor pc
  ON pc.partition_id = mod(abs(hashtext(o.aggregate || ':' || o.aggregate_id)::bigint), $2)::int
WHERE pc.lease_owner = $1
  AND pc.lease_until > now()
  AND o.id > pc.last_outbox_id
  AND o.event_type = 'ObjectEdited'
  AND o.aggregate = ANY($3::text[])
ORDER BY o.id
LIMIT $4`, owner, numPartitions, objectTypes, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		var raw []byte
		if err := rows.Scan(&r.ID, &r.PartitionID, &r.ObjectType, &r.PK, &raw); err != nil {
			return nil, err
		}
		decodeOutboxPayload(raw, &r)
		out = append(out, r)
	}
	return out, rows.Err()
}
