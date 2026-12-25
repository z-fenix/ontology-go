package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestAdvancedHealthChecksHC005AndSchemaValidation(t *testing.T) {
	validFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: health_demo
  displayName: Health Demo
  connectors:
    erp_db: { kind: postgres }
`)},
		"shared-properties.yaml": {Data: []byte(`
sharedProperties:
  - apiName: unitPrice
    displayName: Unit Price
    type: double
`)},
		"object-types/item.yaml": {Data: []byte(`
objectType:
  apiName: Item
  displayName: Item
  primaryKey: itemId
  titleProperty: name
  properties:
    itemId: { type: string, required: true }
    name: { type: string, required: true }
    qty: { type: integer, required: true }
    price: { sharedProperty: unitPrice, required: true }
    status: { type: string, required: true }
  datasource:
    connector: erp_db
    table: public.raw_items
    transformSql: "SELECT raw_id AS item_id, raw_name AS name, raw_qty AS qty, raw_price AS price, raw_status AS status FROM public.raw_items"
  stateMachine:
    property: status
    initial: DRAFT
    terminalStates: [ARCHIVED]
    transitions:
      - from: DRAFT
        to: ACTIVE
        allowedActions: [activateItem]
      - from: ACTIVE
        to: ARCHIVED
        allowedActions: [archiveItem]
  healthChecks:
    volumeDrift:
      maxDropPercent: 25
      maxSpikePercent: 200
      windowRuns: 7
      minBaselineRows: 10
      onFailure: BLOCK_DOWNSTREAM
    numericBounds:
      - name: price_positive
        property: price
        min: 0
        max: 100000
        maxOutlierRatio: 0.01
        severity: CRITICAL
        onFailure: BLOCK_DOWNSTREAM
    distribution:
      - name: qty_bounds
        property: qty
        min: 0
        maxOutlierRatio: 0
        severity: WARNING
        onFailure: ALERT_ONLY
    customPredicate:
      - name: active_has_stock
        where:
          or:
            - not:
                eq: { field: status, value: ACTIVE }
            - gt: { field: qty, value: 0 }
        maxViolationRatio: 0
        severity: CRITICAL
        onFailure: BLOCK_DOWNSTREAM
`)},
		"action-types/activate.yaml": {Data: []byte(`
actionType:
  apiName: activateItem
  displayName: Activate Item
  parameters:
    item: { type: "objectRef<Item>", required: true }
    newName: { type: string, required: false }
  rules:
    - modifyObject:
        object: "{{item}}"
        set:
          status: ACTIVE
          name: "{{newName}}"
`)},
		"action-types/archive.yaml": {Data: []byte(`
actionType:
  apiName: archiveItem
  displayName: Archive Item
  parameters:
    item: { type: "objectRef<Item>", required: true }
  rules:
    - modifyObject:
        object: "{{item}}"
        set:
          status: ARCHIVED
`)},
	}

	validFiles, ldiags := spec.LoadFS(validFS, "health_demo")
	if ldiags.HasErrors(false) {
		t.Fatalf("LoadFS valid: %+v", ldiags)
	}
	validator, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := validator.Check(validFiles); sdiags.HasErrors(false) {
		t.Fatalf("schema errors on valid HC005 files: %+v", sdiags)
	}

	ont, diags := spec.Compile(validFiles)
	if diags.HasErrors(false) {
		t.Fatalf("compile errors on valid HC005 files: %+v", diags)
	}
	ot := ont.ObjectTypes["Item"]
	if ot.HealthChecks == nil || ot.HealthChecks.VolumeDrift == nil {
		t.Fatalf("expected volumeDrift on Item")
	}
	if ot.HealthChecks.VolumeDrift.Severity != spec.HealthSeverityCritical {
		t.Fatalf("BLOCK_DOWNSTREAM volumeDrift should default severity to CRITICAL, got %q", ot.HealthChecks.VolumeDrift.Severity)
	}
	if len(ot.HealthChecks.NumericBounds) != 1 || len(ot.HealthChecks.Distribution) != 1 || len(ot.HealthChecks.CustomPredicate) != 1 {
		t.Fatalf("unexpected advanced healthChecks counts: %+v", ot.HealthChecks)
	}

	// Verify static property-level lineage covers transformSql column projections, shared_prop,
	// stateMachine actionWrite, actionParam, and asset granularity projection.
	g := ont.Lineage
	nodeByID := map[string]spec.LineageNode{}
	for _, n := range g.Nodes {
		nodeByID[n.ID] = n
	}
	for _, want := range []string{
		"column:erp_db.public.raw_items.raw_price",
		"shared_prop:unitPrice",
		"prop:Item.price",
		"actionParam:activateItem.newName",
		"actionWrite:activateItem.Item.status",
		"actionWrite:activateItem.Item.name",
	} {
		if _, ok := nodeByID[want]; !ok {
			t.Fatalf("missing expected property-level lineage node %q", want)
		}
	}
	if nodeByID["prop:Item.status"].Metadata["stateMachine"] != "true" {
		t.Fatalf("expected stateMachine=true metadata on prop:Item.status, got %+v", nodeByID["prop:Item.status"].Metadata)
	}

	// Legacy ds: alias resolves cleanly in Subgraph.
	sub := g.Subgraph("ds:erp_db.public.raw_items.raw_price", "downstream", 3)
	if len(sub.Nodes) < 2 {
		t.Fatalf("expected legacy ds: alias to resolve downstream nodes, got %+v", sub.Nodes)
	}

	// ProjectGranularity("asset") strips property-level nodes while retaining coarse asset connectivity.
	assetGraph := g.ProjectGranularity("asset")
	for _, n := range assetGraph.Nodes {
		if spec.IsPropertyLevelKind(n.Kind) {
			t.Fatalf("asset granularity leaked property-level node %q (%s)", n.ID, n.Kind)
		}
	}

	// Single-node impact drill-down from L1 column reaches Item.price -> Item -> Action.
	imp := spec.AnalyzeImpactOnGraph(ont, ont, g, "column:erp_db.public.raw_items.raw_status", "property")
	if len(imp.SeedNodes) != 1 || imp.SeedNodes[0] != "column:erp_db.public.raw_items.raw_status" {
		t.Fatalf("unexpected seedNodes: %+v", imp.SeedNodes)
	}
	if len(imp.Impacted) == 0 {
		t.Fatalf("expected downstream impacted nodes from raw_status column")
	}

	// Invalid HC005 cases must all trigger HC005 diagnostics.
	invalidFS := fstest.MapFS{
		"ontology.yaml": validFS["ontology.yaml"],
		"object-types/bad.yaml": {Data: []byte(`
objectType:
  apiName: BadItem
  primaryKey: id
  properties:
    id: { type: string, required: true }
    title: { type: string }
    qty: { type: integer }
  healthChecks:
    volumeDrift:
      severity: WARNING
      onFailure: BLOCK_DOWNSTREAM
    numericBounds:
      - property: title
        min: 10
        max: 5
    customPredicate:
      - name: bad_pred
        where:
          unknownOp: { field: ghostField, value: 1 }
`)},
	}
	invalidFiles, _ := spec.LoadFS(invalidFS, "bad_health")
	_, badDiags := spec.Compile(invalidFiles)
	hc005Count := 0
	for _, d := range badDiags {
		if d.Code == "HC005" {
			hc005Count++
		}
	}
	if hc005Count < 4 {
		t.Fatalf("expected >= 4 HC005 diagnostics on invalid healthChecks, got %d (%+v)", hc005Count, badDiags)
	}
}
