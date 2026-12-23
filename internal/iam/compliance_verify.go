package iam

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"time"

	"github.com/emmansun/gmsm/sm2"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
)

// ComplianceBundleSignature is written as signature.sm2 (SM2) or signature.sig (RS256/ES256)
// inside exported compliance ZIP archives for offline cryptographic verification.
type ComplianceBundleSignature struct {
	Algorithm      string          `json:"algorithm"`      // SM2 | RS256 | ES256
	HashAlg        string          `json:"hashAlg"`        // SM3 | SHA256
	KID            string          `json:"kid"`            // signing key ID
	SignedAt       string          `json:"signedAt"`       // RFC3339 UTC timestamp
	ManifestDigest string          `json:"manifestDigest"` // HashHex(hashAlg, manifest.json)
	Signature      string          `json:"signature"`      // base64url raw signature over manifest.json
	PublicJWK      json.RawMessage `json:"publicJwk"`      // signer public JWK
}

// ComplianceBundleVerification reports every offline verification check executed on a compliance ZIP archive.
type ComplianceBundleVerification struct {
	Valid          bool            `json:"valid"`
	OrgID          string          `json:"orgId,omitempty"`
	ExportedBy     string          `json:"exportedBy,omitempty"`
	ExportedAt     string          `json:"exportedAt,omitempty"`
	CryptoProfile  string          `json:"cryptoProfile,omitempty"`
	HashAlg        string          `json:"hashAlg,omitempty"`
	SignatureFile  string          `json:"signatureFile,omitempty"`
	SignatureAlg   string          `json:"signatureAlg,omitempty"`
	SignerKID      string          `json:"signerKid,omitempty"`
	ManifestValid  bool            `json:"manifestValid"`
	SignatureValid bool            `json:"signatureValid"`
	TrustedByJWKS  bool            `json:"trustedByJwks"`
	FilesVerified  int             `json:"filesVerified"`
	ChainsValid    bool            `json:"chainsValid"`
	ChainDetails   map[string]bool `json:"chainDetails"`
	Errors         []string        `json:"errors,omitempty"`
	Watermark      string          `json:"watermark,omitempty"`
	BundleSHA256   string          `json:"bundleSha256,omitempty"`
	BundleDigest   string          `json:"bundleDigest,omitempty"`
}

func signManifestBytes(sk *SigningKey, signer crypto.Signer, hashAlg string, manifestBytes []byte) (*ComplianceBundleSignature, string, error) {
	if sk == nil || signer == nil {
		return nil, "", errors.New("no active signing key available to sign compliance bundle")
	}
	hashAlg = ontocrypto.NormalizeHashAlg(hashAlg)
	var rawSig []byte
	var err error
	sigFile := "signature.sig"
	switch sk.Alg {
	case ontocrypto.AlgSM2:
		smPriv, ok := signer.(*sm2.PrivateKey)
		if !ok {
			return nil, "", errors.New("SM2 signing key does not match *sm2.PrivateKey")
		}
		rawSig, err = ontocrypto.SignSM2Raw(smPriv, manifestBytes)
		sigFile = "signature.sm2"
	case "RS256":
		rk, ok := signer.(*rsa.PrivateKey)
		if !ok {
			return nil, "", errors.New("RS256 signing key does not match *rsa.PrivateKey")
		}
		sum := sha256.Sum256(manifestBytes)
		rawSig, err = rsa.SignPKCS1v15(rand.Reader, rk, crypto.SHA256, sum[:])
	case "ES256":
		ek, ok := signer.(*ecdsa.PrivateKey)
		if !ok {
			return nil, "", errors.New("ES256 signing key does not match *ecdsa.PrivateKey")
		}
		sum := sha256.Sum256(manifestBytes)
		r, s, serr := ecdsa.Sign(rand.Reader, ek, sum[:])
		if serr == nil {
			rawSig = append(padLeft(r.Bytes(), 32), padLeft(s.Bytes(), 32)...)
		}
		err = serr
	default:
		return nil, "", fmt.Errorf("unsupported compliance bundle signature algorithm %q", sk.Alg)
	}
	if err != nil {
		return nil, "", err
	}
	return &ComplianceBundleSignature{
		Algorithm:      sk.Alg,
		HashAlg:        hashAlg,
		KID:            sk.KID,
		SignedAt:       time.Now().UTC().Format(time.RFC3339),
		ManifestDigest: ontocrypto.HashHex(hashAlg, manifestBytes),
		Signature:      base64.RawURLEncoding.EncodeToString(rawSig),
		PublicJWK:      sk.PublicJWK,
	}, sigFile, nil
}

