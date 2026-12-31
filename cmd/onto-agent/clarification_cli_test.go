package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/spec"
)

type clarifyScriptProvider struct {
	step int
}

func (p *clarifyScriptProvider) Name() string         { return "openai" }
func (p *clarifyScriptProvider) DefaultModel() string { return "script-1" }
func (p *clarifyScriptProvider) IsCloud() bool        { return false }

func (p *clarifyScriptProvider) Stream(_ context.Context, req agent.ProviderRequest, _ func(agent.ProviderDelta)) (*agent.ProviderResponse, error) {
	p.step++
	if p.step == 1 {
		return &agent.ProviderResponse{
			Provider:   p.Name(),
			Model:      p.DefaultModel(),
			StopReason: "tool_use",
			Blocks: []agent.ContentBlock{{
				Type:      "tool_use",
				ToolUseID: "call_clarify_1",
				ToolName:  agent.ToolAskClarification,
				ToolInput: map[string]any{
					"question":         "Select urgency and quantity for dispatch",
					"targetActionType": "dispatchOrder",
					"fields": []map[string]any{
						{"name": "priority", "label": "Priority", "type": "enum", "required": true, "enum": []string{"LOW", "HIGH"}},
						{"name": "quantity", "label": "Quantity", "type": "integer", "required": true},
					},
				},
			}},
		}, nil
	}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		for _, b := range req.Messages[i].Content {
			if b.Type == "tool_result" && b.ToolName == agent.ToolAskClarification {
				return &agent.ProviderResponse{
					Provider:   p.Name(),
					Model:      p.DefaultModel(),
					StopReason: "end_turn",
					Blocks:     []agent.ContentBlock{{Type: "text", Text: "Dispatched with clarified parameters: " + b.ToolOutput}},
				}, nil
			}
		}
	}
	return &agent.ProviderResponse{
		Provider:   p.Name(),
		Model:      p.DefaultModel(),
		StopReason: "end_turn",
		Blocks:     []agent.ContentBlock{{Type: "text", Text: "done"}},
	}, nil
}

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(_ context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestHeadlessClarificationExitsCode22AndResumesWithClarifyFlag(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ActionTypes: map[string]*spec.ActionType{
			"dispatchOrder": {APIName: "dispatchOrder"},
		},
	}
	prov := &clarifyScriptProvider{}
	router := &agent.ProviderRouter{
		OpenAI:         &agent.OpenAIProvider{},
		ExtraProviders: map[string]agent.Provider{"openai": prov},
		Planner:        &agent.DeterministicPlannerProvider{},
	}
	rt := agent.NewRuntime(agent.NewMemoryStore(), staticOntSource{ont: ont}, router, agent.RuntimeConfig{})
	b := &localBackend{rt: rt, caller: agent.Caller{ID: "alice", Kind: "USER", OrgID: "default"}}
	ctx := context.Background()

	sess, err := b.CreateSession(ctx, agent.CreateSessionInput{
		Ontology:       "mro",
		Surface:        agent.SurfaceCLI,
		ToolDomain:     agent.ToolDomain("business"),
		PermissionMode: agent.ModeDefault,
		Provider:       "openai",
		Model:          prov.DefaultModel(),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Headless -p json mode exits cleanly with ExitWaitingClarification (22) and structured event.
	var outBuf bytes.Buffer
	code, err := runHeadlessWithOutput(ctx, b, sess, "Dispatch order", agent.ModeDefault, "openai", prov.DefaultModel(), "json", &outBuf)
	if code != ExitWaitingClarification || !errors.Is(err, errWaitingClarification) {
		t.Fatalf("expected exit code 22 and errWaitingClarification, got code=%d err=%v out=%s", code, err, outBuf.String())
	}
	var ev struct {
		Type          string                      `json:"type"`
		SessionID     string                      `json:"sessionId"`
		Clarification *agent.PendingClarification `json:"clarification"`
	}
	if err := json.Unmarshal(outBuf.Bytes(), &ev); err != nil {
		t.Fatalf("unmarshal clarification event: %v (%s)", err, outBuf.String())
	}
	if ev.Type != "clarification.requested" || ev.SessionID != sess.SessionID || ev.Clarification == nil || len(ev.Clarification.Fields) != 2 {
		t.Fatalf("unexpected clarification event: %+v", ev)
	}

	// 2. Invalid clarification payload (non-integer quantity) returns exit code 1.
	var badBuf bytes.Buffer
	badCode, badErr := runHeadlessClarify(ctx, b, sess, `{"priority":"HIGH","quantity":"not-a-num"}`, "json", &badBuf)
	if badCode != 1 || badErr == nil {
		t.Fatalf("expected validation failure exit code 1, got code=%d err=%v", badCode, badErr)
	}

	// 3. Valid --session <id> --clarify '<json>' resumes suspended session and returns 0 with final answer.
	var resumeBuf bytes.Buffer
	okCode, okErr := runHeadlessClarify(ctx, b, sess, `{"priority":"HIGH","quantity":5}`, "text", &resumeBuf)
	if okCode != 0 || okErr != nil {
		t.Fatalf("expected clarify resume exit 0, got code=%d err=%v out=%s", okCode, okErr, resumeBuf.String())
	}
	if !strings.Contains(resumeBuf.String(), "HIGH") || !strings.Contains(resumeBuf.String(), "5") {
		t.Fatalf("expected resumed answer to echo clarified values, got %q", resumeBuf.String())
	}
}

func TestTUIClarificationInlineFormRendersAndSubmits(t *testing.T) {
	sess := &agent.Session{SessionID: "sess-tui-1", Ontology: "mro", PermissionMode: agent.ModeDefault}
	var submitted map[string]any
	fb := &stubTUIBackend{onClarify: func(answers map[string]any) { submitted = answers }}
	m := newTUIModel(context.Background(), fb, sess, nil)
	m.applyEvent(agent.StreamEvent{
		Type: "clarification.requested",
		Payload: map[string]any{
			"clarificationId":  "clr_1",
			"targetActionType": "dispatchOrder",
			"question":         "Fill priority and quantity",
			"fields": []map[string]any{
				{"name": "priority", "label": "Priority", "type": "enum", "required": true, "enum": []string{"LOW", "HIGH"}},
				{"name": "quantity", "label": "Quantity", "type": "integer", "required": true},
			},
		},
	})
	if m.pendingClarify == nil || len(m.clarifyValues) != 2 || m.clarifyValues[0] != "LOW" {
		t.Fatalf("expected pendingClarify initialized with default enum LOW, got %+v %v", m.pendingClarify, m.clarifyValues)
	}
	view := m.View()
	if !strings.Contains(view, "Fill priority and quantity") || !strings.Contains(view, "Priority*") {
		t.Fatalf("expected inline clarification form card in TUI view, got:\n%s", view)
	}

	// Right arrow switches priority LOW -> HIGH; Tab moves to quantity; type "7"; Enter submits!
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = next.(tuiModel)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(tuiModel)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("7")})
	m = next.(tuiModel)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(tuiModel)
	if cmd == nil {
		t.Fatal("expected Enter on last field to return submit command")
	}
	_ = cmd()
	if submitted["priority"] != "HIGH" || submitted["quantity"] != int64(7) {
		t.Fatalf("unexpected submitted clarification answers: %+v", submitted)
	}
}

