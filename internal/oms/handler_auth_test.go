package oms

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/auth"
)

// Without configured owner groups only platform administrators own the ontology.
func TestOwnerRoutesWithoutConfiguredGroups(t *testing.T) {
	for _, groups := range [][]string{nil, {}, {" "}} {
		srv := httptest.NewServer(NewHandler(nil, nil, auth.HeaderAuthenticator{}, groups).Routes())
		for member, want := range map[string]int{"": http.StatusForbidden, "approvers": http.StatusForbidden,
			"sys_admin": http.StatusBadRequest, "platform_admin": http.StatusBadRequest} { // 400: allowed, but the body is invalid
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/versions", strings.NewReader(`not json`))
			req.Header.Set("X-Actor", "bob")
			req.Header.Set("X-Actor-Groups", member)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("owner groups %q, member of %q: %d, want %d", groups, member, resp.StatusCode, want)
			}
		}
		srv.Close()
	}
}

// Only rejection paths are exercised: they must short-circuit before the (nil) service is used.
func TestHandlerAuthentication(t *testing.T) {
	h := NewHandler(nil, nil, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	do := func(method, path, actor string) int {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(`{}`))
		if actor != "" {
			req.Header.Set("X-Actor", actor)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	cases := []struct {
		method, path, actor string
		want                int
	}{
		{http.MethodGet, "/healthz", "", http.StatusOK},
		{http.MethodPost, "/api/v1/ontologies/mro/versions", "", http.StatusUnauthorized},
		{http.MethodPost, "/api/v1/ontologies/mro/versions", "bob", http.StatusForbidden},
		{http.MethodPost, "/api/v1/ontologies/mro/versions/1/activate", "bob", http.StatusForbidden},
		{http.MethodGet, "/api/v1/ontologies/mro/compiled", "", http.StatusUnauthorized},
		{http.MethodDelete, "/api/v1/ontologies/mro/branches/x", "bob", http.StatusForbidden},
		{http.MethodPost, "/api/v1/ontologies/mro/branches/x/merge", "bob", http.StatusForbidden},
	}
	for _, c := range cases {
		if got := do(c.method, c.path, c.actor); got != c.want {
			t.Errorf("%s %s (actor %q) = %d, want %d", c.method, c.path, c.actor, got, c.want)
		}
	}
}

// Every route that changes something needs an owner, and so do the reads that return source rows,
// rejected records or secret metadata. Other routes must be listed here as open, with the reason.
func TestRoutesThatNeedAnOwner(t *testing.T) {
	const ont = "/api/v1/ontologies/{ont}"
	ownerReads := map[string]bool{
		"/api/v1/finops/summary":        true,
		"/api/v1/finops/budgets":        true,
		"/api/v1/finops/budgets/alerts": true,
		"/api/v1/secrets/":              true, "/api/v1/secrets/audit": true,
		"/api/v1/portal/workspaces":      true,
		"/api/v1/notifications/channels": true, "/api/v1/notifications/deliveries": true,
		ont + "/pipelines/quarantine": true, ont + "/writeback/dlq": true, ont + "/writeback/drift-reports": true, ont + "/event-subscriptions/dlq": true, ont + "/automations/dlq": true,
		ont + "/ingest/receipts": true,
		ont + "/gitops/config":   true,
	}
	computeOnly := map[string]bool{ // POST carries the question; nothing is stored and no rows are returned
		"/api/v1/packages/export": true, "/api/v1/packages/inspect": true, "/api/v1/packages/plan": true,
		"/api/v1/security/egress/check":    true,
		ont + "/sdkApps/{appId}/generate":  true,
		ont + "/code-rules/{rule}/preview": true, ont + "/versions/{v}/impact": true, ont + "/impact": true, ont + "/diff/impact": true,
		ont + "/branches/{branch}/validate": true,
	}
	callerOwnState := map[string]bool{ // mutates only principalFrom(r).ID's personal inbox read flags or preferences
		"/api/v1/notifications/inbox/read-all":  true,
		"/api/v1/notifications/inbox/{id}/read": true,
		"/api/v1/notifications/preferences":     true,
	}
	hmacAuthenticated := map[string]bool{ // authenticated by per-connector/per-ontology HMAC-SHA256 signature (tested in ingest_push_test.go & gate10_migration_gitops_test.go)
		"/api/v1/ingest/{ont}/{objectType}": true,
		ont + "/gitops/webhook":             true,
	}
	runnerTokenOnly := map[string]bool{ // refuses every user, owners included (tested in pipeline_egress_test.go)
		"/internal/pipelines/egress/check": true,
	}

	routes := NewHandler(nil, nil, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes()
	status := func(method, path, group string) (code int) {
		defer func() {
			if recover() != nil { // admitted: the handler reached the missing service
				code = http.StatusOK
			}
		}()
		req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		req.Header.Set("X-Actor", "bob")
		req.Header.Set("X-Actor-Groups", group)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code
	}
	checked := 0
	err := chi.Walk(routes.(chi.Routes), func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		read := method == http.MethodGet
		if read && !ownerReads[pattern] || !read && (computeOnly[pattern] || callerOwnState[pattern] || hmacAuthenticated[pattern] || runnerTokenOnly[pattern]) {
			return nil
		}
		checked++
		path := regexp.MustCompile(`\{\w+\}`).ReplaceAllString(pattern, "x")
		if got := status(method, path, "staff"); got != http.StatusForbidden {
			t.Errorf("%s %s as a member of staff = %d, want 403", method, pattern, got)
		}
		if got := status(method, path, "onto-owners"); got == http.StatusForbidden {
			t.Errorf("%s %s refuses an owner", method, pattern)
		}
		return nil
	})
	if err != nil || checked < 35 {
		t.Fatalf("checked %d routes: %v", checked, err)
	}
}
