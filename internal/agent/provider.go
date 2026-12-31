package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"
	aopt "github.com/anthropics/anthropic-sdk-go/option"
	aparam "github.com/anthropics/anthropic-sdk-go/packages/param"
	"github.com/google/uuid"
	"github.com/openai/openai-go"
	oopt "github.com/openai/openai-go/option"
	oparam "github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/shared"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/spec"
)

// ModelVisionUnsupportedError is returned when multimodal image or PDF inputs target a text-only
// or vision-incapable model (mapped to HTTP 422 MODEL_VISION_UNSUPPORTED; media is never silently dropped).
type ModelVisionUnsupportedError struct {
	Provider string
	Model    string
	Reason   string
}

func (e *ModelVisionUnsupportedError) Error() string {
	if e == nil {
		return "model does not support multimodal vision inputs"
	}
	if e.Reason != "" {
		return fmt.Sprintf("model %q (%s) does not support multimodal vision inputs: %s", e.Model, e.Provider, e.Reason)
	}
	return fmt.Sprintf("model %q (%s) does not support multimodal vision inputs", e.Model, e.Provider)
}

// SupportsMultimodalVision reports whether the given provider/model natively supports image/PDF vision inputs.
// Known text-only models and the deterministic planner are rejected rather than silently dropping media.
func SupportsMultimodalVision(providerName, modelName string, hasPDF bool) (bool, string) {
	prov := strings.ToLower(strings.TrimSpace(providerName))
	model := strings.ToLower(strings.TrimSpace(modelName))
	if prov == "deterministic" || prov == "deterministic_planner" || prov == "planner" {
		return false, "built-in deterministic planner cannot process visual media blocks"
	}
	if model == "" {
		return true, ""
	}
	for _, unsupported := range []string{
		"ontology-planner",
		"deepseek-chat",
		"deepseek-reasoner",
		"deepseek-coder",
		"deepseek-r1",
		"gpt-3.5",
		"o1-mini",
		"o3-mini",
		"qwen-turbo",
		"qwen2.5-coder",
		"llama-3-8b",
		"llama-3.1-8b",
		"text-only",
		"embed",
		"rerank",
		"instruct-text",
	} {
		if strings.Contains(model, unsupported) {
			return false, fmt.Sprintf("model %q is text-only", modelName)
		}
	}
	_ = hasPDF
	return true, ""
}

func validateProviderMediaPayloads(providerName, modelName string, msgs []Message) error {
	totalBlocks := 0
	hasPDF := false
	checkItem := func(mp MediaPayload) error {
		totalBlocks++
		if totalBlocks > media.MaxMultimodalBlocksPerCall {
			return &LogicError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "MEDIA_INPUT_TOO_LARGE",
				Message: fmt.Sprintf("multimodal request contains more than %d media blocks", media.MaxMultimodalBlocksPerCall),
			}
		}
		b64 := strings.TrimSpace(mp.DataBase64)
		low := strings.ToLower(b64)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			return &LogicError{
				Status:  http.StatusBadRequest,
				Code:    "PRESIGNED_URL_FORBIDDEN",
				Message: "external URLs and S3 presigned URLs are strictly forbidden in multimodal LLM payloads",
			}
		}
		if b64 == "" {
			return &LogicError{
				Status:  http.StatusBadRequest,
				Code:    "MISSING_MEDIA_PAYLOAD",
				Message: "multimodal media block is missing inline base64 data",
			}
		}
		if mp.SizeBytes > media.MaxMultimodalFileBytes || int64(len(b64)*3/4) > media.MaxMultimodalFileBytes+16 {
			return &LogicError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "MEDIA_INPUT_TOO_LARGE",
				Message: fmt.Sprintf("media block %q exceeds 10 MiB limit", mp.Filename),
			}
		}
		mt, ok := media.NormalizeMultimodalMIME(mp.MimeType, mp.Filename, nil)
		if !ok {
			return &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "UNSUPPORTED_MULTIMODAL_MIME",
				Message: fmt.Sprintf("unsupported multimodal MIME type %q", mp.MimeType),
			}
		}
		if mt == "application/pdf" {
			hasPDF = true
		}
		return nil
	}

	for _, m := range msgs {
		turnBlocks := 0
		for _, blk := range m.Content {
			if blk.Type == "media" && blk.Media != nil {
				turnBlocks++
				if err := checkItem(*blk.Media); err != nil {
					return err
				}
			}
			for _, tm := range blk.ToolMedia {
				if strings.TrimSpace(tm.DataBase64) == "" {
					continue // Historical persisted message had bytes stripped
				}
				turnBlocks++
				if err := checkItem(tm); err != nil {
					return err
				}
			}
		}
		if turnBlocks > media.MaxMultimodalBlocksPerCall {
			return &LogicError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "MEDIA_INPUT_TOO_LARGE",
				Message: fmt.Sprintf("message contains %d media blocks, exceeding limit %d", turnBlocks, media.MaxMultimodalBlocksPerCall),
			}
		}
	}
	if totalBlocks > 0 {
		if ok, reason := SupportsMultimodalVision(providerName, modelName, hasPDF); !ok {
			return &ModelVisionUnsupportedError{
				Provider: providerName,
				Model:    modelName,
				Reason:   reason,
			}
		}
	}
	return nil
}

func encodeAnthropicMediaBlock(mp MediaPayload) anthropic.ContentBlockParamUnion {
	mt, _ := media.NormalizeMultimodalMIME(mp.MimeType, mp.Filename, nil)
	if mt == "application/pdf" {
		return anthropic.NewDocumentBlock(anthropic.Base64PDFSourceParam{Data: mp.DataBase64})
	}
	return anthropic.NewImageBlockBase64(mt, mp.DataBase64)
}

func encodeOpenAIMediaPart(mp MediaPayload) openai.ChatCompletionContentPartUnionParam {
	mt, _ := media.NormalizeMultimodalMIME(mp.MimeType, mp.Filename, nil)
	if mt == "application/pdf" {
		fn := strings.TrimSpace(mp.Filename)
		if fn == "" {
			fn = "document.pdf"
		}
		return openai.FileContentPart(openai.ChatCompletionContentPartFileFileParam{
			Filename: openai.String(fn),
			FileData: openai.String("data:application/pdf;base64," + mp.DataBase64),
		})
	}
	return openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
		URL: "data:" + mt + ";base64," + mp.DataBase64,
	})
}

// Provider abstracts LLM streaming completions across Anthropic, OpenAI-compatible,
// and the built-in Deterministic Ontology Planner.
type Provider interface {
	Name() string
	DefaultModel() string
	IsCloud() bool
	Stream(ctx context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error)
}

// ---------- 1. Official Anthropic SDK Provider (Messages API + Prompt Caching + Extended Thinking) ----------

type AnthropicProvider struct {
	APIKey         string
	BaseURL        string
	Model          string
	HTTPClient     *http.Client
	SecretResolver func(ctx context.Context, raw string) (string, error)
	EgressCheck    func(ctx context.Context, rawURL string) error
}

func (p *AnthropicProvider) Name() string { return "anthropic" }
func (p *AnthropicProvider) DefaultModel() string {
	if p.Model != "" {
		return p.Model
	}
	return "claude-sonnet-5-5"
}
func (p *AnthropicProvider) IsCloud() bool {
	return isExternalURL(p.BaseURL, true)
}

func (p *AnthropicProvider) serviceURL() string {
	if p.BaseURL != "" {
		return p.BaseURL
	}
	return "https://api.anthropic.com"
}

