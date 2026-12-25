//go:build integration

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestExamples takes every example through a complete deployment: its data comes from the external databases, users
// sign in, find what they may see, act, get approvals, and the changes reach the external systems.
func TestExamples(t *testing.T) {
	p := startPlatform(t)
	t.Run("evaluation suites", p.evaluationSuites)
	t.Run("aircraft maintenance", p.aircraftMaintenance)
	t.Run("supply chain", p.supplyChain)
	t.Run("enterprise agent", p.enterpriseAgent)
	t.Run("replicas take over", p.replicasTakeOver)
}

// The suites of all examples pass against the agent service.
func (p *platform) evaluationSuites(t *testing.T) {
	for _, dir := range []string{"ontology", "supply-chain", "enterprise-agent"} {
		out := p.run(t, nil, "ontoctl", "eval", "run", "examples/"+dir+"/evals", "--agent-url", p.url["agent-service"], "--json")
		var runs []struct {
			SuiteName, Status string
			TotalCases        int
		}
		if err := json.Unmarshal([]byte(out), &runs); err != nil || len(runs) == 0 {
			t.Errorf("%s: %v\n%s", dir, err, out)
		}
		for _, r := range runs {
			if r.Status != "PASSED" || r.TotalCases < 2 {
				t.Errorf("%s: %+v", dir, r)
			}
		}
	}
}

