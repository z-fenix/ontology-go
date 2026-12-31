package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// DefaultMaxCascadeDepth caps event-driven dataset cascade chains to prevent infinite recursion.
	DefaultMaxCascadeDepth = 8

	OrchestrationTargetPipeline        = "PIPELINE"
	OrchestrationTargetMaterialization = "MATERIALIZATION"

	OrchestrationEventPending            = "PENDING"
	OrchestrationEventDispatched         = "DISPATCHED"
	OrchestrationEventSkippedCooldown    = "SKIPPED_COOLDOWN"
	OrchestrationEventSkippedMaxDepth    = "SKIPPED_MAX_DEPTH"
	OrchestrationEventSkippedCircuitOpen = "SKIPPED_CIRCUIT_OPEN"
	OrchestrationEventFailed             = "FAILED"

	BackfillStatusPlanned   = "PLANNED"
	BackfillStatusRunning   = "RUNNING"
	BackfillStatusSucceeded = "SUCCEEDED"
	BackfillStatusFailed    = "FAILED"
	BackfillStatusCancelled = "CANCELLED"
)

// OrchestrationCycleError is returned when saving a pipeline or materialization job would create
// a cycle across Dataset -> Pipeline -> ObjectType -> Materialization -> Dataset dependencies.
type OrchestrationCycleError struct {
	Cycle []string
}

func (e *OrchestrationCycleError) Error() string {
	return fmt.Sprintf("dataset orchestration cycle detected: %s", strings.Join(e.Cycle, " -> "))
}

// IsOrchestrationCycle reports whether err is an OrchestrationCycleError.
func IsOrchestrationCycle(err error) bool {
	var ce *OrchestrationCycleError
	return errors.As(err, &ce)
}

// OrchestrationNode represents one asset in the cross-asset dataset orchestration DAG.
type OrchestrationNode struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"` // DATASET | PIPELINE | OBJECT_TYPE | MATERIALIZATION
	Name            string   `json:"name"`
	Label           string   `json:"label"`
	Status          string   `json:"status,omitempty"`
	CascadeEnabled  bool     `json:"cascadeEnabled,omitempty"`
	CooldownSeconds int      `json:"cooldownSeconds,omitempty"`
	LastSnapshotID  int64    `json:"lastSnapshotId,omitempty"`
	DependsOn       []string `json:"dependsOn,omitempty"`
}

// OrchestrationEdge connects an upstream asset to a downstream dependent asset.
type OrchestrationEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"` // READS | DEPENDS_ON | WRITES | MATERIALIZES
}

// OrchestrationGraph summarizes the cross-asset dataset orchestration topology for an ontology.
type OrchestrationGraph struct {
	Ontology        string              `json:"ontology"`
	MaxCascadeDepth int                 `json:"maxCascadeDepth"`
	Nodes           []OrchestrationNode `json:"nodes"`
	Edges           []OrchestrationEdge `json:"edges"`
}

// OrchestrationEvent is one idempotent dataset-cascade dispatch ledger row.
type OrchestrationEvent struct {
	ID                 string     `json:"id"`
	OrgID              string     `json:"orgId,omitempty"`
	Ontology           string     `json:"ontology"`
	UpstreamDataset    string     `json:"upstreamDataset"`
	UpstreamSnapshotID SnapshotID `json:"upstreamSnapshotId"`
	TargetKind         string     `json:"targetKind"` // PIPELINE | MATERIALIZATION
	TargetID           string     `json:"targetId"`
	TargetName         string     `json:"targetName"`
	CascadeDepth       int        `json:"cascadeDepth"`
	Status             string     `json:"status"`
	TriggeredRunID     string     `json:"triggeredRunId,omitempty"`
	Reason             string     `json:"reason,omitempty"`
	CreatedAt          time.Time  `json:"createdAt"`
	ProcessedAt        *time.Time `json:"processedAt,omitempty"`
}

// BackfillNodePlan describes one step in a topologically ordered backfill plan.
type BackfillNodePlan struct {
	Order        int      `json:"order"`
	TargetKind   string   `json:"targetKind"` // PIPELINE | MATERIALIZATION
	TargetID     string   `json:"targetId"`
	TargetName   string   `json:"targetName"`
	Inputs       []string `json:"inputs,omitempty"`
	Outputs      []string `json:"outputs,omitempty"`
	RunID        string   `json:"runId,omitempty"`
	Status       string   `json:"status,omitempty"` // PENDING | SUCCEEDED | FAILED | SKIPPED
	ErrorMessage string   `json:"errorMessage,omitempty"`
}

// BackfillPlanRequest asks the orchestrator to compute the downstream topological impact of a backfill.
type BackfillPlanRequest struct {
	RootDataset      string     `json:"rootDataset,omitempty"`
	TargetPipelineID string     `json:"targetPipelineId,omitempty"`
	FromSnapshotID   SnapshotID `json:"fromSnapshotId,omitempty"`
	ToSnapshotID     SnapshotID `json:"toSnapshotId,omitempty"`
	FromTime         *time.Time `json:"fromTime,omitempty"`
	ToTime           *time.Time `json:"toTime,omitempty"`
}

// BackfillPlan previews affected DAG nodes before executing a backfill.
type BackfillPlan struct {
	Ontology         string             `json:"ontology"`
	RootDataset      string             `json:"rootDataset,omitempty"`
	TargetPipelineID string             `json:"targetPipelineId,omitempty"`
	FromSnapshotID   SnapshotID         `json:"fromSnapshotId,omitempty"`
	ToSnapshotID     SnapshotID         `json:"toSnapshotId,omitempty"`
	FromTime         *time.Time         `json:"fromTime,omitempty"`
	ToTime           *time.Time         `json:"toTime,omitempty"`
	EstimatedTasks   int                `json:"estimatedTasks"`
	Nodes            []BackfillNodePlan `json:"nodes"`
}

// BackfillJob tracks a persisted topological backfill run with progress, cancel, and resume support.
type BackfillJob struct {
	ID               string             `json:"id"`
	OrgID            string             `json:"orgId,omitempty"`
	Ontology         string             `json:"ontology"`
	RootDataset      string             `json:"rootDataset,omitempty"`
	TargetPipelineID string             `json:"targetPipelineId,omitempty"`
	FromSnapshotID   SnapshotID         `json:"fromSnapshotId,omitempty"`
	ToSnapshotID     SnapshotID         `json:"toSnapshotId,omitempty"`
	FromTime         *time.Time         `json:"fromTime,omitempty"`
	ToTime           *time.Time         `json:"toTime,omitempty"`
	PlanNodes        []BackfillNodePlan `json:"planNodes"`
	CompletedNodes   []string           `json:"completedNodes"`
	FailedNode       string             `json:"failedNode,omitempty"`
	Status           string             `json:"status"`
	ProgressPct      int                `json:"progressPct"`
	TriggeredBy      string             `json:"triggeredBy,omitempty"`
	ErrorMessage     string             `json:"errorMessage,omitempty"`
	CreatedAt        time.Time          `json:"createdAt"`
	UpdatedAt        time.Time          `json:"updatedAt"`
	FinishedAt       *time.Time         `json:"finishedAt,omitempty"`
}

