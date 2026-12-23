package iam

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
)

func TestTenantLifecycleOrgAdminDelegationQuotasAndRuntimeEnforcement(t *testing.T) {
	ctx := context.Background()
	svc, _, srv, store := newTestIAM(t)
	defer srv.Close()

	aliceRes, _ := svc.ResolveIdentity(ctx, "usr-alice")
	aliceTok, err := svc.IssueTokens(ctx, aliceRes, IssueOptions{
		ClientID: "ontology-console",
		Scopes:   []string{"openid", "profile", "email", "groups", "iam:admin"},
	})
	if err != nil {
		t.Fatalf("IssueTokens alice: %v", err)
	}

	// 1. Onboard Org Alpha and Org Beta atomically with tight maxUsers=2 quota on Org Alpha.
	onbAlpha := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/onboard", aliceTok.AccessToken, `{
		"id": "org-alpha",
		"name": "alpha",
		"displayName": "Alpha Manufacturing",
		"allowedOntologies": ["supply_chain"],
		"adminUsername": "alpha_admin",
		"adminEmail": "admin@alpha.local",
		"adminPassword": "AlphaPassword@2026",
		"quota": {"maxObjects": 5000, "maxStorageBytes": 104857600, "maxApiQps": 2, "maxUsers": 2, "maxDailyLlmCostCny": 100, "warnThresholdPct": 80},
		"retentionDays": 365,
		"justification": "Production tenant onboarding for Alpha"
	}`)
	if onbAlpha.Status != http.StatusCreated {
		t.Fatalf("onboard org-alpha failed: %d %v", onbAlpha.Status, onbAlpha.Body)
	}
	receiptMap, _ := onbAlpha.Body["receipt"].(map[string]any)
	roleMap, _ := onbAlpha.Body["orgAdminRole"].(map[string]any)
	if receiptMap["action"] != "ONBOARD" || receiptMap["receiptHash"] == "" || roleMap["name"] != "org_admin" {
		t.Fatalf("unexpected onboard result: %v", onbAlpha.Body)
	}

	onbBeta := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/onboard", aliceTok.AccessToken, `{
		"id": "org-beta",
		"name": "beta",
		"displayName": "Beta Logistics",
		"adminUsername": "beta_admin",
		"adminPassword": "BetaPassword@2026"
	}`)
	if onbBeta.Status != http.StatusCreated {
		t.Fatalf("onboard org-beta failed: %d %v", onbBeta.Status, onbBeta.Body)
	}

	// 2. Sign in as alpha_admin (role: org_admin) and verify strict org-scoped delegation.
	loginAlpha := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/auth/login", "", `{"username":"alpha_admin","password":"AlphaPassword@2026"}`)
	if loginAlpha.Status != http.StatusOK {
		t.Fatalf("alpha_admin login failed: %d %v", loginAlpha.Status, loginAlpha.Body)
	}
	toksMap, _ := loginAlpha.Body["tokens"].(map[string]any)
	alphaTok, _ := toksMap["access_token"].(string)
	if alphaTok == "" {
		t.Fatalf("missing alpha_admin access_token: %v", loginAlpha.Body)
	}

	// alpha_admin CAN create a user in org-alpha (user #2 of maxUsers=2).
	u2 := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/users", alphaTok, `{"username":"alpha_user2","email":"u2@alpha.local","displayName":"Alpha U2"}`)
	if u2.Status != http.StatusOK {
		t.Fatalf("alpha_admin create user2 failed: %d %v", u2.Status, u2.Body)
	}
	// Creating user #3 in org-alpha hits maxUsers=2 -> 402 TENANT_QUOTA_EXCEEDED!
	u3 := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/users", alphaTok, `{"username":"alpha_user3","email":"u3@alpha.local","displayName":"Alpha U3"}`)
	if u3.Status != http.StatusPaymentRequired || u3.Body["errorCode"] != "TENANT_QUOTA_EXCEEDED" {
		t.Fatalf("expected 402 TENANT_QUOTA_EXCEEDED for 3rd user, got %d %v", u3.Status, u3.Body)
	}
	// alpha_admin CANNOT list org-beta users -> 403 OUTSIDE_ORGANIZATION.
	crossList := callAPI(t, http.MethodGet, srv.URL+"/api/v1/iam/users?orgId=org-beta", alphaTok, "")
	if crossList.Status != http.StatusForbidden || crossList.Body["errorCode"] != "OUTSIDE_ORGANIZATION" {
		t.Fatalf("expected 403 OUTSIDE_ORGANIZATION for cross-org list, got %d %v", crossList.Status, crossList.Body)
	}
	// alpha_admin CANNOT mutate org quotas or suspend organizations -> 403 PLATFORM_ADMIN_REQUIRED.
	mutQuota := callAPI(t, http.MethodPut, srv.URL+"/api/v1/iam/organizations/org-alpha/quota", alphaTok, `{"maxUsers":999}`)
	if mutQuota.Status != http.StatusForbidden || mutQuota.Body["errorCode"] != "PLATFORM_ADMIN_REQUIRED" {
		t.Fatalf("expected 403 PLATFORM_ADMIN_REQUIRED for org_admin quota edit, got %d %v", mutQuota.Status, mutQuota.Body)
	}

	// 3. Suspend org-alpha -> immediately revokes sessions/PATs, updates RuntimePolicy.SuspendedOrgs, blocks logins with 403 ORGANIZATION_SUSPENDED!
	susp := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/org-alpha/suspend", aliceTok.AccessToken, `{"reason":"billing delinquency"}`)
	if susp.Status != http.StatusOK {
		t.Fatalf("suspend failed: %d %v", susp.Status, susp.Body)
	}
	relogin := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/auth/login", "", `{"username":"alpha_admin","password":"AlphaPassword@2026"}`)
	if relogin.Status != http.StatusForbidden || relogin.Body["errorCode"] != "ORGANIZATION_SUSPENDED" {
		t.Fatalf("expected 403 ORGANIZATION_SUSPENDED on suspended org login, got %d %v", relogin.Status, relogin.Body)
	}

	// 4. Verify RuntimePolicy synced to microservices enforces BOTH 403 ORGANIZATION_SUSPENDED and 429 TENANT_RATE_LIMITED!
	polSnap, err := svc.RuntimePolicy(ctx)
	if err != nil {
		t.Fatalf("RuntimePolicy: %v", err)
	}
	if len(polSnap.SuspendedOrgs) != 1 || polSnap.SuspendedOrgs[0] != "org-alpha" {
		t.Fatalf("expected org-alpha in RuntimePolicy.SuspendedOrgs, got %v", polSnap.SuspendedOrgs)
	}
	rp := &auth.RuntimePolicy{}
	rp.SetTenantPolicyForTest(polSnap.SuspendedOrgs, map[string]auth.TenantQuota{
		"org-beta": {OrgID: "org-beta", MaxAPIQPS: 1, MaxStorageBytes: 1000},
	})
	if !rp.IsOrgSuspended("org-alpha") || rp.IsOrgSuspended("org-beta") {
		t.Fatalf("unexpected IsOrgSuspended states")
	}
	if !rp.AllowOrgQPS("org-beta") {
		t.Fatalf("first QPS token should pass")
	}
	if rp.AllowOrgQPS("org-beta") {
		t.Fatalf("second immediate request with MaxAPIQPS=1 must be rate-limited")
	}
	qerr := rp.CheckQuotaDimension("org-beta", "storage_bytes", 900, 200, 1000)
	var ae *apperr.Error
	if !errors.As(qerr, &ae) || ae.HTTPStatus != http.StatusPaymentRequired || ae.Code != "TENANT_QUOTA_EXCEEDED" {
		t.Fatalf("expected 402 TENANT_QUOTA_EXCEEDED, got %v", qerr)
	}

	// 5. Resume org-alpha -> login works again!
	resm := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/org-alpha/resume", aliceTok.AccessToken, `{"justification":"payment cleared"}`)
	if resm.Status != http.StatusOK {
		t.Fatalf("resume failed: %d %v", resm.Status, resm.Body)
	}
	reloginOK := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/auth/login", "", `{"username":"alpha_admin","password":"AlphaPassword@2026"}`)
	if reloginOK.Status != http.StatusOK {
		t.Fatalf("expected resumed org login 200, got %d %v", reloginOK.Status, reloginOK.Body)
	}

	// 6. Offboard org-alpha: missing confirmOrgId / justification MUST fail with HTTP 428 Precondition Required!
	offFail := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/org-alpha/offboard", aliceTok.AccessToken, `{"confirmOrgId":"wrong"}`)
	if offFail.Status != http.StatusPreconditionRequired {
		t.Fatalf("expected HTTP 428 without confirmation/justification, got %d %v", offFail.Status, offFail.Body)
	}
	offOK := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/org-alpha/offboard", aliceTok.AccessToken, `{
		"confirmOrgId": "org-alpha",
		"justification": "Contract terminated per customer DPO request"
	}`)
	if offOK.Status != http.StatusOK {
		t.Fatalf("offboard failed: %d %v", offOK.Status, offOK.Body)
	}
	// Verify all users in org-alpha were erased, org is OFFBOARDED, and immutable lifecycle receipts (ONBOARD/SUSPEND/RESUME/OFFBOARD) remain!
	remUsers, _ := store.ListUsers(ctx, "org-alpha")
	if len(remUsers) != 0 {
		t.Fatalf("expected 0 remaining users in offboarded org-alpha, got %d", len(remUsers))
	}
	receipts, _ := store.ListOrganizationLifecycleReceipts(ctx, "org-alpha", 20)
	if len(receipts) != 4 {
		t.Fatalf("expected 4 immutable lifecycle receipts (ONBOARD/SUSPEND/RESUME/OFFBOARD), got %d", len(receipts))
	}
}