// VerifyComplianceBundleZIP performs full offline integrity, hash-chain, and detached-signature
// verification on an exported compliance archive ZIP. If externalJWKS is non-empty, the bundle's
// signer KID must exist in externalJWKS and match its public key.
func VerifyComplianceBundleZIP(zipBytes []byte, externalJWKS []json.RawMessage) (*ComplianceBundleVerification, error) {
	rep := &ComplianceBundleVerification{
		ChainDetails: map[string]bool{},
	}
	addErr := func(format string, args ...any) {
		rep.Errors = append(rep.Errors, fmt.Sprintf(format, args...))
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	entries := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("read zip entry %s: %w", f.Name, err)
		}
		b, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			return nil, fmt.Errorf("read zip entry %s: %w", f.Name, rerr)
		}
		entries[f.Name] = b
	}

	manifestBytes, ok := entries["manifest.json"]
	if !ok {
		addErr("manifest.json is missing from compliance archive")
		return rep, nil
	}
	var manifest ComplianceBundleManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		addErr("parse manifest.json: %v", err)
		return rep, nil
	}

	hashAlg := ontocrypto.NormalizeHashAlg(manifest.HashAlg)
	rep.OrgID = manifest.OrgID
	rep.ExportedBy = manifest.ExportedBy
	rep.ExportedAt = manifest.ExportedAt
	rep.CryptoProfile = manifest.CryptoProfile
	if rep.CryptoProfile == "" {
		if hashAlg == ontocrypto.HashAlgSM3 {
			rep.CryptoProfile = string(ontocrypto.ProfileGM)
		} else {
			rep.CryptoProfile = string(ontocrypto.ProfileStandard)
		}
	}
	rep.HashAlg = hashAlg
	rep.Watermark = manifest.Watermark
	rep.BundleSHA256 = manifest.BundleSHA256
	rep.BundleDigest = manifest.BundleDigest

	// 1. Verify per-file digests & recompute bundle hashes.
	manifestOK := true
	fileOrder := []string{"iam_audit_log.jsonl", "checkpoint_events.jsonl", "jit_elevations.jsonl", "secret_audit.jsonl", "read_audit_log.jsonl"}
	shaBundle := sha256.New()
	shaBundle.Write([]byte(manifest.Watermark))
	nativeBundle := ontocrypto.NewHash(hashAlg)
	nativeBundle.Write([]byte(manifest.Watermark))

	for _, fn := range fileOrder {
		expected, exists := manifest.Files[fn]
		if !exists {
			continue
		}
		raw, present := entries[fn]
		if !present {
			manifestOK = false
			addErr("missing archive member %s", fn)
			continue
		}
		if len(raw) != expected.Bytes {
			manifestOK = false
			addErr("%s byte size mismatch: manifest=%d actual=%d", fn, expected.Bytes, len(raw))
		}
		shaSum := sha256.Sum256(raw)
		shaHex := hex.EncodeToString(shaSum[:])
		if expected.SHA256 != "" && shaHex != expected.SHA256 {
			manifestOK = false
			addErr("%s SHA-256 mismatch: manifest=%s actual=%s", fn, expected.SHA256, shaHex)
		}
		nativeHex := ontocrypto.HashHex(hashAlg, raw)
		if expected.Digest != "" && nativeHex != expected.Digest {
			manifestOK = false
			addErr("%s %s digest mismatch: manifest=%s actual=%s", fn, hashAlg, expected.Digest, nativeHex)
		}
		shaBundle.Write([]byte(fn + ":" + shaHex + "\n"))
		nativeBundle.Write([]byte(fn + ":" + nativeHex + "\n"))
		rep.FilesVerified++
	}

	gotBundleSHA := hex.EncodeToString(shaBundle.Sum(nil))
	if manifest.BundleSHA256 != "" && gotBundleSHA != manifest.BundleSHA256 {
		manifestOK = false
		addErr("bundleSha256 mismatch: manifest=%s actual=%s", manifest.BundleSHA256, gotBundleSHA)
	}
	gotBundleNative := hex.EncodeToString(nativeBundle.Sum(nil))
	if manifest.BundleDigest != "" && gotBundleNative != manifest.BundleDigest {
		manifestOK = false
		addErr("bundleDigest (%s) mismatch: manifest=%s actual=%s", hashAlg, manifest.BundleDigest, gotBundleNative)
	}
	rep.ManifestValid = manifestOK

	// 2. Verify all 4 tamper-evident audit hash chains inside the JSONL payloads.
	chainsOK := true
	if raw, ok := entries["iam_audit_log.jsonl"]; ok {
		logs, perr := parseJSONL[AuditLog](raw)
		if perr != nil {
			chainsOK = false
			rep.ChainDetails["iam.audit_log"] = false
			addErr("parse iam_audit_log.jsonl: %v", perr)
		} else {
			okChain := VerifyIAMAuditChain(logs)
			rep.ChainDetails["iam.audit_log"] = okChain
			if !okChain {
				chainsOK = false
				addErr("iam.audit_log hash chain verification failed")
			}
		}
	}
	if raw, ok := entries["checkpoint_events.jsonl"]; ok {
		events, perr := parseJSONL[CheckpointEvent](raw)
		if perr != nil {
			chainsOK = false
			rep.ChainDetails["iam.checkpoint_event"] = false
			addErr("parse checkpoint_events.jsonl: %v", perr)
		} else {
			okChain := VerifyCheckpointChain(events)
			rep.ChainDetails["iam.checkpoint_event"] = okChain
			if !okChain {
				chainsOK = false
				addErr("iam.checkpoint_event hash chain verification failed")
			}
		}
	}
	if raw, ok := entries["secret_audit.jsonl"]; ok {
		recs, perr := parseJSONL[SecretAuditRecord](raw)
		if perr != nil {
			chainsOK = false
			rep.ChainDetails["oms.secret_audit"] = false
			addErr("parse secret_audit.jsonl: %v", perr)
		} else {
			okChain := VerifySecretAuditChain(recs)
			rep.ChainDetails["oms.secret_audit"] = okChain
			if !okChain {
				chainsOK = false
				addErr("oms.secret_audit hash chain verification failed")
			}
		}
	}
	if raw, ok := entries["read_audit_log.jsonl"]; ok {
		recs, perr := parseJSONL[audit.ReadAuditEvent](raw)
		if perr != nil {
			chainsOK = false
			rep.ChainDetails["audit.read_log"] = false
			addErr("parse read_audit_log.jsonl: %v", perr)
		} else {
			okChain := audit.VerifyReadLogChain(recs)
			rep.ChainDetails["audit.read_log"] = okChain
			if !okChain {
				chainsOK = false
				addErr("audit.read_log hash chain verification failed")
			}
		}
	}
	rep.ChainsValid = chainsOK

	// 3. Verify detached cryptographic signature (signature.sm2 or signature.sig).
	sigFile := manifest.SignatureFile
	if sigFile == "" {
		if _, hasSM2 := entries["signature.sm2"]; hasSM2 {
			sigFile = "signature.sm2"
		} else if _, hasSig := entries["signature.sig"]; hasSig {
			sigFile = "signature.sig"
		}
	}
	rep.SignatureFile = sigFile
	sigRaw, hasSig := entries[sigFile]
	if !hasSig || len(sigRaw) == 0 {
		addErr("detached signature file (%s) is missing from compliance archive", firstNonEmpty(sigFile, "signature.sig/signature.sm2"))
		return rep, nil
	}
	var sigDoc ComplianceBundleSignature
	if err := json.Unmarshal(sigRaw, &sigDoc); err != nil {
		addErr("parse %s: %v", sigFile, err)
		return rep, nil
	}
	rep.SignatureAlg = sigDoc.Algorithm
	rep.SignerKID = sigDoc.KID

	sigHashAlg := ontocrypto.NormalizeHashAlg(sigDoc.HashAlg)
	gotManifestDigest := ontocrypto.HashHex(sigHashAlg, manifestBytes)
	if sigDoc.ManifestDigest != "" && sigDoc.ManifestDigest != gotManifestDigest {
		addErr("signature manifestDigest mismatch: signed=%s actual=%s", sigDoc.ManifestDigest, gotManifestDigest)
		return rep, nil
	}

	jwkToUse := sigDoc.PublicJWK
	if len(externalJWKS) > 0 {
		matched, err := findJWKByKID(externalJWKS, sigDoc.KID)
		if err != nil {
			addErr("external JWKS trust check failed: %v", err)
			return rep, nil
		}
		jwkToUse = matched
		rep.TrustedByJWKS = true
	}

	pubKey, err := parsePublicJWK(jwkToUse)
	if err != nil {
		addErr("parse signer public JWK: %v", err)
		return rep, nil
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(sigDoc.Signature, "="))
	if err != nil {
		addErr("decode signature bytes: %v", err)
		return rep, nil
	}
	if err := verifyManifestSignature(sigDoc.Algorithm, pubKey, manifestBytes, sigBytes); err != nil {
		addErr("signature verification failed: %v", err)
		return rep, nil
	}
	rep.SignatureValid = true
	rep.Valid = rep.ManifestValid && rep.ChainsValid && rep.SignatureValid && len(rep.Errors) == 0
	return rep, nil
}

