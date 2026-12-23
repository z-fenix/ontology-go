package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/iam"
)

func buildTestBundle(t *testing.T, profile ontocrypto.Profile) (zipBytes []byte, jwksJSON []byte) {
	t.Helper()
	t.Setenv(ontocrypto.EnvProfile, string(profile))
	ctx := context.Background()
	store := iam.NewMemStore()
	box, err := iam.NewSecretBoxWithProfile(profile, bytes.Repeat([]byte{0x42}, 32), nil)
	if err != nil {
		t.Fatalf("NewSecretBoxWithProfile: %v", err)
	}
	svc, err := iam.NewService(ctx, store, box, nil, "https://iam.test", []string{"ontology-api"})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	u := &iam.User{ID: "u-cli-1", OrgID: "default", Username: "auditor", DisplayName: "Auditor", Status: iam.UserStatusActive, Kind: "USER"}
	_ = store.UpsertUser(ctx, u)
	res, err := svc.ResolveIdentity(ctx, u.ID)
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	_ = store.InsertAuditLog(ctx, &iam.AuditLog{OrgID: "default", ActorID: "auditor", Action: "user.login", TargetType: "user", TargetID: u.ID, Outcome: "SUCCESS"})
	_, _ = svc.Compliance.AppendCheckpointEvent(ctx, iam.CheckpointEvent{
		OrgID: "default", ScopeKind: "COMPLIANCE_EXPORT", Actor: "auditor", Justification: "offline verify bundle test", Outcome: "ALLOWED",
	})
	_, _ = svc.Compliance.RecordReadAudit(ctx, audit.ReadAuditEvent{
		OrgID: "default", Ontology: "mro", Channel: "rest", Operation: "GET", Actor: "auditor", ObjectType: "WorkOrder", ObjectPK: "WO-1", Outcome: "ALLOWED",
	})

	zb, manifest, err := svc.BuildComplianceExportZIP(ctx, res, "offline compliance verification", nil, nil)
	if err != nil {
		t.Fatalf("BuildComplianceExportZIP(%s): %v", profile, err)
	}
	if profile == ontocrypto.ProfileGM {
		if manifest.HashAlg != ontocrypto.HashAlgSM3 || manifest.SignatureFile != "signature.sm2" || manifest.SignatureAlg != ontocrypto.AlgSM2 {
			t.Fatalf("unexpected GM manifest: %+v", manifest)
		}
	} else {
		if manifest.HashAlg != ontocrypto.HashAlgSHA256 || manifest.SignatureFile != "signature.sig" || manifest.SignatureAlg != "RS256" {
			t.Fatalf("unexpected standard manifest: %+v", manifest)
		}
	}
	keys, err := svc.JWKS(ctx)
	if err != nil {
		t.Fatalf("JWKS: %v", err)
	}
	jwksBytes, _ := json.Marshal(map[string]any{"keys": keys})
	return zb, jwksBytes
}

func TestComplianceVerifyBundleCLIStandardAndGM(t *testing.T) {
	dir := t.TempDir()

	for _, tc := range []struct {
		name    string
		profile ontocrypto.Profile
		wantAlg string
		wantSig string
	}{
		{"standard", ontocrypto.ProfileStandard, "RS256", "signature.sig"},
		{"gm", ontocrypto.ProfileGM, "SM2", "signature.sm2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zb, jwks := buildTestBundle(t, tc.profile)
			zipPath := filepath.Join(dir, tc.name+"-bundle.zip")
			jwksPath := filepath.Join(dir, tc.name+"-jwks.json")
			if err := os.WriteFile(zipPath, zb, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(jwksPath, jwks, 0o600); err != nil {
				t.Fatal(err)
			}

			var out, errBuf bytes.Buffer
			cmd := newRootCmd(&out, &errBuf)
			cmd.SetArgs([]string{"compliance", "verify-bundle", zipPath, "--jwks", jwksPath, "--format", "json"})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("verify-bundle %s failed: %v stderr=%s stdout=%s", tc.name, err, errBuf.String(), out.String())
			}
			var rep iam.ComplianceBundleVerification
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatalf("parse json output: %v", err)
			}
			if !rep.Valid || !rep.SignatureValid || !rep.TrustedByJWKS || !rep.ChainsValid || !rep.ManifestValid {
				t.Fatalf("unexpected verification report: %+v", rep)
			}
			if rep.SignatureAlg != tc.wantAlg || rep.SignatureFile != tc.wantSig {
				t.Fatalf("signature metadata = (%s, %s), want (%s, %s)", rep.SignatureAlg, rep.SignatureFile, tc.wantAlg, tc.wantSig)
			}
		})
	}
}

func TestComplianceVerifyBundleCLIDetectsTampering(t *testing.T) {
	dir := t.TempDir()
	zb, _ := buildTestBundle(t, ontocrypto.ProfileGM)

	// Rewrite archive tampering with iam_audit_log.jsonl.
	zr, err := zip.NewReader(bytes.NewReader(zb), int64(len(zb)))
	if err != nil {
		t.Fatal(err)
	}
	var tampered bytes.Buffer
	zw := zip.NewWriter(&tampered)
	for _, f := range zr.File {
		rc, _ := f.Open()
		var data bytes.Buffer
		_, _ = data.ReadFrom(rc)
		_ = rc.Close()
		b := data.Bytes()
		if f.Name == "iam_audit_log.jsonl" {
			b = append(b, []byte("\n")...)
		}
		w, _ := zw.Create(f.Name)
		_, _ = w.Write(b)
	}
	_ = zw.Close()

	badZip := filepath.Join(dir, "tampered.zip")
	_ = os.WriteFile(badZip, tampered.Bytes(), 0o600)

	var out, errBuf bytes.Buffer
	cmd := newRootCmd(&out, &errBuf)
	cmd.SetArgs([]string{"compliance", "verify-bundle", badZip})
	if err := cmd.Execute(); err == nil {
		t.Fatalf("expected non-zero failure on tampered compliance bundle; stdout=%s", out.String())
	}
	if !strings.Contains(errBuf.String(), "mismatch") {
		t.Fatalf("expected mismatch error in stderr, got: %s", errBuf.String())
	}
}
