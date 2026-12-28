package action

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func buildComposeSweepOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: whatif\n")},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: DispatchPlan
    primaryKey: planId
    titleProperty: planId
    stateMachine:
      property: status
      initial: DRAFT
      terminalStates: [LOCKED]
      transitions:
        - from: DRAFT
          to: ACTIVE
          allowedActions: [activatePlan]
        - from: ACTIVE
          to: LOCKED
          allowedActions: [lockPlan]
    properties:
      planId: { type: string, required: true }
      status: { type: string, required: true }
      cost: { type: double, required: true }
      throughput: { type: double, required: true }
      owner: { type: string }
      notes: { type: string }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: setCost
    parameters:
      plan: { type: objectRef<DispatchPlan>, required: true }
      cost: { type: double, required: true }
    submissionCriteria:
      - expr: "cost > 0.0 && cost <= 300.0"
        message: "cost must be in (0, 300]"
    approval:
      stages:
        - name: finance_review
          approverGroups: [finance_approvers]
          minApprovals: 1
    rules:
      - modifyObject:
          object: "{{plan}}"
          set:
            cost: "{{cost}}"
  - apiName: setOwnerAndThroughput
    parameters:
      plan: { type: objectRef<DispatchPlan>, required: true }
      owner: { type: string, required: true }
      throughput: { type: double, required: true }
    rules:
      - modifyObject:
          object: "{{plan}}"
          set:
            owner: "{{owner}}"
            throughput: "{{throughput}}"
  - apiName: tunePlan
    parameters:
      plan: { type: objectRef<DispatchPlan>, required: true }
      cost: { type: double, required: true }
      throughput: { type: double, required: true }
    submissionCriteria:
      - expr: "cost > 0.0 && cost <= 300.0"
        message: "cost exceeds 300 budget cap"
      - expr: "throughput >= 50.0"
        message: "throughput below 50 minimum"
    rules:
      - modifyObject:
          object: "{{plan}}"
          set:
            cost: "{{cost}}"
            throughput: "{{throughput}}"
  - apiName: activatePlan
    parameters:
      plan: { type: objectRef<DispatchPlan>, required: true }
    rules:
      - modifyObject:
          object: "{{plan}}"
          set:
            status: ACTIVE
  - apiName: lockPlan
    parameters:
      plan: { type: objectRef<DispatchPlan>, required: true }
    rules:
      - modifyObject:
          object: "{{plan}}"
          set:
            status: LOCKED
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile ontology: %v", cd)
	}
	ont.Version = 1
	return ont
}