type stubTUIBackend struct {
	onClarify func(map[string]any)
}

func (s *stubTUIBackend) CreateSession(context.Context, agent.CreateSessionInput) (*agent.Session, error) {
	return nil, nil
}
func (s *stubTUIBackend) GetSession(context.Context, string) (map[string]any, error) { return nil, nil }
func (s *stubTUIBackend) SendSync(context.Context, string, string, agent.PermissionMode, string, string) (map[string]any, error) {
	return nil, nil
}
func (s *stubTUIBackend) SendAsync(context.Context, string, string, agent.PermissionMode, string, string) error {
	return nil
}
func (s *stubTUIBackend) Subscribe(context.Context, string) (<-chan agent.StreamEvent, error) {
	return nil, nil
}
func (s *stubTUIBackend) DecideApproval(context.Context, string, bool, string) error { return nil }
func (s *stubTUIBackend) AnswerClarification(_ context.Context, _, _ string, answers map[string]any, _ bool) (map[string]any, error) {
	if s.onClarify != nil {
		s.onClarify(answers)
	}
	return map[string]any{}, nil
}
func (s *stubTUIBackend) Compact(context.Context, string) error                     { return nil }
func (s *stubTUIBackend) Fork(context.Context, string) (*agent.Session, error)      { return nil, nil }
func (s *stubTUIBackend) ListSkills(context.Context, string) ([]agent.Skill, error) { return nil, nil }
