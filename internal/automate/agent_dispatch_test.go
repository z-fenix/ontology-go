package automate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestAgentTaskDispatcherRendersPromptAndForwardsGuardrails(t *testing.T) {
	var gotBody map[string]any
	var gotActor, gotOrg string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agent/autonomous/run" {
			http.NotFound(w, r)
			return
		}
		gotActor = r.Header.Get("X-Actor")
		gotOrg = r.Header.Get(tenant.OrgHeader)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":        "run-1",
			"status":    "SUCCEEDED",
			"sessionId": "sess-1",
			"answer":    "EGT within limits after inspection.",
		})
	}))
	defer srv.Close()

	disp := &AgentTaskDispatcher{BaseURL: srv.URL}
	at := &spec.AutomationType{
		APIName: "egtAutonomousDiagnosis",
		Enabled: true,
		Effect: &spec.AutomationEffect{
			AgentTask: &spec.AutomationAgentTask{
				GuardrailMode: "READ_ONLY",
				MaxTurns:      4,
				SaveMemory:    true,
				Prompt:        "Inspect {{pk}} on tail {{object.tailNumber}}",
			},
		},
	}
	ctx := tenant.WithOrg(context.Background(), "tenant_alpha")
	res, err := disp.Dispatch(ctx, "mro", at, "EVENT", "WorkOrder", "WO-99", map[string]any{
		"pk":     "WO-99",
		"object": map[string]any{"tailNumber": "B-9190"},
	})
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if res.Status != "SUCCEEDED" || res.RunID != "run-1" {
		t.Fatalf("unexpected dispatch result: %+v", res)
	}
	if gotActor != "automate:egtAutonomousDiagnosis" || gotOrg != "tenant_alpha" {
		t.Fatalf("unexpected headers actor=%q org=%q", gotActor, gotOrg)
	}
	if gotBody["prompt"] != "Inspect WO-99 on tail B-9190" {
		t.Fatalf("unexpected rendered prompt: %v", gotBody["prompt"])
	}
	if gotBody["guardrailMode"] != "READ_ONLY" || gotBody["saveMemory"] != true {
		t.Fatalf("unexpected guardrail payload: %+v", gotBody)
	}
}
