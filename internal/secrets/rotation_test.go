package secrets

import (
	"bytes"
	"encoding/hex"
	"testing"

	ontocrypto "github.com/acme/ontology/internal/crypto"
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

func TestVaultDualModeStandardToGMAndRollback(t *testing.T) {
	k1 := bytes.Repeat([]byte{0x77}, 32)
	k2 := bytes.Repeat([]byte{0x88}, 32)
	plain := []byte(`{"dsn":"postgres://erp@db.internal/erp"}`)

	ctV1, nV1, err := EncryptWithProfile(ontocrypto.ProfileStandard, k1, plain)
	if err != nil || !bytes.HasPrefix(ctV1, ontocrypto.PrefixStandard) {
		t.Fatalf("EncryptWithProfile standard: err=%v", err)
	}
	// Under GM profile with rotated key k2 (prev=[k1]), decrypt succeeds and flags usedLegacy=true.
	pt, usedLegacy, err := DecryptWithKeyringProfile(ontocrypto.ProfileGM, k2, [][]byte{k1}, ctV1, nV1)
	if err != nil || !usedLegacy || !bytes.Equal(pt, plain) {
		t.Fatalf("DecryptWithKeyringProfile gm fallback: usedLegacy=%v pt=%q err=%v", usedLegacy, pt, err)
	}
	// Re-encrypt under GM profile (SM4-GCM, gm1: prefix).
	ctGM, nGM, err := EncryptWithProfile(ontocrypto.ProfileGM, k2, pt)
	if err != nil || !bytes.HasPrefix(ctGM, ontocrypto.PrefixGM) {
		t.Fatalf("EncryptWithProfile gm: err=%v", err)
	}
	ptGM, usedLegacyGM, err := DecryptWithKeyringProfile(ontocrypto.ProfileGM, k2, [][]byte{k1}, ctGM, nGM)
	if err != nil || usedLegacyGM || !bytes.Equal(ptGM, plain) {
		t.Fatalf("DecryptWithKeyringProfile gm primary: usedLegacy=%v err=%v", usedLegacyGM, err)
	}
	// Roll back to standard profile with k2: gm1: is flagged for re-encryption back to v1:.
	ptBack, usedLegacyBack, err := DecryptWithKeyringProfile(ontocrypto.ProfileStandard, k2, nil, ctGM, nGM)
	if err != nil || !usedLegacyBack || !bytes.Equal(ptBack, plain) {
		t.Fatalf("DecryptWithKeyringProfile standard rollback: usedLegacy=%v err=%v", usedLegacyBack, err)
	}
}
