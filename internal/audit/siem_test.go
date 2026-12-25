package audit_test

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

func generateSelfSignedLoopbackTLS(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return tlsCert, string(certPEM)
}

// organizationVault holds the secrets of organizations by organization and reference.
type organizationVault map[string]map[string]string

func (v organizationVault) OrganizationSecretSince(ctx context.Context, ref, _ string) (secret, version string, err error) {
	if secret, ok := v[tenant.OrgFrom(ctx)][ref]; ok {
		return secret, "1", nil
	}
	return "", "", secrets.ErrNotFound
}

// tlsServer serves h on 127.0.0.1 with a certificate that also names localhost, and returns the CA to trust.
func tlsServer(t *testing.T, h http.HandlerFunc) (srv *httptest.Server, caPEM string) {
	t.Helper()
	cert, caPEM := generateSelfSignedLoopbackTLS(t)
	srv = httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, caPEM
}

func byLocalhost(rawURL string) string { return strings.Replace(rawURL, "127.0.0.1", "localhost", 1) }

func hostOf(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func wantEgressDenied(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the delivery was not refused")
	}
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusForbidden || ae.Code != "EGRESS_DENIED" {
		t.Fatalf("got status=%d code=%q (%v), want 403 EGRESS_DENIED", ae.HTTPStatus, ae.Code, err)
	}
}

func TestSIEMWebhookHMACSHA256AndSM3AndEgressGuard(t *testing.T) {
	var gotBody []byte
	var gotAlg, gotSig256, gotSigSM3, gotAuth string
	srv, caPEM := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotAlg = r.Header.Get("X-Ontology-Signature-Alg")
		gotSig256 = r.Header.Get("X-Ontology-Signature-256")
		gotSigSM3 = r.Header.Get("X-Ontology-Signature-SM3")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	})

	ev := audit.SIEMEvent{
		Table:     audit.TableIAMAuditLog,
		ID:        "101",
		OrgID:     "default",
		Timestamp: time.Now().UTC(),
		Actor:     "alice",
		Action:    "role.grant",
		Target:    "role/admin",
		Outcome:   "SUCCESS",
		HashAlg:   ontocrypto.HashAlgSM3,
		EntryHash: "abc123",
	}

	// 1. Egress policy denies unallowlisted webhook host.
	blockedMgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil)}
	_, err := blockedMgr.DeliverEvents(context.Background(), &audit.SIEMSink{
		ID:       "siem_1",
		OrgID:    "default",
		Kind:     audit.SIEMKindWebhook,
		Endpoint: srv.URL,
		HMACAlg:  ontocrypto.HashAlgSHA256,
	}, audit.TableIAMAuditLog, []audit.SIEMEvent{ev})
	wantEgressDenied(t, err)

	// 2. Allowlisted webhook delivers valid HMAC-SHA256 and HMAC-SM3 signatures.
	mgr := &audit.SIEMManager{
		Egress:  secrets.NewEgressStore(nil, hostOf(t, srv.URL)),
		Secrets: organizationVault{"default": {"vault://soc/hec": "siem-shared-secret"}},
	}
	for _, alg := range []string{ontocrypto.HashAlgSHA256, ontocrypto.HashAlgSM3} {
		gotAlg, gotSig256, gotSigSM3, gotAuth = "", "", "", ""
		code, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID:            "siem_wh",
			OrgID:         "default",
			Kind:          audit.SIEMKindWebhook,
			Endpoint:      srv.URL,
			AuthSecretRef: "vault://soc/hec",
			TLSCAPem:      caPEM,
			HMACAlg:       alg,
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{ev})
		if err != nil || code != http.StatusAccepted {
			t.Fatalf("DeliverEvents(%s): code=%d err=%v", alg, code, err)
		}
		if gotAlg != alg || gotAuth != "Bearer siem-shared-secret" {
			t.Fatalf("unexpected headers for %s: alg=%q auth=%q", alg, gotAlg, gotAuth)
		}
		want := audit.ComputeSIEMHMAC(alg, []byte("siem-shared-secret"), gotBody)
		if alg == ontocrypto.HashAlgSM3 {
			if gotSigSM3 != "sm3="+want {
				t.Errorf("X-Ontology-Signature-SM3 = %q, want sm3=%s", gotSigSM3, want)
			}
		} else {
			if gotSig256 != "sha256="+want {
				t.Errorf("X-Ontology-Signature-256 = %q, want sha256=%s", gotSig256, want)
			}
		}
		var payload struct {
			Count  int               `json:"count"`
			Events []audit.SIEMEvent `json:"events"`
		}
		if err := json.Unmarshal(gotBody, &payload); err != nil || payload.Count != 1 || len(payload.Events) != 1 {
			t.Fatalf("unexpected webhook JSON body: %s", string(gotBody))
		}
	}
}

