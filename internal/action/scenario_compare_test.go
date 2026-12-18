package action

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestCompareScenariosSideBySideKPIsAndObjectDiffs(t *testing.T) {
	files, ldiags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: supply_chain\n")},
		"objects.yaml": {Data: []byte(`
objectType:
  apiName: SupplyOrder
  primaryKey: orderId
  titleProperty: orderId
  properties:
    orderId: { type: string, required: true }
    status: { type: string }
    shortageRiskScore: { type: integer, displayName: Risk Score }
    totalValueUsd: { type: double, displayName: Total Value }
`)},
		"actions.yaml": {Data: []byte(`
actionType:
  apiName: expediteOrder
  parameters:
    order: { type: objectRef<SupplyOrder>, required: true }
    riskScore: { type: integer, required: true }
  rules:
    - modifyObject:
        object: "{{order}}"
        set:
          status: EXPEDITED
          shortageRiskScore: "{{riskScore}}"
`)},
	}, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("LoadFS: %+v", ldiags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile: %+v", cdiags)
	}
	ont.Version = 4

	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "SupplyOrder", PK: "ORD-1"}: {
			Ref:     objstore.ObjectRef{Type: "SupplyOrder", PK: "ORD-1"},
			Version: 1,
			Props:   map[string]any{"orderId": "ORD-1", "status": "AT_RISK", "shortageRiskScore": int64(90), "totalValueUsd": 500000.0},
		},
	}}
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    objs,
		Authz:      fakeAuthz{},
		Committer:  &fakeCommitter{},
		Scenarios:  objstore.NewMemScenarioStore(),
	}
	alice := Actor{ID: "alice", Kind: ActorUser, OrgID: "default"}
	ctx := context.Background()

	scA, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Plan A: Aggressive"})
	if err != nil {
		t.Fatalf("CreateScenario A: %v", err)
	}
	scB, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Plan B: Conservative"})
	if err != nil {
		t.Fatalf("CreateScenario B: %v", err)
	}

	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "expediteOrder",
		Parameters: map[string]any{"order": "ORD-1", "riskScore": 15},
		Actor:      alice,
		Mode:       ModeApply,
		ScenarioID: scA.ScenarioID,
	}); err != nil {
		t.Fatalf("Apply in Plan A: %v", err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "expediteOrder",
		Parameters: map[string]any{"order": "ORD-1", "riskScore": 45},
		Actor:      alice,
		Mode:       ModeApply,
		ScenarioID: scB.ScenarioID,
	}); err != nil {
		t.Fatalf("Apply in Plan B: %v", err)
	}

	cmp, err := eng.CompareScenarios(ctx, alice, CompareScenariosRequest{
		ScenarioIDs: []string{scA.ScenarioID, scB.ScenarioID},
	})
	if err != nil {
		t.Fatalf("CompareScenarios: %v", err)
	}
	if len(cmp.Scenarios) != 2 || len(cmp.ObjectDiffs) != 1 {
		t.Fatalf("unexpected compare result: scenarios=%d diffs=%d", len(cmp.Scenarios), len(cmp.ObjectDiffs))
	}
	if len(cmp.Scenarios[0].Metrics) == 0 {
		t.Fatalf("expected inferred riskScore KPI metric")
	}
	mA := cmp.Scenarios[0].Metrics[0]
	mB := cmp.Scenarios[1].Metrics[0]
	if mA.Baseline != 90 || mA.ScenarioVal != 15 || mA.Delta != -75 {
		t.Fatalf("unexpected Plan A metric: %+v", mA)
	}
	if mB.Baseline != 90 || mB.ScenarioVal != 45 || mB.Delta != -45 {
		t.Fatalf("unexpected Plan B metric: %+v", mB)
	}
	row := cmp.ObjectDiffs[0]
	if row.ByScenario[scA.ScenarioID].Props["shortageRiskScore"] != int64(15) && row.ByScenario[scA.ScenarioID].Props["shortageRiskScore"] != 15 {
		t.Fatalf("unexpected Plan A diff cell: %+v", row.ByScenario[scA.ScenarioID])
	}
}
