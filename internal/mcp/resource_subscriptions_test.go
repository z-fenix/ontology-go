package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
)

func TestMCPRealTimeResourceSubscriptionsAndPermissionRecheck(t *testing.T) {
	var (
		mu       sync.Mutex
		status   = http.StatusOK
		visible  = "OPEN"
		redacted = []string{"costCenter"}
		version  = 1
	)

	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st, vis, red, ver := status, visible, append([]string(nil), redacted...), version
		mu.Unlock()
		if st != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(st)
			_ = json.NewEncoder(w).Encode(map[string]any{"errorCode": "DENIED", "message": "access changed"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":       "WorkOrder",
			"pk":         "WO-1001",
			"version":    ver,
			"properties": map[string]any{"workOrderId": "WO-1001", "status": vis},
			"__redacted": red,
		})
	}))
	defer querySrv.Close()

	s := &Server{
		Ontologies:     fixedOnt{loadRichOntologyForPrompts(t)},
		Backend:        &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "mro"},
		Auth:           auth.HeaderAuthenticator{},
		ConfirmSecret:  []byte("0123456789abcdef0123456789abcdef"),
		Listen:         ListenConfig{PollInterval: 5 * time.Second, KeepAlive: 5 * time.Second, MaxDuration: 2 * time.Minute, MaxResources: 2},
		AllowedOrigins: []string{"https://app.example.com"},
	}
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	// 1. Initialize handshake session (2025-11-25).
	initResp, initOut := postRawRPC(t, srv.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": ProtocolVersion20251125},
	}, map[string]string{"X-Actor": "alice", "X-Org-Id": "default"})
	if initOut.Status != http.StatusOK || initOut.Error != nil {
		t.Fatalf("initialize failed: %d %+v", initOut.Status, initOut.Error)
	}
	sid := initResp.Header.Get(SessionHeader)
	hdrs := map[string]string{
		"X-Actor":              "alice",
		"X-Org-Id":             "default",
		SessionHeader:          sid,
		"MCP-Protocol-Version": ProtocolVersion20251125,
	}

	// 2. Reject unknown resource URI with -32602.
	_, badURI := postRawRPC(t, srv.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "resources/subscribe",
		"params":  map[string]any{"uri": "ontology://mro/objects/NoSuchType/1"},
	}, hdrs)
	if badURI.Error == nil || badURI.Error.Code != CodeInvalidParams {
		t.Fatalf("expected -32602 for unknown resource URI, got %+v", badURI)
	}

	// 3. Subscribe to object WO-1001 and schema (MaxResources=2).
	objURI := "ontology://mro/objects/WorkOrder/WO-1001"
	_, subObj := postRawRPC(t, srv.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "resources/subscribe",
		"params":  map[string]any{"uri": objURI},
	}, hdrs)
	if subObj.Error != nil {
		t.Fatalf("subscribe object failed: %+v", subObj)
	}
	_, subSchema := postRawRPC(t, srv.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "resources/subscribe",
		"params":  map[string]any{"uri": "ontology://mro/schema"},
	}, hdrs)
	if subSchema.Error != nil {
		t.Fatalf("subscribe schema failed: %+v", subSchema)
	}
	// Exceeding MaxResources=2 must fail cleanly with -32602.
	_, subCap := postRawRPC(t, srv.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "resources/subscribe",
		"params":  map[string]any{"uri": "ontology://mro/object-types/WorkOrder"},
	}, hdrs)
	if subCap.Error == nil || subCap.Error.Code != CodeInvalidParams {
		t.Fatalf("expected MaxResources cap error -32602, got %+v", subCap)
	}

	// 4. Open Streamable HTTP GET /mcp SSE stream with Accept: text/event-stream.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	getReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/mcp", nil)
	getReq.Header.Set("Accept", "text/event-stream")
	for k, v := range hdrs {
		getReq.Header.Set(k, v)
	}
	sseResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatalf("GET /mcp failed: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("GET /mcp status=%d ct=%q", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}

	events := make(chan map[string]any, 16)
	doneRead := make(chan struct{})
	go func() {
		defer close(doneRead)
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if raw, ok := strings.CutPrefix(line, "data: "); ok {
				var msg map[string]any
				if json.Unmarshal([]byte(raw), &msg) == nil {
					events <- msg
				}
			}
		}
	}()

	// 5. Mutate ONLY hidden/redacted field (version increments, visible properties unchanged) -> NO notification emitted!
	mu.Lock()
	version = 2
	mu.Unlock()
	s.NotifyObjectChange(ObjectChangeEvent{Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1001", Op: "MODIFY"})
	select {
	case ev := <-events:
		t.Fatalf("expected NO notification when only hidden/redacted properties changed, got %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}

	// 6. Mutate visible property -> immediate notifications/resources/updated via NotifyObjectChange!
	mu.Lock()
	version = 3
	visible = "IN_PROGRESS"
	mu.Unlock()
	s.NotifyObjectChange(ObjectChangeEvent{Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1001", Op: "MODIFY"})
	select {
	case ev := <-events:
		params, _ := ev["params"].(map[string]any)
		if ev["method"] != "notifications/resources/updated" || params["uri"] != objURI {
			t.Fatalf("unexpected notification event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for notifications/resources/updated")
	}

	// 7. Permission revoked (403) -> auto-unsubscribes and closes SSE stream WITHOUT emitting notification!
	mu.Lock()
	status = http.StatusForbidden
	mu.Unlock()
	s.NotifyObjectChange(ObjectChangeEvent{Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1001", Op: "MODIFY"})
	select {
	case ev := <-events:
		t.Fatalf("expected NO notification after 403 permission revocation, got %+v", ev)
	case <-doneRead:
		// Stream closed cleanly upon 403 revocation.
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for SSE stream to close after 403 revocation")
	}

	// 8. Unsubscribe and DELETE /mcp cleanup.
	_, unsubOut := postRawRPC(t, srv.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      6,
		"method":  "resources/unsubscribe",
		"params":  map[string]any{"uri": "ontology://mro/schema"},
	}, hdrs)
	if unsubOut.Error != nil {
		t.Fatalf("resources/unsubscribe failed: %+v", unsubOut)
	}
	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/mcp", nil)
	delReq.Header.Set("X-Actor", "alice")
	delReq.Header.Set("X-Org-Id", "default")
	delReq.Header.Set(SessionHeader, sid)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /mcp failed: err=%v status=%v", err, delResp)
	}
	_ = delResp.Body.Close()
}
