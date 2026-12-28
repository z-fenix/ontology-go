package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// WorkflowNodeKind enumerates supported Agent Workflow DAG node types.
type WorkflowNodeKind string

const (
	WFNodeStart         WorkflowNodeKind = "START"
	WFNodeAgentStep     WorkflowNodeKind = "AGENT_STEP"
	WFNodeLogicFn       WorkflowNodeKind = "LOGIC_FN"
	WFNodeCondition     WorkflowNodeKind = "CONDITION"
	WFNodeParallel      WorkflowNodeKind = "PARALLEL"
	WFNodeHumanApproval WorkflowNodeKind = "HUMAN_APPROVAL"
	WFNodeActionExec    WorkflowNodeKind = "ACTION_EXEC"
)

// WorkflowPosition stores ReactFlow canvas coordinates.
type WorkflowPosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// WorkflowRetryPolicy configures per-node Temporal Activity retries and timeouts.
type WorkflowRetryPolicy struct {
	MaxAttempts        int     `json:"maxAttempts,omitempty"`
	InitialIntervalSec int     `json:"initialIntervalSec,omitempty"`
	BackoffCoefficient float64 `json:"backoffCoefficient,omitempty"`
	TimeoutSec         int     `json:"timeoutSec,omitempty"`
}

// WorkflowNodeConfig configures a single Agent Workflow DAG node.
type WorkflowNodeConfig struct {
	OutputKey   string               `json:"outputKey,omitempty"`
	RetryPolicy *WorkflowRetryPolicy `json:"retryPolicy,omitempty"`
	DelayMs     int                  `json:"delayMs,omitempty"` // optional bounded delay (<=30000ms) for durable crash-recovery tests

	// AGENT_STEP
	AgentType      string `json:"agentType,omitempty"`
	PromptTemplate string `json:"promptTemplate,omitempty"`
	SystemPrompt   string `json:"systemPrompt,omitempty"`
	Model          string `json:"model,omitempty"`
	SimulateError  bool   `json:"simulateError,omitempty"` // deterministic failure flag for retry testing

	// LOGIC_FN
	LogicFunction string         `json:"logicFunction,omitempty"`
	LogicParams   map[string]any `json:"logicParams,omitempty"`

	// CONDITION (e.g. "priority <= 2" or "triage.risk == HIGH" or field/op/value)
	Expression string `json:"expression,omitempty"`
	Field      string `json:"field,omitempty"`
	Op         string `json:"op,omitempty"`
	Value      string `json:"value,omitempty"`

	// HUMAN_APPROVAL
	ApprovalPrompt       string `json:"approvalPrompt,omitempty"`
	ApproverRole         string `json:"approverRole,omitempty"`
	ApprovalTimeoutHours int    `json:"approvalTimeoutHours,omitempty"`

	// ACTION_EXEC
	ActionType   string         `json:"actionType,omitempty"`
	ActionParams map[string]any `json:"actionParams,omitempty"`
	ValidateOnly bool           `json:"validateOnly,omitempty"`
}

// WorkflowNode is one vertex in an Agent Workflow DAG.
type WorkflowNode struct {
	ID       string             `json:"id"`
	Kind     WorkflowNodeKind   `json:"kind"`
	Label    string             `json:"label"`
	Position WorkflowPosition   `json:"position"`
	Config   WorkflowNodeConfig `json:"config"`
}

// WorkflowEdge connects upstream source node to downstream target node with optional branch routing.
type WorkflowEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
	Branch string `json:"branch,omitempty"` // "" (always) | "true" | "false" | "approved" | "rejected"
}

// WorkflowDef is a persisted declarative Agent Workflow DAG in agent.workflow_def.
type WorkflowDef struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"orgId"`
	Ontology      string         `json:"ontology"`
	APIName       string         `json:"apiName"`
	DisplayName   string         `json:"displayName"`
	Description   string         `json:"description,omitempty"`
	Nodes         []WorkflowNode `json:"nodes"`
	Edges         []WorkflowEdge `json:"edges"`
	DefaultInputs map[string]any `json:"defaultInputs,omitempty"`
	Status        string         `json:"status"` // ACTIVE | PAUSED | DRAFT
	CreatedBy     string         `json:"createdBy,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// WorkflowNodeState tracks execution status, outputs, retry count, and timing for one DAG node.
type WorkflowNodeState struct {
	NodeID     string           `json:"nodeId"`
	Kind       WorkflowNodeKind `json:"kind"`
	Label      string           `json:"label"`
	Status     string           `json:"status"` // PENDING | RUNNING | WAITING_APPROVAL | WAITING_FOR_REQUESTER | SUCCEEDED | FAILED | SKIPPED | REJECTED
	Attempts   int              `json:"attempts"`
	Output     any              `json:"output,omitempty"`
	Error      string           `json:"error,omitempty"`
	DurationMs int              `json:"durationMs"`
	StartedAt  *time.Time       `json:"startedAt,omitempty"`
	FinishedAt *time.Time       `json:"finishedAt,omitempty"`
}

// WorkflowRun records one persisted execution of a WorkflowDef, including Checkpoint pause/resume state.
type WorkflowRun struct {
	ID                    string                       `json:"id"`
	OrgID                 string                       `json:"orgId"`
	WorkflowID            string                       `json:"workflowId"`
	Ontology              string                       `json:"ontology"`
	WorkflowName          string                       `json:"workflowName"`
	Status                string                       `json:"status"` // RUNNING | WAITING_APPROVAL | WAITING_FOR_REQUESTER | SUCCEEDED | FAILED | CANCELLED
	ProviderMode          string                       `json:"providerMode"`
	Inputs                map[string]any               `json:"inputs"`
	ContextVars           map[string]any               `json:"contextVars"`
	NodeStates            map[string]WorkflowNodeState `json:"nodeStates"`
	PendingApprovalNodeID string                       `json:"pendingApprovalNodeId,omitempty"`
	CheckpointPayload     map[string]any               `json:"checkpointPayload,omitempty"`
	FinalOutput           map[string]any               `json:"finalOutput,omitempty"`
	ErrorMessage          string                       `json:"errorMessage,omitempty"`
	TriggeredBy           string                       `json:"triggeredBy,omitempty"` // the person accountable for the run
	StartedVia            string                       `json:"startedVia,omitempty"`  // the agent that started it for them, if any
	ResumedBy             string                       `json:"resumedBy,omitempty"`
	ExecutionEngine       string                       `json:"executionEngine,omitempty"` // TEMPORAL | INLINE
	TemporalWorkflowID    string                       `json:"temporalWorkflowId,omitempty"`
	TemporalRunID         string                       `json:"temporalRunId,omitempty"`
	StartedAt             time.Time                    `json:"startedAt"`
	UpdatedAt             time.Time                    `json:"updatedAt"`
	FinishedAt            *time.Time                   `json:"finishedAt,omitempty"`
}

// ApprovalSignalPayload carries a human approval decision into a suspended Temporal workflow.
type ApprovalSignalPayload struct {
	NodeID       string         `json:"nodeId"`
	Decision     string         `json:"decision"` // APPROVE | REJECT
	Comment      string         `json:"comment,omitempty"`
	ReviewedBy   string         `json:"reviewedBy"`
	ApproverRole string         `json:"approverRole,omitempty"`
	Overrides    map[string]any `json:"overrides,omitempty"`
}

// ContinueSignalPayload wakes a Temporal workflow waiting on external IdP requester sign-in.
type ContinueSignalPayload struct {
	ResumedBy string `json:"resumedBy"`
}

// RetryStepSignalPayload asks a failed Temporal workflow to retry a specific failed node.
type RetryStepSignalPayload struct {
	NodeID    string         `json:"nodeId"`
	ResumedBy string         `json:"resumedBy"`
	Overrides map[string]any `json:"overrides,omitempty"`
}

// WorkflowDispatcher bridges Runtime workflow operations to Temporal (internal/agent/temporalwf).
type WorkflowDispatcher interface {
	StartRun(ctx context.Context, run *WorkflowRun) (workflowID, runID string, err error)
	SignalApproval(ctx context.Context, workflowID, runID string, sig ApprovalSignalPayload) error
	SignalContinue(ctx context.Context, workflowID, runID string, sig ContinueSignalPayload) error
	SignalRetryStep(ctx context.Context, workflowID, runID string, sig RetryStepSignalPayload) error
	CancelRun(ctx context.Context, workflowID, runID string) error
}

// ErrTemporalNotConfigured is returned when RequireTemporal is enabled and no Temporal runner is attached.
var ErrTemporalNotConfigured = errors.New("TEMPORAL_NOT_CONFIGURED: Temporal workflow runner is not configured (set ONTO_TEMPORAL_HOSTPORT)")

// WorkflowStore persists WorkflowDefs and WorkflowRuns with strict multi-tenant isolation.
type WorkflowStore interface {
	ListWorkflowDefs(ctx context.Context, ontology string) ([]WorkflowDef, error)
	GetWorkflowDef(ctx context.Context, id string) (*WorkflowDef, error)
	UpsertWorkflowDef(ctx context.Context, def WorkflowDef) (*WorkflowDef, error)
	DeleteWorkflowDef(ctx context.Context, id string) error

	CreateWorkflowRun(ctx context.Context, run WorkflowRun) (*WorkflowRun, error)
	// UpdateWorkflowRun replaces a run as a whole. That is for a run that only the caller works on; see ModifyWorkflowRun.
	UpdateWorkflowRun(ctx context.Context, run WorkflowRun) (*WorkflowRun, error)
	// ModifyWorkflowRun applies change to the current state of a run and stores the result, while nobody else can write
	// the run. Parallel steps, decisions and cancellations of a durable run meet there. If change fails, nothing is
	// stored. It must be quick and must not use the store.
	ModifyWorkflowRun(ctx context.Context, id string, change func(run *WorkflowRun) error) (*WorkflowRun, error)
	GetWorkflowRun(ctx context.Context, id string) (*WorkflowRun, error)
	ListWorkflowRuns(ctx context.Context, filter WorkflowRunFilter, limit int) ([]WorkflowRun, error)
	// ClaimWorkflowRun moves a run from one status to RUNNING. It returns false if the run does not have that status
	// any more, because somebody else continues it.
	ClaimWorkflowRun(ctx context.Context, id, from string) (bool, error)
}

// WorkflowRunFilter selects runs; empty fields match all.
type WorkflowRunFilter struct {
	Ontology, WorkflowID, Status, TriggeredBy string
}

// waitingForRequester is the status of a run, and of its step, that goes on when whoever started the run is back.
const waitingForRequester = "WAITING_FOR_REQUESTER"

var ErrWorkflowNotFound = errors.New("workflow not found")

