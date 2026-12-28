package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEventsCLICommands(t *testing.T) {
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/supply/event-subscriptions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology": "supply",
				"subscriptions": []map[string]any{{
					"apiName":        "apacAlerts",
					"objectType":     "SupplyAlert",
					"principalId":    "svc-apac-ops",
					"targetKind":     "webhook",
					"targetRef":      "apacOpsWebhook",
					"events":         []string{"ADDED", "MODIFIED", "REMOVED"},
					"lag":            0,
					"deliveredCount": 12,
					"droppedCount":   3,
					"pendingDlq":     1,
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/supply/event-subscriptions/dlq":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entries": []map[string]any{{
					"id":               42,
					"subscriptionName": "apacAlerts",
					"objectType":       "SupplyAlert",
					"pk":               "AL-9",
					"principalId":      "svc-apac-ops",
					"status":           "PENDING",
					"attempts":         1,
					"lastError":        "HTTP 503",
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/supply/event-subscriptions/dlq/42/replay":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "DROPPED_UNAUTHORIZED",
				"entry": map[string]any{
					"id":               42,
					"subscriptionName": "apacAlerts",
					"objectType":       "SupplyAlert",
					"pk":               "AL-9",
					"status":           "DROPPED_UNAUTHORIZED",
					"lastError":        "dropped on replay: principal no longer authorized",
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/supply/event-subscriptions/dlq/42/discard":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "DISCARDED",
				"entry":  map[string]any{"id": 42, "status": "DISCARDED"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"events", "list", "--server", srv.URL, "--ontology", "supply", "--actor", "alice"}, "apacAlerts"},
		{[]string{"events", "dlq", "--server", srv.URL, "--ontology", "supply", "--status", "PENDING", "--actor", "alice"}, "AL-9"},
		{[]string{"events", "replay", "42", "--server", srv.URL, "--ontology", "supply", "--actor", "alice"}, "DROPPED_UNAUTHORIZED"},
		{[]string{"events", "discard", "42", "--server", srv.URL, "--ontology", "supply", "--actor", "alice"}, "DISCARDED"},
	} {
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(tc.args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("args %v failed: %v (stderr=%s)", tc.args, err, errBuf.String())
		}
		if !strings.Contains(out.String(), tc.want) {
			t.Fatalf("args %v output %q missing %q", tc.args, out.String(), tc.want)
		}
	}
	if len(seenPaths) != 4 {
		t.Fatalf("expected 4 OMS calls, got %v", seenPaths)
	}
}
