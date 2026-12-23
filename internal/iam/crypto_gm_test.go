package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	ontocrypto "github.com/acme/ontology/internal/crypto"
)

func TestGMProfileSM2TokenInteropAndMixedAuditChains(t *testing.T) {
	ctx := context.Background()
	masterKey := bytes.Repeat([]byte{0x9a}, 32)

	// 1. Start in standard mode and append historical SHA-256 audit rows.
	t.Setenv(ontocrypto.EnvProfile, string(ontocrypto.ProfileStandard))
	store := NewMemStore()
	stdBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileStandard, masterKey, nil)
	if err != nil {
		t.Fatalf("NewSecretBoxWithProfile standard: %v", err)
	}
	svc, err := NewService(ctx, store, stdBox, nil, "https://iam.gm.internal", []string{"ontology-api", "ontology-console"})
	if err != nil {
		t.Fatalf("NewService standard: %v", err)
	}
	if _, alg := svc.ActiveSigningKeyInfo(); alg != "RS256" {
		t.Fatalf("standard mode default signing alg = %q, want RS256", alg)
	}

	alice := &User{ID: "u-gm-alice", OrgID: "default", Username: "alice", DisplayName: "Alice", Status: UserStatusActive, Kind: "USER"}
	if err := store.UpsertUser(ctx, alice); err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	res, err := svc.ResolveIdentity(ctx, alice.ID)
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	// Issue an RS256 token and write SHA-256 audit events across ledgers.
	rsTok, err := svc.IssueTokens(ctx, res, IssueOptions{Audiences: []string{"ontology-api"}})
	if err != nil {
		t.Fatalf("IssueTokens RS256: %v", err)
	}
	_ = store.InsertAuditLog(ctx, &AuditLog{OrgID: "default", ActorID: "alice", Action: "user.login", TargetType: "user", TargetID: alice.ID, Outcome: "SUCCESS"})
	if _, err := svc.Compliance.AppendCheckpointEvent(ctx, CheckpointEvent{
		OrgID: "default", ScopeKind: "SENSITIVE_READ", Actor: "alice", ResourceType: "WorkOrder", ResourceID: "WO-1", Justification: "standard baseline audit", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("AppendCheckpointEvent standard: %v", err)
	}
	if _, err := svc.Compliance.RecordReadAudit(ctx, audit.ReadAuditEvent{
		OrgID: "default", Ontology: "mro", Channel: "rest", Operation: "GET", Actor: "alice", ObjectType: "WorkOrder", ObjectPK: "WO-1", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("RecordReadAudit standard: %v", err)
	}

	// 2. Switch ONTO_CRYPTO_PROFILE=gm and rotate signing key -> SM2 (leaving RS256 VERIFY_ONLY).
	t.Setenv(ontocrypto.EnvProfile, string(ontocrypto.ProfileGM))
	gmBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileGM, masterKey, nil)
	if err != nil {
		t.Fatalf("NewSecretBoxWithProfile gm: %v", err)
	}
	svc.Box = gmBox
	sm2Key, err := svc.RotateSigningKey(ctx, "", "admin")
	if err != nil {
		t.Fatalf("RotateSigningKey gm default: %v", err)
	}
	if sm2Key.Alg != ontocrypto.AlgSM2 {
		t.Fatalf("gm rotated signing key alg = %q, want SM2", sm2Key.Alg)
	}
	if !bytes.HasPrefix(sm2Key.PrivatePEMEnc, ontocrypto.PrefixGM) {
		t.Fatalf("expected SM2 private key encrypted with gm1: SM4-GCM prefix")
	}

	// Issue a new SM2 JWT.
	sm2Tok, err := svc.IssueTokens(ctx, res, IssueOptions{Audiences: []string{"ontology-api"}})
	if err != nil {
		t.Fatalf("IssueTokens SM2: %v", err)
	}

	// Verify BOTH the historical RS256 token AND the new SM2 token through:
	// (a) IAM's own VerifyToken (localKeySource), and
	// (b) Downstream microservice auth.Verifier fetching /.well-known/jwks.json!
	if _, _, err := svc.VerifyToken(ctx, rsTok.AccessToken); err != nil {
		t.Fatalf("IAM VerifyToken failed on historical RS256 token during SM2 migration: %v", err)
	}
	if _, _, err := svc.VerifyToken(ctx, sm2Tok.AccessToken); err != nil {
		t.Fatalf("IAM VerifyToken failed on new SM2 token: %v", err)
	}

	jwks, err := svc.JWKS(ctx)
	if err != nil {
		t.Fatalf("JWKS: %v", err)
	}
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": jwks})
	}))
	defer jwksSrv.Close()

	downstream := &auth.Verifier{
		Issuer:    "https://iam.gm.internal",
		Audiences: []string{"ontology-api"},
		Keys:      &auth.JWKS{URL: jwksSrv.URL, AllowHTTP: true},
	}
	if _, err := downstream.Verify(ctx, rsTok.AccessToken); err != nil {
		t.Fatalf("downstream JWKS verifier rejected RS256 token: %v", err)
	}
	if c, err := downstream.Verify(ctx, sm2Tok.AccessToken); err != nil || c.String("sub") != "alice" {
		t.Fatalf("downstream JWKS verifier rejected SM2 token: claims=%+v err=%v", c, err)
	}

	// 3. Append new SM3 audit rows across ledgers on top of the historical SHA-256 rows and verify mixed chains!
	_ = store.InsertAuditLog(ctx, &AuditLog{OrgID: "default", ActorID: "alice", Action: "user.gm_action", TargetType: "user", TargetID: alice.ID, Outcome: "SUCCESS"})
	if _, err := svc.Compliance.AppendCheckpointEvent(ctx, CheckpointEvent{
		OrgID: "default", ScopeKind: "COMPLIANCE_EXPORT", Actor: "alice", ResourceType: "ComplianceBundle", ResourceID: "default", Justification: "gm mode sm3 chained export", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("AppendCheckpointEvent gm: %v", err)
	}
	if _, err := svc.Compliance.RecordReadAudit(ctx, audit.ReadAuditEvent{
		OrgID: "default", Ontology: "mro", Channel: "rest", Operation: "GET", Actor: "alice", ObjectType: "WorkOrder", ObjectPK: "WO-2", Outcome: "ALLOWED",
	}); err != nil {
		t.Fatalf("RecordReadAudit gm: %v", err)
	}

	// Also verify mixed-algorithm SecretAuditChain directly.
	now := time.Now().UTC().Truncate(time.Microsecond)
	h1 := audit.ComputeSecretAuditHashWithAlg(ontocrypto.HashAlgSHA256, "", "default", "erp_db", "SET", "alice", "oms", "v1", now)
	h2 := audit.ComputeSecretAuditHashWithAlg(ontocrypto.HashAlgSM3, h1, "default", "erp_db", "ROTATE", "alice", "oms", "v2", now.Add(time.Second))
	if !VerifySecretAuditChain([]SecretAuditRecord{
		{ID: 1, OrgID: "default", SecretName: "erp_db", Action: "SET", Actor: "alice", Consumer: "oms", Detail: "v1", PrevHash: "", EntryHash: h1, HashAlg: ontocrypto.HashAlgSHA256, RecordedAt: now},
		{ID: 2, OrgID: "default", SecretName: "erp_db", Action: "ROTATE", Actor: "alice", Consumer: "oms", Detail: "v2", PrevHash: h1, EntryHash: h2, HashAlg: ontocrypto.HashAlgSM3, RecordedAt: now.Add(time.Second)},
	}) {
		t.Fatal("VerifySecretAuditChain failed on valid mixed SHA256 -> SM3 chain")
	}

	baseline, err := svc.CryptoProfileBaseline(ctx, "default")
	if err != nil {
		t.Fatalf("CryptoProfileBaseline: %v", err)
	}
	if baseline.Profile != "gm" || baseline.Cipher != "SM4-GCM" || baseline.HashAlg != "SM3" || baseline.JWTSigningAlg != "SM2" {
		t.Fatalf("unexpected GM baseline: %+v", baseline)
	}
	if !baseline.AllChainsValid || !baseline.GMSelfTestPassed {
		t.Fatalf("expected AllChainsValid && GMSelfTestPassed, got %+v", baseline)
	}
	if baseline.TotalByHashAlg["SHA256"] == 0 || baseline.TotalByHashAlg["SM3"] == 0 {
		t.Fatalf("expected both SHA256 and SM3 rows across mixed ledgers, got %+v", baseline.TotalByHashAlg)
	}
}
