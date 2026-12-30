package graphqlgw

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/platform/apperr"
)

type sseMockBackend struct {
	*fakeBackend
	mu        sync.Mutex
	watchReq  map[string]any
	watchHdr  http.Header
	watchLast string
	watchFn   func(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error)
}

func (b *sseMockBackend) WatchObjectSet(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error) {
	b.mu.Lock()
	b.watchReq = body
	b.watchHdr = h.Clone()
	b.watchLast = lastEventID
	fn := b.watchFn
	b.mu.Unlock()
	if fn != nil {
		return fn(ctx, h, body, lastEventID)
	}
	return b.fakeBackend.WatchObjectSet(ctx, h, body, lastEventID)
}

type expiringAuth struct {
	p         auth.Principal
	expiresAt time.Time
}

func (a expiringAuth) Authenticate(_ *http.Request) (auth.Principal, error) {
	if time.Now().After(a.expiresAt) {
		return auth.Principal{}, apperr.New(http.StatusUnauthorized, "TOKEN_EXPIRED", "access token expired")
	}
	return a.p, nil
}

func TestGraphQLSubscriptionOverSSEAndReturnEdits(t *testing.T) {
	ont := loadOntology(t)
	be := &sseMockBackend{fakeBackend: &fakeBackend{}}

	// Mock upstream query-service SSE endpoint.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ready\nid: 10\ndata: {\"cursor\":10,\"targetType\":\"WorkOrder\"}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: CREATED\nid: 11\ndata: {\"seq\":11,\"op\":\"CREATED\",\"type\":\"WorkOrder\",\"pk\":\"WO-LIVE-1\",\"object\":{\"type\":\"WorkOrder\",\"pk\":\"WO-LIVE-1\",\"properties\":{\"status\":\"OPEN\"}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: UPDATED\nid: 12\ndata: {\"seq\":12,\"op\":\"UPDATED\",\"type\":\"WorkOrder\",\"pk\":\"WO-LIVE-1\",\"object\":{\"type\":\"WorkOrder\",\"pk\":\"WO-LIVE-1\",\"properties\":{\"status\":\"ASSIGNED\"}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: DELETED\nid: 13\ndata: {\"seq\":13,\"op\":\"DELETED\",\"type\":\"WorkOrder\",\"pk\":\"WO-LIVE-1\"}\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	realProxy := &mcp.Backend{QueryURL: upstream.URL, ActionURL: upstream.URL, Ontology: ont.APIName}
	be.watchFn = func(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error) {
		return realProxy.WatchObjectSet(ctx, h, body, lastEventID)
	}

	gw := &Gateway{Ontologies: fixedOnt{ont}, Backend: be}
	srv := httptest.NewServer(gw.Routes())
	defer srv.Close()

	// 1. Introspection exposes Subscription.watchObjectSet.
	introBody, _ := json.Marshal(map[string]any{
		"query": `{ __schema { subscriptionType { name fields { name } } } }`,
	})
	resp, err := http.Post(srv.URL+"/graphql", "application/json", bytes.NewReader(introBody))
	if err != nil {
		t.Fatalf("introspect: %v", err)
	}
	rawIntro, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(rawIntro), `"Subscription"`) || !strings.Contains(string(rawIntro), `"watchObjectSet"`) {
		t.Fatalf("expected Subscription.watchObjectSet in introspection, got %s", rawIntro)
	}

	// 2. W3C GraphQL-over-SSE POST subscription streams CREATED, UPDATED, DELETED + event: complete.
	subPayload, _ := json.Marshal(map[string]any{
		"query": `subscription WatchWO($where: JSON) {
			watchObjectSet(objectType: "WorkOrder", where: $where, scenarioId: "sc-7", lastEventId: "10") {
				seq op type pk object
			}
		}`,
		"variables": map[string]any{
			"where": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}},
		},
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/graphql", bytes.NewReader(subPayload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Actor", "alice")
	subResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("subscription POST: %v", err)
	}
	defer subResp.Body.Close()
	if subResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(subResp.Body)
		t.Fatalf("expected 200 SSE, got %d: %s", subResp.StatusCode, b)
	}
	if ct := subResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	var events []struct {
		Event string
		Data  string
	}
	sc := bufio.NewScanner(subResp.Body)
	var curEv, curData string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if curEv != "" {
				events = append(events, struct{ Event, Data string }{curEv, curData})
				curEv, curData = "", ""
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			curEv = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			curData = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	if len(events) != 4 {
		t.Fatalf("expected 3 next + 1 complete SSE frames, got %d: %+v", len(events), events)
	}
	for i, wantOp := range []string{"CREATED", "UPDATED", "DELETED"} {
		if events[i].Event != "next" {
			t.Fatalf("frame %d expected event: next, got %q", i, events[i].Event)
		}
		var env struct {
			Data struct {
				WatchObjectSet struct {
					Seq  int64          `json:"seq"`
					Op   string         `json:"op"`
					Type string         `json:"type"`
					PK   string         `json:"pk"`
					Obj  map[string]any `json:"object"`
				} `json:"watchObjectSet"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(events[i].Data), &env); err != nil {
			t.Fatalf("unmarshal frame %d: %v", i, err)
		}
		if env.Data.WatchObjectSet.Op != wantOp || env.Data.WatchObjectSet.PK != "WO-LIVE-1" {
			t.Fatalf("frame %d mismatch: got %+v", i, env.Data.WatchObjectSet)
		}
	}
	if events[3].Event != "complete" {
		t.Fatalf("expected final event: complete, got %+v", events[3])
	}
	be.mu.Lock()
	if be.watchHdr.Get("X-Onto-Scenario") != "sc-7" || be.watchLast != "10" {
		t.Fatalf("expected X-Onto-Scenario=sc-7 and lastEventId=10, got hdr=%v last=%q", be.watchHdr, be.watchLast)
	}
	be.mu.Unlock()

	// 3. Action mutation with returnEdits: true returns read-trimmed modifiedObjects and hiddenEditCount.
	mutBody, _ := json.Marshal(map[string]any{
		"query": `mutation {
			assignWorkOrder(parameters: { workOrder: "WO-1", technician: "T-1" }, returnEdits: true) {
				actionRid status hiddenEditCount
				modifiedObjects { type pk version properties redacted }
			}
		}`,
	})
	mutResp, err := http.Post(srv.URL+"/graphql", "application/json", bytes.NewReader(mutBody))
	if err != nil {
		t.Fatalf("mutation returnEdits: %v", err)
	}
	rawMut, _ := io.ReadAll(mutResp.Body)
	mutResp.Body.Close()
	if !strings.Contains(string(rawMut), `"WO-1"`) || !strings.Contains(string(rawMut), `"modifiedObjects"`) || !strings.Contains(string(rawMut), `"cost"`) {
		t.Fatalf("expected modifiedObjects with redacted cost in mutation returnEdits response, got %s", rawMut)
	}
}

func TestGraphQLSubscriptionClosesOnTokenExpiry(t *testing.T) {
	ont := loadOntology(t)
	be := &sseMockBackend{fakeBackend: &fakeBackend{}}

	// Upstream stays open until client disconnects.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ready\nid: 1\ndata: {\"cursor\":1}\n\n")
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()

	realProxy := &mcp.Backend{QueryURL: upstream.URL, ActionURL: upstream.URL, Ontology: ont.APIName}
	be.watchFn = func(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error) {
		return realProxy.WatchObjectSet(ctx, h, body, lastEventID)
	}

	gw := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth: expiringAuth{
			p:         auth.Principal{ID: "alice", OrgID: "default"},
			expiresAt: time.Now().Add(120 * time.Millisecond),
		},
		Limits: Limits{SubscriptionReauthInterval: 50 * time.Millisecond},
	}
	srv := httptest.NewServer(gw.Routes())
	defer srv.Close()

	subPayload, _ := json.Marshal(map[string]any{
		"query": `subscription { watchObjectSet(objectType: "WorkOrder") { seq op pk } }`,
	})
	resp, err := http.Post(srv.URL+"/graphql", "application/json", bytes.NewReader(subPayload))
	if err != nil {
		t.Fatalf("subscription POST: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)
	if !strings.Contains(body, "TOKEN_EXPIRED") || !strings.Contains(body, "event: complete") {
		t.Fatalf("expected TOKEN_EXPIRED and event: complete when JWT expires mid-stream, got:\n%s", body)
	}
}

// Proxies close a connection on which nothing arrives, so a quiet subscription sends comments, which clients ignore.
func TestGraphQLSubscriptionSendsCommentsWhileQuiet(t *testing.T) {
	ont := loadOntology(t)
	be := &sseMockBackend{fakeBackend: &fakeBackend{}}

	// Upstream has no event until the test has seen the comments.
	change := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: ready\nid: 1\ndata: {\"cursor\":1}\n\n")
		flusher.Flush()
		select {
		case <-change:
			_, _ = io.WriteString(w, "event: UPDATED\nid: 2\ndata: {\"seq\":2,\"op\":\"UPDATED\",\"pk\":\"WO-1\"}\n\n")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	realProxy := &mcp.Backend{QueryURL: upstream.URL, ActionURL: upstream.URL, Ontology: ont.APIName}
	be.watchFn = func(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error) {
		return realProxy.WatchObjectSet(ctx, h, body, lastEventID)
	}
	gw := &Gateway{Ontologies: fixedOnt{ont}, Backend: be, Limits: Limits{SubscriptionKeepAlive: 20 * time.Millisecond}}
	srv := httptest.NewServer(gw.Routes())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	subPayload, _ := json.Marshal(map[string]any{
		"query": `subscription { watchObjectSet(objectType: "WorkOrder") { seq op pk } }`,
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/graphql", bytes.NewReader(subPayload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("subscription POST: %v", err)
	}
	defer resp.Body.Close()

	comments := 0
	var after strings.Builder
	for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
		if sc.Text() == ": keepalive" {
			if comments++; comments == 3 {
				close(change)
			}
		} else if comments >= 3 {
			after.WriteString(sc.Text() + "\n")
		}
	}
	if comments < 3 {
		t.Fatalf("got %d comments while nothing happened, want at least 3", comments)
	}
	if got := after.String(); !strings.Contains(got, `"UPDATED"`) || !strings.Contains(got, "event: complete") {
		t.Fatalf("the change after the comments did not arrive, got:\n%s", got)
	}
}
