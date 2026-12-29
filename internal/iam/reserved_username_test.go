package iam

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// reservedStoreContract holds for every Store: nobody gets the ID of an automation or application as a username.
func reservedStoreContract(t *testing.T, store Store, orgID string) {
	t.Helper()
	ctx := context.Background()
	for _, name := range []string{"client:billing-" + orgID, "automate:nightly_" + orgID, " client:billing-" + orgID} {
		if err := store.UpsertUser(ctx, &User{ID: "new-" + orgID, OrgID: orgID, Username: name}); !errors.Is(err, ErrUsernameReserved) {
			t.Errorf("new account %q: %v, want ErrUsernameReserved", name, err)
		}
	}
	u := &User{ID: "clerk-" + orgID, OrgID: orgID, Username: "client-" + orgID}
	if err := store.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	u.Username = "client:billing-" + orgID
	if err := store.UpsertUser(ctx, u); !errors.Is(err, ErrUsernameReserved) {
		t.Errorf("renamed account: %v, want ErrUsernameReserved", err)
	}
	if cur, err := store.GetUser(ctx, u.ID); err != nil || cur.Username != "client-"+orgID {
		t.Errorf("account after the refused renaming = %+v, %v", cur, err)
	}
}

func TestReservedUsernamesAreRefused(t *testing.T) {
	reservedStoreContract(t, NewMemStore(), "default")

	svc, store, h, admin := setupSCIMTestServer(t)
	expect := func(what, method, path, token string, body any, status int, code string) {
		t.Helper()
		if w := doSCIMReq(t, h, method, path, token, body); w.Code != status || !strings.Contains(w.Body.String(), code) {
			t.Errorf("%s: %d %s, want %d %s", what, w.Code, w.Body, status, code)
		}
	}
	for _, name := range []string{"client:billing", "automate:nightly"} {
		expect("administrator creates "+name, http.MethodPost, "/api/v1/iam/users", admin, map[string]any{"username": name, "kind": "SERVICE"}, 400, "USERNAME_RESERVED")
		expect("directory sync with "+name, http.MethodPost, "/api/v1/iam/scim/sync", admin, map[string]any{"users": []map[string]any{{"username": name}}}, 200, `"usersUpserted":0,"fgaTuples":0,"refused":[{"kind":"user","name":"`+name+`"`)
		expect("new organization with administrator "+name, http.MethodPost, "/api/v1/iam/organizations/onboard", admin,
			map[string]any{"id": "gamma", "name": "gamma", "adminUsername": name, "adminPassword": "Ontology@2026"}, 400, "USERNAME_RESERVED")
	}
	if _, err := store.GetOrganization(t.Context(), "gamma"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the organization was created without its administrator: %v", err)
	}

	fakeIdentityProvider(t, store, "corp", "default", map[string]any{"sub": "x-1", "preferred_username": "client:billing"})
	idp, err := store.GetIdentityProvider(t.Context(), "corp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.resolveFederatedUser(t.Context(), idp, "x-1", map[string]any{"preferred_username": "client:billing"}, "", ""); !errors.Is(err, ErrUsernameReserved) {
		t.Errorf("federated sign-in as client:billing: %v, want ErrUsernameReserved", err)
	}
}

// Accounts from before the names were refused can still be disabled.
func TestAccountWithReservedUsernameCanBeDisabled(t *testing.T) {
	_, store, h, admin := setupSCIMTestServer(t)
	store.users["old"] = User{ID: "old", OrgID: "default", Username: "client:billing", Kind: "SERVICE", Status: UserStatusActive}
	if w := doSCIMReq(t, h, http.MethodPut, "/api/v1/iam/users/old", admin, map[string]any{"status": UserStatusDisabled}); w.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if u, err := store.GetUser(t.Context(), "old"); err != nil || u.Status != UserStatusDisabled {
		t.Errorf("account = %+v, %v", u, err)
	}
}

func TestSCIMRefusesReservedUsernames(t *testing.T) {
	svc, store, h, _ := setupSCIMTestServer(t)
	_, secret, err := svc.CreateSCIMToken(t.Context(), "default", "directory", "", "admin", 30, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertUser(t.Context(), &User{ID: "u-1", OrgID: "default", Username: "clerk", Status: UserStatusActive}); err != nil {
		t.Fatal(err)
	}
	const schema = "urn:ietf:params:scim:schemas:core:2.0:User"
	for _, c := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPost, "/scim/v2/Users", map[string]any{"schemas": []string{schema}, "userName": "client:billing"}},
		{http.MethodPut, "/scim/v2/Users/u-1", map[string]any{"schemas": []string{schema}, "userName": "client:billing"}},
		{http.MethodPatch, "/scim/v2/Users/u-1", map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"},
			"Operations": []map[string]any{{"op": "replace", "path": "userName", "value": "client:billing"}}}},
	} {
		if w := doSCIMReq(t, h, c.method, c.path, secret, c.body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "reserved") {
			t.Errorf("%s %s: %d %s, want 400", c.method, c.path, w.Code, w.Body)
		}
	}
	if u, err := store.GetUser(t.Context(), "u-1"); err != nil || u.Username != "clerk" {
		t.Errorf("account = %+v, %v", u, err)
	}
}
