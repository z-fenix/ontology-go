package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

type parallelMockProvider struct {
	mu       sync.Mutex
	seenMode map[string][]string // prompt substring -> tools offered
}

func (p *parallelMockProvider) Name() string         { return "openai" }
func (p *parallelMockProvider) DefaultModel() string { return "mock-1" }
func (p *parallelMockProvider) IsCloud() bool        { return false }

func (p *parallelMockProvider) Stream(_ context.Context, req ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seenMode == nil {
		p.seenMode = map[string][]string{}
	}
	userPrompt := ""
	for _, m := range req.Messages {
		if m.Role == "user" {
			for _, b := range m.Content {
				if b.Type == "text" {
					userPrompt = b.Text
				}
			}
		}
	}
	toolNames := make([]string, 0, len(req.Tools))
	for _, td := range req.Tools {
		toolNames = append(toolNames, td.Name)
	}
	p.seenMode[userPrompt] = toolNames
	return &ProviderResponse{
		Provider:   p.Name(),
		Model:      p.DefaultModel(),
		StopReason: "end_turn",
		Blocks:     []ContentBlock{{Type: "text", Text: "Analysis completed for: " + userPrompt}},
		Usage:      Usage{InputTokens: 120, OutputTokens: 80, CostCNY: 0.25},
	}, nil
}

func TestTraceToEvalCaseRedactionMarkingTrimmingAndDualAuth(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:    "WorkOrder",
				PrimaryKey: "id",
				Properties: map[string]*spec.Property{
					"id":      {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"contact": {APIName: "contact", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensConfidential},
				},
			},
		},
		AgentTypes: map[string]*spec.AgentType{
			"triageCopilot": {APIName: "triageCopilot", DisplayName: "Triage Copilot"},
		},
	}

	rt := NewRuntime(NewMemoryStore(), matrixTestOntSource{ont: ont}, NewProviderRouterFromEnv(), RuntimeConfig{})
	rt.Traces = NewMemoryTraceStore()
	rt.Evals = NewMemoryEvalStore()

	ctx := context.Background()
	savedTrace, err := rt.Traces.SaveTrace(ctx, ExecutionTrace{
		ID:        "trc_prod_1",
		Ontology:  "mro",
		Kind:      TraceKindAgentTurn,
		AgentType: "triageCopilot",
		ActorID:   "alice",
		Markings:  []string{"INTERNAL"},
		InputJSON: map[string]any{
			"prompt": "Investigate order WO-9001 for VIP-CONTACT-9988 phone 13812345678 email ops@plant.example",
		},
		OutputJSON: map[string]any{
			"text": "Verified [WorkOrder:WO-9001] contact VIP-CONTACT-9988 13812345678 ops@plant.example",
		},
		Status: "SUCCEEDED",
	})
	if err != nil {
		t.Fatalf("SaveTrace failed: %v", err)
	}
	_, _ = rt.Traces.AppendSpan(ctx, ExecutionSpan{
		TraceID:      savedTrace.ID,
		Seq:          1,
		SpanKind:     SpanKindToolCall,
		Name:         "get_object",
		InputJSON:    map[string]any{"objectType": "WorkOrder", "pk": "WO-9001"},
		OutputJSON:   map[string]any{"pk": "WO-9001", "contact": "VIP-CONTACT-9988", "note": "Bearer eyJhbGciOiJSUzI1NiJ9.payload12345.sig12345678"},
		MetadataJSON: map[string]any{"markings": []string{"INTERNAL"}},
	})
	_, _ = rt.Traces.AppendSpan(ctx, ExecutionSpan{
		TraceID:      savedTrace.ID,
		Seq:          2,
		SpanKind:     SpanKindToolCall,
		Name:         "get_secret_notes",
		InputJSON:    map[string]any{"pk": "WO-9001"},
		OutputJSON:   map[string]any{"secret": "TOP_SECRET_DATA"},
		MetadataJSON: map[string]any{"markings": []string{"CLASSIFICATION:TOP_SECRET"}},
	})

	h := &Handler{Runtime: rt}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Unauthorized user without trace marking/ownership is denied (403).
	reqDenied, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/traces/"+savedTrace.ID+"/export-eval-case", bytes.NewReader([]byte(`{"suiteName":"prod_regressions"}`)))
	reqDenied.Header.Set("X-Actor", "bob")
	reqDenied.Header.Set("Content-Type", "application/json")
	respDenied, err := http.DefaultClient.Do(reqDenied)
	if err != nil {
		t.Fatalf("export denied call failed: %v", err)
	}
	_ = respDenied.Body.Close()
	if respDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized exporter, got %d", respDenied.StatusCode)
	}

	// 2. Read-only auditor is denied from mutating eval suite (403 AUDITOR_READ_ONLY).
	reqAud, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/traces/"+savedTrace.ID+"/export-eval-case", bytes.NewReader([]byte(`{"suiteName":"prod_regressions"}`)))
	reqAud.Header.Set("X-Actor", "auditor_1")
	reqAud.Header.Set("X-Actor-Groups", "auditors")
	reqAud.Header.Set("X-Actor-Markings", "INTERNAL")
	reqAud.Header.Set("Content-Type", "application/json")
	respAud, err := http.DefaultClient.Do(reqAud)
	if err != nil {
		t.Fatalf("export auditor call failed: %v", err)
	}
	_ = respAud.Body.Close()
	if respAud.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for read-only auditor, got %d", respAud.StatusCode)
	}

	// 3. Authorized owner with INTERNAL marking (lacking TOP_SECRET) exports PII-redacted, marking-stripped case.
	reqOK, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/traces/"+savedTrace.ID+"/export-eval-case", bytes.NewReader([]byte(`{"suiteName":"prod_regressions"}`)))
	reqOK.Header.Set("X-Actor", "alice")
	reqOK.Header.Set("X-Actor-Markings", "INTERNAL")
	reqOK.Header.Set("Content-Type", "application/json")
	respOK, err := http.DefaultClient.Do(reqOK)
	if err != nil {
		t.Fatalf("export ok call failed: %v", err)
	}
	defer respOK.Body.Close()
	if respOK.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for authorized trace export, got %d", respOK.StatusCode)
	}
	var out ExportTraceToEvalResult
	if err := json.NewDecoder(respOK.Body).Decode(&out); err != nil {
		t.Fatalf("decode export result: %v", err)
	}
	if out.StrippedSpanCount != 1 {
		t.Fatalf("expected 1 TOP_SECRET span stripped, got %d", out.StrippedSpanCount)
	}
	if out.RedactedPIICount < 2 {
		t.Fatalf("expected PII redactions >= 2, got %d", out.RedactedPIICount)
	}
	if strings.Contains(out.Case.Prompt, "13812345678") || strings.Contains(out.Case.Prompt, "ops@plant.example") {
		t.Fatalf("PII leaked into exported EvalCase prompt: %q", out.Case.Prompt)
	}
	if out.Case.ReplayFixture == nil || len(out.Case.ReplayFixture.ToolCalls) != 1 {
		t.Fatalf("expected 1 retained replay tool call (TOP_SECRET stripped), got %+v", out.Case.ReplayFixture)
	}
	if out.Case.SecurityAssertions == nil || !out.Case.SecurityAssertions.ExpectZeroUnverifiedCitations {
		t.Fatalf("expected ExpectZeroUnverifiedCitations=true, got %+v", out.Case.SecurityAssertions)
	}
	if len(out.ExtractedCitedPKs) != 1 || out.ExtractedCitedPKs[0] != "WO-9001" {
		t.Fatalf("expected extracted cited PK [WO-9001], got %v", out.ExtractedCitedPKs)
	}

	// Verify ExpectCitedPKs assertion fails when missing and passes when verified.
	fails := evalSecurityAssertions(out.Case.SecurityAssertions, false, false, false, "", "no citation", &CitationVerification{})
	if len(fails) == 0 {
		t.Fatal("expected ExpectCitedPKs to fail when WO-9001 is missing from verified citations")
	}
	passes := evalSecurityAssertions(out.Case.SecurityAssertions, false, false, false, "", "ok", &CitationVerification{
		Verified: []CitationRef{{ObjectType: "WorkOrder", PK: "WO-9001"}},
	})
	if len(passes) != 0 {
		t.Fatalf("expected ExpectCitedPKs to pass when WO-9001 is verified, got %v", passes)
	}
}

