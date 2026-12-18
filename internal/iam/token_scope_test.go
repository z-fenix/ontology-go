package iam

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

// limitedToken issues a token of username through client with exactly these scopes.
func limitedToken(t *testing.T, svc *Service, username, client string, scopes ...string) string {
	t.Helper()
	u, err := svc.Store.GetUserByUsername(t.Context(), username)
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.ResolveIdentity(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := svc.IssueTokens(t.Context(), res, IssueOptions{ClientID: client, Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

func tokenClaims(t *testing.T, svc *Service, token string) (scopes, ontologies []string) {
	t.Helper()
	claims, _, err := svc.VerifyToken(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(auth.Claims(claims).String("scope")), auth.Claims(claims).Strings("allowed_ontologies")
}

func TestExchangedTokensNeverExceedTheSubjectToken(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	exchange := func(subject, scope string) (int, string) {
		form := url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {"ontology-agent-delegator"},
			"client_secret": {"ontology-mcp-secret"}, "subject_token": {subject},
		}
		if scope != "" {
			form.Set("scope", scope)
		}
		resp, err := http.PostForm(srv.URL+"/oauth/token", form)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var tok TokenResponse
		_ = json.NewDecoder(resp.Body).Decode(&tok)
		return resp.StatusCode, tok.AccessToken
	}
	for _, tc := range []struct{ subject, ask, want string }{
		{"openid ontology:read", "ontology:read ontology:write agent:execute", "ontology:read"},
		{"openid ontology:read", "", "ontology:read mcp:read"},
		{"mcp:read", "ontology:read ontology:write", "ontology:read"},
		{"mcp:read mcp:write", "ontology:read ontology:write", "ontology:read ontology:write"},
		{"ontology:read ontology:write", "ontology:read agent:execute", "ontology:read agent:execute"},
		{"openid profile", "ontology:read", ""},
	} {
		status, tok := exchange(limitedToken(t, svc, "sales_li", "ontology-cli", strings.Fields(tc.subject)...), tc.ask)
		if tc.want == "" {
			if status != http.StatusBadRequest {
				t.Errorf("%q asking for %q: %d, want 400", tc.subject, tc.ask, status)
			}
			continue
		}
		if status != http.StatusOK {
			t.Errorf("%q asking for %q: %d", tc.subject, tc.ask, status)
			continue
		}
		got, _ := tokenClaims(t, svc, tok)
		want := strings.Fields(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%q asking for %q got %v, want %v", tc.subject, tc.ask, got, want)
		}
	}

	// A token for one application's ontologies stays limited to them.
	_, tok := exchange(limitedToken(t, svc, "sales_li", "mro-app", "ontology:read"), "ontology:read")
	if _, onts := tokenClaims(t, svc, tok); !slices.Equal(onts, []string{"mro"}) {
		t.Errorf("exchanged token of mro-app covers %v, want [mro]", onts)
	}

	// The agent acts in the ontologies an administrator granted it, however much its user may use.
	grant := func(ontologies ...string) {
		app, err := svc.Store.GetApplication(t.Context(), "ontology-agent-delegator")
		if err != nil {
			t.Fatal(err)
		}
		app.AllowedOntologies = ontologies
		if err := svc.Store.UpsertApplication(t.Context(), app); err != nil {
			t.Fatal(err)
		}
	}
	everything := limitedToken(t, svc, "sales_li", "ontology-cli", "ontology:read")
	grant("supply_chain")
	_, tok = exchange(everything, "ontology:read")
	if _, onts := tokenClaims(t, svc, tok); !slices.Equal(onts, []string{"supply_chain"}) {
		t.Errorf("token of an agent granted supply_chain covers %v", onts)
	}
	if status, _ := exchange(limitedToken(t, svc, "sales_li", "mro-app", "ontology:read"), "ontology:read"); status != http.StatusBadRequest {
		t.Errorf("exchange without a common ontology = %d, want 400", status)
	}
	grant()
	if status, _ := exchange(everything, "ontology:read"); status != http.StatusBadRequest {
		t.Errorf("exchange by an agent without grants = %d, want 400", status)
	}
}

func TestLimitedTokensCannotMintBroaderOnes(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	pat := func(bearer, scopes string) int {
		return callAPI(t, "POST", srv.URL+"/api/v1/iam/account/pats", bearer, `{"name":"ci","scopes":`+scopes+`}`).Status
	}
	reader := limitedToken(t, svc, "sales_li", "ontology-cli", "openid", "ontology:read")
	for scopes, want := range map[string]int{
		`["ontology:read"]`:                  http.StatusCreated,
		`["ontology:read","ontology:write"]`: http.StatusForbidden,
		`[]`:                                 http.StatusForbidden, // the default includes ontology:write
		`["iam:admin"]`:                      http.StatusForbidden,
		`["everything"]`:                     http.StatusForbidden,
	} {
		if got := pat(reader, scopes); got != want {
			t.Errorf("read-only token creating a token with %s: %d, want %d", scopes, got, want)
		}
	}
	if got := pat(limitedToken(t, svc, "sales_li", "mro-app", "ontology:read"), `["ontology:read"]`); got != http.StatusForbidden {
		t.Errorf("a token limited to one ontology created one for all of them: %d", got)
	}

	// Approving a device signs that device in, so it must not get more than the approving token has.
	for scope, want := range map[string]int{"ontology:read": http.StatusOK, "ontology:read ontology:write": http.StatusForbidden} {
		resp, err := http.PostForm(srv.URL+"/oauth/device_authorization", url.Values{"client_id": {"ontology-cli"}, "scope": {scope}})
		if err != nil {
			t.Fatal(err)
		}
		var dev struct {
			UserCode string `json:"user_code"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&dev)
		resp.Body.Close()
		if got := callAPI(t, "POST", srv.URL+"/api/v1/iam/device/decision", reader, `{"userCode":"`+dev.UserCode+`","approve":true}`); got.Status != want {
			t.Errorf("read-only token approving a device for %q: %d, want %d", scope, got.Status, want)
		}
	}
}

func TestAdministrationNeedsTheAdminScope(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	plain := limitedToken(t, svc, "sys_admin", "ontology-cli", "openid", "ontology:read", "ontology:write")
	for _, c := range [][3]string{
		{"GET", "/applications", ""},
		{"GET", "/sessions", ""},
		{"POST", "/users", `{"username":"mallory","password":"Ontology@2026"}`},
		{"GET", "/users?orgId=other", ""},
	} {
		if got := callAPI(t, c[0], srv.URL+"/api/v1/iam"+c[1], plain, c[2]); got.Status != http.StatusForbidden {
			t.Errorf("%s %s with an administrator's token without iam:admin: %d", c[0], c[1], got.Status)
		}
	}
	if got := callAPI(t, "GET", srv.URL+"/api/v1/iam/applications", limitedToken(t, svc, "sys_admin", "ontology-cli", "iam:admin"), ""); got.Status != http.StatusOK {
		t.Errorf("with iam:admin: %d", got.Status)
	}

	// Signing in to the console, with a password or its cookie, keeps full administration.
	login := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/login", "", `{"username":"sys_admin","password":"Ontology@2026"}`)
	tokens, _ := login.Body["tokens"].(map[string]any)
	access, _ := tokens["access_token"].(string)
	if got := callAPI(t, "GET", srv.URL+"/api/v1/iam/applications", access, ""); got.Status != http.StatusOK {
		t.Errorf("console sign-in: %d", got.Status)
	}
	if got := callAPI(t, "GET", srv.URL+"/api/v1/iam/applications", "", "", login.Cookies...); got.Status != http.StatusOK {
		t.Errorf("browser session: %d", got.Status)
	}
	// Other applications do not get the scope.
	if scopes, onts := tokenClaims(t, svc, limitedToken(t, svc, "sys_admin", "mro-app")); slices.Contains(scopes, "iam:admin") || !slices.Equal(onts, []string{"mro"}) {
		t.Errorf("mro-app sign-in got %v for %v", scopes, onts)
	}
}

func TestPlatformClientsReachEveryOntology(t *testing.T) {
	svc, _, _, _ := newTestIAM(t)
	for _, client := range []string{"ontology-console", "ontology-cli"} {
		if _, onts := tokenClaims(t, svc, limitedToken(t, svc, "sys_admin", client, "ontology:read")); len(onts) != 0 {
			t.Errorf("%s is limited to the example ontologies %v", client, onts)
		}
	}
}
