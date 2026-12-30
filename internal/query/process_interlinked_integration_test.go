//go:build integration

package query

import (
	"context"
	"math"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationInterlinkedProcessMiningAndTopologyAnalytics(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	files, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: chain_proc_it
  displayName: Interlinked Supply Process IT
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Requisition
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      region: { type: string, required: true }
      secretBucket:
        type: string
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          rules:
            - "'audit_team' IN actor.groups"
      status:
        type: string
        required: true
        constraints:
          enum: [DRAFT, APPROVED]
    stateMachine:
      property: status
      initial: DRAFT
      terminalStates: [APPROVED]
      transitions:
        - from: DRAFT
          to: APPROVED
  - apiName: PurchaseOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      reqId: { type: string, required: true }
      status:
        type: string
        required: true
        constraints:
          enum: [ISSUED, CONFIRMED]
    stateMachine:
      property: status
      initial: ISSUED
      terminalStates: [CONFIRMED]
      transitions:
        - from: ISSUED
          to: CONFIRMED
  - apiName: Shipment
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      poId: { type: string, required: true }
      carrier: { type: string, required: true }
      status:
        type: string
        required: true
        constraints:
          enum: [DISPATCHED, DELIVERED]
    stateMachine:
      property: status
      initial: DISPATCHED
      terminalStates: [DELIVERED]
      transitions:
        - from: DISPATCHED
          to: DELIVERED
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: reqToPo
    from: { objectType: Requisition, apiName: orders, cardinality: MANY }
    to: { objectType: PurchaseOrder, apiName: requisition, cardinality: ONE }
    foreignKey: { on: PurchaseOrder, property: reqId }
  - apiName: poToShipment
    from: { objectType: PurchaseOrder, apiName: shipments, cardinality: MANY }
    to: { objectType: Shipment, apiName: purchaseOrder, cardinality: ONE }
    foreignKey: { on: Shipment, property: poId }
`)},
	}, "")
	ont, d2 := spec.Compile(files)
	if all := append(d1, d2...); all.HasErrors(false) {
		t.Fatalf("compile: %s", all)
	}
	ont.Version = 1

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("ddl: %v", err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec ddl: %v\n%s", err, stmt)
		}
	}

	store := objstore.New(pool)
	orgCtx := tenant.WithOrg(ctx, "org_chain_it")
	_ = tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(orgCtx, `DELETE FROM obj_history.object_snapshot WHERE ontology = 'chain_proc_it'`)
		_, _ = tx.Exec(orgCtx, `DELETE FROM obj.chain_proc_it__shipment`)
		_, _ = tx.Exec(orgCtx, `DELETE FROM obj.chain_proc_it__purchase_order`)
		_, _ = tx.Exec(orgCtx, `DELETE FROM obj.chain_proc_it__requisition`)
		return nil
	})

	// 4 end-to-end cases:
	// - R1 -> PO1 -> SHP1 (FastAir, APAC, total 2h = 7200s, compliant)
	// - R2 -> PO2 -> SHP2 (FastAir, APAC, total 2.5h = 9000s, compliant)
	// - R3 -> PO3 -> SHP3 (SlowSea, EMEA, total 12h = 43200s, SLA violated > 14400s)
	// - R4 -> PO4 (no Shipment yet, EMEA, WIP > 14400s -> SLA violated)
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(orgCtx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Requisition", PK: "R1"}, Changes: map[string]any{"region": "APAC", "secretBucket": "VIP", "status": "APPROVED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Requisition", PK: "R2"}, Changes: map[string]any{"region": "APAC", "secretBucket": "VIP", "status": "APPROVED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Requisition", PK: "R3"}, Changes: map[string]any{"region": "EMEA", "secretBucket": "RISKY", "status": "APPROVED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Requisition", PK: "R4"}, Changes: map[string]any{"region": "EMEA", "secretBucket": "RISKY", "status": "APPROVED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO1"}, Changes: map[string]any{"reqId": "R1", "status": "CONFIRMED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO2"}, Changes: map[string]any{"reqId": "R2", "status": "CONFIRMED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO3"}, Changes: map[string]any{"reqId": "R3", "status": "CONFIRMED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO4"}, Changes: map[string]any{"reqId": "R4", "status": "CONFIRMED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP1"}, Changes: map[string]any{"poId": "PO1", "carrier": "FastAir", "status": "DELIVERED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP2"}, Changes: map[string]any{"poId": "PO2", "carrier": "FastAir", "status": "DELIVERED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP3"}, Changes: map[string]any{"poId": "PO3", "carrier": "SlowSea", "status": "DELIVERED"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed objects: %v", err)
	}

	baseTS := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	queryFrom := baseTS.Add(-1 * time.Hour)
	queryTo := baseTS.Add(20 * time.Hour)

	insertSnap := func(typ, pk string, ver int64, status string, ts time.Time) {
		t.Helper()
		err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(orgCtx, `
INSERT INTO obj_history.object_snapshot
  (org_id, ontology, object_type, pk, version, op, source, actor, action_rid, after_props, after_markings, changed_fields, recorded_at)
VALUES ('org_chain_it', 'chain_proc_it', $1, $2, $3, 'MODIFY', 'ACTION', 'tester', '', jsonb_build_object('status', $4::text), '{}'::text[], ARRAY['status'], $5)`,
				typ, pk, ver, status, ts)
			return err
		})
		if err != nil {
			t.Fatalf("insertSnap %s/%s: %v", typ, pk, err)
		}
	}

	// R1 -> PO1 -> SHP1 (2h total)
	insertSnap("Requisition", "R1", 1, "DRAFT", baseTS)
	insertSnap("Requisition", "R1", 2, "APPROVED", baseTS.Add(30*time.Minute))
	insertSnap("PurchaseOrder", "PO1", 1, "ISSUED", baseTS.Add(60*time.Minute))
	insertSnap("Shipment", "SHP1", 1, "DISPATCHED", baseTS.Add(90*time.Minute))
	insertSnap("Shipment", "SHP1", 2, "DELIVERED", baseTS.Add(120*time.Minute))

	// R2 -> PO2 -> SHP2 (2.5h total)
	insertSnap("Requisition", "R2", 1, "DRAFT", baseTS)
	insertSnap("Requisition", "R2", 2, "APPROVED", baseTS.Add(30*time.Minute))
	insertSnap("PurchaseOrder", "PO2", 1, "ISSUED", baseTS.Add(60*time.Minute))
	insertSnap("Shipment", "SHP2", 1, "DISPATCHED", baseTS.Add(90*time.Minute))
	insertSnap("Shipment", "SHP2", 2, "DELIVERED", baseTS.Add(150*time.Minute))

	// R3 -> PO3 -> SHP3 (12h total -> SLA violated > 4h)
	insertSnap("Requisition", "R3", 1, "DRAFT", baseTS)
	insertSnap("Requisition", "R3", 2, "APPROVED", baseTS.Add(1*time.Hour))
	insertSnap("PurchaseOrder", "PO3", 1, "ISSUED", baseTS.Add(4*time.Hour))
	insertSnap("Shipment", "SHP3", 1, "DISPATCHED", baseTS.Add(6*time.Hour))
	insertSnap("Shipment", "SHP3", 2, "DELIVERED", baseTS.Add(12*time.Hour))

	// R4 -> PO4 (no Shipment; WIP until queryTo=20h -> SLA violated > 4h)
	insertSnap("Requisition", "R4", 1, "DRAFT", baseTS)
	insertSnap("PurchaseOrder", "PO4", 1, "ISSUED", baseTS.Add(2*time.Hour))

	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      store,
		Authz:      authz.AllowAll{},
	}

	// 1. Interlinked 3-stage process mining + Root-Cause Lift Ratio + Cell Masking guard for non-auditor
	res, err := svc.AnalyzeProcessFlow(orgCtx, Caller{ID: "alice", Groups: []string{"ops"}}, ProcessAnalyzeRequest{
		Stages: []objstore.ProcessStageSpec{
			{ObjectType: "Requisition", StateProperty: "status"},
			{ObjectType: "PurchaseOrder", StateProperty: "status", LinkFromPrev: "reqToPo"},
			{ObjectType: "Shipment", StateProperty: "status", LinkFromPrev: "poToShipment"},
		},
		RootCauseDimensions: []string{"region", "Shipment.carrier", "secretBucket"},
		From:                queryFrom.Format(time.RFC3339),
		To:                  queryTo.Format(time.RFC3339),
		SLAThresholdSeconds: 4 * 3600,
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow interlinked failed: %v", err)
	}
	if res.Summary.TotalCases != 4 || res.Summary.ViolatedCases != 2 {
		t.Fatalf("expected 4 cases / 2 violated, got %+v", res.Summary)
	}
	if len(res.StageFunnel) != 3 {
		t.Fatalf("expected 3 funnel stages, got %d", len(res.StageFunnel))
	}
	if res.StageFunnel[0].ReachedCases != 4 || res.StageFunnel[1].ReachedCases != 4 || res.StageFunnel[2].ReachedCases != 3 {
		t.Fatalf("unexpected stage funnel counts: %+v", res.StageFunnel)
	}
	if math.Abs(res.StageFunnel[2].ConversionFromStart-0.75) > 1e-4 {
		t.Fatalf("expected stage 2 conversion 0.75, got %f", res.StageFunnel[2].ConversionFromStart)
	}
	// Cycles: 7200 s, 9000 s, 43200 s and 72000 s. Requisitions were approved after 1800 s, 1800 s and 3600 s;
	// PO3 waited 7200 s and SHP3 travelled 21600 s, longer than the SLA of 14400 s.
	if sum := res.Summary; math.Abs(sum.AvgCycleSeconds-32850) > 1e-3 || math.Abs(sum.MedianCycleSeconds-26100) > 1e-3 {
		t.Errorf("cycle average %v and median %v, want 32850 and 26100", sum.AvgCycleSeconds, sum.MedianCycleSeconds)
	}
	for _, e := range res.Edges {
		switch e.FromState + " -> " + e.ToState {
		case "Requisition:DRAFT -> Requisition:APPROVED":
			if math.Abs(e.MedianTransitionSeconds-1800) > 1e-3 || math.Abs(e.AvgTransitionSeconds-2400) > 1e-3 || math.Abs(e.P90TransitionSeconds-3240) > 1e-3 || e.SLABreachCount != 0 {
				t.Errorf("edge %+v, want median 1800, average 2400, P90 3240 and no SLA breach", e)
			}
		case "Shipment:DISPATCHED -> Shipment:DELIVERED":
			if e.Count != 3 || e.SLABreachCount != 1 {
				t.Errorf("edge %+v, want 3 transitions and 1 SLA breach", e)
			}
		}
	}
	sawCross := false
	for _, e := range res.Edges {
		if e.IsCrossObject {
			sawCross = true
		}
	}
	if !sawCross {
		t.Fatalf("expected at least one IsCrossObject edge, got %+v", res.Edges)
	}
	var sawEMEA, sawSlowSea bool
	for _, rc := range res.RootCauseAttributions {
		if rc.Dimension == "secretBucket" {
			t.Fatalf("masked cell property secretBucket leaked into rootCauseAttributions for non-auditor: %+v", rc)
		}
		if rc.Dimension == "region" && rc.Value == "EMEA" && math.Abs(rc.LiftRatio-2.0) < 1e-4 {
			sawEMEA = true
		}
		if rc.Dimension == "Shipment.carrier" && rc.Value == "SlowSea" && math.Abs(rc.LiftRatio-2.0) < 1e-4 {
			sawSlowSea = true
		}
	}
	if !sawEMEA || !sawSlowSea {
		t.Fatalf("expected EMEA and SlowSea lift=2.0 in attributions, got %+v", res.RootCauseAttributions)
	}

	// Authorized audit_team caller sees secretBucket attributions cleanly!
	auditRes, err := svc.AnalyzeProcessFlow(orgCtx, Caller{ID: "auditor", Groups: []string{"audit_team"}}, ProcessAnalyzeRequest{
		Stages: []objstore.ProcessStageSpec{
			{ObjectType: "Requisition", StateProperty: "status"},
			{ObjectType: "PurchaseOrder", StateProperty: "status", LinkFromPrev: "reqToPo"},
			{ObjectType: "Shipment", StateProperty: "status", LinkFromPrev: "poToShipment"},
		},
		RootCauseDimensions: []string{"secretBucket"},
		From:                queryFrom.Format(time.RFC3339),
		To:                  queryTo.Format(time.RFC3339),
		SLAThresholdSeconds: 4 * 3600,
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow audit_team failed: %v", err)
	}
	if len(auditRes.RootCauseAttributions) != 2 || auditRes.RootCauseAttributions[0].Value != "RISKY" || math.Abs(auditRes.RootCauseAttributions[0].LiftRatio-2.0) > 1e-4 {
		t.Fatalf("expected audit_team to see RISKY lift=2.0, got %+v", auditRes.RootCauseAttributions)
	}

	// 2. Real PG 19 Topology Analytics + Motif Matching on the 3-hop chain R3 -> PO3 -> SHP3
	topo, err := svc.AnalyzeGraphTopology(orgCtx, Caller{ID: "alice"}, GraphAnalyticsRequest{
		Seeds:   []GraphNodeRef{{ObjectType: "Requisition", PK: "R3"}},
		MaxHops: 3,
	})
	if err != nil {
		t.Fatalf("AnalyzeGraphTopology PG failed: %v", err)
	}
	if topo.NodeCount != 3 || topo.EdgeCount != 2 || topo.ComponentCount != 1 {
		t.Fatalf("unexpected PG topology counts: %+v", topo)
	}
	motifs, err := svc.MatchGraphMotifs(orgCtx, Caller{ID: "alice"}, GraphMotifRequest{
		Seeds: []GraphNodeRef{{ObjectType: "Requisition", PK: "R3"}},
		Hops: []GraphMotifHop{
			{FromType: "Requisition", Link: "reqToPo", Direction: "OUTBOUND", ToType: "PurchaseOrder"},
			{FromType: "PurchaseOrder", Link: "poToShipment", Direction: "OUTBOUND", ToType: "Shipment", NodeWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "carrier", Value: "SlowSea"}}},
		},
	})
	if err != nil {
		t.Fatalf("MatchGraphMotifs PG failed: %v", err)
	}
	if motifs.MatchCount != 1 || motifs.Paths[0].Nodes[2].PK != "SHP3" {
		t.Fatalf("expected 1 motif match ending at SHP3, got %+v", motifs)
	}
}
