// Package crypto provides deployment-wide dual-mode cryptographic primitives supporting both
// international standard algorithms (AES-256-GCM, SHA-256, RS256/ES256) and Chinese Commercial
// Cryptography (GB/T 32907 SM4-GCM, GB/T 32905 SM3, GB/T 32918 SM2) via pure Go (CGO_ENABLED=0).
package crypto

import (
	"bytes"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"math/big"
	"os"
	"strings"

	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/sm3"
	"github.com/emmansun/gmsm/sm4"
	"github.com/emmansun/gmsm/smx509"
)

const (
	// EnvProfile selects the active cryptographic baseline across the deployment: "standard" (default) or "gm".
	EnvProfile = "ONTO_CRYPTO_PROFILE"

	// HashAlgSHA256 identifies SHA-256 digests in audit hash chains and receipts.
	HashAlgSHA256 = "SHA256"
	// HashAlgSM3 identifies GB/T 32905 SM3 digests in audit hash chains and receipts.
	HashAlgSM3 = "SM3"

	// AlgSM2 is the JWT/JWS algorithm identifier for GB/T 32918 SM2-with-SM3 signatures.
	AlgSM2 = "SM2"
	// CurveSM2 is the JWK curve identifier for the sm2p256v1 curve.
	CurveSM2 = "SM2"
)

// Profile identifies the deployment-level cryptographic algorithm suite.
type Profile string

const (
	ProfileStandard Profile = "standard"
	ProfileGM       Profile = "gm"
)

var (
	// PrefixStandard tags ciphertexts encrypted with AES-256-GCM.
	PrefixStandard = []byte("v1:")
	// PrefixGM tags ciphertexts encrypted with SM4-GCM.
	PrefixGM = []byte("gm1:")

	sm4KDFDomain = []byte("onto-sm4-gcm-v1:")
)

// ParseProfile validates a raw ONTO_CRYPTO_PROFILE value. Empty defaults to "standard";
// any unrecognized value fails closed with an explicit error.
func ParseProfile(raw string) (Profile, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", string(ProfileStandard):
		return ProfileStandard, nil
	case string(ProfileGM):
		return ProfileGM, nil
	default:
		return "", fmt.Errorf("invalid %s=%q (supported values: standard, gm)", EnvProfile, raw)
	}
}

// ActiveProfile reads and validates ONTO_CRYPTO_PROFILE from the process environment.
func ActiveProfile() (Profile, error) {
	return ParseProfile(os.Getenv(EnvProfile))
}

// CurrentProfile returns the active profile from ONTO_CRYPTO_PROFILE, defaulting to standard
// when unset. Services should validate ActiveProfile() at startup so invalid values fail closed.
func CurrentProfile() Profile {
	p, err := ActiveProfile()
	if err != nil {
		return ProfileStandard
	}
	return p
}

// ValidateEnv checks ONTO_CRYPTO_PROFILE, validates ONTO_KMS_PROVIDER configuration,
// and runs algorithm power-on self-tests when GM mode is enabled.
func ValidateEnv() (Profile, error) {
	p, err := ActiveProfile()
	if err != nil {
		return "", err
	}
	if err := SelfTest(p); err != nil {
		return "", err
	}
	if _, err := NewKMSFromEnv(); err != nil {
		return "", err
	}
	return p, nil
}

// SelfTest runs GM/T 0028 power-on algorithm self-tests for SM2, SM3, and SM4 when GM profile is active.
func SelfTest(p Profile) error {
	if p != ProfileGM {
		return nil
	}
	if err := sm4.SelfTest(); err != nil {
		return fmt.Errorf("SM4 self-test failed: %w", err)
	}
	if err := sm3.SelfTest(); err != nil {
		return fmt.Errorf("SM3 self-test failed: %w", err)
	}
	if err := sm2.SelfTest(); err != nil {
		return fmt.Errorf("SM2 self-test failed: %w", err)
	}
	return nil
}

// CipherName returns the human-readable symmetric cipher name for profile.
func (p Profile) CipherName() string {
	if p == ProfileGM {
		return "SM4-GCM"
	}
	return "AES-256-GCM"
}

// CipherPrefix returns the versioned wire prefix for profile ("v1:" or "gm1:").
func (p Profile) CipherPrefix() []byte {
	if p == ProfileGM {
		return PrefixGM
	}
	return PrefixStandard
}

