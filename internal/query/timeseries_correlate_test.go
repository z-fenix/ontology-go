package query

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func TestTimeSeriesForecastLinearAndHoltWinters(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// 1. Linear trend with mild noise: y = 10 + 2*t + (-1)^t * 0.5
	linPts := make([]TimeSeriesPoint, 12)
	for i := range linPts {
		noise := 0.5
		if i%2 == 1 {
			noise = -0.5
		}
		linPts[i] = TimeSeriesPoint{Timestamp: base.Add(time.Duration(i) * time.Hour), Value: 10.0 + 2.0*float64(i) + noise}
	}
	resLin, err := RunTimeSeriesFormulaPipeline(
		map[string][]TimeSeriesPoint{"s": linPts},
		map[string]string{"s": "C"},
		[]TimeSeriesFormulaStep{
			{Output: "pred", Op: "forecast", Input: "s", Method: "linear", HorizonSteps: 4},
		},
	)
	if err != nil {
		t.Fatalf("linear forecast failed: %v", err)
	}
	predSeries := resLin[1]
	if len(predSeries.Points) != 16 {
		t.Fatalf("expected 12 hist + 4 forecast = 16 points, got %d", len(predSeries.Points))
	}
	if predSeries.Unit != "C" {
		t.Fatalf("expected unit C preserved, got %q", predSeries.Unit)
	}
	lastPt := predSeries.Points[15] // t=15 -> 10 + 30 = 40
	if !lastPt.Forecast || math.Abs(lastPt.Value-40.0) > 1.0 {
		t.Fatalf("unexpected linear forecast point at t=15: %+v", lastPt)
	}
	if lastPt.Lower95 == nil || lastPt.Lower80 == nil || lastPt.Upper80 == nil || lastPt.Upper95 == nil {
		t.Fatalf("expected 80%% and 95%% confidence bands on forecast point: %+v", lastPt)
	}
	if !(*lastPt.Lower95 < *lastPt.Lower80 && *lastPt.Lower80 <= lastPt.Value && lastPt.Value <= *lastPt.Upper80 && *lastPt.Upper80 < *lastPt.Upper95) {
		t.Fatalf("invalid confidence interval ordering: 95=[%f,%f] 80=[%f,%f] val=%f",
			*lastPt.Lower95, *lastPt.Upper95, *lastPt.Lower80, *lastPt.Upper80, lastPt.Value)
	}

	// 2. Seasonal Holt-Winters (period=4, 3 full cycles = 12 points + horizon=4)
	seasonalPattern := []float64{-4, 2, 6, -4}
	hwPts := make([]TimeSeriesPoint, 12)
	for i := range hwPts {
		hwPts[i] = TimeSeriesPoint{
			Timestamp: base.Add(time.Duration(i) * time.Hour),
			Value:     50.0 + 1.5*float64(i) + seasonalPattern[i%4],
		}
	}
	damping := 0.98
	resHW, err := RunTimeSeriesFormulaPipeline(
		map[string][]TimeSeriesPoint{"s": hwPts},
		map[string]string{"s": "kW"},
		[]TimeSeriesFormulaStep{
			{Output: "hw", Op: "forecast", Input: "s", Method: "holt_winters", HorizonSteps: 4, PeriodSteps: 4, Damping: &damping},
		},
	)
	if err != nil {
		t.Fatalf("holt_winters forecast failed: %v", err)
	}
	hwSeries := resHW[1]
	if len(hwSeries.Points) != 16 {
		t.Fatalf("expected 16 points, got %d", len(hwSeries.Points))
	}
	// Peak seasonal index is offset 2 (t=14), trough is offset 0/3 (t=12/15)
	if !(hwSeries.Points[14].Value > hwSeries.Points[12].Value && hwSeries.Points[14].Value > hwSeries.Points[15].Value) {
		t.Fatalf("expected seasonal peak at t=14: t12=%f t14=%f t15=%f",
			hwSeries.Points[12].Value, hwSeries.Points[14].Value, hwSeries.Points[15].Value)
	}

	// 3. Horizon > 365 rejected with 400 INVALID_FORMULA
	_, err = RunTimeSeriesFormulaPipeline(
		map[string][]TimeSeriesPoint{"s": linPts},
		nil,
		[]TimeSeriesFormulaStep{{Output: "bad", Op: "forecast", Input: "s", Method: "linear", HorizonSteps: 400}},
	)
	var ae *apperr.Error
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "INVALID_FORMULA" {
		t.Fatalf("expected 400 INVALID_FORMULA for horizon > 365, got %v", err)
	}
}

