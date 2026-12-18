//go:build integration

package automate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// only leaves at as the one automation of the fixture's ontology.
func (f *fixture) only(at *spec.AutomationType) {
	at.Enabled = true
	f.ont.Automations = map[string]*spec.AutomationType{at.APIName: at}
}

func fleetGrounded(limit int, aircraft string) *spec.AutomationType {
	return &spec.AutomationType{
		APIName: "fleetGrounded",
		Trigger: spec.AutomationTrigger{ObjectSet: &spec.AutomationObjectSetTrigger{ObjectType: "Aircraft", Mode: "THRESHOLD",
			Condition: `object.status == "GROUNDED"`, ThresholdOp: "gte", ThresholdValue: &limit}},
		Action: spec.AutomationAction{Type: "groundAircraft", Parameters: map[string]string{"aircraft": aircraft, "reason": "many"}},
	}
}

func (f *fixture) watcher(app Applier) *Watcher {
	return &Watcher{Store: f.as, Objects: f.store, Ontologies: staticOntology{f.ont}, Applier: app, Interval: time.Nanosecond}
}

func (f *fixture) check(t *testing.T, w *Watcher) {
	t.Helper()
	if err := w.checkOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) status(t *testing.T, pk, status string) {
	t.Helper()
	f.apply(t, objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk}, Changes: map[string]any{"status": status}})
}

