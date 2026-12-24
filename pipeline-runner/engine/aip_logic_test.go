package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/pipeline-runner/engine"
)

func TestDuckDBEngineAIPLogicQuarantineAndFailClosed(t *testing.T) {
	// 1. Mock agent-service batch endpoint returning 1 valid row and 1 quarantined row.
	var receivedAuth, receivedMode string
	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		receivedMode = r.Header.Get("X-AI-Provider-Mode")
		var body struct {
			ProviderMode string `json:"providerMode"`
			Rows         []struct {
				RowIndex   int            `json:"rowIndex"`
				Parameters map[string]any `json:"parameters"`
			} `json:"rows"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.ProviderMode == "live" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"errorCode": "LLM_PROVIDER_NOT_CONFIGURED",
				"message":   "no live LLM provider is configured",
			})
			return
		}
		results := make([]map[string]any, 0, len(body.Rows))
		for _, row := range body.Rows {
			if row.Parameters["order"] == "ORD-BAD" {
				results = append(results, map[string]any{
					"rowIndex":     row.RowIndex,
					"ok":           false,
					"errorCode":    "LOGIC_OUTPUT_SCHEMA_INVALID",
					"errorMessage": "invalid JSON schema output",
				})
				continue
			}
			results = append(results, map[string]any{
				"rowIndex": row.RowIndex,
				"ok":       true,
				"output": map[string]any{
					"severity":        "CRITICAL",
					"recommendedLane": "SIN-MEM Air Express",
				},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ontology":        "supply_chain",
			"function":        "assessDisruptionLogic",
			"providerMode":    "replay",
			"onError":         "QUARANTINE",
			"totalRows":       len(body.Rows),
			"succeededRows":   1,
			"quarantinedRows": 1,
			"results":         results,
		})
	}))
	defer agentSrv.Close()

	eng := &engine.Engine{
		Cfg: engine.Config{
			RunnerID:    "test-runner",
			MemoryLimit: "512MB",
			Threads:     2,
		},
	}
	baseReq := engine.JobRequest{
		RunID:    "prun_ai_test",
		OrgID:    "default",
		Ontology: "supply_chain",
		Mode:     "PREVIEW",
		Limit:    10,
		AIPLogicTarget: &engine.AIPLogicTarget{
			BaseURL:    agentSrv.URL,
			AuthHeader: "Bearer tok-test",
			Actor:      "alice",
			OrgID:      "default",
		},
		Definition: engine.PipelineDefinition{
			ID:       "pipe_ai",
			Ontology: "supply_chain",
			APIName:  "ai_enrich",
			Nodes: []engine.PipelineNode{
				{
					ID:   "src",
					Kind: engine.NodeSource,
					Config: engine.NodeConfig{
						SourceKind: "INLINE",
						Columns:    []string{"orderId", "customer"},
						InlineRows: []map[string]any{
							{"orderId": "ORD-8801", "customer": "Fab-A"},
							{"orderId": "ORD-BAD", "customer": "Fab-B"},
						},
					},
				},
				{
					ID:   "ai",
					Kind: engine.NodeAIPLogic,
					Config: engine.NodeConfig{
						LogicFunction: "assessDisruptionLogic",
						InputMapping:  map[string]string{"order": "orderId"},
						OutputColumns: map[string]string{"severity": "ai_severity", "recommendedLane": "ai_lane"},
						MaxRows:       100,
						Concurrency:   4,
						OnError:       "QUARANTINE",
						ProviderMode:  "replay",
					},
				},
				{
					ID:   "out",
					Kind: engine.NodeOutput,
					Config: engine.NodeConfig{
						TargetKind:       "OBJECT_TYPE",
						TargetObjectType: "SupplyOrder",
						PKField:          "orderId",
					},
				},
			},
			Edges: []engine.PipelineEdge{
				{ID: "e1", Source: "src", Target: "ai"},
				{ID: "e2", Source: "ai", Target: "out"},
			},
		},
	}

	// Execute PREVIEW in replay + QUARANTINE mode -> 1 valid enriched row, 1 quarantined row.
	res, err := eng.Execute(context.Background(), baseReq)
	if err != nil {
		t.Fatalf("AIP_LOGIC preview failed: %v", err)
	}
	if receivedAuth != "Bearer tok-test" || receivedMode != "replay" {
		t.Fatalf("expected forwarded auth and mode headers, got auth=%q mode=%q", receivedAuth, receivedMode)
	}
	if len(res.Preview.PreviewRows) != 1 || res.Preview.PreviewRows[0]["ai_severity"] != "CRITICAL" {
		t.Fatalf("unexpected enriched preview rows: %+v", res.Preview.PreviewRows)
	}
	if len(res.Preview.QuarantineRows) != 1 || res.Preview.QuarantineRows[0].RuleName != "aip_logic:assessDisruptionLogic" {
		t.Fatalf("expected 1 quarantined row from AIP_LOGIC, got %+v", res.Preview.QuarantineRows)
	}

	// Live mode without keys propagates 503 LLM_PROVIDER_NOT_CONFIGURED (never swallowed by QUARANTINE).
	liveReq := baseReq
	liveReq.Definition.Nodes = append([]engine.PipelineNode(nil), baseReq.Definition.Nodes...)
	liveReq.Definition.Nodes[1].Config.ProviderMode = "live"
	_, err = eng.Execute(context.Background(), liveReq)
	var apiErr *engine.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED in live mode, got %v", err)
	}
}