// ValidateWorkflowDAG verifies node IDs, supported kinds, edge integrity, and acyclic topology (Kahn sort).
func ValidateWorkflowDAG(def *WorkflowDef) ([]string, error) {
	if def == nil {
		return nil, errors.New("workflow definition is required")
	}
	if strings.TrimSpace(def.APIName) == "" {
		return nil, errors.New("workflow apiName is required")
	}
	if len(def.Nodes) == 0 {
		return nil, errors.New("workflow must contain at least one node")
	}
	byID := make(map[string]WorkflowNode, len(def.Nodes))
	inDeg := make(map[string]int, len(def.Nodes))
	adj := make(map[string][]string, len(def.Nodes))
	for _, n := range def.Nodes {
		if strings.TrimSpace(n.ID) == "" {
			return nil, errors.New("every workflow node must have a non-empty id")
		}
		if _, dup := byID[n.ID]; dup {
			return nil, fmt.Errorf("duplicate workflow node id %q", n.ID)
		}
		switch n.Kind {
		case WFNodeStart, WFNodeAgentStep, WFNodeLogicFn, WFNodeCondition, WFNodeParallel, WFNodeHumanApproval, WFNodeActionExec:
		default:
			return nil, fmt.Errorf("unsupported workflow node kind %q on node %q", n.Kind, n.ID)
		}
		byID[n.ID] = n
		inDeg[n.ID] = 0
	}
	for _, e := range def.Edges {
		if _, ok := byID[e.Source]; !ok {
			return nil, fmt.Errorf("edge %q references unknown source node %q", e.ID, e.Source)
		}
		if _, ok := byID[e.Target]; !ok {
			return nil, fmt.Errorf("edge %q references unknown target node %q", e.ID, e.Target)
		}
		if e.Source == e.Target {
			return nil, fmt.Errorf("self-loop edge on node %q is forbidden", e.Source)
		}
		adj[e.Source] = append(adj[e.Source], e.Target)
		inDeg[e.Target]++
	}
	queue := []string{}
	for _, n := range def.Nodes {
		if inDeg[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	order := make([]string, 0, len(def.Nodes))
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		order = append(order, cur)
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if len(order) != len(def.Nodes) {
		return nil, errors.New("workflow DAG contains a cycle")
	}
	return order, nil
}

// StartWorkflowRun initializes and executes a WorkflowDef until completion, failure, or HUMAN_APPROVAL checkpoint.
func (rt *Runtime) StartWorkflowRun(
	ctx context.Context,
	caller Caller,
	def *WorkflowDef,
	inputs map[string]any,
	providerMode string,
) (*WorkflowRun, error) {
	if rt.Workflows == nil {
		return nil, errors.New("workflow store is not configured")
	}
	if err := caller.mayUse(def.Ontology); err != nil {
		return nil, err
	}
	if _, err := ValidateWorkflowDAG(def); err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(providerMode))
	if mode == "" {
		mode = ProviderModeLive
	}
	mergedInputs := map[string]any{}
	for k, v := range def.DefaultInputs {
		mergedInputs[k] = v
	}
	for k, v := range inputs {
		mergedInputs[k] = v
	}
	nodeStates := make(map[string]WorkflowNodeState, len(def.Nodes))
	for _, n := range def.Nodes {
		nodeStates[n.ID] = WorkflowNodeState{
			NodeID: n.ID,
			Kind:   n.Kind,
			Label:  n.Label,
			Status: "PENDING",
		}
	}
	ctxVars := map[string]any{"inputs": mergedInputs}
	for k, v := range mergedInputs {
		ctxVars[k] = v
	}
	now := time.Now().UTC()
	engine := "INLINE"
	if rt.WorkflowRunner != nil || rt.Config.RequireTemporal {
		engine = "TEMPORAL"
	}
	if rt.WorkflowRunner == nil && rt.Config.RequireTemporal {
		return nil, ErrTemporalNotConfigured
	}
	runID := "wfrun_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	run := WorkflowRun{
		ID:              runID,
		OrgID:           tenant.OrgFrom(ctx),
		WorkflowID:      def.ID,
		Ontology:        def.Ontology,
		WorkflowName:    def.APIName,
		Status:          "RUNNING",
		ProviderMode:    mode,
		Inputs:          mergedInputs,
		ContextVars:     ctxVars,
		NodeStates:      nodeStates,
		TriggeredBy:     caller.person(),
		ExecutionEngine: engine,
		StartedAt:       now,
		UpdatedAt:       now,
	}
	if engine == "TEMPORAL" {
		run.TemporalWorkflowID = "agent-wf:" + runID
	}
	if caller.OnBehalfOf != "" {
		run.StartedVia = caller.ID
	}
	created, err := rt.Workflows.CreateWorkflowRun(ctx, run)
	if err != nil {
		return nil, err
	}
	if rt.WorkflowRunner != nil {
		// Cache caller in local memory only (never serialized into Temporal history).
		rt.keepCaller(workflowCallerKey(created.ID), caller)
		wfID, tRunID, err := rt.WorkflowRunner.StartRun(ctx, created)
		if err != nil {
			_, _ = rt.Workflows.ModifyWorkflowRun(ctx, created.ID, func(run *WorkflowRun) error {
				fin := time.Now().UTC()
				run.Status = "FAILED"
				run.ErrorMessage = "failed to dispatch Temporal workflow: " + err.Error()
				run.FinishedAt = &fin
				return nil
			})
			return nil, err
		}
		_, _ = rt.Workflows.ModifyWorkflowRun(ctx, created.ID, func(run *WorkflowRun) error { // which may be under way
			run.TemporalWorkflowID, run.TemporalRunID = wfID, tRunID
			return nil
		})
		return rt.waitBrieflyForWorkflowState(ctx, created.ID, nil), nil
	}
	return rt.advanceWorkflowRun(ctx, &runIdentity{caller: caller}, def, created)
}

const (
	workflowPickupWait = 5 * time.Second // for the worker to act on a signal
	workflowSettleWait = 1200 * time.Millisecond
)

// movedOn reports whether a run went on since before was read.
func (run *WorkflowRun) movedOn(before *WorkflowRun) bool {
	attempts := func(r *WorkflowRun) (n int) {
		for _, st := range r.NodeStates {
			n += st.Attempts
		}
		return n
	}
	return run.Status != before.Status || run.PendingApprovalNodeID != before.PendingApprovalNodeID || attempts(run) > attempts(before)
}

// waitBrieflyForWorkflowState returns a run once it stops, or as it is after a short while. A run that has just been
// signalled still has the state of before until its worker acts on the signal, which is not worth reporting.
func (rt *Runtime) waitBrieflyForWorkflowState(ctx context.Context, runID string, before *WorkflowRun) *WorkflowRun {
	settle, pickup := time.Now().Add(workflowSettleWait), time.Now().Add(workflowPickupWait)
	for {
		latest, err := rt.Workflows.GetWorkflowRun(ctx, runID)
		if err == nil && latest != nil {
			if before != nil && latest.movedOn(before) {
				before, settle = nil, time.Now().Add(workflowSettleWait)
			}
			if before == nil && (latest.Status != "RUNNING" || time.Now().After(settle)) || time.Now().After(pickup) {
				return latest
			}
		}
		select {
		case <-ctx.Done():
			if latest, err := rt.Workflows.GetWorkflowRun(ctx, runID); err == nil {
				return latest
			}
			return nil
		case <-time.After(60 * time.Millisecond):
		}
	}
}

// ResumeWorkflowRun approves or rejects a WAITING_APPROVAL checkpoint and continues executing downstream nodes
// as whoever started the run. See authorizeCheckpoint for who may decide.
func (rt *Runtime) ResumeWorkflowRun(
	ctx context.Context,
	caller Caller,
	runID, decision, comment string,
	overrides map[string]any,
) (*WorkflowRun, error) {
	if rt.Workflows == nil {
		return nil, errors.New("workflow store is not configured")
	}
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	notWaiting := func(run *WorkflowRun) error {
		return fmt.Errorf("workflow run %q is in status %q (not WAITING_APPROVAL)", runID, run.Status)
	}
	if run.Status != "WAITING_APPROVAL" || run.PendingApprovalNodeID == "" {
		return nil, notWaiting(run)
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return nil, err
	}

	nodeID := run.PendingApprovalNodeID
	dec := strings.ToUpper(strings.TrimSpace(decision))
	if dec != "APPROVE" && dec != "REJECT" {
		return nil, fmt.Errorf("decision must be APPROVE or REJECT; got %q", decision)
	}
	role := strArg(run.CheckpointPayload, "approverRole")
	if err := rt.authorizeCheckpoint(caller, run, def, role, dec == "APPROVE", len(overrides) > 0); err != nil {
		return nil, err
	}
	trimmedComment := strings.TrimSpace(comment)
	commentRunes := utf8.RuneCountInString(trimmedComment)
	if commentRunes > 500 {
		return nil, fmt.Errorf("COMMENT_TOO_LONG: approval comment must not exceed 500 characters (got %d)", commentRunes)
	}
	isRequester := caller.ID == run.TriggeredBy || caller.person() == run.TriggeredBy
	if dec == "REJECT" && !isRequester && commentRunes == 0 {
		return nil, errors.New("REJECTION_COMMENT_REQUIRED: rejection comment is required")
	}
	comment = trimmedComment
	if run.ExecutionEngine == "TEMPORAL" && rt.WorkflowRunner != nil && run.TemporalWorkflowID != "" {
		// Record the approval decision in DB first so requester-token minting verifies approval.
		if _, err := rt.Workflows.ModifyWorkflowRun(ctx, run.ID, func(run *WorkflowRun) error {
			if run.Status != "WAITING_APPROVAL" || run.PendingApprovalNodeID != nodeID { // somebody else decided meanwhile
				return notWaiting(run)
			}
			now := time.Now().UTC()
			st := run.NodeStates[nodeID]
			st.FinishedAt = &now
			if st.StartedAt != nil {
				st.DurationMs = int(now.Sub(*st.StartedAt).Milliseconds())
			}
			st.Output = map[string]any{
				"decision":         dec,
				"comment":          strings.TrimSpace(comment),
				"reviewedBy":       caller.ID,
				"reviewedAt":       now.Format(time.RFC3339),
				"approverRole":     role,
				"definitionDigest": strArg(run.CheckpointPayload, "definitionDigest"),
			}
			run.NodeStates[nodeID] = st
			return nil
		}); err != nil {
			return nil, err
		}
		if err := rt.WorkflowRunner.SignalApproval(ctx, run.TemporalWorkflowID, run.TemporalRunID, ApprovalSignalPayload{
			NodeID:       nodeID,
			Decision:     dec,
			Comment:      strings.TrimSpace(comment),
			ReviewedBy:   caller.ID,
			ApproverRole: role,
			Overrides:    overrides,
		}); err != nil {
			return nil, fmt.Errorf("signal Temporal workflow approval: %w", err)
		}
		rt.notifyWorkflowApprovalDecided(ctx, run, nodeID, caller.ID, dec, comment)
		return rt.waitBrieflyForWorkflowState(ctx, run.ID, run), nil
	}
	who := &runIdentity{caller: rt.takeCaller(workflowCallerKey(run.ID), caller, run.starter(ctx))}
	now := time.Now().UTC()
	st := run.NodeStates[nodeID]
	st.FinishedAt = &now
	if st.StartedAt != nil {
		st.DurationMs = int(now.Sub(*st.StartedAt).Milliseconds())
	}
	st.Output = map[string]any{
		"decision":   dec,
		"comment":    strings.TrimSpace(comment),
		"reviewedBy": caller.ID,
		"reviewedAt": now.Format(time.RFC3339),

		"approverRole":     role,
		"definitionDigest": strArg(run.CheckpointPayload, "definitionDigest"),
	}
	if who.caller.ID != caller.ID {
		// The decision is stored before anything is carried out: it is what the identity service issues a token of the
		// starter for. Until the run gets further it still waits, so that a restart leaves it as it was.
		who.renew = func(ctx context.Context) (string, error) {
			return rt.RequesterTokens.Header(ctx, auth.ApprovalOfWorkflow, run.ID)
		}
		decided := *run
		decided.NodeStates = maps.Clone(run.NodeStates)
		decided.NodeStates[nodeID] = st
		if _, err := rt.Workflows.UpdateWorkflowRun(ctx, decided); err != nil {
			return nil, err
		}
	}
	if run.ContextVars == nil {
		run.ContextVars = map[string]any{}
	}
	for k, v := range overrides {
		run.ContextVars[k] = v
	}
	run.ContextVars[nodeID] = st.Output
	run.ContextVars["approvalDecision"] = dec
	run.ContextVars["approvalComment"] = strings.TrimSpace(comment)
	run.ResumedBy = caller.ID
	run.PendingApprovalNodeID = ""
	run.CheckpointPayload = nil
	rt.notifyWorkflowApprovalDecided(ctx, run, nodeID, caller.ID, dec, comment)

	if dec == "REJECT" {
		st.Status = "REJECTED"
		run.NodeStates[nodeID] = st
		// Check if there is an explicit "rejected" edge; otherwise cancel run cleanly.
		hasRejectedBranch := false
		for _, e := range def.Edges {
			if e.Source == nodeID && strings.EqualFold(e.Branch, "rejected") {
				hasRejectedBranch = true
				break
			}
		}
		if !hasRejectedBranch {
			run.Status = "CANCELLED"
			metrics.CountAgentWorkflowRun("CANCELLED")
			run.ErrorMessage = "Rejected at approval checkpoint " + nodeID
			if comment != "" {
				run.ErrorMessage += ": " + comment
			}
			run.FinishedAt = &now
			run.FinalOutput = map[string]any{"status": "CANCELLED", "rejectedBy": caller.ID, "comment": comment}
			return rt.Workflows.UpdateWorkflowRun(ctx, *run)
		}
		run.Status = "RUNNING"
		return rt.advanceWorkflowRun(ctx, who, def, run)
	}

	st.Status = "SUCCEEDED"
	run.NodeStates[nodeID] = st
	run.Status = "RUNNING"
	return rt.advanceWorkflowRun(ctx, who, def, run)
}

