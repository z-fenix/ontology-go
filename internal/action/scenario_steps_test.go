package action

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// stepSandbox is an open scenario of alice over the work orders WO-1 and WO-2.
type stepSandbox struct {
	*Engine
	t    *testing.T
	ctx  context.Context
	objs *fakeObjects
	id   string
}

func newStepSandbox(t *testing.T) stepSandbox {
	t.Helper()
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	for _, pk := range []string{"WO-1", "WO-2"} {
		ref := objstore.ObjectRef{Type: "WorkOrder", PK: pk}
		objs.objs[ref] = &objstore.Object{Ref: ref, Version: 3, Props: map[string]any{"id": pk, "title": pk, "status": "OPEN", "priority": "NORMAL", "notes": "as synced"}}
	}
	s := stepSandbox{t: t, objs: objs, ctx: tenant.WithOrg(context.Background(), "default"), Engine: &Engine{
		Ontologies: fakeOnt{o: compileKineticOntology(t)}, Objects: objs, Authz: fakeAuthz{}, Committer: &statefulCommitter{store: objs}, Scenarios: objstore.NewMemScenarioStore(),
	}}
	sc, err := s.CreateScenario(s.ctx, member("alice"), CreateScenarioRequest{Name: "replan"})
	if err != nil {
		t.Fatal(err)
	}
	s.id = sc.ScenarioID
	return s
}

func (s stepSandbox) stage(who Actor, action string, params map[string]any) string {
	s.t.Helper()
	res, err := s.Apply(s.ctx, ApplyRequest{ActionType: action, Parameters: params, ScenarioID: s.id, Actor: who, Mode: ModeApply})
	if err != nil {
		s.t.Fatal(err)
	}
	return res.ActionRID
}

func (s stepSandbox) note(who Actor, pk, text string) string {
	s.t.Helper()
	return s.stage(who, "updateWorkOrderNotes", map[string]any{"order": pk, "notes": text})
}

// refused checks that the step cannot be removed, for this reason, and that the scenario stays as it is.
func (s stepSandbox) refused(who Actor, rid, code string) {
	s.t.Helper()
	before, _ := s.Scenarios.GetScenario(s.ctx, "kinetic_ops", s.id)
	if _, err := s.RemoveScenarioStep(s.ctx, "kinetic_ops", s.id, rid, who); err == nil || apperr.As(err).Code != code {
		s.t.Errorf("%s removes %s: %v, want %s", who.ID, rid, err, code)
	}
	after, _ := s.Scenarios.GetScenario(s.ctx, "kinetic_ops", s.id)
	if len(after.Actions) != len(before.Actions) || len(after.Overlay.Objects["WorkOrder"]) != len(before.Overlay.Objects["WorkOrder"]) {
		s.t.Errorf("a refused removal changed the scenario")
	}
}

func TestRemovedStepsAreNotCommitted(t *testing.T) {
	for name, tc := range map[string]struct {
		remove       int
		first, other string // the notes of WO-1 and WO-2 after the commit
	}{
		"overwritten step":     {0, "second", "third"},
		"step with a previous": {1, "first", "third"},
		"only step of WO-2":    {2, "second", "as synced"},
	} {
		t.Run(name, func(t *testing.T) {
			s, alice := newStepSandbox(t), member("alice")
			rids := []string{s.note(alice, "WO-1", "first"), s.note(alice, "WO-1", "second"), s.note(alice, "WO-2", "third")}
			if _, err := s.ProposeScenario(s.ctx, "kinetic_ops", s.id, alice); err != nil {
				t.Fatal(err)
			}
			det, err := s.RemoveScenarioStep(s.ctx, "kinetic_ops", s.id, rids[tc.remove], alice)
			if err != nil {
				t.Fatal(err)
			}
			if det.Status != objstore.ScenarioOpen || len(det.Steps) != 2 || len(det.PendingEffects) != 2 {
				t.Errorf("the scenario is %s with %d steps and %d effects, want OPEN with 2 of each", det.Status, len(det.Steps), len(det.PendingEffects))
			}
			s.refused(alice, rids[tc.remove], "SCENARIO_STEP_NOT_FOUND")
			if _, err := s.CommitScenario(s.ctx, "kinetic_ops", s.id, alice); err != nil {
				t.Fatal(err)
			}
			for pk, want := range map[string]string{"WO-1": tc.first, "WO-2": tc.other} {
				if got := s.objs.objs[objstore.ObjectRef{Type: "WorkOrder", PK: pk}].Props["notes"]; got != want {
					t.Errorf("the notes of %s are %q, want %q", pk, got, want)
				}
			}
			if _, err := s.RemoveScenarioStep(s.ctx, "kinetic_ops", s.id, rids[0], alice); err == nil {
				t.Error("a step was removed from a committed scenario")
			}
		})
	}
}

