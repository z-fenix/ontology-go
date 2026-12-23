package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

const (
	MaterializationModeFull        = "FULL"
	MaterializationModeIncremental = "INCREMENTAL"

	MaterializationStatusActive = "ACTIVE"
	MaterializationStatusPaused = "PAUSED"

	MaterializationKindMaterialize = "MATERIALIZE"
	MaterializationKindTTLArchive  = "TTL_ARCHIVE"
)

// MaterializationJob configures an Ontology ObjectType -> Apache Iceberg Dataset materialization.
type MaterializationJob struct {
	ID                string         `json:"id"`
	OrgID             string         `json:"orgId,omitempty"`
	Ontology          string         `json:"ontology"`
	ObjectType        string         `json:"objectType"`
	DatasetName       string         `json:"datasetName"`
	Mode              string         `json:"mode"` // FULL | INCREMENTAL
	ScheduleCron      string         `json:"scheduleCron,omitempty"`
	IncludeSensitive  bool           `json:"includeSensitive"`
	IncludeSystemCols bool           `json:"includeSystemCols"`
	FilterJSON        map[string]any `json:"filterJson,omitempty"`
	DependsOnDatasets []string       `json:"dependsOnDatasets,omitempty"`
	CascadeEnabled    *bool          `json:"cascadeEnabled,omitempty"`
	CooldownSeconds   int            `json:"cooldownSeconds,omitempty"`
	Status            string         `json:"status"` // ACTIVE | PAUSED
	LastSnapshotID    SnapshotID     `json:"lastSnapshotId"`
	LastCursorTS      *time.Time     `json:"lastCursorTs,omitempty"`
	LastRowCount      int64          `json:"lastRowCount"`
	LastRunAt         *time.Time     `json:"lastRunAt,omitempty"`
	LastError         string         `json:"lastError,omitempty"`
	CreatedBy         string         `json:"createdBy,omitempty"`
	UpdatedBy         string         `json:"updatedBy,omitempty"`
	CreatedAt         time.Time      `json:"createdAt"`
	UpdatedAt         time.Time      `json:"updatedAt"`
}

// MaterializationRun records one immutable execution receipt for a materialization or TTL archive run.
type MaterializationRun struct {
	ID                    string     `json:"id"`
	OrgID                 string     `json:"orgId,omitempty"`
	JobID                 string     `json:"jobId,omitempty"`
	Ontology              string     `json:"ontology"`
	ObjectType            string     `json:"objectType"`
	DatasetName           string     `json:"datasetName"`
	Kind                  string     `json:"kind"` // MATERIALIZE | TTL_ARCHIVE
	Mode                  string     `json:"mode"`
	SnapshotID            SnapshotID `json:"snapshotId"`
	ExportedRows          int64      `json:"exportedRows"`
	PrunedRows            int64      `json:"prunedRows"`
	SkippedReferencedRows int64      `json:"skippedReferencedRows"`
	SkippedActiveRows     int64      `json:"skippedActiveRows"`
	MarkingsInherited     []string   `json:"markingsInherited"`
	Status                string     `json:"status"` // RUNNING | SUCCEEDED | FAILED
	ErrorMessage          string     `json:"errorMessage,omitempty"`
	TriggeredBy           string     `json:"triggeredBy,omitempty"`
	StartedAt             time.Time  `json:"startedAt"`
	FinishedAt            *time.Time `json:"finishedAt,omitempty"`
}

// MaterializationStore persists oms.materialization_job and oms.materialization_run under tenant RLS.
type MaterializationStore interface {
	ListJobs(ctx context.Context, ontology string) ([]MaterializationJob, error)
	GetJob(ctx context.Context, ontology, id string) (*MaterializationJob, error)
	UpsertJob(ctx context.Context, job MaterializationJob) (*MaterializationJob, error)
	DeleteJob(ctx context.Context, ontology, id string) error
	UpdateJobResult(ctx context.Context, ontology, id string, snapshotID int64, cursorTS *time.Time, rowCount int64, lastErr string) error
	InsertRun(ctx context.Context, run MaterializationRun) error
	FinishRun(ctx context.Context, run MaterializationRun) error
	ListRuns(ctx context.Context, ontology, objectType, kind string, limit int) ([]MaterializationRun, error)
}

