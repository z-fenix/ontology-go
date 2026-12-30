package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

type stubSecrets struct {
	values map[string]string
	calls  atomic.Int32
}

func (s *stubSecrets) Secret(_ context.Context, ref string) (string, error) {
	s.calls.Add(1)
	if v, ok := s.values[ref]; ok {
		return v, nil
	}
	return "", errors.New("secret not found: " + ref)
}

func (s *stubSecrets) OrganizationSecret(ctx context.Context, ref string) (string, error) {
	return s.Secret(ctx, ref)
}

type stubEgress struct {
	err error
}

func (e stubEgress) AllowURL(_ context.Context, _ string) error { return e.err }
func (e stubEgress) Client(timeout time.Duration) *http.Client  { return &http.Client{Timeout: timeout} }
func (e stubEgress) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

func TestWeComSenderMarkdownSecretKeyAndErrorClassification(t *testing.T) {
	var gotQueryKey string
	var gotBody map[string]any
	var mode atomic.Int32 // 0=ok, 1=45009 retryable, 2=93000 permanent

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQueryKey = r.URL.Query().Get("key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			_, _ = w.Write([]byte(`{"errcode":45009,"errmsg":"api freq out of limit"}`))
		case 2:
			_, _ = w.Write([]byte(`{"errcode":93000,"errmsg":"invalid webhook url"}`))
		default:
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		}
	}))
	defer srv.Close()

	sec := &stubSecrets{values: map[string]string{"vault://notify/wecom-bot": "wecom-secret-key-99"}}
	svc := NewService(NewMemStore(), nil, sec, stubEgress{})
	ch := &Channel{
		ID:        "ch_wecom",
		Name:      "wecom-ops",
		Kind:      ChannelWeCom,
		Enabled:   true,
		SecretRef: "vault://notify/wecom-bot",
		Config: map[string]any{
			"webhookUrl": srv.URL + "/cgi-bin/webhook/send",
			"atAll":      true,
		},
	}
	d := Delivery{
		ID:          "del_1",
		ChannelID:   ch.ID,
		ChannelKind: ChannelWeCom,
		Subject:     "Approval Needed",
		Payload: map[string]any{
			"title":      "Approval Needed",
			"body":       "WorkOrder WO-101 requires review",
			"consoleUrl": "https://console.example/?page=approvals",
		},
	}

	ctx := tenant.WithOrg(context.Background(), "org-alpha")
	if err := svc.DispatchDelivery(ctx, ch, d); err != nil {
		t.Fatalf("expected WeCom delivery success, got %v", err)
	}
	if gotQueryKey != "wecom-secret-key-99" {
		t.Fatalf("expected ?key=wecom-secret-key-99, got %q", gotQueryKey)
	}
	if gotBody["msgtype"] != "markdown" {
		t.Fatalf("expected msgtype=markdown, got %#v", gotBody)
	}
	md, _ := gotBody["markdown"].(map[string]any)
	content, _ := md["content"].(string)
	if !strings.Contains(content, "Approval Needed") || !strings.Contains(content, "<@all>") {
		t.Fatalf("unexpected WeCom markdown content: %q", content)
	}

	// Retryable WeCom rate limit (45009).
	mode.Store(1)
	if err := svc.DispatchDelivery(ctx, ch, d); err == nil || IsPermanent(err) {
		t.Fatalf("expected retryable error on errcode 45009, got %v (permanent=%v)", err, IsPermanent(err))
	}

	// Permanent WeCom error (93000).
	mode.Store(2)
	if err := svc.DispatchDelivery(ctx, ch, d); err == nil || !IsPermanent(err) {
		t.Fatalf("expected permanent error on errcode 93000, got %v (permanent=%v)", err, IsPermanent(err))
	}

	// Egress allowlist MUST run before secret resolution.
	secBlocked := &stubSecrets{values: map[string]string{"vault://notify/wecom-bot": "must-not-resolve"}}
	svcBlocked := NewService(NewMemStore(), nil, secBlocked, stubEgress{err: permanentErr("egress blocked")})
	if err := svcBlocked.DispatchDelivery(ctx, ch, d); err == nil {
		t.Fatal("expected egress block error")
	}
	if secBlocked.calls.Load() != 0 {
		t.Fatalf("secret provider called %d time(s) despite egress block", secBlocked.calls.Load())
	}
}

