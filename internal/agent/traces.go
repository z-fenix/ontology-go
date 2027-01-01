package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Execution trace kinds persisted in agent.execution_trace.
const (
	TraceKindAgentTurn    = "AGENT_TURN"
	TraceKindAIPLogic     = "AIP_LOGIC"
	TraceKindWorkflowStep = "WORKFLOW_STEP"
)

// Execution span kinds persisted in agent.execution_span.
const (
	SpanKindPromptRender     = "PROMPT_RENDER"
	SpanKindLLMCall          = "LLM_CALL"
	SpanKindRAGRetrieve      = "RAG_RETRIEVE"
	SpanKindToolCall         = "TOOL_CALL"
	SpanKindSubagentDelegate = "SUBAGENT_DELEGATE"
	SpanKindGuardrail        = "GUARDRAIL"
	SpanKindLogicBlock       = "LOGIC_BLOCK"
)

// ExecutionTrace captures one top-level AIP execution (Agent turn, AIP Logic call, or Workflow step).
type ExecutionTrace struct {
	ID              string         `json:"id"`
	OrgID           string         `json:"orgId"`
	Ontology        string         `json:"ontology"`
	Kind            string         `json:"kind"` // AGENT_TURN | AIP_LOGIC | WORKFLOW_STEP
	SessionID       string         `json:"sessionId,omitempty"`
	AgentType       string         `json:"agentType,omitempty"`
	FunctionName    string         `json:"functionName,omitempty"`
	PromptVersion   string         `json:"promptVersion,omitempty"`
	ProviderMode    string         `json:"providerMode"` // live | replay
	Model           string         `json:"model,omitempty"`
	ActorID         string         `json:"actorId"`
	Markings        []string       `json:"markings,omitempty"`
	InputJSON       map[string]any `json:"inputJson,omitempty"`
	OutputJSON      map[string]any `json:"outputJson,omitempty"`
	Status          string         `json:"status"` // RUNNING | SUCCEEDED | FAILED | ABORTED
	ErrorMessage    string         `json:"errorMessage,omitempty"`
	TotalDurationMS int64          `json:"totalDurationMs"`
	InputTokens     int64          `json:"inputTokens"`
	OutputTokens    int64          `json:"outputTokens"`
	CostCNY         float64        `json:"costCny"`
	CreatedAt       time.Time      `json:"createdAt"`
}

// ExecutionSpan captures one ordered waterfall span inside an ExecutionTrace.
type ExecutionSpan struct {
	ID           string         `json:"id"`
	OrgID        string         `json:"orgId"`
	TraceID      string         `json:"traceId"`
	ParentSpanID string         `json:"parentSpanId,omitempty"`
	Seq          int            `json:"seq"`
	SpanKind     string         `json:"spanKind"` // PROMPT_RENDER | LLM_CALL | RAG_RETRIEVE | TOOL_CALL | SUBAGENT_DELEGATE | GUARDRAIL
	Name         string         `json:"name"`
	InputJSON    map[string]any `json:"inputJson,omitempty"`
	OutputJSON   map[string]any `json:"outputJson,omitempty"`
	MetadataJSON map[string]any `json:"metadataJson,omitempty"`
	DurationMS   int64          `json:"durationMs"`
	InputTokens  int64          `json:"inputTokens"`
	OutputTokens int64          `json:"outputTokens"`
	CostCNY      float64        `json:"costCny"`
	Status       string         `json:"status"` // RUNNING | SUCCEEDED | FAILED | BLOCKED
	ErrorMessage string         `json:"errorMessage,omitempty"`
	CreatedAt    time.Time      `json:"createdAt"`
}

// TraceDetail pairs one ExecutionTrace with its ordered waterfall spans.
type TraceDetail struct {
	Trace ExecutionTrace  `json:"trace"`
	Spans []ExecutionSpan `json:"spans"`
}

// TraceFilter narrows trace listings.
type TraceFilter struct {
	Ontology     string
	Kind         string
	SessionID    string
	AgentType    string
	FunctionName string
	ActorID      string
	Status       string
	Limit        int
}

// TraceReplayRequest replays a recorded trace in read-only/sandbox mode with an optional candidate prompt or model.
type TraceReplayRequest struct {
	PromptVersionID      string   `json:"promptVersionId,omitempty"`
	Model                string   `json:"model,omitempty"`
	Provider             string   `json:"provider,omitempty"`
	ProviderMode         string   `json:"providerMode,omitempty"` // live (default) | replay
	LiveProviderOverride Provider `json:"-"`
}

// SpanReplayDiff compares one baseline span against its candidate replay counterpart.
type SpanReplayDiff struct {
	Seq                 int     `json:"seq"`
	SpanKind            string  `json:"spanKind"`
	Name                string  `json:"name"`
	BaselineOutput      string  `json:"baselineOutput"`
	CandidateOutput     string  `json:"candidateOutput"`
	UnifiedDiff         string  `json:"unifiedDiff"`
	BaselineTokens      int64   `json:"baselineTokens"`
	CandidateTokens     int64   `json:"candidateTokens"`
	TokenDelta          int64   `json:"tokenDelta"`
	BaselineDurationMS  int64   `json:"baselineDurationMs"`
	CandidateDurationMS int64   `json:"candidateDurationMs"`
	DurationDeltaMS     int64   `json:"durationDeltaMs"`
	BaselineCostCNY     float64 `json:"baselineCostCny"`
	CandidateCostCNY    float64 `json:"candidateCostCny"`
	CostDeltaCNY        float64 `json:"costDeltaCny"`
	Changed             bool    `json:"changed"`
}

