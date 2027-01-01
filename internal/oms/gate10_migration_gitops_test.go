package oms

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
)

func TestVerifyGitOpsHMACSignatureProviders(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/feat-schema","after":"abc123"}`)
	secret := "top-secret-gitops-key"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	// GitHub sha256= header
	h := http.Header{}
	h.Set("X-Hub-Signature-256", "sha256="+sig)
	if !verifyGitOpsHMACSignature(GitOpsProviderGitHub, secret, body, h) {
		t.Fatal("expected GitHub HMAC signature to pass")
	}
	hBad := http.Header{}
	hBad.Set("X-Hub-Signature-256", "sha256=deadbeef")
	if verifyGitOpsHMACSignature(GitOpsProviderGitHub, secret, body, hBad) {
		t.Fatal("expected bad GitHub HMAC signature to fail")
	}

	// GitLab X-Gitlab-Token & X-Gitlab-Signature
	hGL := http.Header{}
	hGL.Set("X-Gitlab-Token", secret)
	if !verifyGitOpsHMACSignature(GitOpsProviderGitLab, secret, body, hGL) {
		t.Fatal("expected GitLab token verification to pass")
	}
	hGLSig := http.Header{}
	hGLSig.Set("X-Gitlab-Signature", sig)
	if !verifyGitOpsHMACSignature(GitOpsProviderGitLab, secret, body, hGLSig) {
		t.Fatal("expected GitLab HMAC signature to pass")
	}

	// Gitea X-Gitea-Signature
	hGitea := http.Header{}
	hGitea.Set("X-Gitea-Signature", sig)
	if !verifyGitOpsHMACSignature(GitOpsProviderGitea, secret, body, hGitea) {
		t.Fatal("expected Gitea HMAC signature to pass")
	}
}

func TestDefaultPersistedAssetGateMode(t *testing.T) {
	if got := defaultPersistedAssetGateMode(ProtectionProtected); got != PersistedAssetGateBlock {
		t.Fatalf("PROTECTED default = %s, want BLOCK", got)
	}
	if got := defaultPersistedAssetGateMode(ProtectionOptional); got != PersistedAssetGateWarn {
		t.Fatalf("OPTIONAL default = %s, want WARN", got)
	}
}
