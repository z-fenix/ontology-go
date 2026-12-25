package automate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// viewer lets a person view every object that is not hidden from them, but no value of the redacted properties.
type viewer struct {
	hidden   map[string]bool // by primary key
	redacted []string
	seen     map[string]any // values that differ from the stored ones
	err      error
}

func (v viewer) ViewObjects(_ context.Context, _ string, pks []string) (map[string]ObjectView, error) {
	if v.err != nil {
		return nil, v.err
	}
	out := map[string]ObjectView{}
	for _, pk := range pks {
		if v.hidden[pk] {
			continue
		}
		props := map[string]any{"status": "DOWN", "margin": json.Number("77"), "egt": map[string]any{}, "openOrders": json.Number("9")}
		for name, value := range v.seen {
			props[name] = value
		}
		for _, name := range v.redacted {
			props[name] = nil
		}
		out[pk] = ObjectView{Properties: props, Redacted: v.redacted}
	}
	return out, nil
}

func plants(n int) dryRunBatch {
	b := dryRunBatch{objectType: "Plant"}
	for i := range n {
		pk := fmt.Sprintf("P-%d", i+1)
		b.objects = append(b.objects, &objstore.Object{Ref: objstore.ObjectRef{Type: "Plant", PK: pk}, Props: map[string]any{
			"status": "DOWN", "margin": int64(77), "openOrders": int64(9), "egt": map[string]any{"seriesId": "series-of-" + pk}}})
	}
	return b
}

func plantOntology(telemetry string) *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName:    "mro",
		Connectors: map[string]spec.Connector{"telemetry": {Kind: "timeseries_http", BaseURL: telemetry}},
		ObjectTypes: map[string]*spec.ObjectType{"Plant": {APIName: "Plant", Properties: map[string]*spec.Property{
			"status": {APIName: "status"}, "margin": {APIName: "margin"}, "openOrders": {APIName: "openOrders", Derived: &spec.DerivedSpec{}},
			"egt": {APIName: "egt", TimeSeries: &spec.TimeSeriesConfig{Connector: "telemetry"}},
		}}},
	}
}

func TestDryRunLeavesOutWhatTheCallerMayNotRead(t *testing.T) {
	at := &spec.AutomationType{APIName: "down",
		Trigger: spec.AutomationTrigger{Event: &spec.AutomationEvent{ObjectType: "Plant", On: "MODIFY", Condition: `object.margin == 77`}},
		Action: spec.AutomationAction{Type: "notify", Parameters: map[string]string{
			"pk": "{{pk}}", "status": "{{ object.status }}", "margin": "{{ object.margin }}", "text": "{{pk}}: {{object.margin}}",
			"nested": "{{object.margin.amount}}", "all": "{{object}}", "orders": "{{object.openOrders}} open"}}}
	run := func(v viewer) DryRunMatch {
		t.Helper()
		res, err := newDryRun(plantOntology(""), at, v).scan(t.Context(), []dryRunBatch{plants(1)}, SeriesReader{})
		if err != nil || len(res.Matches) != 1 {
			t.Fatalf("dry run = %+v, %v", res, err)
		}
		return res.Matches[0]
	}
	m := run(viewer{redacted: []string{"margin"}})
	if !slices.Equal(m.RedactedParams, []string{"all", "margin", "nested", "text"}) {
		t.Errorf("redacted parameters = %v", m.RedactedParams)
	}
	for _, name := range m.RedactedParams {
		if v, has := m.RenderedParams[name]; !has || v != nil {
			t.Errorf("%s = %v, want null", name, v)
		}
	}
	if raw, _ := json.Marshal(m); strings.Contains(string(raw), "77") || m.RenderedParams["status"] != "DOWN" || m.RenderedParams["pk"] != "P-1" || m.RenderedParams["orders"] != "9 open" {
		t.Errorf("match = %s", raw)
	}
	// A derived property counts linked objects; the caller gets the number that counts those they may view.
	if m := run(viewer{redacted: []string{"margin"}, seen: map[string]any{"openOrders": json.Number("4")}}); m.RenderedParams["orders"] != "4 open" {
		t.Errorf("orders = %v, want the caller's value", m.RenderedParams["orders"])
	}
	delete(at.Action.Parameters, "nested")
	if m := run(viewer{}); len(m.RedactedParams) != 0 || m.RenderedParams["margin"] != int64(77) || m.RenderedParams["text"] != "P-1: 77" {
		t.Errorf("without a restriction: %+v", m)
	}

	failure := errors.New("permissions are unknown")
	if res, err := newDryRun(plantOntology(""), at, viewer{err: failure}).scan(t.Context(), []dryRunBatch{plants(1)}, SeriesReader{}); !errors.Is(err, failure) || res != nil {
		t.Errorf("without permissions: %+v, %v", res, err)
	}
}

func TestDryRunOfATimeSeriesTriggerKeepsTheMetricFromThoseWhoMayNotReadIt(t *testing.T) {
	telemetry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"points":[{"ts":"2026-03-01T10:00:00Z","value":745.128}]}`))
	}))
	defer telemetry.Close()
	at := &spec.AutomationType{APIName: "hot",
		Trigger: spec.AutomationTrigger{TimeSeries: &spec.AutomationTimeSeriesTrigger{ObjectType: "Plant", Property: "egt", Agg: "max", Op: "gt", Threshold: 700}},
		Action:  spec.AutomationAction{Type: "notify", Parameters: map[string]string{"what": "{{pk}} at {{metricValue}}"}}}
	run := func(ont *spec.CompiledOntology, v viewer) (*DryRunResult, string) {
		t.Helper()
		res, err := newDryRun(ont, at, v).scan(t.Context(), []dryRunBatch{plants(2)}, SeriesReader{})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(res)
		return res, string(raw)
	}
	res, raw := run(plantOntology(telemetry.URL), viewer{hidden: map[string]bool{"P-2": true}})
	if res.MatchedCount != 2 || res.HiddenCount != 1 || len(res.Matches) != 1 || *res.Matches[0].MetricValue != 745.13 || res.Matches[0].RenderedParams["what"] != "P-1 at 745.128" {
		t.Errorf("with the metric: %s", raw)
	}
	if res, raw = run(plantOntology(telemetry.URL), viewer{redacted: []string{"egt"}}); strings.Contains(raw, "745") || res.MatchedCount != 2 ||
		!slices.Equal(res.Matches[0].RedactedParams, []string{"what"}) || res.Matches[0].Note != "max(egt) gt 700.00" {
		t.Errorf("without the metric: %s", raw)
	}
	// The address of a request that failed has the name of the series in it.
	if res, raw = run(plantOntology("http://127.0.0.1:1"), viewer{hidden: map[string]bool{"P-1": true, "P-2": true}}); strings.Contains(raw, "series-of") || !strings.Contains(res.Summary, "2 could not be read") {
		t.Errorf("series that cannot be read: %s", raw)
	}
}
