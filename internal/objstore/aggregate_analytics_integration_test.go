//go:build integration

package objstore

import (
	"math"
	"testing"
	"time"
)

func TestAnalyticsAggregationsPostgreSQL19(t *testing.T) {
	ctx, pool, ont, store := setup(t)
	create := func(typ, pk string, props map[string]any) Edit {
		return Edit{Op: OpCreate, Ref: ObjectRef{Type: typ, PK: pk}, Changes: props}
	}

	// Seed 4 WorkOrders spanning UTC day boundary (to verify Asia/Shanghai timezone bucketing),
	// repeated tailNumbers (to verify countDistinct), and numeric costs (to verify percentile_cont & range buckets).
	if _, err := apply(ctx, pool, store, ont,
		create("WorkOrder", "WO-1", map[string]any{
			"summary": "S1", "status": "OPEN", "tailNumber": "B-1001", "priority": 1, "estimatedCost": "100",
			"dueAt": time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		}),
		create("WorkOrder", "WO-2", map[string]any{
			"summary": "S2", "status": "OPEN", "tailNumber": "B-1001", "priority": 2, "estimatedCost": "200",
			"dueAt": time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		}),
		create("WorkOrder", "WO-3", map[string]any{
			"summary": "S3", "status": "OPEN", "tailNumber": "B-1002", "priority": 3, "estimatedCost": "300",
			"dueAt": time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC), // 2026-12-02 02:30 Asia/Shanghai
		}),
		create("WorkOrder", "WO-4", map[string]any{
			"summary": "S4", "status": "DONE", "tailNumber": "B-1003", "priority": 5, "estimatedCost": "1500",
			"dueAt": time.Date(2026, 12, 1, 19, 0, 0, 0, time.UTC), // 2026-12-02 03:00 Asia/Shanghai
		}),
	); err != nil {
		t.Fatalf("seed WorkOrders: %v", err)
	}

	// 1. Ungrouped countDistinct + p50 + p95 on decimal estimatedCost.
	rows, _, err := store.Aggregate(ctx, ont, "WorkOrder", AggQuery{
		Metrics: []Metric{
			{Op: "count"},
			{Op: "countDistinct", Field: "tailNumber", Name: "uniqueTails"},
			{Op: "p50", Field: "estimatedCost", Name: "p50Cost"},
			{Op: "p95", Field: "estimatedCost", Name: "p95Cost"},
		},
	})
	if err != nil {
		t.Fatalf("Aggregate ungrouped: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	if rows[0].Metrics["uniqueTails"] != int64(3) {
		t.Fatalf("uniqueTails = %v, want 3", rows[0].Metrics["uniqueTails"])
	}
	// Costs [100, 200, 300, 1500]: p50 = 250, p95 = 300 + 0.85*(1500-300) = 1320
	if math.Abs(rows[0].Metrics["p50Cost"].(float64)-250.0) > 1e-6 {
		t.Fatalf("p50Cost = %v, want 250", rows[0].Metrics["p50Cost"])
	}
	if math.Abs(rows[0].Metrics["p95Cost"].(float64)-1320.0) > 1e-6 {
		t.Fatalf("p95Cost = %v, want 1320", rows[0].Metrics["p95Cost"])
	}

	// 2. dateHistogram in Asia/Shanghai splits into 2026-12-01 (2 rows) and 2026-12-02 (2 rows).
	drows, _, err := store.Aggregate(ctx, ont, "WorkOrder", AggQuery{
		GroupByBuckets: []GroupBucket{
			{Field: "dueAt", Kind: "dateHistogram", Name: "shanghaiDay", Interval: "day", TimeZone: "Asia/Shanghai"},
		},
		Metrics: []Metric{
			{Op: "count"},
			{Op: "countDistinct", Field: "tailNumber", Name: "tails"},
		},
	})
	if err != nil {
		t.Fatalf("Aggregate dateHistogram: %v", err)
	}
	if len(drows) != 2 {
		t.Fatalf("expected 2 day buckets in Asia/Shanghai, got %+v", drows)
	}
	if drows[0].Group["shanghaiDay"] != "2026-12-01T00:00:00" || drows[0].Metrics["count"] != int64(2) || drows[0].Metrics["tails"] != int64(1) {
		t.Fatalf("unexpected day 1 bucket: %+v", drows[0])
	}
	if drows[1].Group["shanghaiDay"] != "2026-12-02T00:00:00" || drows[1].Metrics["count"] != int64(2) || drows[1].Metrics["tails"] != int64(2) {
		t.Fatalf("unexpected day 2 bucket: %+v", drows[1])
	}

	// 3. Numeric rangeBuckets [0, 500) -> 3 rows, [500, +inf) -> 1 row.
	rrows, _, err := store.Aggregate(ctx, ont, "WorkOrder", AggQuery{
		GroupByBuckets: []GroupBucket{
			{
				Field: "estimatedCost",
				Kind:  "range",
				Name:  "tier",
				Ranges: []RangeBucket{
					{Label: "standard", From: f64Ptr(0), To: f64Ptr(500)},
					{Label: "major", From: f64Ptr(500)},
				},
			},
		},
		Metrics: []Metric{{Op: "count"}},
	})
	if err != nil {
		t.Fatalf("Aggregate rangeBuckets: %v", err)
	}
	gotTier := map[string]int64{}
	for _, r := range rrows {
		gotTier[r.Group["tier"].(string)] = r.Metrics["count"].(int64)
	}
	if gotTier["standard"] != 3 || gotTier["major"] != 1 {
		t.Fatalf("unexpected range bucket counts: %+v", gotTier)
	}

	// 4. ObjectSetAggregate carries GroupByBuckets + countDistinct + p95 identically!
	osRows, _, err := store.ObjectSetAggregate(ctx, ont, ObjectSetAggQuery{
		Set: &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "WorkOrder"}},
		GroupByBuckets: []GroupBucket{
			{Field: "dueAt", Kind: "dateHistogram", Name: "day", Interval: "day", TimeZone: "UTC"},
		},
		Metrics: []Metric{
			{Op: "countDistinct", Field: "tailNumber", Name: "tails"},
			{Op: "p95", Field: "estimatedCost", Name: "p95"},
		},
	})
	if err != nil {
		t.Fatalf("ObjectSetAggregate: %v", err)
	}
	// In UTC all 4 are on 2026-12-01!
	if len(osRows) != 1 || osRows[0].Group["day"] != "2026-12-01T00:00:00" || osRows[0].Metrics["tails"] != int64(3) {
		t.Fatalf("unexpected ObjectSetAggregate UTC bucket: %+v", osRows)
	}
}
