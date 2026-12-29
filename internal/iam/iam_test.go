package iam

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/acme/ontology/internal/auth"
)

func newTestIAM(t *testing.T) (*Service, *Handler, *httptest.Server, *MemStore) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := NewSecretBox(key)
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemStore()
	var srv *httptest.Server
	svc, err := NewService(context.Background(), store, box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.DemoEnabled = true
	if err := svc.SeedDefaults(context.Background(), "Ontology@2026"); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(svc)
	srv = httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)
	svc.Issuer = srv.URL
	return svc, h, srv, store
}

func TestCryptoBoxArgon2AndKeyRotation(t *testing.T) {
	if _, err := LoadOrInitMasterKey("", false, ""); err == nil {
		t.Fatal("empty master key without dev-auto flag must fail closed")
	}
	key := bytes.Repeat([]byte{0xab}, 32)
	box, err := NewSecretBox(key)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Encrypt([]byte("super-secret-private-key"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := box.Decrypt(ct)
	if err != nil || string(pt) != "super-secret-private-key" {
		t.Fatalf("decrypt mismatch: got %q err=%v", pt, err)
	}

	hash, err := HashPassword("Ontology@2026")
	if err != nil {
		t.Fatal(err)
	}
	if !VerifyPassword("Ontology@2026", hash) {
		t.Fatal("argon2id verify failed for valid password")
	}
	if VerifyPassword("WrongPass123", hash) {
		t.Fatal("argon2id verified wrong password")
	}

	svc, _, srv, _ := newTestIAM(t)
	ctx := context.Background()
	res, err := svc.AuthenticateUser(ctx, "alice", "Ontology@2026", "", "127.0.0.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	tok1, err := svc.IssueTokens(ctx, res, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatal(err)
	}
	// Rotate key -> old key becomes VERIFY_ONLY, so tok1 MUST remain verifiable alongside tok2.
	if _, err := svc.RotateSigningKey(ctx, "ES256", "alice"); err != nil {
		t.Fatal(err)
	}
	tok2, err := svc.IssueTokens(ctx, res, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewOIDCVerifier(ctx, srv.URL, []string{"ontology-console"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(ctx, tok1.AccessToken); err != nil {
		t.Fatalf("pre-rotation RS256 token failed after rotation: %v", err)
	}
	if _, err := v.Verify(ctx, tok2.AccessToken); err != nil {
		t.Fatalf("post-rotation ES256 token failed: %v", err)
	}
}

func TestOAuth2PKCEAndRefreshReuseDetection(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	ctx := context.Background()

	// 1. Login via Hosted SSO API to obtain session cookie.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	loginResp, err := client.Post(srv.URL+"/api/v1/iam/auth/login", "application/json",
		strings.NewReader(`{"username":"finance_zhang","password":"Ontology@2026"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: err=%v status=%d", err, loginResp.StatusCode)
	}
	cookies := loginResp.Cookies()
	loginResp.Body.Close()

	// 2. Authorization Code + PKCE S256
	verifier := "pkce-verifier-secret-value-0123456789abcdef"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	authURL := srv.URL + "/oauth/authorize?response_type=code&client_id=enterprise-workbench" +
		"&redirect_uri=" + url.QueryEscape("http://127.0.0.1:5176/auth/callback") +
		"&scope=" + url.QueryEscape("openid profile email groups offline_access ontology:read ontology:write") +
		"&state=st123&code_challenge=" + challenge + "&code_challenge_method=S256"
	req, _ := http.NewRequest(http.MethodGet, authURL, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	ar, err := client.Do(req)
	if err != nil || ar.StatusCode != http.StatusFound {
		t.Fatalf("authorize = %d err=%v", ar.StatusCode, err)
	}
	loc, _ := url.Parse(ar.Header.Get("Location"))
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "st123" {
		t.Fatalf("unexpected authorize redirect: %s", loc.String())
	}

	// 3. Exchange code with WRONG verifier -> rejected.
	badForm := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"enterprise-workbench"},
		"code":          {code},
		"redirect_uri":  {"http://127.0.0.1:5176/auth/callback"},
		"code_verifier": {"wrong-verifier"},
	}
	// Issue a second code since ConsumeAuthCode is single-use.
	req2, _ := http.NewRequest(http.MethodGet, authURL, nil)
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	ar2, _ := client.Do(req2)
	loc2, _ := url.Parse(ar2.Header.Get("Location"))
	code2 := loc2.Query().Get("code")

	respBad, _ := http.PostForm(srv.URL+"/oauth/token", badForm)
	if respBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong PKCE verifier returned %d, want 400", respBad.StatusCode)
	}

	// 4. Exchange code2 with valid PKCE verifier -> returns Access + ID + Refresh tokens.
	goodForm := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"enterprise-workbench"},
		"code":          {code2},
		"redirect_uri":  {"http://127.0.0.1:5176/auth/callback"},
		"code_verifier": {verifier},
	}
	respOK, err := http.PostForm(srv.URL+"/oauth/token", goodForm)
	if err != nil || respOK.StatusCode != http.StatusOK {
		t.Fatalf("token exchange failed: %d err=%v", respOK.StatusCode, err)
	}
	var tok TokenResponse
	_ = json.NewDecoder(respOK.Body).Decode(&tok)
	respOK.Body.Close()
	if tok.AccessToken == "" || tok.RefreshToken == "" || tok.IDToken == "" {
		t.Fatalf("incomplete token response: %+v", tok)
	}

	// Verify with internal/auth.BearerAuthenticator!
	oidcV, err := auth.NewOIDCVerifier(ctx, srv.URL, []string{"enterprise-workbench"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	ba := &auth.BearerAuthenticator{Verifier: oidcV}
	apiReq := httptest.NewRequest(http.MethodGet, "/", nil)
	apiReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	p, err := ba.Authenticate(apiReq)
	if err != nil || p.ID != "finance_zhang" || !auth.HasAnyGroup(p, []string{"finance"}) {
		t.Fatalf("BearerAuthenticator got p=%+v err=%v", p, err)
	}

	// 5. Refresh token rotation + replay attack detection revokes entire token family!
	ref1, _ := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {"enterprise-workbench"},
		"refresh_token": {tok.RefreshToken},
	})
	if ref1.StatusCode != http.StatusOK {
		t.Fatalf("refresh 1 = %d", ref1.StatusCode)
	}
	var tokNext TokenResponse
	_ = json.NewDecoder(ref1.Body).Decode(&tokNext)
	ref1.Body.Close()

	// Replaying the old refresh token MUST fail AND kill tokNext's family too.
	replay, _ := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {"enterprise-workbench"},
		"refresh_token": {tok.RefreshToken},
	})
	if replay.StatusCode != http.StatusBadRequest {
		t.Fatalf("replayed refresh = %d, want 400", replay.StatusCode)
	}
	afterReplay, _ := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {"enterprise-workbench"},
		"refresh_token": {tokNext.RefreshToken},
	})
	if afterReplay.StatusCode != http.StatusBadRequest {
		t.Fatalf("rotated child refresh after reuse attack MUST be revoked, got %d", afterReplay.StatusCode)
	}
	_ = svc
}

func TestRFC8693DelegationDeviceFlowMFAPATAndSCIM(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	ctx := context.Background()

	// 1. Password login + RFC 8693 Token Exchange -> verified as KindAgent with OnBehalfOf!
	pwResp, err := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type": {"password"},
		"client_id":  {"ontology-cli"},
		"username":   {"sales_li"},
		"password":   {"Ontology@2026"},
		"scope":      {"openid profile groups ontology:read"},
	})
	if err != nil || pwResp.StatusCode != http.StatusOK {
		t.Fatalf("password grant = %d err=%v", pwResp.StatusCode, err)
	}
	var userTok TokenResponse
	_ = json.NewDecoder(pwResp.Body).Decode(&userTok)
	pwResp.Body.Close()

	exchResp, err := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":    {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"client_id":     {"ontology-agent-delegator"},
		"client_secret": {"ontology-mcp-secret"},
		"subject_token": {userTok.AccessToken},
		"actor_subject": {"agent:enterprise-assistant"},
		"audience":      {"ontology-api"},
		"scope":         {"ontology:read agent:execute"},
	})
	if err != nil || exchResp.StatusCode != http.StatusOK {
		t.Fatalf("RFC 8693 token exchange = %d err=%v", exchResp.StatusCode, err)
	}
	var actTok TokenResponse
	_ = json.NewDecoder(exchResp.Body).Decode(&actTok)
	exchResp.Body.Close()

	oidcV, err := auth.NewOIDCVerifier(ctx, srv.URL, []string{"ontology-api"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	ba := &auth.BearerAuthenticator{Verifier: oidcV}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+actTok.AccessToken)
	p, err := ba.Authenticate(req)
	if err != nil || p.Kind != auth.KindAgent || p.ID != "agent:enterprise-assistant" || p.OnBehalfOf != "sales_li" {
		t.Fatalf("delegated principal = %+v err=%v", p, err)
	}

	// 2. RFC 8628 Device Flow
	devResp, err := http.PostForm(srv.URL+"/oauth/device_authorization", url.Values{"client_id": {"ontology-cli"}, "scope": {"openid ontology:read"}})
	if err != nil || devResp.StatusCode != http.StatusOK {
		t.Fatalf("device auth = %d err=%v", devResp.StatusCode, err)
	}
	var dev struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	_ = json.NewDecoder(devResp.Body).Decode(&dev)
	devResp.Body.Close()

	// Polling before approval returns authorization_pending.
	poll1, _ := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {"ontology-cli"},
		"device_code": {dev.DeviceCode},
	})
	if poll1.StatusCode != http.StatusBadRequest {
		t.Fatalf("pending device poll = %d, want 400", poll1.StatusCode)
	}

	// User approves device code.
	decReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/iam/device/decision",
		strings.NewReader(`{"userCode":"`+dev.UserCode+`","approve":true}`))
	decReq.Header.Set("Authorization", "Bearer "+userTok.AccessToken)
	decReq.Header.Set("Content-Type", "application/json")
	decResp, err := http.DefaultClient.Do(decReq)
	if err != nil || decResp.StatusCode != http.StatusOK {
		t.Fatalf("device decision = %d err=%v", decResp.StatusCode, err)
	}
	poll2, _ := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {"ontology-cli"},
		"device_code": {dev.DeviceCode},
	})
	if poll2.StatusCode != http.StatusOK {
		t.Fatalf("approved device poll = %d, want 200", poll2.StatusCode)
	}

	// 3. TOTP MFA Enrollment + Enforcement
	enrollReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/iam/account/mfa/enroll", nil)
	enrollReq.Header.Set("Authorization", "Bearer "+userTok.AccessToken)
	enrollResp, _ := http.DefaultClient.Do(enrollReq)
	var mfaInfo struct {
		Secret string `json:"secret"`
	}
	_ = json.NewDecoder(enrollResp.Body).Decode(&mfaInfo)
	enrollResp.Body.Close()

	code, err := totp.GenerateCode(mfaInfo.Secret, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	confReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/iam/account/mfa/confirm",
		strings.NewReader(`{"code":"`+code+`"}`))
	confReq.Header.Set("Authorization", "Bearer "+userTok.AccessToken)
	confReq.Header.Set("Content-Type", "application/json")
	confResp, _ := http.DefaultClient.Do(confReq)
	if confResp.StatusCode != http.StatusOK {
		t.Fatalf("mfa confirm = %d", confResp.StatusCode)
	}
	// Login without MFA code must now fail with ErrMFARequired.
	if _, err := svc.AuthenticateUser(ctx, "sales_li", "Ontology@2026", "", "127.0.0.1", "test"); err != ErrMFARequired {
		t.Fatalf("expected ErrMFARequired, got %v", err)
	}
	if _, err := svc.AuthenticateUser(ctx, "sales_li", "Ontology@2026", code, "127.0.0.1", "test"); err != nil {
		t.Fatalf("valid TOTP login failed: %v", err)
	}

	// 4. PAT create + verify + revoke + NOTIFY iam_events
	patReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/iam/account/pats",
		strings.NewReader(`{"name":"CI Bot","scopes":["ontology:read"],"expiresInDays":30}`))
	patReq.Header.Set("Authorization", "Bearer "+userTok.AccessToken)
	patReq.Header.Set("Content-Type", "application/json")
	patResp, _ := http.DefaultClient.Do(patReq)
	var patCreated struct {
		PAT   PersonalAccessToken `json:"pat"`
		Token string              `json:"token"`
	}
	_ = json.NewDecoder(patResp.Body).Decode(&patCreated)
	patResp.Body.Close()
	if !strings.HasPrefix(patCreated.Token, "onto_pat_") {
		t.Fatalf("unexpected PAT prefix: %s", patCreated.Token)
	}
	if _, res, err := svc.VerifyToken(ctx, patCreated.Token); err != nil || res.User.Username != "sales_li" {
		t.Fatalf("PAT verify failed: res=%+v err=%v", res, err)
	}
	revReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/iam/account/pats/"+patCreated.PAT.ID, nil)
	revReq.Header.Set("Authorization", "Bearer "+userTok.AccessToken)
	_, _ = http.DefaultClient.Do(revReq)
	if _, _, err := svc.VerifyToken(ctx, patCreated.Token); err == nil {
		t.Fatal("revoked PAT must fail verification")
	}

	// 5. SCIM-lite HR sync & RuntimePolicy
	syncRes, err := svc.SyncSCIM(ctx, SCIMSyncRequest{
		OrgID: "default",
		Groups: []struct {
			Name        string `json:"name"`
			DisplayName string `json:"displayName"`
			ParentName  string `json:"parentName"`
			Clearance   string `json:"clearance"`
			ExternalID  string `json:"externalId"`
		}{{Name: "qa_lab", DisplayName: "QA Lab", ParentName: "meijia", Clearance: ClearanceConfidential}},
		Users: []struct {
			Username    string         `json:"username"`
			Email       string         `json:"email"`
			DisplayName string         `json:"displayName"`
			Status      string         `json:"status"`
			Groups      []string       `json:"groups"`
			Attributes  map[string]any `json:"attributes"`
		}{{Username: "qa_zhou", Email: "zhou@meijia.local", DisplayName: "周检", Groups: []string{"qa_lab"}}},
	}, "sys_admin")
	if err != nil || syncRes["usersUpserted"] != 1 {
		t.Fatalf("SCIM sync = %+v err=%v", syncRes, err)
	}
	pol, err := svc.RuntimePolicy(ctx)
	if err != nil || pol.GroupClearances["default:qa_lab"] != ClearanceConfidential || pol.GroupClearances["qa_lab"] != ClearanceConfidential {
		t.Fatalf("RuntimePolicy missing qa_lab CONFIDENTIAL: %+v err=%v", pol, err)
	}
	if len(store.Notifications) == 0 {
		t.Fatal("expected iam_events notifications to be emitted")
	}
}

func TestAuthorizePromptLoginNoLoop(t *testing.T) {
	ctx := context.Background()
	svc, _, srv, _ := newTestIAM(t)

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// 1. Create an existing browser session cookie via demo-login.
	loginResp, err := http.Post(srv.URL+"/api/v1/iam/auth/demo-login", "application/json",
		strings.NewReader(`{"username":"finance_zhang","clientId":"enterprise-workbench"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("initial demo-login failed: status=%v err=%v", loginResp.StatusCode, err)
	}
	initialCookies := loginResp.Cookies()
	loginResp.Body.Close()

	// 2. Hit /oauth/authorize with prompt=login and existing session cookie.
	authURL := srv.URL + "/oauth/authorize?client_id=enterprise-workbench&redirect_uri=" +
		url.QueryEscape("http://127.0.0.1:5176/auth/callback") +
		"&response_type=code&scope=openid&state=st1&code_challenge=abc123&code_challenge_method=S256&prompt=login"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, authURL, nil)
	for _, c := range initialCookies {
		req.AddCookie(c)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatalf("authorize prompt=login failed: %v", err)
	}
	loc := resp.Header.Get("Location")
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/login?return_to=") {
		t.Fatalf("expected redirect to /login, got %d %q", resp.StatusCode, loc)
	}
	parsedLoc, _ := url.Parse(loc)
	retTo := parsedLoc.Query().Get("return_to")
	if strings.Contains(retTo, "prompt=login") {
		t.Fatalf("return_to must strip prompt=login to prevent redirect loop, got %q", retTo)
	}

	// 3. Re-authenticate via demo-login as alice and follow return_to -> must issue auth code immediately!
	reLoginResp, err := http.Post(srv.URL+"/api/v1/iam/auth/demo-login", "application/json",
		strings.NewReader(`{"username":"alice","clientId":"enterprise-workbench"}`))
	if err != nil || reLoginResp.StatusCode != http.StatusOK {
		t.Fatalf("re-login failed: status=%v err=%v", reLoginResp.StatusCode, err)
	}
	freshCookies := reLoginResp.Cookies()
	reLoginResp.Body.Close()

	retReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+retTo, nil)
	for _, c := range freshCookies {
		retReq.AddCookie(c)
	}
	retResp, err := noRedirect.Do(retReq)
	if err != nil {
		t.Fatalf("return_to authorize failed: %v", err)
	}
	cbLoc := retResp.Header.Get("Location")
	retResp.Body.Close()
	if retResp.StatusCode != http.StatusFound || !strings.HasPrefix(cbLoc, "http://127.0.0.1:5176/auth/callback?code=") {
		t.Fatalf("expected redirect to callback with code, got %d %q (svc=%v)", retResp.StatusCode, cbLoc, svc != nil)
	}
}

func TestMarkingsLifecycleAndRuntimePolicy(t *testing.T) {
	ctx := context.Background()
	svc, _, srv, store := newTestIAM(t)

	// 1. Seeded markings should resolve through group hierarchy for alice & finance_zhang, not sales_li.
	aliceRes, err := svc.ResolveIdentity(ctx, "usr-alice")
	if err != nil {
		t.Fatalf("ResolveIdentity(alice): %v", err)
	}
	if !containsStr(aliceRes.EffectiveMarkings, "COMPARTMENT:FINANCE") || !containsStr(aliceRes.EffectiveMarkings, "EXPORT_CONTROL:CN_ONLY") {
		t.Fatalf("expected alice to inherit sys_admin markings, got %v", aliceRes.EffectiveMarkings)
	}
	salesRes, err := svc.ResolveIdentity(ctx, "usr-sales-li")
	if err != nil {
		t.Fatalf("ResolveIdentity(sales_li): %v", err)
	}
	if containsStr(salesRes.EffectiveMarkings, "COMPARTMENT:FINANCE") {
		t.Fatalf("sales_li must not hold COMPARTMENT:FINANCE, got %v", salesRes.EffectiveMarkings)
	}

	// 2. Create custom marking via admin API & assign to sales_li, verify RuntimePolicy reflects it.
	tok, err := svc.IssueTokens(ctx, aliceRes, IssueOptions{ClientID: "ontology-console"})
	if err != nil {
		t.Fatalf("IssueTokens: %v", err)
	}
	createReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/iam/markings",
		strings.NewReader(`{"category":"EXPORT_CONTROL","name":"ITAR","displayName":"ITAR Controlled","description":"Export controlled"}`))
	createReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	createReq.Header.Set("Content-Type", "application/json")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil || createResp.StatusCode != http.StatusOK {
		t.Fatalf("create marking failed: status=%v err=%v", createResp.StatusCode, err)
	}
	createResp.Body.Close()

	assignReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/iam/markings/EXPORT_CONTROL:ITAR/assignments",
		strings.NewReader(`{"subjectType":"user","subjectId":"usr-sales-li"}`))
	assignReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	assignReq.Header.Set("Content-Type", "application/json")
	assignResp, err := http.DefaultClient.Do(assignReq)
	if err != nil || assignResp.StatusCode != http.StatusCreated {
		t.Fatalf("assign marking failed: status=%v err=%v", assignResp.StatusCode, err)
	}
	assignResp.Body.Close()

	pol, err := svc.RuntimePolicy(ctx)
	if err != nil {
		t.Fatalf("RuntimePolicy: %v", err)
	}
	if !containsStr(pol.UserMarkings["default:sales_li"], "EXPORT_CONTROL:ITAR") {
		t.Fatalf("RuntimePolicy UserMarkings missing EXPORT_CONTROL:ITAR for sales_li: %+v", pol.UserMarkings)
	}
	if !containsStr(pol.GroupMarkings["default:finance"], "COMPARTMENT:FINANCE") {
		t.Fatalf("RuntimePolicy GroupMarkings missing COMPARTMENT:FINANCE for finance: %+v", pol.GroupMarkings)
	}
	if len(store.Notifications) == 0 {
		t.Fatal("expected marking mutations to emit iam_events notification")
	}
}