func TestStepsThatOthersNeedStay(t *testing.T) {
	alice := member("alice")
	t.Run("state", func(t *testing.T) {
		s := newStepSandbox(t)
		assigned := s.stage(alice, "assignWorkOrder", map[string]any{"order": "WO-1", "notes": "team A"})
		started := s.stage(alice, "updateWorkOrderStatus", map[string]any{"order": "WO-1", "nextStatus": "IN_PROGRESS"})
		s.refused(alice, assigned, "SCENARIO_STEP_IN_USE")
		for _, rid := range []string{started, assigned} { // the other way round it works
			if _, err := s.RemoveScenarioStep(s.ctx, "kinetic_ops", s.id, rid, alice); err != nil {
				t.Error(err)
			}
		}
	})
	t.Run("created object", func(t *testing.T) {
		s := newStepSandbox(t)
		created := s.stage(alice, "createWorkOrder", map[string]any{"id": "WO-9", "title": "New", "status": "OPEN"})
		s.note(alice, "WO-9", "urgent")
		s.refused(alice, created, "SCENARIO_STEP_IN_USE")
	})
}

// What changed outside the scenario is adopted by a rebase, not by removing a step.
func TestRemovingAStepDoesNotRebase(t *testing.T) {
	s, alice := newStepSandbox(t), member("alice")
	first, second := s.note(alice, "WO-1", "first"), s.note(alice, "WO-2", "second")
	s.objs.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Version++
	s.refused(alice, second, "STALE_OBJECT")
	if _, err := s.RemoveScenarioStep(s.ctx, "kinetic_ops", s.id, first, alice); err != nil {
		t.Errorf("the step on the changed object itself: %v", err)
	}
}

func TestWhoMayRemoveSteps(t *testing.T) {
	s, alice, bob := newStepSandbox(t), member("alice"), member("bob")
	if _, _, err := s.UpsertScenarioShare(s.ctx, "kinetic_ops", s.id, alice, UpsertScenarioShareRequest{SubjectType: "USER", SubjectID: "bob", Role: objstore.ScenarioRoleContributor}); err != nil {
		t.Fatal(err)
	}
	botOf := func(person string) Actor {
		return Actor{ID: "agent:planner", OrgID: "default", Kind: ActorAgent, OnBehalfOf: person}
	}
	byAlice := s.note(alice, "WO-1", "alice")
	byBob := s.note(botOf("bob"), "WO-2", "bob")
	s.refused(member("mallory"), byBob, "SCENARIO_NOT_FOUND")
	s.refused(member("ann", "auditors"), byBob, "SCENARIO_NOT_FOUND")
	s.refused(bob, byAlice, "SCENARIO_PERMISSION_DENIED")
	if _, err := s.RemoveScenarioStep(s.ctx, "kinetic_ops", s.id, byBob, botOf("bob")); err != nil {
		t.Errorf("bob's agent removes its own step: %v", err)
	}
	byBob = s.note(bob, "WO-2", "again")
	s.note(alice, "WO-2", "on top of it")
	s.refused(bob, byBob, "SCENARIO_PERMISSION_DENIED")

	h := &Handler{Engine: s.Engine, Committer: s.Committer, Ontology: "kinetic_ops", Identity: HeaderIdentity}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/ontologies/kinetic_ops/scenarios/"+s.id+"/steps/"+byBob, nil)
	req.Header.Set("X-Actor", "alice")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), byBob) {
		t.Errorf("the owner removes a step: %d %s", rec.Code, rec.Body)
	}
}
