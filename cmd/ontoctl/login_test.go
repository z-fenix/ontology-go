package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeIdP is a minimal OIDC provider: discovery, device authorization, authorization code with
// PKCE, and refresh.
type fakeIdP struct {
	srv       *httptest.Server
	mu        sync.Mutex
	challenge string
	redirect  string
	pending   int
	refreshes int
	device    bool
	offers    []string // published scopes
	asked     string   // scopes of the last device authorization
}

func (p *fakeIdP) redirectURI() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.redirect
}

func (p *fakeIdP) refreshCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refreshes
}

func jwt(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func newFakeIdP(t *testing.T, device bool) *fakeIdP {
	t.Helper()
	p := &fakeIdP{device: device, pending: 1}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		d := map[string]any{"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize",
			"token_endpoint": p.srv.URL + "/token", "scopes_supported": p.offers}
		if p.device {
			d["device_authorization_endpoint"] = p.srv.URL + "/device"
		}
		_ = json.NewEncoder(w).Encode(d)
	})
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "ontoctl" {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		p.asked = r.Form.Get("scope")
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"device_code":"dc-1","user_code":"WDJB-MJHT","verification_uri":%q,"expires_in":600,"interval":1}`, p.srv.URL+"/activate")
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.mu.Lock()
		p.challenge, p.redirect = q.Get("code_challenge"), q.Get("redirect_uri")
		p.mu.Unlock()
		if q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=code-1&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		defer p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		tok := func(sub string) {
			fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600,"refresh_token":"rt-1","id_token":%q}`,
				jwt(map[string]any{"sub": sub, "groups": []string{"ops", "admins"}, "aud": "ontology-api"}), jwt(map[string]any{"sub": sub}))
		}
		switch r.Form.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			if p.pending > 0 {
				p.pending--
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"authorization_pending"}`)
				return
			}
			tok("device-user")
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "code-1" || base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge ||
				r.Form.Get("redirect_uri") != p.redirect || r.Form.Get("client_id") != "ontoctl" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			tok("browser-user")
		case "refresh_token":
			if r.Form.Get("refresh_token") != "rt-1" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			p.refreshes++
			fmt.Fprint(w, `{"access_token":"refreshed","token_type":"Bearer","expires_in":3600}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
		}
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ONTOCTL_CONFIG_DIR", dir)
	t.Setenv("ONTO_TOKEN", "")
	t.Setenv("ONTOCTL_PROFILE", "")
	return dir
}

