package oms

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func openOMSTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DB_DSN")
	if dsn == "" {
		dsn = os.Getenv("ONTO_TEST_DSN")
	}
	if dsn == "" {
		t.Skip("ONTO_TEST_DB_DSN / ONTO_TEST_DSN not set; skipping PostgreSQL 19 7-layer lineage integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestSevenLayerFullGlobalLineageAndTenantIsolation(t *testing.T) {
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

	orgAlpha := "org_lin_alpha_" + time.Now().Format("150405")
	orgBeta := "org_lin_beta_" + time.Now().Format("150405")
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgAlpha), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgBeta), true)
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("strict RLS check failed: %v", err)
	}

	pipeID := "pipe_lin_test_1"
	dsID := "ds_lin_test_1"
	qbID := "qb_lin_test_1"
	sdkAppID := "sdk_lin_test_1"

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM pipeline.definition WHERE id = $1`, pipeID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM pipeline.dataset WHERE id = $1`, dsID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM query.quiver_board WHERE id = $1`, qbID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.sdk_application WHERE id = $1`, sdkAppID)
	})

	// Seed real runtime artifacts across Layers 1, 2, 3, 6, and 7 inside orgAlpha.
	err := tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO pipeline.dataset (id, org_id, ontology, name, display_name, catalog_namespace, table_name, default_branch, schema_evolution_policy, last_snapshot_id)
VALUES ($1, $2, 'mro', 'fleet_metrics_gold', 'Fleet Metrics Gold', 'mro_gold', 'fleet_metrics_gold', 'main', 'ADD_COLUMNS', 42)`,
			dsID, orgAlpha); err != nil {
			return err
		}
		pipeNodes := `[
			{"id":"src_erp","kind":"SOURCE","label":"SAP ERP","config":{"sourceKind":"CONNECTOR","connectorName":"sap_erp"}},
			{"id":"out_iceberg","kind":"OUTPUT","label":"Gold Iceberg","config":{"targetKind":"ICEBERG_DATASET","datasetName":"fleet_metrics_gold"}},
			{"id":"out_wo","kind":"OUTPUT","label":"WorkOrder Sink","config":{"targetKind":"OBJECT_TYPE","targetObjectType":"WorkOrder"}}
		]`
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO pipeline.definition (id, org_id, ontology, api_name, display_name, target_object_type, nodes, edges, status, branch)
VALUES ($1, $2, 'mro', 'ingest_erp_workorders', 'Ingest ERP WorkOrders', 'WorkOrder', $3::jsonb, '[]'::jsonb, 'ACTIVE', 'main')`,
			pipeID, orgAlpha, pipeNodes); err != nil {
			return err
		}
		qbCards := `[{"id":"c1","kind":"chart","title":"Open WorkOrders","objectType":"WorkOrder"}]`
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO query.quiver_board (id, org_id, ontology, name, visibility, cards, created_by)
VALUES ($1, $2, 'mro', 'Fleet Reliability Board', 'ORG', $3::jsonb, 'alice')`,
			qbID, orgAlpha, qbCards); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxAlpha, `
INSERT INTO oms.sdk_application (id, org_id, ontology, api_name, display_name, oauth_client_id, object_types, action_types, created_by)
VALUES ($1, $2, 'mro', 'mobile_hangar_app', 'Mobile Hangar App', 'client-hangar', ARRAY['WorkOrder'], ARRAY['assignWorkOrder'], 'alice')`,
			sdkAppID, orgAlpha); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed 7-layer artifacts: %v", err)
	}

	svc := NewService(NewStore(pool))

	// 1. Full 7-layer lineage graph must populate all 7 layers cleanly.
	full, err := svc.GetFullLineage(ctxAlpha, ont, "", "", 0)
	if err != nil {
		t.Fatalf("GetFullLineage: %v", err)
	}
	if full.Scope != "full" {
		t.Fatalf("expected scope=full, got %q", full.Scope)
	}
	for layer := 1; layer <= 7; layer++ {
		if full.LayerCounts[layer] == 0 {
			t.Fatalf("expected Layer %d to have >0 nodes, got layerCounts=%+v", layer, full.LayerCounts)
		}
	}

	nodeByID := map[string]spec.LineageNode{}
	for _, n := range full.Nodes {
		nodeByID[n.ID] = n
	}
	wantNodes := map[string]int{
		"conn:sap_erp":                   1,
		"pipeline:ingest_erp_workorders": 2,
		"dataset:fleet_metrics_gold":     3,
		"ot:WorkOrder":                   4,
		"action:assignWorkOrder":         5,
		"quiver:" + qbID:                 6,
		"sdk_app:mobile_hangar_app":      7,
	}
	for id, wantLayer := range wantNodes {
		n, ok := nodeByID[id]
		if !ok {
			t.Fatalf("missing expected 7-layer node %q", id)
		}
		if n.Layer != wantLayer {
			t.Fatalf("node %q layer = %d, want %d", id, n.Layer, wantLayer)
		}
	}

	// 2. End-to-end downstream trace from Layer 1 Connector reaches Layer 2, 3, 4, 6, and 7!
	down, err := svc.GetFullLineage(ctxAlpha, ont, "conn:sap_erp", "downstream", 6)
	if err != nil {
		t.Fatalf("downstream trace from conn:sap_erp: %v", err)
	}
	downSet := map[string]bool{}
	for _, n := range down.Nodes {
		downSet[n.ID] = true
	}
	for _, mustReach := range []string{
		"pipeline:ingest_erp_workorders",
		"dataset:fleet_metrics_gold",
		"ot:WorkOrder",
		"quiver:" + qbID,
		"sdk_app:mobile_hangar_app",
	} {
		if !downSet[mustReach] {
			t.Fatalf("downstream trace from conn:sap_erp did not reach %q (got %d nodes)", mustReach, len(down.Nodes))
		}
	}

	// 3. End-to-end upstream trace from Layer 7 SDK App reaches Layer 4 ObjectType -> Layer 2 Pipeline -> Layer 1 Connector!
	up, err := svc.GetFullLineage(ctxAlpha, ont, "sdk_app:mobile_hangar_app", "upstream", 6)
	if err != nil {
		t.Fatalf("upstream trace from sdk_app: %v", err)
	}
	upSet := map[string]bool{}
	for _, n := range up.Nodes {
		upSet[n.ID] = true
	}
	for _, mustReach := range []string{"ot:WorkOrder", "pipeline:ingest_erp_workorders", "conn:sap_erp"} {
		if !upSet[mustReach] {
			t.Fatalf("upstream trace from sdk_app did not reach %q", mustReach)
		}
	}

	// 4. Strict tenant RLS isolation: orgBeta must NOT see any of orgAlpha's dynamic nodes!
	betaFull, err := svc.GetFullLineage(ctxBeta, ont, "", "", 0)
	if err != nil {
		t.Fatalf("GetFullLineage orgBeta: %v", err)
	}
	for _, n := range betaFull.Nodes {
		switch n.ID {
		case "pipeline:ingest_erp_workorders", "dataset:fleet_metrics_gold", "quiver:" + qbID, "sdk_app:mobile_hangar_app":
			t.Fatalf("strict RLS violation: orgBeta saw orgAlpha dynamic lineage node %q", n.ID)
		}
	}
}