func (p *AnthropicProvider) Stream(ctx context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error) {
	apiKey := p.APIKey
	if p.SecretResolver != nil && (strings.HasPrefix(apiKey, "vault://") || strings.HasPrefix(apiKey, "env://")) {
		resolved, err := p.SecretResolver(ctx, apiKey)
		if err != nil {
			return nil, fmt.Errorf("resolve anthropic api key: %w", err)
		}
		apiKey = resolved
	}
	if p.EgressCheck != nil {
		if err := p.EgressCheck(ctx, p.serviceURL()); err != nil {
			return nil, fmt.Errorf("anthropic egress denied: %w", err)
		}
	}
	opts := []aopt.RequestOption{aopt.WithAPIKey(apiKey)}
	if p.BaseURL != "" {
		opts = append(opts, aopt.WithBaseURL(strings.TrimRight(p.BaseURL, "/")))
	}
	if p.HTTPClient != nil {
		opts = append(opts, aopt.WithHTTPClient(p.HTTPClient))
	}
	client := anthropic.NewClient(opts...)

	model := req.Model
	if model == "" {
		model = p.DefaultModel()
	}
	if err := validateProviderMediaPayloads(p.Name(), model, req.Messages); err != nil {
		return nil, err
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}

	var sysBlocks []anthropic.TextBlockParam
	for _, sb := range req.SystemBlocks {
		if strings.TrimSpace(sb.Text) == "" {
			continue
		}
		tb := anthropic.TextBlockParam{Text: sb.Text}
		if sb.CacheControl {
			tb.CacheControl = anthropic.NewCacheControlEphemeralParam()
		}
		sysBlocks = append(sysBlocks, tb)
	}

	var tools []anthropic.ToolUnionParam
	for i, td := range req.Tools {
		props, _ := td.InputSchema["properties"]
		var reqFields []string
		if rf, ok := td.InputSchema["required"].([]string); ok {
			reqFields = rf
		} else if rfAny, ok := td.InputSchema["required"].([]any); ok {
			for _, x := range rfAny {
				if s, ok := x.(string); ok {
					reqFields = append(reqFields, s)
				}
			}
		}
		tp := anthropic.ToolParam{
			Name:        td.Name,
			Description: anthropic.String(td.Description),
			InputSchema: anthropic.ToolInputSchemaParam{
				Properties: props,
				Required:   reqFields,
			},
		}
		// Place cache breakpoint on the final tool definition so static tool schemas are cached across turns.
		if i == len(req.Tools)-1 {
			tp.CacheControl = anthropic.NewCacheControlEphemeralParam()
		}
		tools = append(tools, anthropic.ToolUnionParam{OfTool: &tp})
	}

	var msgs []anthropic.MessageParam
	for _, m := range req.Messages {
		if m.Role == "system" {
			continue
		}
		var blocks []anthropic.ContentBlockParamUnion
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				if blk.Text != "" {
					blocks = append(blocks, anthropic.NewTextBlock(blk.Text))
				}
			case "media":
				if blk.Media != nil && strings.TrimSpace(blk.Media.DataBase64) != "" {
					blocks = append(blocks, encodeAnthropicMediaBlock(*blk.Media))
				}
			case "tool_use":
				blocks = append(blocks, anthropic.NewToolUseBlock(blk.ToolUseID, blk.ToolInput, blk.ToolName))
			case "tool_result":
				blocks = append(blocks, anthropic.NewToolResultBlock(blk.ToolUseID, blk.ToolOutput, blk.IsError))
				for _, tm := range blk.ToolMedia {
					if strings.TrimSpace(tm.DataBase64) != "" {
						blocks = append(blocks, encodeAnthropicMediaBlock(tm))
					}
				}
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if m.Role == "assistant" {
			msgs = append(msgs, anthropic.NewAssistantMessage(blocks...))
		} else {
			msgs = append(msgs, anthropic.NewUserMessage(blocks...))
		}
	}

	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: maxTokens,
		System:    sysBlocks,
		Messages:  msgs,
		Tools:     tools,
	}
	if takesThinkingBudget(model) {
		// With a budget, the API wants the thinking of a turn back together with its
		// tool results. The history sent here carries none, so a turn that continues
		// after a tool call runs without thinking.
		if req.Thinking && maxTokens >= 2048 && !endsWithToolResult(req.Messages) {
			params.Thinking = anthropic.ThinkingConfigParamOfEnabled(1024)
		}
	} else {
		// Later models decide how much to think, and it counts toward max_tokens.
		params.MaxTokens += adaptiveThinkingTokens
		if req.Thinking {
			params.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{
				Display: anthropic.ThinkingConfigAdaptiveDisplaySummarized,
			}}
		} else {
			params.OutputConfig = anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffortLow}
		}
	}

	temperatureUnused := false
	if req.Temperature != nil {
		// Thinking rules a temperature out, and later models take none at all.
		if thinks := params.Thinking.GetType() != nil; thinks || !takesTemperature(model) {
			temperatureUnused = true
		} else {
			params.Temperature = anthropic.Float(*req.Temperature)
		}
	}
	acc, err := streamAnthropic(ctx, &client, params, onDelta)
	if refusesTemperature(err) && params.Temperature.Valid() {
		temperatureUnused, params.Temperature = true, aparam.Opt[float64]{}
		acc, err = streamAnthropic(ctx, &client, params, onDelta)
	}
	if err != nil {
		return nil, fmt.Errorf("anthropic stream: %w", err)
	}
	if acc.StopReason == anthropic.StopReasonRefusal {
		return nil, fmt.Errorf("model %s declined the request (category %q)", model, acc.StopDetails.Category)
	}

	var outBlocks []ContentBlock
	for _, c := range acc.Content {
		switch blk := c.AsAny().(type) {
		case anthropic.TextBlock:
			outBlocks = append(outBlocks, ContentBlock{Type: "text", Text: blk.Text})
		case anthropic.ThinkingBlock:
			outBlocks = append(outBlocks, ContentBlock{Type: "thinking", Thinking: blk.Thinking, Signature: blk.Signature})
		case anthropic.ToolUseBlock:
			var input map[string]any
			if len(blk.Input) > 0 {
				_ = json.Unmarshal(blk.Input, &input)
			}
			if input == nil {
				input = map[string]any{}
			}
			outBlocks = append(outBlocks, ContentBlock{
				Type:      "tool_use",
				ToolUseID: blk.ID,
				ToolName:  blk.Name,
				ToolInput: input,
			})
		}
	}

	inTok := acc.Usage.InputTokens
	outTok := acc.Usage.OutputTokens
	cacheRead := acc.Usage.CacheReadInputTokens
	cacheCreate := acc.Usage.CacheCreationInputTokens
	costCNY := estimateCostCNY(model, inTok, outTok, cacheRead)
	return &ProviderResponse{
		Provider:   p.Name(),
		Model:      model,
		StopReason: string(acc.StopReason),
		Blocks:     outBlocks,
		Usage: Usage{
			InputTokens:         inTok,
			OutputTokens:        outTok,
			CacheCreationTokens: cacheCreate,
			CacheReadTokens:     cacheRead,
			CostCNY:             costCNY,
		},
		TemperatureUnused: temperatureUnused,
	}, nil
}

