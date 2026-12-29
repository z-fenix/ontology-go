package iam

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const grantsPath = "/api/v1/iam/service-principal-grants"

func addServiceAccount(t *testing.T, svc *Service, orgID, id, username, kind string) {
	t.Helper()
	if err := svc.Store.UpsertUser(context.Background(), &User{ID: id, OrgID: orgID, Username: username, DisplayName: username, Kind: kind, Status: UserStatusActive}); err != nil {
		t.Fatal(err)
	}
}

func decodeInto[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return v
}

func listGrants(t *testing.T, h http.Handler, token, query string) []ServicePrincipalGrant {
	t.Helper()
	rec := doIAMReq(h, http.MethodGet, grantsPath+query, token, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	return decodeInto[struct{ Grants []ServicePrincipalGrant }](t, rec).Grants
}

func TestServicePrincipalGrants(t *testing.T) {
	svc, h, admin, _ := setupSecurityGovTestServer(t)
	addServiceAccount(t, svc, "default", "usr-check", "svc-check", "SERVICE")
	addServiceAccount(t, svc, "default", "usr-person", "person", "USER")
	addServiceAccount(t, svc, "other", "usr-foreign", "svc-foreign", "SERVICE")

	for name, body := range map[string]map[string]any{
		"no ontology":          {"principalId": "svc-check"},
		"no account":           {"ontology": "finance"},
		"unknown account":      {"ontology": "finance", "principalId": "svc-nobody"},
		"a person":             {"ontology": "finance", "principalId": "person"},
		"another organization": {"ontology": "finance", "principalId": "svc-foreign"},
	} {
		if rec := doIAMReq(h, http.MethodPost, grantsPath, admin, "", body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_SERVICE_PRINCIPAL_GRANT") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	rec := doIAMReq(h, http.MethodPost, grantsPath, admin, "", map[string]any{"ontology": "finance", "principalId": "svc-check", "description": "duplicates"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("grant: %d %s", rec.Code, rec.Body)
	}
	grant := decodeInto[struct{ Grant ServicePrincipalGrant }](t, rec).Grant
	if grant.PrincipalID != "usr-check" || grant.Ontology != "finance" || grant.OrgID != "default" || grant.GrantedBy != "alice" {
		t.Errorf("grant %+v", grant)
	}
	again := decodeInto[struct{ Grant ServicePrincipalGrant }](t, doIAMReq(h, http.MethodPost, grantsPath, admin, "", map[string]any{"ontology": "finance", "principalId": "usr-check"})).Grant
	if again.ID != grant.ID || len(listGrants(t, h, admin, "")) != 1 {
		t.Errorf("a second grant of the same account: %+v", again)
	}
	if len(listGrants(t, h, admin, "?ontology=finance")) != 1 || len(listGrants(t, h, admin, "?ontology=mro")) != 0 {
		t.Error("the filter by ontology does not work")
	}

	if rec := doIAMReq(h, http.MethodDelete, grantsPath+"/spg_unknown", admin, "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("revoke an unknown grant: %d", rec.Code)
	}
	if rec := doIAMReq(h, http.MethodDelete, grantsPath+"/"+grant.ID, admin, "", nil); rec.Code != http.StatusOK || len(listGrants(t, h, admin, "")) != 0 {
		t.Errorf("revoke: %d %s", rec.Code, rec.Body)
	}
	entries, err := svc.Store.ListAuditLogs(context.Background(), "default", 100, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "service_principal_grant.") {
			actions = append(actions, e.Action)
		}
	}
	slices.Sort(actions)
	if want := []string{"service_principal_grant.grant", "service_principal_grant.grant", "service_principal_grant.revoke"}; !slices.Equal(actions, want) {
		t.Errorf("audit log has %v, want %v", actions, want)
	}
}

func TestServicePrincipalGrantsAreForAdministrators(t *testing.T) {
	svc, h, _, _ := setupSecurityGovTestServer(t)
	addServiceAccount(t, svc, "default", "usr-dev", "dev", "USER")
	id, err := svc.ResolveIdentity(context.Background(), "usr-dev")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := svc.IssueTokens(context.Background(), id, IssueOptions{ClientID: "ontology-console", Scopes: []string{"openid", "iam:admin", "ontology:read", "ontology:write"}})
	if err != nil {
		t.Fatal(err)
	}
	for method, path := range map[string]string{http.MethodGet: grantsPath, http.MethodPost: grantsPath, http.MethodDelete: grantsPath + "/spg_1"} {
		if rec := doIAMReq(h, method, path, tok.AccessToken, "", map[string]any{"ontology": "finance", "principalId": "svc-check"}); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", method, rec.Code)
		}
	}
}

func TestServicePrincipalGrantNeedsASecondAdministratorWhenRequired(t *testing.T) {
	svc, h, first, second := setupSecurityGovTestServer(t)
	addServiceAccount(t, svc, "default", "usr-check", "svc-check", "SERVICE")
	addServiceAccount(t, svc, "default", "usr-old", "svc-old", "SERVICE")
	old := decodeInto[struct{ Grant ServicePrincipalGrant }](t, doIAMReq(h, http.MethodPost, grantsPath, first, "", map[string]any{"ontology": "finance", "principalId": "svc-old"})).Grant
	const reason = "invoice numbers have to be unique across units"
	if rec := doIAMReq(h, http.MethodPut, "/api/v1/iam/security/governance/policy", first, reason, map[string]any{"requireDualApprovalForSecurity": true, "justification": reason}); rec.Code != http.StatusOK {
		t.Fatalf("policy: %d %s", rec.Code, rec.Body)
	}

	body := map[string]any{"ontology": "finance", "principalId": "svc-check"}
	if rec := doIAMReq(h, http.MethodPost, grantsPath, first, "", body); rec.Code != http.StatusPreconditionRequired {
		t.Errorf("without a reason: %d %s", rec.Code, rec.Body)
	}
	body["justification"] = reason
	rec := doIAMReq(h, http.MethodPost, grantsPath, first, "", body)
	if rec.Code != http.StatusAccepted || len(listGrants(t, h, first, "")) != 1 {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	cr := decodeInto[struct{ ChangeRequest SecurityChangeRequest }](t, rec).ChangeRequest
	decide := "/api/v1/iam/security/change-requests/" + cr.ID + "/decide"
	if rec := doIAMReq(h, http.MethodPost, decide, first, "", map[string]any{"approve": true, "note": "mine"}); rec.Code != http.StatusForbidden || cr.ChangeKind != SecChangeServicePrincipalGrant {
		t.Errorf("approval by the requester: %d %s", rec.Code, rec.Body)
	}
	if rec := doIAMReq(h, http.MethodPost, decide, second, "", map[string]any{"approve": true, "note": "checked"}); rec.Code != http.StatusOK || len(listGrants(t, h, first, "")) != 2 {
		t.Errorf("approval: %d %s", rec.Code, rec.Body)
	}
	// Taking the right away has to work at once.
	if rec := doIAMReq(h, http.MethodDelete, grantsPath+"/"+old.ID, first, "", nil); rec.Code != http.StatusOK || len(listGrants(t, h, first, "")) != 1 {
		t.Errorf("revoke: %d %s", rec.Code, rec.Body)
	}
}
