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
	"github.com/acme/ontology/internal/tenant"
)

type cloudMockProvider struct {
	mu       sync.Mutex
	requests []ProviderRequest
	replyFn  func(req ProviderRequest) (string, error)
}

func (p *cloudMockProvider) Name() string         { return "openai" }
func (p *cloudMockProvider) DefaultModel() string { return "gpt-4o-mini" }
func (p *cloudMockProvider) Available() bool      { return true }
func (p *cloudMockProvider) IsCloud() bool        { return true }
func (p *cloudMockProvider) Stream(_ context.Context, req ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	fn := p.replyFn
	p.mu.Unlock()
	txt, err := fn(req)
	if err != nil {
		return nil, err
	}
	return &ProviderResponse{
		Provider:   "openai",
		Model:      "gpt-4o-mini",
		StopReason: "end_turn",
		Blocks:     []ContentBlock{{Type: "text", Text: txt}},
		Usage:      Usage{InputTokens: 120, OutputTokens: 45, CostCNY: 0.015},
	}, nil
}

type feedbackTestOntSource struct {
	ont *spec.CompiledOntology
}

func (s feedbackTestOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func makeFeedbackAndBatchTestOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "supply_chain",
		Version: 4,
		ObjectTypes: map[string]*spec.ObjectType{
			"SupplyOrder": {
				APIName:    "SupplyOrder",
				PrimaryKey: "orderId",
				Properties: map[string]*spec.Property{
					"orderId":      {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}},
					"customerName": {APIName: "customerName", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensConfidential},
				},
			},
		},
		AgentTypes: map[string]*spec.AgentType{
			"supplyCopilot": {
				APIName:        "supplyCopilot",
				DisplayName:    "Supply Chain Copilot",
				SystemPrompt:   "Assist with supply chain disruptions.",
				PermissionMode: "default",
			},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"classifyDisruption": {
				APIName:    "classifyDisruption",
				Kind:       spec.FunctionKindLLM,
				ParamOrder: []string{"orderId", "notes"},
				Parameters: map[string]*spec.FunctionParam{
					"orderId": {APIName: "orderId", Required: true, Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}},
					"notes":   {APIName: "notes", Required: false, Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}},
				},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"severity": {APIName: "severity", Required: true, Type: spec.TypeRef{Base: spec.TString}},
						"summary":  {APIName: "summary", Required: true, Type: spec.TypeRef{Base: spec.TString}},
					},
				},
				LLM: &spec.LLMFunctionSpec{
					Model:         spec.LLMModelSpec{Provider: "openai", Name: "gpt-4o-mini"},
					PromptVersion: "v1",
					Prompt: spec.LLMPromptSpec{
						System:   "Classify disruption severity as JSON.",
						Template: "Order {{orderId}} notes: {{notes}}",
					},
					MaxRetries: 0,
					ReplayFixtures: []spec.LLMReplayFixture{
						{
							Match:        map[string]any{"orderId": "ORD-1"},
							Output:       map[string]any{"severity": "HIGH", "summary": "Reroute via air freight"},
							InputTokens:  100,
							OutputTokens: 30,
						},
						{
							Match:        map[string]any{"orderId": "ORD-BAD"},
							Output:       map[string]any{"wrongField": 123}, // fails JSON schema validation
							InputTokens:  100,
							OutputTokens: 20,
						},
					},
				},
				AI: spec.FunctionAI{ExposeToAgents: true},
			},
		},
	}
}

