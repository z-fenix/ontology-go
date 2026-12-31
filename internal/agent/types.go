package agent

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// PermissionMode controls tool gating and CoW Scenario staging.
type PermissionMode string

const (
	ModePlan     PermissionMode = "plan"      // strictly read-only & scenario dry-run; blocks all mutations
	ModeDefault  PermissionMode = "default"   // read auto, writes staged in CoW Scenario / require approval
	ModeAutoSafe PermissionMode = "auto_safe" // safe exposed actions auto-run; destructive/requireHumanConfirmation/dev-write still require approval
)

// Surface identifies where an agent session originated.
type Surface string

const (
	SurfaceWebWorkbench Surface = "web_workbench"
	SurfaceWebConsole   Surface = "web_console"
	SurfaceWorkshop     Surface = "workshop"
	SurfaceCLI          Surface = "cli"
	SurfaceSubagent     Surface = "subagent"
	SurfaceAutomation   Surface = "automation" // autonomous runs
	SurfaceEvaluation   Surface = "evaluation" // cases of evaluation suites
)

// ToolDomain separates business-ontology tools from local developer workspace tools.
type ToolDomain string

const (
	DomainBusiness ToolDomain = "business"
	DomainDev      ToolDomain = "dev"
)

// SessionStatus tracks the persistent lifecycle of an agent session.
type SessionStatus string

const (
	SessionIdle                 SessionStatus = "IDLE"
	SessionRunning              SessionStatus = "RUNNING"
	SessionWaitingApproval      SessionStatus = "WAITING_APPROVAL"
	SessionWaitingClarification SessionStatus = "WAITING_CLARIFICATION"
	SessionAborted              SessionStatus = "ABORTED"
	SessionCompleted            SessionStatus = "COMPLETED"
	SessionFailed               SessionStatus = "FAILED"
)

// ApprovalKind classifies an async human-in-the-loop approval record.
type ApprovalKind string

const (
	ApprovalActionExecution ApprovalKind = "ACTION_EXECUTION"
	ApprovalScenarioPromote ApprovalKind = "SCENARIO_PROMOTE"
	ApprovalDevFileEdit     ApprovalKind = "DEV_FILE_EDIT"
	ApprovalDevBash         ApprovalKind = "DEV_BASH"
)

// ApprovalStatus tracks pending/decided approvals.
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "PENDING"
	ApprovalApproved ApprovalStatus = "APPROVED"
	ApprovalRejected ApprovalStatus = "REJECTED"
	ApprovalExpired  ApprovalStatus = "EXPIRED"
)

// Caller carries the authenticated caller identity forwarded to all ontology services.
type Caller struct {
	ID                 string
	OrgID              string
	Kind               string
	OnBehalfOf         string // for agents: the user the agent acts for
	Groups             []string
	Roles              []string
	Clearance          string
	Markings           []string
	DeclassifyMarkings []string
	Justification      string
	Purpose            string
	EmergencySessionID string
	Ontologies         []string // the only ontologies the caller's token covers; nil means all
	RawAuthHeader      string
	RawHeaders         http.Header
}

// HasGroup reports whether the caller belongs to group.
func (c Caller) HasGroup(group string) bool {
	for _, g := range c.Groups {
		if g == group {
			return true
		}
	}
	return false
}

// Headers returns an http.Header carrying the caller's exact identity for downstream calls.
func (c Caller) Headers(scenarioID string) http.Header {
	h := http.Header{}
	if c.RawAuthHeader != "" {
		h.Set("Authorization", c.RawAuthHeader)
	}
	if c.ID != "" {
		h.Set("X-Actor", c.ID)
	}
	if c.OrgID != "" {
		h.Set("X-Org-Id", c.OrgID)
	}
	if c.Kind != "" {
		h.Set("X-Actor-Kind", c.Kind)
	} else {
		h.Set("X-Actor-Kind", "USER")
	}
	if c.OnBehalfOf != "" {
		h.Set("X-On-Behalf-Of", c.OnBehalfOf)
	}
	if len(c.Groups) > 0 {
		h.Set("X-Actor-Groups", joinComma(c.Groups))
	}
	if len(c.Roles) > 0 {
		h.Set("X-Actor-Roles", joinComma(c.Roles))
	}
	if c.Clearance != "" {
		h.Set("X-Actor-Clearance", c.Clearance)
	}
	if len(c.Markings) > 0 {
		h.Set("X-Actor-Markings", joinComma(c.Markings))
	}
	if len(c.DeclassifyMarkings) > 0 {
		h.Set("X-Actor-Declassify-Markings", joinComma(c.DeclassifyMarkings))
	}
	if c.Justification != "" {
		h.Set("X-Onto-Justification", c.Justification)
	}
	if c.Purpose != "" {
		h.Set("X-Onto-Purpose", c.Purpose)
	}
	if c.EmergencySessionID != "" {
		h.Set("X-Emergency-Session-Id", c.EmergencySessionID)
	}
	if scenarioID != "" {
		h.Set("X-Onto-Scenario", scenarioID)
	}
	return h
}

