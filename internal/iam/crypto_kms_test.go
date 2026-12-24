package iam

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

func TestSecretBoxBidirectionalKMSRotationAndFailClosed(t *testing.T) {
	wrapKey := bytes.Repeat([]byte{0x55}, 32)
	offline := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline {
			http.Error(w, "KMS unavailable", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/v1/wrap":
			var req struct {
				Plaintext string `json:"plaintext"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			raw, _ := base64.StdEncoding.DecodeString(req.Plaintext)
			sealed, _ := ontocrypto.SealBlob(ontocrypto.ProfileStandard, wrapKey, raw)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"wrappedKey": base64.RawURLEncoding.EncodeToString(sealed),
			})
		case "/v1/unwrap":
			var req struct {
				WrappedKey string `json:"wrappedKey"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			sealed, _ := base64.RawURLEncoding.DecodeString(req.WrappedKey)
			pt, _, _, err := ontocrypto.OpenBlobWithKeyring(ontocrypto.ProfileStandard, wrapKey, nil, sealed)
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

	wrapper, err := ontocrypto.NewKMSWrapper(ontocrypto.KMSConfig{
		Provider: ontocrypto.KMSProviderHTTPKMS,
		Endpoint: srv.URL,
		KeyID:    "iam-kek-01",
	})
	if err != nil {
		t.Fatalf("NewKMSWrapper: %v", err)
	}

	localKey := bytes.Repeat([]byte{0x22}, 32)

	// 1. Start in local v1: mode.
	localBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileStandard, localKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	v1CT, err := localBox.Encrypt([]byte("idp-client-secret"))
	if err != nil {
		t.Fatalf("local Encrypt: %v", err)
	}
	if !bytes.HasPrefix(v1CT, ontocrypto.PrefixStandard) {
		t.Fatalf("expected v1: prefix, got %q", string(v1CT[:6]))
	}

	// 2. Migrate local v1: -> kms1: (GM SM4-GCM inner cipher).
	kmsBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileGM, localKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	kmsBox.SetKMS(wrapper)

	needs, pt, err := kmsBox.NeedsReencrypt(v1CT)
	if err != nil || !needs || string(pt) != "idp-client-secret" {
		t.Fatalf("expected v1->kms1 rotation needed, got needs=%v pt=%q err=%v", needs, pt, err)
	}
	kmsCT, err := kmsBox.Encrypt(pt)
	if err != nil {
		t.Fatalf("KMS Encrypt: %v", err)
	}
	if !ontocrypto.IsEnvelopeBlob(kmsCT) || !strings.Contains(string(kmsCT), ":gm1:") {
		t.Fatalf("expected kms1:...:gm1: envelope, got %q", string(kmsCT[:min(len(kmsCT), 40)]))
	}
	needs2, pt2, err := kmsBox.NeedsReencrypt(kmsCT)
	if err != nil || needs2 || string(pt2) != "idp-client-secret" {
		t.Fatalf("expected kms1 row already current, got needs=%v pt=%q err=%v", needs2, pt2, err)
	}

	// 3. Migrate kms1: -> local gm1: using FallbackKMS (bidirectional rotation).
	backBox, err := NewSecretBoxWithProfile(ontocrypto.ProfileGM, localKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	backBox.SetFallbackKMS(wrapper)
	needsBack, ptBack, err := backBox.NeedsReencrypt(kmsCT)
	if err != nil || !needsBack || string(ptBack) != "idp-client-secret" {
		t.Fatalf("expected kms1->local rotation needed, got needs=%v pt=%q err=%v", needsBack, ptBack, err)
	}
	gmCT, err := backBox.Encrypt(ptBack)
	if err != nil {
		t.Fatalf("local gm1 Encrypt: %v", err)
	}
	if !bytes.HasPrefix(gmCT, ontocrypto.PrefixGM) {
		t.Fatalf("expected gm1: prefix after downgrade rotation, got %q", string(gmCT[:6]))
	}

	// 4. Verify fail-closed when KMS gateway goes offline.
	offline = true
	if _, err := kmsBox.Encrypt([]byte("blocked")); err == nil {
		t.Fatal("expected fail-closed Encrypt when KMS is offline")
	}
	if _, err := kmsBox.Decrypt(kmsCT); err == nil {
		t.Fatal("expected fail-closed Decrypt when KMS is offline")
	}

	// 5. CryptoProfileBaseline surfaces active KMS metadata.
	offline = false
	svc := &Service{Box: kmsBox, Store: NewMemStore()}
	base, err := svc.CryptoProfileBaseline(context.Background(), "default")
	if err != nil {
		t.Fatalf("CryptoProfileBaseline: %v", err)
	}
	if base.KMSProvider != "http_kms" || base.KMSKeyID != "iam-kek-01" || !base.KMSEnvelopeActive {
		t.Fatalf("unexpected KMS baseline fields: %+v", base)
	}
}
