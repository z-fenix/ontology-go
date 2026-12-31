package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

type mapSecrets struct {
	mu     sync.Mutex
	vals   map[string]string
	calls  int
	orgVal map[string]map[string]string
}

func (m *mapSecrets) Secret(_ context.Context, ref string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	v, ok := m.vals[ref]
	if !ok {
		return "", fmt.Errorf("secret %q not found", ref)
	}
	return v, nil
}

func (m *mapSecrets) OrganizationSecret(ctx context.Context, ref string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	org := tenant.OrgFrom(ctx)
	if m.orgVal != nil && m.orgVal[org] != nil {
		if v, ok := m.orgVal[org][ref]; ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("org %q secret %q not found", org, ref)
}

type capturedMail struct {
	authPlain string
	mailFrom  string
	rcptTo    []string
	data      string
}

func startLocalSMTPServer(t *testing.T, advertiseSTARTTLS bool, rejectNext bool) (addr string, mails *[]capturedMail, mu *sync.Mutex) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen smtp: %v", err)
	}
	var lock sync.Mutex
	var captured []capturedMail
	var failOnce atomic.Bool
	failOnce.Store(rejectNext)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				w := bufio.NewWriter(c)
				writeLine := func(s string) {
					_, _ = w.WriteString(s + "\r\n")
					_ = w.Flush()
				}
				writeLine("220 local-smtp.test ESMTP")
				var cur capturedMail
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
						writeLine("250-local-smtp.test")
						if advertiseSTARTTLS {
							writeLine("250-STARTTLS")
						}
						writeLine("250 AUTH PLAIN")
					case strings.HasPrefix(upper, "AUTH PLAIN "):
						raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(line[len("AUTH PLAIN "):]))
						cur.authPlain = string(raw)
						writeLine("235 Authentication successful")
					case strings.HasPrefix(upper, "MAIL FROM:"):
						cur.mailFrom = strings.TrimSpace(line[len("MAIL FROM:"):])
						writeLine("250 OK")
					case strings.HasPrefix(upper, "RCPT TO:"):
						if failOnce.CompareAndSwap(true, false) {
							writeLine("451 Temporary local error")
							continue
						}
						cur.rcptTo = append(cur.rcptTo, strings.TrimSpace(line[len("RCPT TO:"):]))
						writeLine("250 OK")
					case upper == "DATA":
						writeLine("354 Start mail input")
						var body strings.Builder
						for {
							dl, derr := r.ReadString('\n')
							if derr != nil {
								return
							}
							if dl == ".\r\n" || dl == ".\n" {
								break
							}
							body.WriteString(dl)
						}
						cur.data = body.String()
						lock.Lock()
						captured = append(captured, cur)
						lock.Unlock()
						cur = capturedMail{}
						writeLine("250 Queued")
					case upper == "QUIT":
						writeLine("221 Bye")
						return
					default:
						writeLine("250 OK")
					}
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String(), &captured, &lock
}

