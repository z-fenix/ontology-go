package query

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"
	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// HardExportMaxRows is the platform-wide upper bound for governed business exports.
	HardExportMaxRows = 50000
	// MinExportJustificationLen is the minimum justification length enforced on sensitive exports (HTTP 428).
	MinExportJustificationLen = 8
	// ExportAuditChannel identifies governed exports inside audit.read_log.
	ExportAuditChannel = "export"

	HeaderExportWatermark = "X-Onto-Export-Watermark"
	HeaderExportID        = "X-Onto-Export-Id"
	HeaderExportRowCount  = "X-Onto-Export-Row-Count"
	HeaderExportRedacted  = "X-Onto-Export-Redacted-Columns"
)

// ExportPolicy holds organization-scoped limits and compliance gates for CSV/Excel exports.
type ExportPolicy struct {
	OrgID                       string `json:"orgId"`
	ExportMaxRows               int    `json:"exportMaxRows"`
	ExportApprovalThresholdRows int    `json:"exportApprovalThresholdRows"`
	ExportRequire428OnSensitive bool   `json:"exportRequire428OnSensitive"`
}

func defaultExportPolicy(orgID string) ExportPolicy {
	if orgID == "" {
		orgID = "default"
	}
	return ExportPolicy{
		OrgID:                       orgID,
		ExportMaxRows:               HardExportMaxRows,
		ExportApprovalThresholdRows: 0,
		ExportRequire428OnSensitive: true,
	}
}

// ExportJob records one synchronous, approval-gated, or async streaming S3 CSV/Excel/Parquet export receipt.
type ExportJob struct {
	ID              string         `json:"id"`
	OrgID           string         `json:"orgId"`
	Ontology        string         `json:"ontology"`
	ObjectType      string         `json:"objectType"`
	Format          string         `json:"format"` // csv | xlsx | parquet
	Mode            string         `json:"mode"`   // sync | async_stream
	RowCount        int            `json:"rowCount"`
	ProcessedRows   int64          `json:"processedRows"`
	TotalEstimated  int64          `json:"totalEstimated"`
	LastCursor      string         `json:"lastCursor,omitempty"`
	S3Key           string         `json:"s3Key,omitempty"`
	ByteSize        int64          `json:"byteSize,omitempty"`
	ErrorSummary    string         `json:"errorSummary,omitempty"`
	RedactedColumns []string       `json:"redactedColumns"`
	MarkingsSeen    []string       `json:"markingsSeen"`
	WatermarkDigest string         `json:"watermarkDigest"`
	Justification   string         `json:"justification,omitempty"`
	Status          string         `json:"status"` // PENDING_APPROVAL | APPROVED | RUNNING | COMPLETED | FAILED | REJECTED
	RequestedBy     string         `json:"requestedBy"`
	ApprovedBy      string         `json:"approvedBy,omitempty"`
	DecisionNote    string         `json:"decisionNote,omitempty"`
	RequestPayload  map[string]any `json:"requestPayload,omitempty"`
	CreatedAt       time.Time      `json:"createdAt"`
	UpdatedAt       time.Time      `json:"updatedAt"`
	CompletedAt     *time.Time     `json:"completedAt,omitempty"`
}

// StreamingExportStore extends ExportStore with async streaming S3 progress and failure persistence.
type StreamingExportStore interface {
	ExportStore
	UpdateExportJobProgress(ctx context.Context, ontology, id string, processedRows int64, lastCursor string, redacted, markings []string) error
	CompleteStreamExportJob(ctx context.Context, ontology, id string, rowCount int, processedRows int64, redacted, markings []string, digest, s3Key string, byteSize int64) (*ExportJob, error)
	FailExportJob(ctx context.Context, ontology, id, errSummary string) error
	MarkExportJobRunning(ctx context.Context, ontology, id string) (*ExportJob, error)
}

// ExportStore persists export jobs and reads tenant export governance policies.
type ExportStore interface {
	GetExportPolicy(ctx context.Context, orgID string) (ExportPolicy, error)
	CreateExportJob(ctx context.Context, job ExportJob) (*ExportJob, error)
	GetExportJob(ctx context.Context, ontology, id string) (*ExportJob, error)
	ListExportJobs(ctx context.Context, ontology, actor string, isAdmin bool, limit int) ([]ExportJob, error)
	DecideExportJob(ctx context.Context, ontology, id, approver, status, note string) (*ExportJob, error)
	CompleteExportJob(ctx context.Context, ontology, id string, rowCount int, redacted, markings []string, digest string) (*ExportJob, error)
}

// PGExportStore implements ExportStore on PostgreSQL 19 with strict tenant RLS.
type PGExportStore struct {
	DB *pgxpool.Pool
}

// NewPGExportStore creates a PostgreSQL-backed ExportStore.
func NewPGExportStore(db *pgxpool.Pool) *PGExportStore {
	return &PGExportStore{DB: db}
}

func (p *PGExportStore) GetExportPolicy(ctx context.Context, orgID string) (ExportPolicy, error) {
	pol := defaultExportPolicy(orgID)
	if p == nil || p.DB == nil {
		return pol, nil
	}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, pol.OrgID), p.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT export_max_rows, export_approval_threshold_rows, export_require_428_on_sensitive
FROM iam.security_governance_policy
WHERE org_id = $1`, pol.OrgID)
		var maxR, thrR int
		var req428 bool
		if err := row.Scan(&maxR, &thrR, &req428); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if maxR > 0 && maxR <= HardExportMaxRows {
			pol.ExportMaxRows = maxR
		}
		if thrR >= 0 {
			pol.ExportApprovalThresholdRows = thrR
		}
		pol.ExportRequire428OnSensitive = req428
		return nil
	})
	return pol, err
}

func (p *PGExportStore) CreateExportJob(ctx context.Context, job ExportJob) (*ExportJob, error) {
	if job.ID == "" {
		job.ID = "exp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if job.OrgID == "" {
		job.OrgID = tenant.OrgFrom(ctx)
	}
	now := time.Now().UTC()
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	if job.RedactedColumns == nil {
		job.RedactedColumns = []string{}
	}
	if job.MarkingsSeen == nil {
		job.MarkingsSeen = []string{}
	}
	if job.Mode == "" {
		job.Mode = "sync"
	}
	payloadRaw, _ := json.Marshal(job.RequestPayload)
	if len(payloadRaw) == 0 || string(payloadRaw) == "null" {
		payloadRaw = []byte("{}")
	}
	err := tenant.WithTx(tenant.WithOrg(ctx, job.OrgID), p.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO query.export_job (
  id, org_id, ontology, object_type, format, mode, row_count, processed_rows, total_estimated,
  last_cursor, s3_key, byte_size, error_summary, redacted_columns, markings_seen,
  watermark_digest, justification, status, requested_by, approved_by, decision_note,
  request_payload, created_at, updated_at, completed_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25)`,
			job.ID, job.OrgID, job.Ontology, job.ObjectType, job.Format, job.Mode,
			job.RowCount, job.ProcessedRows, job.TotalEstimated, job.LastCursor, job.S3Key,
			job.ByteSize, job.ErrorSummary, job.RedactedColumns, job.MarkingsSeen,
			job.WatermarkDigest, job.Justification, job.Status, job.RequestedBy,
			job.ApprovedBy, job.DecisionNote, payloadRaw, job.CreatedAt, job.UpdatedAt, job.CompletedAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &job, nil
}

