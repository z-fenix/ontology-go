package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestWorkshopQuiverCardValidationVW015(t *testing.T) {
	baseFS := func(appYAML string) fstest.MapFS {
		return fstest.MapFS{
			"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: qcard_test\n  displayName: Quiver Card Test\n")},
			"interfaces/tracked.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: TrackedItem
    properties:
      status: { type: string }
`)},
			"objects/wo.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    implements: [TrackedItem]
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string }
      cost: { type: double }
`)},
			"views/app.yaml": &fstest.MapFile{Data: []byte(appYAML)},
		}
	}

	t.Run("valid board-backed and inline quiver_card with parameterBindings and onChartClick", func(t *testing.T) {
		fs := baseFS(`workshopApps:
  - apiName: opsConsole
    displayName: Ops Console
    variables:
      - name: orders
        kind: objectSet
        objectType: WorkOrder
      - name: selectedStatus
        kind: scalar
        defaultValue: ""
    widgets:
      - id: q_board_embed
        kind: quiver_card
        title: Saved Quiver Card
        quiverCard:
          boardId: qvb_ops_123
          cardId: card_cost_by_status
          parameterBindings:
            status: "{{vars.selectedStatus}}"
            sourceSet: orders
        events:
          onChartClick:
            - kind: setVariable
              targetVariable: selectedStatus
              value: "{{clicked.key}}"
      - id: q_inline_iface
        kind: quiver_card
        title: Polymorphic Status Breakdown
        quiverCard:
          cardKind: aggregate_chart
          interfaceType: TrackedItem
          chartType: bar
          groupBy: status
          metricOp: count
`)
		files, diags := spec.LoadFS(fs, "mem")
		if diags.HasErrors(false) {
			t.Fatalf("LoadFS: %v", diags)
		}
		ont, cdiags := spec.Compile(files)
		if cdiags.HasErrors(false) {
			t.Fatalf("unexpected compile errors: %v", cdiags)
		}
		if ont.WorkshopApps["opsConsole"] == nil || len(ont.WorkshopApps["opsConsole"].Widgets) != 2 {
			t.Fatalf("expected 2 widgets in opsConsole, got %+v", ont.WorkshopApps["opsConsole"])
		}
	})

	t.Run("rejects undeclared parameterBinding variable and unknown inline property with VW015", func(t *testing.T) {
		fs := baseFS(`workshopApps:
  - apiName: badConsole
    variables:
      - name: orders
        kind: objectSet
        objectType: WorkOrder
    widgets:
      - id: bad_qcard
        kind: quiver_card
        quiverCard:
          cardKind: aggregate_chart
          objectType: WorkOrder
          groupBy: nonexistentField
          parameterBindings:
            region: missingVar
`)
		files, _ := spec.LoadFS(fs, "mem")
		_, cdiags := spec.Compile(files)
		hasVW015 := 0
		for _, d := range cdiags {
			if d.Code == "VW015" {
				hasVW015++
			}
		}
		if hasVW015 < 2 {
			t.Fatalf("expected >= 2 VW015 diagnostics (groupBy + parameterBindings), got %d: %v", hasVW015, cdiags)
		}
	})
}