func TestSIEMSyslogTLSOverRFC5424(t *testing.T) {
	tlsCert, caPEM := generateSelfSignedLoopbackTLS(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{tlsCert},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	received := make(chan string, 2)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		rd := bufio.NewReader(conn)
		lenPrefix, err := rd.ReadString(' ')
		if err != nil {
			return
		}
		n, err := strconv.Atoi(strings.TrimSpace(lenPrefix))
		if err != nil || n <= 0 {
			return
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(rd, buf); err == nil {
			received <- string(buf)
		}
	}()

	addr := ln.Addr().String()
	mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, addr)}
	ev := audit.SIEMEvent{
		Table:     audit.TableReadAuditLog,
		ID:        "rd_001",
		OrgID:     "default",
		Timestamp: time.Now().UTC(),
		Actor:     "alice",
		Action:    "search",
		Target:    "mro/Aircraft/9V-SKA",
		Outcome:   "ALLOWED",
		HashAlg:   ontocrypto.HashAlgSHA256,
		EntryHash: "deadbeef",
	}

	if _, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
		ID:       "siem_tls",
		OrgID:    "default",
		Kind:     audit.SIEMKindSyslogTLS,
		Endpoint: "tls://" + addr,
		TLSCAPem: caPEM,
		HMACAlg:  ontocrypto.HashAlgSHA256,
	}, audit.TableReadAuditLog, []audit.SIEMEvent{ev}); err != nil {
		t.Fatalf("DeliverEvents(SYSLOG_TLS): %v", err)
	}

	select {
	case msg := <-received:
		if !strings.HasPrefix(msg, "<134>1 ") ||
			!strings.Contains(msg, "ontology-platform audit.read_log - rd_001") ||
			!strings.Contains(msg, `[onto@58291 org="default" actor="alice" action="search"`) {
			t.Fatalf("unexpected RFC 5424 Syslog message: %s", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RFC 5424 Syslog TLS frame")
	}
}

var auditEvent = audit.SIEMEvent{Table: audit.TableIAMAuditLog, ID: "1", OrgID: "acme", Action: "role.grant"}

func TestSIEMSecretsComeOnlyFromTheVaultOfTheOrganization(t *testing.T) {
	t.Setenv("ONTO_SECRETS_MASTER_KEY_FOR_TEST", "deployment-secret")
	requests := 0
	srv, caPEM := tlsServer(t, func(http.ResponseWriter, *http.Request) { requests++ })
	mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL)), Secrets: &secrets.Provider{}}
	for _, ref := range []string{"env://ONTO_SECRETS_MASTER_KEY_FOR_TEST", "secret://hec", "plain-text"} {
		_, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM, AuthSecretRef: ref,
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		if err == nil || requests != 0 {
			t.Errorf("%s: err = %v, requests = %d; want an error and no request", ref, err, requests)
		}
	}
}

