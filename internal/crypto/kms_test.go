package crypto

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseKMSProviderAndEnvValidationFailClosed(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want KMSProvider
		ok   bool
	}{
		{"", KMSProviderLocal, true},
		{"local", KMSProviderLocal, true},
		{"LOCAL", KMSProviderLocal, true},
		{"vault_transit", KMSProviderVaultTransit, true},
		{"http_kms", KMSProviderHTTPKMS, true},
		{"aws_kms_typo", "", false},
	} {
		got, err := ParseKMSProvider(tc.raw)
		if tc.ok && (err != nil || got != tc.want) {
			t.Errorf("ParseKMSProvider(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Errorf("ParseKMSProvider(%q) expected error, got nil", tc.raw)
		}
	}

	// Missing endpoint or keyId fails closed.
	if _, err := NewKMSWrapper(KMSConfig{Provider: KMSProviderVaultTransit, KeyID: "k1"}); err == nil {
		t.Fatal("expected error when ONTO_KMS_ENDPOINT is missing")
	}
	if _, err := NewKMSWrapper(KMSConfig{Provider: KMSProviderHTTPKMS, Endpoint: "https://hsm.local"}); err == nil {
		t.Fatal("expected error when ONTO_KMS_KEY_ID is missing")
	}

	// ValidateEnv fails closed on invalid ONTO_KMS_PROVIDER.
	t.Setenv(EnvKMSProvider, "bogus_hsm")
	if _, err := ValidateEnv(); err == nil {
		t.Fatal("expected ValidateEnv to fail closed on invalid ONTO_KMS_PROVIDER")
	}
}

func TestVaultTransitEnvelopeRoundTripStandardAndGM(t *testing.T) {
	wrapKey := bytes.Repeat([]byte{0x77}, 32)
	var gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Vault-Token")
		if gotToken != "hvs.test-token" {
			http.Error(w, "unauthorized", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/v1/custom-transit/encrypt/ontology-kek":
			var req struct {
				Plaintext string `json:"plaintext"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			raw, _ := base64.StdEncoding.DecodeString(req.Plaintext)
			sealed, err := SealBlob(ProfileStandard, wrapKey, raw)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]string{
					"ciphertext": "vault:v1:" + base64.StdEncoding.EncodeToString(sealed),
				},
			})
		case "/v1/custom-transit/decrypt/ontology-kek":
			var req struct {
				Ciphertext string `json:"ciphertext"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			b64 := strings.TrimPrefix(req.Ciphertext, "vault:v1:")
			sealed, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			pt, _, _, err := OpenBlobWithKeyring(ProfileStandard, wrapKey, nil, sealed)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]string{
					"plaintext": base64.StdEncoding.EncodeToString(pt),
				},
			})
		default:
			http.Error(w, "not found: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	wrapper, err := NewKMSWrapper(KMSConfig{
		Provider: KMSProviderVaultTransit,
		Endpoint: srv.URL,
		Mount:    "custom-transit",
		KeyID:    "ontology-kek",
		Token:    "hvs.test-token",
	})
	if err != nil {
		t.Fatalf("NewKMSWrapper: %v", err)
	}

	ctx := context.Background()
	for _, prof := range []Profile{ProfileStandard, ProfileGM} {
		msg := []byte("sensitive-private-key-material-" + string(prof))
		blob, err := SealEnvelopeBlob(ctx, wrapper, prof, msg)
		if err != nil {
			t.Fatalf("SealEnvelopeBlob(%s): %v", prof, err)
		}
		if !IsEnvelopeBlob(blob) {
			t.Fatalf("expected kms1: prefix, got %q", string(blob[:min(len(blob), 12)]))
		}
		// Verify wire format contains inner :v1: or :gm1: prefix.
		wantInner := ":" + string(prof.CipherPrefix())
		if !bytes.Contains(blob, []byte(wantInner)) {
			t.Fatalf("envelope blob missing inner profile marker %q", wantInner)
		}
		pt, mismatch, det, err := OpenEnvelopeBlob(ctx, wrapper, prof, blob)
		if err != nil {
			t.Fatalf("OpenEnvelopeBlob(%s): %v", prof, err)
		}
		if !bytes.Equal(pt, msg) || mismatch || det != prof {
			t.Fatalf("round-trip mismatch: pt=%q mismatch=%v det=%s", pt, mismatch, det)
		}

		// Cross-profile detection marks profileMismatch=true so rotate-keys can re-encrypt cleanly.
		other := ProfileGM
		if prof == ProfileGM {
			other = ProfileStandard
		}
		pt2, mismatch2, det2, err := OpenEnvelopeBlob(ctx, wrapper, other, blob)
		if err != nil || !bytes.Equal(pt2, msg) || !mismatch2 || det2 != prof {
			t.Fatalf("expected cross-profile mismatch detection, got pt=%q mismatch=%v det=%s err=%v", pt2, mismatch2, det2, err)
		}
	}

	// Fail closed when KMS wrapper is nil.
	sampleBlob, _ := SealEnvelopeBlob(ctx, wrapper, ProfileStandard, []byte("secret"))
	if _, _, _, err := OpenEnvelopeBlob(ctx, nil, ProfileStandard, sampleBlob); err == nil {
		t.Fatal("expected fail-closed error decrypting kms1: without KMS wrapper")
	}
}

