package action

import (
	"context"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type branchAwareOntSource struct {
	main   *spec.CompiledOntology
	branch map[string]*spec.CompiledOntology
}

func (b *branchAwareOntSource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	if br := tenant.BranchFrom(ctx); br != tenant.DefaultBranch {
		if o, ok := b.branch[br]; ok {
			return o, nil
		}
	}
	return b.main, nil
}

func (b *branchAwareOntSource) Get(_ context.Context, v int64) (*spec.CompiledOntology, error) {
	if b.main != nil && b.main.Version == v {
		return b.main, nil
	}
	return b.main, nil
}

func TestBranchWriteRequiresScenarioAndCommitForbiddenUntilMerge(t *testing.T) {
	mainOnt := buildScenarioOntology(t)
	mainOnt.Version = 1
	branchOnt := buildScenarioOntology(t)
	branchOnt.Version = 2

	st := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "WorkOrder", PK: "WO-1"}: {
			Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			Version: 1,
			Props:   map[string]any{"id": "WO-1", "status": "OPEN", "priority": int64(2)},
		},
	}}
	scenStore := objstore.NewMemScenarioStore()
	ontSrc := &branchAwareOntSource{
		main:   mainOnt,
		branch: map[string]*spec.CompiledOntology{"feat/risk": branchOnt},
	}
	eng := &Engine{
		Ontologies: ontSrc,
		Objects:    st,
		Authz:      fakeAuthz{},
		Committer:  &fakeCommitter{},
		Scenarios:  scenStore,
	}

	alice := Actor{ID: "alice", Kind: ActorUser}
	agent := Actor{ID: "copilot", Kind: ActorAgent, OnBehalfOf: "alice"}
	branchCtx := tenant.WithBranch(context.Background(), "feat/risk")
	params := map[string]any{
		"workOrder":        "WO-1",
		"priority":         1,
		"erpUrl":           "http://erp.local/sync",
		"erpCompensateUrl": "http://erp.local/undo",
	}

	// 1. Validate-only on non-main branch works WITHOUT a Scenario.
	valRes, err := eng.Apply(branchCtx, ApplyRequest{
		ActionType: "reprioritizeWorkOrder",
		Parameters: params,
		Actor:      alice,
		Mode:       ModeValidate,
	})
	if err != nil || valRes.Status != StatusValid {
		t.Fatalf("validate on branch should succeed, got res=%+v err=%v", valRes, err)
	}

	// 2. Direct Apply on non-main branch WITHOUT Scenario is rejected with 409 BRANCH_WRITE_REQUIRES_SCENARIO.
	_, err = eng.Apply(branchCtx, ApplyRequest{
		ActionType: "reprioritizeWorkOrder",
		Parameters: params,
		Actor:      alice,
		Mode:       ModeApply,
	})
	ae := apperr.As(err)
	if ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "BRANCH_WRITE_REQUIRES_SCENARIO" {
		t.Fatalf("direct branch apply = %v, want 409 BRANCH_WRITE_REQUIRES_SCENARIO", err)
	}

	// 3. Create Scenario on feat/risk -> bound to feat/risk.
	meta, err := eng.CreateScenario(branchCtx, alice, CreateScenarioRequest{Name: "Risk preview"})
	if err != nil {
		t.Fatalf("CreateScenario on branch: %v", err)
	}
	if meta.BranchName != "feat/risk" || meta.BaseOntologyVer != 2 {
		t.Fatalf("expected branchName=feat/risk baseVer=2, got %+v", meta)
	}

	// 4. Applying action inside that branch Scenario succeeds without mutating baseline.
	res, err := eng.Apply(branchCtx, ApplyRequest{
		ActionType: "reprioritizeWorkOrder",
		Parameters: params,
		ScenarioID: meta.ScenarioID,
		Actor:      alice,
		Mode:       ModeApply,
	})
	if err != nil || res.Status != StatusScenarioApplied {
		t.Fatalf("apply inside branch scenario: res=%+v err=%v", res, err)
	}

	// 5. Using the feat/risk Scenario from main fails with 409 SCENARIO_BRANCH_MISMATCH.
	_, err = eng.Apply(context.Background(), ApplyRequest{
		ActionType: "reprioritizeWorkOrder",
		Parameters: params,
		ScenarioID: meta.ScenarioID,
		Actor:      alice,
		Mode:       ModeApply,
	})
	if ae := apperr.As(err); ae == nil || ae.Code != "SCENARIO_BRANCH_MISMATCH" {
		t.Fatalf("cross-branch apply = %v, want SCENARIO_BRANCH_MISMATCH", err)
	}

	// 6. Committing a non-main branch Scenario is strictly forbidden (409 BRANCH_SCENARIO_COMMIT_FORBIDDEN).
	_, err = eng.CommitScenario(branchCtx, "mro", meta.ScenarioID, alice)
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "BRANCH_SCENARIO_COMMIT_FORBIDDEN" {
		t.Fatalf("commit branch scenario = %v, want 409 BRANCH_SCENARIO_COMMIT_FORBIDDEN", err)
	}

	// 7. Simulate ontology branch merge transitioning the scenario to BRANCH_MERGED and advancing main to v3.
	if _, err := scenStore.UpdateScenarioStatus(context.Background(), "mro", meta.ScenarioID,
		[]string{objstore.ScenarioOpen}, objstore.ScenarioBranchMerged, "", ""); err != nil {
		t.Fatalf("mark BRANCH_MERGED: %v", err)
	}
	mainV3 := buildScenarioOntology(t)
	mainV3.Version = 3
	ontSrc.main = mainV3

	// 8. Commit on BRANCH_MERGED requires explicit human UpgradeScenario first.
	_, err = eng.CommitScenario(context.Background(), "mro", meta.ScenarioID, alice)
	if ae := apperr.As(err); ae == nil || ae.Code != "SCENARIO_BRANCH_MERGED" {
		t.Fatalf("commit BRANCH_MERGED = %v, want SCENARIO_BRANCH_MERGED", err)
	}
	// Agent cannot auto-upgrade.
	_, err = eng.UpgradeScenario(context.Background(), "mro", meta.ScenarioID, agent)
	if ae := apperr.As(err); ae == nil || ae.Code != "AGENT_UPGRADE_FORBIDDEN" {
		t.Fatalf("agent upgrade = %v, want AGENT_UPGRADE_FORBIDDEN", err)
	}
	// Human explicitly upgrades BRANCH_MERGED scenario onto main v3 -> status returns to OPEN, branchName=main.
	upgraded, err := eng.UpgradeScenario(context.Background(), "mro", meta.ScenarioID, alice)
	if err != nil {
		t.Fatalf("human UpgradeScenario: %v", err)
	}
	if upgraded.Status != objstore.ScenarioOpen || upgraded.BranchName != tenant.DefaultBranch || upgraded.BaseOntologyVer != 3 {
		t.Fatalf("unexpected upgraded scenario meta: %+v", upgraded)
	}
}
