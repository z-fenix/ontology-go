package audit

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/tenant"
)

func TestReadLogHashChainAndTamperDetection(t *testing.T) {
	store := NewMemoryReadAuditStore()
	ctx := tenant.WithOrg(context.Background(), "default")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := store.RecordRead(ctx, ReadAuditEvent{
				Ontology:      "mro",
				Channel:       "rest",
				Operation:     "GET",
				Actor:         "alice",
				ObjectType:    "WorkOrder",
				ObjectPK:      "WO-001",
				Sensitivity:   "CONFIDENTIAL",
				ReturnedCount: 1,
				Outcome:       "ALLOWED",
				RecordedAt:    time.Now().UTC().Add(time.Duration(idx) * time.Millisecond),
			})
			if err != nil {
				t.Errorf("RecordRead: %v", err)
			}
		}(i)
	}
	wg.Wait()

	events, err := store.ListReads(ctx, ReadAuditFilter{OrgID: "default", Limit: 50})
	if err != nil {
		t.Fatalf("ListReads: %v", err)
	}
	if len(events) != 8 {
		t.Fatalf("expected 8 events, got %d", len(events))
	}
	if !VerifyReadLogChain(events) {
		t.Fatalf("expected valid hash chain across concurrent writes")
	}

	// Tamper with one event -> chain verification MUST fail.
	events[2].Actor = "mallory"
	if VerifyReadLogChain(events) {
		t.Fatalf("expected tampered read audit log to fail verification")
	}
}

func TestReadAuditSensitivityAndFailClosedPolicy(t *testing.T) {
	if !ShouldFailClosed(ReadAuditEvent{Operation: "GET", Sensitivity: "CONFIDENTIAL"}, ModeSensitive) {
		t.Error("CONFIDENTIAL read must fail-closed in sensitive mode")
	}
	if !ShouldFailClosed(ReadAuditEvent{Operation: "GET", Markings: []string{"EXPORT_CONTROL"}}, ModeSensitive) {
		t.Error("marked object read must fail-closed in sensitive mode")
	}
	if !ShouldFailClosed(ReadAuditEvent{Operation: "ATTACHMENT_DOWNLOAD"}, ModeSensitive) {
		t.Error("attachment download must fail-closed in sensitive mode")
	}
	if ShouldFailClosed(ReadAuditEvent{Operation: "SEARCH", Sensitivity: "INTERNAL"}, ModeSensitive) {
		t.Error("non-sensitive internal search should not fail-closed in sensitive mode")
	}
	if !ShouldFailClosed(ReadAuditEvent{Operation: "SEARCH", Sensitivity: "INTERNAL"}, ModeAllSync) {
		t.Error("all_sync mode must fail-closed on every read")
	}

	req := httptest.NewRequest("GET", "/x", nil)
	if got := ChannelFromRequest(req); got != "rest" {
		t.Errorf("default channel = %q, want rest", got)
	}
	req.Header.Set(HeaderChannel, "MCP")
	if got := ChannelFromRequest(req); got != "mcp" {
		t.Errorf("mcp channel = %q, want mcp", got)
	}
	if h1, h2 := QueryHash(map[string]any{"a": 1}), QueryHash(map[string]any{"a": 1}); h1 == "" || h1 != h2 {
		t.Errorf("QueryHash unstable: %q vs %q", h1, h2)
	}
}