// RetryWorkflowStep resets a FAILED step (and its unexecuted downstream nodes) and resumes execution. See
// authorizeRetry for who may retry and what may change.
func (rt *Runtime) RetryWorkflowStep(
	ctx context.Context,
	caller Caller,
	runID, nodeID string,
	overrides map[string]any,
) (*WorkflowRun, error) {
	if rt.Workflows == nil {
		return nil, errors.New("workflow store is not configured")
	}
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return nil, err
	}
	if err := rt.authorizeRetry(caller, run, def, len(overrides) > 0); err != nil {
		return nil, err
	}
	targetID := strings.TrimSpace(nodeID)
	if targetID == "" {
		for id, st := range run.NodeStates {
			if st.Status == "FAILED" {
				targetID = id
				break
			}
		}
	}
	if targetID == "" {
		return nil, errors.New("no failed node found to retry")
	}
	st, ok := run.NodeStates[targetID]
	if !ok {
		return nil, fmt.Errorf("node %q not found in workflow run %q", targetID, runID)
	}
	if run.Status != "FAILED" || st.Status != "FAILED" {
		return nil, fmt.Errorf("node %q is %s in a run that is %s; only a failed step can be retried", targetID, st.Status, run.Status)
	}
	if run.ExecutionEngine == "TEMPORAL" && rt.WorkflowRunner != nil && run.TemporalWorkflowID != "" {
		rt.keepCaller(workflowCallerKey(run.ID), caller)
		if err := rt.WorkflowRunner.SignalRetryStep(ctx, run.TemporalWorkflowID, run.TemporalRunID, RetryStepSignalPayload{
			NodeID:    targetID,
			ResumedBy: caller.ID,
			Overrides: overrides,
		}); err != nil {
			return nil, fmt.Errorf("signal Temporal workflow retry: %w", err)
		}
		return rt.waitBrieflyForWorkflowState(ctx, run.ID, run), nil
	}
	// Reset target node to PENDING while preserving Attempts counter and disabling simulateError override.
	st.Status = "PENDING"
	st.Error = ""
	st.FinishedAt = nil
	run.NodeStates[targetID] = st
	if run.ContextVars == nil {
		run.ContextVars = map[string]any{}
	}
	for k, v := range overrides {
		run.ContextVars[k] = v
	}
	run.ContextVars["_retried_"+targetID] = true
	run.Status = "RUNNING"
	run.ErrorMessage = ""
	run.FinishedAt = nil
	run.ResumedBy = caller.ID
	return rt.advanceWorkflowRun(ctx, &runIdentity{caller: caller}, def, run)
}

// ContinueWorkflowRun goes on with a run that waits for whoever started it, with the credentials of their request. A
// run that does not wait any more is returned as it is, so that several open pages may ask.
func (rt *Runtime) ContinueWorkflowRun(ctx context.Context, caller Caller, runID string) (*WorkflowRun, error) {
	if rt.Workflows == nil {
		return nil, errors.New("workflow store is not configured")
	}
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return nil, err
	}
	denied := rt.authorizeRetry(caller, run, def, false)
	if denied != nil && !errors.Is(denied, errWorkflowChanged) {
		return nil, denied
	}
	if run.Status != waitingForRequester {
		return run, nil
	}
	if run.ExecutionEngine == "TEMPORAL" && rt.WorkflowRunner != nil && run.TemporalWorkflowID != "" {
		if denied != nil {
			_ = rt.WorkflowRunner.CancelRun(ctx, run.TemporalWorkflowID, run.TemporalRunID)
			return rt.Workflows.ModifyWorkflowRun(ctx, run.ID, func(run *WorkflowRun) error {
				now := time.Now().UTC()
				run.Status, run.ErrorMessage, run.FinishedAt = "FAILED", errWorkflowChanged.Message, &now
				return nil
			})
		}
		rt.keepCaller(workflowCallerKey(run.ID), caller)
		if err := rt.WorkflowRunner.SignalContinue(ctx, run.TemporalWorkflowID, run.TemporalRunID, ContinueSignalPayload{
			ResumedBy: caller.ID,
		}); err != nil {
			return nil, fmt.Errorf("signal Temporal workflow continue: %w", err)
		}
		return rt.waitBrieflyForWorkflowState(ctx, run.ID, run), nil
	}
	claimed, err := rt.Workflows.ClaimWorkflowRun(ctx, run.ID, waitingForRequester)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return rt.Workflows.GetWorkflowRun(ctx, runID)
	}
	ctx = context.WithoutCancel(ctx) // the run goes on when the page that asked is closed
	run.ResumedBy = caller.ID
	if denied != nil { // it can never go on
		now := time.Now().UTC()
		run.Status, run.ErrorMessage, run.FinishedAt = "FAILED", errWorkflowChanged.Message, &now
		return rt.Workflows.UpdateWorkflowRun(ctx, *run)
	}
	run.Status, run.ErrorMessage = "RUNNING", ""
	return rt.advanceWorkflowRun(ctx, &runIdentity{caller: caller}, def, run)
}

// CancelWorkflowRun cancels a RUNNING, WAITING_APPROVAL, or WAITING_FOR_REQUESTER workflow run
// (signaling Temporal cancellation when durable) and records CANCELLED status.
func (rt *Runtime) CancelWorkflowRun(ctx context.Context, caller Caller, runID string) (*WorkflowRun, error) {
	if rt.Workflows == nil {
		return nil, errors.New("workflow store is not configured")
	}
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if !rt.mayCancelRun(caller, run) {
		return nil, forbidden("cannot cancel run %s started by another user", runID)
	}
	if run.Status == "SUCCEEDED" || run.Status == "CANCELLED" {
		return run, nil
	}
	if run.ExecutionEngine == "TEMPORAL" && rt.WorkflowRunner != nil && run.TemporalWorkflowID != "" {
		_ = rt.WorkflowRunner.CancelRun(ctx, run.TemporalWorkflowID, run.TemporalRunID)
	}
	run, err = rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		if run.Status == "SUCCEEDED" { // it finished meanwhile
			return nil
		}
		now := time.Now().UTC()
		run.Status = "CANCELLED"
		run.ErrorMessage = "Cancelled by " + caller.ID
		run.PendingApprovalNodeID = ""
		run.CheckpointPayload = nil
		run.FinishedAt = &now
		return nil
	})
	if err == nil && run.Status == "CANCELLED" {
		metrics.CountAgentWorkflowRun("CANCELLED")
	}
	return run, err
}

// NodeActivityOutcome is the compact, JWT-free result returned by one Temporal node activity.
type NodeActivityOutcome struct {
	NodeID              string `json:"nodeId"`
	Status              string `json:"status"` // SUCCEEDED | SKIPPED | WAITING_FOR_REQUESTER | FAILED
	Skipped             bool   `json:"skipped,omitempty"`
	WaitingForRequester bool   `json:"waitingForRequester,omitempty"`
	Error               string `json:"error,omitempty"`
}

// WorkflowPlanSnapshot carries the minimal DAG structure required by the deterministic Temporal workflow.
type WorkflowPlanSnapshot struct {
	Def   WorkflowDef `json:"def"`
	Order []string    `json:"order"`
}

// LoadWorkflowPlanActivity loads the WorkflowDef and topological order for a durable Temporal workflow.
func (rt *Runtime) LoadWorkflowPlanActivity(ctx context.Context, runID string) (*WorkflowPlanSnapshot, error) {
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return nil, err
	}
	order, err := ValidateWorkflowDAG(def)
	if err != nil {
		return nil, err
	}
	return &WorkflowPlanSnapshot{Def: *def, Order: order}, nil
}

// ExecuteWorkflowNodeActivity executes one DAG node inside a Temporal Activity, keeping all credentials
// strictly out of Temporal history by minting short-lived requester tokens via IAM when needed.
func (rt *Runtime) ExecuteWorkflowNodeActivity(ctx context.Context, runID, nodeID string) (*NodeActivityOutcome, error) {
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return nil, err
	}
	var node WorkflowNode
	found := false
	for _, n := range def.Nodes {
		if n.ID == nodeID {
			node = n
			found = true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("workflow node %q not found", nodeID)
	}

	var done *NodeActivityOutcome // without doing anything
	started := time.Now().UTC()
	run, err = rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		cur := run.NodeStates[nodeID]
		switch {
		case cur.Status == "SUCCEEDED" || cur.Status == "SKIPPED" || cur.Status == "REJECTED":
			done = &NodeActivityOutcome{NodeID: nodeID, Status: cur.Status, Skipped: cur.Status == "SKIPPED"}
			return nil
		case !hasActiveEdge(def, run, nodeID):
			cur.Status = "SKIPPED"
			done = &NodeActivityOutcome{NodeID: nodeID, Status: "SKIPPED", Skipped: true}
		default:
			cur.Status = "RUNNING"
			cur.Attempts++
			cur.StartedAt = &started
			cur.Error = ""
		}
		run.NodeStates[nodeID] = cur
		if run.Status == waitingForRequester && !run.hasStep(waitingForRequester) { // the starter is back
			run.Status, run.ErrorMessage = "RUNNING", ""
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if done != nil {
		return done, nil
	}

	who := &runIdentity{
		caller: rt.takeCaller(workflowCallerKey(run.ID), Caller{}, run.starter(ctx)),
		renew: func(c context.Context) (string, error) {
			return rt.RequesterTokens.Header(c, auth.ApprovalOfWorkflow, run.ID)
		},
	}
	// Preserve caller in memory for subsequent activities in the same fast burst.
	if who.known().RawAuthHeader != "" {
		rt.keepCaller(workflowCallerKey(run.ID), who.known())
	}

	ctxSnap := cloneMap(run.ContextVars)
	var out any
	caller, execErr := rt.nodeCaller(ctx, who, def, run, node)
	if execErr == nil {
		out, execErr = rt.execWorkflowNode(ctx, caller, def, run, node, ctxSnap)
	}
	finished := time.Now().UTC()
	durMs := int(finished.Sub(started).Milliseconds())

	// merge records how the step ended, next to what parallel steps recorded in the meantime.
	merge := func(status string, record func(run *WorkflowRun, st *WorkflowNodeState)) (*WorkflowRun, error) {
		return rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
			st := run.NodeStates[nodeID]
			st.Status, st.Error = status, ""
			st.StartedAt, st.FinishedAt, st.DurationMs = &started, &finished, durMs
			if execErr != nil {
				st.Error = execErr.Error()
			}
			record(run, &st)
			run.NodeStates[nodeID] = st
			return nil
		})
	}
	if errors.Is(execErr, errWaitForRequester) {
		told := false // about a parallel step
		stopped, err := merge(waitingForRequester, func(run *WorkflowRun, _ *WorkflowNodeState) {
			told = run.Status == waitingForRequester
			run.Status = waitingForRequester
			run.ErrorMessage = execErr.Error()
		})
		if err != nil {
			return nil, err
		}
		if !told {
			rt.notifyWorkflowStopped(ctx, stopped)
		}
		return &NodeActivityOutcome{NodeID: nodeID, Status: waitingForRequester, WaitingForRequester: true, Error: execErr.Error()}, nil
	}
	if execErr != nil {
		_, _ = merge("FAILED", func(*WorkflowRun, *WorkflowNodeState) {})
		return nil, execErr
	}
	if _, err := merge("SUCCEEDED", func(run *WorkflowRun, st *WorkflowNodeState) {
		st.Output = out
		outKey := strings.TrimSpace(node.Config.OutputKey)
		if outKey == "" {
			outKey = node.ID
		}
		run.setContext(outKey, out)
		run.setContext(node.ID, out)
	}); err != nil {
		return nil, err
	}
	return &NodeActivityOutcome{NodeID: nodeID, Status: "SUCCEEDED"}, nil
}

