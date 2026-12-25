// Package webhook executes outbound HTTP calls for action write-back and side effects (Spec §7.6).
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Request is a fully rendered webhook call (templates already evaluated by the action engine).
type Request struct {
	Name      string            `json:"name"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      map[string]any    `json:"body,omitempty"`
	TimeoutMs int               `json:"timeoutMs"`
	Retry     spec.WebhookRetry `json:"retry"`
	Auth      spec.WebhookAuth  `json:"auth"`
}

// Response is what the remote system returned (body truncated for audit storage).
type Response struct {
	Status int    `json:"status"`
	Body   string `json:"body,omitempty"`
}

// Error classifies a failed call. Retryable covers network errors, 429 and 5xx; everything
// else (bad URL, disallowed host, missing secret, other 4xx, redirects) is permanent.
type Error struct {
	Status    int
	Retryable bool
	Msg       string
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("webhook HTTP %d: %s", e.Status, e.Msg)
	}
	return "webhook: " + e.Msg
}

// IsPermanent reports whether err must not be retried.
func IsPermanent(err error) bool {
	var refused interface{ Permanent() bool } // e.g. an egress policy denial
	if errors.As(err, &refused) {
		return refused.Permanent()
	}
	var we *Error
	return errors.As(err, &we) && !we.Retryable
}

func permanent(status int, format string, args ...any) *Error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, args...)}
}

// EgressChecker enforces the egress policy of the request's tenant (secrets.EgressStore).
type EgressChecker interface {
	// AllowURL refuses a URL before its secrets are resolved.
	AllowURL(ctx context.Context, rawURL string) error
	// Client checks every request again, including the addresses it connects to.
	Client(timeout time.Duration) *http.Client
}

// Executor performs webhook calls.
type Executor struct {
	Secrets      SecretProvider
	Egress       EgressChecker // tenant policy; services always set it. It replaces AllowedHosts and Client.
	AllowedHosts []string      // exact hostnames, or "*.example.com" suffix patterns
	Client       *http.Client
	MaxBodyLog   int

	mu     sync.Mutex
	tokens map[string]oauth2.TokenSource
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// NewExecutor builds an executor that refuses redirects (a redirect could bypass the allowlist).
func NewExecutor(secrets SecretProvider, allowedHosts []string) *Executor {
	return &Executor{Secrets: secrets, AllowedHosts: allowedHosts, MaxBodyLog: 8192,
		Client: &http.Client{CheckRedirect: noRedirect, Transport: obs.Transport(nil)}}
}

// client sends webhook and token requests. Redirects are refused.
func (x *Executor) client(timeout time.Duration) *http.Client {
	if x.Egress != nil {
		c := x.Egress.Client(timeout)
		c.CheckRedirect = noRedirect
		return c
	}
	if x.Client != nil {
		return x.Client
	}
	return &http.Client{CheckRedirect: noRedirect, Transport: obs.Transport(nil), Timeout: timeout}
}

func (x *Executor) hostAllowed(host string) bool {
	host = strings.ToLower(host)
	for _, h := range x.AllowedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.HasPrefix(h, "*.") {
			if strings.HasSuffix(host, h[1:]) {
				return true
			}
			continue
		}
		if host == h {
			return true
		}
	}
	return false
}

// Do sends req. idempotencyKey is forwarded as the Idempotency-Key header so the remote system
// can deduplicate retries.
func (x *Executor) Do(ctx context.Context, req Request, idempotencyKey string) (*Response, error) {
	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, permanent(0, "invalid webhook URL %q", req.URL)
	}
	if x.Egress != nil {
		if err := x.Egress.AllowURL(ctx, u.String()); err != nil {
			return nil, permanent(0, "%v", err)
		}
	} else if !x.hostAllowed(u.Hostname()) {
		return nil, permanent(0, "host %q is not in the webhook allowlist", u.Hostname())
	}
	method := strings.ToUpper(req.Method)
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader
	var rawBody []byte
	if req.Body != nil {
		b, err := json.Marshal(req.Body)
		if err != nil {
			return nil, permanent(0, "encode body: %v", err)
		}
		rawBody = b
		body = bytes.NewReader(b)
	}
	timeout := time.Duration(req.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	hreq, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, permanent(0, "build request: %v", err)
	}
	if body != nil {
		hreq.Header.Set("Content-Type", "application/json")
	}
	hreq.Header.Set("Accept", "application/json")
	if idempotencyKey != "" {
		hreq.Header.Set("Idempotency-Key", idempotencyKey)
	}
	for k, v := range req.Headers {
		hreq.Header.Set(k, v)
	}
	if err := x.authorize(ctx, hreq, req.Auth, rawBody); err != nil {
		return nil, permanent(0, "auth: %v", err)
	}
	resp, err := x.client(0).Do(hreq)
	if err != nil {
		return nil, &Error{Retryable: !IsPermanent(err), Msg: fmt.Sprintf("request failed: %v", err)}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	out := &Response{Status: resp.StatusCode, Body: truncate(string(raw), x.maxBody())}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return out, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return out, &Error{Status: resp.StatusCode, Retryable: true, Msg: out.Body}
	default:
		return out, &Error{Status: resp.StatusCode, Msg: out.Body}
	}
}

func (x *Executor) maxBody() int {
	if x.MaxBodyLog <= 0 {
		return 8192
	}
	return x.MaxBodyLog
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}

// credential resolves the secret of a webhook. The author of an ontology chooses both the reference and the host, so
// an organization other than the default one gets only what it has stored itself, never a secret of the deployment.
func (x *Executor) credential(ctx context.Context, ref string) (string, error) {
	if tenant.OrgFrom(ctx) == tenant.DefaultOrgID {
		return x.Secrets.Secret(ctx, ref)
	}
	own, ok := x.Secrets.(OrganizationSecrets)
	if !ok {
		return "", fmt.Errorf("secretRef %s cannot be used: the secrets of organizations are not available to this service", ref)
	}
	secret, err := own.OrganizationSecret(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("secretRef %s cannot be used: %w", ref, err)
	}
	return secret, nil
}

// authorize adds credentials. Secrets never appear in Response or in recorded requests.
func (x *Executor) authorize(ctx context.Context, r *http.Request, a spec.WebhookAuth, rawBody []byte) error {
	if a.Type == "" || a.Type == "none" {
		return nil
	}
	if x.Secrets == nil {
		return fmt.Errorf("no secret provider configured")
	}
	secret, err := x.credential(ctx, a.SecretRef)
	if err != nil {
		return err
	}
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("secret %s is empty", a.SecretRef)
	}
	switch a.Type {
	case "bearer":
		r.Header.Set("Authorization", "Bearer "+secret)
	case "basic":
		user, pass, ok := strings.Cut(secret, ":")
		if !ok {
			return fmt.Errorf("basic auth secret must be user:password")
		}
		r.SetBasicAuth(user, pass)
	case "oauth2_client_credentials":
		tok, err := x.token(ctx, a.SecretRef, secret)
		if err != nil {
			return err
		}
		tok.SetAuthHeader(r)
	case "hmac_sha256":
		ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts))
		mac.Write([]byte("."))
		mac.Write(rawBody)
		r.Header.Set("X-Ontology-Timestamp", ts)
		r.Header.Set("X-Ontology-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	default:
		return fmt.Errorf("unsupported auth type %q", a.Type)
	}
	return nil
}

// token caches one token source per tenant and secret so tokens are reused until they expire. The token endpoint is
// subject to the same egress policy as the webhook.
func (x *Executor) token(ctx context.Context, ref, secret string) (*oauth2.Token, error) {
	key := tenant.OrgFrom(ctx) + "|" + ref
	x.mu.Lock()
	ts, ok := x.tokens[key]
	if !ok {
		var cfg struct {
			ClientID     string   `json:"clientId"`
			ClientSecret string   `json:"clientSecret"`
			TokenURL     string   `json:"tokenUrl"`
			Scopes       []string `json:"scopes"`
		}
		if err := json.Unmarshal([]byte(secret), &cfg); err != nil {
			x.mu.Unlock()
			return nil, fmt.Errorf("oauth2 secret must be JSON {clientId, clientSecret, tokenUrl}: %v", err)
		}
		cc := clientcredentials.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, TokenURL: cfg.TokenURL, Scopes: cfg.Scopes}
		ts = cc.TokenSource(context.WithValue(context.WithoutCancel(ctx), oauth2.HTTPClient, x.client(10*time.Second)))
		if x.tokens == nil {
			x.tokens = map[string]oauth2.TokenSource{}
		}
		x.tokens[key] = ts
	}
	x.mu.Unlock()
	return ts.Token()
}