// aircraftOf lists the aircraft the recorded calls were made for.
func (r *recordingApplier) aircraftOf() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.calls {
		out = append(out, fmt.Sprint(c.Parameters["aircraft"]))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func TestIntegrationThresholdRunsOnceWhenItIsReached(t *testing.T) {
	f := setup(t)
	f.only(fleetGrounded(2, "B-1234"))
	app := &recordingApplier{}
	w := f.watcher(app)
	f.aircraft(t, "B-1", "GROUNDED")
	f.aircraft(t, "B-2", "ACTIVE")
	f.apply(t, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-3"}, Changes: map[string]any{"model": "A320"}}) // no status
	f.check(t, w)
	f.check(t, w)
	if app.count() != 0 {
		t.Fatalf("%d runs below the threshold", app.count())
	}
	f.status(t, "B-2", "GROUNDED")

	// Several replicas see it at the same time, and go on looking.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			replica := f.watcher(app)
			for range 5 {
				if err := replica.checkOnce(f.ctx); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if app.count() != 1 {
		t.Fatalf("%d runs after the threshold was reached once, want 1", app.count())
	}

	f.status(t, "B-2", "ACTIVE")
	f.check(t, w)
	f.status(t, "B-2", "GROUNDED")
	f.check(t, w)
	f.check(t, w)
	if app.count() != 2 {
		t.Fatalf("%d runs after the threshold was reached again, want 2", app.count())
	}
	if runs := f.runs(t); len(runs) != 2 || runs[0].Trigger != "objectSet:Aircraft:THRESHOLD" || runs[0].Status != "COMMITTED" {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestIntegrationThresholdReachedBeforeTheFirstEvaluation(t *testing.T) {
	f := setup(t)
	f.only(fleetGrounded(1, "B-1234"))
	app := &recordingApplier{}
	f.aircraft(t, "B-1", "GROUNDED")
	f.check(t, f.watcher(app))
	f.check(t, f.watcher(app))
	if app.count() != 0 {
		t.Fatalf("%d runs for a condition that held before the automation was first evaluated", app.count())
	}
}

func TestIntegrationThresholdRunsForEveryMemberAcrossARestart(t *testing.T) {
	f := setup(t)
	f.only(fleetGrounded(3, "{{pk}}"))
	app := &recordingApplier{}
	w := f.watcher(app)
	f.aircraft(t, "B-1", "GROUNDED")
	f.aircraft(t, "B-2", "GROUNDED")
	f.aircraft(t, "B-3", "ACTIVE")
	f.check(t, w)
	f.status(t, "B-3", "GROUNDED")

	// The platform goes away after the first run, and the process restarts.
	w.Applier = applierFunc(func(req action.ApplyRequest) (*action.ApplyResult, error) {
		if app.count() == 1 {
			return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed")
		}
		return app.Apply(f.ctx, req)
	})
	if err := w.checkOnce(f.ctx); err == nil {
		t.Error("the check must report that the automation could not run")
	}
	if app.count() != 1 {
		t.Fatalf("%d runs before the restart", app.count())
	}
	w = f.watcher(app)
	w.Interval = time.Hour // an open run does not wait for the next evaluation
	f.check(t, w)
	f.check(t, w)
	if got := app.aircraftOf(); got != "B-1 B-2 B-3" {
		t.Fatalf("runs for %s, want each member once", got)
	}
}

func TestIntegrationAnotherSubjectStartsAfresh(t *testing.T) {
	f := setup(t)
	f.only(fleetGrounded(1, "B-1234"))
	app := &recordingApplier{}
	w := f.watcher(app)
	f.check(t, w)
	at := fleetGrounded(1, "B-1234")
	at.Trigger.ObjectSet.ObjectType, at.Trigger.ObjectSet.Condition = "WorkOrder", `object.status == "OPEN"`
	f.only(at)
	f.check(t, w)
	f.check(t, w)
	if app.count() != 0 {
		t.Fatalf("%d runs; the open work order was there before this trigger", app.count())
	}
}

// telemetry answers the series that the aircraft of the fixture refer to.
type telemetry struct {
	mu     sync.Mutex
	values map[string]string // series -> JSON points; none: 503
}

func (s *telemetry) set(series, points string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[series] = points
}

func (s *telemetry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	points, ok := s.values[r.URL.Query().Get("seriesId")]
	if !ok {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintf(w, `{"points":[%s]}`, points)
}

func (f *fixture) engineTooHot(t *testing.T, cooldownMinutes int) *telemetry {
	t.Helper()
	f.only(&spec.AutomationType{
		APIName: "engineTooHot",
		Trigger: spec.AutomationTrigger{TimeSeries: &spec.AutomationTimeSeriesTrigger{ObjectType: "Aircraft", Property: "engineEgtSeries",
			Agg: "max", Op: "gt", Threshold: 900, CooldownMinutes: cooldownMinutes}},
		Action: spec.AutomationAction{Type: "groundAircraft", Parameters: map[string]string{"aircraft": "{{pk}}", "reason": "EGT {{metricValue}}"}},
	})
	tel := &telemetry{values: map[string]string{}}
	srv := httptest.NewServer(tel)
	t.Cleanup(srv.Close)
	t.Setenv("ONTO_SOURCE_TELEMETRY_API_URL", srv.URL)
	return tel
}

func (f *fixture) engine(t *testing.T, pk string) {
	t.Helper()
	f.apply(t, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk},
		Changes: map[string]any{"model": "A320", "status": "ACTIVE", "engineEgtSeries": map[string]any{"seriesId": "egt-" + pk}}})
}

func TestIntegrationTimeSeriesRunsWhenTheMetricLeavesItsRange(t *testing.T) {
	f := setup(t)
	tel := f.engineTooHot(t, 0)
	app := &recordingApplier{}
	w := f.watcher(app)
	for _, pk := range []string{"B-1", "B-2", "B-3"} {
		f.engine(t, pk)
	}
	tel.set("egt-B-1", `{"ts":"2026-03-01T10:00:00Z","value":800}`)
	tel.set("egt-B-2", `{"ts":"2026-03-01T10:00:00Z","value":950}`) // hot from the start
	f.check(t, w)                                                   // B-3 cannot be read
	tel.set("egt-B-3", `{"ts":"2026-03-01T10:00:00Z","value":950}`)
	f.check(t, w)
	if app.count() != 0 {
		t.Fatalf("runs for %s, which were hot from the start", app.aircraftOf())
	}

	tel.set("egt-B-1", `{"ts":"2026-03-01T10:05:00Z","value":930.5},{"ts":"2026-03-01T10:00:00Z","value":800}`)
	f.check(t, w)
	f.check(t, w)
	if app.aircraftOf() != "B-1" || app.calls[0].Parameters["reason"] != "EGT 930.5" {
		t.Fatalf("calls = %+v", app.calls)
	}

	// Neither a gap in the series nor a failure to read it ends the condition.
	tel.set("egt-B-1", ``)
	f.check(t, w)
	tel.mu.Lock()
	delete(tel.values, "egt-B-1")
	tel.mu.Unlock()
	f.check(t, w)
	tel.set("egt-B-1", `{"ts":"2026-03-01T10:10:00Z","value":940}`)
	f.check(t, f.watcher(app))
	if app.count() != 1 {
		t.Fatalf("%d runs while the engine stayed hot", app.count())
	}

	tel.set("egt-B-4", `{"ts":"2026-03-01T10:10:00Z","value":990}`)
	f.engine(t, "B-4") // a new aircraft, hot already
	f.apply(t, objstore.Edit{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-2"}})
	f.check(t, w)
	if app.aircraftOf() != "B-1 B-4" {
		t.Fatalf("runs for %s", app.aircraftOf())
	}
	var states string
	if err := f.pool.QueryRow(f.ctx, `SELECT string_agg(pk, ' ' ORDER BY pk) FROM automate.trigger_state`).Scan(&states); err != nil || strings.Contains(states, "B-2") {
		t.Fatalf("states of %s (%v); B-2 is gone", states, err)
	}
}

func TestIntegrationTimeSeriesCooldown(t *testing.T) {
	f := setup(t)
	tel := f.engineTooHot(t, 10)
	app := &recordingApplier{}
	w := f.watcher(app)
	f.engine(t, "B-1")
	value := func(v int) {
		t.Helper()
		tel.set("egt-B-1", fmt.Sprintf(`{"ts":"2026-03-01T10:00:00Z","value":%d}`, v))
		f.check(t, w)
	}
	value(800)
	value(950)
	value(800)
	value(950) // during the cooldown
	if app.count() != 1 {
		t.Fatalf("%d runs during the cooldown", app.count())
	}
	value(800) // over before the cooldown is
	f.exec(t, `UPDATE automate.trigger_state SET last_fired_at = last_fired_at - interval '11 minutes'`)
	value(800)
	if app.count() != 1 {
		t.Fatalf("%d runs; the second excursion ended during the cooldown", app.count())
	}
	value(950)
	value(800)
	value(950)
	f.exec(t, `UPDATE automate.trigger_state SET last_fired_at = last_fired_at - interval '11 minutes'`)
	value(950)
	value(950)
	if app.count() != 3 {
		t.Fatalf("%d runs, want 3: the last excursion outlasts the cooldown", app.count())
	}
}

func TestSeriesWindowAndAuthorization(t *testing.T) {
	now := time.Now().UTC()
	var query, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, auth = r.URL.RawQuery, r.Header.Get("X-Site")
		fmt.Fprintf(w, `{"points":[{"ts":%q,"value":5},{"timestamp":%q,"value":7},{"ts":%q,"value":99}]}`,
			now.Add(-time.Minute).Format(time.RFC3339), now.Add(-2*time.Minute).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))
	}))
	defer srv.Close()
	ont := &spec.CompiledOntology{
		Connectors: map[string]spec.Connector{"tel": {Kind: "timeseries_http", BaseURL: srv.URL, Headers: map[string]string{"X-Site": "sin"}}, "db": {Kind: "postgres"}},
		ObjectTypes: map[string]*spec.ObjectType{"Engine": {Properties: map[string]*spec.Property{
			"egt":  {TimeSeries: &spec.TimeSeriesConfig{Connector: "tel"}},
			"slow": {TimeSeries: &spec.TimeSeriesConfig{Connector: "db"}},
		}}},
	}
	obj := &objstore.Object{Props: map[string]any{"egt": map[string]any{"seriesId": "s"}, "slow": map[string]any{"seriesId": "s"}}}
	for agg, want := range map[string]float64{"last": 5, "max": 7, "min": 5, "avg": 6} {
		got, ok, err := SeriesReader{}.metric(t.Context(), ont, obj,
			&spec.AutomationTimeSeriesTrigger{ObjectType: "Engine", Property: "egt", Agg: agg, WindowMinutes: 10})
		if err != nil || !ok || got != want {
			t.Errorf("%s = %v, %v, %v; want %v", agg, got, ok, err, want)
		}
	}
	if !strings.Contains(query, "from=") || auth != "sin" {
		t.Errorf("query %q, header %q", query, auth)
	}
	if _, _, err := (SeriesReader{}).metric(t.Context(), ont, obj, &spec.AutomationTimeSeriesTrigger{ObjectType: "Engine", Property: "slow"}); err == nil {
		t.Error("a source that triggers cannot read must be reported")
	}
}
