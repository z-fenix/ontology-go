//go:build integration

package iam

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// siemAPI serves the IAM API with SIEM sinks in the test database. call returns the answer and what it left in the
// audit log.
func siemAPI(t *testing.T, vault *secrets.Store, allowedHosts ...string) (call func(method, path string, body any) (answer string, entry AuditLog)) {
	t.Helper()
	svc, api, token, _ := setupSecurityGovTestServer(t)
	svc.SIEM = &audit.SIEMManager{Pool: vault.Pool, Secrets: &secrets.Provider{BuiltIn: vault}, Egress: secrets.NewEgressStore(nil, allowedHosts...)}
	return func(method, path string, body any) (string, AuditLog) {
		t.Helper()
		rec := doIAMReq(api, method, "/api/v1/iam/compliance/siem-sinks"+path, token, "", body)
		if rec.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		logs, err := svc.Store.ListAuditLogs(context.Background(), tenant.DefaultOrgID, 1, "", "")
		if err != nil || len(logs) != 1 {
			t.Fatalf("audit log: %v, %v", logs, err)
		}
		return rec.Body.String(), logs[0]
	}
}

func siemTestVault(t *testing.T) *secrets.Store {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(context.Background(), `INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	vault, err := secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func TestIntegrationSIEMSinkChangesAreAuditedWithAddressAndAuthentication(t *testing.T) {
	call := siemAPI(t, siemTestVault(t))
	settings := map[string]any{
		"name": "soc-" + strconv.FormatInt(time.Now().UnixNano(), 36), "kind": "WEBHOOK", "endpoint": "https://siem.example.com/in",
		"authType": "BASIC", "authSecretRef": "vault://soc/hec", "enabled": false,
	}
	check := func(what string, detail map[string]any, want map[string]any) {
		t.Helper()
		for key, value := range want {
			if detail[key] != value {
				t.Errorf("%s: %s = %v, want %v", what, key, detail[key], value)
			}
		}
	}

	answer, entry := call(http.MethodPost, "", settings)
	var sink audit.SIEMSink
	if err := json.Unmarshal([]byte(answer), &sink); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { call(http.MethodDelete, "/"+sink.ID, nil) })
	if entry.Action != "compliance.siem_sink_created" {
		t.Fatalf("last entry: %+v", entry)
	}
	check("created", entry.Detail, settings)

	changed := map[string]any{
		"name": settings["name"], "kind": "WEBHOOK", "endpoint": "https://collector.example.net/in",
		"authType": "BEARER", "authSecretRef": "vault://soc/token", "enabled": true,
	}
	_, entry = call(http.MethodPut, "/"+sink.ID, changed)
	if entry.Action != "compliance.siem_sink_updated" {
		t.Fatalf("last entry: %+v", entry)
	}
	check("updated", entry.Detail, changed)
	before, _ := entry.Detail["before"].(map[string]any)
	check("before the update", before, settings)
}

func TestIntegrationSIEMConnectivityTestReportsTheKindOfFailureOnly(t *testing.T) {
	const token = "s3cr3t-t0ken"
	vault := siemTestVault(t)
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	secret := "soc-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := vault.Set(ctx, "alice", secrets.SetSecretRequest{Name: secret, Value: token}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vault.Delete(ctx, "alice", secret) })
	status := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "you sent "+r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	call := siemAPI(t, vault, u.Host)
	answer, _ := call(http.MethodPost, "", map[string]any{
		"name": secret, "kind": "WEBHOOK", "endpoint": srv.URL, "authSecretRef": "vault://" + secret, "enabled": false,
		"tlsCaPem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})),
	})
	var sink audit.SIEMSink
	if err := json.Unmarshal([]byte(answer), &sink); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { call(http.MethodDelete, "/"+sink.ID, nil) })

	for _, tc := range []struct {
		status int
		kind   any
	}{{200, nil}, {401, "AUTH_REJECTED"}, {403, "AUTH_REJECTED"}, {500, "RECEIVER_ERROR"}} {
		status = tc.status
		answer, entry := call(http.MethodPost, "/"+sink.ID+"/test", nil)
		var result map[string]any
		if err := json.Unmarshal([]byte(answer), &result); err != nil {
			t.Fatal(err)
		}
		if result["delivered"] != (tc.kind == nil) || result["errorKind"] != tc.kind || result["statusCode"] != float64(tc.status) {
			t.Errorf("%d: %s, want kind %v", tc.status, answer, tc.kind)
		}
		detail, err := json.Marshal(entry.Detail)
		if err != nil || entry.Action != "compliance.siem_sink_tested" {
			t.Fatalf("last entry: %+v, %v", entry, err)
		}
		if tc.kind != nil && (entry.Detail["errorKind"] != tc.kind || entry.Detail["statusCode"] != tc.status) {
			t.Errorf("%d: audited as %s, want kind %v", tc.status, detail, tc.kind)
		}
		if strings.Contains(answer+string(detail), token) {
			t.Errorf("%d: the answer of the receiver is repeated: %s, audited as %s", tc.status, answer, detail)
		}
	}
}