func (p *platform) aircraftMaintenance(t *testing.T) {
	const ont = "mro"

	t.Run("data from the maintenance database", func(t *testing.T) {
		// alice and bob work in Singapore, so the two aircraft in Beijing stay hidden.
		for _, user := range []string{"alice", "bob"} {
			if got := keysOf(p.objects(t, user, ont, "Aircraft", nil)); got != "9V-SKA 9V-SKB 9V-SKC" {
				t.Errorf("%s sees the aircraft %s", user, got)
			}
			if got := keysOf(p.objects(t, user, ont, "WorkOrder", nil)); got != "WO-20261201-0001 WO-20261201-0002 WO-20261201-0003" {
				t.Errorf("%s sees the work orders %s", user, got)
			}
		}
		expect(t, "aircraft", p.object(t, "alice", ont, "Aircraft", "9V-SKA"), map[string]any{"model": "A350-900", "status": "ACTIVE", "baseAirport": "SIN"})
		if code, _ := p.call(t, "alice", http.MethodGet, "query-service", "/api/v1/ontologies/mro/objects/Aircraft/B-8810", nil); code != http.StatusNotFound && code != http.StatusForbidden {
			t.Errorf("alice opens an aircraft in Beijing: %d", code)
		}
	})

	t.Run("declared indexes are created after the publish", func(t *testing.T) {
		var out map[string]any
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			out = p.must(t, "alice", http.MethodGet, "oms", "/api/v1/ontologies/mro/indexes", nil)
			list, _ := out["indexes"].([]any)
			ready := map[string]any{"objectType": "WorkOrder", "status": "READY"}
			if len(list) == 2 && has(list[0].(map[string]any), ready) && has(list[1].(map[string]any), ready) {
				return
			}
		}
		t.Errorf("indexes = %v", out)
	})

	t.Run("links, aggregation and telemetry", func(t *testing.T) {
		parts := p.must(t, "alice", http.MethodGet, "query-service", "/api/v1/ontologies/mro/objects/Aircraft/9V-SKA/links/parts", nil)
		if data, _ := parts["data"].([]any); len(data) != 2 {
			t.Errorf("installed parts = %v", parts)
		}
		agg := p.must(t, "alice", http.MethodPost, "query-service", "/api/v1/ontologies/mro/objects/WorkOrder/aggregate",
			map[string]any{"groupBy": []string{"status"}, "metrics": []any{map[string]any{"op": "count"}}})
		if groups, _ := agg["groups"].([]any); len(groups) != 2 {
			t.Errorf("work orders by status = %v", agg)
		}
		series := p.must(t, "alice", http.MethodGet, "query-service", "/api/v1/ontologies/mro/objects/Aircraft/9V-SKA/timeseries/engineEgtSeries/points", nil)
		if points, _ := series["points"].([]any); len(points) == 0 {
			t.Errorf("telemetry = %v", series)
		}
	})

	t.Run("an administrator tries an automation out", func(t *testing.T) {
		const admin = "sys_admin_lin"
		res := p.must(t, admin, http.MethodPost, "oms", "/api/v1/ontologies/mro/automations/egtOverheatWatch/dry-run", nil)
		visible := p.objects(t, admin, ont, "Aircraft", nil)
		matches, _ := res["matches"].([]any)
		for _, m := range matches {
			if pk, _ := at(m, "pk").(string); visible[pk] == nil {
				t.Errorf("the dry run lists %s, which %s may not view", pk, admin)
			}
		}
		matched, _ := res["matchedCount"].(float64)
		hidden, _ := res["hiddenCount"].(float64)
		if res["evaluatedCount"] != 5.0 || matched < 1 || int(matched) != len(matches)+int(hidden) {
			t.Errorf("dry run = %v, want it to count all 5 aircraft; %s sees %s", res, admin, keysOf(visible))
		}
	})

	t.Run("assigning a work order updates the external system", func(t *testing.T) {
		params := map[string]any{"workOrder": "WO-20261201-0001", "technician": "engineer_li", "note": "night shift"}
		p.refused(t, http.StatusForbidden, "PERMISSION_DENIED", "bob", "action-service", applyPath(ont, "assignWorkOrder"), map[string]any{"parameters": params})
		if res := p.apply(t, "alice", ont, "assignWorkOrder", params); res["status"] != "COMMITTED" {
			t.Fatalf("assignWorkOrder = %v", res)
		}
		expect(t, "work order", p.object(t, "alice", ont, "WorkOrder", "WO-20261201-0001"), map[string]any{"status": "IN_PROGRESS", "technicianId": "engineer_li"})
		if got := p.mro.received("/api/work-orders/WO-20261201-0001/assign"); len(got) != 1 || !has(got[0], map[string]any{"technician": "engineer_li", "note": "night shift"}) {
			t.Errorf("the maintenance system received %v", got)
		}
		p.synchronized(t, map[string]any{"work_order_id": "WO-20261201-0001", "status": "IN_PROGRESS", "technician_id": "engineer_li"})
	})

	t.Run("an approver commits a proposed scenario", func(t *testing.T) {
		scenario, _ := p.must(t, "alice", http.MethodPost, "action-service", "/api/v1/ontologies/mro/scenarios", map[string]any{"name": "ground 9V-SKB"})["scenarioId"].(string)
		inside := []string{"X-Onto-Scenario", scenario}
		if res := p.apply(t, "alice", ont, "groundAircraft", map[string]any{"aircraft": "9V-SKB", "reason": "borescope finding"}, inside...); res["status"] != "SCENARIO_APPLIED" {
			t.Fatalf("groundAircraft = %v", res)
		}
		expect(t, "aircraft in the scenario", p.object(t, "alice", ont, "Aircraft", "9V-SKB", inside...), map[string]any{"status": "GROUNDED"})
		expect(t, "aircraft", p.object(t, "alice", ont, "Aircraft", "9V-SKB"), map[string]any{"status": "ACTIVE"})

		base := "/api/v1/ontologies/mro/scenarios/" + scenario
		p.must(t, "alice", http.MethodPost, "action-service", base+"/propose", nil)
		p.refused(t, http.StatusNotFound, "SCENARIO_NOT_FOUND", "bob", "action-service", base+"/commit", nil)
		res := p.must(t, "reviewer_chen", http.MethodPost, "action-service", base+"/commit", nil)
		if at(res, "commit", "status") != "COMMITTED" {
			t.Fatalf("commit = %v", res)
		}
		expect(t, "aircraft", p.object(t, "alice", ont, "Aircraft", "9V-SKB"), map[string]any{"status": "GROUNDED"})
		p.synchronized(t, map[string]any{"tail_no": "9V-SKB", "status": "OPEN", "priority": 1}) // the inspection work order
	})
}

// synchronized waits until the write-back sink of the work orders has delivered one with these values.
func (p *platform) synchronized(t *testing.T, want map[string]any) {
	t.Helper()
	eventually(t, fmt.Sprintf("write-back of %v", want), func() bool {
		for _, body := range p.mro.received("/api/work-orders/sync") {
			if contains(body, want) {
				return true
			}
		}
		return false
	})
}

// contains tells whether any object inside v has the values.
func contains(v any, want map[string]any) bool {
	switch x := v.(type) {
	case map[string]any:
		if has(x, want) {
			return true
		}
		for _, inner := range x {
			if contains(inner, want) {
				return true
			}
		}
	case []any:
		for _, inner := range x {
			if contains(inner, want) {
				return true
			}
		}
	}
	return false
}

