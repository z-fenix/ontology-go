package server

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/acme/ontology/pipeline-runner/catalog"
	"github.com/acme/ontology/pipeline-runner/engine"
)

// Server exposes the standalone pipeline-runner HTTP API, async job worker pool, heartbeats,
// zombie-run recovery, cancellation, and Prometheus /metrics endpoint.
type Server struct {
	Engine         *engine.Engine
	Catalog        *catalog.Manager
	PGDSN          string
	Token          string
	RunnerID       string
	MaxConcurrency int

	sem        chan struct{}
	jobsMu     sync.Mutex
	activeJobs map[string]context.CancelFunc

	// Prometheus counters & gauges
	jobsSucceeded atomic.Int64
	jobsFailed    atomic.Int64
	jobsCancelled atomic.Int64
	jobsBlocked   atomic.Int64
	activeCount   atomic.Int64
	icebergCommit atomic.Int64
	previewCount  atomic.Int64
}

// New constructs a configured pipeline-runner Server.
func New(eng *engine.Engine, cat *catalog.Manager, pgDSN, token, runnerID string, maxConcurrency int) *Server {
	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	if runnerID == "" {
		runnerID = "pipeline-runner"
	}
	return &Server{
		Engine:         eng,
		Catalog:        cat,
		PGDSN:          pgDSN,
		Token:          strings.TrimSpace(token),
		RunnerID:       runnerID,
		MaxConcurrency: maxConcurrency,
		sem:            make(chan struct{}, maxConcurrency),
		activeJobs:     map[string]context.CancelFunc{},
	}
}

// ReapZombieRuns marks stale RUNNING pipeline runs whose heartbeat expired as FAILED on startup.
func (s *Server) ReapZombieRuns(ctx context.Context, staleAfter time.Duration) {
	if s.PGDSN == "" {
		return
	}
	if staleAfter <= 0 {
		staleAfter = 2 * time.Minute
	}
	db, err := sql.Open("pgx", s.PGDSN)
	if err != nil {
		return
	}
	defer db.Close()
	cutoff := time.Now().UTC().Add(-staleAfter)
	res, err := db.ExecContext(ctx, `
UPDATE pipeline.run
SET status = 'FAILED',
    error_message = CASE WHEN error_message = '' THEN 'pipeline-runner terminated unexpectedly before completion (heartbeat expired)' ELSE error_message END,
    finished_at = now()
WHERE status = 'RUNNING' AND COALESCE(heartbeat_at, started_at) < $1`, cutoff)
	if err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			slog.Warn("pipeline-runner reaped stale zombie runs", "count", n)
		}
	}
}

