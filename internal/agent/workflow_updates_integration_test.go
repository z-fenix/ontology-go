//go:build integration

package agent

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// Requires ONTO_TEST_DSN with migrations applied (make dev-up).
func TestIntegrationParallelStepsKeepBothResults(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `TRUNCATE agent.workflow_run, agent.workflow_def CASCADE`); err != nil {
		t.Fatal(err)
	}
	// As the services with strict row-level security do.
	parallelStepsKeepBothResults(t, tenant.WithStrictRLS(ctx, true), &PGWorkflowStore{Pool: pool})
}
