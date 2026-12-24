package pkgbundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/emmansun/gmsm/sm2"
	"github.com/emmansun/gmsm/sm3"
	"github.com/emmansun/gmsm/smx509"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

const (
	// SignaturePath is the optional detached signature file embedded inside .ontopkg.tar.gz.
	SignaturePath = "signature.json"

	// EnvVerifyMode controls package signature enforcement on OMS: "optional" (default) or "required".
	EnvVerifyMode = "ONTO_PACKAGE_VERIFY_MODE"
	// EnvTrustedPubkeys supplies trusted Ed25519 or SM2 SPKI public keys (PEM, @file, or base64 DER).
	EnvTrustedPubkeys = "ONTO_PACKAGE_TRUSTED_PUBKEYS"

	// AlgEd25519 signs canonical manifest.json with Ed25519 (SHA-256 manifest digest).
	AlgEd25519 = "ed25519"
	// AlgSM2SM3 signs canonical manifest.json with GB/T 32918 SM2-with-SM3 (SM3 manifest digest).
	AlgSM2SM3 = "sm2-sm3"

	// SignatureStatus values persisted on oms.package_release and oms.package_install.
	SigStatusUnsigned  = "UNSIGNED"
	SigStatusVerified  = "VERIFIED"
	SigStatusUntrusted = "UNTRUSTED"
	SigStatusInvalid   = "INVALID"
)

// VerifyMode determines whether OMS allows unsigned/untrusted packages or fails closed.
type VerifyMode string

const (
	VerifyModeOptional VerifyMode = "optional"
	VerifyModeRequired VerifyMode = "required"
)

// PackageSignature is stored at signature.json inside a signed .ontopkg.tar.gz archive.
type PackageSignature struct {
	Algorithm      string    `json:"algorithm"`      // "ed25519" | "sm2-sm3"
	KeyID          string    `json:"keyId"`          // deterministic 16-hex-char fingerprint of DER SPKI
	PublicKeyPEM   string    `json:"publicKeyPem"`   // SPKI PUBLIC KEY PEM
	ManifestDigest string    `json:"manifestDigest"` // "sha256:<hex>" or "sm3:<hex>"
	Signature      string    `json:"signature"`      // base64-encoded signature over CanonicalManifestBytes
	SignedAt       time.Time `json:"signedAt"`
	SignedBy       string    `json:"signedBy,omitempty"`
}

// TrustedPublicKey holds one parsed Ed25519 or SM2 public key configured via ONTO_PACKAGE_TRUSTED_PUBKEYS.
type TrustedPublicKey struct {
	Algorithm string
	KeyID     string
	DER       []byte
	Key       crypto.PublicKey
}

// VerifyPolicy configures OMS package signature verification and trusted key pinning.
type VerifyPolicy struct {
	Mode        VerifyMode
	TrustedKeys []TrustedPublicKey
}

// SignatureVerification summarizes the cryptographic and trust evaluation of a package archive.
type SignatureVerification struct {
	Status     string     `json:"status"` // UNSIGNED | VERIFIED | UNTRUSTED | INVALID
	Algorithm  string     `json:"algorithm,omitempty"`
	KeyID      string     `json:"keyId,omitempty"`
	SignedBy   string     `json:"signedBy,omitempty"`
	SignedAt   *time.Time `json:"signedAt,omitempty"`
	Trusted    bool       `json:"trusted"`
	VerifyMode VerifyMode `json:"verifyMode"`
	Allowed    bool       `json:"allowed"`
	Reason     string     `json:"reason,omitempty"`
}

// SignatureError signals that a package failed signature or trust verification (HTTP 403 PACKAGE_SIGNATURE_INVALID).
type SignatureError struct {
	Status  string
	Message string
}

func (e *SignatureError) Error() string {
	return e.Message
}

// SignOptions configures SignArchive.
type SignOptions struct {
	SignedBy string
	SignedAt time.Time
}

// DefaultSigningAlgorithm returns the default package signing algorithm matching ONTO_CRYPTO_PROFILE.
func DefaultSigningAlgorithm() string {
	if ontocrypto.CurrentProfile() == ontocrypto.ProfileGM {
		return AlgSM2SM3
	}
	return AlgEd25519
}

// ParseVerifyMode validates ONTO_PACKAGE_VERIFY_MODE. Empty defaults to "optional"; any unrecognized value fails closed.
func ParseVerifyMode(raw string) (VerifyMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(VerifyModeOptional):
		return VerifyModeOptional, nil
	case string(VerifyModeRequired):
		return VerifyModeRequired, nil
	default:
		return "", fmt.Errorf("invalid %s=%q (supported values: optional, required)", EnvVerifyMode, raw)
	}
}