// DefaultHashAlg returns the hash algorithm used for new audit chain entries and receipts.
func (p Profile) DefaultHashAlg() string {
	if p == ProfileGM {
		return HashAlgSM3
	}
	return HashAlgSHA256
}

// DefaultSigningAlg returns the default JWT signing algorithm for profile ("RS256" or "SM2").
func (p Profile) DefaultSigningAlg() string {
	if p == ProfileGM {
		return AlgSM2
	}
	return "RS256"
}

// DefaultHashAlg returns the active hash algorithm ("SHA256" or "SM3") from ONTO_CRYPTO_PROFILE.
func DefaultHashAlg() string {
	return CurrentProfile().DefaultHashAlg()
}

// NormalizeHashAlg normalizes a stored or requested hash algorithm name to "SHA256" or "SM3".
func NormalizeHashAlg(alg string) string {
	switch strings.ToUpper(strings.TrimSpace(alg)) {
	case HashAlgSM3, "SM3-256":
		return HashAlgSM3
	default:
		return HashAlgSHA256
	}
}

// NewHash constructs a streaming hash.Hash for alg ("SHA256" or "SM3").
func NewHash(alg string) hash.Hash {
	if NormalizeHashAlg(alg) == HashAlgSM3 {
		return sm3.New()
	}
	return sha256.New()
}

// HashHex computes the lowercase hex digest of data using alg ("SHA256" or "SM3").
func HashHex(alg string, data []byte) string {
	if NormalizeHashAlg(alg) == HashAlgSM3 {
		sum := sm3.Sum(data)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// DeriveSM4Key derives a deterministic 128-bit SM4 key from a 32-byte deployment master key
// using GB/T 32905 SM3-KDF with domain separation.
func DeriveSM4Key(masterKey32 []byte) ([]byte, error) {
	if len(masterKey32) != 32 {
		return nil, fmt.Errorf("master key must be exactly 32 bytes, got %d", len(masterKey32))
	}
	z := make([]byte, 0, len(sm4KDFDomain)+len(masterKey32))
	z = append(z, sm4KDFDomain...)
	z = append(z, masterKey32...)
	derived := sm3.Kdf(z, 16)
	if len(derived) != 16 {
		return nil, errors.New("SM3-KDF failed to derive 16-byte SM4 key")
	}
	return derived, nil
}

// NewAEAD constructs an AES-256-GCM (standard) or SM4-GCM (gm) AEAD cipher from a 32-byte master key.
func NewAEAD(profile Profile, key32 []byte) (cipher.AEAD, error) {
	if len(key32) != 32 {
		return nil, fmt.Errorf("master key must be exactly 32 bytes, got %d", len(key32))
	}
	switch profile {
	case ProfileGM:
		sm4Key, err := DeriveSM4Key(key32)
		if err != nil {
			return nil, err
		}
		blk, err := sm4.NewCipher(sm4Key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(blk)
	case "", ProfileStandard:
		blk, err := aes.NewCipher(key32)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(blk)
	default:
		return nil, fmt.Errorf("unsupported crypto profile %q", profile)
	}
}

// DetectCipherPrefix strips a recognized version prefix ("v1:" or "gm1:") from raw.
// Unprefixed legacy ciphertexts return (ProfileStandard, raw, false).
func DetectCipherPrefix(raw []byte) (profile Profile, body []byte, hasPrefix bool) {
	if bytes.HasPrefix(raw, PrefixGM) {
		return ProfileGM, raw[len(PrefixGM):], true
	}
	if bytes.HasPrefix(raw, PrefixStandard) {
		return ProfileStandard, raw[len(PrefixStandard):], true
	}
	return ProfileStandard, raw, false
}

// SealBlob encrypts plaintext into `<prefix> || nonce(12B) || ciphertext` using profile.
func SealBlob(profile Profile, key32, plaintext []byte) ([]byte, error) {
	aead, err := NewAEAD(profile, key32)
	if err != nil {
		return nil, err
	}
	prefix := profile.CipherPrefix()
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}
	out := make([]byte, 0, len(prefix)+len(nonce)+len(plaintext)+aead.Overhead())
	out = append(out, prefix...)
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, plaintext, nil)
	return out, nil
}

// OpenBlobWithKeyring decrypts a versioned ("v1:" / "gm1:") or unprefixed legacy AES-256-GCM blob,
// trying primary first and then retired previous keys.
// usedLegacy is true when either a previous key was needed OR the ciphertext profile does not match active.
func OpenBlobWithKeyring(active Profile, primary []byte, previous [][]byte, blob []byte) (plaintext []byte, usedLegacy bool, detected Profile, err error) {
	if active == "" {
		active = ProfileStandard
	}
	detected, body, _ := DetectCipherPrefix(blob)
	aeadPrimary, err := NewAEAD(detected, primary)
	if err != nil {
		return nil, false, detected, err
	}
	ns := aeadPrimary.NonceSize()
	if len(body) < ns {
		return nil, false, detected, errors.New("ciphertext too short")
	}
	profileMismatch := detected != active
	pt, primaryErr := aeadPrimary.Open(nil, body[:ns], body[ns:], nil)
	if primaryErr == nil {
		return pt, profileMismatch, detected, nil
	}
	for _, pk := range previous {
		aeadPrev, perr := NewAEAD(detected, pk)
		if perr != nil {
			continue
		}
		pns := aeadPrev.NonceSize()
		if len(body) < pns {
			continue
		}
		if pt, oerr := aeadPrev.Open(nil, body[:pns], body[pns:], nil); oerr == nil {
			return pt, true, detected, nil
		}
	}
	return nil, false, detected, primaryErr
}

// SealSplit encrypts plaintext returning a version-prefixed ciphertext (`v1:` or `gm1:`) and separate 12-byte nonce.
func SealSplit(profile Profile, key32, plaintext []byte) (ciphertext, nonce []byte, err error) {
	aead, err := NewAEAD(profile, key32)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, fmt.Errorf("generate nonce: %w", err)
	}
	prefix := profile.CipherPrefix()
	sealed := aead.Seal(nil, nonce, plaintext, nil)
	ciphertext = make([]byte, 0, len(prefix)+len(sealed))
	ciphertext = append(ciphertext, prefix...)
	ciphertext = append(ciphertext, sealed...)
	return ciphertext, nonce, nil
}

