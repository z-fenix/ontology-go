package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type multimodalStaticOnt struct{ ont *spec.CompiledOntology }

func (m multimodalStaticOnt) Active(context.Context) (*spec.CompiledOntology, error) {
	return m.ont, nil
}
func (m multimodalStaticOnt) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return m.ont, nil
}

func TestLiveReportMultimodalSectionsAndWatermarkedPDF(t *testing.T) {
	// Fake federated HTTP timeseries server.
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"points": []map[string]any{
				{"timestamp": time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339), "value": 42.5},
				{"timestamp": time.Now().UTC().Add(-1 * time.Hour).Format(time.RFC3339), "value": 55.0},
				{"timestamp": time.Now().UTC().Format(time.RFC3339), "value": 48.0},
			},
		})
	}))
	defer tsSrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "fleet_ops",
		Version: 1,
		Connectors: map[string]spec.Connector{
			"ts_http": {Kind: "timeseries_http", BaseURL: tsSrv.URL},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Vessel": {
				APIName:       "Vessel",
				PrimaryKey:    "id",
				TitleProperty: "name",
				PropertyOrder: []string{"id", "name", "location", "status", "fuelTemp"},
				Properties: map[string]*spec.Property{
					"id":       {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"name":     {APIName: "name", Type: spec.TypeRef{Base: spec.TString}},
					"location": {APIName: "location", Type: spec.TypeRef{Base: spec.TGeoPoint}},
					"status":   {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
					"fuelTemp": {
						APIName: "fuelTemp",
						Type:    spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{
							Connector: "ts_http",
							Endpoint:  "/series",
						},
					},
				},
			},
		},
	}

	store := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Vessel", PK: "V-1"}: {
				Ref:      objstore.ObjectRef{Type: "Vessel", PK: "V-1"},
				Markings: []string{"CLASSIFICATION:SECRET"},
				Props: map[string]any{
					"id":       "V-1",
					"name":     "Aurora",
					"status":   "ACTIVE",
					"location": map[string]any{"lat": 31.23, "lon": 121.47},
					"fuelTemp": "series-v1",
				},
			},
			{Type: "Vessel", PK: "V-2"}: {
				Ref: objstore.ObjectRef{Type: "Vessel", PK: "V-2"},
				Props: map[string]any{
					"id":       "V-2",
					"name":     "Borealis",
					"status":   "MAINTENANCE",
					"location": map[string]any{"type": "Point", "coordinates": []any{116.40, 39.90}},
					"fuelTemp": "series-v2",
				},
			},
		},
	}

	scStore := objstore.NewMemScenarioStore()
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	scMeta, err := scStore.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "fleet_ops",
		Name:            "Reroute Fleet Plan",
		CreatedBy:       "alice",
		Visibility:      objstore.ScenarioVisibilityOrg,
		BaseOntologyVer: 1,
		BranchName:      "main",
	})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, err := scStore.AppendScenarioAction(ctx, "fleet_ops", scMeta.ScenarioID,
		objstore.ScenarioActionEntry{ActionType: "rerouteVessel", ActorID: "alice"},
		[]objstore.ScenarioObjectOverlay{
			{
				ObjectType: "Vessel",
				ObjectPK:   "V-1",
				Op:         objstore.OpModify,
				PropsDelta: map[string]any{"status": "REROUTED"},
				FullProps:  map[string]any{"id": "V-1", "name": "Aurora", "status": "REROUTED"},
				Markings:   []string{"CLASSIFICATION:SECRET"},
			},
			{
				ObjectType: "Vessel",
				ObjectPK:   "V-3",
				Op:         objstore.OpCreate,
				FullProps:  map[string]any{"id": "V-3", "name": "Cygnus", "status": "PLANNED"},
			},
		},
		nil,
	); err != nil {
		t.Fatalf("AppendScenarioAction: %v", err)
	}

	svc := &Service{
		Ontologies: multimodalStaticOnt{ont: ont},
		Store:      store,
		Scenarios:  scStore,
	}
	alice := Caller{
		ID:       "alice",
		Groups:   []string{"platform_admin"},
		Markings: []string{"CLASSIFICATION:SECRET"},
	}

	// Create a Quiver board with an aggregate_chart card.
	board, err := svc.CreateQuiverBoard(ctx, alice, CreateQuiverBoardRequest{
		Name:       "Fleet Status Board",
		Visibility: SavedVisibilityOrg,
		Cards: []map[string]any{
			{
				"id":         "c_status",
				"title":      "Vessels by Status",
				"kind":       "aggregate_chart",
				"objectType": "Vessel",
				"groupBy":    "status",
				"metricOp":   "count",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateQuiverBoard: %v", err)
	}

	// Create a multimodal LiveReport using all 4 new section kinds.
	rpt, err := svc.CreateLiveReport(ctx, alice, CreateLiveReportRequest{
		Title:      "Multimodal Fleet Briefing",
		Visibility: SavedVisibilityOrg,
		Sections: []LiveReportSection{
			{ID: "ts1", Kind: "timeseries", Title: "Fuel Temp Trend", ObjectType: "Vessel", ObjectPK: "V-1", Field: "fuelTemp", Unit: "C"},
			{ID: "map1", Kind: "spatial_map", Title: "Fleet Positions", ObjectType: "Vessel", GeoProperty: "location"},
			{ID: "qv1", Kind: "quiver_card", Title: "Status Breakdown", QuiverBoardID: board.ID, QuiverCardID: "c_status"},
			{ID: "sc1", Kind: "scenario_summary", Title: "What-If Delta", ScenarioID: scMeta.ScenarioID},
		},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}

	ev, err := svc.EvaluateLiveReportWithParams(ctx, alice, rpt.ID, nil)
	if err != nil {
		t.Fatalf("EvaluateLiveReportWithParams: %v", err)
	}
	if len(ev.Sections) != 4 {
		t.Fatalf("expected 4 sections, got %d", len(ev.Sections))
	}
	if !slices.Contains(ev.MarkingsSeen, "CLASSIFICATION:SECRET") {
		t.Fatalf("expected CLASSIFICATION:SECRET marking propagated to report, got %v", ev.MarkingsSeen)
	}
	// Verify timeseries section
	if ev.Sections[0].Error != "" || len(ev.Sections[0].TimeSeriesPoints) != 3 || ev.Sections[0].TimeSeriesStats == nil || ev.Sections[0].TimeSeriesStats.Max != 55.0 {
		t.Fatalf("unexpected timeseries section: %+v", ev.Sections[0])
	}
	// Verify spatial_map section
	if ev.Sections[1].Error != "" || len(ev.Sections[1].SpatialFeatures) != 2 {
		t.Fatalf("unexpected spatial_map section: %+v", ev.Sections[1])
	}
	// Verify quiver_card section
	if ev.Sections[2].Error != "" || ev.Sections[2].QuiverCard == nil || len(ev.Sections[2].QuiverCard.Buckets) != 2 {
		t.Fatalf("unexpected quiver_card section: %+v", ev.Sections[2])
	}
	// Verify scenario_summary section
	if ev.Sections[3].Error != "" || ev.Sections[3].ScenarioSummary == nil || ev.Sections[3].ScenarioSummary.CreatedCount != 1 || ev.Sections[3].ScenarioSummary.ModifiedCount != 1 {
		t.Fatalf("unexpected scenario_summary section: %+v", ev.Sections[3])
	}

	// Verify PDF export requires justification (428) because CLASSIFICATION:SECRET marking was seen,
	// and succeeds with valid justification returning valid %PDF- bytes.
	if _, err := svc.ExportLiveReportPDFWithParams(ctx, alice, rpt.ID, nil, ""); err == nil {
		t.Fatalf("expected 428 EXPORT_JUSTIFICATION_REQUIRED when marking seen without justification")
	}
	pdfOut, err := svc.ExportLiveReportPDFWithParams(ctx, alice, rpt.ID, nil, "Executive fleet review briefing")
	if err != nil {
		t.Fatalf("ExportLiveReportPDFWithParams: %v", err)
	}
	if !bytes.HasPrefix(pdfOut.Bytes, []byte("%PDF-")) || len(pdfOut.Bytes) < 1024 {
		t.Fatalf("expected valid watermarked PDF bytes, got len=%d", len(pdfOut.Bytes))
	}
}
