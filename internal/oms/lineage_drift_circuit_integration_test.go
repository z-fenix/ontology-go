package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestPropertyLevelSevenLayerLineageAndImpactWithStrictRLS(t *testing.T) {
	pool := openOMSTestPool(t)
	files, diags := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	if diags.HasErrors(false) {
		t.Fatalf("load mro example: %+v", diags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile mro example: %+v", diags)
	}
	ont.Version = 1

	suffix := time.Now().Format("150405.000")
	orgAlpha := "org_proplin_a_" + strings.ReplaceAll(suffix, ".", "")
	orgBeta := "org_proplin_b_" + strings.ReplaceAll(suffix, ".", "")
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgAlpha), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgBeta), true)
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("strict RLS check failed: %v", err)
	}

	pipeID := "pipe_proplin_" + orgAlpha
	dsID := "ds_proplin_" + orgAlpha
	qbID := "qb_proplin_" + orgAlpha
	repID := "rep_proplin_" + orgAlpha
	sdkID := "sdk_proplin_" + orgAlpha
	matID := "mat_proplin_" + orgAlpha

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM pipeline.definition WHERE id = $1`, pipeID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM pipeline.dataset WHERE id = $1`, dsID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.materialization_job WHERE id = $1`, matID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM query.quiver_board WHERE id = $1`, qbID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM query.live_report WHERE id = $1`, repID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.sdk_application WHERE id = $1`, sdkID)
	})

	err := tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO pipeline.dataset (id, org_id, ontology, name, display_name, catalog_namespace, table_name, default_branch, schema_evolution_policy, last_snapshot_id)
VALUES ($1, $2, 'mro', 'fleet_prop_gold', 'Fleet Prop Gold', 'mro_gold', 'fleet_prop_gold', 'main', 'ADD_COLUMNS', 99)`,
			dsID, orgAlpha); err != nil {
			return err
		}
		pipeNodes := `[
			{"id":"src1","kind":"SOURCE","label":"SAP ERP","config":{"sourceKind":"CONNECTOR","connectorName":"sap_erp","resourcePath":"erp.work_orders","columns":["wo_id","tail_no","raw_status"]}},
			{"id":"drv1","kind":"DERIVE","label":"Normalize Status","config":{"expressions":[{"outputField":"status","op":"UPPER","leftField":"raw_status"}]}},
			{"id":"out_wo","kind":"OUTPUT","label":"WorkOrder Sink","config":{"targetKind":"OBJECT_TYPE","targetObjectType":"WorkOrder","pkField":"wo_id","columnMapping":{"tail_no":"tailNumber","status":"status"}}},
			{"id":"out_ds","kind":"OUTPUT","label":"Gold Iceberg","config":{"targetKind":"ICEBERG_DATASET","datasetName":"fleet_prop_gold","columnMapping":{"tail_no":"tail_number","status":"wo_status"}}}
		]`
		pipeEdges := `[
			{"id":"e1","source":"src1","target":"drv1"},
			{"id":"e2","source":"drv1","target":"out_wo"},
			{"id":"e3","source":"drv1","target":"out_ds"}
		]`
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO pipeline.definition (id, org_id, ontology, api_name, display_name, target_object_type, nodes, edges, status, branch)
VALUES ($1, $2, 'mro', 'erp_wo_col_pipe', 'ERP WorkOrder Column Pipeline', 'WorkOrder', $3::jsonb, $4::jsonb, 'ACTIVE', 'main')`,
			pipeID, orgAlpha, pipeNodes, pipeEdges); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO oms.materialization_job (id, org_id, ontology, object_type, dataset_name, mode, status)
