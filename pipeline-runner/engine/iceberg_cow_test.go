package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func writeTestParquetFile(t *testing.T, path string, cols []string, rows []map[string]any) {
	t.Helper()
	raw, err := encodeRowsToParquet(cols, rows)
	if err != nil {
		t.Fatalf("encodeRowsToParquet(%s): %v", path, err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readTestParquetFile(t *testing.T, path string) ([]map[string]any, []string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	rows, cols, err := decodeParquetToRows(context.Background(), raw)
	if err != nil {
		t.Fatalf("decodeParquetToRows(%s): %v", path, err)
	}
	return rows, cols
}

func TestExecuteOutOfCoreIcebergCoWMergePartialUpdateDeleteWhenAndSpill(t *testing.T) {
	dir := t.TempDir()
	extPath := filepath.Join(dir, "existing.parquet")
	incPath := filepath.Join(dir, "incoming.parquet")

	writeTestParquetFile(t, extPath, []string{"id", "status", "owner", "notes"}, []map[string]any{
		{"id": "WO-1", "status": "OPEN", "owner": "alice", "notes": "keep-me"},
		{"id": "WO-2", "status": "OPEN", "owner": "bob", "notes": "untouched"},
		{"id": "WO-DEL", "status": "OPEN", "owner": "carol", "notes": "remove-me"},
	})
	writeTestParquetFile(t, incPath, []string{"id", "status", "_op"}, []map[string]any{
		{"id": "WO-1", "status": "TRIAGED", "_op": "UPSERT"},
		{"id": "WO-1", "status": "IN_PROGRESS", "_op": "UPSERT"}, // duplicate key: latest wins
		{"id": "WO-DEL", "status": "CLOSED", "_op": "DELETE"},
		{"id": "WO-3", "status": "OPEN", "_op": "UPSERT"},
	})

	// 1. partialUpdate=true + deleteWhen preserves owner/notes on WO-1 and deletes WO-DEL.
	outPartial := filepath.Join(dir, "out_partial.parquet")
	_, nPartial, err := ExecuteOutOfCoreIcebergCoW(
		context.Background(), IcebergModeMerge,
		extPath, []string{"id", "status", "owner", "notes"},
		incPath, []string{"id", "status", "_op"},
		outPartial,
		IcebergWriteOptions{MergeKeys: []string{"id"}, DeleteWhen: `_op = 'DELETE'`, PartialUpdate: true, MemoryLimit: "64MB", TempDir: dir},
	)
	if err != nil {
		t.Fatalf("out-of-core partial merge: %v", err)
	}
	if nPartial != 3 {
		t.Fatalf("expected 3 merged rows, got %d", nPartial)
	}
	rowsPartial, _ := readTestParquetFile(t, outPartial)
	byID := map[string]map[string]any{}
	for _, r := range rowsPartial {
		byID[fmt.Sprint(r["id"])] = r
	}
	if byID["WO-1"]["status"] != "IN_PROGRESS" || byID["WO-1"]["owner"] != "alice" || byID["WO-1"]["notes"] != "keep-me" {
		t.Fatalf("partialUpdate did not preserve omitted columns on WO-1: %+v", byID["WO-1"])
	}
	if _, deletedFound := byID["WO-DEL"]; deletedFound {
		t.Fatalf("expected WO-DEL to be deleted by deleteWhen")
	}
	if byID["WO-2"]["owner"] != "bob" || byID["WO-3"]["status"] != "OPEN" {
		t.Fatalf("unexpected WO-2/WO-3 rows: %+v / %+v", byID["WO-2"], byID["WO-3"])
	}

	// 2. partialUpdate=false clears omitted columns on matched WO-1 while preserving untouched WO-2.
	outFull := filepath.Join(dir, "out_full.parquet")
	_, _, err = ExecuteOutOfCoreIcebergCoW(
		context.Background(), IcebergModeMerge,
		extPath, []string{"id", "status", "owner", "notes"},
		incPath, []string{"id", "status", "_op"},
		outFull,
		IcebergWriteOptions{MergeKeys: []string{"id"}, DeleteWhen: `_op = 'DELETE'`, PartialUpdate: false, MemoryLimit: "64MB", TempDir: dir},
	)
	if err != nil {
		t.Fatalf("out-of-core full merge: %v", err)
	}
	rowsFull, _ := readTestParquetFile(t, outFull)
	fullByID := map[string]map[string]any{}
	for _, r := range rowsFull {
		fullByID[fmt.Sprint(r["id"])] = r
	}
	if fullByID["WO-1"]["owner"] != nil || fullByID["WO-2"]["owner"] != "bob" {
		t.Fatalf("full replace mismatch: WO-1=%+v WO-2=%+v", fullByID["WO-1"], fullByID["WO-2"])
	}

	// 3. Large-batch spill test under constrained 64MB memory_limit (25,000 existing + 10,000 incoming).
	const existingN = 25000
	bigExt := make([]map[string]any, existingN)
	for i := 0; i < existingN; i++ {
		bigExt[i] = map[string]any{"id": fmt.Sprintf("K-%06d", i), "val": int64(i), "tag": "orig"}
	}
	bigInc := make([]map[string]any, 10000)
	for i := 0; i < 10000; i++ {
		op := "UPSERT"
		if i < 500 {
			op = "DELETE"
		}
		bigInc[i] = map[string]any{"id": fmt.Sprintf("K-%06d", i), "val": int64(i * 10), "_op": op}
	}
	bigExtPath := filepath.Join(dir, "big_ext.parquet")
	bigIncPath := filepath.Join(dir, "big_inc.parquet")
	bigOutPath := filepath.Join(dir, "big_out.parquet")
	writeTestParquetFile(t, bigExtPath, []string{"id", "val", "tag"}, bigExt)
	writeTestParquetFile(t, bigIncPath, []string{"id", "val", "_op"}, bigInc)

	_, bigCount, err := ExecuteOutOfCoreIcebergCoW(
		context.Background(), IcebergModeMerge,
		bigExtPath, []string{"id", "val", "tag"},
		bigIncPath, []string{"id", "val", "_op"},
		bigOutPath,
		IcebergWriteOptions{MergeKeys: []string{"id"}, DeleteWhen: `_op = 'DELETE'`, PartialUpdate: true, MemoryLimit: "64MB", TempDir: dir},
	)
	if err != nil {
		t.Fatalf("large out-of-core spill merge: %v", err)
	}
	if bigCount != existingN-500 {
		t.Fatalf("expected %d rows after deleting 500 keys, got %d", existingN-500, bigCount)
	}
}

func TestExecuteOutOfCoreIcebergCoWSCD2HistoryOrderAndCloseDeleted(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	extPath := filepath.Join(dir, "scd_ext.parquet")
	incPath := filepath.Join(dir, "scd_inc.parquet")
	writeTestParquetFile(t, extPath, []string{"asset_id", "status", "seq", SCD2ValidFromColumn, SCD2ValidToColumn, SCD2IsCurrentColumn}, []map[string]any{
		{"asset_id": "A-1", "status": "ACTIVE", "seq": int64(1), SCD2ValidFromColumn: t0.Format(time.RFC3339Nano), SCD2ValidToColumn: nil, SCD2IsCurrentColumn: true},
		{"asset_id": "A-2", "status": "ACTIVE", "seq": int64(1), SCD2ValidFromColumn: t0.Format(time.RFC3339Nano), SCD2ValidToColumn: nil, SCD2IsCurrentColumn: true},
		{"asset_id": "A-3", "status": "IDLE", "seq": int64(1), SCD2ValidFromColumn: t0.Format(time.RFC3339Nano), SCD2ValidToColumn: nil, SCD2IsCurrentColumn: true},
	})
	// A-1 unchanged; A-2 vanishes (closed when closeDeletedRows=true); A-3 transitions IDLE -> MAINT -> ACTIVE ordered by seq.
	writeTestParquetFile(t, incPath, []string{"asset_id", "status", "seq"}, []map[string]any{
		{"asset_id": "A-1", "status": "ACTIVE", "seq": int64(1)},
		{"asset_id": "A-3", "status": "ACTIVE", "seq": int64(3)},
		{"asset_id": "A-3", "status": "MAINT", "seq": int64(2)},
	})

	outPath := filepath.Join(dir, "scd_out.parquet")
	_, count, err := ExecuteOutOfCoreIcebergCoW(
		context.Background(), IcebergModeSCDType2,
		extPath, []string{"asset_id", "status", "seq", SCD2ValidFromColumn, SCD2ValidToColumn, SCD2IsCurrentColumn},
		incPath, []string{"asset_id", "status", "seq"},
		outPath,
		IcebergWriteOptions{
			BusinessKeys:     []string{"asset_id"},
			OrderByColumn:    "seq",
			CloseDeletedRows: true,
			NowFunc:          func() time.Time { return t1 },
			MemoryLimit:      "64MB",
			TempDir:          dir,
		},
	)
	if err != nil {
		t.Fatalf("out-of-core SCD2: %v", err)
	}
	// Expected rows: A-1 (1 active), A-2 (1 closed), A-3 (1 old closed + MAINT closed + ACTIVE current = 3) -> total 5.
	if count != 5 {
		t.Fatalf("expected 5 SCD2 rows, got %d", count)
	}
	rows, _ := readTestParquetFile(t, outPath)
	var a1Active, a2Closed, a3MaintClosed, a3ActiveCurrent bool
	for _, r := range rows {
		switch r["asset_id"] {
		case "A-1":
			if isTruthyBool(r[SCD2IsCurrentColumn]) && r[SCD2ValidFromColumn] == t0.Format(time.RFC3339Nano) {
				a1Active = true
			}
		case "A-2":
			if !isTruthyBool(r[SCD2IsCurrentColumn]) && r[SCD2ValidToColumn] == t1.Format(time.RFC3339Nano) {
				a2Closed = true
			}
		case "A-3":
			if r["status"] == "MAINT" && !isTruthyBool(r[SCD2IsCurrentColumn]) && r[SCD2ValidFromColumn] == t1.Format(time.RFC3339Nano) && r[SCD2ValidToColumn] == t1.Add(time.Millisecond).Format(time.RFC3339Nano) {
				a3MaintClosed = true
			}
			if r["status"] == "ACTIVE" && isTruthyBool(r[SCD2IsCurrentColumn]) && r[SCD2ValidFromColumn] == t1.Add(time.Millisecond).Format(time.RFC3339Nano) && r[SCD2ValidToColumn] == nil {
				a3ActiveCurrent = true
			}
		}
	}
	if !a1Active || !a2Closed || !a3MaintClosed || !a3ActiveCurrent {
		t.Fatalf("unexpected SCD2 output rows (a1=%v a2=%v a3Maint=%v a3Cur=%v): %+v", a1Active, a2Closed, a3MaintClosed, a3ActiveCurrent, rows)
	}
}

func TestExecuteOutOfCoreIcebergCoWPreservesTypeOnAllNullIncomingColumn(t *testing.T) {
	dir := t.TempDir()
	extPath := filepath.Join(dir, "ext_typed.parquet")
	incPath := filepath.Join(dir, "inc_all_null.parquet")
	outPath := filepath.Join(dir, "out_typed.parquet")

	writeTestParquetFile(t, extPath, []string{"id", "cost"}, []map[string]any{
		{"id": "A-1", "cost": 12.5},
	})
	// cost is all-nil here so writeTestParquetFile writes it as physical VARCHAR NULL;
	// out-of-core MERGE must keep cost as DOUBLE rather than promoting 12.5 to "12.5".
	writeTestParquetFile(t, incPath, []string{"id", "cost"}, []map[string]any{
		{"id": "A-2", "cost": nil},
	})

	_, count, err := ExecuteOutOfCoreIcebergCoW(
		context.Background(), IcebergModeMerge,
		extPath, []string{"id", "cost"},
		incPath, []string{"id", "cost"},
		outPath,
		IcebergWriteOptions{MergeKeys: []string{"id"}, MemoryLimit: "64MB", TempDir: dir},
	)
	if err != nil {
		t.Fatalf("out-of-core merge with all-null column: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 merged rows, got %d", count)
	}
	rows, _ := readTestParquetFile(t, outPath)
	byID := map[string]map[string]any{}
	for _, r := range rows {
		byID[fmt.Sprint(r["id"])] = r
	}
	cost, ok := byID["A-1"]["cost"].(float64)
	if !ok || cost != 12.5 {
		t.Fatalf("expected A-1 cost float64(12.5), got %T (%v)", byID["A-1"]["cost"], byID["A-1"]["cost"])
	}
	if byID["A-2"]["cost"] != nil {
		t.Fatalf("expected A-2 cost nil, got %T (%v)", byID["A-2"]["cost"], byID["A-2"]["cost"])
	}
}