func TestFeedbackFlywheelPIIRedactionSeparationAndPromotion(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "org-alpha")
	ont := makeFeedbackAndBatchTestOntology()
	rt := NewRuntime(NewMemoryStore(), feedbackTestOntSource{ont: ont}, &ProviderRouter{}, RuntimeConfig{})
	h := &Handler{Runtime: rt}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// Seed session owned by alice with marking COMPARTMENT:OPS and messages containing PII.
	sess := &Session{
		OrgID:          "org-alpha",
		SessionID:      "sess-fb-1",
		Ontology:       "supply_chain",
		AgentType:      "supplyCopilot",
		ActorID:        "alice",
		Markings:       []string{"COMPARTMENT:OPS"},
		PermissionMode: ModeDefault,
		Status:         SessionIdle,
	}
	if err := rt.Store.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := rt.Store.AppendMessage(ctx, &Message{
		MessageID: "msg-u1", SessionID: sess.SessionID, Seq: 1, Role: "user",
		Content: []ContentBlock{{Type: "text", Text: "Contact customer at 13800138000 or alice@vendor.example.com about ORD-1"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Store.AppendMessage(ctx, &Message{
		MessageID: "msg-a1", SessionID: sess.SessionID, Seq: 2, Role: "assistant",
		Content: []ContentBlock{{Type: "text", Text: "Reached out to 13800138000; no issue found."}},
	}); err != nil {
		t.Fatal(err)
	}

	doJSON := func(method, path, actor, groups, markings string, body any) *http.Response {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Org-Id", "org-alpha")
		req.Header.Set("X-Actor", actor)
		if groups != "" {
			req.Header.Set("X-Actor-Groups", groups)
		}
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Another user (bob) CANNOT submit feedback on alice's session -> 403.
	resp := doJSON(http.MethodPost, "/api/v1/agent/sessions/sess-fb-1/messages/msg-a1/feedback",
		"bob", "analysts", "COMPARTMENT:OPS", map[string]any{"rating": "DOWN"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-owner feedback status = %d, want 403", resp.StatusCode)
	}

	// 2. Owner alice submits DOWN feedback with golden correction containing PII -> redacted on write.
	resp = doJSON(http.MethodPost, "/api/v1/agent/sessions/sess-fb-1/messages/msg-a1/feedback",
		"alice", "analysts", "COMPARTMENT:OPS", map[string]any{
			"rating":           "DOWN",
			"reasonTags":       []string{"HALLUCINATION", "INCOMPLETE"},
			"comment":          "Missed escalation for alice@vendor.example.com",
			"goldenCorrection": "Escalate ORD-1 delay immediately and notify 13800138000 via carrier desk.",
		})
	var created MessageFeedback
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner feedback status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(created.RedactedInput, "13800138000") || strings.Contains(created.RedactedInput, "alice@vendor.example.com") {
		t.Fatalf("PII leaked into redactedInput: %s", created.RedactedInput)
	}
	if strings.Contains(created.GoldenCorrection, "13800138000") {
		t.Fatalf("PII leaked into goldenCorrection: %s", created.GoldenCorrection)
	}
	if !strings.Contains(created.RedactedInput, "<PII_PHONE_") || !strings.Contains(created.RedactedInput, "<PII_EMAIL_") {
		t.Fatalf("expected PII placeholders in redactedInput: %s", created.RedactedInput)
	}
	if created.PIISummary.TotalReplaced < 4 {
		t.Fatalf("expected >=4 PII replacements, got %+v", created.PIISummary)
	}

	// 3. Non-admin alice CANNOT list /feedback or promote -> 403.
	resp = doJSON(http.MethodGet, "/api/v1/agent/feedback?ontology=supply_chain", "alice", "analysts", "COMPARTMENT:OPS", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin list feedback status = %d, want 403", resp.StatusCode)
	}

	// 4. Admin WITHOUT COMPARTMENT:OPS can review redacted feedback, but unredacted preview is hidden!
	resp = doJSON(http.MethodGet, "/api/v1/agent/feedback?ontology=supply_chain", "admin_low", "sys_admin", "", nil)
	var listLow struct {
		Feedback []MessageFeedback `json:"feedback"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listLow)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(listLow.Feedback) != 1 {
		t.Fatalf("admin list feedback = %d len=%d", resp.StatusCode, len(listLow.Feedback))
	}
	if listLow.Feedback[0].UnredactedAccessible || listLow.Feedback[0].UnredactedInputPreview != "" {
		t.Fatalf("admin without markings should not see unredacted preview: %+v", listLow.Feedback[0])
	}

	// 5. Admin WITH COMPARTMENT:OPS sees before/after redaction preview and promotes into EvalSuite.
	resp = doJSON(http.MethodGet, "/api/v1/agent/feedback?ontology=supply_chain", "admin_ops", "sys_admin", "COMPARTMENT:OPS", nil)
	var listHigh struct {
		Feedback []MessageFeedback `json:"feedback"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&listHigh)
	resp.Body.Close()
	if !listHigh.Feedback[0].UnredactedAccessible || !strings.Contains(listHigh.Feedback[0].UnredactedInputPreview, "13800138000") {
		t.Fatalf("admin with markings expected unredacted preview, got %+v", listHigh.Feedback[0])
	}

	resp = doJSON(http.MethodPost, "/api/v1/agent/feedback/"+created.ID+"/promote", "admin_ops", "sys_admin", "COMPARTMENT:OPS", map[string]any{
		"suiteName":        "supply_chain_feedback_suite",
		"expectedContains": "Escalate ORD-1",
	})
	var promoted PromoteFeedbackResult
	_ = json.NewDecoder(resp.Body).Decode(&promoted)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("promote feedback status = %d", resp.StatusCode)
	}
	if promoted.Feedback.Status != FeedbackStatusPromoted || promoted.Suite == nil || len(promoted.Suite.Cases) != 1 {
		t.Fatalf("unexpected promote result: %+v", promoted)
	}
	promotedCase := promoted.Suite.Cases[0]
	if strings.Contains(promotedCase.Prompt, "13800138000") || strings.Contains(promotedCase.AgentReplayResponse, "13800138000") {
		t.Fatalf("PII must never enter promoted EvalSuite case: %+v", promotedCase)
	}

	// 6. Re-promoting already promoted feedback -> 409 FEEDBACK_ALREADY_PROMOTED.
	resp = doJSON(http.MethodPost, "/api/v1/agent/feedback/"+created.ID+"/promote", "admin_ops", "sys_admin", "COMPARTMENT:OPS", map[string]any{
		"suiteName": "supply_chain_feedback_suite",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate promote status = %d, want 409", resp.StatusCode)
	}
}

func TestLogicBatchFailClosedQuarantineQuotaAndPIIRedaction(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "org-batch")
	ont := makeFeedbackAndBatchTestOntology()
	rt := NewRuntime(NewMemoryStore(), feedbackTestOntSource{ont: ont}, &ProviderRouter{}, RuntimeConfig{})
	caller := Caller{ID: "alice", OrgID: "org-batch"}

	// 1. Live mode without LLM API key strictly fails closed with 503 LLM_PROVIDER_NOT_CONFIGURED even under QUARANTINE!
	_, err := rt.ExecuteLogicBatch(ctx, caller, "supply_chain", "classifyDisruption", LogicBatchRequest{
		ProviderMode: ProviderModeLive,
		OnError:      "QUARANTINE",
		Rows:         []LogicBatchRowInput{{RowIndex: 0, Parameters: map[string]any{"orderId": "ORD-1"}}},
	})
	var lerr *LogicError
	if err == nil || !errorsAsLogic(err, &lerr) || lerr.Status != http.StatusServiceUnavailable || lerr.Code != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got err=%v", err)
	}

	// 2. MaxRows > 5000 or rows > maxRows rejected deterministically.
	_, err = rt.ExecuteLogicBatch(ctx, caller, "supply_chain", "classifyDisruption", LogicBatchRequest{
		ProviderMode: ProviderModeReplay,
		MaxRows:      1,
		Rows: []LogicBatchRowInput{
			{RowIndex: 0, Parameters: map[string]any{"orderId": "ORD-1"}},
			{RowIndex: 1, Parameters: map[string]any{"orderId": "ORD-1"}},
		},
	})
	if err == nil || !errorsAsLogic(err, &lerr) || lerr.Code != "AIP_LOGIC_MAX_ROWS_EXCEEDED" {
		t.Fatalf("expected AIP_LOGIC_MAX_ROWS_EXCEEDED, got err=%v", err)
	}

	// 3. Replay mode with onError=QUARANTINE isolates schema-invalid row ORD-BAD while passing ORD-1 and recording quota usage.
	batchRes, err := rt.ExecuteLogicBatch(ctx, caller, "supply_chain", "classifyDisruption", LogicBatchRequest{
		ProviderMode: ProviderModeReplay,
		Concurrency:  2,
		OnError:      "QUARANTINE",
		Rows: []LogicBatchRowInput{
			{RowIndex: 0, Parameters: map[string]any{"orderId": "ORD-1"}},
			{RowIndex: 1, Parameters: map[string]any{"orderId": "ORD-BAD"}},
		},
	})
	if err != nil {
		t.Fatalf("replay batch QUARANTINE failed: %v", err)
	}
	if batchRes.SucceededRows != 1 || batchRes.QuarantinedRows != 1 {
		t.Fatalf("expected 1 succeeded + 1 quarantined, got %+v", batchRes)
	}
	if !batchRes.Results[0].OK || batchRes.Results[1].OK || batchRes.Results[1].ErrorCode != "LOGIC_OUTPUT_SCHEMA_INVALID" {
		t.Fatalf("unexpected row results: %+v", batchRes.Results)
	}
	usage, err := rt.Quotas.SummarizeUsage(ctx, 1, 20)
	if err != nil || usage.TotalCalls < 1 || usage.TotalTokens == 0 {
		t.Fatalf("expected usage ledger recorded for batch rows, got %+v err=%v", usage, err)
	}

	// 4. Live mode with cloud provider reversibly redacts outbound PII before provider.Stream and restores output!
	mockProv := &cloudMockProvider{
		replyFn: func(req ProviderRequest) (string, error) {
			txt := req.Messages[0].Content[0].Text
			if strings.Contains(txt, "13900139000") {
				t.Errorf("outbound prompt leaked raw phone to cloud LLM: %s", txt)
			}
			// Echo placeholder back so RestoreBlocks restores it for the authorized caller.
			return `{"severity":"MEDIUM","summary":"Notify ` + extractFirstPlaceholder(txt) + `"}`, nil
		},
	}
	liveRes, err := rt.ExecuteLogicBatch(ctx, caller, "supply_chain", "classifyDisruption", LogicBatchRequest{
		ProviderMode:         ProviderModeLive,
		Concurrency:          2,
		OnError:              "FAIL",
		LiveProviderOverride: mockProv,
		Rows: []LogicBatchRowInput{
			{RowIndex: 0, Parameters: map[string]any{"orderId": "ORD-9", "notes": "Call 13900139000 urgently"}},
		},
	})
	if err != nil {
		t.Fatalf("live batch with PII redaction failed: %v", err)
	}
	outMap := liveRes.Results[0].Output.(map[string]any)
	if !strings.Contains(outMap["summary"].(string), "13900139000") {
		t.Fatalf("expected restored authorized phone in output, got %v", outMap)
	}
}

func errorsAsLogic(err error, target **LogicError) bool {
	if le, ok := err.(*LogicError); ok {
		*target = le
		return true
	}
	return false
}

func extractFirstPlaceholder(s string) string {
	idx := strings.Index(s, "<PII_")
	if idx < 0 {
		return ""
	}
	end := strings.Index(s[idx:], ">")
	if end < 0 {
		return ""
	}
	return s[idx : idx+end+1]
}
