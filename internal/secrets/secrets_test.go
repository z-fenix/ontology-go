package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"testing"
	"time"
)

func TestAES256GCMRoundtripAndTamper(t *testing.T) {
	keyHex := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	key, err := ParseMasterKey(keyHex)
	if err != nil {
		t.Fatalf("ParseMasterKey(hex): %v", err)
	}
	b64Key, err := ParseMasterKey(base64.StdEncoding.EncodeToString(key))
	if err != nil || !bytes.Equal(key, b64Key) {
		t.Fatalf("ParseMasterKey(base64) mismatch: %v", err)
	}
	if _, err := ParseMasterKey("too-short"); err == nil {
		t.Fatalf("expected error for malformed master key")
	}

	plain := []byte(`{"token":"sk-live-9876543210abcdef","endpoint":"https://erp.example.com"}`)
	ct1, n1, err := Encrypt(key, plain)
	if err != nil {
		t.Fatalf("Encrypt 1: %v", err)
	}
	ct2, n2, err := Encrypt(key, plain)
	if err != nil {
		t.Fatalf("Encrypt 2: %v", err)
	}
	if bytes.Equal(n1, n2) || bytes.Equal(ct1, ct2) {
		t.Fatalf("random nonces must produce distinct ciphertexts")
	}
	got, err := Decrypt(key, ct1, n1)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Decrypt roundtrip failed: err=%v got=%q", err, got)
	}

	// Flip 1 bit of ciphertext -> GCM authentication tag MUST fail.
	tampered := append([]byte{}, ct1...)
	tampered[0] ^= 0x01
	if _, err := Decrypt(key, tampered, n1); err == nil {
		t.Fatalf("tampered ciphertext must fail authentication")
	}

	// Wrong key MUST fail.
	wrongKey, _ := hex.DecodeString("fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210")
	if _, err := Decrypt(wrongKey, ct1, n1); err == nil {
		t.Fatalf("wrong key must fail decryption")
	}
}

func TestMaskSecretAndExtractField(t *testing.T) {
	if got := MaskSecret("short"); got != "****" {
		t.Fatalf("short mask = %q, want ****", got)
	}
	if got := MaskSecret("sk-proj-1234567890abcd"); got != "sk-•••abcd" {
		t.Fatalf("long mask = %q, want sk-•••abcd", got)
	}
	val, err := extractField(`{"apiKey":"abc-123","nested":{"x":1}}`, "erp", "apiKey")
	if err != nil || val != "abc-123" {
		t.Fatalf("extractField apiKey = %q, %v", val, err)
	}
	if _, err := extractField(`{"apiKey":"abc-123"}`, "erp", "missing"); err == nil {
		t.Fatalf("expected missing field error")
	}
}

func TestSecretFieldWithoutAValueIsAnError(t *testing.T) {
	const secret = `{"token": null, "empty": "", "text": "null", "port": 8443, "tls": false, "nested": {"x": null}}`
	if got, err := extractField(secret, "erp", "token"); err == nil || got != "" {
		t.Errorf("null = %q, %v; want an error, as for a field that is missing", got, err)
	}
	for field, want := range map[string]string{"empty": "", "text": "null", "port": "8443", "tls": "false", "nested": `{"x":null}`} {
		if got, err := extractField(secret, "erp", field); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", field, got, err, want)
		}
	}
}

func TestEvaluateEgressPolicy(t *testing.T) {
	pol := &EgressPolicy{
		OrgID:           "default",
		Mode:            EgressModeAllowList,
		AllowedHosts:    []string{"api.erp.example.com", "*.sap.internal", "mock-mro:9090"},
		BlockPrivateIPs: true,
		RequireHTTPS:    true,
	}
	if r := EvaluateEgress(pol, "https://api.erp.example.com/v1/orders"); !r.Allowed {
		t.Fatalf("expected exact host allowed: %+v", r)
	}
	if r := EvaluateEgress(pol, "https://eu.sap.internal/hook"); !r.Allowed || r.MatchedRule != "*.sap.internal" {
		t.Fatalf("expected wildcard host allowed: %+v", r)
	}
	if r := EvaluateEgress(pol, "http://api.erp.example.com/v1/orders"); r.Allowed {
		t.Fatalf("expected http blocked when requireHttps=true")
	}
	if r := EvaluateEgress(pol, "https://169.254.169.254/latest/meta-data/"); r.Allowed {
		t.Fatalf("expected metadata private IP blocked")
	}
	if r := EvaluateEgress(pol, "https://evil.attacker.io/exfil"); r.Allowed {
		t.Fatalf("expected unlisted domain blocked")
	}
	// Bare wildcard domain without subdomain should not match *.sap.internal
	if r := EvaluateEgress(pol, "https://sap.internal/hook"); r.Allowed {
		t.Fatalf("expected bare root domain not to match *.sap.internal")
	}
}

func TestHMACWebhookSigning(t *testing.T) {
	now := time.Unix(1770000000, 0).UTC()
	body := []byte(`{"event":"WORK_ORDER_CLOSED","pk":"WO-1001"}`)
	sig, ts := SignWebhookPayload("whsec_super_secret", now, body)
	if !VerifyWebhookSignature("whsec_super_secret", ts, sig, body, now.Add(30*time.Second), 5*time.Minute) {
		t.Fatalf("valid HMAC signature rejected")
	}
	if VerifyWebhookSignature("wrong_secret", ts, sig, body, now, 5*time.Minute) {
		t.Fatalf("wrong secret accepted")
	}
	if VerifyWebhookSignature("whsec_super_secret", ts, sig, []byte(`{"tampered":true}`), now, 5*time.Minute) {
		t.Fatalf("tampered body accepted")
	}
	if VerifyWebhookSignature("whsec_super_secret", ts, sig, body, now.Add(10*time.Minute), 5*time.Minute) {
		t.Fatalf("expired timestamp beyond skew accepted")
	}
}
