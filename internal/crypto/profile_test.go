package crypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"math/big"
	"testing"
)

func TestParseProfileFailClosed(t *testing.T) {
	p, err := ParseProfile("")
	if err != nil || p != ProfileStandard {
		t.Fatalf("empty profile = (%q, %v), want standard", p, err)
	}
	p, err = ParseProfile("STANDARD")
	if err != nil || p != ProfileStandard {
		t.Fatalf("STANDARD = (%q, %v), want standard", p, err)
	}
	p, err = ParseProfile("gm")
	if err != nil || p != ProfileGM {
		t.Fatalf("gm = (%q, %v), want gm", p, err)
	}
	if _, err := ParseProfile("sm4-only"); err == nil {
		t.Fatal("expected error for invalid ONTO_CRYPTO_PROFILE value")
	}
}

func TestGMSelfTest(t *testing.T) {
	if err := SelfTest(ProfileGM); err != nil {
		t.Fatalf("GM power-on self-test failed: %v", err)
	}
	if err := SelfTest(ProfileStandard); err != nil {
		t.Fatalf("standard self-test failed: %v", err)
	}
}

func TestHashHexStandardAndSM3Vectors(t *testing.T) {
	// Official GB/T 32905 SM3 test vector for "abc":
	// 66c7f0f462eeedd9d1f2d46bdc10e4e24167c4875cf2f7a2297da02b8f4ba8e0
	gotSM3 := HashHex(HashAlgSM3, []byte("abc"))
	wantSM3 := "66c7f0f462eeedd9d1f2d46bdc10e4e24167c4875cf2f7a2297da02b8f4ba8e0"
	if gotSM3 != wantSM3 {
		t.Fatalf("SM3(\"abc\") = %s, want %s", gotSM3, wantSM3)
	}
	// Official SHA-256 test vector for "abc":
	gotSHA := HashHex(HashAlgSHA256, []byte("abc"))
	wantSHA := "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if gotSHA != wantSHA {
		t.Fatalf("SHA256(\"abc\") = %s, want %s", gotSHA, wantSHA)
	}
	if NormalizeHashAlg("") != HashAlgSHA256 || NormalizeHashAlg("sm3") != HashAlgSM3 {
		t.Fatal("NormalizeHashAlg mismatch")
	}
}

