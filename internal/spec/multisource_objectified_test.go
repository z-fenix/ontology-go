package spec

import (
	"testing"
)

func TestMultiDatasourceCompilationAndValidation(t *testing.T) {
	t.Run("valid multi-datasource with PRIMARY and ENRICHMENT and distinct priorities", func(t *testing.T) {
		ont, diags := compileMap(t, withOntology(map[string]string{
			"objects/machine.yaml": `objectType:
  apiName: Machine
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    status: string
    temperature: double
  datasources:
    - id: erp_primary
      connector: mro_db
      table: public.erp_machines
      primaryKeyColumn: machine_id
      lifecycle: PRIMARY
      priority: 100
      columnMapping:
        id: machine_id
        name: machine_name
        status: erp_status
    - id: iot_enrich
      connector: mro_db
      table: public.iot_telemetry
      primaryKeyColumn: dev_id
      lifecycle: ENRICHMENT
      priority: 50
      columnMapping:
        status: iot_status
        temperature: temp_c
`,
		}))
		if diags.HasErrors(false) {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		ot := ont.ObjectTypes["Machine"]
		if !ot.IsMultiDatasource() || len(ot.EffectiveDatasources()) != 2 {
			t.Fatalf("expected 2 effective datasources, got %+v", ot.EffectiveDatasources())
		}
		if ot.Properties["name"].Column != "name" {
			t.Fatalf("multi-datasource canonical PG column should be snake_case 'name', got %q", ot.Properties["name"].Column)
		}
		// Lineage should capture both source columns feeding status.
		var statusEdges int
		for _, e := range ont.Lineage.Edges {
			if e.To == "prop:Machine.status" && e.Relation == "INGESTS_TO" {
				statusEdges++
			}
		}
		if statusEdges != 2 {
			t.Fatalf("expected 2 INGESTS_TO lineage edges for Machine.status, got %d", statusEdges)
		}
	})

	t.Run("rejects equal-priority property overlap without MOST_RECENT_VALUE (OT026)", func(t *testing.T) {
		_, diags := compileMap(t, withOntology(map[string]string{
			"objects/machine.yaml": `objectType:
  apiName: Machine
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    status: string
  datasources:
    - id: src_a
      connector: mro_db
      table: public.a
      priority: 10
      columnMapping:
        id: id
        name: name
        status: status
    - id: src_b
      connector: mro_db
      table: public.b
      priority: 10
      columnMapping:
        status: status
`,
		}))
		if !hasCode(diags, "OT026") {
			t.Fatalf("expected OT026 for equal-priority property overlap, got %v", diags)
		}
	})

	t.Run("rejects datasources with no PRIMARY lifecycle and VIRTUAL multi-source (OT026)", func(t *testing.T) {
		_, diags := compileMap(t, withOntology(map[string]string{
			"objects/machine.yaml": `objectType:
  apiName: Machine
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
  datasources:
    - id: e1
      connector: mro_db
      table: public.e1
      lifecycle: ENRICHMENT
      mode: VIRTUAL
      columnMapping: { name: name }
    - id: e2
      connector: mro_db
      table: public.e2
      lifecycle: ENRICHMENT
      columnMapping: { id: id }
`,
		}))
		if !hasCode(diags, "OT026") {
			t.Fatalf("expected OT026, got %v", diags)
		}
	})
}

func TestObjectifiedLinkCompilationAndValidation(t *testing.T) {
	baseObjs := map[string]string{
		"objects/wo.yaml": `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    partCount:
      type: integer
      derived:
        aggregate:
          link: parts
          op: count
`,
		"objects/part.yaml": `objectType:
  apiName: Part
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
`,
		"objects/alloc.yaml": `objectType:
  apiName: WorkOrderPartAllocation
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    workOrderId: { type: string, required: true }
    partId: { type: string, required: true }
    quantity: integer
`,
	}

	t.Run("valid viaObjectType with addLink/updateLink and DerivedSources", func(t *testing.T) {
		files := withOntology(baseObjs)
		files["links/wo_parts.yaml"] = `linkTypes:
  - apiName: workOrderParts
    from: { objectType: WorkOrder, apiName: parts, cardinality: MANY }
    to: { objectType: Part, apiName: workOrders, cardinality: MANY }
    viaObjectType:
      objectType: WorkOrderPartAllocation
      fromProperty: workOrderId
      toProperty: partId
`
		files["actions/alloc.yaml"] = `actionTypes:
  - apiName: allocatePart
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      part: { type: objectRef<Part>, required: true }
      qty: { type: integer, required: true }
    rules:
      - addLink:
          linkType: workOrderParts
          from: "{{wo}}"
          to: "{{part}}"
          set:
            quantity: "{{qty}}"
`
		ont, diags := compileMap(t, files)
		if diags.HasErrors(false) {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		lt := ont.LinkTypes["workOrderParts"]
		if !lt.IsObjectified() || lt.ViaObjectType.ObjectType != "WorkOrderPartAllocation" {
			t.Fatalf("expected objectified link, got %+v", lt)
		}
		_, traversed := ont.DerivedSources("WorkOrder", "partCount")
		foundMid, foundTgt := false, false
		for _, typ := range traversed {
			if typ == "WorkOrderPartAllocation" {
				foundMid = true
			}
			if typ == "Part" {
				foundTgt = true
			}
		}
		if !foundMid || !foundTgt {
			t.Fatalf("expected DerivedSources to include both WorkOrderPartAllocation and Part, got %v", traversed)
		}
		foundEdge := false
		for _, e := range ont.Lineage.Edges {
			if e.From == "ot:WorkOrderPartAllocation" && e.To == "link:workOrderParts" && e.Relation == "BACKS_OBJECTIFIED_LINK" {
				foundEdge = true
			}
		}
		if !foundEdge {
			t.Fatalf("missing BACKS_OBJECTIFIED_LINK lineage edge")
		}
	})

	t.Run("rejects invalid viaObjectType declarations (LT009)", func(t *testing.T) {
		files := withOntology(baseObjs)
		files["links/bad.yaml"] = `linkTypes:
  - apiName: badVia
    from: { objectType: WorkOrder, apiName: parts, cardinality: MANY }
    to: { objectType: Part, apiName: workOrders, cardinality: MANY }
    viaObjectType:
      objectType: WorkOrderPartAllocation
      fromProperty: workOrderId
      toProperty: workOrderId
`
		_, diags := compileMap(t, files)
		if !hasCode(diags, "LT009") {
			t.Fatalf("expected LT009 when fromProperty == toProperty, got %v", diags)
		}
	})
}
