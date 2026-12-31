package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEventsSchemaAndQuarantineCLICommands(t *testing.T) {
	var seen []string
	var lastReplayBody map[string]any
	var lastDiscardBody map[string]any
	var lastPurpose string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		if p := r.Header.Get("X-Onto-Purpose"); p != "" {
			lastPurpose = p
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/event-subscriptions/order_ce/schema":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology":       "mro",
				"subscription":   "order_ce",
				"objectType":     "WorkOrder",
				"principalId":    "svc-order",
				"envelope":       "cloudevents_1_0",
				"readableFields": []string{"orderId", "status"},
				"omittedFields":  []string{"costSecret"},
				"schema": map[string]any{
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"type":    "object",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/quarantine":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology": "mro",
				"total":    1,
				"items": []map[string]any{{
					"id":             "sq_1",
					"source":         "indexer",
					"objectType":     "WorkOrder",
					"rowPk":          "WO-9",
					"status":         "QUARANTINED",
					"redactedFields": []string{"costSecret"},
					"failureReason":  "invalid state transition",
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/quarantine/sq_1/replay":
			_ = json.NewDecoder(r.Body).Decode(&lastReplayBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item": map[string]any{
					"id":              "sq_1",
					"source":          "indexer",
					"objectType":      "WorkOrder",
					"rowPk":           "WO-9",
					"status":          "REPLAYED",
					"replayedVersion": 2,
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/quarantine/sq_2/discard":
			_ = json.NewDecoder(r.Body).Decode(&lastDiscardBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"item": map[string]any{
					"id":         "sq_2",
					"source":     "pipeline",
					"objectType": "WorkOrder",
					"rowPk":      "WO-10",
					"status":     "DISCARDED",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	// 1. ontoctl events schema --schema-only
	schemaOut := run("events", "schema", "order_ce", "--server", srv.URL, "--ontology", "mro", "--schema-only")
	if !strings.Contains(schemaOut, "https://json-schema.org/draft/2020-12/schema") {
		t.Fatalf("unexpected events schema output: %s", schemaOut)
	}

	// 2. ontoctl quarantine list
	listOut := run("quarantine", "list", "--server", srv.URL, "--ontology", "mro", "--source", "indexer", "--purpose", "OPS_TRIAGE")
	if !strings.Contains(listOut, "sq_1") || !strings.Contains(listOut, "costSecret") {
		t.Fatalf("unexpected quarantine list output: %s", listOut)
	}
	if lastPurpose != "OPS_TRIAGE" {
		t.Fatalf("expected X-Onto-Purpose header OPS_TRIAGE, got %q", lastPurpose)
	}

	// 3. ontoctl quarantine replay
	replayOut := run("quarantine", "replay", "sq_1", "--server", srv.URL, "--ontology", "mro", "--source", "indexer", "--patch", `{"status":"IN_PROGRESS"}`, "--reason", "Fixed state")
	if !strings.Contains(replayOut, "status=REPLAYED") || !strings.Contains(replayOut, "version=2") {
		t.Fatalf("unexpected quarantine replay output: %s", replayOut)
	}
	if patch, ok := lastReplayBody["patch"].(map[string]any); !ok || patch["status"] != "IN_PROGRESS" {
		t.Fatalf("unexpected replay request payload: %+v", lastReplayBody)
	}

	// 4. ontoctl quarantine discard
	discardOut := run("quarantine", "discard", "sq_2", "--server", srv.URL, "--ontology", "mro", "--source", "pipeline", "--reason", "Confirmed synthetic test record")
	if !strings.Contains(discardOut, "status=DISCARDED") {
		t.Fatalf("unexpected quarantine discard output: %s", discardOut)
	}
	if lastDiscardBody["reason"] != "Confirmed synthetic test record" {
		t.Fatalf("unexpected discard request payload: %+v", lastDiscardBody)
	}
}
