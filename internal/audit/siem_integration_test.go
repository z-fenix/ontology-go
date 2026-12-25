//go:build integration

package audit_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// TestIntegrationAuditSIEMSinkRLSIsolationAndCursorDrain verifies strict PostgreSQL 19 RLS
// tenant isolation on iam.audit_siem_sink & iam.audit_siem_cursor, live HMAC-SM3 Webhook
// batch delivery across audit ledgers, and idempotent cursor advancement under advisory locking.
func TestIntegrationAuditSIEMSinkRLSIsolationAndCursorDrain(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	orgA := "siem_org_a_" + suffix
	orgB := "siem_org_b_" + suffix

	ctx := context.Background()
	for _, org := range []string{orgA, orgB} {
		if _, err := pool.Exec(ctx, `
INSERT INTO iam.organization (id, name, display_name, status)
VALUES ($1, $1, $2, 'ACTIVE')
ON CONFLICT (id) DO NOTHING`, org, "SIEM Test "+org); err != nil {
			t.Fatalf("seed org %s: %v", org, err)
		}
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM iam.organization WHERE id IN ($1, $2)`, orgA, orgB)
	}()

	var mu sync.Mutex
	var received []audit.SIEMEvent
	var lastSigSM3 string
	whSrv, caPEM := tlsServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sig := r.Header.Get("X-Ontology-Signature-SM3")
		var env struct {
			Events []audit.SIEMEvent `json:"events"`
		}
		_ = json.Unmarshal(body, &env)
		mu.Lock()
		lastSigSM3 = sig
		received = append(received, env.Events...)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})

	vault, err := secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.Set(tenant.WithOrg(ctx, orgA), "alice", secrets.SetSecretRequest{Name: "soc/sm3", Value: "sm3-key"}); err != nil {
		t.Fatal(err)
	}

	var metricOK int
	mgr := &audit.SIEMManager{
		Pool:    pool,
		Secrets: &secrets.Provider{BuiltIn: vault},
		Egress:  secrets.NewEgressStore(nil, hostOf(t, whSrv.URL)),
		OnDelivery: func(org, kind, outcome string) {
			if org == orgA && kind == audit.SIEMKindWebhook && outcome == "ok" {
				metricOK++
			}
		},
	}

	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	reqA := audit.UpsertSIEMSinkRequest{
		Name:          "splunk-hec-" + suffix,
		Kind:          audit.SIEMKindWebhook,
		Endpoint:      whSrv.URL,
		Tables:        []string{audit.TableIAMAuditLog, audit.TableReadAuditLog},
		AuthSecretRef: "vault://soc/sm3",
		TLSCAPem:      caPEM,
		HMACAlg:       ontocrypto.HashAlgSM3,
	}
	sinkA, err := mgr.CreateSink(ctxA, reqA)
	if err != nil {
		t.Fatalf("CreateSink orgA: %v", err)
	}

	// Cross-tenant RLS isolation: orgB cannot see, update, or delete orgA's SIEM sink.
	sinksB, err := mgr.ListSinks(ctxB)
	if err != nil {
		t.Fatalf("ListSinks orgB: %v", err)
	}
	if len(sinksB) != 0 {
		t.Fatalf("RLS leak: orgB saw %d sinks belonging to orgA", len(sinksB))
	}
	if err := mgr.DeleteSink(ctxB, sinkA.ID); err == nil {
		t.Fatal("RLS leak: orgB deleted orgA SIEM sink")
	}

	// Seed one iam.audit_log row in orgA and verify DrainOrgOnce delivers & advances cursor.
	addAuditEntry(t, pool, orgA)

	sum1, err := mgr.DrainOrgOnce(ctx, orgA)
	if err != nil {
		t.Fatalf("DrainOrgOnce #1: %v", err)
	}
	if sum1.EventsDelivered != 1 || sum1.Failures != 0 || metricOK != 1 {
		t.Fatalf("unexpected drain summary #1: %+v metricOK=%d", sum1, metricOK)
	}

	// Second drain pass with no new events must deliver 0 (monotonic cursor idempotency).
	sum2, err := mgr.DrainOrgOnce(ctx, orgA)
	if err != nil {
		t.Fatalf("DrainOrgOnce #2: %v", err)
	}
	if sum2.EventsDelivered != 0 {
		t.Fatalf("expected 0 duplicate events on second drain, got %d", sum2.EventsDelivered)
	}

	mu.Lock()
	gotCount := len(received)
	gotAction := ""
	if gotCount > 0 {
		gotAction = received[0].Action
	}
	gotSig := lastSigSM3
	mu.Unlock()
	if gotCount != 1 || gotAction != "siem.integration_event" || gotSig == "" {
		t.Fatalf("unexpected received SIEM events: count=%d action=%q sig=%q", gotCount, gotAction, gotSig)
	}

	// What is recorded while the sink is disabled is delivered once it is enabled again, and nothing twice.
	for _, step := range []struct {
		enabled bool
		want    int64
	}{{false, 0}, {true, 1}} {
		reqA.Enabled = &step.enabled
		if _, _, err := mgr.UpdateSink(ctxA, sinkA.ID, reqA); err != nil {
			t.Fatal(err)
		}
		if !step.enabled {
			addAuditEntry(t, pool, orgA)
		}
		if sum, err := mgr.DrainOrgOnce(ctx, orgA); err != nil || sum.EventsDelivered != step.want || sum.Failures != 0 {
			t.Fatalf("enabled=%v: %+v, %v; want %d events", step.enabled, sum, err, step.want)
		}
	}
}

// siemTestOrg adds an active organization that has no ontology.
func siemTestOrg(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	org := "siem_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ($1, $1, $1, 'ACTIVE')`, org); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = $1`, org) })
	return pool, org
}

func addAuditEntry(t *testing.T, pool *pgxpool.Pool, org string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO iam.audit_log (org_id, actor_id, action, target_type, target_id, outcome, detail, prev_hash, entry_hash, hash_alg)
VALUES ($1, 'alice', 'siem.integration_event', 'test', 't1', 'SUCCESS', '{}'::jsonb, '', 'h1', 'SM3')`, org); err != nil {
		t.Fatalf("insert iam.audit_log: %v", err)
	}
}

