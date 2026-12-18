package iam

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func consentFixture(t *testing.T) (svc *Service, base string, query url.Values, session *http.Cookie) {
	t.Helper()
	svc, _, srv, store := newTestIAM(t)
	ctx := context.Background()
	app, err := store.GetApplication(ctx, "ontology-console")
	if err != nil {
		t.Fatal(err)
	}
	app.RequireConsent = true
	if err := store.UpsertApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	return svc, srv.URL, url.Values{
		"client_id": {"ontology-console"}, "response_type": {"code"}, "redirect_uri": {"http://127.0.0.1:5174/auth/callback"},
		"scope": {"openid ontology:read"}, "state": {"s1"}, "code_challenge": {"abc"}, "code_challenge_method": {"S256"},
	}, signIn(t, srv.URL, "finance_zhang")
}

func signIn(t *testing.T, base, username string) *http.Cookie {
	t.Helper()
	got := callAPI(t, "POST", base+"/api/v1/iam/auth/login", "", `{"username":"`+username+`","password":"Ontology@2026"}`)
	for _, c := range got.Cookies {
		if c.Name == ssoCookieName {
			return c
		}
	}
	t.Fatalf("no session cookie: status %d", got.Status)
	return nil
}

// authorize follows one authorization request and returns where it redirects to.
func authorize(t *testing.T, base string, q url.Values, session *http.Cookie) *url.URL {
	t.Helper()
	req, _ := http.NewRequest("GET", base+"/oauth/authorize?"+q.Encode(), nil)
	req.AddCookie(session)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("status %d without redirect", resp.StatusCode)
	}
	return loc
}

func approve(t *testing.T, base string, q url.Values, session *http.Cookie) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"query": q.Encode()})
	got := callAPI(t, "POST", base+"/api/v1/iam/oauth/consent", "", string(body), session)
	ticket, _ := got.Body["consent"].(string)
	if got.Status != http.StatusOK || ticket == "" {
		t.Fatalf("approve: status %d %v", got.Status, got.Body)
	}
	return ticket
}

func with(q url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, v := range q {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

func TestConsentCannotBeClaimedByTheRequestItself(t *testing.T) {
	_, base, q, session := consentFixture(t)
	for _, forged := range []url.Values{
		with(q, "consent_approved", "1"),
		with(q, "consent", "1"),
		with(q, "consent", "bm90LWEtdGlja2V0"),
	} {
		if loc := authorize(t, base, forged, session); loc.Query().Get("code") != "" || loc.Path != "/authorize" {
			t.Errorf("%v reached %s, want the consent page", forged, loc)
		}
	}
}

func TestConsentIssuesACodeForTheApprovedRequestOnly(t *testing.T) {
	_, base, q, session := consentFixture(t)
	ticket := approve(t, base, q, session)
	if loc := authorize(t, base, with(q, "consent", ticket), session); loc.Query().Get("code") == "" || !strings.HasPrefix(loc.String(), "http://127.0.0.1:5174/auth/callback?") {
		t.Fatalf("approved request redirected to %s", loc)
	}
	for name, changed := range map[string]url.Values{
		"wider scope":       with(q, "consent", ticket, "scope", "openid ontology:read ontology:write"),
		"another challenge": with(q, "consent", ticket, "code_challenge", "xyz"),
		"another state":     with(q, "consent", ticket, "state", "s2"),
		"another redirect":  with(q, "consent", ticket, "redirect_uri", "http://127.0.0.1:5174/"),
	} {
		if loc := authorize(t, base, changed, session); loc.Query().Get("code") != "" {
			t.Errorf("%s: the approval was reused and a code was issued", name)
		}
	}
	if loc := authorize(t, base, with(q, "consent", ticket), signIn(t, base, "sales_li")); loc.Query().Get("code") != "" {
		t.Error("the approval of one user issued a code for another")
	}
}

func TestConsentNeedsABrowserSession(t *testing.T) {
	svc, base, q, session := consentFixture(t)
	body, _ := json.Marshal(map[string]string{"query": q.Encode()})
	if got := callAPI(t, "POST", base+"/api/v1/iam/oauth/consent", tokenFor(t, svc, "finance_zhang"), string(body)); got.Status != http.StatusUnauthorized {
		t.Errorf("consent with a bearer token: status %d, want 401", got.Status)
	}
	req, _ := http.NewRequest("POST", base+"/api/v1/iam/oauth/consent", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "text/plain") // what a cross-site form can send without a preflight
	req.AddCookie(session)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("consent from a plain form: status %d, want 415", resp.StatusCode)
	}
}

func TestHostedPagesCannotBeFramed(t *testing.T) {
	_, base, _, _ := consentFixture(t)
	for _, path := range []string{"/login", "/authorize", "/device", "/account"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s can be embedded in another site", path)
		}
	}
}
