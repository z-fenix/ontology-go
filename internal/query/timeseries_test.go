package query

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

type stubObjStore struct {
	objs map[objstore.ObjectRef]*objstore.Object
}

func (s stubObjStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if o, ok := s.objs[r]; ok {
			out[r] = o
		}
	}
	return out, nil
}
func (s stubObjStore) Links(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int) ([]*objstore.Object, error) {
	return nil, nil
}
func (s stubObjStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return nil, false, nil
}
func (s stubObjStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func TestTimeSeriesFederationHTTPDownsamplingAndMarkingsGuard(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/telemetry/points" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"points": []map[string]any{
				{"ts": base.Format(time.RFC3339), "value": 610.0},
				{"ts": base.Add(5 * time.Minute).Format(time.RFC3339), "value": 630.0},
				{"ts": base.Add(15 * time.Minute).Format(time.RFC3339), "value": 650.0},
				{"ts": base.Add(20 * time.Minute).Format(time.RFC3339), "value": 670.0},
			},
		})
	}))
	defer tsSrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 5,
		Connectors: map[string]spec.Connector{
			"engine_ts": {Kind: "timeseries_http", BaseURL: tsSrv.URL},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Aircraft": {
				APIName:       "Aircraft",
				PrimaryKey:    "tailNumber",
				TitleProperty: "tailNumber",
				PropertyOrder: []string{"tailNumber", "engineEgt", "secretVibration"},
				Properties: map[string]*spec.Property{
					"tailNumber": {APIName: "tailNumber", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
					"engineEgt": {
						APIName: "engineEgt", Type: spec.TypeRef{Base: spec.TTimeSeries}, Sensitivity: spec.SensInternal,
						TimeSeries: &spec.TimeSeriesConfig{Connector: "engine_ts", Endpoint: "/telemetry/points", DefaultUnit: "degC"},
					},
					"secretVibration": {
						APIName: "secretVibration", Type: spec.TypeRef{Base: spec.TTimeSeries}, Sensitivity: spec.SensConfidential,
						Markings:   []string{"COMPARTMENT:PROPULSION"},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "engine_ts", Endpoint: "/telemetry/points"},
					},
				},
			},
		},
	}

	ref := objstore.ObjectRef{Type: "Aircraft", PK: "9V-SKA"}
	svc := &Service{
		Ontologies: virtualStaticOnt{ont},
		Store: stubObjStore{objs: map[objstore.ObjectRef]*objstore.Object{
			ref: {
				Ref: ref, RID: "ri.mro.aircraft.9V-SKA", Version: 1,
				Props: map[string]any{
					"tailNumber": "9V-SKA",
					"engineEgt":  map[string]any{"seriesId": "egt-9V-SKA", "unit": "degC"},
				},
			},
		}},
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"propulsion": spec.SensConfidential},
		Virtual:    NewVirtualTableExecutor(webhook.EnvSecrets{}, nil),
	}

	from := base
	to := base.Add(30 * time.Minute)
	alice := Caller{ID: "alice", OrgID: "default"}
	res, err := svc.GetTimeSeriesPoints(context.Background(), alice, "Aircraft", "9V-SKA", "engineEgt", TimeSeriesPointsRequest{
		From:     &from,
		To:       &to,
		Interval: "15m",
		Agg:      "avg",
	})
	if err != nil {
		t.Fatalf("GetTimeSeriesPoints: %v", err)
	}
	if res.SeriesID != "egt-9V-SKA" || res.Unit != "degC" || len(res.Points) != 2 {
		t.Fatalf("unexpected downsampled timeseries response: %+v", res)
	}
	if res.Points[0].Value != 620.0 || res.Points[1].Value != 660.0 {
		t.Fatalf("expected 15m averages [620, 660], got [%v, %v]", res.Points[0].Value, res.Points[1].Value)
	}

	// Caller lacking COMPARTMENT:PROPULSION marking must be denied with 403 FIELD_NOT_PERMITTED.
	_, err = svc.GetTimeSeriesPoints(context.Background(), alice, "Aircraft", "9V-SKA", "secretVibration", TimeSeriesPointsRequest{
		From: &from, To: &to,
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for redacted timeseries property, got %v", err)
	}
}
