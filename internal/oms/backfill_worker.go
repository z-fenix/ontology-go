package oms

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// DefaultSyncMigrationRowLimit is the row threshold at or below which backfill/transformProperty
	// runs synchronously inside the publish transaction; larger tables run asynchronously in batches.
	DefaultSyncMigrationRowLimit int64 = 10000
	// DefaultMigrationBackfillBatchSize is the number of rows processed per short transaction.
	DefaultMigrationBackfillBatchSize = 5000

	BackfillModeTransformExpr = "TRANSFORM_EXPR"
	BackfillModeDefaultValue  = "DEFAULT_VALUE"

	BackfillStatusPending   = "PENDING"
	BackfillStatusRunning   = "RUNNING"
	BackfillStatusSucceeded = "SUCCEEDED"
	BackfillStatusFailed    = "FAILED"

	backfillPollInterval = 5 * time.Second
)

// MigrationBackfillJob mirrors one row of oms.migration_backfill_job.
type MigrationBackfillJob struct {
	ID                string     `json:"id"`
	OrgID             string     `json:"orgId,omitempty"`
	Ontology          string     `json:"ontology"`
	OntologyVersion   int64      `json:"ontologyVersion"`
	MigrationKey      string     `json:"migrationKey"`
	ObjectType        string     `json:"objectType"`
	Property          string     `json:"property"`
	Mode              string     `json:"mode"` // TRANSFORM_EXPR | DEFAULT_VALUE
	Expr              string     `json:"expr,omitempty"`
	DefaultValue      any        `json:"defaultValue,omitempty"`
	Status            string     `json:"status"` // PENDING | RUNNING | SUCCEEDED | FAILED
	TotalEstimated    int64      `json:"totalEstimated"`
	ProcessedRows     int64      `json:"processedRows"`
	SkippedEditedRows int64      `json:"skippedEditedRows"`
	LastPK            string     `json:"lastPk,omitempty"`
	LastError         string     `json:"lastError,omitempty"`
	CreatedBy         string     `json:"createdBy,omitempty"`
	StartedAt         *time.Time `json:"startedAt,omitempty"`
	FinishedAt        *time.Time `json:"finishedAt,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

func newMigrationBackfillJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "mbf_" + hex.EncodeToString(b[:])
}

func (s *Service) effectiveSyncBackfillRowLimit() int64 {
	if s != nil && s.syncBackfillRowLimit > 0 {
		return s.syncBackfillRowLimit
	}
	return DefaultSyncMigrationRowLimit
}

func (s *Service) effectiveBackfillBatchSize() int {
	if s != nil && s.backfillBatchSize > 0 {
		return s.backfillBatchSize
	}
	return DefaultMigrationBackfillBatchSize
}

func (s *Service) runOrEnqueueBackfill(ctx context.Context, tx DB, next *spec.CompiledOntology, m spec.Migration, migKey, actor string) (map[string]any, bool, error) {
	syncLimit := s.effectiveSyncBackfillRowLimit()
	batchSize := s.effectiveBackfillBatchSize()
	exceeds, estTotal, err := objstore.EstimateObjectTableRows(ctx, tx, next, m.ObjectType, syncLimit)
	if err != nil {
		return nil, false, err
	}

	mode := BackfillModeDefaultValue
	if m.Type == spec.MigTransformProperty {
		mode = BackfillModeTransformExpr
	}

	if !exceeds {
		var totalUpdated, totalSkipped int64
		var prg *expr.TransformProgram
		if mode == BackfillModeTransformExpr {
			prg, err = expr.CompileTransformExpr(next.ObjectTypes[m.ObjectType], m.Expr)
			if err != nil {
				return nil, false, err
			}
		}
		afterPK := ""
		for {
			var bres objstore.BatchBackfillResult
			if mode == BackfillModeTransformExpr {
				bres, err = objstore.TransformPropertyBatch(ctx, tx, next, m.ObjectType, m.Property, afterPK, batchSize, prg.Eval)
			} else {
				bres, err = objstore.BackfillPropertyBatch(ctx, tx, next, m.ObjectType, m.Property, m.Default, afterPK, batchSize)
			}
			if err != nil {
				return nil, false, err
			}
			totalUpdated += bres.Updated
			totalSkipped += bres.SkippedEdited
			afterPK = bres.LastPK
			if !bres.HasMore {
				break
			}
		}
		return map[string]any{
			"mode":              "SYNC",
			"property":          m.Property,
			"backfilled":        totalUpdated,
			"processedRows":     totalUpdated,
			"skippedEditedRows": totalSkipped,
			"totalEstimated":    estTotal,
		}, false, nil
	}

	// Large table (> syncLimit rows): enqueue PENDING job for multi-replica-safe 5,000-row background worker.
	jobID := newMigrationBackfillJobID()
	orgID := tenant.OrgFrom(ctx)
	var defJSON []byte
	if mode == BackfillModeDefaultValue {
		defJSON, err = json.Marshal(m.Default)
		if err != nil {
			return nil, false, err
		}
	}
	var finalID string
	err = tx.QueryRow(ctx, `
INSERT INTO oms.migration_backfill_job
  (id, org_id, ontology, ontology_version, migration_key, object_type, property, mode, expr, default_value,
   status, total_estimated, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'PENDING',$11,$12)
ON CONFLICT (org_id, ontology, migration_key) DO UPDATE SET
  ontology_version = EXCLUDED.ontology_version,
  updated_at = now()
RETURNING id`,
		jobID, orgID, next.APIName, next.Version, migKey, m.ObjectType, m.Property,
		mode, m.Expr, defJSON, estTotal, actor).Scan(&finalID)
	if err != nil {
		return nil, false, err
	}
	return map[string]any{
		"mode":           "ASYNC_BATCHED",
		"jobId":          finalID,
		"property":       m.Property,
		"status":         BackfillStatusPending,
		"totalEstimated": estTotal,
		"batchSize":      batchSize,
	}, true, nil
}

// ListMigrationBackfillJobs returns all migration backfill jobs for the active tenant and ontology.
func (s *Service) ListMigrationBackfillJobs(ctx context.Context, ontology string) ([]MigrationBackfillJob, error) {
	orgID := tenant.OrgFrom(ctx)
	out := make([]MigrationBackfillJob, 0)
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, ontology_version, migration_key, object_type, property, mode, expr,
  default_value, status, total_estimated, processed_rows, skipped_edited_rows, last_pk, last_error,
  created_by, started_at, finished_at, created_at, updated_at
FROM oms.migration_backfill_job
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC LIMIT 100`, orgID, ontology)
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