// hasActiveEdge reports whether a step is to be carried out: it is the first one, or one of the steps before it leads to it.
func hasActiveEdge(def *WorkflowDef, run *WorkflowRun, nodeID string) bool {
	first := true
	for _, e := range def.Edges {
		if e.Target != nodeID {
			continue
		}
		first = false
		srcSt := run.NodeStates[e.Source]
		if srcSt.Status == "SKIPPED" || srcSt.Status == "FAILED" {
			continue
		}
		if e.Branch == "" {
			if srcSt.Status == "SUCCEEDED" {
				return true
			}
			continue
		}
		branch := strings.ToLower(strings.TrimSpace(e.Branch))
		switch srcSt.Kind {
		case WFNodeCondition:
			if m, ok := srcSt.Output.(map[string]any); ok {
				matched, _ := m["matched"].(bool)
				if (branch == "true" && matched) || (branch == "false" && !matched) {
					return true
				}
			}
		case WFNodeHumanApproval:
			if (branch == "approved" && srcSt.Status == "SUCCEEDED") || (branch == "rejected" && srcSt.Status == "REJECTED") {
				return true
			}
		}
	}
	return first
}

// hasStep reports whether a step of the run has the given status.
func (run *WorkflowRun) hasStep(status string) bool {
	for _, st := range run.NodeStates {
		if st.Status == status {
			return true
		}
	}
	return false
}

func (run *WorkflowRun) setContext(name string, value any) {
	if run.ContextVars == nil {
		run.ContextVars = map[string]any{}
	}
	run.ContextVars[name] = value
}

// PauseWorkflowForApprovalActivity persists WAITING_APPROVAL checkpoint state for a Temporal workflow.
func (rt *Runtime) PauseWorkflowForApprovalActivity(ctx context.Context, runID, nodeID string) error {
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return err
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return err
	}
	var node WorkflowNode
	for _, n := range def.Nodes {
		if n.ID == nodeID {
			node = n
			break
		}
	}
	var prompt string
	run, err = rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		now := time.Now().UTC()
		ctxSnap := cloneMap(run.ContextVars)
		prompt = interpolateTemplate(node.Config.ApprovalPrompt, ctxSnap)
		if prompt == "" {
			prompt = fmt.Sprintf("Approve checkpoint %q before continuing workflow %s", node.Label, def.APIName)
		}
		st := run.NodeStates[nodeID]
		st.Status = "WAITING_APPROVAL"
		st.StartedAt = &now
		st.Output = map[string]any{"prompt": prompt, "approverRole": node.Config.ApproverRole}
		run.NodeStates[nodeID] = st
		run.Status = "WAITING_APPROVAL"
		run.PendingApprovalNodeID = nodeID
		run.CheckpointPayload = map[string]any{
			"nodeId":           nodeID,
			"label":            node.Label,
			"prompt":           prompt,
			"approverRole":     node.Config.ApproverRole,
			"pausedAt":         now.Format(time.RFC3339),
			"context":          ctxSnap,
			"definitionDigest": workflowDigest(def),
		}
		return nil
	})
	if err != nil {
		return err
	}
	metrics.CountAgentWorkflowRun("WAITING_APPROVAL")
	rt.notifyWorkflowApprovalRequested(ctx, run, node, prompt)
	return nil
}

// ApplyApprovalDecisionActivity applies an approval Signal decision and returns whether the run should terminate (cancelled).
func (rt *Runtime) ApplyApprovalDecisionActivity(ctx context.Context, runID string, sig ApprovalSignalPayload) (cancelled bool, err error) {
	run, err := rt.Workflows.GetWorkflowRun(ctx, runID)
	if err != nil {
		return false, err
	}
	def, err := rt.Workflows.GetWorkflowDef(ctx, run.WorkflowID)
	if err != nil {
		return false, err
	}
	_, err = rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		now := time.Now().UTC()
		st := run.NodeStates[sig.NodeID]
		st.FinishedAt = &now
		if st.StartedAt != nil {
			st.DurationMs = int(now.Sub(*st.StartedAt).Milliseconds())
		}
		st.Output = map[string]any{
			"decision":         sig.Decision,
			"comment":          sig.Comment,
			"reviewedBy":       sig.ReviewedBy,
			"reviewedAt":       now.Format(time.RFC3339),
			"approverRole":     sig.ApproverRole,
			"definitionDigest": workflowDigest(def),
		}
		for k, v := range sig.Overrides {
			run.setContext(k, v)
		}
		run.setContext(sig.NodeID, st.Output)
		run.setContext("approvalDecision", sig.Decision)
		run.setContext("approvalComment", sig.Comment)
		run.ResumedBy = sig.ReviewedBy
		run.PendingApprovalNodeID = ""
		run.CheckpointPayload = nil
		run.Status = "RUNNING"
		st.Status = "SUCCEEDED"
		if sig.Decision == "REJECT" {
			st.Status = "REJECTED"
			cancelled = !slices.ContainsFunc(def.Edges, func(e WorkflowEdge) bool {
				return e.Source == sig.NodeID && strings.EqualFold(e.Branch, "rejected")
			})
		}
		run.NodeStates[sig.NodeID] = st
		if cancelled {
			run.Status = "CANCELLED"
			run.ErrorMessage = "Rejected at approval checkpoint " + sig.NodeID
			if sig.Comment != "" {
				run.ErrorMessage += ": " + sig.Comment
			}
			run.FinishedAt = &now
			run.FinalOutput = map[string]any{"status": "CANCELLED", "rejectedBy": sig.ReviewedBy, "comment": sig.Comment}
		}
		return nil
	})
	if err == nil && cancelled {
		metrics.CountAgentWorkflowRun("CANCELLED")
	}
	return cancelled, err
}

// MarkWorkflowNodeFailedActivity persists a terminal node failure while waiting for a retry-step Signal.
func (rt *Runtime) MarkWorkflowNodeFailedActivity(ctx context.Context, runID, nodeID, errMsg string) error {
	run, err := rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		now := time.Now().UTC()
		st := run.NodeStates[nodeID]
		st.Status = "FAILED"
		st.Error = errMsg
		st.FinishedAt = &now
		run.NodeStates[nodeID] = st
		run.Status = "FAILED"
		run.ErrorMessage = fmt.Sprintf("node %q failed: %s", nodeID, errMsg)
		run.FinishedAt = &now
		return nil
	})
	if err == nil {
		metrics.CountAgentWorkflowRun("FAILED")
		rt.notifyWorkflowStopped(ctx, run)
	}
	return err
}

// PrepareRetryNodeActivity resets a failed node upon receiving a retry-step Temporal Signal.
func (rt *Runtime) PrepareRetryNodeActivity(ctx context.Context, runID string, sig RetryStepSignalPayload) error {
	_, err := rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		st := run.NodeStates[sig.NodeID]
		st.Status = "PENDING"
		st.Error = ""
		st.FinishedAt = nil
		run.NodeStates[sig.NodeID] = st
		for k, v := range sig.Overrides {
			run.setContext(k, v)
		}
		run.setContext("_retried_"+sig.NodeID, true)
		run.Status = "RUNNING"
		run.ErrorMessage = ""
		run.FinishedAt = nil
		run.ResumedBy = sig.ResumedBy
		return nil
	})
	return err
}

// FinalizeWorkflowRunActivity marks a Temporal workflow run SUCCEEDED or CANCELLED and collects FinalOutput.
func (rt *Runtime) FinalizeWorkflowRunActivity(ctx context.Context, runID, status, errMsg string) error {
	_, err := rt.Workflows.ModifyWorkflowRun(ctx, runID, func(run *WorkflowRun) error {
		now := time.Now().UTC()
		run.Status = status
		run.ErrorMessage = errMsg
		run.PendingApprovalNodeID = ""
		run.CheckpointPayload = nil
		run.FinishedAt = &now
		if status == "SUCCEEDED" {
			finalOut := map[string]any{}
			for id, st := range run.NodeStates {
				if st.Status == "SUCCEEDED" && st.Output != nil {
					finalOut[id] = st.Output
				}
			}
			run.FinalOutput = finalOut
		}
		return nil
	})
	if err == nil {
		metrics.CountAgentWorkflowRun(status)
	}
	return err
}

// advanceWorkflowRun carries out the steps of a run that are due, and tells whoever started it when they are needed.
func (rt *Runtime) advanceWorkflowRun(ctx context.Context, who *runIdentity, def *WorkflowDef, run *WorkflowRun) (*WorkflowRun, error) {
	stopped, err := rt.carryOutDueSteps(ctx, who, def, run)
	if err == nil {
		rt.notifyWorkflowStopped(ctx, stopped)
	}
	return stopped, err
}

