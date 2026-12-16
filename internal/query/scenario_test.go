package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

type keywordEmbedder struct{}

func (keywordEmbedder) Dimensions() int { return 3 }

func (keywordEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, txt := range texts {
		low := strings.ToLower(txt)
		v := []float32{0.01, 0.01, 0.01}
		if strings.Contains(low, "hydraulic") {
			v[0] = 1.0
		}
		if strings.Contains(low, "avionics") {
			v[1] = 1.0
		}
		if strings.Contains(low, "turbine") {
			v[2] = 1.0
		}
		out[i] = v
	}
	return out, nil
}

func TestQueryScenarioOverlayGetAggregateAndOpenSearchFusion(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"wo.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: title
  search:
    enabled: true
    textFields: [title]
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
    status: { type: string, required: true }
    cost: double
    titleVec: { type: "vector(3)", derivedFrom: title }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1

	baseStore := &fakeStore{objs: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, RID: "ri.object.1", Version: 1, Props: map[string]any{"id": "WO-1", "title": "Hydraulic pump leak", "status": "OPEN", "cost": 100.0}},
		{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"}, RID: "ri.object.2", Version: 1, Props: map[string]any{"id": "WO-2", "title": "Hydraulic valve check", "status": "OPEN", "cost": 200.0}},
		{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-3"}, RID: "ri.object.3", Version: 1, Props: map[string]any{"id": "WO-3", "title": "Cabin light", "status": "CLOSED", "cost": 50.0}},
	}}

	// Fake OpenSearch returning baseline hits for WO-1 and WO-2.
	osSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hits": map[string]any{
				"total": map[string]any{"value": 2},
				"hits": []map[string]any{
					{"_id": "WO-1", "_score": 2.5},
					{"_id": "WO-2", "_score": 2.0},
				},
			},
		})
	}))
	defer osSrv.Close()

	scenarios := objstore.NewMemScenarioStore()
	ctx := context.Background()
	scMeta, err := scenarios.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "mro",
		BaseOntologyVer: 1,
		Name:            "Sandbox",
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inside the scenario:
	// - WO-1 is DELETED
	// - WO-2 is MODIFIED: status -> "CLOSED", cost -> 500, title -> "Avionics rewiring" (no longer matches "hydraulic" or status="OPEN"!)
	// - WO-4 is CREATED: title -> "Hydraulic actuator overhaul", status -> "OPEN", cost -> 400
	_, err = scenarios.AppendScenarioAction(ctx, "mro", scMeta.ScenarioID,
		objstore.ScenarioActionEntry{ActionRID: "ri.action-run.sim1", ActionType: "sim", ActorID: "alice"},
		[]objstore.ScenarioObjectOverlay{
			{ObjectType: "WorkOrder", ObjectPK: "WO-1", BaseVersion: 1, SimVersion: 2, Op: objstore.OpDelete, Deleted: true},
			{ObjectType: "WorkOrder", ObjectPK: "WO-2", BaseVersion: 1, SimVersion: 2, Op: objstore.OpModify,
				PropsDelta: map[string]any{"title": "Avionics rewiring", "status": "CLOSED", "cost": 500.0},
				FullProps:  map[string]any{"id": "WO-2", "title": "Avionics rewiring", "status": "CLOSED", "cost": 500.0}},
			{ObjectType: "WorkOrder", ObjectPK: "WO-4", BaseVersion: 0, SimVersion: 1, Op: objstore.OpCreate,
				PropsDelta: map[string]any{"title": "Hydraulic actuator overhaul", "status": "OPEN", "cost": 400.0},
				FullProps:  map[string]any{"id": "WO-4", "title": "Hydraulic actuator overhaul", "status": "OPEN", "cost": 400.0}},
		}, nil)
	if err != nil {
		t.Fatal(err)
	}

	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      baseStore,
		Authz:      authz.AllowAll{},
		OpenSearch: &search.Client{URL: osSrv.URL},
		Embedder:   keywordEmbedder{},
		Scenarios:  scenarios,
	}
	h := &Handler{Service: svc, Ontology: "mro", Auth: auth.HeaderAuthenticator{}}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	callHTTP := func(method, path, scenarioID string, body any) (int, map[string]any) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Actor", "alice")
		if scenarioID != "" {
			req.Header.Set(ScenarioHeader, scenarioID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 1. Baseline Get(WO-1) returns 200; Scenario Get(WO-1) returns 404 (deleted in overlay); Scenario Get(WO-4) returns 200!
	if code, _ := callHTTP(http.MethodGet, "/api/v1/ontologies/mro/objects/WorkOrder/WO-1", "", nil); code != http.StatusOK {
		t.Fatalf("baseline Get WO-1 = %d, want 200", code)
	}
	if code, _ := callHTTP(http.MethodGet, "/api/v1/ontologies/mro/objects/WorkOrder/WO-1", scMeta.ScenarioID, nil); code != http.StatusNotFound {
		t.Fatalf("scenario Get deleted WO-1 = %d, want 404", code)
	}
	code, wo4 := callHTTP(http.MethodGet, "/api/v1/ontologies/mro/objects/WorkOrder/WO-4", scMeta.ScenarioID, nil)
	if code != http.StatusOK || wo4["pk"] != "WO-4" {
		t.Fatalf("scenario Get created WO-4 = %d (%v)", code, wo4)
	}

	// 2. Scenario Aggregate reflects overlay (OPEN: WO-4 cost=400; CLOSED: WO-2 cost=500 + WO-3 cost=50 = 550).
	code, agg := callHTTP(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/aggregate", scMeta.ScenarioID, map[string]any{
		"groupBy": []string{"status"},
		"metrics": []map[string]any{
			{"op": "count", "name": "n"},
			{"op": "sum", "field": "cost", "name": "totalCost"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("scenario aggregate = %d (%v)", code, agg)
	}
	groups := agg["groups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("expected 2 status groups, got %v", groups)
	}
	byStatus := map[string]map[string]any{}
	for _, g := range groups {
		gm := g.(map[string]any)
		st := gm["group"].(map[string]any)["status"].(string)
		byStatus[st] = gm["metrics"].(map[string]any)
	}
	if byStatus["OPEN"]["n"] != float64(1) || byStatus["OPEN"]["totalCost"] != float64(400) {
		t.Fatalf("OPEN metrics = %v, want n=1 totalCost=400", byStatus["OPEN"])
	}
	if byStatus["CLOSED"]["n"] != float64(2) || byStatus["CLOSED"]["totalCost"] != float64(550) {
		t.Fatalf("CLOSED metrics = %v, want n=2 totalCost=550", byStatus["CLOSED"])
	}

	// 3. Scenario TextSearch("hydraulic", where status="OPEN"):
	// Baseline OpenSearch returned WO-1 & WO-2, but WO-1 is deleted and WO-2 changed to "Avionics rewiring" + CLOSED,
	// while newly created WO-4 ("Hydraulic actuator overhaul", OPEN) matches!
	code, textRes := callHTTP(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/search/text", scMeta.ScenarioID, map[string]any{
		"query": "hydraulic",
		"where": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}},
	})
	if code != http.StatusOK {
		t.Fatalf("scenario textSearch = %d (%v)", code, textRes)
	}
	hits := textRes["data"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["pk"] != "WO-4" {
		t.Fatalf("scenario textSearch hits = %v, want only [WO-4]", hits)
	}

	// 4. Scenario HybridSearch("hydraulic", where status="OPEN") also strips WO-1/WO-2 and returns WO-4!
	code, hybRes := callHTTP(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/search/hybrid", scMeta.ScenarioID, map[string]any{
		"query": "hydraulic",
		"where": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}},
	})
	if code != http.StatusOK {
		t.Fatalf("scenario hybridSearch = %d (%v)", code, hybRes)
	}
	hybHits := hybRes["data"].([]any)
	if len(hybHits) != 1 || hybHits[0].(map[string]any)["pk"] != "WO-4" {
		t.Fatalf("scenario hybridSearch hits = %v, want only [WO-4]", hybHits)
	}
}