func parseJSONL[T any](raw []byte) ([]T, error) {
	var out []T
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var item T
		if err := json.Unmarshal(line, &item); err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		out = append(out, item)
	}
	return out, sc.Err()
}

type rawBundleJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func findJWKByKID(keys []json.RawMessage, kid string) (json.RawMessage, error) {
	for _, raw := range keys {
		var r rawBundleJWK
		if err := json.Unmarshal(raw, &r); err != nil {
			continue
		}
		if r.Kid == kid {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("signer kid %q not found in provided JWKS", kid)
}

func parsePublicJWK(raw json.RawMessage) (crypto.PublicKey, error) {
	var r rawBundleJWK
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	decodeInt := func(s string) (*big.Int, error) {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil || len(b) == 0 {
			return nil, errors.New("invalid base64url big integer")
		}
		return new(big.Int).SetBytes(b), nil
	}
	switch r.Kty {
	case "RSA":
		n, e1 := decodeInt(r.N)
		e, e2 := decodeInt(r.E)
		if e1 != nil || e2 != nil || !e.IsInt64() {
			return nil, errors.New("invalid RSA JWK")
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		x, e1 := decodeInt(r.X)
		y, e2 := decodeInt(r.Y)
		if e1 != nil || e2 != nil {
			return nil, errors.New("invalid EC JWK coordinates")
		}
		switch r.Crv {
		case ontocrypto.CurveSM2:
			return ontocrypto.ParseSM2PublicKey(x, y)
		case "P-256":
			if !elliptic.P256().IsOnCurve(x, y) {
				return nil, errors.New("point not on P-256")
			}
			return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
		case "P-384":
			if !elliptic.P384().IsOnCurve(x, y) {
				return nil, errors.New("point not on P-384")
			}
			return &ecdsa.PublicKey{Curve: elliptic.P384(), X: x, Y: y}, nil
		default:
			return nil, fmt.Errorf("unsupported EC curve %q", r.Crv)
		}
	default:
		return nil, fmt.Errorf("unsupported JWK kty %q", r.Kty)
	}
}

func verifyManifestSignature(alg string, pub crypto.PublicKey, manifestBytes, sig []byte) error {
	switch alg {
	case ontocrypto.AlgSM2:
		k, ok := pub.(*ecdsa.PublicKey)
		if !ok || !ontocrypto.IsSM2PublicKey(k) {
			return errors.New("SM2 signature requires SM2 public key")
		}
		if !ontocrypto.VerifySM2Raw(k, manifestBytes, sig) {
			return errors.New("invalid SM2-with-SM3 signature")
		}
		return nil
	case "RS256":
		k, ok := pub.(*rsa.PublicKey)
		if !ok {
			return errors.New("RS256 signature requires RSA public key")
		}
		sum := sha256.Sum256(manifestBytes)
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig)
	case "ES256":
		k, ok := pub.(*ecdsa.PublicKey)
		if !ok || ontocrypto.IsSM2PublicKey(k) {
			return errors.New("ES256 signature requires P-256 ECDSA public key")
		}
		if len(sig) != 64 {
			return errors.New("invalid ES256 signature length")
		}
		sum := sha256.Sum256(manifestBytes)
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(k, sum[:], r, s) {
			return errors.New("invalid ES256 signature")
		}
		return nil
	default:
		return fmt.Errorf("unsupported signature algorithm %q", alg)
	}
}
