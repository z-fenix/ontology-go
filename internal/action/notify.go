package action

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/webhook"
)

// LogNotifier records notifications in the service log. Used for local development and tests;
// production deployments wire ServiceNotifier backed by internal/notify (and optional ONTO_NOTIFY_URL).
type LogNotifier struct{}

// Notify implements workflow.Notifier.
func (LogNotifier) Notify(ctx context.Context, in webhook.NotifyInput) error {
	slog.InfoContext(ctx, "notification", "to", in.To, "template", in.Template,
		"actionType", in.ActionType, "actionRid", in.ActionRID, "data", in.Data)
	return nil
}

// ServiceNotifier routes ActionType sideEffects[].notifyTo events into the platform Notification Center
// (in-app inbox + configured SMTP/Feishu/DingTalk channels) and optionally delegates to a legacy webhook.
type ServiceNotifier struct {
	Service  *notify.Service
	Fallback interface {
		Notify(ctx context.Context, in webhook.NotifyInput) error
	}
}

// Notify implements workflow.Notifier. External channel queuing is durable and never blocks action commit.
func (n *ServiceNotifier) Notify(ctx context.Context, in webhook.NotifyInput) error {
	if n != nil && n.Service != nil {
		var users, groups, emails []string
		for _, raw := range strings.Split(in.To, ",") {
			t := strings.TrimSpace(raw)
			if t == "" {
				continue
			}
			switch {
			case strings.HasPrefix(t, "group:"):
				groups = append(groups, strings.TrimPrefix(t, "group:"))
			case strings.Contains(t, "@"):
				emails = append(emails, t)
			default:
				users = append(users, t)
			}
		}
		summary := map[string]string{
			"actionType": in.ActionType,
			"template":   in.Template,
		}
		for k, v := range in.Data {
			if v == nil {
				continue
			}
			summary[k] = fmt.Sprint(v)
		}
		ont := ""
		if v, ok := in.Data["ontology"]; ok {
			ont = fmt.Sprint(v)
		}
		title := fmt.Sprintf("操作通知：%s (%s)", in.ActionType, in.Template)
		if in.Template == "" {
			title = fmt.Sprintf("操作通知：%s", in.ActionType)
		}
		if _, err := n.Service.Emit(ctx, notify.Event{
			Ontology:        ont,
			Category:        notify.CategoryActionNotify,
			Severity:        notify.SeverityInfo,
			Title:           title,
			Body:            fmt.Sprintf("动作 %s（%s）触发通知模板 %s。", in.ActionType, in.ActionRID, in.Template),
			DeepLink:        "?page=ops",
			ResourceKind:    "ActionRun",
			ResourceID:      in.ActionRID,
			RecipientUsers:  users,
			RecipientGroups: groups,
			RecipientEmails: emails,
			SummaryFields:   summary,
			DedupeKey:       in.IdempotencyKey,
		}); err != nil {
			slog.WarnContext(ctx, "emit action notify side effect failed", "actionRid", in.ActionRID, "err", err)
		}
	}
	if n != nil && n.Fallback != nil {
		return n.Fallback.Notify(ctx, in)
	}
	return nil
}

func (e *Engine) emitNotification(ctx context.Context, ev notify.Event) {
	if e == nil || e.Notify == nil {
		return
	}
	if _, err := e.Notify.Emit(ctx, ev); err != nil {
		slog.WarnContext(ctx, "emit approval notification failed", "category", ev.Category, "resourceId", ev.ResourceID, "err", err)
	}
}

func (e *Engine) notifyApprovalStage(ctx context.Context, ar *ApprovalRequest, stageIdx int, isScenario bool) {
	if e == nil || e.Notify == nil || ar == nil || stageIdx < 0 || stageIdx >= len(ar.Stages) {
		return
	}
	st := ar.Stages[stageIdx]
	groups := append([]string(nil), st.ApproverGroups...)
	users := append([]string(nil), st.ApproverUsers...)
	if e.Delegations != nil && len(users) > 0 {
		if dels, derr := e.Delegations.FindActiveForDelegators(ctx, users, ar.Ontology, ar.ActionType, e.nowTime()); derr == nil {
			for _, d := range dels {
				if d.DelegateID != "" {
					users = append(users, d.DelegateID)
				}
			}
		}
	}
	if isScenario {
		groups = append(groups, e.ApproverGroups...)
	}
	if len(groups) == 0 && len(users) == 0 {
		groups = []string{"approvers", "sys_admin", "platform_admin"}
	}
	cat := notify.CategoryActionApproval
	resKind := "ApprovalRequest"
	title := fmt.Sprintf("待审批（阶段 %d/%d）：%s", stageIdx+1, len(ar.Stages), ar.ActionType)
	dedupePrefix := "action-approval"
	if isScenario || ar.ActionType == scenarioCommitAction {
		cat = notify.CategoryScenarioApproval
		resKind = "ScenarioApproval"
		title = fmt.Sprintf("沙箱提交待审批（阶段 %d/%d）", stageIdx+1, len(ar.Stages))
		dedupePrefix = "scenario-approval"
	}
	reqActor := person(ar.Actor)
	e.emitNotification(ctx, notify.Event{
		Ontology:        ar.Ontology,
		Category:        cat,
		Severity:        notify.SeverityUrgent,
		Title:           title,
		Body:            ar.Summary,
		DeepLink:        fmt.Sprintf("?page=approvals&ontology=%s&id=%s", ar.Ontology, ar.ID),
		ResourceKind:    resKind,
		ResourceID:      ar.ID,
		RequesterID:     reqActor,
		ExcludeActorID:  reqActor,
		RecipientUsers:  users,
		RecipientGroups: groups,
		SummaryFields: map[string]string{
			"actionType": ar.ActionType,
			"stage":      fmt.Sprintf("%d/%d (%s)", stageIdx+1, len(ar.Stages), st.Name),
		},
		DedupeKey: fmt.Sprintf("%s:%s:stage:%d", dedupePrefix, ar.ID, stageIdx),
	})
}

