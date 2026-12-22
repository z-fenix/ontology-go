package notify

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func openTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DB_DSN not set; skipping PostgreSQL notification integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestPGStoreStrictTenantRLSIsolationAndLifecycle(t *testing.T) {
	pool := openTestPool(t)
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), "org_notify_alpha"), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), "org_notify_beta"), true)

	// Verify strict RLS role availability.
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("strict RLS role check failed: %v", err)
	}

	store := NewPGStore(pool)
	svc := NewService(store, nil, nil, nil)

	// 1. Channel CRUD + duplicate name conflict + cross-tenant RLS isolation.
	chA, err := svc.CreateChannel(ctxAlpha, "admin_a", ChannelInput{
		Name:       "ops-feishu",
		Kind:       ChannelFeishu,
		EventTypes: []string{CategoryActionApproval, CategoryProposalReview},
		Config:     map[string]any{"webhookUrl": "https://open.feishu.cn/open-apis/bot/v2/hook/alpha"},
		SecretRef:  "vault://feishu-alpha",
	})
	if err != nil {
		t.Fatalf("CreateChannel alpha: %v", err)
	}
	t.Cleanup(func() { _ = store.DeleteChannel(ctxAlpha, chA.ID) })

	// Duplicate name in same org returns 409 CHANNEL_NAME_EXISTS.
	var dupErr *apperr.Error
	if _, err := svc.CreateChannel(ctxAlpha, "admin_a", ChannelInput{
		Name:   "ops-feishu",
		Kind:   ChannelFeishu,
		Config: map[string]any{"webhookUrl": "https://open.feishu.cn/open-apis/bot/v2/hook/dup"},
	}); !errors.As(err, &dupErr) || dupErr.Code != "CHANNEL_NAME_EXISTS" {
		t.Fatalf("expected CHANNEL_NAME_EXISTS, got %v", err)
	}

	// Same channel name in beta org is allowed and completely isolated from alpha.
	chB, err := svc.CreateChannel(ctxBeta, "admin_b", ChannelInput{
		Name:   "ops-feishu",
		Kind:   ChannelDingTalk,
		Config: map[string]any{"webhookUrl": "https://oapi.dingtalk.com/robot/send?access_token=beta"},
	})
	if err != nil {
		t.Fatalf("CreateChannel beta: %v", err)
	}
	t.Cleanup(func() { _ = store.DeleteChannel(ctxBeta, chB.ID) })

	alphaChs, err := store.ListChannels(ctxAlpha)
	if err != nil || len(alphaChs) != 1 || alphaChs[0].ID != chA.ID {
		t.Fatalf("alpha channels leaked or missing: %+v err=%v", alphaChs, err)
	}
	if _, err := store.GetChannel(ctxBeta, chA.ID); err == nil {
		t.Fatalf("strict RLS violation: org_beta read org_alpha channel %s", chA.ID)
	}

	// 2. Inbox insert, dedupe idempotency, unread count, mark read, cross-tenant isolation.
	now := time.Now().UTC()
	created, err := store.InsertInboxItem(ctxAlpha, InboxItem{
		ID:           "ntf_pg_1",
		RecipientID:  "reviewer_a",
		Ontology:     "supply_chain",
		Category:     CategoryActionApproval,
		Severity:     SeverityUrgent,
		Title:        "Approve expedite order",
		Body:         "Order #101 waiting",
		DeepLink:     "?page=approvals&id=apr_101",
		ResourceKind: "ApprovalRequest",
		ResourceID:   "apr_101",
		RequesterID:  "alice",
		Metadata:     map[string]any{"sanitized": true},
		DedupeKey:    "pg-dedupe-101",
		CreatedAt:    now,
	})
	if err != nil || !created {
		t.Fatalf("InsertInboxItem first: created=%v err=%v", created, err)
	}
	createdDup, err := store.InsertInboxItem(ctxAlpha, InboxItem{
		ID:          "ntf_pg_dup",
		RecipientID: "reviewer_a",
		Category:    CategoryActionApproval,
		Severity:    SeverityUrgent,
		Title:       "Duplicate",
		DedupeKey:   "pg-dedupe-101",
		CreatedAt:   now,
	})
	if err != nil || createdDup {
		t.Fatalf("InsertInboxItem dedupe: created=%v err=%v", createdDup, err)
	}

	betaItems, betaUnread, err := store.ListInbox(ctxBeta, "reviewer_a", InboxFilter{})
	if err != nil || len(betaItems) != 0 || betaUnread != 0 {
		t.Fatalf("strict RLS violation: org_beta saw org_alpha inbox items: %+v", betaItems)
	}

	items, unread, err := store.ListInbox(ctxAlpha, "reviewer_a", InboxFilter{UnreadOnly: true})
	if err != nil || len(items) != 1 || unread != 1 {
		t.Fatalf("ListInbox alpha: len=%d unread=%d err=%v", len(items), unread, err)
	}
	marked, err := store.MarkInboxRead(ctxAlpha, "reviewer_a", "ntf_pg_1")
	if err != nil || marked.ReadAt == nil {
		t.Fatalf("MarkInboxRead: %+v err=%v", marked, err)
	}
	_, unreadAfter, _ := store.ListInbox(ctxAlpha, "reviewer_a", InboxFilter{})
	if unreadAfter != 0 {
		t.Fatalf("expected 0 unread after mark read, got %d", unreadAfter)
	}

	// 3. User preferences upsert & isolation.
	if err := store.UpsertPreferences(ctxAlpha, "reviewer_a", []UserPreference{{
		Category:        CategoryActionApproval,
		InAppEnabled:    true,
		EmailEnabled:    false,
		FeishuEnabled:   true,
		DingTalkEnabled: false,
	}}); err != nil {
		t.Fatalf("UpsertPreferences: %v", err)
	}
	prefsAlpha, err := store.ListPreferences(ctxAlpha, "reviewer_a")
	if err != nil || len(prefsAlpha) != len(AllCategories) {
		t.Fatalf("ListPreferences alpha: len=%d err=%v", len(prefsAlpha), err)
	}
	if prefsAlpha[0].EmailEnabled != false || prefsAlpha[0].FeishuEnabled != true {
		t.Fatalf("unexpected alpha preference: %+v", prefsAlpha[0])
	}
	prefsBeta, _ := store.ListPreferences(ctxBeta, "reviewer_a")
	if !prefsBeta[0].EmailEnabled {
		t.Fatalf("strict RLS violation: alpha preference leaked to beta: %+v", prefsBeta[0])
	}

	// 4. Durable delivery queue: Enqueue -> Claim (FOR UPDATE SKIP LOCKED) -> Retry -> DeadLetter -> RetryDeadLetter -> Sent.
	dID := "ndl_pg_1"
	okDeliv, err := store.EnqueueDelivery(ctxAlpha, Delivery{
		ID:              dID,
		InboxItemID:     "ntf_pg_1",
		ChannelID:       chA.ID,
		ChannelKind:     chA.Kind,
		RecipientID:     "reviewer_a",
		RecipientTarget: chA.Name,
		Subject:         "Approve expedite order",
		Payload:         map[string]any{"title": "Approve expedite order", "sanitized": true},
		Status:          DeliveryPending,
		MaxAttempts:     5,
		NextAttemptAt:   now.Add(-time.Second),
		DedupeKey:       "pg-deliv-101",
		CreatedAt:       now,
		UpdatedAt:       now,
	})
	if err != nil || !okDeliv {
		t.Fatalf("EnqueueDelivery: ok=%v err=%v", okDeliv, err)
	}
	claimedBeta, err := store.ClaimPendingDeliveries(ctxBeta, 10, now)
	if err != nil || len(claimedBeta) != 0 {
		t.Fatalf("strict RLS violation: beta claimed alpha delivery: %+v err=%v", claimedBeta, err)
	}
	claimed, err := store.ClaimPendingDeliveries(ctxAlpha, 10, now)
	if err != nil || len(claimed) != 1 || claimed[0].ID != dID || claimed[0].Attempts != 1 || claimed[0].Status != DeliverySending {
		t.Fatalf("ClaimPendingDeliveries alpha: %+v err=%v", claimed, err)
	}
	if err := store.MarkDeliveryDeadLetter(ctxAlpha, dID, "egress denied"); err != nil {
		t.Fatalf("MarkDeliveryDeadLetter: %v", err)
	}
	dlCount, err := store.CountDeadLetters(ctxAlpha)
	if err != nil || dlCount != 1 {
		t.Fatalf("CountDeadLetters alpha: %d err=%v", dlCount, err)
	}
	if _, err := store.RetryDeadLetter(ctxBeta, dID); err == nil {
		t.Fatalf("strict RLS violation: beta retried alpha dead letter")
	}
	retried, err := store.RetryDeadLetter(ctxAlpha, dID)
	if err != nil || retried.Status != DeliveryPending || retried.Attempts != 0 {
		t.Fatalf("RetryDeadLetter alpha: %+v err=%v", retried, err)
	}
	if err := store.MarkDeliverySent(ctxAlpha, dID, time.Now().UTC()); err != nil {
		t.Fatalf("MarkDeliverySent: %v", err)
	}
	sentList, err := store.ListDeliveries(ctxAlpha, DeliveryFilter{Status: DeliverySent})
	if err != nil || len(sentList) != 1 || sentList[0].SentAt == nil {
		t.Fatalf("ListDeliveries SENT: %+v err=%v", sentList, err)
	}
}

