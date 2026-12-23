package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ontocrypto "github.com/acme/ontology/internal/crypto"
)

func TestJWKSAndVerifierSupportSM2Tokens(t *testing.T) {
	priv, err := ontocrypto.GenerateSM2Key()
	if err != nil {
		t.Fatalf("GenerateSM2Key: %v", err)
	}
	const kid = "key-sm2-interop"
	jwkObj := ontocrypto.SM2PublicJWK(kid, &priv.PublicKey)

	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwkObj}})
	}))
	defer jwksSrv.Close()

	now := time.Now().UTC()
	hdrJSON, _ := json.Marshal(map[string]string{"alg": "SM2", "typ": "JWT", "kid": kid})
	claimsJSON, _ := json.Marshal(map[string]any{
		"iss": "https://iam.xinchuang.internal",
		"sub": "alice",
		"aud": []string{"ontology-api"},
		"org": "default",
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sig, err := ontocrypto.SignSM2Raw(priv, []byte(signingInput))
	if err != nil {
		t.Fatalf("SignSM2Raw: %v", err)
	}
	token := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	verifier := &Verifier{
		Issuer:    "https://iam.xinchuang.internal",
		Audiences: []string{"ontology-api"},
		Keys:      &JWKS{URL: jwksSrv.URL, AllowHTTP: true},
	}

	got, err := verifier.Verify(context.Background(), token)
	if err != nil {
		t.Fatalf("Verify valid SM2 JWT via JWKS failed: %v", err)
	}
	if got.String("sub") != "alice" || got.String("org") != "default" {
		t.Fatalf("unexpected claims: %+v", got)
	}

	// Tampered payload must be rejected.
	tampered := signingInput + "A." + base64.RawURLEncoding.EncodeToString(sig)
	if _, err := verifier.Verify(context.Background(), tampered); err == nil {
		t.Fatal("expected tampered SM2 JWT to fail verification")
	}
}
