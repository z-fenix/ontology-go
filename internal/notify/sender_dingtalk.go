package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DingTalkSign computes the official DingTalk custom bot webhook HMAC-SHA256 signature:
// stringToSign = "<unix_millis>\n<secret>", key = "<secret>", output = base64(HMAC-SHA256).
func DingTalkSign(secret string, ts time.Time) (timestampMs string, sign string) {
	timestampMs = strconv.FormatInt(ts.UnixMilli(), 10)
	stringToSign := timestampMs + "\n" + secret
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(stringToSign))
	sign = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return timestampMs, sign
}

// sendDingTalk delivers a sanitized ActionCard message to a DingTalk custom bot webhook.
func (s *Service) sendDingTalk(ctx context.Context, ch *Channel, d Delivery) error {
	rawURL := strings.TrimSpace(cfgString(ch.Config, "webhookUrl"))
	if rawURL == "" {
		return permanentErr("dingtalk channel missing config.webhookUrl")
	}

	// 1. Enforce tenant egress policy BEFORE resolving signing secret.
	if s.Egress != nil {
		if err := s.Egress.AllowURL(ctx, rawURL); err != nil {
			return err
		}
	}

	// 2. Resolve optional signing secret from OMS Secrets.
	secret, err := s.resolveSecret(ctx, ch.SecretRef)
	if err != nil {
		return err
	}

	targetURL := rawURL
	if secret != "" {
		u, err := url.Parse(rawURL)
		if err != nil {
			return permanentErr("invalid dingtalk webhookUrl: %v", err)
		}
		ts, sign := DingTalkSign(secret, s.now())
		q := u.Query()
		q.Set("timestamp", ts)
		q.Set("sign", sign)
		u.RawQuery = q.Encode()
		targetURL = u.String()
	}

	// 3. Construct sanitized DingTalk ActionCard payload.
	title := cfgString(d.Payload, "title")
	if title == "" {
		title = d.Subject
	}
	consoleURL := cfgString(d.Payload, "consoleUrl")
	mdText := fmt.Sprintf("### %s\n\n%s", title, formatMarkdownSummary(d.Payload))

	bodyObj := map[string]any{
		"msgtype": "actionCard",
		"actionCard": map[string]any{
			"title":          title,
			"text":           mdText,
			"btnOrientation": "0",
			"singleTitle":    "打开控制台审批 / Review in Console",
			"singleURL":      consoleURL,
		},
	}
	if cfgBool(ch.Config, "atAll") {
		bodyObj["at"] = map[string]any{"isAtAll": true}
	}

	rawBody, err := json.Marshal(bodyObj)
	if err != nil {
		return permanentErr("marshal dingtalk card: %v", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hreq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		return permanentErr("build dingtalk request: %v", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")

	resp, err := s.httpClient(10 * time.Second).Do(hreq)
	if err != nil {
		if IsPermanent(err) {
			return err
		}
		return retryableErr("dingtalk request failed: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return retryableErr("dingtalk HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return permanentErr("dingtalk HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if len(respRaw) > 0 {
		var parsed struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(respRaw, &parsed) == nil && parsed.ErrCode != 0 {
			// DingTalk rate limit errcode 130101 is retryable; signature/token errors are permanent.
			if parsed.ErrCode == 130101 {
				return retryableErr("dingtalk rate limited errcode=%d: %s", parsed.ErrCode, parsed.ErrMsg)
			}
			return permanentErr("dingtalk API error errcode=%d: %s", parsed.ErrCode, parsed.ErrMsg)
		}
	}
	return nil
}
