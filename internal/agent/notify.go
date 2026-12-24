package agent

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/notify"
)

// notifyAgentApprovalRequested tells the people who may decide app, as authorizeDecision has it: the approver role
// without the requester, or the owner of the session if no role is asked for.
func (rt *Runtime) notifyAgentApprovalRequested(ctx context.Context, app *Approval, sess *Session) {
	if rt == nil || rt.Notify == nil || app == nil || sess == nil {
		return
	}
	ev := notify.Event{
		Ontology:     app.Ontology,
		Category:     notify.CategoryAgentApproval,
		Severity:     notify.SeverityUrgent,
		Title:        fmt.Sprintf("智能体审批待办：%s", app.Title),
		Body:         app.Summary,
		DeepLink:     fmt.Sprintf("?page=agent&ontology=%s&session=%s&approval=%s", app.Ontology, app.SessionID, app.ApprovalID),
		ResourceKind: "AgentApproval",
		ResourceID:   app.ApprovalID,
		RequesterID:  app.RequesterID,
		SummaryFields: map[string]string{
			"kind":      string(app.Kind),
			"sessionId": app.SessionID,
		},
		DedupeKey: "agent-approval:" + app.ApprovalID,
	}
	if role := strings.TrimSpace(app.RequiredApproverRole); role != "" {
		ev.RecipientGroups, ev.ExcludeActorID = []string{role}, app.RequesterID
		ev.SummaryFields["approverRole"] = role
	} else {
		ev.RecipientUsers = []string{sess.ActorID}
	}
	if _, err := rt.Notify.Emit(ctx, ev); err != nil {
		slog.WarnContext(ctx, "emit agent approval notification failed", "approvalId", app.ApprovalID, "err", err)
	}
}

// notifyAgentApprovalDecided tells the requester what was decided and what came of it: an approval alone does not mean
// that anything was changed. The reason of a failure stays in the console, because notifications also leave it.
func (rt *Runtime) notifyAgentApprovalDecided(ctx context.Context, app *Approval, out outcome) {
	if rt == nil || rt.Notify == nil || app == nil || app.RequesterID == "" {
		return
	}
	result, sev := "APPROVED", notify.SeverityInfo
	title := fmt.Sprintf("智能体审批结果（APPROVED）：%s", app.Title)
	body := fmt.Sprintf("审批人 %s 对智能体操作「%s」作出 APPROVED 决定。", app.DecidedBy, app.Title)
	switch status := strArg(out.payload, "approvalStatus"); {
	case app.Status != ApprovalApproved:
		result, sev = "REJECTED", notify.SeverityWarning
		title = fmt.Sprintf("智能体审批结果（REJECTED）：%s", app.Title)
		body = fmt.Sprintf("审批人 %s 对智能体操作「%s」作出 REJECTED 决定。", app.DecidedBy, app.Title)
	case status == waitingForRequester:
		result, sev = waitingForRequester, notify.SeverityUrgent
		title = fmt.Sprintf("已批准，等您继续执行：%s", app.Title)
		body = fmt.Sprintf("审批人 %s 已批准智能体操作「%s」。批准时您的登录已过期，操作尚未执行，请登录后打开这条审批，点击「继续执行」。", app.DecidedBy, app.Title)
	case out.failed:
		result, sev = ExecutionFailed, notify.SeverityWarning
		title = fmt.Sprintf("已批准，但执行失败：%s", app.Title)
		body = fmt.Sprintf("审批人 %s 已批准智能体操作「%s」，但执行失败，失败原因见这条审批。", app.DecidedBy, app.Title)
	case status == "PENDING_APPROVAL":
		body += "该动作类型另有审批流程，全部审批通过后才会生效。"
	}
	if note := strings.TrimSpace(app.DecisionNote); note != "" {
		body += " 备注：" + note
	}
	if _, err := rt.Notify.Emit(context.WithoutCancel(ctx), notify.Event{
		Ontology:       app.Ontology,
		Category:       notify.CategoryAgentApproval,
		Severity:       sev,
		Title:          title,
		Body:           body,
		DeepLink:       fmt.Sprintf("?page=agent&ontology=%s&session=%s&approval=%s", app.Ontology, app.SessionID, app.ApprovalID),
		ResourceKind:   "AgentApproval",
		ResourceID:     app.ApprovalID,
		RequesterID:    app.DecidedBy,
		ExcludeActorID: app.DecidedBy,
		RecipientUsers: []string{app.RequesterID},
		SummaryFields: map[string]string{
			"outcome": result,
			"decider": app.DecidedBy,
		},
		DedupeKey: fmt.Sprintf("agent-approval-decided:%s:%s", app.ApprovalID, result),
	}); err != nil {
		slog.WarnContext(ctx, "emit agent approval decision notification failed", "approvalId", app.ApprovalID, "err", err)
	}
}

