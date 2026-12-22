package temporalwf_test

import (
	"context"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/agent/temporalwf"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }

func setupWorkflowRuntime(t *testing.T, def agent.WorkflowDef) (*agent.Runtime, *agent.WorkflowRun) {
	t.Helper()
	ctx := tenant.WithOrg(context.Background(), "default")
	ont := &spec.CompiledOntology{APIName: "supply_chain", Version: 1}
	rt := agent.NewRuntime(agent.NewMemoryStore(), staticOntSource{ont: ont}, &agent.ProviderRouter{
		Planner: &agent.DeterministicPlannerProvider{},
	}, agent.RuntimeConfig{})

	savedDef, err := rt.Workflows.UpsertWorkflowDef(ctx, def)
	if err != nil {
		t.Fatalf("UpsertWorkflowDef: %v", err)
	}
	states := map[string]agent.WorkflowNodeState{}
	for _, n := range savedDef.Nodes {
		states[n.ID] = agent.WorkflowNodeState{NodeID: n.ID, Kind: n.Kind, Label: n.Label, Status: "PENDING"}
	}
	run, err := rt.Workflows.CreateWorkflowRun(ctx, agent.WorkflowRun{
		ID:                 "wfrun_test_01",
		OrgID:              "default",
		WorkflowID:         savedDef.ID,
		Ontology:           savedDef.Ontology,
		WorkflowName:       savedDef.APIName,
		Status:             "RUNNING",
		ProviderMode:       agent.ProviderModeReplay,
		Inputs:             map[string]any{"shipment": "SHP-9001"},
		ContextVars:        map[string]any{"inputs": map[string]any{"shipment": "SHP-9001"}, "shipment": "SHP-9001"},
		NodeStates:         states,
		TriggeredBy:        "alice",
		ExecutionEngine:    "TEMPORAL",
		TemporalWorkflowID: temporalwf.WorkflowID("wfrun_test_01"),
		StartedAt:          time.Now().UTC(),
		UpdatedAt:          time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateWorkflowRun: %v", err)
	}
	return rt, run
}

func TestTemporalAgentDAGParallelAndApprovalSignal(t *testing.T) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()

	def := agent.WorkflowDef{
		ID:       "wf_parallel_apr",
		Ontology: "supply_chain",
		APIName:  "parallelTriageApproval",
		Nodes: []agent.WorkflowNode{
			{ID: "n_start", Kind: agent.WFNodeStart, Label: "Start"},
			{ID: "n_par", Kind: agent.WFNodeParallel, Label: "Parallel Fanout"},
			{ID: "n_branch_a", Kind: agent.WFNodeAgentStep, Label: "Analyze Carrier", Config: agent.WorkflowNodeConfig{PromptTemplate: "Check carrier for {{shipment}}"}},
			{ID: "n_branch_b", Kind: agent.WFNodeAgentStep, Label: "Analyze Inventory", Config: agent.WorkflowNodeConfig{PromptTemplate: "Check stock for {{shipment}}"}},
			{ID: "n_approve", Kind: agent.WFNodeHumanApproval, Label: "Ops Lead Approval", Config: agent.WorkflowNodeConfig{ApproverRole: "approvers", ApprovalPrompt: "Approve reroute?"}},
			{ID: "n_final", Kind: agent.WFNodeAgentStep, Label: "Final Summary", Config: agent.WorkflowNodeConfig{PromptTemplate: "Summarize approval {{approvalDecision}}"}},
		},
		Edges: []agent.WorkflowEdge{
			{ID: "e1", Source: "n_start", Target: "n_par"},
			{ID: "e2", Source: "n_par", Target: "n_branch_a"},
			{ID: "e3", Source: "n_par", Target: "n_branch_b"},
			{ID: "e4", Source: "n_branch_a", Target: "n_approve"},
			{ID: "e5", Source: "n_branch_b", Target: "n_approve"},
			{ID: "e6", Source: "n_approve", Target: "n_final", Branch: "approved"},
		},
	}

	rt, run := setupWorkflowRuntime(t, def)
	env.RegisterWorkflow(temporalwf.AgentDAGWorkflow)
	env.RegisterActivity(&temporalwf.Activities{Runtime: rt})

	// Deliver human approval Signal after checkpoint pauses.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(temporalwf.SignalApproval, agent.ApprovalSignalPayload{
			NodeID:       "n_approve",
			Decision:     "APPROVE",
			Comment:      "Looks safe",
			ReviewedBy:   "bob",
			ApproverRole: "approvers",
		})
	}, 2*time.Second)

	env.ExecuteWorkflow(temporalwf.AgentDAGWorkflow, temporalwf.WorkflowInput{
		RunID: run.ID, OrgID: "default", Ontology: "supply_chain",
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("expected workflow to complete")
	}
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var outcome temporalwf.WorkflowOutcome
	if err := env.GetWorkflowResult(&outcome); err != nil {
		t.Fatalf("GetWorkflowResult: %v", err)
	}
	if outcome.Status != "SUCCEEDED" {
		t.Fatalf("expected SUCCEEDED, got %+v", outcome)
	}

	persisted, err := rt.Workflows.GetWorkflowRun(tenant.WithOrg(context.Background(), "default"), run.ID)
	if err != nil {
		t.Fatalf("GetWorkflowRun: %v", err)
	}
	if persisted.Status != "SUCCEEDED" || persisted.ResumedBy != "bob" {
		t.Fatalf("unexpected persisted run: status=%s resumedBy=%s", persisted.Status, persisted.ResumedBy)
	}
	for _, nid := range []string{"n_start", "n_par", "n_branch_a", "n_branch_b", "n_approve", "n_final"} {
		if persisted.NodeStates[nid].Status != "SUCCEEDED" {
			t.Fatalf("node %s expected SUCCEEDED, got %s", nid, persisted.NodeStates[nid].Status)
		}
	}
}

