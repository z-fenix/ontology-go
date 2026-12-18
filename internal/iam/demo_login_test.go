package iam

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type apiReply struct {
	Status  int
	Body    map[string]any
	Cookies []*http.Cookie
}

// callAPI sends a JSON request, optionally authenticated by a bearer token and cookies.
func callAPI(t *testing.T, method, url, bearer, body string, cookies ...*http.Cookie) apiReply {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return doAPI(t, req)
}

func doAPI(t *testing.T, req *http.Request) apiReply {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := apiReply{Status: resp.StatusCode, Cookies: resp.Cookies()}
	_ = json.Unmarshal(raw, &out.Body)
	return out
}

// tokenFor issues an access token for username without going through a login endpoint.
func tokenFor(t *testing.T, svc *Service, username string) string {
	t.Helper()
	ctx := context.Background()
	u, err := svc.Store.GetUserByUsername(ctx, username)
	if err != nil {
		t.Fatalf("user %s: %v", username, err)
	}
	res, err := svc.ResolveIdentity(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := svc.IssueTokens(ctx, res, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

func setOrgDemoLogin(t *testing.T, store Store, enabled bool) {
	t.Helper()
	org, err := store.GetOrganization(context.Background(), "default")
	if err != nil {
		t.Fatal(err)
	}
	org.DemoLoginEnabled = enabled
	if err := store.UpsertOrganization(context.Background(), org); err != nil {
		t.Fatal(err)
	}
}

func TestDemoLoginNeedsBothDeploymentAndOrganizationSwitch(t *testing.T) {
	for _, tc := range []struct {
		name            string
		deployment, org bool
		allowed         bool
	}{
		{"both on", true, true, true},
		{"deployment off", false, true, false},
		{"organization off", true, false, false},
		{"both off", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, srv, store := newTestIAM(t)
			svc.DemoEnabled = tc.deployment
			setOrgDemoLogin(t, store, tc.org)

			login := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/demo-login", "", `{"username":"sys_admin"}`)
			if got := login.Status == http.StatusOK; got != tc.allowed {
				t.Errorf("password-free login: status %d, want allowed=%v", login.Status, tc.allowed)
			}
			if !tc.allowed && len(login.Cookies) > 0 {
				t.Errorf("a refused login must not set a session cookie: %v", login.Cookies)
			}

			swap := callAPI(t, "POST", srv.URL+"/api/v1/iam/impersonate", tokenFor(t, svc, "bob"), `{"username":"sys_admin"}`)
			if got := swap.Status == http.StatusOK; got != tc.allowed {
				t.Errorf("identity switch by a non-admin: status %d, want allowed=%v", swap.Status, tc.allowed)
			}

			cfg := callAPI(t, "GET", srv.URL+"/api/v1/iam/public/config", "", "")
			if cfg.Body["demoLoginEnabled"] != tc.allowed {
				t.Errorf("demoLoginEnabled = %v, want %v", cfg.Body["demoLoginEnabled"], tc.allowed)
			}
			if users, _ := cfg.Body["demoUsers"].([]any); (len(users) > 0) != tc.allowed {
				t.Errorf("public config lists %d accounts, want listed=%v", len(users), tc.allowed)
			}
		})
	}
}

func TestDemoLoginRefusesAccountsOfOtherOrganizations(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	svc.DemoEnabled = true
	addOrgUser(t, store, "acme", "carol")

	if got := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/demo-login", "", `{"username":"carol"}`); got.Status != http.StatusForbidden {
		t.Errorf("demo login into an organization without demo login: status %d, want 403", got.Status)
	}
	if got := callAPI(t, "POST", srv.URL+"/api/v1/iam/impersonate", tokenFor(t, svc, "bob"), `{"username":"carol"}`); got.Status == http.StatusOK {
		t.Errorf("a demo user switched into another organization")
	}
}

// addOrgUser creates an organization without demo login and one active user in it.
func addOrgUser(t *testing.T, store Store, orgID, username string) *User {
	t.Helper()
	ctx := context.Background()
	if _, err := store.GetOrganization(ctx, orgID); err != nil {
		if err := store.UpsertOrganization(ctx, &Organization{ID: orgID, Name: orgID, DisplayName: orgID, Status: "ACTIVE",
			PasswordPolicy: DefaultPasswordPolicy(), AccessTokenTTLS: 900, RefreshTokenTTLS: 3600}); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := HashPassword("Original-Pass1")
	if err != nil {
		t.Fatal(err)
	}
	u := &User{ID: "usr-" + username, OrgID: orgID, Username: username, Email: username + "@" + orgID + ".test",
		DisplayName: username, Kind: "USER", Status: UserStatusActive, PasswordHash: hash}
	if err := store.UpsertUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSeededOrganizationFollowsTheDeploymentDemoSwitch(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		svc := newEmptyIAM(t)
		svc.DemoEnabled = enabled
		if err := svc.SeedDefaults(context.Background(), "Ontology@2026"); err != nil {
			t.Fatal(err)
		}
		org, err := svc.Store.GetOrganization(context.Background(), "default")
		if err != nil {
			t.Fatal(err)
		}
		if org.DemoLoginEnabled != enabled {
			t.Errorf("seeded demoLoginEnabled = %v with the deployment switch at %v", org.DemoLoginEnabled, enabled)
		}
	}
}

func TestSeedingDemoAccountsNeedsAnExplicitPassword(t *testing.T) {
	svc := newEmptyIAM(t)
	if err := svc.SeedDefaults(context.Background(), ""); err == nil {
		t.Fatal("demo accounts were created with a built-in password")
	}
	if users, _ := svc.Store.ListUsers(context.Background(), ""); len(users) != 0 {
		t.Fatalf("%d accounts were created", len(users))
	}
}

func newEmptyIAM(t *testing.T) *Service {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := NewSecretBox(key)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(context.Background(), NewMemStore(), box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}
