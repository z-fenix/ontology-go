package iam

import (
	"net/http"
	"testing"
	"time"
)

func TestAutomationsGetATokenOfTheirOwn(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	svc.ServiceToken = testServiceToken
	ask := func(bearer, body string) apiReply {
		return callAPI(t, "POST", srv.URL+"/api/v1/iam/automation-token", bearer, body)
	}
	const escalate = `{"orgId":"default","ontology":"mro","automation":"escalate"}`

	for name, bearer := range map[string]string{"anonymous": "", "administrator": tokenFor(t, svc, "sys_admin")} {
		if got := ask(bearer, escalate); got.Status != http.StatusUnauthorized || got.Body["access_token"] != nil {
			t.Errorf("%s caller: HTTP %d, want 401", name, got.Status)
		}
	}

	got := ask(testServiceToken, escalate)
	raw, _ := got.Body["access_token"].(string)
	claims, res, err := svc.VerifyToken(t.Context(), raw)
	if got.Status != http.StatusOK || err != nil {
		t.Fatalf("HTTP %d %v, %v", got.Status, got.Body, err)
	}
	if got.Body["refresh_token"] != nil || time.Until(time.Unix(int64(claims["exp"].(float64)), 0)) > automationTokenTTL {
		t.Errorf("the token must expire within %s and not be renewable: %v", automationTokenTTL, claims)
	}
	if res.User.Username != "automate:escalate" || claims["actor_kind"] != "SERVICE" || claims["org_id"] != "default" {
		t.Errorf("token of %q (%v) in %v", res.User.Username, claims["actor_kind"], claims["org_id"])
	}
	if claims["scope"] != "ontology:read" {
		t.Errorf("scope %q, want ontology:read", claims["scope"])
	}
	if onts, _ := claims["allowed_ontologies"].([]any); len(onts) != 1 || onts[0] != "mro" {
		t.Errorf("ontologies %v, want only mro", claims["allowed_ontologies"])
	}
	for _, right := range []string{"groups", "roles", "markings"} {
		if held, _ := claims[right].([]any); len(held) != 0 {
			t.Errorf("%s: %v, want none", right, held)
		}
	}
	if clearance, _ := claims["clearance"].(string); clearance != "" {
		t.Errorf("clearance %q, want none", clearance)
	}

	for _, body := range []string{
		`{"orgId":"default","ontology":"mro"}`,
		`{"orgId":"default","automation":"escalate"}`,
		`{"orgId":"default","ontology":"mro","automation":"x y"}`,
		`{"orgId":"not valid!","ontology":"mro","automation":"escalate"}`,
	} {
		if got := ask(testServiceToken, body); got.Status != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d, want 400", body, got.Status)
		}
	}

	if err := store.UpsertOrganization(t.Context(), &Organization{ID: "closed", Name: "Closed", Status: OrgStatusSuspended}); err != nil {
		t.Fatal(err)
	}
	if got := ask(testServiceToken, `{"orgId":"closed","ontology":"mro","automation":"escalate"}`); got.Status != http.StatusForbidden || got.Body["access_token"] != nil {
		t.Errorf("suspended organization: HTTP %d %v, want 403", got.Status, got.Body)
	}
	for org, want := range map[string]string{"default": "SUCCESS", "closed": "DENIED"} {
		logs, err := store.ListAuditLogs(t.Context(), org, 100, "", "auth.automation_token")
		if err != nil || len(logs) != 1 || logs[0].Outcome != want || logs[0].TargetID != "automate:escalate" {
			t.Errorf("audit of %s: %+v, %v; want one %s", org, logs, err, want)
		}
	}
}