// TraceReplayResult summarizes a read-only candidate replay comparison against a stored ExecutionTrace.
type TraceReplayResult struct {
	TraceID                string           `json:"traceId"`
	Ontology               string           `json:"ontology"`
	Kind                   string           `json:"kind"`
	ProviderMode           string           `json:"providerMode"`
	BaselineModel          string           `json:"baselineModel"`
	CandidateModel         string           `json:"candidateModel"`
	BaselinePromptVersion  string           `json:"baselinePromptVersion,omitempty"`
	CandidatePromptVersion string           `json:"candidatePromptVersion,omitempty"`
	ReadOnlySandbox        bool             `json:"readOnlySandbox"`
	BaselineOutput         string           `json:"baselineOutput"`
	CandidateOutput        string           `json:"candidateOutput"`
	OutputUnifiedDiff      string           `json:"outputUnifiedDiff"`
	BaselineTokens         int64            `json:"baselineTokens"`
	CandidateTokens        int64            `json:"candidateTokens"`
	TotalTokenDelta        int64            `json:"totalTokenDelta"`
	BaselineDurationMS     int64            `json:"baselineDurationMs"`
	CandidateDurationMS    int64            `json:"candidateDurationMs"`
	TotalDurationDeltaMS   int64            `json:"totalDurationDeltaMs"`
	BaselineCostCNY        float64          `json:"baselineCostCny"`
	CandidateCostCNY       float64          `json:"candidateCostCny"`
	TotalCostDeltaCNY      float64          `json:"totalCostDeltaCny"`
	SpanDiffs              []SpanReplayDiff `json:"spanDiffs"`
}

// TraceStore persists PII-redacted AIP execution traces and spans.
type TraceStore interface {
	SaveTrace(ctx context.Context, trace ExecutionTrace) (*ExecutionTrace, error)
	AppendSpan(ctx context.Context, span ExecutionSpan) (*ExecutionSpan, error)
	ListTraces(ctx context.Context, f TraceFilter) ([]ExecutionTrace, error)
	GetTrace(ctx context.Context, ontology, traceID string) (*TraceDetail, error)
}

// ---------- PII & Credential Redaction for Persisted Traces ----------

var (
	reTraceBearer = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._\-+/=]{8,}`)
	reTraceJWT    = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`)
	reTraceAPIKey = regexp.MustCompile(`\b(?:sk|ak|pk|rk)-[A-Za-z0-9_\-]{10,}\b`)
)

func isSensitiveTraceKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	if k == "token" || k == "authorization" || k == "cookie" || k == "set-cookie" {
		return true
	}
	for _, needle := range []string{"password", "passwd", "secret", "api_key", "apikey", "access_token", "refresh_token", "private_key", "credential", "bearer"} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	return false
}

// RedactTraceString scrubs PII (phone, ID card, bank card, email) and credentials (Bearer/JWT/API keys)
// before persisting execution trace fields to PostgreSQL.
func RedactTraceString(s string) string {
	if s == "" {
		return ""
	}
	out := reTraceBearer.ReplaceAllString(s, "Bearer <REDACTED_TOKEN>")
	out = reTraceJWT.ReplaceAllString(out, "<REDACTED_JWT>")
	out = reTraceAPIKey.ReplaceAllString(out, "<REDACTED_API_KEY>")
	redacted, _ := NewPIIRedactor().RedactText(out)
	return redacted
}

// RedactTraceMap deep-clones and redacts a JSON object map for safe persistence.
func RedactTraceMap(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{}
	}
	cleaned := redactTraceAny(m, 0)
	if out, ok := cleaned.(map[string]any); ok {
		return out
	}
	return map[string]any{}
}

