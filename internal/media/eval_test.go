package media

import (
	"math"
	"testing"
)

func TestMediaEvalScoringSingleAndSubgraphRowAlignment(t *testing.T) {
	// 1. SINGLE mode with numeric tolerance
	singleSuite := ExtractionEvalSuite{
		ExtractionMode:   ExtractionModeSingle,
		NumericTolerance: 0.05,
	}
	ecSingle := ExtractionEvalCase{
		ID:         "mevc_1",
		Name:       "invoice_header",
		DocumentID: "mdoc_1",
		ExpectedFields: map[string]any{
			"invoiceNo": "INV-1001",
			"total":     1250.50,
			"currency":  "USD",
		},
	}
	sc1 := ScoreExtractionCase(singleSuite, ecSingle, "gpt-4o", "v1", map[string]any{
		"invoiceNo": "INV-1001",
		"total":     1250.53, // within 0.05 tolerance
		"currency":  "USD",
	}, nil)
	if sc1.OverallF1 != 1.0 || sc1.MatchedFields != 3 {
		t.Fatalf("expected perfect F1=1.0 within tolerance, got %+v", sc1)
	}

	// 2. SUBGRAPH mode with maximum-weight bipartite row alignment (reordered child rows!)
	subSuite := ExtractionEvalSuite{
		ExtractionMode:   ExtractionModeSubgraph,
		NumericTolerance: 0.01,
	}
	ecSub := ExtractionEvalCase{
		ID:         "mevc_2",
		Name:       "po_lines",
		DocumentID: "mdoc_2",
		ExpectedFields: map[string]any{
			"poNumber": "PO-900",
			"vendor":   "AeroSupply",
		},
		ExpectedChildren: []ExpectedChildRecord{
			{RelationName: "lines", TargetActionType: "addLine", Fields: map[string]any{"sku": "P-1", "qty": 4, "price": 100.0}},
			{RelationName: "lines", TargetActionType: "addLine", Fields: map[string]any{"sku": "P-2", "qty": 2, "price": 50.0}},
		},
	}
	predSub := &SubgraphExtractionPayload{
		RootStepID: "root",
		Children: []ExtractedChildRecord{
			// Intentionally reversed order to verify bipartite matching!
			{RelationName: "lines", StepID: "line_1", TargetActionType: "addLine", Fields: map[string]any{"sku": "P-2", "qty": 2, "price": 50.0}},
			{RelationName: "lines", StepID: "line_2", TargetActionType: "addLine", Fields: map[string]any{"sku": "P-1", "qty": 4, "price": 100.0}},
		},
	}
	sc2 := ScoreExtractionCase(subSuite, ecSub, "gpt-4o", "v1", map[string]any{
		"poNumber": "PO-900",
		"vendor":   "AeroSupply",
	}, predSub)
	if sc2.ChildF1 != 1.0 || sc2.OverallF1 != 1.0 || sc2.MatchedRows != 2 {
		t.Fatalf("expected perfect SUBGRAPH alignment F1=1.0, got %+v", sc2)
	}

	// 3. SUBGRAPH business-key alignment detects partial field mismatch
	keyedSuite := ExtractionEvalSuite{
		ExtractionMode:   ExtractionModeSubgraph,
		NumericTolerance: 0.01,
		ChildMatchKeys:   map[string][]string{"lines": {"sku"}},
	}
	predPartial := &SubgraphExtractionPayload{
		RootStepID: "root",
		Children: []ExtractedChildRecord{
			{RelationName: "lines", StepID: "line_1", TargetActionType: "addLine", Fields: map[string]any{"sku": "P-1", "qty": 4, "price": 100.0}},
			{RelationName: "lines", StepID: "line_2", TargetActionType: "addLine", Fields: map[string]any{"sku": "P-2", "qty": 99, "price": 50.0}}, // wrong qty
		},
	}
	sc3 := ScoreExtractionCase(keyedSuite, ecSub, "gpt-4o", "v1", map[string]any{
		"poNumber": "PO-900",
		"vendor":   "AeroSupply",
	}, predPartial)
	if sc3.ChildF1 >= 1.0 || sc3.ChildF1 <= 0.5 {
		t.Fatalf("expected partial child F1 between 0.5 and 1.0, got %.4f (%+v)", sc3.ChildF1, sc3)
	}
	if math.Abs(sc3.OverallF1-(0.5*sc3.RootF1+0.5*sc3.ChildF1)) > 0.001 {
		t.Fatalf("unexpected combined overall F1: %+v", sc3)
	}
}
