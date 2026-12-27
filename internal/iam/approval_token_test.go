package iam

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

type fakeApproved map[string]ApprovedRequest // by organization/kind/ID

func (f fakeApproved) Approved(ctx context.Context, kind, id string) (*ApprovedRequest, error) {
	ar, ok := f[tenant.OrgFrom(ctx)+"/"+kind+"/"+id]
	if !ok {
		return nil, pgx.ErrNoRows
	}
	return &ar, nil
}

func TestApprovedRequestsGetATokenOfTheirRequester(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	svc.ServiceToken = testServiceToken
	now := time.Now()
	svc.Approvals = fakeApproved{
		"default/action/fresh":    {Ontology: "sales", Requester: "bob", DecidedBy: "alice", DecidedAt: now},
		"default/agent/fresh":     {Ontology: "sales", Requester: "bob", DecidedBy: "alice", DecidedAt: now},
		"default/workflow/fresh":  {Ontology: "sales", Requester: "bob", DecidedBy: "alice", DecidedAt: now},
		"default/scheduled/due":   {Ontology: "sales", Requester: "bob", DecidedAt: now},
		"default/action/by-agent": {Ontology: "mro", Requester: "bob", Agent: "agent:ontology-agent-delegator", DecidedBy: "alice", DecidedAt: now},
		"default/action/ungrant":  {Ontology: "sales", Requester: "bob", Agent: "agent:ontology-agent-delegator", DecidedBy: "alice", DecidedAt: now},
		"default/action/old":      {Ontology: "sales", Requester: "bob", DecidedBy: "alice", DecidedAt: now.Add(-time.Hour)},
		"default/action/stranger": {Ontology: "sales", Requester: "nobody", DecidedBy: "alice", DecidedAt: now},
		"acme/action/fresh":       {Ontology: "sales", Requester: "bob", DecidedBy: "alice", DecidedAt: now}, // bob is of another organization
	}
	ask := func(bearer, org, kind, id string) apiReply {
		return callAPI(t, "POST", srv.URL+"/api/v1/iam/approval-token", bearer, `{"orgId":"`+org+`","kind":"`+kind+`","approvalId":"`+id+`"}`)
	}

	for name, bearer := range map[string]string{"anonymous": "", "administrator": tokenFor(t, svc, "sys_admin")} {
		if got := ask(bearer, "default", "action", "fresh"); got.Status != http.StatusUnauthorized {
			t.Errorf("%s caller: HTTP %d, want 401", name, got.Status)
		}
	}
	for _, tc := range []struct {
		kind, id, ontology, agent string
		scopes                    []string
	}{
		{"action", "fresh", "sales", "", []string{"ontology:read"}},
		{"agent", "fresh", "sales", "", []string{"ontology:read", "ontology:write"}},
		{"workflow", "fresh", "sales", "", []string{"ontology:read", "ontology:write"}},
		{"scheduled", "due", "sales", "", []string{"ontology:read"}},
		{"action", "by-agent", "mro", "agent:ontology-agent-delegator", []string{"ontology:read"}},
	} {
		got := ask(testServiceToken, "default", tc.kind, tc.id)
		raw, _ := got.Body["access_token"].(string)
		claims, res, err := svc.VerifyToken(t.Context(), raw)
		if got.Status != http.StatusOK || err != nil {
			t.Errorf("%s %s: HTTP %d %v, %v", tc.kind, tc.id, got.Status, got.Body, err)
			continue
		}
		if got.Body["refresh_token"] != nil || time.Until(time.Unix(int64(claims["exp"].(float64)), 0)) > approvalTokenTTL {
			t.Errorf("%s %s: the token must expire within %s and not be renewable: %v", tc.kind, tc.id, approvalTokenTTL, claims)
		}
		act, _ := claims["act"].(map[string]any)
		agent, _ := act["sub"].(string)
		if res.User.Username != "bob" || agent != tc.agent {
			t.Errorf("%s %s: token of %q through %q, want bob through %q", tc.kind, tc.id, res.User.Username, agent, tc.agent)
		}
		if scopes, _ := claims["scope"].(string); !slices.Equal(strings.Fields(scopes), tc.scopes) {
			t.Errorf("%s %s: scope %q, want %v", tc.kind, tc.id, scopes, tc.scopes)
		}
		if onts, _ := claims["allowed_ontologies"].([]any); len(onts) != 1 || onts[0] != tc.ontology {
			t.Errorf("%s %s: ontologies %v, want only %s", tc.kind, tc.id, claims["allowed_ontologies"], tc.ontology)
		}
	}
	refused := func(org, id string) {
		t.Helper()
		if got := ask(testServiceToken, org, "action", id); got.Status != http.StatusForbidden || got.Body["access_token"] != nil {
			t.Errorf("%s %s: HTTP %d %v, want 403", org, id, got.Status, got.Body)
		}
	}
	refused("default", "undecided")
	refused("default", "old")
	refused("default", "stranger")
	refused("default", "ungrant")
	refused("acme", "fresh")
	if got := ask(testServiceToken, "default", "other", "fresh"); got.Status != http.StatusBadRequest {
		t.Errorf("unknown kind: HTTP %d, want 400", got.Status)
	}

	// The present state of the account decides, not that of the time of the request.
	bob, err := store.GetUserByUsername(t.Context(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	off := *bob
	off.Status = UserStatusDisabled
	if err := store.UpsertUser(t.Context(), &off); err != nil {
		t.Fatal(err)
	}
	refused("default", "fresh")

	logs, err := store.ListAuditLogs(t.Context(), "default", 100, "", "auth.approval_token")
	results := map[string]int{}
	for _, l := range logs {
		results[l.Outcome]++
	}
	if err != nil || results["SUCCESS"] != 5 || results["DENIED"] != 5 {
		t.Errorf("audit log: %v, %v, want 5 issued and 5 refused tokens", results, err)
	}
}

// A service client has no account; what it scheduled runs as long as it could sign in itself.
func TestScheduledActionsOfServiceClients(t *testing.T) {
	svc, _, srv, store := newTestIAM(t)
	svc.ServiceToken = testServiceToken
	svc.Approvals = fakeApproved{
		"default/scheduled/nightly": {Ontology: "sales", Requester: "client:nightly-job", DecidedAt: time.Now()},
		"acme/scheduled/nightly":    {Ontology: "sales", Requester: "client:nightly-job", DecidedAt: time.Now()},
	}
	job := Application{ClientID: "nightly-job", DisplayName: "Nightly job", OrgID: "default", ClientType: "CONFIDENTIAL", Enabled: true,
		GrantTypes: []string{GrantClientCredentials}, AllowedScopes: []string{"ontology:read", "ontology:write"}, AllowedOntologies: []string{"sales"}}
	ask := func(org string, change func(*Application)) apiReply {
		t.Helper()
		app := job
		if change != nil {
			change(&app)
		}
		if err := store.UpsertApplication(t.Context(), &app); err != nil {
			t.Fatal(err)
		}
		return callAPI(t, "POST", srv.URL+"/api/v1/iam/approval-token", testServiceToken, `{"orgId":"`+org+`","kind":"scheduled","approvalId":"nightly"}`)
	}

	got := ask("default", nil)
	raw, _ := got.Body["access_token"].(string)
	claims, res, err := svc.VerifyToken(t.Context(), raw)
	if got.Status != http.StatusOK || err != nil {
		t.Fatalf("HTTP %d %v, %v", got.Status, got.Body, err)
	}
	if res.User.Username != "client:nightly-job" || claims["actor_kind"] != "SERVICE" || claims["scope"] != "ontology:read" || claims["clearance"] != ClearanceInternal {
		t.Errorf("token of %q: %v", res.User.Username, claims)
	}
	for name, change := range map[string]func(*Application){
		"disabled":               func(a *Application) { a.Enabled = false },
		"grant type withdrawn":   func(a *Application) { a.GrantTypes = []string{GrantAuthorizationCode} },
		"ontology withdrawn":     func(a *Application) { a.AllowedOntologies = []string{"mro"} },
		"another organization's": func(a *Application) { a.OrgID = "acme" },
	} {
		if got := ask("default", change); got.Status != http.StatusForbidden || got.Body["access_token"] != nil {
			t.Errorf("%s: HTTP %d %v, want 403", name, got.Status, got.Body)
		}
	}
	if got := ask("acme", nil); got.Status != http.StatusForbidden {
		t.Errorf("a client of another organization: HTTP %d, want 403", got.Status)
	}
}
