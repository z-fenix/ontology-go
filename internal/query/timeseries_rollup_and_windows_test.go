package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

type rollupStubStore struct {
	objs []*objstore.Object
}

func (s rollupStubStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, o := range s.objs {
		for _, r := range refs {
			if o.Ref == r {
				out[r] = o
			}
		}
	}
	return out, nil
}
func (s rollupStubStore) Links(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int) ([]*objstore.Object, error) {
	return nil, nil
}
func (s rollupStubStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return s.objs, false, nil
}
func (s rollupStubStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}
func (s rollupStubStore) ObjectSetSearch(_ context.Context, _ *spec.CompiledOntology, q objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	lim := q.Limit
	if lim <= 0 || lim > len(s.objs) {
		lim = len(s.objs)
	}
	return s.objs[:lim], nil, nil
}
func (s rollupStubStore) ObjectSetAggregate(context.Context, *spec.CompiledOntology, objstore.ObjectSetAggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}
func (s rollupStubStore) InterfaceSearch(context.Context, *spec.CompiledOntology, string, objstore.InterfaceSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	return nil, nil, nil
}
func (s rollupStubStore) InterfaceAggregate(context.Context, *spec.CompiledOntology, string, objstore.InterfaceAggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func TestDetectWindowsThresholdMinDurationMaxGapOngoingAndZscoreChain(t *testing.T) {
	base := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	// Sequence spaced every 5 minutes:
	// idx 0 (08:00): 500 (normal)
	// idx 1 (08:05): 710 (single-point glitch -> 0s duration -> filtered by minDuration=10m)
	// idx 2 (08:10): 500
	// idx 3 (08:15): 720 (window 1 start)
	// idx 4 (08:20): 760
	// idx 5 (08:25): 500 (5m gap <= maxGap 10m -> bridged!)
	// idx 6 (08:30): 800 (window 1 end -> 15m duration, peak 800, 3 triggered points)
	// idx 7 (08:35): 500
	// idx 8 (08:40): 500
	// idx 9 (08:45): 730 (window 2 start, ongoing!)
	// idx 10 (08:50): 750
	// idx 11 (08:55): 770 (window 2 end at tail -> 10m duration, ongoing=true!)
	vals := []float64{500, 710, 500, 720, 760, 500, 800, 500, 500, 730, 750, 770}
	pts := make([]TimeSeriesPoint, len(vals))
	for i, v := range vals {
		pts[i] = TimeSeriesPoint{Timestamp: base.Add(time.Duration(i*5) * time.Minute), Value: v}
	}

	thr := 700.0
	res, err := RunTimeSeriesFormulaPipelineWithOrigins(
		map[string][]TimeSeriesPoint{"egt": pts},
		map[string]string{"egt": "degC"},
		map[string][2]string{"egt": {"Aircraft", "9V-SKA"}},
		[]TimeSeriesFormulaStep{
			{
				Output:         "overheat",
				Op:             "detectWindows",
				Input:          "egt",
				ThresholdOp:    "gt",
				ThresholdValue: &thr,
				MinDuration:    "10m",
				MaxGap:         "10m",
			},
		},
	)
	if err != nil {
		t.Fatalf("detectWindows threshold: %v", err)
	}
	var winSeries *TimeSeriesFormulaSeries
	for i := range res {
		if res[i].Alias == "overheat" {
			winSeries = &res[i]
		}
	}
	if winSeries == nil || len(winSeries.Windows) != 2 {
		t.Fatalf("expected 2 merged windows (glitch filtered out), got %+v", winSeries)
	}
	w0, w1 := winSeries.Windows[0], winSeries.Windows[1]
	if !w0.Start.Equal(base.Add(15*time.Minute)) || !w0.End.Equal(base.Add(30*time.Minute)) || w0.DurationSeconds != 900 || w0.PointCount != 3 || w0.PeakValue != 800 || w0.Ongoing {
		t.Fatalf("unexpected window[0]: %+v", w0)
	}
	if w0.ObjectType != "Aircraft" || w0.PK != "9V-SKA" {
		t.Fatalf("expected lineage Aircraft/9V-SKA on window[0], got %+v", w0)
	}
	if !w1.Start.Equal(base.Add(45*time.Minute)) || !w1.End.Equal(base.Add(55*time.Minute)) || w1.DurationSeconds != 600 || !w1.Ongoing || w1.PeakValue != 770 {
		t.Fatalf("unexpected ongoing window[1]: %+v", w1)
	}

	// Verify 2-step zscoreAnomaly -> detectWindows chain preserves origin lineage and flags high spike.
	zVals := []float64{100, 101, 99, 100, 101, 100, 99, 100, 101, 100, 260, 270, 100, 100}
	zPts := make([]TimeSeriesPoint, len(zVals))
	for i, v := range zVals {
		zPts[i] = TimeSeriesPoint{Timestamp: base.Add(time.Duration(i*5) * time.Minute), Value: v}
	}
	zRes, err := RunTimeSeriesFormulaPipelineWithOrigins(
		map[string][]TimeSeriesPoint{"vib": zPts},
		map[string]string{"vib": "mm/s"},
		map[string][2]string{"vib": {"Turbine", "T-01"}},
		[]TimeSeriesFormulaStep{
			{Output: "zs", Op: "zscoreAnomaly", Input: "vib", Window: 8, Sigma: 2.0},
			{Output: "zwins", Op: "detectWindows", Input: "zs", MinDuration: "0s"},
		},
	)
	if err != nil {
		t.Fatalf("zscoreAnomaly -> detectWindows: %v", err)
	}
	zw := zRes[len(zRes)-1]
	if len(zw.Windows) == 0 || zw.Windows[0].ObjectType != "Turbine" || zw.Windows[0].PK != "T-01" {
		t.Fatalf("expected >=1 zscore anomaly window with Turbine/T-01 lineage, got %+v", zw.Windows)
	}

	// Verify > 500 windows truncation guardrail.
	manyPts := make([]TimeSeriesPoint, 0, 1200)
	for i := 0; i < 600; i++ {
		manyPts = append(manyPts,
			TimeSeriesPoint{Timestamp: base.Add(time.Duration(i*2) * time.Minute), Value: 900},
			TimeSeriesPoint{Timestamp: base.Add(time.Duration(i*2+1) * time.Minute), Value: 100},
		)
	}
	capRes, err := RunTimeSeriesFormulaPipeline(
		map[string][]TimeSeriesPoint{"s": manyPts},
		map[string]string{"s": "degC"},
		[]TimeSeriesFormulaStep{{Output: "w", Op: "detectWindows", Input: "s", ThresholdOp: "gt", ThresholdValue: &thr}},
	)
	if err != nil {
		t.Fatalf("cap test: %v", err)
	}
	capSeries := capRes[len(capRes)-1]
	if len(capSeries.Windows) != MaxDetectedTimeWindows || !capSeries.WindowsTruncated {
		t.Fatalf("expected 500 truncated windows, got len=%d truncated=%v", len(capSeries.Windows), capSeries.WindowsTruncated)
	}
}

func TestClickHouseAndPGBatchRollupSQLCompilation(t *testing.T) {
	from := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	to := from.Add(2 * time.Hour)

	pgSQL, pgArgs, err := compilePGBatchRollupSQL("telemetry.engine_egt", []string{"s1", "s2"}, from, to, 15*time.Minute, "avg")
	if err != nil {
		t.Fatalf("compilePGBatchRollupSQL avg: %v", err)
	}
	for _, want := range []string{"date_bin(", "ANY($2::text[])", "ts >= $3 AND ts < $4", "GROUP BY series_id, bucket", "avg(value::float8)"} {
		if !strings.Contains(pgSQL, want) {
			t.Fatalf("expected %q in PG batch SQL:\n%s", want, pgSQL)
		}
	}
	if len(pgArgs) != 4 {
		t.Fatalf("expected 4 PG args, got %d", len(pgArgs))
	}

	pgLastSQL, _, err := compilePGBatchRollupSQL("telemetry.engine_egt", []string{"s1"}, from, to, 15*time.Minute, "last")
	if err != nil || !strings.Contains(pgLastSQL, "DISTINCT ON (series_id, bucket)") {
		t.Fatalf("expected DISTINCT ON for PG last rollup, got err=%v sql=%s", err, pgLastSQL)
	}

	chSQL, chArgs, err := compileClickHouseBatchRollupSQL("analytics.engine_egt", []string{"s1", "s2", "s3"}, from, to, 5*time.Minute, "last")
	if err != nil {
		t.Fatalf("compileClickHouseBatchRollupSQL: %v", err)
	}
	for _, want := range []string{"toStartOfInterval(ts, INTERVAL 300 SECOND)", "argMax(toFloat64(value), ts)", "series_id IN (?, ?, ?)", "GROUP BY series_id, bucket"} {
		if !strings.Contains(chSQL, want) {
			t.Fatalf("expected %q in ClickHouse batch SQL:\n%s", want, chSQL)
		}
	}
	if len(chArgs) != 5 {
		t.Fatalf("expected 5 ClickHouse args (3 series + from + to), got %d", len(chArgs))
	}
}

func TestTimeSeriesRollupHTTPConcurrencyGuardrailsEmptyVsFailClosed(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	var inflight int32
	var maxInflight int32
	var failSeries atomic.Bool

	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt32(&inflight, 1)
		for {
			prev := atomic.LoadInt32(&maxInflight)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxInflight, prev, cur) {
				break
			}
		}
		defer atomic.AddInt32(&inflight, -1)
		time.Sleep(15 * time.Millisecond)

		sid := r.URL.Query().Get("seriesId")
		if failSeries.Load() {
			http.Error(w, "upstream overloaded", http.StatusServiceUnavailable)
			return
		}
		if sid == "sid-nodata" {
			_ = json.NewEncoder(w).Encode(map[string]any{"points": []any{}})
			return
		}
		if strings.Contains(sid, "AC-NULL-PTR") {
			t.Errorf("must not query external HTTP timeseries for NULL pointer object: %s", sid)
		}
		val := 600.0
		if strings.HasPrefix(sid, "sid-high-") {
			val = 700.0
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"points": []map[string]any{
				{"ts": base.Format(time.RFC3339), "value": val},
				{"ts": base.Add(10 * time.Minute).Format(time.RFC3339), "value": val + 20},
			},
		})
	}))
	defer tsSrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "fleet_unit",
		Version: 3,
		Connectors: map[string]spec.Connector{
			"ts_http":   {Kind: "timeseries_http", BaseURL: tsSrv.URL},
			"ts_denied": {Kind: "timeseries_http", BaseURL: "https://blocked.example.internal"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Aircraft": {
				APIName:       "Aircraft",
				PrimaryKey:    "tail",
				TitleProperty: "tail",
				PropertyOrder: []string{"tail", "fleet", "secretFleet", "egt", "blockedEgt"},
				Properties: map[string]*spec.Property{
					"tail":        {APIName: "tail", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
					"fleet":       {APIName: "fleet", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"secretFleet": {APIName: "secretFleet", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensConfidential},
					"egt": {
						APIName: "egt", Type: spec.TypeRef{Base: spec.TTimeSeries}, Sensitivity: spec.SensInternal,
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts_http", Endpoint: "/points", DefaultUnit: "degC"},
					},
					"blockedEgt": {
						APIName: "blockedEgt", Type: spec.TypeRef{Base: spec.TTimeSeries}, Sensitivity: spec.SensInternal,
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts_denied", Endpoint: "/points"},
					},
				},
			},
		},
	}

	// Build 14 objects: 6 in fleet A (val 600), 6 in fleet B (val 700), 1 explicit empty pointer, 1 zero-point series.
	objs := make([]*objstore.Object, 0, 14)
	for i := 0; i < 6; i++ {
		pk := fmt.Sprintf("AC-A-%d", i)
		objs = append(objs, &objstore.Object{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk}, RID: "ri.obj." + pk, Version: 1,
			Props: map[string]any{"tail": pk, "fleet": "ALPHA", "secretFleet": "S1", "egt": map[string]any{"seriesId": fmt.Sprintf("sid-low-%d", i)}},
		})
	}
	for i := 0; i < 6; i++ {
		pk := fmt.Sprintf("AC-B-%d", i)
		objs = append(objs, &objstore.Object{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk}, RID: "ri.obj." + pk, Version: 1,
			Props: map[string]any{"tail": pk, "fleet": "BETA", "secretFleet": "S2", "egt": map[string]any{"seriesId": fmt.Sprintf("sid-high-%d", i)}},
		})
	}
	objs = append(objs,
		&objstore.Object{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-EMPTY-PTR"}, RID: "ri.obj.empty", Version: 1,
			Props: map[string]any{"tail": "AC-EMPTY-PTR", "fleet": "ALPHA", "egt": map[string]any{"seriesId": ""}},
		},
		&objstore.Object{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-NULL-PTR"}, RID: "ri.obj.null", Version: 1,
			Props: map[string]any{"tail": "AC-NULL-PTR", "fleet": "ALPHA"},
		},
		&objstore.Object{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-NO-DATA"}, RID: "ri.obj.nodata", Version: 1,
			Props: map[string]any{"tail": "AC-NO-DATA", "fleet": "BETA", "egt": map[string]any{"seriesId": "sid-nodata"}},
		},
	)

	vexec := NewVirtualTableExecutor(webhook.EnvSecrets{}, nil)
	svc := &Service{
		Ontologies: virtualStaticOnt{ont},
		Store:      rollupStubStore{objs: objs},
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{},
		Virtual:    vexec,
	}

	caller := Caller{ID: "alice", OrgID: "default", Clearance: "INTERNAL"}
	res, err := svc.RollupTimeSeries(context.Background(), caller, TimeSeriesRollupRequest{
		ObjectSet:    objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:     "egt",
		From:         base.Format(time.RFC3339),
		To:           base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:     "10m",
		PerObjectAgg: "avg",
		FleetMetrics: []string{"mean", "min", "max", "p50", "p95", "count"},
		GroupBy:      "fleet",
	})
	if err != nil {
		t.Fatalf("RollupTimeSeries HTTP: %v", err)
	}
	if atomic.LoadInt32(&maxInflight) > MaxTimeSeriesHTTPConcurrency {
		t.Fatalf("HTTP worker concurrency exceeded cap %d: observed %d", MaxTimeSeriesHTTPConcurrency, maxInflight)
	}
	if res.EvaluatedObjects != 15 || res.SeriesWithData != 12 || res.EmptySeriesCount != 3 {
		t.Fatalf("unexpected series counts: evaluated=%d withData=%d empty=%d", res.EvaluatedObjects, res.SeriesWithData, res.EmptySeriesCount)
	}
	if len(res.Buckets) != 2 || math.Abs(res.Buckets[0].Metrics["mean"]-650) > 1e-6 || res.Buckets[0].Metrics["min"] != 600 || res.Buckets[0].Metrics["max"] != 700 {
		t.Fatalf("unexpected overall fleet buckets: %+v", res.Buckets)
	}
	if len(res.Groups) != 2 || res.Groups[0].GroupKey != "ALPHA" || res.Groups[0].Buckets[0].Metrics["mean"] != 600 || res.Groups[1].GroupKey != "BETA" || res.Groups[1].Buckets[0].Metrics["mean"] != 700 {
		t.Fatalf("unexpected groupBy cohorts: %+v", res.Groups)
	}

	// Redacted groupBy property must return 403 FIELD_NOT_PERMITTED.
	_, err = svc.RollupTimeSeries(context.Background(), caller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		Interval:  "10m",
		GroupBy:   "secretFleet",
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for confidential groupBy, got %v", err)
	}

	// Upstream HTTP 503 must fail-closed with 502/503 TIMESERIES_SOURCE_UNAVAILABLE (never silent empty array).
	failSeries.Store(true)
	_, err = svc.RollupTimeSeries(context.Background(), caller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		From:      base.Format(time.RFC3339),
		To:        base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:  "10m",
	})
	if !errors.As(err, &ae) || (ae.HTTPStatus != http.StatusBadGateway && ae.HTTPStatus != http.StatusServiceUnavailable) || ae.Code != "TIMESERIES_SOURCE_UNAVAILABLE" {
		t.Fatalf("expected 502/503 TIMESERIES_SOURCE_UNAVAILABLE on upstream failure, got %v", err)
	}
	failSeries.Store(false)

	// Egress allowlist denial must fail-closed with 502/503 TIMESERIES_SOURCE_UNAVAILABLE.
	egressStore := secrets.NewMemEgressStore(secrets.EgressPolicy{AllowedHosts: []string{"allowed.example.com"}})
	svc.Virtual = NewVirtualTableExecutor(webhook.EnvSecrets{}, egressStore)
	_, err = svc.RollupTimeSeries(context.Background(), Caller{ID: "alice", OrgID: "org-strict", Clearance: "INTERNAL"}, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "blockedEgt",
		From:      base.Format(time.RFC3339),
		To:        base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:  "10m",
	})
	if !errors.As(err, &ae) || (ae.HTTPStatus != http.StatusBadGateway && ae.HTTPStatus != http.StatusServiceUnavailable) || ae.Code != "TIMESERIES_SOURCE_UNAVAILABLE" {
		t.Fatalf("expected 502/503 TIMESERIES_SOURCE_UNAVAILABLE on egress denial, got %v", err)
	}

	// Visible ObjectSet > 200 objects must return 422 TIMESERIES_OBJECTSET_TOO_LARGE.
	tooMany := make([]*objstore.Object, 205)
	for i := range tooMany {
		pk := fmt.Sprintf("AC-%03d", i)
		tooMany[i] = &objstore.Object{
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk}, RID: "ri.obj." + pk, Version: 1,
			Props: map[string]any{"tail": pk, "fleet": "ALPHA"},
		}
	}
	svc.Store = rollupStubStore{objs: tooMany}
	svc.Virtual = vexec
	_, err = svc.RollupTimeSeries(context.Background(), caller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		Interval:  "10m",
	})
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "TIMESERIES_OBJECTSET_TOO_LARGE" {
		t.Fatalf("expected 422 TIMESERIES_OBJECTSET_TOO_LARGE for >200 visible objects, got %v", err)
	}
}
