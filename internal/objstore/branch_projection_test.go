package objstore

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileInlineOntology(t *testing.T, files map[string]string) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{}
	for name, data := range files {
		fs[name] = &fstest.MapFile{Data: []byte(data)}
	}
	loaded, ld := spec.LoadFS(fs, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology: %v", ld)
	}
	ont, cd := spec.Compile(loaded)
	if cd.HasErrors(false) {
		t.Fatalf("compile ontology: %v", cd)
	}
	return ont
}

func TestBranchProjectionVirtualColumnAndUnmaterializedTypes(t *testing.T) {
	mainOnt := compileInlineOntology(t, map[string]string{
		"ontology.yaml": "ontology:\n  apiName: mro\n  connectors:\n    mro_db:\n      type: postgres\n",
		"wo.yaml": `
objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
    priority: { type: integer }
`,
	})
	branchOnt := compileInlineOntology(t, map[string]string{
		"ontology.yaml": "ontology:\n  apiName: mro\n  connectors:\n    mro_db:\n      type: postgres\n",
		"wo.yaml": `
objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
    priority: { type: long }
    riskTier: { type: string }
`,
		"checklist.yaml": `
objectType:
  apiName: SafetyChecklist
  primaryKey: id
  titleProperty: title
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
`,
		"links.yaml": `
linkTypes:
  - apiName: workOrderChecklists
    from: { objectType: WorkOrder, apiName: checklists, cardinality: MANY }
    to: { objectType: SafetyChecklist, apiName: workOrders, cardinality: MANY }
    joinTable: { connector: mro_db, table: public.wo_checklists, fromColumn: wo_id, toColumn: checklist_id }
`,
	})

	ctx := WithMainCompiled(context.Background(), mainOnt)

	// 1. Existing ObjectType with brand-new column riskTier and widened priority (int -> long).
	sql, _, _, err := compileSearchSQL(ctx, branchOnt, "WorkOrder", SearchQuery{Limit: 10}, KeyRange{}, 11, nil)
	if err != nil {
		t.Fatalf("compileSearchSQL WorkOrder: %v", err)
	}
	if !strings.Contains(sql, `NULL::TEXT AS "risk_tier"`) {
		t.Errorf("expected virtual NULL projection for risk_tier, got SQL:\n%s", sql)
	}
	if !strings.Contains(sql, `("t1"."priority")::BIGINT AS "priority"`) {
		t.Errorf("expected widening cast for priority, got SQL:\n%s", sql)
	}
	if !strings.Contains(sql, `"obj"."mro__work_order"`) {
		t.Errorf("expected physical table reference for existing WorkOrder, got SQL:\n%s", sql)
	}

	// 2. Brand-new ObjectType SafetyChecklist without Scenario overlay -> zero-row typed subquery, NO physical table ref.
	sql, _, _, err = compileSearchSQL(ctx, branchOnt, "SafetyChecklist", SearchQuery{Limit: 10}, KeyRange{}, 11, nil)
	if err != nil {
		t.Fatalf("compileSearchSQL SafetyChecklist (empty): %v", err)
	}
	if strings.Contains(sql, `"obj"."safety_checklist"`) {
		t.Errorf("unmaterialized ObjectType must NOT reference obj.safety_checklist:\n%s", sql)
	}
	if !strings.Contains(sql, "WHERE FALSE") {
		t.Errorf("expected empty typed relation with WHERE FALSE, got SQL:\n%s", sql)
	}

	// 3. Brand-new ObjectType SafetyChecklist WITH persisted Scenario overlay -> queries edits.scenario_object_overlay ONLY.
	ov := &ScenarioOverlay{
		ScenarioID: "ri.scenario.branch-test",
		Objects: map[string]map[string]ScenarioObjectOverlay{
			"SafetyChecklist": {
				"SC-1": {
					ObjectType: "SafetyChecklist",
					ObjectPK:   "SC-1",
					SimVersion: 1,
					Op:         OpCreate,
					FullProps:  map[string]any{"id": "SC-1", "title": "Pre-flight check"},
				},
			},
		},
	}
	sql, _, _, err = compileSearchSQL(ctx, branchOnt, "SafetyChecklist", SearchQuery{Limit: 10}, KeyRange{}, 11, ov)
	if err != nil {
		t.Fatalf("compileSearchSQL SafetyChecklist (overlay): %v", err)
	}
	if strings.Contains(sql, `"obj"."safety_checklist"`) {
		t.Errorf("unmaterialized ObjectType with overlay must NOT reference obj.safety_checklist:\n%s", sql)
	}
	if !strings.Contains(sql, "edits.scenario_object_overlay") {
		t.Errorf("expected scenario overlay query, got SQL:\n%s", sql)
	}

	// 4. Brand-new M:N LinkType without and with overlay -> never references unmaterialized join table.
	lt := branchOnt.LinkTypes["workOrderChecklists"]
	bEmpty := newBuilder(ctx, branchOnt, nil)
	relEmpty := bEmpty.linkRelationFrom(lt)
	if strings.Contains(relEmpty, `"obj"."link_`) || !strings.Contains(relEmpty, "WHERE FALSE") {
		t.Errorf("unmaterialized link without overlay should return empty relation, got:\n%s", relEmpty)
	}
	bOv := newBuilder(WithScenarioOverlay(ctx, &ScenarioOverlay{
		Links: map[string][]ScenarioLinkOverlay{
			"workOrderChecklists": {{LinkType: "workOrderChecklists", FromPK: "WO-1", ToPK: "SC-1", Op: OpLink}},
		},
	}), branchOnt, nil)
	relOv := bOv.linkRelationFrom(lt)
	if strings.Contains(relOv, `"obj"."link_`) || !strings.Contains(relOv, `AS "from_pk"`) {
		t.Errorf("unmaterialized link with overlay should emit overlay rows only, got:\n%s", relOv)
	}
}
