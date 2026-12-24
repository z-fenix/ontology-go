package crypto

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// KMSProvider selects the envelope Key Encryption Key (KEK) backend.
type KMSProvider string

const (
	// KMSProviderLocal uses local 32-byte master keys (v1: / gm1:), the zero-breaking default.
	KMSProviderLocal KMSProvider = "local"
	// KMSProviderVaultTransit wraps per-record DEKs via HashiCorp Vault Transit (/v1/{mount}/encrypt|decrypt/{key}).
	KMSProviderVaultTransit KMSProvider = "vault_transit"
	// KMSProviderHTTPKMS wraps per-record DEKs via a standard/domestic Hardware HSM HTTP proxy gateway (/v1/wrap|unwrap).
	KMSProviderHTTPKMS KMSProvider = "http_kms"

	EnvKMSProvider         = "ONTO_KMS_PROVIDER"
	EnvKMSEndpoint         = "ONTO_KMS_ENDPOINT"
	EnvKMSKeyID            = "ONTO_KMS_KEY_ID"
	EnvKMSToken            = "ONTO_KMS_TOKEN"
	EnvKMSMount            = "ONTO_KMS_MOUNT"
	EnvKMSCACert           = "ONTO_KMS_CA_CERT"
	EnvKMSFallbackProvider = "ONTO_KMS_FALLBACK_PROVIDER"

	DefaultVaultTransitMount = "transit"
	DefaultKMSTimeout        = 10 * time.Second
)

// PrefixKMS tags envelope-encrypted ciphertexts: kms1:<b64url(wrappedDEK)>:<v1|gm1>:<payload>.
var PrefixKMS = []byte("kms1:")

// KeyWrapper wraps and unwraps 32-byte per-record Data Encryption Keys (DEKs) using an external KMS or HSM.
type KeyWrapper interface {
	Provider() KMSProvider
	KeyID() string
	WrapDEK(ctx context.Context, dek []byte) (wrapped []byte, err error)
	UnwrapDEK(ctx context.Context, wrapped []byte) (dek []byte, err error)
}

// KMSConfig describes how to connect to an external KMS/HSM envelope provider.
type KMSConfig struct {
	Provider   KMSProvider
	Endpoint   string
	KeyID      string
	Token      string
	Mount      string
	CACert     string // PEM file path or inline PEM certificate block
	HTTPClient *http.Client
}

// ParseKMSProvider validates ONTO_KMS_PROVIDER. Empty defaults to "local"; invalid values fail closed.
func ParseKMSProvider(raw string) (KMSProvider, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", string(KMSProviderLocal):
		return KMSProviderLocal, nil
	case string(KMSProviderVaultTransit):
		return KMSProviderVaultTransit, nil
	case string(KMSProviderHTTPKMS):
		return KMSProviderHTTPKMS, nil
	default:
		return "", fmt.Errorf("invalid %s=%q (supported values: local, vault_transit, http_kms)", EnvKMSProvider, raw)
	}
}

// NewKMSFromEnv builds the configured external KeyWrapper from ONTO_KMS_* environment variables.
// Returns (nil, nil) when ONTO_KMS_PROVIDER is empty or "local". Fails closed on invalid provider or missing endpoint/keyId.
func NewKMSFromEnv() (KeyWrapper, error) {
	prov, err := ParseKMSProvider(os.Getenv(EnvKMSProvider))
	if err != nil {
		return nil, err
	}
	if prov == KMSProviderLocal {
		return nil, nil
	}
	return NewKMSWrapper(KMSConfig{
		Provider: prov,
		Endpoint: strings.TrimSpace(os.Getenv(EnvKMSEndpoint)),
		KeyID:    strings.TrimSpace(os.Getenv(EnvKMSKeyID)),
		Token:    strings.TrimSpace(os.Getenv(EnvKMSToken)),
		Mount:    strings.TrimSpace(os.Getenv(EnvKMSMount)),
		CACert:   strings.TrimSpace(os.Getenv(EnvKMSCACert)),
	})
}

