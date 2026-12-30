package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/tenant"
)

// SyncedFileEntry tracks one source file committed by incremental_files sync in indexer.file_sync_manifest.
type SyncedFileEntry struct {
	FileKey     string    `json:"fileKey"`
	FileSize    int64     `json:"fileSize"`
	Fingerprint string    `json:"fingerprint"`
	RowCount    int64     `json:"rowCount"`
	SyncedAt    time.Time `json:"syncedAt"`
}

// IncrementalFileSource is implemented by file-based connectors (S3 Parquet and SFTP) that support
// O(delta files) ingestion backed by indexer.file_sync_manifest.
type IncrementalFileSource interface {
	ReadIncrementalFiles(ctx context.Context, p *sourcePlan, manifest map[string]SyncedFileEntry) (rows []objstore.SourceRow, synced []SyncedFileEntry, skippedFiles int, err error)
}

// FileSyncManifestStore manages per-tenant file sync manifests in PostgreSQL 19 with strict RLS.
type FileSyncManifestStore struct {
	DB *pgxpool.Pool
}

// NewFileSyncManifestStore constructs a FileSyncManifestStore backed by pool.
func NewFileSyncManifestStore(pool *pgxpool.Pool) *FileSyncManifestStore {
	return &FileSyncManifestStore{DB: pool}
}

// ListManifest returns all previously committed file entries keyed by file_key for (ontology, objectType, connectorName).
func (s *FileSyncManifestStore) ListManifest(ctx context.Context, ontology, objectType, connectorName string) (map[string]SyncedFileEntry, error) {
	out := map[string]SyncedFileEntry{}
	if s == nil || s.DB == nil {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT file_key, file_size, fingerprint, row_count, synced_at
FROM indexer.file_sync_manifest
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND connector_name = $4`,
			orgID, ontology, objectType, connectorName)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e SyncedFileEntry
			if err := rows.Scan(&e.FileKey, &e.FileSize, &e.Fingerprint, &e.RowCount, &e.SyncedAt); err != nil {
				return err
			}
			out[e.FileKey] = e
		}
		return rows.Err()
	})
	return out, err
}

// UpsertSyncedFiles atomically records newly synced or modified file fingerprints under tenant RLS.
func (s *FileSyncManifestStore) UpsertSyncedFiles(ctx context.Context, ontology, objectType, connectorName string, entries []SyncedFileEntry) error {
	if s == nil || s.DB == nil || len(entries) == 0 {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, e := range entries {
			if e.FileKey == "" {
				continue
			}
			ts := e.SyncedAt
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			batch.Queue(`
INSERT INTO indexer.file_sync_manifest
  (org_id, ontology, object_type, connector_name, file_key, file_size, fingerprint, row_count, synced_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT (org_id, ontology, object_type, connector_name, file_key) DO UPDATE SET
  file_size = EXCLUDED.file_size,
  fingerprint = EXCLUDED.fingerprint,
  row_count = EXCLUDED.row_count,
  synced_at = EXCLUDED.synced_at`,
				orgID, ontology, objectType, connectorName, e.FileKey, e.FileSize, e.Fingerprint, e.RowCount, ts)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

// ClearManifest removes all manifest entries for (ontology, objectType, connectorName) prior to a forced full reconcile.
func (s *FileSyncManifestStore) ClearManifest(ctx context.Context, ontology, objectType, connectorName string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
DELETE FROM indexer.file_sync_manifest
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND connector_name = $4`,
			orgID, ontology, objectType, connectorName)
		return err
	})
}

func computeFileFingerprint(size int64, sample []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "sz=%d:", size)
	h.Write(sample)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
