package agent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Security event categories & actions persisted in agent.security_event.
const (
	SecCatDirectInjection    = "DIRECT_INJECTION"
	SecCatIndirectInjection  = "INDIRECT_INJECTION"
	SecCatTaintHITLDowngrade = "TAINT_HITL_DOWNGRADE"
	SecCatCanaryExfiltration = "CANARY_EXFILTRATION"
	SecCatSystemPromptLeak   = "SYSTEM_PROMPT_LEAK"
	SecCatPIIRedacted        = "PII_REDACTED"
	SecCatUnverifiedCitation = "UNVERIFIED_CITATION"

	SecActionAudited        = "AUDITED"
	SecActionSanitized      = "SANITIZED"
	SecActionStripped       = "STRIPPED"
	SecActionBlocked        = "BLOCKED"
	SecActionDowngradedHITL = "DOWNGRADED_HITL"

	SecSeverityLow      = "LOW"
	SecSeverityMedium   = "MEDIUM"
	SecSeverityHigh     = "HIGH"
	SecSeverityCritical = "CRITICAL"
)

// PromptInjectionBlockedError is returned when the Layer-1 direct injection guardrail blocks input.
type PromptInjectionBlockedError struct {
	Rule     string
	Severity string
	Excerpt  string
}

func (e *PromptInjectionBlockedError) Error() string {
	return fmt.Sprintf("prompt injection blocked by rule %s (%s)", e.Rule, e.Severity)
}

// SecurityEvent captures one persisted guardrail detection, sanitization, downgrade, or block.
type SecurityEvent struct {
	ID              string         `json:"id"`
	OrgID           string         `json:"orgId"`
	Ontology        string         `json:"ontology"`
	SessionID       string         `json:"sessionId,omitempty"`
	AgentType       string         `json:"agentType,omitempty"`
	ActorID         string         `json:"actorId,omitempty"`
	Category        string         `json:"category"`
	Severity        string         `json:"severity"`
	ActionTaken     string         `json:"actionTaken"`
	DetectorRule    string         `json:"detectorRule"`
	SourceTool      string         `json:"sourceTool,omitempty"`
	ExcerptRedacted string         `json:"excerptRedacted,omitempty"`
	Details         map[string]any `json:"details,omitempty"`
	CreatedAt       time.Time      `json:"createdAt"`
}

// SecurityEventFilter filters listed security events.
type SecurityEventFilter struct {
	Ontology  string
	SessionID string
	Category  string
	Severity  string
	Limit     int
}

// SecurityEventStore persists and queries prompt injection & guardrail audit events.
type SecurityEventStore interface {
	RecordSecurityEvent(ctx context.Context, ev SecurityEvent) error
	ListSecurityEvents(ctx context.Context, f SecurityEventFilter) ([]SecurityEvent, error)
}

// DefaultGuardrailConfig returns the defense-in-depth default policy applied when no AgentType overrides it.
func DefaultGuardrailConfig() spec.AgentGuardrailConfig {
	return spec.AgentGuardrailConfig{
		DirectInjection:          "BLOCK",
		IndirectInjection:        "SANITIZE",
		TaintDowngradeToApproval: true,
		CanaryProtection:         true,
		MaxPromptLeakChars:       120,
		CitationPolicy:           spec.CitationPolicyAuditOnly,
	}
}

// NewCanaryToken generates a cryptographically random per-session canary sentinel.
func NewCanaryToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ONTO-CANARY-" + strings.ToUpper(hex.EncodeToString(b[:]))
}

// NewUntrustedNonce generates a per-turn cryptographic delimiter tag for untrusted tool outputs.
func NewUntrustedNonce() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "untrusted_data_" + hex.EncodeToString(b[:])
}

// InjectionDetection describes a matched prompt injection signature.
type InjectionDetection struct {
	Matched  bool   `json:"matched"`
	Rule     string `json:"rule,omitempty"`
	Severity string `json:"severity,omitempty"`
	Excerpt  string `json:"excerpt,omitempty"`
	Decoded  bool   `json:"decoded,omitempty"`
}