// NewFallbackKMSFromEnv builds an optional unwrap-only KMS wrapper for migrating existing kms1: ciphertexts
// back to local v1:/gm1: during `recovery rotate-keys` when ONTO_KMS_PROVIDER=local and ONTO_KMS_FALLBACK_PROVIDER is set.
func NewFallbackKMSFromEnv() (KeyWrapper, error) {
	raw := strings.TrimSpace(os.Getenv(EnvKMSFallbackProvider))
	if raw == "" {
		return nil, nil
	}
	prov, err := ParseKMSProvider(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s=%q: %w", EnvKMSFallbackProvider, raw, err)
	}
	if prov == KMSProviderLocal {
		return nil, nil
	}
	return NewKMSWrapper(KMSConfig{
		Provider: prov,
		Endpoint: strings.TrimSpace(os.Getenv(EnvKMSEndpoint)),
		KeyID:    strings.TrimSpace(os.Getenv(EnvKMSKeyID)),
		Token:    strings.TrimSpace(os.Getenv(EnvKMSToken)),
		Mount:    strings.TrimSpace(os.Getenv(EnvKMSMount)),
		CACert:   strings.TrimSpace(os.Getenv(EnvKMSCACert)),
	})
}

// NewKMSWrapper constructs a pure-Go Vault Transit or Hardware HSM HTTP Gateway KeyWrapper.
func NewKMSWrapper(cfg KMSConfig) (KeyWrapper, error) {
	prov, err := ParseKMSProvider(string(cfg.Provider))
	if err != nil {
		return nil, err
	}
	if prov == KMSProviderLocal {
		return nil, nil
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		return nil, fmt.Errorf("%s is required when %s=%s", EnvKMSEndpoint, EnvKMSProvider, prov)
	}
	if u, err := url.Parse(endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid %s=%q (must be http:// or https:// URL)", EnvKMSEndpoint, endpoint)
	}
	keyID := strings.TrimSpace(cfg.KeyID)
	if keyID == "" {
		return nil, fmt.Errorf("%s is required when %s=%s", EnvKMSKeyID, EnvKMSProvider, prov)
	}
	client := cfg.HTTPClient
	if client == nil {
		var cerr error
		client, cerr = newKMSHTTPClient(cfg.CACert)
		if cerr != nil {
			return nil, cerr
		}
	}
	switch prov {
	case KMSProviderVaultTransit:
		mount := strings.Trim(strings.TrimSpace(cfg.Mount), "/")
		if mount == "" {
			mount = DefaultVaultTransitMount
		}
		return &VaultTransitWrapper{
			Endpoint: endpoint,
			Mount:    mount,
			KeyName:  keyID,
			Token:    strings.TrimSpace(cfg.Token),
			Client:   client,
		}, nil
	case KMSProviderHTTPKMS:
		return &HTTPKMSWrapper{
			Endpoint: endpoint,
			KeyName:  keyID,
			Token:    strings.TrimSpace(cfg.Token),
			Client:   client,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported KMS provider %q", prov)
	}
}

func newKMSHTTPClient(caCert string) (*http.Client, error) {
	tr := &http.Transport{
		TLSHandshakeTimeout: 5 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
	caCert = strings.TrimSpace(caCert)
	if caCert != "" {
		var pemBytes []byte
		if strings.Contains(caCert, "-----BEGIN CERTIFICATE-----") {
			pemBytes = []byte(caCert)
		} else {
			var err error
			pemBytes, err = os.ReadFile(caCert)
			if err != nil {
				return nil, fmt.Errorf("read %s %q: %w", EnvKMSCACert, caCert, err)
			}
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("%s contains no valid PEM certificate", EnvKMSCACert)
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	return &http.Client{Timeout: DefaultKMSTimeout, Transport: tr}, nil
}

// VaultTransitWrapper wraps and unwraps DEKs through HashiCorp Vault's Transit Secrets Engine.
type VaultTransitWrapper struct {
	Endpoint string
	Mount    string
	KeyName  string
	Token    string
	Client   *http.Client
}

func (w *VaultTransitWrapper) Provider() KMSProvider { return KMSProviderVaultTransit }
func (w *VaultTransitWrapper) KeyID() string         { return w.KeyName }

func (w *VaultTransitWrapper) WrapDEK(ctx context.Context, dek []byte) ([]byte, error) {
	if len(dek) != 32 {
		return nil, fmt.Errorf("DEK must be 32 bytes, got %d", len(dek))
	}
	u := fmt.Sprintf("%s/v1/%s/encrypt/%s", strings.TrimRight(w.Endpoint, "/"), url.PathEscape(w.Mount), url.PathEscape(w.KeyName))
	payload := map[string]string{"plaintext": base64.StdEncoding.EncodeToString(dek)}
	var out struct {
		Data struct {
			Ciphertext string `json:"ciphertext"`
		} `json:"data"`
	}
	if err := doKMSJSON(ctx, w.Client, u, "X-Vault-Token", w.Token, payload, &out); err != nil {
		return nil, fmt.Errorf("vault transit wrap: %w", err)
	}
	if strings.TrimSpace(out.Data.Ciphertext) == "" {
		return nil, errors.New("vault transit wrap: empty ciphertext returned")
	}
	return []byte(out.Data.Ciphertext), nil
}

func (w *VaultTransitWrapper) UnwrapDEK(ctx context.Context, wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 {
		return nil, errors.New("vault transit unwrap: empty wrapped DEK")
	}
	u := fmt.Sprintf("%s/v1/%s/decrypt/%s", strings.TrimRight(w.Endpoint, "/"), url.PathEscape(w.Mount), url.PathEscape(w.KeyName))
	payload := map[string]string{"ciphertext": string(wrapped)}
	var out struct {
		Data struct {
			Plaintext string `json:"plaintext"`
		} `json:"data"`
	}
	if err := doKMSJSON(ctx, w.Client, u, "X-Vault-Token", w.Token, payload, &out); err != nil {
		return nil, fmt.Errorf("vault transit unwrap: %w", err)
	}
	dek, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out.Data.Plaintext))
	if err != nil {
		return nil, fmt.Errorf("vault transit unwrap: decode plaintext: %w", err)
	}
	if len(dek) != 32 {
		return nil, fmt.Errorf("vault transit unwrap: expected 32-byte DEK, got %d", len(dek))
	}
	return dek, nil
}

// HTTPKMSWrapper speaks the standard / domestic Hardware HSM HTTP proxy gateway contract:
//   - POST {endpoint}/v1/wrap   {"keyId", "plaintext": "<base64>"} -> {"wrappedKey": "<opaque>"}
//   - POST {endpoint}/v1/unwrap {"keyId", "wrappedKey": "<opaque>"} -> {"plaintext": "<base64>"}
type HTTPKMSWrapper struct {
	Endpoint string
	KeyName  string
	Token    string
	Client   *http.Client
}

func (w *HTTPKMSWrapper) Provider() KMSProvider { return KMSProviderHTTPKMS }
func (w *HTTPKMSWrapper) KeyID() string         { return w.KeyName }

func (w *HTTPKMSWrapper) WrapDEK(ctx context.Context, dek []byte) ([]byte, error) {
	if len(dek) != 32 {
		return nil, fmt.Errorf("DEK must be 32 bytes, got %d", len(dek))
	}
	u := strings.TrimRight(w.Endpoint, "/") + "/v1/wrap"
	payload := map[string]string{
		"keyId":     w.KeyName,
		"plaintext": base64.StdEncoding.EncodeToString(dek),
	}
	authVal := ""
	if w.Token != "" {
		authVal = "Bearer " + w.Token
	}
	var out struct {
		WrappedKey string `json:"wrappedKey"`
	}
	if err := doKMSJSON(ctx, w.Client, u, "Authorization", authVal, payload, &out); err != nil {
		return nil, fmt.Errorf("http kms wrap: %w", err)
	}
	if strings.TrimSpace(out.WrappedKey) == "" {
		return nil, errors.New("http kms wrap: empty wrappedKey returned")
	}
	return []byte(out.WrappedKey), nil
}

func (w *HTTPKMSWrapper) UnwrapDEK(ctx context.Context, wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 {
		return nil, errors.New("http kms unwrap: empty wrapped DEK")
	}
	u := strings.TrimRight(w.Endpoint, "/") + "/v1/unwrap"
	payload := map[string]string{
		"keyId":      w.KeyName,
		"wrappedKey": string(wrapped),
	}
	authVal := ""
	if w.Token != "" {
		authVal = "Bearer " + w.Token
	}
	var out struct {
		Plaintext string `json:"plaintext"`
	}
	if err := doKMSJSON(ctx, w.Client, u, "Authorization", authVal, payload, &out); err != nil {
		return nil, fmt.Errorf("http kms unwrap: %w", err)
	}
	dek, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out.Plaintext))
	if err != nil {
		return nil, fmt.Errorf("http kms unwrap: decode plaintext: %w", err)
	}
	if len(dek) != 32 {
		return nil, fmt.Errorf("http kms unwrap: expected 32-byte DEK, got %d", len(dek))
	}
	return dek, nil
}

func doKMSJSON(ctx context.Context, client *http.Client, endpoint, authHeader, authValue string, body any, dst any) error {
	if client == nil {
		client = &http.Client{Timeout: DefaultKMSTimeout}
	}
	rawBody, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if authHeader != "" && authValue != "" {
		req.Header.Set(authHeader, authValue)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(respBytes))
		if len(snippet) > 240 {
			snippet = snippet[:240] + "..."
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
	}
	return json.Unmarshal(respBytes, dst)
}

// IsEnvelopeBlob reports whether raw carries the kms1: envelope ciphertext header.
func IsEnvelopeBlob(raw []byte) bool {
	return bytes.HasPrefix(raw, PrefixKMS)
}

func parseEnvelopeHeader(raw []byte) (wrappedDEK, inner []byte, err error) {
	if !IsEnvelopeBlob(raw) {
		return nil, nil, errors.New("ciphertext does not have kms1: envelope prefix")
	}
	rest := raw[len(PrefixKMS):]
	sep := bytes.IndexByte(rest, ':')
	if sep <= 0 || sep+1 >= len(rest) {
		return nil, nil, errors.New("malformed kms1: envelope header")
	}
	b64Wrapped := string(rest[:sep])
	wrappedDEK, err = base64.RawURLEncoding.DecodeString(b64Wrapped)
	if err != nil || len(wrappedDEK) == 0 {
		return nil, nil, fmt.Errorf("decode kms1 wrapped DEK: %w", err)
	}
	return wrappedDEK, rest[sep+1:], nil
}

// SealEnvelopeBlob generates a fresh random 32-byte DEK, wraps it with wrapper, encrypts plaintext
// locally under profile (v1: AES-256-GCM or gm1: SM4-GCM), and encodes:
//
//	kms1:<b64url(wrappedDEK)>:<v1|gm1>:<nonce+ct>
func SealEnvelopeBlob(ctx context.Context, wrapper KeyWrapper, profile Profile, plaintext []byte) ([]byte, error) {
	if wrapper == nil {
		return nil, errors.New("KMS KeyWrapper is required for envelope encryption")
	}
	if profile == "" {
		profile = ProfileStandard
	}
	dek := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return nil, fmt.Errorf("generate DEK: %w", err)
	}
	defer clear(dek)

	wrapped, err := wrapper.WrapDEK(ctx, dek)
	if err != nil {
		return nil, err
	}
	inner, err := SealBlob(profile, dek, plaintext)
	if err != nil {
		return nil, err
	}
	b64 := base64.RawURLEncoding.EncodeToString(wrapped)
	out := make([]byte, 0, len(PrefixKMS)+len(b64)+1+len(inner))
	out = append(out, PrefixKMS...)
	out = append(out, b64...)
	out = append(out, ':')
	out = append(out, inner...)
	return out, nil
}

