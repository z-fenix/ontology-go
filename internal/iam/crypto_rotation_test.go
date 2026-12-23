package iam

import (
	"bytes"
	"encoding/hex"
	"testing"

	ontocrypto "github.com/acme/ontology/internal/crypto"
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

func TestSecretBoxDualModeStandardToGMAndRollback(t *testing.T) {
	k1 := bytes.Repeat([]byte{0x55}, 32)
	k2 := bytes.Repeat([]byte{0x66}, 32)
	secret := []byte("saml-idp-client-secret-and-totp-seed")

	// Start in standard profile (AES-256-GCM, prefix v1:).
	stdBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileStandard, k1, nil)
	if err != nil {
		t.Fatalf("NewSecretBoxWithProfile standard: %v", err)
	}
	v1CT, err := stdBox.Encrypt(secret)
	if err != nil {
		t.Fatalf("Encrypt standard: %v", err)
	}
	if !bytes.HasPrefix(v1CT, ontocrypto.PrefixStandard) {
		t.Fatalf("expected v1: prefix, got %q", v1CT[:4])
	}

	// Switch to GM profile (SM4-GCM, prefix gm1:) while rotating KEK k1 -> k2.
	gmBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileGM, k2, [][]byte{k1})
	if err != nil {
		t.Fatalf("NewSecretBoxWithProfile gm: %v", err)
	}
	needs, pt, err := gmBox.NeedsReencrypt(v1CT)
	if err != nil || !needs || !bytes.Equal(pt, secret) {
		t.Fatalf("gmBox.NeedsReencrypt(v1CT): needs=%v pt=%q err=%v", needs, pt, err)
	}
	gmCT, err := gmBox.Encrypt(pt)
	if err != nil {
		t.Fatalf("gmBox.Encrypt: %v", err)
	}
	if !bytes.HasPrefix(gmCT, ontocrypto.PrefixGM) {
		t.Fatalf("expected gm1: prefix, got %q", gmCT[:4])
	}
	needsAfter, ptAfter, err := gmBox.NeedsReencrypt(gmCT)
	if err != nil || needsAfter || !bytes.Equal(ptAfter, secret) {
		t.Fatalf("gmBox.NeedsReencrypt(gmCT): needs=%v pt=%q err=%v", needsAfter, ptAfter, err)
	}

	// Bidirectional rollback: switch back to standard profile with k2, verify gm1: is flagged & re-encrypted to v1:.
	rollbackStd, err := NewSecretBoxWithProfile(ontocrypto.ProfileStandard, k2, nil)
	if err != nil {
		t.Fatalf("rollback box: %v", err)
	}
	needsBack, ptBack, err := rollbackStd.NeedsReencrypt(gmCT)
	if err != nil || !needsBack || !bytes.Equal(ptBack, secret) {
		t.Fatalf("rollbackStd.NeedsReencrypt(gmCT): needs=%v pt=%q err=%v", needsBack, ptBack, err)
	}
	v1Back, err := rollbackStd.Encrypt(ptBack)
	if err != nil || !bytes.HasPrefix(v1Back, ontocrypto.PrefixStandard) {
		t.Fatalf("rollback encrypt: err=%v", err)
	}
	if needsFinal, _, err := rollbackStd.NeedsReencrypt(v1Back); err != nil || needsFinal {
		t.Fatalf("rollbackStd.NeedsReencrypt(v1Back): needs=%v err=%v", needsFinal, err)
	}
}
