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
				{"layer": "L8_CELL_MASKING", "status": "MASKED", "summary": "1 cell-masked property"},
			},
			"properties": []map[string]any{
				{"property": "contactEmail", "decision": "MASKED_ABAC", "maskMode": "EMAIL", "maskedByPolicy": "region == actor.attributes.region"},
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
	for _, want := range []string{"ADMIN_TRACE", "L4_RESTRICTED_VIEW", "L8_CELL_MASKING", "MASKED_ABAC", "contactEmail", "closeOrder"} {
		if !strings.Contains(got, want) {
			t.Fatalf("unexpected explain output missing %q: %s", want, got)
		}
	}
}

func TestOntoctlSecurityProvenance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/ontologies/mro/objects/WorkOrder/WO-1/provenance" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ontology":        "mro",
			"ontologyVersion": 4,
			"objectType":      "WorkOrder",
			"pk":              "WO-1",
			"version":         2,
			"properties": map[string]any{
				"summary": map[string]any{
					"source":    "ACTION",
					"actor":     "alice",
					"actionRid": "ri.action.run.1",
					"updatedAt": "2026-04-01T10:00:00Z",
				},
			},
		})
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	cmd := newRootCmd(&out, &errBuf)
	cmd.SetArgs([]string{
		"security", "provenance",
		"--query-url", srv.URL,
		"--ontology", "mro",
		"--type", "WorkOrder",
		"--pk", "WO-1",
		"--actor", "alice",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl security provenance: %v", err)
	}
	got := out.String()
	for _, want := range []string{"Provenance WorkOrder/WO-1 (v4)", "summary", "source=ACTION", "alice"} {
		if !strings.Contains(got, want) {
			t.Fatalf("unexpected provenance output missing %q: %s", want, got)
		}
	}
}