func TestSIEMSinkIsNotSavedWithAnUnsafeSecretOrEndpoint(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://127.0.0.1:1/none?connect_timeout=1") // never reached
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	mgr := &audit.SIEMManager{Pool: pool}
	valid := audit.UpsertSIEMSinkRequest{Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: "https://siem.example.com/in"}
	for _, tc := range []struct{ endpoint, ref, code string }{
		{"https://hec:s3cr3t-t0ken@siem.example.com/in", "", "SIEM_ENDPOINT_HAS_CREDENTIALS"},
		{"https://hec:s3cr3t-t0ken@siem.example.com/in", "vault://soc/hec", "SIEM_ENDPOINT_HAS_CREDENTIALS"},
		{"https://s3cr3t-t0ken@siem.example.com", "", "SIEM_ENDPOINT_HAS_CREDENTIALS"},
		{"http://hec:s3cr3t-t0ken@siem.example.com", "", "SIEM_ENDPOINT_HAS_CREDENTIALS"},
		{"tls://hec:s3cr3t-t0ken@siem.example.com:6514", "", "SIEM_ENDPOINT_HAS_CREDENTIALS"},
		{"s3cr3t-t0ken@siem.example.com:6514", "", "SIEM_ENDPOINT_HAS_CREDENTIALS"},
		{valid.Endpoint, "env://ONTO_DB_DSN", "SIEM_SECRET_REF_UNSUPPORTED"},
		{valid.Endpoint, "secret://hec", "SIEM_SECRET_REF_UNSUPPORTED"},
		{valid.Endpoint, "s3cr3t-t0ken", "SIEM_SECRET_REF_UNSUPPORTED"},
		{valid.Endpoint, "vault://", "SIEM_SECRET_REF_UNSUPPORTED"},
		{valid.Endpoint, "vault://not a name", "SIEM_SECRET_REF_UNSUPPORTED"},
		{"http://siem.example.com/in", "", "SIEM_ENDPOINT_NOT_HTTPS"},
		{"http://127.0.0.1:8080/in", "", "SIEM_ENDPOINT_NOT_HTTPS"},
	} {
		req := valid
		req.Endpoint, req.AuthSecretRef = tc.endpoint, tc.ref
		if strings.HasSuffix(tc.endpoint, ":6514") {
			req.Kind = audit.SIEMKindSyslogTLS
		}
		_, createErr := mgr.CreateSink(context.Background(), req)
		_, _, updateErr := mgr.UpdateSink(context.Background(), "siem_1", req)
		for op, err := range map[string]error{"create": createErr, "update": updateErr} {
			ae := apperr.As(err)
			if ae.HTTPStatus != http.StatusBadRequest || ae.Code != tc.code {
				t.Errorf("%s with %s %q: status=%d code=%q, want 400 %s", op, tc.endpoint, tc.ref, ae.HTTPStatus, ae.Code, tc.code)
			}
			if strings.Contains(ae.Message, "s3cr3t-t0ken") {
				t.Errorf("%s: the message repeats the secret: %s", op, ae.Message)
			}
		}
	}
}

func TestSIEMSinkIsNotSavedWithAnUnusableAuthType(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://127.0.0.1:1/none?connect_timeout=1") // never reached
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	mgr := &audit.SIEMManager{Pool: pool}
	for name, req := range map[string]audit.UpsertSIEMSinkRequest{
		"unknown":              {Kind: audit.SIEMKindWebhook, Endpoint: "https://siem.example.com", AuthSecretRef: "vault://soc/hec", AuthType: "DIGEST"},
		"basic without secret": {Kind: audit.SIEMKindWebhook, Endpoint: "https://siem.example.com", AuthType: audit.SIEMAuthBasic},
		"basic for syslog":     {Kind: audit.SIEMKindSyslogTLS, Endpoint: "siem.example.com:6514", AuthSecretRef: "vault://soc/hec", AuthType: audit.SIEMAuthBasic},
	} {
		req.Name = "soc"
		_, err := mgr.CreateSink(context.Background(), req)
		if ae := apperr.As(err); ae.HTTPStatus != http.StatusBadRequest || ae.Code != "INVALID_SIEM_SINK" {
			t.Errorf("%s: status=%d code=%q, want 400 INVALID_SIEM_SINK", name, ae.HTTPStatus, ae.Code)
		}
	}
}

