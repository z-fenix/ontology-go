package temporalwf

import (
	"context"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/acme/ontology/internal/agent"
)

// Dispatcher implements agent.WorkflowDispatcher backed by a Temporal client.
type Dispatcher struct {
	Client client.Client
}

// NewDispatcher creates a Temporal-backed Agent Workflow dispatcher.
func NewDispatcher(c client.Client) *Dispatcher {
	return &Dispatcher{Client: c}
}

func (d *Dispatcher) StartRun(ctx context.Context, run *agent.WorkflowRun) (string, string, error) {
	wfID := WorkflowID(run.ID)
	opts := client.StartWorkflowOptions{
		ID:                    wfID,
		TaskQueue:             TaskQueue,
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
	}
	we, err := d.Client.ExecuteWorkflow(ctx, opts, AgentDAGWorkflow, WorkflowInput{
		RunID:    run.ID,
		OrgID:    run.OrgID,
		Ontology: run.Ontology,
	})
	if err != nil {
		return "", "", err
	}
	return we.GetID(), we.GetRunID(), nil
}

func (d *Dispatcher) SignalApproval(ctx context.Context, workflowID, runID string, sig agent.ApprovalSignalPayload) error {
	return d.Client.SignalWorkflow(ctx, workflowID, runID, SignalApproval, sig)
}

func (d *Dispatcher) SignalContinue(ctx context.Context, workflowID, runID string, sig agent.ContinueSignalPayload) error {
	return d.Client.SignalWorkflow(ctx, workflowID, runID, SignalContinue, sig)
}

func (d *Dispatcher) SignalRetryStep(ctx context.Context, workflowID, runID string, sig agent.RetryStepSignalPayload) error {
	return d.Client.SignalWorkflow(ctx, workflowID, runID, SignalRetryStep, sig)
}

func (d *Dispatcher) CancelRun(ctx context.Context, workflowID, runID string) error {
	return d.Client.CancelWorkflow(ctx, workflowID, runID)
}
