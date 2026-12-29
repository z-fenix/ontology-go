package iam

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// authenticate authenticates a request for organization org ("" for none) like every service does.
func authenticate(t *testing.T, a auth.Authenticator, token, org string) (auth.Principal, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if org != "" {
		req.Header.Set(tenant.OrgHeader, org)
	}
	return a.Authenticate(req)
}

func serviceAuthenticator(t *testing.T, svc *Service, url string) *auth.BearerAuthenticator {
	t.Helper()
	svc.ServiceToken = "service-token"
	verifier, err := auth.NewOIDCVerifier(t.Context(), url, []string{"ontology-api"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	return &auth.BearerAuthenticator{Verifier: verifier, Mapping: auth.Mapping{RequireOrgClaim: true}, Policy: auth.NewRuntimePolicy(t.Context(), url, svc.ServiceToken, "")}
}

// Administrators name the groups and roles of their organization as they like, also like those of the platform's
// administrators. Services must not let their members into other organizations for it.
func TestOnlyAdministratorsOfThePlatformSwitchOrganizations(t *testing.T) {
	svc, url, _ := orgScopeFixture(t) // acme_admin is in a group sys_admin of acme
	acme := tokenFor(t, svc, "acme_admin")
	for _, r := range []struct{ path, body string }{
		{"/roles", `{"id":"role-acme-lead","name":"platform_admin"}`},
		{"/roles/role-acme-lead/assignments", `{"subjectType":"user","subjectId":"usr-carol"}`},
	} {
		if reply := callAPI(t, "POST", url+"/api/v1/iam"+r.path, acme, r.body); reply.Status != http.StatusOK {
			t.Fatalf("POST %s: HTTP %d %v", r.path, reply.Status, reply.Body)
		}
	}
	reply := callAPI(t, "POST", url+"/api/v1/iam/account/pats", tokenFor(t, svc, "carol"), `{"name":"ci","scopes":["ontology:read"]}`)
	pat, _ := reply.Body["token"].(string)
	if pat == "" {
		t.Fatalf("no personal access token: HTTP %d %v", reply.Status, reply.Body)
	}

	services := serviceAuthenticator(t, svc, url)
	for name, token := range map[string]string{
		"member of a group sys_admin":              acme,
		"holder of a role platform_admin":          tokenFor(t, svc, "carol"),
		"personal access token of the role holder": pat,
	} {
		p, err := authenticate(t, services, token, "default")
		if err == nil {
			t.Errorf("%s of acme works in %s as %s", name, p.OrgID, p.ID)
		} else if e := apperr.As(err); e.HTTPStatus != http.StatusForbidden || e.Code != "CROSS_TENANT_FORBIDDEN" {
			t.Errorf("%s of acme: %v, want 403 CROSS_TENANT_FORBIDDEN", name, err)
		}
		if p, err := authenticate(t, services, token, "acme"); err != nil || p.OrgID != "acme" {
			t.Errorf("%s of acme in its own organization: %s, %v", name, p.OrgID, err)
		}
	}
	if p, err := authenticate(t, services, tokenFor(t, svc, "sys_admin"), "acme"); err != nil || p.OrgID != "acme" {
		t.Errorf("an administrator of the platform in acme: %q, %v", p.OrgID, err)
	}
	if _, err := authenticate(t, services, tokenFor(t, svc, "bob"), "acme"); err == nil {
		t.Error("a member of the platform organization works in acme")
	}
}

// The clearance of a group decides which properties its members see.
func TestEqualGroupNamesShareNoClearance(t *testing.T) {
	svc, url, store := orgScopeFixture(t)
	addOrgUser(t, store, "globex", "gina")
	for _, g := range []Group{
		{ID: "grp-default-night-shift", OrgID: "default", Name: "night_shift", Clearance: ClearanceConfidential},
		{ID: "grp-acme-night-shift", OrgID: "acme", Name: "night_shift", Clearance: ClearanceRestricted},
		{ID: "grp-globex-night-shift", OrgID: "globex", Name: "night_shift", Clearance: ClearancePublic},
	} {
		if err := store.UpsertGroup(t.Context(), &g); err != nil {
			t.Fatal(err)
		}
	}
	for user, group := range map[string]string{"usr-bob": "grp-default-night-shift", "usr-carol": "grp-acme-night-shift", "usr-gina": "grp-globex-night-shift"} {
		if err := store.SetUserGroups(t.Context(), user, []string{group}); err != nil {
			t.Fatal(err)
		}
	}
	bob, err := store.GetUser(t.Context(), "usr-bob")
	if err != nil {
		t.Fatal(err)
	}
	bob.Clearance = ""
	if err := store.UpsertUser(t.Context(), bob); err != nil {
		t.Fatal(err)
	}

	services := serviceAuthenticator(t, svc, url)
	for user, want := range map[string]string{"bob": ClearanceConfidential, "carol": ClearanceRestricted, "gina": ClearanceInternal} {
		if p, err := authenticate(t, services, tokenFor(t, svc, user), ""); err != nil || p.Clearance != want {
			t.Errorf("clearance of %s = %q, %v, want %s", user, p.Clearance, err, want)
		}
	}
	// A clearance belongs to the person, also while an administrator of the platform works in another organization.
	if p, err := authenticate(t, services, tokenFor(t, svc, "sys_admin"), "globex"); err != nil || p.Clearance != ClearanceRestricted {
		t.Errorf("clearance of a platform administrator in globex = %q, %v, want RESTRICTED", p.Clearance, err)
	}
}
