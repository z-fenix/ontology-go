package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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

// A draft is committed as one action batch, which also holds the root action.
func TestSubgraphExtractionKeepsRowsWithinOneActionBatch(t *testing.T) {
	const batchLimit = MaxSubgraphChildRows + 1
	ont := buildSubgraphTestOntology()
	doc := &Document{ID: "doc_po_long", Filename: "long-order.md", ContentType: "text/markdown", FileExt: ".md"}
	blueprint := &SubgraphBlueprint{
		RootStepID: "root",
		ChildExtractions: []SubgraphChildSpec{{
			StepPrefix:       "line",
			RelationName:     "lines",
			TargetObjectType: "POLineItem",
			TargetActionType: "addPOLine",
			ParentBindings:   map[string]string{"poId": "{{$batch.root}}"},
		}},
	}
	chunksWithRows := func(n int) []ChunkRecord {
		var sb strings.Builder
		sb.WriteString("| lineId | sku | amount |\n| --- | --- | --- |\n")
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&sb, "| LN-%d | SKU-%d | %d.0 |\n", i, i, i)
		}
		return []ChunkRecord{
			{ChunkIndex: 0, PageNumber: 1, SourceLocator: "Header", Content: "poId: PO-1\nvendor: AeroParts Inc\ntotalAmount: 10.0"},
			{ChunkIndex: 1, PageNumber: 1, SourceLocator: "Lines", Content: sb.String()},
		}
	}

	live := func(t *testing.T, rows int) *VisionExtractionOutput {
		t.Helper()
		children := make([]map[string]any, rows)
		for i := range children {
			children[i] = map[string]any{
				"targetActionType": "addPOLine",
				"fields":           map[string]any{"lineId": fmt.Sprintf("LN-%d", i+1), "sku": "S", "amount": 1.0},
			}
		}
		reply, _ := json.Marshal(map[string]any{
			"fields":   map[string]any{"poId": "PO-1", "vendor": "AeroParts Inc", "totalAmount": 10.0},
			"children": children,
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": string(reply)}}},
			})
		}))
		defer srv.Close()
		v := &VisionExtractor{Provider: "openai", BaseURL: srv.URL, APIKeyRef: "k", Model: "m", HTTP: srv.Client()}
		out, err := v.ExtractSubgraph(context.Background(), ont, doc, chunksWithRows(1), nil, ExtractDraftRequest{
			TargetObjectType: "PurchaseOrder", TargetActionType: "createPO", ExtractionMode: ExtractionModeSubgraph,
			SubgraphBlueprint: blueprint, ProviderMode: VisionModeLive,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	replay := func(t *testing.T, rows int) *VisionExtractionOutput {
		t.Helper()
		out, err := (&VisionExtractor{}).ExtractSubgraph(context.Background(), ont, doc, chunksWithRows(rows), nil, ExtractDraftRequest{
			TargetObjectType: "PurchaseOrder", TargetActionType: "createPO", ExtractionMode: ExtractionModeSubgraph,
			SubgraphBlueprint: blueprint, ProviderMode: VisionModeReplay,
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	for name, extract := range map[string]func(*testing.T, int) *VisionExtractionOutput{"replay": replay, "live": live} {
		t.Run(name, func(t *testing.T) {
			full := extract(t, batchLimit-1)
			if got := len(full.SubgraphPayload.Children); got != batchLimit-1 || len(full.Warnings) != 0 {
				t.Fatalf("%d rows: kept %d with warnings %q, want all rows and no warning", batchLimit-1, got, full.Warnings)
			}
			for _, rows := range []int{batchLimit, batchLimit + 20} {
				out := extract(t, rows)
				if got := len(out.SubgraphPayload.Children) + 1; got > batchLimit {
					t.Errorf("%d rows: the draft needs %d actions, a batch holds %d", rows, got, batchLimit)
				}
				// The warning also keeps a pipeline from committing the shortened draft by itself.
				if !strings.Contains(strings.Join(out.Warnings, "\n"), strconv.Itoa(rows)) {
					t.Errorf("%d rows: warnings = %q, want one that names the %d rows found", rows, out.Warnings, rows)
				}
			}
		})
	}
}
