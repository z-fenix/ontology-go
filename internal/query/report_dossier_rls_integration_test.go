//go:build integration

package query

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationParameterizedReportDossierStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	store := &PGObjectSetStore{DB: pool}
	orgA := "org_dossier_a_" + time.Now().Format("150405")
	orgB := "org_dossier_b_" + time.Now().Format("150405")
	ctxA := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgA), true)
	ctxB := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgB), true)

	now := time.Now().UTC().Truncate(time.Microsecond)
	recA := LiveReport{
		ID:         newLiveReportID(),
		OrgID:      orgA,
		Ontology:   "mro",
		Title:      "Org A Parameterized Dossier",
		Visibility: SavedVisibilityOrg,
		Parameters: []LiveReportParameter{
			{Name: "aircraft", Label: "Aircraft", Kind: "objectRef", ObjectType: "Aircraft", Required: true},
		},
		Sections:  []LiveReportSection{{ID: "s1", Kind: "markdown", Title: "Title", Markdown: "Tail {{params.aircraft.tailNumber}}"}},
		CreatedBy: "alice",
		UpdatedBy: "alice",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateLiveReport(ctxA, recA, nil); err != nil {
		t.Fatalf("CreateLiveReport orgA: %v", err)
	}
	defer func() {
		_, _ = store.DeleteLiveReport(ctxA, "mro", recA.ID)
	}()

	gotA, _, err := store.GetLiveReport(ctxA, "mro", recA.ID)
	if err != nil {
		t.Fatalf("GetLiveReport orgA: %v", err)
	}
	if len(gotA.Parameters) != 1 || gotA.Parameters[0].Name != "aircraft" || gotA.Parameters[0].Kind != "objectRef" {
		t.Fatalf("expected persisted parameters_json on orgA report, got %+v", gotA.Parameters)
	}

	jobA := LiveReportDossierJob{
		ID:              newDossierJobID(),
		OrgID:           orgA,
		Ontology:        "mro",
		ReportID:        recA.ID,
		Mode:            "SINGLE_PDF",
		TargetType:      "Aircraft",
		ObjectCount:     1,
		RedactedColumns: []string{"Aircraft.secretBudget"},
		MarkingsSeen:    []string{"COMPARTMENT:OPS"},
		WatermarkDigest: "abc1234567890def",
		Justification:   "Strict RLS integration verification",
		Status:          "COMPLETED",
		RequestedBy:     "alice",
		CreatedAt:       now,
	}
	if err := store.CreateLiveReportDossierJob(ctxA, jobA); err != nil {
		t.Fatalf("CreateLiveReportDossierJob orgA: %v", err)
	}

	jobsA, err := store.ListLiveReportDossierJobs(ctxA, "mro", recA.ID, 10)
	if err != nil || len(jobsA) != 1 || jobsA[0].ID != jobA.ID {
		t.Fatalf("expected 1 dossier job in orgA, got %+v err=%v", jobsA, err)
	}

	// Cross-tenant isolation under PG 19 FORCE RLS: orgB MUST see 0 reports and 0 dossier jobs!
	if _, _, err := store.GetLiveReport(ctxB, "mro", recA.ID); err == nil {
		t.Fatalf("orgB must not read orgA parameterized report under strict RLS")
	}
	jobsB, err := store.ListLiveReportDossierJobs(ctxB, "mro", recA.ID, 10)
	if err != nil {
		t.Fatalf("ListLiveReportDossierJobs orgB: %v", err)
	}
	if len(jobsB) != 0 {
		t.Fatalf("orgB must see 0 orgA dossier jobs under strict RLS, got %d", len(jobsB))
	}
}
