package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func pad(b []byte, n int) []byte {
	if len(b) >= n {
		return b
	}
	return append(make([]byte, n-len(b)), b...)
}

type idp struct {
	srv  *httptest.Server
	mu   sync.Mutex
	keys []map[string]string
	hits int
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	p := &idp{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": p.srv.URL, "jwks_uri": p.srv.URL + "/jwks"})
		case "/jwks":
			p.mu.Lock()
			p.hits++
			keys := append([]map[string]string(nil), p.keys...)
			p.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *idp) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

func (p *idp) addRSA(kid string, k *rsa.PublicKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append(p.keys, map[string]string{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())})
}

func (p *idp) addEC(kid string, k *ecdsa.PublicKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append(p.keys, map[string]string{"kty": "EC", "kid": kid, "use": "sig", "alg": "ES256", "crv": "P-256",
		"x": b64(pad(k.X.Bytes(), 32)), "y": b64(pad(k.Y.Bytes(), 32))})
}

func sign(t *testing.T, alg, kid string, key crypto.Signer, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"})
	body, _ := json.Marshal(claims)
	input := b64(hdr) + "." + b64(body)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	switch k := key.(type) {
	case *rsa.PrivateKey:
		s, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		sig = s
	case *ecdsa.PrivateKey:
		r, s, err := ecdsa.Sign(rand.Reader, k, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		sig = append(pad(r.Bytes(), 32), pad(s.Bytes(), 32)...)
	}
	return input + "." + b64(sig)
}

type fixture struct {
	idp *idp
	v   *Verifier
	rsa *rsa.PrivateKey
	ec  *ecdsa.PrivateKey
}

func setup(t *testing.T) *fixture {
	t.Helper()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := newIDP(t)
	p.addRSA("r1", &rk.PublicKey)
	p.addEC("e1", &ek.PublicKey)
	v, err := NewOIDCVerifier(context.Background(), p.srv.URL, []string{"ontology"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	v.Keys.(*JWKS).MinRefresh = time.Nanosecond
	return &fixture{idp: p, v: v, rsa: rk, ec: ek}
}

// claims returns valid claims; a nil value in extra deletes that claim.
func (f *fixture) claims(extra map[string]any) map[string]any {
	c := map[string]any{"iss": f.idp.srv.URL, "aud": "ontology", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()}
	for k, v := range extra {
		if v == nil {
			delete(c, k)
			continue
		}
		c[k] = v
	}
	return c
}

func TestVerifyValidTokens(t *testing.T) {
	f := setup(t)
	for _, tok := range []string{
		sign(t, "RS256", "r1", f.rsa, f.claims(nil)),
		sign(t, "ES256", "e1", f.ec, f.claims(map[string]any{"aud": []string{"other", "ontology"}})),
	} {
		c, err := f.v.Verify(context.Background(), tok)
		if err != nil || c.String("sub") != "alice" {
			t.Fatalf("claims=%v err=%v", c, err)
		}
	}
}

func TestVerifyRejects(t *testing.T) {
	f := setup(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.Split(sign(t, "RS256", "r1", f.rsa, f.claims(nil)), ".")
	forged, _ := json.Marshal(f.claims(map[string]any{"sub": "mallory"}))
	none := b64([]byte(`{"alg":"none","typ":"JWT"}`)) + "." + valid[1] + "."
	hs := b64([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + valid[1] + "." + valid[2]
	cases := map[string]string{
		"expired":        sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()})),
		"not yet valid":  sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"nbf": time.Now().Add(time.Hour).Unix()})),
		"missing exp":    sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"exp": nil})),
		"wrong audience": sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"aud": "billing"})),
		"wrong issuer":   sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"iss": "https://evil.example"})),
		"wrong key":      sign(t, "RS256", "r1", other, f.claims(nil)),
		"unknown kid":    sign(t, "RS256", "nope", f.rsa, f.claims(nil)),
		"tampered":       valid[0] + "." + b64(forged) + "." + valid[2],
		"alg none":       none,
		"alg HS256":      hs,
		"garbage":        "abc",
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := f.v.Verify(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestUnknownKidRefreshesJWKS(t *testing.T) { // key rotation
	f := setup(t)
	if _, err := f.v.Verify(context.Background(), sign(t, "RS256", "r1", f.rsa, f.claims(nil))); err != nil {
		t.Fatal(err)
	}
	before := f.idp.count()
	k2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.idp.addEC("e2", &k2.PublicKey)
	if _, err := f.v.Verify(context.Background(), sign(t, "ES256", "e2", k2, f.claims(nil))); err != nil {
		t.Fatalf("rotated key not picked up: %v", err)
	}
	if got := f.idp.count(); got != before+1 {
		t.Errorf("JWKS fetches = %d, want %d", got, before+1)
	}
}

func TestMappingPrincipal(t *testing.T) {
	p, err := Mapping{}.Principal(Claims{"sub": "alice", "groups": []any{"g1", "g2"}})
	if err != nil || p.ID != "alice" || p.Kind != KindUser || len(p.Groups) != 2 {
		t.Fatalf("user = %+v, %v", p, err)
	}
	p, err = Mapping{}.Principal(Claims{"sub": "alice", "act": map[string]any{"sub": "agent-7"}})
	if err != nil || p.ID != "agent-7" || p.Kind != KindAgent || p.OnBehalfOf != "alice" || p.MayUseOntology("mro") {
		t.Fatalf("agent without granted ontologies = %+v, %v", p, err)
	}
	p, err = Mapping{}.Principal(Claims{"sub": "alice", "act": map[string]any{"sub": "agent-7"}, "allowed_ontologies": []any{"mro"}})
	if err != nil || !p.MayUseOntology("mro") || p.MayUseOntology("supply_chain") {
		t.Fatalf("agent granted mro = %+v, %v", p, err)
	}
	p, err = Mapping{GroupsClaim: "roles"}.Principal(Claims{"sub": "svc", "roles": "admin", "actor_kind": "service"})
	if err != nil || p.Kind != KindService || len(p.Groups) != 1 || p.Groups[0] != "admin" {
		t.Fatalf("service = %+v, %v", p, err)
	}
	for _, c := range []Claims{
		{"act": map[string]any{"sub": "agent"}},
		{"sub": "x", "act": map[string]any{}},
		{"sub": "x", "actor_kind": "ROBOT"},
	} {
		if _, err := (Mapping{}).Principal(c); err == nil {
			t.Errorf("claims %v: expected an error", c)
		}
	}
}

func TestBearerAuthenticator(t *testing.T) {
	f := setup(t)
	a := &BearerAuthenticator{Verifier: f.v}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	var ae *apperr.Error
	if _, err := a.Authenticate(r); !errors.As(err, &ae) || ae.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("missing token: %v", err)
	}
	r.Header.Set("Authorization", "Bearer "+sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"act": map[string]any{"sub": "agent-1"}})))
	p, err := a.Authenticate(r)
	if err != nil || p.ID != "agent-1" || p.OnBehalfOf != "alice" {
		t.Fatalf("principal = %+v, %v", p, err)
	}
	r.Header.Set("Authorization", "Bearer "+sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"aud": "billing"})))
	if _, err := a.Authenticate(r); !errors.As(err, &ae) || ae.HTTPStatus != http.StatusUnauthorized {
		t.Fatalf("wrong audience: %v", err)
	}
}

