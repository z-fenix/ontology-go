//go:build integration

package pipeline

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestPGOrchestrationAndBackfillStrictTenantRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DB_DSN")
	if dsn == "" {
		dsn = os.Getenv("ONTO_DB_DSN")
	}
	if dsn == "" {
		t.Skip("set ONTO_TEST_DB_DSN to run PostgreSQL 19 strict-RLS orchestration integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	store := NewPGOrchestrationStore(pool)
	orgA := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_orch_a"), true)
	orgB := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_orch_b"), true)

	// Clean up test rows after run.
	defer func() {
		for _, o := range []context.Context{orgA, orgB} {
			_ = tenant.WithTx(o, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(o, `DELETE FROM pipeline.orchestration_event WHERE ontology = 'rls_orch_ont'`)
				_, _ = tx.Exec(o, `DELETE FROM pipeline.backfill_job WHERE ontology = 'rls_orch_ont'`)
				return nil
			})
		}
	}()

	// Org A enqueues an event; duplicate insert in Org A must be idempotent (inserted=false).
	ins1, err := store.EnqueueEvent(orgA, OrchestrationEvent{
		Ontology:           "rls_orch_ont",
		UpstreamDataset:    "orders_raw",
		UpstreamSnapshotID: 777,
		TargetKind:         OrchestrationTargetPipeline,
		TargetID:           "pipe_a1",
		TargetName:         "pipeA1",
		CascadeDepth:       0,
	})
	if err != nil || !ins1 {
		t.Fatalf("Org A EnqueueEvent #1: ins=%v err=%v", ins1, err)
	}
	ins2, err := store.EnqueueEvent(orgA, OrchestrationEvent{
		Ontology:           "rls_orch_ont",
		UpstreamDataset:    "orders_raw",
		UpstreamSnapshotID: 777,
		TargetKind:         OrchestrationTargetPipeline,
		TargetID:           "pipe_a1",
		TargetName:         "pipeA1",
		CascadeDepth:       0,
	})
	if err != nil || ins2 {
		t.Fatalf("expected duplicate idempotent enqueue in Org A to return false, got ins=%v err=%v", ins2, err)
	}

	// Org B must see ZERO events from Org A under strict PG 19 onto_tenant_rls!
	bEvents, err := store.ListEvents(orgB, "rls_orch_ont", "", 20)
	if err != nil {
		t.Fatalf("Org B ListEvents: %v", err)
	}
	if len(bEvents) != 0 {
		t.Fatalf("TENANT RLS LEAK: Org B saw Org A orchestration events: %+v", bEvents)
	}

	// Org A creates a BackfillJob; Org B must NOT see or fetch it.
	bf, err := store.InsertBackfillJob(orgA, BackfillJob{
		Ontology:    "rls_orch_ont",
		RootDataset: "orders_raw",
		Status:      BackfillStatusPlanned,
		TriggeredBy: "alice",
	})
	if err != nil {
		t.Fatalf("Org A InsertBackfillJob: %v", err)
	}
	if _, err := store.GetBackfillJob(orgB, "rls_orch_ont", bf.ID); err != ErrNotFound {
		t.Fatalf("TENANT RLS LEAK: Org B fetched Org A backfill job: err=%v", err)
	}
}
