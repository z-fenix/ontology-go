package objstore

import (
	"math"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileAnalyticsFixture(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: ops
  displayName: Ops
  connectors: { db: { kind: postgres, dsnRef: "vault://db" } }
`)},
		"order.yaml": {Data: []byte(`objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string }
    tailNumber: { type: string }
    priority: { type: integer }
    cost: { type: double }
    createdAt: { type: timestamp }
    dueDate: { type: date }
  datasource: { connector: db, table: public.wo }
`)},
	}, "ops")
	ont, cdiags := spec.Compile(files)
	if all := append(diags, cdiags...); all.HasErrors(false) {
		t.Fatalf("compile fixture: %v", all)
	}
	return ont
}

func f64Ptr(v float64) *float64 { return &v }

func TestCompileAnalyticsAggregateSQL(t *testing.T) {
	ont := compileAnalyticsFixture(t)

	sqlStr, args, groups, metrics, _, err := CompileAggregateSQL(ont, "WorkOrder", AggQuery{
		GroupByBuckets: []GroupBucket{
			{Field: "createdAt", Kind: "dateHistogram", Name: "dayBucket", Interval: "day", TimeZone: "Asia/Shanghai"},
			{
				Field: "cost",
				Kind:  "range",
				Name:  "costTier",
				Ranges: []RangeBucket{
					{Label: "low", From: f64Ptr(0), To: f64Ptr(1000)},
					{Label: "high", From: f64Ptr(1000)},
				},
			},
		},
		Metrics: []Metric{
			{Op: "count"},
			{Op: "countDistinct", Field: "tailNumber", Name: "uniqueAircraft"},
			{Op: "p95", Field: "cost"},
			{Op: "percentile", Field: "priority", Percentile: f64Ptr(0.5), Name: "medianPriority"},
		},
	})
	if err != nil {
		t.Fatalf("CompileAggregateSQL: %v", err)
	}
	for _, want := range []string{
		"date_trunc(",
		"AT TIME ZONE",
		"CASE WHEN",
		"count(DISTINCT",
		"percentile_cont(",
		"WITHIN GROUP (ORDER BY",
		"GROUP BY 1, 2",
	} {
		if !strings.Contains(sqlStr, want) {
			t.Errorf("SQL missing %q:\n%s", want, sqlStr)
		}
	}
	if len(groups) != 2 || groups[0].key != "dayBucket" || groups[1].key != "costTier" {
		t.Fatalf("unexpected groups: %+v", groups)
	}
	if len(metrics) != 4 || metrics[1].name != "uniqueAircraft" || metrics[2].name != "p95_cost" || metrics[3].name != "medianPriority" {
		t.Fatalf("unexpected metrics: %+v", metrics)
	}
	if len(args) < 7 {
		t.Fatalf("expected parameterized args for interval/tz/ranges/percentiles, got %v", args)
	}

	// Reject invalid percentile & non-numeric percentile & invalid timezone & non-date dateHistogram.
	for name, q := range map[string]AggQuery{
		"bad percentile >1": {Metrics: []Metric{{Op: "percentile", Field: "cost", Percentile: f64Ptr(1.2)}}},
		"non-numeric p95":   {Metrics: []Metric{{Op: "p95", Field: "status"}}},
		"bad timezone":      {GroupByBuckets: []GroupBucket{{Field: "createdAt", Kind: "dateHistogram", Interval: "day", TimeZone: "Mars/Olympus"}}},
		"bad interval":      {GroupByBuckets: []GroupBucket{{Field: "createdAt", Kind: "dateHistogram", Interval: "century"}}},
		"non-date hist":     {GroupByBuckets: []GroupBucket{{Field: "status", Kind: "dateHistogram", Interval: "day"}}},
		"inverted range":    {GroupByBuckets: []GroupBucket{{Field: "cost", Kind: "range", Ranges: []RangeBucket{{From: f64Ptr(100), To: f64Ptr(50)}}}}},
	} {
		if _, _, _, _, _, err := CompileAggregateSQL(ont, "WorkOrder", q); err == nil {
			t.Errorf("%s: expected validation error, got nil", name)
		}
	}
}

func TestEvalPercentileDateHistogramAndRangeBuckets(t *testing.T) {
	// Linear interpolation matching PostgreSQL percentile_cont.
	got := EvalPercentile([]float64{10, 20, 30, 40}, 0.95)
	if math.Abs(got.(float64)-38.5) > 1e-9 {
		t.Fatalf("EvalPercentile(p95) = %v, want 38.5", got)
	}
	// Timezone-aware dateHistogram (2026-12-01T18:30:00Z is 2026-12-02T02:30:00+08:00 in Asia/Shanghai!).
	b, err := EvalDateHistogramBucket("2026-12-01T18:30:00Z", &spec.Property{Type: spec.TypeRef{Base: spec.TTimestamp}}, "day", "Asia/Shanghai")
	if err != nil || b != "2026-12-02T00:00:00" {
		t.Fatalf("EvalDateHistogramBucket(Asia/Shanghai) = %v, err=%v; want 2026-12-02T00:00:00", b, err)
	}
	// Range bucket [0, 100), [100, +inf).
	ranges := []RangeBucket{{Label: "small", From: f64Ptr(0), To: f64Ptr(100)}, {Label: "large", From: f64Ptr(100)}}
	if got := EvalRangeBucket(99.9, ranges); got != "small" {
		t.Fatalf("EvalRangeBucket(99.9) = %v, want small", got)
	}
	if got := EvalRangeBucket(100.0, ranges); got != "large" {
		t.Fatalf("EvalRangeBucket(100.0) = %v, want large", got)
	}
}
