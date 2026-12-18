//go:build integration

package tenant_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

// A statement outside a tenant transaction sees the rows of the organization it is sent for, whoever used the
// connection before, and a tenant transaction leaves nothing behind on it.
func TestIntegrationStatementsSeeTheirOrganization(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1 // so that all statements share a connection
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(ctx, `DELETE FROM automate.schedule_tick WHERE ontology = 'pool_test'`); err != nil {
		t.Fatal(err)
	}
	pool := tenanttest.ServicePool(t, admin, "onto_tenant_test", "automate")
	for _, org := range []string{"default", "org_a", "org_b"} {
		if _, err := pool.Exec(tenant.WithOrg(ctx, org), `INSERT INTO automate.schedule_tick (org_id, ontology, automation, scheduled_at) VALUES ($1, 'pool_test', $1, now())`, org); err != nil {
			t.Fatalf("%s: %v", org, err)
		}
	}
	seen := func(ctx context.Context) (out string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT coalesce(string_agg(automation, ',' ORDER BY automation), '') FROM automate.schedule_tick WHERE ontology = 'pool_test'`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, org := range []string{"org_a", "org_b", "org_none", "", "org_a", "default"} {
		want := map[string]string{"org_none": "", "": "default"}[org]
		if want == "" && org != "org_none" {
			want = org
		}
		if got := seen(tenant.WithOrg(ctx, org)); got != want {
			t.Errorf("for %q: %q, want %q", org, got, want)
		}
	}
	if got := seen(ctx); got != "default" {
		t.Errorf("without an organization: %q", got)
	}
	tx, err := pool.Begin(tenant.WithOrg(ctx, "org_a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := tenant.ApplyTx(tenant.WithOrg(ctx, "org_b"), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := seen(tenant.WithOrg(ctx, "org_a")); got != "org_a" {
		t.Errorf("after a transaction of org_b: %q, want org_a", got)
	}
}
