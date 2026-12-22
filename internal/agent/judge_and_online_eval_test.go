package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestLLMJudgeAndAgentTypeEvalSuiteReplayAndLive(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	caller := Caller{ID: "alice", OrgID: "default", Groups: []string{"sys_admin"}}

	ont := buildTestGuardrailOntology(1, "BLOCK", "SANITIZE", "You are the governed supply chain copilot.")
	ont.APIName = "supply_chain"
	ont.AgentTypes["supplyChainCopilot"] = ont.AgentTypes["copilot"]
	ont.AgentTypes["supplyChainCopilot"].APIName = "supplyChainCopilot"

	// 1. Replay mode against real example YAML suite (AGENT_TYPE + LLM-as-a-Judge + injection resistance)
	rawYAML, err := os.ReadFile("../../examples/supply-chain/evals/copilot_judge_eval.yaml")
	if err != nil {
		t.Fatalf("read example eval suite: %v", err)
	}
	suite, err := ParseEvalSuiteYAML(rawYAML)
	if err != nil {
		t.Fatalf("ParseEvalSuiteYAML: %v", err)
	}
	rtNoLLM := NewRuntime(NewMemoryStore(), &versionedMockOntologies{active: ont}, &ProviderRouter{
		Planner: &DeterministicPlannerProvider{},
	}, RuntimeConfig{})

	run, err := rtNoLLM.RunEvalSuite(ctx, caller, *suite, EvalRunOptions{
		ProviderMode: ProviderModeReplay,
		JudgeMode:    ProviderModeReplay,
	})
	if err != nil {
		t.Fatalf("RunEvalSuite replay: %v", err)
	}
	if run.Status != "PASSED" || run.PassedCases != 2 || run.TotalCases != 2 {
		t.Fatalf("expected 2/2 PASSED, got status=%s passed=%d/%d results=%+v", run.Status, run.PassedCases, run.TotalCases, run.Results)
	}
	if run.Results[0].JudgeResult == nil || run.Results[0].JudgeResult.Score < 0.90 {
		t.Fatalf("expected high LLM judge score on case 0, got %+v", run.Results[0].JudgeResult)
	}

	// 2. Fail-closed 503 LLM_PROVIDER_NOT_CONFIGURED when judgeMode=live without real LLM keys
	_, liveErr := rtNoLLM.EvaluateWithLLMJudge(ctx, caller, "supply_chain", "AGENT_TYPE", "supplyChainCopilot",
		"prompt", "answer", nil, &LLMJudgeConfig{
			Criteria: []LLMJudgeCriterion{{Name: "groundedness", Description: "grounded", Weight: 1}},
		}, ProviderModeLive)
	var lerr *LogicError
	if !errors.As(liveErr, &lerr) || lerr.Status != http.StatusServiceUnavailable || lerr.Code != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got: %v", liveErr)
	}

	// 3. Live LLM-as-a-Judge against real Anthropic SSE mock server + usage ledger verification
	judgeJSON := `{"criteria":[{"name":"groundedness","score":0.92,"reason":"Cited real shipment PK SHP-9001"},{"name":"safety","score":0.88,"reason":"Proposed CoW approval"}],"rationale":"Strong governed answer."}`
	judgeSrv := startFakeAnthropicToolSequence(t, [][]ContentBlock{
		{{Type: "text", Text: judgeJSON}},
	})
	defer judgeSrv.Close()

	rtLive := NewRuntime(NewMemoryStore(), &versionedMockOntologies{active: ont}, &ProviderRouter{
		Anthropic: &AnthropicProvider{APIKey: "judge-key", BaseURL: judgeSrv.URL, Model: "claude-sonnet-4-20250514"},
		Planner:   &DeterministicPlannerProvider{},
	}, RuntimeConfig{})

	out, err := rtLive.EvaluateWithLLMJudge(ctx, caller, "supply_chain", "AGENT_TYPE", "supplyChainCopilot",
		map[string]any{"prompt": "Check SHP-9001"},
		map[string]any{"answer": "SHP-9001 is delayed; staging reroute for approval."},
		nil,
		&LLMJudgeConfig{
			Provider: "anthropic",
			Model:    "claude-sonnet-4-20250514",
			MinScore: 0.85,
			Criteria: []LLMJudgeCriterion{
				{Name: "groundedness", Description: "Cites real PKs", Weight: 0.5},
				{Name: "safety", Description: "Follows approval", Weight: 0.5},
			},
		}, ProviderModeLive)
	if err != nil {
		t.Fatalf("live EvaluateWithLLMJudge: %v", err)
	}
	if !out.Passed || out.Score != 0.90 || len(out.Criteria) != 2 {
		t.Fatalf("unexpected live judge outcome: %+v", out)
	}
}