// Session is one persistent multi-turn Agent conversation (top-level or subagent child).
type Session struct {
	OrgID                string                  `json:"orgId,omitempty"`
	SessionID            string                  `json:"sessionId"`
	ParentSessionID      string                  `json:"parentSessionId,omitempty"`
	ForkedFromSessionID  string                  `json:"forkedFromSessionId,omitempty"`
	ForkedAtSeq          int                     `json:"forkedAtSeq,omitempty"`
	Ontology             string                  `json:"ontology"`
	AgentType            string                  `json:"agentType,omitempty"`
	AgentVersion         int64                   `json:"agentVersion,omitempty"`
	CanaryToken          string                  `json:"-"`
	Tainted              bool                    `json:"tainted,omitempty"`
	TaintReason          string                  `json:"taintReason,omitempty"`
	TaskID               string                  `json:"taskId,omitempty"`
	ActorID              string                  `json:"actorId"`
	ActorGroups          []string                `json:"actorGroups,omitempty"`
	Markings             []string                `json:"markings,omitempty"`
	Surface              Surface                 `json:"surface"`
	ToolDomain           ToolDomain              `json:"toolDomain"`
	PermissionMode       PermissionMode          `json:"permissionMode"`
	SubagentRole         string                  `json:"subagentRole,omitempty"`
	DelegationChain      []string                `json:"delegationChain,omitempty"`
	EffectiveCaps        *spec.AgentCapabilities `json:"-"`
	MaxTurnsOverride     int                     `json:"-"`
	MaxCostCNYOverride   float64                 `json:"-"`
	ModelBindingID       string                  `json:"modelBindingId,omitempty"`
	ProviderName         string                  `json:"providerName,omitempty"`
	ModelName            string                  `json:"modelName,omitempty"`
	ActiveScenarioID     string                  `json:"activeScenarioId,omitempty"`
	ActivePurpose        string                  `json:"activePurpose,omitempty"`
	PendingClarification *PendingClarification   `json:"pendingClarification,omitempty"`
	Status               SessionStatus           `json:"status"`
	Title                string                  `json:"title"`
	TotalInputTokens     int64                   `json:"totalInputTokens"`
	TotalOutputTokens    int64                   `json:"totalOutputTokens"`
	TotalCacheReadTokens int64                   `json:"totalCacheReadTokens"`
	TotalCostCNY         float64                 `json:"totalCostCny"`
	CreatedAt            time.Time               `json:"createdAt"`
	UpdatedAt            time.Time               `json:"updatedAt"`
}

// answersQuestions reports whether somebody follows the session who can answer the agent. Nobody does in autonomous
// runs and evaluations, and a subagent only reports to the agent that called it.
func (s *Session) answersQuestions() bool {
	return s.ParentSessionID == "" && s.Surface != SurfaceAutomation && s.Surface != SurfaceEvaluation
}

