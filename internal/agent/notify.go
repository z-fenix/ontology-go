package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/acme/ontology/internal/notify"
)

func (rt *Runtime) notifyAgentApprovalRequested(ctx context.Context, app *Approval) {
	if rt == nil || rt.Notify == nil || app == nil {
		return
	}
	groups := []string{"approvers", "sys_admin", "platform_admin"}
	if r := strings.TrimSpace(app.RequiredApproverRole); r != "" {
		groups = []string{r}
	}
	if _, err := rt.Notify.Emit(ctx, notify.Event{
		Ontology:        app.Ontology,
		Category:        notify.CategoryAgentApproval,
		Severity:        notify.SeverityUrgent,
		Title:           fmt.Sprintf("智能体审批待办：%s", app.Title),
		Body:            app.Summary,
		DeepLink:        fmt.Sprintf("?page=agent&ontology=%s&session=%s&approval=%s", app.Ontology, app.SessionID, app.ApprovalID),
		ResourceKind:    "AgentApproval",
		ResourceID:      app.ApprovalID,
		RequesterID:     app.RequesterID,
		ExcludeActorID:  app.RequesterID,
		RecipientGroups: groups,
		SummaryFields: map[string]string{
			"kind":         string(app.Kind),
			"sessionId":    app.SessionID,
			"approverRole": strings.Join(groups, ","),
		},
		DedupeKey: "agent-approval:" + app.ApprovalID,
	}); err != nil {
		slog.WarnContext(ctx, "emit agent approval notification failed", "approvalId", app.ApprovalID, "err", err)
	}
}

func (rt *Runtime) notifyAgentApprovalDecided(ctx context.Context, app *Approval, decider string, approve bool, note string) {
	if rt == nil || rt.Notify == nil || app == nil || app.RequesterID == "" {
		return
	}
	outcome := "REJECTED"
	sev := notify.SeverityWarning
	if approve {
		outcome = "APPROVED"
		sev = notify.SeverityInfo
	}
	body := fmt.Sprintf("审批人 %s 对智能体操作「%s」作出 %s 决定。", decider, app.Title, outcome)
	if strings.TrimSpace(note) != "" {
		body += " 备注：" + strings.TrimSpace(note)
	}
	if _, err := rt.Notify.Emit(ctx, notify.Event{
		Ontology:       app.Ontology,
		Category:       notify.CategoryAgentApproval,
		Severity:       sev,
		Title:          fmt.Sprintf("智能体审批结果（%s）：%s", outcome, app.Title),
		Body:           body,
		DeepLink:       fmt.Sprintf("?page=agent&ontology=%s&session=%s&approval=%s", app.Ontology, app.SessionID, app.ApprovalID),
		ResourceKind:   "AgentApproval",
		ResourceID:     app.ApprovalID,
		RequesterID:    decider,
		ExcludeActorID: decider,
		RecipientUsers: []string{app.RequesterID},
		SummaryFields: map[string]string{
			"outcome": outcome,
			"decider": decider,
		},
		DedupeKey: fmt.Sprintf("agent-approval-decided:%s:%s", app.ApprovalID, outcome),
	}); err != nil {
		slog.WarnContext(ctx, "emit agent approval decision notification failed", "approvalId", app.ApprovalID, "err", err)
	}
}

func (rt *Runtime) notifyWorkflowApprovalRequested(ctx context.Context, run *WorkflowRun, node WorkflowNode, prompt string) {
	if rt == nil || rt.Notify == nil || run == nil {
		return
	}
	groups := []string{"approvers", "sys_admin", "platform_admin"}
	if r := strings.TrimSpace(node.Config.ApproverRole); r != "" {
		groups = []string{r}
	}
	title := fmt.Sprintf("工作流人工审批：%s / %s", run.WorkflowName, node.Label)
	if node.Label == "" {
		title = fmt.Sprintf("工作流人工审批：%s", run.WorkflowName)
	}
	if _, err := rt.Notify.Emit(ctx, notify.Event{
		Ontology:        run.Ontology,
		Category:        notify.CategoryAgentApproval,
		Severity:        notify.SeverityUrgent,
		Title:           title,
		Body:            prompt,
		DeepLink:        fmt.Sprintf("?page=agent&ontology=%s&tab=workflows&run=%s", run.Ontology, run.ID),
		ResourceKind:    "WorkflowRun",
		ResourceID:      run.ID,
		RequesterID:     run.TriggeredBy,
		ExcludeActorID:  run.TriggeredBy,
		RecipientGroups: groups,
		SummaryFields: map[string]string{
			"workflow": run.WorkflowName,
			"node":     node.ID,
		},
		DedupeKey: fmt.Sprintf("workflow-approval:%s:%s", run.ID, node.ID),
	}); err != nil {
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
