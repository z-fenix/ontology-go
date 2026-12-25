package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/audit"
)

func TestHealthCLICircuitOverrideAndStatus(t *testing.T) {
	var gotMethod, gotPath, gotJust string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotJust = r.Header.Get(audit.HeaderJustification)
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/health/circuit-override") {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"override": map[string]any{
					"id":         "hcov_test123",
					"objectType": "InventoryPosition",
					"expiresAt":  "2026-12-25T05:00:00Z",
				},
				"checkpointId":   "ckev_test456",
				"reopenedEvents": 2,
			})
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/health") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology":       "supply_chain",
				"overallStatus":  "UNHEALTHY",
				"circuitOpen":    true,
				"healthyCount":   2,
				"warningCount":   0,
				"unhealthyCount": 1,
				"objects": []map[string]any{
					{
						"objectType":  "InventoryPosition",
						"status":      "UNHEALTHY",
						"circuitOpen": true,
						"checks": []map[string]any{
							{
								"checkName":   "numericBounds:onHandQty",
								"checkKind":   "NUMERIC_BOUNDS",
								"status":      "UNHEALTHY",
								"onFailure":   "BLOCK_DOWNSTREAM",
								"circuitOpen": true,
							},
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	root := newRootCmd(&stdout, &stderr)
	root.SetArgs([]string{
		"health", "circuit-override",
		"--oms-url", srv.URL,
		"--ontology", "supply_chain",
		"--object-type", "InventoryPosition",
		"--check", "numericBounds:onHandQty",
		"--target-kind", "PIPELINE",
		"--justification", "Emergency month-end reconciliation verified with ERP owner",
		"--actor", "admin:sys_admin",
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("health circuit-override failed: %v (stderr=%s)", err, stderr.String())
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/ontologies/supply_chain/health/circuit-override" {
		t.Fatalf("unexpected request %s %s", gotMethod, gotPath)
	}
	if gotJust != "Emergency month-end reconciliation verified with ERP owner" {
		t.Fatalf("missing X-Justification header: %q", gotJust)
	}
	if gotBody["objectType"] != "InventoryPosition" || gotBody["targetKind"] != "PIPELINE" {
		t.Fatalf("unexpected override payload: %+v", gotBody)
	}
	if !strings.Contains(stdout.String(), "hcov_test123") || !strings.Contains(stdout.String(), "ckev_test456") {
		t.Fatalf("unexpected output: %s", stdout.String())
	}

	stdout.Reset()
	root2 := newRootCmd(&stdout, &stderr)
	root2.SetArgs([]string{
		"health", "status",
		"--oms-url", srv.URL,
		"--ontology", "supply_chain",
		"--actor", "admin:sys_admin",
	})
	if err := root2.Execute(); err != nil {
		t.Fatalf("health status failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "CircuitOpen: true") || !strings.Contains(stdout.String(), "BLOCK_DOWNSTREAM") {
		t.Fatalf("unexpected health status output: %s", stdout.String())
	}
}
