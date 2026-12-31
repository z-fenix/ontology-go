//go:build integration

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationPGStatelessSubscriptionsMultiReplicaAndStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	orgA := "mcp-org-a-" + suffix
	orgB := "mcp-org-b-" + suffix
	for _, org := range []string{orgA, orgB} {
		if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1) ON CONFLICT DO NOTHING`, org); err != nil {
			t.Fatalf("seed org %s: %v", org, err)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		for _, org := range []string{orgA, orgB} {
			_, _ = pool.Exec(c, `DELETE FROM mcp.resource_subscription WHERE org_id = $1`, org)
			_, _ = pool.Exec(c, `DELETE FROM iam.organization WHERE id = $1`, org)
		}
	})

	store := NewPGSubscriptionStore(pool)
	var (
		mu      sync.Mutex
		visible = "OPEN"
	)
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		vis := visible
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":       "WorkOrder",
			"pk":         "WO-PG-1",
			"properties": map[string]any{"workOrderId": "WO-PG-1", "status": vis},
		})
	}))
	defer querySrv.Close()

	secret := []byte("0123456789abcdef0123456789abcdef")
	ont := fixedOnt{loadRichOntologyForPrompts(t)}
	replicaA := &Server{
		Ontologies:    ont,
		Backend:       &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "mro"},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: secret,
		Listen:        ListenConfig{PollInterval: 5 * time.Second, KeepAlive: 5 * time.Second, MaxDuration: 2 * time.Minute, MaxResources: 10},
		Subscriptions: store,
	}
	replicaB := &Server{
		Ontologies:    ont,
		Backend:       &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "mro"},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: secret,
		Listen:        ListenConfig{PollInterval: 5 * time.Second, KeepAlive: 5 * time.Second, MaxDuration: 2 * time.Minute, MaxResources: 10},
		Subscriptions: store,
	}
	go ListenSubscriptions(ctx, func(c context.Context) (*pgx.Conn, error) {
		return pgx.Connect(c, dsn)
	}, replicaB.NotifySubscriptionChange)

	srvA := httptest.NewServer(replicaA.Routes())
	defer srvA.Close()
	srvB := httptest.NewServer(replicaB.Routes())
	defer srvB.Close()

	initResp, initOut := postRawRPC(t, srvA.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": ProtocolVersion20251125},
	}, map[string]string{"X-Actor": "alice", "X-Org-Id": orgA})
	if initOut.Error != nil {
		t.Fatalf("initialize failed: %+v", initOut.Error)
	}
	sid := initResp.Header.Get(SessionHeader)
	hdrsA := map[string]string{
		"X-Actor":              "alice",
		"X-Org-Id":             orgA,
		SessionHeader:          sid,
		"MCP-Protocol-Version": ProtocolVersion20251125,
	}
	objURI := "ontology://mro/objects/WorkOrder/WO-PG-1"
	_, subOut := postRawRPC(t, srvA.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "resources/subscribe",
		"params":  map[string]any{"uri": objURI},
	}, hdrsA)
	if subOut.Error != nil {
		t.Fatalf("subscribe on replica A failed: %+v", subOut.Error)
	}

	// Verify strict RLS tenant isolation: orgB sees 0 rows for the same session digest.
	sess, err := replicaA.parseSessionToken(sid, time.Now())
	if err != nil {
		t.Fatalf("parseSessionToken: %v", err)
	}
	digest := hashSessionKey("sess:" + sess.Nonce)
	rowsA, err := store.ListSession(tenant.WithOrg(ctx, orgA), digest, time.Now())
	if err != nil || len(rowsA) != 1 {
		t.Fatalf("orgA expected 1 persisted subscription, got %d err=%v", len(rowsA), err)
	}
	rowsB, err := store.ListSession(tenant.WithOrg(ctx, orgB), digest, time.Now())
	if err != nil || len(rowsB) != 0 {
		t.Fatalf("orgB must see 0 subscriptions under strict RLS, got %d err=%v", len(rowsB), err)
	}

	// Stream on Replica B and observe real-time update after object mutation.
	streamCtx, streamCancel := context.WithTimeout(ctx, 8*time.Second)
	defer streamCancel()
	getReq, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, srvB.URL+"/mcp", nil)
	getReq.Header.Set("Accept", "text/event-stream")
	for k, v := range hdrsA {
		getReq.Header.Set(k, v)
	}
	sseResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatalf("open SSE on replica B failed: %v", err)
	}
	defer sseResp.Body.Close()

	lines := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	select {
	case <-lines:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE comment")
	}

	mu.Lock()
	visible = "CLOSED"
	mu.Unlock()
	replicaB.NotifyObjectChange(ObjectChangeEvent{
		OrgID: orgA, Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-PG-1", Op: "MODIFY",
	})

	found := false
	timeout := time.After(3 * time.Second)
	for !found {
		select {
		case ln, ok := <-lines:
			if !ok {
				t.Fatal("SSE closed early")
			}
			if strings.HasPrefix(ln, "data:") && strings.Contains(ln, objURI) {
				found = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for replica B update")
		}
	}

	// Revoke session on Replica A and verify Replica B rejects it via PostgreSQL sentinel.
	delReq, _ := http.NewRequest(http.MethodDelete, srvA.URL+"/mcp", nil)
	for k, v := range hdrsA {
		delReq.Header.Set(k, v)
	}
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /mcp failed: %v", err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", delResp.StatusCode)
	}
	_, pingAfter := postRawRPC(t, srvB.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "ping",
	}, hdrsA)
	if pingAfter.Status != http.StatusNotFound {
		t.Fatalf("expected 404 after cross-replica revoke, got %d %+v", pingAfter.Status, pingAfter.Error)
	}
}