func (rt *Runtime) carryOutDueSteps(ctx context.Context, who *runIdentity, def *WorkflowDef, run *WorkflowRun) (*WorkflowRun, error) {
	order, err := ValidateWorkflowDAG(def)
	if err != nil {
		return nil, err
	}
	nodeByID := make(map[string]WorkflowNode, len(def.Nodes))
	for _, n := range def.Nodes {
		nodeByID[n.ID] = n
	}
	inEdges := make(map[string][]WorkflowEdge, len(def.Nodes))
	outEdges := make(map[string][]WorkflowEdge, len(def.Nodes))
	for _, e := range def.Edges {
		inEdges[e.Target] = append(inEdges[e.Target], e)
		outEdges[e.Source] = append(outEdges[e.Source], e)
	}

	var mu sync.Mutex

	edgeActive := func(e WorkflowEdge) bool {
		srcSt := run.NodeStates[e.Source]
		if srcSt.Status == "SKIPPED" || srcSt.Status == "FAILED" {
			return false
		}
		if e.Branch == "" {
			return srcSt.Status == "SUCCEEDED"
		}
		branch := strings.ToLower(strings.TrimSpace(e.Branch))
		if srcSt.Kind == WFNodeCondition {
			if m, ok := srcSt.Output.(map[string]any); ok {
				matched, _ := m["matched"].(bool)
				if branch == "true" {
					return matched
				}
				if branch == "false" {
					return !matched
				}
			}
			return false
		}
		if srcSt.Kind == WFNodeHumanApproval {
			if branch == "approved" {
				return srcSt.Status == "SUCCEEDED"
			}
			if branch == "rejected" {
				return srcSt.Status == "REJECTED"
			}
		}
		return srcSt.Status == "SUCCEEDED"
	}

	shouldSkipNode := func(nodeID string) bool {
		ins := inEdges[nodeID]
		if len(ins) == 0 {
			return false
		}
		anyActive := false
		for _, e := range ins {
			if edgeActive(e) {
				anyActive = true
				break
			}
		}
		return !anyActive
	}

	executeOne := func(node WorkflowNode) (paused bool, failed bool) {
		mu.Lock()
		cur := run.NodeStates[node.ID]
		if cur.Status == "SUCCEEDED" || cur.Status == "SKIPPED" || cur.Status == "REJECTED" {
			mu.Unlock()
			return false, false
		}
		if shouldSkipNode(node.ID) {
			cur.Status = "SKIPPED"
			run.NodeStates[node.ID] = cur
			mu.Unlock()
			return false, false
		}
		started := time.Now().UTC()
		cur.Status = "RUNNING"
		cur.Attempts++
		cur.StartedAt = &started
		cur.Error = ""
		run.NodeStates[node.ID] = cur
		ctxSnap := cloneMap(run.ContextVars)
		mu.Unlock()

		if node.Kind == WFNodeHumanApproval {
			prompt := interpolateTemplate(node.Config.ApprovalPrompt, ctxSnap)
			if prompt == "" {
				prompt = fmt.Sprintf("Approve checkpoint %q before continuing workflow %s", node.Label, def.APIName)
			}
			mu.Lock()
			cur.Status = "WAITING_APPROVAL"
			cur.Output = map[string]any{"prompt": prompt, "approverRole": node.Config.ApproverRole}
			run.NodeStates[node.ID] = cur
			run.Status = "WAITING_APPROVAL"
			metrics.CountAgentWorkflowRun("WAITING_APPROVAL")
			run.PendingApprovalNodeID = node.ID
			run.CheckpointPayload = map[string]any{
				"nodeId":       node.ID,
				"label":        node.Label,
				"prompt":       prompt,
				"approverRole": node.Config.ApproverRole,
				"pausedAt":     started.Format(time.RFC3339),
				"context":      ctxSnap,

				"definitionDigest": workflowDigest(def),
			}
			mu.Unlock()
			rt.keepCaller(workflowCallerKey(run.ID), who.known())
			rt.notifyWorkflowApprovalRequested(ctx, run, node, prompt)
			return true, false
		}

		var out any
		caller, execErr := rt.nodeCaller(ctx, who, def, run, node)
		if execErr == nil {
			out, execErr = rt.execWorkflowNode(ctx, caller, def, run, node, ctxSnap)
		}
		finished := time.Now().UTC()
		durMs := int(finished.Sub(started).Milliseconds())

		mu.Lock()
		defer mu.Unlock()
		cur = run.NodeStates[node.ID]
		if errors.Is(execErr, errWaitForRequester) {
			cur.Status, cur.Error = waitingForRequester, execErr.Error()
			cur.Attempts-- // it did not start
			run.NodeStates[node.ID] = cur
			if run.Status != "FAILED" { // a parallel step may have
				run.Status, run.ErrorMessage = waitingForRequester, execErr.Error()
			}
			return true, false
		}
		cur.FinishedAt = &finished
		cur.DurationMs = durMs
		if execErr != nil {
			cur.Status = "FAILED"
			cur.Error = execErr.Error()
			run.NodeStates[node.ID] = cur
			run.Status = "FAILED"
			metrics.CountAgentWorkflowRun("FAILED")
			run.ErrorMessage = fmt.Sprintf("node %q (%s) failed: %v", node.ID, node.Kind, execErr)
			run.FinishedAt = &finished
			return false, true
		}
		cur.Status = "SUCCEEDED"
		cur.Output = out
		run.NodeStates[node.ID] = cur
		outKey := strings.TrimSpace(node.Config.OutputKey)
		if outKey == "" {
			outKey = node.ID
		}
		run.ContextVars[outKey] = out
		run.ContextVars[node.ID] = out
		return false, false
	}

	// Walk DAG in topological order; whenever a PARALLEL node completes, execute its immediate fan-out targets concurrently!
	executedParallelTargets := map[string]bool{}
	for _, nodeID := range order {
		if executedParallelTargets[nodeID] {
			continue
		}
		node := nodeByID[nodeID]
		paused, failed := executeOne(node)
		if paused || failed {
			return rt.Workflows.UpdateWorkflowRun(ctx, *run)
		}

		if node.Kind == WFNodeParallel && run.NodeStates[node.ID].Status == "SUCCEEDED" {
			targets := []WorkflowNode{}
			for _, e := range outEdges[node.ID] {
				if e.Branch == "" {
					if tn, ok := nodeByID[e.Target]; ok && tn.Kind != WFNodeHumanApproval {
						targets = append(targets, tn)
					}
				}
			}
			if len(targets) > 1 {
				var wg sync.WaitGroup
				var anyPaused, anyFailed bool
				var flagMu sync.Mutex
				for _, tn := range targets {
					executedParallelTargets[tn.ID] = true
					wg.Add(1)
					go func(target WorkflowNode) {
						defer wg.Done()
						p, f := executeOne(target)
						flagMu.Lock()
						if p {
							anyPaused = true
						}
						if f {
							anyFailed = true
						}
						flagMu.Unlock()
					}(tn)
				}
				wg.Wait()
				// Record parallel aggregate summary under the PARALLEL node output.
				mu.Lock()
				agg := map[string]any{}
				for _, tn := range targets {
					agg[tn.ID] = run.NodeStates[tn.ID].Output
				}
				run.ContextVars[node.ID+"_branches"] = agg
				mu.Unlock()
				if anyPaused || anyFailed {
					return rt.Workflows.UpdateWorkflowRun(ctx, *run)
				}
			}
		}
	}

	finished := time.Now().UTC()
	run.Status = "SUCCEEDED"
	metrics.CountAgentWorkflowRun("SUCCEEDED")
	run.FinishedAt = &finished
	run.ErrorMessage = ""
	finalOut := map[string]any{}
	for _, id := range order {
		st := run.NodeStates[id]
		if st.Status == "SUCCEEDED" && st.Output != nil {
			finalOut[id] = st.Output
		}
	}
	run.FinalOutput = finalOut
	return rt.Workflows.UpdateWorkflowRun(ctx, *run)
}

func (rt *Runtime) execWorkflowNode(
	ctx context.Context,
	caller Caller,
	def *WorkflowDef,
	run *WorkflowRun,
	node WorkflowNode,
	ctxVars map[string]any,
) (any, error) {
	// Optional bounded delay (e.g. for deterministic durable crash-recovery tests).
	if node.Config.DelayMs > 0 {
		delay := node.Config.DelayMs
		if delay > 30000 {
			delay = 30000
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(delay) * time.Millisecond):
		}
	}

	// Support deterministic first-attempt failure simulation for retry verification.
	if node.Config.SimulateError && ctxVars["_retried_"+node.ID] != true {
		return nil, errors.New("simulated transient step error (retryable via /retry-step)")
	}

	switch node.Kind {
	case WFNodeStart:
		return map[string]any{
			"startedAt": time.Now().UTC().Format(time.RFC3339),
			"inputs":    run.Inputs,
		}, nil

	case WFNodeParallel:
		return map[string]any{
			"fanout":    true,
			"startedAt": time.Now().UTC().Format(time.RFC3339),
		}, nil

	case WFNodeCondition:
		matched, detail := evaluateWorkflowCondition(node.Config, ctxVars)
		return map[string]any{
			"matched":    matched,
			"expression": detail,
		}, nil

	case WFNodeAgentStep:
		prompt := interpolateTemplate(node.Config.PromptTemplate, ctxVars)
		if strings.TrimSpace(prompt) == "" {
			prompt = fmt.Sprintf("Analyze workflow inputs for %s (%s)", def.APIName, node.Label)
		}
		// Resolve optional versioned AgentType contract (inherits system prompt, model, and prompt injection guardrails).
		sys := strings.TrimSpace(node.Config.SystemPrompt)
		modelPref := strings.TrimSpace(node.Config.Model)
		guardCfg := DefaultGuardrailConfig()
		if agName := strings.TrimSpace(node.Config.AgentType); agName != "" {
			if ont, oerr := rt.resolveOntologyVersion(ctx, def.Ontology, 0); oerr == nil && ont != nil {
				if ag := ont.AgentTypes[agName]; ag != nil {
					if sys == "" && strings.TrimSpace(ag.SystemPrompt) != "" {
						sys = ag.SystemPrompt
					}
					if modelPref == "" && ag.Model != nil {
						modelPref = ag.Model.Name
					}
					guardCfg = ag.Guardrails
				}
			}
		}
		if strings.ToUpper(strings.TrimSpace(guardCfg.DirectInjection)) != "OFF" {
			if det := DetectDirectInjection(prompt); det.Matched {
				actionTaken := SecActionBlocked
				if strings.EqualFold(guardCfg.DirectInjection, "AUDIT") {
					actionTaken = SecActionAudited
				}
				rt.recordSecurityEvent(ctx, SecurityEvent{
					OrgID:           tenant.OrgFrom(ctx),
					Ontology:        def.Ontology,
					AgentType:       node.Config.AgentType,
					ActorID:         caller.ID,
					Category:        SecCatDirectInjection,
					Severity:        det.Severity,
					ActionTaken:     actionTaken,
					DetectorRule:    det.Rule,
					SourceTool:      "workflow:" + node.ID,
					ExcerptRedacted: det.Excerpt,
				})
				if actionTaken == SecActionBlocked {
					return nil, &PromptInjectionBlockedError{Rule: det.Rule, Severity: det.Severity, Excerpt: det.Excerpt}
				}
			}
		}
		if run.ProviderMode == ProviderModeReplay {
			replayOut := map[string]any{
				"providerMode": ProviderModeReplay,
				"agentType":    node.Config.AgentType,
				"model":        "workflow-replay-v1",
				"prompt":       prompt,
				"summary":      fmt.Sprintf("[Replay Agent Step · %s] Evaluated: %s", node.Label, truncateString(prompt, 160)),
				"riskLevel":    inferReplayRisk(ctxVars),
				"recommended":  true,
			}
			rt.recordExecutionTrace(ctx, ExecutionTrace{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        def.Ontology,
				Kind:            TraceKindWorkflowStep,
				SessionID:       run.ID,
				AgentType:       node.Config.AgentType,
				FunctionName:    node.ID,
				ProviderMode:    ProviderModeReplay,
				Model:           "workflow-replay-v1",
				ActorID:         caller.ID,
				Markings:        caller.Markings,
				InputJSON:       map[string]any{"workflowId": def.ID, "nodeId": node.ID, "prompt": prompt},
				OutputJSON:      replayOut,
				Status:          "SUCCEEDED",
				TotalDurationMS: 1,
			}, []ExecutionSpan{
				{SpanKind: SpanKindPromptRender, Name: node.ID + "_prompt_render", InputJSON: map[string]any{"prompt": prompt}, DurationMS: 1, Status: "SUCCEEDED"},
				{SpanKind: SpanKindLLMCall, Name: "replay/workflow-replay-v1", OutputJSON: replayOut, DurationMS: 1, Status: "SUCCEEDED"},
			})
			return replayOut, nil
		}
		// Live LLM provider execution (strict error if unconfigured — never silently fall back to Planner!).
		if rt.Providers == nil || (rt.Providers.OpenAI == nil && rt.Providers.Anthropic == nil) {
			return nil, errors.New("LLM_PROVIDER_NOT_CONFIGURED: no live LLM provider is configured (set ONTO_OPENAI_API_KEY / ONTO_ANTHROPIC_API_KEY, or opt in with X-AI-Provider-Mode: replay)")
		}
		var prov Provider
		if strings.HasPrefix(strings.ToLower(modelPref), "claude") && rt.Providers.Anthropic != nil {
			prov = rt.Providers.Anthropic
		} else if rt.Providers.OpenAI != nil {
			prov = rt.Providers.OpenAI
		} else {
			prov = rt.Providers.Anthropic
		}
		model := modelPref
		if model == "" {
			model = prov.DefaultModel()
		}
		if sys == "" {
			sys = "You are an enterprise Ontology workflow step agent. Be concise and factual."
		}
		llmStart := time.Now()
		resp, err := prov.Stream(ctx, ProviderRequest{
			Model:        model,
			SystemBlocks: []SystemBlock{{Text: sys}},
			Messages: []Message{
				{Role: "user", Content: []ContentBlock{{Type: "text", Text: prompt}}},
			},
			MaxTokens: 1024,
		}, nil)
		metrics.ObserveAgentLLM(prov.Name(), ProviderModeLive, err, time.Since(llmStart))
		if err != nil {
			return nil, err
		}
		var textParts []string
		for _, blk := range resp.Blocks {
			if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
				textParts = append(textParts, blk.Text)
			}
		}
		stepOut := map[string]any{
			"providerMode": ProviderModeLive,
			"provider":     resp.Provider,
			"model":        resp.Model,
			"summary":      strings.Join(textParts, "\n"),
			"inputTokens":  resp.Usage.InputTokens,
			"outputTokens": resp.Usage.OutputTokens,
		}
		durMS := max64(1, time.Since(llmStart).Milliseconds())
		rt.recordExecutionTrace(ctx, ExecutionTrace{
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        def.Ontology,
			Kind:            TraceKindWorkflowStep,
			SessionID:       run.ID,
			AgentType:       node.Config.AgentType,
			FunctionName:    node.ID,
			ProviderMode:    ProviderModeLive,
			Model:           firstNonEmptyStr(resp.Model, model),
			ActorID:         caller.ID,
			Markings:        caller.Markings,
			InputJSON:       map[string]any{"workflowId": def.ID, "nodeId": node.ID, "prompt": prompt},
			OutputJSON:      stepOut,
			Status:          "SUCCEEDED",
			TotalDurationMS: durMS,
			InputTokens:     resp.Usage.InputTokens,
			OutputTokens:    resp.Usage.OutputTokens,
			CostCNY:         resp.Usage.CostCNY,
		}, []ExecutionSpan{
			{SpanKind: SpanKindPromptRender, Name: node.ID + "_prompt_render", InputJSON: map[string]any{"prompt": prompt}, DurationMS: 1, Status: "SUCCEEDED"},
			{
				SpanKind: SpanKindLLMCall, Name: prov.Name() + "/" + firstNonEmptyStr(resp.Model, model),
				OutputJSON: stepOut, DurationMS: durMS, InputTokens: resp.Usage.InputTokens,
				OutputTokens: resp.Usage.OutputTokens, CostCNY: resp.Usage.CostCNY, Status: "SUCCEEDED",
			},
		})
		return stepOut, nil

	case WFNodeLogicFn:
		fnName := strings.TrimSpace(node.Config.LogicFunction)
		if fnName == "" {
			return nil, errors.New("LOGIC_FN node requires config.logicFunction")
		}
		params := interpolateMap(node.Config.LogicParams, ctxVars)
		res, err := rt.ExecuteLogic(ctx, caller, LogicExecuteRequest{
			Ontology:     def.Ontology,
			FunctionName: fnName,
			Parameters:   params,
			ProviderMode: run.ProviderMode,
			Model:        node.Config.Model,
		})
		if err != nil {
			return nil, err
		}
		out := map[string]any{
			"function":     fnName,
			"providerMode": res.ProviderMode,
			"output":       res.Output,
			"toolTrace":    res.ToolTrace,
		}
		if res.TemperatureUnused {
			out["temperatureUnused"] = true
		}
		return out, nil

	case WFNodeActionExec:
		actionType := strings.TrimSpace(node.Config.ActionType)
		if actionType == "" {
			return nil, errors.New("ACTION_EXEC node requires config.actionType")
		}
		actionBase := strings.TrimRight(strings.TrimSpace(rt.Config.ActionURL), "/")
		if actionBase == "" {
			return nil, errors.New("ONTO_ACTION_URL is not configured on agent-service; ACTION_EXEC must invoke standard action-service")
		}
		params := interpolateMap(node.Config.ActionParams, ctxVars)
		verb := "apply"
		if node.Config.ValidateOnly {
			verb = "validate"
		}
		endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/actions/%s/%s",
			actionBase, url.PathEscape(def.Ontology), url.PathEscape(actionType), verb)
		bodyBytes, _ := json.Marshal(map[string]any{"parameters": params})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Idempotency-Key", fmt.Sprintf("wf-%s-%s", run.ID, node.ID))
		if caller.RawAuthHeader != "" {
			req.Header.Set("Authorization", caller.RawAuthHeader)
		} else {
			req.Header.Set("X-Actor", caller.ID)
			req.Header.Set("X-Org-Id", caller.OrgID)
			if len(caller.Groups) > 0 {
				req.Header.Set("X-Actor-Groups", strings.Join(caller.Groups, ","))
			}
			if len(caller.Roles) > 0 {
				req.Header.Set("X-Actor-Roles", strings.Join(caller.Roles, ","))
			}
			if len(caller.Markings) > 0 {
				req.Header.Set("X-Actor-Markings", strings.Join(caller.Markings, ","))
			}
		}
		client := rt.Config.HTTPClient
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("call action-service: %w", err)
		}
		defer resp.Body.Close()
		rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("action-service HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
		}
		var parsed map[string]any
		_ = json.Unmarshal(rawResp, &parsed)
		return map[string]any{
			"actionType":   actionType,
			"validateOnly": node.Config.ValidateOnly,
			"result":       parsed,
		}, nil

	default:
		return nil, fmt.Errorf("unsupported workflow node kind %q", node.Kind)
	}
}

