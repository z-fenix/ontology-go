package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func setupSecurityGovTestServer(t *testing.T) (*Service, http.Handler, string, string) {
	t.Helper()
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
	// Create a second independent administrator for Four-Eyes dual approval testing.
	secAdmin := &User{
		ID:          "usr-secadmin",
		OrgID:       "default",
		Username:    "secadmin",
		Email:       "secadmin@example.com",
		DisplayName: "Security Approver",
		Kind:        "USER",
		Status:      UserStatusActive,
		Clearance:   ClearanceRestricted,
	}
	if err := store.UpsertUser(ctx, secAdmin); err != nil {
		t.Fatalf("upsert secadmin: %v", err)
	}
	if err := store.AddRoleAssignment(ctx, RoleAssignment{
		RoleID:      "role-platform-admin",
		SubjectType: "user",
		SubjectID:   secAdmin.ID,
	}); err != nil {
		t.Fatalf("assign platform_admin to secadmin: %v", err)
	}

	aliceRes, err := svc.ResolveIdentity(ctx, "usr-alice")
	if err != nil {
		t.Fatalf("resolve alice: %v", err)
	}
	secRes, err := svc.ResolveIdentity(ctx, secAdmin.ID)
	if err != nil {
		t.Fatalf("resolve secadmin: %v", err)
	}
	aliceTok, err := svc.IssueTokens(ctx, aliceRes, IssueOptions{
		ClientID: "ontology-console",
		Scopes:   []string{"openid", "iam:admin", "ontology:read", "ontology:write"},
	})
	if err != nil {
		t.Fatalf("issue alice token: %v", err)
	}
	secTok, err := svc.IssueTokens(ctx, secRes, IssueOptions{
		ClientID: "ontology-console",
		Scopes:   []string{"openid", "iam:admin", "ontology:read", "ontology:write"},
	})
	if err != nil {
		t.Fatalf("issue secadmin token: %v", err)
	}
	return svc, NewHandler(svc).Routes(), aliceTok.AccessToken, secTok.AccessToken
}

