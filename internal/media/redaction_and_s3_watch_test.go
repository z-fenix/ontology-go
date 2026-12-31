package media

import (
	"strings"
	"testing"
)

func TestMediaRedactionPolicyBuiltInAndCustomDetectors(t *testing.T) {
	pol := &MediaRedactionPolicy{
		BuiltInDetectors: []string{"cn_id_card", "PHONE", "email", "BANK_CARD"},
		CustomRegexes: []MediaCustomRedactor{
			{Name: "EMP_TOKEN", Pattern: `EMP-[0-9]{6}`, Replacement: "[REDACTED:EMP_TOKEN]"},
		},
	}
	if err := ValidateRedactionPolicy(pol); err != nil {
		t.Fatalf("ValidateRedactionPolicy failed: %v", err)
	}
	raw := "Holder ID 11010519900101123X, phone 13812345678, email alice.chen@example.com, card 6222-0210-0111-2222-333, badge EMP-904321."
	out, n := RedactText(raw, pol)
	if n != 5 {
		t.Fatalf("expected 5 PII redactions, got %d; out=%q", n, out)
	}
	for _, secret := range []string{"11010519900101123X", "13812345678", "alice.chen@example.com", "6222-0210-0111-2222-333", "EMP-904321"} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q leaked in redacted text: %q", secret, out)
		}
	}
	for _, token := range []string{"[REDACTED:CN_ID_CARD]", "[REDACTED:PHONE]", "[REDACTED:EMAIL]", "[REDACTED:BANK_CARD]", "[REDACTED:EMP_TOKEN]"} {
		if !strings.Contains(out, token) {
			t.Fatalf("expected redaction token %q in %q", token, out)
		}
	}
}

func TestValidateRedactionPolicyAndS3WatchRejectsInvalidInput(t *testing.T) {
	if err := ValidateRedactionPolicy(&MediaRedactionPolicy{BuiltInDetectors: []string{"UNKNOWN_PII"}}); err == nil {
		t.Fatal("expected error for unknown detector")
	}
	if err := ValidateRedactionPolicy(&MediaRedactionPolicy{CustomRegexes: []MediaCustomRedactor{{Name: "bad", Pattern: "[unclosed"}}}); err == nil {
		t.Fatal("expected error for invalid custom regex")
	}
	if err := ValidateS3WatchConfig(&MediaS3WatchConfig{Enabled: true}); err == nil {
		t.Fatal("expected error when enabled without bucket")
	}
	if err := ValidateS3WatchConfig(&MediaS3WatchConfig{Enabled: true, Bucket: "docs", AccessKeySecretRef: "vault://ak"}); err == nil {
		t.Fatal("expected error when accessKeySecretRef is unpaired with secretKeySecretRef")
	}
	if err := ValidateS3WatchConfig(&MediaS3WatchConfig{Enabled: true, Bucket: "docs", PollIntervalSeconds: 2}); err == nil {
		t.Fatal("expected error for pollIntervalSeconds < 10")
	}
}