func TestTemporalAgentDAGFailedStepRetryResumesWithoutRepeatingUpstream(t *testing.T) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()

	def := agent.WorkflowDef{
		ID:       "wf_retry",
		Ontology: "supply_chain",
		APIName:  "retryableTriage",
		Nodes: []agent.WorkflowNode{
			{ID: "n_step1", Kind: agent.WFNodeAgentStep, Label: "Upstream Step", Config: agent.WorkflowNodeConfig{PromptTemplate: "Upstream {{shipment}}"}},
			{ID: "n_flaky", Kind: agent.WFNodeAgentStep, Label: "Flaky Step", Config: agent.WorkflowNodeConfig{PromptTemplate: "Flaky {{shipment}}", SimulateError: true}},
			{ID: "n_after", Kind: agent.WFNodeAgentStep, Label: "Downstream Step", Config: agent.WorkflowNodeConfig{PromptTemplate: "After retry"}},
		},
		Edges: []agent.WorkflowEdge{
			{ID: "e1", Source: "n_step1", Target: "n_flaky"},
			{ID: "e2", Source: "n_flaky", Target: "n_after"},
		},
	}

	rt, run := setupWorkflowRuntime(t, def)
	env.RegisterWorkflow(temporalwf.AgentDAGWorkflow)
	env.RegisterActivity(&temporalwf.Activities{Runtime: rt})

	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(temporalwf.SignalRetryStep, agent.RetryStepSignalPayload{
			NodeID:    "n_flaky",
			ResumedBy: "alice",
		})
	}, 2*time.Second)

	env.ExecuteWorkflow(temporalwf.AgentDAGWorkflow, temporalwf.WorkflowInput{
		RunID: run.ID, OrgID: "default", Ontology: "supply_chain",
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var outcome temporalwf.WorkflowOutcome
	_ = env.GetWorkflowResult(&outcome)
	if outcome.Status != "SUCCEEDED" {
		t.Fatalf("expected SUCCEEDED after retry signal, got %+v", outcome)
	}

	persisted, _ := rt.Workflows.GetWorkflowRun(tenant.WithOrg(context.Background(), "default"), run.ID)
	if persisted.NodeStates["n_step1"].Attempts != 1 {
		t.Fatalf("upstream step1 should have run ONCE (not re-executed on retry), got attempts=%d", persisted.NodeStates["n_step1"].Attempts)
	}
	if persisted.NodeStates["n_flaky"].Attempts != 2 || persisted.NodeStates["n_flaky"].Status != "SUCCEEDED" {
		t.Fatalf("flaky step expected 2 attempts & SUCCEEDED, got %+v", persisted.NodeStates["n_flaky"])
	}
	if persisted.NodeStates["n_after"].Status != "SUCCEEDED" {
		t.Fatalf("downstream step expected SUCCEEDED, got %+v", persisted.NodeStates["n_after"])
	}
}

func TestTemporalAgentDAGCancelDuringApproval(t *testing.T) {
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestWorkflowEnvironment()

	def := agent.WorkflowDef{
		ID:       "wf_cancel",
		Ontology: "supply_chain",
		APIName:  "cancellableWorkflow",
		Nodes: []agent.WorkflowNode{
			{ID: "n_start", Kind: agent.WFNodeStart, Label: "Start"},
			{ID: "n_approve", Kind: agent.WFNodeHumanApproval, Label: "Wait Gate", Config: agent.WorkflowNodeConfig{ApproverRole: "approvers"}},
		},
		Edges: []agent.WorkflowEdge{
			{ID: "e1", Source: "n_start", Target: "n_approve"},
		},
	}

	rt, run := setupWorkflowRuntime(t, def)
	env.RegisterWorkflow(temporalwf.AgentDAGWorkflow)
	env.RegisterActivity(&temporalwf.Activities{Runtime: rt})

	env.RegisterDelayedCallback(func() {
		env.CancelWorkflow()
	}, 2*time.Second)

	env.ExecuteWorkflow(temporalwf.AgentDAGWorkflow, temporalwf.WorkflowInput{
		RunID: run.ID, OrgID: "default", Ontology: "supply_chain",
	})
	var outcome temporalwf.WorkflowOutcome
	_ = env.GetWorkflowResult(&outcome)
	if outcome.Status != "CANCELLED" {
		t.Fatalf("expected CANCELLED outcome, got %+v", outcome)
	}
	persisted, _ := rt.Workflows.GetWorkflowRun(tenant.WithOrg(context.Background(), "default"), run.ID)
	if persisted.Status != "CANCELLED" {
		t.Fatalf("expected persisted status CANCELLED, got %s", persisted.Status)
	}
}