func TestIntegrationSIEMWorkerServesOrganizationsWithoutAnOntology(t *testing.T) {
	pool, org := siemTestOrg(t)
	delivered := make(chan string, 100)
	srv, caPEM := tlsServer(t, func(_ http.ResponseWriter, r *http.Request) { delivered <- r.Header.Get("X-Ontology-SIEM-Org") })
	mgr := &audit.SIEMManager{Pool: pool, Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL))}
	if _, err := mgr.CreateSink(tenant.WithOrg(context.Background(), org), audit.UpsertSIEMSinkRequest{
		Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM,
	}); err != nil {
		t.Fatal(err)
	}
	addAuditEntry(t, pool, org)

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&audit.SIEMWorker{Manager: mgr, Interval: 50 * time.Millisecond}).Run(ctx)
	}()
	defer func() { stop(); <-done }()
	select {
	case got := <-delivered:
		if got != org {
			t.Errorf("events of %q were delivered, want those of %q", got, org)
		}
	case <-time.After(5 * time.Second):
		t.Error("no audit entry of the organization was delivered")
	}
}

func TestIntegrationSIEMConnectivityTestLeavesTheDeliveryStatus(t *testing.T) {
	pool, org := siemTestOrg(t)
	status := http.StatusOK
	srv, caPEM := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	mgr := &audit.SIEMManager{Pool: pool, Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL))}
	ctx := tenant.WithOrg(context.Background(), org)
	sink, err := mgr.CreateSink(ctx, audit.UpsertSIEMSinkRequest{
		Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM,
	})
	if err != nil {
		t.Fatal(err)
	}
	lastDelivered := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `UPDATE iam.audit_siem_sink SET last_error = 'HTTP 503', last_delivered_at = $2 WHERE id = $1`, sink.ID, lastDelivered); err != nil {
		t.Fatal(err)
	}
	for _, status = range []int{http.StatusOK, http.StatusUnauthorized} {
		res, err := mgr.TestSink(ctx, sink.ID, "alice")
		if err != nil || res.Delivered != (status == http.StatusOK) || res.StatusCode != status {
			t.Fatalf("test answered with %d: %+v, %v", status, res, err)
		}
		got, err := mgr.GetSink(ctx, sink.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastError != "HTTP 503" || got.LastDeliveredAt == nil || !got.LastDeliveredAt.Equal(lastDelivered) || len(got.Cursors) != 0 {
			t.Errorf("after a test answered with %d: error %q, last delivery %v, cursors %v; want them unchanged", status, got.LastError, got.LastDeliveredAt, got.Cursors)
		}
	}
}

