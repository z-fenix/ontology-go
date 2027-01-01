//go:build integration

package oms

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/tenant"
)

func TestVectorBackfillFailClosedLivePauseResumeAndRLSIntegration(t *testing.T) {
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

	store := NewStore(pool)
	svc := NewService(store)
	embedRouter := &media.EmbedderRouter{Dim: 1024} // Live == nil -> must fail closed on "live"!
	pgVec := search.NewPgVectorSink(pool, 1024)
	worker := NewVectorBackfillWorker(svc, pool, embedRouter, pgVec)
	svc.SetVectorBackfillWorker(worker)

	orgA := "org-vbf-a"
	orgB := "org-vbf-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	for _, q := range []string{
		`DROP TABLE IF EXISTS obj.vbf_it__part CASCADE`,
		`DELETE FROM oms.vector_backfill_job WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
		`DELETE FROM obj_vector.object_embedding WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
		`DELETE FROM oms.applied_migration WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
		`DELETE FROM oms.ontology_version_file WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
		`DELETE FROM oms.ontology_version WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
		`DELETE FROM oms.branch WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
		`DELETE FROM oms.ontology WHERE org_id IN ('org-vbf-a', 'org-vbf-b')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	addOrganizations(t, ctx, pool, orgA, orgB)

	files := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: vbf_it\n  displayName: Vector Backfill IT\n"},
		{Path: "objects.yaml", Content: `objectTypes:
  - apiName: Part
    primaryKey: partId
    titleProperty: name
    properties:
      partId: { type: string, required: true }
      name: { type: string, required: true }
      summary: { type: string }
    search:
      enabled: true
      textFields: [name, summary]
`},
	}
	if _, err := svc.Publish(ctxA, PublishInput{Ontology: "vbf_it", Files: files, Actor: "admin"}); err != nil {
		t.Fatalf("publish ontology: %v", err)
	}
	ont, err := svc.GetBranchCompiled(ctxA, "vbf_it", tenant.DefaultBranch)
	if err != nil {
		t.Fatalf("get compiled: %v", err)
	}

	// Seed 5 Parts in orgA.
	osStore := objstore.New(pool)
	edits := make([]objstore.Edit, 5)
	for i := 0; i < 5; i++ {
		pk := fmt.Sprintf("P-%02d", i+1)
		edits[i] = objstore.Edit{
			Op:      objstore.OpCreate,
			Ref:     objstore.ObjectRef{Type: "Part", PK: pk},
			Changes: map[string]any{"partId": pk, "name": "Turbine Blade " + pk, "summary": "High temperature alloy"},
		}
	}
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, err := osStore.ApplyEdits(ctxA, tx, ont, edits)
		return err
	}); err != nil {
		t.Fatalf("seed parts: %v", err)
	}

	// 1. Live mode without live provider MUST fail closed with 503 EMBEDDER_NOT_CONFIGURED.
	if _, err := svc.StartVectorBackfill(ctxA, "vbf_it", StartVectorBackfillRequest{
		ObjectType:    "Part",
		EmbeddingMode: "live",
	}, "admin"); err == nil {
		t.Fatal("expected 503 EMBEDDER_NOT_CONFIGURED for live mode without live provider")
	} else if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "EMBEDDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 EMBEDDER_NOT_CONFIGURED, got %v", err)
	}

	// 2. Start deterministic vector backfill job, pause before running, verify orgB cannot see it (RLS), then resume and execute!
	zeroRPS := 0
	job, err := svc.StartVectorBackfill(ctxA, "vbf_it", StartVectorBackfillRequest{
		ObjectType:    "Part",
		Property:      "_default",
		EmbeddingMode: "deterministic",
		BatchSize:     2,
		RateLimitRPS:  &zeroRPS,
	}, "admin")
	if err != nil {
		t.Fatalf("StartVectorBackfill deterministic: %v", err)
	}
	if job.Status != VectorBackfillStatusPending {
		t.Fatalf("expected PENDING status, got %s", job.Status)
	}

	// Pause -> PAUSED
	paused, err := svc.TransitionVectorBackfillJob(ctxA, "vbf_it", job.ID, "pause")
	if err != nil || paused.Status != VectorBackfillStatusPaused {
		t.Fatalf("pause failed: job=%+v err=%v", paused, err)
	}
	// Cross-tenant RLS isolation: orgB sees 0 jobs and 404 on GetVectorBackfillJob.
	if listB, err := svc.ListVectorBackfillJobs(ctxB, "vbf_it", 20); err != nil || len(listB) != 0 {
		t.Fatalf("orgB RLS leak: list=%+v err=%v", listB, err)
	}
	if _, err := svc.GetVectorBackfillJob(ctxB, "vbf_it", job.ID); err == nil {
		t.Fatal("orgB should not read orgA vector backfill job")
	}

	// Resume -> PENDING, then RunOnce executes all 5 rows across 3 keyset batches and writes obj_vector.object_embedding.
	resumed, err := svc.TransitionVectorBackfillJob(ctxA, "vbf_it", job.ID, "resume")
	if err != nil || resumed.Status != VectorBackfillStatusPending {
		t.Fatalf("resume failed: job=%+v err=%v", resumed, err)
	}
	worked, err := worker.RunOnce(ctx)
	if err != nil || !worked {
		t.Fatalf("worker.RunOnce failed: worked=%v err=%v", worked, err)
	}
	done, err := svc.GetVectorBackfillJob(ctxA, "vbf_it", job.ID)
	if err != nil {
		t.Fatalf("GetVectorBackfillJob: %v", err)
	}
	if done.Status != VectorBackfillStatusSucceeded || done.ProcessedRows != 5 || done.LastPK != "P-05" {
		t.Fatalf("unexpected finished vector backfill job: %+v", done)
	}

	// Confirm 5 vectors exist in obj_vector.object_embedding under orgA.
	var vecCount int
	if err := svc.withReadTx(ctxA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctxA, `SELECT count(*) FROM obj_vector.object_embedding WHERE org_id = $1 AND ontology = 'vbf_it' AND object_type = 'Part' AND embedding_mode = 'deterministic'`, orgA).Scan(&vecCount)
	}); err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if vecCount != 5 {
		t.Fatalf("expected 5 backfilled vectors in obj_vector.object_embedding, got %d", vecCount)
	}
}
