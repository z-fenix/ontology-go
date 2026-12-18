package iam

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
)

const testServiceToken = "test-service-token-with-enough-length"

func TestPolicyEndpointsNeedTheServiceCredential(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	raw, prefix, hash := GeneratePAT()
	if err := store.CreatePAT(context.Background(), &PersonalAccessToken{ID: "pat-1", UserID: "usr-bob", OrgID: "default", Name: "ci", Prefix: prefix, TokenHash: hash, Scopes: []string{"ontology:read"}}); err != nil {
		t.Fatal(err)
	}
	call := func(token string) (policy, pat apiReply) {
		return callAPI(t, "GET", srv.URL+"/api/v1/iam/runtime-policy", token, ""),
			callAPI(t, "POST", srv.URL+"/api/v1/iam/verify-pat", token, `{"token":"`+raw+`"}`)
	}

	svc.ServiceToken = testServiceToken
	for name, token := range map[string]string{"anonymous": "", "wrong": strings.Repeat("x", 40), "signed-in administrator": tokenFor(t, svc, "sys_admin")} {
		policy, pat := call(token)
		if policy.Status != http.StatusUnauthorized || policy.Body["groupClearances"] != nil {
			t.Errorf("%s caller reads the runtime policy: status %d", name, policy.Status)
		}
		if pat.Status != http.StatusUnauthorized || pat.Body["active"] == true {
			t.Errorf("%s caller verifies tokens: status %d", name, pat.Status)
		}
	}
	if policy, pat := call(testServiceToken); policy.Status != http.StatusOK || pat.Status != http.StatusOK {
		t.Errorf("service credential: policy %d, PAT %d", policy.Status, pat.Status)
	}

	// Without a configured credential nobody may read them, not even with an empty bearer token.
	svc.ServiceToken = ""
	if policy, pat := call(""); policy.Status != http.StatusServiceUnavailable || pat.Status != http.StatusServiceUnavailable {
		t.Errorf("no credential configured: policy %d, PAT %d, want 503", policy.Status, pat.Status)
	}
}

func TestServicesReadThePolicyWithTheirCredential(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	svc.ServiceToken = testServiceToken
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := auth.NewRuntimePolicy(ctx, srv.URL, testServiceToken, "").Refresh(ctx); err != nil {
		t.Errorf("with the credential: %v", err)
	}
	if err := auth.NewRuntimePolicy(ctx, srv.URL, "another", "").Refresh(ctx); err == nil {
		t.Error("another credential was accepted")
	}
}
