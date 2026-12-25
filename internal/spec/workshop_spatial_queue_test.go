package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestWorkshopSpatialMapAndOperationalQueueVW014(t *testing.T) {
	baseFiles := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: ops_demo
  displayName: Ops Demo
`,
		"object-types/hub.yaml": `
objectType:
  apiName: Hub
  displayName: Hub
  primaryKey: hubId
  titleProperty: name
  properties:
    hubId: { type: string, required: true }
    name: { type: string, required: true }
    location: { type: geopoint }
    zone: { type: geoshape }
    status: { type: string }
`,
		"object-types/ticket.yaml": `
objectType:
  apiName: Ticket
  displayName: Ticket
  primaryKey: ticketId
  titleProperty: title
  properties:
    ticketId: { type: string, required: true }
    title: { type: string, required: true }
    priority: { type: integer }
    dueAt: { type: timestamp }
    assignee: { type: string }
    status: { type: string }
`,
		"action-types/triage.yaml": `
actionTypes:
  - apiName: assignTicket
    displayName: Assign Ticket
    parameters:
      ticket: { type: objectRef<Ticket>, required: true }
      owner: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            assignee: "{{owner}}"
  - apiName: closeTicket
    displayName: Close Ticket
    parameters:
      ticket: { type: objectRef<Ticket>, required: true }
      status: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            status: "{{status}}"
`,
	}

	compileWithView := func(viewYAML string) (*spec.CompiledOntology, spec.Diagnostics) {
		fsys := fstest.MapFS{}
		for k, v := range baseFiles {
			fsys[k] = &fstest.MapFile{Data: []byte(v)}
		}
		fsys["views/ops-app.yaml"] = &fstest.MapFile{Data: []byte(viewYAML)}
		files, loadDiags := spec.LoadFS(fsys, ".")
		if loadDiags.HasErrors(false) {
			t.Fatalf("LoadFS: %+v", loadDiags)
		}
		ont, diags := spec.Compile(files)
		v, vErr := schemacheck.New()
		if vErr != nil {
			t.Fatalf("schemacheck.New: %v", vErr)
		}
		if schemaDiags := v.Check(files); len(schemaDiags) > 0 {
			diags = append(diags, schemaDiags...)
		}
		return ont, diags
	}

	t.Run("valid spatial_map and operational_queue compile with lineage", func(t *testing.T) {
		ont, diags := compileWithView(`
workshopApp:
  apiName: opsTower
  displayName: Ops Tower
  variables:
    - { name: hubs, kind: objectSet, objectType: Hub }
    - { name: tickets, kind: objectSet, objectType: Ticket }
    - { name: selectedTicket, kind: selectedObject, objectType: Ticket }
  widgets:
    - id: geoBoard
      kind: spatial_map
      title: Spatial Map
      geofenceTargetVariable: hubs
      layers:
        - id: hubZones
          inputVariable: hubs
          geoProperty: zone
          colorProperty: status
          opacity: 0.3
        - id: hubPoints
          inputVariable: hubs
          geoProperty: location
          color: "#2563eb"
    - id: triageQueue
      kind: operational_queue
      title: Triage Queue
      inputVariable: tickets
      outputVariable: selectedTicket
      queue:
        priorityProperty: priority
        slaDueProperty: dueAt
        assigneeProperty: assignee
        statusProperty: status
        atRiskMinutes: 120
        completedValues: [CLOSED]
        claimAction:
          actionType: assignTicket
          objectParam: ticket
          assigneeParam: owner
        reassignAction:
          actionType: assignTicket
          objectParam: ticket
          assigneeParam: owner
        resolveAction:
          actionType: closeTicket
          objectParam: ticket
          paramBindings:
            status: CLOSED
`)
		if diags.HasErrors(false) {
			t.Fatalf("unexpected compile errors: %+v", diags)
		}
		if ont.Lineage == nil {
			t.Fatalf("expected lineage graph")
		}
		edgeFound := func(from, to, rel string) bool {
			for _, e := range ont.Lineage.Edges {
				if e.From == from && e.To == to && e.Relation == rel {
					return true
				}
			}
			return false
		}
		if !edgeFound("prop:Hub.zone", "widget:opsTower.geoBoard", "WIDGET_BINDS_PROP") {
			t.Fatalf("expected prop:Hub.zone -> widget:opsTower.geoBoard lineage edge")
		}
		if !edgeFound("prop:Ticket.dueAt", "widget:opsTower.triageQueue", "WIDGET_BINDS_PROP") {
			t.Fatalf("expected prop:Ticket.dueAt -> widget:opsTower.triageQueue lineage edge")
		}
		if !edgeFound("action:assignTicket", "widget:opsTower.triageQueue", "WIDGET_INVOKES_ACTION") {
			t.Fatalf("expected action:assignTicket -> widget:opsTower.triageQueue lineage edge")
		}
	})

	t.Run("VW014 rejects invalid spatial_map non-geo property and invalid geofence target", func(t *testing.T) {
		_, diags := compileWithView(`
workshopApp:
  apiName: badMap
  displayName: Bad Map
  variables:
    - { name: hubs, kind: objectSet, objectType: Hub }
    - { name: tickets, kind: objectSet, objectType: Ticket }
  widgets:
    - id: badGeo
      kind: spatial_map
      geofenceTargetVariable: tickets
      layers:
        - id: badLayer
          inputVariable: hubs
          geoProperty: name
`)
		if !hasRule(diags, "VW014") {
			t.Fatalf("expected VW014 diagnostic, got: %+v", diags)
		}
	})

	t.Run("VW014 rejects operational_queue non-timestamp slaDueProperty and missing reassign assigneeParam", func(t *testing.T) {
		_, diags := compileWithView(`
workshopApp:
  apiName: badQueue
  displayName: Bad Queue
  variables:
    - { name: tickets, kind: objectSet, objectType: Ticket }
  widgets:
    - id: badQ
      kind: operational_queue
      inputVariable: tickets
      queue:
        slaDueProperty: title
        reassignAction:
          actionType: assignTicket
          objectParam: ticket
`)
		if !hasRule(diags, "VW014") {
			t.Fatalf("expected VW014 diagnostic, got: %+v", diags)
		}
	})
}

func hasRule(diags spec.Diagnostics, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}
