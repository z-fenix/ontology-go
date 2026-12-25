package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentTracesAndBranchCopilotCLI(t *testing.T) {
	var seenReplayBody map[string]any
	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/traces":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology": "mro",
				"traces": []map[string]any{
					{
						"id": "trc_1", "kind": "AIP_LOGIC", "functionName": "classifyFault",
						"model": "gpt-5", "status": "SUCCEEDED", "totalDurationMs": 120,
						"inputTokens": 300, "outputTokens": 90, "costCny": 0.012,
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/traces/trc_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"trace": map[string]any{
					"id": "trc_1", "kind": "AIP_LOGIC", "model": "gpt-5",
					"promptVersion": "v1", "status": "SUCCEEDED", "totalDurationMs": 120, "costCny": 0.012,
				},
				"spans": []map[string]any{
					{"seq": 1, "spanKind": "PROMPT_RENDER", "name": "classifyFault_prompt_render", "status": "SUCCEEDED", "durationMs": 2},
					{"seq": 2, "spanKind": "LLM_CALL", "name": "openai/gpt-5", "status": "SUCCEEDED", "durationMs": 115, "inputTokens": 300, "outputTokens": 90},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/traces/trc_1/replay":
			_ = json.NewDecoder(r.Body).Decode(&seenReplayBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"traceId": "trc_1", "baselineModel": "gpt-5", "candidateModel": "claude-sonnet-5-5",
				"totalTokenDelta": -25, "totalDurationDeltaMs": -18, "totalCostDeltaCny": -0.002,
				"outputUnifiedDiff": "--- baseline\n+++ candidate\n-old\n+new\n",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer agentSrv.Close()

	var seenCopilotPath string
	omsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCopilotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/ontologies/mro/branches/main/copilot/propose" {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"errorCode": "COPILOT_MAIN_BRANCH_FORBIDDEN", "message": "cannot target main"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"branch": "feat-inspection", "valid": true, "attempts": 2, "model": "copilot-replay-v1",
			"summary": "Added inspectionScore property", "changedFiles": []string{"object-types/work-order.yaml"},
			"unifiedDiff": "diff --git a/object-types/work-order.yaml b/object-types/work-order.yaml\n",
		})
	}))
	defer omsSrv.Close()

	var out, errBuf bytes.Buffer
	cmd := newAgentCmd(&out, &errBuf)
	cmd.SetArgs([]string{"traces", "list", "--agent-url", agentSrv.URL, "--ontology", "mro"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("traces list failed: %v", err)
	}
	if !strings.Contains(out.String(), "trc_1") || !strings.Contains(out.String(), "classifyFault") {
		t.Fatalf("unexpected traces list output: %s", out.String())
	}

	out.Reset()
	cmd = newAgentCmd(&out, &errBuf)
	cmd.SetArgs([]string{"traces", "get", "trc_1", "--agent-url", agentSrv.URL, "--ontology", "mro"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("traces get failed: %v", err)
	}
	if !strings.Contains(out.String(), "PROMPT_RENDER") || !strings.Contains(out.String(), "LLM_CALL") {
		t.Fatalf("unexpected traces get output: %s", out.String())
	}

	out.Reset()
	cmd = newAgentCmd(&out, &errBuf)
	cmd.SetArgs([]string{"traces", "replay", "trc_1", "--agent-url", agentSrv.URL, "--ontology", "mro", "--model", "claude-sonnet-5-5", "--provider-mode", "replay"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("traces replay failed: %v", err)
	}
	if seenReplayBody["model"] != "claude-sonnet-5-5" || seenReplayBody["providerMode"] != "replay" {
		t.Fatalf("unexpected replay payload: %#v", seenReplayBody)
	}
	if !strings.Contains(out.String(), "tokenDelta=-25") {
		t.Fatalf("unexpected replay output: %s", out.String())
	}

	out.Reset()
	bcmd := newBranchCmd(&out, &errBuf)
	bcmd.SetArgs([]string{"copilot", "feat-inspection", "--oms", omsSrv.URL, "--ontology", "mro", "--actor", "alice", "--prompt", "Add inspectionScore integer property", "--provider-mode", "replay"})
	if err := bcmd.Execute(); err != nil {
		t.Fatalf("branch copilot failed: %v", err)
	}
	if seenCopilotPath != "/api/v1/ontologies/mro/branches/feat-inspection/copilot/propose" {
		t.Fatalf("unexpected copilot path: %s", seenCopilotPath)
	}
	if !strings.Contains(out.String(), "attempts=2") || !strings.Contains(out.String(), "inspectionScore") {
		t.Fatalf("unexpected branch copilot output: %s", out.String())
	}
}