func normalizeDatasetDeps(deps []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(deps))
	for _, raw := range deps {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// BuildOrchestrationGraph constructs the cross-asset Dataset <-> Pipeline <-> ObjectType <-> Materialization DAG.
func BuildOrchestrationGraph(ontology string, pipelines []PipelineDefinition, mats []MaterializationJob, datasets []DatasetRecord) OrchestrationGraph {
	nodeMap := map[string]OrchestrationNode{}
	edgeSeen := map[string]bool{}
	var edges []OrchestrationEdge

	ensureNode := func(n OrchestrationNode) {
		if existing, ok := nodeMap[n.ID]; ok {
			if existing.Status == "" && n.Status != "" {
				existing.Status = n.Status
			}
			if existing.LastSnapshotID == 0 && n.LastSnapshotID != 0 {
				existing.LastSnapshotID = n.LastSnapshotID
			}
			if existing.Label == "" && n.Label != "" {
				existing.Label = n.Label
			}
			nodeMap[n.ID] = existing
			return
		}
		nodeMap[n.ID] = n
	}
	addEdge := func(from, to, kind string) {
		k := from + "|" + to + "|" + kind
		if edgeSeen[k] {
			return
		}
		edgeSeen[k] = true
		edges = append(edges, OrchestrationEdge{From: from, To: to, Kind: kind})
	}

	for _, ds := range datasets {
		ensureNode(OrchestrationNode{
			ID:             "dataset:" + ds.Name,
			Kind:           "DATASET",
			Name:           ds.Name,
			Label:          ds.DisplayName,
			LastSnapshotID: int64(ds.LastSnapshotID),
		})
	}

	for _, p := range pipelines {
		if p.DeletedInBranch {
			continue
		}
		pid := "pipeline:" + p.ID
		deps := p.EffectiveDependsOnDatasets()
		ensureNode(OrchestrationNode{
			ID:              pid,
			Kind:            "PIPELINE",
			Name:            p.APIName,
			Label:           p.DisplayName,
			Status:          p.Status,
			CascadeEnabled:  p.EffectiveCascadeEnabled(),
			CooldownSeconds: p.CooldownSeconds,
			DependsOn:       deps,
		})
		for _, dsName := range deps {
			dsID := "dataset:" + dsName
			ensureNode(OrchestrationNode{ID: dsID, Kind: "DATASET", Name: dsName, Label: dsName})
			addEdge(dsID, pid, "DEPENDS_ON")
		}
		for _, up := range p.Triggers.Upstreams {
			if !up.EffectiveEnabled() || strings.TrimSpace(up.Name) == "" {
				continue
			}
			switch strings.ToUpper(strings.TrimSpace(up.Kind)) {
			case TriggerUpstreamIcebergDataset:
				dsID := "dataset:" + strings.TrimSpace(up.Name)
				ensureNode(OrchestrationNode{ID: dsID, Kind: "DATASET", Name: strings.TrimSpace(up.Name), Label: strings.TrimSpace(up.Name)})
				addEdge(dsID, pid, "TRIGGERS_DOWNSTREAM")
			case TriggerUpstreamObjectType:
				otID := "objectType:" + strings.TrimSpace(up.Name)
				ensureNode(OrchestrationNode{ID: otID, Kind: "OBJECT_TYPE", Name: strings.TrimSpace(up.Name), Label: strings.TrimSpace(up.Name)})
				addEdge(otID, pid, "TRIGGERS_DOWNSTREAM")
			}
		}
		for _, outDS := range p.OutputDatasets() {
			dsID := "dataset:" + outDS
			ensureNode(OrchestrationNode{ID: dsID, Kind: "DATASET", Name: outDS, Label: outDS})
			addEdge(pid, dsID, "WRITES")
		}
		for _, n := range p.Nodes {
			if n.Kind == NodeOutput && strings.TrimSpace(n.Config.TargetObjectType) != "" {
				ot := strings.TrimSpace(n.Config.TargetObjectType)
				otID := "objectType:" + ot
				ensureNode(OrchestrationNode{ID: otID, Kind: "OBJECT_TYPE", Name: ot, Label: ot})
				addEdge(pid, otID, "WRITES")
			}
		}
	}

	for _, m := range mats {
		mid := "materialization:" + m.ID
		ensureNode(OrchestrationNode{
			ID:              mid,
			Kind:            "MATERIALIZATION",
			Name:            m.ObjectType + "->" + m.DatasetName,
			Label:           m.ObjectType + " → " + m.DatasetName,
			Status:          m.Status,
			CascadeEnabled:  m.EffectiveCascadeEnabled(),
			CooldownSeconds: m.CooldownSeconds,
			LastSnapshotID:  int64(m.LastSnapshotID),
			DependsOn:       m.DependsOnDatasets,
		})
		if m.ObjectType != "" {
			otID := "objectType:" + m.ObjectType
			ensureNode(OrchestrationNode{ID: otID, Kind: "OBJECT_TYPE", Name: m.ObjectType, Label: m.ObjectType})
			addEdge(otID, mid, "MATERIALIZES")
		}
		for _, dsName := range normalizeDatasetDeps(m.DependsOnDatasets) {
			dsID := "dataset:" + dsName
			ensureNode(OrchestrationNode{ID: dsID, Kind: "DATASET", Name: dsName, Label: dsName})
			addEdge(dsID, mid, "DEPENDS_ON")
		}
		if m.DatasetName != "" {
			dsID := "dataset:" + m.DatasetName
			ensureNode(OrchestrationNode{ID: dsID, Kind: "DATASET", Name: m.DatasetName, Label: m.DatasetName})
			addEdge(mid, dsID, "WRITES")
		}
	}

	nodes := make([]OrchestrationNode, 0, len(nodeMap))
	for _, n := range nodeMap {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})

	return OrchestrationGraph{
		Ontology:        ontology,
		MaxCascadeDepth: DefaultMaxCascadeDepth,
		Nodes:           nodes,
		Edges:           edges,
	}
}

