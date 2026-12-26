//go:build integration

package oms

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/tenant"
)

func TestTransformPropertyDualTrackBackfillEditedSkipResumeAndStrictRLSIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	for _, q := range []string{
		`DROP SCHEMA IF EXISTS obj CASCADE`,
		`DELETE FROM oms.migration_backfill_job`,
		`DELETE FROM oms.applied_migration`,
		`DELETE FROM oms.ontology_version_file`,
		`DELETE FROM oms.ontology_version`,
		`DELETE FROM oms.branch`,
		`DELETE FROM oms.ontology`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}

	orgA := "org-mig-a"
	orgB := "org-mig-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	store := NewStore(pool)
	svc := NewService(store)
	// Configure low thresholds for fast deterministic testing: > 5 rows triggers async 3-row batches.
	svc.SetMigrationBackfillLimits(5, 3)
	worker := NewMigrationBackfillWorker(svc, pool)
	svc.SetMigrationBackfillWorker(worker)

	// 1. Publish v1 with WorkOrder (id, priority, priorityBand)
	v1Files := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: mig_it\n  displayName: Migration IT\n"},
		{Path: "object-types.yaml", Content: `
objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      priority: { type: integer, required: true }
      priorityBand: { type: string }
`},
	}
	res1, err := svc.Publish(ctxA, PublishInput{Ontology: "mig_it", Files: v1Files, Actor: "alice"})
	if err != nil || res1.Version != 1 {
		t.Fatalf("publish v1: res=%+v err=%v", res1, err)
	}

	// Seed 4 rows (<= syncLimit 5) with 1 manually edited row for priorityBand.
	for i := 1; i <= 4; i++ {
		pk := fmt.Sprintf("WO-%03d", i)
		edited := `{}`
		band := ""
		if i == 2 {
			edited = `{"priorityBand": "2026-12-26T00:00:00Z"}`
			band = "MANUAL_KEEP"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO obj.mig_it__work_order ("_org_id", "_pk", "_rid", "id", "priority", "priority_band", "_edited_props")
VALUES ($1, $2, $3, $2, $4, $5, $6::jsonb)`, orgA, pk, "ri.wo."+pk, i, band, edited); err != nil {
			t.Fatalf("seed row %s: %v", pk, err)
		}
	}

	// 2. Publish v2 with transformProperty -> <= 5 rows executes synchronously inside publish tx,
	// skipping manually edited WO-002!
	v2Files := append(v1Files, SourceFile{
		Path: "migrations.yaml",
		Content: `
migrations:
  - type: transformProperty
    id: band_sync_v2
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.priority <= 2 ? "URGENT" : "NORMAL"'
`,
	})
	res2, err := svc.Publish(ctxA, PublishInput{Ontology: "mig_it", Files: v2Files, Actor: "alice"})
	if err != nil {
		t.Fatalf("publish v2 sync transform: %v", err)
	}
	if len(res2.Migrations) != 1 || res2.Migrations[0].Details["mode"] != "SYNC" {
		t.Fatalf("expected SYNC transform step, got %+v", res2.Migrations)
	}

	checkBand := func(pk, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT COALESCE("priority_band", '') FROM obj.mig_it__work_order WHERE "_org_id" = $1 AND "_pk" = $2`, orgA, pk).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", pk, err)
		}
		if got != want {
			t.Fatalf("row %s: priority_band=%q want %q", pk, got, want)
		}
	}
	checkBand("WO-001", "URGENT")
	checkBand("WO-002", "MANUAL_KEEP") // manual edit strictly protected!
	checkBand("WO-003", "NORMAL")
	checkBand("WO-004", "NORMAL")

	// 3. Seed 5 more rows (total 9 > syncLimit 5) with WO-007 manually edited -> publish v3 enqueues ASYNC_BATCHED job!
	for i := 5; i <= 9; i++ {
		pk := fmt.Sprintf("WO-%03d", i)
		edited := `{}`
		band := ""
		if i == 7 {
			edited = `{"priorityBand": "2026-12-26T00:00:00Z"}`
			band = "MANUAL_LOCKED"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO obj.mig_it__work_order ("_org_id", "_pk", "_rid", "id", "priority", "priority_band", "_edited_props")
VALUES ($1, $2, $3, $2, $4, $5, $6::jsonb)`, orgA, pk, "ri.wo."+pk, i, band, edited); err != nil {
			t.Fatalf("seed row %s: %v", pk, err)
		}
	}

	v3Files := append(v1Files, SourceFile{
		Path: "migrations.yaml",
		Content: `
migrations:
  - type: transformProperty
    id: band_async_v3
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.priority <= 3 ? "P1_HIGH" : "P2_STANDARD"'
`,
	})
	res3, err := svc.Publish(ctxA, PublishInput{Ontology: "mig_it", Files: v3Files, Actor: "alice"})
	if err != nil {
		t.Fatalf("publish v3 async transform: %v", err)
	}
	if len(res3.Migrations) != 1 || res3.Migrations[0].Details["mode"] != "ASYNC_BATCHED" {
		t.Fatalf("expected ASYNC_BATCHED transform step, got %+v", res3.Migrations)
	}
	jobID, _ := res3.Migrations[0].Details["jobId"].(string)
	if jobID == "" {
		t.Fatalf("expected jobId in details: %+v", res3.Migrations[0].Details)
	}

	// Strict RLS isolation: orgB sees 0 backfill jobs.
	jobsB, err := svc.ListMigrationBackfillJobs(ctxB, "mig_it")
	if err != nil {
		t.Fatalf("list orgB jobs: %v", err)
	}
	if len(jobsB) != 0 {
		t.Fatalf("strict RLS violation: orgB saw %+v", jobsB)
	}

	// Simulate FAILED state mid-stream (at last_pk='WO-003') and verify ResumeMigrationBackfillJob continues cleanly!
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctxA, `UPDATE oms.migration_backfill_job SET status = 'FAILED', last_pk = 'WO-003', processed_rows = 2, skipped_edited_rows = 1, last_error = 'simulated crash' WHERE org_id = $1 AND id = $2`, orgA, jobID)
		return err
	}); err != nil {
		t.Fatalf("simulate failure: %v", err)
	}
	resumedJob, err := svc.ResumeMigrationBackfillJob(ctxA, "mig_it", jobID)
	if err != nil || resumedJob.Status != BackfillStatusPending || resumedJob.LastPK != "WO-003" {
		t.Fatalf("resume job failed: job=%+v err=%v", resumedJob, err)
	}

	// Run background worker -> processes WO-004..WO-009 in 3-row batches, skips WO-007!
	worked, err := worker.ProcessOne(ctx)
	if err != nil || !worked {
		t.Fatalf("worker ProcessOne: worked=%v err=%v", worked, err)
	}

	jobsA, err := svc.ListMigrationBackfillJobs(ctxA, "mig_it")
	if err != nil || len(jobsA) != 1 {
		t.Fatalf("list orgA jobs: %+v err=%v", jobsA, err)
	}
	j := jobsA[0]
	if j.Status != BackfillStatusSucceeded || j.LastPK != "WO-009" || j.SkippedEditedRows < 2 {
		t.Fatalf("unexpected finished job state: %+v", j)
	}
	checkBand("WO-001", "URGENT") // untouched because resumed after WO-003
	checkBand("WO-002", "MANUAL_KEEP")
	checkBand("WO-004", "P2_STANDARD")
	checkBand("WO-007", "MANUAL_LOCKED") // manual edit strictly protected!
	checkBand("WO-009", "P2_STANDARD")
}
