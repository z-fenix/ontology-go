package pkgbundle

import (
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func sampleUnsignedArchive(t *testing.T) []byte {
	t.Helper()
	archive, _, err := BuildArchive(BuildOptions{
		Name:        "aviation-core",
		Version:     "1.2.0",
		Description: "Signed package test archive",
		CreatedBy:   "alice",
	}, []FileEntry{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: aviation_core\n  displayName: Aviation Core\n"},
		{Path: "object-types/asset.yaml", Content: "objectType:\n  apiName: Asset\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: { type: string, required: true }\n"},
	})
	if err != nil {
		t.Fatalf("BuildArchive: %v", err)
	}
	return archive
}

func TestDualProfilePackageSigningAndVerification(t *testing.T) {
	unsigned := sampleUnsignedArchive(t)

	for _, alg := range []string{AlgEd25519, AlgSM2SM3} {
		t.Run(alg, func(t *testing.T) {
			privPEM, pubPEM, keyID, gotAlg, err := GenerateSigningKeyPair(alg)
			if err != nil {
				t.Fatalf("GenerateSigningKeyPair(%s): %v", alg, err)
			}
			if gotAlg != alg || len(keyID) != 16 {
				t.Fatalf("unexpected keypair metadata: alg=%s keyID=%s", gotAlg, keyID)
			}

			signed, sig, err := SignArchive(unsigned, privPEM, SignOptions{SignedBy: "release-bot"})
			if err != nil {
				t.Fatalf("SignArchive(%s): %v", alg, err)
			}
			if sig.Algorithm != alg || sig.KeyID != keyID || sig.SignedBy != "release-bot" {
				t.Fatalf("unexpected signature metadata: %+v", sig)
			}

			parsed, err := ReadAndVerifyArchive(signed)
			if err != nil {
				t.Fatalf("ReadAndVerifyArchive: %v", err)
			}
			if parsed.Signature == nil || parsed.Signature.KeyID != keyID {
				t.Fatalf("parsed signature missing or wrong keyId: %+v", parsed.Signature)
			}

			// 1. Pinned trusted key (PEM) succeeds in both optional and required modes.
			trustedKeys, err := ParseTrustedPublicKeys(string(pubPEM))
			if err != nil || len(trustedKeys) != 1 {
				t.Fatalf("ParseTrustedPublicKeys(PEM): len=%d err=%v", len(trustedKeys), err)
			}
			ver, err := VerifyPackageSignature(parsed, VerifyPolicy{Mode: VerifyModeRequired, TrustedKeys: trustedKeys})
			if err != nil || ver.Status != SigStatusVerified || !ver.Trusted || !ver.Allowed {
				t.Fatalf("expected VERIFIED under required mode: ver=%+v err=%v", ver, err)
			}

			// 2. Trusted key loaded via @file and base64 DER also verifies cleanly.
			pubPath := filepath.Join(t.TempDir(), "trusted.pub.pem")
			if err := os.WriteFile(pubPath, pubPEM, 0o600); err != nil {
				t.Fatal(err)
			}
			fromFile, err := ParseTrustedPublicKeys("@" + pubPath)
			if err != nil || len(fromFile) != 1 {
				t.Fatalf("ParseTrustedPublicKeys(@file): %v", err)
			}
			blk, _ := pem.Decode(pubPEM)
			fromB64, err := ParseTrustedPublicKeys("ci-key:" + base64.StdEncoding.EncodeToString(blk.Bytes))
			if err != nil || len(fromB64) != 1 {
				t.Fatalf("ParseTrustedPublicKeys(base64): %v", err)
			}
			if ver2, err := VerifyPackageSignature(parsed, VerifyPolicy{Mode: VerifyModeRequired, TrustedKeys: fromB64}); err != nil || ver2.Status != SigStatusVerified {
				t.Fatalf("base64 trusted key verification failed: ver=%+v err=%v", ver2, err)
			}

			// 3. Untrusted key: allowed with UNTRUSTED status in optional mode, fail-closed in required mode.
			_, otherPubPEM, _, _, err := GenerateSigningKeyPair(alg)
			if err != nil {
				t.Fatal(err)
			}
			otherKeys, _ := ParseTrustedPublicKeys(string(otherPubPEM))
			verOpt, err := VerifyPackageSignature(parsed, VerifyPolicy{Mode: VerifyModeOptional, TrustedKeys: otherKeys})
			if err != nil || verOpt.Status != SigStatusUntrusted || verOpt.Trusted || !verOpt.Allowed {
				t.Fatalf("expected UNTRUSTED/allowed under optional mode: ver=%+v err=%v", verOpt, err)
			}
			verReq, err := VerifyPackageSignature(parsed, VerifyPolicy{Mode: VerifyModeRequired, TrustedKeys: otherKeys})
			var sigErr *SignatureError
			if !errors.As(err, &sigErr) || verReq.Status != SigStatusUntrusted || verReq.Allowed {
				t.Fatalf("expected SignatureError under required mode for untrusted key: ver=%+v err=%v", verReq, err)
			}

			// 4. Tampered manifest or corrupted signature ALWAYS fails closed (even in optional mode!).
			tampered := *parsed
			tampered.Manifest.Description = "tampered description"
			verTamper, err := VerifyPackageSignature(&tampered, VerifyPolicy{Mode: VerifyModeOptional, TrustedKeys: trustedKeys})
			if !errors.As(err, &sigErr) || verTamper.Status != SigStatusInvalid || verTamper.Allowed {
				t.Fatalf("expected INVALID fail-closed on tampered manifest in optional mode: ver=%+v err=%v", verTamper, err)
			}

			badSig := *parsed
			sigCopy := *parsed.Signature
			sigCopy.Signature = base64.StdEncoding.EncodeToString(make([]byte, 64))
			badSig.Signature = &sigCopy
			verBad, err := VerifyPackageSignature(&badSig, VerifyPolicy{Mode: VerifyModeOptional, TrustedKeys: trustedKeys})
			if !errors.As(err, &sigErr) || verBad.Status != SigStatusInvalid || verBad.Allowed {
				t.Fatalf("expected INVALID fail-closed on forged signature: ver=%+v err=%v", verBad, err)
			}
		})
	}

	// 5. Unsigned package: allowed in optional mode, rejected in required mode.
	parsedUnsigned, err := ReadAndVerifyArchive(unsigned)
	if err != nil {
		t.Fatal(err)
	}
	if ver, err := VerifyPackageSignature(parsedUnsigned, VerifyPolicy{Mode: VerifyModeOptional}); err != nil || ver.Status != SigStatusUnsigned || !ver.Allowed {
		t.Fatalf("unsigned optional failed: ver=%+v err=%v", ver, err)
	}
	if ver, err := VerifyPackageSignature(parsedUnsigned, VerifyPolicy{Mode: VerifyModeRequired}); err == nil || ver.Status != SigStatusUnsigned || ver.Allowed {
		t.Fatalf("unsigned required must fail closed: ver=%+v err=%v", ver, err)
	}

	// 6. Invalid verify mode fails closed.
	if _, err := ParseVerifyMode("strict-typo"); err == nil {
		t.Fatalf("expected ParseVerifyMode to fail closed on invalid mode")
	}

	// 7. Auto-selects sm2-sm3 when ONTO_CRYPTO_PROFILE=gm.
	t.Setenv("ONTO_CRYPTO_PROFILE", "gm")
	if got := DefaultSigningAlgorithm(); got != AlgSM2SM3 {
		t.Fatalf("expected AlgSM2SM3 under ONTO_CRYPTO_PROFILE=gm, got %q", got)
	}
}
