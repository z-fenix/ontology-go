package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

// WebhookSignatureHeader computes a deterministic HMAC signature over "<timestamp>.<body>"
// supporting both international HMAC-SHA256 and Chinese GM HMAC-SM3.
func WebhookSignatureHeader(algorithm, secret string, ts time.Time, rawBody []byte) (headerName, headerValue, timestampSec string) {
	timestampSec = strconv.FormatInt(ts.Unix(), 10)
	alg := strings.ToUpper(strings.TrimSpace(algorithm))
	signingInput := append([]byte(timestampSec+"."), rawBody...)
	if alg == "HMAC-SM3" || alg == "SM3" {
		mac := hmac.New(func() hash.Hash { return ontocrypto.NewHash("SM3") }, []byte(secret))
		_, _ = mac.Write(signingInput)
		return "X-Onto-Signature-SM3", "sm3=" + hex.EncodeToString(mac.Sum(nil)), timestampSec
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(signingInput)
	return "X-Onto-Signature-256", "sha256=" + hex.EncodeToString(mac.Sum(nil)), timestampSec
}

var blockedWebhookHeaders = map[string]bool{
	"host":                 true,
	"content-length":       true,
	"transfer-encoding":    true,
	"connection":           true,
	"x-onto-signature-256": true,
	"x-onto-signature-sm3": true,
	"x-onto-timestamp":     true,
	"x-onto-delivery-id":   true,
}

// sendWebhook delivers a sanitized JSON event envelope to a generic HTTP(S) webhook with
// mandatory egress allowlist validation and optional HMAC-SHA256 / HMAC-SM3 signature headers.
func (s *Service) sendWebhook(ctx context.Context, ch *Channel, d Delivery) error {
	rawURL := strings.TrimSpace(cfgString(ch.Config, "webhookUrl"))
	if rawURL == "" {
		return permanentErr("webhook channel missing config.webhookUrl")
	}

	// 1. Enforce tenant egress allowlist BEFORE resolving any secret.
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

	now := s.now().UTC()
	envelope := map[string]any{
		"deliveryId": d.ID,
		"orgId":      d.OrgID,
		"channelId":  ch.ID,
		"channel":    ch.Name,
		"subject":    d.Subject,
		"timestamp":  now.Format(time.RFC3339),
		"payload":    d.Payload,
	}
	rawBody, err := json.Marshal(envelope)
	if err != nil {
		return permanentErr("marshal webhook envelope: %v", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hreq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rawURL, bytes.NewReader(rawBody))
	if err != nil {
		return permanentErr("build webhook request: %v", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	hreq.Header.Set("X-Onto-Delivery-Id", d.ID)
	hreq.Header.Set("X-Onto-Timestamp", strconv.FormatInt(now.Unix(), 10))

	if rawHeaders, ok := ch.Config["headers"].(map[string]any); ok {
		for k, v := range rawHeaders {
			key := strings.TrimSpace(k)
			if key == "" || blockedWebhookHeaders[strings.ToLower(key)] {
				continue
			}
			val := strings.TrimSpace(fmtString(v))
			if val != "" && !strings.ContainsAny(val, "\r\n") {
				hreq.Header.Set(key, val)
			}
		}
	}

	if secret != "" {
		alg := cfgString(ch.Config, "signAlgorithm")
		if alg == "" && ontocrypto.CurrentProfile() == ontocrypto.ProfileGM {
			alg = "HMAC-SM3"
		}
		hdrName, hdrVal, tsSec := WebhookSignatureHeader(alg, secret, now, rawBody)
		hreq.Header.Set("X-Onto-Timestamp", tsSec)
		hreq.Header.Set(hdrName, hdrVal)
	}

	resp, err := s.httpClient(10 * time.Second).Do(hreq)
	if err != nil {
		if IsPermanent(err) {
			return err
		}
		return retryableErr("webhook request failed: %v", err)
	}
	defer resp.Body.Close()
	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return retryableErr("webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return permanentErr("webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	return nil
}

func fmtString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