func (p *platform) supplyChain(t *testing.T) {
	const ont = "supply_chain"

	t.Run("data from the ERP database", func(t *testing.T) {
		if got := p.objects(t, "alice", ont, "SupplyOrder", nil); len(got) != 8 {
			t.Errorf("alice sees the orders %s", keysOf(got))
		}
		// Others see the orders of their own plant and those of normal priority.
		if got := keysOf(p.objects(t, "ops_wang", ont, "SupplyOrder", nil)); got != "ORD-8807 ORD-8808" {
			t.Errorf("ops_wang sees the orders %s", got)
		}
		near := p.objects(t, "alice", ont, "Warehouse", map[string]any{"withinDistance": map[string]any{"field": "location",
			"center": map[string]any{"lat": 1.3, "lon": 103.8}, "distanceMeters": 100000}})
		if keysOf(near) != "WH-SG" {
			t.Errorf("warehouses near Singapore: %s", keysOf(near))
		}
		expect(t, "order", p.object(t, "alice", ont, "SupplyOrder", "ORD-8801"), map[string]any{"plantName": "Shenzhen Gigafactory South", "shortageRiskScore": 92})
	})

	t.Run("rates of the carrier and the impact of a disruption", func(t *testing.T) {
		if rates := p.objects(t, "alice", ont, "CarrierRate", nil); len(rates) == 0 {
			t.Error("no carrier rates")
		}
		res := p.must(t, "alice", http.MethodPost, "query-service", "/api/v1/ontologies/supply_chain/functions/assessDisruptionImpact/execute",
			map[string]any{"parameters": map[string]any{"alert": "ALT-1001"}})
		if res["output"] == nil {
			t.Errorf("assessDisruptionImpact = %v", res)
		}
	})

	t.Run("an emergency order needs two approvals and reaches the ERP", func(t *testing.T) {
		res := p.apply(t, "alice", ont, "expediteSupplyOrder", map[string]any{"order": "ORD-8804", "riskScore": 5, "expediteJustification": "line down"})
		id, _ := res["approvalId"].(string)
		if res["status"] != "PENDING_APPROVAL" || id == "" {
			t.Fatalf("expediteSupplyOrder = %v", res)
		}
		expect(t, "order", p.object(t, "alice", ont, "SupplyOrder", "ORD-8804"), map[string]any{"status": "DELAYED", "shortageRiskScore": 67})
		approve := "/api/v1/ontologies/supply_chain/approvals/" + id + "/approve"
		for _, user := range []string{"alice", "ops_wang"} { // the requester, and somebody who is no approver
			if code, res := p.call(t, user, http.MethodPost, "action-service", approve, nil); code/100 == 2 {
				t.Errorf("%s approves: %v", user, res)
			}
		}
		if res := p.must(t, "reviewer_chen", http.MethodPost, "action-service", approve, map[string]any{"comment": "ok"}); at(res, "request", "status") != "PENDING_APPROVAL" && at(res, "request", "status") != "PENDING" {
			t.Errorf("after the first approval: %v", res)
		}
		p.must(t, "sys_admin_lin", http.MethodPost, "action-service", approve, map[string]any{"comment": "ok"})
		expect(t, "order", p.object(t, "alice", ont, "SupplyOrder", "ORD-8804"), map[string]any{"status": "EXPEDITED", "priority": "CRITICAL", "shortageRiskScore": 5})
		p.written(t, "ERP_DB", `SELECT * FROM public.erp_order_writeback WHERE order_id = 'ORD-8804'`,
			map[string]any{"order_no": "SO-2026-8804", "status_code": "EXPEDITED", "priority_code": "CRITICAL"})
	})

	t.Run("stock moves to the order that needs it", func(t *testing.T) {
		p.apply(t, "alice", ont, "reallocateWarehouseStock", map[string]any{"sourcePosition": "INV-SG-MCU", "order": "ORD-8801", "quantity": 500})
		expect(t, "stock", p.object(t, "alice", ont, "InventoryPosition", "INV-SG-MCU"), map[string]any{"allocatedQty": 1700, "availableQty": 3100})
		expect(t, "order", p.object(t, "alice", ont, "SupplyOrder", "ORD-8801"), map[string]any{"status": "EXPEDITED"})
	})

	t.Run("a critical alert from the ERP is escalated", func(t *testing.T) {
		p.external(t, "ERP_DB", `INSERT INTO public.sc_alerts SELECT * FROM jsonb_populate_record((SELECT a FROM public.sc_alerts a WHERE alert_id = 'ALT-1001'),
			'{"alert_id":"ALT-2001","severity":"CRITICAL","status":"OPEN"}')`)
		p.run(t, nil, "indexer", "--once")
		eventually(t, "the escalation", func() bool {
			return p.object(t, "alice", ont, "SupplyAlert", "ALT-2001")["status"] != "OPEN"
		})
	})

	t.Run("edits survive the next synchronization", func(t *testing.T) {
		p.external(t, "ERP_DB", `UPDATE public.sc_orders SET customer_name = 'Pacific Grid Storage Inc' WHERE order_id = 'ORD-8804'`)
		p.run(t, nil, "indexer", "--once")
		expect(t, "order", p.object(t, "alice", ont, "SupplyOrder", "ORD-8804"), map[string]any{"customerName": "Pacific Grid Storage Inc", "status": "EXPEDITED"})
	})
}

