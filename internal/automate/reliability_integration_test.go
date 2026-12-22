//go:build integration

package automate

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func TestIntegrationRetryWorkerExponentialBackoffAndPermanentDLQ(t *testing.T) {
	f := setup(t)
	origJitter := retryJitter
	retryJitter = func(time.Duration) time.Duration { return 0 }
	defer func() { retryJitter = origJitter }()

	at := *f.ont.Automations["groundedFollowUp"]
	at.RetryPolicy = &spec.AutomationRetryPolicy{
		MaxAttempts:           3,
		InitialBackoffSeconds: 5,
		MaxBackoffSeconds:     60,
		BackoffMultiplier:     2.0,
	}
	f.ont.Automations["groundedFollowUp"] = &at

	// Scenario 1: Transient 503 fails twice, then succeeds on attempt 3 via RetryWorker.
	f.aircraft(t, "B-RETRY-OK", "GROUNDED")
	var attempts atomic.Int32
	var activeApplier applierFunc = func(req action.ApplyRequest) (*action.ApplyResult, error) {
		n := attempts.Add(1)
		if n < 3 {
			return nil, apperr.New(http.StatusServiceUnavailable, "RUNTIME_UNAVAILABLE", "transient outage #%d", n)
		}
		return committed(req)
	}
	dispatch := applierFunc(func(req action.ApplyRequest) (*action.ApplyResult, error) {
		return activeApplier(req)
	})
	p := f.poller(dispatch)
	f.poll(t, p) // seed cursor
	f.emit(t, "Aircraft", "B-RETRY-OK", "MODIFY")
	f.poll(t, p)

	retrying, err := ListDeadLetters(f.ctx, f.pool, f.ont.APIName, "RETRYING", 10)
	if err != nil || len(retrying) != 1 {
		t.Fatalf("expected 1 RETRYING dead-letter, got %+v (err=%v)", retrying, err)
	}
	if retrying[0].Attempts != 1 || retrying[0].MaxAttempts != 3 || !retrying[0].Retryable || retrying[0].LastErrorCode != "RUNTIME_UNAVAILABLE" || retrying[0].NextRetryAt == nil {
		t.Fatalf("unexpected initial RETRYING row: %+v", retrying[0])
	}

	now := time.Now().UTC()
	rw := &RetryWorker{
		Store:      f.as,
		Ontologies: staticOntology{f.ont},
		Applier:    dispatch,
		Now:        func() time.Time { return now },
	}
	// Too early: nothing should run.
	if n, err := rw.ProcessDueOnce(f.ctx); err != nil || n != 0 {
		t.Fatalf("expected 0 due before backoff, got %d (err=%v)", n, err)
	}

	// Advance past 5s backoff -> attempt 2 fails -> rescheduled +10s.
	now = retrying[0].NextRetryAt.Add(time.Second)
	if n, err := rw.ProcessDueOnce(f.ctx); err != nil || n != 1 {
		t.Fatalf("attempt 2 ProcessDueOnce = %d, %v", n, err)
	}
	after2, err := GetDeadLetter(f.ctx, f.pool, f.ont.APIName, retrying[0].ID)
	if err != nil || after2.Status != "RETRYING" || after2.Attempts != 2 || after2.NextRetryAt == nil {
		t.Fatalf("after attempt 2 = %+v, %v", after2, err)
	}
	if delta := after2.NextRetryAt.Sub(now); delta < 9*time.Second || delta > 11*time.Second {
		t.Fatalf("expected ~10s second backoff, got %v", delta)
	}

	// Advance past attempt 2 backoff -> attempt 3 succeeds -> REPLAYED!
	now = after2.NextRetryAt.Add(time.Second)
	if n, err := rw.ProcessDueOnce(f.ctx); err != nil || n != 1 {
		t.Fatalf("attempt 3 ProcessDueOnce = %d, %v", n, err)
	}
	after3, err := GetDeadLetter(f.ctx, f.pool, f.ont.APIName, retrying[0].ID)
	if err != nil || after3.Status != "REPLAYED" || after3.Attempts != 3 || after3.NextRetryAt != nil || after3.ReplayedAt == nil {
		t.Fatalf("after attempt 3 = %+v, %v", after3, err)
	}

	// Scenario 2: Permanent 422 VALIDATION_FAILED goes straight to PENDING with 0 retries.
	f.aircraft(t, "B-PERM-ERR", "GROUNDED")
	activeApplier = func(action.ApplyRequest) (*action.ApplyResult, error) {
		return nil, apperr.New(http.StatusUnprocessableEntity, "VALIDATION_FAILED", "invalid aircraft status")
	}
	f.emit(t, "Aircraft", "B-PERM-ERR", "MODIFY")
	f.poll(t, p)

	pending, err := ListDeadLetters(f.ctx, f.pool, f.ont.APIName, "PENDING", 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 PENDING permanent dead-letter, got %+v (err=%v)", pending, err)
	}
	if pending[0].PK != "B-PERM-ERR" || pending[0].Retryable || pending[0].LastErrorCode != "VALIDATION_FAILED" || pending[0].NextRetryAt != nil {
		t.Fatalf("unexpected permanent dead-letter entry: %+v", pending[0])
	}

	// Scenario 3: Transient 503 exhausting all 3 attempts escalates to PENDING dead-letter.
	f.aircraft(t, "B-EXHAUST", "GROUNDED")
	activeApplier = func(action.ApplyRequest) (*action.ApplyResult, error) {
		return nil, apperr.New(http.StatusServiceUnavailable, "WEBHOOK_FAILED", "still down")
	}
	f.emit(t, "Aircraft", "B-EXHAUST", "MODIFY")
	f.poll(t, p)
	retrying3, err := ListDeadLetters(f.ctx, f.pool, f.ont.APIName, "RETRYING", 10)
	if err != nil || len(retrying3) != 1 {
		t.Fatalf("expected 1 RETRYING for B-EXHAUST, got %+v (err=%v)", retrying3, err)
	}
	rwExhaust := &RetryWorker{Store: f.as, Ontologies: staticOntology{f.ont}, Applier: dispatch, Now: func() time.Time { return now }}
	for step := 2; step <= 3; step++ {
		cur, err := GetDeadLetter(f.ctx, f.pool, f.ont.APIName, retrying3[0].ID)
		if err != nil || cur.NextRetryAt == nil {
			t.Fatalf("step %d cur = %+v, %v", step, cur, err)
		}
		now = cur.NextRetryAt.Add(time.Second)
		if n, err := rwExhaust.ProcessDueOnce(f.ctx); err != nil || n != 1 {
			t.Fatalf("step %d ProcessDueOnce = %d, %v", step, n, err)
		}
	}
	finalExhaust, err := GetDeadLetter(f.ctx, f.pool, f.ont.APIName, retrying3[0].ID)
	if err != nil || finalExhaust.Status != "PENDING" || finalExhaust.Attempts != 3 || finalExhaust.NextRetryAt != nil {
		t.Fatalf("exhausted entry must escalate to PENDING: %+v, %v", finalExhaust, err)
	}
}

