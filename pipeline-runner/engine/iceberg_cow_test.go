package engine

import (
	"testing"
	"time"
)

func TestComputeIcebergCoWMergeUpsertAndDeleteWhen(t *testing.T) {
	existing := []map[string]any{
		{"order_id": "O-1", "status": "OPEN", "amount": 100.0},
		{"order_id": "O-2", "status": "OPEN", "amount": 200.0},
		{"order_id": "O-3", "status": "OPEN", "amount": 300.0},
	}
	incoming := []map[string]any{
		{"order_id": "O-1", "status": "SHIPPED", "amount": 105.0, "_op": "UPSERT"},
		{"order_id": "O-2", "status": "CANCELLED", "amount": 200.0, "_op": "DELETE"},
		{"order_id": "O-4", "status": "OPEN", "amount": 400.0, "_op": "UPSERT"},
	}

	merged, cols, err := ComputeIcebergCoWMerge(
		[]string{"order_id", "status", "amount"}, existing,
		[]string{"order_id", "status", "amount", "_op"}, incoming,
		[]string{"order_id"},
		"_op = 'DELETE'",
	)
	if err != nil {
		t.Fatalf("ComputeIcebergCoWMerge failed: %v", err)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged rows (O-1 updated, O-2 deleted, O-3 kept, O-4 inserted), got %d: %#v", len(merged), merged)
	}
	byID := map[string]map[string]any{}
	for _, r := range merged {
		byID[r["order_id"].(string)] = r
	}
	if byID["O-1"]["status"] != "SHIPPED" || byID["O-1"]["amount"] != 105.0 {
		t.Fatalf("O-1 not upserted: %#v", byID["O-1"])
	}
	if _, exists := byID["O-2"]; exists {
		t.Fatalf("O-2 should have been deleted by deleteWhen")
	}
	if byID["O-3"]["amount"] != 300.0 || byID["O-4"]["amount"] != 400.0 {
		t.Fatalf("O-3 or O-4 unexpected: %#v", byID)
	}
	if len(cols) < 4 {
		t.Fatalf("expected merged columns including _op, got %v", cols)
	}

	// Reject SQL injection in deleteWhen
	if err := ValidateSafeDeleteWhen("_op = 'DELETE'; DROP TABLE x"); err == nil {
		t.Fatalf("expected SQL injection deleteWhen to be rejected")
	}
}

func TestComputeIcebergCoWSCDType2HistoryClosingAndUnchangedNoOp(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 6, 2, 10, 0, 0, 0, time.UTC)

	batch1 := []map[string]any{
		{"sku": "SKU-1", "price": 10.0, "tier": "STD", "seq": 1},
		{"sku": "SKU-2", "price": 20.0, "tier": "PRO", "seq": 1},
	}
	snap1, cols1, err := ComputeIcebergCoWSCD2(nil, nil, []string{"sku", "price", "tier", "seq"}, batch1, []string{"sku"}, "seq", t0)
	if err != nil {
		t.Fatalf("SCD2 batch1 failed: %v", err)
	}
	if len(snap1) != 2 {
		t.Fatalf("expected 2 active rows, got %d", len(snap1))
	}
	for _, r := range snap1 {
		if r[SCD2IsCurrentColumn] != true || r[SCD2ValidFromColumn] != t0.Format(time.RFC3339Nano) || r[SCD2ValidToColumn] != nil {
			t.Fatalf("unexpected initial SCD2 metadata: %#v", r)
		}
	}

	// Batch 2: SKU-1 price changes -> closes old row & opens new; SKU-2 unchanged -> no-op; SKU-3 new -> opened.
	batch2 := []map[string]any{
		{"sku": "SKU-1", "price": 12.5, "tier": "STD", "seq": 2},
		{"sku": "SKU-2", "price": 20.0, "tier": "PRO", "seq": 1},
		{"sku": "SKU-3", "price": 30.0, "tier": "ENT", "seq": 1},
	}
	snap2, _, err := ComputeIcebergCoWSCD2(cols1, snap1, []string{"sku", "price", "tier", "seq"}, batch2, []string{"sku"}, "seq", t1)
	if err != nil {
		t.Fatalf("SCD2 batch2 failed: %v", err)
	}
	// Expect 4 rows total: 1 closed (SKU-1 v1) + 3 current (SKU-1 v2, SKU-2 v1, SKU-3 v1)
	if len(snap2) != 4 {
		t.Fatalf("expected 4 total SCD2 rows, got %d: %#v", len(snap2), snap2)
	}
	closedCount := 0
	currentCount := 0
	for _, r := range snap2 {
		if r[SCD2IsCurrentColumn] == false {
			closedCount++
			if r["sku"] != "SKU-1" || r["price"] != 10.0 || r[SCD2ValidToColumn] != t1.Format(time.RFC3339Nano) {
				t.Fatalf("unexpected closed SCD2 row: %#v", r)
			}
		} else {
			currentCount++
			if r["sku"] == "SKU-1" && (r["price"] != 12.5 || r[SCD2ValidFromColumn] != t1.Format(time.RFC3339Nano)) {
				t.Fatalf("SKU-1 active row not updated: %#v", r)
			}
			if r["sku"] == "SKU-2" && r[SCD2ValidFromColumn] != t0.Format(time.RFC3339Nano) {
				t.Fatalf("unchanged SKU-2 should retain original _valid_from: %#v", r)
			}
		}
	}
	if closedCount != 1 || currentCount != 3 {
		t.Fatalf("expected 1 closed and 3 current rows, got closed=%d current=%d", closedCount, currentCount)
	}
}
