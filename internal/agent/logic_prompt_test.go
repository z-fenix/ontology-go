package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

// recordingProvider answers every call with a valid triage and keeps the requests.
type recordingProvider struct{ requests []ProviderRequest }

func (p *recordingProvider) Name() string         { return "openai" }
func (p *recordingProvider) DefaultModel() string { return "default-model" }
func (p *recordingProvider) IsCloud() bool        { return false }
func (p *recordingProvider) Stream(_ context.Context, req ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
	p.requests = append(p.requests, req)
	return &ProviderResponse{Blocks: []ContentBlock{{Type: "text", Text: `{"riskLevel":"LOW","actionHint":"none","confidence":0.5}`}}}, nil
}

func TestLiveCallsUseTheActivatedPrompt(t *testing.T) {
	prov := &recordingProvider{}
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	rt.DomainGov = NewMemoryDomainGovernanceStore()
	ctx := tenant.WithOrg(context.Background(), "default")
	// run returns the system prompt, the rendered template, the model and the version used.
	run := func(version string) ([4]string, error) {
		t.Helper()
		res, err := rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
			Ontology: "mro", FunctionName: "triageWorkOrder", Parameters: map[string]any{"workOrder": "WO-1"},
			PromptVersion: version, LiveProviderOverride: prov,
		})
		if err != nil {
			return [4]string{}, err
		}
		req := prov.requests[len(prov.requests)-1]
		system, _, _ := strings.Cut(req.SystemBlocks[0].Text, "\n")
		return [4]string{system, req.Messages[0].Content[0].Text, req.Model, res.PromptVersion}, nil
	}
	want := func(version string, expected [4]string) {
		t.Helper()
		if got, err := run(version); err != nil || got != expected {
			t.Errorf("version %q ran with %q (%v), want %q", version, got, err, expected)
		}
	}
	declared := [4]string{"Triage MRO work order strictly in JSON.", "Evaluate WorkOrder WO-1 ().", "gpt-4o-mini", "v1.0"}
	want("", declared)

	save := func(pv PromptVersion) *PromptVersion {
		t.Helper()
		pv.Ontology, pv.FunctionName = "mro", "triageWorkOrder"
		saved, err := rt.DomainGov.UpsertPromptVersion(ctx, pv)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	strict := save(PromptVersion{VersionTag: "strict", SystemPrompt: "Be strict.", PromptTemplate: "Strict {{workOrder}}", Model: "strict-model"})
	want("", declared) // saved, not activated
	want("strict", [4]string{"Be strict.", "Strict WO-1", "strict-model", "strict"})

	if _, err := rt.DomainGov.ActivatePromptVersion(ctx, strict.ID); err != nil {
		t.Fatal(err)
	}
	want("", [4]string{"Be strict.", "Strict WO-1", "strict-model", "strict"})
	want("v1.0", declared)
	want(DeclaredPromptVersion, declared)

	// Saving another version as active replaces the active one; a version without
	// a system prompt or a model keeps the declared ones.
	save(PromptVersion{VersionTag: "brief", PromptTemplate: "Brief {{workOrder}}", IsActive: true})
	want("", [4]string{declared[0], "Brief WO-1", "gpt-4o-mini", "brief"})
	versions, err := rt.DomainGov.ListPromptVersions(ctx, "mro", "triageWorkOrder")
	if err != nil {
		t.Fatal(err)
	}
	var active []string
	for _, v := range versions {
		if v.IsActive {
			active = append(active, v.VersionTag)
		}
	}
	if len(active) != 1 || active[0] != "brief" {
		t.Errorf("active versions = %v, want only brief", active)
	}

	var lerr *LogicError
	if _, err := run("nope"); !errors.As(err, &lerr) || lerr.Code != "PROMPT_VERSION_NOT_FOUND" {
		t.Errorf("an unknown version: %v, want PROMPT_VERSION_NOT_FOUND", err)
	}
}

func TestStoredPromptsCannotTakeTheDeclaredVersionTag(t *testing.T) {
	_, call := agentAPI(t, RuntimeConfig{})
	admin := someone("root", "sys_admin")
	for tag, want := range map[string]int{"v1.0": 409, DeclaredPromptVersion: 409, "v1.1": 201} {
		status, out := call(admin, "POST", "/prompts", `{"ontology":"mro","functionName":"triageWorkOrder","versionTag":"`+tag+`","promptTemplate":"x"}`)
		if status != want {
			t.Errorf("save version %s: %d %v, want %d", tag, status, out, want)
		}
	}
}

