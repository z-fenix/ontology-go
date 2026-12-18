package iam

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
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

	// 4. Watermarked SHA-256 Compliance Audit ZIP Export!
	zipBytes, manifest, err := svc.BuildComplianceExportZIP(ctx, alice, "External auditor quarterly pack", nil, nil)
	if err != nil {
		t.Fatalf("BuildComplianceExportZIP: %v", err)
	}
	if manifest.BundleSHA256 == "" || !manifest.ChainVerified || manifest.Files["checkpoint_events.jsonl"].Rows < 2 {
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
	for _, want := range []string{"iam_audit_log.jsonl", "checkpoint_events.jsonl", "jit_elevations.jsonl", "secret_audit.jsonl", "manifest.json"} {
		if !names[want] {
			t.Errorf("missing %s in compliance ZIP archive (got %+v)", want, names)
		}
	}
}