// Handler builds the HTTP router for pipeline-runner.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handleMetrics)

	mux.HandleFunc("POST /v1/preview", s.auth(s.handlePreview))
	mux.HandleFunc("POST /v1/jobs", s.auth(s.handleSubmitJob))
	mux.HandleFunc("POST /v1/jobs/{runId}/cancel", s.auth(s.handleCancelJob))

	mux.HandleFunc("POST /v1/datasets/create", s.auth(s.handleDatasetCreate))
	mux.HandleFunc("POST /v1/datasets/drop", s.auth(s.handleDatasetDrop))
	mux.HandleFunc("POST /v1/datasets/inspect", s.auth(s.handleDatasetInspect))
	mux.HandleFunc("POST /v1/datasets/preview", s.auth(s.handleDatasetPreview))
	mux.HandleFunc("POST /v1/datasets/query", s.auth(s.handleDatasetQuery))
	mux.HandleFunc("POST /v1/datasets/timeseries-rollup", s.auth(s.handleDatasetTimeSeriesRollup))
	mux.HandleFunc("POST /v1/datasets/write", s.auth(s.handleDatasetWrite))
	mux.HandleFunc("POST /v1/datasets/branches/create", s.auth(s.handleBranchCreate))
	mux.HandleFunc("POST /v1/datasets/branches/merge", s.auth(s.handleBranchMerge))
	mux.HandleFunc("POST /v1/datasets/rollback", s.auth(s.handleDatasetRollback))
	return mux
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
				writeError(w, engine.NewAPIError(http.StatusUnauthorized, "UNAUTHORIZED", "invalid pipeline-runner bearer token"))
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"runnerId":       s.RunnerID,
		"activeJobs":     s.activeCount.Load(),
		"maxConcurrency": s.MaxConcurrency,
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	fmt.Fprintf(w, "# HELP ontology_pipeline_runner_active_jobs Currently executing DuckDB pipeline jobs.\n")
	fmt.Fprintf(w, "# TYPE ontology_pipeline_runner_active_jobs gauge\n")
	fmt.Fprintf(w, "ontology_pipeline_runner_active_jobs %d\n", s.activeCount.Load())
	fmt.Fprintf(w, "# HELP ontology_pipeline_runner_jobs_total Completed pipeline jobs by status.\n")
	fmt.Fprintf(w, "# TYPE ontology_pipeline_runner_jobs_total counter\n")
	fmt.Fprintf(w, "ontology_pipeline_runner_jobs_total{status=\"SUCCEEDED\"} %d\n", s.jobsSucceeded.Load())
	fmt.Fprintf(w, "ontology_pipeline_runner_jobs_total{status=\"FAILED\"} %d\n", s.jobsFailed.Load())
	fmt.Fprintf(w, "ontology_pipeline_runner_jobs_total{status=\"CANCELLED\"} %d\n", s.jobsCancelled.Load())
	fmt.Fprintf(w, "ontology_pipeline_runner_jobs_total{status=\"BLOCKED_BY_QUALITY\"} %d\n", s.jobsBlocked.Load())
	fmt.Fprintf(w, "# HELP ontology_pipeline_runner_iceberg_commits_total Atomic Apache Iceberg snapshot commits.\n")
	fmt.Fprintf(w, "# TYPE ontology_pipeline_runner_iceberg_commits_total counter\n")
	fmt.Fprintf(w, "ontology_pipeline_runner_iceberg_commits_total %d\n", s.icebergCommit.Load())
	fmt.Fprintf(w, "# HELP ontology_pipeline_runner_previews_total Synchronous DuckDB preview requests.\n")
	fmt.Fprintf(w, "# TYPE ontology_pipeline_runner_previews_total counter\n")
	fmt.Fprintf(w, "ontology_pipeline_runner_previews_total %d\n", s.previewCount.Load())
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var req engine.JobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	req.Mode = "PREVIEW"
	s.previewCount.Add(1)
	pCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.execute(pCtx, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res.Preview)
}

func (s *Server) handleSubmitJob(w http.ResponseWriter, r *http.Request) {
	var req engine.JobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	if req.RunID == "" {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "MISSING_RUN_ID", "runId is required"))
		return
	}
	req.Mode = "RUN"
	now := time.Now().UTC()

	jobCtx, cancel := context.WithCancel(context.Background())
	s.jobsMu.Lock()
	s.activeJobs[req.RunID] = cancel
	s.jobsMu.Unlock()

	go s.runJobAsync(jobCtx, cancel, req)

	writeJSON(w, http.StatusAccepted, engine.PipelineRun{
		ID:           req.RunID,
		OrgID:        req.OrgID,
		PipelineID:   req.Definition.ID,
		Ontology:     req.Ontology,
		PipelineName: req.Definition.APIName,
		Mode:         "RUN",
		Status:       "QUEUED",
		RunnerID:     s.RunnerID,
		HeartbeatAt:  &now,
		StartedAt:    now,
	})
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runId")
	s.jobsMu.Lock()
	cancel, ok := s.activeJobs[runID]
	s.jobsMu.Unlock()
	if ok {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"runId": runID, "cancelled": ok})
}

