package secrets

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func TestVaultKeyringDecryptionAndPreviousKeyParsing(t *testing.T) {
	oldKey := bytes.Repeat([]byte{0x44}, 32)
	newKey := bytes.Repeat([]byte{0x55}, 32)

	ct, nonce, err := Encrypt(oldKey, []byte(`{"token":"sk-live-secret"}`))
	if err != nil {
		t.Fatalf("Encrypt old: %v", err)
	}

	prev, err := ParsePreviousMasterKeys(hex.EncodeToString(oldKey))
	if err != nil || len(prev) != 1 {
		t.Fatalf("ParsePreviousMasterKeys: len=%d err=%v", len(prev), err)
	}
	if _, err := ParsePreviousMasterKeys("bad-key-value"); err == nil {
		t.Fatal("expected error for malformed previous vault master key")
	}

	// Fallback decrypt via previous key sets usedLegacy = true.
	pt, usedLegacy, err := DecryptWithKeyring(newKey, prev, ct, nonce)
	if err != nil || !usedLegacy || string(pt) != `{"token":"sk-live-secret"}` {
		t.Fatalf("DecryptWithKeyring fallback: usedLegacy=%v pt=%q err=%v", usedLegacy, pt, err)
	}

	// Re-encrypted row decrypts via primary key with usedLegacy = false.
	ctNew, nonceNew, err := Encrypt(newKey, pt)
	if err != nil {
		t.Fatalf("Encrypt new: %v", err)
	}
	pt2, usedLegacy2, err := DecryptWithKeyring(newKey, prev, ctNew, nonceNew)
	if err != nil || usedLegacy2 || string(pt2) != string(pt) {
		t.Fatalf("DecryptWithKeyring primary: usedLegacy=%v pt=%q err=%v", usedLegacy2, pt2, err)
	}
}