func TestHTTPKMSHardwareGatewayWithCustomTLSAndSplitSecrets(t *testing.T) {
	wrapKey := bytes.Repeat([]byte{0x91}, 32)
	failMode := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hsm-gateway-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if failMode {
			http.Error(w, "HSM card offline", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/v1/wrap":
			var req struct {
				KeyID     string `json:"keyId"`
				Plaintext string `json:"plaintext"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.KeyID != "sm4-hsm-slot-01" {
				http.Error(w, "unknown keyId", http.StatusNotFound)
				return
			}
			raw, _ := base64.StdEncoding.DecodeString(req.Plaintext)
			sealed, _ := SealBlob(ProfileGM, wrapKey, raw)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"wrappedKey": "hsm:" + base64.RawURLEncoding.EncodeToString(sealed),
			})
		case "/v1/unwrap":
			var req struct {
				KeyID      string `json:"keyId"`
				WrappedKey string `json:"wrappedKey"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			sealed, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(req.WrappedKey, "hsm:"))
			pt, _, _, err := OpenBlobWithKeyring(ProfileGM, wrapKey, nil, sealed)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"plaintext": base64.StdEncoding.EncodeToString(pt),
			})
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	wrapper, err := NewKMSWrapper(KMSConfig{
		Provider: KMSProviderHTTPKMS,
		Endpoint: srv.URL,
		KeyID:    "sm4-hsm-slot-01",
		Token:    "hsm-gateway-token",
		CACert:   string(caPEM),
	})
	if err != nil {
		t.Fatalf("NewKMSWrapper with custom CA: %v", err)
	}

	ctx := context.Background()
	ct, nonce, err := SealEnvelopeSplit(ctx, wrapper, ProfileGM, []byte("tenant-db-password-gm"))
	if err != nil {
		t.Fatalf("SealEnvelopeSplit: %v", err)
	}
	if !IsEnvelopeBlob(ct) || !bytes.Contains(ct, []byte(":gm1:")) {
		t.Fatalf("unexpected split envelope format: %q", string(ct[:min(len(ct), 48)]))
	}
	pt, mismatch, det, err := OpenEnvelopeSplit(ctx, wrapper, ProfileGM, ct, nonce)
	if err != nil || string(pt) != "tenant-db-password-gm" || mismatch || det != ProfileGM {
		t.Fatalf("OpenEnvelopeSplit: pt=%q mismatch=%v det=%s err=%v", pt, mismatch, det, err)
	}

	// Fail closed when HSM gateway returns 503.
	failMode = true
	if _, _, err := SealEnvelopeSplit(ctx, wrapper, ProfileGM, []byte("blocked")); err == nil {
		t.Fatal("expected fail-closed error when HSM gateway is offline")
	}
	if _, _, _, err := OpenEnvelopeSplit(ctx, wrapper, ProfileGM, ct, nonce); err == nil {
		t.Fatal("expected fail-closed unwrap error when HSM gateway is offline")
	}
}