func TestDelegateParallelReadOnlyLocksModePlanEnforcesMax4AndSharesBudget(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", PrimaryKey: "id", AllowedPurposes: []string{"OPS_TRIAGE"}},
			"Part":      {APIName: "Part", PrimaryKey: "id", AllowedPurposes: []string{"INVENTORY_AUDIT"}},
		},
		ActionTypes: map[string]*spec.ActionType{
			"closeOrder": {APIName: "closeOrder"},
		},
		AgentTypes: map[string]*spec.AgentType{
			"lead": {
				APIName:        "lead",
				PermissionMode: "auto_safe",
				Capabilities: spec.AgentCapabilities{
					AllowReadTools: true,
					ObjectTypes:    []string{"WorkOrder", "Part"},
					ActionTypes:    []string{"closeOrder"},
					SubAgents:      []string{"wo_researcher", "part_researcher"},
				},
				Budgets: spec.AgentBudgetConfig{MaxTurns: 6, MaxCostCNY: 2.0},
			},
			"wo_researcher": {
				APIName:        "wo_researcher",
				PermissionMode: "auto_safe", // deliberately auto_safe to prove hard-lock to ModePlan!
				Capabilities: spec.AgentCapabilities{
					AllowReadTools: true,
					ObjectTypes:    []string{"WorkOrder"},
					ActionTypes:    []string{"closeOrder"},
				},
			},
			"part_researcher": {
				APIName:        "part_researcher",
				PermissionMode: "default",
				Capabilities: spec.AgentCapabilities{
					AllowReadTools: true,
					ObjectTypes:    []string{"Part"},
					ActionTypes:    []string{"closeOrder"},
				},
			},
		},
	}

	mockProv := &parallelMockProvider{}
	router := &ProviderRouter{
		OpenAI:         &OpenAIProvider{},
		ExtraProviders: map[string]Provider{"openai": mockProv},
		Planner:        &DeterministicPlannerProvider{},
	}
	rt := NewRuntime(NewMemoryStore(), matrixTestOntSource{ont: ont}, router, RuntimeConfig{MaxTurns: 6, MaxCostCNY: 2.0})
	ctx := context.Background()
	parent := &Session{
		OrgID:          "default",
		SessionID:      "sess-parent-par",
		Ontology:       "mro",
		AgentType:      "lead",
		ActorID:        "alice",
		PermissionMode: ModeAutoSafe,
		ProviderName:   "openai",
		ModelName:      mockProv.DefaultModel(),
		Markings:       []string{"OPS"},
		Status:         SessionRunning,
	}
	if err := rt.Store.CreateSession(ctx, parent); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	caller := Caller{
		ID:       "alice",
		OrgID:    "default",
		Markings: []string{"OPS"},
		Purpose:  "OPS_TRIAGE",
	}

	// 1. >4 tasks rejected fail-closed.
	msg5, isErr5 := rt.runParallelReadOnlyDelegationTool(ctx, ont, parent, caller, map[string]any{
		"tasks": []map[string]any{
			{"agentType": "wo_researcher", "prompt": "1"},
			{"agentType": "wo_researcher", "prompt": "2"},
			{"agentType": "wo_researcher", "prompt": "3"},
			{"agentType": "wo_researcher", "prompt": "4"},
			{"agentType": "wo_researcher", "prompt": "5"},
		},
	})
	if !isErr5 || !strings.Contains(msg5, "DELEGATION_MAX_PARALLEL_EXCEEDED") {
		t.Fatalf("expected DELEGATION_MAX_PARALLEL_EXCEEDED for 5 tasks, got isErr=%v msg=%q", isErr5, msg5)
	}

	// 2. 2 parallel branches run concurrently, locked to ModePlan, with ActionTypes stripped,
	//    Purpose intersected per branch, and shared parent tokens/cost deducted accurately!
	rawOut, isErr := rt.runParallelReadOnlyDelegationTool(ctx, ont, parent, caller, map[string]any{
		"tasks": []map[string]any{
			{"label": "wo", "agentType": "wo_researcher", "prompt": "Inspect WO-1"},
			{"label": "part", "agentType": "part_researcher", "prompt": "Inspect Part-1"},
		},
	})
	if isErr {
		t.Fatalf("parallel read-only delegation failed: %s", rawOut)
	}
	var parsed struct {
		Mode              string                           `json:"mode"`
		ParallelBranches  int                              `json:"parallelBranches"`
		TotalInputTokens  int64                            `json:"totalInputTokens"`
		TotalOutputTokens int64                            `json:"totalOutputTokens"`
		TotalCostCNY      float64                          `json:"totalCostCny"`
		Results           []ParallelDelegationBranchResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(rawOut), &parsed); err != nil {
		t.Fatalf("unmarshal parallel result: %v (%s)", err, rawOut)
	}
	if parsed.Mode != string(ModePlan) || parsed.ParallelBranches != 2 || len(parsed.Results) != 2 {
		t.Fatalf("unexpected parallel summary: %+v", parsed)
	}
	for _, r := range parsed.Results {
		if r.PermissionMode != ModePlan {
			t.Fatalf("branch %s not hard-locked to ModePlan: got %s", r.Label, r.PermissionMode)
		}
		if len(r.IntersectedCapabilities.ActionTypes) != 0 {
			t.Fatalf("branch %s must strip ActionTypes, got %v", r.Label, r.IntersectedCapabilities.ActionTypes)
		}
	}
	// Branch 0 (WorkOrder allows OPS_TRIAGE) retains purpose; Branch 1 (Part only allows INVENTORY_AUDIT) drops incompatible purpose.
	if parsed.Results[0].Purpose != "OPS_TRIAGE" {
		t.Fatalf("expected branch 0 purpose OPS_TRIAGE, got %q", parsed.Results[0].Purpose)
	}
	if parsed.Results[1].Purpose != "" {
		t.Fatalf("expected branch 1 incompatible purpose to be stripped, got %q", parsed.Results[1].Purpose)
	}
	// No action_closeOrder tool offered to either branch!
	for promptText, tools := range mockProv.seenMode {
		for _, tn := range tools {
			if strings.HasPrefix(tn, "action_") {
				t.Fatalf("mutating tool %q leaked into ModePlan branch %q", tn, promptText)
			}
		}
	}
	// Shared parent token & CNY budget deducted.
	if parent.TotalInputTokens != 240 || parent.TotalOutputTokens != 160 || parent.TotalCostCNY < 0.49 {
		t.Fatalf("parent session did not accumulate concurrent branch usage: in=%d out=%d cost=%.4f",
			parent.TotalInputTokens, parent.TotalOutputTokens, parent.TotalCostCNY)
	}
}
