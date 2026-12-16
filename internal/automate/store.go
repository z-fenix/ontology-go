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

// EnsurePartitions seeds automate.partition_cursor (0..numPartitions-1) for one ontology from the
// current edits.outbox tail on a fresh deployment.
func (s *Store) EnsurePartitions(ctx context.Context, ontology string, numPartitions int) (int64, error) {
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	var seed int64
	_ = s.Pool.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) FROM edits.outbox WHERE ontology = $1 OR ontology = ''`, ontology).Scan(&seed)
	_, err := s.Pool.Exec(ctx, `
INSERT INTO automate.partition_cursor (ontology, partition_id, last_outbox_id)
SELECT $1, p, $3
FROM generate_series(0, $2 - 1) AS p
ON CONFLICT (ontology, partition_id) DO NOTHING`, ontology, numPartitions, seed)
	return seed, err
}

// ClaimPartitions renews existing leases for owner within ontology and claims up to maxClaim free
// or expired partitions among 0..numPartitions-1, returning the sorted partition IDs now owned by owner.
func (s *Store) ClaimPartitions(ctx context.Context, ontology, owner string, numPartitions, maxClaim int, leaseTTL time.Duration) ([]int, error) {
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
  WHERE ontology = $1
    AND partition_id < $2
    AND (lease_owner = $3 OR lease_owner IS NULL OR lease_until < now())
  ORDER BY (lease_owner = $3) DESC, partition_id ASC
  LIMIT $4
  FOR UPDATE SKIP LOCKED
)
UPDATE automate.partition_cursor pc
SET lease_owner = $3, lease_until = $5, updated_at = now()
FROM candidates c
WHERE pc.ontology = $1 AND pc.partition_id = c.partition_id
RETURNING pc.partition_id`, ontology, numPartitions, owner, maxClaim, until)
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

// AdvancePartitionCursor moves one leased partition's cursor forward for ontology.
func (s *Store) AdvancePartitionCursor(ctx context.Context, ontology, owner string, partitionID int, id int64) error {
	if _, err := s.Pool.Exec(ctx, `
UPDATE automate.partition_cursor
SET last_outbox_id = GREATEST(last_outbox_id, $4), updated_at = now()
WHERE ontology = $1 AND partition_id = $2 AND lease_owner = $3`, ontology, partitionID, owner, id); err != nil {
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
	Status     string // COMMITTED | PENDING | FAILED | SKIPPED
	Error      string
}

// RecordRun appends to automate.run.
func (s *Store) RecordRun(ctx context.Context, o RunOutcome) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO automate.run (ontology, automation, trigger, action_rid, status, error) VALUES ($1,$2,$3,$4,$5,$6)`,
		o.Ontology, o.Automation, o.Trigger, nullable(o.ActionRID), o.Status, nullable(o.Error))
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

// PollPartitionedOutbox returns outbox rows for ontology belonging to partitions currently leased by owner,
// strictly ordered by outbox id so per-object causal order is preserved across replicas.
func (s *Store) PollPartitionedOutbox(ctx context.Context, ontology, owner string, numPartitions int, objectTypes []string, limit int) ([]outboxRow, error) {
	if len(objectTypes) == 0 {
		return nil, nil
	}
	if numPartitions <= 0 {
		numPartitions = DefaultPartitions
	}
	rows, err := s.Pool.Query(ctx, `
SELECT o.id,
       mod(abs(hashtext(o.aggregate || ':' || o.aggregate_id)::bigint), $3)::int AS part_id,
       o.aggregate,
       o.aggregate_id,
       o.payload
FROM edits.outbox o
JOIN automate.partition_cursor pc
  ON pc.ontology = $1
 AND pc.partition_id = mod(abs(hashtext(o.aggregate || ':' || o.aggregate_id)::bigint), $3)::int
WHERE pc.lease_owner = $2
  AND pc.lease_until > now()
  AND o.id > pc.last_outbox_id
  AND (o.ontology = $1 OR o.ontology = '')
  AND o.event_type = 'ObjectEdited'
  AND o.aggregate = ANY($4::text[])
ORDER BY o.id
LIMIT $5`, ontology, owner, numPartitions, objectTypes, limit)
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