func doIAMReq(h http.Handler, method, path, token, justification string, body any) *httptest.ResponseRecorder {
	var rdr *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if justification != "" {
		req.Header.Set(HeaderJustification, justification)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSecurityFourEyesGovernanceAndSelfApprovalBlocked(t *testing.T) {
	svc, h, aliceTok, secTok := setupSecurityGovTestServer(t)

	// 1. Default policy starts with dual approval disabled.
	rec := doIAMReq(h, http.MethodGet, "/api/v1/iam/security/governance/policy", aliceTok, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET policy: want 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Enable Four-Eyes security governance + export thresholds.
	rec = doIAMReq(h, http.MethodPut, "/api/v1/iam/security/governance/policy", aliceTok, "", map[string]any{
		"requireDualApprovalForSecurity": true,
		"exportMaxRows":                  10000,
		"exportApprovalThresholdRows":    500,
		"exportRequire428OnSensitive":    true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT policy enable: want 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Disabling Four-Eyes WITHOUT justification must return 428 SECURITY_JUSTIFICATION_REQUIRED.
	rec = doIAMReq(h, http.MethodPut, "/api/v1/iam/security/governance/policy", aliceTok, "", map[string]any{
		"requireDualApprovalForSecurity": false,
	})
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("disabling Four-Eyes without justification: want 428, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Marking creation intercepted: missing justification -> 428; with justification -> 202 PENDING_APPROVAL.
	markingBody := map[string]any{
		"category":    "COMPARTMENT",
		"name":        "AVIONICS_SECRET",
		"displayName": "Avionics Secret Compartment",
	}
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/markings", aliceTok, "", markingBody)
	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("marking without justification: want 428, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/markings", aliceTok, "Create new avionics compartment for program 2026", markingBody)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("marking with justification under Four-Eyes: want 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var queued struct {
		Status          string                `json:"status"`
		ChangeRequestID string                `json:"changeRequestId"`
		ChangeRequest   SecurityChangeRequest `json:"changeRequest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil {
		t.Fatalf("decode 202 response: %v", err)
	}
	if queued.Status != "PENDING_APPROVAL" || queued.ChangeRequestID == "" {
		t.Fatalf("unexpected 202 payload: %+v", queued)
	}
	// Confirm marking is NOT yet persisted before second-admin approval.
	if _, err := svc.Store.GetMarking(context.Background(), "COMPARTMENT:AVIONICS_SECRET"); err == nil {
		t.Fatalf("marking should NOT exist before Four-Eyes approval")
	}

	// 5. Alice attempting self-approval MUST be blocked with 403 SELF_APPROVAL_FORBIDDEN.
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/security/change-requests/"+queued.ChangeRequestID+"/decide", aliceTok, "", map[string]any{
		"approve": true,
		"note":    "trying self-approval",
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "SELF_APPROVAL_FORBIDDEN") {
		t.Fatalf("self-approval: want 403 SELF_APPROVAL_FORBIDDEN, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Second admin (secadmin) approves -> 200 EXECUTED, and marking now exists!
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/security/change-requests/"+queued.ChangeRequestID+"/decide", secTok, "", map[string]any{
		"approve": true,
		"note":    "Reviewed and approved per CAB-402",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("secadmin approve marking: want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if mk, err := svc.Store.GetMarking(context.Background(), "COMPARTMENT:AVIONICS_SECRET"); err != nil || mk.DisplayName != "Avionics Secret Compartment" {
		t.Fatalf("expected marking to exist after Four-Eyes approval, got mk=%+v err=%v", mk, err)
	}

	// 7. SCIM token creation intercepted -> secadmin approves -> executionResult returns newly minted secret.
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/scim/tokens", aliceTok, "Provision Okta SCIM sync connector token", map[string]any{
		"name":        "okta-prod-sync",
		"description": "Okta directory sync",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("SCIM create under Four-Eyes: want 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var scimQueued struct {
		ChangeRequestID string `json:"changeRequestId"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &scimQueued)
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/security/change-requests/"+scimQueued.ChangeRequestID+"/decide", secTok, "", map[string]any{
		"approve": true,
		"note":    "Approved Okta SCIM token",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("secadmin approve SCIM token: want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var scimExec struct {
		ChangeRequest   SecurityChangeRequest `json:"changeRequest"`
		ExecutionResult map[string]any        `json:"executionResult"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &scimExec)
	secretVal, _ := scimExec.ExecutionResult["secret"].(string)
	if scimExec.ChangeRequest.Status != SecStatusExecuted || !strings.HasPrefix(secretVal, "onto_scim_") {
		t.Fatalf("expected executed SCIM token with onto_scim_ secret, got %+v", scimExec)
	}

	// 8. Audit retention update intercepted -> secadmin rejects -> policy stays unchanged!
	rec = doIAMReq(h, http.MethodPut, "/api/v1/iam/compliance/retention", aliceTok, "Extend audit retention to 365 days for ISO audit", map[string]any{
		"retentionDays": 365,
		"readAuditMode": "all_sync",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retention update under Four-Eyes: want 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var retQueued struct {
		ChangeRequestID string `json:"changeRequestId"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &retQueued)
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/security/change-requests/"+retQueued.ChangeRequestID+"/decide", secTok, "", map[string]any{
		"approve": false,
		"note":    "Wait for storage capacity review",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("secadmin reject retention: want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	retPol, _ := svc.Compliance.GetRetentionPolicy(context.Background(), "default")
	if retPol.RetentionDays == 365 {
		t.Fatalf("rejected retention update should NOT have been applied")
	}

	// 9. Role assignment intercepted -> requester cancels via /cancel -> status CANCELLED.
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/roles/role-business-approver/assignments", aliceTok, "Temporary approver handoff for Bob during shift", map[string]any{
		"subjectType": "user",
		"subjectId":   "usr-bob",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("role assignment under Four-Eyes: want 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var roleQueued struct {
		ChangeRequestID string `json:"changeRequestId"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &roleQueued)
	rec = doIAMReq(h, http.MethodPost, "/api/v1/iam/security/change-requests/"+roleQueued.ChangeRequestID+"/cancel", aliceTok, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel role change request: want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var cancelled struct {
		ChangeRequest SecurityChangeRequest `json:"changeRequest"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &cancelled)
	if cancelled.ChangeRequest.Status != SecStatusCancelled {
		t.Fatalf("expected CANCELLED status, got %s", cancelled.ChangeRequest.Status)
	}
}

func TestAccessWhatIfSimulatorZeroSideEffects(t *testing.T) {
	svc, h, aliceTok, _ := setupSecurityGovTestServer(t)

	// Configure a deterministic compiled ontology with Markings, Sensitivity, Restricted Views, Workshop Apps, and Actions.
	testOnt := &spec.CompiledOntology{
		APIName:     "defense_ops",
		DisplayName: "Defense Operations",
		Version:     3,
		ObjectTypes: map[string]*spec.ObjectType{
			"PublicAsset": {
				APIName:       "PublicAsset",
				DisplayName:   "Public Asset",
				PropertyOrder: []string{"id", "unitCost", "margin"},
				Properties: map[string]*spec.Property{
					"id":       {APIName: "id", Sensitivity: spec.SensPublic, Type: spec.TypeRef{Base: spec.TString}},
					"unitCost": {APIName: "unitCost", Sensitivity: spec.SensConfidential, Type: spec.TypeRef{Base: spec.TDouble}},
					"margin":   {APIName: "margin", Sensitivity: spec.SensInternal, Markings: []string{"COMPARTMENT:FINANCE"}, Type: spec.TypeRef{Base: spec.TDouble}},
				},
			},
			"ClassifiedJet": {
				APIName:       "ClassifiedJet",
				DisplayName:   "Classified Jet",
				Markings:      []string{"COMPARTMENT:DEFENSE"},
				PropertyOrder: []string{"tailNumber", "missionNotes"},
				Properties: map[string]*spec.Property{
					"tailNumber":   {APIName: "tailNumber", Sensitivity: spec.SensInternal, Type: spec.TypeRef{Base: spec.TString}},
					"missionNotes": {APIName: "missionNotes", Sensitivity: spec.SensRestricted, Type: spec.TypeRef{Base: spec.TString}},
				},
				RestrictedView: &spec.RestrictedViewPolicy{
					BypassRoles: []string{"defense_ops"},
					Rules: []spec.RestrictedViewRule{
						{Expr: "row.tailNumber == actor.department"},
					},
				},
			},
		},
		WorkshopApps: map[string]*spec.WorkshopApp{
			"opsPortal": {
				APIName:     "opsPortal",
				DisplayName: "Ops Portal",
				Access: &spec.WorkshopAccessPolicy{
					AllowedGroups: []string{"defense_ops"},
				},
				Pages: []spec.WorkshopPage{
					{ID: "overview", Title: "Overview"},
					{
						ID:    "financeTab",
						Title: "Finance",
						Access: &spec.WorkshopAccessPolicy{
							RequiredMarkings: []string{"COMPARTMENT:FINANCE"},
						},
					},
				},
			},
		},
		ActionTypes: map[string]*spec.ActionType{
			"approveTransfer": {
				APIName:     "approveTransfer",
				DisplayName: "Approve Transfer",
				Parameters: map[string]*spec.ActionParam{
					"jet": {
						APIName: "jet",
						Type:    spec.ParamType{Kind: spec.KindObjectRef, ObjectType: "ClassifiedJet"},
					},
				},
				Permission: &spec.ActionPermission{Relation: "can_edit", On: "{{jet}}"},
			},
		},
	}
	svc.OntologyLoader = func(_ context.Context, _, ontology string) (*spec.CompiledOntology, error) {
		if ontology == "defense_ops" {
			return testOnt, nil
		}
		return nil, ErrNotFound
	}

	// Capture Bob's real identity BEFORE simulation.
	bobBefore, err := svc.ResolveIdentity(context.Background(), "usr-bob")
	if err != nil {
		t.Fatalf("resolve bob before: %v", err)
	}

	rec := doIAMReq(h, http.MethodPost, "/api/v1/iam/access/simulate", aliceTok, "", map[string]any{
		"userId":      "usr-bob",
		"ontology":    "defense_ops",
		"addGroups":   []string{"defense_ops"},
		"addRoles":    []string{"sys_admin"},
		"addMarkings": []string{"COMPARTMENT:DEFENSE", "COMPARTMENT:FINANCE"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /access/simulate: want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var sim AccessSimulateResult
	if err := json.Unmarshal(rec.Body.Bytes(), &sim); err != nil {
		t.Fatalf("decode sim result: %v", err)
	}
	if sim.SideEffects != "NONE" || sim.Ontology != "defense_ops" || sim.OntologyVersion != 3 {
		t.Fatalf("unexpected simulation metadata: %+v", sim)
	}
	if !slices.Contains(sim.GainedObjectTypes, "ClassifiedJet") {
		t.Fatalf("expected ClassifiedJet in gainedObjectTypes, got %v", sim.GainedObjectTypes)
	}
	if !slices.Contains(sim.UnlockedProperties, "PublicAsset.margin") || !slices.Contains(sim.UnlockedProperties, "ClassifiedJet.missionNotes") {
		t.Fatalf("expected unlocked properties PublicAsset.margin & ClassifiedJet.missionNotes, got %v", sim.UnlockedProperties)
	}
	if !slices.Contains(sim.GainedWorkshopApps, "opsPortal") || !slices.Contains(sim.GainedWorkshopPages, "opsPortal/financeTab") {
		t.Fatalf("expected opsPortal & opsPortal/financeTab gained, got apps=%v pages=%v", sim.GainedWorkshopApps, sim.GainedWorkshopPages)
	}
	if !slices.Contains(sim.GainedActions, "approveTransfer") {
		t.Fatalf("expected approveTransfer in gainedActions, got %v", sim.GainedActions)
	}
	foundRV := false
	for _, d := range sim.RestrictedViewDeltas {
		if d.ObjectType == "ClassifiedJet" && !d.BeforeAccessible && d.AfterAccessible && d.AfterBypassed {
			foundRV = true
		}
	}
	if !foundRV {
		t.Fatalf("expected ClassifiedJet RestrictedViewDelta with afterBypassed=true, got %+v", sim.RestrictedViewDeltas)
	}

	// Verify ZERO side effects: Bob's stored identity is bit-for-bit identical!
	bobAfter, err := svc.ResolveIdentity(context.Background(), "usr-bob")
	if err != nil {
		t.Fatalf("resolve bob after: %v", err)
	}
	if !reflect.DeepEqual(bobBefore.EffectiveGroups, bobAfter.EffectiveGroups) ||
		!reflect.DeepEqual(bobBefore.Roles, bobAfter.Roles) ||
		!reflect.DeepEqual(bobBefore.EffectiveMarkings, bobAfter.EffectiveMarkings) ||
		bobBefore.EffectiveClearance != bobAfter.EffectiveClearance {
		t.Fatalf("What-If simulation mutated real user identity! before=%+v after=%+v", bobBefore, bobAfter)
	}
}
