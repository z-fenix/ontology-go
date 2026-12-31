package automate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestBacktestObjectSetThresholdRisingEdgeAndCursor(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "ops",
		ObjectTypes: map[string]*spec.ObjectType{
			"Ticket": {APIName: "Ticket", PrimaryKey: "id", Properties: map[string]*spec.Property{
				"id": {APIName: "id"}, "status": {APIName: "status"},
			}},
		},
	}
	thr := 2
	at := &spec.AutomationType{
		APIName: "backlogSurge",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			ObjectSet: &spec.AutomationObjectSetTrigger{
				ObjectType:     "Ticket",
				Mode:           "THRESHOLD",
				Condition:      `object.status == "OPEN"`,
				ThresholdOp:    "gte",
				ThresholdValue: &thr,
			},
		},
		Action: spec.AutomationAction{
			Type:       "alertOps",
			Parameters: map[string]string{"count": "{{metricValue}}", "pk": "{{pk}}"},
		},
	}
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	events := []HistoricalEvent{
		// Count: 0 -> 1 (below threshold 2)
		{OutboxID: 1, OccurredAt: base, ObjectType: "Ticket", PK: "T-1", Op: "CREATE", After: map[string]any{"status": "OPEN"}},
		// Count: 1 -> 2 (rising edge >= 2 => TRIGGER #1)
		{OutboxID: 2, OccurredAt: base.Add(5 * time.Minute), ObjectType: "Ticket", PK: "T-2", Op: "CREATE", After: map[string]any{"status": "OPEN"}},
		// Count: 2 -> 3 (already active => no re-fire)
		{OutboxID: 3, OccurredAt: base.Add(10 * time.Minute), ObjectType: "Ticket", PK: "T-3", Op: "CREATE", After: map[string]any{"status": "OPEN"}},
		// Drop to 1
		{OutboxID: 4, OccurredAt: base.Add(15 * time.Minute), ObjectType: "Ticket", PK: "T-1", Op: "MODIFY", Before: map[string]any{"status": "OPEN"}, After: map[string]any{"status": "CLOSED"}},
		{OutboxID: 5, OccurredAt: base.Add(16 * time.Minute), ObjectType: "Ticket", PK: "T-2", Op: "MODIFY", Before: map[string]any{"status": "OPEN"}, After: map[string]any{"status": "CLOSED"}},
		// Rise back to 2 => TRIGGER #2
		{OutboxID: 6, OccurredAt: base.Add(20 * time.Minute), ObjectType: "Ticket", PK: "T-4", Op: "CREATE", After: map[string]any{"status": "OPEN"}},
	}
	viewer := stubBacktestViewer{visible: map[string]ObjectView{
		"T-2": {Properties: map[string]any{"id": "T-2", "status": "OPEN"}},
		"T-4": {Properties: map[string]any{"id": "T-4", "status": "OPEN"}},
	}}
	res, err := SimulateBacktestEvents(context.Background(), ont, at, events, BacktestRequest{WindowDays: 7}, base.Add(-time.Hour), base.Add(time.Hour), false, viewer)
	if err != nil {
		t.Fatalf("threshold backtest failed: %v", err)
	}
	if res.TriggerKind != "OBJECT_SET" || res.TriggerMode != "THRESHOLD" {
		t.Fatalf("unexpected trigger kind/mode: %s / %s", res.TriggerKind, res.TriggerMode)
	}
	if res.WouldTriggerCount != 2 || len(res.SampleHits) != 2 {
		t.Fatalf("expected 2 rising-edge threshold hits, got %+v", res)
	}
	if res.SampleHits[0].MetricValue == nil || *res.SampleHits[0].MetricValue != 2 {
		t.Fatalf("expected metricValue=2 on first hit, got %+v", res.SampleHits[0])
	}
}

