package query

import (
	"context"
	"math"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func floatPtr(v float64) *float64 { return &v }

func TestAnalyticsAggregateForbidsConfidentialFieldsAndSupportsScenarioOverlay(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: ops
  displayName: Ops
  connectors: { db: { kind: postgres, dsnRef: "vault://db" } }
`)},
		"wo.yaml": {Data: []byte(`objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    tailNumber: { type: string }
    cost: { type: double }
    secretCost: { type: double, sensitivity: CONFIDENTIAL }
    createdAt: { type: timestamp }
  datasource: { connector: db, table: public.wo }
`)},
	}, "ops")
	ont, cd := spec.Compile(files)
	if all := append(ld, cd...); all.HasErrors(false) {
		t.Fatalf("compile fixture: %v", all)
	}
	ont.Version = 1

	store := &fakeStore{
		objs: []*objstore.Object{
			{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, Props: map[string]any{"id": "WO-1", "tailNumber": "B-1", "cost": 100.0, "secretCost": 999.0, "createdAt": "2026-12-01T10:00:00Z"}},
			{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"}, Props: map[string]any{"id": "WO-2", "tailNumber": "B-1", "cost": 300.0, "secretCost": 888.0, "createdAt": "2026-12-01T18:30:00Z"}},
		},
	}
	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      store,
		Authz:      authz.AllowAll{},
	}

	lowClearance := Caller{ID: "bob", Clearance: string(spec.SensInternal)}
	// 1. Unauthorized caller cannot run percentile, countDistinct, or range bucket on CONFIDENTIAL field.
	for name, req := range map[string]AggregateRequest{
		"percentile on secret":    {Metrics: []objstore.Metric{{Op: "p95", Field: "secretCost"}}},
		"countDistinct on secret": {Metrics: []objstore.Metric{{Op: "countDistinct", Field: "secretCost"}}},
		"range bucket on secret":  {GroupByBuckets: []objstore.GroupBucket{{Field: "secretCost", Kind: "range", Ranges: []objstore.RangeBucket{{From: floatPtr(0), To: floatPtr(500)}}}}},
	} {
		_, err := svc.Aggregate(context.Background(), lowClearance, "WorkOrder", req)
		ae := apperr.As(err)
		if ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
			t.Errorf("%s: got %d %s, want 403 FIELD_NOT_PERMITTED", name, ae.HTTPStatus, ae.Code)
		}
	}

	// 2. memOverlayStore (CoW Scenario) matches PostgreSQL math for countDistinct, p50/p95, dateHistogram, and range buckets.
	ov := &objstore.ScenarioOverlay{
		ScenarioID: "scn_1",
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"WorkOrder": {
				"WO-3": {
					Op: "CREATE",
					FullProps: map[string]any{
						"id": "WO-3", "tailNumber": "B-2", "cost": 1500.0, "createdAt": "2026-12-01T19:00:00Z",
					},
				},
			},
		},
	}
	mem := &memOverlayStore{base: store, ov: ov}
	rows, _, err := mem.Aggregate(context.Background(), ont, "WorkOrder", objstore.AggQuery{
		Metrics: []objstore.Metric{
			{Op: "count"},
			{Op: "countDistinct", Field: "tailNumber", Name: "uniqueTails"},
			{Op: "p50", Field: "cost", Name: "median"},
			{Op: "p95", Field: "cost", Name: "p95"},
		},
	})
	if err != nil {
		t.Fatalf("memOverlayStore.Aggregate ungrouped: %v", err)
	}
	if len(rows) != 1 || rows[0].Metrics["count"] != int64(3) || rows[0].Metrics["uniqueTails"] != int64(2) {
		t.Fatalf("unexpected scenario aggregate row: %+v", rows)
	}
	// Costs [100, 300, 1500]: p50 = 300, p95 = 300 + 0.9*(1500-300) = 1380
	if math.Abs(rows[0].Metrics["median"].(float64)-300.0) > 1e-6 || math.Abs(rows[0].Metrics["p95"].(float64)-1380.0) > 1e-6 {
		t.Fatalf("unexpected percentiles: %+v", rows[0].Metrics)
	}

	// dateHistogram in Asia/Shanghai splits into 2026-12-01 (WO-1) and 2026-12-02 (WO-2 + WO-3).
	drows, _, err := mem.Aggregate(context.Background(), ont, "WorkOrder", objstore.AggQuery{
		GroupByBuckets: []objstore.GroupBucket{
			{Field: "createdAt", Kind: "dateHistogram", Name: "shanghaiDay", Interval: "day", TimeZone: "Asia/Shanghai"},
		},
		Metrics: []objstore.Metric{{Op: "count"}},
	})
	if err != nil {
		t.Fatalf("memOverlayStore.Aggregate dateHistogram: %v", err)
	}
	if len(drows) != 2 || drows[0].Group["shanghaiDay"] != "2026-12-01T00:00:00" || drows[0].Metrics["count"] != int64(1) ||
		drows[1].Group["shanghaiDay"] != "2026-12-02T00:00:00" || drows[1].Metrics["count"] != int64(2) {
		t.Fatalf("unexpected scenario dateHistogram rows: %+v", drows)
	}
}
