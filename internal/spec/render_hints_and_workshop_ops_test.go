package spec_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestRenderHintsAndWorkshopLiveBulkInlineCompile(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_demo
  displayName: Ops Demo
`)},
		"shared.yaml": {Data: []byte(`
sharedProperties:
  - apiName: estimatedCost
    type: double
    renderHints:
      format: currency
      currencyCode: CNY
      precision: 2
      thousandsSeparator: true
      conditionalFormatting:
        - op: gte
          value: 10000
          tone: danger
          bold: true
          badgeText: High Cost
`)},
		"objects.yaml": {Data: []byte(`
objectType:
  apiName: WorkTicket
  primaryKey: ticketId
  titleProperty: title
  properties:
    ticketId: { type: string, required: true }
    title: { type: string, required: true }
    status:
      type: string
      required: true
      renderHints:
        format: badge
        conditionalFormatting:
          - op: eq
            value: BLOCKED
            tone: danger
            bold: true
          - op: in
            value: [OPEN, IN_PROGRESS]
            tone: info
          - op: eq
            value: DONE
            tone: success
    cost:
      sharedProperty: estimatedCost
    priorityScore:
      type: integer
      renderHints:
        format: number
        unit: pts
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: updateTicketStatus
    displayName: Update Ticket Status
    parameters:
      ticket: { type: "objectRef<WorkTicket>", required: true }
      newStatus: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            status: "{{newStatus}}"
  - apiName: setTicketPriority
    displayName: Set Ticket Priority
    parameters:
      ticket: { type: "objectRef<WorkTicket>", required: true }
      score: { type: integer, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            priorityScore: "{{score}}"
`)},
		"views.yaml": {Data: []byte(`
workshopApp:
  apiName: ticketCommandCenter
  displayName: Ticket Command Center
  variables:
    - name: tickets
      kind: objectSet
      objectType: WorkTicket
      live: true
      debounceMs: 600
    - name: selectedTicket
      kind: selectedObject
      objectType: WorkTicket
  widgets:
    - id: ticketTable
      kind: object_table
      inputVariable: tickets
      outputVariable: selectedTicket
      columns: [ticketId, title, status, cost, priorityScore]
      multiSelect: true
      bulkActions:
        - id: closeSelected
          label: Close Selected
          actionType: updateTicketStatus
          objectParam: ticket
          atomic: true
          variant: primary
          paramBindings:
            newStatus: "'DONE'"
      inlineEdit:
        - property: status
          actionType: updateTicketStatus
          objectParam: ticket
          valueParam: newStatus
        - property: priorityScore
          actionType: setTicketPriority
          objectParam: ticket
          valueParam: score
`)},
	}

	files, ld := spec.LoadFS(fsys, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load failed: %v", ld)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := v.Check(files); sdiags.HasErrors(false) {
		t.Fatalf("schema validation failed: %v", sdiags)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile failed: %v", cd)
	}

	ot := ont.ObjectTypes["WorkTicket"]
	if ot.Properties["cost"].RenderHints == nil || ot.Properties["cost"].RenderHints.CurrencyCode != "CNY" {
		t.Fatalf("expected cost to inherit sharedProperty renderHints, got %+v", ot.Properties["cost"].RenderHints)
	}
	if ot.Properties["status"].RenderHints == nil || len(ot.Properties["status"].RenderHints.ConditionalFormatting) != 3 {
		t.Fatalf("expected 3 conditionalFormatting rules on status, got %+v", ot.Properties["status"].RenderHints)
	}
	app := ont.WorkshopApps["ticketCommandCenter"]
	if !app.Variables[0].Live || app.Variables[0].DebounceMs != 600 {
		t.Fatalf("expected live=true debounceMs=600, got %+v", app.Variables[0])
	}
	w := app.Widgets[0]
	if !w.MultiSelect || len(w.BulkActions) != 1 || len(w.InlineEdit) != 2 {
		t.Fatalf("expected multiSelect + 1 bulkAction + 2 inlineEdit, got %+v", w)
	}
}

func TestRenderHintsAndWorkshopOpsValidationErrors(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: bad_ops\n")},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Asset
    primaryKey: assetId
    titleProperty: name
    properties:
      assetId: { type: string, required: true }
      name:
        type: string
        required: true
        renderHints:
          format: currency
          precision: 12
          conditionalFormatting:
            - op: invalidOp
              tone: rainbow
            - op: in
              tone: danger
              value: notAnArray
      computedLabel:
        type: string
        derived:
          expr: { op: concat, args: [{ property: assetId }, { literal: "-x" }] }
  - apiName: Other
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: editOther
    parameters:
      other: { type: "objectRef<Other>", required: true }
      val: { type: string, required: true }
    rules:
      - modifyObject: { object: "{{other}}", set: { id: "{{val}}" } }
  - apiName: editAsset
    parameters:
      asset: { type: "objectRef<Asset>", required: true }
      val: { type: string, required: true }
    rules:
      - modifyObject: { object: "{{asset}}", set: { name: "{{val}}" } }
`)},
		"views.yaml": {Data: []byte(`
workshopApp:
  apiName: badApp
  variables:
    - name: assets
      kind: objectSet
      objectType: Asset
      live: true
      debounceMs: 10
    - name: statusFilter
      kind: scalar
      live: true
  widgets:
    - id: tbl
      kind: object_table
      inputVariable: assets
      bulkActions:
        - id: b1
          label: Wrong Target
          actionType: editOther
          objectParam: other
      inlineEdit:
        - property: assetId
          actionType: editAsset
          objectParam: asset
          valueParam: val
        - property: computedLabel
          actionType: editAsset
          objectParam: asset
          valueParam: val
        - property: name
          actionType: editAsset
          objectParam: asset
          valueParam: missingParam
`)},
	}

	files, ld := spec.LoadFS(fsys, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load failed: %v", ld)
	}
	_, diags := spec.Compile(files)
	var ot037Count, vw011Count int
	var msgs []string
	for _, d := range diags {
		msgs = append(msgs, d.Code+": "+d.Message)
		if d.Code == "OT037" {
			ot037Count++
		}
		if d.Code == "VW011" {
			vw011Count++
		}
	}
	if ot037Count < 4 {
		t.Fatalf("expected >= 4 OT037 errors, got %d (%s)", ot037Count, strings.Join(msgs, "; "))
	}
	if vw011Count < 6 {
		t.Fatalf("expected >= 6 VW011 errors, got %d (%s)", vw011Count, strings.Join(msgs, "; "))
	}
}
