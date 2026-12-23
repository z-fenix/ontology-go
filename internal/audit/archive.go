package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"
	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/attachment"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

// Cold-archive table identifiers and receipt lifecycle statuses.
const (
	TableIAMAuditLog        = "iam.audit_log"
	TableSecretAudit        = "oms.secret_audit"
	TableCheckpointEvent    = "iam.checkpoint_event"
	TableReadAuditLog       = "audit.read_log"
	DefaultArchiveCron      = "30 2 * * *"
	DefaultArchiveInterval  = time.Hour
	DefaultMaxReadBackBytes = 256 << 20 // 256 MiB

	ArchiveStatusArchived = "ARCHIVED"
	ArchiveStatusPruned   = "PRUNED"
	ArchiveStatusFailed   = "FAILED"
)

// AllAuditTables lists the four immutable compliance ledgers archived to S3 Parquet.
var AllAuditTables = []string{
	TableIAMAuditLog,
	TableSecretAudit,
	TableCheckpointEvent,
	TableReadAuditLog,
}

var (
	// ErrArchiveNotConfigured indicates S3 cold storage or archiveS3Prefix is not configured.
	ErrArchiveNotConfigured = errors.New("audit cold archive storage or archiveS3Prefix is not configured")
	// ErrArchiveAlreadyRunning indicates another replica currently holds the org advisory lock.
	ErrArchiveAlreadyRunning = errors.New("audit cold archive is already running for this organization")
	// ErrArchiveReceiptNotFound indicates the requested receipt does not exist for the organization.
	ErrArchiveReceiptNotFound = errors.New("audit archive receipt not found")
)

