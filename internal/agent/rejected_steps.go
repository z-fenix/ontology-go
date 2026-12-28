package agent

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/acme/ontology/internal/mcp"
)

// maxRejectedPerScenario is how many rejected requests about one sandbox are looked at. A sandbox with more of them is
// not used or committed any further, because some could be missed.
const maxRejectedPerScenario = 200

// stagedStep returns the sandbox step that a request asks to commit, or "" when it staged none itself.
func (a *Approval) stagedStep() string {
	if a.Kind != ApprovalScenarioPromote {
		return ""
	}
	if rid := strArg(a.Payload, "stepRid"); rid != "" {
		return rid
	}
	if strArg(a.Payload, "actionName") == "" { // asked to commit a sandbox as it was
		return ""
	}
	// Requests of earlier releases only have the sandbox as it was right after staging.
	if steps, _ := a.Diff["steps"].([]any); len(steps) > 0 {
		last, _ := steps[len(steps)-1].(map[string]any)
		return strArg(last, "actionRid")
	}
	return strArg(a.Diff, "actionRid")
}

// dropRejectedSteps removes from a sandbox every change that was rejected and is still staged there, and returns the
// actions that were rejected in it. While it fails, the sandbox must neither be committed nor staged in: a rejected
// change would take effect with the next approval.
func (rt *Runtime) dropRejectedSteps(ctx context.Context, backend *mcp.Backend, hdrs http.Header, ontology, scenarioID string) ([]string, error) {
	rejected, err := rt.Store.ListApprovals(ctx, ApprovalFilter{Ontology: ontology, ScenarioID: scenarioID, Status: ApprovalRejected, Limit: maxRejectedPerScenario})
	if err != nil || len(rejected) == 0 {
		return nil, err
	}
	if len(rejected) >= maxRejectedPerScenario {
		return nil, fmt.Errorf("sandbox %s has too many rejected changes", scenarioID)
	}
	det, err := backend.GetScenario(ctx, hdrs, scenarioID)
	if err != nil {
		return nil, err
	}
	staged := map[string]bool{}
	steps, _ := det["steps"].([]any)
	for _, s := range steps {
		step, _ := s.(map[string]any)
		staged[strArg(step, "actionRid")] = true
	}
	var names []string
	for _, app := range rejected { // the latest first, because later steps may build on earlier ones
		rid := app.stagedStep()
		if rid == "" {
			continue
		}
		names = append(names, strArg(app.Payload, "actionName"))
		if !staged[rid] {
			continue
		}
		if _, err := backend.RemoveScenarioStep(ctx, hdrs, scenarioID, rid); err != nil {
			return nil, fmt.Errorf("remove the rejected change %s from sandbox %s: %w", strArg(app.Payload, "actionName"), scenarioID, err)
		}
	}
	return names, nil
}

// withdrawRejected takes a change that was just rejected out of its sandbox, and tells what came of it. It acts as the
// owner of the session, or as the decider where the owner's credentials are gone. When neither may do it, the change
// stays staged until the sandbox is used again, see dropRejectedSteps.
func (rt *Runtime) withdrawRejected(ctx context.Context, sess *Session, app *Approval, owner, decider Caller) string {
	rid, scenarioID := app.stagedStep(), strArg(app.Payload, "scenarioId")
	if rid == "" || scenarioID == "" {
		return ""
	}
	backend := rt.backendFor(sess.Ontology)
	_, err := backend.RemoveScenarioStep(ctx, owner.Headers(""), scenarioID, rid)
	if err != nil && decider.ID != owner.ID {
		_, err = backend.RemoveScenarioStep(ctx, decider.Headers(""), scenarioID, rid)
	}
	if err != nil {
		slog.WarnContext(ctx, "a rejected change is still in its sandbox", "approvalId", app.ApprovalID, "scenarioId", scenarioID, "err", err)
		return fmt.Sprintf("这项改动还没有从沙箱 %s 移除；移除之前，这个沙箱不能通过智能体审批合并。", scenarioID)
	}
	return fmt.Sprintf("这项改动已从沙箱 %s 移除。", scenarioID)
}