// streamAnthropic sends one request and returns the complete message.
func streamAnthropic(ctx context.Context, client *anthropic.Client, params anthropic.MessageNewParams, onDelta func(ProviderDelta)) (*anthropic.Message, error) {
	stream := client.Messages.NewStreaming(ctx, params)
	defer stream.Close()

	acc := anthropic.Message{}
	for stream.Next() {
		ev := stream.Current()
		_ = acc.Accumulate(ev)
		if onDelta == nil {
			continue
		}
		switch variant := ev.AsAny().(type) {
		case anthropic.ContentBlockStartEvent:
			if variant.ContentBlock.Type == "tool_use" {
				onDelta(ProviderDelta{Kind: "tool_use_start", ToolUseID: variant.ContentBlock.ID, ToolName: variant.ContentBlock.Name})
			}
		case anthropic.ContentBlockDeltaEvent:
			switch delta := variant.Delta.AsAny().(type) {
			case anthropic.TextDelta:
				onDelta(ProviderDelta{Kind: "text", Text: delta.Text})
			case anthropic.ThinkingDelta:
				onDelta(ProviderDelta{Kind: "thinking", Text: delta.Thinking})
			case anthropic.InputJSONDelta:
				onDelta(ProviderDelta{Kind: "tool_use_delta", Text: delta.PartialJSON})
			}
		}
	}
	return &acc, stream.Err()
}

// adaptiveThinkingTokens is the room left for thinking on top of the reply.
const adaptiveThinkingTokens = 8192

// takesThinkingBudget reports whether model belongs to a generation that thinks
// within a fixed token budget. Later models refuse a budget and think adaptively.
func takesThinkingBudget(model string) bool {
	m := strings.ToLower(model)
	for _, old := range []string{
		"claude-3", "claude-haiku-4",
		"claude-sonnet-4-0", "claude-sonnet-4-2", "claude-sonnet-4-5",
		"claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-2", "claude-opus-4-5",
	} {
		if strings.Contains(m, old) {
			return true
		}
	}
	return false
}

// takesTemperature reports whether model belongs to a generation that takes a temperature. Later models refuse it.
func takesTemperature(model string) bool {
	m := strings.ToLower(model)
	return takesThinkingBudget(m) || strings.Contains(m, "claude-opus-4-6") || strings.Contains(m, "claude-sonnet-4-6")
}

// refusesTemperature reports whether the provider rejected a request because of its temperature. That is how models
// behind an OpenAI-compatible interface, whose names say little, tell that they take none.
func refusesTemperature(err error) bool {
	var status int
	var body string
	var ae *anthropic.Error
	var oe *openai.Error
	switch {
	case errors.As(err, &ae):
		status, body = ae.StatusCode, ae.RawJSON()
	case errors.As(err, &oe):
		status, body = oe.StatusCode, oe.RawJSON()
	}
	return (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && strings.Contains(strings.ToLower(body), "temperature")
}

func endsWithToolResult(msgs []Message) bool {
	if len(msgs) == 0 {
		return false
	}
	for _, b := range msgs[len(msgs)-1].Content {
		if b.Type == "tool_result" {
			return true
		}
	}
	return false
}

// ---------- 2. Official OpenAI SDK Provider (OpenAI / Enterprise Intranet vLLM / DeepSeek / Qwen / Ollama) ----------

type OpenAIProvider struct {
	APIKey         string
	BaseURL        string
	Model          string
	HTTPClient     *http.Client
	SecretResolver func(ctx context.Context, raw string) (string, error)
	EgressCheck    func(ctx context.Context, rawURL string) error
}

func (p *OpenAIProvider) Name() string { return "openai" }
func (p *OpenAIProvider) DefaultModel() string {
	if p.Model != "" {
		return p.Model
	}
	return "gpt-4o-mini"
}
func (p *OpenAIProvider) IsCloud() bool {
	return isExternalURL(p.BaseURL, true)
}

func (p *OpenAIProvider) serviceURL() string {
	if p.BaseURL != "" {
		return p.BaseURL
	}
	return "https://api.openai.com"
}

func (p *OpenAIProvider) Stream(ctx context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error) {
	key := p.APIKey
	if p.SecretResolver != nil && (strings.HasPrefix(key, "vault://") || strings.HasPrefix(key, "env://")) {
		resolved, err := p.SecretResolver(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("resolve openai api key: %w", err)
		}
		key = resolved
	}
	if p.EgressCheck != nil {
		if err := p.EgressCheck(ctx, p.serviceURL()); err != nil {
			return nil, fmt.Errorf("openai egress denied: %w", err)
		}
	}
	if key == "" {
		key = "intranet-no-key"
	}
	opts := []oopt.RequestOption{oopt.WithAPIKey(key)}
	if p.BaseURL != "" {
		opts = append(opts, oopt.WithBaseURL(strings.TrimRight(p.BaseURL, "/")))
	}
	if p.HTTPClient != nil {
		opts = append(opts, oopt.WithHTTPClient(p.HTTPClient))
	}
	client := openai.NewClient(opts...)

	model := req.Model
	if model == "" {
		model = p.DefaultModel()
	}
	if err := validateProviderMediaPayloads(p.Name(), model, req.Messages); err != nil {
		return nil, err
	}

	var msgs []openai.ChatCompletionMessageParamUnion
	var sysBuf strings.Builder
	for _, sb := range req.SystemBlocks {
		if strings.TrimSpace(sb.Text) != "" {
			if sysBuf.Len() > 0 {
				sysBuf.WriteString("\n\n")
			}
			sysBuf.WriteString(sb.Text)
		}
	}
	if sysBuf.Len() > 0 {
		msgs = append(msgs, openai.SystemMessage(sysBuf.String()))
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "user", "compaction":
			var text strings.Builder
			var mediaParts []openai.ChatCompletionContentPartUnionParam
			var toolMediaParts []openai.ChatCompletionContentPartUnionParam
			for _, b := range m.Content {
				switch b.Type {
				case "text":
					if b.Text != "" {
						text.WriteString(b.Text)
					}
				case "media":
					if b.Media != nil && strings.TrimSpace(b.Media.DataBase64) != "" {
						mediaParts = append(mediaParts, encodeOpenAIMediaPart(*b.Media))
					}
				case "tool_result":
					msgs = append(msgs, openai.ToolMessage(b.ToolOutput, b.ToolUseID))
					for _, tm := range b.ToolMedia {
						if strings.TrimSpace(tm.DataBase64) != "" {
							toolMediaParts = append(toolMediaParts, encodeOpenAIMediaPart(tm))
						}
					}
				}
			}
			if len(mediaParts) > 0 {
				parts := make([]openai.ChatCompletionContentPartUnionParam, 0, 1+len(mediaParts))
				if text.Len() > 0 {
					parts = append(parts, openai.TextContentPart(text.String()))
				}
				parts = append(parts, mediaParts...)
				msgs = append(msgs, openai.UserMessage(parts))
			} else if text.Len() > 0 {
				msgs = append(msgs, openai.UserMessage(text.String()))
			}
			if len(toolMediaParts) > 0 {
				parts := make([]openai.ChatCompletionContentPartUnionParam, 0, 1+len(toolMediaParts))
				parts = append(parts, openai.TextContentPart("Governed visual media retrieved via tool call (inline data only):"))
				parts = append(parts, toolMediaParts...)
				msgs = append(msgs, openai.UserMessage(parts))
			}
		case "tool":
			var toolMediaParts []openai.ChatCompletionContentPartUnionParam
			for _, b := range m.Content {
				if b.Type == "tool_result" {
					msgs = append(msgs, openai.ToolMessage(b.ToolOutput, b.ToolUseID))
					for _, tm := range b.ToolMedia {
						if strings.TrimSpace(tm.DataBase64) != "" {
							toolMediaParts = append(toolMediaParts, encodeOpenAIMediaPart(tm))
						}
					}
				}
			}
			if len(toolMediaParts) > 0 {
				parts := make([]openai.ChatCompletionContentPartUnionParam, 0, 1+len(toolMediaParts))
				parts = append(parts, openai.TextContentPart("Governed visual media retrieved via tool call (inline data only):"))
				parts = append(parts, toolMediaParts...)
				msgs = append(msgs, openai.UserMessage(parts))
			}
		case "assistant":
			var text strings.Builder
			var tcs []openai.ChatCompletionMessageToolCallParam
			for _, b := range m.Content {
				switch b.Type {
				case "text":
					text.WriteString(b.Text)
				case "tool_use":
					rawArgs, _ := json.Marshal(b.ToolInput)
					tcs = append(tcs, openai.ChatCompletionMessageToolCallParam{
						ID: b.ToolUseID,
						Function: openai.ChatCompletionMessageToolCallFunctionParam{
							Name:      b.ToolName,
							Arguments: string(rawArgs),
						},
					})
				}
			}
			if len(tcs) > 0 {
				am := openai.ChatCompletionAssistantMessageParam{ToolCalls: tcs}
				if text.Len() > 0 {
					am.Content.OfString = openai.String(text.String())
				}
				msgs = append(msgs, openai.ChatCompletionMessageParamUnion{OfAssistant: &am})
			} else if text.Len() > 0 {
				msgs = append(msgs, openai.AssistantMessage(text.String()))
			}
		}
	}

	var tools []openai.ChatCompletionToolParam
	for _, td := range req.Tools {
		tools = append(tools, openai.ChatCompletionToolParam{
			Function: shared.FunctionDefinitionParam{
				Name:        td.Name,
				Description: openai.String(td.Description),
				Parameters:  shared.FunctionParameters(td.InputSchema),
			},
		})
	}

	params := openai.ChatCompletionNewParams{
		Model:         shared.ChatModel(model),
		Messages:      msgs,
		Tools:         tools,
		StreamOptions: openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)},
	}
	if req.MaxTokens > 0 {
		params.MaxCompletionTokens = openai.Int(req.MaxTokens)
	}

	if req.Temperature != nil {
		params.Temperature = openai.Float(*req.Temperature)
	}
	temperatureUnused := false
	acc, err := streamOpenAI(ctx, &client, params, onDelta)
	if refusesTemperature(err) && params.Temperature.Valid() {
		temperatureUnused, params.Temperature = true, oparam.Opt[float64]{}
		acc, err = streamOpenAI(ctx, &client, params, onDelta)
	}
	if err != nil {
		return nil, fmt.Errorf("openai stream: %w", err)
	}

	var blocks []ContentBlock
	stopReason := "end_turn"
	if len(acc.Choices) > 0 {
		msg := acc.Choices[0].Message
		if msg.Content != "" {
			blocks = append(blocks, ContentBlock{Type: "text", Text: msg.Content})
		}
		for _, tc := range msg.ToolCalls {
			var args map[string]any
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
			if args == nil {
				args = map[string]any{}
			}
			blocks = append(blocks, ContentBlock{
				Type:      "tool_use",
				ToolUseID: tc.ID,
				ToolName:  tc.Function.Name,
				ToolInput: args,
			})
			stopReason = "tool_use"
		}
	}
	inTok := acc.Usage.PromptTokens
	outTok := acc.Usage.CompletionTokens
	cacheRead := acc.Usage.PromptTokensDetails.CachedTokens
	return &ProviderResponse{
		Provider:   p.Name(),
		Model:      model,
		StopReason: stopReason,
		Blocks:     blocks,
		Usage: Usage{
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CacheReadTokens: cacheRead,
			CostCNY:         estimateCostCNY(model, inTok, outTok, cacheRead),
		},
		TemperatureUnused: temperatureUnused,
	}, nil
}

