package iam

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// fakeIdentityProvider answers the OAuth calls of a federated login with a fixed user profile.
func fakeIdentityProvider(t *testing.T, store Store, id, orgID string, profile map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "upstream"})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(profile) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	if err := store.UpsertIdentityProvider(context.Background(), &IdentityProvider{
		ID: id, OrgID: orgID, Name: id, DisplayName: id, ProviderType: ProviderOIDC, Enabled: true, JITEnabled: true,
		Config: map[string]any{"authorizeUrl": srv.URL + "/authorize", "tokenUrl": srv.URL + "/token", "userInfoUrl": srv.URL + "/userinfo", "clientId": "onto"},
	}); err != nil {
		t.Fatal(err)
	}
}

// federationState starts a federated login and returns the state the provider is asked to send back.
func federationState(t *testing.T, base, providerID string) string {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(base + "/auth/federation/" + providerID + "/start")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("start: status %d", resp.StatusCode)
	}
	return loc.Query().Get("state")
}

// federatedSignIn runs the browser part of a federated login and returns the callback response.
func federatedSignIn(t *testing.T, base, providerID string, cookies ...*http.Cookie) (*url.URL, []*http.Cookie) {
	t.Helper()
	return federationCallback(t, base, providerID, federationState(t, base, providerID), cookies...)
}

func federationCallback(t *testing.T, base, providerID, state string, cookies ...*http.Cookie) (*url.URL, []*http.Cookie) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/auth/federation/"+providerID+"/callback?code=c&state="+url.QueryEscape(state), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("callback: status %d without redirect", resp.StatusCode)
	}
	return loc, resp.Cookies()
}

func TestFederatedLoginDoesNotTakeOverAnAccountByNameOrEmail(t *testing.T) {
	for name, profile := range map[string]map[string]any{
		"same username": {"sub": "ext-1", "preferred_username": "sys_admin", "email": "someone@else.test"},
		"same email":    {"sub": "ext-2", "preferred_username": "someone", "email": "admin@meijia.local"},
		"email as name": {"sub": "ext-3", "preferred_username": "admin@meijia.local"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, srv, store := newTestIAM(t)
			fakeIdentityProvider(t, store, "idp-corp", "default", profile)
			loc, cookies := federatedSignIn(t, srv.URL, "idp-corp")
			for _, c := range cookies {
				if c.Name == ssoCookieName && c.Value != "" {
					t.Fatal("the external account was signed in to the local administrator account")
				}
			}
			if loc.Path != "/login" || loc.Query().Get("error") != "FEDERATION_LINK_REQUIRED" {
				t.Errorf("redirected to %s, want the login page with FEDERATION_LINK_REQUIRED", loc)
			}
			if _, err := store.FindUserIdentity(context.Background(), "idp-corp", profile["sub"].(string)); !errors.Is(err, ErrNotFound) {
				t.Errorf("a link was stored without proof of ownership")
			}
		})
	}
}

func TestFederatedLoginStillProvisionsAndRecognizesItsOwnAccounts(t *testing.T) {
	_, _, srv, store := newTestIAM(t)
	fakeIdentityProvider(t, store, "idp-corp", "default", map[string]any{"sub": "ext-9", "preferred_username": "newcomer", "email": "newcomer@corp.test"})
	for i := 0; i < 2; i++ { // first sign-in provisions, second uses the link
		loc, cookies := federatedSignIn(t, srv.URL, "idp-corp")
		if loc.Path != "/account" || len(cookies) == 0 {
			t.Fatalf("sign-in %d redirected to %s", i+1, loc)
		}
	}
	if u, err := store.GetUserByUsername(context.Background(), "newcomer"); err != nil || u.OrgID != "default" {
		t.Fatalf("provisioned user = %+v, err %v", u, err)
	}
}

