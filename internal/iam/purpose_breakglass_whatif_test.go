package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

func TestPurposeBreakGlassAndFourDimWhatIf(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	box, err := NewSecretBox([]byte("unit-test-master-secret-key-32b!"))
	if err != nil {
		t.Fatalf("NewSecretBox: %v", err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	svc.ServiceToken = "svc-secret"
	svc.DemoEnabled = true
	if err := svc.SeedDefaults(ctx, "DemoPass123!"); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}

	// Wire a compiled ontology with RestrictedView, maskingPolicy, Cipher, and PBAC requirePurpose.
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 7,
		CipherChannels: map[string]*spec.CipherChannel{
			"pii_vault": {APIName: "pii_vault"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"PatientCase": {
				APIName:         "PatientCase",
				PrimaryKey:      "id",
				TitleProperty:   "name",
				RequirePurpose:  true,
				AllowedPurposes: []string{"SAFETY_AUDIT", "CLINICAL_CARE"},
				PropertyOrder:   []string{"id", "name", "contactPhone", "ssnCipher", "clinicalNotes"},
				Properties: map[string]*spec.Property{
					"id":   {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"name": {APIName: "name", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"contactPhone": {
						APIName:     "contactPhone",
						Type:        spec.TypeRef{Base: spec.TString},
						Sensitivity: spec.SensInternal,
						MaskingPolicy: &spec.PropertyMaskingPolicy{
							MaskMode:    spec.MaskModeLast4,
							BypassRoles: []string{"privacy_officer"},
							Rules:       []spec.RestrictedViewRule{{Expr: "actor.department == 'Clinical'"}},
						},
					},
					"ssnCipher": {
						APIName:     "ssnCipher",
						Type:        spec.TypeRef{Base: spec.TString},
						Sensitivity: spec.SensInternal,
						Cipher:      &spec.PropertyCipherConfig{Channel: "pii_vault"},
					},
					"clinicalNotes": {
						APIName:         "clinicalNotes",
						Type:            spec.TypeRef{Base: spec.TString},
						Sensitivity:     spec.SensInternal,
						RequirePurpose:  true,
						AllowedPurposes: []string{"CLINICAL_CARE"},
					},
				},
			},
		},
	}
	svc.OntologyLoader = func(_ context.Context, _, _ string) (*spec.CompiledOntology, error) {
		return ont, nil
	}

	h := NewHandler(svc)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// Issue tokens for alice (admin), bob (non-admin), and sys_admin (second admin).
	aliceRes, _ := svc.ResolveIdentity(ctx, "usr-alice")
	aliceTok, err := svc.IssueTokens(ctx, aliceRes, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatalf("issue alice token: %v", err)
	}
	bobRes, _ := svc.ResolveIdentity(ctx, "usr-bob")
	bobTok, err := svc.IssueTokens(ctx, bobRes, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatalf("issue bob token: %v", err)
	}
	admin2Res, _ := svc.ResolveIdentity(ctx, "usr-sys-admin")
	admin2Tok, err := svc.IssueTokens(ctx, admin2Res, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatalf("issue sys_admin token: %v", err)
	}

	doJSON := func(method, path, token string, body any) (*http.Response, map[string]any) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Create CLINICAL_CARE purpose and grant SAFETY_AUDIT to bob with future expiry.
	resp, _ := doJSON("POST", "/api/v1/iam/purposes", aliceTok.AccessToken, map[string]any{
		"code":              "CLINICAL_CARE",
		"displayName":       "Clinical Care",
		"allowedOntologies": []string{"mro"},
		"status":            "ACTIVE",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upsert CLINICAL_CARE expected 200, got %d", resp.StatusCode)
	}
	exp := time.Now().UTC().Add(2 * time.Hour)
	resp, grantBody := doJSON("POST", "/api/v1/iam/purpose-grants", aliceTok.AccessToken, map[string]any{
		"purposeCode": "SAFETY_AUDIT",
		"subjectType": "user",
		"subjectId":   "bob",
		"expiresAt":   exp.Format(time.RFC3339),
		"approvalRef": "CHG-2026-001",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("grant SAFETY_AUDIT to bob expected 201, got %d: %v", resp.StatusCode, grantBody)
	}

	// Verify GET /api/v1/iam/purposes/my returns SAFETY_AUDIT for bob.
	resp, myBody := doJSON("GET", "/api/v1/iam/purposes/my", bobTok.AccessToken, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("purposes/my expected 200, got %d", resp.StatusCode)
	}
	codesRaw, _ := myBody["codes"].([]any)
	if len(codesRaw) != 1 || codesRaw[0] != "SAFETY_AUDIT" {
		t.Fatalf("expected bob codes=[SAFETY_AUDIT], got %v", codesRaw)
	}

	// 2. Break-Glass safety gates: non-designated responder (bob) is rejected with 403 EMERGENCY_RESPONDER_REQUIRED.
	resp, errBody := doJSON("POST", "/api/v1/iam/emergency-access/activate", bobTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1001",
		"justification":   "Emergency fleet grounding outage requiring immediate access",
		"mfaCode":         "123456",
		"durationMinutes": 30,
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusForbidden || errBody["errorCode"] != "EMERGENCY_RESPONDER_REQUIRED" {
		t.Fatalf("expected 403 EMERGENCY_RESPONDER_REQUIRED for non-responder bob, got %d %v", resp.StatusCode, errBody)
	}

	// Designate alice as emergency_responder, verify MFA enrollment gate (403 MFA_ENROLLMENT_REQUIRED).
	if err := store.AddRoleAssignment(ctx, RoleAssignment{RoleID: "role-emergency-responder", SubjectType: "user", SubjectID: "usr-alice"}); err != nil {
		t.Fatalf("assign emergency_responder: %v", err)
	}
	resp, errBody = doJSON("POST", "/api/v1/iam/emergency-access/activate", aliceTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1001",
		"justification":   "Emergency fleet grounding outage requiring immediate access",
		"mfaCode":         "123456",
		"durationMinutes": 30,
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusForbidden || errBody["errorCode"] != "MFA_ENROLLMENT_REQUIRED" {
		t.Fatalf("expected 403 MFA_ENROLLMENT_REQUIRED when MFA not enrolled, got %d %v", resp.StatusCode, errBody)
	}

	// Enroll MFA TOTP for alice.
	enroll, err := svc.startMFAEnrollment(ctx, "usr-alice")
	if err != nil {
		t.Fatalf("startMFAEnrollment: %v", err)
	}
	validCode, err := totp.GenerateCode(enroll.Secret, time.Now().UTC())
	if err != nil {
		t.Fatalf("totp.GenerateCode: %v", err)
	}
	if _, err := svc.confirmMFAEnrollment(ctx, "usr-alice", validCode, "127.0.0.1", "test"); err != nil {
		t.Fatalf("confirmMFAEnrollment: %v", err)
	}

	// Reject Cipher bypass attempt (403 CIPHER_BYPASS_FORBIDDEN).
	resp, errBody = doJSON("POST", "/api/v1/iam/emergency-access/activate", aliceTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1001",
		"justification":   "Emergency fleet grounding outage requiring immediate access",
		"mfaCode":         validCode,
		"durationMinutes": 30,
		"cipherLicenses":  []string{"pii_vault:DECRYPT"},
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusForbidden || errBody["errorCode"] != "CIPHER_BYPASS_FORBIDDEN" {
		t.Fatalf("expected 403 CIPHER_BYPASS_FORBIDDEN, got %d %v", resp.StatusCode, errBody)
	}

	// Reject duration > 120 minutes (422 INVALID_EMERGENCY_DURATION).
	resp, errBody = doJSON("POST", "/api/v1/iam/emergency-access/activate", aliceTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1001",
		"justification":   "Emergency fleet grounding outage requiring immediate access",
		"mfaCode":         validCode,
		"durationMinutes": 180,
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || errBody["errorCode"] != "INVALID_EMERGENCY_DURATION" {
		t.Fatalf("expected 422 INVALID_EMERGENCY_DURATION, got %d %v", resp.StatusCode, errBody)
	}

	// Reject bad TOTP code (401 INVALID_MFA_CODE).
	resp, errBody = doJSON("POST", "/api/v1/iam/emergency-access/activate", aliceTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1001",
		"justification":   "Emergency fleet grounding outage requiring immediate access",
		"mfaCode":         "000000",
		"durationMinutes": 30,
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusUnauthorized || errBody["errorCode"] != "INVALID_MFA_CODE" {
		t.Fatalf("expected 401 INVALID_MFA_CODE, got %d %v", resp.StatusCode, errBody)
	}

	// Activate valid Break-Glass session (30 minutes).
	resp, actBody := doJSON("POST", "/api/v1/iam/emergency-access/activate", aliceTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1001",
		"justification":   "Emergency fleet grounding outage requiring immediate access",
		"mfaCode":         validCode,
		"durationMinutes": 30,
		"grantedMarkings": []string{"COMPARTMENT:SECURITY_OPS"},
		"grantedRoles":    []string{"privacy_officer"},
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Break-Glass activation, got %d %v", resp.StatusCode, actBody)
	}
	sessMap := actBody["session"].(map[string]any)
	sessID := sessMap["id"].(string)

	// Overlapping activation while active is forbidden (409 EMERGENCY_SESSION_ALREADY_ACTIVE).
	resp, errBody = doJSON("POST", "/api/v1/iam/emergency-access/activate", aliceTok.AccessToken, map[string]any{
		"incidentTicket":  "INC-2026-1002",
		"justification":   "Attempt to extend active Break-Glass beyond hard cap",
		"mfaCode":         validCode,
		"durationMinutes": 30,
		"grantedPurposes": []string{"CLINICAL_CARE"},
	})
	if resp.StatusCode != http.StatusConflict || errBody["errorCode"] != "EMERGENCY_SESSION_ALREADY_ACTIVE" {
		t.Fatalf("expected 409 EMERGENCY_SESSION_ALREADY_ACTIVE, got %d %v", resp.StatusCode, errBody)
	}

	// Verify RuntimePolicy snapshot propagates PBAC purpose grants AND active Break-Glass session!
	pol, err := svc.RuntimePolicy(ctx)
	if err != nil {
		t.Fatalf("RuntimePolicy: %v", err)
	}
	if _, ok := pol.PurposeCatalog["default:CLINICAL_CARE"]; !ok {
		t.Fatalf("expected CLINICAL_CARE in RuntimePolicy.PurposeCatalog, got %+v", pol.PurposeCatalog)
	}
	if !slices.Contains(pol.UserPurposes["default:bob"], "SAFETY_AUDIT") {
		t.Fatalf("expected bob SAFETY_AUDIT in RuntimePolicy.UserPurposes, got %+v", pol.UserPurposes)
	}
	emgRT, ok := pol.EmergencySessions["default:alice"]
	if !ok || emgRT.SessionID != sessID || !slices.Contains(emgRT.GrantedPurposes, "CLINICAL_CARE") {
		t.Fatalf("expected active Break-Glass in RuntimePolicy.EmergencySessions, got %+v", pol.EmergencySessions)
	}

	// Verify auth.RuntimePolicy live sync verifies requested purpose and overlays active Break-Glass session.
	rp := auth.NewRuntimePolicy(ctx, srv.URL, "svc-secret", "")
	if err := rp.Refresh(ctx); err != nil {
		t.Fatalf("auth.RuntimePolicy.Refresh: %v", err)
	}
	verified, _ := rp.VerifyRequestedPurposes("default", "alice", []string{"sys_admin"}, []string{"CLINICAL_CARE"})
	if !slices.Equal(verified, []string{"CLINICAL_CARE"}) {
		t.Fatalf("expected live RuntimePolicy to verify Break-Glass CLINICAL_CARE for alice, got %v", verified)
	}
	if emgLive, ok := rp.ActiveEmergency("default", "alice"); !ok || emgLive.SessionID != sessID {
		t.Fatalf("expected auth.RuntimePolicy.ActiveEmergency=%s, got ok=%v %+v", sessID, ok, emgLive)
	}

	// Kill-switch revoke active Break-Glass session, then test post-incident review separation of duties!
	resp, _ = doJSON("POST", "/api/v1/iam/emergency-access/"+sessID+"/revoke", admin2Tok.AccessToken, map[string]any{
		"reason": "Incident mitigated early; revoking elevated Break-Glass access",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke expected 200, got %d", resp.StatusCode)
	}
	// Self-review by responder alice MUST be rejected with 403 SELF_REVIEW_FORBIDDEN!
	resp, errBody = doJSON("POST", "/api/v1/iam/emergency-access/"+sessID+"/review", aliceTok.AccessToken, map[string]any{
		"reviewNote": "Self-approving my own emergency session should fail",
	})
	if resp.StatusCode != http.StatusForbidden || errBody["errorCode"] != "SELF_REVIEW_FORBIDDEN" {
		t.Fatalf("expected 403 SELF_REVIEW_FORBIDDEN on responder self-review, got %d %v", resp.StatusCode, errBody)
	}
	// Second security admin (sys_admin) completes mandatory post-incident review!
	resp, revBody := doJSON("POST", "/api/v1/iam/emergency-access/"+sessID+"/review", admin2Tok.AccessToken, map[string]any{
		"reviewNote": "Verified all Break-Glass read/action logs against INC-2026-1001; closed cleanly.",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second-admin review expected 200, got %d %v", resp.StatusCode, revBody)
	}
	if revBody["session"].(map[string]any)["status"] != EmergencyStatusReviewed {
		t.Fatalf("expected REVIEWED status, got %v", revBody["session"])
	}

	// 3. 4D IAM Access What-If Simulator: simulate adding privacy_officer role, CLINICAL_CARE purpose,
	//    and pii_vault:DECRYPT Cipher license for bob — strictly zero side effects!
	simRes, err := svc.SimulateAccessImpact(ctx, "default", AccessSimulateRequest{
		UserID:            "bob",
		Ontology:          "mro",
		AddRoles:          []string{"privacy_officer"},
		AddPurposes:       []string{"CLINICAL_CARE"},
		AddCipherLicenses: []string{"pii_vault:" + secrets.CipherPermDecrypt},
	})
	if err != nil {
		t.Fatalf("SimulateAccessImpact: %v", err)
	}
	if simRes.SideEffects != "NONE" {
		t.Fatalf("expected sideEffects=NONE, got %q", simRes.SideEffects)
	}
	if !slices.Contains(simRes.GainedCipherDecryptProperties, "PatientCase.ssnCipher") {
		t.Fatalf("expected PatientCase.ssnCipher in GainedCipherDecryptProperties, got %v", simRes.GainedCipherDecryptProperties)
	}
	if len(simRes.ObjectTypeFourDimDeltas) != 1 {
		t.Fatalf("expected 1 4D delta, got %+v", simRes.ObjectTypeFourDimDeltas)
	}
	d4 := simRes.ObjectTypeFourDimDeltas[0]
	if !slices.Contains(d4.UnlockedMaskingProperties, "contactPhone") {
		t.Errorf("expected contactPhone unlocked via privacy_officer bypassRole, got %v", d4.UnlockedMaskingProperties)
	}
	if !slices.Contains(d4.UnlockedPurposeProperties, "clinicalNotes") {
		t.Errorf("expected clinicalNotes unlocked via CLINICAL_CARE purpose, got %v", d4.UnlockedPurposeProperties)
	}
	if !slices.Contains(d4.AfterCipherDecryptProperties, "ssnCipher") || len(d4.BeforeCipherDecryptProperties) != 0 {
		t.Errorf("expected ssnCipher gained in AfterCipherDecryptProperties, got before=%v after=%v", d4.BeforeCipherDecryptProperties, d4.AfterCipherDecryptProperties)
	}
}
