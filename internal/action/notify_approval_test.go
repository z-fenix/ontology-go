package action

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

func TestServiceNotifierRoutesActionNotifySideEffects(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	store := notify.NewMemStore()
	resolver := &notify.StaticRecipientResolver{
		UsersByID: map[string]notify.ResolvedRecipient{
			"ops_lead": {UserID: "ops_lead", Email: "ops@example.test"},
		},
		UsersByEmail: map[string]notify.ResolvedRecipient{
			"dispatcher@example.test": {UserID: "dispatcher", Email: "dispatcher@example.test"},
		},
	}
	svc := notify.NewService(store, resolver, nil, nil)
	notifier := &ServiceNotifier{Service: svc}

	if err := notifier.Notify(ctx, webhook.NotifyInput{
		ActionRID:      "ri.action.100",
		ActionType:     "dispatchWorkOrder",
		To:             "ops_lead, dispatcher@example.test",
		Template:       "wo_dispatched",
		IdempotencyKey: "ri.action.100:notify_ops",
		Data: map[string]any{
			"ontology": "mro",
			"orderId":  "WO-100",
		},
	}); err != nil {
		t.Fatalf("ServiceNotifier.Notify: %v", err)
	}

	items1, unread1, _ := store.ListInbox(ctx, "ops_lead", notify.InboxFilter{})
	items2, unread2, _ := store.ListInbox(ctx, "dispatcher", notify.InboxFilter{})
	if len(items1) != 1 || unread1 != 1 || items1[0].Category != notify.CategoryActionNotify {
		t.Fatalf("expected 1 ACTION_NOTIFY item for ops_lead, got %+v", items1)
	}
	if len(items2) != 1 || unread2 != 1 {
		t.Fatalf("expected 1 ACTION_NOTIFY item for dispatcher, got %+v", items2)
	}
}

func TestApprovalLifecycleEmitsNotificationsExcludingRequester(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	store := notify.NewMemStore()
	resolver := &notify.StaticRecipientResolver{
		UsersByGroup: map[string][]notify.ResolvedRecipient{
			"approvers": {
				{UserID: "alice", Email: "alice@example.test"},
				{UserID: "reviewer_chen", Email: "chen@example.test"},
			},
			"directors": {
				{UserID: "director_wu", Email: "wu@example.test"},
			},
		},
		UsersByID: map[string]notify.ResolvedRecipient{
			"alice": {UserID: "alice", Email: "alice@example.test"},
		},
	}
	notifySvc := notify.NewService(store, resolver, nil, nil)
	eng := &Engine{Notify: notifySvc}

	ar := &ApprovalRequest{
		ID:         "apr_test_99",
		Ontology:   "supply_chain",
		ActionType: "expediteSupplyOrder",
		Summary:    "Expedite ORD-99 submitted by alice",
		Actor:      Actor{ID: "alice"},
		Stages: []RequestStage{
			{ApprovalStage: spec.ApprovalStage{Name: "manager", ApproverGroups: []string{"approvers"}}},
			{ApprovalStage: spec.ApprovalStage{Name: "director", ApproverGroups: []string{"directors"}}},
		},
	}

	// Stage 0 created -> reviewer_chen gets inbox item, requester alice is excluded.
	eng.notifyApprovalStage(ctx, ar, 0, false)
	aliceItems, _, _ := store.ListInbox(ctx, "alice", notify.InboxFilter{})
	chenItems, _, _ := store.ListInbox(ctx, "reviewer_chen", notify.InboxFilter{})
	if len(aliceItems) != 0 {
		t.Fatalf("requester alice should not receive stage-0 approval inbox item, got %d", len(aliceItems))
	}
	if len(chenItems) != 1 || chenItems[0].Category != notify.CategoryActionApproval {
		t.Fatalf("reviewer_chen should receive 1 ACTION_APPROVAL item, got %+v", chenItems)
	}

	// Escalation -> director_wu notified.
	eng.notifyApprovalEscalated(ctx, ar, []string{"directors"})
	wuItems, _, _ := store.ListInbox(ctx, "director_wu", notify.InboxFilter{})
	if len(wuItems) != 1 {
		t.Fatalf("director_wu should receive escalation notification, got %+v", wuItems)
	}

	// Decision -> requester alice notified of APPROVED outcome.
	eng.notifyApprovalDecided(ctx, ar, "director_wu", ApprovalApplied, "looks good")
	aliceAfter, _, _ := store.ListInbox(ctx, "alice", notify.InboxFilter{})
	if len(aliceAfter) != 1 || aliceAfter[0].Severity != notify.SeverityInfo {
		t.Fatalf("alice should receive approval result notification, got %+v", aliceAfter)
	}
}