func TestTheFirstModelOfferedIsTheDefaultOne(t *testing.T) {
	planner := &DeterministicPlannerProvider{}
	for name, r := range map[string]*ProviderRouter{
		"none configured": {Planner: planner},
		"openai":          {Planner: planner, OpenAI: &OpenAIProvider{APIKey: "k"}},
		"anthropic":       {Planner: planner, Anthropic: &AnthropicProvider{APIKey: "k"}},
		"both":            {Planner: planner, Anthropic: &AnthropicProvider{APIKey: "k"}, OpenAI: &OpenAIProvider{APIKey: "k"}},
	} {
		prov, model := r.Select("", "")
		first := r.AvailableModels()[0]
		if first["provider"] != prov.Name() || first["model"] != model {
			t.Errorf("%s: the picker starts with %v/%v, a session without a choice gets %s/%s", name, first["provider"], first["model"], prov.Name(), model)
		}
	}
}

func TestThinkingIsAskedForTheWayTheModelTakesIt(t *testing.T) {
	var body map[string]any
	stop := "end_turn"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\n" +
			`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"x","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}` + "\n\n" +
			"event: message_delta\n" +
			`data: {"type":"message_delta","delta":{"stop_reason":"` + stop + `"},"usage":{"output_tokens":1}}` + "\n\n" +
			"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"))
	}))
	defer srv.Close()
	p := &AnthropicProvider{APIKey: "k", BaseURL: srv.URL, HTTPClient: srv.Client()}
	question := []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: "hi"}}}}
	afterTool := append(question[:1:1],
		Message{Role: "assistant", Content: []ContentBlock{{Type: "tool_use", ToolUseID: "c1", ToolName: "t", ToolInput: map[string]any{}}}},
		Message{Role: "user", Content: []ContentBlock{{Type: "tool_result", ToolUseID: "c1", ToolOutput: "ok"}}})

	for _, tc := range []struct {
		name, model string
		thinking    bool
		messages    []Message
		want        any // the thinking type sent
		effort      any
		maxTokens   float64
	}{
		{"default model", "", true, question, "adaptive", nil, 4096 + adaptiveThinkingTokens},
		{"default model after a tool call", "", true, afterTool, "adaptive", nil, 4096 + adaptiveThinkingTokens},
		{"default model, short answer", "", false, question, nil, "low", 4096 + adaptiveThinkingTokens},
		{"budget model", "claude-haiku-4-5", true, question, "enabled", nil, 4096},
		{"budget model after a tool call", "claude-haiku-4-5", true, afterTool, nil, nil, 4096},
	} {
		if _, err := p.Stream(context.Background(), ProviderRequest{Model: tc.model, Messages: tc.messages, MaxTokens: 4096, Thinking: tc.thinking}, nil); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		thinking, _ := body["thinking"].(map[string]any)
		output, _ := body["output_config"].(map[string]any)
		if thinking["type"] != tc.want || output["effort"] != tc.effort || body["max_tokens"] != tc.maxTokens {
			t.Errorf("%s: thinking %v, effort %v, max_tokens %v; want %v, %v, %v", tc.name, thinking["type"], output["effort"], body["max_tokens"], tc.want, tc.effort, tc.maxTokens)
		}
	}

	stop = "refusal"
	if _, err := p.Stream(context.Background(), ProviderRequest{Messages: question}, nil); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Errorf("a declined request: %v, want an error", err)
	}
}

func TestPromptComparisonsDefaultToTheDeclaredPrompt(t *testing.T) {
	_, call := agentAPI(t, RuntimeConfig{})
	root := someone("root", "sys_admin")
	if status, out := call(root, "PUT", "/evals/suites", `{"ontology":"mro","name":"triage","targetKind":"AIP_LOGIC","targetName":"triageWorkOrder","cases":[]}`); status != 200 {
		t.Fatalf("suite: %d %v", status, out)
	}
	status, saved := call(root, "POST", "/prompts", `{"ontology":"mro","functionName":"triageWorkOrder","versionTag":"v2","promptTemplate":"Check {{workOrder}}"}`)
	if status != 201 {
		t.Fatalf("prompt: %d %v", status, saved)
	}
	id := saved["id"].(string)
	for body, want := range map[string]int{
		`"promptAId":"` + id + `"`: 200,
		`"promptBId":"` + id + `"`: 200,
		`"model":""`:               400, // the declared prompt with itself
	} {
		if status, out := call(root, "POST", "/prompts/compare", `{"ontology":"mro","suiteName":"triage","providerMode":"replay",`+body+`}`); status != want {
			t.Errorf("compare %s: %d %v, want %d", body, status, out, want)
		}
	}
}