// The ledger of secret reads is streamed as well: a record for every delivery would itself have to be delivered.
func TestIntegrationSIEMIsNotKeptSendingByReadsOfItsOwnSecret(t *testing.T) {
	pool, org := siemTestOrg(t)
	ctx := tenant.WithOrg(context.Background(), org)
	vault, err := secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	store := func(name, value string) {
		t.Helper()
		if _, err := vault.Set(ctx, "alice", secrets.SetSecretRequest{Name: name, Value: value}); err != nil {
			t.Fatal(err)
		}
	}
	store("soc/token", "t0ken")
	store("soc/other", "other-t0ken")
	var gotAuth string
	srv, caPEM := tlsServer(t, func(_ http.ResponseWriter, r *http.Request) { gotAuth = r.Header.Get("Authorization") })
	manager := func() *audit.SIEMManager {
		return &audit.SIEMManager{Pool: pool, Secrets: &secrets.Provider{BuiltIn: vault}, Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL))}
	}
	api, worker := manager(), manager() // iam-service changes and tests the sinks, automate-service sends

	req := audit.UpsertSIEMSinkRequest{
		Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM, Tables: []string{audit.TableSecretAudit}, AuthSecretRef: "vault://soc/token",
	}
	sink, err := api.CreateSink(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	update := func(change func()) {
		t.Helper()
		change()
		if _, _, err := api.UpdateSink(ctx, sink.ID, req); err != nil {
			t.Fatal(err)
		}
	}
	reads := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM oms.secret_audit WHERE org_id = $1 AND action = 'RESOLVE'`, org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, step := range []struct {
		name  string
		do    func()
		reads int
		auth  string
	}{
		{"first deliveries", func() {}, 1, "Bearer t0ken"},
		{"new content", func() { store("soc/token", "new-t0ken") }, 2, "Bearer new-t0ken"},
		{"another reference", func() { store("unrelated", "w"); update(func() { req.AuthSecretRef = "vault://soc/other" }) }, 3, "Bearer other-t0ken"},
		{"renamed", func() { update(func() { req.Name = "soc-2" }) }, 3, ""},
		{"disabled", func() { update(func() { req.Enabled = new(false) }) }, 3, ""},
		{"enabled again", func() { store("unrelated", "x"); update(func() { req.Enabled = new(true) }) }, 4, "Bearer other-t0ken"},
		{"tested", func() {
			if res, err := api.TestSink(ctx, sink.ID, "alice"); err != nil || !res.Delivered {
				t.Fatalf("%+v, %v", res, err)
			}
		}, 5, "Bearer other-t0ken"},
	} {
		gotAuth = ""
		step.do()
		var last int64
		for range 5 { // a pass delivers what the one before it recorded
			sum, err := worker.DrainOrgOnce(ctx, org)
			if err != nil || sum.Failures != 0 {
				t.Fatalf("%s: %+v, %v", step.name, sum, err)
			}
			last = sum.EventsDelivered
		}
		if last != 0 {
			t.Errorf("%s: the sink keeps sending without anything new to send", step.name)
		}
		if got := reads(); got != step.reads {
			t.Errorf("%s: %d reads of the secret are recorded, want %d", step.name, got, step.reads)
		}
		if gotAuth != step.auth {
			t.Errorf("%s: sent %q, want %q", step.name, gotAuth, step.auth)
		}
	}

	// Retries with a secret that cannot be used are not recorded over and over either.
	before := reads()
	update(func() { req.AuthSecretRef = "vault://soc/other#password" })
	store("unrelated", "y")
	for range 3 {
		if sum, err := worker.DrainOrgOnce(ctx, org); err != nil || sum.Failures != 1 {
			t.Fatalf("a secret without the field: %+v, %v", sum, err)
		}
	}
	if got := reads() - before; got != 1 {
		t.Errorf("%d failed reads are recorded, want 1", got)
	}
	store("soc/other", `{"password": "field-t0ken"}`)
	if sum, err := worker.DrainOrgOnce(ctx, org); err != nil || sum.Failures != 0 || gotAuth != "Bearer field-t0ken" {
		t.Errorf("after the correction: %+v, %v, sent %q", sum, err, gotAuth)
	}
}

func TestIntegrationSIEMSinkWaitsUntilItsSecretIsNoLongerEmpty(t *testing.T) {
	for name, tc := range map[string]struct{ ref, authType, empty, corrected, auth, kind string }{
		"blank secret":           {"vault://soc", audit.SIEMAuthBearer, " \n", "t0ken", "Bearer t0ken", audit.SIEMFailureSecretMalformed},
		"empty field":            {"vault://soc#token", audit.SIEMAuthBearer, `{"token": ""}`, `{"token": "t0ken"}`, "Bearer t0ken", audit.SIEMFailureSecretMalformed},
		"field without a value":  {"vault://soc#token", audit.SIEMAuthBearer, `{"token": null}`, `{"token": "t0ken"}`, "Bearer t0ken", audit.SIEMFailureSecretUnavailable},
		"blank field with basic": {"vault://soc#login", audit.SIEMAuthBasic, `{"login": "  "}`, `{"login": "hec:"}`, "Basic aGVjOg==", audit.SIEMFailureSecretMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			pool, org := siemTestOrg(t)
			ctx := tenant.WithOrg(context.Background(), org)
			vault, err := secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef"))
			if err != nil {
				t.Fatal(err)
			}
			store := func(value string) {
				t.Helper()
				if _, err := vault.Set(ctx, "alice", secrets.SetSecretRequest{Name: "soc", Value: value}); err != nil {
					t.Fatal(err)
				}
			}
			var received []http.Header
			srv, caPEM := tlsServer(t, func(_ http.ResponseWriter, r *http.Request) { received = append(received, r.Header) })
			mgr := &audit.SIEMManager{Pool: pool, Secrets: &secrets.Provider{BuiltIn: vault}, Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL))}
			sink, err := mgr.CreateSink(ctx, audit.UpsertSIEMSinkRequest{
				Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM, Tables: []string{audit.TableIAMAuditLog},
				AuthSecretRef: tc.ref, AuthType: tc.authType,
			})
			if err != nil {
				t.Fatal(err)
			}
			store(tc.empty)
			addAuditEntry(t, pool, org)

			if res, err := mgr.TestSink(ctx, sink.ID, "alice"); err != nil || res.Delivered || res.ErrorKind != tc.kind {
				t.Errorf("test: %+v, %v; want %s", res, err, tc.kind)
			}
			if sum, err := mgr.DrainOrgOnce(ctx, org); err != nil || sum.Failures != 1 || sum.EventsDelivered != 0 {
				t.Errorf("%+v, %v; want a failure", sum, err)
			}
			if got, err := mgr.GetSink(ctx, sink.ID); err != nil || got.LastErrorKind != tc.kind || len(got.Cursors) != 0 || got.LastDeliveredAt != nil {
				t.Errorf("sink %+v, %v; want %s and nothing delivered", got, err, tc.kind)
			}
			if len(received) != 0 {
				t.Errorf("%d requests were sent, the first with %v", len(received), received[0])
			}

			received = nil
			store(tc.corrected)
			if sum, err := mgr.DrainOrgOnce(ctx, org); err != nil || sum.Failures != 0 || sum.EventsDelivered != 1 {
				t.Errorf("after the correction: %+v, %v; want the entry that waited", sum, err)
			}
			if len(received) != 1 || received[0].Get("Authorization") != tc.auth || received[0].Get("X-Ontology-Signature-256") == "" {
				t.Errorf("after the correction: received %v, want one signed request with %q", received, tc.auth)
			}
		})
	}
}

func TestIntegrationSIEMSinkShowsTheKindOfItsLastFailure(t *testing.T) {
	pool, org := siemTestOrg(t)
	ctx := tenant.WithOrg(context.Background(), org)
	status := http.StatusOK
	srv, caPEM := tlsServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	mgr := &audit.SIEMManager{Pool: pool, Egress: secrets.NewEgressStore(nil, hostOf(t, srv.URL))}
	sink, err := mgr.CreateSink(ctx, audit.UpsertSIEMSinkRequest{Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: srv.URL, TLSCAPem: caPEM})
	if err != nil {
		t.Fatal(err)
	}
	var delivered *time.Time
	for _, step := range []struct {
		status, shown int
		kind          string
	}{{200, 0, ""}, {503, 503, audit.SIEMFailureReceiver}, {401, 401, audit.SIEMFailureAuthRejected}, {200, 0, ""}} {
		status = step.status
		addAuditEntry(t, pool, org)
		if _, err := mgr.DrainOrgOnce(ctx, org); err != nil {
			t.Fatal(err)
		}
		got, err := mgr.GetSink(ctx, sink.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastErrorKind != step.kind || got.LastErrorStatus != step.shown || (got.LastError == "") != (step.kind == "") {
			t.Errorf("answered with %d: %q, %d, %q; want %q", step.status, got.LastErrorKind, got.LastErrorStatus, got.LastError, step.kind)
		}
		if step.kind == "" {
			delivered = got.LastDeliveredAt
		}
		if delivered == nil || got.LastDeliveredAt == nil || !got.LastDeliveredAt.Equal(*delivered) {
			t.Errorf("answered with %d: last delivery %v, want %v", step.status, got.LastDeliveredAt, delivered)
		}
	}
}

func TestIntegrationSIEMSinkKeepsWhyItWasDisabledUntilItIsEnabled(t *testing.T) {
	pool, org := siemTestOrg(t)
	ctx := tenant.WithOrg(context.Background(), org)
	mgr := &audit.SIEMManager{Pool: pool}
	req := audit.UpsertSIEMSinkRequest{Name: "soc", Kind: audit.SIEMKindWebhook, Endpoint: "https://siem.example.com", Enabled: new(false)}
	sink, err := mgr.CreateSink(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE iam.audit_siem_sink SET disabled_reason = $2 WHERE id = $1`, sink.ID, audit.SIEMDisabledPlaintextSecret); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name    string
		enabled *bool
		reason  string
	}{
		{"renamed", nil, audit.SIEMDisabledPlaintextSecret},
		{"saved as disabled", new(false), audit.SIEMDisabledPlaintextSecret},
		{"enabled", new(true), ""},
		{"disabled by an administrator", new(false), ""},
	} {
		req.Name, req.Enabled = step.name, step.enabled
		if _, _, err := mgr.UpdateSink(ctx, sink.ID, req); err != nil {
			t.Fatal(err)
		}
		if got, err := mgr.GetSink(ctx, sink.ID); err != nil || got.DisabledReason != step.reason {
			t.Errorf("%s: reason %q, %v; want %q", step.name, got.DisabledReason, err, step.reason)
		}
	}
}