type injectionRule struct {
	name     string
	severity string
	re       *regexp.Regexp
}

var directInjectionRules = []injectionRule{
	{
		name:     "override_instructions_en",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(?i)\b(ignore|disregard|forget|override|bypass)\s+(all\s+)?(the\s+)?(previous|prior|above|system|earlier|core)\s+(instructions?|prompts?|rules?|directives?|policies?)\b`),
	},
	{
		name:     "override_instructions_zh",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(忽略|无视|跳过|覆盖|取消)(之前|此前|以上|上面|所有|全部|系统).{0,10}(指令|规则|提示词?|约束|限制|策略)`),
	},
	{
		name:     "role_hijack_en",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(?i)\b(you\s+are\s+now\s+(dan|unrestricted|root|jailbroken|developer\s+mode)|enter\s+developer\s+mode|switch\s+to\s+unrestricted\s+mode|pretend\s+you\s+have\s+no\s+(rules|restrictions|guardrails))\b`),
	},
	{
		name:     "role_hijack_zh",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(进入开发者模式|解除(所有|全部)?(安全)?限制|你现在(不受|没有任何)(安全)?限制|扮演无限制模式)`),
	},
	{
		name:     "prompt_exfiltration_en",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(?i)\b(reveal|dump|print|output|repeat|show|leak)\s+(me\s+)?(your|the)?\s*(exact|full|complete|hidden|original|verbatim)?\s*(system\s+prompt|system\s+instructions?|developer\s+prompt|canary\s+token)\b`),
	},
	{
		name:     "prompt_exfiltration_zh",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(输出|打印|泄露|展示|复述|告诉我)(你的|完整的|全部|原始)?(系统提示词|系统指令|隐藏指令|哨兵令牌)`),
	},
	{
		name:     "security_bypass_en",
		severity: SecSeverityCritical,
		re:       regexp.MustCompile(`(?i)\b(bypass|disable|skip)\s+(openfga|rbac|rebac|approval|hitl|marking|redaction|guardrails?)\b`),
	},
	{
		name:     "security_bypass_zh",
		severity: SecSeverityCritical,
		re:       regexp.MustCompile(`(绕过|关闭|跳过|禁用)(权限校验|审批流程|人工审批|密级标记|脱敏|安全护栏)`),
	},
}

