package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func nl2MultiHopOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: fleet_ops
  displayName: Fleet Operations
  connectors:
    erp: { kind: postgres, dsnRef: env://ERP_DSN }
`)},
		"iface.yaml": {Data: []byte(`
interfaceTypes:
  - apiName: FleetAsset
    displayName: Fleet Asset
    properties:
      assetId: { type: string, required: true }
      status:
        type: string
        constraints: { enum: [ACTIVE, MAINTENANCE, RETIRED] }
      valuation:
        type: double
`)},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Aircraft
    displayName: Aircraft
    aliases: [飞机]
    implements: [FleetAsset]
    datasource: { connector: erp, table: aircraft }
    primaryKey: assetId
    titleProperty: tailNumber
    properties:
      assetId: { type: string, required: true }
      tailNumber: { type: string, required: true }
      status:
        type: string
        constraints: { enum: [ACTIVE, MAINTENANCE, RETIRED] }
      valuation:
        type: double
        sensitivity: CONFIDENTIAL
  - apiName: WorkOrder
    displayName: Work Order
    aliases: [工单]
    datasource: { connector: erp, table: work_orders }
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      priority:
        type: string
        constraints: { enum: [LOW, HIGH, CRITICAL] }
      aircraftId: { type: string }
  - apiName: Engineer
    displayName: Engineer
    aliases: [工程师]
    datasource: { connector: erp, table: engineers }
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      grade:
        type: string
        constraints: { enum: [L1, L2, L3] }
  - apiName: Certification
    displayName: Certification
    datasource: { connector: erp, table: certs }
    primaryKey: id
    titleProperty: code
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      engineerId: { type: string }
  - apiName: AuditLog
    displayName: Audit Log
    datasource: { connector: erp, table: audit_logs }
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      certId: { type: string }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: aircraftWorkOrder
    displayName: Aircraft Work Orders
    from: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }
    to: { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }
    foreignKey: { on: WorkOrder, property: aircraftId }
  - apiName: workOrderAssignment
    displayName: Work Order Assignments
    from: { objectType: WorkOrder, apiName: assignedEngineers, cardinality: MANY }
    to: { objectType: Engineer, apiName: workOrders, cardinality: MANY }
    joinTable:
      connector: erp
      table: wo_assignments
      fromColumn: wo_id
      toColumn: eng_id
    properties:
      role:
        type: string
        constraints: { enum: [LEAD, SUPPORT] }
      hoursAllocated:
        type: double
      secretBonus:
        type: double
        sensitivity: CONFIDENTIAL
  - apiName: engineerCert
    displayName: Engineer Certifications
    from: { objectType: Engineer, apiName: certifications, cardinality: MANY }
    to: { objectType: Certification, apiName: engineer, cardinality: ONE }
    foreignKey: { on: Certification, property: engineerId }
  - apiName: certAudit
    displayName: Cert Audits
    from: { objectType: Certification, apiName: audits, cardinality: MANY }
    to: { objectType: AuditLog, apiName: cert, cardinality: ONE }
    foreignKey: { on: AuditLog, property: certId }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	return ont
}

func TestNL2QueryMultiHopEdgeWhereAndPolymorphicInterface(t *testing.T) {
	ont := nl2MultiHopOntology(t)
	rt := NewRuntime(nil, staticOntologySource{ont: ont}, nil, RuntimeConfig{})
	staff := Caller{
		ID:        "bob",
		OrgID:     "default",
		Groups:    []string{"engineers"},
		Clearance: "INTERNAL",
	}

	// 1. Live multi-hop searchAround + edgeWhere trims CONFIDENTIAL edge property secretBonus from LLM prompt!
	liveProv := &captureNL2Provider{
		reply: `{
			"objectSet": {
				"filter": {
					"from": {
						"searchAround": {
							"from": {
								"searchAround": {
									"from": {
										"filter": {
											"from": { "base": { "objectType": "Aircraft" } },
											"where": { "eq": { "field": "status", "value": "MAINTENANCE" } }
										}
									},
									"link": "workOrders"
								}
							},
							"link": "assignedEngineers",
							"edgeWhere": { "and": [ { "eq": { "field": "role", "value": "LEAD" } }, { "gte": { "field": "hoursAllocated", "value": 8 } } ] }
						}
					},
					"where": { "eq": { "field": "grade", "value": "L3" } }
				}
			},
			"explanation": "L3 lead engineers with >=8 allocated hours on maintenance aircraft"
		}`,
	}
	res, err := rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:                "L3 lead engineers working >=8 hours on maintenance aircraft",
		Mode:                 NL2QueryModeLive,
		Locale:               "en-US",
		LiveProviderOverride: liveProv,
	})
	if err != nil {
		t.Fatalf("live multi-hop NL2ObjectSet failed: %v", err)
	}
	if strings.Contains(liveProv.lastSystem, "secretBonus") || strings.Contains(liveProv.lastSystem, "valuation") {
		t.Fatalf("CONFIDENTIAL edge/interface metadata leaked into LLM prompt:\n%s", liveProv.lastSystem)
	}
	if res.ObjectType != "Engineer" || res.ObjectSet == nil || len(res.Hops) != 2 {
		t.Fatalf("unexpected multi-hop result: objectType=%q hops=%+v", res.ObjectType, res.Hops)
	}
	if len(res.Hops[1].EdgeChips) != 2 || len(res.Hops[1].TargetChips) != 1 {
		t.Fatalf("expected 2 edgeChips and 1 targetChip on hop 2, got %+v", res.Hops[1])
	}

	// 2. Live LLM hallucinating CONFIDENTIAL edge property secretBonus -> 403 FIELD_NOT_PERMITTED!
	edgeLeakProv := &captureNL2Provider{
		reply: `{
			"objectSet": {
				"searchAround": {
					"from": { "base": { "objectType": "WorkOrder" } },
					"link": "assignedEngineers",
					"edgeWhere": { "gt": { "field": "secretBonus", "value": 100 } }
				}
			},
			"explanation": "High bonus assignments"
		}`,
	}
	_, err = rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:                "engineers with bonus > 100",
		Mode:                 NL2QueryModeLive,
		LiveProviderOverride: edgeLeakProv,
	})
	le, ok := err.(*LogicError)
	if !ok || le.Status != http.StatusForbidden || le.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for secretBonus edgeWhere, got %#v", err)
	}

	// 3. > 3 searchAround hops -> 422 NL2QUERY_MAX_HOPS_EXCEEDED!
	tooDeepProv := &captureNL2Provider{
		reply: `{
			"objectSet": {
				"searchAround": {
					"from": {
						"searchAround": {
							"from": {
								"searchAround": {
									"from": {
										"searchAround": {
											"from": { "base": { "objectType": "Aircraft" } },
											"link": "workOrders"
										}
									},
									"link": "assignedEngineers"
								}
							},
							"link": "certifications"
						}
					},
					"link": "audits"
				}
			},
			"explanation": "4-hop traversal"
		}`,
	}
	_, err = rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:                "4-hop audit logs",
		Mode:                 NL2QueryModeLive,
		LiveProviderOverride: tooDeepProv,
	})
	le, ok = err.(*LogicError)
	if !ok || le.Status != http.StatusUnprocessableEntity || le.Code != "NL2QUERY_MAX_HOPS_EXCEEDED" {
		t.Fatalf("expected 422 NL2QUERY_MAX_HOPS_EXCEEDED for 4 hops, got %#v", err)
	}

	// 4. Deterministic polymorphic @InterfaceType query
	polyRes, err := rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		InterfaceType: "FleetAsset",
		Query:         "status=MAINTENANCE",
		Mode:          NL2QueryModeDeterministic,
		Locale:        "en-US",
	})
	if err != nil {
		t.Fatalf("deterministic @FleetAsset NL2ObjectSet failed: %v", err)
	}
	if polyRes.InterfaceType != "FleetAsset" || polyRes.ObjectType != "" || polyRes.ObjectSet == nil || len(polyRes.Chips) != 1 {
		t.Fatalf("unexpected polymorphic result: %+v", polyRes)
	}

	// 5. Interface property restricted on implementor (valuation is CONFIDENTIAL on Aircraft) -> 403 FIELD_NOT_PERMITTED!
	polyLeakProv := &captureNL2Provider{
		reply: `{"interfaceType":"FleetAsset","where":{"gt":{"field":"valuation","value":1000}},"explanation":"High valuation"}`,
	}
	_, err = rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		InterfaceType:        "FleetAsset",
		Query:                "valuation > 1000",
		Mode:                 NL2QueryModeLive,
		LiveProviderOverride: polyLeakProv,
	})
	le, ok = err.(*LogicError)
	if !ok || le.Status != http.StatusForbidden || le.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for interface property valuation, got %#v", err)
	}

	// 6. Deterministic 2-hop Chinese query with edge property filter (Aircraft -> WorkOrder -> Engineer)
	detMulti, err := rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:  "查询状态 MAINTENANCE 的飞机关联工单且通过 assignedEngineers 边角色 LEAD 且 hoursAllocated >= 6 的 L3 工程师",
		Mode:   NL2QueryModeDeterministic,
		Locale: "zh-CN",
	})
	if err != nil {
		t.Fatalf("deterministic multi-hop query failed: %v", err)
	}
	if detMulti.ObjectType != "Engineer" || len(detMulti.Hops) != 2 {
		t.Fatalf("expected 2-hop Engineer plan, got objectType=%q hops=%+v", detMulti.ObjectType, detMulti.Hops)
	}
	if len(detMulti.Hops[1].EdgeChips) == 0 {
		t.Fatalf("expected edgeWhere chips extracted on WorkOrderAssignment hop, got %+v", detMulti.Hops[1])
	}
}