// streamOpenAI sends one request and returns the complete answer.
func streamOpenAI(ctx context.Context, client *openai.Client, params openai.ChatCompletionNewParams, onDelta func(ProviderDelta)) (*openai.ChatCompletionAccumulator, error) {
	stream := client.Chat.Completions.NewStreaming(ctx, params)
	defer stream.Close()

	acc := openai.ChatCompletionAccumulator{}
	for stream.Next() {
		chunk := stream.Current()
		acc.AddChunk(chunk)
		if onDelta != nil && len(chunk.Choices) > 0 {
			d := chunk.Choices[0].Delta
			if d.Content != "" {
				onDelta(ProviderDelta{Kind: "text", Text: d.Content})
			}
			for _, tc := range d.ToolCalls {
				if tc.Function.Name != "" {
					onDelta(ProviderDelta{Kind: "tool_use_start", ToolUseID: tc.ID, ToolName: tc.Function.Name})
				}
				if tc.Function.Arguments != "" {
					onDelta(ProviderDelta{Kind: "tool_use_delta", Text: tc.Function.Arguments})
				}
			}
		}
	}
	return &acc, stream.Err()
}

// ---------- 3. Built-in Deterministic Ontology Planner Provider ----------
// Drives the exact same real agentic loop, real parallel read-only tools, real CoW Scenario staging,
// real subagent delegation, and real async Approval workflow when no external API key is configured
// or when D01/T18 blocks external cloud models for L3/L4 sensitive data.

type DeterministicPlannerProvider struct{}

func (*DeterministicPlannerProvider) Name() string         { return "deterministic_planner" }
func (*DeterministicPlannerProvider) DefaultModel() string { return "ontology-planner-v1" }
func (*DeterministicPlannerProvider) IsCloud() bool        { return false }

var taskIDRE = regexp.MustCompile(`TASK-[A-Z]+-[A-Z0-9]+`)
var batchNoRE = regexp.MustCompile(`\b(P\d{3}|001)\b`)