func TestDiscoveryChecks(t *testing.T) {
	p := newIDP(t)
	if _, err := NewOIDCVerifier(context.Background(), p.srv.URL+"/", []string{"x"}, Options{}); err == nil {
		t.Error("issuer mismatch must be rejected")
	}
	if _, err := NewOIDCVerifier(context.Background(), "http://idp.example.com", []string{"x"}, Options{}); err == nil {
		t.Error("plain http to a non-loopback host must be rejected")
	}
	if _, err := NewOIDCVerifier(context.Background(), p.srv.URL, nil, Options{}); err == nil {
		t.Error("an audience is required")
	}
}

func TestHeaderAuthenticator(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if _, err := (HeaderAuthenticator{}).Authenticate(r); err == nil {
		t.Fatal("missing X-Actor must fail")
	}
	r.Header.Set("X-Actor", "bob")
	r.Header.Set("X-Actor-Groups", "a, b")
	p, err := HeaderAuthenticator{}.Authenticate(r)
	if err != nil || p.Kind != KindUser || len(p.Groups) != 2 || !HasAnyGroup(p, []string{"b"}) {
		t.Fatalf("principal = %+v, %v", p, err)
	}
}

// Inside a cluster the keys come from the built-in IAM over the connection that its policy already uses. Nothing else may
// use plain http.
func TestOnlyTheBuiltInIAMGivesKeysOverHTTP(t *testing.T) {
	const issuer, iam = "https://iam.example.com", "http://ontology-iam:8087"
	for _, c := range []struct {
		name, issuer, iam, keys string
		ok                      bool
	}{
		{"built-in IAM", issuer, iam, iam + "/.well-known/jwks.json", true},
		{"https elsewhere", issuer, iam, "https://keys.example.com/jwks.json", true},
		{"another port", issuer, iam, "http://ontology-iam:8088/jwks.json", false},
		{"another host", issuer, iam, "http://elsewhere:8087/jwks.json", false},
		{"a name in front of the host", issuer, iam, "http://ontology-iam:8087@elsewhere/jwks.json", false},
		{"IAM is known over https only", issuer, "https://ontology-iam:8087", iam + "/.well-known/jwks.json", false},
		{"no built-in IAM", issuer, "", iam + "/.well-known/jwks.json", false},
		{"issuer over http", "http://iam.example.com", iam, iam + "/.well-known/jwks.json", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewOIDCVerifier(t.Context(), c.issuer, []string{"ontology-api"}, Options{JWKSURL: c.keys, IAMURL: c.iam})
			if (err == nil) != c.ok {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestSplitHorizonJWKSURL(t *testing.T) {
	f := setup(t)
	externalIssuer := "http://127.0.0.1:8087"
	v, err := NewOIDCVerifier(context.Background(), externalIssuer, []string{"ontology"}, Options{
		AllowHTTP: true,
		JWKSURL:   f.idp.srv.URL + "/jwks",
	})
	if err != nil {
		t.Fatalf("NewOIDCVerifier with explicit JWKSURL failed: %v", err)
	}
	tok := sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"iss": externalIssuer}))
	claims, err := v.Verify(context.Background(), tok)
	if err != nil || claims["sub"] != "alice" {
		t.Fatalf("Verify split-horizon token failed: claims=%v err=%v", claims, err)
	}
	wrongIss := sign(t, "RS256", "r1", f.rsa, f.claims(map[string]any{"iss": f.idp.srv.URL}))
	if _, err := v.Verify(context.Background(), wrongIss); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("mismatched iss must still be rejected, got %v", err)
	}
}

