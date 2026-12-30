package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// sendWeCom delivers a sanitized Markdown message to an Enterprise WeChat (WeCom) group robot webhook.
// Sensitive credentials (bot key) may be injected via ch.SecretRef (resolved from OMS Secrets) after
// tenant egress allowlist validation, never logged or leaked.
func (s *Service) sendWeCom(ctx context.Context, ch *Channel, d Delivery) error {
	rawURL := strings.TrimSpace(cfgString(ch.Config, "webhookUrl"))
	if rawURL == "" {
		return permanentErr("wecom channel missing config.webhookUrl")
	}

	// 1. Enforce tenant egress allowlist BEFORE resolving any secret.
	if s.Egress != nil {
		if err := s.Egress.AllowURL(ctx, rawURL); err != nil {
			return err
		}
	}

	// 2. Resolve optional bot key from OMS Secrets and append as ?key=... when absent.
	secretKey, err := s.resolveSecret(ctx, ch.SecretRef)
	if err != nil {
		return err
	}
	targetURL := rawURL
	if secretKey != "" {
		u, err := url.Parse(rawURL)
		if err != nil {
			return permanentErr("invalid wecom webhookUrl: %v", err)
		}
		q := u.Query()
		if q.Get("key") == "" {
			q.Set("key", secretKey)
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
	}

	// 3. Construct sanitized WeCom Markdown payload.
	title := cfgString(d.Payload, "title")
	if title == "" {
		title = d.Subject
	}
	consoleURL := cfgString(d.Payload, "consoleUrl")
	var content strings.Builder
	fmt.Fprintf(&content, "### %s\n%s", title, formatMarkdownSummary(d.Payload))
	if consoleURL != "" {
		fmt.Fprintf(&content, "\n\n[打开控制台处理 / Open in Console](%s)", consoleURL)
	}
	if cfgBool(ch.Config, "atAll") {
		content.WriteString("\n<@all>")
	}

	bodyObj := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"content": content.String(),
		},
	}
	rawBody, err := json.Marshal(bodyObj)
	if err != nil {
		return permanentErr("marshal wecom payload: %v", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hreq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		return permanentErr("build wecom request: %v", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")

	resp, err := s.httpClient(10 * time.Second).Do(hreq)
	if err != nil {
		if IsPermanent(err) {
			return err
		}
		return retryableErr("wecom request failed: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return retryableErr("wecom HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return permanentErr("wecom HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if len(respRaw) > 0 {
		var parsed struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(respRaw, &parsed) == nil && parsed.ErrCode != 0 {
			// WeCom errcode 45009 / -1 indicate rate limit or transient server error.
			if parsed.ErrCode == 45009 || parsed.ErrCode == -1 {
				return retryableErr("wecom transient errcode=%d: %s", parsed.ErrCode, parsed.ErrMsg)
			}
			return permanentErr("wecom API error errcode=%d: %s", parsed.ErrCode, parsed.ErrMsg)
		}
	}
	return nil
}