func (p *DeterministicPlannerProvider) Stream(_ context.Context, req ProviderRequest, onDelta func(ProviderDelta)) (*ProviderResponse, error) {
	if err := validateProviderMediaPayloads(p.Name(), firstNonEmptyStr(req.Model, p.DefaultModel()), req.Messages); err != nil {
		return nil, err
	}
	userPrompt, toolResults, alreadyCalled := inspectConversation(req.Messages)
	lowPrompt := strings.ToLower(userPrompt)

	hasTool := func(name string) bool {
		for _, t := range req.Tools {
			if t.Name == name {
				return true
			}
		}
		return false
	}

	emitThinking := func(s string) {
		if onDelta != nil {
			onDelta(ProviderDelta{Kind: "thinking", Text: s})
		}
	}
	emitText := func(s string) {
		if onDelta != nil {
			onDelta(ProviderDelta{Kind: "text", Text: s})
		}
	}

	// Collect Turn 1 parallel read-only tools if we have not gathered live ontology evidence yet.
	if len(toolResults) == 0 {
		// In-session structured missing-parameter clarification when prompt requests clarification or omits required parameters.
		wantsClarification := strings.Contains(lowPrompt, "clarify") || strings.Contains(lowPrompt, "ask_clarification") ||
			strings.Contains(lowPrompt, "追问") || strings.Contains(lowPrompt, "缺参") || strings.Contains(lowPrompt, "缺失参数")
		if wantsClarification && hasTool("ask_clarification") && !alreadyCalled["ask_clarification"] {
			emitThinking("检测到关键业务参数缺失，现通过结构化追问工具 `ask_clarification` 暂停会话并请求用户补充精确参数，避免盲目猜测。\n")
			id := "call_" + uuid.NewString()[:8]
			if onDelta != nil {
				onDelta(ProviderDelta{Kind: "tool_use_start", ToolUseID: id, ToolName: "ask_clarification"})
			}
			clarifyArgs := map[string]any{
				"question": "请补充关键执行参数 / Please supply required parameters before proceeding.",
				"fields": []map[string]any{
					{
						"name":     "priority",
						"label":    "优先级 / Priority",
						"type":     "enum",
						"required": true,
						"enum":     []string{"HIGH", "NORMAL", "LOW"},
					},
					{
						"name":     "justification",
						"label":    "操作原因 / Justification",
						"type":     "string",
						"required": true,
					},
				},
			}
			return &ProviderResponse{
				Provider:   p.Name(),
				Model:      p.DefaultModel(),
				StopReason: "tool_use",
				Blocks: []ContentBlock{{
					Type:      "tool_use",
					ToolUseID: id,
					ToolName:  "ask_clarification",
					ToolInput: clarifyArgs,
				}},
				Usage: Usage{InputTokens: int64(len(userPrompt)/3 + 180), OutputTokens: 55, CostCNY: 0},
			}, nil
		}

		var calls []ContentBlock
		addCall := func(name string, args map[string]any) {
			if !hasTool(name) || alreadyCalled[name] {
				return
			}
			id := "call_" + uuid.NewString()[:8]
			if onDelta != nil {
				onDelta(ProviderDelta{Kind: "tool_use_start", ToolUseID: id, ToolName: name})
			}
			calls = append(calls, ContentBlock{Type: "tool_use", ToolUseID: id, ToolName: name, ToolInput: args})
		}

		// Subagent delegation request (explorer / auditor / scenario_planner).
		if (strings.Contains(lowPrompt, "子代理") || strings.Contains(lowPrompt, "subagent") || strings.Contains(lowPrompt, "深度审计") || strings.Contains(lowPrompt, "独立核查")) && hasTool("subagent_run") {
			role := "explorer"
			if strings.Contains(lowPrompt, "审计") || strings.Contains(lowPrompt, "合规") || strings.Contains(lowPrompt, "audit") {
				role = "auditor"
			} else if strings.Contains(lowPrompt, "推演") || strings.Contains(lowPrompt, "scenario") {
				role = "scenario_planner"
			}
			emitThinking(fmt.Sprintf("识别到多视角深度分析意图，准备派发隔离上下文的 %s 子代理进行只读核查（遵守父会话 OpenFGA 权限上限）。\n", role))
			addCall("subagent_run", map[string]any{
				"role":   role,
				"prompt": userPrompt,
			})
		}

		// Media Sets document RAG lookup when user asks about manuals, SOPs, PDFs, Excel sheets, or knowledge docs.
		wantsMediaRAG := strings.Contains(lowPrompt, "手册") || strings.Contains(lowPrompt, "文档") ||
			strings.Contains(lowPrompt, "知识库") || strings.Contains(lowPrompt, "sop") ||
			strings.Contains(lowPrompt, "pdf") || strings.Contains(lowPrompt, "excel") ||
			strings.Contains(lowPrompt, "media") || strings.Contains(lowPrompt, "rag") ||
			strings.Contains(lowPrompt, "规范") || strings.Contains(lowPrompt, "排故") ||
			strings.Contains(lowPrompt, "egt") || strings.Contains(lowPrompt, "指南")
		if wantsMediaRAG && hasTool("search_media_chunks") {
			emitThinking("检测到非结构化文档/手册检索意图，正在调用 `search_media_chunks` 通过 pgvector 混合检索 Media Sets 知识片段（严格继承当前用户租户、Restricted View、OpenFGA 与 CBAC Markings 权限）。\n")
			addCall("search_media_chunks", map[string]any{
				"query":         userPrompt,
				"mode":          "hybrid",
				"embeddingMode": "deterministic",
				"topK":          5,
			})
		}

		// Dev workspace queries (when dev tools are enabled).
		if hasTool("fs_glob") && (strings.Contains(lowPrompt, "文件") || strings.Contains(lowPrompt, "yaml") || strings.Contains(lowPrompt, "代码") || strings.Contains(lowPrompt, "grep") || strings.Contains(lowPrompt, "validate")) {
			emitThinking("检测到开发者工作区模式，正在沙箱内检索本体定义与代码文件。\n")
			if strings.Contains(lowPrompt, "yaml") || strings.Contains(lowPrompt, "本体") {
				addCall("fs_glob", map[string]any{"pattern": "*.yaml"})
			} else {
				addCall("fs_glob", map[string]any{"pattern": "*.go"})
			}
		}

		switch req.Ontology {
		case "enterprise_agent":
			taskID := req.TaskID
			if m := taskIDRE.FindString(userPrompt); m != "" {
				taskID = m
			}
			if taskID == "" {
				if strings.Contains(lowPrompt, "问卷") || strings.Contains(lowPrompt, "知识") || strings.Contains(lowPrompt, "iso") || strings.Contains(lowPrompt, "qst") {
					taskID = "TASK-QST-202612"
				} else if strings.Contains(lowPrompt, "财务") || strings.Contains(lowPrompt, "差异") || strings.Contains(lowPrompt, "核对") || strings.Contains(lowPrompt, "批号") {
					taskID = "TASK-FIN-202611"
				}
			}
			emitThinking(fmt.Sprintf("已定位企业智能体本体（%s），将并行读取授权任务上下文、明细记录与适用规范技能，不越权访问未授权任务。\n", req.Ontology))
			if taskID != "" {
				addCall("ontology_get", map[string]any{"objectType": "WorkbenchTask", "pk": taskID})
				if strings.HasPrefix(taskID, "TASK-QST") || strings.Contains(lowPrompt, "问卷") {
					addCall("skill_load", map[string]any{"name": "questionnaire-compliance"})
					addCall("ontology_search", map[string]any{
						"objectType": "QuestionItem",
						"where":      map[string]any{"eq": map[string]any{"field": "taskId", "value": taskID}},
						"pageSize":   50,
					})
				} else {
					addCall("skill_load", map[string]any{"name": "finance-reconciliation"})
					addCall("ontology_search", map[string]any{
						"objectType": "ReconciliationItem",
						"where":      map[string]any{"eq": map[string]any{"field": "taskId", "value": taskID}},
						"pageSize":   50,
					})
				}
				addCall("fn_explainTaskContext", map[string]any{"task": taskID, "prompt": userPrompt})
			} else {
				addCall("ontology_search", map[string]any{"objectType": "WorkbenchTask", "pageSize": 20})
				addCall("fn_computePlatformMetrics", map[string]any{"department": "ALL"})
			}

		case "supply_chain":
			emitThinking("已进入全球供应链控制塔本体（supply_chain），正在并行查询高危中断告警、库存分布并调用实时风险评估函数。\n")
			addCall("skill_load", map[string]any{"name": "disruption-response"})
			addCall("ontology_search", map[string]any{"objectType": "SupplyAlert", "pageSize": 20})
			addCall("ontology_search", map[string]any{"objectType": "InventoryPosition", "pageSize": 20})
			addCall("fn_simulateNetworkResilience", map[string]any{"region": "ALL"})

		default:
			emitThinking(fmt.Sprintf("正在查询本体 %s 的 Schema 概览与核心业务对象。\n", req.Ontology))
			addCall("ontology_describe", map[string]any{})
			if req.Ontology == "mro" {
				addCall("ontology_search", map[string]any{"objectType": "Aircraft", "pageSize": 20})
				addCall("ontology_search", map[string]any{"objectType": "WorkOrder", "pageSize": 20})
			}
		}

		if len(calls) > 0 {
			return &ProviderResponse{
				Provider:   p.Name(),
				Model:      p.DefaultModel(),
				StopReason: "tool_use",
				Blocks:     calls,
				Usage:      Usage{InputTokens: int64(len(userPrompt)/3 + 320), OutputTokens: int64(len(calls) * 45), CostCNY: 0},
			}, nil
		}
	}

	// Turn 2: If user explicitly requested a governed write/staging action and we haven't triggered it yet,
	// invoke the real Action tool so the runtime's CoW Scenario & Approval gate executes end-to-end!
	wantsMutation := strings.Contains(lowPrompt, "调拨") || strings.Contains(lowPrompt, "reallocate") ||
		strings.Contains(lowPrompt, "分派协作") || strings.Contains(lowPrompt, "assign") ||
		strings.Contains(lowPrompt, "暂存") || strings.Contains(lowPrompt, "推演") ||
		strings.Contains(lowPrompt, "重核") || strings.Contains(lowPrompt, "recheck") ||
		strings.Contains(lowPrompt, "复制配置") || strings.Contains(lowPrompt, "创建任务") || strings.Contains(lowPrompt, "提交审批")

	if wantsMutation && req.PermissionMode != ModePlan {
		var actCall *ContentBlock
		switch req.Ontology {
		case "supply_chain":
			if hasTool("action_reallocateWarehouseStock") && !alreadyCalled["action_reallocateWarehouseStock"] {
				emitThinking("已获取实时告警与新加坡备选仓可用库存，现调用受控 Action `reallocateWarehouseStock`（将自动进入 CoW Scenario 沙箱推演并等待人工审批合并）。\n")
				id := "call_" + uuid.NewString()[:8]
				actCall = &ContentBlock{
					Type: "tool_use", ToolUseID: id, ToolName: "action_reallocateWarehouseStock",
					ToolInput: map[string]any{
						"sourcePosition": "INV-SG-MCU",
						"order":          "ORD-8801",
						"quantity":       int64(1800),
						"carrierName":    "DHL Global Air Express",
						"note":           "Agent 沙箱推演：绕开台风航线从新加坡备选仓空运调拨补货",
					},
				}
			}
		case "enterprise_agent":
			if (strings.Contains(lowPrompt, "协作") || strings.Contains(lowPrompt, "分派") || strings.Contains(lowPrompt, "assign")) &&
				hasTool("action_assignQuestionCollaboration") && !alreadyCalled["action_assignQuestionCollaboration"] {
				emitThinking("依据 questionnaire-compliance 技能规范，缺译文或冲突题目禁止猜测，现发起单题跨部门协作动作 `assignQuestionCollaboration`（受权限与审批门禁控制）。\n")
				id := "call_" + uuid.NewString()[:8]
				actCall = &ContentBlock{
					Type: "tool_use", ToolUseID: id, ToolName: "action_assignQuestionCollaboration",
					ToolInput: map[string]any{
						"item":          "QIT-003",
						"assigneeId":    "collab_wang",
						"assigneeDept":  "质量管理部",
						"sharedPreview": "【单题协作】请补充最新有效的临床批次放行周期对外标准表述（原条目 KE-003 已过期）。",
					},
				}
			} else if (strings.Contains(lowPrompt, "重核") || strings.Contains(lowPrompt, "容差") || strings.Contains(lowPrompt, "recheck") || strings.Contains(lowPrompt, "推演")) &&
				hasTool("action_impactRecheckTask") && !alreadyCalled["action_impactRecheckTask"] {
				taskID := req.TaskID
				if taskID == "" {
					taskID = "TASK-FIN-202611"
				}
				emitThinking("调用受控且向 Agent 开放的 Action `impactRecheckTask`（切换 RULE-FIN-TOL2-V2 容差规则），先在 CoW Scenario 沙箱中计算受影响项并生成跨角色审批单。\n")
				id := "call_" + uuid.NewString()[:8]
				actCall = &ContentBlock{
					Type: "tool_use", ToolUseID: id, ToolName: "action_impactRecheckTask",
					ToolInput: map[string]any{
						"task":           taskID,
						"triggerKind":    "RULE_CHANGED",
						"newRuleId":      "RULE-FIN-TOL2-V2",
						"forceExpandAll": false,
					},
				}
			} else if strings.Contains(lowPrompt, "复制配置") &&
				hasTool("action_copyWorkbenchTask") && !alreadyCalled["action_copyWorkbenchTask"] {
				taskID := req.TaskID
				if taskID == "" {
					taskID = "TASK-FIN-202611"
				}
				emitThinking("调用受控 Action `copyWorkbenchTask` 仅复制任务配置（严格剥离原件与签名），进入 CoW 沙箱等待审批。\n")
				id := "call_" + uuid.NewString()[:8]
				actCall = &ContentBlock{
					Type: "tool_use", ToolUseID: id, ToolName: "action_copyWorkbenchTask",
					ToolInput: map[string]any{
						"sourceTask": taskID,
						"newTitle":   "2026年12月 车间核对（Agent 配置复制草稿）",
						"newPeriod":  "2026-12",
					},
				}
			}
		case "mro":
			if hasTool("action_assignWorkOrderLocal") && !alreadyCalled["action_assignWorkOrderLocal"] {
				emitThinking("准备在 CoW Scenario 沙箱中调用受控 Action `assignWorkOrderLocal` 派发工单并生成 Diff 审批单。\n")
				id := "call_" + uuid.NewString()[:8]
				actCall = &ContentBlock{
					Type: "tool_use", ToolUseID: id, ToolName: "action_assignWorkOrderLocal",
					ToolInput: map[string]any{"workOrder": "WO-1001", "assignee": "bob"},
				}
			}
		}
		if actCall != nil {
			if onDelta != nil {
				onDelta(ProviderDelta{Kind: "tool_use_start", ToolUseID: actCall.ToolUseID, ToolName: actCall.ToolName})
			}
			return &ProviderResponse{
				Provider:   p.Name(),
				Model:      p.DefaultModel(),
				StopReason: "tool_use",
				Blocks:     []ContentBlock{*actCall},
				Usage:      Usage{InputTokens: 480, OutputTokens: 65, CostCNY: 0},
			}, nil
		}
	}

	// Final synthesis turn: summarize live tool results with citations & governance notes.
	emitThinking("已汇集全部授权工具返回结果，正在生成带依据来源与风险边界的结构化结论。\n")
	answer := synthesizeDeterministicAnswer(req, userPrompt, toolResults)
	// Stream answer in small natural chunks so SSE clients experience real incremental streaming.
	runes := []rune(answer)
	const chunkSize = 48
	for i := 0; i < len(runes); i += chunkSize {
		end := min(len(runes), i+chunkSize)
		emitText(string(runes[i:end]))
	}
	return &ProviderResponse{
		Provider:   p.Name(),
		Model:      p.DefaultModel(),
		StopReason: "end_turn",
		Blocks:     []ContentBlock{{Type: "text", Text: answer}},
		Usage:      Usage{InputTokens: int64(len(userPrompt)/2 + 420), OutputTokens: int64(len(runes) / 2), CostCNY: 0},
	}, nil
}

