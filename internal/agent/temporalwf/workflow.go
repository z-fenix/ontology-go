// Package temporalwf executes declarative Agent Workflow DAGs durably on Temporal.
//
// Each workflow run maps 1:1 to a Temporal execution ("agent-wf:<runId>") on the
// "agent-workflows" task queue:
//   - Individual DAG nodes execute as Temporal Activities with configurable RetryPolicy.
//   - PARALLEL fan-out branches execute concurrently via workflow.Go + workflow.NewWaitGroup.
//   - HUMAN_APPROVAL checkpoints suspend cleanly on Temporal Signals ("approval") with timeout.
//   - WAITING_FOR_REQUESTER suspends cleanly on Signal ("continue") when external IdP sign-in is required.
//   - Failed steps suspend cleanly on Signal ("retry_step") so operators can retry without replaying earlier steps.
//   - Zero plaintext user JWTs ever enter Temporal workflow inputs, signals, or history.
package temporalwf

import (
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/acme/ontology/internal/agent"
)

// TaskQueue is the dedicated Temporal task queue hosted by agent-service.
const TaskQueue = "agent-workflows"

// Signal names supported by AgentDAGWorkflow.
const (
	SignalApproval  = "approval"
	SignalContinue  = "continue"
	SignalRetryStep = "retry_step"
)

// WorkflowInput contains ONLY non-sensitive identifiers (zero plaintext JWTs in Temporal history).
type WorkflowInput struct {
	RunID    string `json:"runId"`
	OrgID    string `json:"orgId"`
	Ontology string `json:"ontology"`
}