// ResumeMigrationBackfillJob resets a FAILED job back to PENDING while preserving last_pk cursor
// and progress counters, then wakes the background worker.
func (s *Service) ResumeMigrationBackfillJob(ctx context.Context, ontology, jobID string) (*MigrationBackfillJob, error) {
	orgID := tenant.OrgFrom(ctx)
	var job MigrationBackfillJob
	err := s.withWriteTx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE oms.migration_backfill_job
SET status = 'PENDING', last_error = '', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3 AND status IN ('FAILED', 'PENDING')
RETURNING id, org_id, ontology, ontology_version, migration_key, object_type, property, mode, expr,
  default_value, status, total_estimated, processed_rows, skipped_edited_rows, last_pk, last_error,
  created_by, started_at, finished_at, created_at, updated_at`, orgID, ontology, jobID)
		var err error
		job, err = scanBackfillJob(row)
		if errors.Is(err, pgx.ErrNoRows) {
			// Check whether the job exists in a non-resumable state or is missing.
			var curStatus string
			if qerr := tx.QueryRow(ctx, `SELECT status FROM oms.migration_backfill_job WHERE org_id = $1 AND ontology = $2 AND id = $3`,
				orgID, ontology, jobID).Scan(&curStatus); qerr == nil {
				return apperr.Conflict("BACKFILL_JOB_NOT_RESUMABLE", "backfill job %q is in status %s and cannot be resumed", jobID, curStatus)
			}
			return apperr.New(http.StatusNotFound, "BACKFILL_JOB_NOT_FOUND", "backfill job %q not found", jobID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if s.backfillWorker != nil {
		s.backfillWorker.Wake()
	}
	return &job, nil
}

func (s *Service) withReadTx(ctx context.Context, fn func(pgx.Tx) error) error {
	if pool, ok := s.store.db.(*pgxpool.Pool); ok {
		return tenant.WithReadTx(ctx, pool, fn)
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	return fn(tx)
}

func (s *Service) withWriteTx(ctx context.Context, fn func(pgx.Tx) error) error {
	if pool, ok := s.store.db.(*pgxpool.Pool); ok {
		return tenant.WithTx(ctx, pool, fn)
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func scanBackfillJob(row pgx.Row) (MigrationBackfillJob, error) {
	var j MigrationBackfillJob
	var defRaw []byte
	if err := row.Scan(
		&j.ID, &j.OrgID, &j.Ontology, &j.OntologyVersion, &j.MigrationKey,
		&j.ObjectType, &j.Property, &j.Mode, &j.Expr, &defRaw, &j.Status,
		&j.TotalEstimated, &j.ProcessedRows, &j.SkippedEditedRows,
		&j.LastPK, &j.LastError, &j.CreatedBy, &j.StartedAt, &j.FinishedAt,
		&j.CreatedAt, &j.UpdatedAt,
	); err != nil {
		return MigrationBackfillJob{}, err
	}
	if len(defRaw) > 0 {
		_ = json.Unmarshal(defRaw, &j.DefaultValue)
	}
	return j, nil
}

// MigrationBackfillWorker claims PENDING large-table migration backfill jobs across OMS replicas
// using FOR UPDATE SKIP LOCKED and advances them in short 5,000-row transactions.
type MigrationBackfillWorker struct {
	svc  *Service
	pool *pgxpool.Pool
	wake chan struct{}
}

// NewMigrationBackfillWorker builds a background worker for oms.migration_backfill_job.
func NewMigrationBackfillWorker(svc *Service, pool *pgxpool.Pool) *MigrationBackfillWorker {
	return &MigrationBackfillWorker{svc: svc, pool: pool, wake: make(chan struct{}, 1)}
}

// Wake nudges the worker to look for PENDING jobs immediately.
func (w *MigrationBackfillWorker) Wake() {
	if w == nil {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run polls and processes PENDING backfill jobs until ctx is canceled.
func (w *MigrationBackfillWorker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		worked, err := w.ProcessOne(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "migration backfill worker error", "err", err)
		}
		if worked {
			continue
		}
		timer := time.NewTimer(backfillPollInterval)
		select {
		case <-ctx.Done():
		case <-w.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// ProcessOne claims at most one PENDING job (FOR UPDATE SKIP LOCKED) and executes it in short
// 5,000-row transactions until completion or failure.
func (w *MigrationBackfillWorker) ProcessOne(ctx context.Context) (bool, error) {
	if w == nil || w.pool == nil || w.svc == nil {
		return false, nil
	}
	job, claimed, err := w.claimNextJob(ctx)
	if err != nil || !claimed {
		return false, err
	}
	if err := w.executeClaimedJob(ctx, job); err != nil {
		_ = w.markJobFailed(context.WithoutCancel(ctx), job, err.Error())
		return true, err
	}
	return true, nil
}

func (w *MigrationBackfillWorker) claimNextJob(ctx context.Context) (MigrationBackfillJob, bool, error) {
	// Cross-tenant job discovery requires table-owner role on oms.migration_backfill_job before
	// scoping subsequent work strictly to job.OrgID.
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return MigrationBackfillJob{}, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(tenant.WithStrictRLS(ctx, false), tx); err != nil {
		return MigrationBackfillJob{}, false, err
	}
	var jobID, orgID string
	err = tx.QueryRow(ctx, `
SELECT id, org_id
FROM oms.migration_backfill_job
WHERE status = 'PENDING'
ORDER BY created_at ASC
FOR UPDATE SKIP LOCKED
LIMIT 1`).Scan(&jobID, &orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return MigrationBackfillJob{}, false, nil
	}
	if err != nil {
		return MigrationBackfillJob{}, false, err
	}
	row := tx.QueryRow(ctx, `
UPDATE oms.migration_backfill_job
SET status = 'RUNNING', started_at = COALESCE(started_at, now()), last_error = '', updated_at = now()
WHERE id = $1
RETURNING id, org_id, ontology, ontology_version, migration_key, object_type, property, mode, expr,
  default_value, status, total_estimated, processed_rows, skipped_edited_rows, last_pk, last_error,
  created_by, started_at, finished_at, created_at, updated_at`, jobID)
	job, err := scanBackfillJob(row)
	if err != nil {
		return MigrationBackfillJob{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return MigrationBackfillJob{}, false, err
	}
	return job, true, nil
}

func (w *MigrationBackfillWorker) executeClaimedJob(ctx context.Context, job MigrationBackfillJob) error {
	orgCtx := tenant.WithOrg(ctx, job.OrgID)
	ont, err := w.svc.store.GetCompiled(orgCtx, job.Ontology, job.OntologyVersion)
	if err != nil || ont == nil {
		return fmt.Errorf("load ontology %s v%d: %w", job.Ontology, job.OntologyVersion, err)
	}
	ot := ont.ObjectTypes[job.ObjectType]
	if ot == nil {
		return fmt.Errorf("objectType %q not found in %s v%d", job.ObjectType, job.Ontology, job.OntologyVersion)
	}

	var prg *expr.TransformProgram
	if job.Mode == BackfillModeTransformExpr {
		prg, err = expr.CompileTransformExpr(ot, job.Expr)
		if err != nil {
			return err
		}
	}

	batchSize := w.svc.effectiveBackfillBatchSize()
	afterPK := job.LastPK
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var bres objstore.BatchBackfillResult
		err := tenant.WithTx(orgCtx, w.pool, func(tx pgx.Tx) error {
			var berr error
			if job.Mode == BackfillModeTransformExpr {
				bres, berr = objstore.TransformPropertyBatch(orgCtx, tx, ont, job.ObjectType, job.Property, afterPK, batchSize, prg.Eval)
			} else {
				bres, berr = objstore.BackfillPropertyBatch(orgCtx, tx, ont, job.ObjectType, job.Property, job.DefaultValue, afterPK, batchSize)
			}
			if berr != nil {
				return berr
			}
			nextStatus := BackfillStatusRunning
			if !bres.HasMore {
				nextStatus = BackfillStatusSucceeded
			}
			_, uerr := tx.Exec(orgCtx, `
UPDATE oms.migration_backfill_job
SET processed_rows = processed_rows + $2,
    skipped_edited_rows = skipped_edited_rows + $3,
    last_pk = CASE WHEN $4 <> '' THEN $4 ELSE last_pk END,
    status = $5,
    finished_at = CASE WHEN $5 = 'SUCCEEDED' THEN now() ELSE finished_at END,
    updated_at = now()
WHERE org_id = $1 AND id = $6`,
				job.OrgID, bres.Updated, bres.SkippedEdited, bres.LastPK, nextStatus, job.ID)
			return uerr
		})
		if err != nil {
			return err
		}
		if bres.LastPK != "" {
			afterPK = bres.LastPK
		}
		if !bres.HasMore {
			return nil
		}
	}
}

func (w *MigrationBackfillWorker) markJobFailed(ctx context.Context, job MigrationBackfillJob, errMsg string) error {
	orgCtx := tenant.WithOrg(ctx, job.OrgID)
	return tenant.WithTx(orgCtx, w.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(orgCtx, `
UPDATE oms.migration_backfill_job
SET status = 'FAILED', last_error = $3, updated_at = now()
WHERE org_id = $1 AND id = $2`, job.OrgID, job.ID, errMsg)
		return err
	})
}

func (h *Handler) listMigrationBackfills(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	jobs, err := h.svc.ListMigrationBackfillJobs(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (h *Handler) resumeMigrationBackfill(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.svc.ResumeMigrationBackfillJob(r.Context(), ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"job": job})
}
