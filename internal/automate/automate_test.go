package automate

import (
	"context"
	"testing"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/spec"
)

func TestMatchesEvent(t *testing.T) {
	at := &spec.AutomationType{Trigger: spec.AutomationTrigger{Event: &spec.AutomationEvent{ObjectType: "Aircraft", On: "MODIFY"}}}
	cases := []struct {
		typ, on string
		want    bool
	}{
		{"Aircraft", "MODIFY", true},
		{"Aircraft", "modify", true}, // on is matched case-insensitively
		{"Aircraft", "CREATE", false},
		{"WorkOrder", "MODIFY", false},
	}
	for _, tc := range cases {
		got := matchesEvent(at, Event{ObjectType: tc.typ, Op: tc.on})
		if got != tc.want {
			t.Errorf("matchesEvent(%s,%s) = %v, want %v", tc.typ, tc.on, got, tc.want)
		}
	}
	if matchesEvent(&spec.AutomationType{Trigger: spec.AutomationTrigger{Schedule: &spec.AutomationSchedule{}}}, Event{ObjectType: "Aircraft", Op: "MODIFY"}) {
		t.Error("a schedule trigger must never match an event")
	}
}

func TestConditionCache(t *testing.T) {
	cc, err := newConditionCache()
	if err != nil {
		t.Fatal(err)
	}
	ok, err := cc.eval("a", `object.status == "GROUNDED"`, map[string]any{"status": "GROUNDED"})
	if err != nil || !ok {
		t.Fatalf("eval = %v, %v", ok, err)
	}
	ok, err = cc.eval("a", `object.status == "GROUNDED"`, map[string]any{"status": "ACTIVE"})
	if err != nil || ok {
		t.Fatalf("eval = %v, %v", ok, err)
	}
	if ok, err := cc.eval("b", "", map[string]any{}); err != nil || !ok {
		t.Errorf("an empty condition must always pass: %v, %v", ok, err)
	}
	if _, err := cc.eval("c", "object.status ==", map[string]any{}); err == nil {
		t.Error("a syntax error must be reported")
	}
	if _, err := cc.eval("d", `object.status + 1`, map[string]any{"status": "x"}); err == nil {
		t.Error("a non-bool result must be reported")
	}
}

func TestRenderParams(t *testing.T) {
	vars := map[string]any{"object": map[string]any{"status": "GROUNDED", "priority": int64(3)}, "objectType": "Aircraft", "pk": "B-1234", "on": "MODIFY"}
	out, err := renderParams(map[string]string{
		"aircraft": "{{pk}}",
		"note":     "status is now {{object.status}} for {{objectType}} {{pk}}",
		"priority": "{{object.priority}}",
	}, vars)
	if err != nil {
		t.Fatal(err)
	}
	if out["aircraft"] != "B-1234" {
		t.Errorf("aircraft = %v", out["aircraft"])
	}
	if out["note"] != "status is now GROUNDED for Aircraft B-1234" {
		t.Errorf("note = %v", out["note"])
	}
	if out["priority"] != int64(3) {
		t.Errorf("priority = %v (%T), want int64(3) (a sole {{path}} template keeps its type)", out["priority"], out["priority"])
	}
	if _, err := renderParams(map[string]string{"x": "{{object.nope}}"}, vars); err == nil {
		t.Error("an unresolvable path must error")
	}
}

func TestScheduleVars(t *testing.T) {
	v := scheduleVars(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if v["now"] != "2026-01-02T03:04:05Z" {
		t.Errorf("now = %v", v["now"])
	}
}

type fakeApplier struct {
	lastReq action.ApplyRequest
	res     *action.ApplyResult
	err     error
}

func (f *fakeApplier) Apply(_ context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	f.lastReq = req
	return f.res, f.err
}

func TestRunUsesServiceActor(t *testing.T) {
	fa := &fakeApplier{res: &action.ApplyResult{ActionRID: "r1", Status: action.StatusCommitted}}
	at := &spec.AutomationType{APIName: "notifyGrounded", Action: spec.AutomationAction{Type: "groundAircraft"}}
	res, err := Run(context.Background(), fa, at, map[string]any{"reason": "bird strike"})
	if err != nil || res.ActionRID != "r1" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if fa.lastReq.ActionType != "groundAircraft" || fa.lastReq.Actor.Kind != action.ActorService ||
		fa.lastReq.Actor.ID != "automate:notifyGrounded" || fa.lastReq.Mode != action.ModeApply {
		t.Errorf("request = %+v", fa.lastReq)
	}
}

func TestOutcomeOf(t *testing.T) {
	at := &spec.AutomationType{APIName: "a"}
	cases := []struct {
		name   string
		res    *action.ApplyResult
		err    error
		status string
		rid    string
	}{
		{"committed", &action.ApplyResult{ActionRID: "r1", Status: action.StatusCommitted}, nil, "COMMITTED", "r1"},
		{"write-back in flight", &action.ApplyResult{ActionRID: "r2", Status: action.StatusWritebackPending}, nil, "PENDING", "r2"},
		{"error", nil, context.Canceled, "FAILED", ""},
		{"no result", nil, nil, "FAILED", ""},
		{"unexpected status", &action.ApplyResult{ActionRID: "r3", Status: "VALID"}, nil, "FAILED", "r3"},
	}
	for _, tc := range cases {
		out := outcomeOf(at, "schedule:x", tc.res, tc.err)
		if out.Status != tc.status || out.ActionRID != tc.rid || out.Automation != "a" || out.Trigger != "schedule:x" {
			t.Errorf("%s: outcome = %+v", tc.name, out)
		}
		if tc.status == "FAILED" && out.Error == "" {
			t.Errorf("%s: a failed outcome needs an error message", tc.name)
		}
	}
}