// OpenSplitWithKeyring decrypts a version-prefixed or legacy unprefixed split (ciphertext, nonce) pair.
// usedLegacy is true when either a previous key was needed OR the ciphertext profile does not match active.
func OpenSplitWithKeyring(active Profile, primary []byte, previous [][]byte, ciphertext, nonce []byte) (plaintext []byte, usedLegacy bool, detected Profile, err error) {
	if active == "" {
		active = ProfileStandard
	}
	detected, body, _ := DetectCipherPrefix(ciphertext)
	aeadPrimary, err := NewAEAD(detected, primary)
	if err != nil {
		return nil, false, detected, err
	}
	if len(nonce) != aeadPrimary.NonceSize() {
		return nil, false, detected, fmt.Errorf("invalid nonce length %d", len(nonce))
	}
	profileMismatch := detected != active
	pt, primaryErr := aeadPrimary.Open(nil, nonce, body, nil)
	if primaryErr == nil {
		return pt, profileMismatch, detected, nil
	}
	for _, pk := range previous {
		aeadPrev, perr := NewAEAD(detected, pk)
		if perr != nil {
			continue
		}
		if len(nonce) != aeadPrev.NonceSize() {
			continue
		}
		if pt, oerr := aeadPrev.Open(nil, nonce, body, nil); oerr == nil {
			return pt, true, detected, nil
		}
	}
	return nil, false, detected, fmt.Errorf("decrypt secret: %w", primaryErr)
}

// ---------- SM2 Asymmetric Signing & Verification (GB/T 32918.2-2016) ----------

type asn1ECDSASig struct {
	R, S *big.Int
}

// GenerateSM2Key generates a fresh GB/T 32918 SM2 (sm2p256v1) keypair.
func GenerateSM2Key() (*sm2.PrivateKey, error) {
	return sm2.GenerateKey(rand.Reader)
}