func redactTraceAny(v any, depth int) any {
	if v == nil || depth > 12 {
		return nil
	}
	switch x := v.(type) {
	case string:
		return RedactTraceString(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if isSensitiveTraceKey(k) {
				out[k] = "<REDACTED_CREDENTIAL>"
				continue
			}
			out[k] = redactTraceAny(val, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactTraceAny(item, depth+1)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = RedactTraceString(item)
		}
		return out
	default:
		// Normalize arbitrary structs via JSON round-trip so nested sensitive fields are scrubbed too.
		raw, err := json.Marshal(v)
		if err != nil {
			return RedactTraceString(fmt.Sprint(v))
		}
		var generic any
		if err := json.Unmarshal(raw, &generic); err != nil {
			return RedactTraceString(string(raw))
		}
		if _, isScalar := generic.(map[string]any); isScalar {
			return redactTraceAny(generic, depth+1)
		}
		if _, isSlice := generic.([]any); isSlice {
			return redactTraceAny(generic, depth+1)
		}
		if s, ok := generic.(string); ok {
			return RedactTraceString(s)
		}
		return generic
	}
}

func sanitizeTraceForStorage(t ExecutionTrace, orgID string) ExecutionTrace {
	if t.ID == "" {
		t.ID = "trc_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if orgID != "" {
		t.OrgID = orgID
	}
	if t.OrgID == "" {
		t.OrgID = tenant.DefaultOrgID
	}
	if t.ProviderMode != ProviderModeReplay {
		t.ProviderMode = ProviderModeLive
	}
	if t.Status == "" {
		t.Status = "SUCCEEDED"
	}
	t.Markings = authz.NormalizeMarkings(t.Markings)
	if t.Markings == nil {
		t.Markings = []string{}
	}
	t.InputJSON = RedactTraceMap(t.InputJSON)
	t.OutputJSON = RedactTraceMap(t.OutputJSON)
	t.ErrorMessage = RedactTraceString(t.ErrorMessage)
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	return t
}

func sanitizeSpanForStorage(s ExecutionSpan, orgID string) ExecutionSpan {
	if s.ID == "" {
		s.ID = "spn_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if orgID != "" {
		s.OrgID = orgID
	}
	if s.OrgID == "" {
		s.OrgID = tenant.DefaultOrgID
	}
	if s.Status == "" {
		s.Status = "SUCCEEDED"
	}
	s.InputJSON = RedactTraceMap(s.InputJSON)
	s.OutputJSON = RedactTraceMap(s.OutputJSON)
	s.MetadataJSON = RedactTraceMap(s.MetadataJSON)
	s.ErrorMessage = RedactTraceString(s.ErrorMessage)
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	return s
}

// ---------- In-Memory TraceStore ----------

type MemoryTraceStore struct {
	mu     sync.RWMutex
	traces map[string]ExecutionTrace
	spans  map[string][]ExecutionSpan
}

func NewMemoryTraceStore() *MemoryTraceStore {
	return &MemoryTraceStore{
		traces: map[string]ExecutionTrace{},
		spans:  map[string][]ExecutionSpan{},
	}
}

func (m *MemoryTraceStore) SaveTrace(ctx context.Context, trace ExecutionTrace) (*ExecutionTrace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := sanitizeTraceForStorage(trace, tenant.OrgFrom(ctx))
	m.traces[t.ID] = t
	cp := t
	return &cp, nil
}

func (m *MemoryTraceStore) AppendSpan(ctx context.Context, span ExecutionSpan) (*ExecutionSpan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := sanitizeSpanForStorage(span, tenant.OrgFrom(ctx))
	list := m.spans[s.TraceID]
	if s.Seq <= 0 {
		s.Seq = len(list) + 1
	}
	m.spans[s.TraceID] = append(list, s)
	cp := s
	return &cp, nil
}

func (m *MemoryTraceStore) ListTraces(ctx context.Context, f TraceFilter) ([]ExecutionTrace, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := make([]ExecutionTrace, 0)
	for _, t := range m.traces {
		if t.OrgID != orgID {
			continue
		}
		if f.Ontology != "" && t.Ontology != f.Ontology {
			continue
		}
		if f.Kind != "" && !strings.EqualFold(t.Kind, f.Kind) {
			continue
		}
		if f.SessionID != "" && t.SessionID != f.SessionID {
			continue
		}
		if f.AgentType != "" && t.AgentType != f.AgentType {
			continue
		}
		if f.FunctionName != "" && t.FunctionName != f.FunctionName {
			continue
		}
		if f.ActorID != "" && t.ActorID != f.ActorID {
			continue
		}
		if f.Status != "" && !strings.EqualFold(t.Status, f.Status) {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryTraceStore) GetTrace(ctx context.Context, ontology, traceID string) (*TraceDetail, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := tenant.OrgFrom(ctx)
	t, ok := m.traces[traceID]
	if !ok || t.OrgID != orgID || (ontology != "" && t.Ontology != ontology) {
		return nil, ErrNotFound
	}
	spans := append([]ExecutionSpan(nil), m.spans[traceID]...)
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].Seq == spans[j].Seq {
			return spans[i].CreatedAt.Before(spans[j].CreatedAt)
		}
		return spans[i].Seq < spans[j].Seq
	})
	return &TraceDetail{Trace: t, Spans: spans}, nil
}

// ---------- PostgreSQL TraceStore (PG 19 Strict RLS) ----------

type PGTraceStore struct {
	Pool *pgxpool.Pool
}

func NewPGTraceStore(pool *pgxpool.Pool) *PGTraceStore {
	return &PGTraceStore{Pool: pool}
}

