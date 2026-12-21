package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

var ErrNotFound = errors.New("pipeline resource not found")

// Store persists Pipeline Builder DAG definitions, execution runs, and quarantine rows.
type Store interface {
	ListDefinitions(ctx context.Context, ontology string) ([]PipelineDefinition, error)
	GetDefinition(ctx context.Context, ontology, id string) (*PipelineDefinition, error)
	UpsertDefinition(ctx context.Context, def PipelineDefinition) (*PipelineDefinition, error)
	DeleteDefinition(ctx context.Context, ontology, id string) error

	InsertRun(ctx context.Context, run PipelineRun) error
	GetRun(ctx context.Context, ontology, runID string) (*PipelineRun, error)
	UpdateRun(ctx context.Context, run PipelineRun) error
	MarkRunCancelRequested(ctx context.Context, ontology, runID string) (*PipelineRun, error)
	UpdateDefinitionCursors(ctx context.Context, id, watermark string, snapshotCursors map[string]int64) error
	ListRuns(ctx context.Context, ontology, pipelineID string, limit int) ([]PipelineRun, error)

	InsertQuarantineRows(ctx context.Context, rows []QuarantineRow) error
	ListQuarantineRows(ctx context.Context, ontology, pipelineID, status string, limit int) ([]QuarantineRow, error)
	GetQuarantineRow(ctx context.Context, ontology, id string) (*QuarantineRow, error)
	UpdateQuarantineStatus(ctx context.Context, id, status, actor string, patchedPayload map[string]any) (*QuarantineRow, error)
}

// PGStore persists pipeline tables in PostgreSQL with strict tenant RLS enforcement.
type PGStore struct {
	Pool *pgxpool.Pool
}

// NewPGStore creates a PostgreSQL-backed pipeline Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore { return &PGStore{Pool: pool} }

func (s *PGStore) ListDefinitions(ctx context.Context, ontology string) ([]PipelineDefinition, error) {
	out := []PipelineDefinition{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, target_object_type,
       nodes, edges, schedule_cron, watermark_column, watermark_value, watermark_lookback, snapshot_cursors, status,
       created_by, created_at, updated_at
FROM pipeline.definition
WHERE ontology = $1
ORDER BY updated_at DESC`, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanDef(rows)
			if err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGStore) GetDefinition(ctx context.Context, ontology, id string) (*PipelineDefinition, error) {
	var out *PipelineDefinition
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, target_object_type,
       nodes, edges, schedule_cron, watermark_column, watermark_value, watermark_lookback, snapshot_cursors, status,
       created_by, created_at, updated_at
FROM pipeline.definition
WHERE ontology = $1 AND (id = $2 OR api_name = $2)
LIMIT 1`, ontology, id)
		d, err := scanDef(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = &d
		return nil
	})
	return out, err
}

