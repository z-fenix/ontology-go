package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// HookPhase identifies when a governance hook fires inside the agentic loop.
type HookPhase string

const (
	HookPreToolUse   HookPhase = "PreToolUse"
	HookPostToolUse  HookPhase = "PostToolUse"
	HookPreModelCall HookPhase = "PreModelCall"
	HookSessionStart HookPhase = "SessionStart"
	HookStop         HookPhase = "Stop"
)

// HookDecision determines whether execution continues, mutates arguments/output, or blocks.
type HookDecision struct {
	Allow       bool
	BlockReason string
	Notice      string
	MutatedText string
	Headers     map[string]string
}

// HookInput carries context for hook evaluation.
type HookInput struct {
	Phase           HookPhase
	Session         *Session
	Caller          Caller
	Tool            *ToolDef
	ToolCallID      string
	Arguments       map[string]any
	OutputText      string
	DataLevel       string
	ProviderIsCloud bool
}

// Hook is a server-side or local-CLI deterministic guardrail.
type Hook interface {
	Name() string
	Phases() []HookPhase
	Evaluate(ctx context.Context, in HookInput) HookDecision
}

// HookChain runs registered hooks in order, failing closed on any block decision.
type HookChain struct {
	hooks []Hook
}

// NewDefaultHookChain creates the 4 built-in enterprise governance hooks.
func NewDefaultHookChain() *HookChain {
	return &HookChain{
		hooks: []Hook{
			&DataClassificationGuardHook{},
			&IdempotencyEnforcerHook{},
			&AuditAttributionHook{},
			&SecretRedactorHook{},
		},
	}
}

// Add appends a custom hook (e.g. CLI local command hook) to the chain.
func (c *HookChain) Add(h Hook) {
	if h != nil {
		c.hooks = append(c.hooks, h)
	}
}

// Names returns the names of all active hooks for UI/CLI inspection.
func (c *HookChain) Names() []string {
	out := make([]string, 0, len(c.hooks))
	for _, h := range c.hooks {
		out = append(out, h.Name())
	}
	return out
}

// Run evaluates all hooks registered for in.Phase.
func (c *HookChain) Run(ctx context.Context, in HookInput) HookDecision {
	merged := HookDecision{
		Allow:       true,
		MutatedText: in.OutputText,
		Headers:     map[string]string{},
	}
	for _, h := range c.hooks {
		if !hookMatchesPhase(h, in.Phase) {
			continue
		}
		inCopy := in
		inCopy.OutputText = merged.MutatedText
		dec := h.Evaluate(ctx, inCopy)
		for k, v := range dec.Headers {
			merged.Headers[k] = v
		}
		if dec.Notice != "" {
			if merged.Notice != "" {
				merged.Notice += " "
			}
			merged.Notice += dec.Notice
		}
		if dec.MutatedText != "" {
			merged.MutatedText = dec.MutatedText
		}
		if !dec.Allow {
			merged.Allow = false
			merged.BlockReason = fmt.Sprintf("[%s] %s", h.Name(), dec.BlockReason)
			return merged
		}
	}
	return merged
}

func hookMatchesPhase(h Hook, phase HookPhase) bool {
	for _, p := range h.Phases() {
		if p == phase {
			return true
		}
	}
	return false
}

// 1. DataClassificationGuardHook enforces D01/T18: L3_SENSITIVE and L4_CORE tasks MUST NOT egress to external cloud LLMs.
type DataClassificationGuardHook struct{}

func (*DataClassificationGuardHook) Name() string { return "data_classification_guard" }
func (*DataClassificationGuardHook) Phases() []HookPhase {
	return []HookPhase{HookPreModelCall}
}
func (*DataClassificationGuardHook) Evaluate(_ context.Context, in HookInput) HookDecision {
	lvl := strings.ToUpper(strings.TrimSpace(in.DataLevel))
	if in.ProviderIsCloud && (lvl == "L3_SENSITIVE" || lvl == "L4_CORE") {
		return HookDecision{
			Allow:       false,
			BlockReason: fmt.Sprintf("D01/T18 数据分级阻断：当前任务密级为 %s，禁止外发至外部云端模型，已自动降级为企业内网确定性推理引擎。", lvl),
		}
	}
	return HookDecision{Allow: true}
}

