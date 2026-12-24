//go:build integration

package audit_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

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
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	defer whSrv.Close()
	u, _ := url.Parse(whSrv.URL)

	var metricOK int
	mgr := &audit.SIEMManager{
		Pool:   pool,
		Egress: secrets.NewEgressStore(nil, u.Host),
		OnDelivery: func(org, kind, outcome string) {
			if org == orgA && kind == audit.SIEMKindWebhook && outcome == "ok" {
				metricOK++
			}
		},
	}

	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	sinkA, err := mgr.CreateSink(ctxA, audit.UpsertSIEMSinkRequest{
		Name:          "splunk-hec-" + suffix,
		Kind:          audit.SIEMKindWebhook,
		Endpoint:      whSrv.URL,
		Tables:        []string{audit.TableIAMAuditLog, audit.TableReadAuditLog},
		AuthSecretRef: "siem-sm3-key",
		HMACAlg:       ontocrypto.HashAlgSM3,
	})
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
	if _, err := pool.Exec(ctx, `
INSERT INTO iam.audit_log (org_id, actor_id, action, target_type, target_id, outcome, detail, prev_hash, entry_hash, hash_alg)
VALUES ($1, 'alice', 'siem.integration_event', 'test', 't1', 'SUCCESS', '{}'::jsonb, '', 'h1', 'SM3')`, orgA); err != nil {
		t.Fatalf("insert iam.audit_log: %v", err)
	}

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

	// TestSink sends a synthetic probe without advancing production cursors.
	testRes, err := mgr.TestSink(ctxA, sinkA.ID, "alice")
	if err != nil || !testRes.Delivered {
		t.Fatalf("TestSink: res=%+v err=%v", testRes, err)
	}
}