func TestTimeSeriesCorrelateAndEventsOverlaySecurity(t *testing.T) {
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	// Synthetic series: Right lags Left by exactly +3 hours!
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sid := r.URL.Query().Get("seriesId")
		pts := make([]map[string]any, 0, 24)
		for i := 0; i < 24; i++ {
			ts := base.Add(time.Duration(i) * time.Hour)
			var val float64
			if sid == "SERIES-LEFT" {
				val = math.Sin(float64(i)*0.5) * 100.0
			} else {
				val = math.Sin(float64(i-3)*0.5) * 100.0
			}
			pts = append(pts, map[string]any{"ts": ts.Format(time.RFC3339), "value": val})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"points": pts})
	}))
	defer tsSrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "fleet_ts",
		Version: 1,
		Connectors: map[string]spec.Connector{
			"ts_http": {Kind: "timeseries_http", BaseURL: tsSrv.URL},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Turbine": {
				APIName:       "Turbine",
				PrimaryKey:    "id",
				TitleProperty: "id",
				StateMachine:  &spec.StateMachineSpec{Property: "status", Initial: "ONLINE"},
				PropertyOrder: []string{"id", "status", "secretCost", "inletTemp", "exhaustTemp"},
				Properties: map[string]*spec.Property{
					"id":     {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"status": {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
					"secretCost": {
						APIName: "secretCost",
						Type:    spec.TypeRef{Base: spec.TDouble},
						MaskingPolicy: &spec.PropertyMaskingPolicy{
							Combine:  "ANY",
							MaskMode: "NULL",
							Rules:    []spec.RestrictedViewRule{{Expr: "'finance' IN actor.groups"}},
						},
					},
					"inletTemp": {
						APIName:    "inletTemp",
						Type:       spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts_http", DefaultUnit: "C"},
					},
					"exhaustTemp": {
						APIName:    "exhaustTemp",
						Type:       spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts_http", DefaultUnit: "C"},
					},
				},
			},
		},
	}

	st := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Turbine", PK: "T-1"}: {
				Ref: objstore.ObjectRef{Type: "Turbine", PK: "T-1"},
				Props: map[string]any{
					"id":          "T-1",
					"status":      "DEGRADED",
					"secretCost":  8888.0,
					"inletTemp":   "SERIES-LEFT",
					"exhaustTemp": "SERIES-RIGHT",
				},
			},
		},
		hist: map[string][]objstore.ObjectSnapshot{
			"Turbine:T-1": {
				{
					ID:            1,
					Version:       1,
					Op:            "UPDATE",
					Source:        "action",
					Actor:         "alice",
					ActionRID:     "ri.action-run.test-1",
					BeforeProps:   map[string]any{"id": "T-1", "status": "ONLINE", "secretCost": 5000.0},
					AfterProps:    map[string]any{"id": "T-1", "status": "DEGRADED", "secretCost": 8888.0},
					ChangedFields: []string{"status", "secretCost"},
					RecordedAt:    base.Add(6 * time.Hour),
				},
			},
		},
	}

	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      st,
		Authz:      authz.AllowAll{},
	}

	// 1. Cross-correlation detects exact lag +3 with Pearson > 0.99 & Spearman > 0.99
	maxLag := 6
	corrRes, err := svc.CorrelateTimeSeries(context.Background(), Caller{ID: "alice"}, TimeSeriesCorrelateRequest{
		Left:        TimeSeriesFormulaRef{Alias: "inlet", ObjectType: "Turbine", PK: "T-1", Property: "inletTemp"},
		Right:       TimeSeriesFormulaRef{Alias: "exhaust", ObjectType: "Turbine", PK: "T-1", Property: "exhaustTemp"},
		From:        base.Format(time.RFC3339),
		To:          base.Add(24 * time.Hour).Format(time.RFC3339),
		Interval:    "1h",
		MaxLagSteps: &maxLag,
	})
	if err != nil {
		t.Fatalf("CorrelateTimeSeries failed: %v", err)
	}
	if corrRes.BestPearsonLag != 3 || corrRes.BestPearson < 0.99 {
		t.Fatalf("expected bestPearsonLag=3 and pearson>0.99, got lag=%d r=%f", corrRes.BestPearsonLag, corrRes.BestPearson)
	}
	if corrRes.BestSpearmanLag != 3 || corrRes.BestSpearman < 0.98 {
		t.Fatalf("expected bestSpearmanLag=3 and spearman>0.98, got lag=%d rho=%f", corrRes.BestSpearmanLag, corrRes.BestSpearman)
	}
	if len(corrRes.Lags) != 13 { // -6..+6
		t.Fatalf("expected 13 lag buckets, got %d", len(corrRes.Lags))
	}

	// 2. maxLagSteps > 120 rejected with 400
	tooBig := 121
	_, err = svc.CorrelateTimeSeries(context.Background(), Caller{ID: "alice"}, TimeSeriesCorrelateRequest{
		Left:        TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T-1", Property: "inletTemp"},
		Right:       TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T-1", Property: "exhaustTemp"},
		MaxLagSteps: &tooBig,
	})
	var ae *apperr.Error
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 for maxLagSteps=121, got %v", err)
	}

	// 3. Events overlay strips cell-masked secretCost for non-finance caller, while exposing status transition + action marker
	ovRes, err := svc.OverlayTimeSeriesEvents(context.Background(), Caller{ID: "bob", Groups: []string{"ops"}}, TimeSeriesEventsOverlayRequest{
		ObjectType: "Turbine",
		PK:         "T-1",
		From:       base.Format(time.RFC3339),
		To:         base.Add(24 * time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("OverlayTimeSeriesEvents failed: %v", err)
	}
	var sawStatus, sawAction bool
	for _, ev := range ovRes.Events {
		if ev.Property == "secretCost" {
			t.Fatalf("cell-masked property secretCost leaked into events overlay for non-finance caller: %+v", ev)
		}
		if ev.Kind == "STATE_TRANSITION" && ev.Property == "status" && ev.FromValue == "ONLINE" && ev.ToValue == "DEGRADED" {
			sawStatus = true
		}
		if ev.Kind == "ACTION_EXECUTED" && ev.ActionRID == "ri.action-run.test-1" {
			sawAction = true
		}
	}
	if !sawStatus || !sawAction {
		t.Fatalf("expected both STATE_TRANSITION and ACTION_EXECUTED events, got %+v", ovRes.Events)
	}

	// Finance caller sees secretCost PROPERTY_CHANGE as well
	finRes, err := svc.OverlayTimeSeriesEvents(context.Background(), Caller{ID: "cfo", Groups: []string{"finance"}}, TimeSeriesEventsOverlayRequest{
		ObjectType: "Turbine",
		PK:         "T-1",
	})
	if err != nil {
		t.Fatalf("OverlayTimeSeriesEvents finance failed: %v", err)
	}
	sawCost := false
	for _, ev := range finRes.Events {
		if ev.Property == "secretCost" {
			sawCost = true
		}
	}
	if !sawCost {
		t.Fatalf("expected finance caller to see secretCost change event, got %+v", finRes.Events)
	}
}

func TestComputeProcessRootCauseLiftRatio(t *testing.T) {
	// 10 cases total, 4 violated (baseline = 0.40).
	// FastCarrier: 6 cases, 1 violated (rate=0.1667, lift=0.4167).
	// SlowCarrier: 4 cases, 3 violated (rate=0.75, lift=1.875).
	cases := []objstore.ProcessCaseOutcome{
		{CasePK: "C1", CycleSeconds: 100, Violated: false, Dimensions: map[string]string{"carrier": "FastCarrier"}},
		{CasePK: "C2", CycleSeconds: 120, Violated: false, Dimensions: map[string]string{"carrier": "FastCarrier"}},
		{CasePK: "C3", CycleSeconds: 110, Violated: false, Dimensions: map[string]string{"carrier": "FastCarrier"}},
		{CasePK: "C4", CycleSeconds: 130, Violated: false, Dimensions: map[string]string{"carrier": "FastCarrier"}},
		{CasePK: "C5", CycleSeconds: 140, Violated: false, Dimensions: map[string]string{"carrier": "FastCarrier"}},
		{CasePK: "C6", CycleSeconds: 500, Violated: true, Dimensions: map[string]string{"carrier": "FastCarrier"}},
		{CasePK: "C7", CycleSeconds: 800, Violated: true, Dimensions: map[string]string{"carrier": "SlowCarrier"}},
		{CasePK: "C8", CycleSeconds: 900, Violated: true, Dimensions: map[string]string{"carrier": "SlowCarrier"}},
		{CasePK: "C9", CycleSeconds: 850, Violated: true, Dimensions: map[string]string{"carrier": "SlowCarrier"}},
		{CasePK: "C10", CycleSeconds: 150, Violated: false, Dimensions: map[string]string{"carrier": "SlowCarrier"}},
	}
	attrs := objstore.ComputeProcessRootCauseAttributions(cases, []string{"carrier"})
	if len(attrs) != 2 {
		t.Fatalf("expected 2 attributions, got %d", len(attrs))
	}
	if attrs[0].Value != "SlowCarrier" || math.Abs(attrs[0].LiftRatio-1.875) > 1e-4 {
		t.Fatalf("expected SlowCarrier top with lift=1.875, got %+v", attrs[0])
	}
	if attrs[1].Value != "FastCarrier" || math.Abs(attrs[1].LiftRatio-0.416667) > 1e-4 {
		t.Fatalf("expected FastCarrier second with lift=0.416667, got %+v", attrs[1])
	}
}