const exportJobSelectCols = `
id, org_id, ontology, object_type, format, mode, row_count, processed_rows, total_estimated,
last_cursor, s3_key, byte_size, error_summary, redacted_columns, markings_seen,
watermark_digest, justification, status, requested_by, approved_by, decision_note,
request_payload, created_at, updated_at, completed_at`

func scanExportJob(row pgx.Row) (*ExportJob, error) {
	var j ExportJob
	var payloadRaw []byte
	if err := row.Scan(
		&j.ID, &j.OrgID, &j.Ontology, &j.ObjectType, &j.Format, &j.Mode,
		&j.RowCount, &j.ProcessedRows, &j.TotalEstimated, &j.LastCursor, &j.S3Key,
		&j.ByteSize, &j.ErrorSummary, &j.RedactedColumns, &j.MarkingsSeen,
		&j.WatermarkDigest, &j.Justification, &j.Status, &j.RequestedBy,
		&j.ApprovedBy, &j.DecisionNote, &payloadRaw, &j.CreatedAt, &j.UpdatedAt, &j.CompletedAt,
	); err != nil {
		return nil, err
	}
	if len(payloadRaw) > 0 {
		_ = json.Unmarshal(payloadRaw, &j.RequestPayload)
	}
	if j.Mode == "" {
		j.Mode = "sync"
	}
	if j.RedactedColumns == nil {
		j.RedactedColumns = []string{}
	}
	if j.MarkingsSeen == nil {
		j.MarkingsSeen = []string{}
	}
	return &j, nil
}

func (p *PGExportStore) GetExportJob(ctx context.Context, ontology, id string) (*ExportJob, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ExportJob
	err := tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT `+exportJobSelectCols+`
FROM query.export_job
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		j, err := scanExportJob(row)
		if err != nil {
			return err
		}
		out = j
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EXPORT_JOB_NOT_FOUND", "export job %q not found", id)
	}
	return out, err
}

