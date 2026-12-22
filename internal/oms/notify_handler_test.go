package oms

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/tenant"
)

func TestOMSNotificationRoutesRBACAndSSEStream(t *testing.T) {
	store := notify.NewMemStore()
	svc := notify.NewService(store, nil, nil, nil)
	hub := NewNotifyHub()

	h := NewHandler(NewService(nil), nil, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	h.SetNotifications(svc, hub)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path, actor, groups string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. Non-owner is blocked from managing channels (403).
	resp := doReq(http.MethodGet, "/api/v1/notifications/channels", "alice", "operators", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner channel listing, got %d", resp.StatusCode)
	}

	// 2. Owner creates a Feishu channel and lists it.
	resp = doReq(http.MethodPost, "/api/v1/notifications/channels", "admin", "sys_admin", notify.ChannelInput{
		Name:   "feishu-approvals",
		Kind:   notify.ChannelFeishu,
		Config: map[string]any{"webhookUrl": "https://open.feishu.cn/open-apis/bot/v2/hook/test"},
	})
	var ch notify.Channel
	_ = json.NewDecoder(resp.Body).Decode(&ch)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || ch.ID == "" {
		t.Fatalf("expected 201 created channel, got %d (%+v)", resp.StatusCode, ch)
	}

	// 3. Emit an inbox notification for reviewer_chen and verify inbox + mark-read + preferences.
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	if _, err := svc.Emit(ctx, notify.Event{
		Ontology:       "supply_chain",
		Category:       notify.CategoryActionApproval,
		Severity:       notify.SeverityUrgent,
		Title:          "Approve expedite order",
		Body:           "Order #888 needs approval",
		RecipientUsers: []string{"reviewer_chen"},
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	resp = doReq(http.MethodGet, "/api/v1/notifications/inbox?unreadOnly=true", "reviewer_chen", "approvers", nil)
	var inboxResp struct {
		Data        []notify.InboxItem `json:"data"`
		UnreadCount int                `json:"unreadCount"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&inboxResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(inboxResp.Data) != 1 || inboxResp.UnreadCount != 1 {
		t.Fatalf("unexpected inbox response: status=%d body=%+v", resp.StatusCode, inboxResp)
	}

	resp = doReq(http.MethodPost, "/api/v1/notifications/inbox/"+inboxResp.Data[0].ID+"/read", "reviewer_chen", "approvers", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on mark read, got %d", resp.StatusCode)
	}

	resp = doReq(http.MethodPut, "/api/v1/notifications/preferences", "reviewer_chen", "approvers", map[string]any{
		"preferences": []notify.UserPreference{{
			Category:        notify.CategoryActionApproval,
			InAppEnabled:    true,
			EmailEnabled:    false,
			FeishuEnabled:   true,
			DingTalkEnabled: false,
		}},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on put preferences, got %d", resp.StatusCode)
	}

	// 4. Verify SSE stream filters strictly by (orgID, recipientID) and delivers live events.
	sseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/api/v1/notifications/stream", nil)
	sseReq.Header.Set("X-Actor", "reviewer_chen")
	sseReq.Header.Set("X-Actor-Groups", "approvers")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE headers: status=%d ct=%q", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}

	sc := bufio.NewScanner(sseResp.Body)
	gotReady := false
	gotLive := false
	published := false
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ready") {
			gotReady = true
			if !published {
				published = true
				// Publish unrelated user + unrelated org first (must be filtered out), then matching event.
				hub.Publish(notify.StreamEvent{OrgID: tenant.DefaultOrgID, RecipientID: "other_user", ItemID: "ntf_other", Title: "Other"})
				hub.Publish(notify.StreamEvent{OrgID: "other_org", RecipientID: "reviewer_chen", ItemID: "ntf_org", Title: "Wrong Org"})
				hub.Publish(notify.StreamEvent{OrgID: tenant.DefaultOrgID, RecipientID: "reviewer_chen", ItemID: "ntf_live_1", Category: notify.CategoryActionApproval, Title: "Live Approval"})
			}
		}
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, "ntf_other") {
			t.Fatalf("SSE leaked another user's notification: %s", line)
		}
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, "ntf_org") {
			t.Fatalf("SSE leaked another tenant's notification: %s", line)
		}
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, "ntf_live_1") {
			gotLive = true
			cancel()
			break
		}
	}
	if !gotReady || !gotLive {
		t.Fatalf("expected SSE ready + live notification, gotReady=%v gotLive=%v", gotReady, gotLive)
	}
}