func (s *Server) runJobAsync(ctx context.Context, cancel context.CancelFunc, req engine.JobRequest) {
	defer func() {
		cancel()
		s.jobsMu.Lock()
		delete(s.activeJobs, req.RunID)
		s.jobsMu.Unlock()
	}()

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		s.persistTerminalStatus(req, "CANCELLED", "cancelled while queued", nil)
		s.jobsCancelled.Add(1)
		return
	}

	s.activeCount.Add(1)
	defer s.activeCount.Add(-1)

	s.updateRunHeartbeat(req.OrgID, req.RunID, "RUNNING")
	hbCtx, stopHB := context.WithCancel(context.Background())
	go func() {
		tk := time.NewTicker(5 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-tk.C:
				if s.updateRunHeartbeat(req.OrgID, req.RunID, "") {
					cancel()
					return
				}
			}
		}
	}()

	res, err := s.execute(ctx, req)
	stopHB()

	if err != nil {
		status := "FAILED"
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			status = "CANCELLED"
			s.jobsCancelled.Add(1)
		} else {
			s.jobsFailed.Add(1)
		}
		slog.Error("pipeline-runner job failed", "runId", req.RunID, "pipeline", req.Definition.APIName, "status", status, "err", err)
		s.persistTerminalStatus(req, status, err.Error(), nil)
		return
	}

	run := res.Run
	switch run.Status {
	case "BLOCKED_BY_QUALITY":
		s.jobsBlocked.Add(1)
	case "CANCELLED":
		s.jobsCancelled.Add(1)
	case "FAILED":
		s.jobsFailed.Add(1)
	default:
		s.jobsSucceeded.Add(1)
		s.icebergCommit.Add(int64(len(run.IcebergCommits)))
	}
	s.persistTerminalStatus(req, run.Status, run.ErrorMessage, res)
}