func TestPGIAMRecipientResolverGroupExpansionAndExclusion(t *testing.T) {
	pool := openTestPool(t)
	orgID := "org_notify_iam_test"
	ctx := tenant.WithOrg(context.Background(), orgID)

	// Seed IAM org, group, and users directly for deterministic test.
	_, err := pool.Exec(ctx, `
INSERT INTO iam.organization (id, name, display_name, status)
VALUES ($1, $1, 'Notify IAM Test Org', 'ACTIVE')
ON CONFLICT (id) DO NOTHING`, orgID)
	if err != nil {
		t.Fatalf("seed org: %v", err)
	}
	_, err = pool.Exec(ctx, `
INSERT INTO iam.group (id, org_id, name, display_name, path)
VALUES ('grp_ntf_1', $1, 'supply_approvers', 'Supply Approvers', '/supply_approvers')
ON CONFLICT (id) DO NOTHING`, orgID)
	if err != nil {
		t.Fatalf("seed group: %v", err)
	}
	_, err = pool.Exec(ctx, `
INSERT INTO iam.user (id, org_id, username, email, display_name, status, primary_group_id)
VALUES
  ('usr_ntf_1', $1, 'alice_req', 'alice@ntf.test', 'Alice Req', 'ACTIVE', 'grp_ntf_1'),
  ('usr_ntf_2', $1, 'chen_rev', 'chen@ntf.test', 'Chen Rev', 'ACTIVE', 'grp_ntf_1'),
  ('usr_ntf_3', $1, 'disabled_u', 'disabled@ntf.test', 'Disabled User', 'DISABLED', 'grp_ntf_1')
ON CONFLICT (id) DO NOTHING`, orgID)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM iam.user WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM iam.group WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM iam.organization WHERE id = $1`, orgID)
	})

	resolver := NewPGIAMRecipientResolver(pool)
	got, err := resolver.Resolve(ctx, nil, []string{"supply_approvers"}, []string{"external@partner.test"}, "alice_req")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 recipients (chen_rev + external@partner.test; alice_req excluded & disabled_u skipped), got %+v", got)
	}
	if got[0].UserID != "chen_rev" || got[0].Email != "chen@ntf.test" {
		t.Fatalf("unexpected first recipient: %+v", got[0])
	}
	if got[1].UserID != "" || got[1].Email != "external@partner.test" {
		t.Fatalf("unexpected second recipient: %+v", got[1])
	}
}
