package webhook

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type stubSecrets struct {
	vals       map[string]string
	orgVals    map[string]map[string]string
	lookupHits atomic.Int32
}

func (s *stubSecrets) Secret(_ context.Context, ref string) (string, error) {
	s.lookupHits.Add(1)
	if v, ok := s.vals[ref]; ok {
		return v, nil
	}
	return "", errors.New("missing secret " + ref)
}

func (s *stubSecrets) OwnSecret(ctx context.Context, name string) (string, error) {
	s.lookupHits.Add(1)
	org := tenant.OrgFrom(ctx)
	if m := s.orgVals[org]; m != nil {
		if v, ok := m[name]; ok {
			return v, nil
		}
	}
	return "", errors.New("missing org secret " + org + "/" + name)
}

type denyEgress struct {
	denyPrefix string
}

func (d denyEgress) AllowURL(_ context.Context, rawURL string) error {
	if d.denyPrefix != "" && len(rawURL) >= len(d.denyPrefix) && rawURL[:len(d.denyPrefix)] == d.denyPrefix {
		return errors.New("egress blocked: " + rawURL)
	}
	return nil
}

func (d denyEgress) Client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

func genWebhookMTLS(t *testing.T) (caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM string) {
	t.Helper()
	now := time.Now().Add(-time.Minute)
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(11),
		Subject:               pkix.Name{CommonName: "Webhook Test CA"},
		NotBefore:             now,
		NotAfter:              now.Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))

	issue := func(serial int64, cn string, server bool) (string, string) {
		k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now,
			NotAfter:     now.Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
		}
		if server {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		} else {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kDER, _ := x509.MarshalECPrivateKey(k)
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kDER}))
	}
	srvCertPEM, srvKeyPEM = issue(12, "127.0.0.1", true)
	cliCertPEM, cliKeyPEM = issue(13, "webhook-mtls-client", false)
	return
}

func TestWebhookMTLSAndInlineOAuth2CachingAndEgressPrecheck(t *testing.T) {
	caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM := genWebhookMTLS(t)
	srvCert, err := tls.X509KeyPair([]byte(srvCertPEM), []byte(srvKeyPEM))
	if err != nil {
		t.Fatal(err)
	}
	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM([]byte(caPEM))

	var tokenCalls atomic.Int32
	var receivedAuth atomic.Value
	var receivedCN atomic.Value

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "missing client cert", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/oauth/token" {
			n := tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-cached-" + string(rune('0'+n)),
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
			return
		}
		receivedAuth.Store(r.Header.Get("Authorization"))
		receivedCN.Store(r.TLS.PeerCertificates[0].Subject.CommonName)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{srvCert},
		ClientCAs:    caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	sec := &stubSecrets{
		vals: map[string]string{
			"vault://wh_ca":   caPEM,
			"vault://wh_cert": cliCertPEM,
			"vault://wh_key":  cliKeyPEM,
			"vault://wh_cid":  "client-1",
			"vault://wh_csec": "secret-1",
		},
	}
	exec := NewExecutor(sec, []string{"127.0.0.1", "localhost"})

	req := Request{
		Name:   "erp_mtls_oauth",
		Method: http.MethodPost,
		URL:    srv.URL + "/hook",
		Body:   map[string]any{"event": "ping"},
		Auth: spec.WebhookAuth{
			Type: "oauth2",
			OAuth2: &spec.ConnectorOAuth2{
				TokenURL:        srv.URL + "/oauth/token",
				ClientID:        "client-1",
				ClientSecretRef: "vault://wh_csec",
				Scope:           "write",
			},
		},
		TLS: &spec.TLSSpec{
			CACertSecretRef:     "vault://wh_ca",
			ClientCertSecretRef: "vault://wh_cert",
			ClientKeySecretRef:  "vault://wh_key",
		},
	}

	if _, err := exec.Do(context.Background(), req, "idem-1"); err != nil {
		t.Fatalf("first mTLS+OAuth2 call failed: %v", err)
	}
	if _, err := exec.Do(context.Background(), req, "idem-2"); err != nil {
		t.Fatalf("second mTLS+OAuth2 call failed: %v", err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected OAuth2 token cached across calls (1 exchange), got %d", tokenCalls.Load())
	}
	if got, _ := receivedAuth.Load().(string); got != "Bearer tok-cached-1" {
		t.Fatalf("unexpected Authorization header: %q", got)
	}
	if cn, _ := receivedCN.Load().(string); cn != "webhook-mtls-client" {
		t.Fatalf("unexpected mTLS client cert CN: %q", cn)
	}

	// Egress block MUST refuse BEFORE touching secret store.
	sec2 := &stubSecrets{vals: sec.vals}
	execBlocked := NewExecutor(sec2, nil)
	execBlocked.Egress = denyEgress{denyPrefix: srv.URL}
	if _, err := execBlocked.Do(context.Background(), req, "idem-3"); err == nil {
		t.Fatal("expected egress denial")
	}
	if sec2.lookupHits.Load() != 0 {
		t.Fatalf("expected 0 secret lookups when egress blocks URL, got %d", sec2.lookupHits.Load())
	}
}