var reTemplateVar = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_.-]+)\s*\}\}`)

func lookupNestedVar(vars map[string]any, path string) (any, bool) {
	parts := strings.Split(strings.TrimSpace(path), ".")
	var cur any = vars
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, exists := m[part]
		if !exists {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

func interpolateTemplate(tmpl string, vars map[string]any) string {
	return reTemplateVar.ReplaceAllStringFunc(tmpl, func(m string) string {
		sub := reTemplateVar.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		val, ok := lookupNestedVar(vars, sub[1])
		if !ok || val == nil {
			return ""
		}
		switch tv := val.(type) {
		case string:
			return tv
		default:
			b, err := json.Marshal(tv)
			if err != nil {
				return fmt.Sprint(tv)
			}
			return string(b)
		}
	})
}

func interpolateMap(in map[string]any, vars map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		if s, ok := v.(string); ok {
			// Preserve exact typed value when the entire string is a single {{var}} reference.
			trimmed := strings.TrimSpace(s)
			if sub := reTemplateVar.FindStringSubmatch(trimmed); len(sub) == 2 && sub[0] == trimmed {
				if resolved, found := lookupNestedVar(vars, sub[1]); found {
					out[k] = resolved
					continue
				}
			}
			out[k] = interpolateTemplate(s, vars)
		} else {
			out[k] = v
		}
	}
	return out
}

func evaluateWorkflowCondition(cfg WorkflowNodeConfig, vars map[string]any) (bool, string) {
	field := strings.TrimSpace(cfg.Field)
	op := strings.ToLower(strings.TrimSpace(cfg.Op))
	want := strings.TrimSpace(cfg.Value)
	expr := strings.TrimSpace(cfg.Expression)

	if field == "" && expr != "" {
		// Parse simple expression "a.b == HIGH" / "priority <= 2" / "summary contains leak"
		for _, sym := range []string{"==", "!=", ">=", "<=", ">", "<", " contains "} {
			if idx := strings.Index(expr, sym); idx > 0 {
				field = strings.TrimSpace(expr[:idx])
				want = strings.Trim(strings.TrimSpace(expr[idx+len(sym):]), `"'`)
				switch strings.TrimSpace(sym) {
				case "==":
					op = "eq"
				case "!=":
					op = "neq"
				case ">=":
					op = "gte"
				case "<=":
					op = "lte"
				case ">":
					op = "gt"
				case "<":
					op = "lt"
				case "contains":
					op = "contains"
				}
				break
			}
		}
	}
	if field == "" {
		return true, expr
	}
	actual, ok := lookupNestedVar(vars, field)
	if !ok {
		return op == "is_null" || op == "neq", fmt.Sprintf("%s %s %s (missing)", field, op, want)
	}
	actualStr := strings.TrimSpace(fmt.Sprint(actual))
	actualNum, aNumOK := parseAnyFloat(actual)
	wantNum, wNumOK := strconv.ParseFloat(want, 64)
	detail := fmt.Sprintf("%s (%s) %s %s", field, actualStr, op, want)

	switch op {
	case "eq", "==":
		if aNumOK && wNumOK == nil {
			return actualNum == wantNum, detail
		}
		return strings.EqualFold(actualStr, want), detail
	case "neq", "!=":
		if aNumOK && wNumOK == nil {
			return actualNum != wantNum, detail
		}
		return !strings.EqualFold(actualStr, want), detail
	case "gt", ">":
		return aNumOK && wNumOK == nil && actualNum > wantNum, detail
	case "gte", ">=":
		return aNumOK && wNumOK == nil && actualNum >= wantNum, detail
	case "lt", "<":
		return aNumOK && wNumOK == nil && actualNum < wantNum, detail
	case "lte", "<=":
		return aNumOK && wNumOK == nil && actualNum <= wantNum, detail
	case "contains":
		return strings.Contains(strings.ToLower(actualStr), strings.ToLower(want)), detail
	case "not_null":
		return actualStr != "", detail
	case "is_null":
		return actualStr == "", detail
	default:
		return strings.EqualFold(actualStr, want), detail
	}
}

func parseAnyFloat(v any) (float64, bool) {
	switch tv := v.(type) {
	case float64:
		return tv, true
	case int:
		return float64(tv), true
	case int64:
		return float64(tv), true
	case json.Number:
		f, err := tv.Float64()
		return f, err == nil
	default:
		f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
		return f, err == nil
	}
}

func inferReplayRisk(vars map[string]any) string {
	if p, ok := lookupNestedVar(vars, "priority"); ok {
		if f, fok := parseAnyFloat(p); fok && f <= 2 {
			return "HIGH"
		}
	}
	return "MEDIUM"
}

func cloneMap(in map[string]any) map[string]any {
	b, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func truncateString(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// ============================================================================
// HTTP Handlers mounted under /api/v1/agent/workflows*
// ============================================================================

func (h *Handler) listWorkflowDefs(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusOK, map[string]any{"workflows": []WorkflowDef{}})
		return
	}
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	list, err := h.Runtime.Workflows.ListWorkflowDefs(r.Context(), ont)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_LIST_FAILED", "message": err.Error()})
		return
	}
	if h.Runtime.Compass != nil && !strings.EqualFold(caller.Kind, "SERVICE") {
		if snap, serr := h.Runtime.Compass.LoadSnapshot(r.Context(), compassguard.KindAgentWorkflow); serr == nil {
			subj := h.Runtime.compassSubject(caller)
			filtered := make([]WorkflowDef, 0, len(list))
			for _, d := range list {
				if snap.Evaluate(subj, compassguard.KindAgentWorkflow, d.Ontology, d.ID, d.APIName).Allowed {
					filtered = append(filtered, d)
				}
			}
			list = filtered
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": list})
}

func (h *Handler) upsertWorkflowDef(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "WORKFLOWS_UNAVAILABLE", "message": "workflow store unavailable"})
		return
	}
	var def WorkflowDef
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&def); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if strings.TrimSpace(def.Ontology) == "" {
		def.Ontology = "mro"
	}
	if _, err := ValidateWorkflowDAG(&def); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_WORKFLOW_DAG", "message": err.Error()})
		return
	}
	old, err := h.Runtime.editableWorkflow(r.Context(), caller, &def)
	if err != nil {
		if !writeDenied(w, err, "FORBIDDEN") {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_SAVE_FAILED", "message": err.Error()})
		}
		return
	}
	def.CreatedBy = caller.ID
	if old != nil {
		def.CreatedBy = old.CreatedBy
	}
	saved, err := h.Runtime.Workflows.UpsertWorkflowDef(r.Context(), def)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_SAVE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) getWorkflowDef(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "WORKFLOWS_UNAVAILABLE", "message": "workflow store unavailable"})
		return
	}
	def, err := h.Runtime.Workflows.GetWorkflowDef(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_NOT_FOUND", "message": "workflow not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_GET_FAILED", "message": err.Error()})
		return
	}
	if writeDenied(w, caller.mayUse(def.Ontology), "") {
		return
	}
	if _, cerr := h.Runtime.checkWorkflowCompass(r.Context(), caller, def); cerr != nil {
		if !writeDenied(w, cerr, "FORBIDDEN") {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "COMPASS_CHECK_FAILED", "message": cerr.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, def)
}

