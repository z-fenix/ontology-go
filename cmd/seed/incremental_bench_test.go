package main

import (
	"testing"
)

func TestSummarizeIncrementalBench(t *testing.T) {
	rounds := []IncrementalBenchRound{
		{Round: 1, Updated: 800, Inserted: 200, TotalRows: 1000, SyncMs: 250.0, RowsPerSec: 4000},
		{Round: 2, Updated: 800, Inserted: 200, TotalRows: 1000, SyncMs: 200.0, RowsPerSec: 5000},
		{Round: 3, Updated: 800, Inserted: 200, TotalRows: 1000, SyncMs: 400.0, RowsPerSec: 2500},
		{Round: 4, Updated: 800, Inserted: 200, TotalRows: 1000, SyncMs: 300.0, RowsPerSec: 3333.3},
		{Round: 5, Updated: 800, Inserted: 200, TotalRows: 1000, SyncMs: 220.0, RowsPerSec: 4545.5},
	}
	rep := summarizeIncrementalBench("mro", "WorkOrder", 10_000_000, 1000, 0.8, 5000, rounds)
	if rep.BaselineRows != 10_000_000 || rep.TotalMutated != 5000 {
		t.Fatalf("unexpected totals: %+v", rep)
	}
	if rep.SyncP50Ms != 250.0 {
		t.Errorf("SyncP50Ms = %.2f, want 250.0", rep.SyncP50Ms)
	}
	if rep.SyncP95Ms != 400.0 || rep.SyncMaxMs != 400.0 {
		t.Errorf("SyncP95Ms=%.2f SyncMaxMs=%.2f, want 400.0", rep.SyncP95Ms, rep.SyncMaxMs)
	}
	// 5000 rows / 1.37s = 3649.6 rows/s
	if rep.AvgRowsPerSec < 3640 || rep.AvgRowsPerSec > 3660 {
		t.Errorf("AvgRowsPerSec = %.1f, want ~3649.6", rep.AvgRowsPerSec)
	}
}