// PGMaterializationStore implements MaterializationStore backed by PostgreSQL 19 with strict RLS.
type PGMaterializationStore struct {
	Pool *pgxpool.Pool
}

// NewPGMaterializationStore creates a PostgreSQL-backed MaterializationStore.
func NewPGMaterializationStore(pool *pgxpool.Pool) *PGMaterializationStore {
	return &PGMaterializationStore{Pool: pool}
}

func (s *PGMaterializationStore) ListJobs(ctx context.Context, ontology string) ([]MaterializationJob, error) {
	out := []MaterializationJob{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, object_type, dataset_name, mode, schedule_cron,
       include_sensitive, include_system_cols, filter_json,
       depends_on_datasets, cascade_enabled, cooldown_seconds, status,
       last_snapshot_id, last_cursor_ts, last_row_count, last_run_at, last_error,
       created_by, updated_by, created_at, updated_at
FROM oms.materialization_job
WHERE ontology = $1
ORDER BY updated_at DESC, id ASC`, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j, err := scanMaterializationJob(rows)
			if err != nil {
				return err
			}
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGMaterializationStore) GetJob(ctx context.Context, ontology, id string) (*MaterializationJob, error) {
	var out *MaterializationJob
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, object_type, dataset_name, mode, schedule_cron,
       include_sensitive, include_system_cols, filter_json,
       depends_on_datasets, cascade_enabled, cooldown_seconds, status,
       last_snapshot_id, last_cursor_ts, last_row_count, last_run_at, last_error,
       created_by, updated_by, created_at, updated_at
FROM oms.materialization_job
WHERE ontology = $1 AND id = $2`, ontology, id)
		j, err := scanMaterializationJob(row)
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

func (s *PGMaterializationStore) UpsertJob(ctx context.Context, job MaterializationJob) (*MaterializationJob, error) {
	job.Ontology = strings.TrimSpace(job.Ontology)
	job.ObjectType = strings.TrimSpace(job.ObjectType)
	job.DatasetName = strings.TrimSpace(job.DatasetName)
	if job.Ontology == "" || job.ObjectType == "" {
		return nil, errors.New("ontology and objectType are required")
	}
	if !reDatasetName.MatchString(job.DatasetName) {
		return nil, fmt.Errorf("invalid datasetName %q (must match %s)", job.DatasetName, reDatasetName.String())
	}
	job.Mode = strings.ToUpper(strings.TrimSpace(job.Mode))
	if job.Mode == "" {
		job.Mode = MaterializationModeIncremental
	}
	if job.Mode != MaterializationModeFull && job.Mode != MaterializationModeIncremental {
		return nil, fmt.Errorf("invalid mode %q: expected FULL or INCREMENTAL", job.Mode)
	}
	job.Status = strings.ToUpper(strings.TrimSpace(job.Status))
	if job.Status == "" {
		job.Status = MaterializationStatusActive
	}
	if job.Status != MaterializationStatusActive && job.Status != MaterializationStatusPaused {
		return nil, fmt.Errorf("invalid status %q: expected ACTIVE or PAUSED", job.Status)
	}
	if job.ID == "" {
		job.ID = "mat_" + uuid.NewString()[:16]
	}
	orgID := tenant.OrgFrom(ctx)
	job.OrgID = orgID
	filterBytes := []byte("{}")
	if len(job.FilterJSON) > 0 {
		b, err := json.Marshal(job.FilterJSON)
		if err != nil {
			return nil, fmt.Errorf("marshal filterJson: %w", err)
		}
		filterBytes = b
	}
	deps := normalizeDatasetDeps(job.DependsOnDatasets)
	depsBytes, _ := json.Marshal(deps)
	cascadeEnabled := job.CascadeEnabled == nil || *job.CascadeEnabled
	cooldownSec := job.CooldownSeconds
	if cooldownSec < 0 {
		cooldownSec = 0
	}

	var saved MaterializationJob
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO oms.materialization_job (
  id, org_id, ontology, object_type, dataset_name, mode, schedule_cron,
  include_sensitive, include_system_cols, filter_json,
  depends_on_datasets, cascade_enabled, cooldown_seconds, status,
  created_by, updated_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11::jsonb,$12,$13,$14,$15,$16,now(),now())
ON CONFLICT (id) DO UPDATE SET
  object_type         = EXCLUDED.object_type,
  dataset_name        = EXCLUDED.dataset_name,
  mode                = EXCLUDED.mode,
  schedule_cron       = EXCLUDED.schedule_cron,
  include_sensitive   = EXCLUDED.include_sensitive,
  include_system_cols = EXCLUDED.include_system_cols,
  filter_json         = EXCLUDED.filter_json,
  depends_on_datasets = EXCLUDED.depends_on_datasets,
  cascade_enabled     = EXCLUDED.cascade_enabled,
  cooldown_seconds    = EXCLUDED.cooldown_seconds,
  status              = EXCLUDED.status,
  updated_by          = EXCLUDED.updated_by,
  updated_at          = now()
RETURNING id, org_id, ontology, object_type, dataset_name, mode, schedule_cron,
          include_sensitive, include_system_cols, filter_json,
          depends_on_datasets, cascade_enabled, cooldown_seconds, status,
          last_snapshot_id, last_cursor_ts, last_row_count, last_run_at, last_error,
          created_by, updated_by, created_at, updated_at`,
			job.ID, orgID, job.Ontology, job.ObjectType, job.DatasetName,
			job.Mode, strings.TrimSpace(job.ScheduleCron), job.IncludeSensitive,
			job.IncludeSystemCols, string(filterBytes),
			string(depsBytes), cascadeEnabled, cooldownSec, job.Status,
			job.CreatedBy, job.UpdatedBy,
		)
		var serr error
		saved, serr = scanMaterializationJob(row)
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *PGMaterializationStore) DeleteJob(ctx context.Context, ontology, id string) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, `DELETE FROM oms.materialization_job WHERE ontology = $1 AND id = $2`, ontology, id)
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGMaterializationStore) UpdateJobResult(ctx context.Context, ontology, id string, snapshotID int64, cursorTS *time.Time, rowCount int64, lastErr string) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE oms.materialization_job
SET last_snapshot_id = CASE WHEN $3::bigint > 0 THEN $3::bigint ELSE last_snapshot_id END,
    last_cursor_ts   = COALESCE($4, last_cursor_ts),
    last_row_count   = CASE WHEN $6 = '' THEN $5::bigint ELSE last_row_count END,
    last_run_at      = now(),
    last_error       = $6,
    updated_at       = now()
WHERE ontology = $1 AND id = $2`, ontology, id, snapshotID, cursorTS, rowCount, lastErr)
		return err
	})
}

