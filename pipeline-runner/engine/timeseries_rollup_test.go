package engine

import (
	"context"
	"math"
	"testing"
)

func TestDuckDBTimeSeriesRollupDataset(t *testing.T) {
	eng := &Engine{
		Cfg: Config{MemoryLimit: "256MB", Threads: 2, TempBaseDir: t.TempDir()},
		Iceberg: &stubIcebergBackend{
			branches: map[string]*DatasetPreviewResult{
				"main": {
					Dataset:    "telemetry_ts",
					Branch:     "main",
					SnapshotID: 42,
					Columns:    []string{"sensor_id", "recorded_at", "reading"},
					Rows: []map[string]any{
						{"sensor_id": "S-1", "recorded_at": "2026-06-01T10:00:10Z", "reading": 100.0},
						{"sensor_id": "S-1", "recorded_at": "2026-06-01T10:04:50Z", "reading": 120.0},
						{"sensor_id": "S-1", "recorded_at": "2026-06-01T10:05:10Z", "reading": 140.0},
						{"sensor_id": "S-2", "recorded_at": "2026-06-01T10:00:30Z", "reading": 50.0},
						{"sensor_id": "S-2", "recorded_at": "2026-06-01T10:03:00Z", "reading": 70.0},
						{"sensor_id": "S-OTHER", "recorded_at": "2026-06-01T10:00:30Z", "reading": 999.0},
					},
				},
			},
		},
	}

	res, err := eng.TimeSeriesRollupDataset(context.Background(), TimeSeriesRollupRequest{
		Namespace:       "default__fleet",
		Dataset:         "telemetry_ts",
		Branch:          "main",
		SeriesIDColumn:  "sensor_id",
		TimestampColumn: "recorded_at",
		ValueColumn:     "reading",
		SeriesIDs:       []string{"S-1", "S-2"},
		From:            "2026-06-01T10:00:00Z",
		To:              "2026-06-01T11:00:00Z",
		BucketSeconds:   300,
		Agg:             "avg",
		LimitPerSeries:  10,
	})
	if err != nil {
		t.Fatalf("TimeSeriesRollupDataset avg: %v", err)
	}
	if len(res.Series["S-OTHER"]) != 0 {
		t.Fatalf("unrequested S-OTHER leaked into rollup")
	}
	s1 := res.Series["S-1"]
	if len(s1) != 2 || math.Abs(s1[0].Value-110.0) > 1e-6 || math.Abs(s1[1].Value-140.0) > 1e-6 {
		t.Fatalf("unexpected S-1 avg buckets: %+v", s1)
	}
	s2 := res.Series["S-2"]
	if len(s2) != 1 || math.Abs(s2[0].Value-60.0) > 1e-6 {
		t.Fatalf("unexpected S-2 avg buckets: %+v", s2)
	}

	// Verify last aggregation, draft branch fallback to main, and limit truncation.
	lastRes, err := eng.TimeSeriesRollupDataset(context.Background(), TimeSeriesRollupRequest{
		Namespace:       "default__fleet",
		Dataset:         "telemetry_ts",
		Branch:          "unforked-draft",
		FallbackToMain:  true,
		SeriesIDColumn:  "sensor_id",
		TimestampColumn: "recorded_at",
		ValueColumn:     "reading",
		SeriesIDs:       []string{"S-1"},
		From:            "2026-06-01T10:00:00Z",
		To:              "2026-06-01T11:00:00Z",
		BucketSeconds:   300,
		Agg:             "last",
		LimitPerSeries:  1,
	})
	if err != nil {
		t.Fatalf("TimeSeriesRollupDataset last: %v", err)
	}
	if lastRes.Branch != "main" {
		t.Fatalf("expected fallback branch main, got %q", lastRes.Branch)
	}
	if !lastRes.Truncated["S-1"] || len(lastRes.Series["S-1"]) != 1 || lastRes.Series["S-1"][0].Value != 140.0 {
		t.Fatalf("expected truncated most-recent bucket 140.0, got %+v truncated=%+v", lastRes.Series["S-1"], lastRes.Truncated)
	}
}
