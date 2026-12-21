package engine

import (
	"context"
	"testing"
)

func TestParquetExchangeEncodeDecodeRoundtrip(t *testing.T) {
	cols := []string{"id", "count", "cost", "active"}
	rows := []map[string]any{
		{"id": "WO-1", "count": int64(3), "cost": 125.5, "active": true},
		{"id": "WO-2", "count": int64(7), "cost": 890.25, "active": false},
	}
	raw, err := encodeRowsToParquet(cols, rows)
	if err != nil {
		t.Fatalf("encodeRowsToParquet: %v", err)
	}
	if len(raw) < 16 {
		t.Fatalf("encoded parquet unexpectedly tiny (%d bytes)", len(raw))
	}
	outRows, outCols, err := decodeParquetToRows(context.Background(), raw)
	if err != nil {
		t.Fatalf("decodeParquetToRows: %v", err)
	}
	if len(outCols) != 4 || len(outRows) != 2 {
		t.Fatalf("unexpected decoded shape: cols=%v rows=%+v", outCols, outRows)
	}
	if outRows[0]["id"] != "WO-1" || outRows[0]["count"] != int64(3) || outRows[0]["cost"] != 125.5 || outRows[0]["active"] != true {
		t.Fatalf("row 0 roundtrip mismatch: %+v", outRows[0])
	}
	if outRows[1]["id"] != "WO-2" || outRows[1]["active"] != false {
		t.Fatalf("row 1 roundtrip mismatch: %+v", outRows[1])
	}
}