func TestAccountOwnerLinksAnIdentityAfterReenteringThePassword(t *testing.T) {
	_, _, srv, store := newTestIAM(t)
	fakeIdentityProvider(t, store, "idp-corp", "default", map[string]any{"sub": "ext-bob", "preferred_username": "bob"})
	bob := signIn(t, srv.URL, "bob")
	link := srv.URL + "/api/v1/iam/account/identities/idp-corp/link"

	if got := callAPI(t, "POST", link, "", `{"password":"wrong"}`, bob); got.Status != http.StatusForbidden {
		t.Fatalf("wrong password: status %d %v, want 403", got.Status, got.Body)
	}
	start := func() string {
		got := callAPI(t, "POST", link, "", `{"password":"Ontology@2026"}`, bob)
		u, err := url.Parse(got.Body["authorizeUrl"].(string))
		if got.Status != http.StatusOK || err != nil {
			t.Fatalf("start linking: status %d %v", got.Status, got.Body)
		}
		return u.Query().Get("state")
	}

	// Someone else's browser must not complete the link (it would attach their identity to bob).
	if loc, _ := federationCallback(t, srv.URL, "idp-corp", start(), signIn(t, srv.URL, "sales_li")); loc.Query().Get("error") == "" {
		t.Errorf("another session completed the link: %s", loc)
	}
	if loc, _ := federationCallback(t, srv.URL, "idp-corp", start(), bob); loc.Path != "/account" || loc.Query().Get("error") != "" {
		t.Fatalf("linking redirected to %s", loc)
	}
	ui, err := store.FindUserIdentity(context.Background(), "idp-corp", "ext-bob")
	if err != nil || ui.UserID != "usr-bob" {
		t.Fatalf("link = %+v, err %v", ui, err)
	}
	if loc, cookies := federatedSignIn(t, srv.URL, "idp-corp"); loc.Path != "/account" || len(cookies) == 0 {
		t.Errorf("sign-in with the linked identity redirected to %s", loc)
	}
}

func TestAdministratorManagesIdentityLinksOfTheirOrganization(t *testing.T) {
	svc, url, store := orgScopeFixture(t)
	fakeIdentityProvider(t, store, "idp-corp", "default", map[string]any{"sub": "ext-bob", "preferred_username": "bob"})
	fakeIdentityProvider(t, store, "idp-acme", "acme", map[string]any{"sub": "ext-carol", "preferred_username": "carol"})
	path := func(idp string) string { return url + "/api/v1/iam/providers/" + idp + "/identities" }
	admin, acme := tokenFor(t, svc, "sys_admin"), tokenFor(t, svc, "acme_admin")

	for name, got := range map[string]apiReply{
		"member":                      callAPI(t, "POST", path("idp-corp"), tokenFor(t, svc, "bob"), `{"userId":"usr-bob","externalSubject":"ext-bob"}`),
		"other organization":          callAPI(t, "POST", path("idp-corp"), acme, `{"userId":"usr-bob","externalSubject":"ext-bob"}`),
		"account of another provider": callAPI(t, "POST", path("idp-acme"), admin, `{"userId":"usr-bob","externalSubject":"ext-bob"}`),
	} {
		if got.Status != http.StatusForbidden && got.Status != http.StatusConflict {
			t.Errorf("%s: status %d, want a refusal", name, got.Status)
		}
	}
	if got := callAPI(t, "POST", path("idp-corp"), admin, `{"userId":"usr-bob","externalSubject":"ext-bob"}`); got.Status != http.StatusCreated {
		t.Fatalf("link: status %d %v", got.Status, got.Body)
	}
	if got := callAPI(t, "POST", path("idp-corp"), admin, `{"userId":"usr-alice","externalSubject":"ext-bob"}`); got.Status != http.StatusConflict {
		t.Errorf("moving a link to another account: status %d, want 409", got.Status)
	}
	if got := callAPI(t, "GET", path("idp-corp"), admin, ""); len(got.Body["identities"].([]any)) != 1 {
		t.Errorf("identities = %v", got.Body)
	}
	if got := callAPI(t, "DELETE", path("idp-corp")+"?externalSubject=ext-bob", admin, ""); got.Status != http.StatusOK {
		t.Errorf("unlink: status %d %v", got.Status, got.Body)
	}
	if _, err := store.FindUserIdentity(context.Background(), "idp-corp", "ext-bob"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the link survives its removal")
	}
}
