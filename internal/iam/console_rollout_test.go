package iam

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseConsoleRolloutValidationAndEligibility(t *testing.T) {
	// Empty defaults to off.
	off, err := ParseConsoleRollout("", "")
	if err != nil {
		t.Fatalf("empty scope should default to off, got err: %v", err)
	}
	if off.UseNewLoginPage() {
		t.Fatal("off scope must not use new login page")
	}
	if off.CanUseNewConsole([]string{"platform_admin"}, []string{"sys_admin"}, "default") {
		t.Fatal("off scope must deny everyone")
	}

	// Invalid scope fails startup validation.
	if _, err := ParseConsoleRollout("canary", ""); err == nil {
		t.Fatal("invalid scope should return error")
	}
	// orgs scope without org IDs fails startup validation.
	if _, err := ParseConsoleRollout("orgs", " , "); err == nil {
		t.Fatal("orgs scope with empty org list should return error")
	}

	// platform_admin allows platform_admin role and sys_admin group, NEVER org_admin.
	pa, err := ParseConsoleRollout("platform_admin", "")
	if err != nil {
		t.Fatalf("platform_admin scope error: %v", err)
	}
	if pa.UseNewLoginPage() {
		t.Fatal("platform_admin scope must keep legacy login page")
	}
	if !pa.CanUseNewConsole([]string{"platform_admin"}, nil, "acme") {
		t.Fatal("platform_admin role should be allowed")
	}
	if !pa.CanUseNewConsole(nil, []string{"sys_admin"}, "acme") {
		t.Fatal("sys_admin group should be allowed")
	}
	if pa.CanUseNewConsole([]string{"org_admin"}, []string{"org_admin"}, "acme") {
		t.Fatal("org_admin must NOT be treated as platform_admin")
	}

	// orgs scope allows platform admins + listed orgs only.
	orgs, err := ParseConsoleRollout("orgs", "org-alpha, org-beta")
	if err != nil {
		t.Fatalf("orgs scope error: %v", err)
	}
	if orgs.UseNewLoginPage() {
		t.Fatal("orgs scope must keep legacy login page")
	}
	if !orgs.CanUseNewConsole(nil, nil, "org-alpha") {
		t.Fatal("listed org member should be allowed")
	}
	if orgs.CanUseNewConsole(nil, nil, "org-gamma") {
		t.Fatal("unlisted org member should be denied")
	}
	if !orgs.CanUseNewConsole([]string{"platform_admin"}, nil, "org-gamma") {
		t.Fatal("platform_admin should be allowed in orgs scope")
	}

	// all scope allows everyone and switches pre-login page.
	all, err := ParseConsoleRollout("all", "")
	if err != nil {
		t.Fatalf("all scope error: %v", err)
	}
	if !all.UseNewLoginPage() {
		t.Fatal("all scope must enable new login page")
	}
	if !all.CanUseNewConsole(nil, nil, "any-org") {
		t.Fatal("all scope must allow any signed-in user")
	}
}

func TestPublicConfigAndMeDoNotLeakRolloutScopeOrOrgList(t *testing.T) {
	svc, h, _, _ := newTestIAM(t)
	rollout, err := ParseConsoleRollout("orgs", "secret-pilot-org")
	if err != nil {
		t.Fatalf("parse rollout: %v", err)
	}
	h.Rollout = rollout
	routes := h.Routes()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/iam/public/config", nil)
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("public config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var pub map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pub); err != nil {
		t.Fatalf("decode public config: %v", err)
	}
	if got, ok := pub["useNewLoginPage"].(bool); !ok || got {
		t.Fatalf("expected useNewLoginPage=false in orgs scope, got %#v", pub["useNewLoginPage"])
	}
	if _, leaked := pub["rolloutScope"]; leaked {
		t.Fatal("public config must not expose rolloutScope")
	}
	if _, leaked := pub["rolloutOrgs"]; leaked {
		t.Fatal("public config must not expose rolloutOrgs")
	}

	// Authenticate as seeded platform admin (alice) and verify /api/v1/iam/me returns canUseNewConsole=true with no-store.
	aliceRes, err := svc.ResolveIdentity(context.Background(), "usr-alice")
	if err != nil {
		t.Fatalf("resolve alice: %v", err)
	}
	aliceTok, err := svc.IssueTokens(context.Background(), aliceRes, IssueOptions{
		ClientID: "ontology-console",
		Scopes:   []string{"openid", "iam:admin", "ontology:read", "ontology:write"},
	})
	if err != nil {
		t.Fatalf("issue alice token: %v", err)
	}
	meRec := httptest.NewRecorder()
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/iam/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+aliceTok.AccessToken)
	routes.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/iam/me status=%d body=%s", meRec.Code, meRec.Body.String())
	}
	if cc := meRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", cc)
	}
	var me map[string]any
	if err := json.Unmarshal(meRec.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode /me: %v", err)
	}
	if got, ok := me["canUseNewConsole"].(bool); !ok || !got {
		t.Fatalf("expected canUseNewConsole=true for alice, got %#v", me["canUseNewConsole"])
	}
	if _, leaked := me["rolloutScope"]; leaked {
		t.Fatal("/api/v1/iam/me must not expose rolloutScope")
	}
	if _, leaked := me["rolloutOrgs"]; leaked {
		t.Fatal("/api/v1/iam/me must not expose rolloutOrgs")
	}
}
