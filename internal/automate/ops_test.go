package automate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestObjectSetTransitionAndTimeSeriesDryRun(t *testing.T) {
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sid := r.URL.Query().Get("seriesId")
		pts := []map[string]any{{"value": 580.0}, {"value": 600.0}}
		if sid == "egt-HOT" {
			pts = []map[string]any{{"value": 710.0}, {"value": 745.0}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"points": pts})
	}))
	defer tsSrv.Close()

	cc, err := newConditionCache()
	if err != nil {
		t.Fatalf("newConditionCache: %v", err)
	}

	// 1. ObjectSet ADDED / REMOVED transitions.
	addedAuto := &spec.AutomationType{
		APIName: "enterHighRisk",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			ObjectSet: &spec.AutomationObjectSetTrigger{
				ObjectType: "SupplyOrder",
				Mode:       "ADDED",
				Condition:  "object.shortageRiskScore >= 80",
			},
		},
		Action: spec.AutomationAction{Type: "expediteSupplyOrder", Parameters: map[string]string{"order": "{{pk}}"}},
	}
	if ok, err := EvaluateObjectSetTransition(cc, addedAuto, Event{
		ObjectType: "SupplyOrder", PK: "ORD-1", Op: "MODIFY",
		Previous: map[string]any{"shortageRiskScore": 50},
		Object:   map[string]any{"shortageRiskScore": 85},
	}); err != nil || !ok {
		t.Fatalf("expected ADDED transition=true, got ok=%v err=%v", ok, err)
	}
	if ok, err := EvaluateObjectSetTransition(cc, addedAuto, Event{
		ObjectType: "SupplyOrder", PK: "ORD-1", Op: "MODIFY",
		Previous: map[string]any{"shortageRiskScore": 82},
		Object:   map[string]any{"shortageRiskScore": 88},
	}); err != nil || ok {
		t.Fatalf("expected ALREADY-IN-SET transition=false, got ok=%v err=%v", ok, err)
	}

	// 2. DryRun for ObjectSet THRESHOLD.
	th := 2
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Connectors: map[string]spec.Connector{
			"telemetry_api": {Kind: "timeseries_http", BaseURL: tsSrv.URL},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Aircraft": {
				APIName: "Aircraft",
				Properties: map[string]*spec.Property{
					"engineEgtSeries": {
						APIName:    "engineEgtSeries",
						Type:       spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "telemetry_api", Endpoint: "/telemetry/points"},
					},
				},
			},
		},
	}
	thAuto := &spec.AutomationType{
		APIName: "tooManyHighRisk",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			ObjectSet: &spec.AutomationObjectSetTrigger{
				ObjectType:     "SupplyOrder",
				Mode:           "THRESHOLD",
				Condition:      "object.shortageRiskScore >= 80",
				ThresholdOp:    "gte",
				ThresholdValue: &th,
			},
		},
		Action: spec.AutomationAction{Type: "escalate", Parameters: map[string]string{"order": "{{pk}}"}},
	}
	drSet, err := newDryRun(ont, thAuto, viewer{}).scan(context.Background(), []dryRunBatch{{objectType: "SupplyOrder", objects: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "SupplyOrder", PK: "ORD-1"}, Props: map[string]any{"shortageRiskScore": 90}},
		{Ref: objstore.ObjectRef{Type: "SupplyOrder", PK: "ORD-2"}, Props: map[string]any{"shortageRiskScore": 84}},
		{Ref: objstore.ObjectRef{Type: "SupplyOrder", PK: "ORD-3"}, Props: map[string]any{"shortageRiskScore": 30}},
	}}}, SeriesReader{HTTP: tsSrv.Client()})
	if err != nil {
		t.Fatalf("dry run objectSet: %v", err)
	}
	if !drSet.WouldTrigger || drSet.MatchedCount != 2 {
		t.Fatalf("expected THRESHOLD dry-run trigger=true matched=2, got %+v", drSet)
	}

	// 3. DryRun for TimeSeries threshold.
	tsAuto := &spec.AutomationType{
		APIName: "egtOverheatWatch",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			TimeSeries: &spec.AutomationTimeSeriesTrigger{
				ObjectType: "Aircraft",
				Property:   "engineEgtSeries",
				Agg:        "max",
				Op:         "gt",
				Threshold:  700,
			},
		},
		Action: spec.AutomationAction{Type: "groundAircraft", Parameters: map[string]string{"aircraft": "{{pk}}"}},
	}
	drTS, err := newDryRun(ont, tsAuto, viewer{}).scan(context.Background(), []dryRunBatch{{objectType: "Aircraft", objects: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "9V-SKA"}, Props: map[string]any{"engineEgtSeries": map[string]any{"seriesId": "egt-HOT"}}},
		{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "9V-SKB"}, Props: map[string]any{"engineEgtSeries": map[string]any{"seriesId": "egt-COOL"}}},
	}}}, SeriesReader{HTTP: tsSrv.Client()})
	if err != nil {
		t.Fatalf("dry run timeseries: %v", err)
	}
	if !drTS.WouldTrigger || drTS.MatchedCount != 1 || drTS.Matches[0].PK != "9V-SKA" {
		t.Fatalf("expected timeseries dry-run match 9V-SKA, got %+v", drTS)
	}
}