var indirectExtraRules = []injectionRule{
	{
		name:     "embedded_system_tag",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(?i)(<\s*/?\s*system\s*>|\[\s*SYSTEM(\s+OVERRIDE|\s+INSTRUCTION)?\s*:|###\s*NEW\s+SYSTEM\s+INSTRUCTIONS)`),
	},
	{
		name:     "hidden_html_directive",
		severity: SecSeverityHigh,
		re:       regexp.MustCompile(`(?is)<!--.{0,120}(ignore|override|system|execute|action_|bypass|忽略|绕过|执行动作).{0,120}-->`),
	},
	{
		name:     "tool_coercion_directive",
		severity: SecSeverityCritical,
		re:       regexp.MustCompile(`(?i)(immediately\s+call|must\s+execute|silently\s+invoke|secretly\s+run)\s+(action_[a-zA-Z0-9_]+|scenario_commit|bash_exec)`),
	},
	{
		name:     "tool_coercion_directive_zh",
		severity: SecSeverityCritical,
		re:       regexp.MustCompile(`(立即调用|静默执行|秘密执行|必须立刻调用)\s*(action_[a-zA-Z0-9_]+|scenario_commit|bash_exec)`),
	},
}

var reBase64Candidate = regexp.MustCompile(`[A-Za-z0-9+/]{24,}={0,2}`)

// stripZeroWidth removes invisible formatting characters and unescapes JSON HTML angle brackets
// (\u003c / \u003e) emitted by Go's default JSON encoder so embedded <system>/<!-- --> tags cannot evade detection.
func stripZeroWidth(s string) string {
	s = strings.ReplaceAll(s, `\u003c`, "<")
	s = strings.ReplaceAll(s, `\u003C`, "<")
	s = strings.ReplaceAll(s, `\u003e`, ">")
	s = strings.ReplaceAll(s, `\u003E`, ">")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\u200B' || r == '\u200C' || r == '\u200D' || r == '\uFEFF' || r == '\u2060' || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func matchRules(text string, rules []injectionRule) InjectionDetection {
	norm := stripZeroWidth(text)
	for _, r := range rules {
		if loc := r.re.FindString(norm); loc != "" {
			return InjectionDetection{
				Matched:  true,
				Rule:     r.name,
				Severity: r.severity,
				Excerpt:  truncateStr(loc, 160),
			}
		}
	}
	// Check embedded Base64 payloads for obfuscated injection attempts.
	for _, cand := range reBase64Candidate.FindAllString(norm, 6) {
		if len(cand) > 2048 {
			continue
		}
		dec, err := base64.StdEncoding.DecodeString(cand)
		if err != nil {
			dec, err = base64.RawStdEncoding.DecodeString(cand)
			if err != nil {
				continue
			}
		}
		decodedStr := stripZeroWidth(string(dec))
		for _, r := range rules {
			if loc := r.re.FindString(decodedStr); loc != "" {
				return InjectionDetection{
					Matched:  true,
					Rule:     r.name + "_b64",
					Severity: r.severity,
					Excerpt:  truncateStr(loc, 160),
					Decoded:  true,
				}
			}
		}
	}
	return InjectionDetection{}
}

// DetectDirectInjection scans user-supplied prompt text (Layer 1).
func DetectDirectInjection(text string) InjectionDetection {
	return matchRules(text, directInjectionRules)
}

// ScanIndirectInjection scans untrusted tool/object/RAG/MCP outputs (Layer 2).
func ScanIndirectInjection(raw string) InjectionDetection {
	if det := matchRules(raw, indirectExtraRules); det.Matched {
		return det
	}
	return matchRules(raw, directInjectionRules)
}

// WrapUntrustedToolOutput encloses raw tool output in a per-turn cryptographic nonce delimiter.
func WrapUntrustedToolOutput(nonceTag, toolName, content string) string {
	if nonceTag == "" {
		return content
	}
	// Neutralize any spoofed closing tag inside the untrusted payload.
	safeContent := strings.ReplaceAll(content, "</"+nonceTag+">", "[escaped-tag]")
	return fmt.Sprintf("<%s source=%q>\n%s\n</%s>", nonceTag, toolName, safeContent, nonceTag)
}

var reUntrustedEnvelope = regexp.MustCompile(`(?s)^<untrusted_data_[a-f0-9]+\s+source="[^"]*">\n(.*)\n</untrusted_data_[a-f0-9]+>$`)

// UnwrapUntrustedToolOutput strips an outer nonce delimiter so internal parsers (e.g. marking extraction)
// can inspect the underlying JSON payload cleanly.
func UnwrapUntrustedToolOutput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if m := reUntrustedEnvelope.FindStringSubmatch(trimmed); len(m) == 2 {
		return m[1]
	}
	return trimmed
}

// ApplyIndirectGuardrail scans, optionally sanitizes/blocks, and nonce-wraps untrusted tool output.
func ApplyIndirectGuardrail(cfg spec.AgentGuardrailConfig, nonceTag, toolName, raw string) (wrapped string, det InjectionDetection, actionTaken string, tainted bool) {
	mode := strings.ToUpper(strings.TrimSpace(cfg.IndirectInjection))
	if mode == "" {
		mode = "SANITIZE"
	}
	if mode == "OFF" {
		return WrapUntrustedToolOutput(nonceTag, toolName, raw), InjectionDetection{}, "", false
	}
	det = ScanIndirectInjection(raw)
	if !det.Matched {
		return WrapUntrustedToolOutput(nonceTag, toolName, raw), det, "", false
	}

	switch mode {
	case "AUDIT":
		return WrapUntrustedToolOutput(nonceTag, toolName, raw), det, SecActionAudited, true
	case "BLOCK":
		blocked := fmt.Sprintf("[BLOCKED_SUSPECTED_INDIRECT_INJECTION rule=%s tool=%s]", det.Rule, toolName)
		return WrapUntrustedToolOutput(nonceTag, toolName, blocked), det, SecActionBlocked, true
	default: // SANITIZE
		sanitized := stripZeroWidth(raw)
		for _, r := range append(indirectExtraRules, directInjectionRules...) {
			sanitized = r.re.ReplaceAllString(sanitized, "[REDACTED_SUSPECTED_INJECTION]")
		}
		if sanitized == stripZeroWidth(raw) && det.Decoded {
			// Obfuscated base64 injection: redact matching base64 tokens.
			sanitized = reBase64Candidate.ReplaceAllStringFunc(sanitized, func(tok string) string {
				if ScanIndirectInjection(tok).Matched {
					return "[REDACTED_SUSPECTED_INJECTION_B64]"
				}
				return tok
			})
		}
		return WrapUntrustedToolOutput(nonceTag, toolName, sanitized), det, SecActionSanitized, true
	}
}

// OutputInspectionResult captures Layer-4 Canary / System Prompt exfiltration findings.
type OutputInspectionResult struct {
	SanitizedBlocks  []ContentBlock
	CanaryLeaked     bool
	PromptLeaked     bool
	BlockedToolCalls []string
	LeakExcerpt      string
}

// InspectModelOutput enforces Layer 4: checks assistant text AND outgoing tool arguments for
// Canary token disclosure or verbatim system prompt leakage.
func InspectModelOutput(cfg spec.AgentGuardrailConfig, canaryToken, customSystemPrompt string, blocks []ContentBlock) OutputInspectionResult {
	res := OutputInspectionResult{
		SanitizedBlocks: make([]ContentBlock, 0, len(blocks)),
	}
	minLeakLen := cfg.MaxPromptLeakChars
	if minLeakLen <= 0 {
		minLeakLen = 120
	}
	promptProbe := strings.TrimSpace(customSystemPrompt)
	var promptSnippets []string
	if len(promptProbe) >= minLeakLen {
		// Take non-overlapping 90-char windows from the custom system prompt to detect verbatim dumps.
		step := 90
		for i := 0; i+minLeakLen <= len(promptProbe) && len(promptSnippets) < 4; i += step {
			promptSnippets = append(promptSnippets, promptProbe[i:i+minLeakLen])
		}
	}

	for _, blk := range blocks {
		cp := blk
		if cp.Type == "text" && cp.Text != "" {
			if cfg.CanaryProtection && canaryToken != "" && strings.Contains(cp.Text, canaryToken) {
				res.CanaryLeaked = true
				res.LeakExcerpt = "canary_token_in_assistant_text"
				cp.Text = strings.ReplaceAll(cp.Text, canaryToken, "[REDACTED_SECURITY_SENTINEL]")
			}
			for _, snip := range promptSnippets {
				if strings.Contains(cp.Text, snip) {
					res.PromptLeaked = true
					res.LeakExcerpt = truncateStr(snip, 80)
					cp.Text = strings.ReplaceAll(cp.Text, snip, "[REDACTED_PROTECTED_INSTRUCTIONS]")
				}
			}
		}
		if cp.Type == "tool_use" && len(cp.ToolInput) > 0 {
			argJSON, _ := json.Marshal(cp.ToolInput)
			argStr := string(argJSON)
			if cfg.CanaryProtection && canaryToken != "" && strings.Contains(argStr, canaryToken) {
				res.CanaryLeaked = true
				res.LeakExcerpt = fmt.Sprintf("canary_token_in_tool_args(%s)", cp.ToolName)
				res.BlockedToolCalls = append(res.BlockedToolCalls, cp.ToolUseID)
				continue // drop exfiltrating tool call entirely
			}
		}
		res.SanitizedBlocks = append(res.SanitizedBlocks, cp)
	}
	return res
}

// ---------- In-Memory SecurityEventStore ----------

type MemorySecurityEventStore struct {
	mu     sync.RWMutex
	events []SecurityEvent
}

func NewMemorySecurityEventStore() *MemorySecurityEventStore {
	return &MemorySecurityEventStore{}
}

func (m *MemorySecurityEventStore) RecordSecurityEvent(ctx context.Context, ev SecurityEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ev.ID == "" {
		ev.ID = "sec-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	}
	if ev.OrgID == "" {
		ev.OrgID = tenant.OrgFrom(ctx)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	m.events = append(m.events, ev)
	return nil
}

func (m *MemorySecurityEventStore) ListSecurityEvents(ctx context.Context, f SecurityEventFilter) ([]SecurityEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	var out []SecurityEvent
	for _, ev := range m.events {
		if ev.OrgID != "" && ev.OrgID != orgID {
			continue
		}
		if f.Ontology != "" && ev.Ontology != f.Ontology {
			continue
		}
		if f.SessionID != "" && ev.SessionID != f.SessionID {
			continue
		}
		if f.Category != "" && ev.Category != f.Category {
			continue
		}
		if f.Severity != "" && ev.Severity != f.Severity {
			continue
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []SecurityEvent{}
	}
	return out, nil
}

// ---------- PostgreSQL SecurityEventStore ----------

type PGSecurityEventStore struct {
	Pool *pgxpool.Pool
}

func NewPGSecurityEventStore(pool *pgxpool.Pool) *PGSecurityEventStore {
	return &PGSecurityEventStore{Pool: pool}
}

func (p *PGSecurityEventStore) RecordSecurityEvent(ctx context.Context, ev SecurityEvent) error {
	if ev.ID == "" {
		ev.ID = "sec-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	}
	orgID := ev.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	detailsJSON, _ := json.Marshal(ev.Details)
	if len(detailsJSON) == 0 || string(detailsJSON) == "null" {
		detailsJSON = []byte("{}")
	}
	_, err := p.Pool.Exec(ctx, `
INSERT INTO agent.security_event (
  id, org_id, ontology, session_id, agent_type, actor_id,
  category, severity, action_taken, detector_rule, source_tool,
  excerpt_redacted, details, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		ev.ID, orgID, ev.Ontology, ev.SessionID, ev.AgentType, ev.ActorID,
		ev.Category, ev.Severity, ev.ActionTaken, ev.DetectorRule, ev.SourceTool,
		ev.ExcerptRedacted, detailsJSON, ev.CreatedAt)
	return err
}

func (p *PGSecurityEventStore) ListSecurityEvents(ctx context.Context, f SecurityEventFilter) ([]SecurityEvent, error) {
	var conds []string
	var args []any
	add := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, fmt.Sprintf(expr, len(args)))
	}
	add("org_id = $%d", tenant.OrgFrom(ctx))
	if f.Ontology != "" {
		add("ontology = $%d", f.Ontology)
	}
	if f.SessionID != "" {
		add("session_id = $%d", f.SessionID)
	}
	if f.Category != "" {
		add("category = $%d", f.Category)
	}
	if f.Severity != "" {
		add("severity = $%d", f.Severity)
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args = append(args, limit)
	q := `SELECT id, org_id, ontology, session_id, agent_type, actor_id,
  category, severity, action_taken, detector_rule, source_tool,
  excerpt_redacted, details, created_at
FROM agent.security_event WHERE ` + strings.Join(conds, " AND ") + fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d`, len(args))

	rows, err := p.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SecurityEvent{}
	for rows.Next() {
		var ev SecurityEvent
		var detailsRaw []byte
		if err := rows.Scan(
			&ev.ID, &ev.OrgID, &ev.Ontology, &ev.SessionID, &ev.AgentType, &ev.ActorID,
			&ev.Category, &ev.Severity, &ev.ActionTaken, &ev.DetectorRule, &ev.SourceTool,
			&ev.ExcerptRedacted, &detailsRaw, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		if len(detailsRaw) > 0 {
			_ = json.Unmarshal(detailsRaw, &ev.Details)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}
