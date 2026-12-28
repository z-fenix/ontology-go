package mcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
)

func TestProtocolParityToolsSchemasAndExecution(t *testing.T) {
	ont := loadOntology(t)
	tools := BuildTools(ont)
	byName := map[string]Tool{}
	for _, tl := range tools {
		byName[tl.Name] = tl
	}

	// 1. Verify schema additions: GeoShape predicates, countDistinct/percentile/groupByBuckets, asOf, and 5 new tools.
	for _, want := range []string{
		ToolTimeSeriesFormula,
		ToolTimeSeriesRollup,
		ToolScenarioCompose,
		ToolScenarioSweep,
		ToolScenarioSweepMaterialize,
		ToolMediaReferenceMeta,
		ToolWorkshopSavedViewsList,
		ToolScheduledActionsList,
		ToolScheduledActionsCancel,
	} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing expected MCP tool %q", want)
		}
	}
	searchProps := byName[ToolSearch].InputSchema["properties"].(map[string]any)
	if _, ok := searchProps["asOf"]; !ok {
		t.Fatalf("objects_search schema missing asOf")
	}
	whereProps := searchProps["where"].(map[string]any)["properties"].(map[string]any)
	for _, geoOp := range []string{"withinPolygon", "intersects", "geoContains"} {
		if _, ok := whereProps[geoOp]; !ok {
			t.Fatalf("whereSchema missing GeoShape predicate %q", geoOp)
		}
	}
	aggProps := byName[ToolAggregate].InputSchema["properties"].(map[string]any)
	if _, ok := aggProps["groupByBuckets"]; !ok {
		t.Fatalf("objects_aggregate missing groupByBuckets")
	}
	metricEnum := aggProps["metrics"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["op"].(map[string]any)["enum"].([]string)
	joined := strings.Join(metricEnum, ",")
	for _, op := range []string{"countDistinct", "percentile", "p50", "p90", "p95", "p99"} {
		if !strings.Contains(joined, op) {
			t.Fatalf("metricArraySchema missing op %q in %v", op, metricEnum)
		}
	}

	// 2. Live server call checks against mock backend verifying forwarding & Elicitation on cancel.
	var lastPath, lastQuery, lastMarkings string
	var lastBody map[string]any
	beSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastQuery = r.URL.RawQuery
		lastMarkings = r.Header.Get("X-Actor-Markings")
		raw, _ := io.ReadAll(r.Body)
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/timeseries/formula"):
			_, _ = w.Write([]byte(`{"ontologyVersion":3,"series":[{"alias":"s1","points":[{"ts":"2026-12-26T00:00:00Z","value":42.5}]}]}`))
		case strings.HasSuffix(r.URL.Path, "/timeseries/rollup"):
			_, _ = w.Write([]byte(`{"objectType":"Aircraft","property":"egtSeries","source":"telemetry","interval":"15m","perObjectAgg":"avg","fleetMetrics":["mean","p95"],"evaluatedObjects":2,"seriesWithData":2,"emptySeriesCount":0,"ontologyVersion":3,"buckets":[{"ts":"2026-12-26T00:00:00Z","count":2,"metrics":{"mean":620,"p95":640}}]}`))
		case strings.Contains(r.URL.Path, "/media/"):
			_, _ = w.Write([]byte(`{"objectType":"WorkOrder","pk":"WO-1","property":"manualRef","contentUrl":"/media/WO-1","chunks":[]}`))
		case strings.HasSuffix(r.URL.Path, "/workshopSavedViews"):
			_, _ = w.Write([]byte(`{"data":[{"viewId":"v1","name":"Urgent"}]}`))
		case strings.HasSuffix(r.URL.Path, "/scheduled-actions"):
			_, _ = w.Write([]byte(`{"scheduledActions":[{"id":"sch_1","status":"SCHEDULED"}]}`))
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			_, _ = w.Write([]byte(`{"id":"sch_1","status":"CANCELLED","cancelReason":"superseded"}`))
		default:
			_, _ = w.Write([]byte(`{"data":[{"type":"WorkOrder","pk":"WO-1","properties":{"status":"OPEN"}}]}`))
		}
	}))
	defer beSrv.Close()

	srv := &Server{
		Ontologies:    fixedOnt{ont},
		Backend:       &Backend{QueryURL: beSrv.URL, ActionURL: beSrv.URL, Ontology: ont.APIName, HTTP: beSrv.Client()},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: []byte("0123456789abcdef0123456789abcdef"),
		Now:           func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) },
	}
	h := http.Header{
		"X-Actor":          []string{"alice"},
		"X-Actor-Markings": []string{"MRO_INTERNAL"},
	}
	p := auth.Principal{ID: "alice", Kind: auth.KindUser, Markings: []string{"MRO_INTERNAL"}}
	mkReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header = h.Clone()
		return r
	}

	// asOf forwarding on objects_get & objects_links
	if _, perr := srv.callTool(mkReq(), ont, p, ToolGet, map[string]any{
		"objectType": "WorkOrder", "pk": "WO-1", "asOf": "2026-12-01T00:00:00Z",
	}, nil, "", nil); perr != nil {
		t.Fatalf("objects_get asOf error: %+v", perr)
	}
	if !strings.Contains(lastQuery, "asOf=2026-12-01T00%3A00%3A00Z") || lastMarkings != "MRO_INTERNAL" {
		t.Fatalf("expected asOf query & markings forwarded, got query=%q markings=%q", lastQuery, lastMarkings)
	}

	// GeoShape contains({field, shape}) normalization to geoContains
	if _, perr := srv.callTool(mkReq(), ont, p, ToolSearch, map[string]any{
		"objectType": "WorkOrder",
		"where": map[string]any{
			"contains": map[string]any{
				"field": "zone",
				"shape": map[string]any{"type": "Point", "coordinates": []any{121.4, 31.2}},
			},
		},
		"asOf": "2026-12-10T00:00:00Z",
	}, nil, "", nil); perr != nil {
		t.Fatalf("objects_search geoshape error: %+v", perr)
	}
	whereSent := lastBody["where"].(map[string]any)
	if _, ok := whereSent["geoContains"]; !ok {
		t.Fatalf("expected contains({field,shape}) normalized to geoContains, got %+v", whereSent)
	}

	// timeseries_formula
	res, perr := srv.callTool(mkReq(), ont, p, ToolTimeSeriesFormula, map[string]any{
		"series": []any{map[string]any{"alias": "s1", "objectType": "Aircraft", "pk": "B-1001", "property": "egtSeries"}},
		"steps":  []any{map[string]any{"output": "ma", "op": "rollingMean", "input": "s1", "window": 3}},
	}, nil, "", nil)
	if perr != nil || res["isError"] == true {
		t.Fatalf("timeseries_formula failed: %+v %+v", res, perr)
	}

	// timeseries_rollup
	res, perr = srv.callTool(mkReq(), ont, p, ToolTimeSeriesRollup, map[string]any{
		"objectSet": map[string]any{"base": map[string]any{"objectType": "Aircraft"}},
		"property":  "egtSeries",
		"interval":  "15m",
	}, nil, "", nil)
	if perr != nil || res["isError"] == true || !strings.HasSuffix(lastPath, "/timeseries/rollup") {
		t.Fatalf("timeseries_rollup failed: path=%q res=%+v err=%+v", lastPath, res, perr)
	}

	// media_reference_meta
	res, perr = srv.callTool(mkReq(), ont, p, ToolMediaReferenceMeta, map[string]any{
		"objectType": "WorkOrder", "pk": "WO-1", "property": "manualRef",
	}, nil, "", nil)
	if perr != nil || !strings.Contains(lastPath, "/objects/WorkOrder/WO-1/media/manualRef") || !strings.Contains(lastQuery, "meta=true") {
		t.Fatalf("media_reference_meta unexpected path=%q query=%q err=%+v", lastPath, lastQuery, perr)
	}

	// workshop_saved_views_list
	res, perr = srv.callTool(mkReq(), ont, p, ToolWorkshopSavedViewsList, map[string]any{"appName": "mroOps"}, nil, "", nil)
	if perr != nil || !strings.Contains(lastQuery, "appName=mroOps") {
		t.Fatalf("workshop_saved_views_list failed: query=%q err=%+v", lastQuery, perr)
	}

	// scheduled_actions_list
	res, perr = srv.callTool(mkReq(), ont, p, ToolScheduledActionsList, map[string]any{"status": "SCHEDULED", "limit": json.Number("10")}, nil, "", nil)
	if perr != nil || !strings.Contains(lastQuery, "status=SCHEDULED") {
		t.Fatalf("scheduled_actions_list failed: query=%q err=%+v", lastQuery, perr)
	}

	// scheduled_actions_cancel requires MCP elicitation first, then executes upon confirm=true
	caps := map[string]json.RawMessage{"elicitation": json.RawMessage(`{}`)}
	cancelArgs := map[string]any{"id": "sch_1", "reason": "superseded"}
	elicitationRes, perr := srv.callTool(mkReq(), ont, p, ToolScheduledActionsCancel, cancelArgs, nil, "", caps)
	if perr != nil || elicitationRes["resultType"] != "input_required" {
		t.Fatalf("expected elicitation input_required on scheduled_actions_cancel, got %+v err=%+v", elicitationRes, perr)
	}
	reqState, _ := elicitationRes["requestState"].(string)
	if reqState == "" {
		t.Fatalf("missing requestState in elicitation response")
	}
	inputs := map[string]json.RawMessage{
		confirmKey: json.RawMessage(`{"action":"accept","content":{"confirm":true}}`),
	}
	confirmedRes, perr := srv.callTool(mkReq(), ont, p, ToolScheduledActionsCancel, cancelArgs, inputs, reqState, caps)
	if perr != nil || confirmedRes["isError"] == true || !strings.HasSuffix(lastPath, "/scheduled-actions/sch_1/cancel") {
		t.Fatalf("confirmed scheduled_actions_cancel failed: res=%+v path=%q err=%+v", confirmedRes, lastPath, perr)
	}
}
