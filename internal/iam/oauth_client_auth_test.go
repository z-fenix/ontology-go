package iam

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// postForm posts to an OAuth endpoint; basic is "client:secret" or empty.
func postForm(t *testing.T, endpoint, basic string, form url.Values) apiReply {
	t.Helper()
	req, err := http.NewRequest("POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(basic)))
	}
	return doAPI(t, req)
}

func addClient(t *testing.T, svc *Service, app Application, secret string) {
	t.Helper()
	if secret != "" {
		hash, err := HashPassword(secret)
		if err != nil {
			t.Fatal(err)
		}
		app.ClientSecretHash = hash
	}
	app.Name, app.DisplayName, app.Enabled = app.ClientID, app.ClientID, true
	if err := svc.Store.UpsertApplication(t.Context(), &app); err != nil {
		t.Fatal(err)
	}
}

func TestIntrospectionNeedsAnAuthenticatedClientOfTheSameOrganization(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	if err := store.UpsertOrganization(t.Context(), &Organization{ID: "other", Name: "other", DisplayName: "Other"}); err != nil {
		t.Fatal(err)
	}
	addClient(t, svc, Application{ClientID: "erp", OrgID: "default", ClientType: "CONFIDENTIAL"}, "erp-secret")
	addClient(t, svc, Application{ClientID: "foreign", OrgID: "other", ClientType: "CONFIDENTIAL"}, "foreign-secret")
	addClient(t, svc, Application{ClientID: "no-secret", OrgID: "default", ClientType: "CONFIDENTIAL"}, "")
	endpoint := srv.URL + "/oauth/introspect"
	token := url.Values{"token": {limitedToken(t, svc, "sales_li", "ontology-cli", "ontology:read")}}

	for name, basic := range map[string]string{
		"nobody": "", "wrong secret": "erp:nope", "public client": "ontology-console:", "client without a secret": "no-secret:",
	} {
		got := postForm(t, endpoint, basic, token)
		if got.Status != http.StatusUnauthorized || got.Body["sub"] != nil {
			t.Errorf("%s: %d %v, want 401", name, got.Status, got.Body)
		}
	}
	if got := postForm(t, endpoint, "erp:erp-secret", token); got.Body["active"] != true || got.Body["sub"] != "sales_li" || got.Body["client_id"] != "ontology-cli" {
		t.Errorf("client of the organization: %d %v", got.Status, got.Body)
	}
	if got := postForm(t, endpoint, "foreign:foreign-secret", token); got.Status != http.StatusOK || len(got.Body) != 1 || got.Body["active"] != false {
		t.Errorf("client of another organization learns %v, want only active=false", got.Body)
	}

	svc.ServiceToken = testServiceToken
	if got := callAPI(t, "POST", endpoint, testServiceToken, `{"token":"`+token.Get("token")+`"}`); got.Body["active"] != true {
		t.Errorf("platform service: %d %v", got.Status, got.Body)
	}
}