func TestSIEMWebhookPresentsTheSecretAsTheSinkAsks(t *testing.T) {
	var got http.Header
	srv, caPEM := tlsServer(t, func(_ http.ResponseWriter, r *http.Request) { got = r.Header })
	mgr := &audit.SIEMManager{
		Egress:  secrets.NewEgressStore(nil, hostOf(t, srv.URL)),
		Secrets: organizationVault{"acme": {"vault://soc/hec": "hec:pass:word", "vault://soc/token": "t0ken"}},
	}
	for _, tc := range []struct{ authType, ref, want string }{
		{"", "vault://soc/token", "Bearer t0ken"},
		{audit.SIEMAuthBearer, "vault://soc/token", "Bearer t0ken"},
		{audit.SIEMAuthBasic, "vault://soc/hec", "Basic " + base64.StdEncoding.EncodeToString([]byte("hec:pass:word"))},
		{audit.SIEMAuthBasic, "vault://soc/token", ""}, // not user:password
	} {
		got = nil
		_, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM, AuthSecretRef: tc.ref, AuthType: tc.authType,
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		if tc.want == "" {
			if err == nil || got != nil || strings.Contains(err.Error(), "t0ken") {
				t.Errorf("%s with %s: err = %v, request %v; want an error without the secret and no request", tc.authType, tc.ref, err, got)
			}
			continue
		}
		if err != nil || got.Get("Authorization") != tc.want || !strings.HasPrefix(got.Get("X-Ontology-Signature-256"), "sha256=") {
			t.Errorf("%s with %s: err = %v, headers %v; want a signed request with %q", tc.authType, tc.ref, err, got, tc.want)
		}
	}
}

func TestSIEMWebhookIsNotSentWithAnEmptySecret(t *testing.T) {
	var got http.Header
	srv, caPEM := tlsServer(t, func(_ http.ResponseWriter, r *http.Request) { got = r.Header })
	mgr := &audit.SIEMManager{
		Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL)),
		Secrets: organizationVault{"acme": {
			"vault://empty": "", "vault://blank": " \t\r\n", "vault://no-password": "hec:",
		}},
	}
	deliver := func(authType, ref string) error {
		got = nil
		_, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM, AuthSecretRef: ref, AuthType: authType,
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		return err
	}
	for _, authType := range []string{audit.SIEMAuthBearer, audit.SIEMAuthBasic} {
		for _, ref := range []string{"vault://empty", "vault://blank"} {
			err := deliver(authType, ref)
			if err == nil || apperr.As(err).Code != audit.SIEMFailureSecretMalformed || !strings.Contains(err.Error(), "empty") {
				t.Errorf("%s with %s: %v, want %s that says the secret is empty", authType, ref, err, audit.SIEMFailureSecretMalformed)
			}
			if got != nil {
				t.Errorf("%s with %s: a request was sent with %v", authType, ref, got)
			}
		}
	}

	// A user name without a password is not empty.
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("hec:"))
	if err := deliver(audit.SIEMAuthBasic, "vault://no-password"); err != nil || got.Get("Authorization") != want || got.Get("X-Ontology-Signature-256") == "" {
		t.Errorf("user name without a password: %v, headers %v; want a signed request with %q", err, got, want)
	}
	// A sink without a reference never had a secret, and goes on without one.
	if err := deliver(audit.SIEMAuthBearer, ""); err != nil || got == nil || got.Get("Authorization") != "" || got.Get("X-Ontology-Signature-256") != "" {
		t.Errorf("no reference: %v, headers %v; want a request without authentication and signature", err, got)
	}
}

func TestSIEMWebhookWithCustomCAStaysWithinTheEgressPolicy(t *testing.T) {
	reached := 0
	target, _ := tlsServer(t, func(http.ResponseWriter, *http.Request) { reached++ })
	srv, caPEM := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
			return
		}
		reached++
	})
	// The sink trusts both servers.
	caPEM += string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: target.TLS.Certificates[0].Certificate[0]}))
	for name, tc := range map[string]struct{ allowed, endpoint string }{
		"redirect to a host outside the policy": {hostOf(t, srv.URL), srv.URL + "/redirect"},
		"name that resolves to an internal one": {"*", byLocalhost(srv.URL)},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, tc.allowed)}
			_, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
				ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: tc.endpoint, TLSCAPem: caPEM,
			}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
			wantEgressDenied(t, err)
			if reached != 0 {
				t.Errorf("the events reached a server outside the policy")
			}
		})
	}
}

func TestSIEMWebhookNeverSendsWithoutTLS(t *testing.T) {
	reached := 0
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	defer plain.Close()
	srv, caPEM := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusTemporaryRedirect)
	})
	mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, "127.0.0.1")}
	for endpoint, code := range map[string]string{plain.URL: "SIEM_ENDPOINT_NOT_HTTPS", srv.URL: audit.SIEMFailureReceiver} {
		_, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: endpoint, TLSCAPem: caPEM,
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		if err == nil || apperr.As(err).Code != code || reached != 0 {
			t.Errorf("%s: err = %v, reached = %d; want %s", endpoint, err, reached, code)
		}
	}
}