func inspectConversation(msgs []Message) (lastUser string, results []ContentBlock, called map[string]bool) {
	called = map[string]bool{}
	lastUserIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			for _, b := range msgs[i].Content {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					lastUser = b.Text
					lastUserIdx = i
					break
				}
			}
			if lastUserIdx >= 0 {
				break
			}
		}
	}
	if lastUserIdx < 0 {
		return "", nil, called
	}
	for i := lastUserIdx + 1; i < len(msgs); i++ {
		for _, b := range msgs[i].Content {
			if b.Type == "tool_use" {
				called[b.ToolName] = true
			}
			if b.Type == "tool_result" {
				results = append(results, b)
			}
		}
	}
	return lastUser, results, called
}

func synthesizeDeterministicAnswer(req ProviderRequest, userPrompt string, results []ContentBlock) string {
	var b strings.Builder
	if req.DegradedReason != "" {
		fmt.Fprintf(&b, "> **治理/降级提示**：%s\n\n", req.DegradedReason)
	}
	fmt.Fprintf(&b, "### 基于本体 `%s` 的实时分析结论\n\n", req.Ontology)
	if req.TaskID != "" {
		fmt.Fprintf(&b, "- **锚定任务**：`%s`（权限模式：`%s`）\n", req.TaskID, req.PermissionMode)
	}
	if req.ActiveScenario != "" {
		fmt.Fprintf(&b, "- **CoW Scenario 沙箱**：`%s`（所有写操作均已先在沙箱推演隔离，未污染生产基线）\n", req.ActiveScenario)
	}
	b.WriteString("\n")

	for _, res := range results {
		raw := strings.TrimSpace(res.ToolOutput)
		if raw == "" {
			continue
		}
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil && parsed != nil {
			// Pretty domain-specific rendering for common payloads.
			if out, ok := parsed["output"].(map[string]any); ok {
				if sum, ok := out["summary"].(string); ok && sum != "" {
					fmt.Fprintf(&b, "**确定性规则解释（R07）**：%s\n\n", sum)
					if note, _ := out["suggestedNote"].(string); note != "" {
						fmt.Fprintf(&b, "- **建议处置口径**：%s\n", note)
					}
					if deg, _ := out["degradedNotice"].(string); deg != "" {
						fmt.Fprintf(&b, "- **合规策略提示**：%s\n", deg)
					}
					b.WriteString("\n")
					continue
				}
				if fill, ok := out["networkFillRatePct"]; ok {
					fmt.Fprintf(&b, "**供应链网络韧性基线**：区域=`%v`，履约率=`%v%%`，高危中断告警=`%v`，风险敞口=`$%v`\n\n",
						out["region"], fill, out["criticalAlerts"], out["totalRevenueAtRiskUsd"])
					continue
				}
				if total, ok := out["totalTasks"]; ok {
					fmt.Fprintf(&b, "**平台运营与成本指标（A01/A13）**：总任务 `%v`（已完成 `%v`，待审核 `%v`），财务一致 `%v` / 异常 `%v` / 无法核对 `%v`，累计成本 `¥%v`（重试 `%v` 次）\n\n",
						total, out["completedTasks"], out["pendingReviewTasks"],
						out["reconMatchedCount"], out["reconExceptionCount"], out["reconUnableCount"],
						out["totalCostCny"], out["totalRetryRuns"])
					continue
				}
			}
			if data, ok := parsed["data"].([]any); ok {
				fmt.Fprintf(&b, "**查询命中对象（%d 条，严格经 OpenFGA 实时过滤）**：\n", len(data))
				limit := min(len(data), 8)
				for i := 0; i < limit; i++ {
					row, _ := data[i].(map[string]any)
					pk, _ := row["pk"].(string)
					typ, _ := row["type"].(string)
					props, _ := row["properties"].(map[string]any)
					fmt.Fprintf(&b, "- `%s/%s`: %s\n", typ, pk, summarizeProps(props))
				}
				if len(data) > limit {
					fmt.Fprintf(&b, "- *…其余 %d 条已折叠（可按条件精确检索）*\n", len(data)-limit)
				}
				b.WriteString("\n")
				continue
			}
			if hits, ok := parsed["hits"].([]any); ok && res.ToolName == "search_media_chunks" {
				fmt.Fprintf(&b, "#### 文档知识库 RAG 溯源引用（命中 `%d` 条片段）\n", len(hits))
				if len(hits) == 0 {
					b.WriteString("- *当前本体 Media Sets 中暂无匹配片段（可在“文档知识库”页面上传 PDF/Excel/Markdown 后重试）。*\n\n")
				} else {
					for _, rawHit := range hits {
						hm, _ := rawHit.(map[string]any)
						citation, _ := hm["citation"].(string)
						content, _ := hm["content"].(string)
						score, _ := hm["score"].(float64)
						if len([]rune(content)) > 220 {
							content = string([]rune(content)[:220]) + "…"
						}
						binding := ""
						if ot, _ := hm["objectType"].(string); ot != "" {
							pk, _ := hm["objectPk"].(string)
							binding = fmt.Sprintf(" · 绑定 `%s/%s`", ot, pk)
						}
						fmt.Fprintf(&b, "- **%s** (相关度 `%.2f`%s)：%s\n", citation, score, binding, strings.ReplaceAll(content, "\n", " "))
					}
					b.WriteString("\n")
				}
				continue
			}
			if status, ok := parsed["approvalStatus"].(string); ok {
				fmt.Fprintf(&b, "**审批执行结果**：状态=`%s`，审批单=`%v`，详情：%v\n\n", status, parsed["approvalId"], parsed["message"])
				continue
			}
			if role, ok := parsed["subagentRole"].(string); ok {
				fmt.Fprintf(&b, "**子代理 `%s` 独立核查回报（Session `%v`）**：\n%v\n\n", role, parsed["childSessionId"], parsed["answer"])
				continue
			}
			if answers, ok := parsed["answers"].(map[string]any); ok && parsed["clarificationId"] != nil {
				fmt.Fprintf(&b, "**已接收结构化补充参数（`%v`）**：\n", parsed["clarificationId"])
				for k, v := range answers {
					fmt.Fprintf(&b, "- `%s`: `%v`\n", k, v)
				}
				b.WriteString("\n已依据上述补充参数完成推理与校验。\n\n")
				continue
			}
		}
		if len(raw) > 500 {
			raw = raw[:500] + "\n... (truncated)"
		}
		if res.IsError {
			fmt.Fprintf(&b, "- **工具告警（%s）**：`%s`\n", res.ToolName, raw)
		} else if res.ToolName != "skill_load" && res.ToolName != "ontology_describe" {
			fmt.Fprintf(&b, "- **工具 `%s` 输出**：\n```json\n%s\n```\n\n", res.ToolName, raw)
		}
	}

	if req.PermissionMode == ModePlan {
		b.WriteString("> **Plan 模式说明**：当前处于只读规划模式，未执行任何写操作；如需在 CoW Scenario 沙箱中推演并提交审批，请切换至 `default` 模式。\n")
	} else if !strings.Contains(b.String(), "审批") {
		b.WriteString("---\n如需我基于上述授权数据执行受控写操作（如 CoW Scenario 沙箱推演调拨、单题分派协作或批量确认标准一致项），请直接说明，我会自动创建审批单并在您或授权审核人批准后落地。\n")
	}
	_ = userPrompt
	return b.String()
}