// VerifyPolicyFromEnv parses ONTO_PACKAGE_VERIFY_MODE and ONTO_PACKAGE_TRUSTED_PUBKEYS from the environment.
func VerifyPolicyFromEnv() (VerifyPolicy, error) {
	mode, err := ParseVerifyMode(os.Getenv(EnvVerifyMode))
	if err != nil {
		return VerifyPolicy{}, err
	}
	keys, err := ParseTrustedPublicKeys(os.Getenv(EnvTrustedPubkeys))
	if err != nil {
		return VerifyPolicy{}, fmt.Errorf("parse %s: %w", EnvTrustedPubkeys, err)
	}
	return VerifyPolicy{Mode: mode, TrustedKeys: keys}, nil
}

// GenerateSigningKeyPair generates an Ed25519 or SM2-SM3 signing keypair encoded as PKCS#8 PRIVATE KEY
// and PKIX PUBLIC KEY PEM blocks along with the deterministic 16-hex-char keyId fingerprint.
func GenerateSigningKeyPair(alg string) (privPEM, pubPEM []byte, keyID, resolvedAlg string, err error) {
	a := strings.ToLower(strings.TrimSpace(alg))
	if a == "" {
		a = DefaultSigningAlgorithm()
	}
	switch a {
	case AlgEd25519:
		pub, priv, gerr := ed25519.GenerateKey(rand.Reader)
		if gerr != nil {
			return nil, nil, "", "", gerr
		}
		privDER, perr := x509.MarshalPKCS8PrivateKey(priv)
		if perr != nil {
			return nil, nil, "", "", perr
		}
		pubDER, kerr := x509.MarshalPKIXPublicKey(pub)
		if kerr != nil {
			return nil, nil, "", "", kerr
		}
		privPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
		pubPEM = pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
		return privPEM, pubPEM, keyFingerprint(AlgEd25519, pubDER), AlgEd25519, nil

	case AlgSM2SM3, "sm2":
		priv, gerr := ontocrypto.GenerateSM2Key()
		if gerr != nil {
			return nil, nil, "", "", gerr
		}
		privDER, perr := ontocrypto.MarshalSM2PrivateKeyPKCS8(priv)
		if perr != nil {
			return nil, nil, "", "", perr
		}
		pubDER, kerr := smx509.MarshalPKIXPublicKey(&priv.PublicKey)
		if kerr != nil {
			return nil, nil, "", "", kerr
		}
		privPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
		pubPEM = pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
		return privPEM, pubPEM, keyFingerprint(AlgSM2SM3, pubDER), AlgSM2SM3, nil

	default:
		return nil, nil, "", "", fmt.Errorf("unsupported package signing algorithm %q (supported: %s, %s)", alg, AlgEd25519, AlgSM2SM3)
	}
}

func keyFingerprint(alg string, spkiDER []byte) string {
	if alg == AlgSM2SM3 {
		sum := sm3.Sum(spkiDER)
		return hex.EncodeToString(sum[:8])
	}
	sum := sha256.Sum256(spkiDER)
	return hex.EncodeToString(sum[:8])
}

func manifestDigest(alg string, canonical []byte) string {
	if alg == AlgSM2SM3 {
		sum := sm3.Sum(canonical)
		return "sm3:" + hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CanonicalManifestBytes serializes m into deterministic compact JSON for cryptographic signing & verification.
func CanonicalManifestBytes(m PackageManifest) ([]byte, error) {
	norm := m
	norm.CreatedAt = m.CreatedAt.UTC().Truncate(time.Second)
	if len(m.Files) > 0 {
		norm.Files = append([]FileChecksum(nil), m.Files...)
		sort.Slice(norm.Files, func(i, j int) bool { return norm.Files[i].Path < norm.Files[j].Path })
	}
	return json.Marshal(norm)
}

// ParsePrivateKeyPEM parses an Ed25519 or SM2 PKCS#8 private key PEM and returns the signer, SPKI PEM, algorithm, and keyId.
func ParsePrivateKeyPEM(privPEM []byte) (signer crypto.Signer, pubPEM []byte, alg, keyID string, err error) {
	blk, _ := pem.Decode(bytes.TrimSpace(privPEM))
	if blk == nil {
		return nil, nil, "", "", errors.New("invalid private key PEM")
	}
	rawKey, perr := ontocrypto.ParsePrivateKeyPKCS8(blk.Bytes)
	if perr != nil {
		return nil, nil, "", "", fmt.Errorf("parse PKCS#8 private key: %w", perr)
	}
	switch k := rawKey.(type) {
	case ed25519.PrivateKey:
		pub := k.Public().(ed25519.PublicKey)
		pubDER, merr := x509.MarshalPKIXPublicKey(pub)
		if merr != nil {
			return nil, nil, "", "", merr
		}
		return k, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), AlgEd25519, keyFingerprint(AlgEd25519, pubDER), nil
	case *sm2.PrivateKey:
		pubDER, merr := smx509.MarshalPKIXPublicKey(&k.PublicKey)
		if merr != nil {
			return nil, nil, "", "", merr
		}
		return k, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), AlgSM2SM3, keyFingerprint(AlgSM2SM3, pubDER), nil
	default:
		return nil, nil, "", "", fmt.Errorf("unsupported private key type %T (expected ed25519 or sm2)", rawKey)
	}
}