func TestRevocationNeedsAGenuineTokenOfTheClient(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	endpoint := srv.URL + "/oauth/revoke"
	revoke := func(client, token string) int {
		return postForm(t, endpoint, "", url.Values{"token": {token}, "client_id": {client}}).Status
	}
	revoked := func() int {
		list, err := store.ListActiveRevokedTokens(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	token := limitedToken(t, svc, "sales_li", "ontology-cli", "ontology:read")

	// Anyone can read the jti of somebody's token in a log; that must not be enough to sign them out.
	parts := strings.Split(token, ".")
	forged := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString([]byte("no signature"))
	if status := revoke("ontology-cli", forged); status != http.StatusOK || revoked() != 0 {
		t.Errorf("forged token: status %d, %d tokens revoked", status, revoked())
	}
	for name, client := range map[string]string{"no client": "", "unknown client": "ghost"} {
		if status := revoke(client, token); status != http.StatusUnauthorized || revoked() != 0 {
			t.Errorf("%s: status %d, %d tokens revoked, want 401", name, status, revoked())
		}
	}
	if status := revoke("mro-app", token); status != http.StatusBadRequest || revoked() != 0 {
		t.Errorf("another client: status %d, %d tokens revoked, want 400", status, revoked())
	}
	if status := revoke("ontology-agent-delegator", token); status != http.StatusUnauthorized {
		t.Errorf("confidential client without its secret: status %d, want 401", status)
	}

	key, signer := svc.activeKey, svc.activeSign
	expired, err := SignJWT(key, signer, map[string]any{"iss": svc.Issuer, "sub": "sales_li", "aud": svc.Audiences, "jti": "tok-old",
		"azp": "ontology-cli", "exp": time.Now().Add(-time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if status := revoke("ontology-cli", expired); status != http.StatusOK || revoked() != 0 {
		t.Errorf("expired token: status %d, %d tokens revoked, want a no-op", status, revoked())
	}

	if status := revoke("ontology-cli", token); status != http.StatusOK || revoked() != 1 {
		t.Errorf("own token: status %d, %d tokens revoked", status, revoked())
	}
	if _, _, err := svc.VerifyToken(t.Context(), token); err == nil {
		t.Error("the revoked token still works")
	}
	list, _ := store.ListActiveRevokedTokens(t.Context())
	claims := ParseUnverifiedJWTClaims(token)
	if len(list) == 1 && list[0].ExpiresAt.Unix() != int64(claims["exp"].(float64)) {
		t.Errorf("revocation ends at %v, the token at %v", list[0].ExpiresAt, claims["exp"])
	}
}

func TestRefreshTokensAreRevokedByTheirClientOnly(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	login := callAPI(t, "POST", srv.URL+"/api/v1/iam/auth/login", "", `{"username":"sales_li","password":"Ontology@2026"}`)
	refresh, _ := login.Body["tokens"].(map[string]any)["refresh_token"].(string)
	revoke := func(client string) int {
		return postForm(t, srv.URL+"/oauth/revoke", "", url.Values{"token": {refresh}, "client_id": {client}}).Status
	}
	live := func() bool {
		sess, err := svc.Store.GetSessionByRefreshHash(t.Context(), SHA256Hex(refresh))
		return err == nil && sess.RevokedAt == nil
	}
	if status := revoke("mro-app"); status != http.StatusBadRequest || !live() {
		t.Errorf("another client: status %d, session live %v", status, live())
	}
	if status := revoke("ontology-console"); status != http.StatusOK || live() {
		t.Errorf("own client: status %d, session live %v", status, live())
	}
}

func TestClientsOnlyUseTheirGrantTypes(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	endpoint := srv.URL + "/oauth/token"
	const callback = "https://app.test/callback"
	addClient(t, svc, Application{ClientID: "nothing", OrgID: "default", ClientType: "PUBLIC", RedirectURIs: []string{callback}}, "")
	user, err := store.GetUserByUsername(t.Context(), "sales_li")
	if err != nil {
		t.Fatal(err)
	}
	refused := func(name string, form url.Values) {
		t.Helper()
		form.Set("client_id", "nothing")
		if got := postForm(t, endpoint, "", form); got.Status != http.StatusBadRequest || got.Body["error"] != "unauthorized_client" {
			t.Errorf("%s: %d %v, want unauthorized_client", name, got.Status, got.Body)
		}
	}

	password := url.Values{"grant_type": {GrantPassword}, "username": {"sales_li"}, "password": {"Ontology@2026"}}
	refused("password", password)
	for _, client := range []string{"ontology-console", "mro-app", "supply-chain-app", "enterprise-workbench"} {
		password.Set("client_id", client)
		if got := postForm(t, endpoint, "", password); got.Body["error"] != "unauthorized_client" {
			t.Errorf("password grant of %s: %d %v", client, got.Status, got.Body)
		}
	}
	password.Set("client_id", "ontology-cli") // onto-agent auth login --username
	got := postForm(t, endpoint, "", password)
	if got.Status != http.StatusOK || got.Body["refresh_token"] == nil {
		t.Errorf("password grant of the CLI: %d %v", got.Status, got.Body)
	}

	if err := store.CreateAuthCode(t.Context(), &AuthCode{Code: "ac", ClientID: "nothing", UserID: user.ID, RedirectURI: callback, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	refused("authorization code", url.Values{"grant_type": {GrantAuthorizationCode}, "code": {"ac"}, "redirect_uri": {callback}})
	q := url.Values{"client_id": {"nothing"}, "redirect_uri": {callback}, "response_type": {"code"}}
	if loc := authorize(t, srv.URL, q, signIn(t, srv.URL, "sales_li")); loc.Query().Get("error") != "unauthorized_client" {
		t.Errorf("authorization request redirected to %s", loc)
	}

	if err := store.CreateSession(t.Context(), &Session{ID: "ses-x", UserID: user.ID, OrgID: "default", ClientID: "nothing",
		RefreshTokenHash: SHA256Hex("onto_rt_x"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	refused("refresh token", url.Values{"grant_type": {GrantRefreshToken}, "refresh_token": {"onto_rt_x"}})

	if err := store.CreateDeviceCode(t.Context(), &DeviceCode{DeviceCode: "dev", UserCode: "AAAA", ClientID: "nothing", UserID: user.ID, Status: "APPROVED", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	refused("device code", url.Values{"grant_type": {GrantDeviceCode}, "device_code": {"dev"}})

	// A client gets a refresh token only if it may use one.
	addClient(t, svc, Application{ClientID: "password-only", OrgID: "default", ClientType: "PUBLIC", GrantTypes: []string{GrantPassword}}, "")
	password.Set("client_id", "password-only")
	if got := postForm(t, endpoint, "", password); got.Status != http.StatusOK || got.Body["refresh_token"] != nil {
		t.Errorf("client without the refresh grant: %d, refresh token %v", got.Status, got.Body["refresh_token"])
	}
}

func TestProductionCLIDoesNotGetThePasswordGrant(t *testing.T) {
	svc, _, _, store := newTestIAM(t)
	_ = store.DeleteApplication(t.Context(), "ontology-cli")
	if err := svc.ensureBootstrapClients(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	cli, err := store.GetApplication(t.Context(), "ontology-cli")
	if err != nil || slices.Contains(cli.GrantTypes, GrantPassword) {
		t.Errorf("grant types = %v, %v", cli.GrantTypes, err)
	}
}

// keylessStore cannot read the signing keys, as during a database failure.
type keylessStore struct{ Store }

func (keylessStore) ListSigningKeys(context.Context) ([]SigningKey, error) {
	return nil, errors.New("connection refused")
}

func TestRevocationReportsThatTokensCouldNotBeChecked(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	token := tokenFor(t, svc, "sales_li")
	svc.Store = keylessStore{store}
	got := postForm(t, srv.URL+"/oauth/revoke", "", url.Values{"client_id": {"ontology-cli"}, "token": {token}})
	if got.Status != http.StatusServiceUnavailable {
		t.Errorf("revocation without signing keys: status %d, want 503", got.Status)
	}
}