func TestLoginDeviceFlow(t *testing.T) {
	dir := isolate(t)
	idp := newFakeIdP(t, true)
	out, err := run("login", "--issuer", idp.srv.URL, "--client-id", "ontoctl", "--timeout", "20s")
	if err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	if !strings.Contains(out, "WDJB-MJHT") || !strings.Contains(out, "as device-user") {
		t.Errorf("output: %s", out)
	}
	info, err := os.Stat(filepath.Join(dir, "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("credentials mode = %v, want 0600", info.Mode().Perm())
	}
	out, err = run("whoami")
	if err != nil || !strings.Contains(out, "device-user") || !strings.Contains(out, "admins, ops") {
		t.Errorf("whoami: %v\n%s", err, out)
	}
	out, err = run("logout")
	if err != nil || !strings.Contains(out, "logged out") {
		t.Errorf("logout: %v %s", err, out)
	}
	if _, err := run("whoami"); err == nil {
		t.Error("whoami after logout must fail")
	}
}

// The platform's own IAM refuses tokens without ontology scopes; other providers may refuse unknown scopes.
func TestLoginAsksForTheOntologyScopesTheProviderOffers(t *testing.T) {
	for _, tc := range []struct {
		offers []string
		flags  []string
		want   string
	}{
		{nil, nil, "openid profile offline_access"},
		{[]string{"openid", "ontology:read", "ontology:write", "iam:admin"}, nil, "openid profile offline_access ontology:read ontology:write"},
		{[]string{"ontology:read", "ontology:write"}, []string{"--scopes", "openid ontology:read"}, "openid ontology:read"},
	} {
		isolate(t)
		t.Setenv("ONTO_CLI_SCOPES", "")
		idp := newFakeIdP(t, true)
		idp.offers = tc.offers
		if out, err := run(append([]string{"login", "--issuer", idp.srv.URL, "--client-id", "ontoctl", "--timeout", "20s"}, tc.flags...)...); err != nil {
			t.Fatalf("login: %v\n%s", err, out)
		}
		if idp.asked != tc.want {
			t.Errorf("provider offering %v, flags %v: asked for %q, want %q", tc.offers, tc.flags, idp.asked, tc.want)
		}
	}
}

func TestLoginBrowserFlowWithPKCE(t *testing.T) {
	isolate(t)
	idp := newFakeIdP(t, false)
	prev := openBrowser
	t.Cleanup(func() { openBrowser = prev })
	openBrowser = func(u string) error {
		go func() {
			resp, err := http.Get(u) // the fake IdP redirects to the local callback
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	out, err := run("login", "--issuer", idp.srv.URL, "--client-id", "ontoctl", "--profile", "work", "--timeout", "20s")
	if err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	if !strings.Contains(out, "as browser-user") || !strings.Contains(out, `profile "work"`) {
		t.Errorf("output: %s", out)
	}
	if r := idp.redirectURI(); !strings.HasPrefix(r, "http://127.0.0.1:") || !strings.HasSuffix(r, "/callback") {
		t.Errorf("redirect_uri = %q", r)
	}
	if _, err := run("whoami"); err == nil {
		t.Error("the default profile must not be logged in")
	}
	if out, err := run("whoami", "--profile", "work"); err != nil || !strings.Contains(out, "browser-user") {
		t.Errorf("whoami --profile work: %v %s", err, out)
	}
}

func TestBearerTokenRefreshesAndPrefersEnv(t *testing.T) {
	isolate(t)
	idp := newFakeIdP(t, true)
	if err := saveCredentials(&credentialFile{Profiles: map[string]*loginProfile{"default": {
		Issuer: idp.srv.URL, ClientID: "ontoctl", TokenURL: idp.srv.URL + "/token",
		Token: storedToken{AccessToken: "old", RefreshToken: "rt-1", Expiry: time.Now().Add(-time.Hour), IDToken: "id-1"},
	}}}); err != nil {
		t.Fatal(err)
	}
	tok, err := bearerToken(context.Background())
	if err != nil || tok != "refreshed" || idp.refreshCount() != 1 {
		t.Fatalf("token = %q, %v (refreshes %d)", tok, err, idp.refreshCount())
	}
	cf, _ := loadCredentials()
	p := cf.Profiles["default"]
	if p.Token.AccessToken != "refreshed" || p.Token.RefreshToken != "rt-1" || p.Token.IDToken != "id-1" {
		t.Errorf("stored after refresh = %+v", p.Token)
	}
	if tok, _ := bearerToken(context.Background()); tok != "refreshed" || idp.refreshCount() != 1 {
		t.Errorf("a valid token must be reused, refreshes = %d", idp.refreshCount())
	}
	t.Setenv("ONTO_TOKEN", "from-env")
	if tok, _ := bearerToken(context.Background()); tok != "from-env" {
		t.Errorf("ONTO_TOKEN must win, got %q", tok)
	}
}

func TestNotLoggedInSendsNoToken(t *testing.T) {
	isolate(t)
	if _, err := bearerToken(context.Background()); err != errNotLoggedIn {
		t.Errorf("err = %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := authorize(req, "dev"); err != nil || req.Header.Get("Authorization") != "" || req.Header.Get("X-Actor") != "dev" {
		t.Errorf("authorize: %v %v", err, req.Header)
	}
}

func TestLoginRejectsPlainHTTPIssuer(t *testing.T) {
	isolate(t)
	t.Setenv("ONTO_OIDC_ALLOW_HTTP", "")
	if _, err := run("login", "--issuer", "http://idp.example.com", "--client-id", "ontoctl"); err == nil ||
		!strings.Contains(err.Error(), "https") {
		t.Errorf("err = %v", err)
	}
}