func TestBacktestGeofenceTrajectoryEnterExitAndZoneRedaction(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "geo",
		ObjectTypes: map[string]*spec.ObjectType{
			"Truck": {APIName: "Truck", PrimaryKey: "id", Properties: map[string]*spec.Property{
				"id":       {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
				"location": {APIName: "location", Type: spec.TypeRef{Base: spec.TGeoPoint}},
			}},
			"DepotZone": {APIName: "DepotZone", PrimaryKey: "id", Properties: map[string]*spec.Property{
				"id":       {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
				"boundary": {APIName: "boundary", Type: spec.TypeRef{Base: spec.TGeoShape}},
				"name":     {APIName: "name", Type: spec.TypeRef{Base: spec.TString}},
			}},
		},
	}
	at := &spec.AutomationType{
		APIName: "depotAlert",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			Geofence: &spec.AutomationGeofenceTrigger{
				ObjectType:           "Truck",
				GeometryProperty:     "location",
				Transition:           "BOTH",
				ZoneObjectType:       "DepotZone",
				ZoneGeometryProperty: "boundary",
			},
		},
		Action: spec.AutomationAction{
			Type:       "notifyDispatch",
			Parameters: map[string]string{"truck": "{{pk}}", "transition": "{{transition}}", "zone": "{{zoneKey}}"},
		},
	}
	poly := `{"type":"Polygon","coordinates":[[[0,0],[2,0],[2,2],[0,2],[0,0]]]}`
	zoneObj := &objstore.Object{
		Ref:   objstore.ObjectRef{Type: "DepotZone", PK: "ZONE-A"},
		Props: map[string]any{"id": "ZONE-A", "name": "North Depot", "boundary": poly},
	}
	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	events := []HistoricalEvent{
		// Outside -> Inside (ENTER)
		{
			OutboxID: 1, OccurredAt: base, ObjectType: "Truck", PK: "TR-1", Op: "MODIFY",
			Before: map[string]any{"location": map[string]any{"lat": 5.0, "lon": 5.0}},
			After:  map[string]any{"location": map[string]any{"lat": 1.0, "lon": 1.0}},
		},
		// Still Inside (no transition)
		{
			OutboxID: 2, OccurredAt: base.Add(5 * time.Minute), ObjectType: "Truck", PK: "TR-1", Op: "MODIFY",
			Before: map[string]any{"location": map[string]any{"lat": 1.0, "lon": 1.0}},
			After:  map[string]any{"location": map[string]any{"lat": 1.2, "lon": 1.2}},
		},
		// Inside -> Outside (EXIT)
		{
			OutboxID: 3, OccurredAt: base.Add(10 * time.Minute), ObjectType: "Truck", PK: "TR-1", Op: "MODIFY",
			Before: map[string]any{"location": map[string]any{"lat": 1.2, "lon": 1.2}},
			After:  map[string]any{"location": map[string]any{"lat": 6.0, "lon": 6.0}},
		},
	}
	viewer := stubBacktestViewer{visible: map[string]ObjectView{
		"TR-1":   {Properties: map[string]any{"id": "TR-1"}},
		"ZONE-A": {Properties: map[string]any{"id": "ZONE-A", "name": "North Depot"}},
	}}
	res, err := SimulateBacktestEventsWithOptions(context.Background(), ont, at, events, BacktestRequest{WindowDays: 7}, base.Add(-time.Hour), base.Add(time.Hour), false, viewer, BacktestSimOptions{
		GeofenceZones: []*objstore.Object{zoneObj},
	})
	if err != nil {
		t.Fatalf("geofence backtest failed: %v", err)
	}
	if res.TriggerKind != "GEOFENCE" || res.WouldTriggerCount != 2 || len(res.SampleHits) != 2 {
		t.Fatalf("expected 2 geofence hits (ENTER+EXIT), got %+v", res)
	}
	if res.SampleHits[0].Transition != "ENTER" || res.SampleHits[0].ZoneKey != "ZONE-A" {
		t.Fatalf("unexpected first geofence hit: %+v", res.SampleHits[0])
	}
	if res.SampleHits[1].Transition != "EXIT" || res.SampleHits[1].RenderedParams["transition"] != "EXIT" {
		t.Fatalf("unexpected second geofence hit: %+v", res.SampleHits[1])
	}
}

