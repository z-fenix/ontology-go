package iam

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/acme/ontology/internal/audit"
)

func TestCheckpointsHashChainJITElevationAndWatermarkedZIP(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	box, err := NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewSecretBox: %v", err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.SeedDefaults(ctx, "Ontology@2026"); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	alice, err := svc.ResolveIdentity(ctx, "usr-alice")
	if err != nil {
		t.Fatalf("ResolveIdentity alice: %v", err)
	}
	bob, err := svc.ResolveIdentity(ctx, "usr-bob")
	if err != nil {
		t.Fatalf("ResolveIdentity bob: %v", err)
	}

	// 1. Missing/short justification MUST fail with 428 JUSTIFICATION_REQUIRED.
	_, st, code, err := svc.EvaluateAndRecordCheckpoint(ctx, alice, "COMPLIANCE_EXPORT", "Bundle", "default", "export", "hi", nil)
	if err == nil || st != http.StatusPreconditionRequired || code != "JUSTIFICATION_REQUIRED" {
		t.Fatalf("expected 428 JUSTIFICATION_REQUIRED, got st=%d code=%q err=%v", st, code, err)
	}

	// 2. Two valid checkpoint events form a verifiable SHA-256 chain.
	e1, _, _, err := svc.EvaluateAndRecordCheckpoint(ctx, alice, "COMPLIANCE_EXPORT", "Bundle", "default", "export", "Quarterly SOC2 compliance audit export", nil)
	if err != nil {
		t.Fatalf("event 1 failed: %v", err)
	}
	e2, _, _, err := svc.EvaluateAndRecordCheckpoint(ctx, alice, "SENSITIVE_READ", "WorkOrder", "WO-1", "read", "Investigating urgent AOG incident", nil)
	if err != nil {
		t.Fatalf("event 2 failed: %v", err)
	}
	if e2.PrevHash != e1.EntryHash {
		t.Fatalf("expected hash chain link e2.PrevHash=%q == e1.EntryHash=%q", e2.PrevHash, e1.EntryHash)
	}
	events, err := svc.Compliance.ListCheckpointEvents(ctx, "default", nil, nil, 50)
	if err != nil || !VerifyCheckpointChain(events) {
		t.Fatalf("VerifyCheckpointChain failed: err=%v len=%d", err, len(events))
	}

	// 3. JIT Temporary Elevation dynamically augments Bob's clearance & roles, then auto-expires!
	jit, err := svc.Compliance.CreateJITElevation(ctx, JITElevation{
		OrgID:           "default",
		RequesterID:     bob.User.ID,
		RequesterName:   bob.User.Username,
		TargetRoles:     []string{"business_approver"},
		TargetClearance: ClearanceRestricted,
		TargetMarkings:  []string{"COMPARTMENT:SECURITY_OPS"},
		DurationMinutes: 30,
		Justification:   "Emergency overnight AOG approval cover",
	})
	if err != nil {
		t.Fatalf("CreateJITElevation: %v", err)
	}
	approved, err := svc.Compliance.DecideJITElevation(ctx, "default", jit.ID, alice.User.Username, "APPROVE", "Approved for AOG window")
	if err != nil || approved.Status != "ACTIVE" {
		t.Fatalf("DecideJITElevation failed: status=%v err=%v", approved, err)
	}
	elevatedBob, err := svc.ResolveIdentity(ctx, bob.User.ID)
	if err != nil {
		t.Fatalf("ResolveIdentity elevated bob: %v", err)
	}
	if elevatedBob.EffectiveClearance != ClearanceRestricted {
		t.Fatalf("expected JIT elevated clearance RESTRICTED, got %s", elevatedBob.EffectiveClearance)
	}

	// Force-expire JIT and confirm sweeper revokes elevated privileges automatically!
	mem := svc.Compliance.(*MemoryComplianceStore)
	past := time.Now().UTC().Add(-time.Minute)
	j := mem.jits[jit.ID]
	j.ExpiresAt = &past
	mem.jits[jit.ID] = j
	swept, err := svc.Compliance.SweepExpiredJIT(ctx)
	if err != nil || swept != 1 {
		t.Fatalf("expected 1 swept JIT, got %d err=%v", swept, err)
	}
	revertedBob, err := svc.ResolveIdentity(ctx, bob.User.ID)
	if err != nil {
		t.Fatalf("ResolveIdentity reverted bob: %v", err)
	}
	if revertedBob.EffectiveClearance == ClearanceRestricted {
		t.Fatalf("expected clearance to revert after JIT expiry, still %s", revertedBob.EffectiveClearance)
	}

	// 4. Watermarked SHA-256 Compliance Audit ZIP Export (6 files including read_audit_log.jsonl)!
	if _, err := svc.Compliance.RecordReadAudit(ctx, audit.ReadAuditEvent{
		OrgID: "default", Ontology: "mro", Channel: "rest", Operation: "GET",
		Actor: "alice", ObjectType: "WorkOrder", ObjectPK: "WO-1", Sensitivity: "RESTRICTED",
		ReturnedCount: 1, Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("RecordReadAudit: %v", err)
	}
	zipBytes, manifest, err := svc.BuildComplianceExportZIP(ctx, alice, "External auditor quarterly pack", nil, nil)
	if err != nil {
		t.Fatalf("BuildComplianceExportZIP: %v", err)
	}
	if manifest.BundleSHA256 == "" || !manifest.ChainVerified || manifest.Files["checkpoint_events.jsonl"].Rows < 2 || manifest.Files["read_audit_log.jsonl"].Rows != 1 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
		if f.Name == "manifest.json" {
			rc, _ := f.Open()
			var parsed ComplianceBundleManifest
			if err := json.NewDecoder(rc).Decode(&parsed); err != nil {
				t.Fatalf("decode manifest.json: %v", err)
			}
			_ = rc.Close()
			if parsed.BundleSHA256 != manifest.BundleSHA256 {
				t.Fatalf("manifest SHA256 mismatch")
			}
		}
	}
	for _, want := range []string{"iam_audit_log.jsonl", "checkpoint_events.jsonl", "jit_elevations.jsonl", "secret_audit.jsonl", "read_audit_log.jsonl", "manifest.json"} {
		if !names[want] {
			t.Errorf("missing %s in compliance ZIP archive (got %+v)", want, names)
		}
	}
}

