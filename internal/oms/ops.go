package oms

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// OntologySummary describes one registered ontology in oms.ontology.
type OntologySummary struct {
	OrgID         string    `json:"orgId,omitempty"`
	APIName       string    `json:"apiName"`
	DisplayName   string    `json:"displayName"`
	Shared        bool      `json:"shared,omitempty"`
	ActiveVersion *int64    `json:"activeVersion,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
}

// ListOntologies returns all registered ontologies visible to the active org (owned or shared) ordered by api_name.
func (s *Store) ListOntologies(ctx context.Context) ([]OntologySummary, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT org_id, api_name, display_name, shared, active_version, created_at
FROM oms.ontology
WHERE org_id = $1 OR shared = true
ORDER BY api_name, (org_id = $1) DESC`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OntologySummary{}
	for rows.Next() {
		var o OntologySummary
		if err := rows.Scan(&o.OrgID, &o.APIName, &o.DisplayName, &o.Shared, &o.ActiveVersion, &o.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// VersionDiffResult returns the structural diff and migration coverage check between two ontology versions.
type VersionDiffResult struct {
	Ontology      string         `json:"ontology"`
	BaseVersion   int64          `json:"baseVersion"`
	TargetVersion int64          `json:"targetVersion"`
	ChangeSet     spec.ChangeSet `json:"changeset"`
	Uncovered     []spec.Change  `json:"uncovered,omitempty"`
}

// DiffVersions computes spec.Diff and spec.MigrationCoverage between baseVer (0 = empty) and targetVer on main.
func (s *Service) DiffVersions(ctx context.Context, ontology string, baseVer, targetVer int64) (*VersionDiffResult, error) {
	target, err := s.store.GetCompiled(ctx, ontology, targetVer)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return nil, apperr.NotFound("version %d not found", targetVer)
	}
	var base *spec.CompiledOntology
	if baseVer > 0 {
		base, err = s.store.GetCompiled(ctx, ontology, baseVer)
		if err != nil {
			return nil, err
		}
		if base == nil {
			return nil, apperr.NotFound("version %d not found", baseVer)
		}
	}
	cs := spec.Diff(base, target)
	var uncovered []spec.Change
	if base != nil {
		uncovered = spec.MigrationCoverage(cs, target.Migrations)
	}
	return &VersionDiffResult{
		Ontology:      ontology,
		BaseVersion:   baseVer,
		TargetVersion: targetVer,
		ChangeSet:     cs,
		Uncovered:     uncovered,
	}, nil
}

// ---------- Operational Health Snapshot ----------

type IndexerSourceStatus struct {
	Source            string         `json:"source"`
	CursorTS          *time.Time     `json:"cursorTs,omitempty"`
	CursorPK          *string        `json:"cursorPk,omitempty"`
	LastFullSync      *time.Time     `json:"lastFullSync,omitempty"`
	LastRunAt         *time.Time     `json:"lastRunAt,omitempty"`
	Failed            bool           `json:"failed"`              // the last run ended with an error
	LastError         *string        `json:"lastError,omitempty"` // for ontology owners
	Stats             map[string]any `json:"stats,omitempty"`
	FullSyncEpoch     int64          `json:"fullSyncEpoch,omitempty"`
	FullSyncAfterPK   *string        `json:"fullSyncAfterPk,omitempty"` // for ontology owners
	FullSyncStartedAt *time.Time     `json:"fullSyncStartedAt,omitempty"`
	FullSyncSeen      int64          `json:"fullSyncSeen,omitempty"`
	CDCLSN            *string        `json:"cdcLsn,omitempty"`
	CDCSlot           *string        `json:"cdcSlot,omitempty"`
}

type SearchSyncStatus struct {
	ObjectType  string     `json:"objectType"`
	CursorTS    *time.Time `json:"cursorTs,omitempty"`
	CursorPK    *string    `json:"cursorPk,omitempty"`
	LastRunAt   *time.Time `json:"lastRunAt,omitempty"`
	Failed      bool       `json:"failed"`              // the last run ended with an error
	LastError   *string    `json:"lastError,omitempty"` // for ontology owners
	MappingHash *string    `json:"mappingHash,omitempty"`
}

type KafkaOffsetStatus struct {
	Connector  string    `json:"connector"`
	Topic      string    `json:"topic"`
	Partition  int       `json:"partition"`
	NextOffset int64     `json:"nextOffset"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type FGACursorStatus struct {
	Name      string    `json:"name"`
	LastID    int64     `json:"lastId"`
	Lag       int64     `json:"lag"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type AutomatePartitionStatus struct {
	PartitionID  int        `json:"partitionId"`
	LastOutboxID int64      `json:"lastOutboxId"`
	Lag          int64      `json:"lag"`
	LeaseOwner   *string    `json:"leaseOwner,omitempty"`
	LeaseUntil   *time.Time `json:"leaseUntil,omitempty"`
	UpdatedAt    time.Time  `json:"updatedAt"`
}

type AutomateRunSummary struct {
	ID         int64     `json:"id"`
	Automation string    `json:"automation"`
	Trigger    string    `json:"trigger"`
	ActionRID  *string   `json:"actionRid,omitempty"`
	Status     string    `json:"status"`
	Error      *string   `json:"error,omitempty"`
	RanAt      time.Time `json:"ranAt"`
}

type ActionWritebackSummary struct {
	ActionRID  string    `json:"actionRid"`
	ActionType string    `json:"actionType"`
	ActorID    string    `json:"actorId"`
	Status     string    `json:"status"`
	WorkflowID *string   `json:"workflowId,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// OpsStatus aggregates runtime health across Indexer, OpenFGA sync, Automate, Temporal writebacks, and Scenarios.
type OpsStatus struct {
	Ontology    string    `json:"ontology"`
	GeneratedAt time.Time `json:"generatedAt"`
	Outbox      struct {
		HeadID      int64 `json:"headId"`
		TotalEvents int64 `json:"totalEvents"`
	} `json:"outbox"`
	Indexer struct {
		Sources      []IndexerSourceStatus `json:"sources"`
		Search       []SearchSyncStatus    `json:"search"`
		KafkaOffsets []KafkaOffsetStatus   `json:"kafkaOffsets"`
	} `json:"indexer"`
	FGA struct {
		Cursors       []FGACursorStatus `json:"cursors"`
		DerivedTuples map[string]int64  `json:"derivedTuples"`
		TotalTuples   int64             `json:"totalTuples"`
	} `json:"fga"`
	Automate struct {
		Partitions       []AutomatePartitionStatus `json:"partitions"`
		StatusCounts     map[string]int64          `json:"statusCounts"`
		DeadLetterCounts map[string]int64          `json:"deadLetterCounts,omitempty"`
		RecentRuns       []AutomateRunSummary      `json:"recentRuns"`
	} `json:"automate"`
	Writebacks struct {
		ActionStatusCounts map[string]int64         `json:"actionStatusCounts"`
		SideEffectCounts   map[string]int64         `json:"sideEffectCounts"`
		RecentAttention    []ActionWritebackSummary `json:"recentAttention"`
	} `json:"writebacks"`
	Scenarios map[string]int64 `json:"scenarios"`
}

// withoutData removes what quotes rows of the data: object keys and error texts. What failed stays visible.
func (st *OpsStatus) withoutData() {
	for i := range st.Indexer.Sources {
		st.Indexer.Sources[i].CursorPK, st.Indexer.Sources[i].LastError, st.Indexer.Sources[i].FullSyncAfterPK = nil, nil, nil
	}
	for i := range st.Indexer.Search {
		st.Indexer.Search[i].CursorPK, st.Indexer.Search[i].LastError = nil, nil
	}
	for i := range st.Automate.RecentRuns {
		run := &st.Automate.RecentRuns[i]
		run.Error = nil
		// Such as event:Aircraft:B-1:MODIFY; a schedule has no object.
		if parts := strings.SplitN(run.Trigger, ":", 3); len(parts) == 3 && parts[0] != "schedule" {
			run.Trigger = parts[0] + ":" + parts[1]
		}
	}
}

// GetOpsStatus collects operational health metrics for ontology from metadata tables.
// Optional schemas that have not been migrated yet degrade gracefully to empty slices/maps.
func (s *Store) GetOpsStatus(ctx context.Context, ontology string) (*OpsStatus, error) {
	st := &OpsStatus{
		Ontology:    ontology,
		GeneratedAt: time.Now().UTC(),
		Scenarios:   map[string]int64{},
	}
	st.Indexer.Sources = []IndexerSourceStatus{}
	st.Indexer.Search = []SearchSyncStatus{}
	st.Indexer.KafkaOffsets = []KafkaOffsetStatus{}
	st.FGA.Cursors = []FGACursorStatus{}
	st.FGA.DerivedTuples = map[string]int64{}
	st.Automate.Partitions = []AutomatePartitionStatus{}
	st.Automate.StatusCounts = map[string]int64{}
	st.Automate.DeadLetterCounts = map[string]int64{}
	st.Automate.RecentRuns = []AutomateRunSummary{}
	st.Writebacks.ActionStatusCounts = map[string]int64{}
	st.Writebacks.SideEffectCounts = map[string]int64{}
	st.Writebacks.RecentAttention = []ActionWritebackSummary{}

	orgID := tenant.OrgFrom(ctx)
	_ = s.db.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0), COUNT(*) FROM edits.outbox WHERE org_id = $1 AND (ontology = $2 OR ontology = '')`, orgID, ontology).Scan(&st.Outbox.HeadID, &st.Outbox.TotalEvents)

	if rows, err := s.db.Query(ctx, `
SELECT source, cursor_ts, cursor_pk, last_full_sync, last_run_at, last_error, stats,
       full_sync_epoch, full_sync_after_pk, full_sync_started_at, full_sync_seen, cdc_lsn, cdc_slot
FROM indexer.sync_state WHERE org_id = $1 AND ontology = $2 ORDER BY source`, orgID, ontology); err == nil {
		for rows.Next() {
			var it IndexerSourceStatus
			var rawStats []byte
			if rows.Scan(&it.Source, &it.CursorTS, &it.CursorPK, &it.LastFullSync, &it.LastRunAt, &it.LastError, &rawStats,
				&it.FullSyncEpoch, &it.FullSyncAfterPK, &it.FullSyncStartedAt, &it.FullSyncSeen, &it.CDCLSN, &it.CDCSlot) == nil {
				if len(rawStats) > 0 {
					_ = json.Unmarshal(rawStats, &it.Stats)
				}
				it.Failed = it.LastError != nil && *it.LastError != ""
				st.Indexer.Sources = append(st.Indexer.Sources, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT object_type, cursor_ts, cursor_pk, last_run_at, last_error, mapping_hash
FROM indexer.search_state WHERE org_id = $1 AND ontology = $2 ORDER BY object_type`, orgID, ontology); err == nil {
		for rows.Next() {
			var it SearchSyncStatus
			if rows.Scan(&it.ObjectType, &it.CursorTS, &it.CursorPK, &it.LastRunAt, &it.LastError, &it.MappingHash) == nil {
				it.Failed = it.LastError != nil && *it.LastError != ""
				st.Indexer.Search = append(st.Indexer.Search, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT connector, topic, partition, next_offset, updated_at
FROM indexer.kafka_offset WHERE org_id = $1 AND ontology = $2 ORDER BY connector, topic, partition`, orgID, ontology); err == nil {
		for rows.Next() {
			var it KafkaOffsetStatus
			if rows.Scan(&it.Connector, &it.Topic, &it.Partition, &it.NextOffset, &it.UpdatedAt) == nil {
				st.Indexer.KafkaOffsets = append(st.Indexer.KafkaOffsets, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `SELECT name, last_id, updated_at FROM authz.sync_cursor WHERE org_id = $1 AND (name = $2 OR name = 'fga') ORDER BY name`, orgID, "fga:"+ontology); err == nil {
		for rows.Next() {
			var it FGACursorStatus
			if rows.Scan(&it.Name, &it.LastID, &it.UpdatedAt) == nil {
				it.Lag = max(0, st.Outbox.HeadID-it.LastID)
				st.FGA.Cursors = append(st.FGA.Cursors, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `SELECT object_type, COUNT(*) FROM authz.derived_tuple WHERE org_id = $1 AND ontology = $2 GROUP BY object_type ORDER BY object_type`, orgID, ontology); err == nil {
		for rows.Next() {
			var ot string
			var cnt int64
			if rows.Scan(&ot, &cnt) == nil {
				st.FGA.DerivedTuples[ot] = cnt
				st.FGA.TotalTuples += cnt
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT partition_id, last_outbox_id, lease_owner, lease_until, updated_at
FROM automate.partition_cursor WHERE org_id = $1 AND ontology = $2 ORDER BY partition_id`, orgID, ontology); err == nil {
		for rows.Next() {
			var it AutomatePartitionStatus
			if rows.Scan(&it.PartitionID, &it.LastOutboxID, &it.LeaseOwner, &it.LeaseUntil, &it.UpdatedAt) == nil {
				it.Lag = max(0, st.Outbox.HeadID-it.LastOutboxID)
				st.Automate.Partitions = append(st.Automate.Partitions, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `SELECT status, COUNT(*) FROM automate.run WHERE org_id = $1 AND ontology = $2 GROUP BY status`, orgID, ontology); err == nil {
		for rows.Next() {
			var sname string
			var cnt int64
			if rows.Scan(&sname, &cnt) == nil {
				st.Automate.StatusCounts[sname] = cnt
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `SELECT status, COUNT(*) FROM automate.dead_letter WHERE org_id = $1 AND ontology = $2 GROUP BY status`, orgID, ontology); err == nil {
		for rows.Next() {
			var sname string
			var cnt int64
			if rows.Scan(&sname, &cnt) == nil {
				st.Automate.DeadLetterCounts[sname] = cnt
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT id, automation, trigger, action_rid, status, error, ran_at
FROM automate.run WHERE org_id = $1 AND ontology = $2 ORDER BY id DESC LIMIT 20`, orgID, ontology); err == nil {
		for rows.Next() {
			var it AutomateRunSummary
			if rows.Scan(&it.ID, &it.Automation, &it.Trigger, &it.ActionRID, &it.Status, &it.Error, &it.RanAt) == nil {
				st.Automate.RecentRuns = append(st.Automate.RecentRuns, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT status, COUNT(*) FROM edits.action_run WHERE org_id = $1 AND ontology = $2 GROUP BY status`, orgID, ontology); err == nil {
		for rows.Next() {
			var sname string
			var cnt int64
			if rows.Scan(&sname, &cnt) == nil {
				st.Writebacks.ActionStatusCounts[sname] = cnt
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT s.mode || ':' || s.status, COUNT(*)
FROM edits.side_effect_run s
JOIN edits.action_run a ON a.action_rid = s.action_rid
WHERE a.org_id = $1 AND a.ontology = $2
GROUP BY s.mode, s.status`, orgID, ontology); err == nil {
		for rows.Next() {
			var key string
			var cnt int64
			if rows.Scan(&key, &cnt) == nil {
				st.Writebacks.SideEffectCounts[key] = cnt
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT action_rid, action_type, actor_id, status, workflow_id, updated_at
FROM edits.action_run
WHERE org_id = $1 AND ontology = $2 AND status IN ('WRITEBACK_PENDING', 'FAILED', 'COMPENSATING', 'COMPENSATED')
ORDER BY updated_at DESC LIMIT 20`, orgID, ontology); err == nil {
		for rows.Next() {
			var it ActionWritebackSummary
			if rows.Scan(&it.ActionRID, &it.ActionType, &it.ActorID, &it.Status, &it.WorkflowID, &it.UpdatedAt) == nil {
				st.Writebacks.RecentAttention = append(st.Writebacks.RecentAttention, it)
			}
		}
		rows.Close()
	}

	if rows, err := s.db.Query(ctx, `
SELECT status, COUNT(*) FROM edits.scenario WHERE org_id = $1 AND ontology = $2 GROUP BY status`, orgID, ontology); err == nil {
		for rows.Next() {
			var sname string
			var cnt int64
			if rows.Scan(&sname, &cnt) == nil {
				st.Scenarios[sname] = cnt
			}
		}
		rows.Close()
	}

	return st, nil
}