func summarizeProps(props map[string]any) string {
	if len(props) == 0 {
		return "{}"
	}
	keys := []string{"title", "batchNo", "questionNo", "conclusion", "matchStatus", "reviewStatus", "status", "severity", "diffQty", "workshop", "tailNumber", "warehouseId", "onHandQty", "allocatedQty"}
	var parts []string
	for _, k := range keys {
		if v, ok := props[k]; ok && v != nil && fmt.Sprint(v) != "" {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
		if len(parts) >= 5 {
			break
		}
	}
	if len(parts) == 0 {
		for k, v := range props {
			if v != nil && fmt.Sprint(v) != "" {
				parts = append(parts, fmt.Sprintf("%s=%v", k, v))
			}
			if len(parts) >= 4 {
				break
			}
		}
	}
	return strings.Join(parts, ", ")
}

// ---------- Provider Router ----------

type ProviderRouter struct {
	Anthropic      *AnthropicProvider
	OpenAI         *OpenAIProvider
	ExtraProviders map[string]Provider
	Planner        *DeterministicPlannerProvider
	FallbackChain  []spec.AgentModelFallback
	Breaker        *ModelCircuitBreaker
	Default        string

	breakerMu sync.Mutex
}

func (r *ProviderRouter) ensureBreaker() *ModelCircuitBreaker {
	r.breakerMu.Lock()
	defer r.breakerMu.Unlock()
	if r.Breaker == nil {
		r.Breaker = NewModelCircuitBreaker(defaultBreakerThreshold, defaultBreakerCooldown)
	}
	return r.Breaker
}

func NewProviderRouterFromEnv() *ProviderRouter {
	r := &ProviderRouter{
		Planner:       &DeterministicPlannerProvider{},
		FallbackChain: ParseFallbackChain(os.Getenv("ONTO_LLM_FALLBACK_CHAIN")),
		Breaker:       NewModelCircuitBreaker(defaultBreakerThreshold, defaultBreakerCooldown),
		Default:       strings.TrimSpace(os.Getenv("ONTO_AGENT_DEFAULT_MODEL")),
	}
	if k := strings.TrimSpace(os.Getenv("ONTO_ANTHROPIC_API_KEY")); k != "" {
		r.Anthropic = &AnthropicProvider{
			APIKey:  k,
			BaseURL: strings.TrimSpace(os.Getenv("ONTO_ANTHROPIC_BASE_URL")),
			Model:   strings.TrimSpace(os.Getenv("ONTO_ANTHROPIC_MODEL")),
		}
	} else if k := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")); k != "" {
		r.Anthropic = &AnthropicProvider{
			APIKey:  k,
			BaseURL: strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")),
			Model:   strings.TrimSpace(os.Getenv("ONTO_ANTHROPIC_MODEL")),
		}
	}
	if k := strings.TrimSpace(os.Getenv("ONTO_OPENAI_API_KEY")); k != "" || strings.TrimSpace(os.Getenv("ONTO_OPENAI_BASE_URL")) != "" {
		r.OpenAI = &OpenAIProvider{
			APIKey:  k,
			BaseURL: strings.TrimSpace(os.Getenv("ONTO_OPENAI_BASE_URL")),
			Model:   strings.TrimSpace(os.Getenv("ONTO_OPENAI_MODEL")),
		}
	} else if k := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); k != "" {
		r.OpenAI = &OpenAIProvider{
			APIKey:  k,
			BaseURL: strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
			Model:   strings.TrimSpace(os.Getenv("ONTO_OPENAI_MODEL")),
		}
	}
	return r
}

