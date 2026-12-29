package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimePolicyRevocationClearanceAndPAT(t *testing.T) {
	var disabled atomic.Bool
	var clearance atomic.Value
	clearance.Store("CONFIDENTIAL")

	iamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/iam/runtime-policy":
			dis := []string{}
			rev := []string{"revoked-jti-1"}
			if disabled.Load() {
				dis = append(dis, "finance_zhang")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"groupClearances": map[string]string{"default:finance": clearance.Load().(string)},
				"userClearances":  map[string]string{},
				"disabledUsers":   dis,
				"revokedJtis":     rev,
			})
		case "/api/v1/iam/verify-pat":
			var req struct{ Token string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Token != "onto_pat_abcd1234_secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"active":    true,
				"username":  "ci_bot",
				"kind":      "SERVICE",
				"groups":    []string{"finance"},
				"clearance": "CONFIDENTIAL",
				"claims":    map[string]any{"scope": "ontology:read"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer iamSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rp := NewRuntimePolicy(ctx, iamSrv.URL, "service-token", "")
	if err := rp.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Revoked JTI rejected immediately.
	if err := rp.CheckRevoked("revoked-jti-1", "alice", ""); err == nil {
		t.Fatal("revoked JTI must be rejected")
	}
	if err := rp.CheckRevoked("valid-jti", "finance_zhang", ""); err != nil {
		t.Fatalf("active user rejected: %v", err)
	}

	// 2. Dynamic clearance downgrade overrides stale JWT claim after refresh.
	if got := rp.EffectiveClearance("default", "finance_zhang", []string{"finance"}, "RESTRICTED"); got != "CONFIDENTIAL" {
		t.Fatalf("live clearance = %q, want CONFIDENTIAL", got)
	}
	clearance.Store("INTERNAL")
	disabled.Store(true)
	if err := rp.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rp.CheckRevoked("valid-jti", "finance_zhang", ""); err == nil {
		t.Fatal("disabled user must be rejected immediately")
	}
	if got := rp.EffectiveClearance("default", "finance_zhang", []string{"finance"}, "CONFIDENTIAL"); got != "INTERNAL" {
		t.Fatalf("downgraded live clearance = %q, want INTERNAL", got)
	}

	// 3. PAT verification via BearerAuthenticator.
	ba := &BearerAuthenticator{Policy: rp}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer onto_pat_abcd1234_secret")
	p, err := ba.Authenticate(req)
	if err != nil || p.ID != "ci_bot" || p.Clearance != "CONFIDENTIAL" {
		t.Fatalf("PAT auth got p=%+v err=%v", p, err)
	}
	_ = time.Second
}

func TestServicesRefuseToStartWithoutTheIAMCredential(t *testing.T) {
	iamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": "http://" + r.Host, "jwks_uri": "http://" + r.Host + "/jwks", "keys": []any{}})
	}))
	defer iamSrv.Close()
	t.Setenv("ONTO_AUTH_DEV_HEADERS", "")
	t.Setenv("ONTO_OIDC_ISSUER", iamSrv.URL)
	t.Setenv("ONTO_OIDC_AUDIENCE", "ontology-api")
	t.Setenv("ONTO_OIDC_JWKS_URL", iamSrv.URL+"/jwks")
	t.Setenv("ONTO_IAM_URL", iamSrv.URL)
	t.Setenv("ONTO_DB_DSN", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, _, err := FromEnv(ctx); err == nil {
		t.Error("a service started that can never learn about revoked tokens")
	}
	t.Setenv("ONTO_IAM_SERVICE_TOKEN", "test-service-token-with-enough-length")
	if _, _, err := FromEnv(ctx); err != nil {
		t.Errorf("with the credential: %v", err)
	}
}
