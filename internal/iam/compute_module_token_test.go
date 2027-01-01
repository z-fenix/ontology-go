package iam

import (
	"net/http"
	"testing"
	"time"
)

func TestComputeModuleTokenIssuanceAndRevocation(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	svc.ServiceToken = testServiceToken
	ask := func(bearer, body string) apiReply {
		return callAPI(t, "POST", srv.URL+"/api/v1/iam/compute-module-token", bearer, body)
	}

	// Create an active SERVICE principal and a normal HUMAN user.
	svcUser := &User{
		ID:          "svc_solver",
		OrgID:       "default",
		Username:    "svc-solver",
		DisplayName: "Optimization Solver Service",
		Kind:        "SERVICE",
		Status:      UserStatusActive,
		Clearance:   "INTERNAL",
	}
	if err := store.UpsertUser(t.Context(), svcUser); err != nil {
		t.Fatal(err)
	}
	humanUser := &User{
		ID:          "usr_human",
		OrgID:       "default",
		Username:    "human-user",
		DisplayName: "Human",
		Kind:        "HUMAN",
		Status:      UserStatusActive,
	}
	if err := store.UpsertUser(t.Context(), humanUser); err != nil {
		t.Fatal(err)
	}

	const payload = `{"orgId":"default","ontology":"mro","principalId":"svc_solver","moduleName":"route-optimizer"}`

	// Unauthorized callers must be rejected.
	for name, bearer := range map[string]string{"anonymous": "", "admin": tokenFor(t, svc, "sys_admin")} {
		if got := ask(bearer, payload); got.Status != http.StatusUnauthorized {
			t.Errorf("%s caller: HTTP %d, want 401", name, got.Status)
		}
	}

	// Human account must be rejected with 403 PRINCIPAL_INACTIVE.
	if got := ask(testServiceToken, `{"orgId":"default","ontology":"mro","principalId":"usr_human","moduleName":"route-optimizer"}`); got.Status != http.StatusForbidden || got.Body["errorCode"] != "PRINCIPAL_INACTIVE" {
		t.Fatalf("human principal: HTTP %d %v, want 403 PRINCIPAL_INACTIVE", got.Status, got.Body)
	}

	// Service account without an ontology service principal grant must be rejected with 403 SERVICE_PRINCIPAL_NOT_GRANTED.
	if got := ask(testServiceToken, payload); got.Status != http.StatusForbidden || got.Body["errorCode"] != "SERVICE_PRINCIPAL_NOT_GRANTED" {
		t.Fatalf("ungranted service principal: HTTP %d %v, want 403 SERVICE_PRINCIPAL_NOT_GRANTED", got.Status, got.Body)
	}

	// Grant the service principal to ontology "mro".
	grant, err := svc.servicePrincipalGrantStore().SaveServicePrincipalGrant(t.Context(), ServicePrincipalGrant{
		OrgID:       "default",
		Ontology:    "mro",
		PrincipalID: svcUser.ID,
		GrantedBy:   "sys_admin",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Now issuance succeeds with a non-renewable <=15m RS256 JWT scoped to mro.
	got := ask(testServiceToken, payload)
	if got.Status != http.StatusOK {
		t.Fatalf("granted service principal: HTTP %d %v, want 200", got.Status, got.Body)
	}
	raw, _ := got.Body["access_token"].(string)
	if raw == "" || got.Body["refresh_token"] != nil {
		t.Fatalf("expected access_token without refresh_token: %v", got.Body)
	}
	claims, res, err := svc.VerifyToken(t.Context(), raw)
	if err != nil {
		t.Fatalf("VerifyToken: %v", err)
	}
	if res.User.ID != svcUser.ID || claims["actor_kind"] != "SERVICE" || claims["org_id"] != "default" {
		t.Errorf("unexpected claims: user=%s kind=%v org=%v", res.User.ID, claims["actor_kind"], claims["org_id"])
	}
	if ttl := time.Until(time.Unix(int64(claims["exp"].(float64)), 0)); ttl <= 0 || ttl > computeModuleTokenTTL+5*time.Second {
		t.Errorf("token TTL %v outside (0, %v]", ttl, computeModuleTokenTTL)
	}
	if onts, _ := claims["allowed_ontologies"].([]any); len(onts) != 1 || onts[0] != "mro" {
		t.Errorf("allowed_ontologies = %v, want [mro]", claims["allowed_ontologies"])
	}
	if claims["clearance"] != "INTERNAL" {
		t.Errorf("clearance = %v, want INTERNAL", claims["clearance"])
	}

	// Deactivating the service principal immediately stops issuance.
	svcUser.Status = UserStatusDisabled
	if err := store.UpsertUser(t.Context(), svcUser); err != nil {
		t.Fatal(err)
	}
	if got := ask(testServiceToken, payload); got.Status != http.StatusForbidden || got.Body["errorCode"] != "PRINCIPAL_INACTIVE" {
		t.Fatalf("disabled service principal: HTTP %d %v, want 403 PRINCIPAL_INACTIVE", got.Status, got.Body)
	}

	// Re-activate principal and revoke grant -> must deny with SERVICE_PRINCIPAL_NOT_GRANTED.
	svcUser.Status = UserStatusActive
	if err := store.UpsertUser(t.Context(), svcUser); err != nil {
		t.Fatal(err)
	}
	if err := svc.servicePrincipalGrantStore().DeleteServicePrincipalGrant(t.Context(), "default", grant.ID); err != nil {
		t.Fatal(err)
	}
	if got := ask(testServiceToken, payload); got.Status != http.StatusForbidden || got.Body["errorCode"] != "SERVICE_PRINCIPAL_NOT_GRANTED" {
		t.Fatalf("revoked grant: HTTP %d %v, want 403 SERVICE_PRINCIPAL_NOT_GRANTED", got.Status, got.Body)
	}

	// Audit entries must record auth.compute_module_token outcomes.
	logs, err := store.ListAuditLogs(t.Context(), "default", 50, "", "auth.compute_module_token")
	if err != nil || len(logs) < 4 {
		t.Fatalf("audit logs = %d, err = %v", len(logs), err)
	}
}