func (s *PGStore) UpsertDefinition(ctx context.Context, def PipelineDefinition) (*PipelineDefinition, error) {
	orgID := tenant.OrgFrom(ctx)
	if def.ID == "" {
		def.ID = "pipe_" + uuid.NewString()[:16]
	}
	def.OrgID = orgID
	if def.Status == "" {
		def.Status = "ACTIVE"
	}
	if def.Nodes == nil {
		def.Nodes = []PipelineNode{}
	}
	if def.Edges == nil {
		def.Edges = []PipelineEdge{}
	}
	if def.DisplayName == "" {
		def.DisplayName = def.APIName
	}
	if def.SnapshotCursors == nil {
		def.SnapshotCursors = map[string]int64{}
	}
	nodesRaw, _ := json.Marshal(def.Nodes)
	edgesRaw, _ := json.Marshal(def.Edges)
	cursorsRaw, _ := json.Marshal(def.SnapshotCursors)

	var saved PipelineDefinition
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		row := tx.QueryRow(ctx, `
INSERT INTO pipeline.definition
  (id, org_id, ontology, api_name, display_name, description, target_object_type,
   nodes, edges, schedule_cron, watermark_column, watermark_value, watermark_lookback, snapshot_cursors, status, created_by, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,now())
ON CONFLICT (org_id, ontology, api_name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  target_object_type = EXCLUDED.target_object_type,
  nodes = EXCLUDED.nodes,
  edges = EXCLUDED.edges,
  schedule_cron = EXCLUDED.schedule_cron,
  watermark_column = EXCLUDED.watermark_column,
  watermark_value = CASE WHEN EXCLUDED.watermark_value <> '' THEN EXCLUDED.watermark_value ELSE pipeline.definition.watermark_value END,
  watermark_lookback = EXCLUDED.watermark_lookback,
  snapshot_cursors = CASE WHEN EXCLUDED.snapshot_cursors <> '{}'::jsonb THEN EXCLUDED.snapshot_cursors ELSE pipeline.definition.snapshot_cursors END,
  status = EXCLUDED.status,
  updated_at = now()
RETURNING id, org_id, ontology, api_name, display_name, description, target_object_type,
          nodes, edges, schedule_cron, watermark_column, watermark_value, watermark_lookback, snapshot_cursors, status,
          created_by, created_at, updated_at`,
			def.ID, orgID, def.Ontology, def.APIName, def.DisplayName, def.Description, def.TargetObjectType,
			nodesRaw, edgesRaw, def.ScheduleCron, def.WatermarkColumn, def.WatermarkValue, strings.TrimSpace(def.WatermarkLookback), cursorsRaw, def.Status, def.CreatedBy)
		var err error
		saved, err = scanDef(row)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *PGStore) DeleteDefinition(ctx context.Context, ontology, id string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM pipeline.definition WHERE ontology = $1 AND (id = $2 OR api_name = $2)`, ontology, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGStore) InsertRun(ctx context.Context, run PipelineRun) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error { return insertRun(ctx, tx, run) })
}

func insertRun(ctx context.Context, tx pgx.Tx, run PipelineRun) error {
	orgID := tenant.OrgFrom(ctx)
	if run.ID == "" {
		run.ID = "prun_" + uuid.NewString()[:16]
	}
	if run.NodeMetrics == nil {
		run.NodeMetrics = []NodeMetric{}
	}
	if run.QualityReport.Rules == nil {
		run.QualityReport.Rules = []RuleResult{}
	}
	if run.IcebergCommits == nil {
		run.IcebergCommits = []IcebergCommitRef{}
	}
	if run.SourceCursors == nil {
		run.SourceCursors = map[string]int64{}
	}
	nmRaw, _ := json.Marshal(run.NodeMetrics)
	qrRaw, _ := json.Marshal(run.QualityReport)
	icRaw, _ := json.Marshal(run.IcebergCommits)
	scRaw, _ := json.Marshal(run.SourceCursors)
	_, err := tx.Exec(ctx, `
INSERT INTO pipeline.run
  (id, org_id, pipeline_id, ontology, pipeline_name, mode, status, target_object_type,
   input_rows, output_rows, inserted_rows, updated_rows, warning_rows, quarantined_rows,
   compiled_sql, node_metrics, quality_report, watermark_before, watermark_after,
   error_message, triggered_by, runner_id, heartbeat_at, cancel_requested,
   iceberg_commits, source_cursors, duration_ms, started_at, finished_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)`,
		run.ID, orgID, run.PipelineID, run.Ontology, run.PipelineName, run.Mode, run.Status, run.TargetObjectType,
		run.InputRows, run.OutputRows, run.InsertedRows, run.UpdatedRows, run.WarningRows, run.QuarantinedRows,
		run.CompiledSQL, nmRaw, qrRaw, run.WatermarkBefore, run.WatermarkAfter,
		run.ErrorMessage, run.TriggeredBy, run.RunnerID, run.HeartbeatAt, run.CancelRequested,
		icRaw, scRaw, run.DurationMs, run.StartedAt, run.FinishedAt)
	return err
}

func (s *PGStore) GetRun(ctx context.Context, ontology, runID string) (*PipelineRun, error) {
	var out *PipelineRun
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, pipeline_id, ontology, pipeline_name, mode, status, target_object_type,
       input_rows, output_rows, inserted_rows, updated_rows, warning_rows, quarantined_rows,
       compiled_sql, node_metrics, quality_report, watermark_before, watermark_after,
       error_message, triggered_by, runner_id, heartbeat_at, cancel_requested,
       iceberg_commits, source_cursors, duration_ms, started_at, finished_at
FROM pipeline.run
WHERE ontology = $1 AND id = $2`, ontology, runID)
		r, err := scanRun(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = &r
		return nil
	})
	return out, err
}