// written waits until a write-back sink has written a row.
func (p *platform) written(t *testing.T, connector, sql string, want map[string]any) {
	t.Helper()
	eventually(t, "write-back: "+sql, func() bool { return has(p.sourceRow(t, connector, sql), want) })
}

func (p *platform) enterpriseAgent(t *testing.T) {
	const ont = "enterprise_agent"

	t.Run("data from the workbench database", func(t *testing.T) {
		for user, want := range map[string]string{
			"finance_zhang": "TASK-FIN-202611 TASK-FIN-EXPIRED", "sales_li": "TASK-QST-202612",
			"reviewer_chen": "TASK-FIN-202611 TASK-FIN-EXPIRED TASK-QST-202612", "ops_wang": "",
		} {
			if got := keysOf(p.objects(t, user, ont, "WorkbenchTask", nil)); got != want {
				t.Errorf("%s sees the tasks %q, want %q", user, got, want)
			}
		}
		if got := p.objects(t, "finance_zhang", ont, "ReconciliationItem", nil); len(got) != 11 {
			t.Errorf("finance_zhang sees the items %s", keysOf(got))
		}
		if got := p.objects(t, "sales_li", ont, "ReconciliationItem", nil); len(got) != 0 {
			t.Errorf("sales_li sees the items %s", keysOf(got))
		}
	})

	t.Run("metrics and an explanation by the model", func(t *testing.T) {
		execute := func(function string, body map[string]any) map[string]any {
			return p.must(t, "reviewer_chen", http.MethodPost, "query-service", "/api/v1/ontologies/enterprise_agent/functions/"+function+"/execute", body)
		}
		if n := at(execute("computePlatformMetrics", map[string]any{"parameters": map[string]any{}}), "output", "totalTasks"); fmt.Sprint(n) != "3" {
			t.Errorf("totalTasks = %v", n)
		}
		res := execute("explainDiscrepancyLogic", map[string]any{"parameters": map[string]any{"item": "REC-P005"}, "providerMode": "replay"})
		if at(res, "output", "needsSourceFile") != true {
			t.Errorf("explainDiscrepancyLogic = %v", res)
		}
	})

	t.Run("a reviewer confirms a discrepancy without changing it", func(t *testing.T) {
		params := map[string]any{"item": "REC-P001", "decision": "CONFIRMED", "dispositionNote": "loss registered"}
		p.refused(t, http.StatusForbidden, "PERMISSION_DENIED", "finance_zhang", "action-service", applyPath(ont, "reviewReconciliationItem"), map[string]any{"parameters": params})
		p.apply(t, "reviewer_chen", ont, "reviewReconciliationItem", params)
		expect(t, "item", p.object(t, "reviewer_chen", ont, "ReconciliationItem", "REC-P001"),
			map[string]any{"reviewStatus": "CONFIRMED", "reviewerId": "reviewer_chen", "diffQty": 20})
	})

	t.Run("knowledge is published after an independent approval and reaches the portal", func(t *testing.T) {
		params := map[string]any{"proposal": "PROP-001", "decision": "APPROVED", "reviewComment": "certificate checked"}
		p.refused(t, http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN", "kb_admin_zhao", "action-service", applyPath(ont, "reviewKnowledgeProposal"), map[string]any{"parameters": params})
		p.apply(t, "reviewer_chen", ont, "reviewKnowledgeProposal", params)
		expect(t, "previous entry", p.object(t, "reviewer_chen", ont, "KnowledgeEntry", "KE-002"), map[string]any{"status": "RETIRED"})
		p.written(t, "WORKBENCH_DB", `SELECT * FROM public.knowledge_portal_entries WHERE entry_id = 'KE-002'`, map[string]any{"status": "RETIRED"})
		p.written(t, "WORKBENCH_DB", `SELECT * FROM public.knowledge_portal_entries WHERE status = 'PUBLISHED'`,
			map[string]any{"question": "Does the facility hold ISO 13485 quality certification?", "version_number": 2})
		if row := p.sourceRow(t, "WORKBENCH_DB", `SELECT * FROM public.knowledge_portal_entries WHERE status = 'PUBLISHED'`); !strings.Contains(fmt.Sprint(row["answer_en"]), "CN-13485-2026") {
			t.Errorf("portal entry = %v", row)
		}
	})
}
