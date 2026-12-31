package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// sharedMemorySubStore simulates a shared database across two stateless mcp.Server replicas.
type sharedMemorySubStore struct {
	mu      sync.Mutex
	rows    map[string]map[string]StoredSubscription // org|sessionDigest -> uri -> sub
	onEvent func(SubscriptionChangeEvent)
}

func newSharedMemorySubStore(onEvent func(SubscriptionChangeEvent)) *sharedMemorySubStore {
	return &sharedMemorySubStore{
		rows:    make(map[string]map[string]StoredSubscription),
		onEvent: onEvent,
	}
}

func (m *sharedMemorySubStore) key(ctx context.Context, sessionDigest string) string {
	return tenant.OrgFrom(ctx) + "|" + sessionDigest
}

func (m *sharedMemorySubStore) Subscribe(ctx context.Context, sessionDigest string, sub StoredSubscription, maxRes int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(ctx, sessionDigest)
	bucket := m.rows[k]
	if bucket == nil {
		bucket = make(map[string]StoredSubscription)
		m.rows[k] = bucket
	}
	if _, dup := bucket[sub.URI]; !dup {
		count := 0
		for u := range bucket {
			if u != revokedSessionSentinelURI {
				count++
			}
		}
		if maxRes > 0 && count >= maxRes {
			return errors.New("resource subscription limit exceeded")
		}
	}
	bucket[sub.URI] = sub
	if m.onEvent != nil {
		go m.onEvent(SubscriptionChangeEvent{Kind: "subscriptions", OrgID: tenant.OrgFrom(ctx), SessionDigest: sessionDigest, Ontology: sub.Ontology})
	}
	return nil
}

func (m *sharedMemorySubStore) Unsubscribe(ctx context.Context, sessionDigest, uri string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.rows[m.key(ctx, sessionDigest)]
	if bucket == nil {
		return false, nil
	}
	_, ok := bucket[uri]
	delete(bucket, uri)
	return ok, nil
}

func (m *sharedMemorySubStore) ClearSession(ctx context.Context, sessionDigest string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.rows[m.key(ctx, sessionDigest)]
	for u := range bucket {
		if u != revokedSessionSentinelURI {
			delete(bucket, u)
		}
	}
	return nil
}

func (m *sharedMemorySubStore) RevokeSession(ctx context.Context, sessionDigest, principalID string, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(ctx, sessionDigest)
	m.rows[k] = map[string]StoredSubscription{
		revokedSessionSentinelURI: {
			URI:          revokedSessionSentinelURI,
			ResourceKind: "REVOKED",
			PrincipalID:  principalID,
			ExpiresAt:    expiresAt,
		},
	}
	if m.onEvent != nil {
		go m.onEvent(SubscriptionChangeEvent{Kind: "revoked", OrgID: tenant.OrgFrom(ctx), SessionDigest: sessionDigest})
	}
	return nil
}

func (m *sharedMemorySubStore) IsSessionRevoked(ctx context.Context, sessionDigest string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.rows[m.key(ctx, sessionDigest)]
	if bucket == nil {
		return false, nil
	}
	row, ok := bucket[revokedSessionSentinelURI]
	return ok && !row.ExpiresAt.Before(now), nil
}

func (m *sharedMemorySubStore) ListSession(ctx context.Context, sessionDigest string, now time.Time) ([]StoredSubscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.rows[m.key(ctx, sessionDigest)]
	var out []StoredSubscription
	for u, sub := range bucket {
		if u == revokedSessionSentinelURI || sub.ExpiresAt.Before(now) {
			continue
		}
		out = append(out, sub)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URI < out[j].URI })
	return out, nil
}

func (m *sharedMemorySubStore) UpdateFingerprint(ctx context.Context, sessionDigest, uri, fp string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if bucket := m.rows[m.key(ctx, sessionDigest)]; bucket != nil {
		if sub, ok := bucket[uri]; ok {
			sub.Fingerprint = fp
			bucket[uri] = sub
		}
	}
	return nil
}

