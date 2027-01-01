package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestMCPSkillSlashPromptsListRenderAndSecurityTrim(t *testing.T) {
	// Mock query backend returning authorized markdown for WO-1 and 403 for WO-SECRET.
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/ontologies/mro/objects/context" {
			var body struct {
				Seeds []map[string]string `json:"seeds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Seeds) > 0 && body.Seeds[0]["pk"] == "WO-SECRET" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"errorCode":"FORBIDDEN","message":"marking denied"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"markdown":"### WorkOrder/WO-1\n- status: OPEN\n- aircraft: B-1001"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer querySrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 3,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", PrimaryKey: "id"},
		},
		SkillTypes: map[string]*spec.SkillType{
			"aogTriageSop": {
				APIName:     "aogTriageSop",
				DisplayName: "AOG Emergency Triage SOP",
				Description: "Standard operating procedure for Aircraft-on-Ground hydraulic triage.",
				When:        "WorkOrder priority == CRITICAL",
				Triggers:    []string{"AOG", "hydraulic leak"},
				Steps: []spec.SkillStep{
					{ID: "assess", Title: "Inspect Defect", Instruction: "Run severity scoring.", FunctionType: "scoreDefect"},
					{ID: "dispatch", Title: "Dispatch Crew", Instruction: "Assign maintenance bay.", ActionType: "dispatchCrew"},
				},
				ActionTypes:   []string{"dispatchCrew"},
				FunctionTypes: []string{"scoreDefect"},
			},
		},
	}

	srv := &Server{
		Ontologies:    fixedOnt{ont},
		Backend:       &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "mro"},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: []byte("0123456789abcdef0123456789abcdef"),
	}
	handler := srv.Routes()
	call := func(method string, params map[string]any) map[string]any {
		if params == nil {
			params = map[string]any{}
		}
		params["_meta"] = map[string]any{
			MetaProtocolVersion:    ProtocolVersion,
			MetaClientInfo:         map[string]any{"name": "test", "version": "1"},
			MetaClientCapabilities: map[string]any{},
		}
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  method,
			"params":  params,
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
		req.Header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok && name != "" {
			req.Header.Set("Mcp-Name", name)
		}
		req.Header.Set("X-Actor", "alice")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	// 1. prompts/list must expose skill_aogTriageSop
	listOut := call("prompts/list", map[string]any{})
	resMap, _ := listOut["result"].(map[string]any)
	prompts, _ := resMap["prompts"].([]any)
	foundSkill := false
	for _, item := range prompts {
		pm, _ := item.(map[string]any)
		if pm["name"] == "skill_aogTriageSop" {
			foundSkill = true
			break
		}
	}
	if !foundSkill {
		t.Fatalf("expected skill_aogTriageSop in prompts/list, got %+v", listOut)
	}

	// 2. prompts/get renders SOP steps, tool checklist, and live authorized anchor context
	getOut := call("prompts/get", map[string]any{
		"name": "skill_aogTriageSop",
		"arguments": map[string]any{
			"task":              "Investigate bay 4 hydraulic drop",
			"contextObjectType": "WorkOrder",
			"contextPk":         "WO-1",
		},
	})
	getRes, _ := getOut["result"].(map[string]any)
	msgs, _ := getRes["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 rendered prompt message, got %+v", getOut)
	}
	content, _ := msgs[0].(map[string]any)["content"].(map[string]any)
	text, _ := content["text"].(string)
	for _, want := range []string{
		"AOG Emergency Triage SOP",
		"fn_scoreDefect",
		"action_dispatchCrew",
		"Authorized Ontology Context",
		"WorkOrder/WO-1",
		"Investigate bay 4 hydraulic drop",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered skill prompt missing %q:\n%s", want, text)
		}
	}

	// 3. Unauthorized anchor object returns JSON-RPC invalid params error (zero-leak)
	denied := call("prompts/get", map[string]any{
		"name": "skill_aogTriageSop",
		"arguments": map[string]any{
			"contextObjectType": "WorkOrder",
			"contextPk":         "WO-SECRET",
		},
	})
	if denied["error"] == nil {
		t.Fatalf("expected error for forbidden anchor object WO-SECRET, got %+v", denied)
	}
}