// DetectOrchestrationCycle validates that the combined Dataset -> Pipeline -> ObjectType -> Materialization -> Dataset
// graph is strictly acyclic. Returns *OrchestrationCycleError on any cycle.
func DetectOrchestrationCycle(ontology string, pipelines []PipelineDefinition, mats []MaterializationJob) error {
	graph := BuildOrchestrationGraph(ontology, pipelines, mats, nil)
	adj := map[string][]string{}
	for _, e := range graph.Edges {
		adj[e.From] = append(adj[e.From], e.To)
	}
	color := map[string]int{} // 0=unvisited, 1=visiting, 2=visited
	var dfs func(cur string, stack []string) []string
	dfs = func(cur string, stack []string) []string {
		color[cur] = 1
		for _, next := range adj[cur] {
			switch color[next] {
			case 1:
				startIdx := 0
				for i, s := range stack {
					if s == next {
						startIdx = i
						break
					}
				}
				return append(append([]string(nil), stack[startIdx:]...), next)
			case 0:
				if cyc := dfs(next, append(stack, next)); len(cyc) > 0 {
					return cyc
				}
			}
		}
		color[cur] = 2
		return nil
	}
	for _, n := range graph.Nodes {
		if color[n.ID] == 0 {
			if cyc := dfs(n.ID, []string{n.ID}); len(cyc) > 0 {
				return &OrchestrationCycleError{Cycle: cyc}
			}
		}
	}
	return nil
}

// OrchestrationStore persists idempotent orchestration cascade events and backfill jobs under PG 19 RLS.
type OrchestrationStore interface {
	EnqueueEvent(ctx context.Context, ev OrchestrationEvent) (inserted bool, err error)
	ListEvents(ctx context.Context, ontology, status string, limit int) ([]OrchestrationEvent, error)
	UpdateEventStatus(ctx context.Context, id, status, triggeredRunID, reason string) error
	LastDispatchedAt(ctx context.Context, ontology, targetKind, targetID string) (*time.Time, error)

	InsertBackfillJob(ctx context.Context, job BackfillJob) (*BackfillJob, error)
	GetBackfillJob(ctx context.Context, ontology, jobID string) (*BackfillJob, error)
	ListBackfillJobs(ctx context.Context, ontology string, limit int) ([]BackfillJob, error)
	UpdateBackfillJob(ctx context.Context, job BackfillJob) (*BackfillJob, error)
}

// PGOrchestrationStore implements OrchestrationStore backed by PostgreSQL 19 with strict RLS.
type PGOrchestrationStore struct {
	Pool *pgxpool.Pool
}

// NewPGOrchestrationStore creates a PostgreSQL-backed OrchestrationStore.
func NewPGOrchestrationStore(pool *pgxpool.Pool) *PGOrchestrationStore {
	return &PGOrchestrationStore{Pool: pool}
}

func (s *PGOrchestrationStore) EnqueueEvent(ctx context.Context, ev OrchestrationEvent) (inserted bool, err error) {
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		inserted, err = enqueueEvent(ctx, tx, ev)
		return err
	})
	return inserted, err
}

