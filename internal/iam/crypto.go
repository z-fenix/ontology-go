package iam

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/emmansun/gmsm/sm2"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/argon2"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/platform/metrics"
)

// EnvMasterKeyPrevious holds comma-separated retired 32-byte IAM KEKs kept for zero-downtime rotation reads.
const EnvMasterKeyPrevious = "ONTO_IAM_MASTER_KEY_PREVIOUS"

// SecretBox encrypts with the current primary key using the active cryptographic profile
// (AES-256-GCM with "v1:" prefix in standard mode, SM4-GCM with "gm1:" prefix in gm mode)
// or per-record envelope DEKs wrapped by an external KMS/HSM ("kms1:<b64url(wrappedDEK)>:<v1|gm1>:..."),
// and transparently decrypts "kms1:", "v1:", "gm1:", and pre-versioned legacy ciphertexts across
// primary, KMS, and retired previous keys.
type SecretBox struct {
	profile     ontocrypto.Profile
	primary     []byte
	previous    [][]byte
	kms         ontocrypto.KeyWrapper
	fallbackKMS ontocrypto.KeyWrapper
}

// NewSecretBox constructs a SecretBox from a single 32-byte primary key using the active ONTO_CRYPTO_PROFILE.
func NewSecretBox(key []byte) (*SecretBox, error) {
	return NewSecretBoxWithProfile(ontocrypto.CurrentProfile(), key, nil)
}

// NewSecretBoxWithPrevious constructs a SecretBox with a primary key for writes/reads and optional retired keys for fallback reads.
func NewSecretBoxWithPrevious(key []byte, previous [][]byte) (*SecretBox, error) {
	return NewSecretBoxWithProfile(ontocrypto.CurrentProfile(), key, previous)
}

// NewSecretBoxWithProfile constructs a SecretBox pinned to an explicit cryptographic profile (standard or gm).
func NewSecretBoxWithProfile(profile ontocrypto.Profile, key []byte, previous [][]byte) (*SecretBox, error) {
	if profile == "" {
		profile = ontocrypto.ProfileStandard
	}
	if _, err := ontocrypto.NewAEAD(profile, key); err != nil {
		return nil, err
	}
	primaryCopy := make([]byte, len(key))
	copy(primaryCopy, key)
	prev := make([][]byte, 0, len(previous))
	for i, pk := range previous {
		if _, err := ontocrypto.NewAEAD(profile, pk); err != nil {
			return nil, fmt.Errorf("previous master key #%d: %w", i+1, err)
		}
		cp := make([]byte, len(pk))
		copy(cp, pk)
		prev = append(prev, cp)
	}
	return &SecretBox{profile: profile, primary: primaryCopy, previous: prev}, nil
}

// Profile returns the active cryptographic profile configured for this SecretBox.
func (b *SecretBox) Profile() ontocrypto.Profile {
	if b == nil || b.profile == "" {
		return ontocrypto.ProfileStandard
	}
	return b.profile
}

// SetKMS attaches an active external KMS/HSM KeyWrapper so new Encrypt calls emit kms1: envelopes.
func (b *SecretBox) SetKMS(w ontocrypto.KeyWrapper) {
	if b != nil {
		b.kms = w
	}
}

// SetFallbackKMS attaches an unwrap-only external KMS/HSM wrapper used when rotating kms1: back to local v1:/gm1:.
func (b *SecretBox) SetFallbackKMS(w ontocrypto.KeyWrapper) {
	if b != nil {
		b.fallbackKMS = w
	}
}

// KMS returns the active external KMS KeyWrapper, or nil in local master-key mode.
func (b *SecretBox) KMS() ontocrypto.KeyWrapper {
	if b == nil {
		return nil
	}
	return b.kms
}

