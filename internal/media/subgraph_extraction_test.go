package media

import (
	"context"
	"errors"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func buildSubgraphTestOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "procurement",
		ObjectTypes: map[string]*spec.ObjectType{
			"PurchaseOrder": {APIName: "PurchaseOrder", DisplayName: "Purchase Order", PrimaryKey: "poId"},
			"POLineItem":    {APIName: "POLineItem", DisplayName: "PO Line Item", PrimaryKey: "lineId"},
		},
		ActionTypes: map[string]*spec.ActionType{
			"createPO": {
				APIName:     "createPO",
				DisplayName: "Create PO",
				ParamOrder:  []string{"poId", "vendor", "totalAmount"},
				Parameters: map[string]*spec.ActionParam{
					"poId":        {APIName: "poId", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
					"vendor":      {APIName: "vendor", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
					"totalAmount": {APIName: "totalAmount", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDouble}, Required: true},
				},
			},
			"addPOLine": {
				APIName:     "addPOLine",
				DisplayName: "Add PO Line",
				ParamOrder:  []string{"lineId", "poId", "sku", "amount"},
				Parameters: map[string]*spec.ActionParam{
					"lineId": {APIName: "lineId", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
					"poId":   {APIName: "poId", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
					"sku":    {APIName: "sku", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
					"amount": {APIName: "amount", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDouble}, Required: true},
				},
			},
		},
	}
}

func TestValidateSubgraphBlueprintAndReplayExtractionWithRowBBoxes(t *testing.T) {
	ont := buildSubgraphTestOntology()

	// Invalid blueprint (empty childExtractions) -> 400 INVALID_SUBGRAPH_BLUEPRINT.
	if _, err := ValidateSubgraphBlueprint(ont, &SubgraphBlueprint{}); err == nil {
		t.Fatalf("expected error for empty childExtractions")
	}

	// Invalid blueprint (unknown child actionType) -> 400.
	if _, err := ValidateSubgraphBlueprint(ont, &SubgraphBlueprint{
		RootStepID: "root",
		ChildExtractions: []SubgraphChildSpec{{
			TargetActionType: "missingAction",
			ParentBindings:   map[string]string{"poId": "{{$batch.root}}"},
		}},
	}); err == nil {
		t.Fatalf("expected error for unknown child targetActionType")
	}

	// Valid blueprint.
	bp, err := ValidateSubgraphBlueprint(ont, &SubgraphBlueprint{
		RootStepID: "root",
		ChildExtractions: []SubgraphChildSpec{{
			StepPrefix:       "line",
			RelationName:     "lines",
			TargetObjectType: "POLineItem",
			TargetActionType: "addPOLine",
			ParentBindings:   map[string]string{"poId": "{{$batch.root}}"},
		}},
	})
	if err != nil {
		t.Fatalf("valid blueprint rejected: %v", err)
	}

	doc := &Document{
		ID:          "doc_po_1",
		Filename:    "purchase-order-9001.pdf",
		ContentType: "application/pdf",
		FileExt:     ".pdf",
	}
	chunks := []ChunkRecord{
		{
			ChunkIndex:    0,
			PageNumber:    1,
			SourceLocator: "Header",
			Content:       "poId: PO-9001\nvendor: AeroParts Inc\ntotalAmount: 1250.50",
		},
		{
			ChunkIndex:    1,
			PageNumber:    2,
			SourceLocator: "Line Items Table",
			Content:       "| lineId | sku | amount |\n| --- | --- | --- |\n| LN-1 | BOLT-M8 | 500.50 |\n| LN-2 | VALVE-A1 | 750.00 |",
		},
	}

	// Live mode without Vision LLM key MUST fail closed (503).
	extNoKey := &VisionExtractor{}
	_, liveErr := extNoKey.ExtractSubgraph(context.Background(), ont, doc, chunks, nil, ExtractDraftRequest{
		TargetObjectType:  "PurchaseOrder",
		TargetActionType:  "createPO",
		ExtractionMode:    ExtractionModeSubgraph,
		SubgraphBlueprint: bp,
		ProviderMode:      "live",
	})
	if liveErr == nil {
		t.Fatalf("expected live mode without provider key to fail closed")
	}
	var ae *apperr.Error
	if !errors.As(liveErr, &ae) || ae.HTTPStatus != 503 {
		t.Fatalf("expected 503 apperr, got %T %v", liveErr, liveErr)
	}

	// Deterministic replay extracts root fields + 2 child table rows with normalized PDF bboxes and {{$batch.root}} binding.
	res, err := extNoKey.ExtractSubgraph(context.Background(), ont, doc, chunks, nil, ExtractDraftRequest{
		TargetObjectType:  "PurchaseOrder",
		TargetActionType:  "createPO",
		ExtractionMode:    ExtractionModeSubgraph,
		SubgraphBlueprint: bp,
		ProviderMode:      "replay",
	})
	if err != nil {
		t.Fatalf("replay ExtractSubgraph failed: %v", err)
	}
	if res.Fields["poId"] != "PO-9001" || res.Fields["vendor"] != "AeroParts Inc" {
		t.Fatalf("unexpected root fields: %+v", res.Fields)
	}
	if res.SubgraphPayload == nil || len(res.SubgraphPayload.Children) != 2 {
		t.Fatalf("expected 2 child rows in SubgraphPayload, got %+v", res.SubgraphPayload)
	}
	for i, child := range res.SubgraphPayload.Children {
		if child.Fields["poId"] != "{{$batch.root}}" {
			t.Fatalf("child[%d] missing {{$batch.root}} parent binding: %+v", i, child.Fields)
		}
		if len(child.RowBBoxes) == 0 {
			t.Fatalf("child[%d] missing normalized PDF row bboxes", i)
		}
		b := child.RowBBoxes[0]
		if b.Page < 1 || b.X < 0 || b.Y < 0 || b.W <= 0 || b.H <= 0 || b.X+b.W > 1.01 || b.Y+b.H > 1.01 {
			t.Fatalf("child[%d] invalid normalized bbox: %+v", i, b)
		}
	}
	if len(res.ChildCitationBBoxes) != 2 {
		t.Fatalf("expected 2 ChildCitationBBoxEntries, got %d", len(res.ChildCitationBBoxes))
	}
	if ComputeSubgraphMinConfidence(res.Citations, res.SubgraphPayload) <= 0 {
		t.Fatalf("expected positive subgraph min confidence")
	}
}