func (p *PGExportStore) ListExportJobs(ctx context.Context, ontology, actor string, isAdmin bool, limit int) ([]ExportJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	out := []ExportJob{}
	err := tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		var rows pgx.Rows
		var err error
		if isAdmin {
			rows, err = tx.Query(ctx, `
SELECT `+exportJobSelectCols+`
FROM query.export_job
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY created_at DESC LIMIT $3`, orgID, ontology, limit)
		} else {
			rows, err = tx.Query(ctx, `
SELECT `+exportJobSelectCols+`
FROM query.export_job
WHERE org_id = $1 AND ($2 = '' OR ontology = $2) AND requested_by = $3
ORDER BY created_at DESC LIMIT $4`, orgID, ontology, actor, limit)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j, err := scanExportJob(rows)
			if err != nil {
				return err
			}
			out = append(out, *j)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGExportStore) DecideExportJob(ctx context.Context, ontology, id, approver, status, note string) (*ExportJob, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ExportJob
	err := tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE query.export_job
SET status = $4, approved_by = $5, decision_note = $6, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3 AND status = 'PENDING_APPROVAL'
RETURNING `+exportJobSelectCols,
			orgID, ontology, id, status, approver, note)
		j, err := scanExportJob(row)
		if err != nil {
			return err
		}
		out = j
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusConflict, "EXPORT_JOB_NOT_PENDING", "export job %q is not pending approval", id)
	}
	return out, err
}

func (p *PGExportStore) CompleteExportJob(ctx context.Context, ontology, id string, rowCount int, redacted, markings []string, digest string) (*ExportJob, error) {
	orgID := tenant.OrgFrom(ctx)
	if redacted == nil {
		redacted = []string{}
	}
	if markings == nil {
		markings = []string{}
	}
	var out *ExportJob
	err := tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE query.export_job
SET status = 'COMPLETED', row_count = $4, processed_rows = $5, redacted_columns = $6, markings_seen = $7,
    watermark_digest = $8, completed_at = now(), updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+exportJobSelectCols,
			orgID, ontology, id, rowCount, int64(rowCount), redacted, markings, digest)
		j, err := scanExportJob(row)
		if err != nil {
			return err
		}
		out = j
		return nil
	})
	return out, err
}

func (p *PGExportStore) MarkExportJobRunning(ctx context.Context, ontology, id string) (*ExportJob, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ExportJob
	err := tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE query.export_job
SET status = 'RUNNING', error_summary = '', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+exportJobSelectCols, orgID, ontology, id)
		j, err := scanExportJob(row)
		if err != nil {
			return err
		}
		out = j
		return nil
	})
	return out, err
}

func (p *PGExportStore) UpdateExportJobProgress(ctx context.Context, ontology, id string, processedRows int64, lastCursor string, redacted, markings []string) error {
	orgID := tenant.OrgFrom(ctx)
	if redacted == nil {
		redacted = []string{}
	}
	if markings == nil {
		markings = []string{}
	}
	return tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE query.export_job
SET processed_rows = $4, last_cursor = $5, redacted_columns = $6, markings_seen = $7, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id, processedRows, lastCursor, redacted, markings)
		return err
	})
}

func (p *PGExportStore) CompleteStreamExportJob(ctx context.Context, ontology, id string, rowCount int, processedRows int64, redacted, markings []string, digest, s3Key string, byteSize int64) (*ExportJob, error) {
	orgID := tenant.OrgFrom(ctx)
	if redacted == nil {
		redacted = []string{}
	}
	if markings == nil {
		markings = []string{}
	}
	var out *ExportJob
	err := tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
UPDATE query.export_job
SET status = 'COMPLETED', row_count = $4, processed_rows = $5, redacted_columns = $6,
    markings_seen = $7, watermark_digest = $8, s3_key = $9, byte_size = $10,
    error_summary = '', completed_at = now(), updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+exportJobSelectCols,
			orgID, ontology, id, rowCount, processedRows, redacted, markings, digest, s3Key, byteSize)
		j, err := scanExportJob(row)
		if err != nil {
			return err
		}
		out = j
		return nil
	})
	return out, err
}

func (p *PGExportStore) FailExportJob(ctx context.Context, ontology, id, errSummary string) error {
	orgID := tenant.OrgFrom(ctx)
	if len(errSummary) > 1000 {
		errSummary = errSummary[:1000]
	}
	return tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE query.export_job
SET status = 'FAILED', error_summary = $4, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id, errSummary)
		return err
	})
}

// MemExportStore is an in-memory ExportStore used in unit tests when no DB pool is attached.
type MemExportStore struct {
	mu       sync.Mutex
	policies map[string]ExportPolicy
	jobs     map[string]ExportJob
}

func NewMemExportStore() *MemExportStore {
	return &MemExportStore{
		policies: map[string]ExportPolicy{},
		jobs:     map[string]ExportJob{},
	}
}

func (m *MemExportStore) SetExportPolicy(pol ExportPolicy) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pol.OrgID == "" {
		pol.OrgID = "default"
	}
	m.policies[pol.OrgID] = pol
}

func (m *MemExportStore) GetExportPolicy(_ context.Context, orgID string) (ExportPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = "default"
	}
	if p, ok := m.policies[orgID]; ok {
		return p, nil
	}
	return defaultExportPolicy(orgID), nil
}

func (m *MemExportStore) CreateExportJob(ctx context.Context, job ExportJob) (*ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job.ID == "" {
		job.ID = "exp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if job.OrgID == "" {
		job.OrgID = tenant.OrgFrom(ctx)
	}
	now := time.Now().UTC()
	job.CreatedAt = now
	job.UpdatedAt = now
	m.jobs[job.OrgID+"\x00"+job.Ontology+"\x00"+job.ID] = job
	cp := job
	return &cp, nil
}

func (m *MemExportStore) GetExportJob(ctx context.Context, ontology, id string) (*ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "EXPORT_JOB_NOT_FOUND", "export job %q not found", id)
	}
	cp := j
	return &cp, nil
}

func (m *MemExportStore) ListExportJobs(ctx context.Context, ontology, actor string, isAdmin bool, limit int) ([]ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := []ExportJob{}
	for _, j := range m.jobs {
		if j.OrgID != orgID || (ontology != "" && j.Ontology != ontology) {
			continue
		}
		if !isAdmin && j.RequestedBy != actor {
			continue
		}
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemExportStore) DecideExportJob(ctx context.Context, ontology, id, approver, status, note string) (*ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok || j.Status != "PENDING_APPROVAL" {
		return nil, apperr.New(http.StatusConflict, "EXPORT_JOB_NOT_PENDING", "export job %q is not pending approval", id)
	}
	j.Status = status
	j.ApprovedBy = approver
	j.DecisionNote = note
	j.UpdatedAt = time.Now().UTC()
	m.jobs[k] = j
	cp := j
	return &cp, nil
}

func (m *MemExportStore) CompleteExportJob(ctx context.Context, ontology, id string, rowCount int, redacted, markings []string, digest string) (*ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "EXPORT_JOB_NOT_FOUND", "export job %q not found", id)
	}
	now := time.Now().UTC()
	j.Status = "COMPLETED"
	j.RowCount = rowCount
	j.ProcessedRows = int64(rowCount)
	j.RedactedColumns = redacted
	j.MarkingsSeen = markings
	j.WatermarkDigest = digest
	j.CompletedAt = &now
	j.UpdatedAt = now
	m.jobs[k] = j
	cp := j
	return &cp, nil
}

func (m *MemExportStore) MarkExportJobRunning(ctx context.Context, ontology, id string) (*ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "EXPORT_JOB_NOT_FOUND", "export job %q not found", id)
	}
	j.Status = "RUNNING"
	j.ErrorSummary = ""
	j.UpdatedAt = time.Now().UTC()
	m.jobs[k] = j
	cp := j
	return &cp, nil
}

func (m *MemExportStore) UpdateExportJobProgress(ctx context.Context, ontology, id string, processedRows int64, lastCursor string, redacted, markings []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok {
		return nil
	}
	j.ProcessedRows = processedRows
	j.LastCursor = lastCursor
	j.RedactedColumns = redacted
	j.MarkingsSeen = markings
	j.UpdatedAt = time.Now().UTC()
	m.jobs[k] = j
	return nil
}

func (m *MemExportStore) CompleteStreamExportJob(ctx context.Context, ontology, id string, rowCount int, processedRows int64, redacted, markings []string, digest, s3Key string, byteSize int64) (*ExportJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "EXPORT_JOB_NOT_FOUND", "export job %q not found", id)
	}
	now := time.Now().UTC()
	j.Status = "COMPLETED"
	j.RowCount = rowCount
	j.ProcessedRows = processedRows
	j.RedactedColumns = redacted
	j.MarkingsSeen = markings
	j.WatermarkDigest = digest
	j.S3Key = s3Key
	j.ByteSize = byteSize
	j.ErrorSummary = ""
	j.CompletedAt = &now
	j.UpdatedAt = now
	m.jobs[k] = j
	cp := j
	return &cp, nil
}

func (m *MemExportStore) FailExportJob(ctx context.Context, ontology, id, errSummary string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	j, ok := m.jobs[k]
	if !ok {
		return nil
	}
	j.Status = "FAILED"
	j.ErrorSummary = errSummary
	j.UpdatedAt = time.Now().UTC()
	m.jobs[k] = j
	return nil
}

// ExportRequest configures one governed CSV, Excel, or Apache Parquet export over an ObjectType, ObjectSet AST, or SavedObjectSet.
type ExportRequest struct {
	ObjectType       string                 `json:"objectType,omitempty"`
	ObjectSet        *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	SavedObjectSetID string                 `json:"savedObjectSetId,omitempty"`
	Format           string                 `json:"format"`         // csv (default) | xlsx | parquet
	Mode             string                 `json:"mode,omitempty"` // sync (default) | async_stream
	Columns          []string               `json:"columns,omitempty"`
	Where            *objstore.Where        `json:"where,omitempty"`
	OrderBy          []objstore.OrderBy     `json:"orderBy,omitempty"`
	MaxRows          int                    `json:"maxRows,omitempty"`
	Justification    string                 `json:"justification,omitempty"`
	OntologyVersion  *int64                 `json:"ontologyVersion,omitempty"`
	ApprovedJobID    string                 `json:"-"`
}

// ExportOutcome is returned by Service.ExportObjects.
type ExportOutcome struct {
	PendingApproval bool
	AsyncStream     bool
	Job             *ExportJob
	Filename        string
	ContentType     string
	Data            []byte
	Watermark       string
	OntologyVersion int64
	Sensitivity     string
	SamplePKs       []string
}

func (s *Service) exportStore() ExportStore {
	if s.Exports != nil {
		return s.Exports
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memExports == nil {
		s.memExports = NewMemExportStore()
	}
	return s.memExports
}

// ExportObjects executes a governed, watermarked CSV/Excel/Parquet export through the full query authorization pipeline.
func (s *Service) ExportObjects(ctx context.Context, c Caller, req ExportRequest) (*ExportOutcome, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "xlsx" && format != "parquet" {
		return nil, apperr.BadRequest("INVALID_EXPORT_FORMAT", "format must be 'csv', 'xlsx', or 'parquet', got %q", req.Format)
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "sync"
	}
	if mode != "sync" && mode != "async_stream" {
		return nil, apperr.BadRequest("INVALID_EXPORT_MODE", "mode must be 'sync' or 'async_stream', got %q", req.Mode)
	}
	if mode == "async_stream" {
		return s.startAsyncStreamExport(ctx, c, ont, format, req)
	}

	orgID := c.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	est := s.exportStore()
	pol, err := est.GetExportPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}
	effectiveMax := pol.ExportMaxRows
	if effectiveMax <= 0 || effectiveMax > HardExportMaxRows {
		effectiveMax = HardExportMaxRows
	}
	if req.MaxRows > 0 {
		if req.MaxRows > effectiveMax {
			return nil, apperr.BadRequest("EXPORT_ROW_LIMIT_EXCEEDED",
				"requested maxRows (%d) exceeds organization export limit (%d)", req.MaxRows, effectiveMax)
		}
		effectiveMax = req.MaxRows
	}

	// Collect visible rows via the full governed query pipeline (RLS + OpenFGA + RestrictedView + Markings + Scenario).
	rows := []ObjectView{}
	pageToken := ""
	targetOTName := strings.TrimSpace(req.ObjectType)
	var ontVer int64 = ont.Version

	for {
		remaining := (effectiveMax + 1) - len(rows)
		if remaining <= 0 {
			break
		}
		pageSize := MaxPageSize
		if remaining < pageSize {
			pageSize = remaining
		}
		var page *Page
		switch {
		case req.SavedObjectSetID != "":
			page, err = s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
				ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: req.SavedObjectSetID}},
				OrderBy:         req.OrderBy,
				PageSize:        pageSize,
				PageToken:       pageToken,
				OntologyVersion: req.OntologyVersion,
			})
		case req.ObjectSet != nil:
			page, err = s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
				ObjectSet:       *req.ObjectSet,
				OrderBy:         req.OrderBy,
				PageSize:        pageSize,
				PageToken:       pageToken,
				OntologyVersion: req.OntologyVersion,
			})
		default:
			if targetOTName == "" {
				return nil, apperr.BadRequest("MISSING_OBJECT_TYPE", "objectType, objectSet, or savedObjectSetId is required")
			}
			page, err = s.Search(ctx, c, targetOTName, SearchRequest{
				Where:           req.Where,
				OrderBy:         req.OrderBy,
				PageSize:        pageSize,
				PageToken:       pageToken,
				OntologyVersion: req.OntologyVersion,
			})
		}
		if err != nil {
			return nil, err
		}
		ontVer = page.OntologyVersion
		rows = append(rows, page.Data...)
		if len(rows) > effectiveMax {
			return nil, apperr.BadRequest("EXPORT_ROW_LIMIT_EXCEEDED",
				"export matched more than %d rows (hard limit %d); narrow filters before exporting", effectiveMax, HardExportMaxRows)
		}
		if page.NextPageToken == "" || len(page.Data) == 0 {
			break
		}
		pageToken = page.NextPageToken
	}

	var iface *spec.InterfaceType
	if req.SavedObjectSetID != "" || req.ObjectSet != nil {
		var rawDef objstore.ObjectSetDef
		if req.SavedObjectSetID != "" {
			rawDef = objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: req.SavedObjectSetID}}
		} else {
			rawDef = *req.ObjectSet
		}
		if expanded, eerr := s.expandObjectSet(ctx, ont.APIName, c, &rawDef, 0, nil); eerr == nil {
			if plan, perr := objstore.InspectObjectSet(ont, expanded, nil); perr == nil {
				if plan.Target.Kind == objstore.SetTargetInterface {
					iface = ont.InterfaceTypes[plan.Target.Name]
					if targetOTName == "" && iface != nil {
						targetOTName = "@" + iface.APIName
					}
				} else if targetOTName == "" && plan.Target.Name != "" {
					targetOTName = plan.Target.Name
				}
			}
		}
	}
	if strings.HasPrefix(targetOTName, "@") && iface == nil {
		iface = ont.InterfaceTypes[strings.TrimPrefix(targetOTName, "@")]
	}
	if targetOTName == "" && len(rows) > 0 {
		targetOTName = rows[0].Type
	}
	ot := ont.ObjectTypes[targetOTName]

	// Determine redacted columns, markings seen, and highest sensitivity across schema + rows.
	redactedSet := map[string]struct{}{}
	markingSet := map[string]struct{}{}
	samplePKs := make([]string, 0, audit.MaxSamplePKs)
	bestSens := ""
	inspectOT := func(t *spec.ObjectType) {
		if t == nil {
			return
		}
		bestSens = maxSensitivity(bestSens, objectTypeSensitivity(t))
		for _, m := range t.Markings {
			if m != "" {
				markingSet[m] = struct{}{}
			}
		}
		for _, pn := range t.PropertyOrder {
			if prop := t.Properties[pn]; prop != nil {
				for _, m := range prop.Markings {
					if m != "" {
						markingSet[m] = struct{}{}
					}
				}
			}
		}
	}
	inspectOT(ot)
	seenRowTypes := map[string]bool{}
	for i, r := range rows {
		if i < audit.MaxSamplePKs && r.PK != "" {
			samplePKs = append(samplePKs, r.PK)
		}
		if ot == nil && r.Type != "" && !seenRowTypes[r.Type] {
			seenRowTypes[r.Type] = true
			inspectOT(ont.ObjectTypes[r.Type])
		}
		for _, f := range r.Redacted {
			if f != "" {
				redactedSet[f] = struct{}{}
			}
		}
		for _, m := range r.Markings {
			if m != "" {
				markingSet[m] = struct{}{}
			}
		}
	}
	redactedCols := sortedKeys(redactedSet)
	markingsSeen := sortedKeys(markingSet)

	// Strictly enforce HTTP 428 Checkpoint Justification when sensitive columns or CBAC markings are involved.
	requires428 := pol.ExportRequire428OnSensitive && (sensitivityRank(bestSens) >= sensitivityRank("CONFIDENTIAL") || len(markingsSeen) > 0)
	justification := strings.TrimSpace(req.Justification)
	if requires428 && len([]rune(justification)) < MinExportJustificationLen {
		return nil, apperr.New(http.StatusPreconditionRequired, "EXPORT_JUSTIFICATION_REQUIRED",
			"exporting sensitive or marking-protected objects (%s) requires X-Onto-Checkpoint-Justification (>= %d characters)",
			targetOTName, MinExportJustificationLen)
	}

	// Optional organization row-threshold Four-Eyes approval gate.
	if req.ApprovedJobID == "" && pol.ExportApprovalThresholdRows > 0 && len(rows) > pol.ExportApprovalThresholdRows {
		payloadMap := map[string]any{}
		if raw, merr := json.Marshal(req); merr == nil {
			_ = json.Unmarshal(raw, &payloadMap)
		}
		job, jerr := est.CreateExportJob(ctx, ExportJob{
			OrgID:           orgID,
			Ontology:        ont.APIName,
			ObjectType:      targetOTName,
			Format:          format,
			RowCount:        len(rows),
			RedactedColumns: redactedCols,
			MarkingsSeen:    markingsSeen,
			Justification:   justification,
			Status:          "PENDING_APPROVAL",
			RequestedBy:     c.ID,
			RequestPayload:  payloadMap,
		})
		if jerr != nil {
			return nil, jerr
		}
		if s.Notify != nil {
			_, _ = s.Notify.Emit(ctx, notify.Event{
				Ontology:        ont.APIName,
				Category:        "ACTION_APPROVAL",
				Severity:        "WARNING",
				Title:           fmt.Sprintf("Export approval requested: %s (%d rows)", targetOTName, len(rows)),
				Body:            fmt.Sprintf("User %s requested %s export of %d rows from %s. Justification: %s", c.ID, strings.ToUpper(format), len(rows), targetOTName, justification),
				ResourceKind:    "EXPORT_JOB",
				ResourceID:      job.ID,
				RequesterID:     c.ID,
				ExcludeActorID:  c.ID,
				RecipientGroups: []string{"sys_admin", "platform_admin"},
			})
		}
		return &ExportOutcome{
			PendingApproval: true,
			Job:             job,
			OntologyVersion: ontVer,
			Sensitivity:     bestSens,
			SamplePKs:       samplePKs,
		}, nil
	}

	// Build exportable columns while STRICTLY stripping all __redacted and vector properties!
	columns := resolveExportColumnsWithInterface(ot, iface, rows, req.Columns, redactedSet)

	exportID := req.ApprovedJobID
	if exportID == "" {
		exportID = "exp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	exportedAt := time.Now().UTC()
	digestInput := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%s", orgID, ont.APIName, targetOTName, c.ID, exportID, len(rows), exportedAt.Format(time.RFC3339Nano))
	sum := sha256.Sum256([]byte(digestInput))
	digestHex := hex.EncodeToString(sum[:])
	watermark := fmt.Sprintf("actor=%s | org=%s | exportId=%s | ts=%s | sha256=%s",
		c.ID, orgID, exportID, exportedAt.Format(time.RFC3339), digestHex[:16])

	var payload []byte
	var contentType, ext string
	switch format {
	case "xlsx":
		payload, err = renderWatermarkedXLSX(targetOTName, columns, rows, ot, watermark, c.ID, orgID, exportID, digestHex)
		contentType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		ext = "xlsx"
	case "parquet":
		payload, err = renderWatermarkedParquet(ont.APIName, targetOTName, columns, rows, ot, iface, watermark, c.ID, orgID, exportID, digestHex, exportedAt, redactedCols)
		contentType = "application/vnd.apache.parquet"
		ext = "parquet"
	default:
		payload, err = renderWatermarkedCSV(columns, rows, ot, watermark)
		contentType = "text/csv; charset=utf-8"
		ext = "csv"
	}
	if err != nil {
		return nil, err
	}

	var job *ExportJob
	if req.ApprovedJobID != "" {
		job, err = est.CompleteExportJob(ctx, ont.APIName, req.ApprovedJobID, len(rows), redactedCols, markingsSeen, digestHex)
	} else {
		now := exportedAt
		job, err = est.CreateExportJob(ctx, ExportJob{
			ID:              exportID,
			OrgID:           orgID,
			Ontology:        ont.APIName,
			ObjectType:      targetOTName,
			Format:          format,
			RowCount:        len(rows),
			RedactedColumns: redactedCols,
			MarkingsSeen:    markingsSeen,
			WatermarkDigest: digestHex,
			Justification:   justification,
			Status:          "COMPLETED",
			RequestedBy:     c.ID,
			CompletedAt:     &now,
		})
	}
	if err != nil {
		return nil, err
	}

	safeName := strings.NewReplacer(" ", "_", "@", "iface_").Replace(strings.ToLower(targetOTName))
	if safeName == "" {
		safeName = "objects"
	}
	return &ExportOutcome{
		Job:             job,
		Filename:        fmt.Sprintf("%s_%s_%s.%s", ont.APIName, safeName, exportID, ext),
		ContentType:     contentType,
		Data:            payload,
		Watermark:       watermark,
		OntologyVersion: ontVer,
		Sensitivity:     bestSens,
		SamplePKs:       samplePKs,
	}, nil
}

func resolveExportColumns(ot *spec.ObjectType, rows []ObjectView, requested []string, redactedSet map[string]struct{}) []string {
	return resolveExportColumnsWithInterface(ot, nil, rows, requested, redactedSet)
}

func resolveExportColumnsWithInterface(ot *spec.ObjectType, iface *spec.InterfaceType, rows []ObjectView, requested []string, redactedSet map[string]struct{}) []string {
	candidates := []string{}
	if len(requested) > 0 {
		candidates = append(candidates, requested...)
	} else if iface != nil {
		candidates = append(candidates, "_objectType", "_pk")
		ifaceProps := make([]string, 0, len(iface.Properties))
		for k := range iface.Properties {
			ifaceProps = append(ifaceProps, k)
		}
		sort.Strings(ifaceProps)
		candidates = append(candidates, ifaceProps...)
	} else if ot != nil && len(ot.PropertyOrder) > 0 {
		candidates = append(candidates, ot.PropertyOrder...)
	} else if len(rows) > 0 {
		for k := range rows[0].Properties {
			candidates = append(candidates, k)
		}
		sort.Strings(candidates)
	}
	out := make([]string, 0, len(candidates))
	seen := map[string]bool{}
	for _, col := range candidates {
		col = strings.TrimSpace(col)
		if col == "" || seen[col] {
			continue
		}
		if _, isRed := redactedSet[col]; isRed {
			continue
		}
		if ot != nil {
			if p := ot.Properties[col]; p != nil && p.Type.Base == spec.TVector {
				continue
			}
		}
		if iface != nil {
			if p := iface.Properties[col]; p != nil && p.Type.Base == spec.TVector {
				continue
			}
		}
		seen[col] = true
		out = append(out, col)
	}
	return out
}

func exportCellValue(row ObjectView, col string, ot *spec.ObjectType) any {
	if col == "_objectType" {
		return row.Type
	}
	if col == "_pk" {
		return row.PK
	}
	if ot != nil && col == ot.PrimaryKey {
		return row.PK
	}
	if slices.Contains(row.Redacted, col) {
		return nil
	}
	return row.Properties[col]
}

func exportCellString(row ObjectView, col string, ot *spec.ObjectType) string {
	val := exportCellValue(row, col, ot)
	if val == nil {
		return ""
	}
	switch v := val.(type) {
	case string:
		return v
	case float64, float32, int, int64, bool:
		return fmt.Sprintf("%v", v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(b)
	}
}

func renderWatermarkedParquet(
	ontName, objectType string,
	columns []string,
	rows []ObjectView,
	ot *spec.ObjectType,
	iface *spec.InterfaceType,
	watermark, actor, orgID, exportID, digest string,
	exportedAt time.Time,
	redactedCols []string,
) ([]byte, error) {
	cols := columns
	if len(cols) == 0 {
		cols = []string{"_pk"}
	}
	group := parquet.Group{}
	colKinds := make(map[string]spec.BaseType, len(cols))
	for _, col := range cols {
		var base spec.BaseType = spec.TString
		if col != "_objectType" && col != "_pk" {
			if ot != nil && ot.Properties[col] != nil && ot.Properties[col].Type.Base != spec.TArray {
				base = ot.Properties[col].Type.Base
			} else if iface != nil && iface.Properties[col] != nil && iface.Properties[col].Type.Base != spec.TArray {
				base = iface.Properties[col].Type.Base
			}
		}
		switch base {
		case spec.TBoolean:
			group[col] = parquet.Optional(parquet.Leaf(parquet.BooleanType))
			colKinds[col] = spec.TBoolean
		case spec.TInteger, spec.TLong:
			group[col] = parquet.Optional(parquet.Leaf(parquet.Int64Type))
			colKinds[col] = spec.TLong
		case spec.TDouble, spec.TDecimal:
			group[col] = parquet.Optional(parquet.Leaf(parquet.DoubleType))
			colKinds[col] = spec.TDouble
		default:
			group[col] = parquet.Optional(parquet.String())
			colKinds[col] = spec.TString
		}
	}

	schema := parquet.NewSchema("onto_export", group)
	type colPlan struct {
		name     string
		baseType spec.BaseType
		colIndex int
	}
	plans := make([]colPlan, len(cols))
	for _, col := range cols {
		leaf, ok := schema.Lookup(col)
		if !ok {
			return nil, fmt.Errorf("parquet export schema lookup failed for column %q", col)
		}
		plans[leaf.ColumnIndex] = colPlan{
			name:     col,
			baseType: colKinds[col],
			colIndex: leaf.ColumnIndex,
		}
	}

	cfg, err := parquet.NewWriterConfig(
		schema,
		parquet.KeyValueMetadata(HeaderExportWatermark, watermark),
		parquet.KeyValueMetadata(HeaderExportID, exportID),
		parquet.KeyValueMetadata("X-Onto-Ontology", ontName),
		parquet.KeyValueMetadata("X-Onto-Object-Type", objectType),
		parquet.KeyValueMetadata("X-Onto-Actor", actor),
		parquet.KeyValueMetadata("X-Onto-Org-Id", orgID),
		parquet.KeyValueMetadata("X-Onto-Exported-At", exportedAt.UTC().Format(time.RFC3339)),
		parquet.KeyValueMetadata("X-Onto-Watermark-Digest", digest),
		parquet.KeyValueMetadata(HeaderExportRowCount, strconv.Itoa(len(rows))),
		parquet.KeyValueMetadata(HeaderExportRedacted, strings.Join(redactedCols, ",")),
	)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	w := parquet.NewWriter(&buf, cfg)
	if len(rows) > 0 {
		pqRows := make([]parquet.Row, len(rows))
		for ri, r := range rows {
			vals := make([]parquet.Value, len(plans))
			for _, p := range plans {
				raw := exportCellValue(r, p.name, ot)
				typed, isNull := coerceParquetCell(raw, p.baseType)
				if isNull {
					vals[p.colIndex] = parquet.NullValue().Level(0, 0, p.colIndex)
				} else {
					vals[p.colIndex] = parquet.ValueOf(typed).Level(0, 1, p.colIndex)
				}
			}
			pqRows[ri] = parquet.Row(vals)
		}
		if _, err := w.WriteRows(pqRows); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func coerceParquetCell(raw any, base spec.BaseType) (any, bool) {
	if raw == nil {
		return nil, true
	}
	switch base {
	case spec.TBoolean:
		switch v := raw.(type) {
		case bool:
			return v, false
		case string:
			if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
				return b, false
			}
		}
		return nil, true
	case spec.TLong:
		switch v := raw.(type) {
		case int:
			return int64(v), false
		case int32:
			return int64(v), false
		case int64:
			return v, false
		case float64:
			return int64(v), false
		case float32:
			return int64(v), false
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return n, false
			}
			if f, err := v.Float64(); err == nil {
				return int64(f), false
			}
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n, false
			}
		}
		return nil, true
	case spec.TDouble:
		switch v := raw.(type) {
		case float64:
			return v, false
		case float32:
			return float64(v), false
		case int:
			return float64(v), false
		case int32:
			return float64(v), false
		case int64:
			return float64(v), false
		case json.Number:
			if f, err := v.Float64(); err == nil {
				return f, false
			}
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
				return f, false
			}
		}
		return nil, true
	default:
		switch v := raw.(type) {
		case string:
			return v, false
		case float64, float32, int, int32, int64, bool:
			return fmt.Sprintf("%v", v), false
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return fmt.Sprintf("%v", v), false
			}
			return string(b), false
		}
	}
}

func renderWatermarkedCSV(columns []string, rows []ObjectView, ot *spec.ObjectType, watermark string) ([]byte, error) {
	var buf bytes.Buffer
	// UTF-8 BOM for clean Excel compatibility across CJK/UTF-8 content.
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	buf.WriteString("# ONTO_EXPORT_WATERMARK: ")
	buf.WriteString(watermark)
	buf.WriteString("\n")

	w := csv.NewWriter(&buf)
	if err := w.Write(columns); err != nil {
		return nil, err
	}
	record := make([]string, len(columns))
	for _, r := range rows {
		for i, col := range columns {
			record[i] = exportCellString(r, col, ot)
		}
		if err := w.Write(record); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func renderWatermarkedXLSX(objectType string, columns []string, rows []ObjectView, ot *spec.ObjectType, watermark, actor, orgID, exportID, digest string) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	sheet := "Export"
	if objectType != "" {
		clean := strings.Map(func(r rune) rune {
			if strings.ContainsRune(`\/?*[]`, r) {
				return '_'
			}
			return r
		}, objectType)
		if len(clean) > 28 {
			clean = clean[:28]
		}
		if clean != "" {
			sheet = clean
		}
	}
	defaultSheet := f.GetSheetName(0)
	_ = f.SetSheetName(defaultSheet, sheet)

	// Apply printable header/footer watermark and immutable custom workbook metadata.
	_ = f.SetHeaderFooter(sheet, &excelize.HeaderFooterOptions{
		OddHeader:  "&L" + watermark,
		EvenHeader: "&L" + watermark,
		OddFooter:  "&RCONFIDENTIAL - " + exportID,
	})
	_ = f.SetDocProps(&excelize.DocProperties{
		Creator:     actor,
		Title:       fmt.Sprintf("Governed Ontology Export (%s)", objectType),
		Subject:     watermark,
		Description: fmt.Sprintf("org=%s exportId=%s sha256=%s", orgID, exportID, digest),
	})

	headerStyle, _ := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{Bold: true, Color: "#0F172A"},
		Fill: excelize.Fill{Type: "pattern", Color: []string{"#E2E8F0"}, Pattern: 1},
	})
	wmStyle, _ := f.NewStyle(&excelize.Style{
		Font: &excelize.Font{Italic: true, Size: 9, Color: "#64748B"},
	})

	// Row 1: visible provenance watermark row; Row 2: column headers; Row 3+: governed data rows.
	_ = f.SetCellValue(sheet, "A1", "ONTO_EXPORT_WATERMARK: "+watermark)
	_ = f.SetCellStyle(sheet, "A1", "A1", wmStyle)

	for ci, col := range columns {
		cell, _ := excelize.CoordinatesToCellName(ci+1, 2)
		_ = f.SetCellValue(sheet, cell, col)
		_ = f.SetCellStyle(sheet, cell, cell, headerStyle)
		colName, _ := excelize.ColumnNumberToName(ci + 1)
		_ = f.SetColWidth(sheet, colName, colName, 20)
	}
	for ri, r := range rows {
		for ci, col := range columns {
			cell, _ := excelize.CoordinatesToCellName(ci+1, ri+3)
			_ = f.SetCellValue(sheet, cell, exportCellString(r, col, ot))
		}
	}

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ---------- HTTP Handlers for Governed Watermarked Export ----------

func (h *Handler) exportObjects(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ExportRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req.ObjectType = chi.URLParam(r, "type")
	if req.Justification == "" {
		req.Justification = audit.JustificationFromHeaders(r.Header)
	}
	h.executeExportHTTP(w, r, c, req)
}

func (h *Handler) exportObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ExportRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.Justification == "" {
		req.Justification = audit.JustificationFromHeaders(r.Header)
	}
	h.executeExportHTTP(w, r, c, req)
}

func (h *Handler) exportSavedObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	osID := chi.URLParam(r, "objectSetId")
	if !strings.HasPrefix(osID, "sos_") {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", osID))
		return
	}
	var req ExportRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req.SavedObjectSetID = osID
	if req.Justification == "" {
		req.Justification = audit.JustificationFromHeaders(r.Header)
	}
	h.executeExportHTTP(w, r, c, req)
}

func (h *Handler) executeExportHTTP(w http.ResponseWriter, r *http.Request, c Caller, req ExportRequest) {
	out, err := h.Service.ExportObjects(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "EXPORT", req.ObjectType, req.SavedObjectSetID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if out.PendingApproval {
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
			"status": "PENDING_APPROVAL",
			"job":    out.Job,
		})
		return
	}
	if out.AsyncStream {
		setVersion(w, out.OntologyVersion)
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
			"status": out.Job.Status,
			"job":    out.Job,
		})
		return
	}
	// Strictly record into audit.read_log(channel='export') BEFORE writing export bytes (fail-closed on sensitive!).
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:        ExportAuditChannel,
		Operation:      "EXPORT",
		ObjectType:     out.Job.ObjectType,
		ObjectPK:       out.Job.ID,
		Sensitivity:    out.Sensitivity,
		Markings:       out.Job.MarkingsSeen,
		QueryHash:      audit.QueryHash(req),
		ReturnedCount:  out.Job.RowCount,
		SamplePKs:      out.SamplePKs,
		RedactedFields: out.Job.RedactedColumns,
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"exportId":        out.Job.ID,
			"format":          out.Job.Format,
			"watermark":       out.Watermark,
			"watermarkDigest": out.Job.WatermarkDigest,
			"justification":   out.Job.Justification,
		},
	}) {
		return
	}
	setVersion(w, out.OntologyVersion)
	w.Header().Set("Content-Type", out.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, out.Filename))
	w.Header().Set(HeaderExportWatermark, out.Watermark)
	w.Header().Set(HeaderExportID, out.Job.ID)
	w.Header().Set(HeaderExportRowCount, fmt.Sprintf("%d", out.Job.RowCount))
	if len(out.Job.RedactedColumns) > 0 {
		w.Header().Set(HeaderExportRedacted, strings.Join(out.Job.RedactedColumns, ","))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out.Data)
}

type exportJobView struct {
	ExportJob
	CanDecide             bool     `json:"canDecide"`
	CannotDecideReasons   []string `json:"cannotDecideReasons,omitempty"`
	CurrentStageAssignees []string `json:"currentStageAssignees,omitempty"`
}

func decorateExportJobs(jobs []ExportJob, callerID string, isAdmin bool) []exportJobView {
	views := make([]exportJobView, 0, len(jobs))
	for _, j := range jobs {
		v := exportJobView{
			ExportJob:             j,
			CurrentStageAssignees: []string{"platform_admin"},
		}
		if j.Status == "PENDING_APPROVAL" {
			var reasons []string
			if strings.EqualFold(j.RequestedBy, callerID) {
				reasons = append(reasons, "SELF_APPROVAL_FORBIDDEN")
			}
			if !isAdmin {
				reasons = append(reasons, "STAGE_NOT_ASSIGNED")
			}
			v.CannotDecideReasons = reasons
			v.CanDecide = len(reasons) == 0
		}
		views = append(views, v)
	}
	return views
}

func (h *Handler) listExportJobs(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	isAdmin := auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles})
	jobs, err := h.Service.exportStore().ListExportJobs(callerCtx(r.Context(), c), ont, c.ID, isAdmin, 50)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	views := decorateExportJobs(jobs, c.ID, isAdmin)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": views, "total": len(views)})
}

func (h *Handler) listAllExportJobs(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ont := strings.TrimSpace(r.URL.Query().Get("ontology"))
	isAdmin := auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles})
	jobs, err := h.Service.exportStore().ListExportJobs(callerCtx(r.Context(), c), ont, c.ID, isAdmin, 100)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	views := decorateExportJobs(jobs, c.ID, isAdmin)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": views, "total": len(views)})
}

func (h *Handler) decideExportJob(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if !auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles}) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "platform_admin required to approve or reject export jobs"))
		return
	}
	var body struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	trimmedNote := strings.TrimSpace(body.Note)
	noteRunes := utf8.RuneCountInString(trimmedNote)
	if noteRunes > 500 {
		httpx.WriteError(w, r, apperr.BadRequest("COMMENT_TOO_LONG", "approval comment must not exceed 500 characters (got %d)", noteRunes))
		return
	}
	if !body.Approve && noteRunes == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("REJECTION_COMMENT_REQUIRED", "rejection comment is required"))
		return
	}
	ctx := callerCtx(r.Context(), c)
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.Service.exportStore().GetExportJob(ctx, ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.EqualFold(job.RequestedBy, c.ID) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN", "requesters cannot approve or reject their own export request"))
		return
	}
	nextStatus := "REJECTED"
	if body.Approve {
		nextStatus = "APPROVED"
	}
	updated, err := h.Service.exportStore().DecideExportJob(ctx, ont, jobID, c.ID, nextStatus, trimmedNote)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if body.Approve && strings.EqualFold(updated.Mode, "async_stream") {
		if launched, lerr := h.Service.LaunchApprovedAsyncStreamExport(ctx, c, ont, updated); lerr == nil && launched != nil {
			updated = launched
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"job": updated})
}

func (h *Handler) getExportJob(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ctx := callerCtx(r.Context(), c)
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.Service.exportStore().GetExportJob(ctx, ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	isAdmin := auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles})
	if !isAdmin && !strings.EqualFold(job.RequestedBy, c.ID) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "only the requester or a platform admin may inspect this export job"))
		return
	}
	views := decorateExportJobs([]ExportJob{*job}, c.ID, isAdmin)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"job": views[0]})
}

func (h *Handler) downloadApprovedExportJob(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ctx := callerCtx(r.Context(), c)
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.Service.exportStore().GetExportJob(ctx, ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	isAdmin := auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles})
	if !isAdmin && !strings.EqualFold(job.RequestedBy, c.ID) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "only the requester or a platform admin may download this export job"))
		return
	}
	// Strictly re-verify dual-mode CBAC Markings on download so revoked markings block artifact access immediately!
	if len(job.MarkingsSeen) > 0 && !authz.SatisfiesMarkings(c.Markings, job.MarkingsSeen) {
		err := apperr.New(http.StatusForbidden, "MARKING_NOT_HELD", "caller lacks required markings %v to download export %q", job.MarkingsSeen, job.ID)
		h.recordDeniedRead(r, c, "EXPORT_DOWNLOAD", job.ObjectType, job.ID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if job.S3Key != "" && job.Status == "COMPLETED" {
		h.downloadStreamedExportArtifact(w, r, c, job)
		return
	}
	if job.Status != "APPROVED" && job.Status != "COMPLETED" {
		httpx.WriteError(w, r, apperr.New(http.StatusConflict, "EXPORT_NOT_APPROVED", "export job %q has status %s and cannot be downloaded", jobID, job.Status))
		return
	}
	var req ExportRequest
	if raw, merr := json.Marshal(job.RequestPayload); merr == nil {
		_ = json.Unmarshal(raw, &req)
	}
	req.ObjectType = job.ObjectType
	req.Format = job.Format
	req.Justification = job.Justification
	req.ApprovedJobID = job.ID
	h.executeExportHTTP(w, r, c, req)
}
