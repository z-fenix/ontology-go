package automate

import (
	"context"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

type stubBacktestViewer struct {
	visible map[string]ObjectView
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