// ParsePublicKeyDER parses a PKIX SPKI DER public key for Ed25519 or SM2.
func ParsePublicKeyDER(der []byte) (TrustedPublicKey, error) {
	if pub, err := x509.ParsePKIXPublicKey(der); err == nil {
		if edPub, ok := pub.(ed25519.PublicKey); ok {
			canonDER, merr := x509.MarshalPKIXPublicKey(edPub)
			if merr != nil {
				return TrustedPublicKey{}, merr
			}
			return TrustedPublicKey{
				Algorithm: AlgEd25519,
				KeyID:     keyFingerprint(AlgEd25519, canonDER),
				DER:       canonDER,
				Key:       edPub,
			}, nil
		}
	}
	if pub, err := smx509.ParsePKIXPublicKey(der); err == nil {
		if ecPub, ok := pub.(*ecdsa.PublicKey); ok && ontocrypto.IsSM2PublicKey(ecPub) {
			canonDER, merr := smx509.MarshalPKIXPublicKey(ecPub)
			if merr != nil {
				return TrustedPublicKey{}, merr
			}
			return TrustedPublicKey{
				Algorithm: AlgSM2SM3,
				KeyID:     keyFingerprint(AlgSM2SM3, canonDER),
				DER:       canonDER,
				Key:       ecPub,
			}, nil
		}
	}
	return TrustedPublicKey{}, errors.New("unsupported or invalid SPKI public key (expected Ed25519 or SM2)")
}

// ParsePublicKeyPEM parses one PEM-encoded Ed25519 or SM2 SPKI public key.
func ParsePublicKeyPEM(pubPEM []byte) (TrustedPublicKey, error) {
	blk, _ := pem.Decode(bytes.TrimSpace(pubPEM))
	if blk == nil {
		return TrustedPublicKey{}, errors.New("invalid public key PEM")
	}
	return ParsePublicKeyDER(blk.Bytes)
}

// ParseTrustedPublicKeys parses ONTO_PACKAGE_TRUSTED_PUBKEYS.
// Accepts inline PEM blocks, @/path/to/pub.pem file references, or comma/semicolon-separated base64 SPKI DER entries
// (with optional "<label>=" or "<label>:" prefix).
func ParseTrustedPublicKeys(raw string) ([]TrustedPublicKey, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	// Support literal "\n" escapes when passed in single-line env files.
	if strings.Contains(raw, "-----BEGIN ") && strings.Contains(raw, `\n`) {
		raw = strings.ReplaceAll(raw, `\n`, "\n")
	}
	var out []TrustedPublicKey
	// First extract any inline PEM blocks directly.
	if strings.Contains(raw, "-----BEGIN ") {
		rest := []byte(raw)
		for len(bytes.TrimSpace(rest)) > 0 {
			blk, rem := pem.Decode(rest)
			if blk == nil {
				break
			}
			tk, err := ParsePublicKeyDER(blk.Bytes)
			if err != nil {
				return nil, err
			}
			out = append(out, tk)
			rest = rem
		}
		if len(out) > 0 {
			return out, nil
		}
	}

	// Otherwise split on commas, semicolons, or newlines.
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	for _, p := range parts {
		item := strings.TrimSpace(p)
		if item == "" {
			continue
		}
		if strings.HasPrefix(item, "@") {
			path := strings.TrimSpace(strings.TrimPrefix(item, "@"))
			b, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read trusted pubkey file %q: %w", path, err)
			}
			parsed, err := ParseTrustedPublicKeys(string(b))
			if err != nil {
				return nil, fmt.Errorf("parse trusted pubkey file %q: %w", path, err)
			}
			out = append(out, parsed...)
			continue
		}
		// Strip optional "<keyId>=" or "<keyId>:" label prefix.
		if idx := strings.IndexAny(item, "=:"); idx > 0 && !strings.Contains(item[:idx], "/") && !strings.Contains(item[:idx], "+") {
			item = strings.TrimSpace(item[idx+1:])
		}
		der, err := base64.StdEncoding.DecodeString(item)
		if err != nil {
			der, err = base64.RawStdEncoding.DecodeString(item)
		}
		if err != nil {
			return nil, fmt.Errorf("decode trusted public key base64: %w", err)
		}
		tk, err := ParsePublicKeyDER(der)
		if err != nil {
			return nil, err
		}
		out = append(out, tk)
	}
	return out, nil
}