func TestSMTPProtocolDeliveryAndNoSilentTLSDowngrade(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	addr, mails, mu := startLocalSMTPServer(t, false, false)
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	store := NewMemStore()
	sec := &mapSecrets{vals: map[string]string{"vault://smtp-pass": "s3cr3t-smtp-pw"}}
	egress := secrets.NewEgressStore(nil, host)
	svc := NewService(store, nil, sec, egress)
	svc.ConsoleBaseURL = "https://console.example.test"

	// 1. Verify tlsMode=starttls fails permanently when server does not advertise STARTTLS (no silent downgrade).
	chStartTLS, err := svc.CreateChannel(ctx, "sys_admin", ChannelInput{
		Name:      "smtp-strict",
		Kind:      ChannelEmailSMTP,
		SecretRef: "vault://smtp-pass",
		Config: map[string]any{
			"host":        host,
			"port":        port,
			"tlsMode":     "starttls",
			"username":    "mailer",
			"fromAddress": "noreply@ontology.test",
		},
	})
	if err != nil {
		t.Fatalf("CreateChannel starttls: %v", err)
	}
	err = svc.DispatchDelivery(ctx, chStartTLS, Delivery{
		ID:              "ndl_tls_check",
		ChannelID:       chStartTLS.ID,
		ChannelKind:     ChannelEmailSMTP,
		RecipientTarget: "reviewer@ontology.test",
		Subject:         "Approval required",
		Payload:         map[string]any{"title": "Approval required", "body": "Please review"},
	})
	if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected permanent STARTTLS refusal, got: %v", err)
	}

	// 2. Verify full SMTP protocol dialogue with AUTH PLAIN and sanitized MIME payload.
	chPlain, err := svc.CreateChannel(ctx, "sys_admin", ChannelInput{
		Name:      "smtp-local-relay",
		Kind:      ChannelEmailSMTP,
		SecretRef: "vault://smtp-pass",
		Config: map[string]any{
			"host":        host,
			"port":        port,
			"tlsMode":     "none",
			"username":    "mailer",
			"fromAddress": "noreply@ontology.test",
			"fromName":    "Ontology Approvals",
		},
	})
	if err != nil {
		t.Fatalf("CreateChannel plain: %v", err)
	}
	payload := svc.buildSanitizedPayload(Event{
		Ontology:     "supply_chain",
		Category:     CategoryActionApproval,
		Severity:     SeverityUrgent,
		Title:        "审批待办：加急调拨",
		Body:         "Order ORD-900 requires approval",
		DeepLink:     "?page=approvals&id=apr_42",
		ResourceKind: "ApprovalRequest",
		ResourceID:   "apr_42",
		RequesterID:  "alice",
		SummaryFields: map[string]string{
			"actionType":       "expediteSupplyOrder",
			"confidentialNote": "DO_NOT_LEAK_SECRET",
			"passwordHint":     "LEAK_CHECK",
		},
	})
	// Simulate JSONB round-trip so summaryFields becomes map[string]any.
	rawJSON, _ := json.Marshal(payload)
	var roundTripped map[string]any
	_ = json.Unmarshal(rawJSON, &roundTripped)

	if err := svc.DispatchDelivery(ctx, chPlain, Delivery{
		ID:              "ndl_ok",
		ChannelID:       chPlain.ID,
		ChannelKind:     ChannelEmailSMTP,
		RecipientTarget: "reviewer_chen@ontology.test",
		Subject:         "审批待办：加急调拨",
		Payload:         roundTripped,
	}); err != nil {
		t.Fatalf("DispatchDelivery smtp: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*mails) != 1 {
		t.Fatalf("expected 1 captured email, got %d", len(*mails))
	}
	m := (*mails)[0]
	if m.authPlain != "\x00mailer\x00s3cr3t-smtp-pw" {
		t.Fatalf("unexpected AUTH PLAIN payload: %q", m.authPlain)
	}
	if !strings.Contains(m.mailFrom, "noreply@ontology.test") || len(m.rcptTo) != 1 || !strings.Contains(m.rcptTo[0], "reviewer_chen@ontology.test") {
		t.Fatalf("unexpected envelope: from=%q to=%v", m.mailFrom, m.rcptTo)
	}
	if !strings.Contains(m.data, "expediteSupplyOrder") || !strings.Contains(m.data, "https://console.example.test/?page=approvals&id=apr_42") {
		t.Fatalf("missing sanitized summary or console deep link in MIME body:\n%s", m.data)
	}
	if strings.Contains(m.data, "DO_NOT_LEAK_SECRET") || strings.Contains(m.data, "LEAK_CHECK") {
		t.Fatalf("sensitive summary fields leaked into outbound email:\n%s", m.data)
	}
}