func TestIntegrationThresholdSQLAggregatePushdown(t *testing.T) {
	f := setup(t)
	for i := 1; i <= 3; i++ {
		f.apply(t, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: fmt.Sprintf("B-G%d", i)},
			Changes: map[string]any{
				"model":       "A320",
				"status":      "GROUNDED",
				"flightHours": float64(500 + i*100),
				"baseAirport": "SIN",
			},
		})
	}
	for i := 1; i <= 2; i++ {
		f.apply(t, objstore.Edit{
			Op:  objstore.OpCreate,
			Ref: objstore.ObjectRef{Type: "Aircraft", PK: fmt.Sprintf("B-A%d", i)},
			Changes: map[string]any{
				"model":       "B737",
				"status":      "ACTIVE",
				"flightHours": float64(1200),
				"baseAirport": "HKG",
			},
		})
	}

	thVal := 3
	thAuto := &spec.AutomationType{
		APIName: "groundedThresholdSQL",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			ObjectSet: &spec.AutomationObjectSetTrigger{
				ObjectType:          "Aircraft",
				Mode:                "THRESHOLD",
				Condition:           "object.status == 'GROUNDED' && object.flightHours >= 500",
				ThresholdOp:         "gte",
				ThresholdValue:      &thVal,
				PollIntervalSeconds: 1,
			},
		},
		Action: spec.AutomationAction{
			Type: "createWorkOrder",
			Parameters: map[string]string{
				"workOrderId": "WO-SQL-{{objectType}}",
				"summary":     "Threshold breached",
				"aircraft":    "B-G1",
			},
		},
	}

	// Pass candidates=nil to prove DryRunWithStore evaluates strictly via SQL COUNT(*) pushdown!
	// setup() seeds 1 ACTIVE aircraft (B-1234), plus our 5 created above = 6 total evaluated.
	dr, err := DryRunWithStore(f.ctx, f.ont, thAuto, f.store, nil, SeriesReader{})
	if err != nil {
		t.Fatalf("DryRunWithStore failed: %v", err)
	}
	if dr.EvaluationMode != EvalModeSQLAggregate || dr.MatchedCount != 3 || dr.EvaluatedCount != 6 || !dr.WouldTrigger || len(dr.Matches) != 3 {
		t.Fatalf("unexpected SQL pushdown dry-run result: %+v", dr)
	}

	// Now verify live Watcher.evaluateSet with threshold=4: baseline=3 (inactive), add 4th -> fires!
	thVal4 := 4
	thAuto.Trigger.ObjectSet.ThresholdValue = &thVal4
	f.ont.Automations[thAuto.APIName] = thAuto
	app := &recordingApplier{}
	w := &Watcher{Store: f.as, Objects: f.store, Ontologies: staticOntology{f.ont}, Applier: app, Interval: time.Millisecond}
	if err := w.checkOnce(f.ctx); err != nil {
		t.Fatalf("baseline checkOnce: %v", err)
	}
	if app.count() != 0 {
		t.Fatalf("baseline should not trigger, got %d", app.count())
	}

	// Cross threshold to 4 grounded aircraft.
	f.apply(t, objstore.Edit{
		Op:  objstore.OpCreate,
		Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-G4"},
		Changes: map[string]any{
			"model":       "A350",
			"status":      "GROUNDED",
			"flightHours": float64(900),
			"baseAirport": "PEK",
		},
	})
	f.exec(t, `UPDATE automate.trigger_watch SET checked_at = now() - interval '1 hour' WHERE automation = $1`, thAuto.APIName)
	if err := w.checkOnce(f.ctx); err != nil {
		t.Fatalf("triggering checkOnce: %v", err)
	}
	if app.count() != 1 {
		t.Fatalf("expected 1 trigger firing via SQL aggregate pushdown, got %d", app.count())
	}
}