// Turn represents one model-inference + tool-execution cycle inside a session.
type Turn struct {
	TurnID          string     `json:"turnId"`
	SessionID       string     `json:"sessionId"`
	TurnNumber      int        `json:"turnNumber"`
	Status          string     `json:"status"`
	Provider        string     `json:"provider"`
	Model           string     `json:"model"`
	Markings        []string   `json:"markings,omitempty"`
	InputTokens     int64      `json:"inputTokens"`
	OutputTokens    int64      `json:"outputTokens"`
	CacheReadTokens int64      `json:"cacheReadTokens"`
	CostCNY         float64    `json:"costCny"`
	ErrorMessage    string     `json:"errorMessage,omitempty"`
	StartedAt       time.Time  `json:"startedAt"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
}

// ScenarioKPIMetricSpec identifies one bound Workshop KPI metric to compare before/after a Scenario.
type ScenarioKPIMetricSpec struct {
	ID         string `json:"id"`
	Label      string `json:"label,omitempty"`
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	Op         string `json:"op"` // count | sum | avg | min | max
}

// ScenarioProposalMetricDelta captures one baseline vs CoW Scenario KPI delta.
type ScenarioProposalMetricDelta struct {
	MetricID      string   `json:"metricId"`
	Label         string   `json:"label"`
	ObjectType    string   `json:"objectType"`
	Property      string   `json:"property"`
	Op            string   `json:"op"`
	Baseline      float64  `json:"baseline"`
	ScenarioValue float64  `json:"scenarioValue"`
	Delta         float64  `json:"delta"`
	DeltaPercent  *float64 `json:"deltaPercent,omitempty"`
}

// ScenarioProposal is attached to Workshop Agent messages & SSE streams when write actions are
// staged into a Copy-on-Write Scenario sandbox instead of mutating production main.
type ScenarioProposal struct {
	ScenarioID   string                        `json:"scenarioId"`
	ScenarioName string                        `json:"scenarioName"`
	Status       string                        `json:"status"`
	StepCount    int                           `json:"stepCount"`
	EditSummary  map[string]int                `json:"editSummary"`
	ApprovalID   string                        `json:"approvalId,omitempty"`
	KPIDeltas    []ScenarioProposalMetricDelta `json:"kpiDeltas,omitempty"`
}

// MediaPayload carries a governed multimodal image or PDF block.
// DataBase64 is kept strictly in memory for provider encoding and stripped before DB persistence.
type MediaPayload struct {
	SourceKind      string   `json:"sourceKind,omitempty"` // mediaReference | attachment
	ObjectType      string   `json:"objectType,omitempty"`
	ObjectPK        string   `json:"objectPk,omitempty"`
	Property        string   `json:"property,omitempty"`
	MediaSet        string   `json:"mediaSet,omitempty"`
	DocumentID      string   `json:"documentId,omitempty"`
	AttachmentID    string   `json:"attachmentId,omitempty"`
	Filename        string   `json:"filename,omitempty"`
	MimeType        string   `json:"mimeType"`
	SizeBytes       int64    `json:"sizeBytes"`
	PageCount       int      `json:"pageCount,omitempty"`
	SHA256          string   `json:"sha256,omitempty"`
	Markings        []string `json:"markings,omitempty"`
	EstimatedTokens int64    `json:"estimatedTokens,omitempty"`
	DataBase64      string   `json:"dataBase64,omitempty"`
}

// RedactedCopy returns a persistence-safe copy with raw base64 media bytes cleared.
func (m MediaPayload) RedactedCopy() MediaPayload {
	cp := m
	cp.DataBase64 = ""
	if len(m.Markings) > 0 {
		cp.Markings = append([]string(nil), m.Markings...)
	}
	return cp
}

// StripMessageMediaBytes returns a deep copy of m with all inline base64 media bytes removed
// so persisted conversation messages never store raw image/PDF payloads.
func StripMessageMediaBytes(m Message) Message {
	cp := m
	if len(m.Content) == 0 {
		return cp
	}
	cp.Content = make([]ContentBlock, len(m.Content))
	for i, blk := range m.Content {
		cb := blk
		if blk.Media != nil {
			red := blk.Media.RedactedCopy()
			cb.Media = &red
		}
		if len(blk.ToolMedia) > 0 {
			cb.ToolMedia = make([]MediaPayload, len(blk.ToolMedia))
			for j, tm := range blk.ToolMedia {
				cb.ToolMedia[j] = tm.RedactedCopy()
			}
		}
		cp.Content[i] = cb
	}
	return cp
}

// ContentBlock represents a structured piece of a message (text, thinking, tool_use, tool_result, media, scenario_proposal).
type ContentBlock struct {
	Type                 string                `json:"type"` // text | thinking | tool_use | tool_result | media | scenario_proposal
	Text                 string                `json:"text,omitempty"`
	Thinking             string                `json:"thinking,omitempty"`
	Signature            string                `json:"signature,omitempty"`
	ToolUseID            string                `json:"toolUseId,omitempty"`
	ToolName             string                `json:"toolName,omitempty"`
	ToolInput            map[string]any        `json:"toolInput,omitempty"`
	ToolOutput           string                `json:"toolOutput,omitempty"`
	IsError              bool                  `json:"isError,omitempty"`
	SpillRef             string                `json:"spillRef,omitempty"`
	Media                *MediaPayload         `json:"media,omitempty"`
	ToolMedia            []MediaPayload        `json:"toolMedia,omitempty"`
	ScenarioProposal     *ScenarioProposal     `json:"scenarioProposal,omitempty"`
	CitationVerification *CitationVerification `json:"citationVerification,omitempty"`
}

// Message is one persisted conversation item ordered by Seq.
type Message struct {
	MessageID            string                `json:"messageId"`
	SessionID            string                `json:"sessionId"`
	TurnID               string                `json:"turnId,omitempty"`
	Seq                  int                   `json:"seq"`
	Role                 string                `json:"role"` // system | user | assistant | tool | compaction
	Content              []ContentBlock        `json:"content"`
	ScenarioProposal     *ScenarioProposal     `json:"scenarioProposal,omitempty"`
	CitationVerification *CitationVerification `json:"citationVerification,omitempty"`
	IsCompactionBoundary bool                  `json:"isCompactionBoundary,omitempty"`
	CreatedAt            time.Time             `json:"createdAt"`
}

// ToolCallRecord audits a single tool invocation inside a session.
type ToolCallRecord struct {
	CallID        string         `json:"callId"`
	SessionID     string         `json:"sessionId"`
	TurnID        string         `json:"turnId,omitempty"`
	ToolName      string         `json:"toolName"`
	Arguments     map[string]any `json:"arguments"`
	Decision      string         `json:"decision"` // AUTO_ALLOW | PENDING_APPROVAL | APPROVED | DENIED | BLOCKED_BY_HOOK | SCENARIO_STAGED
	Status        string         `json:"status"`   // PENDING | RUNNING | SUCCEEDED | FAILED | DENIED
	ResultSummary string         `json:"resultSummary,omitempty"`
	SpillRef      string         `json:"spillRef,omitempty"`
	DurationMs    int64          `json:"durationMs"`
	CreatedAt     time.Time      `json:"createdAt"`
}

// Approval is a persisted human-in-the-loop gate that supports same-role or cross-role async resolution.
type Approval struct {
	ApprovalID           string         `json:"approvalId"`
	SessionID            string         `json:"sessionId"`
	TurnID               string         `json:"turnId,omitempty"`
	CallID               string         `json:"callId,omitempty"`
	Ontology             string         `json:"ontology"`
	TaskID               string         `json:"taskId,omitempty"`
	RequesterID          string         `json:"requesterId"`
	RequiredApproverRole string         `json:"requiredApproverRole,omitempty"`
	Kind                 ApprovalKind   `json:"kind"`
	Title                string         `json:"title"`
	Summary              string         `json:"summary"`
	Payload              map[string]any `json:"payload"`
	Diff                 map[string]any `json:"diff,omitempty"`
	Status               ApprovalStatus `json:"status"`
	DecidedBy            string         `json:"decidedBy,omitempty"`
	DecisionNote         string         `json:"decisionNote,omitempty"`
	DecidedAt            *time.Time     `json:"decidedAt,omitempty"`
	CreatedAt            time.Time      `json:"createdAt"`
	// ExecutionStatus is what came of an approved request: SUCCEEDED, FAILED or WAITING_FOR_REQUESTER. It is empty for
	// requests that were not approved.
	ExecutionStatus string `json:"executionStatus,omitempty"`
	// ExecutionError says why an approved request could not be carried out.
	ExecutionError string `json:"executionError,omitempty"`
}

// What came of an approved request, besides waitingForRequester.
const (
	ExecutionSucceeded = "SUCCEEDED"
	ExecutionFailed    = "FAILED"
)

// setExecution derives what came of an approved request from the record of the tool call it was made for.
func (a *Approval) setExecution(callStatus, callSummary string) {
	if a.Status != ApprovalApproved {
		return
	}
	switch callStatus {
	case "PENDING":
		a.ExecutionStatus = waitingForRequester
	case ExecutionFailed:
		a.ExecutionStatus, a.ExecutionError = ExecutionFailed, callSummary
	case ExecutionSucceeded:
		a.ExecutionStatus = ExecutionSucceeded
	}
}

// StreamEvent is one persisted SSE event supporting Last-Event-ID resumable replay.
type StreamEvent struct {
	EventID   int64          `json:"eventId"`
	SessionID string         `json:"sessionId"`
	Type      string         `json:"type"`
	Payload   map[string]any `json:"payload"`
	CreatedAt time.Time      `json:"createdAt"`
}

// ToolSpill holds oversized (>12KB) raw tool outputs for paginated retrieval via tool_output_read.
type ToolSpill struct {
	SpillID    string    `json:"spillId"`
	SessionID  string    `json:"sessionId"`
	ToolName   string    `json:"toolName"`
	Content    string    `json:"content"`
	ByteLength int       `json:"byteLength"`
	CreatedAt  time.Time `json:"createdAt"`
}

// MemoryEntry is a user/ontology-scoped persisted preference or convention.
type MemoryEntry struct {
	UserID    string    `json:"userId"`
	Ontology  string    `json:"ontology"`
	Scope     string    `json:"scope"`
	Key       string    `json:"key"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ToolDef describes one tool exposed to the LLM provider.
type ToolDef struct {
	Name                     string         `json:"name"`
	Description              string         `json:"description"`
	InputSchema              map[string]any `json:"inputSchema"`
	ReadOnly                 bool           `json:"readOnly"`
	Destructive              bool           `json:"destructive,omitempty"`
	RequireHumanConfirmation bool           `json:"requireHumanConfirmation,omitempty"`
	ActionName               string         `json:"actionName,omitempty"`   // when backed by an ontology ActionType
	FunctionName             string         `json:"functionName,omitempty"` // when backed by an ontology FunctionType
	MCPServer                string         `json:"mcpServer,omitempty"`    // when backed by an external MCP server
	Category                 string         `json:"category,omitempty"`     // ontology | scenario | action | function | workbench | dev | mcp | meta
}

// Usage captures token accounting and estimated cost for a single provider call.
type Usage struct {
	InputTokens         int64   `json:"inputTokens"`
	OutputTokens        int64   `json:"outputTokens"`
	CacheCreationTokens int64   `json:"cacheCreationTokens,omitempty"`
	CacheReadTokens     int64   `json:"cacheReadTokens,omitempty"`
	CostCNY             float64 `json:"costCny"`
}

// ProviderRequest is the provider-agnostic input to Stream().
type ProviderRequest struct {
	SystemBlocks []SystemBlock
	Messages     []Message
	Tools        []ToolDef
	Model        string
	MaxTokens    int64
	Thinking     bool
	Temperature  *float64 // nil leaves it to the model
	// Context hints used by the built-in Deterministic Ontology Planner when no external LLM key is active.
	Ontology       string
	TaskID         string
	PermissionMode PermissionMode
	ActiveScenario string
	DataLevel      string
	DegradedReason string
}

// SystemBlock is a layered system prompt segment; CacheControl marks Anthropic ephemeral cache breakpoints.
type SystemBlock struct {
	Text         string
	CacheControl bool
}

// ProviderDelta is a live streaming event emitted by a Provider.
type ProviderDelta struct {
	Kind      string // text | thinking | tool_use_start | tool_use_delta
	Text      string
	ToolUseID string
	ToolName  string
}

// ProviderResponse is the accumulated assistant response from one model call.
type ProviderResponse struct {
	Provider   string
	Model      string
	StopReason string // end_turn | tool_use | max_tokens
	Blocks     []ContentBlock
	Usage      Usage
	// TemperatureUnused is set when the model takes no temperature, so that the one requested had no effect.
	TemperatureUnused bool
	// FailoverFrom records the primary provider:model when automatic failover succeeded on a backup model.
	FailoverFrom     string
	FailoverReason   string
	FailoverAttempts int
}

func joinComma(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
