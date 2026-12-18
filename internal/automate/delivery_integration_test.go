//go:build integration

package automate

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// applierFunc is an Applier whose answer depends on the request.
type applierFunc func(action.ApplyRequest) (*action.ApplyResult, error)

func (f applierFunc) Apply(_ context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	return f(req)
}

func committed(action.ApplyRequest) (*action.ApplyResult, error) {
	return &action.ApplyResult{ActionRID: "ri.action.x", Status: action.StatusCommitted}, nil
}

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(f.ctx, sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func (f *fixture) aircraft(t *testing.T, pk, status string) {
	t.Helper()
	f.apply(t, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk},
		Changes: map[string]any{"model": "A320", "status": status, "baseAirport": "SIN"}})
}

func (f *fixture) poller(app Applier) *Poller {
	return &Poller{Store: f.as, Objects: f.store, Ontologies: staticOntology{f.ont}, Applier: app}
}

func (f *fixture) poll(t *testing.T, p *Poller) {
	t.Helper()
	if _, err := p.pollOnce(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationLateCommitsAreNotSkipped(t *testing.T) {
	f := setup(t)
	f.aircraft(t, "B-1", "GROUNDED")
	app := &recordingApplier{}
	p := f.poller(app)
	f.poll(t, p)

	insert := `INSERT INTO edits.outbox (aggregate, aggregate_id, event_type, payload) VALUES ('Aircraft', 'B-1', 'ObjectEdited', '{"op":"MODIFY"}')`
	slow, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Rollback(f.ctx) //nolint:errcheck
	if _, err := slow.Exec(f.ctx, insert); err != nil {
		t.Fatal(err)
	}
	f.exec(t, insert) // a later change of the same object commits first
	if _, err := p.pollOnce(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	if err := slow.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.poll(t, p)
	if app.count() != 2 {
		t.Fatalf("%d runs for 2 changes", app.count())
	}
}

func TestIntegrationUnavailablePlatformKeepsTheEvent(t *testing.T) {
	f := setup(t)
	f.aircraft(t, "B-1", "GROUNDED")
	f.aircraft(t, "B-2", "GROUNDED")
	second := *f.ont.Automations["groundedFollowUp"]
	second.APIName = "secondFollowUp"
	f.ont.Automations["secondFollowUp"] = &second

	calls := map[string]int{}
	down := true
	p := f.poller(applierFunc(func(req action.ApplyRequest) (*action.ApplyResult, error) {
		key := fmt.Sprintf("%s(%v)", strings.TrimPrefix(req.Actor.ID, "automate:"), req.Parameters["aircraft"])
		if down && key == "secondFollowUp(B-1)" {
			return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed")
		}
		calls[key]++
		return committed(req)
	}))
	f.poll(t, p)
	f.emit(t, "Aircraft", "B-1", "MODIFY")
	f.emit(t, "Aircraft", "B-1", "MODIFY")
	f.emit(t, "Aircraft", "B-2", "MODIFY")
	if _, err := p.pollOnce(f.ctx, 1); err == nil { // the waiting change fills the batch
		t.Error("the poll must report that a change waits")
	}
	if got := fmt.Sprint(calls); got != "map[groundedFollowUp(B-1):1 groundedFollowUp(B-2):1 secondFollowUp(B-2):1]" {
		t.Fatalf("while the platform is down: %s", got)
	}
	down = false
	f.poll(t, p)
	f.poll(t, p)
	if got := fmt.Sprint(calls); got != "map[groundedFollowUp(B-1):2 groundedFollowUp(B-2):1 secondFollowUp(B-1):2 secondFollowUp(B-2):1]" {
		t.Fatalf("after the recovery: %s", got)
	}
}

func TestIntegrationUnreadableObjectKeepsTheEvent(t *testing.T) {
	f := setup(t)
	f.aircraft(t, "B-1", "GROUNDED")
	app := &recordingApplier{}
	p := f.poller(app)
	f.poll(t, p)
	f.emit(t, "Aircraft", "B-1", "MODIFY")
	table := f.ont.ObjectTypes["Aircraft"].TableName
	f.exec(t, `ALTER TABLE `+table+` RENAME TO aircraft_away`)
	_, err := p.pollOnce(f.ctx, 100)
	f.exec(t, `ALTER TABLE obj.aircraft_away RENAME TO `+strings.TrimPrefix(table, "obj."))
	if err == nil || len(f.runs(t)) != 0 {
		t.Errorf("poll without the object table: err = %v, runs = %+v", err, f.runs(t))
	}
	f.poll(t, p)
	if app.count() != 1 {
		t.Fatalf("%d runs after the table came back, want 1", app.count())
	}
}

func TestIntegrationFailedActionBecomesADeadLetter(t *testing.T) {
	f := setup(t)
	f.aircraft(t, "B-1", "GROUNDED")
	p := f.poller(applierFunc(func(action.ApplyRequest) (*action.ApplyResult, error) {
		return nil, apperr.BadRequest("CRITERIA_NOT_MET", "no")
	}))
	f.poll(t, p)
	f.emit(t, "Aircraft", "B-1", "MODIFY")
	f.poll(t, p)
	dead, err := ListDeadLetters(f.ctx, f.pool, f.ont.APIName, "PENDING", 10)
	if err != nil || len(dead) != 1 || dead[0].PK != "B-1" {
		t.Fatalf("dead letters = %+v, %v", dead, err)
	}
	if runs := f.runs(t); len(runs) != 1 || runs[0].Status != "FAILED" {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestIntegrationAgentTaskIsRecordedOnce(t *testing.T) {
	f := setup(t)
	f.aircraft(t, "B-1", "GROUNDED")
	var prompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Prompt string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		prompts = append(prompts, body.Prompt)
		_, _ = w.Write([]byte(`{"id":"run-1","status":"SUCCEEDED"}`))
	}))
	defer srv.Close()
	at := *f.ont.Automations["groundedFollowUp"]
	at.Action = spec.AutomationAction{}
	at.Effect = &spec.AutomationEffect{AgentTask: &spec.AutomationAgentTask{Prompt: "look at {{pk}}"}}
	f.ont.Automations["groundedFollowUp"] = &at
	p := f.poller(&recordingApplier{})
	p.AgentDispatcher = &AgentTaskDispatcher{BaseURL: srv.URL}
	f.poll(t, p)
	f.emit(t, "Aircraft", "B-1", "MODIFY")
	f.poll(t, p)
	f.poll(t, p)
	if runs := f.runs(t); len(prompts) != 1 || prompts[0] != "look at B-1" || len(runs) != 1 || runs[0].Status != "COMMITTED" {
		t.Fatalf("prompts = %v, runs = %+v", prompts, runs)
	}
}

func TestIntegrationUnwatchedChangesMoveTheCursor(t *testing.T) {
	f := setup(t)
	p := f.poller(&recordingApplier{})
	f.poll(t, p)
	last := f.emit(t, "Technician", "T-1", "MODIFY")
	f.poll(t, p)
	var behind int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM automate.partition_cursor WHERE last_outbox_id < $1`, last).Scan(&behind); err != nil || behind != 0 {
		t.Fatalf("%d partitions would scan the change again (%v)", behind, err)
	}
}

func TestIntegrationMissedScheduleChecksAreMadeUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var windows [][2]time.Time
	everyTick(ctx, 20*time.Millisecond, func(_ context.Context, from, to time.Time) error {
		windows = append(windows, [2]time.Time{from, to})
		if len(windows) == 3 {
			cancel()
		}
		if len(windows) == 1 {
			return fmt.Errorf("the ontology service is not available")
		}
		return nil
	})
	if len(windows) != 3 || !windows[1][0].Equal(windows[0][0]) || !windows[2][0].Equal(windows[1][1]) {
		t.Fatalf("windows = %v", windows)
	}
}

// An automation whose action needs approval opens a request, once per change, and says so in its runs. After the
// approval the action takes effect in the name of the automation.
func TestIntegrationActionsThatNeedApproval(t *testing.T) {
	f := setup(t)
	f.exec(t, `TRUNCATE edits.approval_decision, edits.approval_request CASCADE`)
	f.aircraft(t, "B-1", "ACTIVE")
	at := *f.ont.ActionTypes["groundAircraft"]
	at.Approval = &spec.ActionApproval{Stages: []spec.ApprovalStage{{Name: "sign_off", Mode: "ANY", RequiredApprovals: 1, ApproverGroups: []string{"safety"}}}}
	at.Function, at.Rules = nil, []spec.Rule{{Kind: spec.RuleModify, Object: "{{aircraft}}", Set: map[string]string{"status": "GROUNDED"}}}
	f.ont.ActionTypes["groundAircraft"] = &at
	f.ont.Automations["groundedFollowUp"].Trigger.Event.Condition = `object.status == "ACTIVE"`
	engine := &action.Engine{Ontologies: staticOntology{f.ont}, Objects: f.store, Authz: authz.AllowAll{}, Functions: action.NewFunctionRegistry(),
		Committer: action.NewPGCommitter(f.pool, f.store), Approvals: &action.PGApprovalStore{DB: f.pool}}
	crash := true
	p := f.poller(applierFunc(func(req action.ApplyRequest) (*action.ApplyResult, error) {
		res, err := engine.Apply(f.ctx, req)
		if crash && err == nil { // the request is there, but its outcome never reaches the automation
			return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "connection lost")
		}
		return res, err
	}))
	f.poll(t, p)
	f.emit(t, "Aircraft", "B-1", "MODIFY")
	if _, err := p.pollOnce(f.ctx, 10); err == nil {
		t.Error("the poll must report that a change waits")
	}
	crash = false
	f.poll(t, p)
	f.poll(t, p)

	if t.Failed() {
		t.Fatalf("runs = %+v", f.runs(t))
	}
	requests, err := engine.Approvals.List(f.ctx, f.ont.APIName, "", "", 10)
	if err != nil || len(requests) != 1 || requests[0].Actor.ID != "automate:groundedFollowUp" || requests[0].CausalDepth != 1 {
		t.Fatalf("requests = %+v, %v, want one of the automation", requests, err)
	}
	if runs := f.runs(t); len(runs) != 1 || runs[0].Status != "PENDING_APPROVAL" || runs[0].Error != "" {
		t.Errorf("runs = %+v, want one that waits for approval", runs)
	}
	history, err := ListRunHistory(f.ctx, f.pool, f.ont.APIName, "", 10)
	if err != nil || len(history) != 1 || history[0].Status != "PENDING_APPROVAL" || !strings.Contains(history[0].Summary, requests[0].ID) {
		t.Errorf("history = %+v, %v, want the approval request named", history, err)
	}
	if dead, err := ListDeadLetters(f.ctx, f.pool, f.ont.APIName, "", 10); err != nil || len(dead) != 0 {
		t.Errorf("dead letters = %+v, %v", dead, err)
	}

	lead := action.Actor{ID: "eve", OrgID: "default", Kind: action.ActorUser, Groups: []string{"safety"}}
	res, err := engine.DecideApproval(f.ctx, f.ont.APIName, requests[0].ID, lead, "APPROVE", "")
	if err != nil || res.Request.Status != action.ApprovalApplied {
		t.Fatalf("approve: %+v, %v", res, err)
	}
	o, err := f.store.Get(f.ctx, f.ont, objstore.ObjectRef{Type: "Aircraft", PK: "B-1"})
	if err != nil || o.Props["status"] != "GROUNDED" {
		t.Errorf("aircraft = %+v, %v", o, err)
	}
}