func (s *PGMaterializationStore) InsertRun(ctx context.Context, run MaterializationRun) error {
	if run.ID == "" {
		run.ID = "mrun_" + uuid.NewString()[:16]
	}
	if run.MarkingsInherited == nil {
		run.MarkingsInherited = []string{}
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO oms.materialization_run (
  id, org_id, job_id, ontology, object_type, dataset_name, kind, mode,
  snapshot_id, exported_rows, pruned_rows, skipped_referenced_rows, skipped_active_rows,
  markings_inherited, status, error_message, triggered_by, started_at, finished_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
			run.ID, orgID, run.JobID, run.Ontology, run.ObjectType, run.DatasetName,
			run.Kind, run.Mode, int64(run.SnapshotID), run.ExportedRows, run.PrunedRows,
			run.SkippedReferencedRows, run.SkippedActiveRows, run.MarkingsInherited,
			run.Status, run.ErrorMessage, run.TriggeredBy, run.StartedAt, run.FinishedAt,
		)
		return err
	})
}

func (s *PGMaterializationStore) FinishRun(ctx context.Context, run MaterializationRun) error {
	if run.MarkingsInherited == nil {
		run.MarkingsInherited = []string{}
	}
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE oms.materialization_run
SET snapshot_id             = $2,
    exported_rows           = $3,
    pruned_rows             = $4,
    skipped_referenced_rows = $5,
    skipped_active_rows     = $6,
    markings_inherited      = $7,
    status                  = $8,
    error_message           = $9,
    finished_at             = COALESCE($10, now())
WHERE id = $1`,
			run.ID, int64(run.SnapshotID), run.ExportedRows, run.PrunedRows,
			run.SkippedReferencedRows, run.SkippedActiveRows, run.MarkingsInherited,
			run.Status, run.ErrorMessage, run.FinishedAt,
		)
		return err
	})
}

func (s *PGMaterializationStore) ListRuns(ctx context.Context, ontology, objectType, kind string, limit int) ([]MaterializationRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []MaterializationRun{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, job_id, ontology, object_type, dataset_name, kind, mode,
       snapshot_id, exported_rows, pruned_rows, skipped_referenced_rows, skipped_active_rows,
       markings_inherited, status, error_message, triggered_by, started_at, finished_at
FROM oms.materialization_run
WHERE ontology = $1
  AND ($2 = '' OR object_type = $2)
  AND ($3 = '' OR kind = $3)
ORDER BY started_at DESC, id DESC
LIMIT $4`, ontology, strings.TrimSpace(objectType), strings.ToUpper(strings.TrimSpace(kind)), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanMaterializationRun(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

type materializationScanner interface {
	Scan(dest ...any) error
}

// EffectiveCascadeEnabled reports whether event-driven cascades are enabled on this materialization job.
func (j MaterializationJob) EffectiveCascadeEnabled() bool {
	return j.CascadeEnabled == nil || *j.CascadeEnabled
}

func scanMaterializationJob(sc materializationScanner) (MaterializationJob, error) {
	var j MaterializationJob
	var filterRaw, depsRaw []byte
	var cascadeEnabled bool
	var snap int64
	err := sc.Scan(
		&j.ID, &j.OrgID, &j.Ontology, &j.ObjectType, &j.DatasetName,
		&j.Mode, &j.ScheduleCron, &j.IncludeSensitive, &j.IncludeSystemCols,
		&filterRaw, &depsRaw, &cascadeEnabled, &j.CooldownSeconds,
		&j.Status, &snap, &j.LastCursorTS, &j.LastRowCount,
		&j.LastRunAt, &j.LastError, &j.CreatedBy, &j.UpdatedBy, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		return j, err
	}
	j.LastSnapshotID = SnapshotID(snap)
	j.CascadeEnabled = &cascadeEnabled
	if len(filterRaw) > 0 {
		var m map[string]any
		if json.Unmarshal(filterRaw, &m) == nil && len(m) > 0 {
			j.FilterJSON = m
		}
	}
	if len(depsRaw) > 0 {
		_ = json.Unmarshal(depsRaw, &j.DependsOnDatasets)
	}
	if j.DependsOnDatasets == nil {
		j.DependsOnDatasets = []string{}
	}
	return j, nil
}

func scanMaterializationRun(sc materializationScanner) (MaterializationRun, error) {
	var r MaterializationRun
	var snap int64
	err := sc.Scan(
		&r.ID, &r.OrgID, &r.JobID, &r.Ontology, &r.ObjectType, &r.DatasetName,
		&r.Kind, &r.Mode, &snap, &r.ExportedRows, &r.PrunedRows,
		&r.SkippedReferencedRows, &r.SkippedActiveRows, &r.MarkingsInherited,
		&r.Status, &r.ErrorMessage, &r.TriggeredBy, &r.StartedAt, &r.FinishedAt,
	)
	if err != nil {
		return r, err
	}
	r.SnapshotID = SnapshotID(snap)
	if r.MarkingsInherited == nil {
		r.MarkingsInherited = []string{}
	}
	return r, nil
}
