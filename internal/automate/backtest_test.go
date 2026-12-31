package automate

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

type stubBacktestViewer struct {
	visible map[string]ObjectView
	// earlier are the properties that the person may not read in the state before a change.
	earlier []string
}

func (v stubBacktestViewer) ViewObjects(_ context.Context, _ string, pks []string) (map[string]ObjectView, error) {
	out := map[string]ObjectView{}
	for _, pk := range pks {
		if ov, ok := v.visible[pk]; ok {
			out[pk] = ov
		}
	}
	return out, nil
}

func (v stubBacktestViewer) RedactedInState(string, map[string]any) ([]string, error) {
	return v.earlier, nil
}

func TestBacktestLeavesOutWhatTheCallerMayNotRead(t *testing.T) {
	ont := &spec.CompiledOntology{APIName: "hr", ObjectTypes: map[string]*spec.ObjectType{
		"Employee": {APIName: "Employee", PrimaryKey: "id", Properties: map[string]*spec.Property{
			"id": {APIName: "id"}, "grade": {APIName: "grade"}, "salary": {APIName: "salary"}, "bonus": {APIName: "bonus"},
			"reports": {APIName: "reports", Derived: &spec.DerivedSpec{}},
			"taxId":   {APIName: "taxId", Cipher: &spec.PropertyCipherConfig{}},
		}},
	}}
	at := &spec.AutomationType{
		APIName: "raise", Enabled: true,
		Trigger: spec.AutomationTrigger{Event: &spec.AutomationEvent{ObjectType: "Employee", On: "MODIFY", Condition: `changed("salary")`}},
		Action: spec.AutomationAction{Type: "notify", Parameters: map[string]string{
			"pk": "{{pk}}", "grade": "{{previous.grade}} to {{object.grade}}",
			"salary": "{{ object.salary }}", "oldSalary": "{{ previous.salary }}", "text": "{{pk}} had {{previous.salary}}",
			"nested": "{{previous.salary.amount}}", "all": "{{object}}", "allBefore": "{{previous}}",
			"oldBonus": "{{previous.bonus}}", "bonus": "{{object.bonus}}",
			"reports": "{{object.reports}}", "oldReports": "{{previous.reports}}",
			"taxId": "{{object.taxId}}", "oldTaxId": "{{previous.taxId}}",
		}},
	}
	at0 := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	event := HistoricalEvent{
		OutboxID: 1, OccurredAt: at0, ObjectType: "Employee", PK: "E-1", Op: "MODIFY",
		Before:        map[string]any{"id": "E-1", "grade": "B", "salary": 7101, "bonus": 7102, "reports": 7103, "taxId": "7104"},
		After:         map[string]any{"id": "E-1", "grade": "A", "salary": 7201, "bonus": 7202, "reports": 7203, "taxId": "7204"},
		ChangedFields: []string{"bonus", "grade", "salary"},
	}
	run := func(t *testing.T, v HistoryViewer) BacktestSampleHit {
		t.Helper()
		res, err := SimulateBacktestEvents(t.Context(), ont, at, []HistoricalEvent{event}, BacktestRequest{}, at0.Add(-time.Hour), at0.Add(time.Hour), false, v)
		if err != nil || len(res.SampleHits) != 1 {
			t.Fatalf("backtest = %+v, %v", res, err)
		}
		return res.SampleHits[0]
	}
	check := func(t *testing.T, hit BacktestSampleHit, redacted []string) {
		t.Helper()
		if !slices.Equal(hit.RedactedParams, redacted) {
			t.Errorf("redacted parameters = %v, want %v", hit.RedactedParams, redacted)
		}
		for _, name := range redacted {
			if v, has := hit.RenderedParams[name]; !has || v != nil {
				t.Errorf("%s = %v, want null", name, v)
			}
		}
		if hit.RenderedParams["pk"] != "E-1" {
			t.Errorf("pk = %v", hit.RenderedParams["pk"])
		}
	}

	// salary is redacted, and bonus is not in the view at all. reports counts what the person may see, and taxId is masked.
	view := map[string]ObjectView{"E-1": {
		Properties: map[string]any{"id": "E-1", "grade": "A", "salary": nil, "reports": 4, "taxId": "***"}, Redacted: []string{"salary"},
	}}

	t.Run("redacted properties", func(t *testing.T) {
		hit := run(t, stubBacktestViewer{visible: view})
		check(t, hit, []string{"all", "allBefore", "bonus", "nested", "oldBonus", "oldReports", "oldSalary", "oldTaxId", "salary", "text"})
		if hit.RenderedParams["grade"] != "B to A" || hit.RenderedParams["reports"] != 4 || hit.RenderedParams["taxId"] != "***" {
			t.Errorf("readable parameters = %v", hit.RenderedParams)
		}
		if !slices.Equal(hit.ChangedFields, []string{"grade"}) {
			t.Errorf("changed fields = %v, want only those that the caller may read", hit.ChangedFields)
		}
		if raw, _ := json.Marshal(hit); strings.Contains(string(raw), "71") || strings.Contains(string(raw), "72") {
			t.Errorf("the sample has a value that the caller may not read: %s", raw)
		}
	})

	t.Run("earlier state hidden", func(t *testing.T) {
		hit := run(t, stubBacktestViewer{visible: view, earlier: []string{"id", "grade", "salary", "bonus", "reports", "taxId"}})
		check(t, hit, []string{"all", "allBefore", "bonus", "grade", "nested", "oldBonus", "oldReports", "oldSalary", "oldTaxId", "salary", "text"})
	})

	t.Run("nothing redacted", func(t *testing.T) {
		delete(at.Action.Parameters, "nested")
		hit := run(t, stubBacktestViewer{visible: map[string]ObjectView{"E-1": {Properties: map[string]any{
			"id": "E-1", "grade": "A", "salary": 7201, "bonus": 7202, "reports": 4, "taxId": "***"}}}})
		check(t, hit, []string{"allBefore", "oldReports", "oldTaxId"})
		if hit.RenderedParams["oldSalary"] != 7101 || !slices.Equal(hit.ChangedFields, event.ChangedFields) {
			t.Errorf("sample = %+v", hit)
		}
	})
}

