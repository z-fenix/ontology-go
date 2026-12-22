package temporalwf

import (
	"context"

	"github.com/acme/ontology/internal/agent"
)

// Activities wraps agent.Runtime methods as idempotent Temporal Activities.
type Activities struct {
	Runtime *agent.Runtime
}

func (a *Activities) LoadPlan(ctx context.Context, runID string) (*agent.WorkflowPlanSnapshot, error) {
	return a.Runtime.LoadWorkflowPlanActivity(ctx, runID)
}

func (a *Activities) ExecuteNode(ctx context.Context, runID, nodeID string) (*agent.NodeActivityOutcome, error) {
	return a.Runtime.ExecuteWorkflowNodeActivity(ctx, runID, nodeID)
}

func (a *Activities) PauseForApproval(ctx context.Context, runID, nodeID string) error {
	return a.Runtime.PauseWorkflowForApprovalActivity(ctx, runID, nodeID)
}

func (a *Activities) ApplyApprovalDecision(ctx context.Context, runID string, sig agent.ApprovalSignalPayload) (bool, error) {
	return a.Runtime.ApplyApprovalDecisionActivity(ctx, runID, sig)
}

func (a *Activities) MarkNodeFailed(ctx context.Context, runID, nodeID, errMsg string) error {
	return a.Runtime.MarkWorkflowNodeFailedActivity(ctx, runID, nodeID, errMsg)
}

func (a *Activities) PrepareRetryNode(ctx context.Context, runID string, sig agent.RetryStepSignalPayload) error {
	return a.Runtime.PrepareRetryNodeActivity(ctx, runID, sig)
}

func (a *Activities) FinalizeRun(ctx context.Context, runID, status, errMsg string) error {
	return a.Runtime.FinalizeWorkflowRunActivity(ctx, runID, status, errMsg)
}
