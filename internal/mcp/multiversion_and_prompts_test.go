package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func loadRichOntologyForPrompts(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	ont := loadOntology(t)
	if ont.AgentTypes == nil {
		ont.AgentTypes = map[string]*spec.AgentType{}
	}
	ont.AgentTypes["maintenanceAdvisor"] = &spec.AgentType{
		APIName:        "maintenanceAdvisor",
		DisplayName:    "Maintenance Advisor",
		Description:    "Assists line maintenance planners with work orders and fleet status.",
		SystemPrompt:   "You are a certified MRO maintenance advisor. Cite object RIDs.",
		PermissionMode: "default",
		Capabilities: spec.AgentCapabilities{
			ObjectTypes: []string{"WorkOrder"},
			ActionTypes: []string{"assignWorkOrder"},
		},
	}
	return ont
}

func newPromptHarness(t *testing.T) (*harness, *Server) {
	t.Helper()
	h := &harness{t: t, backend: &fakeBackend{}, now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)}
	be := httptest.NewServer(h.backend.handler())
	t.Cleanup(be.Close)
	s := &Server{
		Ontologies:     fixedOnt{loadRichOntologyForPrompts(t)},
		Backend:        &Backend{QueryURL: be.URL, ActionURL: be.URL, Ontology: "mro"},
		Auth:           auth.HeaderAuthenticator{},
		AllowedOrigins: []string{"https://app.example.com"},
		ConfirmSecret:  []byte("0123456789abcdef0123456789abcdef"),
		Now:            func() time.Time { return h.now },
	}
	h.srv = httptest.NewServer(s.Routes())
	t.Cleanup(h.srv.Close)
	return h, s
}

