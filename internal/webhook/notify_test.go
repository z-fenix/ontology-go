package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/webhook/webhooktest"
)

type capturedRequest struct {
	Headers http.Header
	Body    []byte
}

func captureServer(status int) (*httptest.Server, chan capturedRequest) {
	ch := make(chan capturedRequest, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ch <- capturedRequest{Headers: r.Header.Clone(), Body: body}
		w.WriteHeader(status)
	}))
	return srv, ch
}

func TestWebhookNotifierDeliversAndSigns(t *testing.T) {
	srv, ch := captureServer(http.StatusNoContent)
	defer srv.Close()
	n := &WebhookNotifier{URL: srv.URL, SecretRef: "env://TEST_NOTIFY_SECRET", Secrets: EnvSecrets{}}
	t.Setenv("TEST_NOTIFY_SECRET", "s3cr3t")

	err := n.Notify(context.Background(), NotifyInput{
		ActionRID: "rid-1", To: "lee@example.com", Template: "wo_assigned", ActionType: "assignWorkOrder",
		Data: map[string]any{"workOrder": "WO-1"}, IdempotencyKey: "rid-1:notify:wo_assigned",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := <-ch
	if req.Headers.Get("Idempotency-Key") != "rid-1:notify:wo_assigned" {
		t.Errorf("idempotency key = %q", req.Headers.Get("Idempotency-Key"))
	}
	if req.Headers.Get("Content-Type") != "application/json" {
		t.Errorf("content type = %q", req.Headers.Get("Content-Type"))
	}
	ts := req.Headers.Get("X-Ontology-Timestamp")
	if ts == "" {
		t.Fatal("missing X-Ontology-Timestamp")
	}
	if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
		t.Errorf("timestamp %q is not an integer", ts)
	}
	mac := hmac.New(sha256.New, []byte("s3cr3t"))
	mac.Write([]byte(ts + "." + string(req.Body)))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	if got := req.Headers.Get("X-Ontology-Signature"); got != "sha256="+wantSig {
		t.Errorf("signature = %q, want sha256=%s", got, wantSig)
	}
	var payload map[string]any
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["actionRid"] != "rid-1" || payload["actionType"] != "assignWorkOrder" ||
		payload["to"] != "lee@example.com" || payload["template"] != "wo_assigned" {
		t.Errorf("payload = %v", payload)
	}
	if data, _ := payload["data"].(map[string]any); data["workOrder"] != "WO-1" {
		t.Errorf("payload.data = %v", payload["data"])
	}
	if payload["sentAt"] == "" || payload["sentAt"] == nil {
		t.Error("missing sentAt")
	}
}

func TestWebhookNotifierWithoutSecretIsUnsigned(t *testing.T) {
	srv, ch := captureServer(http.StatusOK)
	defer srv.Close()
	n := &WebhookNotifier{URL: srv.URL}
	if err := n.Notify(context.Background(), NotifyInput{ActionRID: "rid-2", To: "x", Template: "t"}); err != nil {
		t.Fatal(err)
	}
	req := <-ch
	if req.Headers.Get("X-Ontology-Signature") != "" {
		t.Error("must not sign without a secret ref")
	}
}

func TestWebhookNotifierDoesNotSignWithAnEmptySecret(t *testing.T) {
	srv, ch := captureServer(http.StatusOK)
	defer srv.Close()
	n := &WebhookNotifier{URL: srv.URL, SecretRef: "vault://notify", Secrets: webhooktest.Secrets{Deployment: map[string]string{"vault://notify": " \n"}}}
	err := n.Notify(context.Background(), NotifyInput{ActionRID: "rid", To: "x", Template: "t"})
	if err == nil || !IsPermanent(err) || !strings.Contains(err.Error(), "vault://notify is empty") || len(ch) != 0 {
		t.Errorf("err = %v after %d requests; want a permanent error that names the reference", err, len(ch))
	}
}

func TestWebhookNotifierErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		status    int
		retryable bool
	}{
		{http.StatusInternalServerError, true},
		{http.StatusTooManyRequests, true},
		{http.StatusBadRequest, false},
		{http.StatusNotFound, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte("nope"))
		}))
		n := &WebhookNotifier{URL: srv.URL}
		err := n.Notify(context.Background(), NotifyInput{ActionRID: "rid", To: "x", Template: "t"})
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: want an error", tc.status)
		}
		if got := !IsPermanent(err); got != tc.retryable {
			t.Errorf("status %d: retryable = %v, want %v (err=%v)", tc.status, got, tc.retryable, err)
		}
	}
}

func TestWebhookNotifierRejectsBadURL(t *testing.T) {
	for _, u := range []string{"", "not a url", "ftp://x/y", "https://"} {
		n := &WebhookNotifier{URL: u}
		err := n.Notify(context.Background(), NotifyInput{ActionRID: "rid", To: "x", Template: "t"})
		if err == nil || !IsPermanent(err) {
			t.Errorf("URL %q must be a permanent error, got %v", u, err)
		}
	}
}

func TestWebhookNotifierTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
	}))
	defer srv.Close()
	n := &WebhookNotifier{URL: srv.URL, TimeoutMs: 1}
	err := n.Notify(context.Background(), NotifyInput{ActionRID: "rid", To: "x", Template: "t"})
	if err == nil || !strings.Contains(err.Error(), "request failed") {
		t.Fatalf("err = %v", err)
	}
	if IsPermanent(err) {
		t.Error("a timeout must be retryable")
	}
}

func TestWebhookNotifierMissingSecretProvider(t *testing.T) {
	srv, _ := captureServer(http.StatusOK)
	defer srv.Close()
	n := &WebhookNotifier{URL: srv.URL, SecretRef: "env://X"}
	err := n.Notify(context.Background(), NotifyInput{ActionRID: "rid", To: "x", Template: "t"})
	if err == nil || !IsPermanent(err) {
		t.Fatalf("err = %v", err)
	}
}
