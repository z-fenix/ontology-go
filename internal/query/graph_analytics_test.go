package query

import (
	"context"
	"math"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func buildTopologyTestOntology() *spec.CompiledOntology {
	ont := &spec.CompiledOntology{
		APIName: "supply_topo",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"Node": {
				APIName:       "Node",
				PrimaryKey:    "id",
				TitleProperty: "name",
				PropertyOrder: []string{"id", "name", "tier", "secretScore"},
				Properties: map[string]*spec.Property{
					"id":   {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"name": {APIName: "name", Type: spec.TypeRef{Base: spec.TString}},
					"tier": {APIName: "tier", Type: spec.TypeRef{Base: spec.TString}},
					"secretScore": {
						APIName: "secretScore",
						Type:    spec.TypeRef{Base: spec.TDouble},
						MaskingPolicy: &spec.PropertyMaskingPolicy{
							Combine:  "ANY",
							MaskMode: "NULL",
							Rules:    []spec.RestrictedViewRule{{Expr: "'risk_auditor' IN actor.groups"}},
						},
					},
				},
			},
		},
		LinkTypes: map[string]*spec.LinkType{
			"supplies": {
				APIName: "supplies",
				From:    spec.LinkSide{ObjectType: "Node", APIName: "downstream", Cardinality: "MANY"},
				To:      spec.LinkSide{ObjectType: "Node", APIName: "upstream", Cardinality: "MANY"},
				JoinTable: &spec.JoinTable{
					Table:      "obj.supply_topo__supplies",
					FromColumn: "from_pk",
					ToColumn:   "to_pk",
				},
			},
		},
	}
	return ont
}

func TestGraphAnalyticsTopologyAndScenarioSplitDelta(t *testing.T) {
	ont := buildTopologyTestOntology()
	// Bridge topology: A - B - HUB - C - D (HUB has highest Brandes betweenness = 2/3; removing HUB in Scenario splits 1 component into 2!)
	mkNode := func(pk, tier string, score float64, marks ...string) *objstore.Object {
		return &objstore.Object{
			Ref:      objstore.ObjectRef{Type: "Node", PK: pk},
			Markings: marks,
			Props: map[string]any{
				"id":          pk,
				"name":        pk,
				"tier":        tier,
				"secretScore": score,
			},
		}
	}
	st := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Node", PK: "A"}:   mkNode("A", "T1", 10),
			{Type: "Node", PK: "B"}:   mkNode("B", "T2", 20),
			{Type: "Node", PK: "HUB"}: mkNode("HUB", "HUB", 99),
			{Type: "Node", PK: "C"}:   mkNode("C", "T2", 30),
			{Type: "Node", PK: "D"}:   mkNode("D", "T3", 40),
			{Type: "Node", PK: "SEC"}: mkNode("SEC", "T3", 999, "TOP_SECRET"),
		},
		links: map[string][]objstore.ObjectRef{
			"Node:A:downstream":   {{Type: "Node", PK: "B"}},
			"Node:B:upstream":     {{Type: "Node", PK: "A"}},
			"Node:B:downstream":   {{Type: "Node", PK: "HUB"}},
			"Node:HUB:upstream":   {{Type: "Node", PK: "B"}},
			"Node:HUB:downstream": {{Type: "Node", PK: "C"}, {Type: "Node", PK: "SEC"}},
			"Node:C:upstream":     {{Type: "Node", PK: "HUB"}},
			"Node:C:downstream":   {{Type: "Node", PK: "D"}},
			"Node:D:upstream":     {{Type: "Node", PK: "C"}},
		},
	}

	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      st,
		Authz:      authz.AllowAll{},
	}
	caller := Caller{ID: "alice", Groups: []string{"ops"}}

	// 1. Baseline topology (SEC excluded by Markings, remaining 5 nodes form 1 component, HUB has peak betweenness = 2/3)
	res, err := svc.AnalyzeGraphTopology(context.Background(), caller, GraphAnalyticsRequest{
		Seeds:   []GraphNodeRef{{ObjectType: "Node", PK: "A"}, {ObjectType: "Node", PK: "D"}},
		MaxHops: 4,
	})
	if err != nil {
		t.Fatalf("AnalyzeGraphTopology failed: %v", err)
	}
	if res.NodeCount != 5 || res.EdgeCount != 4 || res.ComponentCount != 1 {
		t.Fatalf("unexpected counts: nodes=%d edges=%d comps=%d", res.NodeCount, res.EdgeCount, res.ComponentCount)
	}
	var prSum float64
	var hubMetrics GraphNodeMetrics
	for _, nm := range res.Nodes {
		if nm.PK == "SEC" {
			t.Fatal("TOP_SECRET node leaked into subgraph analytics")
		}
		prSum += nm.PageRank
		if nm.PK == "HUB" {
			hubMetrics = nm
		}
	}
	if math.Abs(prSum-1.0) > 1e-4 {
		t.Fatalf("expected PageRank sum ~1.0, got %f", prSum)
	}
	// Undirected 5-node path A-B-HUB-C-D: HUB lies on 4 shortest pairs out of (4*3)/2 = 6 -> normalized 4/6 = 0.666667
	if math.Abs(hubMetrics.Betweenness-0.666667) > 1e-4 {
		t.Fatalf("expected HUB betweenness ~0.666667, got %f", hubMetrics.Betweenness)
	}

	// 2. Fail-closed 422 GRAPH_SUBGRAPH_LIMIT_EXCEEDED guardrail
	_, err = svc.AnalyzeGraphTopology(context.Background(), caller, GraphAnalyticsRequest{
		Seeds:    []GraphNodeRef{{ObjectType: "Node", PK: "A"}},
		MaxHops:  4,
		MaxNodes: 3,
	})
	var ae *apperr.Error
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "GRAPH_SUBGRAPH_LIMIT_EXCEEDED" {
		t.Fatalf("expected 422 GRAPH_SUBGRAPH_LIMIT_EXCEEDED, got %v", err)
	}

	// 3. CoW Scenario deleting HUB splits 1 component into 2 (ComponentSplitDelta == +1, RemovedNodes contains HUB)
	ov := &objstore.ScenarioOverlay{
		ScenarioID: "scn-shutdown-hub",
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"Node": {
				"HUB": {Deleted: true},
			},
		},
	}
	scCtx := objstore.WithScenarioOverlay(context.Background(), ov)
	scRes, err := svc.AnalyzeGraphTopology(scCtx, caller, GraphAnalyticsRequest{
		Seeds:   []GraphNodeRef{{ObjectType: "Node", PK: "A"}, {ObjectType: "Node", PK: "D"}},
		MaxHops: 4,
	})
	if err != nil {
		t.Fatalf("Scenario AnalyzeGraphTopology failed: %v", err)
	}
	if scRes.ComponentCount != 2 {
		t.Fatalf("expected 2 components after removing HUB, got %d", scRes.ComponentCount)
	}
	if scRes.BaselineComponentCount == nil || *scRes.BaselineComponentCount != 1 {
		t.Fatalf("expected baselineComponentCount=1, got %v", scRes.BaselineComponentCount)
	}
	if scRes.ComponentSplitDelta == nil || *scRes.ComponentSplitDelta != 1 {
		t.Fatalf("expected componentSplitDelta=+1, got %v", scRes.ComponentSplitDelta)
	}
	if len(scRes.RemovedNodes) != 1 || scRes.RemovedNodes[0].PK != "HUB" {
		t.Fatalf("expected RemovedNodes=[HUB], got %+v", scRes.RemovedNodes)
	}

	// 4. Typed 3-hop motif matching + Cell-Masking anti-side-channel check
	motifRes, err := svc.MatchGraphMotifs(context.Background(), caller, GraphMotifRequest{
		Seeds: []GraphNodeRef{{ObjectType: "Node", PK: "A"}},
		Hops: []GraphMotifHop{
			{FromType: "Node", Link: "supplies", Direction: "OUTBOUND", ToType: "Node", NodeWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "tier", Value: "T2"}}},
			{FromType: "Node", Link: "supplies", Direction: "OUTBOUND", ToType: "Node", NodeWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "tier", Value: "HUB"}}},
			{FromType: "Node", Link: "supplies", Direction: "OUTBOUND", ToType: "Node", NodeWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "tier", Value: "T2"}}},
		},
	})
	if err != nil {
		t.Fatalf("MatchGraphMotifs failed: %v", err)
	}
	if motifRes.MatchCount != 1 || len(motifRes.Paths) != 1 {
		t.Fatalf("expected 1 motif match A->B->HUB->C, got %+v", motifRes)
	}
	if got := []string{
		motifRes.Paths[0].Nodes[0].PK,
		motifRes.Paths[0].Nodes[1].PK,
		motifRes.Paths[0].Nodes[2].PK,
		motifRes.Paths[0].Nodes[3].PK,
	}; got[0] != "A" || got[1] != "B" || got[2] != "HUB" || got[3] != "C" {
		t.Fatalf("unexpected motif nodes: %v", got)
	}

	// Non-auditor querying masked secretScore == 99 must get 0 matches (no side-channel inference!)
	maskedRes, err := svc.MatchGraphMotifs(context.Background(), caller, GraphMotifRequest{
		Seeds: []GraphNodeRef{{ObjectType: "Node", PK: "B"}},
		Hops: []GraphMotifHop{
			{FromType: "Node", Link: "supplies", Direction: "OUTBOUND", ToType: "Node", NodeWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "secretScore", Value: 99.0}}},
		},
	})
	if err != nil {
		t.Fatalf("MatchGraphMotifs masked failed: %v", err)
	}
	if maskedRes.MatchCount != 0 {
		t.Fatalf("expected 0 motif matches for masked secretScore without risk_auditor group, got %d", maskedRes.MatchCount)
	}
	// Auditor in risk_auditor group sees HUB secretScore == 99
	auditorRes, err := svc.MatchGraphMotifs(context.Background(), Caller{ID: "auditor", Groups: []string{"risk_auditor"}}, GraphMotifRequest{
		Seeds: []GraphNodeRef{{ObjectType: "Node", PK: "B"}},
		Hops: []GraphMotifHop{
			{FromType: "Node", Link: "supplies", Direction: "OUTBOUND", ToType: "Node", NodeWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "secretScore", Value: 99.0}}},
		},
	})
	if err != nil {
		t.Fatalf("MatchGraphMotifs auditor failed: %v", err)
	}
	if auditorRes.MatchCount != 1 {
		t.Fatalf("expected 1 motif match for risk_auditor, got %d", auditorRes.MatchCount)
	}
}
