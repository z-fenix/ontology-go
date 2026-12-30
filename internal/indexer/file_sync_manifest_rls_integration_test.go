//go:build integration

package indexer

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationFileSyncManifestStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	store := NewFileSyncManifestStore(pool)
	orgA := "org_manifest_a"
	orgB := "org_manifest_b"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM indexer.file_sync_manifest WHERE org_id IN ($1, $2)`, orgA, orgB)
	})

	ctxA := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgA), true)
	ctxB := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgB), true)

	if err := store.UpsertSyncedFiles(ctxA, "lake_ont", "Shipment", "s3_lake", []SyncedFileEntry{
		{FileKey: "shipments/part-001.parquet", FileSize: 4096, Fingerprint: "sha256:aaa", RowCount: 120, SyncedAt: time.Now().UTC()},
	}); err != nil {
		t.Fatalf("UpsertSyncedFiles orgA: %v", err)
	}

	gotA, err := store.ListManifest(ctxA, "lake_ont", "Shipment", "s3_lake")
	if err != nil || len(gotA) != 1 || gotA["shipments/part-001.parquet"].RowCount != 120 {
		t.Fatalf("orgA manifest mismatch: err=%v got=%#v", err, gotA)
	}
	gotB, err := store.ListManifest(ctxB, "lake_ont", "Shipment", "s3_lake")
	if err != nil || len(gotB) != 0 {
		t.Fatalf("strict RLS leak: orgB saw %d manifest rows (err=%v)", len(gotB), err)
	}
}