func postRawRPC(t *testing.T, url string, payload map[string]any, headers map[string]string) (*http.Response, rpcOut) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var parsed struct {
		Result map[string]any `json:"result"`
		Error  *rpcError      `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&parsed)
	return resp, rpcOut{Status: resp.StatusCode, Result: parsed.Result, Error: parsed.Error}
}

func TestHandshakeProtocolVersionsStatelessSessionsAndClose(t *testing.T) {
	for _, profile := range []string{"standard", "gm"} {
		t.Run("crypto_"+profile, func(t *testing.T) {
			t.Setenv("ONTO_CRYPTO_PROFILE", profile)
			for _, ver := range []string{ProtocolVersion20241105, ProtocolVersion20250326, ProtocolVersion20251125} {
				t.Run("ver_"+ver, func(t *testing.T) {
					h, _ := newPromptHarness(t)

					// 1. Initialize handshake (no Mcp-Method / _meta required)
					initResp, initOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      1,
						"method":  "initialize",
						"params": map[string]any{
							"protocolVersion": ver,
							"capabilities":    map[string]any{"elicitation": map[string]any{}},
							"clientInfo":      map[string]any{"name": "claude-desktop", "version": "1.0"},
						},
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a"})
					if initOut.Status != http.StatusOK || initOut.Error != nil {
						t.Fatalf("initialize %s failed: %d %+v", ver, initOut.Status, initOut.Error)
					}
					if initOut.Result["protocolVersion"] != ver {
						t.Fatalf("negotiated protocolVersion = %v, want %s", initOut.Result["protocolVersion"], ver)
					}
					sessionID := initResp.Header.Get(SessionHeader)
					if sessionID == "" || !strings.Contains(sessionID, ".") {
						t.Fatalf("missing HMAC Mcp-Session-Id header: %q", sessionID)
					}

					// 2. notifications/initialized -> 202 Accepted
					_, notifOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"method":  "notifications/initialized",
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a", SessionHeader: sessionID})
					if notifOut.Status != http.StatusAccepted {
						t.Fatalf("notifications/initialized status = %d, want 202", notifOut.Status)
					}

					// 3. ping -> 200 {}
					_, pingOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      2,
						"method":  "ping",
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a", SessionHeader: sessionID, "MCP-Protocol-Version": ver})
					if pingOut.Status != http.StatusOK || pingOut.Error != nil {
						t.Fatalf("ping failed: %+v", pingOut)
					}

					// 4. tools/list works without Mcp-Method / _meta
					_, toolsOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      3,
						"method":  "tools/list",
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a", SessionHeader: sessionID})
					if toolsOut.Status != http.StatusOK || toolsOut.Error != nil || len(toolsOut.Result["tools"].([]any)) == 0 {
						t.Fatalf("tools/list failed: %+v", toolsOut)
					}

					// 5. tools/call on human-confirmation action inherits elicitation capability from HMAC session
					_, actOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      4,
						"method":  "tools/call",
						"params": map[string]any{
							"name":      "action_assignWorkOrder",
							"arguments": map[string]any{"workOrder": "WO-1", "technician": "T-1"},
						},
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a", SessionHeader: sessionID})
					if actOut.Status != http.StatusOK || actOut.Error != nil || actOut.Result["resultType"] != "input_required" {
						t.Fatalf("expected input_required elicitation via session capability, got %+v", actOut)
					}

					// 6. Cross-principal reuse of alice's Mcp-Session-Id by bob -> 403 Forbidden
					_, hijackOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      5,
						"method":  "tools/list",
					}, map[string]string{"X-Actor": "bob", "X-Org-Id": "org-a", SessionHeader: sessionID})
					if hijackOut.Status != http.StatusForbidden {
						t.Fatalf("cross-principal session reuse status = %d, want 403", hijackOut.Status)
					}

					// 7. Handshake version without Mcp-Session-Id -> 400
					_, noSessOut := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      6,
						"method":  "tools/list",
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a", "MCP-Protocol-Version": ver})
					if noSessOut.Status != http.StatusBadRequest {
						t.Fatalf("missing session header status = %d, want 400", noSessOut.Status)
					}

					// 8. DELETE /mcp closes session -> 204, subsequent reuse -> 404
					delReq, _ := http.NewRequest(http.MethodDelete, h.srv.URL+"/mcp", nil)
					delReq.Header.Set("X-Actor", "alice")
					delReq.Header.Set("X-Org-Id", "org-a")
					delReq.Header.Set(SessionHeader, sessionID)
					delResp, err := http.DefaultClient.Do(delReq)
					if err != nil {
						t.Fatal(err)
					}
					delResp.Body.Close()
					if delResp.StatusCode != http.StatusNoContent {
						t.Fatalf("DELETE /mcp status = %d, want 204", delResp.StatusCode)
					}

					_, afterClose := postRawRPC(t, h.srv.URL+"/mcp", map[string]any{
						"jsonrpc": "2.0",
						"id":      7,
						"method":  "ping",
					}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a", SessionHeader: sessionID})
					if afterClose.Status != http.StatusNotFound {
						t.Fatalf("reusing deleted session status = %d, want 404", afterClose.Status)
					}
				})
			}
		})
	}
}

func TestPromptsListAndGetWithCallerPermissions(t *testing.T) {
	h, _ := newPromptHarness(t)

	// 1. prompts/list works over stateless 2026-07-28 and exposes both agent_* and logic_* templates.
	listOut := h.send("prompts/list", nil, nil)
	if listOut.Status != http.StatusOK || listOut.Error != nil {
		t.Fatalf("prompts/list failed: %+v", listOut)
	}
	rawPrompts := listOut.Result["prompts"].([]any)
	var names []string
	for _, item := range rawPrompts {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "agent_maintenanceAdvisor") || !strings.Contains(joined, "logic_triageWorkOrderLogic") {
		t.Fatalf("expected agent_maintenanceAdvisor and logic_triageWorkOrderLogic in prompts/list, got %v", names)
	}

	// 2. prompts/get for agent_* attaches authorized ObjectsContext when contextPk is given.
	agOut := h.send("prompts/get", map[string]any{
		"name":      "agent_maintenanceAdvisor",
		"arguments": map[string]any{"task": "Summarize overdue maintenance", "contextPk": "WO-1"},
	}, nil)
	if agOut.Status != http.StatusOK || agOut.Error != nil {
		t.Fatalf("prompts/get agent failed: %+v", agOut)
	}
	agText := agOut.Result["messages"].([]any)[0].(map[string]any)["content"].(map[string]any)["text"].(string)
	if !strings.Contains(agText, "Summarize overdue maintenance") || !strings.Contains(agText, "ri.wo.WO-1") {
		t.Fatalf("expected rendered task and RID context in agent prompt, got: %s", agText)
	}

	// 3. prompts/get for logic_* resolves objectRef with caller credentials and rejects inaccessible objects.
	logicOut := h.send("prompts/get", map[string]any{
		"name":      "logic_triageWorkOrderLogic",
		"arguments": map[string]any{"workOrder": "WO-1"},
	}, nil)
	if logicOut.Status != http.StatusOK || logicOut.Error != nil {
		t.Fatalf("prompts/get logic failed: %+v", logicOut)
	}
	logicText := logicOut.Result["messages"].([]any)[0].(map[string]any)["content"].(map[string]any)["text"].(string)
	if !strings.Contains(logicText, "WO-1") || !strings.Contains(logicText, "STRICT READ-ONLY") {
		t.Fatalf("unexpected rendered logic prompt: %s", logicText)
	}

	// 4. Unauthorized / missing objectRef returns error without leaking data.
	deniedOut := h.send("prompts/get", map[string]any{
		"name":      "logic_triageWorkOrderLogic",
		"arguments": map[string]any{"workOrder": "WO-404"},
	}, nil)
	if deniedOut.Error == nil || deniedOut.Error.Code != CodeInvalidParams {
		t.Fatalf("expected CodeInvalidParams for inaccessible objectRef, got %+v", deniedOut)
	}
}