func TestSIEMWebhookCountsOnlyARedirectThatKeepsTheEvents(t *testing.T) {
	for status, delivered := range map[int]bool{
		http.StatusMovedPermanently:  false,
		http.StatusFound:             false,
		http.StatusSeeOther:          false,
		http.StatusTemporaryRedirect: true,
		http.StatusPermanentRedirect: true,
	} {
		received := 0
		srv, caPEM := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/in" {
				http.Redirect(w, r, "/moved", status)
				return
			}
			// Like a login page, it answers 200 to everything.
			var envelope struct{ Events []audit.SIEMEvent }
			if json.NewDecoder(r.Body).Decode(&envelope) == nil {
				received += len(envelope.Events)
			}
		})
		mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL))}
		code, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL + "/in", TLSCAPem: caPEM,
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		if delivered && (err != nil || received != 1) {
			t.Errorf("redirect with %d: err = %v, received %d events; want the event delivered", status, err, received)
		}
		if !delivered && (err == nil || code != status || received != 0) {
			t.Errorf("redirect with %d: code = %d, err = %v, received %d events; want an error with the status", status, code, err, received)
		}
	}
}

func TestSIEMSyslogChecksTheAddressItConnectsTo(t *testing.T) {
	srv, caPEM := tlsServer(t, func(http.ResponseWriter, *http.Request) {})
	// "*" allows every name, but an internal address only behind a name that a rule lists.
	mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, "*")}
	_, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
		ID: "s", OrgID: "acme", Kind: audit.SIEMKindSyslogTLS, Endpoint: hostOf(t, byLocalhost(srv.URL)), TLSCAPem: caPEM,
	}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
	wantEgressDenied(t, err)
}

func TestSIEMDeliveryErrorsDoNotRepeatWhatTheReceiverAnswers(t *testing.T) {
	const token = "s3cr3t-t0ken"
	// Each path answers with the credentials it was sent, as debug pages of receivers and proxies do.
	srv, caPEM := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		echo := r.Header.Get("Authorization")
		if status, err := strconv.Atoi(r.URL.Path[1:]); err == nil {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "you sent "+echo)
			return
		}
		switch r.URL.Path {
		case "/redirect-to-http":
			w.Header().Set("Location", "http://"+strings.TrimPrefix(echo, "Bearer ")+".example.com/")
		case "/redirect-outside-the-policy":
			w.Header().Set("Location", "https://"+strings.TrimPrefix(echo, "Bearer ")+".example.com/")
		case "/redirect-to-nowhere":
			w.Header().Set("Location", "https://["+echo)
		case "/not-http":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_, _ = io.WriteString(conn, echo+"\r\n\r\n")
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
	mgr := &audit.SIEMManager{
		Egress:  secrets.NewEgressStore(nil, hostOf(t, srv.URL)),
		Secrets: organizationVault{"acme": {"vault://soc/hec": token}},
	}
	for _, tc := range []struct {
		path, kind string
		status     int
	}{
		{"/401", "AUTH_REJECTED", 401},
		{"/403", "AUTH_REJECTED", 403},
		{"/302", "RECEIVER_ERROR", 302},
		{"/400", "RECEIVER_ERROR", 400},
		{"/503", "RECEIVER_ERROR", 503},
		{"/redirect-to-http", "RECEIVER_ERROR", 307},
		{"/redirect-to-nowhere", "CONNECTION_FAILED", 0},
		{"/redirect-outside-the-policy", "EGRESS_DENIED", 0},
		{"/not-http", "CONNECTION_FAILED", 0},
	} {
		code, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
			ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL + tc.path, TLSCAPem: caPEM, AuthSecretRef: "vault://soc/hec",
		}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		if err == nil {
			t.Errorf("%s: delivered", tc.path)
			continue
		}
		if strings.Contains(strings.ToLower(err.Error()), token) {
			t.Errorf("%s: the error repeats the answer: %v", tc.path, err)
		}
		if got := apperr.As(err).Code; got != tc.kind || code != tc.status {
			t.Errorf("%s: %s with status %d, want %s with %d (%v)", tc.path, got, code, tc.kind, tc.status, err)
		}
	}
}

