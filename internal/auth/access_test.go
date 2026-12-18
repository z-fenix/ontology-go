package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
)

func TestTokenScopesAndOntologiesLimitRequests(t *testing.T) {
	f := setup(t)
	authn := &BearerAuthenticator{Verifier: f.v, EnforceScopes: true}
	status := func(a Authenticator, claims map[string]any, method, path string) int {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+sign(t, "RS256", "r1", f.rsa, f.claims(claims)))
		if _, err := a.Authenticate(r); err != nil {
			return apperr.As(err).HTTPStatus
		}
		return http.StatusOK
	}
	scope := func(s string) map[string]any { return map[string]any{"scope": s} }
	const (
		ok     = http.StatusOK
		denied = http.StatusForbidden
		ont    = "/api/v1/ontologies/mro"
	)
	for _, tc := range []struct {
		scope, method, path string
		want                int
	}{
		{"openid", "GET", ont + "/objects/Aircraft/B-1", denied},
		{"ontology:write", "GET", ont + "/objects/Aircraft/B-1", denied},
		{"ontology:read", "GET", ont + "/objects/Aircraft/B-1", ok},
		{"ontology:read", "POST", ont + "/objects/Aircraft/search", ok},
		{"ontology:read", "POST", ont + "/objects/Aircraft/search/semantic", ok},
		{"ontology:read", "POST", ont + "/objectSets/", ok},
		{"ontology:read", "POST", ont + "/functions/fleetHealth/execute", ok},
		{"ontology:read", "POST", ont + "/actions/groundAircraft/validate", ok},
		{"ontology:read", "POST", ont + "/actions/groundAircraft/apply", denied},
		{"ontology:read", "POST", ont + "/approvals/a1/approve", denied},
		{"ontology:read", "POST", ont + "/scenarios", denied},
		{"ontology:read", "POST", "/api/v1/packages/export", ok},
		{"ontology:read", "POST", "/api/workbench/recon/export", denied}, // delivers the report
		{"ontology:read", "POST", ont + "/versions", denied},
		{"ontology:read", "PUT", "/api/v1/secrets/search", denied},
		{"ontology:read", "DELETE", ont + "/runtimes/execute", denied},
		{"ontology:read ontology:write", "POST", ont + "/actions/groundAircraft/apply", ok},
		{"ontology:read", "POST", "/graphql", ok}, // the backends check each mutation
		{"ontology:read", "POST", "/api/v1/agent/sessions", denied},
		{"ontology:read agent:execute", "POST", "/api/v1/agent/sessions", ok},
		{"ontology:read agent:execute", "POST", ont + "/actions/groundAircraft/apply", denied},
		{"ontology:read", "POST", "/api/v1/agent/logic/mro/triage/execute", ok},
		{"mcp:read", "POST", "/mcp", ok}, // the MCP server has its own scopes
	} {
		if got := status(authn, scope(tc.scope), tc.method, tc.path); got != tc.want {
			t.Errorf("scope %q %s %s: %d, want %d", tc.scope, tc.method, tc.path, got, tc.want)
		}
	}

	// Tokens of an external identity provider carry no platform scopes; their ontologies are still checked.
	external := &BearerAuthenticator{Verifier: f.v}
	if got := status(external, nil, "POST", ont+"/actions/x/apply"); got != ok {
		t.Errorf("external provider: %d", got)
	}
	limited := map[string]any{"allowed_ontologies": []string{"supply_chain"}}
	for path, want := range map[string]int{
		ont + "/objects/Aircraft/B-1":                 denied,
		"/api/v1/ontologies/mro":                      denied,
		"/api/v1/ontologies/m%72o/objects/Aircraft/1": denied,
		"/api/v1/agent/logic/mro/triage/execute":      denied,
		"/api/v1/ontologies/supply_chain/compiled":    ok,
		"/api/v1/ontologies":                          ok,
	} {
		if got := status(external, limited, "GET", path); got != want {
			t.Errorf("token limited to supply_chain, %s: %d, want %d", path, got, want)
		}
	}
	for name, v := range map[string]any{"empty": []string{}, "malformed": 42} {
		if got := status(external, map[string]any{"allowed_ontologies": v}, "GET", ont+"/compiled"); got != denied {
			t.Errorf("%s allowed_ontologies: %d", name, got)
		}
	}
}

func TestPersonalAccessTokenScopesAreEnforced(t *testing.T) {
	iamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"active": true, "username": "ci_bot", "claims": map[string]any{"scope": "ontology:read"}})
	}))
	defer iamSrv.Close()
	a := &BearerAuthenticator{Policy: &RuntimePolicy{IAMURL: iamSrv.URL, HTTP: iamSrv.Client(), patCache: map[string]cachedPAT{}}, EnforceScopes: true}
	for method, want := range map[string]bool{"GET": true, "DELETE": false} {
		r := httptest.NewRequest(method, "/api/v1/ontologies/mro/versions", nil)
		r.Header.Set("Authorization", "Bearer onto_pat_x")
		if _, err := a.Authenticate(r); (err == nil) != want {
			t.Errorf("%s with a read-only token: err = %v", method, err)
		}
	}
}