func TestIntegrationPostgresTimeSeriesTrigger(t *testing.T) {
	f := setup(t)
	dsn := os.Getenv("ONTO_TEST_DSN")
	t.Setenv("ONTO_SOURCE_PG_TS_DSN", dsn)

	f.exec(t, `DROP TABLE IF EXISTS public.engine_egt_metrics`)
	f.exec(t, `CREATE TABLE public.engine_egt_metrics (series_id text NOT NULL, ts timestamptz NOT NULL, value double precision NOT NULL)`)
	now := time.Now().UTC()
	// Out-of-window spike (2 hours ago) must NOT affect 15-minute window!
	f.exec(t, `INSERT INTO public.engine_egt_metrics VALUES ('egt-b1', $1, 999.0)`, now.Add(-2*time.Hour))
	// In-window readings: 700, 740, 760 -> avg=733.33, min=700, max=760, last=760
	f.exec(t, `INSERT INTO public.engine_egt_metrics VALUES ('egt-b1', $1, 700.0), ('egt-b1', $2, 740.0), ('egt-b1', $3, 760.0)`,
		now.Add(-10*time.Minute), now.Add(-5*time.Minute), now.Add(-1*time.Minute))

	f.ont.Connectors["pg_ts"] = spec.Connector{Kind: "postgres"}
	f.ont.ObjectTypes["Aircraft"].Properties["engineEgtSeries"].TimeSeries = &spec.TimeSeriesConfig{
		Connector: "pg_ts",
		Table:     "public.engine_egt_metrics",
	}
	f.apply(t, objstore.Edit{
		Op:  objstore.OpCreate,
		Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-TS1"},
		Changes: map[string]any{
			"model":           "A320",
			"status":          "ACTIVE",
			"baseAirport":     "SIN",
			"engineEgtSeries": map[string]any{"seriesId": "egt-b1"},
		},
	})
	obj, err := f.store.Get(f.ctx, f.ont, objstore.ObjectRef{Type: "Aircraft", PK: "B-TS1"})
	if err != nil {
		t.Fatal(err)
	}

	sqlCache := NewSQLSeriesCache()
	defer sqlCache.Close()
	reader := SeriesReader{SQLCache: sqlCache}

	for agg, want := range map[string]float64{"avg": (700.0 + 740.0 + 760.0) / 3.0, "max": 760.0, "min": 700.0, "last": 760.0} {
		tr := &spec.AutomationTimeSeriesTrigger{
			ObjectType:    "Aircraft",
			Property:      "engineEgtSeries",
			Agg:           agg,
			WindowMinutes: 15,
			Op:            "gt",
			Threshold:     800,
		}
		got, ok, err := reader.metric(context.Background(), f.ont, obj, tr)
		if err != nil || !ok {
			t.Fatalf("PG timeseries agg=%s failed: got=%v ok=%v err=%v", agg, got, ok, err)
		}
		if diff := got - want; diff < -0.01 || diff > 0.01 {
			t.Fatalf("PG timeseries agg=%s = %.4f, want %.4f", agg, got, want)
		}
	}

	// Wire into live Watcher: baseline at avg=733 (< 800), then insert hot readings -> avg=826 > 800 -> fires!
	tsAuto := &spec.AutomationType{
		APIName: "pgEgtHighAlert",
		Enabled: true,
		Trigger: spec.AutomationTrigger{
			TimeSeries: &spec.AutomationTimeSeriesTrigger{
				ObjectType:    "Aircraft",
				Property:      "engineEgtSeries",
				Agg:           "avg",
				WindowMinutes: 15,
				Op:            "gt",
				Threshold:     800,
			},
		},
		Action: spec.AutomationAction{
			Type: "createWorkOrder",
			Parameters: map[string]string{
				"workOrderId": "WO-EGT-{{pk}}",
				"summary":     "PG EGT high {{metricValue}}",
				"aircraft":    "{{pk}}",
			},
		},
	}
	f.ont.Automations[tsAuto.APIName] = tsAuto
	app := &recordingApplier{}
	w := &Watcher{
		Store:      f.as,
		Objects:    f.store,
		Ontologies: staticOntology{f.ont},
		Applier:    app,
		Series:     reader,
		Interval:   time.Millisecond,
	}
	if err := w.checkOnce(f.ctx); err != nil {
		t.Fatalf("baseline PG timeseries checkOnce: %v", err)
	}
	if app.count() != 0 {
		t.Fatalf("expected 0 runs on baseline, got %d", app.count())
	}

	f.exec(t, `INSERT INTO public.engine_egt_metrics VALUES ('egt-b1', $1, 980.0), ('egt-b1', $2, 950.0)`,
		time.Now().UTC().Add(-20*time.Second), time.Now().UTC().Add(-10*time.Second))
	f.exec(t, `UPDATE automate.trigger_watch SET checked_at = now() - interval '1 hour' WHERE automation = $1`, tsAuto.APIName)
	if err := w.checkOnce(f.ctx); err != nil {
		t.Fatalf("breach PG timeseries checkOnce: %v", err)
	}
	if app.count() != 1 {
		t.Fatalf("expected 1 run on PG timeseries breach, got %d", app.count())
	}
}