func TestSimulateBacktestEventsStormControlsAndCallerTrimming(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "ops",
		ObjectTypes: map[string]*spec.ObjectType{
			"Ticket": {APIName: "Ticket", PrimaryKey: "id"},
		},
	}
	at := &spec.AutomationType{
		APIName:             "escalateCritical",
		Enabled:             true,
		MuteWindowSeconds:   600,
		MuteScope:           "OBJECT",
		DigestWindowSeconds: 0,
		Trigger: spec.AutomationTrigger{
			Event: &spec.AutomationEvent{
				ObjectType: "Ticket",
				On:         "MODIFY",
				Condition:  `object.severity == "CRITICAL" && changed("severity")`,
			},
		},
		Action: spec.AutomationAction{
			Type: "notifyOps",
			Parameters: map[string]string{
				"ticketId": "{{pk}}",
				"secret":   "{{object.secretNote}}",
			},
		},
	}

	base := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	events := []HistoricalEvent{
		// 1. Triggers on T-1
		{
			OutboxID: 1, OccurredAt: base, ObjectType: "Ticket", PK: "T-1", Op: "MODIFY",
			Before: map[string]any{"severity": "LOW"}, After: map[string]any{"severity": "CRITICAL", "secretNote": "TOP"},
			ChangedFields: []string{"severity"}, CausalDepth: 0,
		},
		// 2. Same object T-1 within 600s mute window -> suppressed by muteWindow
		{
			OutboxID: 2, OccurredAt: base.Add(2 * time.Minute), ObjectType: "Ticket", PK: "T-1", Op: "MODIFY",
			Before: map[string]any{"severity": "HIGH"}, After: map[string]any{"severity": "CRITICAL", "secretNote": "TOP"},
			ChangedFields: []string{"severity"}, CausalDepth: 0,
		},
		// 3. Causal depth >= 5 -> suppressed by causalDepth
		{
			OutboxID: 3, OccurredAt: base.Add(20 * time.Minute), ObjectType: "Ticket", PK: "T-2", Op: "MODIFY",
			Before: map[string]any{"severity": "LOW"}, After: map[string]any{"severity": "CRITICAL"},
			ChangedFields: []string{"severity"}, CausalDepth: 5,
		},
		// 4. Unauthorized object T-SECRET -> counted in matched & wouldTrigger, hidden from sampleHits!
		{
			OutboxID: 4, OccurredAt: base.Add(70 * time.Minute), ObjectType: "Ticket", PK: "T-SECRET", Op: "MODIFY",
			Before: map[string]any{"severity": "LOW"}, After: map[string]any{"severity": "CRITICAL", "secretNote": "CLASSIFIED"},
			ChangedFields: []string{"severity"}, CausalDepth: 0,
		},
		// 5. severity did NOT change -> does not match changed("severity")
		{
			OutboxID: 5, OccurredAt: base.Add(80 * time.Minute), ObjectType: "Ticket", PK: "T-3", Op: "MODIFY",
			Before: map[string]any{"severity": "CRITICAL"}, After: map[string]any{"severity": "CRITICAL"},
			ChangedFields: []string{"title"}, CausalDepth: 0,
		},
	}

	viewer := stubBacktestViewer{
		visible: map[string]ObjectView{
			"T-1": {Properties: map[string]any{"severity": "CRITICAL"}, Redacted: []string{"secretNote"}},
			"T-2": {Properties: map[string]any{"severity": "CRITICAL"}},
		},
	}

	res, err := SimulateBacktestEvents(context.Background(), ont, at, events, BacktestRequest{WindowDays: 7}, base.Add(-time.Hour), base.Add(2*time.Hour), false, viewer)
	if err != nil {
		t.Fatalf("SimulateBacktestEvents: %v", err)
	}
	if res.ScannedEvents != 5 || res.MatchedCount != 4 || res.WouldTriggerCount != 2 || res.SuppressedByMuteCount != 1 || res.SuppressedByCausalDepthCount != 1 {
		t.Fatalf("unexpected backtest counts: %+v", res)
	}
	if res.HiddenHitsCount != 1 {
		t.Fatalf("expected 1 hidden hit for unauthorized T-SECRET, got %d", res.HiddenHitsCount)
	}
	if len(res.HourlyHistogram) != 2 {
		t.Fatalf("expected 2 UTC hour buckets, got %d: %+v", len(res.HourlyHistogram), res.HourlyHistogram)
	}
	for _, hit := range res.SampleHits {
		if hit.PK == "T-SECRET" {
			t.Fatalf("unauthorized object T-SECRET leaked into sampleHits")
		}
		if hit.PK == "T-1" && hit.RenderedParams["secret"] != nil {
			t.Fatalf("redacted property secretNote leaked into renderedParams: %#v", hit.RenderedParams)
		}
	}
}