func enqueueEvent(ctx context.Context, tx pgx.Tx, ev OrchestrationEvent) (inserted bool, err error) {
	if ev.ID == "" {
		ev.ID = "oev_" + uuid.NewString()[:16]
	}
	if ev.Status == "" {
		ev.Status = OrchestrationEventPending
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO pipeline.orchestration_event (
  id, org_id, ontology, upstream_dataset, upstream_snapshot_id,
  target_kind, target_id, target_name, cascade_depth, status,
  triggered_run_id, reason, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
ON CONFLICT (org_id, upstream_dataset, upstream_snapshot_id, target_kind, target_id) DO NOTHING`,
		ev.ID, tenant.OrgFrom(ctx), ev.Ontology, ev.UpstreamDataset, int64(ev.UpstreamSnapshotID),
		ev.TargetKind, ev.TargetID, ev.TargetName, ev.CascadeDepth, ev.Status,
		ev.TriggeredRunID, ev.Reason,
	)
	return tag.RowsAffected() > 0, err
}

func (s *PGOrchestrationStore) ListEvents(ctx context.Context, ontology, status string, limit int) ([]OrchestrationEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	out := []OrchestrationEvent{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, upstream_dataset, upstream_snapshot_id,
       target_kind, target_id, target_name, cascade_depth, status,
       triggered_run_id, reason, created_at, processed_at
FROM pipeline.orchestration_event
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR status = $3)
ORDER BY created_at DESC, id DESC
LIMIT $4`, orgID, ontology, strings.ToUpper(strings.TrimSpace(status)), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev OrchestrationEvent
			var snap int64
			if err := rows.Scan(
				&ev.ID, &ev.OrgID, &ev.Ontology, &ev.UpstreamDataset, &snap,
				&ev.TargetKind, &ev.TargetID, &ev.TargetName, &ev.CascadeDepth, &ev.Status,
				&ev.TriggeredRunID, &ev.Reason, &ev.CreatedAt, &ev.ProcessedAt,
			); err != nil {
				return err
			}
			ev.UpstreamSnapshotID = SnapshotID(snap)
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGOrchestrationStore) UpdateEventStatus(ctx context.Context, id, status, triggeredRunID, reason string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE pipeline.orchestration_event
SET status = $3,
    triggered_run_id = CASE WHEN $4 <> '' THEN $4 ELSE triggered_run_id END,
    reason = $5,
    processed_at = now()
WHERE org_id = $1 AND id = $2`, orgID, id, status, triggeredRunID, reason)
		return err
	})
}

func (s *PGOrchestrationStore) LastDispatchedAt(ctx context.Context, ontology, targetKind, targetID string) (*time.Time, error) {
	orgID := tenant.OrgFrom(ctx)
	var ts *time.Time
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT MAX(processed_at)
FROM pipeline.orchestration_event
WHERE org_id = $1 AND ontology = $2 AND target_kind = $3 AND target_id = $4 AND status = 'DISPATCHED'`,
			orgID, ontology, targetKind, targetID).Scan(&ts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return ts, err
}

func (s *PGOrchestrationStore) InsertBackfillJob(ctx context.Context, job BackfillJob) (*BackfillJob, error) {
	if job.ID == "" {
		job.ID = "bfj_" + uuid.NewString()[:16]
	}
	orgID := tenant.OrgFrom(ctx)
	job.OrgID = orgID
	if job.Status == "" {
		job.Status = BackfillStatusPlanned
	}
	if job.PlanNodes == nil {
		job.PlanNodes = []BackfillNodePlan{}
	}
	if job.CompletedNodes == nil {
		job.CompletedNodes = []string{}
	}
	planRaw, _ := json.Marshal(job.PlanNodes)
	compRaw, _ := json.Marshal(job.CompletedNodes)

	var saved BackfillJob
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO pipeline.backfill_job (
  id, org_id, ontology, root_dataset, target_pipeline_id,
  from_snapshot_id, to_snapshot_id, from_time, to_time,
  plan_nodes, completed_nodes, failed_node, status, progress_pct,
  triggered_by, error_message, created_at, updated_at, finished_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11::jsonb,$12,$13,$14,$15,$16,now(),now(),$17)
RETURNING id, org_id, ontology, root_dataset, target_pipeline_id,
          from_snapshot_id, to_snapshot_id, from_time, to_time,
          plan_nodes, completed_nodes, failed_node, status, progress_pct,
          triggered_by, error_message, created_at, updated_at, finished_at`,
			job.ID, orgID, job.Ontology, job.RootDataset, job.TargetPipelineID,
			int64(job.FromSnapshotID), int64(job.ToSnapshotID), job.FromTime, job.ToTime,
			string(planRaw), string(compRaw), job.FailedNode, job.Status, job.ProgressPct,
			job.TriggeredBy, job.ErrorMessage, job.FinishedAt,
		)
		var serr error
		saved, serr = scanBackfillJob(row)
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *PGOrchestrationStore) GetBackfillJob(ctx context.Context, ontology, jobID string) (*BackfillJob, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *BackfillJob
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, root_dataset, target_pipeline_id,
       from_snapshot_id, to_snapshot_id, from_time, to_time,
       plan_nodes, completed_nodes, failed_node, status, progress_pct,
       triggered_by, error_message, created_at, updated_at, finished_at
FROM pipeline.backfill_job
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, jobID)
		j, err := scanBackfillJob(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = &j
		return nil
	})
	return out, err
}

func (s *PGOrchestrationStore) ListBackfillJobs(ctx context.Context, ontology string, limit int) ([]BackfillJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	orgID := tenant.OrgFrom(ctx)
	out := []BackfillJob{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, root_dataset, target_pipeline_id,
       from_snapshot_id, to_snapshot_id, from_time, to_time,
       plan_nodes, completed_nodes, failed_node, status, progress_pct,
       triggered_by, error_message, created_at, updated_at, finished_at
FROM pipeline.backfill_job
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC
LIMIT $3`, orgID, ontology, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j, err := scanBackfillJob(rows)
			if err != nil {
				return err
			}
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGOrchestrationStore) UpdateBackfillJob(ctx context.Context, job BackfillJob) (*BackfillJob, error) {
	orgID := tenant.OrgFrom(ctx)
	planRaw, _ := json.Marshal(job.PlanNodes)
	compRaw, _ := json.Marshal(job.CompletedNodes)
	var saved BackfillJob
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE pipeline.backfill_job
SET plan_nodes      = $3::jsonb,
    completed_nodes = $4::jsonb,
    failed_node     = $5,
    status          = $6,
    progress_pct    = $7,
    error_message   = $8,
    updated_at      = now(),
    finished_at     = $9
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, ontology, root_dataset, target_pipeline_id,
          from_snapshot_id, to_snapshot_id, from_time, to_time,
          plan_nodes, completed_nodes, failed_node, status, progress_pct,
          triggered_by, error_message, created_at, updated_at, finished_at`,
			orgID, job.ID, string(planRaw), string(compRaw), job.FailedNode,
			job.Status, job.ProgressPct, job.ErrorMessage, job.FinishedAt,
		)
		var serr error
		saved, serr = scanBackfillJob(row)
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func scanBackfillJob(r rowScanner) (BackfillJob, error) {
	var j BackfillJob
	var fromSnap, toSnap int64
	var planRaw, compRaw []byte
	if err := r.Scan(
		&j.ID, &j.OrgID, &j.Ontology, &j.RootDataset, &j.TargetPipelineID,
		&fromSnap, &toSnap, &j.FromTime, &j.ToTime,
		&planRaw, &compRaw, &j.FailedNode, &j.Status, &j.ProgressPct,
		&j.TriggeredBy, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt, &j.FinishedAt,
	); err != nil {
		return j, err
	}
	j.FromSnapshotID = SnapshotID(fromSnap)
	j.ToSnapshotID = SnapshotID(toSnap)
	_ = json.Unmarshal(planRaw, &j.PlanNodes)
	_ = json.Unmarshal(compRaw, &j.CompletedNodes)
	if j.PlanNodes == nil {
		j.PlanNodes = []BackfillNodePlan{}
	}
	if j.CompletedNodes == nil {
		j.CompletedNodes = []string{}
	}
	return j, nil
}

// ---------- In-Memory OrchestrationStore (for unit tests) ----------

type MemoryOrchestrationStore struct {
	mu       sync.RWMutex
	events   []OrchestrationEvent
	idemp    map[string]bool
	backfill map[string]BackfillJob
}

func NewMemoryOrchestrationStore() *MemoryOrchestrationStore {
	return &MemoryOrchestrationStore{
		idemp:    map[string]bool{},
		backfill: map[string]BackfillJob{},
	}
}

func (m *MemoryOrchestrationStore) EnqueueEvent(ctx context.Context, ev OrchestrationEvent) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	key := fmt.Sprintf("%s|%s|%d|%s|%s", orgID, ev.UpstreamDataset, ev.UpstreamSnapshotID, ev.TargetKind, ev.TargetID)
	if m.idemp[key] {
		return false, nil
	}
	m.idemp[key] = true
	if ev.ID == "" {
		ev.ID = "oev_" + uuid.NewString()[:16]
	}
	ev.OrgID = orgID
	if ev.Status == "" {
		ev.Status = OrchestrationEventPending
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	m.events = append(m.events, ev)
	return true, nil
}

func (m *MemoryOrchestrationStore) ListEvents(ctx context.Context, ontology, status string, limit int) ([]OrchestrationEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	status = strings.ToUpper(strings.TrimSpace(status))
	out := []OrchestrationEvent{}
	for i := len(m.events) - 1; i >= 0; i-- {
		ev := m.events[i]
		if ev.OrgID != orgID || ev.Ontology != ontology {
			continue
		}
		if status != "" && ev.Status != status {
			continue
		}
		out = append(out, ev)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MemoryOrchestrationStore) UpdateEventStatus(_ context.Context, id, status, triggeredRunID, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for i := range m.events {
		if m.events[i].ID == id {
			m.events[i].Status = status
			if triggeredRunID != "" {
				m.events[i].TriggeredRunID = triggeredRunID
			}
			m.events[i].Reason = reason
			m.events[i].ProcessedAt = &now
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryOrchestrationStore) LastDispatchedAt(ctx context.Context, ontology, targetKind, targetID string) (*time.Time, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var best *time.Time
	for _, ev := range m.events {
		if ev.OrgID == orgID && ev.Ontology == ontology && ev.TargetKind == targetKind && ev.TargetID == targetID && ev.Status == OrchestrationEventDispatched && ev.ProcessedAt != nil {
			if best == nil || ev.ProcessedAt.After(*best) {
				cp := *ev.ProcessedAt
				best = &cp
			}
		}
	}
	return best, nil
}

func (m *MemoryOrchestrationStore) InsertBackfillJob(ctx context.Context, job BackfillJob) (*BackfillJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job.ID == "" {
		job.ID = "bfj_" + uuid.NewString()[:16]
	}
	job.OrgID = tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	job.CreatedAt, job.UpdatedAt = now, now
	m.backfill[job.ID] = job
	cp := job
	return &cp, nil
}

func (m *MemoryOrchestrationStore) GetBackfillJob(ctx context.Context, ontology, jobID string) (*BackfillJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.backfill[jobID]
	if !ok || j.OrgID != tenant.OrgFrom(ctx) || j.Ontology != ontology {
		return nil, ErrNotFound
	}
	cp := j
	return &cp, nil
}

func (m *MemoryOrchestrationStore) ListBackfillJobs(ctx context.Context, ontology string, limit int) ([]BackfillJob, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var out []BackfillJob
	for _, j := range m.backfill {
		if j.OrgID == orgID && j.Ontology == ontology {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []BackfillJob{}
	}
	return out, nil
}

func (m *MemoryOrchestrationStore) UpdateBackfillJob(_ context.Context, job BackfillJob) (*BackfillJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.backfill[job.ID]; !ok {
		return nil, ErrNotFound
	}
	job.UpdatedAt = time.Now().UTC()
	m.backfill[job.ID] = job
	cp := job
	return &cp, nil
}

// ---------- Event-Driven Cascade Orchestrator & Topological Backfill Runner ----------

// Orchestrator coordinates static cross-asset cycle validation, event-driven Iceberg snapshot
// cascading with cooldown & maxCascadeDepth=8 protection, Data Health circuit-breaking, and controlled topological backfills.
type Orchestrator struct {
	Pool             *pgxpool.Pool
	Store            OrchestrationStore
	Pipelines        *Executor
	Materializations *MaterializationExecutor
	Datasets         DatasetStore
	CircuitBreaker   CircuitBreaker
	MaxCascadeDepth  int
	NowFn            func() time.Time
}

// NewOrchestrator creates an Orchestrator backed by PostgreSQL (when pool != nil) or memory.
func NewOrchestrator(pool *pgxpool.Pool, pipelines *Executor, mats *MaterializationExecutor) *Orchestrator {
	var st OrchestrationStore
	var ds DatasetStore
	var cb CircuitBreaker
	if pool != nil {
		st = NewPGOrchestrationStore(pool)
		ds = NewPGDatasetStore(pool)
		cb = NewPGCircuitBreaker(pool)
	} else {
		st = NewMemoryOrchestrationStore()
		if pipelines != nil && pipelines.Datasets != nil {
			ds = pipelines.Datasets
		}
	}
	return &Orchestrator{
		Pool:             pool,
		Store:            st,
		Pipelines:        pipelines,
		Materializations: mats,
		Datasets:         ds,
		CircuitBreaker:   cb,
		MaxCascadeDepth:  DefaultMaxCascadeDepth,
	}
}

func (o *Orchestrator) maxDepth() int {
	if o != nil && o.MaxCascadeDepth > 0 {
		return o.MaxCascadeDepth
	}
	return DefaultMaxCascadeDepth
}

func (o *Orchestrator) nowUTC() time.Time {
	if o != nil && o.NowFn != nil {
		return o.NowFn().UTC()
	}
	return time.Now().UTC()
}

func (o *Orchestrator) loadAssets(ctx context.Context, ontology string) ([]PipelineDefinition, []MaterializationJob, []DatasetRecord, error) {
	var pipes []PipelineDefinition
	var mats []MaterializationJob
	var dsets []DatasetRecord
	if o.Pipelines != nil && o.Pipelines.Store != nil {
		var err error
		pipes, err = o.Pipelines.Store.ListDefinitions(ctx, ontology)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if o.Materializations != nil && o.Materializations.Store != nil {
		var err error
		mats, err = o.Materializations.Store.ListJobs(ctx, ontology)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if o.Datasets != nil {
		var err error
		dsets, err = o.Datasets.ListDatasets(ctx, ontology)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return pipes, mats, dsets, nil
}

// ValidatePipelineCandidate checks that adding/updating candidate does not introduce a cross-asset cycle.
func (o *Orchestrator) ValidatePipelineCandidate(ctx context.Context, candidate PipelineDefinition) error {
	pipes, mats, _, err := o.loadAssets(ctx, candidate.Ontology)
	if err != nil {
		return err
	}
	replaced := false
	for i := range pipes {
		if (candidate.ID != "" && pipes[i].ID == candidate.ID) || pipes[i].APIName == candidate.APIName {
			pipes[i] = candidate
			replaced = true
			break
		}
	}
	if !replaced {
		pipes = append(pipes, candidate)
	}
	return DetectOrchestrationCycle(candidate.Ontology, pipes, mats)
}

// ValidateMaterializationCandidate checks that adding/updating candidate does not introduce a cross-asset cycle.
func (o *Orchestrator) ValidateMaterializationCandidate(ctx context.Context, candidate MaterializationJob) error {
	pipes, mats, _, err := o.loadAssets(ctx, candidate.Ontology)
	if err != nil {
		return err
	}
	replaced := false
	for i := range mats {
		if candidate.ID != "" && mats[i].ID == candidate.ID {
			mats[i] = candidate
			replaced = true
			break
		}
	}
	if !replaced {
		mats = append(mats, candidate)
	}
	return DetectOrchestrationCycle(candidate.Ontology, pipes, mats)
}

// Graph returns the full cross-asset orchestration DAG for an ontology.
func (o *Orchestrator) Graph(ctx context.Context, ontology string) (*OrchestrationGraph, error) {
	pipes, mats, dsets, err := o.loadAssets(ctx, ontology)
	if err != nil {
		return nil, err
	}
	g := BuildOrchestrationGraph(ontology, pipes, mats, dsets)
	g.MaxCascadeDepth = o.maxDepth()
	return &g, nil
}

// OnDatasetSnapshotCommitted enqueues idempotent cascade orchestration events for every active
// downstream pipeline and materialization job that depends on datasetName. A pipeline with a trigger on the dataset
// is left to ReconcileTriggerSubscriptions, which knows the branch and the debounce of the trigger.
func (o *Orchestrator) OnDatasetSnapshotCommitted(ctx context.Context, ontology, datasetName string, snapshotID int64, cascadeDepth int) (int, error) {
	if o == nil || o.Store == nil || strings.TrimSpace(datasetName) == "" || snapshotID <= 0 {
		return 0, nil
	}
	pipes, mats, _, err := o.loadAssets(ctx, ontology)
	if err != nil {
		return 0, err
	}
	enqueued := 0
	for _, p := range pipes {
		if p.Status != "ACTIVE" || !p.EffectiveCascadeEnabled() || p.triggeredByDataset(datasetName) {
			continue
		}
		matched := false
		for _, dep := range p.EffectiveDependsOnDatasets() {
			if dep == datasetName {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		inserted, err := o.Store.EnqueueEvent(ctx, OrchestrationEvent{
			Ontology:           ontology,
			UpstreamDataset:    datasetName,
			UpstreamSnapshotID: SnapshotID(snapshotID),
			TargetKind:         OrchestrationTargetPipeline,
			TargetID:           p.ID,
			TargetName:         p.APIName,
			CascadeDepth:       cascadeDepth,
			Status:             OrchestrationEventPending,
		})
		if err != nil {
			return enqueued, err
		}
		if inserted {
			enqueued++
		}
	}
	for _, m := range mats {
		if m.Status != MaterializationStatusActive || !m.EffectiveCascadeEnabled() {
			continue
		}
		matched := false
		for _, dep := range normalizeDatasetDeps(m.DependsOnDatasets) {
			if dep == datasetName {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		inserted, err := o.Store.EnqueueEvent(ctx, OrchestrationEvent{
			Ontology:           ontology,
			UpstreamDataset:    datasetName,
			UpstreamSnapshotID: SnapshotID(snapshotID),
			TargetKind:         OrchestrationTargetMaterialization,
			TargetID:           m.ID,
			TargetName:         m.ObjectType + "->" + m.DatasetName,
			CascadeDepth:       cascadeDepth,
			Status:             OrchestrationEventPending,
		})
		if err != nil {
			return enqueued, err
		}
		if inserted {
			enqueued++
		}
	}
	return enqueued, nil
}

// ProcessPendingEvents claims and dispatches pending cascade events for ont while enforcing
// maxCascadeDepth (default 8) and target cooldownSeconds.
func (o *Orchestrator) ProcessPendingEvents(ctx context.Context, ont *spec.CompiledOntology) (int, error) {
	if o == nil || o.Store == nil || ont == nil {
		return 0, nil
	}
	// Also synchronize any new dataset snapshots written out-of-band (e.g. directly by pipeline-runner)
	// and reconcile multi-replica debounced pipeline.trigger_subscription rows.
	if o.Datasets != nil {
		if dsets, err := o.Datasets.ListDatasets(ctx, ont.APIName); err == nil {
			for _, ds := range dsets {
				if int64(ds.LastSnapshotID) > 0 {
					_, _ = o.OnDatasetSnapshotCommitted(ctx, ont.APIName, ds.Name, int64(ds.LastSnapshotID), 0)
				}
			}
		}
	}
	if _, err := o.ReconcileTriggerSubscriptions(ctx, ont); err != nil {
		slog.WarnContext(ctx, "pipeline triggers were not evaluated, the next poll tries again", "ontology", ont.APIName, "err", err)
	}

	pending, err := o.Store.ListEvents(ctx, ont.APIName, OrchestrationEventPending, 100)
	if err != nil {
		return 0, err
	}
	if len(pending) == 0 {
		return 0, nil
	}
	// Process oldest first (ListEvents returns DESC).
	for i, j := 0, len(pending)-1; i < j; i, j = i+1, j-1 {
		pending[i], pending[j] = pending[j], pending[i]
	}

	var mats []MaterializationJob
	if o.Materializations != nil && o.Materializations.Store != nil {
		mats, _ = o.Materializations.Store.ListJobs(ctx, ont.APIName)
	}

	dispatched := 0
	for _, ev := range pending {
		if ev.CascadeDepth >= o.maxDepth() {
			_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventSkippedMaxDepth, "",
				fmt.Sprintf("cascade depth %d reached maxCascadeDepth (%d)", ev.CascadeDepth, o.maxDepth()))
			continue
		}
		actor := fmt.Sprintf("cascade:%s@%d:d%d", ev.UpstreamDataset, ev.UpstreamSnapshotID, ev.CascadeDepth+1)
		switch ev.TargetKind {
		case OrchestrationTargetPipeline:
			if o.Pipelines == nil || o.Pipelines.Store == nil {
				_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", "pipeline executor not configured")
				continue
			}
			def, err := o.Pipelines.Store.GetDefinition(ctx, ont.APIName, ev.TargetID)
			if err != nil {
				_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", err.Error())
				continue
			}
			if o.CircuitBreaker != nil {
				upOTs := ResolveUpstreamObjectTypesForPipeline(ont, def, mats)
				blk, cerr := o.CircuitBreaker.CheckAndConsume(ctx, ont.APIName, upOTs, ev.TargetKind, ev.TargetID, ev.ID)
				if cerr != nil {
					_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", "circuit breaker check failed: "+cerr.Error())
					continue
				}
				if blk.Blocked {
					metrics.CountPipelineCircuitOpenBlock(tenant.OrgFrom(ctx), ont.APIName, ev.TargetKind, def.APIName, blk.ObjectType)
					_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventSkippedCircuitOpen, "",
						fmt.Sprintf("data health circuit open on %s (%s): %s", blk.ObjectType, blk.CheckName, blk.Message))
					continue
				}
			}
			if def.CooldownSeconds > 0 {
				lastTS, _ := o.Store.LastDispatchedAt(ctx, ont.APIName, ev.TargetKind, ev.TargetID)
				if lastTS != nil && o.nowUTC().Sub(*lastTS) < time.Duration(def.CooldownSeconds)*time.Second {
					_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventSkippedCooldown, "",
						fmt.Sprintf("cooldown %ds active since %s", def.CooldownSeconds, lastTS.Format(time.RFC3339)))
					continue
				}
			}
			run, err := o.Pipelines.TryRun(ctx, ont, def, actor)
			if errors.Is(err, ErrRunning) {
				// Leave PENDING for the next poll tick while the target pipeline finishes.
				continue
			}
			if err != nil && run == nil {
				_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", err.Error())
				continue
			}
			runID := ""
			if run != nil {
				runID = run.ID
			}
			_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventDispatched, runID, "")
			dispatched++

		case OrchestrationTargetMaterialization:
			if o.Materializations == nil || o.Materializations.Store == nil {
				_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", "materialization executor not configured")
				continue
			}
			job, err := o.Materializations.Store.GetJob(ctx, ont.APIName, ev.TargetID)
			if err != nil {
				_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", err.Error())
				continue
			}
			if o.CircuitBreaker != nil {
				upOTs := ResolveUpstreamObjectTypesForMaterialization(ont, job, mats)
				blk, cerr := o.CircuitBreaker.CheckAndConsume(ctx, ont.APIName, upOTs, ev.TargetKind, ev.TargetID, ev.ID)
				if cerr != nil {
					_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, "", "circuit breaker check failed: "+cerr.Error())
					continue
				}
				if blk.Blocked {
					metrics.CountPipelineCircuitOpenBlock(tenant.OrgFrom(ctx), ont.APIName, ev.TargetKind, job.ObjectType+"->"+job.DatasetName, blk.ObjectType)
					_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventSkippedCircuitOpen, "",
						fmt.Sprintf("data health circuit open on %s (%s): %s", blk.ObjectType, blk.CheckName, blk.Message))
					continue
				}
			}
			if job.CooldownSeconds > 0 {
				lastTS, _ := o.Store.LastDispatchedAt(ctx, ont.APIName, ev.TargetKind, ev.TargetID)
				if lastTS != nil && o.nowUTC().Sub(*lastTS) < time.Duration(job.CooldownSeconds)*time.Second {
					_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventSkippedCooldown, "",
						fmt.Sprintf("cooldown %ds active since %s", job.CooldownSeconds, lastTS.Format(time.RFC3339)))
					continue
				}
			}
			run, err := o.Materializations.RunJob(ctx, ont, job, actor)
			if err != nil {
				runID := ""
				if run != nil {
					runID = run.ID
				}
				_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventFailed, runID, err.Error())
				continue
			}
			runID := ""
			if run != nil {
				runID = run.ID
				if int64(run.SnapshotID) > 0 {
					_, _ = o.OnDatasetSnapshotCommitted(ctx, ont.APIName, job.DatasetName, int64(run.SnapshotID), ev.CascadeDepth+1)
				}
			}
			_ = o.Store.UpdateEventStatus(ctx, ev.ID, OrchestrationEventDispatched, runID, "")
			dispatched++
		}
	}
	return dispatched, nil
}

// PlanBackfill computes the exact downstream topological execution plan starting from
// req.RootDataset or req.TargetPipelineID without mutating any data.
func (o *Orchestrator) PlanBackfill(ctx context.Context, ontology string, req BackfillPlanRequest) (*BackfillPlan, error) {
	pipes, mats, dsets, err := o.loadAssets(ctx, ontology)
	if err != nil {
		return nil, err
	}
	graph := BuildOrchestrationGraph(ontology, pipes, mats, dsets)
	if err := DetectOrchestrationCycle(ontology, pipes, mats); err != nil {
		return nil, err
	}

	pipeByID := map[string]PipelineDefinition{}
	for _, p := range pipes {
		pipeByID["pipeline:"+p.ID] = p
		pipeByID[p.ID] = p
		pipeByID[p.APIName] = p
	}
	matByID := map[string]MaterializationJob{}
	for _, m := range mats {
		matByID["materialization:"+m.ID] = m
	}

	var startID string
	switch {
	case strings.TrimSpace(req.RootDataset) != "":
		startID = "dataset:" + strings.TrimSpace(req.RootDataset)
	case strings.TrimSpace(req.TargetPipelineID) != "":
		p, ok := pipeByID[strings.TrimSpace(req.TargetPipelineID)]
		if !ok {
			return nil, fmt.Errorf("%w: pipeline %q", ErrNotFound, req.TargetPipelineID)
		}
		startID = "pipeline:" + p.ID
	default:
		return nil, errors.New("rootDataset or targetPipelineId is required")
	}

	adj := map[string][]string{}
	for _, e := range graph.Edges {
		adj[e.From] = append(adj[e.From], e.To)
	}

	// BFS reachable subgraph from startID.
	reachable := map[string]bool{startID: true}
	queue := []string{startID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if !reachable[nxt] {
				reachable[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}

	// Kahn topological sort over reachable nodes.
	indeg := map[string]int{}
	for n := range reachable {
		indeg[n] = 0
	}
	for u := range reachable {
		for _, v := range adj[u] {
			if reachable[v] {
				indeg[v]++
			}
		}
	}
	var ready []string
	for n, deg := range indeg {
		if deg == 0 {
			ready = append(ready, n)
		}
	}
	sort.Strings(ready)

	var topo []string
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		topo = append(topo, cur)
		for _, nxt := range adj[cur] {
			if !reachable[nxt] {
				continue
			}
			indeg[nxt]--
			if indeg[nxt] == 0 {
				ready = append(ready, nxt)
				sort.Strings(ready)
			}
		}
	}

	var planNodes []BackfillNodePlan
	order := 0
	for _, nid := range topo {
		if p, ok := pipeByID[nid]; ok {
			order++
			outs := p.OutputDatasets()
			if p.TargetObjectType != "" {
				outs = append(outs, "ObjectType:"+p.TargetObjectType)
			}
			planNodes = append(planNodes, BackfillNodePlan{
				Order:      order,
				TargetKind: OrchestrationTargetPipeline,
				TargetID:   p.ID,
				TargetName: p.APIName,
				Inputs:     p.EffectiveDependsOnDatasets(),
				Outputs:    outs,
				Status:     "PENDING",
			})
		} else if m, ok := matByID[nid]; ok {
			order++
			inputs := append([]string{"ObjectType:" + m.ObjectType}, normalizeDatasetDeps(m.DependsOnDatasets)...)
			planNodes = append(planNodes, BackfillNodePlan{
				Order:      order,
				TargetKind: OrchestrationTargetMaterialization,
				TargetID:   m.ID,
				TargetName: m.ObjectType + "->" + m.DatasetName,
				Inputs:     inputs,
				Outputs:    []string{m.DatasetName},
				Status:     "PENDING",
			})
		}
	}

	return &BackfillPlan{
		Ontology:         ontology,
		RootDataset:      strings.TrimSpace(req.RootDataset),
		TargetPipelineID: strings.TrimSpace(req.TargetPipelineID),
		FromSnapshotID:   req.FromSnapshotID,
		ToSnapshotID:     req.ToSnapshotID,
		FromTime:         req.FromTime,
		ToTime:           req.ToTime,
		EstimatedTasks:   len(planNodes),
		Nodes:            planNodes,
	}, nil
}

// StartBackfill persists a BackfillJob and executes every planned node in topological order.
func (o *Orchestrator) StartBackfill(ctx context.Context, ont *spec.CompiledOntology, req BackfillPlanRequest, actor string) (*BackfillJob, error) {
	if o == nil || o.Store == nil || ont == nil {
		return nil, errors.New("orchestrator is not configured")
	}
	plan, err := o.PlanBackfill(ctx, ont.APIName, req)
	if err != nil {
		return nil, err
	}
	job, err := o.Store.InsertBackfillJob(ctx, BackfillJob{
		Ontology:         ont.APIName,
		RootDataset:      plan.RootDataset,
		TargetPipelineID: plan.TargetPipelineID,
		FromSnapshotID:   plan.FromSnapshotID,
		ToSnapshotID:     plan.ToSnapshotID,
		FromTime:         plan.FromTime,
		ToTime:           plan.ToTime,
		PlanNodes:        plan.Nodes,
		CompletedNodes:   []string{},
		Status:           BackfillStatusRunning,
		ProgressPct:      0,
		TriggeredBy:      actor,
	})
	if err != nil {
		return nil, err
	}
	return o.executeBackfillNodes(ctx, ont, job, actor)
}

// ResumeBackfill resumes a FAILED backfill job from the failed node onward without re-running completed nodes.
func (o *Orchestrator) ResumeBackfill(ctx context.Context, ont *spec.CompiledOntology, jobID, actor string) (*BackfillJob, error) {
	if o == nil || o.Store == nil || ont == nil {
		return nil, errors.New("orchestrator is not configured")
	}
	job, err := o.Store.GetBackfillJob(ctx, ont.APIName, jobID)
	if err != nil {
		return nil, err
	}
	if job.Status == BackfillStatusSucceeded {
		return job, nil
	}
	job.Status = BackfillStatusRunning
	job.FailedNode = ""
	job.ErrorMessage = ""
	job.FinishedAt = nil
	job, err = o.Store.UpdateBackfillJob(ctx, *job)
	if err != nil {
		return nil, err
	}
	return o.executeBackfillNodes(ctx, ont, job, actor)
}

// CancelBackfill marks a backfill job as CANCELLED.
func (o *Orchestrator) CancelBackfill(ctx context.Context, ontology, jobID string) (*BackfillJob, error) {
	if o == nil || o.Store == nil {
		return nil, errors.New("orchestrator is not configured")
	}
	job, err := o.Store.GetBackfillJob(ctx, ontology, jobID)
	if err != nil {
		return nil, err
	}
	if job.Status == BackfillStatusSucceeded || job.Status == BackfillStatusCancelled {
		return job, nil
	}
	now := o.nowUTC()
	job.Status = BackfillStatusCancelled
	job.FinishedAt = &now
	return o.Store.UpdateBackfillJob(ctx, *job)
}

func (o *Orchestrator) executeBackfillNodes(ctx context.Context, ont *spec.CompiledOntology, job *BackfillJob, actor string) (*BackfillJob, error) {
	doneSet := map[string]bool{}
	for _, cid := range job.CompletedNodes {
		doneSet[cid] = true
	}
	total := len(job.PlanNodes)
	if total == 0 {
		now := o.nowUTC()
		job.Status = BackfillStatusSucceeded
		job.ProgressPct = 100
		job.FinishedAt = &now
		return o.Store.UpdateBackfillJob(ctx, *job)
	}

	for i := range job.PlanNodes {
		// Check whether an external cancel arrived before starting the next topological node.
		if latest, lerr := o.Store.GetBackfillJob(ctx, ont.APIName, job.ID); lerr == nil && latest.Status == BackfillStatusCancelled {
			return latest, nil
		}
		node := &job.PlanNodes[i]
		nodeKey := node.TargetKind + ":" + node.TargetID
		if doneSet[nodeKey] {
			node.Status = "SUCCEEDED"
			continue
		}

		var runErr error
		var runID string
		bfActor := fmt.Sprintf("backfill:%s:%s", job.ID, actor)
		switch node.TargetKind {
		case OrchestrationTargetPipeline:
			if o.Pipelines == nil || o.Pipelines.Store == nil {
				runErr = errors.New("pipeline executor is not configured")
			} else {
				def, err := o.Pipelines.Store.GetDefinition(ctx, ont.APIName, node.TargetID)
				if err != nil {
					runErr = err
				} else {
					// Reset snapshot/watermark override if backfill specifies explicit snapshot range.
					cloned := *def
					if int64(job.FromSnapshotID) > 0 {
						cloned.SnapshotCursors = map[string]int64{}
					}
					run, err := o.Pipelines.Run(ctx, ont, &cloned, bfActor)
					if run != nil {
						runID = run.ID
					}
					runErr = err
				}
			}
		case OrchestrationTargetMaterialization:
			if o.Materializations == nil || o.Materializations.Store == nil {
				runErr = errors.New("materialization executor is not configured")
			} else {
				mjob, err := o.Materializations.Store.GetJob(ctx, ont.APIName, node.TargetID)
				if err != nil {
					runErr = err
				} else {
					cloned := *mjob
					if job.FromTime != nil {
						cloned.LastCursorTS = job.FromTime
					}
					run, err := o.Materializations.RunJob(ctx, ont, &cloned, bfActor)
					if run != nil {
						runID = run.ID
					}
					runErr = err
				}
			}
		}

		node.RunID = runID
		if runErr != nil {
			now := o.nowUTC()
			node.Status = "FAILED"
			node.ErrorMessage = runErr.Error()
			job.FailedNode = nodeKey
			job.Status = BackfillStatusFailed
			job.ErrorMessage = fmt.Sprintf("node %s (%s) failed: %v", node.TargetName, nodeKey, runErr)
			job.FinishedAt = &now
			slog.WarnContext(ctx, "backfill node failed", "jobId", job.ID, "node", nodeKey, "err", runErr)
			updated, _ := o.Store.UpdateBackfillJob(ctx, *job)
			if updated != nil {
				return updated, nil
			}
			return job, nil
		}

		node.Status = "SUCCEEDED"
		node.ErrorMessage = ""
		doneSet[nodeKey] = true
		job.CompletedNodes = append(job.CompletedNodes, nodeKey)
		job.ProgressPct = (len(job.CompletedNodes) * 100) / total
		job, _ = o.Store.UpdateBackfillJob(ctx, *job)
	}

	now := o.nowUTC()
	job.Status = BackfillStatusSucceeded
	job.ProgressPct = 100
	job.FailedNode = ""
	job.ErrorMessage = ""
	job.FinishedAt = &now
	return o.Store.UpdateBackfillJob(ctx, *job)
}