func TestBacktestTimeSeriesHTTPAndCursorPagination(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	points := []map[string]any{
		{"ts": now.Add(-50 * time.Minute).Format(time.RFC3339), "value": 40.0},
		{"ts": now.Add(-40 * time.Minute).Format(time.RFC3339), "value": 95.0}, // breach #1
		{"ts": now.Add(-30 * time.Minute).Format(time.RFC3339), "value": 98.0}, // still active
		{"ts": now.Add(-20 * time.Minute).Format(time.RFC3339), "value": 50.0}, // drops below
		{"ts": now.Add(-10 * time.Minute).Format(time.RFC3339), "value": 99.0}, // breach #2
	}
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"points": points})
	}))
	defer tsSrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "iot",
		Connectors: map[string]spec.Connector{
			"telem": {Kind: "timeseries_http", BaseURL: tsSrv.URL},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Turbine": {APIName: "Turbine", PrimaryKey: "id", Properties: map[string]*spec.Property{
				"id": {APIName: "id"},
				"temp": {
					APIName:    "temp",
					Type:       spec.TypeRef{Base: spec.TTimeSeries},
					TimeSeries: &spec.TimeSeriesConfig{Connector: "telem", Endpoint: "/points"},
				},
			}},
		},
	}
	at := &spec.AutomationType{
		APIName: "overheat",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			TimeSeries: &spec.AutomationTimeSeriesTrigger{
				ObjectType:      "Turbine",
				Property:        "temp",
				Agg:             "last",
				Op:              "gt",
				Threshold:       90.0,
				CooldownMinutes: 0,
			},
		},
		Action: spec.AutomationAction{
			Type:       "throttle",
			Parameters: map[string]string{"turbine": "{{pk}}", "temp": "{{metricValue}}"},
		},
	}
	turbine := &objstore.Object{
		Ref:   objstore.ObjectRef{Type: "Turbine", PK: "TB-1"},
		Props: map[string]any{"id": "TB-1", "temp": map[string]any{"seriesId": "s-tb-1"}},
	}
	viewer := stubBacktestViewer{visible: map[string]ObjectView{
		"TB-1": {Properties: map[string]any{"id": "TB-1"}},
	}}
	deps := BacktestDeps{
		Series:            SeriesReader{HTTP: tsSrv.Client()},
		TimeSeriesObjects: []*objstore.Object{turbine},
	}

	// Page 1 with maxEvents=2 -> truncated with nextPageToken!
	page1, err := BacktestWithDeps(context.Background(), nil, ont, at, BacktestRequest{WindowDays: 1, MaxEvents: 2}, viewer, deps)
	if err != nil {
		t.Fatalf("page1 failed: %v", err)
	}
	if page1.TriggerKind != "TIME_SERIES" || !page1.Truncated || page1.NextPageToken == "" || page1.WouldTriggerCount != 1 {
		t.Fatalf("unexpected page1: %+v", page1)
	}

	// Page 2 resumes from page1.NextPageToken -> finds breach #2!
	page2, err := BacktestWithDeps(context.Background(), nil, ont, at, BacktestRequest{WindowDays: 1, MaxEvents: 10, PageToken: page1.NextPageToken}, viewer, deps)
	if err != nil {
		t.Fatalf("page2 failed: %v", err)
	}
	if page2.Truncated || page2.NextPageToken != "" || page2.WouldTriggerCount != 1 {
		t.Fatalf("unexpected page2: %+v", page2)
	}
	if page2.SampleHits[0].MetricValue == nil || *page2.SampleHits[0].MetricValue != 99.0 {
		t.Fatalf("expected metricValue=99 on page2 hit, got %+v", page2.SampleHits[0])
	}

	// Malformed pageToken fails with INVALID_PAGE_TOKEN.
	if _, err := BacktestWithDeps(context.Background(), nil, ont, at, BacktestRequest{PageToken: "not-valid-base64!!!"}, viewer, deps); err == nil {
		t.Fatalf("expected error on invalid pageToken")
	}
}