// MarshalSM2PrivateKeyPKCS8 encodes an SM2 private key into PKCS#8 DER.
func MarshalSM2PrivateKeyPKCS8(priv *sm2.PrivateKey) ([]byte, error) {
	if priv == nil {
		return nil, errors.New("nil SM2 private key")
	}
	return smx509.MarshalPKCS8PrivateKey(priv)
}

// ParsePrivateKeyPKCS8 parses a PKCS#8 DER private key for RSA, ECDSA (P-256/P-384), or SM2.
func ParsePrivateKeyPKCS8(der []byte) (crypto.Signer, error) {
	if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		signer, ok := key.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("parsed key %T does not implement crypto.Signer", key)
		}
		return signer, nil
	}
	key, err := smx509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, err
	}
	if ec, ok := key.(*ecdsa.PrivateKey); ok && sm2.IsSM2PublicKey(&ec.PublicKey) {
		smPriv := new(sm2.PrivateKey)
		if _, ferr := smPriv.FromECPrivateKey(ec); ferr != nil {
			return nil, ferr
		}
		return smPriv, nil
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("parsed SM key %T does not implement crypto.Signer", key)
	}
	return signer, nil
}

// SM2PublicJWK builds the public JWK representation (`kty: EC, crv: SM2, alg: SM2`) for pub.
func SM2PublicJWK(kid string, pub *ecdsa.PublicKey) map[string]any {
	xBytes := padLeftBytes(pub.X.Bytes(), 32)
	yBytes := padLeftBytes(pub.Y.Bytes(), 32)
	return map[string]any{
		"kty": "EC",
		"crv": CurveSM2,
		"use": "sig",
		"alg": AlgSM2,
		"kid": kid,
		"x":   base64.RawURLEncoding.EncodeToString(xBytes),
		"y":   base64.RawURLEncoding.EncodeToString(yBytes),
	}
}

// ParseSM2PublicKey constructs and validates an SM2 public key on sm2p256v1 from coordinates (x, y).
func ParseSM2PublicKey(x, y *big.Int) (*ecdsa.PublicKey, error) {
	if x == nil || y == nil || !sm2.P256().IsOnCurve(x, y) {
		return nil, errors.New("invalid SM2 public key coordinates")
	}
	return &ecdsa.PublicKey{Curve: sm2.P256(), X: x, Y: y}, nil
}

// IsSM2PublicKey reports whether pub is an SM2 public key on sm2p256v1.
func IsSM2PublicKey(pub crypto.PublicKey) bool {
	return sm2.IsSM2PublicKey(pub)
}

// SignSM2Raw signs msg with GB/T 32918.2 SM2-with-SM3 (default GM/T 0009 UID "1234567812345678")
// and encodes the signature as fixed 64-byte raw R||S (compatible with JWS compact serialization).
func SignSM2Raw(priv *sm2.PrivateKey, msg []byte) ([]byte, error) {
	if priv == nil {
		return nil, errors.New("nil SM2 private key")
	}
	asn1Sig, err := priv.SignWithSM2(rand.Reader, nil, msg)
	if err != nil {
		return nil, fmt.Errorf("SM2 sign: %w", err)
	}
	var parsed asn1ECDSASig
	if _, err := asn1.Unmarshal(asn1Sig, &parsed); err != nil {
		return nil, fmt.Errorf("decode SM2 ASN.1 signature: %w", err)
	}
	return append(padLeftBytes(parsed.R.Bytes(), 32), padLeftBytes(parsed.S.Bytes(), 32)...), nil
}

// VerifySM2Raw verifies a 64-byte raw R||S SM2-with-SM3 signature over msg.
func VerifySM2Raw(pub *ecdsa.PublicKey, msg, rawSig []byte) bool {
	if pub == nil || !sm2.IsSM2PublicKey(pub) || len(rawSig) != 64 {
		return false
	}
	r := new(big.Int).SetBytes(rawSig[:32])
	s := new(big.Int).SetBytes(rawSig[32:])
	asn1Sig, err := asn1.Marshal(asn1ECDSASig{R: r, S: s})
	if err != nil {
		return false
	}
	return sm2.VerifyASN1WithSM2(pub, nil, msg, asn1Sig)
}

func padLeftBytes(b []byte, size int) []byte {
	if len(b) >= size {
		return b
	}
	out := make([]byte, size)
	copy(out[size-len(b):], b)
	return out
}
