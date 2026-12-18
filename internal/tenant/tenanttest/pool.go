// Package tenanttest gives integration tests a database login like the one services have in production.
package tenanttest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// ServicePool returns a pool configured like that of a service, logged in with a new role that row-level security
// applies to. The role may use every table of schemas as they are now. admin must be a superuser's pool.
func ServicePool(t *testing.T, admin *pgxpool.Pool, role string, schemas ...string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	drop := `DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + role + `') THEN
  DROP OWNED BY ` + role + `; DROP ROLE ` + role + `; END IF; END $$`
	exec(drop)
	exec(`CREATE ROLE ` + role + ` LOGIN PASSWORD 'onto' NOSUPERUSER NOBYPASSRLS`)
	t.Cleanup(func() { exec(drop) })
	for _, schema := range schemas {
		exec(`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + role)
		exec(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ` + schema + ` TO ` + role)
		exec(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ` + schema + ` TO ` + role)
	}
	cfg := admin.Config().Copy()
	cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "onto"
	tenant.ConfigurePool(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}