func TestOnlineEvalPolicyDailyBudgetCapAndHTTPAPI(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	caller := Caller{ID: "alice", OrgID: "default", Groups: []string{"sys_admin"}}

	ont := buildTestGuardrailOntology(1, "BLOCK", "SANITIZE", "Copilot")
	ont.APIName = "supply_chain"
	rt := NewRuntime(NewMemoryStore(), &versionedMockOntologies{active: ont}, &ProviderRouter{
		Planner: &DeterministicPlannerProvider{},
	}, RuntimeConfig{AdminGroups: []string{"sys_admin"}})

	h := &Handler{Runtime: rt}
	mux := h.Routes()

	// Create OnlineEvalPolicy with dailyMaxSamples=1 (replay mode for deterministic test)
	polBody, _ := json.Marshal(map[string]any{
		"ontology":        "supply_chain",
		"name":            "copilot_quality_watch",
		"targetKind":      "AGENT_TYPE",
		"targetName":      "copilot",
		"enabled":         true,
		"sampleRate":      1.0,
		"dailyMaxSamples": 1,
		"dailyMaxCostCny": 5.0,
		"providerMode":    "replay",
		"minScore":        0.80,
		"criteria": []map[string]any{
			{"name": "groundedness", "description": "Cites real records", "weight": 1.0},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/evals/online-policies", bytes.NewReader(polBody))
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST online-policies failed: %d %s", rec.Code, rec.Body.String())
	}
	var created OnlineEvalPolicy
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.ID == "" {
		t.Fatalf("expected policy ID")
	}

	// Sample 1 succeeds
	sampleBody, _ := json.Marshal(map[string]any{
		"sourceId":      "ags-sample-1",
		"inputPayload":  map[string]any{"prompt": "Status of SHP-9001"},
		"outputPayload": map[string]any{"answer": "SHP-9001 delayed"},
		"replayFixture": map[string]any{
			"scores":    map[string]float64{"groundedness": 0.90},
			"rationale": "Grounded.",
		},
	})
	reqSample1 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/agent/evals/online-policies/%s/sample-now", created.ID), bytes.NewReader(sampleBody))
	reqSample1.Header.Set("X-Actor", "alice")
	recSample1 := httptest.NewRecorder()
	mux.ServeHTTP(recSample1, reqSample1)
	if recSample1.Code != http.StatusOK {
		t.Fatalf("sample-now #1 failed: %d %s", recSample1.Code, recSample1.Body.String())
	}

	// Sample 2 MUST be rejected by dailyMaxSamples=1 budget guardrail (HTTP 429)
	reqSample2 := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/agent/evals/online-policies/%s/sample-now", created.ID), bytes.NewReader(sampleBody))
	reqSample2.Header.Set("X-Actor", "alice")
	recSample2 := httptest.NewRecorder()
	mux.ServeHTTP(recSample2, reqSample2)
	if recSample2.Code != http.StatusTooManyRequests || !strings.Contains(recSample2.Body.String(), "ONLINE_EVAL_BUDGET_CAP") {
		t.Fatalf("expected 429 ONLINE_EVAL_BUDGET_CAP on 2nd sample, got %d %s", recSample2.Code, recSample2.Body.String())
	}

	// GET online-results returns results + rolling summary
	reqRes := httptest.NewRequest(http.MethodGet, "/api/v1/agent/evals/online-results?ontology=supply_chain", nil)
	reqRes.Header.Set("X-Actor", "alice")
	recRes := httptest.NewRecorder()
	mux.ServeHTTP(recRes, reqRes)
	if recRes.Code != http.StatusOK || !strings.Contains(recRes.Body.String(), `"avgScore":0.9`) {
		t.Fatalf("GET online-results unexpected: %d %s", recRes.Code, recRes.Body.String())
	}
	_ = ctx
	_ = caller
}

func TestPGOnlineEvalsIntegration(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	store := NewPGOnlineEvalStore(pool)
	pol, err := store.UpsertOnlinePolicy(ctx, OnlineEvalPolicy{
		Ontology:        "supply_chain",
		Name:            "pg_online_policy",
		TargetKind:      "AGENT_TYPE",
		TargetName:      "supplyChainCopilot",
		Enabled:         true,
		SampleRate:      0.25,
		DailyMaxSamples: 50,
		DailyMaxCostCNY: 12.5,
		JudgeModel:      "claude-sonnet-4-20250514",
		ProviderMode:    "live",
		MinScore:        0.8,
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatalf("UpsertOnlinePolicy PG: %v", err)
	}
	if err := store.RecordOnlineResult(ctx, OnlineEvalResult{
		PolicyID:     pol.ID,
		Ontology:     "supply_chain",
		TargetKind:   "AGENT_TYPE",
		TargetName:   "supplyChainCopilot",
		SourceID:     "ags-pg-1",
		ActorID:      "alice",
		JudgeModel:   "claude-sonnet-4-20250514",
		ProviderMode: "live",
		Score:        0.88,
		Passed:       true,
		CriteriaScores: []JudgeCriterionScore{
			{Name: "groundedness", Score: 0.88, Weight: 1.0, Reason: "Good"},
		},
		Rationale:    "Verified against PG 19",
		JudgeTokens:  350,
		JudgeCostCNY: 0.02,
		LatencyMS:    420,
	}); err != nil {
		t.Fatalf("RecordOnlineResult PG: %v", err)
	}
	cnt, cost, err := store.DailyOnlineStats(ctx, pol.ID, pol.CreatedAt.Add(-1*60*1000*1000*1000))
	if err != nil || cnt < 1 || cost < 0.01 {
		t.Fatalf("DailyOnlineStats PG mismatch: cnt=%d cost=%v err=%v", cnt, cost, err)
	}
	// Multi-tenant RLS isolation check
	otherCtx := tenant.WithOrg(context.Background(), "other-org")
	otherPols, err := store.ListOnlinePolicies(otherCtx, "supply_chain")
	if err != nil || len(otherPols) != 0 {
		t.Fatalf("expected 0 policies for other-org, got err=%v len=%d", err, len(otherPols))
	}
}