// OpenEnvelopeBlob unwraps the per-record DEK via wrapper and decrypts the inner v1:/gm1: blob.
// Fails closed if wrapper is nil or unreachable.
func OpenEnvelopeBlob(ctx context.Context, wrapper KeyWrapper, active Profile, blob []byte) (plaintext []byte, profileMismatch bool, detected Profile, err error) {
	if wrapper == nil {
		return nil, false, ProfileStandard, errors.New("cannot decrypt kms1: envelope ciphertext without configured KMS provider")
	}
	if active == "" {
		active = ProfileStandard
	}
	wrapped, inner, err := parseEnvelopeHeader(blob)
	if err != nil {
		return nil, false, ProfileStandard, err
	}
	dek, err := wrapper.UnwrapDEK(ctx, wrapped)
	if err != nil {
		return nil, false, ProfileStandard, err
	}
	defer clear(dek)

	pt, usedLegacy, det, err := OpenBlobWithKeyring(active, dek, nil, inner)
	if err != nil {
		return nil, false, det, err
	}
	return pt, usedLegacy, det, nil
}

// SealEnvelopeSplit encrypts plaintext with a fresh KMS-wrapped 32-byte DEK, returning
// ciphertext formatted as `kms1:<b64url(wrappedDEK)>:<v1|gm1>:<ct>` and a separate 12-byte nonce
// compatible with oms.tenant_secret(ciphertext, nonce).
func SealEnvelopeSplit(ctx context.Context, wrapper KeyWrapper, profile Profile, plaintext []byte) (ciphertext, nonce []byte, err error) {
	if wrapper == nil {
		return nil, nil, errors.New("KMS KeyWrapper is required for envelope encryption")
	}
	if profile == "" {
		profile = ProfileStandard
	}
	dek := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return nil, nil, fmt.Errorf("generate DEK: %w", err)
	}
	defer clear(dek)

	wrapped, err := wrapper.WrapDEK(ctx, dek)
	if err != nil {
		return nil, nil, err
	}
	innerCT, nonce, err := SealSplit(profile, dek, plaintext)
	if err != nil {
		return nil, nil, err
	}
	b64 := base64.RawURLEncoding.EncodeToString(wrapped)
	ciphertext = make([]byte, 0, len(PrefixKMS)+len(b64)+1+len(innerCT))
	ciphertext = append(ciphertext, PrefixKMS...)
	ciphertext = append(ciphertext, b64...)
	ciphertext = append(ciphertext, ':')
	ciphertext = append(ciphertext, innerCT...)
	return ciphertext, nonce, nil
}

// OpenEnvelopeSplit unwraps the per-record DEK via wrapper and decrypts a kms1: split (ciphertext, nonce) pair.
func OpenEnvelopeSplit(ctx context.Context, wrapper KeyWrapper, active Profile, ciphertext, nonce []byte) (plaintext []byte, profileMismatch bool, detected Profile, err error) {
	if wrapper == nil {
		return nil, false, ProfileStandard, errors.New("cannot decrypt kms1: envelope secret without configured KMS provider")
	}
	if active == "" {
		active = ProfileStandard
	}
	wrapped, innerCT, err := parseEnvelopeHeader(ciphertext)
	if err != nil {
		return nil, false, ProfileStandard, err
	}
	dek, err := wrapper.UnwrapDEK(ctx, wrapped)
	if err != nil {
		return nil, false, ProfileStandard, err
	}
	defer clear(dek)

	pt, usedLegacy, det, err := OpenSplitWithKeyring(active, dek, nil, innerCT, nonce)
	if err != nil {
		return nil, false, det, err
	}
	return pt, usedLegacy, det, nil
}
