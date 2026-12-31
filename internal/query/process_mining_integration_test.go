//go:build integration

package query

import (
	"context"
	"math"
	"net/http"
	"os"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationProcessMiningSecurityScenarioAndGuardrails(t *testing.T) {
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
  apiName: proc_it
  displayName: Process Mining IT
  cipherChannels:
    - apiName: sealedCh
      displayName: Sealed
      defaultMaskPattern: last4
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      region: { type: string, required: true }
      status:
        type: string
        required: true
        constraints:
          enum: [OPEN, IN_PROGRESS, REVIEW, CLOSED]
      secretStage:
        type: string
        sensitivity: RESTRICTED
        constraints:
          enum: [S1, S2]
      cipherStage:
        type: string
        cipher:
          channel: sealedCh
        constraints:
          enum: [C1, C2]
    stateMachine:
      property: status
      initial: OPEN
      terminalStates: [CLOSED]
      transitions:
        - from: OPEN
          to: IN_PROGRESS
        - from: IN_PROGRESS
          to: REVIEW
        - from: [IN_PROGRESS, REVIEW]
          to: CLOSED
        - from: REVIEW
          to: IN_PROGRESS
    restrictedView:
      combine: ANY
      rules:
        - expr: "region IN actor.groups"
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
	orgACtx := tenant.WithOrg(ctx, "org_proc_a")
	orgBCtx := tenant.WithOrg(ctx, "org_proc_b")

	// Clean previous rows if any for idempotent re-runs.
	for _, octx := range []context.Context{orgACtx, orgBCtx} {
		_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(octx, `DELETE FROM obj_history.object_snapshot WHERE ontology = 'proc_it'`)
			_, _ = tx.Exec(octx, `DELETE FROM obj.proc_it__work_order`)
			return nil
		})
	}

	// Seed Org A objects:
	// - WO-1 (APAC): OPEN -> IN_PROGRESS -> REVIEW -> IN_PROGRESS (rework) -> CLOSED
	// - WO-2 (APAC): OPEN -> IN_PROGRESS (still WIP, SLA breach > 3600s) + duplicate IN_PROGRESS snapshot
	// - WO-3 (APAC, TOP_SECRET marking): hidden from low-marking caller
	// - WO-4 (EMEA): hidden from APAC RestrictedView caller
	if err := tenant.WithTx(orgACtx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(orgACtx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				Changes: map[string]any{"title": "Valve Inspection", "region": "APAC", "status": "CLOSED"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"},
				Changes: map[string]any{"title": "Rotor Balance", "region": "APAC", "status": "IN_PROGRESS"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-3"},
				Changes:  map[string]any{"title": "Classified Turbine", "region": "APAC", "status": "IN_PROGRESS"},
				Markings: []string{"CLASSIFICATION:SECRET"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-4"},
				Changes: map[string]any{"title": "Berlin Check", "region": "EMEA", "status": "OPEN"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed orgA objects: %v", err)
	}

	// Seed Org B object (must never leak into Org A under strict RLS).
	if err := tenant.WithTx(orgBCtx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(orgBCtx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-B1"},
				Changes: map[string]any{"title": "Org B Order", "region": "APAC", "status": "OPEN"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed orgB objects: %v", err)
	}

	baseTS := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	queryTo := baseTS.Add(10 * time.Hour)
	queryFrom := baseTS.Add(-1 * time.Hour)

	insertSnap := func(octx context.Context, orgID, pk string, version int64, status string, markings []string, ts time.Time) {
		t.Helper()
		if markings == nil {
			markings = []string{}
		}
		err := tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(octx, `
INSERT INTO obj_history.object_snapshot
  (org_id, ontology, object_type, pk, version, op, source, actor, action_rid, after_props, after_markings, changed_fields, recorded_at)
VALUES ($1, 'proc_it', 'WorkOrder', $2, $3, 'MODIFY', 'ACTION', 'tester', '', jsonb_build_object('status', $4::text), $5::text[], ARRAY['status'], $6)`,
				orgID, pk, version, status, markings, ts)
			return err
		})
		if err != nil {
			t.Fatalf("insert snapshot %s v%d: %v", pk, version, err)
		}
	}

	// Clear any initial auto snapshots before inserting deterministic timeline.
	for _, octx := range []context.Context{orgACtx, orgBCtx} {
		_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(octx, `DELETE FROM obj_history.object_snapshot WHERE ontology = 'proc_it'`)
			return err
		})
	}

	// WO-1 timeline:
	// t+0h OPEN -> t+1h IN_PROGRESS (dwell 3600s) -> t+3h REVIEW (dwell 7200s) -> t+4h IN_PROGRESS (rework! REVIEW dwell 3600s) -> t+5h CLOSED (IN_PROGRESS dwell 3600s)
	// Total end-to-end cycle for WO-1 = 5h = 18000s.
	insertSnap(orgACtx, "org_proc_a", "WO-1", 1, "OPEN", nil, baseTS)
	insertSnap(orgACtx, "org_proc_a", "WO-1", 2, "IN_PROGRESS", nil, baseTS.Add(1*time.Hour))
	insertSnap(orgACtx, "org_proc_a", "WO-1", 3, "IN_PROGRESS", nil, baseTS.Add(2*time.Hour)) // consecutive duplicate: must be deduplicated by LAG(state)
	insertSnap(orgACtx, "org_proc_a", "WO-1", 4, "REVIEW", nil, baseTS.Add(3*time.Hour))
	insertSnap(orgACtx, "org_proc_a", "WO-1", 5, "IN_PROGRESS", nil, baseTS.Add(4*time.Hour)) // rework loopback
	insertSnap(orgACtx, "org_proc_a", "WO-1", 6, "CLOSED", nil, baseTS.Add(5*time.Hour))

	// WO-2 timeline:
	// t+0h OPEN -> t+2h IN_PROGRESS (stays WIP until queryTo=t+10h -> open WIP dwell = 8h = 28800s -> breaches SLA 5400s!)
	insertSnap(orgACtx, "org_proc_a", "WO-2", 1, "OPEN", nil, baseTS)
	insertSnap(orgACtx, "org_proc_a", "WO-2", 2, "IN_PROGRESS", nil, baseTS.Add(2*time.Hour))
	insertSnap(orgACtx, "org_proc_a", "WO-2", 3, "IN_PROGRESS", nil, baseTS.Add(4*time.Hour)) // consecutive duplicate

	// WO-3 (classified) and WO-4 (EMEA) and WO-B1 (org_proc_b)
	insertSnap(orgACtx, "org_proc_a", "WO-3", 1, "OPEN", []string{"CLASSIFICATION:SECRET"}, baseTS)
	insertSnap(orgACtx, "org_proc_a", "WO-3", 2, "IN_PROGRESS", []string{"CLASSIFICATION:SECRET"}, baseTS.Add(1*time.Hour))
	insertSnap(orgACtx, "org_proc_a", "WO-4", 1, "OPEN", nil, baseTS)
	insertSnap(orgBCtx, "org_proc_b", "WO-B1", 1, "OPEN", nil, baseTS)

	clearances, _ := authz.ParseClearances("sec_admin=RESTRICTED")
	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: clearances,
	}

	apacCaller := Caller{ID: "apac-ops", OrgID: "org_proc_a", Groups: []string{"APAC"}}

	// 1. Baseline query for APAC low-marking caller: must see ONLY WO-1 and WO-2 (NOT WO-3 classified, NOT WO-4 EMEA, NOT WO-B1 org_b).
	res, err := svc.AnalyzeProcessFlow(orgACtx, apacCaller, ProcessAnalyzeRequest{
		ObjectType:          "WorkOrder",
		From:                queryFrom.Format(time.RFC3339),
		To:                  queryTo.Format(time.RFC3339),
		SLAThresholdSeconds: 5400, // 1.5h
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow baseline: %v", err)
	}
	if res.Summary.TotalCases != 2 {
		t.Fatalf("expected 2 visible cases (WO-1, WO-2), got %d (%+v)", res.Summary.TotalCases, res)
	}
	// WO-1 has 4 transitions (OPEN->IN_PROGRESS, IN_PROGRESS->REVIEW, REVIEW->IN_PROGRESS, IN_PROGRESS->CLOSED); WO-2 has 1 (OPEN->IN_PROGRESS) => 5 total transitions.
	if res.Summary.TotalTransitions != 5 {
		t.Fatalf("expected 5 deduplicated transitions, got %d (edges=%+v)", res.Summary.TotalTransitions, res.Edges)
	}
	if math.Abs(res.Summary.ReworkRate-0.5) > 1e-6 {
		t.Fatalf("expected reworkRate=0.5 (1 of 2 cases), got %v", res.Summary.ReworkRate)
	}

	nodeByState := map[string]objstore.ProcessFlowNode{}
	for _, n := range res.Nodes {
		nodeByState[n.State] = n
	}
	inProg := nodeByState["IN_PROGRESS"]
	if inProg.EnteredCount != 3 || inProg.CurrentWIPCount != 1 {
		t.Fatalf("expected IN_PROGRESS entered=3 wip=1, got %+v", inProg)
	}
	// IN_PROGRESS dwells: WO-1 first visit 7200s (>5400), WO-1 rework visit 3600s, WO-2 WIP 28800s (>5400) => 2 SLA breaches out of 3!
	if inProg.SLABreachCount != 2 {
		t.Fatalf("expected IN_PROGRESS slaBreachCount=2, got %+v", inProg)
	}
	if !nodeByState["CLOSED"].IsTerminal || nodeByState["CLOSED"].CurrentWIPCount != 0 {
		t.Fatalf("expected CLOSED terminal with 0 WIP, got %+v", nodeByState["CLOSED"])
	}

	// Verify dynamic rework edge detection on REVIEW -> IN_PROGRESS.
	foundRework := false
	for _, e := range res.Edges {
		if e.FromState == "REVIEW" && e.ToState == "IN_PROGRESS" {
			foundRework = e.IsRework && e.Count == 1
		}
	}
	if !foundRework {
		t.Fatalf("expected rework edge REVIEW -> IN_PROGRESS (isRework=true, count=1), got %+v", res.Edges)
	}

	// Average, median, 90th percentile and SLA breaches of a transition are separate numbers. A caller who may see WO-3
	// has three OPEN -> IN_PROGRESS transitions of 3600 s (WO-1), 7200 s (WO-2) and 3600 s (WO-3), and cycles of
	// 18000 s, 36000 s and 36000 s.
	cleared := apacCaller
	cleared.Markings = []string{"CLASSIFICATION:SECRET"}
	timed, err := svc.AnalyzeProcessFlow(orgACtx, cleared, ProcessAnalyzeRequest{
		ObjectType:          "WorkOrder",
		From:                queryFrom.Format(time.RFC3339),
		To:                  queryTo.Format(time.RFC3339),
		SLAThresholdSeconds: 5400,
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow with marking: %v", err)
	}
	if sum := timed.Summary; math.Abs(sum.AvgCycleSeconds-30000) > 1e-3 || math.Abs(sum.MedianCycleSeconds-36000) > 1e-3 {
		t.Errorf("cycle average %v and median %v, want 30000 and 36000", sum.AvgCycleSeconds, sum.MedianCycleSeconds)
	}
	i := slices.IndexFunc(timed.Edges, func(e objstore.ProcessFlowEdge) bool { return e.FromState == "OPEN" && e.ToState == "IN_PROGRESS" })
	if i < 0 {
		t.Fatalf("no OPEN -> IN_PROGRESS edge in %+v", timed.Edges)
	}
	if e := timed.Edges[i]; e.Count != 3 || math.Abs(e.MedianTransitionSeconds-3600) > 1e-3 || math.Abs(e.AvgTransitionSeconds-4800) > 1e-3 ||
		math.Abs(e.P90TransitionSeconds-6480) > 1e-3 || e.SLABreachCount != 1 {
		t.Errorf("edge %+v, want 3 transitions, median 3600, average 4800, P90 6480 and 1 SLA breach", e)
	}

	// Ensure hidden PKs never appear in topVariants.samplePks.
	for _, v := range res.TopVariants {
		for _, forbidden := range []string{"WO-3", "WO-4", "WO-B1"} {
			if slices.Contains(v.SamplePKs, forbidden) {
				t.Fatalf("forbidden PK %q leaked into variant samplePks: %+v", forbidden, v)
			}
		}
	}

	// 2. Field-level guards: 403 FIELD_NOT_PERMITTED & 400 CIPHER_FIELD_NOT_QUERYABLE.
	if _, err := svc.AnalyzeProcessFlow(orgACtx, apacCaller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "secretStage",
	}); apperr.As(err) == nil || apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED, got %v", err)
	}
	if _, err := svc.AnalyzeProcessFlow(orgACtx, apacCaller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "cipherStage",
	}); apperr.As(err) == nil || apperr.As(err).HTTPStatus != http.StatusBadRequest || apperr.As(err).Code != "CIPHER_FIELD_NOT_QUERYABLE" {
		t.Fatalf("expected 400 CIPHER_FIELD_NOT_QUERYABLE, got %v", err)
	}

	// 3. CoW Scenario overlay: close WO-2 in scenario + create new WO-99 in OPEN.
	// Expected delta: IN_PROGRESS currentWipCount drops 1 -> 0, CLOSED enteredCount rises 1 -> 2,
	// OPEN currentWipCount rises 0 -> 1, totalCases rises 2 -> 3, scenarioId == "sc_proc_whatif".
	ov := &objstore.ScenarioOverlay{
		ScenarioID: "", // in-memory overlay path (exercises full SQL rewrite without requiring edits.scenario row)
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"WorkOrder": {
				"WO-2": {
					ObjectType: "WorkOrder",
					ObjectPK:   "WO-2",
					Op:         objstore.OpModify,
					FullProps:  map[string]any{"orderId": "WO-2", "title": "Rotor Balance", "region": "APAC", "status": "CLOSED"},
					PropsDelta: map[string]any{"status": "CLOSED"},
				},
				"WO-99": {
					ObjectType: "WorkOrder",
					ObjectPK:   "WO-99",
					Op:         objstore.OpCreate,
					FullProps:  map[string]any{"orderId": "WO-99", "title": "Scenario Created", "region": "APAC", "status": "OPEN"},
				},
			},
		},
	}
	scenCtx := objstore.WithScenarioOverlay(orgACtx, ov)
	scenRes, err := svc.AnalyzeProcessFlow(scenCtx, apacCaller, ProcessAnalyzeRequest{
		ObjectType:          "WorkOrder",
		From:                queryFrom.Format(time.RFC3339),
		To:                  queryTo.Format(time.RFC3339),
		SLAThresholdSeconds: 5400,
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow scenario overlay: %v", err)
	}
	if scenRes.Summary.TotalCases != 3 {
		t.Fatalf("expected 3 cases under scenario overlay, got %d (%+v)", scenRes.Summary.TotalCases, scenRes)
	}
	scenNodes := map[string]objstore.ProcessFlowNode{}
	for _, n := range scenRes.Nodes {
		scenNodes[n.State] = n
	}
	if scenNodes["IN_PROGRESS"].CurrentWIPCount != 0 {
		t.Fatalf("expected IN_PROGRESS WIP to drop to 0 in scenario, got %+v", scenNodes["IN_PROGRESS"])
	}
	if scenNodes["CLOSED"].EnteredCount != 2 {
		t.Fatalf("expected CLOSED enteredCount=2 in scenario, got %+v", scenNodes["CLOSED"])
	}
	if scenNodes["OPEN"].CurrentWIPCount != 1 {
		t.Fatalf("expected OPEN WIP=1 from scenario-created WO-99, got %+v", scenNodes["OPEN"])
	}

	// 4. Guardrail enforcement: 422 PROCESS_QUERY_WINDOW_TOO_LARGE on maxCases and maxEvents.
	if _, err := svc.AnalyzeProcessFlow(orgACtx, apacCaller, ProcessAnalyzeRequest{
		ObjectType: "WorkOrder",
		From:       queryFrom.Format(time.RFC3339),
		To:         queryTo.Format(time.RFC3339),
		MaxCases:   1,
	}); apperr.As(err) == nil || apperr.As(err).HTTPStatus != http.StatusUnprocessableEntity || apperr.As(err).Code != "PROCESS_QUERY_WINDOW_TOO_LARGE" {
		t.Fatalf("expected 422 PROCESS_QUERY_WINDOW_TOO_LARGE on maxCases=1, got %v", err)
	}
	if _, err := svc.AnalyzeProcessFlow(orgACtx, apacCaller, ProcessAnalyzeRequest{
		ObjectType: "WorkOrder",
		From:       queryFrom.Format(time.RFC3339),
		To:         queryTo.Format(time.RFC3339),
		MaxEvents:  3,
	}); apperr.As(err) == nil || apperr.As(err).HTTPStatus != http.StatusUnprocessableEntity || apperr.As(err).Code != "PROCESS_QUERY_WINDOW_TOO_LARGE" {
		t.Fatalf("expected 422 PROCESS_QUERY_WINDOW_TOO_LARGE on maxEvents=3, got %v", err)
	}
}
