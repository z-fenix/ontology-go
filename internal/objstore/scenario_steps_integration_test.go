//go:build integration

package objstore

import (
	"errors"
	"testing"
)

func TestIntegrationScenarioStepIsRemoved(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	if _, err := apply(ctx, pool, s, ont, newWO("WO-1"), newWO("WO-2")); err != nil {
		t.Fatal(err)
	}
	scenarios := &PGScenarioStore{DB: pool}
	meta, err := scenarios.CreateScenario(ctx, ScenarioMeta{Ontology: ont.APIName, BaseOntologyVer: 1, Name: "steps", CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := s.GetMany(ctx, ont, []ObjectRef{wo("WO-1"), wo("WO-2")})
	if err != nil {
		t.Fatal(err)
	}
	var overlays []*ScenarioOverlay // after each step
	for _, pk := range []string{"WO-1", "WO-2"} {
		edits := []Edit{{Op: OpModify, Ref: wo(pk), Changes: map[string]any{"status": "DONE"}}}
		var prev *ScenarioOverlay
		if len(overlays) > 0 {
			prev = overlays[len(overlays)-1]
		}
		objs, links, next, err := FoldScenarioEdits(ont, prev, edits, baseline)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scenarios.AppendScenarioAction(ctx, ont.APIName, meta.ScenarioID, ScenarioActionEntry{ActionRID: "r-" + pk, ActionType: "a", ActorID: "alice", Edits: edits}, objs, links); err != nil {
			t.Fatal(err)
		}
		overlays = append(overlays, next)
	}
	rec, err := scenarios.GetScenario(ctx, ont.APIName, meta.ScenarioID)
	if err != nil || len(rec.Actions) != 2 {
		t.Fatalf("staged %+v, %v", rec, err)
	}
	first, second := rec.Actions[0].Seq, rec.Actions[1].Seq

	for name, expect := range map[string][]int64{"a step was added": {first}, "a step was removed": {first, second, second + 1}} {
		if _, err := scenarios.RemoveScenarioAction(ctx, ont.APIName, meta.ScenarioID, first, expect, nil, &ScenarioOverlay{}); !errors.Is(err, ErrScenarioState) {
			t.Errorf("%s meanwhile: %v, want ErrScenarioState", name, err)
		}
	}
	after, err := scenarios.RemoveScenarioAction(ctx, ont.APIName, meta.ScenarioID, second, []int64{first, second}, nil, overlays[0])
	if err != nil {
		t.Fatal(err)
	}
	objects := after.Overlay.Objects["WorkOrder"]
	if len(after.Actions) != 1 || after.Actions[0].ActionRID != "r-WO-1" || len(objects) != 1 || objects["WO-1"].BaseVersion != baseline[wo("WO-1")].Version {
		t.Errorf("left are %d steps and the objects %v", len(after.Actions), objects)
	}
	if _, err := scenarios.UpdateScenarioStatus(ctx, ont.APIName, meta.ScenarioID, []string{ScenarioOpen}, ScenarioDiscarded, "alice", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := scenarios.RemoveScenarioAction(ctx, ont.APIName, meta.ScenarioID, first, []int64{first}, nil, &ScenarioOverlay{}); !errors.Is(err, ErrScenarioState) {
		t.Errorf("removed from a discarded scenario: %v", err)
	}
}
