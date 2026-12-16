package authz

import (
	"context"
	"os"
	"testing"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

type scopeFakeLister struct {
	byKey map[string]ListResult // user|rel|type
	calls int
}

func (f *scopeFakeLister) ListObjects(_ context.Context, user, relation, objectType string) (ListResult, error) {
	f.calls++
	if res, ok := f.byKey[user+"|"+relation+"|"+objectType]; ok {
		return res, nil
	}
	return ListResult{Complete: true}, nil
}

func loadMROExample(t *testing.T) (*spec.CompiledOntology, *Model) {
	t.Helper()
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("compile example: %v", d)
	}
	raw, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseModel(raw)
	if err != nil {
		t.Fatal(err)
	}
	return ont, m
}

func TestScopeResolverAircraftAndWorkOrder(t *testing.T) {
	ont, m := loadMROExample(t)
	fl := &scopeFakeLister{
		byKey: map[string]ListResult{
			"user:alice|engineer|base": {IDs: []string{"SIN", "HKG"}, Complete: true},
			"user:alice|manager|base":  {IDs: []string{"SIN"}, Complete: true},
			"user:agent|engineer|base": {IDs: []string{"SIN"}, Complete: true},
		},
	}
	sr := &ScopeResolver{
		Model:   m,
		Visible: &VisibleSets{Lister: fl, TTL: -1},
	}

	// 1. Aircraft#viewer -> baseAirport IN ('HKG', 'SIN') via base#engineer
	acPred, ok, err := sr.Resolve(context.Background(), ont, ont.ObjectTypes["Aircraft"], "viewer", []string{"user:alice"})
	if err != nil || !ok {
		t.Fatalf("Aircraft scope resolve: ok=%v err=%v", ok, err)
	}
	if acPred.PropIn == nil || acPred.PropIn.Property != "baseAirport" || len(acPred.PropIn.Values) != 2 {
		t.Fatalf("Aircraft ScopePred = %+v", acPred)
	}

	// 2. WorkOrder#viewer -> technicianId = 'alice' OR EXISTS(Aircraft WHERE baseAirport IN ('HKG', 'SIN'))
	woPred, ok, err := sr.Resolve(context.Background(), ont, ont.ObjectTypes["WorkOrder"], "viewer", []string{"user:alice"})
	if err != nil || !ok {
		t.Fatalf("WorkOrder scope resolve: ok=%v err=%v", ok, err)
	}
	if len(woPred.Or) != 2 || woPred.Or[0].PropIn == nil || woPred.Or[0].PropIn.Property != "technicianId" ||
		woPred.Or[1].Parent == nil || woPred.Or[1].Parent.ParentType != "Aircraft" || woPred.Or[1].Parent.FKProperty != "tailNumber" {
		t.Fatalf("WorkOrder ScopePred = %+v", woPred)
	}

	// 3. WorkOrder#can_assign (for visibleToRelation) -> EXISTS(Aircraft WHERE baseAirport IN ('SIN'))
	assignPred, ok, err := sr.Resolve(context.Background(), ont, ont.ObjectTypes["WorkOrder"], "can_assign", []string{"user:alice"})
	if err != nil || !ok || assignPred.Parent == nil || len(assignPred.Parent.Pred.PropIn.Values) != 1 || assignPred.Parent.Pred.PropIn.Values[0] != "SIN" {
		t.Fatalf("WorkOrder#can_assign ScopePred = %+v (ok=%v err=%v)", assignPred, ok, err)
	}

	// 4. Agent acting on behalf of alice gets conjunction (agent pred AND alice pred).
	agentPred, ok, err := sr.Resolve(context.Background(), ont, ont.ObjectTypes["WorkOrder"], "viewer", []string{"user:agent", "user:alice"})
	if err != nil || !ok || len(agentPred.And) != 2 {
		t.Fatalf("Agent WorkOrder ScopePred = %+v (ok=%v err=%v)", agentPred, ok, err)
	}
}

func TestScopeResolverFallsBackWhenUpperScopeIncomplete(t *testing.T) {
	ont, m := loadMROExample(t)
	fl := &scopeFakeLister{
		byKey: map[string]ListResult{
			"user:alice|engineer|base": {IDs: []string{"SIN"}, Complete: false},
		},
	}
	sr := &ScopeResolver{Model: m, Visible: &VisibleSets{Lister: fl, TTL: -1}}
	if _, ok, err := sr.Resolve(context.Background(), ont, ont.ObjectTypes["Aircraft"], "viewer", []string{"user:alice"}); err != nil || ok {
		t.Fatalf("expected fallback (ok=false), got ok=%v err=%v", ok, err)
	}
}

func TestCheckModelValidatesVisibleToRelation(t *testing.T) {
	ont, m := loadMROExample(t)
	ont.ObjectTypes["WorkOrder"].Properties["estimatedCost"].VisibleToRelation = "can_assign"
	if probs := CheckModel(ont, m); len(probs) != 0 {
		t.Fatalf("valid visibleToRelation reported problems: %v", probs)
	}
	ont.ObjectTypes["WorkOrder"].Properties["estimatedCost"].VisibleToRelation = "nonexistent_rel"
	if probs := CheckModel(ont, m); len(probs) == 0 {
		t.Fatal("unknown visibleToRelation must be reported by CheckModel")
	}
}