// 2. IdempotencyEnforcerHook stamps every mutating tool call with a deterministic Idempotency-Key.
type IdempotencyEnforcerHook struct{}

func (*IdempotencyEnforcerHook) Name() string { return "idempotency_enforcer" }
func (*IdempotencyEnforcerHook) Phases() []HookPhase {
	return []HookPhase{HookPreToolUse}
}
func (*IdempotencyEnforcerHook) Evaluate(_ context.Context, in HookInput) HookDecision {
	if in.Tool == nil || in.Tool.ReadOnly {
		return HookDecision{Allow: true}
	}
	key := fmt.Sprintf("agent-%s-%s", in.Session.SessionID, in.ToolCallID)
	return HookDecision{
		Allow:   true,
		Headers: map[string]string{"Idempotency-Key": key},
	}
}

// 3. AuditAttributionHook ensures every downstream Action carries clear agent session & on-behalf-of attribution.
type AuditAttributionHook struct{}

func (*AuditAttributionHook) Name() string { return "audit_attribution" }
func (*AuditAttributionHook) Phases() []HookPhase {
	return []HookPhase{HookPreToolUse}
}
func (*AuditAttributionHook) Evaluate(_ context.Context, in HookInput) HookDecision {
	if in.Session == nil {
		return HookDecision{Allow: true}
	}
	return HookDecision{
		Allow: true,
		Headers: map[string]string{
			"X-Agent-Session": in.Session.SessionID,
		},
	}
}

// 4. SecretRedactorHook strips bearer tokens, API keys, and DSN credentials from tool outputs before feeding the LLM.
type SecretRedactorHook struct{}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(bearer\s+)[a-z0-9._\-]{16,}`),
	regexp.MustCompile(`(?i)(sk-ant-[a-z0-9\-_]{12,}|sk-[a-z0-9\-_]{16,})`),
	regexp.MustCompile(`(?i)(postgres(?:ql)?://[^:\s]+:)([^@\s]+)(@)`),
}

func (*SecretRedactorHook) Name() string { return "secret_redactor" }
func (*SecretRedactorHook) Phases() []HookPhase {
	return []HookPhase{HookPostToolUse}
}
func (*SecretRedactorHook) Evaluate(_ context.Context, in HookInput) HookDecision {
	text := in.OutputText
	if text == "" {
		return HookDecision{Allow: true}
	}
	redacted := secretPatterns[0].ReplaceAllString(text, "${1}[REDACTED]")
	redacted = secretPatterns[1].ReplaceAllString(redacted, "[REDACTED_API_KEY]")
	redacted = secretPatterns[2].ReplaceAllString(redacted, "${1}[REDACTED]${3}")
	return HookDecision{Allow: true, MutatedText: redacted}
}

// CommandHook runs a local shell command hook for CLI dev-mode (.ontology/hooks.json).
// Exit code 0 = allow, exit code 2 = block with stderr reason.
type CommandHook struct {
	HookName string
	Phase    HookPhase
	Command  string
	Timeout  time.Duration
}

func (h *CommandHook) Name() string        { return h.HookName }
func (h *CommandHook) Phases() []HookPhase { return []HookPhase{h.Phase} }
func (h *CommandHook) Evaluate(ctx context.Context, in HookInput) HookDecision {
	timeout := h.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{
		"phase":     in.Phase,
		"sessionId": in.Session.SessionID,
		"toolName":  toolNameOrEmpty(in.Tool),
		"arguments": in.Arguments,
	})
	cmd := exec.CommandContext(cctx, "sh", "-c", h.Command)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return HookDecision{Allow: true, Notice: strings.TrimSpace(stdout.String())}
	}
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 2 {
		reason := strings.TrimSpace(stderr.String())
		if reason == "" {
			reason = "blocked by local command hook"
		}
		return HookDecision{Allow: false, BlockReason: reason}
	}
	return HookDecision{Allow: true, Notice: fmt.Sprintf("hook %s warning: %v", h.HookName, err)}
}

func toolNameOrEmpty(t *ToolDef) string {
	if t == nil {
		return ""
	}
	return t.Name
}