func (e *Engine) notifyApprovalEscalated(ctx context.Context, ar *ApprovalRequest, escalateGroups []string) {
	if e == nil || e.Notify == nil || ar == nil || len(escalateGroups) == 0 {
		return
	}
	cat := notify.CategoryActionApproval
	if ar.ActionType == scenarioCommitAction {
		cat = notify.CategoryScenarioApproval
	}
	reqActor := person(ar.Actor)
	e.emitNotification(ctx, notify.Event{
		Ontology:        ar.Ontology,
		Category:        cat,
		Severity:        notify.SeverityUrgent,
		Title:           fmt.Sprintf("审批超时升级：%s", ar.ActionType),
		Body:            fmt.Sprintf("审批单 %s 在阶段 %d 超时，已升级至 %s。", ar.ID, ar.CurrentStage+1, strings.Join(escalateGroups, ", ")),
		DeepLink:        fmt.Sprintf("?page=approvals&ontology=%s&id=%s", ar.Ontology, ar.ID),
		ResourceKind:    "ApprovalRequest",
		ResourceID:      ar.ID,
		RequesterID:     reqActor,
		ExcludeActorID:  reqActor,
		RecipientGroups: escalateGroups,
		SummaryFields: map[string]string{
			"actionType": ar.ActionType,
			"stage":      fmt.Sprintf("%d/%d", ar.CurrentStage+1, len(ar.Stages)),
		},
		DedupeKey: fmt.Sprintf("approval-escalate:%s:stage:%d", ar.ID, ar.CurrentStage),
	})
}

// notifyApprovalDecided tells the requester what was decided and what came of it: an approval alone does not mean that
// anything was changed. status is REJECTED, or the one that an approved request ended up with. The reason of a failure
// stays in the console, because notifications also leave it.
func (e *Engine) notifyApprovalDecided(ctx context.Context, ar *ApprovalRequest, decider, status, comment string) {
	if e == nil || e.Notify == nil || ar == nil {
		return
	}
	reqActor := person(ar.Actor)
	if reqActor == "" {
		return
	}
	cat := notify.CategoryActionApproval
	if ar.ActionType == scenarioCommitAction {
		cat = notify.CategoryScenarioApproval
	}
	outcome, sev := "APPROVED", notify.SeverityInfo
	title := fmt.Sprintf("审批结果（APPROVED）：%s", ar.ActionType)
	body := fmt.Sprintf("审批人 %s 对 %s 作出 APPROVED 决定。", decider, ar.ActionType)
	switch status {
	case ApprovalRejected:
		outcome, sev = status, notify.SeverityWarning
		title = fmt.Sprintf("审批结果（REJECTED）：%s", ar.ActionType)
		body = fmt.Sprintf("审批人 %s 对 %s 作出 REJECTED 决定。", decider, ar.ActionType)
	case ApprovalApproved: // but not carried out
		outcome, sev = "WAITING_FOR_REQUESTER", notify.SeverityUrgent
		title = fmt.Sprintf("已批准，等您执行：%s", ar.ActionType)
		body = fmt.Sprintf("审批人 %s 已批准 %s。它要以您的身份执行，但您的登录已过期，请登录后打开这张审批单，点击「执行」。", decider, ar.ActionType)
	case ApprovalConflict:
		outcome, sev = status, notify.SeverityWarning
		title = fmt.Sprintf("冲突，未执行：%s", ar.ActionType)
		body = fmt.Sprintf("审批人 %s 已批准 %s，但目标对象已变化（冲突，未执行），详情见这张审批单。", decider, ar.ActionType)
	case ApprovalFailed:
		outcome, sev = status, notify.SeverityWarning
		title = fmt.Sprintf("已批准，但执行失败：%s", ar.ActionType)
		body = fmt.Sprintf("审批人 %s 已批准 %s，但执行失败，失败原因见这张审批单。", decider, ar.ActionType)
	}
	if strings.TrimSpace(comment) != "" {
		body += " 意见：" + strings.TrimSpace(comment)
	}
	e.emitNotification(ctx, notify.Event{
		Ontology:       ar.Ontology,
		Category:       cat,
		Severity:       sev,
		Title:          title,
		Body:           body,
		DeepLink:       fmt.Sprintf("?page=approvals&ontology=%s&id=%s", ar.Ontology, ar.ID),
		ResourceKind:   "ApprovalRequest",
		ResourceID:     ar.ID,
		RequesterID:    decider,
		ExcludeActorID: decider,
		RecipientUsers: []string{reqActor},
		SummaryFields: map[string]string{
			"actionType": ar.ActionType,
			"outcome":    outcome,
			"decider":    decider,
		},
		DedupeKey: fmt.Sprintf("approval-decided:%s:%s", ar.ID, outcome),
	})
}
