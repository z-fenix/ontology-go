package mro_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	mro "github.com/acme/ontology/examples/sdk/go"
)

func TestGoSDKRoundTripAndLiveWatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/objects/Aircraft/search":
			if gotBranch := r.Header.Get("X-Onto-Branch"); gotBranch != "feat/spatial-check" {
				t.Errorf("expected X-Onto-Branch=feat/spatial-check, got %q", gotBranch)
			}
			if gotScen := r.Header.Get("X-Onto-Scenario"); gotScen != "sc-per-req" {
				t.Errorf("expected X-Onto-Scenario=sc-per-req, got %q", gotScen)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ontologyVersion": 1, "data": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/objects/WorkOrder/WO-1" && r.URL.Query().Get("asOf") != "":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "WorkOrder", "pk": "WO-1", "rid": "ri.ontology.mro.object.WorkOrder.WO-1", "version": 2,
				"properties": map[string]any{"workOrderId": "WO-1", "status": "OPEN", "priority": 3},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/objects/WorkOrder/WO-1/history":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType": "WorkOrder", "pk": "WO-1", "ontologyVersion": 1,
				"snapshots": []map[string]any{
					{"id": 1, "version": 2, "op": "UPDATE", "source": "ACTION", "actor": "alice", "changedFields": []string{"status"}, "recordedAt": "2026-01-01T00:00:00Z"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/objects/WorkOrder/WO-1/links/aircraft":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion": 1,
				"data": []map[string]any{
					{
						"type": "Aircraft", "pk": "B-1234", "rid": "ri.ontology.mro.object.Aircraft.B-1234", "version": 1,
						"properties":     map[string]any{"tailNumber": "B-1234", "status": "ACTIVE"},
						"linkProperties": map[string]any{"assignedBay": "H3"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/objects/Aircraft/B-1234/timeseries/engineEgtSeries/points":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType": "Aircraft", "pk": "B-1234", "property": "engineEgtSeries", "seriesId": "EGT-B1234",
				"source": "telemetry_api", "unit": "°C", "ontologyVersion": 1,
				"points": []map[string]any{{"ts": "2026-01-01T00:00:00Z", "value": 642.5}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/objectSets/watch":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, ": heartbeat\n\n")
			fmt.Fprint(w, "event: ready\nid: 10\ndata: {\"cursor\":10,\"ontology\":\"mro\"}\n\n")
			fmt.Fprint(w, "event: UPDATED\nid: 11\ndata: {\"seq\":11,\"op\":\"UPDATED\",\"type\":\"WorkOrder\",\"pk\":\"WO-1\"}\n\n")
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/functions/triageWorkOrderLogic/execute":
			if r.Header.Get("X-AI-Provider-Mode") != "replay" {
				t.Errorf("expected X-AI-Provider-Mode=replay, got %q", r.Header.Get("X-AI-Provider-Mode"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"function": "triageWorkOrderLogic", "ontologyVersion": 1,
				"output": map[string]any{
					"riskLevel": "HIGH", "recommendedAction": "assignWorkOrder", "confidence": 0.94,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/approvals":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"approvals": []map[string]any{{"id": "apr-1", "actionType": "groundAircraft", "status": "PENDING_APPROVAL"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/approvals/apr-1/approve":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request": map[string]any{"id": "apr-1", "status": "APPLIED"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/scenarios/compare":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology": "mro", "ontologyVersion": 1,
				"scenarios": []map[string]any{{"scenarioId": "sc-1", "name": "Plan A", "status": "OPEN", "stepCount": 2}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/media-sets/search":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"query": "EGT", "mode": "hybrid",
				"hits": []map[string]any{{"chunkId": "c1", "filename": "amm.pdf", "citation": "amm.pdf#p12", "score": 0.92}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client := mro.NewClient(mro.ClientOptions{
		QueryURL:  srv.URL,
		ActionURL: srv.URL,
		Headers:   map[string]string{"X-Actor": "alice"},
	})

	// Time-travel & history.
	past, err := client.Objects.WorkOrder.GetAt(ctx, "WO-1", "2026-01-01T00:00:00Z")
	if err != nil || past.Version != 2 || past.Properties.Status == nil || *past.Properties.Status != "OPEN" {
		t.Fatalf("GetAt failed: %+v err=%v", past, err)
	}
	hist, err := client.Objects.WorkOrder.History(ctx, "WO-1", 10)
	if err != nil || len(hist.Snapshots) != 1 {
		t.Fatalf("History failed: %+v err=%v", hist, err)
	}

	// Typed links + link edge properties.
	linked, err := client.Objects.WorkOrder.LinksAircraft(ctx, "WO-1", 10)
	if err != nil || len(linked.Data) != 1 || linked.Data[0].LinkProperties["assignedBay"] != "H3" {
		t.Fatalf("LinksAircraft failed: %+v err=%v", linked, err)
	}

	// Federated TimeSeries.
	ts, err := client.Objects.Aircraft.TimeSeries(ctx, "B-1234", "engineEgtSeries", mro.TimeSeriesPointsOptions{Interval: "1h", Agg: "avg"})
	if err != nil || len(ts.Points) != 1 || ts.Points[0].Value != 642.5 {
		t.Fatalf("TimeSeries failed: %+v err=%v", ts, err)
	}

	// Live ObjectSet SSE watch.
	var events []mro.WatchEvent
	err = client.Objects.WorkOrder.AsExpr().
		Filter(mro.Eq("status", "OPEN")).
		Subscribe(ctx, mro.WatchOptions{}, func(ev mro.WatchEvent) error {
			events = append(events, ev)
			return nil
		})
	if err != nil || len(events) != 2 || events[1].Op != "UPDATED" || events[1].Seq != 11 {
		t.Fatalf("Subscribe SSE failed: events=%+v err=%v", events, err)
	}

	// AIP Logic function with providerMode header.
	triage, err := client.Functions.TriageWorkOrderLogic.Execute(ctx, mro.FnTriageWorkOrderLogicParams{WorkOrder: "WO-1"}, mro.FunctionOptions{ProviderMode: "replay"})
	if err != nil || triage.Output.RiskLevel != "HIGH" || triage.Output.Confidence != 0.94 {
		t.Fatalf("TriageWorkOrderLogic failed: %+v err=%v", triage, err)
	}

	// Approvals, multi-scenario compare, Media RAG.
	aprs, err := client.Approvals.List(ctx, "PENDING_APPROVAL", "")
	if err != nil || len(aprs) != 1 {
		t.Fatalf("Approvals.List failed: %+v err=%v", aprs, err)
	}
	dec, err := client.Approvals.Approve(ctx, "apr-1", "Approved in Go OSDK test")
	if err != nil || dec.Request.Status != "APPLIED" {
		t.Fatalf("Approvals.Approve failed: %+v err=%v", dec, err)
	}
	cmp, err := client.Scenarios.Compare(ctx, []string{"sc-1"}, nil)
	if err != nil || len(cmp.Scenarios) != 1 {
		t.Fatalf("Scenarios.Compare failed: %+v err=%v", cmp, err)
	}
	mediaRes, err := client.Media.Search(ctx, mro.MediaSearchRequest{Query: "EGT", Mode: "hybrid", TopK: 5})
	if err != nil || len(mediaRes.Hits) != 1 || mediaRes.Hits[0].Citation != "amm.pdf#p12" {
		t.Fatalf("Media.Search failed: %+v err=%v", mediaRes, err)
	}

	// Per-request X-Onto-Branch & X-Onto-Scenario headers + GeoShape spatial builders.
	geofence := mro.GeoShape{
		Type:        "Polygon",
		Coordinates: [][][]float64{{{103.5, 1.1}, {104.2, 1.1}, {104.2, 1.6}, {103.5, 1.6}, {103.5, 1.1}}},
	}
	reqCtx := mro.WithScenarioContext(mro.WithBranchContext(ctx, "feat/spatial-check"), "sc-per-req")
	if _, err := client.Objects.Aircraft.Search(reqCtx, mro.SearchRequest{
		Where: mro.And(
			mro.WithinPolygon("location", geofence),
			mro.Intersects("location", geofence),
			mro.GeoContains("location", geofence),
		),
	}); err != nil {
		t.Fatalf("GeoShape spatial search with per-request branch/scenario failed: %v", err)
	}
}