// WorkflowOutcome summarizes the terminal state of an AgentDAGWorkflow execution.
type WorkflowOutcome struct {
	RunID  string `json:"runId"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// WorkflowID returns the deterministic Temporal Workflow ID for an agent workflow run.
func WorkflowID(runID string) string { return "agent-wf:" + runID }

var controlActivityOpts = workflow.ActivityOptions{
	StartToCloseTimeout: 30 * time.Second,
	RetryPolicy: &temporal.RetryPolicy{
		InitialInterval:    time.Second,
		BackoffCoefficient: 2,
		MaximumInterval:    15 * time.Second,
		MaximumAttempts:    5,
	},
}

func nodeActivityOpts(n agent.WorkflowNode) workflow.ActivityOptions {
	maxAttempts := int32(3)
	initialSec := 2
	backoff := 2.0
	timeoutSec := 180
	if n.Config.SimulateError {
		// Deterministic retry-step test nodes fail fast so operators can exercise manual /retry-step.
		maxAttempts = 1
	}
	if rp := n.Config.RetryPolicy; rp != nil {
		if rp.MaxAttempts > 0 {
			maxAttempts = int32(rp.MaxAttempts)
		}
		if rp.InitialIntervalSec > 0 {
			initialSec = rp.InitialIntervalSec
		}
		if rp.BackoffCoefficient >= 1 {
			backoff = rp.BackoffCoefficient
		}
		if rp.TimeoutSec > 0 {
			timeoutSec = rp.TimeoutSec
		}
	}
	return workflow.ActivityOptions{
		StartToCloseTimeout: time.Duration(timeoutSec) * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Duration(initialSec) * time.Second,
			BackoffCoefficient: backoff,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    maxAttempts,
		},
	}
}

// AgentDAGWorkflow durably executes every node in a declarative Agent Workflow DAG with crash recovery.
func AgentDAGWorkflow(ctx workflow.Context, in WorkflowInput) (WorkflowOutcome, error) {
	var a *Activities
	ctrlCtx := workflow.WithActivityOptions(ctx, controlActivityOpts)

	finalize := func(status, errMsg string) (WorkflowOutcome, error) {
		discCtx, _ := workflow.NewDisconnectedContext(ctx)
		_ = workflow.ExecuteActivity(workflow.WithActivityOptions(discCtx, controlActivityOpts), a.FinalizeRun, in.RunID, status, errMsg).Get(discCtx, nil)
		return WorkflowOutcome{RunID: in.RunID, Status: status, Error: errMsg}, nil
	}

	var plan agent.WorkflowPlanSnapshot
	if err := workflow.ExecuteActivity(ctrlCtx, a.LoadPlan, in.RunID).Get(ctx, &plan); err != nil {
		return finalize("FAILED", "load workflow plan: "+err.Error())
	}

	nodeByID := make(map[string]agent.WorkflowNode, len(plan.Def.Nodes))
	for _, n := range plan.Def.Nodes {
		nodeByID[n.ID] = n
	}
	outEdges := make(map[string][]agent.WorkflowEdge, len(plan.Def.Nodes))
	for _, e := range plan.Def.Edges {
		outEdges[e.Source] = append(outEdges[e.Source], e)
	}

	approvalCh := workflow.GetSignalChannel(ctx, SignalApproval)
	continueCh := workflow.GetSignalChannel(ctx, SignalContinue)
	retryCh := workflow.GetSignalChannel(ctx, SignalRetryStep)

	// executeNodeWithSignals runs one node until it SUCCEEDS, SKIPS, or the workflow is CANCELLED.
	executeNodeWithSignals := func(nctx workflow.Context, node agent.WorkflowNode) (cancelled bool, cancelMsg string) {
		for {
			if errors.Is(nctx.Err(), workflow.ErrCanceled) {
				return true, "workflow cancelled"
			}
			if node.Kind == agent.WFNodeHumanApproval {
				if err := workflow.ExecuteActivity(workflow.WithActivityOptions(nctx, controlActivityOpts), a.PauseForApproval, in.RunID, node.ID).Get(nctx, nil); err != nil {
					return true, err.Error()
				}
				hours := node.Config.ApprovalTimeoutHours
				if hours <= 0 {
					hours = 72
				}
				timerCtx, cancelTimer := workflow.WithCancel(nctx)
				timer := workflow.NewTimer(timerCtx, time.Duration(hours)*time.Hour)
				var sig agent.ApprovalSignalPayload
				var timedOut, gotSig, gotCancel bool
				sel := workflow.NewSelector(nctx)
				sel.AddReceive(approvalCh, func(c workflow.ReceiveChannel, _ bool) {
					c.Receive(nctx, &sig)
					gotSig = true
				})
				sel.AddFuture(timer, func(f workflow.Future) {
					if f.Get(nctx, nil) == nil {
						timedOut = true
					}
				})
				sel.AddReceive(nctx.Done(), func(workflow.ReceiveChannel, bool) {
					gotCancel = true
				})
				sel.Select(nctx)
				cancelTimer()
				if gotCancel || errors.Is(nctx.Err(), workflow.ErrCanceled) {
					return true, "cancelled while awaiting approval"
				}
				if timedOut {
					return true, fmt.Sprintf("approval checkpoint %q timed out after %dh", node.ID, hours)
				}
				if gotSig {
					if sig.NodeID == "" {
						sig.NodeID = node.ID
					}
					var rejectedCancel bool
					if err := workflow.ExecuteActivity(workflow.WithActivityOptions(nctx, controlActivityOpts), a.ApplyApprovalDecision, in.RunID, sig).Get(nctx, &rejectedCancel); err != nil {
						return true, err.Error()
					}
					if rejectedCancel {
						return true, "rejected at approval checkpoint " + node.ID
					}
					return false, ""
				}
				continue
			}

			var out agent.NodeActivityOutcome
			actCtx := workflow.WithActivityOptions(nctx, nodeActivityOpts(node))
			err := workflow.ExecuteActivity(actCtx, a.ExecuteNode, in.RunID, node.ID).Get(nctx, &out)
			if err != nil {
				if temporal.IsCanceledError(err) || errors.Is(nctx.Err(), workflow.ErrCanceled) {
					return true, "workflow cancelled"
				}
				// Mark node failed and suspend waiting for an operator /retry-step Signal or cancellation.
				_ = workflow.ExecuteActivity(workflow.WithActivityOptions(nctx, controlActivityOpts), a.MarkNodeFailed, in.RunID, node.ID, err.Error()).Get(nctx, nil)

				retryTimerCtx, cancelRetryTimer := workflow.WithCancel(nctx)
				retryTimer := workflow.NewTimer(retryTimerCtx, 7*24*time.Hour)
				var rsig agent.RetryStepSignalPayload
				var gotRetry, timedOut, gotCancel bool
				sel := workflow.NewSelector(nctx)
				sel.AddReceive(retryCh, func(c workflow.ReceiveChannel, _ bool) {
					c.Receive(nctx, &rsig)
					gotRetry = true
				})
				sel.AddFuture(retryTimer, func(f workflow.Future) {
					if f.Get(nctx, nil) == nil {
						timedOut = true
					}
				})
				sel.AddReceive(nctx.Done(), func(workflow.ReceiveChannel, bool) {
					gotCancel = true
				})
				sel.Select(nctx)
				cancelRetryTimer()
				if gotCancel || errors.Is(nctx.Err(), workflow.ErrCanceled) {
					return true, "workflow cancelled"
				}
				if timedOut {
					return true, "failed node retry window expired: " + err.Error()
				}
				if gotRetry {
					if rsig.NodeID == "" {
						rsig.NodeID = node.ID
					}
					if perr := workflow.ExecuteActivity(workflow.WithActivityOptions(nctx, controlActivityOpts), a.PrepareRetryNode, in.RunID, rsig).Get(nctx, nil); perr != nil {
						return true, perr.Error()
					}
					continue // re-execute this exact node without repeating completed upstream nodes!
				}
				return true, err.Error()
			}

			if out.WaitingForRequester {
				var csig agent.ContinueSignalPayload
				var gotCancel bool
				sel := workflow.NewSelector(nctx)
				sel.AddReceive(continueCh, func(c workflow.ReceiveChannel, _ bool) {
					c.Receive(nctx, &csig)
				})
				sel.AddReceive(nctx.Done(), func(workflow.ReceiveChannel, bool) {
					gotCancel = true
				})
				sel.Select(nctx)
				if gotCancel || errors.Is(nctx.Err(), workflow.ErrCanceled) {
					return true, "cancelled while waiting for requester"
				}
				continue
			}

			return false, ""
		}
	}

	executedParallelTargets := map[string]bool{}
	for _, nodeID := range plan.Order {
		if executedParallelTargets[nodeID] {
			continue
		}
		node := nodeByID[nodeID]
		cancelled, msg := executeNodeWithSignals(ctx, node)
		if cancelled {
			if errors.Is(ctx.Err(), workflow.ErrCanceled) || msg != "" {
				return finalize("CANCELLED", msg)
			}
			return finalize("CANCELLED", "cancelled")
		}

		// Fan out immediate PARALLEL child nodes concurrently via Temporal workflow.Go + WaitGroup.
		if node.Kind == agent.WFNodeParallel {
			targets := []agent.WorkflowNode{}
			for _, e := range outEdges[node.ID] {
				if e.Branch == "" {
					if tn, ok := nodeByID[e.Target]; ok && tn.Kind != agent.WFNodeHumanApproval {
						targets = append(targets, tn)
					}
				}
			}
			if len(targets) > 1 {
				wg := workflow.NewWaitGroup(ctx)
				branchCancel := false
				branchMsg := ""
				for _, tn := range targets {
					target := tn
					executedParallelTargets[target.ID] = true
					wg.Add(1)
					workflow.Go(ctx, func(gctx workflow.Context) {
						defer wg.Done()
						c, m := executeNodeWithSignals(gctx, target)
						if c && !branchCancel {
							branchCancel = true
							branchMsg = m
						}
					})
				}
				wg.Wait(ctx)
				if branchCancel {
					return finalize("CANCELLED", branchMsg)
				}
			}
		}
	}

	return finalize("SUCCEEDED", "")
}
