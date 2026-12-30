//go:build integration

package indexer

import (
	"context"
	"fmt"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationCrossObjectInvariantsSQLPushdownAndRedaction(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	baseCtx := context.Background()
	pool, err := pgxpool.New(baseCtx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	orgID := "org_inv_" + suffix
	ontName := "inv_it_" + suffix
	ctx := tenant.WithOrg(baseCtx, orgID)

	files, ldiags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(fmt.Sprintf("ontology:\n  apiName: %s\n  displayName: Invariant IT\n", ontName))},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: poId
    titleProperty: poId
    properties:
      poId: { type: string, required: true }
      totalAmount: { type: double }
    healthChecks:
      crossObjectInvariants:
        - name: po_min_one_line
          kind: LINK_CARDINALITY
          link: lineItems
          minCount: 1
          severity: CRITICAL
          onFailure: BLOCK_DOWNSTREAM
        - name: po_total_sum_check
          kind: AGGREGATE_EQUALITY
          link: lineItems
          sourceProperty: totalAmount
          targetProperty: amount
          aggregate: sum
          tolerance: 0.01
          severity: CRITICAL
          onFailure: BLOCK_DOWNSTREAM
  - apiName: POLineItem
    primaryKey: lineId
    titleProperty: lineId
    properties:
      lineId: { type: string, required: true }
      poId: { type: string }
      amount: { type: double }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: poHasLineItems
    from: { objectType: PurchaseOrder, apiName: lineItems, cardinality: MANY }
    to: { objectType: POLineItem, apiName: purchaseOrder, cardinality: ONE }
    foreignKey:
      on: POLineItem
      property: poId
`)},
	}, ".")
	if ldiags.HasErrors(false) {
		t.Fatalf("load spec: %v", ldiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile spec: %v", diags)
	}
	ont.Version = 1

	// Create obj tables for this isolated ontology and clean up afterwards.
	poOT := ont.ObjectTypes["PurchaseOrder"]
	lnOT := ont.ObjectTypes["POLineItem"]
	poTbl := poOT.TableName
	lnTbl := lnOT.TableName
	stmts, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatalf("plan DDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(baseCtx, stmt); err != nil {
			t.Fatalf("apply DDL: %v\n%s", err, stmt)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(baseCtx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", lnTbl))
		_, _ = pool.Exec(baseCtx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", poTbl))
		_, _ = pool.Exec(baseCtx, `DELETE FROM ops.health_alert WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
		_, _ = pool.Exec(baseCtx, `DELETE FROM ops.health_check_result WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
	})

	// Seed 3 POs via real column names:
	// - PO-OK: totalAmount=100, lines sum=100 (2 lines) -> valid
	// - PO-EMPTY: totalAmount=50, 0 lines -> violates BOTH LINK_CARDINALITY and AGGREGATE_EQUALITY
	// - PO-MISMATCH: totalAmount=200, lines sum=150 -> satisfies LINK_CARDINALITY, violates AGGREGATE_EQUALITY
	poIDCol := objstore.ColumnName(poOT.Properties["poId"])
	poTotCol := objstore.ColumnName(poOT.Properties["totalAmount"])
	lnIDCol := objstore.ColumnName(lnOT.Properties["lineId"])
	lnPoCol := objstore.ColumnName(lnOT.Properties["poId"])
	lnAmtCol := objstore.ColumnName(lnOT.Properties["amount"])
	if _, err := pool.Exec(baseCtx, fmt.Sprintf(`
INSERT INTO %s ("_org_id", "_pk", "_rid", %q, %q, "_version", "_created_at", "_updated_at") VALUES
  ($1, 'PO-OK', 'ri.object.%s.PurchaseOrder.PO-OK', 'PO-OK', 100.0, 1, now(), now()),
  ($1, 'PO-EMPTY', 'ri.object.%s.PurchaseOrder.PO-EMPTY', 'PO-EMPTY', 50.0, 1, now(), now()),
  ($1, 'PO-MISMATCH', 'ri.object.%s.PurchaseOrder.PO-MISMATCH', 'PO-MISMATCH', 200.0, 1, now(), now())
`, poTbl, poIDCol, poTotCol, ontName, ontName, ontName), orgID); err != nil {
		t.Fatalf("seed POs: %v", err)
	}
	if _, err := pool.Exec(baseCtx, fmt.Sprintf(`
INSERT INTO %s ("_org_id", "_pk", "_rid", %q, %q, %q, "_version", "_created_at", "_updated_at") VALUES
  ($1, 'LN-1', 'ri.object.%s.POLineItem.LN-1', 'LN-1', 'PO-OK', 40.0, 1, now(), now()),
  ($1, 'LN-2', 'ri.object.%s.POLineItem.LN-2', 'LN-2', 'PO-OK', 60.0, 1, now(), now()),
  ($1, 'LN-3', 'ri.object.%s.POLineItem.LN-3', 'LN-3', 'PO-MISMATCH', 150.0, 1, now(), now())
`, lnTbl, lnIDCol, lnPoCol, lnAmtCol, ontName, ontName, ontName), orgID); err != nil {
		t.Fatalf("seed lines: %v", err)
	}

	ev := NewHealthEvaluator(pool)
	rep, err := ev.RunOntology(ctx, ont, "")
	if err != nil {
		t.Fatalf("EvaluateOntology: %v", err)
	}
	if rep.OverallStatus != HealthUnhealthy {
		t.Fatalf("expected overallStatus=UNHEALTHY, got %s", rep.OverallStatus)
	}

	var foundCard, foundAgg bool
	for _, o := range rep.Objects {
		if o.ObjectType != "PurchaseOrder" {
			continue
		}
		for _, chk := range o.Checks {
			if chk.CheckKind != "CROSS_OBJECT_INVARIANT" {
				continue
			}
			switch chk.CheckName {
			case "crossObjectInvariant:po_min_one_line":
				foundCard = true
				if chk.Status != HealthUnhealthy || !chk.CircuitOpen {
					t.Fatalf("expected po_min_one_line UNHEALTHY+CircuitOpen, got %+v", chk)
				}
				if fmt.Sprint(chk.Details["violationCount"]) != "1" {
					t.Fatalf("expected 1 cardinality violation (PO-EMPTY), got %+v", chk.Details)
				}
				if _, hasSamples := chk.Details["samplePKs"]; !hasSamples {
					t.Fatalf("expected admin report to contain samplePKs, got %+v", chk.Details)
				}
			case "crossObjectInvariant:po_total_sum_check":
				foundAgg = true
				if chk.Status != HealthUnhealthy || !chk.CircuitOpen {
					t.Fatalf("expected po_total_sum_check UNHEALTHY+CircuitOpen, got %+v", chk)
				}
				if fmt.Sprint(chk.Details["violationCount"]) != "2" {
					t.Fatalf("expected 2 aggregate equality violations (PO-EMPTY + PO-MISMATCH), got %+v", chk.Details)
				}
			}
		}
	}
	if !foundCard || !foundAgg {
		t.Fatalf("missing expected CROSS_OBJECT_INVARIANT results: card=%v agg=%v report=%+v", foundCard, foundAgg, rep)
	}

	// Non-admin redaction MUST strip samplePKs while keeping invariantKind, link, violationCount.
	rep.WithoutData()
	for _, o := range rep.Objects {
		for _, chk := range o.Checks {
			if chk.CheckKind == "CROSS_OBJECT_INVARIANT" {
				if _, leaked := chk.Details["samplePKs"]; leaked {
					t.Fatalf("WithoutData() leaked samplePKs: %+v", chk.Details)
				}
				if chk.Details["invariantKind"] == nil || chk.Details["violationCount"] == nil {
					t.Fatalf("WithoutData() dropped safe invariant metadata: %+v", chk.Details)
				}
			}
		}
	}
}