func TestComposeScenariosDisjointCherryPickConflictReplayAndNoApprovalBypass(t *testing.T) {
	ctx := context.Background()
	ont := buildComposeSweepOntology(t)
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "DispatchPlan", PK: "P-1"}: {
			Ref: objstore.ObjectRef{Type: "DispatchPlan", PK: "P-1"}, Version: 1,
			Props: map[string]any{"planId": "P-1", "status": "DRAFT", "cost": 150.0, "throughput": 100.0, "owner": "init"},
		},
	}}
	approvals := NewMemApprovalStore()
	scenarios := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies:     fakeOnt{o: ont},
		Objects:        objs,
		Authz:          fakeAuthz{},
		Committer:      &fakeCommitter{},
		Scenarios:      scenarios,
		Approvals:      approvals,
		ApproverGroups: []string{"finance_approvers"},
	}

	alice := Actor{ID: "alice", OrgID: "default", Kind: ActorUser, Groups: []string{"ops", "finance_approvers"}}
	bob := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Groups: []string{"ops", "finance_approvers"}}
	charlie := Actor{ID: "charlie", OrgID: "default", Kind: ActorUser, Groups: []string{"ops", "finance_approvers"}}
	diana := Actor{ID: "diana", OrgID: "default", Kind: ActorUser, Groups: []string{"finance_approvers"}}

	// Scenario A (alice): sets cost=120 (requires finance_review approval) + activates plan.
	scA, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Alpha", Visibility: objstore.ScenarioVisibilityOrg})
	if err != nil {
		t.Fatal(err)
	}
	resA1, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "setCost", ScenarioID: scA.ScenarioID, Actor: alice,
		Parameters: map[string]any{"plan": "P-1", "cost": 120.0},
	})
	if err != nil {
		t.Fatalf("apply A1: %v", err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "activatePlan", ScenarioID: scA.ScenarioID, Actor: alice,
		Parameters: map[string]any{"plan": "P-1"},
	}); err != nil {
		t.Fatalf("apply A2: %v", err)
	}

	// Scenario B (bob): sets disjoint owner="bob_team", throughput=220.
	scB, err := eng.CreateScenario(ctx, bob, CreateScenarioRequest{Name: "Beta", Visibility: objstore.ScenarioVisibilityOrg})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "setOwnerAndThroughput", ScenarioID: scB.ScenarioID, Actor: bob,
		Parameters: map[string]any{"plan": "P-1", "owner": "bob_team", "throughput": 220.0},
	}); err != nil {
		t.Fatalf("apply B1: %v", err)
	}

	// 1. Disjoint-property clean compose + step-level Cherry-Pick (pick ONLY setCost from Alpha, full Beta) by charlie!
	comp1, err := eng.ComposeScenarios(ctx, "whatif", charlie, ComposeScenariosRequest{
		Name: "Cherry-Picked Joint",
		Sources: []ComposeScenarioSource{
			{ScenarioID: scA.ScenarioID, ActionRIDs: []string{resA1.ActionRID}},
			{ScenarioID: scB.ScenarioID},
		},
	})
	if err != nil {
		t.Fatalf("ComposeScenarios cherry-pick clean: %v", err)
	}
	if comp1.ReplayedSteps != 2 || comp1.ResolvedConflicts != 0 {
		t.Fatalf("expected 2 replayed steps and 0 conflicts, got %+v", comp1)
	}
	if len(comp1.Scenario.Steps) != 2 || comp1.Scenario.Steps[0].SourceScenarioID != scA.ScenarioID || comp1.Scenario.Steps[0].SourceActionRID != resA1.ActionRID {
		t.Fatalf("expected step provenance preserved on composed steps: %+v", comp1.Scenario.Steps)
	}
	// Verify JSON serialization hides internal __provenance from parameters!
	stepJSON, _ := json.Marshal(comp1.Scenario.Steps[0])
	if string(stepJSON) == "" || containsSubstring(string(stepJSON), "__provenance") {
		t.Fatalf("step JSON leaked __provenance: %s", string(stepJSON))
	}
	// Verify status remained DRAFT (because activatePlan was NOT cherry-picked) while cost=120 and owner=bob_team merged!
	ovP1 := comp1.Scenario.Objects[0]
	if ovP1.FullProps["status"] != "DRAFT" || ovP1.FullProps["cost"] != 120.0 || ovP1.FullProps["owner"] != "bob_team" {
		t.Fatalf("unexpected merged overlay: %+v", ovP1.FullProps)
	}

	// 2. Zero approval bypass & four-eyes separation: committing composed scenario opens approval request,
	//    and NEITHER composer (charlie) NOR step authors (alice, bob) can self-approve; only independent diana can!
	commitRes, err := eng.CommitScenario(ctx, "whatif", comp1.Scenario.ScenarioID, charlie)
	if err != nil {
		t.Fatalf("CommitScenario composed: %v", err)
	}
	if commitRes.Commit == nil || commitRes.Commit.Status != StatusPendingApproval || commitRes.Commit.ApprovalID == "" {
		t.Fatalf("expected PENDING_APPROVAL when committing composed scenario containing setCost, got %+v", commitRes)
	}
	for _, blocked := range []Actor{charlie, alice, bob} {
		_, err := eng.DecideApproval(ctx, "whatif", commitRes.Commit.ApprovalID, blocked, "APPROVE", "trying self-approve")
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden {
			t.Fatalf("expected 403 self-approval block for %s, got %v", blocked.ID, err)
		}
	}
	if _, err := eng.DecideApproval(ctx, "whatif", commitRes.Commit.ApprovalID, diana, "APPROVE", "independent sign-off"); err != nil {
		t.Fatalf("expected independent approver diana to approve composed scenario: %v", err)
	}

	// 3. Conflicting property values -> 409 SCENARIO_COMPOSE_CONFLICT, then resolved cleanly with conflictResolutions!
	scC, err := eng.CreateScenario(ctx, bob, CreateScenarioRequest{Name: "Gamma", Visibility: objstore.ScenarioVisibilityOrg})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "setCost", ScenarioID: scC.ScenarioID, Actor: bob,
		Parameters: map[string]any{"plan": "P-1", "cost": 95.0},
	}); err != nil {
		t.Fatal(err)
	}
	_, err = eng.ComposeScenarios(ctx, "whatif", charlie, ComposeScenariosRequest{
		Name: "Conflicting",
		Sources: []ComposeScenarioSource{
			{ScenarioID: scA.ScenarioID},
			{ScenarioID: scC.ScenarioID},
		},
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusConflict || ae.Code != "SCENARIO_COMPOSE_CONFLICT" {
		t.Fatalf("expected 409 SCENARIO_COMPOSE_CONFLICT, got %v", err)
	}
	resolved, err := eng.ComposeScenarios(ctx, "whatif", charlie, ComposeScenariosRequest{
		Name: "Resolved Winner",
		Sources: []ComposeScenarioSource{
			{ScenarioID: scA.ScenarioID},
			{ScenarioID: scC.ScenarioID},
		},
		ConflictResolutions: []ComposeConflictResolution{
			{ObjectType: "DispatchPlan", PK: "P-1", Property: "cost", WinnerScenarioID: scC.ScenarioID},
		},
	})
	if err != nil {
		t.Fatalf("ComposeScenarios resolved: %v", err)
	}
	if resolved.ResolvedConflicts != 1 || resolved.Scenario.Objects[0].FullProps["cost"] != 95.0 || resolved.Scenario.Objects[0].FullProps["status"] != "ACTIVE" {
		t.Fatalf("unexpected resolved composition: resolved=%d props=%+v", resolved.ResolvedConflicts, resolved.Scenario.Objects[0].FullProps)
	}

	// 4. Deterministic stateMachine replay failure: cherry-picking lockPlan without activatePlan fails with 409 SCENARIO_COMPOSE_CRITERIA_VIOLATED!
	scD, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Lifecycle", Visibility: objstore.ScenarioVisibilityOrg})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{ActionType: "activatePlan", ScenarioID: scD.ScenarioID, Actor: alice, Parameters: map[string]any{"plan": "P-1"}}); err != nil {
		t.Fatal(err)
	}
	resLock, err := eng.Apply(ctx, ApplyRequest{ActionType: "lockPlan", ScenarioID: scD.ScenarioID, Actor: alice, Parameters: map[string]any{"plan": "P-1"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.ComposeScenarios(ctx, "whatif", charlie, ComposeScenariosRequest{
		Name: "Broken State Machine",
		Sources: []ComposeScenarioSource{
			{ScenarioID: scB.ScenarioID},
			{ScenarioID: scD.ScenarioID, ActionRIDs: []string{resLock.ActionRID}}, // omits activatePlan!
		},
	})
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusConflict || ae.Code != "SCENARIO_COMPOSE_CRITERIA_VIOLATED" {
		t.Fatalf("expected 409 SCENARIO_COMPOSE_CRITERIA_VIOLATED when stateMachine transition DRAFT->LOCKED invalid, got %v", err)
	}
}

func TestSweepScenarioParametersGuardrailsEphemeralParetoAndMaterialize(t *testing.T) {
	ctx := context.Background()
	ont := buildComposeSweepOntology(t)
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "DispatchPlan", PK: "P-1"}: {
			Ref: objstore.ObjectRef{Type: "DispatchPlan", PK: "P-1"}, Version: 1,
			Props: map[string]any{"planId": "P-1", "status": "DRAFT", "cost": 150.0, "throughput": 100.0},
		},
	}}
	scenarios := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    objs,
		Authz:      fakeAuthz{},
		Committer:  &fakeCommitter{},
		Scenarios:  scenarios,
	}
	alice := Actor{ID: "alice", OrgID: "default", Kind: ActorUser}

	// 1. > 12 combinations must return 422 SWEEP_GRID_TOO_LARGE.
	_, err := eng.SweepScenarioParameters(ctx, "whatif", alice, ScenarioSweepRequest{
		ActionType:      "tunePlan",
		FixedParameters: map[string]any{"plan": "P-1"},
		GridParameters: []ScenarioSweepAxis{
			{Parameter: "cost", Values: []any{80.0, 100.0, 120.0, 140.0}},
			{Parameter: "throughput", Values: []any{100.0, 150.0, 200.0, 250.0}}, // 4x4 = 16 > 12!
		},
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "SWEEP_GRID_TOO_LARGE" {
		t.Fatalf("expected 422 SWEEP_GRID_TOO_LARGE for 16 variants, got %v", err)
	}

	// 2. Ephemeral default (zero DB writes), invalid boundary capture, and multi-objective Pareto frontier
	//    (minimize cost, maximize throughput):
	//    v0: cost=100, throughput=150 (valid, Pareto!)
	//    v1: cost=100, throughput=200 (valid, DOMINATES v0 -> Pareto!)
	//    v2: cost=200, throughput=250 (valid, higher cost but higher throughput -> Pareto!)
	//    v3: cost=200, throughput=150 (valid, dominated by v1 -> NOT Pareto)
	//    v4: cost=400, throughput=150 (INVALID: breaches cost <= 300 submissionCriteria!)
	//    v5: cost=400, throughput=200 (INVALID)
	res, err := eng.SweepScenarioParameters(ctx, "whatif", alice, ScenarioSweepRequest{
		ActionType:      "tunePlan",
		FixedParameters: map[string]any{"plan": "P-1"},
		GridParameters: []ScenarioSweepAxis{
			{Parameter: "cost", Values: []any{100.0, 200.0, 400.0}},
			{Parameter: "throughput", Values: []any{150.0, 200.0}},
		},
		Metrics: []ScenarioCompareMetricSpec{
			{ID: "cost", ObjectType: "DispatchPlan", Property: "cost", Op: "sum"},
			{ID: "throughput", ObjectType: "DispatchPlan", Property: "throughput", Op: "sum"},
		},
		Objectives: []ScenarioSweepObjective{
			{MetricID: "cost", Direction: "minimize"},
			{MetricID: "throughput", Direction: "maximize"},
		},
	})
	if err != nil {
		t.Fatalf("SweepScenarioParameters: %v", err)
	}
	if !res.Ephemeral || res.TotalVariants != 6 || res.ValidVariants != 4 {
		t.Fatalf("unexpected sweep summary: ephemeral=%v total=%d valid=%d", res.Ephemeral, res.TotalVariants, res.ValidVariants)
	}
	// Verify zero rows written to ScenarioStore!
	listed, _ := scenarios.ListScenarios(ctx, "whatif", "")
	if len(listed) != 0 {
		t.Fatalf("expected 0 persisted scenarios on ephemeral sweep, got %d", len(listed))
	}
	// Check Pareto frontier: v1 (cost=100, throughput=200) dominates v0 (100,150), v2 (200,150), v3 (200,200)!
	if res.Variants[0].IsParetoOptimal || !res.Variants[1].IsParetoOptimal || res.Variants[2].IsParetoOptimal || res.Variants[3].IsParetoOptimal {
		t.Fatalf("unexpected Pareto frontier flags: v0=%v v1=%v v2=%v v3=%v",
			res.Variants[0].IsParetoOptimal, res.Variants[1].IsParetoOptimal, res.Variants[2].IsParetoOptimal, res.Variants[3].IsParetoOptimal)
	}
	if res.Variants[4].Valid || res.Variants[4].ViolatedCode != "SUBMISSION_CRITERIA_FAILED" {
		t.Fatalf("expected v4 INVALID with SUBMISSION_CRITERIA_FAILED, got %+v", res.Variants[4])
	}

	// 3. Materialize chosen Pareto winner into a real OPEN Scenario!
	mat, err := eng.MaterializeScenarioSweep(ctx, "whatif", alice, MaterializeScenarioSweepRequest{
		Name:       "Pareto Winner",
		ActionType: "tunePlan",
		Parameters: res.Variants[1].Parameters,
	})
	if err != nil {
		t.Fatalf("MaterializeScenarioSweep: %v", err)
	}
	if mat.ScenarioID == "" || mat.Status != objstore.ScenarioOpen || len(mat.Steps) != 1 {
		t.Fatalf("unexpected materialized scenario: %+v", mat)
	}
	listedAfter, _ := scenarios.ListScenarios(ctx, "whatif", "")
	if len(listedAfter) != 1 {
		t.Fatalf("expected exactly 1 persisted scenario after materialize, got %d", len(listedAfter))
	}
}

func containsSubstring(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
