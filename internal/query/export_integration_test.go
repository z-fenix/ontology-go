//go:build integration

package query

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/tenant"
)

// TestIntegrationGovernedExportJobAndReadAuditRLS verifies PG 19 strict RLS on query.export_job,
// iam.security_governance_policy reads from query-service, and SHA-256 hash-chained audit.read_log
// persistence with channel='export'.
func TestIntegrationGovernedExportJobAndReadAuditRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	orgA := "org_export_a_" + suffix
	orgB := "org_export_b_" + suffix

	defer func() {
		for _, oid := range []string{orgA, orgB} {
			_, _ = pool.Exec(ctx, `DELETE FROM query.export_job WHERE org_id = $1`, oid)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.security_governance_policy WHERE org_id = $1`, oid)
			_, _ = pool.Exec(ctx, `DELETE FROM audit.read_log WHERE org_id = $1`, oid)
		}
	}()

	// Configure export thresholds for orgA directly via RLS-scoped transaction.
	if err := tenant.WithTx(tenant.WithOrg(ctx, orgA), pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO iam.security_governance_policy (
  org_id, require_dual_approval_for_security, export_max_rows, export_approval_threshold_rows, export_require_428_on_sensitive, updated_by
) VALUES ($1, FALSE, 1200, 150, TRUE, 'alice')`, orgA)
		return err
	}); err != nil {
		t.Fatalf("seed governance policy: %v", err)
	}

	expStore := NewPGExportStore(pool)
	polA, err := expStore.GetExportPolicy(ctx, orgA)
	if err != nil || polA.ExportMaxRows != 1200 || polA.ExportApprovalThresholdRows != 150 {
		t.Fatalf("unexpected orgA export policy: pol=%+v err=%v", polA, err)
	}
	polB, err := expStore.GetExportPolicy(ctx, orgB)
	if err != nil || polB.ExportMaxRows != HardExportMaxRows || polB.ExportApprovalThresholdRows != 0 {
		t.Fatalf("RLS leak on orgB export policy: pol=%+v err=%v", polB, err)
	}

	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	// Create PENDING_APPROVAL export job on orgA.
	job, err := expStore.CreateExportJob(ctxA, ExportJob{
		OrgID:           orgA,
		Ontology:        "supply_chain",
		ObjectType:      "Shipment",
		Format:          "xlsx",
		RequestedBy:     "alice",
		Justification:   "Quarterly logistics audit extract",
		RowCount:        420,
		RedactedColumns: []string{"carrierSecret"},
		Status:          "PENDING_APPROVAL",
		WatermarkDigest: "sha256:abc123",
	})
	if err != nil {
		t.Fatalf("CreateExportJob: %v", err)
	}

	// RLS isolation: orgB must NOT see orgA's export job.
	if _, err := expStore.GetExportJob(ctxB, "supply_chain", job.ID); err == nil {
		t.Fatalf("RLS leak: orgB read orgA export job %s", job.ID)
	}
	listB, err := expStore.ListExportJobs(ctxB, "supply_chain", "admin", true, 50)
	if err != nil || len(listB) != 0 {
		t.Fatalf("RLS leak: orgB listed %d export jobs (err=%v)", len(listB), err)
	}

	// Approve job and mark completed.
	approved, err := expStore.DecideExportJob(ctxA, "supply_chain", job.ID, "secadmin", "APPROVED", "Approved for Q4 audit")
	if err != nil || approved.Status != "APPROVED" || approved.ApprovedBy != "secadmin" {
		t.Fatalf("DecideExportJob: job=%+v err=%v", approved, err)
	}
	completed, err := expStore.CompleteExportJob(ctxA, "supply_chain", job.ID, 420, []string{"carrierSecret"}, nil, "sha256:final999")
	if err != nil || completed.Status != "COMPLETED" || completed.WatermarkDigest != "sha256:final999" {
		t.Fatalf("CompleteExportJob: job=%+v err=%v", completed, err)
	}

	// Verify channel='export' read audit entry participates in SHA-256 hash chain!
	readStore := audit.NewPGReadAuditStore(pool)
	if _, err := readStore.RecordRead(ctxA, audit.ReadAuditEvent{
		OrgID:         orgA,
		Ontology:      "supply_chain",
		Channel:       "export",
		Operation:     "EXPORT_XLSX",
		Actor:         "alice",
		ObjectType:    "Shipment",
		ObjectPK:      job.ID,
		Sensitivity:   "CONFIDENTIAL",
		ReturnedCount: 420,
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"exportId": job.ID, "watermarkDigest": completed.WatermarkDigest},
	}); err != nil {
		t.Fatalf("RecordRead export channel: %v", err)
	}
	rows, err := readStore.ListReads(ctxA, audit.ReadAuditFilter{OrgID: orgA, Operation: "EXPORT_XLSX", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].Channel != "export" {
		t.Fatalf("ListReads channel=export: rows=%+v err=%v", rows, err)
	}
	if !audit.VerifyReadLogChain(rows) {
		t.Fatalf("VerifyReadLogChain failed for channel=export audit entry")
	}
}