func TestRetentionFloorIntegrityReportAndUserErasure(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	box, err := NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewSecretBox: %v", err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.SeedDefaults(ctx, "Ontology@2026"); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	alice, err := svc.ResolveIdentity(ctx, "usr-alice")
	if err != nil {
		t.Fatalf("ResolveIdentity alice: %v", err)
	}

	// 1. Retention policy MUST enforce >= 180-day statutory floor.
	if _, err := svc.Compliance.UpsertRetentionPolicy(ctx, AuditRetentionPolicy{
		OrgID: "default", RetentionDays: 90, ReadAuditMode: audit.ModeSensitive, UpdatedBy: "alice",
	}); err == nil {
		t.Fatal("expected error for retentionDays < 180")
	}
	pol, err := svc.Compliance.UpsertRetentionPolicy(ctx, AuditRetentionPolicy{
		OrgID: "default", RetentionDays: 365, ReadAuditMode: audit.ModeAllSync, UpdatedBy: "alice",
	})
	if err != nil || pol.RetentionDays != 365 || pol.ReadAuditMode != audit.ModeAllSync {
		t.Fatalf("UpsertRetentionPolicy(365): pol=%+v err=%v", pol, err)
	}

	// 2. Self-erasure MUST be rejected.
	if _, st, code, err := svc.EraseUser(ctx, alice, alice.User.ID, "Valid self erasure justification 1234", "127.0.0.1", "test"); err == nil || st != http.StatusBadRequest || code != "SELF_ERASURE_FORBIDDEN" {
		t.Fatalf("expected 400 SELF_ERASURE_FORBIDDEN, got st=%d code=%q err=%v", st, code, err)
	}

	// 3. Short justification MUST be blocked with HTTP 428 JUSTIFICATION_REQUIRED (DATA_ERASURE requires >= 12 chars).
	if _, st, code, err := svc.EraseUser(ctx, alice, "usr-bob", "too short", "127.0.0.1", "test"); err == nil || st != http.StatusPreconditionRequired || code != "JUSTIFICATION_REQUIRED" {
		t.Fatalf("expected 428 JUSTIFICATION_REQUIRED, got st=%d code=%q err=%v", st, code, err)
	}

	// 4. Valid user erasure scrubs PII, sets status=ERASED, records immutable receipt, and keeps 4-table chains valid!
	receipt, st, _, err := svc.EraseUser(ctx, alice, "usr-bob", "GDPR right-to-erasure ticket #REQ-99421", "127.0.0.1", "test")
	if err != nil || st != http.StatusOK {
		t.Fatalf("EraseUser bob: st=%d err=%v", st, err)
	}
	if receipt.TargetKind != "USER" || receipt.TargetID != "usr-bob" || receipt.ReceiptSHA256 == "" {
		t.Fatalf("unexpected erasure receipt: %+v", receipt)
	}
	erasedBob, err := store.GetUser(ctx, "usr-bob")
	if err != nil {
		t.Fatalf("GetUser erased bob: %v", err)
	}
	if erasedBob.Status != UserStatusErased || erasedBob.Email != "" || erasedBob.PasswordHash != "" || erasedBob.DisplayName != "Erased User" {
		t.Fatalf("expected scrubbed ERASED user, got %+v", erasedBob)
	}

	// 5. Re-erasing an already ERASED user returns 409 USER_ALREADY_ERASED.
	if _, st, code, err := svc.EraseUser(ctx, alice, "usr-bob", "Duplicate erasure attempt ticket #2", "127.0.0.1", "test"); err == nil || st != http.StatusConflict || code != "USER_ALREADY_ERASED" {
		t.Fatalf("expected 409 USER_ALREADY_ERASED, got st=%d code=%q err=%v", st, code, err)
	}

	// 6. 4-table integrity report verifies all chains valid!
	report, err := svc.VerifyAllAuditChains(ctx, "default")
	if err != nil {
		t.Fatalf("VerifyAllAuditChains: %v", err)
	}
	if !report.AllChainsValid || len(report.Ledgers) != 4 || report.RetentionDays != 365 {
		t.Fatalf("unexpected integrity report: %+v", report)
	}
}
