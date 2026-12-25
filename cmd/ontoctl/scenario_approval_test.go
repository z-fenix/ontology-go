package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScenarioAndApprovalDelegationCLI(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/fork"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"scenarioId": "ri.scenario.child-1", "parentScenarioId": "ri.scenario.parent-1",
				"name": "Fork A", "status": "OPEN",
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/rebase"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rebasedObjects": 2, "fastForwardedProperties": 3, "resolvedConflicts": 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/approvals/delegations":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "del_1234", "delegatorId": "alice", "delegateId": "bob", "status": "ACTIVE",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/approvals/delegations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"delegations": []map[string]any{{
					"id": "del_1234", "delegatorId": "alice", "delegateId": "bob", "status": "ACTIVE",
					"startsAt": "2026-06-01T00:00:00Z", "endsAt": "2026-06-08T00:00:00Z", "reason": "PTO",
				}},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/approvals/delegations/del_1234":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "del_1234", "status": "REVOKED"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		cmd := newRootCmd(&out, &errOut)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errOut.String())
		}
		return out.String()
	}

	out := run("scenario", "fork", "ri.scenario.parent-1", "--action-url", srv.URL, "--ontology", "mro", "--name", "Fork A", "--actor", "alice")
	if !strings.Contains(out, "ri.scenario.child-1") {
		t.Fatalf("unexpected fork output: %s", out)
	}
	out = run("scenario", "rebase", "ri.scenario.parent-1", "--action-url", srv.URL, "--ontology", "mro", "--actor", "alice")
	if !strings.Contains(out, "rebasedObjects=2") {
		t.Fatalf("unexpected rebase output: %s", out)
	}
	out = run("approval", "delegation", "create", "--action-url", srv.URL, "--delegate", "bob", "--reason", "PTO", "--actor", "alice")
	if !strings.Contains(out, "del_1234") {
		t.Fatalf("unexpected delegation create output: %s", out)
	}
	out = run("approval", "delegation", "list", "--action-url", srv.URL, "--actor", "alice")
	if !strings.Contains(out, "del_1234") || !strings.Contains(out, "PTO") {
		t.Fatalf("unexpected delegation list output: %s", out)
	}
	out = run("approval", "delegation", "revoke", "del_1234", "--action-url", srv.URL, "--actor", "alice")
	if !strings.Contains(out, "Revoked approval delegation del_1234") {
		t.Fatalf("unexpected delegation revoke output: %s", out)
	}
	if len(seen) != 5 {
		t.Fatalf("expected 5 HTTP calls, got %v", seen)
	}
}