func TestOrgClaimEnforcementAndCrossTenantOverride(t *testing.T) {
	// Missing org_id fails when RequireOrgClaim is enabled.
	if _, err := (Mapping{RequireOrgClaim: true}).Principal(Claims{"sub": "alice"}); err == nil {
		t.Fatal("expected error when RequireOrgClaim=true and org_id/org missing")
	}
	p, err := (Mapping{RequireOrgClaim: true}).Principal(Claims{
		"sub":      "alice",
		"org_id":   "acme",
		"groups":   []any{"finance"},
		"roles":    []any{"analyst"},
		"markings": []any{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"},
	})
	if err != nil {
		t.Fatalf("Mapping.Principal: %v", err)
	}
	if p.OrgID != "acme" || len(p.Markings) != 2 {
		t.Fatalf("principal = %+v", p)
	}

	// Non-admin attempting cross-tenant X-Org-Id must receive 403.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Org-Id", "other-tenant")
	if _, err := ApplyOrgOverride(p, req); err == nil {
		t.Fatal("non-admin cross-tenant X-Org-Id must be rejected")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 apperr, got %T %v", err, err)
	}

	// Only administrators of the platform organization can switch the organization with X-Org-Id. Another organization
	// may have a group or role with the same name.
	for _, tc := range []struct {
		org     string
		groups  []string
		roles   []string
		allowed bool
	}{
		{"default", nil, []string{"platform_admin"}, true},
		{"default", []string{"sys_admin"}, nil, true},
		{"", nil, []string{"platform_admin"}, true},
		{"default", []string{"finance"}, []string{"org_admin"}, false},
		{"acme", nil, []string{"platform_admin"}, false},
		{"acme", []string{"sys_admin"}, nil, false},
	} {
		p, err := ApplyOrgOverride(Principal{ID: "alice", OrgID: tc.org, Groups: tc.groups, Roles: tc.roles}, req)
		if tc.allowed && (err != nil || p.OrgID != "other-tenant" || !p.OfPlatformOrg()) {
			t.Errorf("%s %v %v: organization %q, of the platform %t, %v, want other-tenant and true", tc.org, tc.groups, tc.roles, p.OrgID, p.OfPlatformOrg(), err)
		}
		if !tc.allowed && (err == nil || apperr.As(err).Code != "CROSS_TENANT_FORBIDDEN") {
			t.Errorf("%s %v %v: organization %q, %v, want CROSS_TENANT_FORBIDDEN", tc.org, tc.groups, tc.roles, p.OrgID, err)
		}
	}
}

func TestClearancesOfGroupsBelongToTheirOrganization(t *testing.T) {
	present := &RuntimePolicy{groupClearances: map[string]string{"default:ops": "CONFIDENTIAL", "ops": "CONFIDENTIAL", "acme:ops": "RESTRICTED"},
		userClearances: map[string]string{"carol": "CONFIDENTIAL"}}
	former := &RuntimePolicy{groupClearances: map[string]string{"ops": "RESTRICTED"}} // from an iam-service up to 1.2.0
	for _, tc := range []struct {
		name, org, user, want string
		policy                *RuntimePolicy
	}{
		{"default organization", "default", "bob", "CONFIDENTIAL", present},
		{"no organization", "", "bob", "CONFIDENTIAL", present},
		{"group of acme", "acme", "bob", "RESTRICTED", present},
		{"globex without a clearance for its group", "globex", "bob", "INTERNAL", present},
		{"clearance of the user", "globex", "carol", "CONFIDENTIAL", present},
		{"former names, default organization", "default", "bob", "RESTRICTED", former},
		{"former names, acme", "acme", "bob", "INTERNAL", former},
	} {
		if got := tc.policy.EffectiveClearance(tc.org, tc.user, []string{"ops"}, "PUBLIC"); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestRuntimePolicyEffectiveMarkings(t *testing.T) {
	rp := &RuntimePolicy{
		groupMarkings:  map[string][]string{"default:finance": {"COMPARTMENT:FINANCE"}, "acme:finance": {"COMPARTMENT:ACME_FIN"}},
		userMarkings:   map[string][]string{"default:alice": {"EXPORT_CONTROL:CN_ONLY"}},
		markingsSynced: true,
	}
	got := rp.EffectiveMarkings("default", "alice", []string{"finance"}, nil)
	if len(got) != 2 || got[0] != "COMPARTMENT:FINANCE" || got[1] != "EXPORT_CONTROL:CN_ONLY" {
		t.Fatalf("EffectiveMarkings(default, alice) = %v", got)
	}
	gotAcme := rp.EffectiveMarkings("acme", "alice", []string{"finance"}, nil)
	if len(gotAcme) != 1 || gotAcme[0] != "COMPARTMENT:ACME_FIN" {
		t.Fatalf("EffectiveMarkings(acme, alice) = %v, want only acme markings", gotAcme)
	}
}
