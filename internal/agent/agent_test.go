package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
)

type staticOnts map[string]*spec.CompiledOntology

func (m staticOnts) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	k := omsclient.OntologyFromContext(ctx)
	if k == "" {
		for _, v := range m {
			return v, nil
		}
	}
	return m[k], nil
}

func compileExample(t *testing.T, relDir string) *spec.CompiledOntology {
	t.Helper()
	dir := filepath.Join("..", "..", relDir)
	files, diags := spec.LoadFS(os.DirFS(dir), dir)
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS %s: %v", relDir, diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile %s: %v", relDir, cdiags)
	}
	return ont
}

func TestAgentLoopScenarioApprovalSubagentAndCompaction(t *testing.T) {
	scOnt := compileExample(t, "examples/supply-chain")
	eaOnt := compileExample(t, "examples/enterprise-agent")

	var scenarioCommitted atomic.Bool
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/objects/SupplyAlert/search"):
			_, _ = w.Write([]byte(`{"data":[{"type":"SupplyAlert","pk":"ALT-1001","properties":{"severity":"CRITICAL","status":"OPEN"}}]}`))
		case strings.HasSuffix(r.URL.Path, "/objects/InventoryPosition/search"):
			_, _ = w.Write([]byte(`{"data":[{"type":"InventoryPosition","pk":"INV-SG-MCU","properties":{"warehouseId":"WH-SG","onHandQty":4800,"allocatedQty":1200}}]}`))
		case strings.HasSuffix(r.URL.Path, "/functions/simulateNetworkResilience/execute"):
			_, _ = w.Write([]byte(`{"output":{"region":"ALL","networkFillRatePct":84.5,"criticalAlerts":2,"totalRevenueAtRiskUsd":2500000}}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios") && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"scenarioId":"scn-test-01","status":"OPEN"}`))
		case strings.HasSuffix(r.URL.Path, "/actions/reallocateWarehouseStock/apply"):
			if r.Header.Get("X-Onto-Scenario") != "scn-test-01" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"actionRid":"ri.scn.1","edits":{"modified":[{"type":"InventoryPosition","pk":"INV-SG-MCU"}],"created":[{"type":"Shipment","pk":"SHP-XFER-1"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/scn-test-01") && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"scenarioId":"scn-test-01","status":"OPEN","summary":{"modified":[{"type":"InventoryPosition","pk":"INV-SG-MCU"}],"created":[{"type":"Shipment","pk":"SHP-XFER-1"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/scn-test-01/propose"):
			_, _ = w.Write([]byte(`{"scenarioId":"scn-test-01","status":"PENDING_APPROVAL"}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/scn-test-01/commit"):
			scenarioCommitted.Store(true)
			_, _ = w.Write([]byte(`{"scenarioId":"scn-test-01","status":"COMMITTED"}`))
		default:
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	defer backendSrv.Close()

	store := NewMemoryStore()
	rt := NewRuntime(store, staticOnts{"supply_chain": scOnt, "enterprise_agent": eaOnt}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{
		QueryURL:   backendSrv.URL,
		ActionURL:  backendSrv.URL,
		HTTPClient: backendSrv.Client(),
	})
	rt.Skills = NewSkillRegistry(filepath.Join("..", "..", ".ontology", "skills"))

	// 1. Create supply_chain session in default mode and ask to simulate + reallocate stock -> stages in CoW Scenario & pauses for approval!
	operator := Caller{ID: "ops_wang", Groups: []string{"operators"}}
	sess, err := rt.CreateSession(context.Background(), operator, CreateSessionInput{
		Ontology:       "supply_chain",
		Surface:        SurfaceWebConsole,
		PermissionMode: ModeDefault,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sess, err = rt.SendMessage(context.Background(), operator, sess.SessionID, "评估高危中断告警并推演执行新加坡仓库调拨", "", "", "", false)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if sess.Status != SessionWaitingApproval {
		t.Fatalf("status = %s, want WAITING_APPROVAL", sess.Status)
	}
	if sess.ActiveScenarioID != "scn-test-01" {
		t.Fatalf("activeScenarioId = %q, want scn-test-01", sess.ActiveScenarioID)
	}

	// 2. Non-approver cannot approve SCENARIO_PROMOTE; authorized approver succeeds, commits scenario, and resumes loop to completion!
	approvals, _ := store.ListApprovals(context.Background(), ApprovalFilter{SessionID: sess.SessionID, Status: ApprovalPending})
	if len(approvals) != 1 {
		t.Fatalf("pending approvals = %d, want 1", len(approvals))
	}
	if _, _, err := rt.DecideApproval(context.Background(), operator, approvals[0].ApprovalID, true, "self approve", false); err == nil {
		t.Fatalf("expected non-approver to be rejected")
	}
	approver := Caller{ID: "reviewer_chen", Groups: []string{"approvers"}}
	decided, _, err := rt.DecideApproval(context.Background(), approver, approvals[0].ApprovalID, true, "核实库存充足，同意空运调拨", false)
	if err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}
	if decided.Status != ApprovalApproved || !scenarioCommitted.Load() {
		t.Fatalf("expected APPROVED + scenario committed, got status=%s committed=%v", decided.Status, scenarioCommitted.Load())
	}
	finalSess, _ := store.GetSession(context.Background(), sess.SessionID)
	if finalSess.Status != SessionCompleted {
		t.Fatalf("final status = %s, want COMPLETED", finalSess.Status)
	}

	// 3. Test Subagent fan-out (depth=1 + read-only ceiling)
	subSess, err := rt.CreateSession(context.Background(), approver, CreateSessionInput{
		Ontology:       "supply_chain",
		PermissionMode: ModeDefault,
	})
	if err != nil {
		t.Fatalf("CreateSession subagent test: %v", err)
	}
	subSess, err = rt.SendMessage(context.Background(), approver, subSess.SessionID, "派发子代理深度审计当前供应链风险", "", "", "", false)
	if err != nil {
		t.Fatalf("SendMessage subagent: %v", err)
	}
	children, _ := store.ListSessions(context.Background(), SessionFilter{ParentSessionID: subSess.SessionID})
	if len(children) != 1 || children[0].SubagentRole != "auditor" || children[0].PermissionMode != ModePlan {
		t.Fatalf("expected 1 read-only auditor child session, got %+v", children)
	}

	// 4. Test /compact + ForkSession + SSE event replay
	cp, err := rt.CompactSession(context.Background(), finalSess.SessionID, "test compact")
	if err != nil || !cp.IsCompactionBoundary {
		t.Fatalf("CompactSession failed: %v", err)
	}
	forked, err := store.ForkSession(context.Background(), finalSess.SessionID, "ags-fork-1", approver.ID, 2)
	if err != nil || forked.ForkedFromSessionID != finalSess.SessionID {
		t.Fatalf("ForkSession failed: %v", err)
	}
	events, _ := store.ListEventsAfter(context.Background(), finalSess.SessionID, 0)
	if len(events) < 4 {
		t.Fatalf("expected persisted SSE events for Last-Event-ID replay, got %d", len(events))
	}
}

func TestHooksAndDevWorkspaceJail(t *testing.T) {
	// 1. D01/T18 DataClassificationGuardHook blocks cloud LLM on L3_SENSITIVE
	chain := NewDefaultHookChain()
	dec := chain.Run(context.Background(), HookInput{
		Phase:           HookPreModelCall,
		DataLevel:       "L3_SENSITIVE",
		ProviderIsCloud: true,
	})
	if dec.Allow || !strings.Contains(dec.BlockReason, "L3_SENSITIVE") {
		t.Fatalf("expected L3_SENSITIVE cloud block, got %+v", dec)
	}

	// 2. SecretRedactorHook strips bearer tokens & API keys
	outDec := chain.Run(context.Background(), HookInput{
		Phase:      HookPostToolUse,
		OutputText: "Authorization: Bearer secret_token_1234567890abcdef and sk-ant-api03-abcdefghijklmno and postgres://onto:supersecret@localhost:5432/db",
	})
	if strings.Contains(outDec.MutatedText, "secret_token_123456") || strings.Contains(outDec.MutatedText, "supersecret") {
		t.Fatalf("SecretRedactorHook failed to redact secrets: %s", outDec.MutatedText)
	}

	// 3. DevWorkspace Jail prevents traversal & enforces read-before-edit + Unified Diff
	tmp := t.TempDir()
	target := filepath.Join(tmp, "hello.txt")
	_ = os.WriteFile(target, []byte("line1\nhello world\nline3\n"), 0o644)
	ws, err := NewDevWorkspace(tmp)
	if err != nil {
		t.Fatalf("NewDevWorkspace: %v", err)
	}
	if _, err := ws.ResolvePath("../../etc/passwd"); err == nil || !strings.Contains(err.Error(), "WORKSPACE_JAIL_VIOLATION") {
		t.Fatalf("expected workspace jail block, got %v", err)
	}
	if _, _, _, err := ws.PreviewEdit("sess-1", "hello.txt", "hello world", "hello ontology"); err == nil || !strings.Contains(err.Error(), "READ_BEFORE_EDIT_REQUIRED") {
		t.Fatalf("expected read-before-edit error, got %v", err)
	}
	if _, err := ws.Read("sess-1", "hello.txt", 1, 10); err != nil {
		t.Fatalf("Read: %v", err)
	}
	diff, err := ws.ApplyEdit("sess-1", "hello.txt", "hello world", "hello ontology")
	if err != nil || !strings.Contains(diff, "-hello world") || !strings.Contains(diff, "+hello ontology") {
		t.Fatalf("ApplyEdit diff unexpected: err=%v diff=%s", err, diff)
	}
	if !IsSafeBashCommand("git status") || IsSafeBashCommand("rm -rf /") || IsSafeBashCommand("git status; rm -rf /") {
		t.Fatalf("IsSafeBashCommand allowlist check failed")
	}
}

func TestOfficialAnthropicAndOpenAIStreamingProviders(t *testing.T) {
	// 1. Anthropic official SDK streaming wire-format contract test (with prompt caching & tool_use).
	var gotAnthropicCache bool
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rawBody, _ := json.Marshal(body)
		gotAnthropicCache = strings.Contains(string(rawBody), `"cache_control"`)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"stop_reason":null,"usage":{"input_tokens":120,"cache_read_input_tokens":80,"output_tokens":0}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello from Anthropic SDK"}}`,
			``,
			`event: content_block_stop`,
			`data: {"type":"content_block_stop","index":0}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n") + "\n"))
	}))
	defer anthSrv.Close()

	ap := &AnthropicProvider{APIKey: "test-key", BaseURL: anthSrv.URL, Model: "claude-sonnet-4-5", HTTPClient: anthSrv.Client()}
	var streamed strings.Builder
	resp, err := ap.Stream(context.Background(), ProviderRequest{
		SystemBlocks: []SystemBlock{{Text: "System rules", CacheControl: true}},
		Messages:     []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: "hi"}}}},
		Tools:        []ToolDef{{Name: "ontology_get", Description: "get", InputSchema: objSchema(map[string]any{"pk": propStr("pk")}, "pk")}},
	}, func(d ProviderDelta) {
		if d.Kind == "text" {
			streamed.WriteString(d.Text)
		}
	})
	if err != nil {
		t.Fatalf("AnthropicProvider.Stream: %v", err)
	}
	if !gotAnthropicCache {
		t.Fatalf("expected Anthropic cache_control breakpoint in wire JSON")
	}
	if streamed.String() != "Hello from Anthropic SDK" || resp.Usage.CacheReadTokens != 80 {
		t.Fatalf("Anthropic response unexpected: text=%q usage=%+v", streamed.String(), resp.Usage)
	}

	// 2. OpenAI official SDK streaming wire-format contract test.
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello from OpenAI SDK"},"finish_reason":null}]}`,
			``,
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-4o-mini","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":95,"completion_tokens":11,"total_tokens":106}}`,
			``,
			`data: [DONE]`,
			``,
		}, "\n") + "\n"))
	}))
	defer oaiSrv.Close()

	op := &OpenAIProvider{APIKey: "test-key", BaseURL: oaiSrv.URL + "/v1", Model: "gpt-4o-mini", HTTPClient: oaiSrv.Client()}
	streamed.Reset()
	oresp, err := op.Stream(context.Background(), ProviderRequest{
		SystemBlocks: []SystemBlock{{Text: "System"}},
		Messages:     []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: "hi"}}}},
	}, func(d ProviderDelta) {
		if d.Kind == "text" {
			streamed.WriteString(d.Text)
		}
	})
	if err != nil {
		t.Fatalf("OpenAIProvider.Stream: %v", err)
	}
	if streamed.String() != "Hello from OpenAI SDK" || oresp.Usage.InputTokens != 95 {
		t.Fatalf("OpenAI response unexpected: text=%q usage=%+v", streamed.String(), oresp.Usage)
	}

	// 3. HTTP Handler smoke check with auth enforcement.
	h := &Handler{Runtime: NewRuntime(NewMemoryStore(), staticOnts{}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{}), Auth: auth.HeaderAuthenticator{}}
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/agent/capabilities", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /capabilities = %d, want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agent/capabilities", nil)
	req.Header.Set("X-Actor", "finance_zhang")
	rec = httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated /capabilities = %d body=%s", rec.Code, rec.Body.String())
	}
}