func (s *PGTraceStore) SaveTrace(ctx context.Context, trace ExecutionTrace) (*ExecutionTrace, error) {
	t := sanitizeTraceForStorage(trace, tenant.OrgFrom(ctx))
	inBytes, _ := json.Marshal(t.InputJSON)
	outBytes, _ := json.Marshal(t.OutputJSON)
	var saved ExecutionTrace
	var rawIn, rawOut []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO agent.execution_trace
  (id, org_id, ontology, kind, session_id, agent_type, function_name, prompt_version,
   provider_mode, model, actor_id, markings, input_json, output_json, status, error_message,
   total_duration_ms, input_tokens, output_tokens, cost_cny, created_at)
VALUES
  ($1, $2, $3, $4, $5, $6, $7, $8,
   $9, $10, $11, $12, $13, $14, $15, $16,
   $17, $18, $19, $20, $21)
ON CONFLICT (id) DO UPDATE SET
  prompt_version = EXCLUDED.prompt_version,
  provider_mode = EXCLUDED.provider_mode,
  model = EXCLUDED.model,
  markings = EXCLUDED.markings,
  input_json = EXCLUDED.input_json,
  output_json = EXCLUDED.output_json,
  status = EXCLUDED.status,
  error_message = EXCLUDED.error_message,
  total_duration_ms = EXCLUDED.total_duration_ms,
  input_tokens = EXCLUDED.input_tokens,
  output_tokens = EXCLUDED.output_tokens,
  cost_cny = EXCLUDED.cost_cny
WHERE agent.execution_trace.org_id = EXCLUDED.org_id
RETURNING id, org_id, ontology, kind, session_id, agent_type, function_name, prompt_version,
          provider_mode, model, actor_id, markings, input_json, output_json, status, error_message,
          total_duration_ms, input_tokens, output_tokens, cost_cny, created_at`,
			t.ID, t.OrgID, t.Ontology, t.Kind, t.SessionID, t.AgentType, t.FunctionName, t.PromptVersion,
			t.ProviderMode, t.Model, t.ActorID, t.Markings, inBytes, outBytes, t.Status, t.ErrorMessage,
			t.TotalDurationMS, t.InputTokens, t.OutputTokens, t.CostCNY, t.CreatedAt,
		).Scan(&saved.ID, &saved.OrgID, &saved.Ontology, &saved.Kind, &saved.SessionID, &saved.AgentType,
			&saved.FunctionName, &saved.PromptVersion, &saved.ProviderMode, &saved.Model, &saved.ActorID,
			&saved.Markings, &rawIn, &rawOut, &saved.Status, &saved.ErrorMessage,
			&saved.TotalDurationMS, &saved.InputTokens, &saved.OutputTokens, &saved.CostCNY, &saved.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawIn, &saved.InputJSON)
	_ = json.Unmarshal(rawOut, &saved.OutputJSON)
	return &saved, nil
}

func (s *PGTraceStore) AppendSpan(ctx context.Context, span ExecutionSpan) (*ExecutionSpan, error) {
	sp := sanitizeSpanForStorage(span, tenant.OrgFrom(ctx))
	inBytes, _ := json.Marshal(sp.InputJSON)
	outBytes, _ := json.Marshal(sp.OutputJSON)
	metaBytes, _ := json.Marshal(sp.MetadataJSON)
	var saved ExecutionSpan
	var rawIn, rawOut, rawMeta []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO agent.execution_span
  (id, org_id, trace_id, parent_span_id, seq, span_kind, name,
   input_json, output_json, metadata_json, duration_ms, input_tokens, output_tokens,
   cost_cny, status, error_message, created_at)
VALUES
  ($1, $2, $3, $4, $5, $6, $7,
   $8, $9, $10, $11, $12, $13,
   $14, $15, $16, $17)
RETURNING id, org_id, trace_id, parent_span_id, seq, span_kind, name,
          input_json, output_json, metadata_json, duration_ms, input_tokens, output_tokens,
          cost_cny, status, error_message, created_at`,
			sp.ID, sp.OrgID, sp.TraceID, sp.ParentSpanID, sp.Seq, sp.SpanKind, sp.Name,
			inBytes, outBytes, metaBytes, sp.DurationMS, sp.InputTokens, sp.OutputTokens,
			sp.CostCNY, sp.Status, sp.ErrorMessage, sp.CreatedAt,
		).Scan(&saved.ID, &saved.OrgID, &saved.TraceID, &saved.ParentSpanID, &saved.Seq, &saved.SpanKind,
			&saved.Name, &rawIn, &rawOut, &rawMeta, &saved.DurationMS, &saved.InputTokens, &saved.OutputTokens,
			&saved.CostCNY, &saved.Status, &saved.ErrorMessage, &saved.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawIn, &saved.InputJSON)
	_ = json.Unmarshal(rawOut, &saved.OutputJSON)
	_ = json.Unmarshal(rawMeta, &saved.MetadataJSON)
	return &saved, nil
}