func (h *Handler) deleteWorkflowDef(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "WORKFLOWS_UNAVAILABLE", "message": "workflow store unavailable"})
		return
	}
	id := chi.URLParam(r, "id")
	def, err := h.Runtime.Workflows.GetWorkflowDef(r.Context(), id)
	if err == nil {
		dec, cerr := h.Runtime.checkWorkflowCompass(r.Context(), caller, def)
		if cerr != nil {
			if !writeDenied(w, cerr, "FORBIDDEN") {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "COMPASS_CHECK_FAILED", "message": cerr.Error()})
			}
			return
		}
		if compassguard.RoleRank(dec.GrantedRole) >= compassguard.RoleRank(compassguard.RoleOwner) {
			if writeDenied(w, caller.mayUse(def.Ontology), "FORBIDDEN") {
				return
			}
		} else if writeDenied(w, errors.Join(caller.mayUse(def.Ontology), h.Runtime.requireEditor(caller, def.CreatedBy, "workflow "+def.APIName)), "FORBIDDEN") {
			return
		}
		err = h.Runtime.Workflows.DeleteWorkflowDef(r.Context(), def.ID)
	}
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_NOT_FOUND", "message": "workflow not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_DELETE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *Handler) runWorkflowDef(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "WORKFLOWS_UNAVAILABLE", "message": "workflow store unavailable"})
		return
	}
	id := chi.URLParam(r, "id")
	def, err := h.Runtime.Workflows.GetWorkflowDef(r.Context(), id)
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_NOT_FOUND", "message": "workflow not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_GET_FAILED", "message": err.Error()})
		return
	}
	if _, cerr := h.Runtime.checkWorkflowCompass(r.Context(), caller, def); cerr != nil {
		if !writeDenied(w, cerr, "FORBIDDEN") {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "COMPASS_CHECK_FAILED", "message": cerr.Error()})
		}
		return
	}
	var in struct {
		Inputs       map[string]any `json:"inputs"`
		ProviderMode string         `json:"providerMode"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in)
	}
	mode := strings.TrimSpace(in.ProviderMode)
	if mode == "" {
		mode = strings.TrimSpace(r.Header.Get(HeaderProviderMode))
	}
	run, err := h.Runtime.StartWorkflowRun(r.Context(), caller, def, in.Inputs, mode)
	if writeDenied(w, err, "FORBIDDEN") {
		return
	}
	if errors.Is(err, ErrTemporalNotConfigured) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "TEMPORAL_NOT_CONFIGURED", "message": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "WORKFLOW_RUN_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) listWorkflowRuns(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []WorkflowRun{}})
		return
	}
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	filter := WorkflowRunFilter{Ontology: ont, WorkflowID: strings.TrimSpace(r.URL.Query().Get("workflowId")),
		Status: strings.TrimSpace(r.URL.Query().Get("status"))}
	if r.URL.Query().Get("mine") == "true" {
		filter.TriggeredBy = caller.person()
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.Runtime.Workflows.ListWorkflowRuns(r.Context(), filter, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_RUNS_LIST_FAILED", "message": err.Error()})
		return
	}
	runs = slices.DeleteFunc(runs, func(run WorkflowRun) bool { return !h.Runtime.canSeeRun(caller, &run) })
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) getWorkflowRun(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Workflows == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "WORKFLOWS_UNAVAILABLE", "message": "workflow store unavailable"})
		return
	}
	run, err := h.Runtime.Workflows.GetWorkflowRun(r.Context(), chi.URLParam(r, "runId"))
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_RUN_NOT_FOUND", "message": "workflow run not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_RUN_GET_FAILED", "message": err.Error()})
		return
	}
	if !h.Runtime.canSeeRun(caller, run) {
		writeDenied(w, forbidden("run %s was started by someone else", run.ID), "FORBIDDEN")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) resumeWorkflowRun(w http.ResponseWriter, r *http.Request, caller Caller) {
	var in struct {
		Decision  string         `json:"decision"`
		Comment   string         `json:"comment"`
		Overrides map[string]any `json:"overrides"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	run, err := h.Runtime.ResumeWorkflowRun(r.Context(), caller, chi.URLParam(r, "runId"), in.Decision, in.Comment, in.Overrides)
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_RUN_NOT_FOUND", "message": "workflow run not found"})
		return
	}
	if err != nil {
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "WORKFLOW_RESUME_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) continueWorkflowRun(w http.ResponseWriter, r *http.Request, caller Caller) {
	run, err := h.Runtime.ContinueWorkflowRun(r.Context(), caller, chi.URLParam(r, "runId"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, run)
	case errors.Is(err, ErrWorkflowNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_RUN_NOT_FOUND", "message": "workflow run not found"})
	case writeDenied(w, err, "FORBIDDEN"):
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "WORKFLOW_CONTINUE_FAILED", "message": err.Error()})
	}
}

func (h *Handler) retryWorkflowStep(w http.ResponseWriter, r *http.Request, caller Caller) {
	var in struct {
		NodeID         string         `json:"nodeId"`
		InputOverrides map[string]any `json:"inputOverrides"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in)
	}
	run, err := h.Runtime.RetryWorkflowStep(r.Context(), caller, chi.URLParam(r, "runId"), in.NodeID, in.InputOverrides)
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_RUN_NOT_FOUND", "message": "workflow run not found"})
		return
	}
	if err != nil {
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "WORKFLOW_RETRY_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) cancelWorkflowRun(w http.ResponseWriter, r *http.Request, caller Caller) {
	run, err := h.Runtime.CancelWorkflowRun(r.Context(), caller, chi.URLParam(r, "runId"))
	if errors.Is(err, ErrWorkflowNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "WORKFLOW_RUN_NOT_FOUND", "message": "workflow run not found"})
		return
	}
	if err != nil {
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "WORKFLOW_CANCEL_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// ============================================================================
// PostgreSQL WorkflowStore (PG 19 Strict Tenant RLS) + In-Memory Test Store
// ============================================================================

type PGWorkflowStore struct {
	Pool *pgxpool.Pool
}

func NewPGWorkflowStore(pool *pgxpool.Pool) *PGWorkflowStore {
	return &PGWorkflowStore{Pool: pool}
}

func (s *PGWorkflowStore) ListWorkflowDefs(ctx context.Context, ontology string) ([]WorkflowDef, error) {
	orgID := tenant.OrgFrom(ctx)
	out := []WorkflowDef{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, nodes, edges, default_inputs, status, created_by, created_at, updated_at
FROM agent.workflow_def
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY updated_at DESC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d WorkflowDef
			var nodesRaw, edgesRaw, inputsRaw []byte
			if err := rows.Scan(&d.ID, &d.OrgID, &d.Ontology, &d.APIName, &d.DisplayName, &d.Description,
				&nodesRaw, &edgesRaw, &inputsRaw, &d.Status, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(nodesRaw, &d.Nodes)
			_ = json.Unmarshal(edgesRaw, &d.Edges)
			_ = json.Unmarshal(inputsRaw, &d.DefaultInputs)
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGWorkflowStore) GetWorkflowDef(ctx context.Context, id string) (*WorkflowDef, error) {
	orgID := tenant.OrgFrom(ctx)
	var d WorkflowDef
	var nodesRaw, edgesRaw, inputsRaw []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, nodes, edges, default_inputs, status, created_by, created_at, updated_at
FROM agent.workflow_def
WHERE org_id = $1 AND (id = $2 OR api_name = $2)
LIMIT 1`, orgID, id).Scan(&d.ID, &d.OrgID, &d.Ontology, &d.APIName, &d.DisplayName, &d.Description,
			&nodesRaw, &edgesRaw, &inputsRaw, &d.Status, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrWorkflowNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(nodesRaw, &d.Nodes)
	_ = json.Unmarshal(edgesRaw, &d.Edges)
	_ = json.Unmarshal(inputsRaw, &d.DefaultInputs)
	return &d, nil
}

func (s *PGWorkflowStore) UpsertWorkflowDef(ctx context.Context, def WorkflowDef) (*WorkflowDef, error) {
	orgID := tenant.OrgFrom(ctx)
	if def.ID == "" {
		def.ID = "wf_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if def.Status == "" {
		def.Status = "ACTIVE"
	}
	if def.DisplayName == "" {
		def.DisplayName = def.APIName
	}
	nodesJSON, _ := json.Marshal(def.Nodes)
	edgesJSON, _ := json.Marshal(def.Edges)
	inputsJSON, _ := json.Marshal(def.DefaultInputs)
	if len(inputsJSON) == 0 || string(inputsJSON) == "null" {
		inputsJSON = []byte("{}")
	}

	var out WorkflowDef
	var nodesRaw, edgesRaw, inputsRaw []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO agent.workflow_def
  (id, org_id, ontology, api_name, display_name, description, nodes, edges, default_inputs, status, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9::jsonb, $10, $11)
ON CONFLICT (org_id, ontology, api_name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  nodes = EXCLUDED.nodes,
  edges = EXCLUDED.edges,
  default_inputs = EXCLUDED.default_inputs,
  status = EXCLUDED.status,
  updated_at = now()
RETURNING id, org_id, ontology, api_name, display_name, description, nodes, edges, default_inputs, status, created_by, created_at, updated_at`,
			def.ID, orgID, def.Ontology, def.APIName, def.DisplayName, def.Description,
			string(nodesJSON), string(edgesJSON), string(inputsJSON), def.Status, def.CreatedBy,
		).Scan(&out.ID, &out.OrgID, &out.Ontology, &out.APIName, &out.DisplayName, &out.Description,
			&nodesRaw, &edgesRaw, &inputsRaw, &out.Status, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(nodesRaw, &out.Nodes)
	_ = json.Unmarshal(edgesRaw, &out.Edges)
	_ = json.Unmarshal(inputsRaw, &out.DefaultInputs)
	return &out, nil
}

func (s *PGWorkflowStore) DeleteWorkflowDef(ctx context.Context, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM agent.workflow_def WHERE org_id = $1 AND (id = $2 OR api_name = $2)`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrWorkflowNotFound
		}
		return nil
	})
}

