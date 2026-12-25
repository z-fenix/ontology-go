package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CircuitBlockInfo describes an active Data Health BLOCK_DOWNSTREAM circuit breaker blocking a dispatch.
type CircuitBlockInfo struct {
	Blocked        bool
	ObjectType     string
	CheckName      string
	Message        string
	OverrideUsedID string
}

// CircuitBreaker guards downstream pipeline & materialization dispatches when an upstream ObjectType
// has an active UNHEALTHY/ERROR check with onFailure=BLOCK_DOWNSTREAM.
type CircuitBreaker interface {
	CheckAndConsume(ctx context.Context, ontology string, upstreamObjectTypes []string, targetKind, targetID, consumerLabel string) (CircuitBlockInfo, error)
}

// PGCircuitBreaker queries ops.health_check_result and atomically consumes single-use emergency
// overrides from ops.health_circuit_override under PostgreSQL 19 strict RLS.
type PGCircuitBreaker struct {
	Pool *pgxpool.Pool
}

// NewPGCircuitBreaker constructs a PostgreSQL-backed Data Health circuit breaker.
func NewPGCircuitBreaker(pool *pgxpool.Pool) *PGCircuitBreaker {
	return &PGCircuitBreaker{Pool: pool}
}

func (b *PGCircuitBreaker) CheckAndConsume(
	ctx context.Context,
	ontology string,
	upstreamObjectTypes []string,
	targetKind, targetID, consumerLabel string,
) (CircuitBlockInfo, error) {
	if b == nil || b.Pool == nil || len(upstreamObjectTypes) == 0 {
		return CircuitBlockInfo{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	cleanOTs := normalizeStringList(upstreamObjectTypes)
	if len(cleanOTs) == 0 {
		return CircuitBlockInfo{}, nil
	}

	var info CircuitBlockInfo
	err := tenant.WithTx(ctx, b.Pool, func(tx pgx.Tx) error {
		// Find any latest check per (object_type, check_name) whose circuit is open.
		rows, err := tx.Query(ctx, `
WITH latest AS (
  SELECT DISTINCT ON (object_type, check_name)
         object_type, check_name, status, on_failure, circuit_open, message
  FROM ops.health_check_result
  WHERE org_id = $1 AND ontology = $2 AND object_type = ANY($3)
  ORDER BY object_type, check_name, checked_at DESC, id DESC
)
SELECT object_type, check_name, message
FROM latest
WHERE circuit_open = true AND on_failure = 'BLOCK_DOWNSTREAM' AND status IN ('UNHEALTHY', 'ERROR')
ORDER BY object_type ASC, check_name ASC`, orgID, ontology, cleanOTs)
		if err != nil {
			return err
		}
		type openCheck struct {
			objectType string
			checkName  string
			message    string
		}
		var openChecks []openCheck
		for rows.Next() {
			var oc openCheck
			if err := rows.Scan(&oc.objectType, &oc.checkName, &oc.message); err != nil {
				rows.Close()
				return err
			}
			openChecks = append(openChecks, oc)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		if len(openChecks) == 0 {
			return nil
		}

		// Try to satisfy every open check using an unconsumed, non-expired single-use override.
		// A single broad object-level override (check_name = '') covers all open checks on that same object_type
		// for this one dispatch so an admin does not need to issue N separate overrides per object type.
		consumedIDs := make([]string, 0, len(openChecks))
		coveredByBroad := map[string]bool{}
		for _, oc := range openChecks {
			if coveredByBroad[oc.objectType] {
				continue
			}
			var ovID, matchedCheck string
			err := tx.QueryRow(ctx, `
WITH candidate AS (
  SELECT id FROM ops.health_circuit_override
  WHERE org_id = $1
    AND ontology = $2
    AND object_type = $3
    AND (check_name = '' OR check_name = $4)
    AND (target_kind = '' OR target_kind = $5)
    AND (target_id = '' OR target_id = $6)
    AND consumed_at IS NULL
    AND expires_at > now()
  ORDER BY CASE WHEN check_name = $4 THEN 0 ELSE 1 END, created_at ASC
  LIMIT 1
  FOR UPDATE SKIP LOCKED
)
UPDATE ops.health_circuit_override o
SET consumed_at = now(), consumed_by_run = $7
FROM candidate c
WHERE o.id = c.id
RETURNING o.id, o.check_name`, orgID, ontology, oc.objectType, oc.checkName, targetKind, targetID, consumerLabel).Scan(&ovID, &matchedCheck)
			if errors.Is(err, pgx.ErrNoRows) {
				// No override available for this open check -> undo any partial consumes in this tx and block.
				if len(consumedIDs) > 0 {
					_, _ = tx.Exec(ctx, `
UPDATE ops.health_circuit_override
SET consumed_at = NULL, consumed_by_run = ''
WHERE org_id = $1 AND id = ANY($2)`, orgID, consumedIDs)
				}
				info = CircuitBlockInfo{
					Blocked:    true,
					ObjectType: oc.objectType,
					CheckName:  oc.checkName,
					Message:    oc.message,
				}
				return nil
			}
			if err != nil {
				return err
			}
			consumedIDs = append(consumedIDs, ovID)
			if matchedCheck == "" {
				coveredByBroad[oc.objectType] = true
			}
		}
		if len(consumedIDs) > 0 {
			info.OverrideUsedID = consumedIDs[0]
		}
		return nil
	})
	return info, err
}

// ReopenCircuitSkippedEvents moves SKIPPED_CIRCUIT_OPEN orchestration events for ontology/target back
// to PENDING so a newly granted single-use admin override can immediately dispatch the blocked cascade.
func ReopenCircuitSkippedEvents(ctx context.Context, pool *pgxpool.Pool, ontology, targetKind, targetID string) (int64, error) {
	if pool == nil {
		return 0, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var updated int64
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE pipeline.orchestration_event
SET status = 'PENDING',
    reason = '',
    processed_at = NULL
WHERE org_id = $1
  AND ontology = $2
  AND status = 'SKIPPED_CIRCUIT_OPEN'
  AND ($3 = '' OR target_kind = $3)
  AND ($4 = '' OR target_id = $4)`, orgID, ontology, targetKind, targetID)
		if err != nil {
			return err
		}
		updated = tag.RowsAffected()
		return nil
	})
	return updated, err
}

// MemoryCircuitBreaker is an in-memory CircuitBreaker for unit tests.
type MemoryCircuitBreaker struct {
	mu        sync.Mutex
	open      map[string]CircuitBlockInfo // key: ontology + "|" + objectType
	overrides map[string]int              // key: ontology + "|" + objectType -> remaining single-use count
}

func NewMemoryCircuitBreaker() *MemoryCircuitBreaker {
	return &MemoryCircuitBreaker{
		open:      map[string]CircuitBlockInfo{},
		overrides: map[string]int{},
	}
}

func (m *MemoryCircuitBreaker) SetOpen(ontology, objectType, checkName, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.open[ontology+"|"+objectType] = CircuitBlockInfo{
		Blocked:    true,
		ObjectType: objectType,
		CheckName:  checkName,
		Message:    msg,
	}
}

func (m *MemoryCircuitBreaker) SetHealthy(ontology, objectType string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.open, ontology+"|"+objectType)
}

func (m *MemoryCircuitBreaker) GrantSingleUseOverride(ontology, objectType string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrides[ontology+"|"+objectType]++
}

func (m *MemoryCircuitBreaker) CheckAndConsume(_ context.Context, ontology string, upstreamObjectTypes []string, _, _, _ string) (CircuitBlockInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ot := range normalizeStringList(upstreamObjectTypes) {
		key := ontology + "|" + ot
		if blk, isOpen := m.open[key]; isOpen && blk.Blocked {
			if m.overrides[key] > 0 {
				m.overrides[key]--
				return CircuitBlockInfo{OverrideUsedID: fmt.Sprintf("mem_override_%s", ot)}, nil
			}
			return blk, nil
		}
	}
	return CircuitBlockInfo{}, nil
}

// ResolveUpstreamObjectTypesForPipeline returns all upstream ObjectTypes that feed def directly
// (via SOURCE OBJECT_TYPE) or indirectly via upstream Iceberg datasets materialized from an ObjectType.
func ResolveUpstreamObjectTypesForPipeline(ont *spec.CompiledOntology, def *PipelineDefinition, mats []MaterializationJob) []string {
	if def == nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(ot string) {
		ot = strings.TrimSpace(ot)
		if ot != "" {
			seen[ot] = true
		}
	}
	for _, n := range def.Nodes {
		if n.Kind == NodeSource && strings.TrimSpace(n.Config.ObjectType) != "" {
			add(n.Config.ObjectType)
		}
	}
	dsSet := map[string]bool{}
	for _, ds := range def.EffectiveDependsOnDatasets() {
		dsSet[ds] = true
	}
	if len(dsSet) > 0 {
		for _, m := range mats {
			if dsSet[m.DatasetName] && m.ObjectType != "" {
				add(m.ObjectType)
			}
		}
		if ont != nil {
			for otName, ot := range ont.ObjectTypes {
				if ot != nil && ot.Retention != nil && dsSet[ot.Retention.ArchiveDataset] {
					add(otName)
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for ot := range seen {
		out = append(out, ot)
	}
	sort.Strings(out)
	return out
}

// ResolveUpstreamObjectTypesForMaterialization returns the source ObjectType of job plus any
// ObjectTypes feeding job.DependsOnDatasets.
func ResolveUpstreamObjectTypesForMaterialization(ont *spec.CompiledOntology, job *MaterializationJob, mats []MaterializationJob) []string {
	if job == nil {
		return nil
	}
	seen := map[string]bool{}
	if strings.TrimSpace(job.ObjectType) != "" {
		seen[strings.TrimSpace(job.ObjectType)] = true
	}
	dsSet := map[string]bool{}
	for _, ds := range normalizeDatasetDeps(job.DependsOnDatasets) {
		dsSet[ds] = true
	}
	if len(dsSet) > 0 {
		for _, m := range mats {
			if dsSet[m.DatasetName] && m.ObjectType != "" {
				seen[m.ObjectType] = true
			}
		}
		if ont != nil {
			for otName, ot := range ont.ObjectTypes {
				if ot != nil && ot.Retention != nil && dsSet[ot.Retention.ArchiveDataset] {
					seen[otName] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for ot := range seen {
		out = append(out, ot)
	}
	sort.Strings(out)
	return out
}

func normalizeStringList(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