// updateRunHeartbeat touches heartbeat_at and returns true if cancel_requested was flipped to true in PG.
func (s *Server) updateRunHeartbeat(orgID, runID, setStatus string) bool {
	if s.PGDSN == "" {
		return false
	}
	db, err := sql.Open("pgx", s.PGDSN)
	if err != nil {
		return false
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	if orgID == "" {
		orgID = "default"
	}
	_, _ = tx.ExecContext(ctx, `SELECT set_config('app.current_org_id', $1, true)`, orgID)
	var cancelReq bool
	if setStatus != "" {
		_ = tx.QueryRowContext(ctx, `
UPDATE pipeline.run
SET status = CASE WHEN status = 'QUEUED' THEN $2 ELSE status END,
    runner_id = $3,
    heartbeat_at = now()
WHERE id = $1
RETURNING cancel_requested`, runID, setStatus, s.RunnerID).Scan(&cancelReq)
	} else {
		_ = tx.QueryRowContext(ctx, `
UPDATE pipeline.run
SET heartbeat_at = now()
WHERE id = $1
RETURNING cancel_requested`, runID).Scan(&cancelReq)
	}
	_ = tx.Commit()
	return cancelReq
}

func (s *Server) persistTerminalStatus(req engine.JobRequest, status, errMsg string, res *engine.RunResult) {
	if s.PGDSN == "" {
		return
	}
	db, err := sql.Open("pgx", s.PGDSN)
	if err != nil {
		slog.Error("pipeline-runner open pg for status update", "err", err)
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	orgID := req.OrgID
	if orgID == "" {
		orgID = "default"
	}
	_, _ = tx.ExecContext(ctx, `SELECT set_config('app.current_org_id', $1, true)`, orgID)

	if res == nil || res.Run == nil {
		_, _ = tx.ExecContext(ctx, `
UPDATE pipeline.run
SET status = $2, error_message = $3, runner_id = $4, heartbeat_at = now(), finished_at = now(),
    duration_ms = EXTRACT(EPOCH FROM (now() - started_at))::int * 1000
WHERE id = $1`, req.RunID, status, errMsg, s.RunnerID)
		_ = tx.Commit()
		return
	}
	run := res.Run
	nmRaw, _ := json.Marshal(run.NodeMetrics)
	qrRaw, _ := json.Marshal(run.QualityReport)
	icRaw, _ := json.Marshal(run.IcebergCommits)
	scRaw, _ := json.Marshal(run.SourceCursors)

	_, err = tx.ExecContext(ctx, `
UPDATE pipeline.run
SET status = $2,
    input_rows = $3,
    output_rows = $4,
    inserted_rows = $5,
    updated_rows = $6,
    warning_rows = $7,
    quarantined_rows = $8,
    compiled_sql = $9,
    node_metrics = $10::jsonb,
    quality_report = $11::jsonb,
    watermark_after = $12,
    error_message = $13,
    runner_id = $14,
    heartbeat_at = now(),
    iceberg_commits = $15::jsonb,
    source_cursors = $16::jsonb,
    duration_ms = $17,
    finished_at = now()
WHERE id = $1`,
		run.ID, run.Status, run.InputRows, run.OutputRows, run.InsertedRows, run.UpdatedRows,
		run.WarningRows, run.QuarantinedRows, run.CompiledSQL, string(nmRaw), string(qrRaw),
		run.WatermarkAfter, run.ErrorMessage, s.RunnerID, string(icRaw), string(scRaw), run.DurationMs)
	if err != nil {
		slog.Error("pipeline-runner update pipeline.run failed", "runId", run.ID, "err", err)
		return
	}

	// Persist per-OUTPUT branch execution stats and dataset snapshot lineage into pipeline.run_output.
	for _, o := range run.Outputs {
		oOrg := o.OrgID
		if oOrg == "" {
			oOrg = orgID
		}
		oID := o.ID
		if oID == "" {
			oID = fmt.Sprintf("prout_%s_%s", run.ID, o.NodeID)
		}
		oStatus := o.Status
		if oStatus == "" {
			oStatus = run.Status
		}
		if oStatus != "SUCCEEDED" && oStatus != "BLOCKED_BY_QUALITY" && oStatus != "FAILED" {
			oStatus = "SUCCEEDED"
		}
		oCreated := o.CreatedAt
		if oCreated.IsZero() {
			oCreated = time.Now().UTC()
		}
		if _, oerr := tx.ExecContext(ctx, `
INSERT INTO pipeline.run_output
  (id, org_id, run_id, pipeline_id, ontology, node_id, node_label, target_kind, target_name,
   dataset_branch, write_mode, snapshot_id, input_rows, output_rows, inserted_rows, updated_rows,
   quarantined_rows, status, error_message, duration_ms, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)
ON CONFLICT (org_id, run_id, node_id) DO UPDATE SET
  node_label = EXCLUDED.node_label,
  target_kind = EXCLUDED.target_kind,
  target_name = EXCLUDED.target_name,
  dataset_branch = EXCLUDED.dataset_branch,
  write_mode = EXCLUDED.write_mode,
  snapshot_id = EXCLUDED.snapshot_id,
  input_rows = EXCLUDED.input_rows,
  output_rows = EXCLUDED.output_rows,
  inserted_rows = EXCLUDED.inserted_rows,
  updated_rows = EXCLUDED.updated_rows,
  quarantined_rows = EXCLUDED.quarantined_rows,
  status = EXCLUDED.status,
  error_message = EXCLUDED.error_message,
  duration_ms = EXCLUDED.duration_ms`,
			oID, oOrg, run.ID, run.PipelineID, run.Ontology, o.NodeID, o.NodeLabel, o.TargetKind, o.TargetName,
			o.DatasetBranch, o.WriteMode, int64(o.SnapshotID), o.InputRows, o.OutputRows, o.InsertedRows, o.UpdatedRows,
			o.QuarantinedRows, oStatus, o.ErrorMessage, o.DurationMs, oCreated); oerr != nil {
			slog.Error("pipeline-runner upsert pipeline.run_output failed", "runId", run.ID, "nodeId", o.NodeID, "err", oerr)
		}
	}

	// Persist any rows quarantined by AIP_LOGIC or EXPECTATIONS nodes inside pipeline-runner.
	for _, qr := range res.QuarantineRows {
		payloadRaw, merr := json.Marshal(qr.RowPayload)
		if merr != nil {
			continue
		}
		qOrg := qr.OrgID
		if qOrg == "" {
			qOrg = orgID
		}
		qStatus := qr.Status
		if qStatus == "" {
			qStatus = "QUARANTINED"
		}
		qSev := qr.Severity
		if qSev == "" {
			qSev = "QUARANTINE"
		}
		qCreated := qr.CreatedAt
		if qCreated.IsZero() {
			qCreated = time.Now().UTC()
		}
		_, _ = tx.ExecContext(ctx, `
INSERT INTO pipeline.quarantine_row
  (id, org_id, pipeline_id, run_id, ontology, pipeline_name, target_object_type,
   node_id, rule_name, severity, row_pk, row_payload, failure_reason, status, created_at)
SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15
WHERE NOT EXISTS (
  SELECT 1 FROM pipeline.quarantine_row q
  WHERE q.org_id = $2 AND q.pipeline_id = $3 AND q.status = 'QUARANTINED' AND q.node_id = $8 AND q.run_id <> $4
    AND md5(q.row_payload::text) = md5(($12::jsonb)::text))
ON CONFLICT (id) DO NOTHING`,
			qr.ID, qOrg, qr.PipelineID, qr.RunID, qr.Ontology, qr.PipelineName, qr.TargetObjectType,
			qr.NodeID, qr.RuleName, qSev, qr.RowPK, string(payloadRaw), qr.FailureReason, qStatus, qCreated)
	}

	// Update dataset last_snapshot_id & pipeline definition cursors on success.
	if run.Status == "SUCCEEDED" {
		if err := saveProgress(ctx, tx, req, res.Progress); err != nil {
			_ = tx.Rollback()
			slog.Error("pipeline-runner save watermark failed", "runId", run.ID, "err", err)
			s.persistTerminalStatus(req, "FAILED", "the rows were written, but the watermark was not saved, so the next run reads them again: "+err.Error(), nil)
			return
		}
		for _, c := range run.IcebergCommits {
			_, _ = tx.ExecContext(ctx, `
UPDATE pipeline.dataset
SET last_snapshot_id = $3::bigint, last_run_id = $4, updated_at = now(),
    branch_snapshots = branch_snapshots || jsonb_build_object($5::text, $3::bigint::text)
WHERE org_id = $6 AND ontology = $1 AND name = $2`, req.Ontology, c.Dataset, int64(c.SnapshotID), run.ID, c.Branch, orgID)
		}
		if len(run.SourceCursors) > 0 {
			_, _ = tx.ExecContext(ctx, `
UPDATE pipeline.definition
SET snapshot_cursors = snapshot_cursors || $2::jsonb, updated_at = now()
WHERE id = $1`, req.Definition.ID, string(scRaw))
		}
	}
	if err := tx.Commit(); err != nil {
		slog.Error("pipeline-runner save run failed", "runId", run.ID, "err", err)
	}
}

// --- Dataset catalog endpoints ---

func (s *Server) requireCatalog(w http.ResponseWriter) bool {
	if s.Catalog == nil {
		writeError(w, engine.NewAPIError(http.StatusServiceUnavailable, "ICEBERG_UNAVAILABLE", "iceberg catalog is not configured"))
		return false
	}
	return true
}

func (s *Server) handleDatasetCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	loc, err := s.Catalog.CreateDataset(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dataset": req.Dataset, "namespace": req.Namespace, "warehouseLocation": loc})
}

func (s *Server) handleDatasetDrop(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	if err := s.Catalog.DropDataset(r.Context(), req.Namespace, req.Dataset); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dropped": req.Dataset})
}

func (s *Server) handleDatasetInspect(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	res, err := s.Catalog.InspectDataset(r.Context(), req.Namespace, req.Dataset)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDatasetPreview(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	if req.Limit <= 0 || req.Limit > 500 {
		req.Limit = 50
	}
	res, err := s.Catalog.ScanDataset(r.Context(), req.Namespace, req.Dataset, req.Branch, int64(req.SnapshotID), req.Limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDatasetQuery(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetQueryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	res, err := s.Engine.QueryDataset(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDatasetTimeSeriesRollup(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.TimeSeriesRollupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	res, err := s.Engine.TimeSeriesRollupDataset(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDatasetWrite(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetWriteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	if strings.TrimSpace(req.Namespace) == "" || strings.TrimSpace(req.Dataset) == "" {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "namespace and dataset are required"))
		return
	}
	if req.Branch == "" {
		req.Branch = "main"
	}
	snapID, written, err := s.Catalog.WriteRowsWithOptions(
		r.Context(),
		req.OrgID, req.Ontology, req.Namespace, req.Dataset,
		req.Branch, req.Mode, req.SchemaEvolution, req.RunID,
		req.Columns, req.ColumnTypes, req.Rows,
		engine.IcebergWriteOptions{
			MergeKeys:                req.MergeKeys,
			DeleteWhen:               req.DeleteWhen,
			PartialUpdate:            req.PartialUpdate,
			BusinessKeys:             req.BusinessKeys,
			OrderByColumn:            req.OrderByColumn,
			CloseDeletedRows:         req.CloseDeletedRows,
			ExpectedParentSnapshotID: req.ExpectedParentSnapshotID,
		},
	)
	if err != nil {
		writeError(w, err)
		return
	}
	s.icebergCommit.Add(1)
	writeJSON(w, http.StatusOK, engine.DatasetWriteResult{
		Dataset:     req.Dataset,
		Namespace:   req.Namespace,
		Branch:      req.Branch,
		SnapshotID:  engine.SnapshotID(snapID),
		WrittenRows: written,
	})
}

func (s *Server) handleBranchCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	br, err := s.Catalog.CreateBranch(r.Context(), req.Namespace, req.Dataset, req.Branch, int64(req.SnapshotID))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, br)
}

func (s *Server) handleBranchMerge(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	snapID, err := s.Catalog.MergeBranchFastForward(r.Context(), req.Namespace, req.Dataset, req.FromBranch, req.TargetBranch)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dataset":      req.Dataset,
		"fromBranch":   req.FromBranch,
		"targetBranch": req.TargetBranch,
		"snapshotId":   engine.SnapshotID(snapID),
		"strategy":     "FAST_FORWARD",
	})
}

func (s *Server) handleDatasetRollback(w http.ResponseWriter, r *http.Request) {
	if !s.requireCatalog(w) {
		return
	}
	var req engine.DatasetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, engine.NewAPIError(http.StatusBadRequest, "INVALID_JSON", "%v", err))
		return
	}
	snapID, err := s.Catalog.RollbackDataset(r.Context(), req.Namespace, req.Dataset, req.TargetBranch, int64(req.SnapshotID))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dataset":      req.Dataset,
		"targetBranch": req.TargetBranch,
		"snapshotId":   engine.SnapshotID(snapID),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var apiErr *engine.APIError
	if errors.As(err, &apiErr) {
		writeJSON(w, apiErr.Status, apiErr)
		return
	}
	writeJSON(w, http.StatusInternalServerError, engine.APIError{
		Status:  http.StatusInternalServerError,
		Code:    "RUNNER_ERROR",
		Message: err.Error(),
	})
}
