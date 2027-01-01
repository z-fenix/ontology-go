package spec_test

import (
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

func TestLLMLogicBlocksCompileAndFT011Validation(t *testing.T) {
	base := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: ops\n  displayName: Ops\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      priority: { type: integer }
`)},
		"functions.yaml": &fstest.MapFile{Data: []byte(`functionTypes:
  - apiName: baseScore
    displayName: Base Score
    parameters:
      level: { type: integer, required: true }
    output: integer
    expression: "params.level * 2"
  - apiName: triagePipeline
    displayName: Triage Pipeline
    kind: llm
    parameters:
      minPriority: { type: integer, required: true }
    output:
      type: struct
      fields:
        severity: { type: string, required: true }
        count: { type: integer, required: true }
    llm:
      blocks:
        - id: openOrders
          kind: query_objects
          objectType: WorkOrder
          limit: 20
        - id: countOrders
          kind: cel_compute
          dependsOn: [openOrders]
          expression: "size(blocks.openOrders)"
        - id: scoreRef
          kind: call_function
          functionType: baseScore
          arguments:
            level: "{{params.minPriority}}"
        - id: severityBand
          kind: conditional
          condition: "blocks.countOrders > 0"
          then: "HIGH"
          else: "LOW"
        - id: finalSummary
          kind: llm_structured
          dependsOn: [countOrders, scoreRef, severityBand]
          prompt:
            template: "Summarize {{blocks.countOrders}} orders at {{blocks.severityBand}}"
      resultBlock: finalSummary
      replayFixtures:
        - blockOutputs:
            finalSummary:
              severity: "HIGH"
              count: 2
`)},
		"function-tests.yaml": &fstest.MapFile{Data: []byte(`functionTests:
  - apiName: triageBlockContract
    functionType: triagePipeline
    inputs:
      minPriority: 3
    mockObjects:
      WorkOrder:
        - { id: "WO-1", title: "Hydraulic Leak", priority: 5 }
    mockBlockOutputs:
      scoreRef: 6
      finalSummary:
        severity: "HIGH"
        count: 1
    expect:
      output:
        severity: "HIGH"
        count: 1
      blockOutputs:
        countOrders: 1
        severityBand: "HIGH"
`)},
	}

	files, diags := spec.LoadFS(base, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %s", diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %s", cdiags)
	}
	ft := ont.FunctionTypes["triagePipeline"]
	if ft == nil || ft.LLM == nil || len(ft.LLM.Blocks) != 5 {
		t.Fatalf("expected 5 compiled blocks, got %+v", ft)
	}
	ordered, err := spec.TopologicalOrderLogicBlocks(ft.LLM.Blocks)
	if err != nil || len(ordered) != 5 {
		t.Fatalf("TopologicalOrderLogicBlocks failed: %v", err)
	}
	if ont.FunctionTests["triageBlockContract"] == nil || len(ont.FunctionTests["triageBlockContract"].Expect.BlockOutputs) != 2 {
		t.Fatalf("expected FT010 blockOutputs assertions, got %+v", ont.FunctionTests["triageBlockContract"])
	}

	// Cycle in llm.blocks must emit FT011 error.
	bad := fstest.MapFS{
		"ontology.yaml": base["ontology.yaml"],
		"objects.yaml":  base["objects.yaml"],
		"functions.yaml": &fstest.MapFile{Data: []byte(`functionTypes:
  - apiName: cyclicLogic
    kind: llm
    output: string
    llm:
      blocks:
        - id: stepA
          kind: cel_compute
          dependsOn: [stepB]
          expression: "1 + 1"
        - id: stepB
          kind: cel_compute
          dependsOn: [stepA]
          expression: "2 + 2"
`)},
	}
	badFiles, _ := spec.LoadFS(bad, ".")
	_, badDiags := spec.Compile(badFiles)
	foundFT011 := false
	for _, d := range badDiags {
		if d.Code == "FT011" {
			foundFT011 = true
			break
		}
	}
	if !foundFT011 {
		t.Fatalf("expected FT011 cycle error, got: %s", badDiags)
	}
}