func TestBlobDualModeAndBidirectionalMigration(t *testing.T) {
	k1 := bytes.Repeat([]byte{0x11}, 32)
	k2 := bytes.Repeat([]byte{0x22}, 32)
	plain := []byte("sensitive-iam-signing-private-key")

	// 1. Standard mode writes v1: prefix.
	v1Blob, err := SealBlob(ProfileStandard, k1, plain)
	if err != nil {
		t.Fatalf("SealBlob standard: %v", err)
	}
	if !bytes.HasPrefix(v1Blob, PrefixStandard) {
		t.Fatalf("expected v1: prefix, got %q", v1Blob[:4])
	}

	// 2. GM mode writes gm1: prefix (SM4-GCM).
	gmBlob, err := SealBlob(ProfileGM, k1, plain)
	if err != nil {
		t.Fatalf("SealBlob gm: %v", err)
	}
	if !bytes.HasPrefix(gmBlob, PrefixGM) {
		t.Fatalf("expected gm1: prefix, got %q", gmBlob[:4])
	}

	// 3. Pre-versioned unprefixed AES-256-GCM legacy blob.
	blk, _ := aes.NewCipher(k1)
	gcm, _ := cipher.NewGCM(blk)
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	legacyBlob := gcm.Seal(nonce, nonce, plain, nil)

	// In standard mode: v1: and unprefixed legacy under k1 decrypt with usedLegacy=false; gm1: flags usedLegacy=true.
	if pt, leg, det, err := OpenBlobWithKeyring(ProfileStandard, k1, nil, v1Blob); err != nil || leg || det != ProfileStandard || !bytes.Equal(pt, plain) {
		t.Fatalf("standard open v1: pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}
	if pt, leg, det, err := OpenBlobWithKeyring(ProfileStandard, k1, nil, legacyBlob); err != nil || leg || det != ProfileStandard || !bytes.Equal(pt, plain) {
		t.Fatalf("standard open legacy: pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}
	if pt, leg, det, err := OpenBlobWithKeyring(ProfileStandard, k1, nil, gmBlob); err != nil || !leg || det != ProfileGM || !bytes.Equal(pt, plain) {
		t.Fatalf("standard open gm1 (rollback check): pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}

	// In GM mode: gm1: under k1 has usedLegacy=false; v1: and unprefixed legacy flag usedLegacy=true for zero-downtime migration.
	if pt, leg, det, err := OpenBlobWithKeyring(ProfileGM, k1, nil, gmBlob); err != nil || leg || det != ProfileGM || !bytes.Equal(pt, plain) {
		t.Fatalf("gm open gm1: pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}
	if pt, leg, det, err := OpenBlobWithKeyring(ProfileGM, k1, nil, v1Blob); err != nil || !leg || det != ProfileStandard || !bytes.Equal(pt, plain) {
		t.Fatalf("gm open v1: pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}
	if pt, leg, det, err := OpenBlobWithKeyring(ProfileGM, k1, nil, legacyBlob); err != nil || !leg || det != ProfileStandard || !bytes.Equal(pt, plain) {
		t.Fatalf("gm open legacy: pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}

	// Simultaneous KEK + profile rotation (old k1 v1: -> new k2 gm1:).
	if pt, leg, _, err := OpenBlobWithKeyring(ProfileGM, k2, [][]byte{k1}, v1Blob); err != nil || !leg || !bytes.Equal(pt, plain) {
		t.Fatalf("gm open v1 with previous key: pt=%q leg=%v err=%v", pt, leg, err)
	}
}

func TestSplitDualModeAndRotation(t *testing.T) {
	k1 := bytes.Repeat([]byte{0x41}, 32)
	k2 := bytes.Repeat([]byte{0x42}, 32)
	plain := []byte(`{"apiKey":"vault-secret-123"}`)

	ctStd, nStd, err := SealSplit(ProfileStandard, k1, plain)
	if err != nil || !bytes.HasPrefix(ctStd, PrefixStandard) {
		t.Fatalf("SealSplit standard: err=%v", err)
	}
	ctGM, nGM, err := SealSplit(ProfileGM, k2, plain)
	if err != nil || !bytes.HasPrefix(ctGM, PrefixGM) {
		t.Fatalf("SealSplit gm: err=%v", err)
	}

	// GM mode reads standard ciphertext under previous key and marks usedLegacy=true.
	pt, leg, det, err := OpenSplitWithKeyring(ProfileGM, k2, [][]byte{k1}, ctStd, nStd)
	if err != nil || !leg || det != ProfileStandard || !bytes.Equal(pt, plain) {
		t.Fatalf("OpenSplitWithKeyring cross-profile: pt=%q leg=%v det=%q err=%v", pt, leg, det, err)
	}
	// GM mode reads gm1: under primary key with usedLegacy=false.
	pt2, leg2, det2, err := OpenSplitWithKeyring(ProfileGM, k2, [][]byte{k1}, ctGM, nGM)
	if err != nil || leg2 || det2 != ProfileGM || !bytes.Equal(pt2, plain) {
		t.Fatalf("OpenSplitWithKeyring gm primary: pt=%q leg=%v det=%q err=%v", pt2, leg2, det2, err)
	}
}

func TestSM2KeygenPKCS8JWKAndSignVerify(t *testing.T) {
	priv, err := GenerateSM2Key()
	if err != nil {
		t.Fatalf("GenerateSM2Key: %v", err)
	}
	der, err := MarshalSM2PrivateKeyPKCS8(priv)
	if err != nil {
		t.Fatalf("MarshalSM2PrivateKeyPKCS8: %v", err)
	}
	signer, err := ParsePrivateKeyPKCS8(der)
	if err != nil {
		t.Fatalf("ParsePrivateKeyPKCS8: %v", err)
	}
	jwk := SM2PublicJWK("key-sm2-test", &priv.PublicKey)
	if jwk["kty"] != "EC" || jwk["crv"] != "SM2" || jwk["alg"] != "SM2" {
		t.Fatalf("unexpected SM2 JWK: %+v", jwk)
	}
	xb, _ := base64.RawURLEncoding.DecodeString(jwk["x"].(string))
	yb, _ := base64.RawURLEncoding.DecodeString(jwk["y"].(string))
	pub, err := ParseSM2PublicKey(new(big.Int).SetBytes(xb), new(big.Int).SetBytes(yb))
	if err != nil || !IsSM2PublicKey(pub) {
		t.Fatalf("ParseSM2PublicKey failed: err=%v", err)
	}

	msg := []byte("eyJhbGciOiJTTTIiLCJ0eXAiOiJKV1QifQ.eyJzdWIiOiJhbGljZSJ9")
	sig, err := SignSM2Raw(priv, msg)
	if err != nil || len(sig) != 64 {
		t.Fatalf("SignSM2Raw: len=%d err=%v", len(sig), err)
	}
	if !VerifySM2Raw(pub, msg, sig) {
		t.Fatal("VerifySM2Raw returned false for valid signature")
	}
	// Verify parsed signer public key matches too.
	if !IsSM2PublicKey(signer.Public()) {
		t.Fatalf("parsed signer public key is not SM2: %T", signer.Public())
	}
	// Tampered message must fail.
	if VerifySM2Raw(pub, append(msg, 'x'), sig) {
		t.Fatal("VerifySM2Raw accepted tampered message")
	}
	// Tampered signature must fail.
	badSig := append([]byte(nil), sig...)
	badSig[0] ^= 0xff
	if VerifySM2Raw(pub, msg, badSig) {
		t.Fatal("VerifySM2Raw accepted tampered signature")
	}
}
