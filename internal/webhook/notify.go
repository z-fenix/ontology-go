package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// NotifyInput is one notification side effect, fully rendered by the action engine. It carries
// everything WebhookNotifier needs so a receiver does not have to call back into the ontology to
// learn what happened.
type NotifyInput struct {
	// ActionRID identifies the run; stable across workflow retries, so it doubles as an
	// idempotency key together with the effect name.
	ActionRID string
	To        string
	Template  string
	// ActionType is the action that raised the notification.
	ActionType string
	// Data is the side effect's rendered data block (sideEffects[].data in the action type YAML).
	Data map[string]any
	// IdempotencyKey is actionRid + ":" + the effect name; stable across retries of this one
	// notification (two different notifications of the same run have different keys).
	IdempotencyKey string
}

// notifyPayload is the JSON body POSTed to a WebhookNotifier's URL. Struct field order only
// documents intent: the wire bytes are encoding/json's own order (declared field order for a
// struct, sorted keys for a map), and WebhookNotifier.Notify signs exactly those bytes.
type notifyPayload struct {
	ActionRID  string         `json:"actionRid"`
	ActionType string         `json:"actionType,omitempty"`
	To         string         `json:"to"`
	Template   string         `json:"template"`
	Data       map[string]any `json:"data,omitempty"`
	SentAt     string         `json:"sentAt"`
}

// WebhookNotifier delivers action notifications as a single generic webhook: one POST of JSON to
// URL, for the receiver to fan out to email, Slack, or anything else. This is deliberately not a
// built-in integration with any one channel (Spec's "replace with an email/chat integration" is
// left to whatever the receiver does with the POST).
type WebhookNotifier struct {
	// URL is where every notification is POSTed. Required.
	URL string
	// SecretRef, if set, signs each request (env:// or vault://, resolved through Secrets). See
	// the package README for how a receiver verifies the signature.
	SecretRef string
	Secrets   SecretProvider
	// Client defaults to http.DefaultClient. Give it a client with obs.Transport for tracing.
	Client *http.Client
	// TimeoutMs bounds one call (default 5000).
	TimeoutMs int
	// MaxBodyLog bounds how much of an error response is kept in Error.Msg (default 8192).
	MaxBodyLog int
}

func (n *WebhookNotifier) client() *http.Client {
	if n.Client != nil {
		return n.Client
	}
	return http.DefaultClient
}

func (n *WebhookNotifier) maxBody() int {
	if n.MaxBodyLog <= 0 {
		return 8192
	}
	return n.MaxBodyLog
}

// Notify implements workflow.Notifier. The error it returns is a *webhook.Error, so the action
// workflow's existing webhook.IsPermanent classification applies unchanged: network errors, 429
// and 5xx are retried; everything else is not.
func (n *WebhookNotifier) Notify(ctx context.Context, in NotifyInput) error {
	u, err := url.Parse(n.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return permanent(0, "invalid ONTO_NOTIFY_URL %q", n.URL)
	}
	body, err := json.Marshal(notifyPayload{
		ActionRID: in.ActionRID, ActionType: in.ActionType, To: in.To, Template: in.Template,
		Data: in.Data, SentAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return permanent(0, "encode notification: %v", err)
	}
	timeout := time.Duration(n.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	hreq, err := http.NewRequestWithContext(cctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return permanent(0, "build request: %v", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	if in.IdempotencyKey != "" {
		hreq.Header.Set("Idempotency-Key", in.IdempotencyKey)
	}
	if n.SecretRef != "" {
		if err := n.sign(cctx, hreq, body); err != nil {
			return permanent(0, "sign notification: %v", err)
		}
	}
	resp, err := n.client().Do(hreq)
	if err != nil {
		return &Error{Retryable: true, Msg: fmt.Sprintf("request failed: %v", err)}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, int64(n.maxBody())))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return &Error{Status: resp.StatusCode, Retryable: true, Msg: truncate(string(raw), n.maxBody())}
	default:
		return &Error{Status: resp.StatusCode, Msg: truncate(string(raw), n.maxBody())}
	}
}

// sign adds X-Ontology-Timestamp and X-Ontology-Signature, an HMAC-SHA256 of
// "<timestamp>.<body>" with the resolved secret, matching how webhook/README.md tells a
// receiver to verify it. Signing the timestamp together with the body lets the receiver reject
// a replayed request once the timestamp is too old, not just an altered one.
func (n *WebhookNotifier) sign(ctx context.Context, r *http.Request, body []byte) error {
	if n.Secrets == nil {
		return fmt.Errorf("ONTO_NOTIFY_SECRET is set but no secret provider is configured")
	}
	secret, err := n.Secrets.Secret(ctx, n.SecretRef)
	if err != nil {
		return err
	}
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("secret %s is empty", n.SecretRef)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	r.Header.Set("X-Ontology-Timestamp", ts)
	r.Header.Set("X-Ontology-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return nil
}
