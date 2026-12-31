package connector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// BuildTLSConfig constructs a *tls.Config (minimum TLS 1.2) from optional PEM-encoded CA bundle
// and client certificate/key material.
func BuildTLSConfig(caPEM, clientCertPEM, clientKeyPEM string) (*tls.Config, error) {
	caPEM = strings.TrimSpace(caPEM)
	clientCertPEM = strings.TrimSpace(clientCertPEM)
	clientKeyPEM = strings.TrimSpace(clientKeyPEM)
	if caPEM == "" && clientCertPEM == "" && clientKeyPEM == "" {
		return nil, nil
	}
	if (clientCertPEM == "") != (clientKeyPEM == "") {
		return nil, fmt.Errorf("mTLS requires both client certificate and client key PEM")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(caPEM)) {
			return nil, fmt.Errorf("invalid CA certificate PEM")
		}
		cfg.RootCAs = pool
	}
	if clientCertPEM != "" {
		cert, err := tls.X509KeyPair([]byte(clientCertPEM), []byte(clientKeyPEM))
		if err != nil {
			return nil, fmt.Errorf("invalid mTLS client certificate/key pair: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// TLSConfig resolves a connector's custom CA / mTLS certificate bundle strictly from the active
// organization's isolated secret store (non-default organizations never fall back to deployment
// or host certificates).
func (a Addresses) TLSConfig(ctx context.Context, tlsSpec *spec.TLSSpec) (*tls.Config, error) {
	if tlsSpec == nil {
		return nil, nil
	}
	caRef := strings.TrimSpace(tlsSpec.CACertSecretRef)
	certRef := strings.TrimSpace(tlsSpec.ClientCertSecretRef)
	keyRef := strings.TrimSpace(tlsSpec.ClientKeySecretRef)
	if caRef == "" && certRef == "" && keyRef == "" {
		return nil, nil
	}
	if (certRef == "") != (keyRef == "") {
		return nil, &Error{Reason: "invalid tls config: clientCertSecretRef and clientKeySecretRef must be provided together"}
	}
	resolve := func(field, ref string) (string, error) {
		if ref == "" {
			return "", nil
		}
		if tenant.OrgFrom(ctx) != tenant.DefaultOrgID {
			return a.ownSecret(ctx, "has no TLS credentials", field, ref)
		}
		if a.Secrets == nil {
			return "", &Error{Reason: fmt.Sprintf("has no TLS credentials: secret provider unavailable for %s", field)}
		}
		val, err := a.Secrets.Secret(ctx, ref)
		if err != nil {
			return "", &Error{Reason: fmt.Sprintf("has no TLS credentials: %s cannot be resolved", field), cause: err}
		}
		if strings.TrimSpace(val) == "" {
			return "", &Error{Reason: fmt.Sprintf("has no TLS credentials: %s is empty", field)}
		}
		return val, nil
	}
	caPEM, err := resolve("tls.caCertSecretRef", caRef)
	if err != nil {
		return nil, err
	}
	certPEM, err := resolve("tls.clientCertSecretRef", certRef)
	if err != nil {
		return nil, err
	}
	keyPEM, err := resolve("tls.clientKeySecretRef", keyRef)
	if err != nil {
		return nil, err
	}
	cfg, err := BuildTLSConfig(caPEM, certPEM, keyPEM)
	if err != nil {
		return nil, &Error{Reason: "has invalid TLS certificate material", cause: err}
	}
	return cfg, nil
}

// HTTPClientWithTLS returns an HTTP client enforcing both tenant egress policy and optional
// per-organization mTLS / custom CA verification for conn.
func (a Addresses) HTTPClientWithTLS(ctx context.Context, conn spec.Connector, deployment *http.Client) (*http.Client, error) {
	base := a.Client(ctx, deployment)
	if base == nil {
		base = &http.Client{}
	}
	if conn.TLS == nil {
		return base, nil
	}
	tlsCfg, err := a.TLSConfig(ctx, conn.TLS)
	if err != nil || tlsCfg == nil {
		return base, err
	}
	return CloneHTTPClientWithTLS(base, tlsCfg), nil
}

// CloneHTTPClientWithTLS clones base and attaches tlsCfg onto a cloned *http.Transport without
// mutating shared transports or stripping egress dialers.
func CloneHTTPClientWithTLS(base *http.Client, tlsCfg *tls.Config) *http.Client {
	if base == nil {
		base = &http.Client{}
	}
	out := *base
	if tlsCfg == nil {
		return &out
	}
	if tr, ok := base.Transport.(*http.Transport); ok && tr != nil {
		cl := tr.Clone()
		cl.TLSClientConfig = tlsCfg
		out.Transport = cl
		return &out
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	out.Transport = tr
	return &out
}