// SignArchive verifies archiveBytes, computes a canonical manifest signature using privKeyPEM (Ed25519 or SM2-SM3),
// and repacks a deterministic .ontopkg.tar.gz containing manifest.json, signature.json, and files/*.
func SignArchive(archiveBytes, privKeyPEM []byte, opts SignOptions) ([]byte, *PackageSignature, error) {
	parsed, err := ReadAndVerifyArchive(archiveBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("verify archive before signing: %w", err)
	}
	signer, pubPEM, alg, keyID, err := ParsePrivateKeyPEM(privKeyPEM)
	if err != nil {
		return nil, nil, err
	}
	canonical, err := CanonicalManifestBytes(parsed.Manifest)
	if err != nil {
		return nil, nil, err
	}
	var rawSig []byte
	switch k := signer.(type) {
	case ed25519.PrivateKey:
		rawSig = ed25519.Sign(k, canonical)
	case *sm2.PrivateKey:
		rawSig, err = ontocrypto.SignSM2Raw(k, canonical)
		if err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, fmt.Errorf("unsupported signer %T", signer)
	}
	signedAt := opts.SignedAt
	if signedAt.IsZero() {
		signedAt = time.Now().UTC().Truncate(time.Second)
	} else {
		signedAt = signedAt.UTC().Truncate(time.Second)
	}
	sig := PackageSignature{
		Algorithm:      alg,
		KeyID:          keyID,
		PublicKeyPEM:   string(pubPEM),
		ManifestDigest: manifestDigest(alg, canonical),
		Signature:      base64.StdEncoding.EncodeToString(rawSig),
		SignedAt:       signedAt,
		SignedBy:       strings.TrimSpace(opts.SignedBy),
	}

	manifestBytes, err := json.MarshalIndent(parsed.Manifest, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	sigBytes, err := json.MarshalIndent(sig, "", "  ")
	if err != nil {
		return nil, nil, err
	}

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	now := parsed.Manifest.CreatedAt.UTC()
	writeEntry := func(entryPath string, data []byte) error {
		hdr := &tar.Header{
			Name:    entryPath,
			Mode:    0o644,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := writeEntry(ManifestPath, manifestBytes); err != nil {
		return nil, nil, err
	}
	if err := writeEntry(SignaturePath, sigBytes); err != nil {
		return nil, nil, err
	}
	files := append([]FileEntry(nil), parsed.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for _, f := range files {
		if err := writeEntry(FilesPrefix+f.Path, []byte(f.Content)); err != nil {
			return nil, nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), &sig, nil
}

// VerifyPackageSignature validates a parsed package's signature against policy.
// Tampered or malformed signatures always fail closed (even in optional mode).
// Unsigned or untrusted packages fail closed under VerifyModeRequired.
func VerifyPackageSignature(parsed *ParsedPackage, policy VerifyPolicy) (SignatureVerification, error) {
	mode := policy.Mode
	if mode == "" {
		mode = VerifyModeOptional
	}
	if parsed == nil {
		return SignatureVerification{Status: SigStatusInvalid, VerifyMode: mode, Allowed: false, Reason: "nil package"},
			&SignatureError{Status: SigStatusInvalid, Message: "nil package"}
	}
	if parsed.Signature == nil {
		res := SignatureVerification{
			Status:     SigStatusUnsigned,
			VerifyMode: mode,
			Trusted:    false,
			Allowed:    mode == VerifyModeOptional,
		}
		if mode == VerifyModeRequired {
			res.Reason = "package is unsigned and ONTO_PACKAGE_VERIFY_MODE=required"
			return res, &SignatureError{Status: SigStatusUnsigned, Message: res.Reason}
		}
		return res, nil
	}

	sig := parsed.Signature
	alg := strings.ToLower(strings.TrimSpace(sig.Algorithm))
	signedAt := sig.SignedAt
	baseRes := SignatureVerification{
		Algorithm:  alg,
		KeyID:      sig.KeyID,
		SignedBy:   sig.SignedBy,
		SignedAt:   &signedAt,
		VerifyMode: mode,
	}

	failInvalid := func(reason string) (SignatureVerification, error) {
		r := baseRes
		r.Status = SigStatusInvalid
		r.Trusted = false
		r.Allowed = false
		r.Reason = reason
		return r, &SignatureError{Status: SigStatusInvalid, Message: reason}
	}

	if alg != AlgEd25519 && alg != AlgSM2SM3 {
		return failInvalid(fmt.Sprintf("unsupported signature algorithm %q", sig.Algorithm))
	}
	if strings.TrimSpace(sig.PublicKeyPEM) == "" || strings.TrimSpace(sig.Signature) == "" {
		return failInvalid("signature.json missing publicKeyPem or signature")
	}
	embeddedPub, err := ParsePublicKeyPEM([]byte(sig.PublicKeyPEM))
	if err != nil {
		return failInvalid(fmt.Sprintf("invalid publicKeyPem: %v", err))
	}
	if embeddedPub.Algorithm != alg {
		return failInvalid(fmt.Sprintf("signature algorithm %q does not match public key algorithm %q", alg, embeddedPub.Algorithm))
	}
	if sig.KeyID != "" && !strings.EqualFold(sig.KeyID, embeddedPub.KeyID) {
		return failInvalid(fmt.Sprintf("signature keyId %q does not match public key fingerprint %q", sig.KeyID, embeddedPub.KeyID))
	}
	baseRes.KeyID = embeddedPub.KeyID

	canonical, err := CanonicalManifestBytes(parsed.Manifest)
	if err != nil {
		return failInvalid(fmt.Sprintf("canonicalize manifest: %v", err))
	}
	wantDigest := manifestDigest(alg, canonical)
	if !strings.EqualFold(sig.ManifestDigest, wantDigest) {
		return failInvalid(fmt.Sprintf("manifest digest mismatch: signature=%s computed=%s", sig.ManifestDigest, wantDigest))
	}
	rawSig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig.Signature))
	if err != nil {
		return failInvalid(fmt.Sprintf("invalid base64 signature: %v", err))
	}

	var cryptoOK bool
	switch alg {
	case AlgEd25519:
		edPub, ok := embeddedPub.Key.(ed25519.PublicKey)
		cryptoOK = ok && len(rawSig) == ed25519.SignatureSize && ed25519.Verify(edPub, canonical, rawSig)
	case AlgSM2SM3:
		ecPub, ok := embeddedPub.Key.(*ecdsa.PublicKey)
		cryptoOK = ok && ontocrypto.VerifySM2Raw(ecPub, canonical, rawSig)
	}
	if !cryptoOK {
		return failInvalid("cryptographic signature verification failed")
	}

	// Check whether signer's public key is pinned in policy.TrustedKeys.
	trusted := false
	for _, tk := range policy.TrustedKeys {
		if tk.Algorithm == embeddedPub.Algorithm && subtle.ConstantTimeCompare(tk.DER, embeddedPub.DER) == 1 {
			trusted = true
			break
		}
	}
	if trusted {
		r := baseRes
		r.Status = SigStatusVerified
		r.Trusted = true
		r.Allowed = true
		return r, nil
	}

	r := baseRes
	r.Status = SigStatusUntrusted
	r.Trusted = false
	if mode == VerifyModeRequired {
		r.Allowed = false
		if len(policy.TrustedKeys) == 0 {
			r.Reason = "signature is valid but ONTO_PACKAGE_TRUSTED_PUBKEYS has no trusted public keys configured"
		} else {
			r.Reason = fmt.Sprintf("signer key %s (%s) is not in ONTO_PACKAGE_TRUSTED_PUBKEYS", embeddedPub.KeyID, alg)
		}
		return r, &SignatureError{Status: SigStatusUntrusted, Message: r.Reason}
	}
	r.Allowed = true
	r.Reason = fmt.Sprintf("signer key %s (%s) is cryptographically valid but not pinned in ONTO_PACKAGE_TRUSTED_PUBKEYS", embeddedPub.KeyID, alg)
	return r, nil
}
