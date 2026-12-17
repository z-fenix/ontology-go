package idgen

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUUIDv7AndULIDAndSnowflakeMonotonicity(t *testing.T) {
	u1 := NewUUIDv7()
	u2 := NewUUIDv7()
	if len(u1) != 36 || u1 == u2 {
		t.Fatalf("unexpected uuidv7 pair: %q, %q", u1, u2)
	}

	prevULID := NewULID()
	for i := 0; i < 200; i++ {
		cur := NewULID()
		if len(cur) != 26 || cur <= prevULID {
			t.Fatalf("ULID not strictly monotonic at %d: prev=%q cur=%q", i, prevULID, cur)
		}
		prevULID = cur
	}

	sf := NewSnowflakeGenerator(42)
	const workers = 16
	const perWorker = 200
	var mu sync.Mutex
	seen := make(map[int64]struct{}, workers*perWorker)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				id := sf.Next()
				mu.Lock()
				if _, dup := seen[id]; dup {
					t.Errorf("duplicate snowflake id %d", id)
				}
				seen[id] = struct{}{}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

func TestCodeRulePreviewAllocateScopesAndResets(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	eng := NewEngine(store)

	day1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	eng.now = func() time.Time { return day1 }

	rule := Rule{
		Ontology:    "supply_chain",
		APIName:     "shipment_code",
		DisplayName: "发运单号规则",
		ResetPolicy: ResetDaily,
		Timezone:    "UTC",
		ScopeFields: []string{"warehouseId"},
		Enabled:     true,
		Segments: []Segment{
			{Kind: SegConst, Value: "SHP-"},
			{Kind: SegField, Field: "warehouseId", Upper: true, Default: "GLOBAL"},
			{Kind: SegConst, Value: "-"},
			{Kind: SegDate, Format: "YYYYMMDD"},
			{Kind: SegConst, Value: "-"},
			{Kind: SegSeq, Width: 4, Start: 1, Step: 1},
			{Kind: SegChecksum},
		},
	}
	if err := store.UpsertRule(ctx, rule); err != nil {
		t.Fatalf("UpsertRule: %v", err)
	}

	// Preview must NOT advance the sequence watermark.
	p1, err := eng.Preview(ctx, "supply_chain", "shipment_code", map[string]any{"warehouseId": "WH-SG"})
	if err != nil {
		t.Fatalf("Preview 1: %v", err)
	}
	p2, err := eng.Preview(ctx, "supply_chain", "shipment_code", map[string]any{"warehouseId": "WH-SG"})
	if err != nil {
		t.Fatalf("Preview 2: %v", err)
	}
	if p1.Code != p2.Code || !strings.HasPrefix(p1.Code, "SHP-WHSG-20261217-0001") {
		t.Fatalf("preview mutated or misformatted: p1=%q p2=%q", p1.Code, p2.Code)
	}

	// Allocate advances sequence strictly.
	a1, err := eng.Allocate(ctx, "supply_chain", "shipment_code", map[string]any{"warehouseId": "WH-SG"})
	if err != nil || a1.Code != p1.Code {
		t.Fatalf("Allocate 1 mismatch: got=%v want=%q err=%v", a1, p1.Code, err)
	}
	a2, err := eng.Allocate(ctx, "supply_chain", "shipment_code", map[string]any{"warehouseId": "WH-SG"})
	if err != nil || !strings.HasPrefix(a2.Code, "SHP-WHSG-20261217-0002") {
		t.Fatalf("Allocate 2 mismatch: got=%v err=%v", a2, err)
	}

	// Independent scope starts cleanly at 0001.
	b1, err := eng.Allocate(ctx, "supply_chain", "shipment_code", map[string]any{"warehouseId": "WH-MEM"})
	if err != nil || !strings.HasPrefix(b1.Code, "SHP-WHMEM-20261217-0001") {
		t.Fatalf("Scoped allocate mismatch: got=%v err=%v", b1, err)
	}

	// Daily reset on next day starts cleanly at 0001.
	eng.now = func() time.Time { return day2 }
	aNextDay, err := eng.Allocate(ctx, "supply_chain", "shipment_code", map[string]any{"warehouseId": "WH-SG"})
	if err != nil || !strings.HasPrefix(aNextDay.Code, "SHP-WHSG-20261218-0001") {
		t.Fatalf("Daily reset mismatch: got=%v err=%v", aNextDay, err)
	}

	// Draft placeholder check.
	draft := DraftCodeForRule(&rule, "SHP")
	if !IsDraftPlaceholder(draft) || !strings.HasPrefix(draft, "SIM-SHP-") {
		t.Fatalf("unexpected draft placeholder: %q", draft)
	}
}

func TestCodeRuleConcurrentAllocationZeroDuplicates(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	eng := NewEngine(store)
	if err := store.UpsertRule(ctx, Rule{
		Ontology:    "mro",
		APIName:     "wo_seq",
		ResetPolicy: ResetMonthly,
		Enabled:     true,
		Segments: []Segment{
			{Kind: SegConst, Value: "WO-"},
			{Kind: SegDate, Format: "YYYYMM"},
			{Kind: SegConst, Value: "-"},
			{Kind: SegSeq, Width: 5, Start: 1, Step: 1},
		},
	}); err != nil {
		t.Fatal(err)
	}

	const goroutines = 50
	const each = 20
	var mu sync.Mutex
	seen := make(map[string]struct{}, goroutines*each)
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				res, err := eng.Allocate(ctx, "mro", "wo_seq", nil)
				if err != nil {
					t.Errorf("Allocate: %v", err)
					return
				}
				mu.Lock()
				if _, dup := seen[res.Code]; dup {
					t.Errorf("duplicate allocated code: %q", res.Code)
				}
				seen[res.Code] = struct{}{}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != goroutines*each {
		t.Fatalf("expected %d unique codes, got %d", goroutines*each, len(seen))
	}
}
