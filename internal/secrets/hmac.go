package secrets

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderWebhookSignature carries `sha256=<hex>` HMAC-SHA256 signature over "<unix_ts>.<body>".
	HeaderWebhookSignature = "X-Ontology-Signature-256"
	// HeaderWebhookTimestamp carries the Unix timestamp (seconds) bound into the HMAC payload.
	HeaderWebhookTimestamp = "X-Ontology-Timestamp"
)

// SignWebhookPayload computes an HMAC-SHA256 signature over "<unix_timestamp>.<body>".
func SignWebhookPayload(secret string, ts time.Time, body []byte) (signatureHeader, timestampHeader string) {
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	tsStr := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tsStr))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil)), tsStr
}

// VerifyWebhookSignature verifies the HMAC-SHA256 header and optional replay window (maxSkew > 0).
func VerifyWebhookSignature(secret, timestampHeader, signatureHeader string, body []byte, now time.Time, maxSkew time.Duration) bool {
	if secret == "" || timestampHeader == "" || signatureHeader == "" {
		return false
	}
	tsUnix, err := strconv.ParseInt(strings.TrimSpace(timestampHeader), 10, 64)
	if err != nil {
		return false
	}
	if maxSkew > 0 {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		diff := now.Sub(time.Unix(tsUnix, 0))
		if diff < 0 {
			diff = -diff
		}
		if diff > maxSkew {
			return false
		}
	}
	wantSig, _ := SignWebhookPayload(secret, time.Unix(tsUnix, 0), body)
	return hmac.Equal([]byte(wantSig), []byte(strings.TrimSpace(signatureHeader)))
}

// FormatSignaturePayload builds the canonical string signed by SignWebhookPayload.
func FormatSignaturePayload(ts int64, body []byte) string {
	return fmt.Sprintf("%d.%s", ts, string(body))
}