VALUES ($1, $2, 'mro', 'WorkOrder', 'fleet_prop_gold', 'FULL', 'ACTIVE')`,
			matID, orgAlpha); err != nil {
			return err
		}
		qbCards := `[{"id":"c1","kind":"chart","title":"Status Mix","objectType":"WorkOrder","groupBy":"status","columns":["tailNumber","status"]}]`
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO query.quiver_board (id, org_id, ontology, name, visibility, cards, created_by)
VALUES ($1, $2, 'mro', 'Property Board', 'ORG', $3::jsonb, 'alice')`,
			qbID, orgAlpha, qbCards); err != nil {
			return err
		}
		repSections := `[{"id":"s1","kind":"table","title":"WO Detail","objectType":"WorkOrder","columns":["tailNumber","status"],"groupBy":"status"}]`
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO query.live_report (id, org_id, ontology, title, visibility, sections_json, created_by)
VALUES ($1, $2, 'mro', 'Fleet Live Briefing', 'ORG', $3::jsonb, 'alice')`,
			repID, orgAlpha, repSections); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO oms.sdk_application (id, org_id, ontology, api_name, display_name, oauth_client_id, object_types, action_types, created_by)
VALUES ($1, $2, 'mro', 'hangar_prop_sdk', 'Hangar Prop SDK', 'client-prop', ARRAY['WorkOrder'], ARRAY['assignWorkOrder'], 'alice')`,
			sdkID, orgAlpha); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed 7-layer property artifacts: %v", err)
	}

	svc := NewService(NewStore(pool))

	// 1. Property-level full 7-layer lineage contains column:, pipecol:, dscol:, prop:, actionParam:, report:, sdk_app:.
	propResp, err := svc.GetFullLineageWithGranularity(ctxAlpha, ont, "", "", 0, "property")
	if err != nil {
		t.Fatalf("GetFullLineageWithGranularity(property): %v", err)
	}
	if propResp.Granularity != "property" {
		t.Fatalf("expected granularity=property, got %q", propResp.Granularity)
	}
	nodeByID := map[string]spec.LineageNode{}
	for _, n := range propResp.Nodes {
		nodeByID[n.ID] = n
	}
	for _, mustExist := range []string{
		"column:sap_erp.erp.work_orders.raw_status",
		"pipecol:erp_wo_col_pipe.drv1.status",
		"dscol:fleet_prop_gold.wo_status",
		"prop:WorkOrder.status",
		"actionParam:assignWorkOrder.workOrder",
		"quiver:" + qbID,
		"report:" + repID,
		"sdk_app:hangar_prop_sdk",
	} {
		if _, ok := nodeByID[mustExist]; !ok {
			t.Fatalf("missing expected 7-layer property node %q", mustExist)
		}
	}

	// 2. Downstream drill-down from L1 column:sap_erp.erp.work_orders.raw_status crosses L2 pipecol -> L4 prop -> L6 quiver/report -> L7 sdk_app!
	down, err := svc.GetFullLineageWithGranularity(ctxAlpha, ont, "column:sap_erp.erp.work_orders.raw_status", "downstream", 8, "property")
	if err != nil {
		t.Fatalf("downstream field trace: %v", err)
	}
	downSet := map[string]bool{}
	for _, n := range down.Nodes {
		downSet[n.ID] = true
	}
	for _, mustReach := range []string{
		"pipecol:erp_wo_col_pipe.src1.raw_status",
		"pipecol:erp_wo_col_pipe.drv1.status",
		"dscol:fleet_prop_gold.wo_status",
		"prop:WorkOrder.status",
		"quiver:" + qbID,
		"report:" + repID,
		"sdk_app:hangar_prop_sdk",
	} {
		if !downSet[mustReach] {
			t.Fatalf("downstream field trace from raw_status did not reach %q", mustReach)
		}
	}

	// 3. Asset granularity strips property-level nodes while preserving cross-layer asset reachability.
	assetResp, err := svc.GetFullLineageWithGranularity(ctxAlpha, ont, "", "", 0, "asset")
	if err != nil {
		t.Fatalf("GetFullLineageWithGranularity(asset): %v", err)
	}
	if assetResp.Granularity != "asset" {
		t.Fatalf("expected granularity=asset, got %q", assetResp.Granularity)
	}
	for _, n := range assetResp.Nodes {
		if spec.IsPropertyLevelKind(n.Kind) {
			t.Fatalf("asset granularity leaked property-level node %q (%s)", n.ID, n.Kind)
		}
	}

	// 4. Single-field blast-radius impact analysis over full 7-layer graph reaches Quiver + LiveReport + SDK App.
	mergedGraph, err := svc.mergeDynamicSevenLayerLineage(ctxAlpha, ont, ont.Lineage)
	if err != nil {
		t.Fatalf("mergeDynamicSevenLayerLineage: %v", err)
	}
	imp := spec.AnalyzeImpactOnGraph(ont, ont, mergedGraph, "prop:WorkOrder.status", "property")
	impSet := map[string]bool{}
	for _, it := range imp.Impacted {
		impSet[it.Node.ID] = true
	}
	for _, mustHit := range []string{"quiver:" + qbID, "report:" + repID, "sdk_app:hangar_prop_sdk"} {
		if !impSet[mustHit] {
			t.Fatalf("impact on prop:WorkOrder.status missed downstream consumer %q", mustHit)
		}
	}

	// 5. Strict RLS isolation: orgBeta must see none of orgAlpha's property/report/pipeline nodes.
	betaResp, err := svc.GetFullLineageWithGranularity(ctxBeta, ont, "", "", 0, "property")
	if err != nil {
		t.Fatalf("GetFullLineageWithGranularity(orgBeta): %v", err)
	}
	for _, n := range betaResp.Nodes {
		if strings.Contains(n.ID, "erp_wo_col_pipe") || n.ID == "report:"+repID || n.ID == "quiver:"+qbID {
			t.Fatalf("strict RLS leak: orgBeta saw orgAlpha node %q", n.ID)
		}
	}
}

