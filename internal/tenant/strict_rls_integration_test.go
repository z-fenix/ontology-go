//go:build integration

package tenant

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Requires ONTO_TEST_DSN with migrations applied and a role that may create roles (make dev-up).
func TestIntegrationStrictRLSNeedsTheRoleGrant(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	const role = `"onto-service"`
	exec(`DROP ROLE IF EXISTS ` + role)
	exec(`CREATE ROLE ` + role + ` LOGIN PASSWORD 'onto' NOSUPERUSER`)
	defer exec(`DROP ROLE ` + role)

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User, cfg.ConnConfig.Password = "onto-service", "onto"
	service, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	strict := WithStrictRLS(ctx, true)
	if err := CheckStrictRLS(strict, service); err == nil || !strings.Contains(err.Error(), `GRANT onto_tenant_rls TO "onto-service"`) {
		t.Errorf("without the grant: err = %v, want the missing GRANT statement", err)
	}
	if err := CheckStrictRLS(WithStrictRLS(ctx, false), service); err != nil {
		t.Errorf("strict RLS off: %v", err)
	}
	exec(`GRANT onto_tenant_rls TO ` + role)
	if err := CheckStrictRLS(strict, service); err != nil {
		t.Errorf("with the grant: %v", err)
	}
	tx, err := service.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ApplyTx(strict, tx); err != nil {
		t.Errorf("the checked role cannot open a tenant transaction: %v", err)
	}
}
