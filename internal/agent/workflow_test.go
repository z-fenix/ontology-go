package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestWorkflowDAGCheckpointResumeParallelAndStepRetry(t *testing.T) {
	var actionCalls int
	actionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actionCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"actionRid": "ri.action-run.wf-test-001",
			"status":    "COMMITTED",
		})
	}))
	defer actionSrv.Close()

	rt := NewRuntime(NewMemoryStore(), nil, NewProviderRouterFromEnv(), RuntimeConfig{
		ActionURL:  actionSrv.URL,
		HTTPClient: actionSrv.Client(),
	})

	ctx := tenant.WithOrg(context.Background(), "default")
	caller := Caller{ID: "alice", OrgID: "default", Roles: []string{"platform_admin"}}

	// 1. Cycle detection must fail validation.
	_, err := ValidateWorkflowDAG(&WorkflowDef{
		APIName: "cyclic",
		Nodes: []WorkflowNode{
			{ID: "a", Kind: WFNodeStart, Label: "A"},
			{ID: "b", Kind: WFNodeAgentStep, Label: "B"},
		},
		Edges: []WorkflowEdge{
			{ID: "e1", Source: "a", Target: "b"},
			{ID: "e2", Source: "b", Target: "a"},
		},
	})
	if err == nil {
		t.Fatalf("expected cycle error")
	}

	// 2. Full DAG: START -> PARALLEL -> (branchA, branchB) -> CONDITION -> HUMAN_APPROVAL -> ACTION_EXEC
	def, err := rt.Workflows.UpsertWorkflowDef(ctx, WorkflowDef{
		Ontology:    "mro",
		APIName:     "mro_triage_approval_workflow",
		DisplayName: "MRO Triage & Human Approval Workflow",
		Nodes: []WorkflowNode{
			{ID: "start", Kind: WFNodeStart, Label: "Start"},
			{ID: "fanout", Kind: WFNodeParallel, Label: "Parallel Research"},
			{ID: "agent_diag", Kind: WFNodeAgentStep, Label: "Diagnose Fault", Config: WorkflowNodeConfig{PromptTemplate: "Diagnose {{workOrder}} priority={{priority}}"}},
			{ID: "agent_parts", Kind: WFNodeAgentStep, Label: "Check Spares", Config: WorkflowNodeConfig{PromptTemplate: "Check spares for {{workOrder}}"}},
			{ID: "cond_risk", Kind: WFNodeCondition, Label: "High Priority?", Config: WorkflowNodeConfig{Expression: "priority <= 2"}},
			{ID: "approve_mgr", Kind: WFNodeHumanApproval, Label: "Manager Sign-off", Config: WorkflowNodeConfig{ApprovalPrompt: "Approve status update for {{workOrder}}", ApproverRole: "ops_manager"}},
			{ID: "exec_action", Kind: WFNodeActionExec, Label: "Update WorkOrder", Config: WorkflowNodeConfig{ActionType: "updateWorkOrderStatus", ActionParams: map[string]any{"workOrder": "{{workOrder}}", "status": "DONE"}}},
			{ID: "low_branch", Kind: WFNodeAgentStep, Label: "Auto Log Low Risk", Config: WorkflowNodeConfig{PromptTemplate: "Low priority logged"}},
		},
		Edges: []WorkflowEdge{
			{ID: "e1", Source: "start", Target: "fanout"},
			{ID: "e2", Source: "fanout", Target: "agent_diag"},
			{ID: "e3", Source: "fanout", Target: "agent_parts"},
			{ID: "e4", Source: "agent_diag", Target: "cond_risk"},
			{ID: "e5", Source: "agent_parts", Target: "cond_risk"},
			{ID: "e6", Source: "cond_risk", Target: "approve_mgr", Branch: "true"},
			{ID: "e7", Source: "cond_risk", Target: "low_branch", Branch: "false"},
			{ID: "e8", Source: "approve_mgr", Target: "exec_action", Branch: "approved"},
		},
	})
	if err != nil {
		t.Fatalf("UpsertWorkflowDef: %v", err)
	}

	// Start run -> pauses at HUMAN_APPROVAL checkpoint!
	run, err := rt.StartWorkflowRun(ctx, caller, def, map[string]any{"workOrder": "WO-20261201-0001", "priority": 1}, ProviderModeReplay)
	if err != nil {
		t.Fatalf("StartWorkflowRun: %v", err)
	}
	if run.Status != "WAITING_APPROVAL" || run.PendingApprovalNodeID != "approve_mgr" {
		t.Fatalf("expected WAITING_APPROVAL at approve_mgr, got status=%q pending=%q", run.Status, run.PendingApprovalNodeID)
	}
	if run.NodeStates["agent_diag"].Status != "SUCCEEDED" || run.NodeStates["agent_parts"].Status != "SUCCEEDED" {
		t.Fatalf("expected parallel branches to succeed: %+v", run.NodeStates)
	}
	if actionCalls != 0 {
		t.Fatalf("action must NOT execute before human approval checkpoint!")
	}

	// Resume with APPROVE -> executes ACTION_EXEC and finishes SUCCEEDED!
	manager := Caller{ID: "olivia", OrgID: "default", Groups: []string{"ops_manager"}}
	resumed, err := rt.ResumeWorkflowRun(ctx, manager, run.ID, "APPROVE", "Approved by Ops Lead", nil)
	if err != nil {
		t.Fatalf("ResumeWorkflowRun: %v", err)
	}
	if resumed.Status != "SUCCEEDED" || actionCalls != 1 {
		t.Fatalf("expected SUCCEEDED with 1 action call, got status=%q calls=%d err=%q", resumed.Status, actionCalls, resumed.ErrorMessage)
	}
	if resumed.NodeStates["low_branch"].Status != "SKIPPED" {
		t.Fatalf("expected untaken false branch to be SKIPPED, got %+v", resumed.NodeStates["low_branch"])
	}

	// 3. Single-step retry on a transient failure!
	retryDef, err := rt.Workflows.UpsertWorkflowDef(ctx, WorkflowDef{
		Ontology: "mro",
		APIName:  "retry_step_demo",
		Nodes: []WorkflowNode{
			{ID: "s", Kind: WFNodeStart, Label: "Start"},
			{ID: "flaky", Kind: WFNodeAgentStep, Label: "Flaky Step", Config: WorkflowNodeConfig{PromptTemplate: "Step 1", SimulateError: true}},
			{ID: "after", Kind: WFNodeAgentStep, Label: "Final Step", Config: WorkflowNodeConfig{PromptTemplate: "Step 2"}},
		},
		Edges: []WorkflowEdge{
			{ID: "r1", Source: "s", Target: "flaky"},
			{ID: "r2", Source: "flaky", Target: "after"},
		},
	})
	if err != nil {
		t.Fatalf("upsert retryDef: %v", err)
	}
	failedRun, err := rt.StartWorkflowRun(ctx, caller, retryDef, nil, ProviderModeReplay)
	if err != nil {
		t.Fatalf("start retryDef: %v", err)
	}
	if failedRun.Status != "FAILED" || failedRun.NodeStates["flaky"].Status != "FAILED" {
		t.Fatalf("expected FAILED at flaky step, got %+v", failedRun)
	}
	retried, err := rt.RetryWorkflowStep(ctx, caller, failedRun.ID, "flaky", nil)
	if err != nil {
		t.Fatalf("RetryWorkflowStep: %v", err)
	}
	if retried.Status != "SUCCEEDED" || retried.NodeStates["flaky"].Attempts != 2 || retried.NodeStates["after"].Status != "SUCCEEDED" {
		t.Fatalf("expected retried run to SUCCEED with attempts=2, got %+v", retried.NodeStates)
	}
}