func TestDataHealthCircuitBreakerAndCheckpointOverrideWithStrictRLS(t *testing.T) {
	pool := openOMSTestPool(t)
	suffix := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	orgAlpha := "org_cb_a_" + suffix
	orgBeta := "org_cb_b_" + suffix
	ontName := "cb_test_" + suffix
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgAlpha), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgBeta), true)
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("strict RLS check failed: %v", err)
	}

	yamlFiles := []SourceFile{
		{
			Path:    "ontology.yaml",
			Content: "ontology:\n  apiName: " + ontName + "\n  displayName: Circuit Breaker Test\n",
		},
		{
			Path: "object-types/stock-lot.yaml",
			Content: `
objectType:
  apiName: StockLot
  displayName: Stock Lot
  primaryKey: lotId
  titleProperty: lotId
  properties:
    lotId: { type: string, required: true }
    qty: { type: integer, required: true }
    unitCost: { type: double, required: true }
  healthChecks:
    volumeDrift:
      maxDropPercent: 40
      windowRuns: 5
      severity: WARNING
      onFailure: ALERT_ONLY
    numericBounds:
      - name: unit_cost_non_negative
        property: unitCost
        min: 0
        max: 10000
        maxOutlierRatio: 0
        severity: CRITICAL
        onFailure: BLOCK_DOWNSTREAM
    customPredicate:
      - name: qty_positive_invariant
        where:
          gte: { field: qty, value: 0 }
        maxViolationRatio: 0
        severity: CRITICAL
        onFailure: BLOCK_DOWNSTREAM
`,
		},
	}

	ont, diags := compileFiles(yamlFiles)
	if diags.HasErrors(false) {
		t.Fatalf("compile circuit-breaker ontology: %+v", diags)
	}
	ont.Version = 1

	store := NewStore(pool)
	svc := NewService(store)
	pubRes, err := svc.Publish(ctxAlpha, PublishInput{
		Ontology:  ontName,
		GitCommit: "test-commit",
		Files:     yamlFiles,
		Actor:     "alice",
	})
	if err != nil {
		t.Fatalf("publish ontology: %v", err)
	}
	if err := svc.ActivateVersion(ctxAlpha, ontName, pubRes.Version); err != nil {
		t.Fatalf("activate ontology: %v", err)
	}

	ot := ont.ObjectTypes["StockLot"]
	pipeStore := pipeline.NewPGStore(pool)
	orchStore := pipeline.NewPGOrchestrationStore(pool)
	matStore := pipeline.NewPGMaterializationStore(pool)

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+ot.TableName+` CASCADE`)
		_, _ = pool.Exec(context.Background(), `DELETE FROM ops.health_circuit_override WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM ops.health_check_result WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM ops.health_alert WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM pipeline.orchestration_event WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM pipeline.definition WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.materialization_job WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.ontology_version WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.ontology WHERE org_id IN ($1, $2)`, orgAlpha, orgBeta)
	})

	// Seed 4 healthy StockLot rows in orgAlpha.
	err = tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		for _, r := range []struct {
			pk   string
			qty  int
			cost float64
		}{
			{"LOT-1", 100, 12.5},
			{"LOT-2", 80, 15.0},
			{"LOT-3", 60, 22.0},
			{"LOT-4", 50, 18.0},
		} {
			if _, err := tx.Exec(ctxAlpha,
				`INSERT INTO `+ot.TableName+` ("_org_id","_pk","_rid","_version","_deleted","lot_id","qty","unit_cost") VALUES ($1,$2,$3,1,false,$2,$4,$5)`,
				orgAlpha, r.pk, "ri.obj."+r.pk, r.qty, r.cost); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed healthy stock lots: %v", err)
	}

	ev := indexer.NewHealthEvaluator(pool)
	rep1, err := ev.RunOntology(ctxAlpha, ont, "")
	if err != nil {
		t.Fatalf("RunOntology healthy: %v", err)
	}
	if rep1.OverallStatus != indexer.HealthHealthy || rep1.CircuitOpen {
		t.Fatalf("expected healthy closed circuit on run 1, got status=%s circuitOpen=%v checks=%+v", rep1.OverallStatus, rep1.CircuitOpen, rep1.Objects[0].Checks)
	}

	// Corrupt one row (negative cost & negative qty) and soft-delete 3 rows (>40% volume drop).
	err = tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxAlpha, `UPDATE `+ot.TableName+` SET unit_cost = -99.5, qty = -5 WHERE "_pk" = 'LOT-1'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctxAlpha, `UPDATE `+ot.TableName+` SET "_deleted" = true WHERE "_pk" IN ('LOT-2','LOT-3','LOT-4')`)
		return err
	})
	if err != nil {
		t.Fatalf("corrupt stock lots: %v", err)
	}

	rep2, err := ev.RunOntology(ctxAlpha, ont, "")
	if err != nil {
		t.Fatalf("RunOntology unhealthy: %v", err)
	}
	if rep2.OverallStatus != indexer.HealthUnhealthy || !rep2.CircuitOpen {
		t.Fatalf("expected UNHEALTHY + circuitOpen=true on run 2, got status=%s circuitOpen=%v", rep2.OverallStatus, rep2.CircuitOpen)
	}
	seenKindStatus := map[string]indexer.HealthCheckStatus{}
	for _, chk := range rep2.Objects[0].Checks {
		seenKindStatus[chk.CheckKind] = chk.Status
	}
	if seenKindStatus["VOLUME_DRIFT"] != indexer.HealthWarning {
		t.Fatalf("expected VOLUME_DRIFT WARNING on 75%% drop, got %+v", seenKindStatus)
	}
	if seenKindStatus["NUMERIC_BOUNDS"] != indexer.HealthUnhealthy || seenKindStatus["CUSTOM_PREDICATE"] != indexer.HealthUnhealthy {
		t.Fatalf("expected NUMERIC_BOUNDS & CUSTOM_PREDICATE UNHEALTHY, got %+v", seenKindStatus)
	}

	// Wire a downstream pipeline reading StockLot and verify Orchestrator blocks dispatch with SKIPPED_CIRCUIT_OPEN
	// and increments onto_pipeline_circuit_open_blocks_total.
	savedDef, err := pipeStore.UpsertDefinition(ctxAlpha, pipeline.PipelineDefinition{
		Ontology:          ontName,
		APIName:           "downstream_stock_pipe",
		DisplayName:       "Downstream Stock Pipe",
		Status:            "ACTIVE",
		DependsOnDatasets: []string{"stock_upstream_ds"},
		Nodes: []pipeline.PipelineNode{
			{ID: "src", Kind: pipeline.NodeSource, Label: "StockLot", Config: pipeline.NodeConfig{SourceKind: "OBJECT_TYPE", ObjectType: "StockLot"}},
		},
	})
	if err != nil {
		t.Fatalf("UpsertDefinition: %v", err)
	}
	_, err = orchStore.EnqueueEvent(ctxAlpha, pipeline.OrchestrationEvent{
		Ontology:           ontName,
		UpstreamDataset:    "stock_upstream_ds",
		UpstreamSnapshotID: 101,
		TargetKind:         pipeline.OrchestrationTargetPipeline,
		TargetID:           savedDef.ID,
		TargetName:         savedDef.APIName,
		Status:             pipeline.OrchestrationEventPending,
	})
	if err != nil {
		t.Fatalf("EnqueueEvent: %v", err)
	}

	beforeMetric := testutil.ToFloat64(metrics.PipelineCircuitOpenBlocks.WithLabelValues(
		orgAlpha, ontName, pipeline.OrchestrationTargetPipeline, savedDef.APIName, "StockLot",
	))
	orch := pipeline.NewOrchestrator(pool, &pipeline.Executor{Store: pipeStore}, &pipeline.MaterializationExecutor{Store: matStore})
	dispatched, err := orch.ProcessPendingEvents(ctxAlpha, ont)
	if err != nil {
		t.Fatalf("ProcessPendingEvents: %v", err)
	}
	if dispatched != 0 {
		t.Fatalf("expected 0 dispatched while circuit open, got %d", dispatched)
	}
	afterMetric := testutil.ToFloat64(metrics.PipelineCircuitOpenBlocks.WithLabelValues(
		orgAlpha, ontName, pipeline.OrchestrationTargetPipeline, savedDef.APIName, "StockLot",
	))
	if afterMetric != beforeMetric+1 {
		t.Fatalf("expected onto_pipeline_circuit_open_blocks_total to increment by 1 (before=%v after=%v)", beforeMetric, afterMetric)
	}
	skipped, err := orchStore.ListEvents(ctxAlpha, ontName, pipeline.OrchestrationEventSkippedCircuitOpen, 10)
	if err != nil || len(skipped) != 1 {
		t.Fatalf("expected 1 SKIPPED_CIRCUIT_OPEN event, got len=%d err=%v", len(skipped), err)
	}

	// Test HTTP 428 Checkpoints gate on POST /api/v1/ontologies/{ont}/health/circuit-override.
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	routes := h.Routes()

	req428 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/"+ontName+"/health/circuit-override",
		bytes.NewBufferString(`{"objectType":"StockLot","justification":"short"}`))
	req428.Header.Set("Content-Type", "application/json")
	req428.Header.Set("X-Actor", "alice")
	req428.Header.Set("X-Actor-Groups", "sys_admin")
	req428.Header.Set(tenant.OrgHeader, orgAlpha)
	rec428 := httptest.NewRecorder()
	routes.ServeHTTP(rec428, req428)
	if rec428.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected HTTP 428 without adequate justification, got %d: %s", rec428.Code, rec428.Body.String())
	}

	// Valid justification (>= 10 chars) succeeds (201), writes checkpoint_event, and reopens SKIPPED_CIRCUIT_OPEN event.
	req201 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/"+ontName+"/health/circuit-override",
		bytes.NewBufferString(`{"objectType":"StockLot","targetKind":"PIPELINE","justification":"Emergency month-end reconciliation verified with ERP owner"}`))
	req201.Header.Set("Content-Type", "application/json")
	req201.Header.Set("X-Actor", "alice")
	req201.Header.Set("X-Actor-Groups", "sys_admin")
	req201.Header.Set(tenant.OrgHeader, orgAlpha)
	rec201 := httptest.NewRecorder()
	routes.ServeHTTP(rec201, req201)
	if rec201.Code != http.StatusCreated {
		t.Fatalf("expected HTTP 201 on valid circuit-override, got %d: %s", rec201.Code, rec201.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec201.Body.Bytes(), &out)
	if out["checkpointId"] == "" {
		t.Fatalf("expected checkpointId in override response, got %+v", out)
	}

	// Strict RLS isolation: orgBeta must see zero overrides from orgAlpha.
	var betaOverrideCount int
	if err := tenant.WithReadTx(ctxBeta, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctxBeta, `SELECT COUNT(*) FROM ops.health_circuit_override`).Scan(&betaOverrideCount)
	}); err != nil {
		t.Fatalf("orgBeta override count query: %v", err)
	}
	if betaOverrideCount != 0 {
		t.Fatalf("strict RLS leak: orgBeta saw %d override(s) from orgAlpha", betaOverrideCount)
	}

	// Single-use consumption: first CheckAndConsume consumes the override and unblocks, second blocks again!
	cb := pipeline.NewPGCircuitBreaker(pool)
	blk1, err := cb.CheckAndConsume(ctxAlpha, ontName, []string{"StockLot"}, pipeline.OrchestrationTargetPipeline, savedDef.ID, "run-1")
	if err != nil {
		t.Fatalf("CheckAndConsume #1: %v", err)
	}
	if blk1.Blocked || blk1.OverrideUsedID == "" {
		t.Fatalf("expected single-use override to unblock run #1, got %+v", blk1)
	}
	blk2, err := cb.CheckAndConsume(ctxAlpha, ontName, []string{"StockLot"}, pipeline.OrchestrationTargetPipeline, savedDef.ID, "run-2")
	if err != nil {
		t.Fatalf("CheckAndConsume #2: %v", err)
	}
	if !blk2.Blocked {
		t.Fatalf("expected run #2 to be blocked again after single-use override was consumed, got %+v", blk2)
	}

	// Auto-close recovery: fix corrupted data -> re-run health check -> circuit closes automatically!
	err = tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxAlpha, `UPDATE `+ot.TableName+` SET unit_cost = 25.0, qty = 50 WHERE "_pk" = 'LOT-1'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctxAlpha, `UPDATE `+ot.TableName+` SET "_deleted" = false WHERE "_pk" IN ('LOT-2','LOT-3','LOT-4')`)
		return err
	})
	if err != nil {
		t.Fatalf("repair stock lots: %v", err)
	}
	rep3, err := ev.RunOntology(ctxAlpha, ont, "")
	if err != nil {
		t.Fatalf("RunOntology after repair: %v", err)
	}
	if rep3.CircuitOpen || rep3.OverallStatus != indexer.HealthHealthy {
		t.Fatalf("expected circuit to auto-close after repair, got status=%s circuitOpen=%v", rep3.OverallStatus, rep3.CircuitOpen)
	}
	blk3, err := cb.CheckAndConsume(ctxAlpha, ontName, []string{"StockLot"}, pipeline.OrchestrationTargetPipeline, savedDef.ID, "run-3")
	if err != nil {
		t.Fatalf("CheckAndConsume #3: %v", err)
	}
	if blk3.Blocked {
		t.Fatalf("expected automatic unblock after circuit closed, got %+v", blk3)
	}
}
