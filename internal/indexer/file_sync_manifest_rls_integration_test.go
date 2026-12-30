//go:build integration

package indexer

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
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

	orgA := "org_manifest_a"
	orgB := "org_manifest_b"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM indexer.file_sync_manifest WHERE org_id IN ($1, $2)`, orgA, orgB)
	})
	manifest := fileManifest{ontology: "lake_ont", objectType: "Shipment", connector: "s3_lake"}
	in := func(org string, fn func(context.Context, pgx.Tx) error) {
		t.Helper()
		ctx := tenant.WithStrictRLS(tenant.WithOrg(ctx, org), true)
		if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error { return fn(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	files := func(ctx context.Context, tx pgx.Tx) (n int, err error) { // without naming the organization
		err = tx.QueryRow(ctx, `SELECT count(*) FROM indexer.file_sync_manifest WHERE ontology = 'lake_ont'`).Scan(&n)
		return n, err
	}
	in(orgA, func(ctx context.Context, tx pgx.Tx) error {
		return manifest.add(ctx, tx, sourceFile{key: "shipments/part-001.parquet", size: 4096, fingerprint: "sha256:aaa", rows: 120})
	})
	for org, want := range map[string]int{orgA: 1, orgB: 0} {
		in(org, func(ctx context.Context, tx pgx.Tx) error {
			if n, err := files(ctx, tx); err != nil || n != want {
				t.Errorf("%s sees %d files, %v; want %d", org, n, err, want)
			}
			return nil
		})
	}
}