// ArchiveReceipt mirrors iam.audit_archive_receipt.
type ArchiveReceipt struct {
	ID             string     `json:"id"`
	OrgID          string     `json:"orgId"`
	TableName      string     `json:"tableName"`
	ArchiveDate    string     `json:"archiveDate"` // YYYY-MM-DD (UTC)
	RowCount       int64      `json:"rowCount"`
	ByteSize       int64      `json:"byteSize"`
	ParquetKey     string     `json:"parquetKey"`
	ManifestKey    string     `json:"manifestKey"`
	ParquetSHA256  string     `json:"parquetSha256"`
	ManifestSHA256 string     `json:"manifestSha256"`
	HashAlg        string     `json:"hashAlg,omitempty"`
	FirstEntryHash string     `json:"firstEntryHash,omitempty"`
	LastEntryHash  string     `json:"lastEntryHash,omitempty"`
	ChainVerified  bool       `json:"chainVerified"`
	PrunedRows     int64      `json:"prunedRows"`
	Status         string     `json:"status"` // ARCHIVED | PRUNED | FAILED
	ErrorMessage   string     `json:"errorMessage,omitempty"`
	TriggeredBy    string     `json:"triggeredBy,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	VerifiedAt     *time.Time `json:"verifiedAt,omitempty"`
	PrunedAt       *time.Time `json:"prunedAt,omitempty"`
}

// ArchiveManifest is written alongside each Parquet file as <receipt_id>.manifest.json.
type ArchiveManifest struct {
	SchemaVersion  string `json:"schemaVersion"`
	ReceiptID      string `json:"receiptId"`
	OrgID          string `json:"orgId"`
	TableName      string `json:"tableName"`
	ArchiveDate    string `json:"archiveDate"`
	RowCount       int64  `json:"rowCount"`
	ByteSize       int64  `json:"byteSize"`
	ParquetKey     string `json:"parquetKey"`
	ParquetSHA256  string `json:"parquetSha256"`
	HashAlg        string `json:"hashAlg,omitempty"`
	FirstEntryHash string `json:"firstEntryHash,omitempty"`
	LastEntryHash  string `json:"lastEntryHash,omitempty"`
	ChainVerified  bool   `json:"chainVerified"`
	ExportedAt     string `json:"exportedAt"`
	TriggeredBy    string `json:"triggeredBy,omitempty"`
}

// ArchiveRunOptions parameterizes a manual or scheduled cold-archive execution.
type ArchiveRunOptions struct {
	Tables           []string   `json:"tables,omitempty"`
	BeforeDate       *time.Time `json:"beforeDate,omitempty"`
	Prune            *bool      `json:"prune,omitempty"` // nil inherits policy.prune_after_archive
	DryRun           bool       `json:"dryRun"`
	TriggeredBy      string     `json:"triggeredBy,omitempty"`
	MaxReadBackBytes int64      `json:"-"`
}

// ArchiveTablePlan describes candidate UTC days found during dry-run or execution.
type ArchiveTablePlan struct {
	TableName     string   `json:"tableName"`
	PendingDates  []string `json:"pendingDates"`
	PrunableDates []string `json:"prunableDates"`
	ArchivedDays  int      `json:"archivedDays"`
	PrunedDays    int      `json:"prunedDays"`
	ArchivedRows  int64    `json:"archivedRows"`
	ArchivedBytes int64    `json:"archivedBytes"`
	PrunedRows    int64    `json:"prunedRows"`
	Error         string   `json:"error,omitempty"`
}

// ArchiveRunSummary summarizes one org-level cold-archive run.
type ArchiveRunSummary struct {
	OrgID           string             `json:"orgId"`
	DryRun          bool               `json:"dryRun"`
	PruneRequested  bool               `json:"pruneRequested"`
	RetentionDays   int                `json:"retentionDays"`
	BeforeDate      string             `json:"beforeDate"`
	PruneCutoffDate string             `json:"pruneCutoffDate"`
	ArchiveS3Prefix string             `json:"archiveS3Prefix"`
	Tables          []ArchiveTablePlan `json:"tables"`
	Receipts        []ArchiveReceipt   `json:"receipts"`
	TotalArchived   int64              `json:"totalArchivedRows"`
	TotalBytes      int64              `json:"totalArchivedBytes"`
	TotalPruned     int64              `json:"totalPrunedRows"`
	Failures        int                `json:"failures"`
}

// ArchiveDownloadInfo returns a short-lived presigned URL and checksum metadata for an archive artifact.
type ArchiveDownloadInfo struct {
	ReceiptID   string    `json:"receiptId"`
	Kind        string    `json:"kind"` // parquet | manifest
	Filename    string    `json:"filename"`
	ContentType string    `json:"contentType"`
	SHA256      string    `json:"sha256"`
	DownloadURL string    `json:"downloadUrl"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// ArchiveBlobsFromEnv constructs the S3 client for cold audit archives, allowing
// ONTO_AUDIT_ARCHIVE_S3_BUCKET to override ONTO_S3_BUCKET for dedicated WORM / Object Lock buckets.
func ArchiveBlobsFromEnv() *attachment.S3Client {
	cli := attachment.S3FromEnv()
	if cli == nil {
		// Still allow dedicated archive bucket when ONTO_S3_ENDPOINT is set without ONTO_S3_BUCKET.
		ep := strings.TrimSpace(os.Getenv("ONTO_S3_ENDPOINT"))
		bucket := strings.TrimSpace(os.Getenv("ONTO_AUDIT_ARCHIVE_S3_BUCKET"))
		if ep == "" || bucket == "" {
			return nil
		}
		return &attachment.S3Client{
			Endpoint:        ep,
			PublicEndpoint:  strings.TrimSpace(os.Getenv("ONTO_S3_PUBLIC_ENDPOINT")),
			Region:          os.Getenv("ONTO_S3_REGION"),
			Bucket:          bucket,
			AccessKeyID:     os.Getenv("ONTO_S3_ACCESS_KEY"),
			SecretAccessKey: os.Getenv("ONTO_S3_SECRET_KEY"),
			SessionToken:    os.Getenv("ONTO_S3_SESSION_TOKEN"),
			PathStyle:       os.Getenv("ONTO_S3_PATH_STYLE") != "false",
		}
	}
	if override := strings.TrimSpace(os.Getenv("ONTO_AUDIT_ARCHIVE_S3_BUCKET")); override != "" {
		cli.Bucket = override
	}
	return cli
}

// ArchiveIntervalFromEnv reads ONTO_AUDIT_ARCHIVE_INTERVAL (default 1h).
func ArchiveIntervalFromEnv() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("ONTO_AUDIT_ARCHIVE_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return DefaultArchiveInterval
}

// Archiver exports tamper-evident daily Parquet cold archives to S3, verifies read-back SHA-256,
// persists iam.audit_archive_receipt rows, and optionally prunes >retention_days (>=180d) hot records.
type Archiver struct {
	Pool     *pgxpool.Pool
	Blobs    attachment.BlobStorage
	Now      func() time.Time
	OnMetric func(orgID, tableName, outcome string, rows, byteSize int64)
}

func (a *Archiver) now() time.Time {
	if a != nil && a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a *Archiver) recordMetric(orgID, tableName, outcome string, rows, byteSize int64) {
	if a != nil && a.OnMetric != nil {
		a.OnMetric(orgID, tableName, outcome, rows, byteSize)
	}
}

type retentionPolicyRow struct {
	OrgID              string
	RetentionDays      int
	ArchiveS3Prefix    string
	AutoArchiveEnabled bool
	ArchiveCron        string
	PruneAfterArchive  bool
}

func (a *Archiver) loadRetentionPolicy(ctx context.Context, orgID string) (retentionPolicyRow, error) {
	pol := retentionPolicyRow{
		OrgID:             orgID,
		RetentionDays:     MinRetentionDays,
		ArchiveCron:       DefaultArchiveCron,
		PruneAfterArchive: true,
	}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT org_id, retention_days, archive_s3_prefix, auto_archive_enabled, archive_cron, prune_after_archive
FROM iam.audit_retention_policy
WHERE org_id = $1`, orgID).Scan(
			&pol.OrgID, &pol.RetentionDays, &pol.ArchiveS3Prefix,
			&pol.AutoArchiveEnabled, &pol.ArchiveCron, &pol.PruneAfterArchive,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return pol, nil
	}
	if err != nil {
		return pol, err
	}
	if pol.RetentionDays < MinRetentionDays {
		pol.RetentionDays = MinRetentionDays
	}
	if strings.TrimSpace(pol.ArchiveCron) == "" {
		pol.ArchiveCron = DefaultArchiveCron
	}
	return pol, nil
}

// RunOrgArchive runs cold-archive export, read-back verification, and optional >retention_days pruning
// for one organization under a PostgreSQL session advisory lock.
func (a *Archiver) RunOrgArchive(ctx context.Context, orgID string, opts ArchiveRunOptions) (*ArchiveRunSummary, error) {
	if a == nil || a.Pool == nil {
		return nil, errors.New("audit archiver pool is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)

	pol, err := a.loadRetentionPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}
	prefix := cleanS3Prefix(pol.ArchiveS3Prefix)
	if a.Blobs == nil || prefix == "" {
		return nil, ErrArchiveNotConfigured
	}

	prune := pol.PruneAfterArchive
	if opts.Prune != nil {
		prune = *opts.Prune
	}
	now := a.now()
	beforeDate := utcDayStart(now)
	if opts.BeforeDate != nil && !opts.BeforeDate.IsZero() {
		beforeDate = utcDayStart(opts.BeforeDate.UTC())
	}
	retentionDays := pol.RetentionDays
	if retentionDays < MinRetentionDays {
		retentionDays = MinRetentionDays
	}
	pruneCutoff := now.AddDate(0, 0, -retentionDays)

	tables, err := normalizeAuditTables(opts.Tables)
	if err != nil {
		return nil, err
	}
	triggeredBy := strings.TrimSpace(opts.TriggeredBy)
	if triggeredBy == "" {
		triggeredBy = "manual"
	}
	maxReadBack := opts.MaxReadBackBytes
	if maxReadBack <= 0 {
		maxReadBack = DefaultMaxReadBackBytes
	}

	summary := &ArchiveRunSummary{
		OrgID:           orgID,
		DryRun:          opts.DryRun,
		PruneRequested:  prune,
		RetentionDays:   retentionDays,
		BeforeDate:      beforeDate.Format("2006-01-02"),
		PruneCutoffDate: pruneCutoff.Format("2006-01-02"),
		ArchiveS3Prefix: prefix,
		Tables:          make([]ArchiveTablePlan, 0, len(tables)),
		Receipts:        []ArchiveReceipt{},
	}

	// Acquire a dedicated connection for session-level advisory lock exclusivity across replicas.
	lockConn, err := a.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire archive lock connection: %w", err)
	}
	defer lockConn.Release()

	lockKey := "audit_archive:" + orgID
	var acquired bool
	if err := lockConn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, lockKey).Scan(&acquired); err != nil {
		return nil, fmt.Errorf("acquire archive advisory lock: %w", err)
	}
	if !acquired {
		return nil, ErrArchiveAlreadyRunning
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = lockConn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockKey)
	}()

	for _, table := range tables {
		plan, receipts, tableErr := a.processTable(ctx, orgID, table, prefix, beforeDate, pruneCutoff, prune, opts.DryRun, triggeredBy, maxReadBack)
		if tableErr != nil {
			plan.Error = tableErr.Error()
			summary.Failures++
		}
		summary.Tables = append(summary.Tables, plan)
		summary.Receipts = append(summary.Receipts, receipts...)
		summary.TotalArchived += plan.ArchivedRows
		summary.TotalBytes += plan.ArchivedBytes
		summary.TotalPruned += plan.PrunedRows
	}

	return summary, nil
}

func (a *Archiver) processTable(
	ctx context.Context,
	orgID, table, prefix string,
	beforeDate, pruneCutoff time.Time,
	prune, dryRun bool,
	triggeredBy string,
	maxReadBack int64,
) (ArchiveTablePlan, []ArchiveReceipt, error) {
	plan := ArchiveTablePlan{
		TableName:     table,
		PendingDates:  []string{},
		PrunableDates: []string{},
	}
	var receipts []ArchiveReceipt

	pendingDays, err := a.findPendingArchiveDays(ctx, orgID, table, beforeDate)
	if err != nil {
		a.recordMetric(orgID, table, "failed", 0, 0)
		return plan, receipts, err
	}
	for _, d := range pendingDays {
		plan.PendingDates = append(plan.PendingDates, d.Format("2006-01-02"))
		if prune && isDayEligibleForPrune(d, pruneCutoff) {
			plan.PrunableDates = append(plan.PrunableDates, d.Format("2006-01-02"))
		}
	}

	// Also find previously ARCHIVED (not yet pruned) receipts that are now older than retention_days.
	var unprunedReceipts []ArchiveReceipt
	if prune {
		unprunedReceipts, err = a.findPrunableArchivedReceipts(ctx, orgID, table, pruneCutoff)
		if err != nil {
			a.recordMetric(orgID, table, "failed", 0, 0)
			return plan, receipts, err
		}
		for _, r := range unprunedReceipts {
			if !slices.Contains(plan.PrunableDates, r.ArchiveDate) {
				plan.PrunableDates = append(plan.PrunableDates, r.ArchiveDate)
			}
		}
	}
	slices.Sort(plan.PrunableDates)

	if dryRun {
		return plan, receipts, nil
	}

	// Phase A: Export and verify all pending UTC days.
	var tableErrs []error
	for _, day := range pendingDays {
		rec, err := a.archiveOneDay(ctx, orgID, table, prefix, day, triggeredBy, maxReadBack)
		if rec != nil {
			receipts = append(receipts, *rec)
		}
		if err != nil {
			a.recordMetric(orgID, table, "failed", 0, 0)
			tableErrs = append(tableErrs, err)
			continue
		}
		if rec == nil {
			continue
		}
		plan.ArchivedDays++
		plan.ArchivedRows += rec.RowCount
		plan.ArchivedBytes += rec.ByteSize
		a.recordMetric(orgID, table, "archived", rec.RowCount, rec.ByteSize)

		if prune && isDayEligibleForPrune(day, pruneCutoff) {
			prunedRec, perr := a.pruneVerifiedReceipt(ctx, orgID, *rec, day, triggeredBy, maxReadBack, false)
			if perr != nil {
				a.recordMetric(orgID, table, "failed", 0, 0)
				tableErrs = append(tableErrs, perr)
				continue
			}
			receipts[len(receipts)-1] = prunedRec
			plan.PrunedDays++
			plan.PrunedRows += prunedRec.PrunedRows
			a.recordMetric(orgID, table, "pruned", prunedRec.PrunedRows, 0)
		}
	}

	// Phase B: Prune previously ARCHIVED receipts that have now aged past retention_days (re-verifying S3 SHA-256 first).
	for _, existing := range unprunedReceipts {
		day, perr := time.Parse("2006-01-02", existing.ArchiveDate)
		if perr != nil {
			continue
		}
		prunedRec, err := a.pruneVerifiedReceipt(ctx, orgID, existing, day.UTC(), triggeredBy, maxReadBack, true)
		if err != nil {
			a.recordMetric(orgID, table, "failed", 0, 0)
			tableErrs = append(tableErrs, err)
			continue
		}
		receipts = append(receipts, prunedRec)
		plan.PrunedDays++
		plan.PrunedRows += prunedRec.PrunedRows
		a.recordMetric(orgID, table, "pruned", prunedRec.PrunedRows, 0)
	}

	return plan, receipts, errors.Join(tableErrs...)
}

func (a *Archiver) findPendingArchiveDays(ctx context.Context, orgID, table string, beforeDate time.Time) ([]time.Time, error) {
	var days []time.Time
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		var q string
		switch table {
		case TableIAMAuditLog:
			q = `
SELECT DISTINCT (created_at AT TIME ZONE 'UTC')::date AS d
FROM iam.audit_log
WHERE (org_id = $1 OR ($1 = 'default' AND org_id = ''))
  AND created_at < $2
  AND NOT EXISTS (
    SELECT 1 FROM iam.audit_archive_receipt r
    WHERE r.org_id = $1 AND r.table_name = $3
      AND r.archive_date = (iam.audit_log.created_at AT TIME ZONE 'UTC')::date
      AND r.status IN ('ARCHIVED', 'PRUNED')
  )
ORDER BY d ASC`
		case TableSecretAudit:
			q = `
SELECT DISTINCT (recorded_at AT TIME ZONE 'UTC')::date AS d
FROM oms.secret_audit
WHERE org_id = $1
  AND recorded_at < $2
  AND NOT EXISTS (
    SELECT 1 FROM iam.audit_archive_receipt r
    WHERE r.org_id = $1 AND r.table_name = $3
      AND r.archive_date = (oms.secret_audit.recorded_at AT TIME ZONE 'UTC')::date
      AND r.status IN ('ARCHIVED', 'PRUNED')
  )
ORDER BY d ASC`
		case TableCheckpointEvent:
			q = `
SELECT DISTINCT (recorded_at AT TIME ZONE 'UTC')::date AS d
FROM iam.checkpoint_event
WHERE org_id = $1
  AND recorded_at < $2
  AND NOT EXISTS (
    SELECT 1 FROM iam.audit_archive_receipt r
    WHERE r.org_id = $1 AND r.table_name = $3
      AND r.archive_date = (iam.checkpoint_event.recorded_at AT TIME ZONE 'UTC')::date
      AND r.status IN ('ARCHIVED', 'PRUNED')
  )
ORDER BY d ASC`
		case TableReadAuditLog:
			q = `
SELECT DISTINCT (recorded_at AT TIME ZONE 'UTC')::date AS d
FROM audit.read_log
WHERE org_id = $1
  AND recorded_at < $2
  AND NOT EXISTS (
    SELECT 1 FROM iam.audit_archive_receipt r
    WHERE r.org_id = $1 AND r.table_name = $3
      AND r.archive_date = (audit.read_log.recorded_at AT TIME ZONE 'UTC')::date
      AND r.status IN ('ARCHIVED', 'PRUNED')
  )
ORDER BY d ASC`
		default:
			return fmt.Errorf("unsupported audit table %q", table)
		}

		rows, err := tx.Query(ctx, q, orgID, beforeDate, table)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d time.Time
			if err := rows.Scan(&d); err != nil {
				return err
			}
			days = append(days, utcDayStart(d))
		}
		return rows.Err()
	})
	return days, err
}

func (a *Archiver) findPrunableArchivedReceipts(ctx context.Context, orgID, table string, pruneCutoff time.Time) ([]ArchiveReceipt, error) {
	// A receipt for day D covers [D 00:00Z, D+1 00:00Z). Every row is strictly < pruneCutoff
	// when D + 1 day <= pruneCutoff, i.e., D <= utcDayStart(pruneCutoff) - 1 day.
	maxEligibleDay := utcDayStart(pruneCutoff).AddDate(0, 0, -1)
	var out []ArchiveReceipt
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, table_name, archive_date, row_count, byte_size,
       parquet_key, manifest_key, parquet_sha256, manifest_sha256, hash_alg,
       first_entry_hash, last_entry_hash, chain_verified, pruned_rows,
       status, error_message, triggered_by, created_at, verified_at, pruned_at
FROM iam.audit_archive_receipt
WHERE org_id = $1 AND table_name = $2 AND status = 'ARCHIVED' AND archive_date <= $3
ORDER BY archive_date ASC`, orgID, table, maxEligibleDay)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanArchiveReceipt(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

type exportedDayPayload struct {
	parquetBytes   []byte
	rowCount       int64
	firstEntryHash string
	lastEntryHash  string
	chainVerified  bool
}

func (a *Archiver) archiveOneDay(
	ctx context.Context,
	orgID, table, prefix string,
	day time.Time,
	triggeredBy string,
	maxReadBack int64,
) (*ArchiveReceipt, error) {
	dayStart := utcDayStart(day)
	dayEnd := dayStart.Add(24 * time.Hour)
	dayStr := dayStart.Format("2006-01-02")

	payload, err := a.exportDayParquet(ctx, orgID, table, dayStart, dayEnd)
	if err != nil {
		return a.recordFailedReceipt(ctx, orgID, table, dayStart, triggeredBy, "", "", err), err
	}
	if payload.rowCount == 0 {
		return nil, nil
	}

	receiptID := "arc_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	tableSlug := strings.ReplaceAll(table, ".", "_")
	baseKey := fmt.Sprintf("%s/%s/%s/dt=%s/%s", prefix, orgID, tableSlug, dayStr, receiptID)
	parquetKey := baseKey + ".parquet"
	manifestKey := baseKey + ".manifest.json"

	hashAlg := ontocrypto.DefaultHashAlg()
	parquetSum := ontocrypto.HashHex(hashAlg, payload.parquetBytes)
	exportedAt := a.now()
	manifest := ArchiveManifest{
		SchemaVersion:  "1.1",
		ReceiptID:      receiptID,
		OrgID:          orgID,
		TableName:      table,
		ArchiveDate:    dayStr,
		RowCount:       payload.rowCount,
		ByteSize:       int64(len(payload.parquetBytes)),
		ParquetKey:     parquetKey,
		ParquetSHA256:  parquetSum,
		HashAlg:        hashAlg,
		FirstEntryHash: payload.firstEntryHash,
		LastEntryHash:  payload.lastEntryHash,
		ChainVerified:  payload.chainVerified,
		ExportedAt:     exportedAt.Format(time.RFC3339),
		TriggeredBy:    triggeredBy,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return a.recordFailedReceipt(ctx, orgID, table, dayStart, triggeredBy, parquetKey, manifestKey, err), err
	}
	manifestSum := ontocrypto.HashHex(hashAlg, manifestBytes)

	if err := a.Blobs.PutObject(ctx, parquetKey, "application/vnd.apache.parquet", payload.parquetBytes); err != nil {
		return a.recordFailedReceipt(ctx, orgID, table, dayStart, triggeredBy, parquetKey, manifestKey, fmt.Errorf("upload parquet: %w", err)), err
	}
	if err := a.Blobs.PutObject(ctx, manifestKey, "application/json", manifestBytes); err != nil {
		_ = a.Blobs.DeleteObject(ctx, parquetKey)
		return a.recordFailedReceipt(ctx, orgID, table, dayStart, triggeredBy, parquetKey, manifestKey, fmt.Errorf("upload manifest: %w", err)), err
	}

	// Mandatory read-back digest verification before persisting ARCHIVED or ever allowing pruning.
	readBack, err := a.Blobs.GetObject(ctx, parquetKey, maxReadBack)
	if err != nil {
		_ = a.Blobs.DeleteObject(ctx, parquetKey)
		_ = a.Blobs.DeleteObject(ctx, manifestKey)
		verr := fmt.Errorf("read-back verification failed for %s: %w", parquetKey, err)
		return a.recordFailedReceipt(ctx, orgID, table, dayStart, triggeredBy, parquetKey, manifestKey, verr), verr
	}
	if gotSum := ontocrypto.HashHex(hashAlg, readBack); gotSum != parquetSum {
		_ = a.Blobs.DeleteObject(ctx, parquetKey)
		_ = a.Blobs.DeleteObject(ctx, manifestKey)
		verr := fmt.Errorf("read-back %s mismatch for %s: expected %s, got %s", hashAlg, parquetKey, parquetSum, gotSum)
		return a.recordFailedReceipt(ctx, orgID, table, dayStart, triggeredBy, parquetKey, manifestKey, verr), verr
	}

	verifiedAt := a.now()
	rec := ArchiveReceipt{
		ID:             receiptID,
		OrgID:          orgID,
		TableName:      table,
		ArchiveDate:    dayStr,
		RowCount:       payload.rowCount,
		ByteSize:       int64(len(payload.parquetBytes)),
		ParquetKey:     parquetKey,
		ManifestKey:    manifestKey,
		ParquetSHA256:  parquetSum,
		ManifestSHA256: manifestSum,
		HashAlg:        hashAlg,
		FirstEntryHash: payload.firstEntryHash,
		LastEntryHash:  payload.lastEntryHash,
		ChainVerified:  payload.chainVerified,
		Status:         ArchiveStatusArchived,
		TriggeredBy:    triggeredBy,
		CreatedAt:      verifiedAt,
		VerifiedAt:     &verifiedAt,
	}
	if err := a.insertReceipt(ctx, orgID, dayStart, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (a *Archiver) recordFailedReceipt(ctx context.Context, orgID, table string, day time.Time, triggeredBy, parquetKey, manifestKey string, cause error) *ArchiveReceipt {
	rec := ArchiveReceipt{
		ID:           "arc_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:        orgID,
		TableName:    table,
		ArchiveDate:  day.Format("2006-01-02"),
		ParquetKey:   parquetKey,
		ManifestKey:  manifestKey,
		Status:       ArchiveStatusFailed,
		ErrorMessage: truncateError(cause.Error(), 1000),
		TriggeredBy:  triggeredBy,
		CreatedAt:    a.now(),
	}
	if err := a.insertReceipt(ctx, orgID, day, &rec); err != nil {
		slog.WarnContext(ctx, "audit archive: failed to persist FAILED receipt", "org", orgID, "table", table, "date", rec.ArchiveDate, "err", err)
		return &rec
	}
	return &rec
}

func (a *Archiver) insertReceipt(ctx context.Context, orgID string, day time.Time, rec *ArchiveReceipt) error {
	if rec.HashAlg == "" {
		rec.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		rec.HashAlg = ontocrypto.NormalizeHashAlg(rec.HashAlg)
	}
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.audit_archive_receipt
  (id, org_id, table_name, archive_date, row_count, byte_size,
   parquet_key, manifest_key, parquet_sha256, manifest_sha256, hash_alg,
   first_entry_hash, last_entry_hash, chain_verified, pruned_rows,
   status, error_message, triggered_by, verified_at, pruned_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
RETURNING created_at`,
			rec.ID, rec.OrgID, rec.TableName, day, rec.RowCount, rec.ByteSize,
			rec.ParquetKey, rec.ManifestKey, rec.ParquetSHA256, rec.ManifestSHA256, rec.HashAlg,
			rec.FirstEntryHash, rec.LastEntryHash, rec.ChainVerified, rec.PrunedRows,
			rec.Status, rec.ErrorMessage, rec.TriggeredBy, rec.VerifiedAt, rec.PrunedAt,
		).Scan(&rec.CreatedAt)
	})
}

func (a *Archiver) pruneVerifiedReceipt(
	ctx context.Context,
	orgID string,
	rec ArchiveReceipt,
	day time.Time,
	triggeredBy string,
	maxReadBack int64,
	reverifyS3 bool,
) (ArchiveReceipt, error) {
	if rec.ParquetKey == "" || rec.ParquetSHA256 == "" {
		return rec, fmt.Errorf("cannot prune %s %s without verified parquet receipt", rec.TableName, rec.ArchiveDate)
	}
	if reverifyS3 {
		data, err := a.Blobs.GetObject(ctx, rec.ParquetKey, maxReadBack)
		if err != nil {
			return rec, fmt.Errorf("re-verify S3 parquet %s before prune: %w", rec.ParquetKey, err)
		}
		if got := ontocrypto.HashHex(ontocrypto.NormalizeHashAlg(rec.HashAlg), data); got != rec.ParquetSHA256 {
			return rec, fmt.Errorf("S3 parquet %s mismatch before prune for %s: expected %s, got %s", ontocrypto.NormalizeHashAlg(rec.HashAlg), rec.ParquetKey, rec.ParquetSHA256, got)
		}
	}

	dayStart := utcDayStart(day)
	dayEnd := dayStart.Add(24 * time.Hour)
	var deleted int64
	var prunedAt time.Time

	err := tenant.WithTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL app.audit_purge_authorized = 'true'`); err != nil {
			return err
		}
		var delSQL string
		switch rec.TableName {
		case TableIAMAuditLog:
			delSQL = `DELETE FROM iam.audit_log WHERE (org_id = $1 OR ($1 = 'default' AND org_id = '')) AND created_at >= $2 AND created_at < $3`
		case TableSecretAudit:
			delSQL = `DELETE FROM oms.secret_audit WHERE org_id = $1 AND recorded_at >= $2 AND recorded_at < $3`
		case TableCheckpointEvent:
			delSQL = `DELETE FROM iam.checkpoint_event WHERE org_id = $1 AND recorded_at >= $2 AND recorded_at < $3`
		case TableReadAuditLog:
			delSQL = `DELETE FROM audit.read_log WHERE org_id = $1 AND recorded_at >= $2 AND recorded_at < $3`
		default:
			return fmt.Errorf("unsupported audit table %q", rec.TableName)
		}

		tag, err := tx.Exec(ctx, delSQL, orgID, dayStart, dayEnd)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected()

		prunedAt = a.now()
		if _, err := tx.Exec(ctx, `
UPDATE iam.audit_archive_receipt
SET status = 'PRUNED', pruned_rows = $3, pruned_at = $4
WHERE id = $1 AND org_id = $2`, rec.ID, orgID, deleted, prunedAt); err != nil {
			return err
		}

		// Append tamper-evident PURGE_ANCHOR inside the pruned ledger when rows were removed.
		if deleted > 0 {
			if err := a.appendPurgeAnchorTx(ctx, tx, orgID, rec, deleted, triggeredBy); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return rec, err
	}

	// For audit.read_log, append PURGE_ANCHOR via PGReadAuditStore (matches existing chain helper).
	if deleted > 0 && rec.TableName == TableReadAuditLog {
		_, _ = NewPGReadAuditStore(a.Pool).RecordRead(ctx, ReadAuditEvent{
			OrgID:     orgID,
			Channel:   "system",
			Operation: "PURGE_ANCHOR",
			Actor:     triggeredBy,
			Outcome:   "ALLOWED",
			Metadata: map[string]any{
				"receiptId":     rec.ID,
				"archiveDate":   rec.ArchiveDate,
				"parquetKey":    rec.ParquetKey,
				"parquetSha256": rec.ParquetSHA256,
				"prunedRows":    deleted,
			},
		})
	}

	rec.Status = ArchiveStatusPruned
	rec.PrunedRows = deleted
	rec.PrunedAt = &prunedAt
	return rec, nil
}

func (a *Archiver) appendPurgeAnchorTx(ctx context.Context, tx pgx.Tx, orgID string, rec ArchiveReceipt, deleted int64, actor string) error {
	now := a.now().Truncate(time.Microsecond)
	switch rec.TableName {
	case TableSecretAudit:
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "oms_secret_audit:"+orgID); err != nil {
			return err
		}
		var prevHash string
		var prevTime time.Time
		err := tx.QueryRow(ctx, `
SELECT entry_hash, recorded_at FROM oms.secret_audit
WHERE org_id = $1 AND entry_hash <> ''
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID).Scan(&prevHash, &prevTime)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		prevTime = prevTime.UTC().Truncate(time.Microsecond)
		if !prevTime.IsZero() && !now.After(prevTime) {
			now = prevTime.Add(time.Microsecond)
		}
		hashAlg := ontocrypto.DefaultHashAlg()
		detail := fmt.Sprintf("receipt=%s date=%s pruned=%d sha256=%s", rec.ID, rec.ArchiveDate, deleted, rec.ParquetSHA256)
		entryHash := ComputeSecretAuditHashWithAlg(hashAlg, prevHash, orgID, "_cold_archive_prune", "PURGE_ANCHOR", actor, "audit-archiver", detail, now)
		_, err = tx.Exec(ctx, `
INSERT INTO oms.secret_audit (org_id, secret_name, action, actor, consumer, detail, prev_hash, entry_hash, hash_alg, recorded_at)
VALUES ($1, '_cold_archive_prune', 'PURGE_ANCHOR', $2, 'audit-archiver', $3, $4, $5, $6, $7)`,
			orgID, actor, detail, prevHash, entryHash, hashAlg, now)
		return err

	case TableIAMAuditLog:
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "iam_audit_log:"+orgID); err != nil {
			return err
		}
		var prevHash string
		var prevTime time.Time
		var err error
		if orgID == tenant.DefaultOrgID {
			err = tx.QueryRow(ctx, `
SELECT entry_hash, created_at FROM iam.audit_log
WHERE (org_id = $1 OR org_id = '') AND entry_hash <> ''
ORDER BY created_at DESC, id DESC
LIMIT 1`, orgID).Scan(&prevHash, &prevTime)
		} else {
			err = tx.QueryRow(ctx, `
SELECT entry_hash, created_at FROM iam.audit_log
WHERE org_id = $1 AND entry_hash <> ''
ORDER BY created_at DESC, id DESC
LIMIT 1`, orgID).Scan(&prevHash, &prevTime)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		prevTime = prevTime.UTC().Truncate(time.Microsecond)
		if !prevTime.IsZero() && !now.After(prevTime) {
			now = prevTime.Add(time.Microsecond)
		}
		detailJSON, _ := json.Marshal(map[string]any{
			"receiptId":     rec.ID,
			"archiveDate":   rec.ArchiveDate,
			"parquetKey":    rec.ParquetKey,
			"parquetSha256": rec.ParquetSHA256,
			"prunedRows":    deleted,
		})
		hashAlg := ontocrypto.DefaultHashAlg()
		entryHash := ComputeIAMAuditHashWithAlg(hashAlg, prevHash, orgID, actor, "compliance.audit_archive_purge_anchor", "audit_archive_receipt", rec.ID, "SUCCESS", "", now)
		_, err = tx.Exec(ctx, `
INSERT INTO iam.audit_log
  (org_id, actor_id, action, target_type, target_id, outcome, ip_addr, user_agent, detail, prev_hash, entry_hash, hash_alg, created_at)
VALUES ($1,$2,'compliance.audit_archive_purge_anchor','audit_archive_receipt',$3,'SUCCESS','','audit-archiver',$4::jsonb,$5,$6,$7,$8)`,
			orgID, actor, rec.ID, string(detailJSON), prevHash, entryHash, hashAlg, now)
		return err

	case TableCheckpointEvent:
		_, err := AppendCheckpointEventTx(ctx, tx, CheckpointEventInput{
			OrgID:         orgID,
			ScopeKind:     "DATA_ERASURE",
			Actor:         actor,
			ResourceType:  "AuditArchiveReceipt",
			ResourceID:    rec.ID,
			ActionName:    "PURGE_ANCHOR",
			Justification: fmt.Sprintf("Cold-archived %s rows (%d) to %s (sha256=%s)", rec.ArchiveDate, deleted, rec.ParquetKey, rec.ParquetSHA256),
			Outcome:       "ALLOWED",
			Metadata: map[string]any{
				"receiptId":     rec.ID,
				"archiveDate":   rec.ArchiveDate,
				"parquetKey":    rec.ParquetKey,
				"parquetSha256": rec.ParquetSHA256,
				"prunedRows":    deleted,
			},
		})
		return err

	case TableReadAuditLog:
		// Handled after transaction commit by NewPGReadAuditStore.RecordRead.
		return nil
	}
	return nil
}

// ---------- Parquet Export Schemas & Readers ----------

type iamAuditParquetRow struct {
	ID           int64  `parquet:"id"`
	OrgID        string `parquet:"org_id"`
	ActorID      string `parquet:"actor_id"`
	Action       string `parquet:"action"`
	TargetType   string `parquet:"target_type"`
	TargetID     string `parquet:"target_id"`
	Outcome      string `parquet:"outcome"`
	IPAddr       string `parquet:"ip_addr"`
	UserAgent    string `parquet:"user_agent"`
	DetailJSON   string `parquet:"detail_json"`
	PrevHash     string `parquet:"prev_hash"`
	EntryHash    string `parquet:"entry_hash"`
	HashAlg      string `parquet:"hash_alg"`
	CreatedAtUTC string `parquet:"created_at_utc"`
}

type secretAuditParquetRow struct {
	ID            int64  `parquet:"id"`
	OrgID         string `parquet:"org_id"`
	SecretName    string `parquet:"secret_name"`
	Action        string `parquet:"action"`
	Actor         string `parquet:"actor"`
	Consumer      string `parquet:"consumer"`
	Detail        string `parquet:"detail"`
	PrevHash      string `parquet:"prev_hash"`
	EntryHash     string `parquet:"entry_hash"`
	HashAlg       string `parquet:"hash_alg"`
	RecordedAtUTC string `parquet:"recorded_at_utc"`
}

type checkpointEventParquetRow struct {
	ID             string `parquet:"id"`
	OrgID          string `parquet:"org_id"`
	PolicyID       string `parquet:"policy_id"`
	ScopeKind      string `parquet:"scope_kind"`
	Actor          string `parquet:"actor"`
	ActorRolesJSON string `parquet:"actor_roles_json"`
	ResourceType   string `parquet:"resource_type"`
	ResourceID     string `parquet:"resource_id"`
	ActionName     string `parquet:"action_name"`
	Justification  string `parquet:"justification"`
	Outcome        string `parquet:"outcome"`
	MetadataJSON   string `parquet:"metadata_json"`
	PrevHash       string `parquet:"prev_hash"`
	EntryHash      string `parquet:"entry_hash"`
	HashAlg        string `parquet:"hash_alg"`
	RecordedAtUTC  string `parquet:"recorded_at_utc"`
}

type readLogParquetRow struct {
	ID                 string `parquet:"id"`
	OrgID              string `parquet:"org_id"`
	Ontology           string `parquet:"ontology"`
	Channel            string `parquet:"channel"`
	Operation          string `parquet:"operation"`
	Actor              string `parquet:"actor"`
	ActorRolesJSON     string `parquet:"actor_roles_json"`
	IPAddr             string `parquet:"ip_addr"`
	ObjectType         string `parquet:"object_type"`
	ObjectPK           string `parquet:"object_pk"`
	Sensitivity        string `parquet:"sensitivity"`
	MarkingsJSON       string `parquet:"markings_json"`
	QueryHash          string `parquet:"query_hash"`
	ReturnedCount      int32  `parquet:"returned_count"`
	SamplePKsJSON      string `parquet:"sample_pks_json"`
	RedactedFieldsJSON string `parquet:"redacted_fields_json"`
	Outcome            string `parquet:"outcome"`
	MetadataJSON       string `parquet:"metadata_json"`
	PrevHash           string `parquet:"prev_hash"`
	EntryHash          string `parquet:"entry_hash"`
	HashAlg            string `parquet:"hash_alg"`
	RecordedAtUTC      string `parquet:"recorded_at_utc"`
}

func (a *Archiver) exportDayParquet(ctx context.Context, orgID, table string, dayStart, dayEnd time.Time) (exportedDayPayload, error) {
	var out exportedDayPayload
	out.chainVerified = true

	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		switch table {
		case TableIAMAuditLog:
			rows, err := tx.Query(ctx, `
SELECT id, org_id, actor_id, action, target_type, target_id, outcome, ip_addr, user_agent, detail, prev_hash, entry_hash, hash_alg, created_at
FROM iam.audit_log
WHERE (org_id = $1 OR ($1 = 'default' AND org_id = ''))
  AND created_at >= $2 AND created_at < $3
ORDER BY created_at ASC, id ASC`, orgID, dayStart, dayEnd)
			if err != nil {
				return err
			}
			defer rows.Close()
			var list []iamAuditParquetRow
			var prevEntry string
			for rows.Next() {
				var r iamAuditParquetRow
				var detailRaw []byte
				var createdAt time.Time
				if err := rows.Scan(&r.ID, &r.OrgID, &r.ActorID, &r.Action, &r.TargetType, &r.TargetID, &r.Outcome, &r.IPAddr, &r.UserAgent, &detailRaw, &r.PrevHash, &r.EntryHash, &r.HashAlg, &createdAt); err != nil {
					return err
				}
				r.DetailJSON = string(detailRaw)
				r.CreatedAtUTC = CanonicalTime(createdAt)
				if r.EntryHash != "" {
					if out.firstEntryHash == "" {
						out.firstEntryHash = r.EntryHash
					}
					out.lastEntryHash = r.EntryHash
					if prevEntry != "" && r.PrevHash != prevEntry {
						out.chainVerified = false
					}
					want := ComputeIAMAuditHashWithAlg(r.HashAlg, r.PrevHash, r.OrgID, r.ActorID, r.Action, r.TargetType, r.TargetID, r.Outcome, r.IPAddr, createdAt)
					if r.EntryHash != want {
						out.chainVerified = false
					}
					prevEntry = r.EntryHash
				}
				list = append(list, r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(list) == 0 {
				return nil
			}
			out.rowCount = int64(len(list))
			out.parquetBytes, err = encodeParquetRows(list)
			return err

		case TableSecretAudit:
			rows, err := tx.Query(ctx, `
SELECT id, org_id, secret_name, action, actor, consumer, detail, prev_hash, entry_hash, hash_alg, recorded_at
FROM oms.secret_audit
WHERE org_id = $1 AND recorded_at >= $2 AND recorded_at < $3
ORDER BY recorded_at ASC, id ASC`, orgID, dayStart, dayEnd)
			if err != nil {
				return err
			}
			defer rows.Close()
			var list []secretAuditParquetRow
			var prevEntry string
			for rows.Next() {
				var r secretAuditParquetRow
				var recordedAt time.Time
				if err := rows.Scan(&r.ID, &r.OrgID, &r.SecretName, &r.Action, &r.Actor, &r.Consumer, &r.Detail, &r.PrevHash, &r.EntryHash, &r.HashAlg, &recordedAt); err != nil {
					return err
				}
				r.RecordedAtUTC = CanonicalTime(recordedAt)
				if r.EntryHash != "" {
					if out.firstEntryHash == "" {
						out.firstEntryHash = r.EntryHash
					}
					out.lastEntryHash = r.EntryHash
					if prevEntry != "" && r.PrevHash != prevEntry {
						out.chainVerified = false
					}
					want := ComputeSecretAuditHashWithAlg(r.HashAlg, r.PrevHash, r.OrgID, r.SecretName, r.Action, r.Actor, r.Consumer, r.Detail, recordedAt)
					if r.EntryHash != want {
						out.chainVerified = false
					}
					prevEntry = r.EntryHash
				}
				list = append(list, r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(list) == 0 {
				return nil
			}
			out.rowCount = int64(len(list))
			out.parquetBytes, err = encodeParquetRows(list)
			return err

		case TableCheckpointEvent:
			rows, err := tx.Query(ctx, `
SELECT id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id,
       action_name, justification, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at
FROM iam.checkpoint_event
WHERE org_id = $1 AND recorded_at >= $2 AND recorded_at < $3
ORDER BY recorded_at ASC, id ASC`, orgID, dayStart, dayEnd)
			if err != nil {
				return err
			}
			defer rows.Close()
			var list []checkpointEventParquetRow
			var prevEntry string
			for rows.Next() {
				var r checkpointEventParquetRow
				var roles []string
				var metaRaw []byte
				var recordedAt time.Time
				if err := rows.Scan(&r.ID, &r.OrgID, &r.PolicyID, &r.ScopeKind, &r.Actor, &roles, &r.ResourceType, &r.ResourceID,
					&r.ActionName, &r.Justification, &r.Outcome, &metaRaw, &r.PrevHash, &r.EntryHash, &r.HashAlg, &recordedAt); err != nil {
					return err
				}
				r.ActorRolesJSON = marshalStringSlice(roles)
				r.MetadataJSON = string(metaRaw)
				r.RecordedAtUTC = CanonicalTime(recordedAt)
				if r.EntryHash != "" {
					if out.firstEntryHash == "" {
						out.firstEntryHash = r.EntryHash
					}
					out.lastEntryHash = r.EntryHash
					if prevEntry != "" && r.PrevHash != prevEntry {
						out.chainVerified = false
					}
					want := ComputeCheckpointHashWithAlg(r.HashAlg, r.PrevHash, r.OrgID, r.ScopeKind, r.Actor, r.ResourceType, r.ResourceID,
						r.ActionName, r.Justification, r.Outcome, recordedAt)
					if r.EntryHash != want {
						out.chainVerified = false
					}
					prevEntry = r.EntryHash
				}
				list = append(list, r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(list) == 0 {
				return nil
			}
			out.rowCount = int64(len(list))
			out.parquetBytes, err = encodeParquetRows(list)
			return err

		case TableReadAuditLog:
			rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, channel, operation, actor, actor_roles, ip_addr,
       object_type, object_pk, sensitivity, markings, query_hash, returned_count,
       sample_pks, redacted_fields, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at
FROM audit.read_log
WHERE org_id = $1 AND recorded_at >= $2 AND recorded_at < $3
ORDER BY recorded_at ASC, id ASC`, orgID, dayStart, dayEnd)
			if err != nil {
				return err
			}
			defer rows.Close()
			var list []readLogParquetRow
			var prevEntry string
			for rows.Next() {
				var r readLogParquetRow
				var roles, markings, samplePKs, redacted []string
				var metaRaw []byte
				var recordedAt time.Time
				if err := rows.Scan(&r.ID, &r.OrgID, &r.Ontology, &r.Channel, &r.Operation, &r.Actor, &roles, &r.IPAddr,
					&r.ObjectType, &r.ObjectPK, &r.Sensitivity, &markings, &r.QueryHash, &r.ReturnedCount,
					&samplePKs, &redacted, &r.Outcome, &metaRaw, &r.PrevHash, &r.EntryHash, &r.HashAlg, &recordedAt); err != nil {
					return err
				}
				r.ActorRolesJSON = marshalStringSlice(roles)
				r.MarkingsJSON = marshalStringSlice(markings)
				r.SamplePKsJSON = marshalStringSlice(samplePKs)
				r.RedactedFieldsJSON = marshalStringSlice(redacted)
				r.MetadataJSON = string(metaRaw)
				r.RecordedAtUTC = CanonicalTime(recordedAt)
				if r.EntryHash != "" {
					if out.firstEntryHash == "" {
						out.firstEntryHash = r.EntryHash
					}
					out.lastEntryHash = r.EntryHash
					if prevEntry != "" && r.PrevHash != prevEntry {
						out.chainVerified = false
					}
					want := ComputeReadLogHash(ReadAuditEvent{
						PrevHash:      r.PrevHash,
						OrgID:         r.OrgID,
						Ontology:      r.Ontology,
						Channel:       r.Channel,
						Operation:     r.Operation,
						Actor:         r.Actor,
						ObjectType:    r.ObjectType,
						ObjectPK:      r.ObjectPK,
						Sensitivity:   r.Sensitivity,
						QueryHash:     r.QueryHash,
						ReturnedCount: int(r.ReturnedCount),
						Outcome:       r.Outcome,
						HashAlg:       r.HashAlg,
						RecordedAt:    recordedAt,
					})
					if r.EntryHash != want {
						out.chainVerified = false
					}
					prevEntry = r.EntryHash
				}
				list = append(list, r)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if len(list) == 0 {
				return nil
			}
			out.rowCount = int64(len(list))
			out.parquetBytes, err = encodeParquetRows(list)
			return err
		}
		return fmt.Errorf("unsupported audit table %q", table)
	})
	return out, err
}

func encodeParquetRows[T any](rows []T) ([]byte, error) {
	var buf bytes.Buffer
	if err := parquet.Write(&buf, rows, parquet.Compression(&parquet.Snappy)); err != nil {
		return nil, fmt.Errorf("encode parquet: %w", err)
	}
	return buf.Bytes(), nil
}

// ---------- Receipt Listing & Presigned Downloads ----------

// ArchiveReceiptFilter filters iam.audit_archive_receipt queries.
type ArchiveReceiptFilter struct {
	OrgID     string
	TableName string
	Status    string
	Limit     int
}

// ListReceipts returns cold-archive receipts for the tenant in reverse chronological order.
func (a *Archiver) ListReceipts(ctx context.Context, f ArchiveReceiptFilter) ([]ArchiveReceipt, error) {
	if a == nil || a.Pool == nil {
		return nil, errors.New("audit archiver pool is not configured")
	}
	orgID := strings.TrimSpace(f.OrgID)
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out := []ArchiveReceipt{}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		q := `
SELECT id, org_id, table_name, archive_date, row_count, byte_size,
       parquet_key, manifest_key, parquet_sha256, manifest_sha256, hash_alg,
       first_entry_hash, last_entry_hash, chain_verified, pruned_rows,
       status, error_message, triggered_by, created_at, verified_at, pruned_at
FROM iam.audit_archive_receipt
WHERE org_id = $1`
		args := []any{orgID}
		if tbl := strings.TrimSpace(f.TableName); tbl != "" {
			args = append(args, tbl)
			q += fmt.Sprintf(" AND table_name = $%d", len(args))
		}
		if st := strings.ToUpper(strings.TrimSpace(f.Status)); st != "" {
			args = append(args, st)
			q += fmt.Sprintf(" AND status = $%d", len(args))
		}
		args = append(args, limit)
		q += fmt.Sprintf(" ORDER BY archive_date DESC, created_at DESC, id DESC LIMIT $%d", len(args))

		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanArchiveReceipt(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// GetReceipt loads one receipt strictly scoped to orgID.
func (a *Archiver) GetReceipt(ctx context.Context, orgID, id string) (*ArchiveReceipt, error) {
	if a == nil || a.Pool == nil {
		return nil, errors.New("audit archiver pool is not configured")
	}
	orgID = strings.TrimSpace(orgID)
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	var rec ArchiveReceipt
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), a.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, table_name, archive_date, row_count, byte_size,
       parquet_key, manifest_key, parquet_sha256, manifest_sha256, hash_alg,
       first_entry_hash, last_entry_hash, chain_verified, pruned_rows,
       status, error_message, triggered_by, created_at, verified_at, pruned_at
FROM iam.audit_archive_receipt
WHERE org_id = $1 AND id = $2`, orgID, id)
		var err error
		rec, err = scanArchiveReceipt(row)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrArchiveReceiptNotFound
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// PresignReceiptDownload returns a short-lived S3 presigned GET URL for a receipt's Parquet or Manifest file.
func (a *Archiver) PresignReceiptDownload(ctx context.Context, orgID, id, kind string, ttl time.Duration) (*ArchiveDownloadInfo, error) {
	if a == nil || a.Blobs == nil {
		return nil, ErrArchiveNotConfigured
	}
	rec, err := a.GetReceipt(ctx, orgID, id)
	if err != nil {
		return nil, err
	}
	if rec.Status == ArchiveStatusFailed {
		return nil, fmt.Errorf("receipt %s has status FAILED and no downloadable artifact", rec.ID)
	}
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = "parquet"
	}
	tableSlug := strings.ReplaceAll(rec.TableName, ".", "_")
	var key, filename, contentType, checksum string
	switch k {
	case "parquet":
		key = rec.ParquetKey
		filename = fmt.Sprintf("%s_%s_%s.parquet", rec.OrgID, tableSlug, rec.ArchiveDate)
		contentType = "application/vnd.apache.parquet"
		checksum = rec.ParquetSHA256
	case "manifest":
		key = rec.ManifestKey
		filename = fmt.Sprintf("%s_%s_%s.manifest.json", rec.OrgID, tableSlug, rec.ArchiveDate)
		contentType = "application/json"
		checksum = rec.ManifestSHA256
	default:
		return nil, fmt.Errorf("invalid download kind %q: must be 'parquet' or 'manifest'", kind)
	}
	if key == "" {
		return nil, fmt.Errorf("receipt %s is missing S3 key for %s", rec.ID, k)
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	pre, err := a.Blobs.PresignGet(key, filename, contentType, ttl, a.now())
	if err != nil {
		return nil, err
	}
	return &ArchiveDownloadInfo{
		ReceiptID:   rec.ID,
		Kind:        k,
		Filename:    filename,
		ContentType: contentType,
		SHA256:      checksum,
		DownloadURL: pre.URL,
		ExpiresAt:   pre.ExpiresAt,
	}, nil
}

// ---------- Cron-Driven Multi-Tenant Archive Scheduler (automate-service) ----------

// ArchiveScheduler periodically checks active organizations whose audit_retention_policy
// has auto_archive_enabled=true and triggers cold archiving when archive_cron fires.
type ArchiveScheduler struct {
	Archiver *Archiver
	Interval time.Duration
	ListOrgs func(ctx context.Context) ([]string, error)
}

// Run ticks until ctx is cancelled.
func (s *ArchiveScheduler) Run(ctx context.Context) {
	if s == nil || s.Archiver == nil || s.Archiver.Pool == nil {
		return
	}
	if s.Archiver.Blobs == nil {
		slog.WarnContext(ctx, "audit cold-archive scheduler disabled: S3 object storage is not configured")
		return
	}
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultArchiveInterval
	}
	last := s.Archiver.now()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := s.Archiver.now()
		if maxBack := now.Add(-24 * time.Hour); last.Before(maxBack) {
			last = maxBack
		}
		if err := s.RunTick(ctx, last, now); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "audit cold-archive scheduler tick encountered errors", "err", err)
		}
		last = now
	}
}

// RunTick evaluates every active org's archive_cron over (from, to] and executes due archives.
func (s *ArchiveScheduler) RunTick(ctx context.Context, from, to time.Time) error {
	orgs, err := s.activeOrgs(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, orgID := range orgs {
		pol, err := s.Archiver.loadRetentionPolicy(ctx, orgID)
		if err != nil {
			errs = append(errs, fmt.Errorf("org %s load policy: %w", orgID, err))
			continue
		}
		if !pol.AutoArchiveEnabled || cleanS3Prefix(pol.ArchiveS3Prefix) == "" {
			continue
		}
		due, err := cronFiredBetween(pol.ArchiveCron, from, to)
		if err != nil {
			slog.WarnContext(ctx, "audit cold-archive: invalid archive_cron", "org", orgID, "cron", pol.ArchiveCron, "err", err)
			continue
		}
		if !due {
			continue
		}
		summary, err := s.Archiver.RunOrgArchive(ctx, orgID, ArchiveRunOptions{
			TriggeredBy: "automate-scheduler",
		})
		if errors.Is(err, ErrArchiveAlreadyRunning) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("org %s archive: %w", orgID, err))
			continue
		}
		slog.InfoContext(ctx, "audit cold-archive completed",
			"org", orgID,
			"archivedRows", summary.TotalArchived,
			"archivedBytes", summary.TotalBytes,
			"prunedRows", summary.TotalPruned,
			"failures", summary.Failures)
	}
	return errors.Join(errs...)
}

func (s *ArchiveScheduler) activeOrgs(ctx context.Context) ([]string, error) {
	if s.ListOrgs != nil {
		return s.ListOrgs(ctx)
	}
	rows, err := s.Archiver.Pool.Query(ctx, `SELECT id FROM iam.organization WHERE status = 'ACTIVE' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var orgs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		orgs = append(orgs, id)
	}
	if len(orgs) == 0 {
		orgs = []string{tenant.DefaultOrgID}
	}
	return orgs, rows.Err()
}

// ValidateArchiveCron verifies a 5-field standard cron expression (UTC).
func ValidateArchiveCron(expr string) error {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	_, err := cron.ParseStandard(expr)
	return err
}

func cronFiredBetween(expr string, from, to time.Time) (bool, error) {
	sched, err := cron.ParseStandard(strings.TrimSpace(expr))
	if err != nil {
		return false, err
	}
	next := sched.Next(from.UTC())
	return !next.IsZero() && !next.After(to.UTC()), nil
}

// ---------- Helpers ----------

type scannableRow interface {
	Scan(dest ...any) error
}

func scanArchiveReceipt(row scannableRow) (ArchiveReceipt, error) {
	var r ArchiveReceipt
	var archiveDate time.Time
	err := row.Scan(
		&r.ID, &r.OrgID, &r.TableName, &archiveDate, &r.RowCount, &r.ByteSize,
		&r.ParquetKey, &r.ManifestKey, &r.ParquetSHA256, &r.ManifestSHA256, &r.HashAlg,
		&r.FirstEntryHash, &r.LastEntryHash, &r.ChainVerified, &r.PrunedRows,
		&r.Status, &r.ErrorMessage, &r.TriggeredBy, &r.CreatedAt, &r.VerifiedAt, &r.PrunedAt,
	)
	if err != nil {
		return ArchiveReceipt{}, err
	}
	r.ArchiveDate = archiveDate.UTC().Format("2006-01-02")
	return r, nil
}

func normalizeAuditTables(in []string) ([]string, error) {
	if len(in) == 0 {
		return append([]string(nil), AllAuditTables...), nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if !slices.Contains(AllAuditTables, t) {
			return nil, fmt.Errorf("invalid audit table %q", t)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), AllAuditTables...), nil
	}
	return out, nil
}

func cleanS3Prefix(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "s3://")
	s = strings.Trim(s, "/")
	return s
}

func utcDayStart(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func isDayEligibleForPrune(day, pruneCutoff time.Time) bool {
	dayEnd := utcDayStart(day).Add(24 * time.Hour)
	return !dayEnd.After(pruneCutoff.UTC())
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func marshalStringSlice(in []string) string {
	if in == nil {
		in = []string{}
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func truncateError(msg string, max int) string {
	if len(msg) <= max {
		return msg
	}
	return msg[:max]
}
