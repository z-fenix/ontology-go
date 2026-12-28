package usage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

type memSink struct {
	mu      sync.Mutex
	batches [][]Delta
	fail    bool
}

func (m *memSink) FlushDeltas(_ context.Context, deltas []Delta) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("db unavailable")
	}
	cp := make([]Delta, len(deltas))
	copy(cp, deltas)
	m.batches = append(m.batches, cp)
	return nil
}

func TestRecorderConcurrentShardedFlushAndRequeueOnError(t *testing.T) {
	sink := &memSink{}
	rec := NewRecorderWithSink(sink, 50*time.Millisecond)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				rec.RecordRead("org-a", "mro", KindObjectType, "Aircraft", "", "osdk/ts/mro")
				rec.RecordWrite("org-a", "mro", KindActionType, "createOrder", "", "osdk/python/mro")
				rec.RecordError("org-b", "mro", KindFunctionType, "riskScore", "", "mcp/claude")
			}
		}()
	}
	wg.Wait()

	// Simulate transient flush error: counts must be re-queued without loss.
	sink.fail = true
	if err := rec.Flush(context.Background()); err == nil {
		t.Fatal("expected flush error")
	}
	sink.fail = false
	if err := rec.Flush(context.Background()); err != nil {
		t.Fatalf("second flush failed: %v", err)
	}
	if len(sink.batches) != 1 || len(sink.batches[0]) != 3 {
		t.Fatalf("expected 1 batch of 3 deltas, got %+v", sink.batches)
	}
	byKey := map[string]Delta{}
	for _, d := range sink.batches[0] {
		byKey[d.Key.OrgID+":"+d.Key.AssetKind+":"+d.Key.AssetName+":"+d.Key.ConsumerID] = d
	}
	if got := byKey["org-a:OBJECT_TYPE:Aircraft:osdk/ts/mro"].ReadCount; got != 800 {
		t.Fatalf("Aircraft ReadCount = %d, want 800", got)
	}
	if got := byKey["org-a:ACTION_TYPE:createOrder:osdk/python/mro"].WriteCount; got != 800 {
		t.Fatalf("createOrder WriteCount = %d, want 800", got)
	}
	if got := byKey["org-b:FUNCTION_TYPE:riskScore:mcp/claude"].ErrorCount; got != 800 {
		t.Fatalf("riskScore ErrorCount = %d, want 800", got)
	}
}

func TestWriteDeprecationHeadersRFC8594EarliestSunset(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteDeprecationHeaders(rr,
		DeprecatedHit{Kind: KindObjectType, Name: "Order", Status: spec.StatusActive},
		DeprecatedHit{Kind: KindProperty, Name: "Order.oldCode", Status: spec.StatusDeprecated, SunsetAt: "2027-08-15T12:00:00Z"},
		DeprecatedHit{Kind: KindActionType, Name: "legacyUpdate", Status: spec.StatusDeprecated, SunsetAt: "2027-06-01T00:00:00Z"},
	)
	if got := rr.Header().Get("Deprecation"); got != "true" {
		t.Fatalf("Deprecation header = %q, want true", got)
	}
	if got := rr.Header().Get("Sunset"); got != "Tue, 01 Jun 2027 00:00:00 GMT" {
		t.Fatalf("Sunset header = %q, want Tue, 01 Jun 2027 00:00:00 GMT", got)
	}
	if got := rr.Header().Get("X-Onto-Deprecated-Assets"); got != "ACTION_TYPE:legacyUpdate,PROPERTY:Order.oldCode" {
		t.Fatalf("X-Onto-Deprecated-Assets = %q", got)
	}

	rrClean := httptest.NewRecorder()
	WriteDeprecationHeaders(rrClean, DeprecatedHit{Kind: KindObjectType, Name: "Order", Status: spec.StatusActive})
	if rrClean.Header().Get("Deprecation") != "" || rrClean.Header().Get("Sunset") != "" {
		t.Fatalf("expected no deprecation headers for active asset, got %+v", rrClean.Header())
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(ClientHeader, "  osdk/ts/fleet app\r\n ")
	if got := ConsumerFromRequest(req); got != "osdk/ts/fleet_app" {
		t.Fatalf("ConsumerFromRequest = %q", got)
	}
}