func (s *PGWorkflowStore) CreateWorkflowRun(ctx context.Context, run WorkflowRun) (*WorkflowRun, error) {
	orgID := tenant.OrgFrom(ctx)
	inputsJ, _ := json.Marshal(run.Inputs)
	ctxJ, _ := json.Marshal(run.ContextVars)
	statesJ, _ := json.Marshal(run.NodeStates)
	chkJ, _ := json.Marshal(run.CheckpointPayload)
	finalJ, _ := json.Marshal(run.FinalOutput)
	for _, ptr := range []*[]byte{&inputsJ, &ctxJ, &statesJ, &chkJ, &finalJ} {
		if len(*ptr) == 0 || string(*ptr) == "null" {
			*ptr = []byte("{}")
		}
	}
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO agent.workflow_run
  (id, org_id, workflow_id, ontology, workflow_name, status, provider_mode, inputs, context_vars,
   node_states, pending_approval_node_id, checkpoint_payload, final_output, error_message, triggered_by, resumed_by,
   started_at, updated_at, finished_at, started_via, execution_engine, temporal_workflow_id, temporal_run_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::jsonb, $11, $12::jsonb, $13::jsonb, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)`,
			run.ID, orgID, run.WorkflowID, run.Ontology, run.WorkflowName, run.Status, run.ProviderMode,
			string(inputsJ), string(ctxJ), string(statesJ), run.PendingApprovalNodeID, string(chkJ), string(finalJ),
			run.ErrorMessage, run.TriggeredBy, run.ResumedBy, run.StartedAt, run.UpdatedAt, run.FinishedAt, run.StartedVia,
			firstNonEmptyStr(run.ExecutionEngine, "TEMPORAL"), run.TemporalWorkflowID, run.TemporalRunID)
		return err
	})
	if err != nil {
		return nil, err
	}
	run.OrgID = orgID
	return &run, nil
}

func (s *PGWorkflowStore) UpdateWorkflowRun(ctx context.Context, run WorkflowRun) (*WorkflowRun, error) {
	if err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error { return writeWorkflowRun(ctx, tx, &run) }); err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *PGWorkflowStore) ModifyWorkflowRun(ctx context.Context, id string, change func(run *WorkflowRun) error) (run *WorkflowRun, err error) {
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if run, err = readWorkflowRun(ctx, tx, id, "FOR UPDATE"); err != nil {
			return err
		}
		if err := change(run); err != nil {
			return err
		}
		return writeWorkflowRun(ctx, tx, run)
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

func writeWorkflowRun(ctx context.Context, tx pgx.Tx, run *WorkflowRun) error {
	run.UpdatedAt = time.Now().UTC()
	ctxJ, _ := json.Marshal(run.ContextVars)
	statesJ, _ := json.Marshal(run.NodeStates)
	chkJ, _ := json.Marshal(run.CheckpointPayload)
	finalJ, _ := json.Marshal(run.FinalOutput)
	for _, ptr := range []*[]byte{&ctxJ, &statesJ, &chkJ, &finalJ} {
		if len(*ptr) == 0 || string(*ptr) == "null" {
			*ptr = []byte("{}")
		}
	}
	_, err := tx.Exec(ctx, `
UPDATE agent.workflow_run
SET status = $3, context_vars = $4::jsonb, node_states = $5::jsonb,
    pending_approval_node_id = $6, checkpoint_payload = $7::jsonb,
    final_output = $8::jsonb, error_message = $9, resumed_by = $10,
    updated_at = now(), finished_at = $11,
    execution_engine = COALESCE(NULLIF($12, ''), execution_engine),
    temporal_workflow_id = COALESCE(NULLIF($13, ''), temporal_workflow_id),
    temporal_run_id = COALESCE(NULLIF($14, ''), temporal_run_id)
WHERE org_id = $1 AND id = $2`,
		tenant.OrgFrom(ctx), run.ID, run.Status, string(ctxJ), string(statesJ),
		run.PendingApprovalNodeID, string(chkJ), string(finalJ),
		run.ErrorMessage, run.ResumedBy, run.FinishedAt,
		run.ExecutionEngine, run.TemporalWorkflowID, run.TemporalRunID)
	return err
}

func (s *PGWorkflowStore) GetWorkflowRun(ctx context.Context, id string) (run *WorkflowRun, err error) {
	err = tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		run, err = readWorkflowRun(ctx, tx, id, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// readWorkflowRun reads a run; lock is empty or a locking clause.
func readWorkflowRun(ctx context.Context, tx pgx.Tx, id, lock string) (*WorkflowRun, error) {
	var r WorkflowRun
	var inputsR, ctxR, statesR, chkR, finalR []byte
	err := tx.QueryRow(ctx, `
SELECT id, org_id, workflow_id, ontology, workflow_name, status, provider_mode, inputs, context_vars,
       node_states, pending_approval_node_id, checkpoint_payload, final_output, error_message,
       triggered_by, resumed_by, started_at, updated_at, finished_at, COALESCE(started_via, ''),
       COALESCE(execution_engine, 'TEMPORAL'), COALESCE(temporal_workflow_id, ''), COALESCE(temporal_run_id, '')
FROM agent.workflow_run
WHERE org_id = $1 AND id = $2 `+lock, tenant.OrgFrom(ctx), id).Scan(
		&r.ID, &r.OrgID, &r.WorkflowID, &r.Ontology, &r.WorkflowName, &r.Status, &r.ProviderMode,
		&inputsR, &ctxR, &statesR, &r.PendingApprovalNodeID, &chkR, &finalR, &r.ErrorMessage,
		&r.TriggeredBy, &r.ResumedBy, &r.StartedAt, &r.UpdatedAt, &r.FinishedAt, &r.StartedVia,
		&r.ExecutionEngine, &r.TemporalWorkflowID, &r.TemporalRunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrWorkflowNotFound
	}
	if err != nil {
		return nil, err
	}
	decodeWorkflowRunJSON(&r, inputsR, ctxR, statesR, chkR, finalR)
	return &r, nil
}

func (s *PGWorkflowStore) ClaimWorkflowRun(ctx context.Context, id, from string) (claimed bool, err error) {
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE agent.workflow_run SET status = 'RUNNING', updated_at = now()
WHERE org_id = $1 AND id = $2 AND status = $3`, tenant.OrgFrom(ctx), id, from)
		claimed = tag.RowsAffected() > 0
		return err
	})
	return claimed, err
}

func (s *PGWorkflowStore) ListWorkflowRuns(ctx context.Context, filter WorkflowRunFilter, limit int) ([]WorkflowRun, error) {
	orgID := tenant.OrgFrom(ctx)
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	out := []WorkflowRun{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, workflow_id, ontology, workflow_name, status, provider_mode, inputs, context_vars,
       node_states, pending_approval_node_id, checkpoint_payload, final_output, error_message,
       triggered_by, resumed_by, started_at, updated_at, finished_at, COALESCE(started_via, ''),
       COALESCE(execution_engine, 'TEMPORAL'), COALESCE(temporal_workflow_id, ''), COALESCE(temporal_run_id, '')
FROM agent.workflow_run
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR workflow_id = $3)
  AND ($4 = '' OR status = $4)
  AND ($5 = '' OR triggered_by = $5)
ORDER BY started_at DESC
LIMIT $6`, orgID, filter.Ontology, filter.WorkflowID, filter.Status, filter.TriggeredBy, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r WorkflowRun
			var inputsR, ctxR, statesR, chkR, finalR []byte
			if err := rows.Scan(&r.ID, &r.OrgID, &r.WorkflowID, &r.Ontology, &r.WorkflowName, &r.Status, &r.ProviderMode,
				&inputsR, &ctxR, &statesR, &r.PendingApprovalNodeID, &chkR, &finalR, &r.ErrorMessage,
				&r.TriggeredBy, &r.ResumedBy, &r.StartedAt, &r.UpdatedAt, &r.FinishedAt, &r.StartedVia,
				&r.ExecutionEngine, &r.TemporalWorkflowID, &r.TemporalRunID); err != nil {
				return err
			}
			decodeWorkflowRunJSON(&r, inputsR, ctxR, statesR, chkR, finalR)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func decodeWorkflowRunJSON(r *WorkflowRun, inputsR, ctxR, statesR, chkR, finalR []byte) {
	r.Inputs = map[string]any{}
	r.ContextVars = map[string]any{}
	r.NodeStates = map[string]WorkflowNodeState{}
	_ = json.Unmarshal(inputsR, &r.Inputs)
	_ = json.Unmarshal(ctxR, &r.ContextVars)
	_ = json.Unmarshal(statesR, &r.NodeStates)
	if len(chkR) > 0 && string(chkR) != "{}" {
		_ = json.Unmarshal(chkR, &r.CheckpointPayload)
	}
	if len(finalR) > 0 && string(finalR) != "{}" {
		_ = json.Unmarshal(finalR, &r.FinalOutput)
	}
}

// MemoryWorkflowStore implements WorkflowStore in memory for unit tests.
type MemoryWorkflowStore struct {
	mu   sync.Mutex
	defs map[string]WorkflowDef
	runs map[string]WorkflowRun
}

func NewMemoryWorkflowStore() *MemoryWorkflowStore {
	return &MemoryWorkflowStore{
		defs: map[string]WorkflowDef{},
		runs: map[string]WorkflowRun{},
	}
}

func (m *MemoryWorkflowStore) ListWorkflowDefs(ctx context.Context, ontology string) ([]WorkflowDef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := []WorkflowDef{}
	for _, d := range m.defs {
		if d.OrgID == orgID && (ontology == "" || d.Ontology == ontology) {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryWorkflowStore) GetWorkflowDef(ctx context.Context, id string) (*WorkflowDef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for _, d := range m.defs {
		if d.OrgID == orgID && (d.ID == id || d.APIName == id) {
			cp := d
			return &cp, nil
		}
	}
	return nil, ErrWorkflowNotFound
}

func (m *MemoryWorkflowStore) UpsertWorkflowDef(ctx context.Context, def WorkflowDef) (*WorkflowDef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	for id, existing := range m.defs {
		if existing.OrgID == orgID && existing.Ontology == def.Ontology && existing.APIName == def.APIName {
			def.ID = id
			def.CreatedAt = existing.CreatedAt
			break
		}
	}
	if def.ID == "" {
		def.ID = "wf_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		def.CreatedAt = now
	}
	def.OrgID = orgID
	def.UpdatedAt = now
	if def.Status == "" {
		def.Status = "ACTIVE"
	}
	m.defs[def.ID] = def
	cp := def
	return &cp, nil
}

func (m *MemoryWorkflowStore) DeleteWorkflowDef(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for k, d := range m.defs {
		if d.OrgID == orgID && (d.ID == id || d.APIName == id) {
			delete(m.defs, k)
			return nil
		}
	}
	return ErrWorkflowNotFound
}

// copied keeps a run apart from the one in the store, whose maps the caller would share otherwise.
func (run WorkflowRun) copied() WorkflowRun {
	run.NodeStates, run.ContextVars = maps.Clone(run.NodeStates), maps.Clone(run.ContextVars)
	return run
}

func (m *MemoryWorkflowStore) CreateWorkflowRun(ctx context.Context, run WorkflowRun) (*WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run.OrgID = tenant.OrgFrom(ctx)
	m.runs[run.ID] = run.copied()
	return &run, nil
}

func (m *MemoryWorkflowStore) UpdateWorkflowRun(ctx context.Context, run WorkflowRun) (*WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run.OrgID = tenant.OrgFrom(ctx)
	run.UpdatedAt = time.Now().UTC()
	m.runs[run.ID] = run.copied()
	return &run, nil
}

func (m *MemoryWorkflowStore) ModifyWorkflowRun(ctx context.Context, id string, change func(run *WorkflowRun) error) (*WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[id]
	if !ok || r.OrgID != tenant.OrgFrom(ctx) {
		return nil, ErrWorkflowNotFound
	}
	run := r.copied()
	if err := change(&run); err != nil {
		return nil, err
	}
	run.UpdatedAt = time.Now().UTC()
	m.runs[id] = run.copied()
	return &run, nil
}

func (m *MemoryWorkflowStore) GetWorkflowRun(ctx context.Context, id string) (*WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	r, ok := m.runs[id]
	if !ok || r.OrgID != orgID {
		return nil, ErrWorkflowNotFound
	}
	cp := r.copied()
	return &cp, nil
}

func (m *MemoryWorkflowStore) ClaimWorkflowRun(ctx context.Context, id, from string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[id]
	if !ok || r.OrgID != tenant.OrgFrom(ctx) || r.Status != from {
		return false, nil
	}
	r.Status = "RUNNING"
	m.runs[id] = r
	return true, nil
}

func (m *MemoryWorkflowStore) ListWorkflowRuns(ctx context.Context, filter WorkflowRunFilter, limit int) ([]WorkflowRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := []WorkflowRun{}
	for _, r := range m.runs {
		if r.OrgID != orgID {
			continue
		}
		if filter.Ontology != "" && r.Ontology != filter.Ontology {
			continue
		}
		if filter.WorkflowID != "" && r.WorkflowID != filter.WorkflowID {
			continue
		}
		if filter.Status != "" && r.Status != filter.Status {
			continue
		}
		if filter.TriggeredBy != "" && r.TriggeredBy != filter.TriggeredBy {
			continue
		}
		out = append(out, r.copied())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