// notifyWorkflowApprovalRequested tells the approver role of a step, without whoever started the run. A step without
// a role is a confirmation: only whoever started the run is told, although administrators may confirm it as well.
func (rt *Runtime) notifyWorkflowApprovalRequested(ctx context.Context, run *WorkflowRun, node WorkflowNode, prompt string) {
	if rt == nil || rt.Notify == nil || run == nil {
		return
	}
	title := fmt.Sprintf("工作流人工审批：%s / %s", run.WorkflowName, node.Label)
	if node.Label == "" {
		title = fmt.Sprintf("工作流人工审批：%s", run.WorkflowName)
	}
	ev := notify.Event{
		Ontology:     run.Ontology,
		Category:     notify.CategoryAgentApproval,
		Severity:     notify.SeverityUrgent,
		Title:        title,
		Body:         prompt,
		DeepLink:     fmt.Sprintf("?page=agent&ontology=%s&tab=workflows&run=%s", run.Ontology, run.ID),
		ResourceKind: "WorkflowRun",
		ResourceID:   run.ID,
		RequesterID:  run.TriggeredBy,
		SummaryFields: map[string]string{
			"workflow": run.WorkflowName,
			"node":     node.ID,
		},
		DedupeKey: fmt.Sprintf("workflow-approval:%s:%s", run.ID, node.ID),
	}
	if role := strings.TrimSpace(node.Config.ApproverRole); role != "" {
		ev.RecipientGroups, ev.ExcludeActorID = []string{role}, run.TriggeredBy
	} else {
		ev.RecipientUsers = []string{run.TriggeredBy}
	}
	if _, err := rt.Notify.Emit(ctx, ev); err != nil {
		slog.WarnContext(ctx, "emit workflow approval notification failed", "runId", run.ID, "nodeId", node.ID, "err", err)
	}
}

func (rt *Runtime) notifyWorkflowApprovalDecided(ctx context.Context, run *WorkflowRun, nodeID, decider, decision, comment string) {
	if rt == nil || rt.Notify == nil || run == nil || run.TriggeredBy == "" {
		return
	}
	sev := notify.SeverityInfo
	if decision == "REJECT" {
		sev = notify.SeverityWarning
	}
	body := fmt.Sprintf("审批人 %s 对工作流 %s 的节点 %s 作出 %s 决定。", decider, run.WorkflowName, nodeID, decision)
	if strings.TrimSpace(comment) != "" {
		body += " 备注：" + strings.TrimSpace(comment)
	}
	if _, err := rt.Notify.Emit(ctx, notify.Event{
		Ontology:       run.Ontology,
		Category:       notify.CategoryAgentApproval,
		Severity:       sev,
		Title:          fmt.Sprintf("工作流审批结果（%s）：%s", decision, run.WorkflowName),
		Body:           body,
		DeepLink:       fmt.Sprintf("?page=agent&ontology=%s&tab=workflows&run=%s", run.Ontology, run.ID),
		ResourceKind:   "WorkflowRun",
		ResourceID:     run.ID,
		RequesterID:    decider,
		ExcludeActorID: decider,
		RecipientUsers: []string{run.TriggeredBy},
		SummaryFields: map[string]string{
			"workflow": run.WorkflowName,
			"decision": decision,
			"decider":  decider,
		},
		DedupeKey: fmt.Sprintf("workflow-approval-decided:%s:%s:%s", run.ID, nodeID, decision),
	}); err != nil {
		slog.WarnContext(ctx, "emit workflow decision notification failed", "runId", run.ID, "nodeId", nodeID, "err", err)
	}
}

// notifyWorkflowStopped tells whoever started a run that it stopped after somebody else took a decision in it: it waits
// for them to come back, or a step failed. The reason of a failure stays in the console, because notifications also
// leave it.
func (rt *Runtime) notifyWorkflowStopped(ctx context.Context, run *WorkflowRun) {
	if rt == nil || rt.Notify == nil || run == nil || run.TriggeredBy == "" {
		return
	}
	var title, body string
	sev := notify.SeverityUrgent
	switch {
	case run.Status == waitingForRequester:
		title = fmt.Sprintf("工作流等您继续执行：%s", run.WorkflowName)
		body = fmt.Sprintf("工作流 %s 的后续步骤要以您的身份执行，但您的登录已过期。请登录后打开这个工作流，点击「继续执行」。", run.WorkflowName)
	case run.Status == "FAILED" && run.ResumedBy != "" && run.ResumedBy != run.TriggeredBy && run.ResumedBy != run.StartedVia:
		sev = notify.SeverityWarning
		title = fmt.Sprintf("工作流在审批后执行失败：%s", run.WorkflowName)
		body = fmt.Sprintf("工作流 %s 在审批之后的步骤执行失败，失败原因见这个工作流。", run.WorkflowName)
	default:
		return
	}
	steps := []string{} // that stopped, and how often they were tried: a run can stop more than once
	for id, st := range run.NodeStates {
		if st.Status == run.Status {
			steps = append(steps, fmt.Sprintf("%s#%d", id, st.Attempts))
		}
	}
	slices.Sort(steps)
	if _, err := rt.Notify.Emit(context.WithoutCancel(ctx), notify.Event{
		Ontology:       run.Ontology,
		Category:       notify.CategoryAgentApproval,
		Severity:       sev,
		Title:          title,
		Body:           body,
		DeepLink:       fmt.Sprintf("?page=agent&ontology=%s&tab=workflows&run=%s", run.Ontology, run.ID),
		ResourceKind:   "WorkflowRun",
		ResourceID:     run.ID,
		RequesterID:    run.TriggeredBy,
		RecipientUsers: []string{run.TriggeredBy},
		SummaryFields: map[string]string{
			"workflow": run.WorkflowName,
			"outcome":  run.Status,
		},
		DedupeKey: fmt.Sprintf("workflow-stopped:%s:%s:%s", run.ID, run.Status, strings.Join(steps, ",")),
	}); err != nil {
		slog.WarnContext(ctx, "emit workflow notification failed", "runId", run.ID, "status", run.Status, "err", err)
	}
}
