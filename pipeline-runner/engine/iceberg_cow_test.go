package engine

import (
	"testing"
	"time"
)

func TestComputeIcebergCoWMergePartialUpdatePreservesOmittedColumns(t *testing.T) {
	existingCols := []string{"id", "status", "owner", "notes"}
	existingRows := []map[string]any{
		{"id": "WO-1", "status": "OPEN", "owner": "alice", "notes": "keep-me"},
		{"id": "WO-2", "status": "OPEN", "owner": "bob", "notes": "untouched"},
	}
	incomingCols := []string{"id", "status"}
	incomingRows := []map[string]any{
		{"id": "WO-1", "status": "IN_PROGRESS"},
		{"id": "WO-3", "status": "OPEN"},
	}

	// 1. partialUpdate = true preserves owner & notes on matched row WO-1.
	merged, _, err := ComputeIcebergCoWMergeWithOptions(existingCols, existingRows, incomingCols, incomingRows, []string{"id"}, "", true)
	if err != nil {
		t.Fatalf("partialUpdate merge: %v", err)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged rows, got %d", len(merged))
	}
	if merged[0]["status"] != "IN_PROGRESS" || merged[0]["owner"] != "alice" || merged[0]["notes"] != "keep-me" {
		t.Fatalf("partialUpdate did not preserve omitted columns on WO-1: %+v", merged[0])
	}

	// 2. partialUpdate = false replaces matched row WO-1 cleanly with incoming projection.
	replaced, _, err := ComputeIcebergCoWMergeWithOptions(existingCols, existingRows, incomingCols, incomingRows, []string{"id"}, "", false)
	if err != nil {
		t.Fatalf("full-replace merge: %v", err)
	}
	if _, hasOwner := replaced[0]["owner"]; hasOwner {
		t.Fatalf("expected full replace to omit unprovided owner column, got %+v", replaced[0])
	}
}

func TestComputeIcebergCoWSCD2CloseDeletedRowsTombstoneClosure(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	existingCols := []string{"asset_id", "status", SCD2ValidFromColumn, SCD2ValidToColumn, SCD2IsCurrentColumn}
	existingRows := []map[string]any{
		{
			"asset_id":          "A-1",
			"status":            "ACTIVE",
			SCD2ValidFromColumn: t0.Format(time.RFC3339Nano),
			SCD2ValidToColumn:   nil,
			SCD2IsCurrentColumn: true,
		},
		{
			"asset_id":          "A-2",
			"status":            "ACTIVE",
			SCD2ValidFromColumn: t0.Format(time.RFC3339Nano),
			SCD2ValidToColumn:   nil,
			SCD2IsCurrentColumn: true,
		},
	}
	// Full snapshot incoming feed contains only A-1 (unchanged); A-2 vanished from upstream.
	incomingCols := []string{"asset_id", "status"}
	incomingRows := []map[string]any{
		{"asset_id": "A-1", "status": "ACTIVE"},
	}

	// 1. closeDeletedRows = true closes A-2 with _valid_to = t1 and _is_current = false.
	out, _, err := ComputeIcebergCoWSCD2WithOptions(existingCols, existingRows, incomingCols, incomingRows, []string{"asset_id"}, "", t1, true)
	if err != nil {
		t.Fatalf("SCD2 closeDeletedRows: %v", err)
	}
	var a1Current, a2Closed bool
	for _, r := range out {
		switch r["asset_id"] {
		case "A-1":
			if isTruthyBool(r[SCD2IsCurrentColumn]) && r[SCD2ValidToColumn] == nil {
				a1Current = true
			}
		case "A-2":
			if !isTruthyBool(r[SCD2IsCurrentColumn]) && r[SCD2ValidToColumn] == t1.Format(time.RFC3339Nano) {
				a2Closed = true
			}
		}
	}
	if !a1Current || !a2Closed {
		t.Fatalf("expected A-1 active and A-2 closed at %s, got %+v", t1.Format(time.RFC3339Nano), out)
	}

	// 2. closeDeletedRows = false leaves A-2 active (delta feed compatibility).
	deltaOut, _, err := ComputeIcebergCoWSCD2WithOptions(existingCols, existingRows, incomingCols, incomingRows, []string{"asset_id"}, "", t1, false)
	if err != nil {
		t.Fatalf("SCD2 delta feed: %v", err)
	}
	for _, r := range deltaOut {
		if r["asset_id"] == "A-2" && !isTruthyBool(r[SCD2IsCurrentColumn]) {
			t.Fatalf("expected A-2 to remain current when closeDeletedRows=false, got %+v", r)
		}
	}
}
