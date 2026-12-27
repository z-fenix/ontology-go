package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlSecurityExplain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/ontologies/mro/security/explain" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mode":          "ADMIN_TRACE",
			"ontology":      "mro",
			"subjectUserId": req["userId"],
			"objectType":    req["objectType"],
			"pk":            req["pk"],
			"visible":       false,
			"layers": []map[string]any{
				{"layer": "L1_TENANT_ORG", "status": "ALLOW", "summary": "Object exists in org default"},
				{"layer": "L4_RESTRICTED_VIEW", "status": "DENY", "summary": "Filtered by RestrictedView", "remediation": "Align baseAirport"},
			},
			"actions": []map[string]any{
				{"actionType": "closeOrder", "allowed": false, "reasons": []string{"Missing editor relation"}},
			},
		})
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	cmd := newRootCmd(&out, &errBuf)
	cmd.SetArgs([]string{
		"security", "explain",
		"--query-url", srv.URL,
		"--ontology", "mro",
		"--type", "WorkOrder",
		"--pk", "WO-1",
		"--user", "bob",
		"--action", "closeOrder",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl security explain: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "ADMIN_TRACE") || !strings.Contains(got, "L4_RESTRICTED_VIEW") || !strings.Contains(got, "closeOrder") {
		t.Fatalf("unexpected explain output: %s", got)
	}
}
