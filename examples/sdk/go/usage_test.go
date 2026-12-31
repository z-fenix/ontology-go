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
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/objects/WorkOrder/aggregate":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion": 1,
				"groups": []map[string]any{
					{"key": map[string]any{"aircraft.baseAirport": "SIN"}, "metrics": map[string]any{"total": 4, "uniqueAircraft": 2, "p95Priority": 3.0}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/savedObjectSets":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"objectSetId": "sos-1", "name": "SIN Open Work Orders", "kind": "DYNAMIC", "visibility": "SHARED"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/savedObjectSets/sos-1/search":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ontologyVersion": 1, "data": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/timeseries/formula":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion": 1,
				"series":          []map[string]any{{"alias": "avg6", "op": "rolling_mean", "points": []map[string]any{{"ts": "2026-01-01T00:00:00Z", "value": 640.0}}}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actions/assignWorkOrder/applyBatch":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"index": 0, "result": map[string]any{"status": "APPLIED", "actionRid": "ri.ontology.action-run.batch-1", "ontologyVersion": 1}}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actionRuns/ri.ontology.action-run.batch-1/undo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"undoActionRid": "ri.ontology.action-run.undo-1", "revertedActionRid": "ri.ontology.action-run.batch-1", "status": "REVERTED", "ontologyVersion": 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sessionId": "sess-1", "ontology": "mro", "agentType": "mroCopilot", "actorId": "alice", "permissionMode": "plan", "status": "ACTIVE", "title": "Shift Handoff",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/sessions/sess-1/messages":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session":  map[string]any{"sessionId": "sess-1", "ontology": "mro", "agentType": "mroCopilot", "status": "ACTIVE"},
				"answer":   "2 urgent work orders in SIN.",
				"status":   "COMPLETED",
				"messages": []map[string]any{{"messageId": "msg-1", "sessionId": "sess-1", "seq": 2, "role": "assistant", "content": []map[string]any{{"type": "text", "text": "2 urgent work orders in SIN."}}}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/sessions/sess-1/messages/msg-1/feedback":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "fb-1", "ontology": "mro", "sessionId": "sess-1", "messageId": "msg-1", "rating": "UP", "status": "PENDING",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/media-sets/ms-manuals/documents":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "doc-1", "mediaSetId": "ms-manuals", "ontology": "mro", "filename": "amm.txt", "status": "READY",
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
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actions/applyBatch":
			if r.Header.Get("X-Onto-Purpose") != "MAINTENANCE_OPS" {
				t.Errorf("expected X-Onto-Purpose=MAINTENANCE_OPS, got %q", r.Header.Get("X-Onto-Purpose"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"atomic": true,
				"results": []map[string]any{
					{"index": 0, "id": "step1", "result": map[string]any{"actionRid": "ri.run.h1", "status": "COMMITTED"}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/reports/rpt-fleet/render":
			if r.Header.Get("X-Onto-Purpose") != "MAINTENANCE_OPS" {
				t.Errorf("expected X-Onto-Purpose=MAINTENANCE_OPS on reports.render, got %q", r.Header.Get("X-Onto-Purpose"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"reportId": "rpt-fleet", "title": "Fleet Summary"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/reports/rpt-fleet/generate-dossiers":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jobId": "dos-1", "status": "COMPLETED"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/agent/sessions/sess-1/clarify":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session": map[string]any{"sessionId": "sess-1", "status": "IDLE"},
				"status":  "IDLE",
				"answer":  "Clarified",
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
		AgentURL:  srv.URL,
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

	// Typed links + link edge properties + point-in-time links.
	linked, err := client.Objects.WorkOrder.LinksAircraft(ctx, "WO-1", 10)
	if err != nil || len(linked.Data) != 1 || linked.Data[0].LinkProperties["assignedBay"] != "H3" {
		t.Fatalf("LinksAircraft failed: %+v err=%v", linked, err)
	}
	linkedAt, err := client.Objects.WorkOrder.LinksAircraftAt(ctx, "WO-1", 10, "2026-01-01T00:00:00Z")
	if err != nil || len(linkedAt.Data) != 1 {
		t.Fatalf("LinksAircraftAt failed: %+v err=%v", linkedAt, err)
	}

	// Higher-order aggregation with 1-hop linked field, countDistinct, percentile, range buckets & asOf.
	low, high := 1.0, 3.0
	aggRes, err := client.Objects.WorkOrder.Aggregate(ctx, mro.AggregateRequest{
		GroupBy:        []string{mro.WorkOrderLinkedFields.AircraftBaseAirport},
		GroupByBuckets: []mro.GroupBucket{mro.RangeGroupBucket("priority", "band", mro.RangeBucket{Label: "urgent", From: &low, To: &high})},
		Metrics: []mro.Metric{
			mro.CountMetric("total"),
			mro.CountDistinctMetric(mro.WorkOrderLinkedFields.AircraftTailNumber, "uniqueAircraft"),
			mro.PercentileMetric("priority", 0.95, "p95Priority"),
		},
		AsOf: "2026-01-01T00:00:00Z",
	})
	if err != nil || len(aggRes.Groups) != 1 {
		t.Fatalf("Linked higher-order Aggregate failed: %+v err=%v", aggRes, err)
	}

	// Saved ObjectSets & Time-Series Formula Engine.
	savedList, err := client.SavedObjectSets.List(ctx, mro.SavedObjectSetListOptions{})
	if err != nil || len(savedList) != 1 || savedList[0].ObjectSetID != "sos-1" {
		t.Fatalf("SavedObjectSets.List failed: %+v err=%v", savedList, err)
	}
	if _, err := client.SavedObjectSets.Search(ctx, "sos-1", mro.SearchRequest{AsOf: "2026-01-01T00:00:00Z", PageSize: 10}); err != nil {
		t.Fatalf("SavedObjectSets.Search failed: %v", err)
	}
	formulaRes, err := client.TimeSeries.Formula(ctx, mro.TimeSeriesFormulaRequest{
		Series: []mro.TimeSeriesFormulaRef{{Alias: "egt", ObjectType: "Aircraft", PK: "B-1234", Property: "engineEgtSeries"}},
		Steps:  []mro.TimeSeriesFormulaStep{{Output: "avg6", Op: "rollingMean", Input: "egt", Window: 6}},
	})
	if err != nil || len(formulaRes.Series) != 1 {
		t.Fatalf("TimeSeries.Formula failed: %+v err=%v", formulaRes, err)
	}

	// Atomic batch action + undoAction.
	batchItems, err := client.Actions.AssignWorkOrder.ApplyBatch(ctx, []mro.AssignWorkOrderParams{{WorkOrder: "WO-1", Technician: "T-1"}}, mro.BatchOptions{Atomic: true})
	if err != nil || len(batchItems) != 1 || batchItems[0].Result == nil || batchItems[0].Result.ActionRID != "ri.ontology.action-run.batch-1" {
		t.Fatalf("ApplyBatch failed: %+v err=%v", batchItems, err)
	}
	undone, err := client.UndoAction(ctx, batchItems[0].Result.ActionRID, mro.UndoActionOptions{Reason: "revert test"})
	if err != nil || undone.Status != "REVERTED" {
		t.Fatalf("UndoAction failed: %+v err=%v", undone, err)
	}

	// Scoped AI Agent client (CreateSession, SendMessage, SubmitFeedback).
	sess, err := client.Agents.MroCopilot.CreateSession(ctx, mro.AgentSessionCreateOptions{Title: "Shift Handoff"})
	if err != nil || sess.SessionID != "sess-1" {
		t.Fatalf("Agents.MroCopilot.CreateSession failed: %+v err=%v", sess, err)
	}
	reply, err := client.Agents.MroCopilot.SendMessage(ctx, sess.SessionID, "Summarize urgent work orders")
	if err != nil || len(reply.Messages) != 1 {
		t.Fatalf("Agents.MroCopilot.SendMessage failed: %+v err=%v", reply, err)
	}
	fb, err := client.Agents.MroCopilot.SubmitFeedback(ctx, sess.SessionID, reply.Messages[0].MessageID, mro.AgentFeedbackInput{Rating: "UP", Comment: "Great"})
	if err != nil || fb.ID != "fb-1" {
		t.Fatalf("Agents.MroCopilot.SubmitFeedback failed: %+v err=%v", fb, err)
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
	mediaDoc, err := client.MediaSets.Upload(ctx, "ms-manuals", mro.MediaUploadRequest{Filename: "amm.txt", ContentType: "text/plain", ContentBytes: []byte("EGT 700C")})
	if err != nil || mediaDoc.ID != "doc-1" {
		t.Fatalf("MediaSets.Upload failed: %+v err=%v", mediaDoc, err)
	}
	mediaRes, err := client.MediaSets.Search(ctx, mro.MediaSearchRequest{Query: "EGT", Mode: "hybrid", TopK: 5})
	if err != nil || len(mediaRes.Hits) != 1 || mediaRes.Hits[0].Citation != "amm.pdf#p12" {
		t.Fatalf("MediaSets.Search failed: %+v err=%v", mediaRes, err)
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

	// PBAC Purpose client, heterogeneous ApplyBatch with BatchRef, Reports Render/GenerateDossiers, SearchAround edgeWhere & Agent Clarify.
	purposeClient := client.WithPurpose("MAINTENANCE_OPS")
	edgeExpr := purposeClient.Objects.Aircraft.SearchAround("workOrders", mro.Eq("role", "PRIMARY"))
	if edgeExpr.AST["searchAround"] == nil {
		t.Fatalf("expected searchAround AST with edgeWhere")
	}
	hetRes, err := purposeClient.ApplyBatch(ctx, []mro.HeterogeneousBatchStep{
		{ID: "step1", ActionType: "assignWorkOrder", Parameters: map[string]any{"workOrder": "WO-1", "technician": "T-1"}},
		{ID: "step2", ActionType: "assignWorkOrder", Parameters: map[string]any{"workOrder": mro.BatchRef("step1"), "technician": "T-2"}},
	}, mro.BatchOptions{Atomic: true})
	if err != nil || !hetRes.Atomic || len(hetRes.Results) != 1 {
		t.Fatalf("heterogeneous ApplyBatch failed: %+v err=%v", hetRes, err)
	}
	repRes, err := purposeClient.Reports.Render(ctx, "rpt-fleet", map[string]any{"region": "SIN"})
	if err != nil || repRes["reportId"] != "rpt-fleet" {
		t.Fatalf("Reports.Render failed: %+v err=%v", repRes, err)
	}
	dosRes, err := purposeClient.Reports.GenerateDossiers(ctx, "rpt-fleet", map[string]any{"mode": "SINGLE_PDF"})
	if err != nil || dosRes["jobId"] != "dos-1" {
		t.Fatalf("Reports.GenerateDossiers failed: %+v err=%v", dosRes, err)
	}
	clrRes, err := purposeClient.Agents.MroCopilot.Clarify(ctx, "sess-1", "clr-1", map[string]any{"priority": "HIGH"}, true)
	if err != nil || clrRes.Status != "IDLE" {
		t.Fatalf("Agents.MroCopilot.Clarify failed: %+v err=%v", clrRes, err)
	}
}