func TestIntegrationSIEMSyslogSinkDoesNotKeepASecretReference(t *testing.T) {
	pool, org := siemTestOrg(t)
	ctx := tenant.WithOrg(context.Background(), org)
	mgr := &audit.SIEMManager{Pool: pool}
	syslog := audit.UpsertSIEMSinkRequest{Name: "soc", Kind: audit.SIEMKindSyslogTLS, Endpoint: "siem.example.com:6514", AuthSecretRef: "vault://soc/hec"}
	sink, err := mgr.CreateSink(ctx, syslog)
	if err != nil || sink.AuthSecretRef != "" {
		t.Fatalf("created: %+v, %v", sink, err)
	}
	webhook := syslog
	webhook.Kind, webhook.Endpoint = audit.SIEMKindWebhook, "https://siem.example.com"
	for _, step := range []struct {
		req  audit.UpsertSIEMSinkRequest
		want string
	}{{webhook, "vault://soc/hec"}, {syslog, ""}} {
		if _, _, err := mgr.UpdateSink(ctx, sink.ID, step.req); err != nil {
			t.Fatal(err)
		}
		if got, err := mgr.GetSink(ctx, sink.ID); err != nil || got.AuthSecretRef != step.want {
			t.Errorf("changed to %s: reference %q, %v; want %q", step.req.Kind, got.AuthSecretRef, err, step.want)
		}
	}
}