func TestFeishuAndDingTalkSignedWebhooksAndEgressEnforcement(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	fixedNow := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	feishuSecret := "feishu-bot-secret-xyz"
	dingSecret := "SEC-dingtalk-secret-abc"

	var feishuHits atomic.Int32
	var dingHits atomic.Int32
	var dingRateLimitOnce atomic.Bool
	dingRateLimitOnce.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/feishu":
			var req map[string]any
			if err := json.Unmarshal(body, &req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			wantTS, wantSign := FeishuSign(feishuSecret, fixedNow)
			if req["timestamp"] != wantTS || req["sign"] != wantSign {
				t.Errorf("feishu signature mismatch: got ts=%v sign=%v want ts=%s sign=%s", req["timestamp"], req["sign"], wantTS, wantSign)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"code":19021,"msg":"sign match fail"}`))
				return
			}
			if req["msg_type"] != "interactive" {
				t.Errorf("expected interactive card, got %v", req["msg_type"])
			}
			if strings.Contains(string(body), "SENSITIVE_TOKEN_VALUE") {
				t.Errorf("sensitive field leaked in feishu card: %s", string(body))
			}
			feishuHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":0,"msg":"success"}`))

		case "/dingtalk":
			q := r.URL.Query()
			wantTS, wantSign := DingTalkSign(dingSecret, fixedNow)
			if q.Get("timestamp") != wantTS || q.Get("sign") != wantSign {
				t.Errorf("dingtalk signature mismatch: got ts=%s sign=%s want ts=%s sign=%s", q.Get("timestamp"), q.Get("sign"), wantTS, wantSign)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"errcode":310000,"errmsg":"sign not match"}`))
				return
			}
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			if req["msgtype"] != "actionCard" {
				t.Errorf("expected actionCard, got %v", req["msgtype"])
			}
			if dingRateLimitOnce.CompareAndSwap(true, false) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"errcode":130101,"errmsg":"send too fast"}`))
				return
			}
			dingHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	store := NewMemStore()
	sec := &mapSecrets{vals: map[string]string{
		"vault://feishu-sign": feishuSecret,
		"vault://ding-sign":   dingSecret,
	}}
	// Allow only the local test server host; block everything else.
	egress := secrets.NewEgressStore(nil, u.Hostname())
	resolver := &StaticRecipientResolver{
		UsersByGroup: map[string][]ResolvedRecipient{
			"approvers": {
				{UserID: "alice", Email: "alice@example.test"},
				{UserID: "reviewer_chen", Email: "chen@example.test"},
			},
		},
	}
	svc := NewService(store, resolver, sec, egress)
	svc.Now = func() time.Time { return fixedNow }

	// Create Feishu, DingTalk, and an egress-blocked Feishu channel.
	chFeishu, err := svc.CreateChannel(ctx, "sys_admin", ChannelInput{
		Name:       "ops-feishu",
		Kind:       ChannelFeishu,
		EventTypes: []string{CategoryActionApproval},
		SecretRef:  "vault://feishu-sign",
		Config:     map[string]any{"webhookUrl": srv.URL + "/feishu"},
	})
	if err != nil {
		t.Fatalf("create feishu channel: %v", err)
	}
	chDing, err := svc.CreateChannel(ctx, "sys_admin", ChannelInput{
		Name:       "ops-dingtalk",
		Kind:       ChannelDingTalk,
		EventTypes: []string{CategoryActionApproval},
		SecretRef:  "vault://ding-sign",
		Config:     map[string]any{"webhookUrl": srv.URL + "/dingtalk"},
	})
	if err != nil {
		t.Fatalf("create dingtalk channel: %v", err)
	}
	chBlocked, err := svc.CreateChannel(ctx, "sys_admin", ChannelInput{
		Name:       "blocked-external",
		Kind:       ChannelFeishu,
		EventTypes: []string{CategoryActionApproval},
		SecretRef:  "vault://unreached-secret",
		Config:     map[string]any{"webhookUrl": "https://evil.untrusted.example/hook"},
	})
	if err != nil {
		t.Fatalf("create blocked channel: %v", err)
	}

	// Emit approval event with ExcludeActorID="alice" and dedupe key.
	ev := Event{
		Ontology:        "supply_chain",
		Category:        CategoryActionApproval,
		Severity:        SeverityUrgent,
		Title:           "Action approval required",
		Body:            "Expedite order ORD-1001",
		DeepLink:        "?page=approvals&id=apr_1001",
		ResourceKind:    "ApprovalRequest",
		ResourceID:      "apr_1001",
		RequesterID:     "alice",
		ExcludeActorID:  "alice",
		RecipientGroups: []string{"approvers"},
		SummaryFields: map[string]string{
			"actionType":  "expediteSupplyOrder",
			"secretToken": "SENSITIVE_TOKEN_VALUE",
		},
		DedupeKey: "action-approval:apr_1001:stage1",
	}
	res1, err := svc.Emit(ctx, ev)
	if err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if res1.InboxCreated != 1 || res1.DeliveriesQueued != 3 {
		t.Fatalf("unexpected emit result: %+v", res1)
	}

	// Verify idempotency: second Emit with same DedupeKey creates zero duplicates.
	res2, err := svc.Emit(ctx, ev)
	if err != nil {
		t.Fatalf("Emit duplicate: %v", err)
	}
	if res2.InboxCreated != 0 || res2.DeliveriesQueued != 0 || res2.SkippedDuplicates != 4 {
		t.Fatalf("expected 4 skipped duplicates, got %+v", res2)
	}

	// Verify requester alice was excluded while reviewer_chen received the inbox item.
	aliceItems, aliceUnread, _ := store.ListInbox(ctx, "alice", InboxFilter{})
	if len(aliceItems) != 0 || aliceUnread != 0 {
		t.Fatalf("expected requester alice excluded from approval inbox, got %d items", len(aliceItems))
	}
	chenItems, chenUnread, _ := store.ListInbox(ctx, "reviewer_chen", InboxFilter{})
	if len(chenItems) != 1 || chenUnread != 1 {
		t.Fatalf("expected 1 unread inbox item for reviewer_chen, got %d/%d", len(chenItems), chenUnread)
	}

	// Run Worker cycle #1:
	// - Feishu succeeds -> SENT
	// - DingTalk returns errcode 130101 -> retryable PENDING with backoff (+10s)
	// - Blocked channel denied by egress -> permanent DEAD_LETTER (without calling secret provider for unreached-secret)
	worker := NewWorker(svc)
	var metrics []string
	worker.OnMetric = func(_ string, kind, outcome string, dl int64) {
		metrics = append(metrics, fmt.Sprintf("%s:%s:%d", kind, outcome, dl))
	}
	n, err := worker.ProcessOnce(ctx)
	if err != nil || n != 3 {
		t.Fatalf("worker cycle 1: n=%d err=%v", n, err)
	}
	if feishuHits.Load() != 1 {
		t.Fatalf("expected 1 feishu hit, got %d", feishuHits.Load())
	}
	if dingHits.Load() != 0 {
		t.Fatalf("expected 0 dingtalk hits after rate-limit retry, got %d", dingHits.Load())
	}
	dlCount, _ := store.CountDeadLetters(ctx)
	if dlCount != 1 {
		t.Fatalf("expected 1 dead letter (blocked channel), got %d", dlCount)
	}

	// Advance clock by 15s (past 10s first backoff) and run Worker cycle #2 -> DingTalk now succeeds!
	fixedNow = fixedNow.Add(15 * time.Second)
	n2, err := worker.ProcessOnce(ctx)
	if err != nil || n2 != 1 {
		t.Fatalf("worker cycle 2: n=%d err=%v", n2, err)
	}
	if dingHits.Load() != 1 {
		t.Fatalf("expected dingtalk retry to succeed, hits=%d", dingHits.Load())
	}

	// Verify TestChannel live result on allowed vs blocked channels.
	testOK, err := svc.TestChannel(ctx, chFeishu.ID, "sys_admin", "")
	if err != nil || !testOK.Success {
		t.Fatalf("expected TestChannel success on feishu, got %+v err=%v", testOK, err)
	}
	testBlocked, err := svc.TestChannel(ctx, chBlocked.ID, "sys_admin", "")
	if err != nil || testBlocked.Success || !strings.Contains(strings.ToLower(testBlocked.Error), "egress") {
		t.Fatalf("expected egress failure on blocked TestChannel, got %+v err=%v", testBlocked, err)
	}

	// Verify dead-letter retry resets status to PENDING.
	dls, _ := store.ListDeliveries(ctx, DeliveryFilter{Status: DeliveryDeadLetter})
	if len(dls) != 1 || dls[0].ChannelID != chBlocked.ID {
		t.Fatalf("expected 1 dead letter for blocked channel, got %+v", dls)
	}
	retried, err := store.RetryDeadLetter(ctx, dls[0].ID)
	if err != nil || retried.Status != DeliveryPending || retried.Attempts != 0 {
		t.Fatalf("unexpected retried delivery: %+v err=%v", retried, err)
	}
	_ = chDing
	if len(metrics) != 4 {
		t.Fatalf("expected 4 metric hook invocations, got %v", metrics)
	}
}