func TestGenericWebhookSenderHMACSHA256AndSM3AndSpoofGuard(t *testing.T) {
	var gotHeaders http.Header
	var gotRawBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		gotRawBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fixedNow := time.Unix(1767100000, 0).UTC()
	sec := &stubSecrets{values: map[string]string{"vault://notify/wh-secret": "top-secret-hmac-key"}}
	svc := NewService(NewMemStore(), nil, sec, stubEgress{})
	svc.Now = func() time.Time { return fixedNow }

	ctx := tenant.WithOrg(context.Background(), "org-beta")
	d := Delivery{
		ID:          "del_wh_1",
		OrgID:       "org-beta",
		ChannelID:   "ch_wh",
		ChannelKind: ChannelWebhook,
		Subject:     "SLA Alert",
		Payload:     map[string]any{"title": "SLA Alert", "severity": "URGENT"},
	}

	// 1. Explicit HMAC-SHA256 + custom header + blocked spoofing header check.
	ch256 := &Channel{
		ID:        "ch_wh",
		Name:      "pager-webhook",
		Kind:      ChannelWebhook,
		Enabled:   true,
		SecretRef: "vault://notify/wh-secret",
		Config: map[string]any{
			"webhookUrl":    srv.URL + "/events",
			"signAlgorithm": "HMAC-SHA256",
			"headers": map[string]any{
				"X-Custom-Source":      "ontology-platform",
				"X-Onto-Signature-256": "spoofed-sig",
			},
		},
	}
	if err := svc.DispatchDelivery(ctx, ch256, d); err != nil {
		t.Fatalf("HMAC-SHA256 webhook failed: %v", err)
	}
	if gotHeaders.Get("X-Custom-Source") != "ontology-platform" {
		t.Fatalf("missing custom header: %v", gotHeaders)
	}
	if gotHeaders.Get("X-Onto-Delivery-Id") != "del_wh_1" || gotHeaders.Get("X-Onto-Timestamp") != "1767100000" {
		t.Fatalf("unexpected delivery/timestamp headers: %v", gotHeaders)
	}
	mac256 := hmac.New(sha256.New, []byte("top-secret-hmac-key"))
	mac256.Write([]byte("1767100000."))
	mac256.Write(gotRawBody)
	want256 := "sha256=" + hex.EncodeToString(mac256.Sum(nil))
	if got := gotHeaders.Get("X-Onto-Signature-256"); got != want256 {
		t.Fatalf("HMAC-SHA256 mismatch: got %q, want %q", got, want256)
	}

	// 2. Explicit Chinese GM HMAC-SM3.
	chSM3 := &Channel{
		ID:        "ch_wh_sm3",
		Name:      "gm-webhook",
		Kind:      ChannelWebhook,
		Enabled:   true,
		SecretRef: "vault://notify/wh-secret",
		Config: map[string]any{
			"webhookUrl":    srv.URL + "/events-gm",
			"signAlgorithm": "HMAC-SM3",
		},
	}
	if err := svc.DispatchDelivery(ctx, chSM3, d); err != nil {
		t.Fatalf("HMAC-SM3 webhook failed: %v", err)
	}
	macSM3 := hmac.New(func() hash.Hash { return ontocrypto.NewHash("SM3") }, []byte("top-secret-hmac-key"))
	macSM3.Write([]byte("1767100000."))
	macSM3.Write(gotRawBody)
	wantSM3 := "sm3=" + hex.EncodeToString(macSM3.Sum(nil))
	if got := gotHeaders.Get("X-Onto-Signature-SM3"); got != wantSM3 {
		t.Fatalf("HMAC-SM3 mismatch: got %q, want %q", got, wantSM3)
	}

	// 3. Default GM profile auto-selects HMAC-SM3 when signAlgorithm is omitted.
	t.Setenv(ontocrypto.EnvProfile, string(ontocrypto.ProfileGM))
	chAutoGM := &Channel{
		ID:        "ch_wh_auto_gm",
		Name:      "auto-gm-webhook",
		Kind:      ChannelWebhook,
		Enabled:   true,
		SecretRef: "vault://notify/wh-secret",
		Config:    map[string]any{"webhookUrl": srv.URL + "/events-auto-gm"},
	}
	if err := svc.DispatchDelivery(ctx, chAutoGM, d); err != nil {
		t.Fatalf("auto GM webhook failed: %v", err)
	}
	if !strings.HasPrefix(gotHeaders.Get("X-Onto-Signature-SM3"), "sm3=") {
		t.Fatalf("expected X-Onto-Signature-SM3 under GM profile, got headers=%v", gotHeaders)
	}

	// 4. DefaultPreference enables WeCom and Webhook by default and channel validation rejects bad signAlgorithm.
	pref := DefaultPreference("org-beta", "alice", CategoryActionApproval)
	if !pref.WeComEnabled || !pref.WebhookEnabled {
		t.Fatalf("expected WeComEnabled & WebhookEnabled default true, got %+v", pref)
	}
	bad := ChannelInput{
		Name:   "bad-alg",
		Kind:   ChannelWebhook,
		Config: map[string]any{"webhookUrl": "https://example.com/hook", "signAlgorithm": "MD5"},
	}
	if err := validateChannelInput(&bad); err == nil {
		t.Fatal("expected validation error for unsupported signAlgorithm MD5")
	}
}