// ParsePreviousKeys decodes a comma-separated list of 32-byte keys (64-char hex or base64).
func ParsePreviousKeys(raw string) ([][]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var keys [][]byte
	for idx, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, err := parseKeyMaterial(part)
		if err != nil {
			return nil, fmt.Errorf("%s entry #%d: %w", EnvMasterKeyPrevious, idx+1, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// LoadOrInitMasterKey parses rawKey (64 hex chars or 32-byte base64).
// When rawKey is empty, it fails closed unless allowDevAuto is true, in which case
// it loads or creates a 0600 key file at devKeyPath.
func LoadOrInitMasterKey(rawKey string, allowDevAuto bool, devKeyPath string) ([]byte, error) {
	rawKey = strings.TrimSpace(rawKey)
	if rawKey != "" {
		return parseKeyMaterial(rawKey)
	}
	if !allowDevAuto {
		return nil, errors.New("ONTO_IAM_MASTER_KEY is required (32-byte hex or base64); set ONTO_IAM_DEV_AUTO_KEY=true only for local development")
	}
	if devKeyPath == "" {
		home, _ := os.UserHomeDir()
		devKeyPath = filepath.Join(home, ".ontology", "iam-dev-master.key")
	}
	if b, err := os.ReadFile(devKeyPath); err == nil {
		return parseKeyMaterial(strings.TrimSpace(string(b)))
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(devKeyPath), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(devKeyPath, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

func parseKeyMaterial(s string) ([]byte, error) {
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("ONTO_IAM_MASTER_KEY must decode to 32 bytes (64 hex chars or base64)")
}

// Encrypt encrypts plaintext into a kms1: envelope when an external KMS/HSM wrapper is active,
// or into <prefix>||nonce||ciphertext using the active profile ("v1:" AES-256-GCM or "gm1:" SM4-GCM).
func (b *SecretBox) Encrypt(plaintext []byte) ([]byte, error) {
	if b != nil && b.kms != nil {
		return ontocrypto.SealEnvelopeBlob(context.Background(), b.kms, b.Profile(), plaintext)
	}
	return ontocrypto.SealBlob(b.Profile(), b.primary, plaintext)
}

// Decrypt authenticates and decrypts kms1: envelopes, versioned ("v1:" / "gm1:"), or pre-versioned legacy ciphertexts,
// falling back to configured previous keys during zero-downtime key, KMS, or crypto-profile rotation.
func (b *SecretBox) Decrypt(ciphertext []byte) ([]byte, error) {
	if ontocrypto.IsEnvelopeBlob(ciphertext) {
		wrapper := b.kms
		usedFallback := false
		if wrapper == nil {
			wrapper = b.fallbackKMS
			usedFallback = true
		}
		pt, profileMismatch, _, err := ontocrypto.OpenEnvelopeBlob(context.Background(), wrapper, b.Profile(), ciphertext)
		if err != nil {
			return nil, err
		}
		if usedFallback || profileMismatch {
			metrics.CountCryptoLegacyDecrypt("iam")
		}
		return pt, nil
	}
	pt, usedLegacy, _, err := ontocrypto.OpenBlobWithKeyring(b.Profile(), b.primary, b.previous, ciphertext)
	if err != nil {
		return nil, err
	}
	if usedLegacy || (b != nil && b.kms != nil) {
		metrics.CountCryptoLegacyDecrypt("iam")
	}
	return pt, nil
}

// NeedsReencrypt checks whether ciphertext requires rotation under the active KMS mode, primary key, or crypto profile:
//   - active KMS != nil: any non-kms1: ciphertext or inner profile mismatch needs re-encryption;
//   - active KMS == nil: any kms1: ciphertext (unwrapped via fallbackKMS), retired previous key, or profile mismatch needs re-encryption.
func (b *SecretBox) NeedsReencrypt(ciphertext []byte) (needs bool, plaintext []byte, err error) {
	if ontocrypto.IsEnvelopeBlob(ciphertext) {
		if b != nil && b.kms != nil {
			pt, profileMismatch, _, derr := ontocrypto.OpenEnvelopeBlob(context.Background(), b.kms, b.Profile(), ciphertext)
			if derr != nil {
				return false, nil, derr
			}
			return profileMismatch, pt, nil
		}
		var fb ontocrypto.KeyWrapper
		if b != nil {
			fb = b.fallbackKMS
		}
		pt, _, _, derr := ontocrypto.OpenEnvelopeBlob(context.Background(), fb, b.Profile(), ciphertext)
		if derr != nil {
			return false, nil, derr
		}
		return true, pt, nil
	}
	pt, usedLegacy, _, derr := ontocrypto.OpenBlobWithKeyring(b.Profile(), b.primary, b.previous, ciphertext)
	if derr != nil {
		return false, nil, derr
	}
	if b != nil && b.kms != nil {
		return true, pt, nil
	}
	return usedLegacy, pt, nil
}

// Argon2id parameters (OWASP recommended baseline for interactive logins).
const (
	argonMemory  uint32 = 64 * 1024 // 64 MiB
	argonTime    uint32 = 3
	argonThreads uint8  = 2
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16
)

// HashPassword hashes password with Argon2id in standard PHC string format.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", errors.New("password cannot be empty")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

// VerifyPassword verifies password against a PHC-formatted Argon2id hash in constant time.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var mem, iter uint32
	var par uint8
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return false
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return false
		}
		switch k {
		case "m":
			mem = uint32(n)
		case "t":
			iter = uint32(n)
		case "p":
			par = uint8(n)
		}
	}
	if mem == 0 || iter == 0 || par == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, iter, mem, par, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// ValidatePasswordPolicy checks password against organization rules.
func ValidatePasswordPolicy(password string, pol PasswordPolicy) error {
	minLen := pol.MinLength
	if minLen <= 0 {
		minLen = 8
	}
	if len(password) < minLen {
		return fmt.Errorf("password must be at least %d characters", minLen)
	}
	if pol.RequireNumber {
		hasDigit := false
		for _, r := range password {
			if r >= '0' && r <= '9' {
				hasDigit = true
				break
			}
		}
		if !hasDigit {
			return errors.New("password must contain at least one digit")
		}
	}
	return nil
}

// SHA256Hex returns the lowercase hex SHA-256 digest of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// RandomToken returns a URL-safe base64 random token of nBytes entropy.
func RandomToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// RandomUserCode returns an easy-to-type RFC 8628 device user code like "ABCD-EFGH".
func RandomUserCode() string {
	const alphabet = "BCDFGHJKLMNPQRSTVWXZ23456789"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	out := make([]byte, 9)
	for i := 0; i < 4; i++ {
		out[i] = alphabet[int(b[i])%len(alphabet)]
	}
	out[4] = '-'
	for i := 0; i < 4; i++ {
		out[5+i] = alphabet[int(b[4+i])%len(alphabet)]
	}
	return string(out)
}

// GeneratePAT creates a prefixed Personal Access Token (`onto_pat_<prefix>_<secret>`).
func GeneratePAT() (rawToken, prefix, hash string) {
	prefix = strings.ToLower(hex.EncodeToString(randBytes(4)))
	secret := RandomToken(24)
	rawToken = fmt.Sprintf("onto_pat_%s_%s", prefix, secret)
	hash = SHA256Hex(rawToken)
	return rawToken, prefix, hash
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// VerifyPKCE validates an OAuth2 PKCE code_verifier against code_challenge.
func VerifyPKCE(verifier, challenge, method string) bool {
	if verifier == "" || challenge == "" {
		return false
	}
	switch strings.ToUpper(method) {
	case "S256":
		sum := sha256.Sum256([]byte(verifier))
		got := base64.RawURLEncoding.EncodeToString(sum[:])
		return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
	case "", "PLAIN":
		return subtle.ConstantTimeCompare([]byte(verifier), []byte(challenge)) == 1
	default:
		return false
	}
}

// GenerateSigningKey generates a new RS256, ES256, or SM2 keypair, builds its public JWK,
// and encrypts the PKCS8 private key PEM with box.
func GenerateSigningKey(alg string, box *SecretBox) (*SigningKey, error) {
	if alg == "" {
		alg = box.Profile().DefaultSigningAlg()
	}
	kid := "key-" + strings.ToLower(hex.EncodeToString(randBytes(6)))
	var (
		privDER []byte
		jwk     map[string]any
		err     error
	)
	switch alg {
	case "RS256":
		priv, gerr := rsa.GenerateKey(rand.Reader, 2048)
		if gerr != nil {
			return nil, gerr
		}
		privDER, err = x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		eBytes := big.NewInt(int64(priv.PublicKey.E)).Bytes()
		jwk = map[string]any{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": kid,
			"n":   base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(eBytes),
		}
	case "ES256":
		priv, gerr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if gerr != nil {
			return nil, gerr
		}
		privDER, err = x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		xBytes := padLeft(priv.PublicKey.X.Bytes(), 32)
		yBytes := padLeft(priv.PublicKey.Y.Bytes(), 32)
		jwk = map[string]any{
			"kty": "EC",
			"crv": "P-256",
			"use": "sig",
			"alg": "ES256",
			"kid": kid,
			"x":   base64.RawURLEncoding.EncodeToString(xBytes),
			"y":   base64.RawURLEncoding.EncodeToString(yBytes),
		}
	case ontocrypto.AlgSM2:
		priv, gerr := ontocrypto.GenerateSM2Key()
		if gerr != nil {
			return nil, gerr
		}
		privDER, err = ontocrypto.MarshalSM2PrivateKeyPKCS8(priv)
		if err != nil {
			return nil, err
		}
		jwk = ontocrypto.SM2PublicJWK(kid, &priv.PublicKey)
	default:
		return nil, fmt.Errorf("unsupported signing algorithm %q (want RS256, ES256, or SM2)", alg)
	}
	pemBlock := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
	encPEM, err := box.Encrypt(pemBlock)
	if err != nil {
		return nil, err
	}
	pubRaw, err := json.Marshal(jwk)
	if err != nil {
		return nil, err
	}
	return &SigningKey{
		KID:           kid,
		Alg:           alg,
		Status:        KeyStatusActive,
		PublicJWK:     pubRaw,
		PrivatePEMEnc: encPEM,
		CreatedAt:     time.Now().UTC(),
	}, nil
}

// ParsePrivateKey decrypts and parses a SigningKey's private key (RSA, ECDSA, or SM2).
func ParsePrivateKey(sk *SigningKey, box *SecretBox) (crypto.Signer, error) {
	pemBytes, err := box.Decrypt(sk.PrivatePEMEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt signing key %s: %w", sk.KID, err)
	}
	blk, _ := pem.Decode(pemBytes)
	if blk == nil {
		return nil, fmt.Errorf("invalid PEM for signing key %s", sk.KID)
	}
	signer, err := ontocrypto.ParsePrivateKeyPKCS8(blk.Bytes)
	if err != nil {
		return nil, err
	}
	return signer, nil
}

// SignJWT creates a compact JWS signed with RS256, ES256, or SM2 (GB/T 32918 SM2-with-SM3).
func SignJWT(sk *SigningKey, signer crypto.Signer, claims map[string]any) (string, error) {
	header := map[string]string{
		"alg": sk.Alg,
		"typ": "JWT",
		"kid": sk.KID,
	}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	var sig []byte
	switch sk.Alg {
	case "RS256":
		rk, ok := signer.(*rsa.PrivateKey)
		if !ok {
			return "", errors.New("RS256 requires RSA private key")
		}
		sum := sha256.Sum256([]byte(signingInput))
		sig, err = rsa.SignPKCS1v15(rand.Reader, rk, crypto.SHA256, sum[:])
		if err != nil {
			return "", err
		}
	case "ES256":
		ek, ok := signer.(*ecdsa.PrivateKey)
		if !ok {
			return "", errors.New("ES256 requires ECDSA private key")
		}
		sum := sha256.Sum256([]byte(signingInput))
		r, s, serr := ecdsa.Sign(rand.Reader, ek, sum[:])
		if serr != nil {
			return "", serr
		}
		sig = append(padLeft(r.Bytes(), 32), padLeft(s.Bytes(), 32)...)
	case ontocrypto.AlgSM2:
		smPriv, ok := signer.(*sm2.PrivateKey)
		if !ok {
			return "", errors.New("SM2 requires SM2 private key")
		}
		sig, err = ontocrypto.SignSM2Raw(smPriv, []byte(signingInput))
		if err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported alg %q", sk.Alg)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func padLeft(b []byte, size int) []byte {
	if len(b) >= size {
		return b
	}
	out := make([]byte, size)
	copy(out[size-len(b):], b)
	return out
}

// GenerateTOTP creates a standard RFC 6238 TOTP secret and otpauth:// URI.
func GenerateTOTP(issuer, account string) (secret, otpauthURL string, err error) {
	if issuer == "" {
		issuer = "Ontology-IAM"
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: account,
		Period:      30,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", "", err
	}
	return key.Secret(), key.URL(), nil
}

// ValidateTOTP verifies a 6-digit TOTP code with ±1 window skew.
func ValidateTOTP(code, secret string) bool {
	code = strings.TrimSpace(code)
	if len(code) != 6 || secret == "" {
		return false
	}
	ok, err := totp.ValidateCustom(code, secret, time.Now().UTC(), totp.ValidateOpts{
		Period:    30,
		Skew:      1,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
	return err == nil && ok
}

// GenerateRecoveryCodes generates count one-time recovery codes and their SHA-256 hashes.
func GenerateRecoveryCodes(count int) (plain []string, hashes []string) {
	plain = make([]string, 0, count)
	hashes = make([]string, 0, count)
	for i := 0; i < count; i++ {
		code := RandomUserCode()
		plain = append(plain, code)
		hashes = append(hashes, SHA256Hex(strings.ToUpper(code)))
	}
	return plain, hashes
}
