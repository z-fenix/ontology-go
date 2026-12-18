package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

// modelServer answers like the Messages and Chat Completions APIs and keeps the temperature of every request, "-" for
// none. Models whose name contains "strict" refuse one.
func modelServer(t *testing.T) (url string, seen *[]string) {
	t.Helper()
	seen = &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model       string
			Temperature *float64
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		got := "-"
		if body.Temperature != nil {
			got = fmt.Sprint(*body.Temperature)
		}
		*seen = append(*seen, got)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Model, "broken"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown model","type":"invalid_request_error","param":"model","code":"x"}}`))
			return
		case strings.Contains(body.Model, "strict") && body.Temperature != nil:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'temperature'","type":"invalid_request_error","param":"temperature","code":"unsupported_parameter"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		reply := `{\"riskLevel\":\"LOW\",\"actionHint\":\"none\",\"confidence\":0.5}`
		if strings.HasSuffix(r.URL.Path, "/messages") {
			for _, ev := range [][2]string{
				{"message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"x","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`},
				{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
				{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + reply + `"}}`},
				{"content_block_stop", `{"type":"content_block_stop","index":0}`},
				{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`},
				{"message_stop", `{"type":"message_stop"}`},
			} {
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev[0], ev[1])
			}
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", `{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"`+reply+`"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, seen
}

func TestTemperatureReachesModelsThatTakeOne(t *testing.T) {
	url, seen := modelServer(t)
	providers := map[string]Provider{
		"anthropic": &AnthropicProvider{APIKey: "k", BaseURL: url},
		"openai":    &OpenAIProvider{APIKey: "k", BaseURL: url + "/v1"},
	}
	half := 0.5
	for _, tc := range []struct {
		provider, model string
		temperature     *float64
		thinking        bool
		sent            string
		unused          bool
	}{
		{"anthropic", "claude-haiku-4-5", &half, false, "0.5", false},
		{"anthropic", "claude-sonnet-4-6", &half, false, "0.5", false},
		{"anthropic", "claude-sonnet-4-6", nil, false, "-", false},
		{"anthropic", "claude-sonnet-4-6", &half, true, "-", true}, // thinking rules it out
		{"anthropic", "claude-sonnet-5-5", &half, false, "-", true},
		{"anthropic", "claude-opus-4-7", &half, false, "-", true},
		{"anthropic", "claude-sonnet-5-5", nil, false, "-", false},
		{"anthropic", "claude-haiku-4-5-strict", &half, false, "0.5 -", true},
		{"openai", "gpt-4o-mini", &half, false, "0.5", false},
		{"openai", "gpt-4o-mini", nil, false, "-", false},
		{"openai", "strict-reasoner", &half, false, "0.5 -", true},
	} {
		*seen = nil
		resp, err := providers[tc.provider].Stream(t.Context(), ProviderRequest{Model: tc.model, Temperature: tc.temperature, Thinking: tc.thinking,
			MaxTokens: 100, Messages: []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: "hi"}}}}}, nil)
		if err != nil {
			t.Errorf("%s: %v", tc.model, err)
			continue
		}
		if got := strings.Join(*seen, " "); got != tc.sent || resp.TemperatureUnused != tc.unused || len(resp.Blocks) != 1 {
			t.Errorf("%s (temperature set: %v, thinking: %v): sent %q, unused %v, %d blocks; want %q, %v, 1", tc.model, tc.temperature != nil, tc.thinking,
				got, resp.TemperatureUnused, len(resp.Blocks), tc.sent, tc.unused)
		}
	}
	for name, p := range providers { // another refusal is not repeated
		*seen = nil
		if _, err := p.Stream(t.Context(), ProviderRequest{Model: "claude-haiku-4-5-broken", Temperature: &half,
			Messages: []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: "hi"}}}}}, nil); err == nil || len(*seen) != 1 {
			t.Errorf("%s: err = %v after %d requests, want the refusal of the first", name, err, len(*seen))
		}
	}
}

// The temperature of a run is the one asked for, else that of the prompt version, else that of the function.
func TestLogicFunctionsUseTheirTemperature(t *testing.T) {
	url, seen := modelServer(t)
	ont := sampleLogicOntology()
	rt := NewRuntime(NewMemoryStore(), staticOntSource{ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	rt.DomainGov = NewMemoryDomainGovernanceStore()
	ctx := tenant.WithOrg(context.Background(), "default")
	v := func(f float64) *float64 { return &f }
	for _, pv := range []PromptVersion{
		{VersionTag: "warm", PromptTemplate: "Warm {{workOrder}}", Temperature: v(0.8)},
		{VersionTag: "plain", PromptTemplate: "Plain {{workOrder}}"},
	} {
		pv.Ontology, pv.FunctionName = "mro", "triageWorkOrder"
		if _, err := rt.DomainGov.UpsertPromptVersion(ctx, pv); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		declared, asked *float64
		version, model  string
		sent            string
		unused          bool
	}{
		{v(0.1), nil, "", "gpt-4o-mini", "0.1", false},
		{nil, nil, "", "gpt-4o-mini", "-", false},
		{v(0.1), nil, "warm", "gpt-4o-mini", "0.8", false},
		{v(0.1), nil, "plain", "gpt-4o-mini", "0.1", false},
		{v(0.1), v(0), "warm", "gpt-4o-mini", "0", false},
		{v(0.1), nil, "warm", "strict-reasoner", "0.8 -", true},
	} {
		*seen = nil
		ont.FunctionTypes["triageWorkOrder"].LLM.Model.Temperature = tc.declared
		res, err := rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{Ontology: "mro", FunctionName: "triageWorkOrder",
			Parameters: map[string]any{"workOrder": "WO-1"}, PromptVersion: tc.version, Model: tc.model, Temperature: tc.asked,
			LiveProviderOverride: &OpenAIProvider{APIKey: "k", BaseURL: url + "/v1"}})
		if err != nil {
			t.Errorf("%+v: %v", tc, err)
			continue
		}
		if got := strings.Join(*seen, " "); got != tc.sent || res.TemperatureUnused != tc.unused || (res.Temperature == nil) != (tc.sent == "-") {
			t.Errorf("version %q on %s: sent %q, reported %v (unused: %v), want %q (unused: %v)", tc.version, tc.model, got, res.Temperature, res.TemperatureUnused, tc.sent, tc.unused)
		}
	}
	if _, err := rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{Ontology: "mro", FunctionName: "triageWorkOrder",
		Parameters: map[string]any{"workOrder": "WO-1"}, Temperature: v(3), LiveProviderOverride: &OpenAIProvider{APIKey: "k", BaseURL: url}}); err == nil {
		t.Error("a temperature of 3 was accepted")
	}
}
