package iam

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestSecretBoxZeroDowntimeKeyringRotation(t *testing.T) {
	oldKey := bytes.Repeat([]byte{0x11}, 32)
	olderKey := bytes.Repeat([]byte{0x22}, 32)
	newKey := bytes.Repeat([]byte{0x33}, 32)

	oldBox, err := NewSecretBox(oldKey)
	if err != nil {
		t.Fatalf("NewSecretBox old: %v", err)
	}
	olderBox, err := NewSecretBox(olderKey)
	if err != nil {
		t.Fatalf("NewSecretBox older: %v", err)
	}
	ctOld, err := oldBox.Encrypt([]byte("mfa-totp-secret-v1"))
	if err != nil {
		t.Fatalf("Encrypt old: %v", err)
	}
	ctOlder, err := olderBox.Encrypt([]byte("idp-client-secret-v0"))
	if err != nil {
		t.Fatalf("Encrypt older: %v", err)
	}

	// ParsePreviousKeys parses comma-separated 64-hex / base64 keys and rejects malformed entries.
	rawPrev := hex.EncodeToString(oldKey) + " , " + hex.EncodeToString(olderKey)
	prevKeys, err := ParsePreviousKeys(rawPrev)
	if err != nil || len(prevKeys) != 2 {
		t.Fatalf("ParsePreviousKeys: len=%d err=%v", len(prevKeys), err)
	}
	if _, err := ParsePreviousKeys("not-a-valid-key"); err == nil {
		t.Fatal("expected error for malformed previous key")
	}

	// Dual-key box encrypts with newKey, decrypts oldKey/olderKey seamlessly, and flags NeedsReencrypt.
	rotBox, err := NewSecretBoxWithPrevious(newKey, prevKeys)
	if err != nil {
		t.Fatalf("NewSecretBoxWithPrevious: %v", err)
	}
	pt1, err := rotBox.Decrypt(ctOld)
	if err != nil || string(pt1) != "mfa-totp-secret-v1" {
		t.Fatalf("Decrypt old via keyring: pt=%q err=%v", pt1, err)
	}
	pt2, err := rotBox.Decrypt(ctOlder)
	if err != nil || string(pt2) != "idp-client-secret-v0" {
		t.Fatalf("Decrypt older via keyring: pt=%q err=%v", pt2, err)
	}

	needs, pt, err := rotBox.NeedsReencrypt(ctOld)
	if err != nil || !needs || string(pt) != "mfa-totp-secret-v1" {
		t.Fatalf("NeedsReencrypt(ctOld): needs=%v pt=%q err=%v", needs, pt, err)
	}

	// Re-encrypted ciphertext decrypts under primary key with NeedsReencrypt == false.
	reEnc, err := rotBox.Encrypt(pt)
	if err != nil {
		t.Fatalf("Encrypt new: %v", err)
	}
	needsNew, ptNew, err := rotBox.NeedsReencrypt(reEnc)
	if err != nil || needsNew || string(ptNew) != "mfa-totp-secret-v1" {
		t.Fatalf("NeedsReencrypt(reEnc): needs=%v pt=%q err=%v", needsNew, ptNew, err)
	}

	// Once previous keys are dropped, only re-encrypted ciphertext succeeds.
	finalBox, _ := NewSecretBox(newKey)
	if _, err := finalBox.Decrypt(reEnc); err != nil {
		t.Fatalf("finalBox.Decrypt(reEnc): %v", err)
	}
	if _, err := finalBox.Decrypt(ctOld); err == nil {
		t.Fatal("expected finalBox.Decrypt(ctOld) to fail after dropping previous keys")
	}
}
