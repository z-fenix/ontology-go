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
	"sort"
	"strconv"
	"strings"
	"time"
)

// FeishuSign computes the official Feishu custom bot webhook HMAC-SHA256 signature:
// key = "<unix_seconds>\n<secret>", message = "", output = base64(HMAC-SHA256).
func FeishuSign(secret string, ts time.Time) (timestamp string, sign string) {
	timestamp = strconv.FormatInt(ts.Unix(), 10)
	stringToSign := timestamp + "\n" + secret
	mac := hmac.New(sha256.New, []byte(stringToSign))
	_, _ = mac.Write(nil)
	sign = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return timestamp, sign
}

// sendFeishu delivers a sanitized interactive card to a Feishu custom bot webhook.
func (s *Service) sendFeishu(ctx context.Context, ch *Channel, d Delivery) error {
	webhookURL := strings.TrimSpace(cfgString(ch.Config, "webhookUrl"))
	if webhookURL == "" {
		return permanentErr("feishu channel missing config.webhookUrl")
	}

	// 1. Enforce tenant egress policy BEFORE resolving signing secret.
	if s.Egress != nil {
		if err := s.Egress.AllowURL(ctx, webhookURL); err != nil {
			return err
		}
	}

	// 2. Resolve optional signing secret from OMS Secrets.
	secret, err := s.resolveSecret(ctx, ch.SecretRef)
	if err != nil {
		return err
	}

	// 3. Construct sanitized Feishu interactive card payload.
	title := cfgString(d.Payload, "title")
	if title == "" {
		title = d.Subject
	}
	severity := strings.ToUpper(cfgString(d.Payload, "severity"))
	templateColor := "blue"
	switch severity {
	case SeverityUrgent:
		templateColor = "red"
	case SeverityWarning:
		templateColor = "orange"
	}

	mdContent := formatMarkdownSummary(d.Payload)
	if cfgBool(ch.Config, "atAll") {
		mdContent = "<at id=all></at>\n" + mdContent
	}
	elements := []map[string]any{
		{
			"tag":     "markdown",
			"content": mdContent,
		},
	}
	if consoleURL := cfgString(d.Payload, "consoleUrl"); consoleURL != "" {
		elements = append(elements, map[string]any{
			"tag": "action",
			"actions": []map[string]any{
				{
					"tag":  "button",
					"type": "primary",
					"text": map[string]any{
						"tag":     "plain_text",
						"content": "打开控制台审批 / Review in Console",
					},
					"url": consoleURL,
				},
			},
		})
	}

	bodyObj := map[string]any{
		"msg_type": "interactive",
		"card": map[string]any{
			"header": map[string]any{
				"template": templateColor,
				"title": map[string]any{
					"tag":     "plain_text",
					"content": title,
				},
			},
			"elements": elements,
		},
	}
	if secret != "" {
		ts, sign := FeishuSign(secret, s.now())
		bodyObj["timestamp"] = ts
		bodyObj["sign"] = sign
	}

	rawBody, err := json.Marshal(bodyObj)
	if err != nil {
		return permanentErr("marshal feishu card: %v", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hreq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, webhookURL, bytes.NewReader(rawBody))
	if err != nil {
		return permanentErr("build feishu request: %v", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")

	resp, err := s.httpClient(10 * time.Second).Do(hreq)
	if err != nil {
		if IsPermanent(err) {
			return err
		}
		return retryableErr("feishu request failed: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return retryableErr("feishu HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return permanentErr("feishu HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if len(respRaw) > 0 {
		var parsed struct {
			Code       int    `json:"code"`
			StatusCode int    `json:"StatusCode"`
			Msg        string `json:"msg"`
		}
		if json.Unmarshal(respRaw, &parsed) == nil {
			if parsed.Code != 0 {
				return permanentErr("feishu API error code=%d: %s", parsed.Code, parsed.Msg)
			}
			if parsed.StatusCode != 0 {
				return permanentErr("feishu API status=%d: %s", parsed.StatusCode, parsed.Msg)
			}
		}
	}
	return nil
}

func formatMarkdownSummary(payload map[string]any) string {
	var lines []string
	if body := cfgString(payload, "body"); body != "" {
		lines = append(lines, body)
	}
	if ont := cfgString(payload, "ontology"); ont != "" {
		lines = append(lines, fmt.Sprintf("**Ontology**: `%s`", ont))
	}
	if cat := cfgString(payload, "category"); cat != "" {
		lines = append(lines, fmt.Sprintf("**Category**: `%s`", cat))
	}
	if rid := cfgString(payload, "resourceId"); rid != "" {
		lines = append(lines, fmt.Sprintf("**Resource**: `%s`", rid))
	}
	if req := cfgString(payload, "requesterId"); req != "" {
		lines = append(lines, fmt.Sprintf("**Requester**: `%s`", req))
	}
	if sf, ok := payload["summaryFields"].(map[string]string); ok && len(sf) > 0 {
		keys := make([]string, 0, len(sf))
		for k := range sf {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("**%s**: %s", k, sf[k]))
		}
	} else if sfAny, ok := payload["summaryFields"].(map[string]any); ok && len(sfAny) > 0 {
		keys := make([]string, 0, len(sfAny))
		for k := range sfAny {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("**%s**: %v", k, sfAny[k]))
		}
	}
	return strings.Join(lines, "\n")
}