func TestUserPreferencesOptOutAndNonDefaultOrgSecretIsolation(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "acme_corp")
	store := NewMemStore()
	sec := &mapSecrets{
		vals:   map[string]string{"vault://default-only": "default-secret"},
		orgVal: map[string]map[string]string{"acme_corp": {"vault://org-secret": "acme-only-secret"}},
	}
	resolver := &StaticRecipientResolver{
		UsersByID: map[string]ResolvedRecipient{
			"bob": {UserID: "bob", Email: "bob@acme.test"},
		},
	}
	svc := NewService(store, resolver, sec, nil)

	// Opt bob out of in-app and email for ACTION_NOTIFY.
	if err := store.UpsertPreferences(ctx, "bob", []UserPreference{{
		Category:        CategoryActionNotify,
		InAppEnabled:    false,
		EmailEnabled:    false,
		FeishuEnabled:   false,
		DingTalkEnabled: false,
	}}); err != nil {
		t.Fatalf("UpsertPreferences: %v", err)
	}

	_, err := svc.CreateChannel(ctx, "admin", ChannelInput{
		Name:   "acme-smtp",
		Kind:   ChannelEmailSMTP,
		Config: map[string]any{"host": "127.0.0.1", "port": 2525, "tlsMode": "none", "fromAddress": "no-reply@acme.test"},
	})
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	res, err := svc.Emit(ctx, Event{
		Ontology:       "crm",
		Category:       CategoryActionNotify,
		Severity:       SeverityInfo,
		Title:          "Order updated",
		RecipientUsers: []string{"bob"},
	})
	if err != nil {
		t.Fatalf("Emit: %v", err)
	}
	if res.InboxCreated != 0 || res.DeliveriesQueued != 0 {
		t.Fatalf("expected opted-out bob to receive 0 inbox/deliveries, got %+v", res)
	}

	// Non-default org must NOT resolve default-only secrets, but CAN resolve its own org secret.
	if _, err := svc.resolveSecret(ctx, "vault://default-only"); err == nil || !IsPermanent(err) {
		t.Fatalf("expected permanent org secret isolation error, got %v", err)
	}
	got, err := svc.resolveSecret(ctx, "vault://org-secret")
	if err != nil || got != "acme-only-secret" {
		t.Fatalf("expected acme org secret, got %q err=%v", got, err)
	}
	if !errors.Is(nil, nil) {
		t.Fatal("unreachable")
	}
}

