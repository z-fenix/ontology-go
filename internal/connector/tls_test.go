package connector

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type mapSecretProvider struct {
	global map[string]string
	org    map[string]map[string]string
}

func (m *mapSecretProvider) Secret(ctx context.Context, ref string) (string, error) {
	if v, ok := m.global[ref]; ok {
		return v, nil
	}
	return "", errors.New("secret not found: " + ref)
}

func (m *mapSecretProvider) OrganizationSecret(ctx context.Context, ref string) (string, error) {
	name, ok := strings.CutPrefix(strings.TrimSpace(ref), "vault://")
	if !ok {
		return "", errors.New("not org secret: " + ref)
	}
	org := tenant.OrgFrom(ctx)
	if byOrg := m.org[org]; byOrg != nil {
		if v, ok := byOrg[name]; ok {
			return v, nil
		}
	}
	return "", errors.New("org secret not found: " + org + "/" + name)
}

func generateTestMTLSBundle(t *testing.T) (caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM string) {
	t.Helper()
	now := time.Now().Add(-time.Minute)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Ontology Test CA"},
		NotBefore:             now,
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))

	issue := func(serial int64, cn string, isServer bool) (string, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now,
			NotAfter:     now.Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
		}
		if isServer {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
			tmpl.DNSNames = []string{"localhost"}
		} else {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kDER, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kDER}))
	}

	srvCertPEM, srvKeyPEM = issue(2, "127.0.0.1", true)
	cliCertPEM, cliKeyPEM = issue(3, "ontology-connector-client", false)
	return
}

func TestConnectorMTLSHandshakeAndPerOrgSecretIsolation(t *testing.T) {
	caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM := generateTestMTLSBundle(t)

	srvCert, err := tls.X509KeyPair([]byte(srvCertPEM), []byte(srvKeyPEM))
	if err != nil {
		t.Fatal(err)
	}
	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM([]byte(caPEM))

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "client cert required", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("mtls-ok:" + r.TLS.PeerCertificates[0].Subject.CommonName))
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{srvCert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	secrets := &mapSecretProvider{
		global: map[string]string{
			"vault://global_ca":   caPEM,
			"vault://global_cert": cliCertPEM,
			"vault://global_key":  cliKeyPEM,
		},
		org: map[string]map[string]string{
			"org-a": {
				"org_a_ca":   caPEM,
				"org_a_cert": cliCertPEM,
				"org_a_key":  cliKeyPEM,
			},
		},
	}
	addr := Addresses{Secrets: secrets}

	// 1. Default org resolves TLS credentials and completes strict mTLS handshake.
	tlsSpec := &spec.TLSSpec{
		CACertSecretRef:     "vault://global_ca",
		ClientCertSecretRef: "vault://global_cert",
		ClientKeySecretRef:  "vault://global_key",
	}
	cl, err := addr.HTTPClientWithTLS(context.Background(), spec.Connector{TLS: tlsSpec}, &http.Client{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("HTTPClientWithTLS default org: %v", err)
	}
	resp, err := cl.Get(srv.URL)
	if err != nil {
		t.Fatalf("mTLS request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "mtls-ok:ontology-connector-client" {
		t.Fatalf("unexpected mTLS response: %d %q", resp.StatusCode, string(body))
	}

	// 2. Non-default org MUST NOT fall back to deployment/global certs when using non-org secret.
	orgBCtx := tenant.WithOrg(context.Background(), "org-b")
	if _, err := addr.TLSConfig(orgBCtx, tlsSpec); err == nil {
		t.Fatal("expected non-default org-b to be refused access to global TLS secrets")
	}

	// 3. Non-default org-a with its own vault:// secrets succeeds.
	orgACtx := tenant.WithOrg(context.Background(), "org-a")
	orgATLS := &spec.TLSSpec{
		CACertSecretRef:     "vault://org_a_ca",
		ClientCertSecretRef: "vault://org_a_cert",
		ClientKeySecretRef:  "vault://org_a_key",
	}
	clA, err := addr.HTTPClientWithTLS(orgACtx, spec.Connector{TLS: orgATLS}, &http.Client{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("HTTPClientWithTLS org-a: %v", err)
	}
	respA, err := clA.Get(srv.URL)
	if err != nil {
		t.Fatalf("org-a mTLS request failed: %v", err)
	}
	bodyA, _ := io.ReadAll(respA.Body)
	respA.Body.Close()
	if !strings.Contains(string(bodyA), "mtls-ok:") {
		t.Fatalf("unexpected org-a response: %q", string(bodyA))
	}
}
