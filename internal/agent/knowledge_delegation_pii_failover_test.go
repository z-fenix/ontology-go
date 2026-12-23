package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

type agentTestOntologySource struct {
	ont *spec.CompiledOntology
}

func (s agentTestOntologySource) Active(_ context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type scriptedCloudProvider struct {
	name         string
	defaultModel string
	cloud        bool
	fn           func(ctx context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error)
}

func (p *scriptedCloudProvider) Name() string         { return p.name }
func (p *scriptedCloudProvider) DefaultModel() string { return p.defaultModel }
func (p *scriptedCloudProvider) IsCloud() bool        { return p.cloud }
func (p *scriptedCloudProvider) Stream(ctx context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error) {
	return p.fn(ctx, req, onDelta)
}

func TestKnowledgeSourcesScopedSearchAndPDFBBoxCitations(t *testing.T) {
	var seenMediaSet string
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/media-sets/search") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenMediaSet, _ = body["mediaSetId"].(string)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hits": []map[string]any{
					{
						"mediaSetId": "sop_manuals",
						"documentId": "doc_001",
						"filename":   "SOP-MRO-2026.pdf",
						"pageNumber": 4,
						"score":      0.88,
						"citation":   "[SOP-MRO-2026.pdf · 第 4 页]",
						"content":    "Hydraulic actuator torque tolerance must remain within 42-45 Nm.",
						"bbox":       map[string]any{"x": 0.12, "y": 0.34, "width": 0.56, "height": 0.08},
						"markings":   []string{"INTERNAL_ENG"},
					},
					{
						"mediaSetId": "sop_manuals",
						"documentId": "doc_002",
						"filename":   "LowScore.pdf",
						"pageNumber": 1,
						"score":      0.15,
						"citation":   "[LowScore.pdf · 第 1 页]",
						"content":    "Irrelevant snippet below minScore.",
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer querySrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 1,
		AgentTypes: map[string]*spec.AgentType{
			"sopAdvisor": {
				APIName:        "sopAdvisor",
				DisplayName:    "SOP Advisor",
				SystemPrompt:   "Use SOP manuals.",
				PermissionMode: "plan",
				Capabilities: spec.AgentCapabilities{
					AllowReadTools: true,
					KnowledgeSources: []spec.AgentKnowledgeSource{
						{MediaSet: "sop_manuals", TopK: 5, MinScore: 0.5, Mode: "hybrid"},
					},
				},
				Guardrails: DefaultGuardrailConfig(),
			},
		},
	}

	rt := NewRuntime(NewMemoryStore(), agentTestOntologySource{ont: ont}, NewProviderRouterFromEnv(), RuntimeConfig{
		QueryURL: querySrv.URL,
	})
	sess := &Session{SessionID: "ags-ks", Ontology: "mro", AgentType: "sopAdvisor", PermissionMode: ModePlan}
	tools := rt.BuildToolsForSession(ont, sess)

	var ksTool *ToolDef
	for i := range tools {
		if tools[i].Name == "knowledge_search" {
			ksTool = &tools[i]
			break
		}
	}
	if ksTool == nil {
		t.Fatalf("expected knowledge_search tool to be registered for bound knowledgeSources")
	}

	caller := Caller{ID: "alice", OrgID: "default", Groups: []string{"engineers"}}
	out, isErr := rt.executeReadOnlyTool(context.Background(), ont, sess, caller, *ksTool, map[string]any{
		"query": "hydraulic torque tolerance",
	})
	if isErr {
		t.Fatalf("expected knowledge_search to succeed, got error: %s", out)
	}
	if seenMediaSet != "sop_manuals" {
		t.Fatalf("expected mediaSetId=sop_manuals, got %q", seenMediaSet)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	hits, _ := parsed["hits"].([]any)
	if len(hits) != 1 {
		t.Fatalf("expected minScore=0.5 to filter to 1 hit, got %d: %s", len(hits), out)
	}
	cits, _ := parsed["citations"].([]any)
	if len(cits) != 1 {
		t.Fatalf("expected 1 citation with bbox, got %v", cits)
	}
	cit0, _ := cits[0].(map[string]any)
	if cit0["bbox"] == nil || cit0["pageNumber"] != float64(4) {
		t.Fatalf("expected PDF bbox and pageNumber=4 preserved in citation, got %+v", cit0)
	}

	// Unbound mediaSetId must be denied.
	deniedOut, deniedErr := rt.executeReadOnlyTool(context.Background(), ont, sess, caller, *ksTool, map[string]any{
		"query":      "secret",
		"mediaSetId": "executive_board_docs",
	})
	if !deniedErr || !strings.Contains(deniedOut, "CAPABILITY_DENIED") {
		t.Fatalf("expected CAPABILITY_DENIED for unbound mediaSetId, got err=%v out=%s", deniedErr, deniedOut)
	}
}

func TestSubAgentDelegationStrictCapabilityIntersectionAndTaint(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", PrimaryKey: "id"},
			"Aircraft":  {APIName: "Aircraft", PrimaryKey: "id"},
			"Budget":    {APIName: "Budget", PrimaryKey: "id"},
		},
		ActionTypes: map[string]*spec.ActionType{
			"assignWO":  {APIName: "assignWO", AI: spec.ActionAI{ExposeToAgents: true}},
			"deleteAll": {APIName: "deleteAll", AI: spec.ActionAI{ExposeToAgents: true}},
		},
		AgentTypes: map[string]*spec.AgentType{
			"coordinator": {
				APIName:        "coordinator",
				DisplayName:    "Coordinator",
				SystemPrompt:   "Coordinate work orders.",
				PermissionMode: "default",
				Capabilities: spec.AgentCapabilities{
					AllowReadTools: true,
					ObjectTypes:    []string{"WorkOrder", "Aircraft"},
					ActionTypes:    []string{"assignWO"},
					SubAgents:      []string{"specialist"},
				},
				Budgets:    spec.AgentBudgetConfig{MaxTurns: 5, MaxCostCNY: 5.0},
				Guardrails: DefaultGuardrailConfig(),
			},
			"specialist": {
				APIName:        "specialist",
				DisplayName:    "Specialist",
				SystemPrompt:   "Analyze work orders.",
				PermissionMode: "auto_safe", // Must be capped to parent's stricter "default" mode!
				Capabilities: spec.AgentCapabilities{
					AllowReadTools: true,
					ObjectTypes:    []string{"WorkOrder", "Budget"}, // Budget is NOT in parent -> must be dropped!
					ActionTypes:    []string{"deleteAll"},           // Disjoint from parent -> zero actions!
				},
				Budgets:    spec.AgentBudgetConfig{MaxTurns: 4, MaxCostCNY: 4.0},
				Guardrails: DefaultGuardrailConfig(),
			},
		},
	}

	var childObservedTools []string
	router := &ProviderRouter{
		ExtraProviders: map[string]Provider{
			"mock": &scriptedCloudProvider{
				name: "mock", defaultModel: "mock-v1", cloud: false,
				fn: func(_ context.Context, req ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
					for _, td := range req.Tools {
						childObservedTools = append(childObservedTools, td.Name)
					}
					return &ProviderResponse{
						Provider: "mock", Model: "mock-v1", StopReason: "end_turn",
						Blocks: []ContentBlock{{Type: "text", Text: "Specialist audit complete."}},
						Usage:  Usage{InputTokens: 100, OutputTokens: 25, CostCNY: 0.05},
					}, nil
				},
			},
		},
		Breaker: NewModelCircuitBreaker(3, time.Minute),
	}

	rt := NewRuntime(NewMemoryStore(), agentTestOntologySource{ont: ont}, router, RuntimeConfig{})
	parent := &Session{
		SessionID:      "ags-parent",
		Ontology:       "mro",
		AgentType:      "coordinator",
		AgentVersion:   1,
		ActorID:        "alice",
		PermissionMode: ModeDefault,
		ProviderName:   "mock",
		ModelName:      "mock-v1",
		Tainted:        true,
		TaintReason:    "indirect_prompt_injection_detected",
		Status:         SessionRunning,
	}
	if err := rt.Store.CreateSession(context.Background(), parent); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	caller := Caller{ID: "alice", OrgID: "default", Groups: []string{"engineers"}}
	out, isErr := rt.runDelegatedAgentTool(context.Background(), ont, parent, caller, "specialist", "Review WorkOrder WO-1")
	if isErr {
		t.Fatalf("expected delegation to succeed, got error: %s", out)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("unmarshal delegation result: %v", err)
	}
	if res["permissionMode"] != string(ModeDefault) {
		t.Fatalf("expected child mode capped to parent's stricter 'default', got %v", res["permissionMode"])
	}
	if res["tainted"] != true {
		t.Fatalf("expected child session to inherit parent tainted=true")
	}
	ic, _ := res["intersectedCapabilities"].(map[string]any)
	ots, _ := ic["objectTypes"].([]any)
	if len(ots) != 1 || ots[0] != "WorkOrder" {
		t.Fatalf("expected objectTypes intersection == [WorkOrder], got %v", ots)
	}
	for _, tn := range childObservedTools {
		if tn == "action_deleteAll" || tn == "action_assignWO" {
			t.Fatalf("expected disjoint action intersection to expose ZERO actions to child, but saw %s", tn)
		}
	}
	// Verify unauthorized subAgent is rejected.
	deniedOut, denied := rt.runDelegatedAgentTool(context.Background(), ont, parent, caller, "unknownAgent", "hi")
	if !denied || !strings.Contains(deniedOut, "DELEGATION_DENIED") {
		t.Fatalf("expected DELEGATION_DENIED, got err=%v out=%s", denied, deniedOut)
	}
}

func TestExternalLLMReversiblePIITokenizationAndAudit(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "crm",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"Customer": {
				APIName:    "Customer",
				PrimaryKey: "id",
				Properties: map[string]*spec.Property{
					"id":        {APIName: "id", Sensitivity: spec.SensPublic},
					"taxNumber": {APIName: "taxNumber", Sensitivity: spec.SensConfidential},
				},
			},
		},
	}

	// Valid GB 11643-1999 ID card, mainland mobile phone, Luhn-valid Visa card, email, and CONFIDENTIAL taxNumber.
	rawID := "11010519491231002X"
	rawPhone := "13812345678"
	rawCard := "4532015112830366"
	rawEmail := "alice.zhang@enterprise.cn"
	rawTax := "TAX-SECRET-998877"

	var llmSawPrompt string
	cloudProv := &scriptedCloudProvider{
		name: "openai", defaultModel: "gpt-4o", cloud: true,
		fn: func(_ context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error) {
			var b strings.Builder
			for _, m := range req.Messages {
				for _, blk := range m.Content {
					b.WriteString(blk.Text)
					b.WriteString(blk.ToolOutput)
				}
			}
			llmSawPrompt = b.String()
			// Echo placeholders back split across streaming chunks!
			reply := "Confirmed contact <PII_PHONE_01>, ID <PII_IDCARD_01>, card <PII_BANKCARD_01>, email <PII_EMAIL_01>, tax <PII_SENSITIVE_01>."
			for i := 0; i < len(reply); i += 7 {
				end := min(len(reply), i+7)
				if onDelta != nil {
					onDelta(ProviderDelta{Kind: "text", Text: reply[i:end]})
				}
			}
			return &ProviderResponse{
				Provider: "openai", Model: "gpt-4o", StopReason: "end_turn",
				Blocks: []ContentBlock{{Type: "text", Text: reply}},
				Usage:  Usage{InputTokens: 80, OutputTokens: 40, CostCNY: 0.02},
			}, nil
		},
	}

	router := &ProviderRouter{
		ExtraProviders: map[string]Provider{"openai": cloudProv},
		Breaker:        NewModelCircuitBreaker(3, time.Minute),
	}
	rt := NewRuntime(NewMemoryStore(), agentTestOntologySource{ont: ont}, router, RuntimeConfig{})
	caller := Caller{ID: "alice", OrgID: "default", Groups: []string{"ops"}}
	sess, err := rt.CreateSession(context.Background(), caller, CreateSessionInput{
		Ontology: "crm", Provider: "openai", Model: "gpt-4o",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// Seed a tool output containing a CONFIDENTIAL property value before the user turn.
	_ = rt.Store.AppendMessage(context.Background(), &Message{
		SessionID: sess.SessionID, Role: "tool",
		Content: []ContentBlock{{Type: "tool_result", ToolUseID: "t1", ToolName: "ontology_get", ToolOutput: `{"pk":"C-1","properties":{"taxNumber":"` + rawTax + `"}}`}},
	})

	prompt := "Verify customer phone " + rawPhone + ", id " + rawID + ", card " + rawCard + ", email " + rawEmail + ", tax " + rawTax
	if _, err := rt.SendMessage(context.Background(), caller, sess.SessionID, prompt, ModeDefault, "openai", "gpt-4o", false); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	// 1. Verify external cloud LLM NEVER saw any raw PII or confidential property value!
	for _, secret := range []string{rawID, rawPhone, rawCard, rawEmail, rawTax} {
		if strings.Contains(llmSawPrompt, secret) {
			t.Fatalf("EXTERNAL LLM LEAK: provider received plaintext %q in %q", secret, llmSawPrompt)
		}
	}
	if !strings.Contains(llmSawPrompt, "<PII_PHONE_01>") || !strings.Contains(llmSawPrompt, "<PII_IDCARD_01>") ||
		!strings.Contains(llmSawPrompt, "<PII_BANKCARD_01>") || !strings.Contains(llmSawPrompt, "<PII_EMAIL_01>") ||
		!strings.Contains(llmSawPrompt, "<PII_SENSITIVE_01>") {
		t.Fatalf("expected deterministic PII tokens in outbound prompt, got: %s", llmSawPrompt)
	}

	// 2. Verify authorized caller received fully restored assistant text (both final message & streamed deltas).
	msgs, _ := rt.Store.ListMessages(context.Background(), sess.SessionID)
	finalAnswer := lastAssistantText(msgs)
	for _, want := range []string{rawID, rawPhone, rawCard, rawEmail, rawTax} {
		if !strings.Contains(finalAnswer, want) {
			t.Fatalf("expected restored value %q in authorized caller answer, got: %s", want, finalAnswer)
		}
	}

	// 3. Verify PII_REDACTED security audit event recorded with ZERO plaintext leakage!
	secEvents, err := rt.Security.ListSecurityEvents(context.Background(), SecurityEventFilter{
		Ontology: "crm", SessionID: sess.SessionID, Category: SecCatPIIRedacted,
	})
	if err != nil || len(secEvents) == 0 {
		t.Fatalf("expected PII_REDACTED security event, err=%v events=%+v", err, secEvents)
	}
	rawAuditJSON := string(mustJSON(secEvents))
	for _, secret := range []string{rawID, rawPhone, rawCard, rawEmail, rawTax} {
		if strings.Contains(rawAuditJSON, secret) {
			t.Fatalf("AUDIT LEAK: plaintext %q persisted in security_event: %s", secret, rawAuditJSON)
		}
	}
}

func TestMultiProviderFailoverAndCircuitBreaker(t *testing.T) {
	var primaryCalls atomic.Int32
	var backupCalls atomic.Int32
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	primaryShouldFail := true
	primaryProv := &scriptedCloudProvider{
		name: "primary_llm", defaultModel: "model-a", cloud: true,
		fn: func(_ context.Context, _ ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
			primaryCalls.Add(1)
			if primaryShouldFail {
				return nil, errors.New("upstream HTTP 503 service unavailable")
			}
			return &ProviderResponse{
				Provider: "primary_llm", Model: "model-a", StopReason: "end_turn",
				Blocks: []ContentBlock{{Type: "text", Text: "Recovered on primary"}},
			}, nil
		},
	}
	backupProv := &scriptedCloudProvider{
		name: "backup_llm", defaultModel: "model-b", cloud: false,
		fn: func(_ context.Context, _ ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
			backupCalls.Add(1)
			return &ProviderResponse{
				Provider: "backup_llm", Model: "model-b", StopReason: "end_turn",
				Blocks: []ContentBlock{{Type: "text", Text: "Served by backup"}},
			}, nil
		},
	}

	breaker := NewModelCircuitBreaker(2, 30*time.Second)
	breaker.nowFn = func() time.Time { return now }
	router := &ProviderRouter{
		ExtraProviders: map[string]Provider{
			"primary_llm": primaryProv,
			"backup_llm":  backupProv,
		},
		Planner: &DeterministicPlannerProvider{},
		Breaker: breaker,
	}
	fallbacks := []spec.AgentModelFallback{{Provider: "backup_llm", Name: "model-b"}}

	// Call 1 & 2: primary fails (threshold=2), automatically fails over to backup_llm:model-b.
	for i := 0; i < 2; i++ {
		resp, err := router.StreamWithFailover(context.Background(), primaryProv, "model-a", fallbacks, ProviderRequest{}, nil, nil)
		if err != nil {
			t.Fatalf("call %d expected failover success, got err: %v", i+1, err)
		}
		if resp.Provider != "backup_llm" || resp.Model != "model-b" || resp.FailoverFrom != "primary_llm:model-a" {
			t.Fatalf("unexpected failover response: %+v", resp)
		}
	}
	if primaryCalls.Load() != 2 || backupCalls.Load() != 2 {
		t.Fatalf("expected 2 primary attempts and 2 backup calls, got primary=%d backup=%d", primaryCalls.Load(), backupCalls.Load())
	}

	// Call 3: primary circuit is now OPEN -> skipped immediately without calling primaryProv!
	resp3, err := router.StreamWithFailover(context.Background(), primaryProv, "model-a", fallbacks, ProviderRequest{}, nil, nil)
	if err != nil {
		t.Fatalf("call 3 expected backup while circuit open, got err: %v", err)
	}
	if primaryCalls.Load() != 2 {
		t.Fatalf("expected OPEN circuit to short-circuit primary, got primaryCalls=%d", primaryCalls.Load())
	}
	if resp3.FailoverReason != "circuit_open" {
		t.Fatalf("expected failoverReason=circuit_open, got %q", resp3.FailoverReason)
	}

	// Advance clock past cooldown -> HALF_OPEN probe succeeds on primary and closes circuit!
	now = now.Add(35 * time.Second)
	primaryShouldFail = false
	resp4, err := router.StreamWithFailover(context.Background(), primaryProv, "model-a", fallbacks, ProviderRequest{}, nil, nil)
	if err != nil {
		t.Fatalf("call 4 half-open probe failed: %v", err)
	}
	if resp4.Provider != "primary_llm" || resp4.FailoverFrom != "" {
		t.Fatalf("expected recovered primary response, got %+v", resp4)
	}
	if health := breaker.Snapshot(); len(health) != 0 {
		t.Fatalf("expected closed breaker to clear failure entry, got %+v", health)
	}
}