func TestChannelsDoNotSendWithAnEmptySecret(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"code":0,"errcode":0}`))
	}))
	defer srv.Close()
	addr, mails, mu := startLocalSMTPServer(t, false, false)
	host, port, _ := net.SplitHostPort(addr)
	blank := map[string]string{"vault://blank": " \n"}
	svc := NewService(NewMemStore(), nil, &mapSecrets{vals: blank, orgVal: map[string]map[string]string{"acme_corp": blank}}, nil)
	channels := []Channel{
		{Kind: ChannelFeishu, Config: map[string]any{"webhookUrl": srv.URL}},
		{Kind: ChannelDingTalk, Config: map[string]any{"webhookUrl": srv.URL}},
		{Kind: ChannelEmailSMTP, Config: map[string]any{"host": host, "port": port, "tlsMode": "none", "username": "mailer", "fromAddress": "noreply@ontology.test"}},
	}
	for _, org := range []string{tenant.DefaultOrgID, "acme_corp"} {
		for _, ch := range channels {
			send := func(ref string) error {
				ch.SecretRef = ref
				return svc.DispatchDelivery(tenant.WithOrg(context.Background(), org), &ch, Delivery{
					ID: "ndl_1", ChannelKind: ch.Kind, RecipientTarget: "reviewer@ontology.test", Subject: "Approval required",
					Payload: map[string]any{"title": "Approval required"},
				})
			}
			sent := func() int {
				mu.Lock()
				defer mu.Unlock()
				return int(hits.Load()) + len(*mails)
			}
			before := sent()
			if err := send("vault://blank"); err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), `"vault://blank" is empty`) || sent() != before {
				t.Errorf("%s, %s: %v after %d messages; want a permanent error that names the reference", org, ch.Kind, err, sent()-before)
			}
			before = sent()
			if err := send(""); err != nil || sent() != before+1 {
				t.Errorf("%s, %s without a secret: %v after %d messages, want one", org, ch.Kind, err, sent()-before)
			}
		}
	}
}

func TestReportSubscriptionZeroLeakAndDirectEmailPDF(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	store := NewMemStore()
	svc := NewService(store, nil, nil, nil)

	chSMTP, err := svc.CreateChannel(ctx, "admin", ChannelInput{
		Name:   "direct-smtp",
		Kind:   ChannelEmailSMTP,
		Config: map[string]any{"host": "127.0.0.1", "port": 2525, "tlsMode": "none", "fromAddress": "reports@onto.local"},
	})
	if err != nil {
		t.Fatalf("create smtp: %v", err)
	}
	chFeishu, err := svc.CreateChannel(ctx, "admin", ChannelInput{
		Name:   "ops-feishu",
		Kind:   ChannelFeishu,
		Config: map[string]any{"webhookUrl": "https://open.feishu.cn/open-apis/bot/v2/hook/test"},
	})
	if err != nil {
		t.Fatalf("create feishu: %v", err)
	}

	pdfSample := []byte("%PDF-1.4\n%Alice-Watermark\n%%EOF\n")
	res1, err := svc.EmitReportSnapshotRecipient(ctx, ReportSnapshotRecipientInput{
		Ontology:         "supply_chain",
		ReportID:         "rpt_1",
		ReportTitle:      "Weekly Executive Supply Risk",
		SubscriptionID:   "sub_1",
		SubscriptionName: "Monday 08:00",
		SnapshotID:       "snap_alice",
		RecipientID:      "alice",
		RecipientEmail:   "alice@onto.local",
		DeepLink:         "/?module=reports&ontology=supply_chain&reportId=rpt_1&snapshotId=snap_alice",
		ChannelIDs:       []string{chSMTP.ID, chFeishu.ID},
		AttachPDF:        true,
		PDFFilename:      "weekly_alice.pdf",
		PDFBytes:         pdfSample,
		DedupeKey:        "sub_1:2026-01-01T08:00Z:alice",
	})
	if err != nil {
		t.Fatalf("EmitReportSnapshotRecipient: %v", err)
	}
	if res1.InboxCreated != 1 || res1.DeliveriesQueued != 1 {
		t.Fatalf("expected 1 inbox + 1 smtp delivery only (never feishu), got %+v", res1)
	}

	res2, err := svc.EmitReportSubscriptionGroupNotice(ctx, ReportSubscriptionGroupInput{
		Ontology:         "supply_chain",
		ReportID:         "rpt_1",
		ReportTitle:      "Weekly Executive Supply Risk",
		SubscriptionID:   "sub_1",
		SubscriptionName: "Monday 08:00",
		DeepLink:         "/?module=reports&ontology=supply_chain&reportId=rpt_1",
		ChannelIDs:       []string{chSMTP.ID, chFeishu.ID},
		DedupeKey:        "sub_1:2026-01-01T08:00Z:group",
	})
	if err != nil {
		t.Fatalf("EmitReportSubscriptionGroupNotice: %v", err)
	}
	if res2.DeliveriesQueued != 1 {
		t.Fatalf("expected 1 feishu group delivery, got %+v", res2)
	}

	deliveries, err := store.ListDeliveries(ctx, DeliveryFilter{Limit: 10})
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("ListDeliveries: len=%d err=%v", len(deliveries), err)
	}
	for _, d := range deliveries {
		switch d.ChannelKind {
		case ChannelEmailSMTP:
			if cfgString(d.Payload, "pdfAttachmentBase64") == "" {
				t.Fatalf("expected pdfAttachmentBase64 on 1-to-1 personal SMTP delivery")
			}
			mimeBytes := buildSanitizedMIMEMessage("Ontology Reports", "reports@onto.local", d.RecipientTarget, d.Subject, d.Payload)
			mimeStr := string(mimeBytes)
			if !strings.Contains(mimeStr, "multipart/mixed") || !strings.Contains(mimeStr, "Content-Type: application/pdf; name=\"weekly_alice.pdf\"") {
				t.Fatalf("expected multipart/mixed PDF MIME attachment, got:\n%s", mimeStr)
			}
		case ChannelFeishu:
			if _, hasPDF := d.Payload["pdfAttachmentBase64"]; hasPDF {
				t.Fatalf("security violation: feishu group payload must never carry pdfAttachmentBase64")
			}
			if cfgString(d.Payload, "resourceId") != "rpt_1" {
				t.Fatalf("expected feishu group delivery to reference reportId only, got %+v", d.Payload)
			}
		}
	}
}

func TestDossierNoticeSaysItIsADossier(t *testing.T) {
	store := NewMemStore()
	svc := NewService(store, nil, nil, nil)
	ctx := tenant.WithOrg(context.Background(), "org_dossier")
	in := ReportSnapshotRecipientInput{
		Ontology: "mro", ReportID: "rpt_1", ReportTitle: "Dossier B-1001", SnapshotID: "rsnp_1", RecipientID: "alice", DedupeKey: "dossier:rsnp_1",
	}
	for range 2 { // the second one is a repetition
		if _, err := svc.EmitReportSnapshotRecipient(ctx, in); err != nil {
			t.Fatalf("EmitReportSnapshotRecipient: %v", err)
		}
	}
	items, _, err := store.ListInbox(ctx, "alice", InboxFilter{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("inbox %+v, error %v; want one message", items, err)
	}
	if items[0].Title != "[Dossier] Dossier B-1001" || strings.Contains(items[0].Body, "()") {
		t.Errorf("title %q, body %q", items[0].Title, items[0].Body)
	}
	if _, has := items[0].Metadata["Schedule"]; has {
		t.Errorf("metadata %v name a schedule", items[0].Metadata)
	}
}