func (s *PGStore) UpdateRun(ctx context.Context, run PipelineRun) error {
	if run.NodeMetrics == nil {
		run.NodeMetrics = []NodeMetric{}
	}
	if run.QualityReport.Rules == nil {
		run.QualityReport.Rules = []RuleResult{}
	}
	if run.IcebergCommits == nil {
		run.IcebergCommits = []IcebergCommitRef{}
	}
	if run.SourceCursors == nil {
		run.SourceCursors = map[string]int64{}
	}
	nmRaw, _ := json.Marshal(run.NodeMetrics)
	qrRaw, _ := json.Marshal(run.QualityReport)
	icRaw, _ := json.Marshal(run.IcebergCommits)
	scRaw, _ := json.Marshal(run.SourceCursors)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE pipeline.run
SET status = $2,
    input_rows = $3,
    output_rows = $4,
    inserted_rows = $5,
    updated_rows = $6,
    warning_rows = $7,
    quarantined_rows = $8,
    compiled_sql = CASE WHEN $9 <> '' THEN $9 ELSE compiled_sql END,
    node_metrics = $10,
    quality_report = $11,
    watermark_after = CASE WHEN $12 <> '' THEN $12 ELSE watermark_after END,
    error_message = $13,
    runner_id = CASE WHEN $14 <> '' THEN $14 ELSE runner_id END,
    heartbeat_at = COALESCE($15, heartbeat_at),
    iceberg_commits = $16,
    source_cursors = $17,
    duration_ms = $18,
    finished_at = COALESCE($19, finished_at)
WHERE id = $1`,
			run.ID, run.Status, run.InputRows, run.OutputRows, run.InsertedRows, run.UpdatedRows,
			run.WarningRows, run.QuarantinedRows, run.CompiledSQL, nmRaw, qrRaw, run.WatermarkAfter,
			run.ErrorMessage, run.RunnerID, run.HeartbeatAt, icRaw, scRaw, run.DurationMs, run.FinishedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGStore) MarkRunCancelRequested(ctx context.Context, ontology, runID string) (*PipelineRun, error) {
	var out *PipelineRun
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE pipeline.run
SET cancel_requested = true,
    status = CASE WHEN status = 'QUEUED' THEN 'CANCELLED' ELSE status END,
    finished_at = CASE WHEN status = 'QUEUED' THEN now() ELSE finished_at END
WHERE ontology = $1 AND id = $2
RETURNING id, org_id, pipeline_id, ontology, pipeline_name, mode, status, target_object_type,
          input_rows, output_rows, inserted_rows, updated_rows, warning_rows, quarantined_rows,
          compiled_sql, node_metrics, quality_report, watermark_before, watermark_after,
          error_message, triggered_by, runner_id, heartbeat_at, cancel_requested,
          iceberg_commits, source_cursors, duration_ms, started_at, finished_at`, ontology, runID)
		r, err := scanRun(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = &r
		return nil
	})
	return out, err
}