// ServiceURLs returns the addresses of the configured model services.
func (r *ProviderRouter) ServiceURLs() []string {
	var out []string
	if r.Anthropic != nil {
		out = append(out, r.Anthropic.serviceURL())
	}
	if r.OpenAI != nil {
		out = append(out, r.OpenAI.serviceURL())
	}
	return out
}

// Select resolves the appropriate provider & model, automatically enforcing D01/T18 cloud-egress policies.
func (r *ProviderRouter) Select(requestedProvider, requestedModel string) (Provider, string) {
	reqP := strings.ToLower(strings.TrimSpace(requestedProvider))
	reqM := strings.TrimSpace(requestedModel)
	if reqP == "deterministic_planner" || reqP == "planner" {
		return r.Planner, r.Planner.DefaultModel()
	}
	if reqP != "" && r.ExtraProviders != nil {
		if extra, ok := r.ExtraProviders[reqP]; ok && extra != nil {
			m := reqM
			if m == "" {
				m = extra.DefaultModel()
			}
			return extra, m
		}
	}
	if (reqP == "anthropic" || strings.HasPrefix(strings.ToLower(reqM), "claude")) && r.Anthropic != nil {
		m := reqM
		if m == "" {
			m = r.Anthropic.DefaultModel()
		}
		return r.Anthropic, m
	}
	if (reqP == "openai" || reqP == "intranet") && r.OpenAI != nil {
		m := reqM
		if m == "" {
			m = r.OpenAI.DefaultModel()
		}
		return r.OpenAI, m
	}
	if r.Anthropic != nil {
		m := reqM
		if m == "" {
			m = r.Anthropic.DefaultModel()
		}
		return r.Anthropic, m
	}
	if r.OpenAI != nil {
		m := reqM
		if m == "" {
			m = r.OpenAI.DefaultModel()
		}
		return r.OpenAI, m
	}
	return r.Planner, r.Planner.DefaultModel()
}

// AvailableModels returns the configured provider/model choices for the CLI and web
// pickers. The first one is what a session gets when it asks for none.
func (r *ProviderRouter) AvailableModels() []map[string]any {
	var out []map[string]any
	if r.Anthropic != nil {
		out = append(out, map[string]any{"provider": "anthropic", "model": r.Anthropic.DefaultModel(), "isCloud": r.Anthropic.IsCloud(), "available": true, "label": "Anthropic " + r.Anthropic.DefaultModel()})
	}
	if r.OpenAI != nil {
		out = append(out, map[string]any{"provider": "openai", "model": r.OpenAI.DefaultModel(), "isCloud": r.OpenAI.IsCloud(), "available": true, "label": "OpenAI-Compatible " + r.OpenAI.DefaultModel()})
	}
	return append(out, map[string]any{"provider": "deterministic_planner", "model": r.Planner.DefaultModel(), "isCloud": false, "available": true, "label": "Scripted planner (no language model, no egress)"})
}

func isExternalURL(raw string, defaultCloud bool) bool {
	if strings.TrimSpace(raw) == "" {
		return defaultCloud
	}
	u, err := url.Parse(raw)
	if err != nil {
		return defaultCloud
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasPrefix(host, "10.") || strings.HasPrefix(host, "192.168.") {
		return false
	}
	return true
}

func estimateCostCNY(model string, inTok, outTok, cacheReadTok int64) float64 {
	// Approximate blended CNY per 1M tokens (cached reads billed at 10% rate).
	inRate, outRate := 21.0, 105.0
	low := strings.ToLower(model)
	if strings.Contains(low, "mini") || strings.Contains(low, "haiku") || strings.Contains(low, "flash") {
		inRate, outRate = 1.5, 6.0
	}
	uncached := max(int64(0), inTok-cacheReadTok)
	cost := (float64(uncached)*inRate + float64(cacheReadTok)*inRate*0.1 + float64(outTok)*outRate) / 1_000_000.0
	return float64(int64(cost*10000+0.5)) / 10000.0
}
