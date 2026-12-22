package action

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/pkg/functionsdk"
)

type staticLister []string

func (l staticLister) ListObjects(context.Context, string, string, string) (authz.ListResult, error) {
	return authz.ListResult{IDs: l, Complete: true}, nil
}

func TestFunctionReadsUseVisibleSet(t *testing.T) {
	e, _, objs := fixture(t)
	wo2 := obj("WorkOrder", "WO-2", map[string]any{"workOrderId": "WO-2", "summary": "s", "status": "OPEN", "tailNumber": "B-1234"})
	objs.objs[wo2.Ref] = wo2
	// Check allows everything; only the visible set can hide WO-1 and WO-DONE from the function.
	e.Visible = &authz.VisibleSets{Lister: staticLister{"WO-2"}}
	var seen []string
	ga := e.Ontologies.(fakeOnt).o.ActionTypes["groundAircraft"]
	mountActionSDK(t, e, ga.Function.Runtime, ga.Function.Ref, func(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
		found, err := req.Reader.Find(ctx, "WorkOrder", map[string]any{"tailNumber": "B-1234"}, 100)
		if err != nil {
			return nil, err
		}
		for _, o := range found {
			seen = append(seen, o.PK)
		}
		ac := req.Objects["aircraft"]
		acVer := ac.Version
		return []functionsdk.Edit{{Op: functionsdk.OpModify, Type: ac.Type, PK: ac.PK, ExpectedVersion: &acVer,
			Changes: map[string]any{"status": "GROUNDED"}}}, nil
	})
	if _, err := e.Apply(context.Background(), ApplyRequest{ActionType: "groundAircraft", Actor: user, Mode: ModeApply,
		Parameters: map[string]any{"aircraft": "B-1234", "reason": "bird strike"}}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "WO-2" {
		t.Errorf("function saw %v, want only WO-2", seen)
	}

	// An agent acting for nobody sees no protected objects.
	seen = nil
	agent := Actor{ID: "agent-1", Kind: ActorAgent}
	set := e.visibleSet(context.Background(), agent, loadOntology(t).ObjectTypes["WorkOrder"])
	if set == nil || !set.Complete || len(set.IDs) != 0 {
		t.Errorf("agent without on-behalf-of: %+v", set)
	}
}
