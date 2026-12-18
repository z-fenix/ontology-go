package iam

import (
	"context"
	"net/http"
	"testing"
)

// orgScopeFixture adds organization "acme" with a member, an administrator and a group next to the
// seeded platform organization.
func orgScopeFixture(t *testing.T) (svc *Service, url string, store *MemStore) {
	t.Helper()
	svc, _, srv, store := newTestIAM(t)
	svc.DemoEnabled = false
	ctx := context.Background()
	addOrgUser(t, store, "acme", "carol")
	admin := addOrgUser(t, store, "acme", "acme_admin")
	if err := store.UpsertGroup(ctx, &Group{ID: "grp-acme-admin", OrgID: "acme", Name: "sys_admin", DisplayName: "Admins", Path: "/sys_admin"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGroups(ctx, admin.ID, []string{"grp-acme-admin"}); err != nil {
		t.Fatal(err)
	}
	return svc, srv.URL, store
}

func usernames(reply apiReply) map[string]map[string]any {
	out := map[string]map[string]any{}
	list, _ := reply.Body["users"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		name, _ := m["username"].(string)
		out[name] = m
	}
	return out
}

func TestUserDirectoryIsLimitedToTheCallersOrganization(t *testing.T) {
	svc, url, _ := orgScopeFixture(t)

	got := usernames(callAPI(t, "GET", url+"/api/v1/iam/users", tokenFor(t, svc, "bob"), ""))
	if got["alice"] == nil || got["carol"] != nil {
		t.Errorf("a member of the default organization sees %v", got)
	}
	for _, field := range []string{"lastLoginAt", "failedLoginCount", "lockedUntil", "mfaEnabled", "phone", "clearance", "effectiveClearance", "markings", "attributes"} {
		if _, ok := got["alice"][field]; ok {
			t.Errorf("the directory shows %q of other accounts to a member", field)
		}
	}
	if reply := callAPI(t, "GET", url+"/api/v1/iam/users?orgId=acme", tokenFor(t, svc, "bob"), ""); reply.Status != http.StatusForbidden {
		t.Errorf("listing another organization: status %d, want 403", reply.Status)
	}

	got = usernames(callAPI(t, "GET", url+"/api/v1/iam/users", tokenFor(t, svc, "acme_admin"), ""))
	if got["carol"] == nil || got["alice"] != nil {
		t.Errorf("an administrator of acme sees %v", got)
	}
	got = usernames(callAPI(t, "GET", url+"/api/v1/iam/users", tokenFor(t, svc, "sys_admin"), ""))
	if got["carol"] == nil || got["alice"] == nil {
		t.Errorf("a platform administrator sees %v", got)
	}
}

func TestAdministratorsCannotTouchAccountsOfOtherOrganizations(t *testing.T) {
	svc, url, store := orgScopeFixture(t)
	ctx := context.Background()
	token := tokenFor(t, svc, "acme_admin")
	before, _ := store.GetUser(ctx, "usr-sys-admin")

	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/users/usr-sys-admin/reset-password", `{"newPassword":"Taken-Over-1"}`},
		{"POST", "/users/usr-sys-admin/unlock", `{}`},
		{"PUT", "/users/usr-sys-admin", `{"password":"Taken-Over-1","status":"DISABLED"}`},
		{"DELETE", "/users/usr-bob", ``},
		{"POST", "/users", `{"username":"planted","orgId":"default","groupIds":["grp-sys-admin"]}`},
		{"PUT", "/users/usr-carol", `{"groupIds":["grp-sys-admin"]}`},
		{"PUT", "/groups/grp-sys-admin", `{"name":"sys_admin","displayName":"changed"}`},
		{"DELETE", "/groups/grp-finance", ``},
		{"POST", "/roles", `{"name":"planted","orgId":"default"}`},
		{"POST", "/roles/role-platform-admin/assignments", `{"subjectType":"user","subjectId":"usr-carol"}`},
		{"DELETE", "/roles/role-platform-admin/assignments", `{"subjectType":"group","subjectId":"grp-sys-admin"}`},
		{"POST", "/grants", `{"subjectType":"user","subjectId":"usr-carol","objectType":"organization","objectId":"default","relation":"admin"}`},
		{"DELETE", "/grants/grt-org-admin", ``},
		{"PUT", "/organizations/default", `{"name":"default","demoLoginEnabled":true}`},
		{"POST", "/organizations", `{"name":"another"}`},
		{"DELETE", "/organizations/another", ``},
		{"PUT", "/applications/ontology-console", `{"redirectUris":["https://evil.test/cb"]}`},
		{"DELETE", "/applications/ontology-console", ``},
		{"PUT", "/markings/COMPARTMENT:FINANCE", `{"category":"COMPARTMENT","name":"FINANCE"}`},
		{"DELETE", "/markings/COMPARTMENT:FINANCE", ``},
		{"POST", "/markings/COMPARTMENT:FINANCE/assignments", `{"subjectType":"user","subjectId":"usr-carol"}`},
		{"DELETE", "/markings/COMPARTMENT:FINANCE/assignments?subjectType=group&subjectId=grp-finance", ``},
		{"GET", "/markings?orgId=default", ``},
		{"GET", "/audit-logs?orgId=default", ``},
		{"POST", "/providers", `{"name":"planted","orgId":"default","providerType":"OIDC"}`},
		{"POST", "/scim/sync", `{"orgId":"default","users":[{"username":"sys_admin","status":"DISABLED"}]}`},
		{"POST", "/keys/rotate", `{}`},
		{"POST", "/fga/tuples", `{"tuples":[{"user":"user:carol","relation":"admin","object":"organization:default"}]}`},
		{"DELETE", "/fga/tuples", `{"tuples":[{"user":"user:alice","relation":"member","object":"group:sys_admin"}]}`},
		{"GET", "/fga/tuples", ``},
		{"GET", "/sessions?userId=usr-sys-admin", ``},
		{"GET", "/pats?userId=usr-sys-admin", ``},
		{"GET", "/groups?orgId=default", ``},
		{"GET", "/roles?orgId=default", ``},
		{"GET", "/applications?orgId=default", ``},
		{"GET", "/providers?orgId=default", ``},
		{"GET", "/grants?orgId=default", ``},
		{"GET", "/roles/role-platform-admin/assignments", ``},
		{"POST", "/impersonate", `{"username":"sys_admin"}`},
	} {
		got := callAPI(t, tc.method, url+"/api/v1/iam"+tc.path, token, tc.body)
		if got.Status != http.StatusForbidden && got.Status != http.StatusNotFound {
			t.Errorf("%s %s by an administrator of another organization: status %d, want 403 or 404", tc.method, tc.path, got.Status)
		}
	}

	after, err := store.GetUser(ctx, "usr-sys-admin")
	if err != nil || after.PasswordHash != before.PasswordHash || after.Status != before.Status {
		t.Errorf("the platform administrator's account was changed")
	}
	if _, err := store.GetUser(ctx, "usr-bob"); err != nil {
		t.Errorf("an account of another organization was deleted")
	}
	res, _ := svc.ResolveIdentity(ctx, "usr-carol")
	if len(res.Roles) != 0 || len(res.EffectiveGroups) != 0 {
		t.Errorf("carol gained roles %v and groups %v", res.Roles, res.EffectiveGroups)
	}
}

func TestAdministratorsStillManageTheirOwnOrganization(t *testing.T) {
	svc, url, store := orgScopeFixture(t)
	ctx := context.Background()
	token := tokenFor(t, svc, "acme_admin")
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/users/usr-carol/reset-password", `{"newPassword":"Brand-New-1"}`},
		{"POST", "/users", `{"id":"usr-dave","username":"dave"}`},
		{"POST", "/groups", `{"id":"grp-acme-ops","name":"ops"}`},
		{"PUT", "/users/usr-dave", `{"groupIds":["grp-acme-ops"]}`},
		{"GET", "/sessions?userId=usr-carol", ``},
	} {
		if got := callAPI(t, tc.method, url+"/api/v1/iam"+tc.path, token, tc.body); got.Status != http.StatusOK {
			t.Errorf("%s %s: status %d %v", tc.method, tc.path, got.Status, got.Body)
		}
	}
	if u, err := store.GetUser(ctx, "usr-dave"); err != nil || u.OrgID != "acme" {
		t.Errorf("a new account without orgId landed in %+v, want the administrator's organization", u)
	}

	// Platform administrators keep administering every organization.
	if got := callAPI(t, "POST", url+"/api/v1/iam/users/usr-carol/reset-password", tokenFor(t, svc, "sys_admin"), `{"newPassword":"Brand-New-2"}`); got.Status != http.StatusOK {
		t.Errorf("platform administrator: status %d", got.Status)
	}
}

func TestPasswordResetFollowsPolicyAndEndsSessions(t *testing.T) {
	svc, url, store := orgScopeFixture(t)
	ctx := context.Background()
	if err := store.CreateSession(ctx, &Session{ID: "ses-old", UserID: "usr-carol", OrgID: "acme"}); err != nil {
		t.Fatal(err)
	}
	token := tokenFor(t, svc, "sys_admin")
	if got := callAPI(t, "POST", url+"/api/v1/iam/users/usr-carol/reset-password", token, `{"newPassword":"x"}`); got.Status != http.StatusBadRequest {
		t.Errorf("weak password: status %d, want 400", got.Status)
	}
	if got := callAPI(t, "POST", url+"/api/v1/iam/users/usr-carol/reset-password", token, `{"newPassword":"Brand-New-1"}`); got.Status != http.StatusOK {
		t.Fatalf("status %d", got.Status)
	}
	if s, err := store.GetSession(ctx, "ses-old"); err != nil || s.RevokedAt == nil {
		t.Errorf("sessions opened with the old password survive an administrator reset")
	}
}