func (s *PGStore) UpdateDefinitionCursors(ctx context.Context, id, watermark string, snapshotCursors map[string]int64) error {
	var cursorsRaw []byte
	if len(snapshotCursors) > 0 {
		cursorsRaw, _ = json.Marshal(snapshotCursors)
	}
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE pipeline.definition
SET watermark_value = CASE WHEN $2 <> '' THEN $2 ELSE watermark_value END,
    snapshot_cursors = CASE WHEN $3::jsonb IS NOT NULL THEN snapshot_cursors || $3::jsonb ELSE snapshot_cursors END,
    updated_at = now()
WHERE id = $1`, id, watermark, nullableBytes(cursorsRaw))
		return err
	})
}

func (s *PGStore) ListRuns(ctx context.Context, ontology, pipelineID string, limit int) ([]PipelineRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []PipelineRun{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var (
			rows pgx.Rows
			err  error
		)
		if pipelineID != "" {
			rows, err = tx.Query(ctx, `
SELECT id, org_id, pipeline_id, ontology, pipeline_name, mode, status, target_object_type,
       input_rows, output_rows, inserted_rows, updated_rows, warning_rows, quarantined_rows,
       compiled_sql, node_metrics, quality_report, watermark_before, watermark_after,
       error_message, triggered_by, runner_id, heartbeat_at, cancel_requested,
       iceberg_commits, source_cursors, duration_ms, started_at, finished_at
FROM pipeline.run
WHERE ontology = $1 AND pipeline_id = $2
ORDER BY started_at DESC
LIMIT $3`, ontology, pipelineID, limit)
		} else {
			rows, err = tx.Query(ctx, `
SELECT id, org_id, pipeline_id, ontology, pipeline_name, mode, status, target_object_type,
       input_rows, output_rows, inserted_rows, updated_rows, warning_rows, quarantined_rows,
       compiled_sql, node_metrics, quality_report, watermark_before, watermark_after,
       error_message, triggered_by, runner_id, heartbeat_at, cancel_requested,
       iceberg_commits, source_cursors, duration_ms, started_at, finished_at
FROM pipeline.run
WHERE ontology = $1
ORDER BY started_at DESC
LIMIT $2`, ontology, limit)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRun(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGStore) InsertQuarantineRows(ctx context.Context, qrows []QuarantineRow) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error { return insertQuarantineRows(ctx, tx, qrows) })
}

// insertQuarantineRows stores rejected rows. A row an earlier run already left open for repair is not stored
// again, so a pipeline on a schedule does not pile up copies of the same record.
func insertQuarantineRows(ctx context.Context, tx pgx.Tx, qrows []QuarantineRow) error {
	if len(qrows) == 0 {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	batch := &pgx.Batch{}
	for _, qr := range qrows {
		if qr.ID == "" {
			qr.ID = "qrow_" + uuid.NewString()[:16]
		}
		if qr.Status == "" {
			qr.Status = "QUARANTINED"
		}
		payload, err := json.Marshal(qr.RowPayload)
		if err != nil {
			return err
		}
		batch.Queue(`
INSERT INTO pipeline.quarantine_row
  (id, org_id, pipeline_id, run_id, ontology, pipeline_name, target_object_type,
   node_id, rule_name, severity, row_pk, row_payload, failure_reason, status, created_at)
SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15
WHERE NOT EXISTS (
  SELECT 1 FROM pipeline.quarantine_row q
  WHERE q.org_id = $2 AND q.pipeline_id = $3 AND q.status = 'QUARANTINED' AND q.node_id = $8 AND q.run_id <> $4
    AND md5(q.row_payload::text) = md5(($12::jsonb)::text))`,
			qr.ID, orgID, qr.PipelineID, qr.RunID, qr.Ontology, qr.PipelineName, qr.TargetObjectType,
			qr.NodeID, qr.RuleName, string(qr.Severity), qr.RowPK, string(payload), qr.FailureReason, qr.Status, qr.CreatedAt)
	}
	return tx.SendBatch(ctx, batch).Close()
}

func (s *PGStore) ListQuarantineRows(ctx context.Context, ontology, pipelineID, status string, limit int) ([]QuarantineRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := []QuarantineRow{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, pipeline_id, run_id, ontology, pipeline_name, target_object_type,
       node_id, rule_name, severity, row_pk, row_payload, failure_reason, status,
       replayed_by, replayed_at, created_at
FROM pipeline.quarantine_row
WHERE ontology = $1
  AND ($2 = '' OR pipeline_id = $2)
  AND ($3 = '' OR status = $3)
ORDER BY created_at DESC
LIMIT $4`, ontology, pipelineID, strings.ToUpper(strings.TrimSpace(status)), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			qr, err := scanQuarantine(rows)
			if err != nil {
				return err
			}
			out = append(out, qr)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGStore) GetQuarantineRow(ctx context.Context, ontology, id string) (*QuarantineRow, error) {
	var out *QuarantineRow
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, pipeline_id, run_id, ontology, pipeline_name, target_object_type,
       node_id, rule_name, severity, row_pk, row_payload, failure_reason, status,
       replayed_by, replayed_at, created_at
FROM pipeline.quarantine_row
WHERE ontology = $1 AND id = $2`, ontology, id)
		qr, err := scanQuarantine(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = &qr
		return nil
	})
	return out, err
}

func (s *PGStore) UpdateQuarantineStatus(ctx context.Context, id, status, actor string, patchedPayload map[string]any) (*QuarantineRow, error) {
	var out QuarantineRow
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		var payloadArg []byte
		if patchedPayload != nil {
			payloadArg, _ = json.Marshal(patchedPayload)
		}
		row := tx.QueryRow(ctx, `
UPDATE pipeline.quarantine_row
SET status = $2,
    replayed_by = $3,
    replayed_at = now(),
    row_payload = COALESCE($4::jsonb, row_payload)
WHERE id = $1
RETURNING id, org_id, pipeline_id, run_id, ontology, pipeline_name, target_object_type,
          node_id, rule_name, severity, row_pk, row_payload, failure_reason, status,
          replayed_by, replayed_at, created_at`,
			id, status, actor, nullableBytes(payloadArg))
		var err error
		out, err = scanQuarantine(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDef(r rowScanner) (PipelineDefinition, error) {
	var d PipelineDefinition
	var nodesRaw, edgesRaw, cursorsRaw []byte
	if err := r.Scan(
		&d.ID, &d.OrgID, &d.Ontology, &d.APIName, &d.DisplayName, &d.Description, &d.TargetObjectType,
		&nodesRaw, &edgesRaw, &d.ScheduleCron, &d.WatermarkColumn, &d.WatermarkValue, &d.WatermarkLookback, &cursorsRaw, &d.Status,
		&d.CreatedBy, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return d, err
	}
	_ = json.Unmarshal(nodesRaw, &d.Nodes)
	_ = json.Unmarshal(edgesRaw, &d.Edges)
	_ = json.Unmarshal(cursorsRaw, &d.SnapshotCursors)
	if d.Nodes == nil {
		d.Nodes = []PipelineNode{}
	}
	if d.Edges == nil {
		d.Edges = []PipelineEdge{}
	}
	if d.SnapshotCursors == nil {
		d.SnapshotCursors = map[string]int64{}
	}
	return d, nil
}

func scanRun(r rowScanner) (PipelineRun, error) {
	var run PipelineRun
	var nmRaw, qrRaw, icRaw, scRaw []byte
	if err := r.Scan(
		&run.ID, &run.OrgID, &run.PipelineID, &run.Ontology, &run.PipelineName, &run.Mode, &run.Status, &run.TargetObjectType,
		&run.InputRows, &run.OutputRows, &run.InsertedRows, &run.UpdatedRows, &run.WarningRows, &run.QuarantinedRows,
		&run.CompiledSQL, &nmRaw, &qrRaw, &run.WatermarkBefore, &run.WatermarkAfter,
		&run.ErrorMessage, &run.TriggeredBy, &run.RunnerID, &run.HeartbeatAt, &run.CancelRequested,
		&icRaw, &scRaw, &run.DurationMs, &run.StartedAt, &run.FinishedAt,
	); err != nil {
		return run, err
	}
	_ = json.Unmarshal(nmRaw, &run.NodeMetrics)
	_ = json.Unmarshal(qrRaw, &run.QualityReport)
	_ = json.Unmarshal(icRaw, &run.IcebergCommits)
	_ = json.Unmarshal(scRaw, &run.SourceCursors)
	if run.NodeMetrics == nil {
		run.NodeMetrics = []NodeMetric{}
	}
	if run.QualityReport.Rules == nil {
		run.QualityReport.Rules = []RuleResult{}
	}
	if run.IcebergCommits == nil {
		run.IcebergCommits = []IcebergCommitRef{}
	}
	if run.SourceCursors == nil {
		run.SourceCursors = map[string]int64{}
	}
	return run, nil
}

func scanQuarantine(r rowScanner) (QuarantineRow, error) {
	var qr QuarantineRow
	var sev string
	var payloadRaw []byte
	if err := r.Scan(
		&qr.ID, &qr.OrgID, &qr.PipelineID, &qr.RunID, &qr.Ontology, &qr.PipelineName, &qr.TargetObjectType,
		&qr.NodeID, &qr.RuleName, &sev, &qr.RowPK, &payloadRaw, &qr.FailureReason, &qr.Status,
		&qr.ReplayedBy, &qr.ReplayedAt, &qr.CreatedAt,
	); err != nil {
		return qr, err
	}
	qr.Severity = QualitySeverity(sev)
	qr.RowPayload = map[string]any{}
	_ = json.Unmarshal(payloadRaw, &qr.RowPayload)
	return qr, nil
}

// MemoryStore implements Store in memory for fast unit tests.
type MemoryStore struct {
	mu         sync.RWMutex
	defs       map[string]PipelineDefinition
	runs       []PipelineRun
	quarantine map[string]QuarantineRow
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		defs:       map[string]PipelineDefinition{},
		quarantine: map[string]QuarantineRow{},
	}
}

func (m *MemoryStore) ListDefinitions(ctx context.Context, ontology string) ([]PipelineDefinition, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	out := []PipelineDefinition{}
	for _, d := range m.defs {
		if d.OrgID == org && d.Ontology == ontology {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryStore) GetDefinition(ctx context.Context, ontology, id string) (*PipelineDefinition, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	for _, d := range m.defs {
		if d.OrgID == org && d.Ontology == ontology && (d.ID == id || d.APIName == id) {
			cp := d
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpsertDefinition(ctx context.Context, def PipelineDefinition) (*PipelineDefinition, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	for k, existing := range m.defs {
		if existing.OrgID == org && existing.Ontology == def.Ontology && existing.APIName == def.APIName {
			def.ID = existing.ID
			def.CreatedAt = existing.CreatedAt
			if def.WatermarkValue == "" {
				def.WatermarkValue = existing.WatermarkValue
			}
			delete(m.defs, k)
			break
		}
	}
	if def.ID == "" {
		def.ID = "pipe_" + uuid.NewString()[:16]
		def.CreatedAt = now
	}
	def.OrgID = org
	def.UpdatedAt = now
	if def.Status == "" {
		def.Status = "ACTIVE"
	}
	m.defs[def.ID] = def
	cp := def
	return &cp, nil
}

func (m *MemoryStore) DeleteDefinition(ctx context.Context, ontology, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	for k, d := range m.defs {
		if d.OrgID == org && d.Ontology == ontology && (d.ID == id || d.APIName == id) {
			delete(m.defs, k)
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryStore) InsertRun(ctx context.Context, run PipelineRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	run.OrgID = tenant.OrgFrom(ctx)
	m.runs = append([]PipelineRun{run}, m.runs...)
	return nil
}

func (m *MemoryStore) GetRun(ctx context.Context, ontology, runID string) (*PipelineRun, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	for _, r := range m.runs {
		if r.OrgID == org && r.Ontology == ontology && r.ID == runID {
			cp := r
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpdateRun(ctx context.Context, run PipelineRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	for i, r := range m.runs {
		if r.OrgID == org && r.ID == run.ID {
			run.OrgID = org
			m.runs[i] = run
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryStore) MarkRunCancelRequested(ctx context.Context, ontology, runID string) (*PipelineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	for i, r := range m.runs {
		if r.OrgID == org && r.Ontology == ontology && r.ID == runID {
			r.CancelRequested = true
			if r.Status == "QUEUED" {
				r.Status = "CANCELLED"
				now := time.Now().UTC()
				r.FinishedAt = &now
			}
			m.runs[i] = r
			cp := r
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) UpdateDefinitionCursors(ctx context.Context, id, watermark string, snapshotCursors map[string]int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.defs[id]
	if !ok {
		return ErrNotFound
	}
	if watermark != "" {
		d.WatermarkValue = watermark
	}
	if len(snapshotCursors) > 0 {
		if d.SnapshotCursors == nil {
			d.SnapshotCursors = map[string]int64{}
		}
		for k, v := range snapshotCursors {
			d.SnapshotCursors[k] = v
		}
	}
	m.defs[id] = d
	return nil
}

func (m *MemoryStore) ListRuns(ctx context.Context, ontology, pipelineID string, limit int) ([]PipelineRun, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	out := []PipelineRun{}
	for _, r := range m.runs {
		if r.OrgID == org && r.Ontology == ontology && (pipelineID == "" || r.PipelineID == pipelineID) {
			out = append(out, r)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemoryStore) InsertQuarantineRows(ctx context.Context, rows []QuarantineRow) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	for _, r := range rows {
		r.OrgID = org
		if r.ID == "" {
			r.ID = "qrow_" + uuid.NewString()[:16]
		}
		m.quarantine[r.ID] = r
	}
	return nil
}

func (m *MemoryStore) ListQuarantineRows(ctx context.Context, ontology, pipelineID, status string, limit int) ([]QuarantineRow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	want := strings.ToUpper(strings.TrimSpace(status))
	out := []QuarantineRow{}
	for _, r := range m.quarantine {
		if r.OrgID == org && r.Ontology == ontology &&
			(pipelineID == "" || r.PipelineID == pipelineID) &&
			(want == "" || r.Status == want) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) GetQuarantineRow(ctx context.Context, ontology, id string) (*QuarantineRow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.quarantine[id]
	if !ok || r.OrgID != tenant.OrgFrom(ctx) || r.Ontology != ontology {
		return nil, ErrNotFound
	}
	cp := r
	return &cp, nil
}

func (m *MemoryStore) UpdateQuarantineStatus(ctx context.Context, id, status, actor string, patchedPayload map[string]any) (*QuarantineRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.quarantine[id]
	if !ok || r.OrgID != tenant.OrgFrom(ctx) {
		return nil, ErrNotFound
	}
	r.Status = status
	r.ReplayedBy = actor
	now := time.Now().UTC()
	r.ReplayedAt = &now
	if patchedPayload != nil {
		r.RowPayload = cloneRow(patchedPayload)
	}
	m.quarantine[id] = r
	cp := r
	return &cp, nil
}