func TestSIEMDeliveryErrorsSayWhatFailed(t *testing.T) {
	srv, caPEM := tlsServer(t, func(http.ResponseWriter, *http.Request) {})
	closed, _ := tlsServer(t, func(http.ResponseWriter, *http.Request) {})
	closed.Close()
	vault := organizationVault{"acme": {"vault://soc/token": "t0ken"}}
	sink := func(change func(*audit.SIEMSink)) *audit.SIEMSink {
		s := &audit.SIEMSink{ID: "s", OrgID: "acme", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM}
		change(s)
		return s
	}
	allowed := []string{hostOf(t, srv.URL), hostOf(t, closed.URL)}
	for name, tc := range map[string]struct {
		allowed []string
		secrets audit.SIEMSecretResolver
		sink    *audit.SIEMSink
		kind    string
	}{
		"webhook outside the policy": {nil, vault, sink(func(*audit.SIEMSink) {}), "EGRESS_DENIED"},
		"syslog outside the policy": {nil, vault, sink(func(s *audit.SIEMSink) {
			s.Kind, s.Endpoint = audit.SIEMKindSyslogTLS, hostOf(t, srv.URL)
		}), "EGRESS_DENIED"},
		"webhook refuses the connection":  {allowed, vault, sink(func(s *audit.SIEMSink) { s.Endpoint = closed.URL }), "CONNECTION_FAILED"},
		"webhook has another certificate": {allowed, vault, sink(func(s *audit.SIEMSink) { s.TLSCAPem = "" }), "CONNECTION_FAILED"},
		"syslog refuses the connection": {allowed, vault, sink(func(s *audit.SIEMSink) {
			s.Kind, s.Endpoint = audit.SIEMKindSyslogTLS, hostOf(t, closed.URL)
		}), "CONNECTION_FAILED"},
		"syslog has another certificate": {allowed, vault, sink(func(s *audit.SIEMSink) {
			s.Kind, s.Endpoint, s.TLSCAPem = audit.SIEMKindSyslogTLS, hostOf(t, srv.URL), ""
		}), "CONNECTION_FAILED"},
		"no such secret": {allowed, vault, sink(func(s *audit.SIEMSink) { s.AuthSecretRef = "vault://soc/none" }), "SECRET_UNAVAILABLE"},
		"no vault":       {allowed, nil, sink(func(s *audit.SIEMSink) { s.AuthSecretRef = "vault://soc/token" }), "SECRET_UNAVAILABLE"},
		"secret without a user name": {allowed, vault, sink(func(s *audit.SIEMSink) {
			s.AuthSecretRef, s.AuthType = "vault://soc/token", audit.SIEMAuthBasic
		}), "SECRET_MALFORMED"},
	} {
		mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, tc.allowed...), Secrets: tc.secrets}
		code, err := mgr.DeliverEvents(context.Background(), tc.sink, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent})
		if err == nil || apperr.As(err).Code != tc.kind || code != 0 {
			t.Errorf("%s: status %d, %v; want %s without a status", name, code, err, tc.kind)
		}
	}
}

func TestSIEMSyslogDoesNotReadASecret(t *testing.T) {
	cert, caPEM := generateSelfSignedLoopbackTLS(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	received := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := bufio.NewReader(conn).ReadString(' '); err == nil {
			received <- struct{}{}
		}
	}()
	mgr := &audit.SIEMManager{Egress: secrets.NewEgressStore(nil, ln.Addr().String()), Secrets: organizationVault{}}
	if _, err := mgr.DeliverEvents(context.Background(), &audit.SIEMSink{
		ID: "s", OrgID: "acme", Kind: audit.SIEMKindSyslogTLS, Endpoint: ln.Addr().String(), TLSCAPem: caPEM, AuthSecretRef: "vault://soc/deleted",
	}, audit.TableIAMAuditLog, []audit.SIEMEvent{auditEvent}); err != nil {
		t.Fatalf("a secret that syslog has no use for prevents the delivery: %v", err)
	}
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Error("nothing was delivered")
	}
}