func (s *PGTraceStore) ListTraces(ctx context.Context, f TraceFilter) ([]ExecutionTrace, error) {
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	clauses := []string{"org_id = $1"}
	args := []any{orgID}
	add := func(col string, val string) {
		if strings.TrimSpace(val) == "" {
			return
		}
		args = append(args, strings.TrimSpace(val))
		clauses = append(clauses, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	add("ontology", f.Ontology)
	add("kind", strings.ToUpper(f.Kind))
	add("session_id", f.SessionID)
	add("agent_type", f.AgentType)
	add("function_name", f.FunctionName)
	add("actor_id", f.ActorID)
	add("status", strings.ToUpper(f.Status))
	args = append(args, limit)
	q := fmt.Sprintf(`
SELECT id, org_id, ontology, kind, session_id, agent_type, function_name, prompt_version,
       provider_mode, model, actor_id, markings, input_json, output_json, status, error_message,
       total_duration_ms, input_tokens, output_tokens, cost_cny, created_at
FROM agent.execution_trace
WHERE %s
ORDER BY created_at DESC, id DESC
LIMIT $%d`, strings.Join(clauses, " AND "), len(args))

	out := make([]ExecutionTrace, 0)
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t ExecutionTrace
			var rawIn, rawOut []byte
			if err := rows.Scan(&t.ID, &t.OrgID, &t.Ontology, &t.Kind, &t.SessionID, &t.AgentType,
				&t.FunctionName, &t.PromptVersion, &t.ProviderMode, &t.Model, &t.ActorID,
				&t.Markings, &rawIn, &rawOut, &t.Status, &t.ErrorMessage,
				&t.TotalDurationMS, &t.InputTokens, &t.OutputTokens, &t.CostCNY, &t.CreatedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(rawIn, &t.InputJSON)
			_ = json.Unmarshal(rawOut, &t.OutputJSON)
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGTraceStore) GetTrace(ctx context.Context, ontology, traceID string) (*TraceDetail, error) {
	orgID := tenant.OrgFrom(ctx)
	var detail TraceDetail
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var rawIn, rawOut []byte
		q := `
SELECT id, org_id, ontology, kind, session_id, agent_type, function_name, prompt_version,
       provider_mode, model, actor_id, markings, input_json, output_json, status, error_message,
       total_duration_ms, input_tokens, output_tokens, cost_cny, created_at
FROM agent.execution_trace
WHERE org_id = $1 AND id = $2`
		args := []any{orgID, traceID}
		if strings.TrimSpace(ontology) != "" {
			q += " AND ontology = $3"
			args = append(args, strings.TrimSpace(ontology))
		}
		if err := tx.QueryRow(ctx, q, args...).Scan(
			&detail.Trace.ID, &detail.Trace.OrgID, &detail.Trace.Ontology, &detail.Trace.Kind,
			&detail.Trace.SessionID, &detail.Trace.AgentType, &detail.Trace.FunctionName,
			&detail.Trace.PromptVersion, &detail.Trace.ProviderMode, &detail.Trace.Model,
			&detail.Trace.ActorID, &detail.Trace.Markings, &rawIn, &rawOut, &detail.Trace.Status,
			&detail.Trace.ErrorMessage, &detail.Trace.TotalDurationMS, &detail.Trace.InputTokens,
			&detail.Trace.OutputTokens, &detail.Trace.CostCNY, &detail.Trace.CreatedAt,
		); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		_ = json.Unmarshal(rawIn, &detail.Trace.InputJSON)
		_ = json.Unmarshal(rawOut, &detail.Trace.OutputJSON)

		rows, err := tx.Query(ctx, `
SELECT id, org_id, trace_id, parent_span_id, seq, span_kind, name,
       input_json, output_json, metadata_json, duration_ms, input_tokens, output_tokens,
       cost_cny, status, error_message, created_at
FROM agent.execution_span
WHERE org_id = $1 AND trace_id = $2
ORDER BY seq ASC, created_at ASC`, orgID, traceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		detail.Spans = make([]ExecutionSpan, 0)
		for rows.Next() {
			var sp ExecutionSpan
			var sIn, sOut, sMeta []byte
			if err := rows.Scan(&sp.ID, &sp.OrgID, &sp.TraceID, &sp.ParentSpanID, &sp.Seq,
				&sp.SpanKind, &sp.Name, &sIn, &sOut, &sMeta, &sp.DurationMS, &sp.InputTokens,
				&sp.OutputTokens, &sp.CostCNY, &sp.Status, &sp.ErrorMessage, &sp.CreatedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(sIn, &sp.InputJSON)
			_ = json.Unmarshal(sOut, &sp.OutputJSON)
			_ = json.Unmarshal(sMeta, &sp.MetadataJSON)
			detail.Spans = append(detail.Spans, sp)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return &detail, nil
}

// ---------- Runtime Trace Recording & Replay Service ----------

func (rt *Runtime) recordExecutionTrace(ctx context.Context, trace ExecutionTrace, spans []ExecutionSpan) string {
	if rt == nil || rt.Traces == nil {
		return ""
	}
	saved, err := rt.Traces.SaveTrace(ctx, trace)
	if err != nil || saved == nil {
		return ""
	}
	for i, sp := range spans {
		sp.TraceID = saved.ID
		if sp.Seq <= 0 {
			sp.Seq = i + 1
		}
		_, _ = rt.Traces.AppendSpan(ctx, sp)
	}
	return saved.ID
}

func (rt *Runtime) canViewTrace(caller Caller, t ExecutionTrace) bool {
	if !authz.SatisfiesMarkings(caller.Markings, t.Markings) {
		return false
	}
	if rt.isAdmin(caller) || caller.HasGroup("auditors") {
		return true
	}
	return t.ActorID == caller.ID
}

// ListOntologyTraces lists execution traces visible to caller for ontology.
func (rt *Runtime) ListOntologyTraces(ctx context.Context, caller Caller, ont string, f TraceFilter) ([]ExecutionTrace, error) {
	if rt.Traces == nil {
		return []ExecutionTrace{}, nil
	}
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	f.Ontology = ont
	if !rt.isAdmin(caller) && !caller.HasGroup("auditors") {
		f.ActorID = caller.ID
	}
	all, err := rt.Traces.ListTraces(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]ExecutionTrace, 0, len(all))
	for _, t := range all {
		if rt.canViewTrace(caller, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// GetOntologyTrace returns a trace and its ordered waterfall spans if visible to caller.
func (rt *Runtime) GetOntologyTrace(ctx context.Context, caller Caller, ont, traceID string) (*TraceDetail, error) {
	if rt.Traces == nil {
		return nil, ErrNotFound
	}
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	detail, err := rt.Traces.GetTrace(ctx, ont, traceID)
	if err != nil {
		return nil, err
	}
	if !rt.canViewTrace(caller, detail.Trace) {
		return nil, &LogicError{
			Status:  http.StatusForbidden,
			Code:    "TRACE_ACCESS_DENIED",
			Message: "caller is not authorized to inspect this execution trace (owner or CBAC markings mismatch)",
		}
	}
	return detail, nil
}

// ReplayOntologyTrace replays a stored execution trace in strict read-only sandbox mode with optional
// candidate promptVersionId or model, returning per-span and top-level output diffs plus token/cost/latency deltas.
func (rt *Runtime) ReplayOntologyTrace(ctx context.Context, caller Caller, ont, traceID string, req TraceReplayRequest) (*TraceReplayResult, error) {
	detail, err := rt.GetOntologyTrace(ctx, caller, ont, traceID)
	if err != nil {
		return nil, err
	}
	if detail.Trace.ActorID != caller.ID && !rt.isAdmin(caller) {
		return nil, &LogicError{Status: http.StatusForbidden, Code: "AUDITOR_READ_ONLY",
			Message: "auditors may read the steps of this execution, but not replay it"}
	}
	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" && caller.RawHeaders != nil {
		mode = strings.ToLower(strings.TrimSpace(caller.RawHeaders.Get(HeaderProviderMode)))
	}
	if mode == "" {
		mode = ProviderModeLive
	}
	if mode != ProviderModeLive && mode != ProviderModeReplay {
		return nil, &LogicError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_PROVIDER_MODE",
			Message: fmt.Sprintf("providerMode must be 'live' or 'replay', got %q", mode),
		}
	}

	var candPV *PromptVersion
	if pvID := strings.TrimSpace(req.PromptVersionID); pvID != "" {
		if rt.DomainGov == nil {
			return nil, &LogicError{Status: http.StatusNotFound, Code: "PROMPT_VERSION_NOT_FOUND", Message: fmt.Sprintf("prompt version %q not found", pvID)}
		}
		pv, gerr := rt.DomainGov.GetPromptVersion(ctx, pvID)
		if gerr != nil || pv == nil || pv.Ontology != ont {
			return nil, &LogicError{Status: http.StatusNotFound, Code: "PROMPT_VERSION_NOT_FOUND", Message: fmt.Sprintf("prompt version %q not found in ontology %q", pvID, ont)}
		}
		candPV = pv
	}

	trace := detail.Trace
	candModel := strings.TrimSpace(req.Model)
	if candModel == "" && candPV != nil && strings.TrimSpace(candPV.Model) != "" {
		candModel = strings.TrimSpace(candPV.Model)
	}
	if candModel == "" {
		candModel = trace.Model
	}
	candPromptTag := trace.PromptVersion
	if candPV != nil {
		candPromptTag = firstNonEmptyStr(candPV.VersionTag, candPV.ID)
	}

	baselineOutput := formatTraceOutputText(trace.OutputJSON)
	start := time.Now()

	var (
		candidateOutput string
		candInTokens    int64
		candOutTokens   int64
		candCost        float64
		candDurationMS  int64
		usedModel       = candModel
	)

	switch trace.Kind {
	case TraceKindAIPLogic:
		params, _ := trace.InputJSON["parameters"].(map[string]any)
		resolved, _ := trace.InputJSON["resolvedObjects"].(map[string]any)
		logicReq := LogicExecuteRequest{
			Ontology:             ont,
			FunctionName:         trace.FunctionName,
			Parameters:           params,
			ResolvedObjects:      resolved,
			ProviderMode:         mode,
			Provider:             req.Provider,
			Model:                candModel,
			PromptVersion:        candPromptTag,
			SourceKind:           UsageSourceEval,
			SkipTrace:            true,
			LiveProviderOverride: req.LiveProviderOverride,
		}
		if candPV != nil {
			logicReq.SystemPromptOverride = candPV.SystemPrompt
			logicReq.PromptTemplateOverride = candPV.PromptTemplate
			logicReq.Temperature = candPV.Temperature
		}
		res, lerr := rt.ExecuteLogic(ctx, caller, logicReq)
		if lerr != nil {
			return nil, lerr
		}
		usedModel = res.Model
		candInTokens = res.InputTokens
		candOutTokens = res.OutputTokens
		candCost = res.CostCNY
		candDurationMS = int64(res.LatencyMS)
		if candDurationMS <= 0 {
			candDurationMS = max64(1, time.Since(start).Milliseconds())
		}
		candPayload := map[string]any{"output": res.Output}
		if mode == ProviderModeReplay && (candPV != nil || (strings.TrimSpace(req.Model) != "" && strings.TrimSpace(req.Model) != trace.Model)) {
			candPayload["replayCandidate"] = map[string]any{
				"promptVersion": candPromptTag,
				"model":         usedModel,
			}
		}
		candidateOutput = formatTraceOutputText(candPayload)

	default:
		// AGENT_TURN or WORKFLOW_STEP: strictly read-only sandbox replay (zero write tools, zero state mutation).
		userPrompt := extractTracePromptText(trace, detail.Spans)
		sysPrompt := fmt.Sprintf("You are running a read-only sandbox trace replay for ontology %q. Never invoke mutating actions.", ont)
		if candPV != nil && strings.TrimSpace(candPV.SystemPrompt) != "" {
			sysPrompt = candPV.SystemPrompt
		}
		if candPV != nil && strings.TrimSpace(candPV.PromptTemplate) != "" {
			userPrompt = strings.ReplaceAll(candPV.PromptTemplate, "{{input}}", userPrompt)
		}
		if mode == ProviderModeLive {
			prov, resolvedModel, perr := rt.selectLiveLogicProvider(LogicExecuteRequest{
				Provider:             req.Provider,
				Model:                candModel,
				LiveProviderOverride: req.LiveProviderOverride,
			}, spec.LLMModelSpec{Provider: req.Provider, Name: candModel})
			if perr != nil {
				return nil, perr
			}
			usedModel = resolvedModel
			resp, serr := prov.Stream(ctx, ProviderRequest{
				SystemBlocks: []SystemBlock{{Text: sysPrompt}},
				Messages:     []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: userPrompt}}}},
				Model:        usedModel,
				MaxTokens:    1024,
			}, nil)
			if serr != nil {
				return nil, &LogicError{
					Status:  http.StatusBadGateway,
					Code:    "LLM_PROVIDER_ERROR",
					Message: fmt.Sprintf("replay provider %s failed: %v", prov.Name(), serr),
				}
			}
			var parts []string
			for _, b := range resp.Blocks {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					parts = append(parts, b.Text)
				}
			}
			candidateOutput = strings.Join(parts, "\n")
			candInTokens = resp.Usage.InputTokens
			candOutTokens = resp.Usage.OutputTokens
			candCost = resp.Usage.CostCNY
			candDurationMS = max64(1, time.Since(start).Milliseconds())
		} else {
			if usedModel == "" {
				usedModel = "sandbox-replay-v1"
			}
			header := fmt.Sprintf("[Sandbox Replay · model=%s", usedModel)
			if candPromptTag != "" {
				header += " · prompt=" + candPromptTag
			}
			header += "]"
			candidateOutput = header + "\n" + baselineOutput
			if candPV != nil && strings.TrimSpace(candPV.PromptTemplate) != "" {
				candidateOutput += "\nPromptTemplate: " + truncateString(strings.TrimSpace(candPV.PromptTemplate), 160)
			}
			candInTokens = max64(16, int64(len(userPrompt)/4))
			candOutTokens = max64(16, int64(len(candidateOutput)/4))
			candCost = estimateCostCNY(usedModel, candInTokens, candOutTokens, 0)
			candDurationMS = max64(1, time.Since(start).Milliseconds())
		}
	}

	baselineTokens := trace.InputTokens + trace.OutputTokens
	candTokens := candInTokens + candOutTokens

	spanDiffs := make([]SpanReplayDiff, 0, len(detail.Spans))
	llmSpanAssigned := false
	for _, sp := range detail.Spans {
		baseSpanOut := formatTraceOutputText(sp.OutputJSON)
		candSpanOut := baseSpanOut
		baseSpanTok := sp.InputTokens + sp.OutputTokens
		candSpanTok := baseSpanTok
		candSpanDur := sp.DurationMS
		candSpanCost := sp.CostCNY

		if sp.SpanKind == SpanKindPromptRender && candPV != nil {
			candSpanOut = formatTraceOutputText(map[string]any{
				"promptVersion":  candPromptTag,
				"systemPrompt":   truncateString(candPV.SystemPrompt, 240),
				"promptTemplate": truncateString(candPV.PromptTemplate, 240),
			})
		} else if sp.SpanKind == SpanKindLLMCall && !llmSpanAssigned {
			llmSpanAssigned = true
			candSpanOut = candidateOutput
			candSpanTok = candTokens
			candSpanDur = candDurationMS
			candSpanCost = candCost
		}
		diffText := buildSimpleUnifiedDiff(baseSpanOut, candSpanOut)
		spanDiffs = append(spanDiffs, SpanReplayDiff{
			Seq:                 sp.Seq,
			SpanKind:            sp.SpanKind,
			Name:                sp.Name,
			BaselineOutput:      baseSpanOut,
			CandidateOutput:     candSpanOut,
			UnifiedDiff:         diffText,
			BaselineTokens:      baseSpanTok,
			CandidateTokens:     candSpanTok,
			TokenDelta:          candSpanTok - baseSpanTok,
			BaselineDurationMS:  sp.DurationMS,
			CandidateDurationMS: candSpanDur,
			DurationDeltaMS:     candSpanDur - sp.DurationMS,
			BaselineCostCNY:     sp.CostCNY,
			CandidateCostCNY:    candSpanCost,
			CostDeltaCNY:        candSpanCost - sp.CostCNY,
			Changed:             baseSpanOut != candSpanOut || candSpanTok != baseSpanTok,
		})
	}

	return &TraceReplayResult{
		TraceID:                trace.ID,
		Ontology:               trace.Ontology,
		Kind:                   trace.Kind,
		ProviderMode:           mode,
		BaselineModel:          trace.Model,
		CandidateModel:         usedModel,
		BaselinePromptVersion:  trace.PromptVersion,
		CandidatePromptVersion: candPromptTag,
		ReadOnlySandbox:        true,
		BaselineOutput:         baselineOutput,
		CandidateOutput:        candidateOutput,
		OutputUnifiedDiff:      buildSimpleUnifiedDiff(baselineOutput, candidateOutput),
		BaselineTokens:         baselineTokens,
		CandidateTokens:        candTokens,
		TotalTokenDelta:        candTokens - baselineTokens,
		BaselineDurationMS:     trace.TotalDurationMS,
		CandidateDurationMS:    candDurationMS,
		TotalDurationDeltaMS:   candDurationMS - trace.TotalDurationMS,
		BaselineCostCNY:        trace.CostCNY,
		CandidateCostCNY:       candCost,
		TotalCostDeltaCNY:      candCost - trace.CostCNY,
		SpanDiffs:              spanDiffs,
	}, nil
}

func formatTraceOutputText(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	if len(m) == 1 {
		if s, ok := m["answer"].(string); ok {
			return s
		}
		if s, ok := m["summary"].(string); ok {
			return s
		}
		if s, ok := m["text"].(string); ok {
			return s
		}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Sprint(m)
	}
	return string(raw)
}

func extractTracePromptText(t ExecutionTrace, spans []ExecutionSpan) string {
	for _, k := range []string{"prompt", "input", "message", "text"} {
		if s, ok := t.InputJSON[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	for _, sp := range spans {
		if sp.SpanKind == SpanKindPromptRender || sp.SpanKind == SpanKindLLMCall {
			for _, k := range []string{"prompt", "renderedPrompt", "input", "text"} {
				if s, ok := sp.InputJSON[k].(string); ok && strings.TrimSpace(s) != "" {
					return s
				}
			}
		}
	}
	raw, _ := json.Marshal(t.InputJSON)
	return string(raw)
}

func buildSimpleUnifiedDiff(before, after string) string {
	if before == after {
		return ""
	}
	a := strings.Split(strings.ReplaceAll(before, "\r\n", "\n"), "\n")
	b := strings.Split(strings.ReplaceAll(after, "\r\n", "\n"), "\n")
	var sb strings.Builder
	sb.WriteString("--- baseline\n+++ candidate\n")
	fmt.Fprintf(&sb, "@@ -1,%d +1,%d @@\n", len(a), len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			sb.WriteString(" " + a[i] + "\n")
			i++
			j++
		case i < len(a) && (j >= len(b) || !slices.Contains(b[j:], a[i])):
			sb.WriteString("-" + a[i] + "\n")
			i++
		case j < len(b):
			sb.WriteString("+" + b[j] + "\n")
			j++
		}
	}
	return sb.String()
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// ---------- HTTP Handlers ----------

func (h *Handler) listOntologyTraces(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont := strings.TrimSpace(chi.URLParam(r, "ont"))
	if ont == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_ONTOLOGY", "message": "ontology path parameter is required"})
		return
	}
	if writeDenied(w, caller.mayUse(ont), "") {
		return
	}
	if !h.enforceCompassOntology(w, r, caller, ont) {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	traces, err := h.Runtime.ListOntologyTraces(r.Context(), caller, ont, TraceFilter{
		Kind:         strings.TrimSpace(r.URL.Query().Get("kind")),
		SessionID:    strings.TrimSpace(r.URL.Query().Get("sessionId")),
		AgentType:    strings.TrimSpace(r.URL.Query().Get("agentType")),
		FunctionName: strings.TrimSpace(r.URL.Query().Get("functionName")),
		Status:       strings.TrimSpace(r.URL.Query().Get("status")),
		Limit:        limit,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "TRACES_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ontology": ont, "traces": traces})
}

func (h *Handler) getOntologyTrace(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont := strings.TrimSpace(chi.URLParam(r, "ont"))
	traceID := strings.TrimSpace(chi.URLParam(r, "traceId"))
	if ont == "" || traceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_REQUEST", "message": "ontology and traceId are required"})
		return
	}
	if writeDenied(w, caller.mayUse(ont), "") {
		return
	}
	if !h.enforceCompassOntology(w, r, caller, ont) {
		return
	}
	detail, err := h.Runtime.GetOntologyTrace(r.Context(), caller, ont, traceID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "TRACE_NOT_FOUND", "message": fmt.Sprintf("trace %q not found", traceID)})
			return
		}
		var le *LogicError
		if errors.As(err, &le) {
			writeJSON(w, le.Status, map[string]any{"errorCode": le.Code, "message": le.Message})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "TRACE_GET_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (h *Handler) replayOntologyTrace(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont := strings.TrimSpace(chi.URLParam(r, "ont"))
	traceID := strings.TrimSpace(chi.URLParam(r, "traceId"))
	if ont == "" || traceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_REQUEST", "message": "ontology and traceId are required"})
		return
	}
	if writeDenied(w, caller.mayUse(ont), "") {
		return
	}
	if !h.enforceCompassOntology(w, r, caller, ont) {
		return
	}
	var body TraceReplayRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
			return
		}
	}
	res, err := h.Runtime.ReplayOntologyTrace(r.Context(), caller, ont, traceID, body)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "TRACE_NOT_FOUND", "message": fmt.Sprintf("trace %q not found", traceID)})
			return
		}
		var le *LogicError
		if errors.As(err, &le) {
			writeJSON(w, le.Status, map[string]any{"errorCode": le.Code, "message": le.Message, "details": le.Details})
			return
		}
		var qe *QuotaExceededError
		if errors.As(err, &qe) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"errorCode": "AGENT_QUOTA_EXCEEDED", "message": qe.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "TRACE_REPLAY_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) enforceCompassOntology(w http.ResponseWriter, r *http.Request, caller Caller, ont string) bool {
	if h.Runtime == nil || h.Runtime.Compass == nil || strings.EqualFold(caller.Kind, "SERVICE") {
		return true
	}
	dec, err := h.Runtime.Compass.Evaluate(r.Context(), h.Runtime.compassSubject(caller), compassguard.KindOntology, ont, ont, "")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "COMPASS_EVAL_FAILED", "message": err.Error()})
		return false
	}
	if !dec.Allowed {
		status := dec.DenialStatus
		if status == 0 {
			status = http.StatusForbidden
		}
		writeJSON(w, status, map[string]any{"errorCode": dec.DenialCode, "message": dec.DenialMessage})
		return false
	}
	return true
}