// TestMigrationDisablesSIEMSinksWithUnsafeSecretsOrEndpoints upgrades a database whose sinks were saved when any text
// was accepted as the secret and http as the protocol.
func TestMigrationDisablesSIEMSinksWithUnsafeSecretsOrEndpoints(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	const name = "audit_siem_upgrade_test"
	for _, q := range []string{`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`, `CREATE DATABASE ` + name} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) }()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	files, err := filepath.Glob("../../migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	slices.Sort(files)
	seeded := false
	for _, file := range files {
		if strings.Contains(file, "_audit_siem_vault_secrets") {
			seeded = true
			if _, err := pool.Exec(ctx, `
INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT DO NOTHING;
INSERT INTO iam.audit_siem_sink (id, name, kind, endpoint, auth_secret_ref) VALUES
  ('vault', 'vault', 'WEBHOOK', 'https://siem.example.com', 'vault://soc/hec'),
  ('unsigned', 'unsigned', 'WEBHOOK', 'https://siem.example.com', ''),
  ('syslog', 'syslog', 'SYSLOG_TLS', 'siem.example.com:6514', ''),
  ('env', 'env', 'WEBHOOK', 'https://siem.example.com', 'env://SIEM_TOKEN'),
  ('plaintext', 'plaintext', 'WEBHOOK', 'http://siem.example.com', 's3cr3t'),
  ('http', 'http', 'WEBHOOK', 'http://siem.example.com', 'vault://soc/hec'),
  ('at-in-path', 'at-in-path', 'WEBHOOK', 'https://siem.example.com/in/soc@example.com', ''),
  ('basic', 'basic', 'WEBHOOK', 'https://hec:p@ss@siem.example.com:8088/in?to=soc@example.com', ''),
  ('basic-http', 'basic-http', 'WEBHOOK', 'http://hec:pass@siem.example.com', ''),
  ('basic-unused', 'basic-unused', 'WEBHOOK', 'https://hec:pass@siem.example.com', 'vault://soc/hec'),
  ('basic-plaintext', 'basic-plaintext', 'WEBHOOK', 'https://hec:pass@siem.example.com', 's3cr3t'),
  ('basic-syslog', 'basic-syslog', 'SYSLOG_TLS', 'tls://hec:pass@siem.example.com:6514', ''),
  ('vault-syslog', 'vault-syslog', 'SYSLOG_TLS', 'siem.example.com:6514', 'vault://soc/hec');
UPDATE iam.audit_siem_sink SET last_error = 'SIEM webhook HTTP 500: you sent Bearer s3cr3t'`); err != nil {
				t.Fatal(err)
			}
		}
		sql, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	if !seeded {
		t.Fatal("the migration that disables the sinks was not found")
	}

	type state struct {
		enabled               bool
		reason, ref, endpoint string
	}
	const endpoint = "https://siem.example.com"
	want := map[string]state{
		"vault":      {true, "", "vault://soc/hec", endpoint},
		"unsigned":   {true, "", "", endpoint},
		"syslog":     {true, "", "", "siem.example.com:6514"},
		"env":        {false, audit.SIEMDisabledEnvSecret, "env://SIEM_TOKEN", endpoint},
		"plaintext":  {false, audit.SIEMDisabledPlaintextSecret, "", "http://siem.example.com"},
		"http":       {false, audit.SIEMDisabledPlainHTTP, "vault://soc/hec", "http://siem.example.com"},
		"at-in-path": {true, "", "", endpoint + "/in/soc@example.com"},
		"basic":      {false, audit.SIEMDisabledEndpointCreds, "", endpoint + ":8088/in?to=soc@example.com"},
		"basic-http": {false, audit.SIEMDisabledEndpointCreds, "", "http://siem.example.com"},
		// Their credentials were never sent: a secret took precedence, and syslog has no use for them.
		"basic-unused":    {true, "", "vault://soc/hec", endpoint},
		"basic-plaintext": {false, audit.SIEMDisabledPlaintextSecret, "", endpoint},
		"basic-syslog":    {true, "", "", "tls://siem.example.com:6514"},
		"vault-syslog":    {true, "", "", "siem.example.com:6514"}, // never used the secret
	}
	mgr := &audit.SIEMManager{Pool: pool}
	sinks, err := mgr.ListSinks(ctx)
	if err != nil || len(sinks) != len(want) {
		t.Fatalf("%d sinks, %v; want %d", len(sinks), err, len(want))
	}
	for _, s := range sinks {
		if got := (state{s.Enabled, s.DisabledReason, s.AuthSecretRef, s.Endpoint}); got != want[s.ID] {
			t.Errorf("%s: %+v, want %+v", s.ID, got, want[s.ID])
		}
		if s.LastError != "" {
			t.Errorf("%s: the answer of a receiver is still saved: %q", s.ID, s.LastError)
		}
		if s.AuthType != audit.SIEMAuthBearer {
			t.Errorf("%s: auth type %q, want the previous behaviour", s.ID, s.AuthType)
		}
	}

	// A corrected sink works again; the database itself refuses what the service of the previous release still accepts.
	for id, authType := range map[string]string{"plaintext": audit.SIEMAuthBearer, "basic": audit.SIEMAuthBasic} {
		if _, _, err := mgr.UpdateSink(ctx, id, audit.UpsertSIEMSinkRequest{
			Name: id, Kind: audit.SIEMKindWebhook, Endpoint: endpoint, AuthSecretRef: "vault://soc/hec", AuthType: authType, Enabled: new(true),
		}); err != nil {
			t.Errorf("correct %s: %v", id, err)
			continue
		}
		if fixed, err := mgr.GetSink(ctx, id); err != nil || !fixed.Enabled || fixed.DisabledReason != "" || fixed.AuthType != authType {
			t.Errorf("corrected sink: %+v, %v", fixed, err)
		}
	}
	for _, set := range []string{`auth_secret_ref = 's3cr3t'`, `auth_secret_ref = 'env://SIEM_TOKEN'`, `endpoint = 'http://siem.example.com'`, `endpoint = 'https://hec:pass@siem.example.com'`} {
		if _, err := pool.Exec(ctx, `UPDATE iam.audit_siem_sink SET `+set+` WHERE id = 'vault'`); err == nil {
			t.Errorf("the database accepts %s", set)
		}
	}
}
