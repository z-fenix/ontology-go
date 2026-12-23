//go:build integration

package iam

import (
	"bytes"
	"context"
	"encoding/hex"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// TestPGMixedSHA256AndSM3AuditChainsStrictRLS verifies against live PostgreSQL 19 (with strict
// onto_tenant_rls enforcement) that historical SHA-256 audit entries and newly written SM3 audit
// entries across all 4 immutable compliance ledgers verify continuously, and that an exported
// SM2-signed compliance ZIP bundle passes full offline VerifyComplianceBundleZIP validation.
func TestPGMixedSHA256AndSM3AuditChainsStrictRLS(t *testing.T) {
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

	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS role check failed: %v", err)
	}

	suffix := hex.EncodeToString(randBytes(4))
	orgID := "org-gm-rls-" + suffix
	userID := "u-gm-" + suffix
	username := "gm_auditor_" + suffix

	store := NewPGStore(pool)
	masterKey := bytes.Repeat([]byte{0x3d}, 32)

	t.Cleanup(func() {
		// Clean up synthetic test rows cleanly without touching default org data.
		tx, err := pool.Begin(context.Background())
		if err != nil {
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		_, _ = tx.Exec(context.Background(), `SET LOCAL app.audit_purge_authorized = 'true'`)
		_, _ = tx.Exec(context.Background(), `DELETE FROM audit.read_log WHERE org_id = $1`, orgID)
		_, _ = tx.Exec(context.Background(), `DELETE FROM iam.checkpoint_event WHERE org_id = $1`, orgID)
		_, _ = tx.Exec(context.Background(), `DELETE FROM oms.secret_audit WHERE org_id = $1`, orgID)
		_, _ = tx.Exec(context.Background(), `DELETE FROM iam.audit_log WHERE org_id = $1`, orgID)
		_, _ = tx.Exec(context.Background(), `DELETE FROM oms.tenant_secret WHERE org_id = $1`, orgID)
		_, _ = tx.Exec(context.Background(), `DELETE FROM iam.organization WHERE id = $1`, orgID)
		_ = tx.Commit(context.Background())
	})

	if err := store.UpsertOrganization(ctx, &Organization{
		ID:          orgID,
		Name:        orgID,
		DisplayName: "GM Strict RLS Test Org",
		Status:      OrgStatusActive,
	}); err != nil {
		t.Fatalf("UpsertOrganization: %v", err)
	}
	if err := store.UpsertUser(ctx, &User{
		ID:          userID,
		OrgID:       orgID,
		Username:    username,
		DisplayName: "GM Auditor",
		Status:      UserStatusActive,
		Kind:        "USER",
	}); err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	// Phase A: Write standard SHA-256 entries across all 4 ledgers.
	t.Setenv(ontocrypto.EnvProfile, string(ontocrypto.ProfileStandard))
	stdBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileStandard, masterKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		Store:      store,
		Compliance: NewPGComplianceStore(pool),
		Box:        stdBox,
		Issuer:     "https://iam.pg-gm.test",
		Audiences:  []string{"ontology-api"},
	}
	orgCtx := tenant.WithOrg(ctx, orgID)
	secStore, err := secrets.NewStore(pool, masterKey)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.InsertAuditLog(ctx, &AuditLog{OrgID: orgID, ActorID: username, Action: "test.std", TargetType: "org", TargetID: orgID, Outcome: "SUCCESS"}); err != nil {
		t.Fatalf("InsertAuditLog standard: %v", err)
	}
	if _, err := secStore.Set(orgCtx, username, secrets.SetSecretRequest{Name: "gm_test_secret", Value: "std-v1-secret", Scope: secrets.ScopeGlobal}); err != nil {
		t.Fatalf("secrets.Set standard: %v", err)
	}
	if _, err := svc.Compliance.AppendCheckpointEvent(orgCtx, CheckpointEvent{
		OrgID: orgID, ScopeKind: "SENSITIVE_READ", Actor: username, ResourceType: "WorkOrder", ResourceID: "WO-STD", Justification: "standard phase audit row", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("AppendCheckpointEvent standard: %v", err)
	}
	if _, err := svc.Compliance.RecordReadAudit(orgCtx, audit.ReadAuditEvent{
		OrgID: orgID, Ontology: "mro", Channel: "rest", Operation: "GET", Actor: username, ObjectType: "WorkOrder", ObjectPK: "WO-STD", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("RecordReadAudit standard: %v", err)
	}

	// Phase B: Switch to GM profile (SM3 + SM4-GCM + SM2) and append SM3 rows onto the exact same chains.
	t.Setenv(ontocrypto.EnvProfile, string(ontocrypto.ProfileGM))
	gmBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileGM, masterKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.Box = gmBox
	sm2Key, err := GenerateSigningKey(ontocrypto.AlgSM2, gmBox)
	if err != nil {
		t.Fatalf("GenerateSigningKey SM2: %v", err)
	}
	sm2Signer, err := ParsePrivateKey(sm2Key, gmBox)
	if err != nil {
		t.Fatalf("ParsePrivateKey SM2: %v", err)
	}
	// Pin SM2 key in memory for this test's bundle signature without mutating global DB signing keys.
	svc.keyMu.Lock()
	svc.activeKey = sm2Key
	svc.activeSign = sm2Signer
	svc.keyMu.Unlock()

	if err := store.InsertAuditLog(ctx, &AuditLog{OrgID: orgID, ActorID: username, Action: "test.gm", TargetType: "org", TargetID: orgID, Outcome: "SUCCESS"}); err != nil {
		t.Fatalf("InsertAuditLog gm: %v", err)
	}
	if _, err := secStore.Set(orgCtx, username, secrets.SetSecretRequest{Name: "gm_test_secret", Value: "gm-sm4-secret", Scope: secrets.ScopeGlobal}); err != nil {
		t.Fatalf("secrets.Set gm: %v", err)
	}
	if resolved, err := secStore.Resolve(orgCtx, "gm_test_secret", username, "gm-integration-test"); err != nil || resolved != "gm-sm4-secret" {
		t.Fatalf("secrets.Resolve gm: val=%q err=%v", resolved, err)
	}
	if _, err := svc.Compliance.AppendCheckpointEvent(orgCtx, CheckpointEvent{
		OrgID: orgID, ScopeKind: "COMPLIANCE_EXPORT", Actor: username, ResourceType: "ComplianceBundle", ResourceID: orgID, Justification: "gm phase sm3 audit row", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("AppendCheckpointEvent gm: %v", err)
	}
	if _, err := svc.Compliance.RecordReadAudit(orgCtx, audit.ReadAuditEvent{
		OrgID: orgID, Ontology: "mro", Channel: "rest", Operation: "GET", Actor: username, ObjectType: "WorkOrder", ObjectPK: "WO-GM", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("RecordReadAudit gm: %v", err)
	}

	// Verify mixed SHA256 + SM3 chains across all 4 strict-RLS PostgreSQL ledgers!
	baseline, err := svc.CryptoProfileBaseline(orgCtx, orgID)
	if err != nil {
		t.Fatalf("CryptoProfileBaseline: %v", err)
	}
	if !baseline.AllChainsValid {
		t.Fatalf("expected all 4 mixed SHA256+SM3 chains valid in PG 19, got %+v", baseline)
	}
	if baseline.TotalByHashAlg["SHA256"] < 4 || baseline.TotalByHashAlg["SM3"] < 4 {
		t.Fatalf("expected >=4 SHA256 and >=4 SM3 rows across the 4 ledgers, got %+v", baseline.TotalByHashAlg)
	}

	// Export SM2-signed compliance ZIP bundle and verify it completely offline.
	res, err := svc.ResolveIdentity(ctx, userID)
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	zb, manifest, err := svc.BuildComplianceExportZIP(orgCtx, res, "strict RLS PG 19 mixed SHA256+SM3 export", nil, nil)
	if err != nil {
		t.Fatalf("BuildComplianceExportZIP: %v", err)
	}
	if manifest.HashAlg != ontocrypto.HashAlgSM3 || manifest.SignatureFile != "signature.sm2" {
		t.Fatalf("unexpected GM manifest: %+v", manifest)
	}
	vrep, err := VerifyComplianceBundleZIP(zb, nil)
	if err != nil || !vrep.Valid || !vrep.ChainsValid || !vrep.SignatureValid {
		t.Fatalf("VerifyComplianceBundleZIP failed: rep=%+v err=%v", vrep, err)
	}
}