func TestStatelessCrossReplicaSubscribeNotifyAndRevoke(t *testing.T) {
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
			"pk":         "WO-2001",
			"properties": map[string]any{"workOrderId": "WO-2001", "status": vis},
		})
	}))
	defer querySrv.Close()

	var replicaB *Server
	sharedStore := newSharedMemorySubStore(func(evt SubscriptionChangeEvent) {
		if replicaB != nil {
			replicaB.NotifySubscriptionChange(evt)
		}
	})
	secret := []byte("0123456789abcdef0123456789abcdef")
	ont := fixedOnt{loadRichOntologyForPrompts(t)}

	replicaA := &Server{
		Ontologies:    ont,
		Backend:       &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "mro"},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: secret,
		Listen:        ListenConfig{PollInterval: 5 * time.Second, KeepAlive: 5 * time.Second, MaxDuration: 2 * time.Minute, MaxResources: 10},
		Subscriptions: sharedStore,
	}
	replicaB = &Server{
		Ontologies:    ont,
		Backend:       &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "mro"},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: secret,
		Listen:        ListenConfig{PollInterval: 5 * time.Second, KeepAlive: 5 * time.Second, MaxDuration: 2 * time.Minute, MaxResources: 10},
		Subscriptions: sharedStore,
	}
	srvA := httptest.NewServer(replicaA.Routes())
	defer srvA.Close()
	srvB := httptest.NewServer(replicaB.Routes())
	defer srvB.Close()

	// Initialize session & subscribe on Replica A.
	initResp, initOut := postRawRPC(t, srvA.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": ProtocolVersion20251125},
	}, map[string]string{"X-Actor": "alice", "X-Org-Id": "org-a"})
	if initOut.Error != nil {
		t.Fatalf("initialize on replica A failed: %+v", initOut.Error)
	}
	sid := initResp.Header.Get(SessionHeader)
	hdrs := map[string]string{
		"X-Actor":              "alice",
		"X-Org-Id":             "org-a",
		SessionHeader:          sid,
		"MCP-Protocol-Version": ProtocolVersion20251125,
	}
	objURI := "ontology://mro/objects/WorkOrder/WO-2001"
	_, subOut := postRawRPC(t, srvA.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "resources/subscribe",
		"params":  map[string]any{"uri": objURI},
	}, hdrs)
	if subOut.Error != nil {
		t.Fatalf("subscribe on replica A failed: %+v", subOut.Error)
	}

	// Open GET /mcp SSE stream on Replica B (completely different instance, no sticky session).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	getReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srvB.URL+"/mcp", nil)
	getReq.Header.Set("Accept", "text/event-stream")
	for k, v := range hdrs {
		getReq.Header.Set(k, v)
	}
	sseResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatalf("open SSE on replica B failed: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE from replica B, got %d", sseResp.StatusCode)
	}

	lines := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	// Wait for initial keep-alive comment.
	select {
	case <-lines:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE handshake comment on replica B")
	}

	// Mutate visible object state and wake Replica B via outbox notification.
	mu.Lock()
	visible = "IN_PROGRESS"
	mu.Unlock()
	replicaB.NotifyObjectChange(ObjectChangeEvent{
		OrgID: "org-a", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-2001", Op: "MODIFY",
	})

	foundUpdate := false
	deadline := time.After(2 * time.Second)
	for !foundUpdate {
		select {
		case ln, ok := <-lines:
			if !ok {
				t.Fatal("SSE stream closed prematurely before update")
			}
			if strings.HasPrefix(ln, "data:") && strings.Contains(ln, "notifications/resources/updated") && strings.Contains(ln, objURI) {
				foundUpdate = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for cross-replica notifications/resources/updated on replica B")
		}
	}

	// Revoke session via DELETE /mcp on Replica A; Replica B must close SSE and reject subsequent calls.
	delReq, _ := http.NewRequest(http.MethodDelete, srvA.URL+"/mcp", nil)
	for k, v := range hdrs {
		delReq.Header.Set(k, v)
	}
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /mcp on replica A failed: %v", err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 on DELETE /mcp, got %d", delResp.StatusCode)
	}

	_, afterRevoke := postRawRPC(t, srvB.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "ping",
	}, hdrs)
	if afterRevoke.Status != http.StatusNotFound {
		t.Fatalf("expected replica B to reject revoked session with 404, got %d %+v", afterRevoke.Status, afterRevoke.Error)
	}
}
