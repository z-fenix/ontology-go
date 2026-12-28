//go:build integration

package query

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestTimeSeriesRollupBatchPushdownSecurityAndFailClosed(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	extDSN, extPool := namedSourceDatabase(t, "onto_tsp_ext_verify")
	t.Setenv("EXT_TS_PG_DSN", extDSN)
	t.Setenv("ONTO_DB_DSN", dsn)

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	t.Cleanup(func() {
		extPool.Close()
		_, _ = pool.Exec(context.Background(), `DROP DATABASE IF EXISTS onto_tsp_ext_verify WITH (FORCE)`)
	})

	// Create a dedicated external telemetry schema/table in the separate external DB (never inside platform PG).
	for _, stmt := range []string{
		`CREATE SCHEMA IF NOT EXISTS ext_ts_verify`,
		`DROP TABLE IF EXISTS ext_ts_verify.engine_egt_samples`,
		`CREATE TABLE ext_ts_verify.engine_egt_samples (
			series_id TEXT NOT NULL,
			ts TIMESTAMPTZ NOT NULL,
			value DOUBLE PRECISION
		)`,
		`CREATE INDEX ix_ext_ts_verify_sid_ts ON ext_ts_verify.engine_egt_samples (series_id, ts)`,
	} {
		if _, err := extPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("prepare ext telemetry table: %v", err)
		}
	}

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: quiver_tsp_int
  displayName: Quiver TSP Integration
  connectors:
    extTs:
      kind: postgres
      dsnRef: env://EXT_TS_PG_DSN
    brokenTs:
      kind: postgres
      dsnRef: env://EXT_TS_PG_DSN
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    restrictedView:
      combine: ALL
      bypassRoles: ["hq_ops"]
      rules:
        - expr: "region == actor.department"
    properties:
      tail: { type: string, required: true }
      region: { type: string }
      fleet: { type: string }
      secretTag: { type: string, sensitivity: CONFIDENTIAL }
      egt:
        type: timeseries
        sensitivity: INTERNAL
        timeseries:
          connector: extTs
          table: ext_ts_verify.engine_egt_samples
          defaultInterval: 15m
          defaultUnit: degC
      brokenEgt:
        type: timeseries
        sensitivity: INTERNAL
        timeseries:
          connector: brokenTs
          table: ext_ts_verify.missing_table
          defaultInterval: 15m
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatalf("load spec: %v", ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile spec: %v", diags)
	}
	ont.Version = 1

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}
	store := objstore.New(pool)

	orgA := "default"
	orgB := "org-tsp-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	applyEdits := func(c context.Context, edits []objstore.Edit) {
		t.Helper()
		if err := tenant.WithTx(c, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(c, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatalf("ApplyEdits: %v", err)
		}
	}

	// Seed 4 objects in orgA (3 EAST, 1 NORTH) + 1 object in orgB (strict tenant isolation).
	applyEdits(ctxA, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-1"},
			Changes: map[string]any{"tail": "AC-1", "region": "EAST", "fleet": "A350", "secretTag": "SEC-1", "egt": map[string]any{"seriesId": "s-ac1"}, "brokenEgt": map[string]any{"seriesId": "s-broken-1"}}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-2"},
			Changes: map[string]any{"tail": "AC-2", "region": "EAST", "fleet": "A350", "secretTag": "SEC-2", "egt": map[string]any{"seriesId": "s-ac2"}}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-3"},
			Changes: map[string]any{"tail": "AC-3", "region": "EAST", "fleet": "B787", "secretTag": "SEC-3"}}, // unset timeseries pointer (NULL)
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-NORTH"},
			Changes: map[string]any{"tail": "AC-NORTH", "region": "NORTH", "fleet": "B787", "secretTag": "SEC-N", "egt": map[string]any{"seriesId": "s-north"}}},
	})
	applyEdits(ctxB, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-ORGB"},
			Changes: map[string]any{"tail": "AC-ORGB", "region": "EAST", "fleet": "A350", "egt": map[string]any{"seriesId": "s-orgb"}}},
	})

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	// Seed external PG telemetry samples across 2 15-minute buckets [12:00, 12:15) and [12:15, 12:30).
	samples := []struct {
		sid string
		ts  time.Time
		val float64
	}{
		{"s-ac1", base.Add(1 * time.Minute), 600},
		{"s-ac1", base.Add(10 * time.Minute), 620}, // avg=610, last=620
		{"s-ac2", base.Add(2 * time.Minute), 680},
		{"s-ac2", base.Add(12 * time.Minute), 700}, // avg=690, last=700
		{"s-north", base.Add(5 * time.Minute), 900},
		{"s-orgb", base.Add(5 * time.Minute), 999},
		// Second bucket [12:15, 12:30):
		{"s-ac1", base.Add(16 * time.Minute), 630},
		{"s-ac2", base.Add(20 * time.Minute), 710},
		{"s-north", base.Add(20 * time.Minute), 910},
	}
	for _, sm := range samples {
		if _, err := extPool.Exec(ctx, `INSERT INTO ext_ts_verify.engine_egt_samples (series_id, ts, value) VALUES ($1, $2, $3)`, sm.sid, sm.ts, sm.val); err != nil {
			t.Fatalf("insert telemetry sample: %v", err)
		}
	}

	u, err := url.Parse(extDSN)
	if err != nil {
		t.Fatal(err)
	}
	egress := secrets.NewEgressStore(pool)
	if _, err := egress.UpsertPolicy(ctxA, "test", secrets.EgressPolicy{AllowedHosts: []string{u.Host}}); err != nil {
		t.Fatalf("upsert egress policy: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM oms.egress_policy`) })
	vexec := NewVirtualTableExecutor(secretValues{"env://EXT_TS_PG_DSN": extDSN}, pool)
	vexec.Egress = egress
	t.Cleanup(vexec.Close)
	svc := &Service{
		Ontologies: stubOntSource{ont: ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{},
		Compass:    compassguard.New(pool),
		Virtual:    vexec,
	}

	eastCaller := Caller{ID: "east_ops", OrgID: orgA, Kind: "USER", Clearance: "INTERNAL", Department: "EAST"}
	hqCaller := Caller{ID: "hq_ops", OrgID: orgA, Kind: "USER", Clearance: "CONFIDENTIAL", Department: "HQ", Groups: []string{"hq_ops"}}

	// 1. EAST caller sees ONLY AC-1, AC-2, AC-3 (RestrictedView hides AC-NORTH; strict RLS hides AC-ORGB).
	resAvg, err := svc.RollupTimeSeries(ctxA, eastCaller, TimeSeriesRollupRequest{
		ObjectSet:    objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:     "egt",
		From:         base.Format(time.RFC3339),
		To:           base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:     "15m",
		PerObjectAgg: "avg",
		FleetMetrics: []string{"mean", "min", "max", "p50", "p95", "count"},
		GroupBy:      "fleet",
	})
	if err != nil {
		t.Fatalf("RollupTimeSeries PG avg: %v", err)
	}
	if resAvg.EvaluatedObjects != 3 || resAvg.SeriesWithData != 2 || resAvg.EmptySeriesCount != 1 {
		t.Fatalf("unexpected EAST counts: evaluated=%d withData=%d empty=%d", resAvg.EvaluatedObjects, resAvg.SeriesWithData, resAvg.EmptySeriesCount)
	}
	// Bucket 0: AC-1 avg=610, AC-2 avg=690 -> mean=650, min=610, max=690, p50=650, p95=686, count=2 (AC-NORTH 900 & AC-ORGB 999 excluded!).
	if len(resAvg.Buckets) != 2 {
		t.Fatalf("expected 2 buckets, got %+v", resAvg.Buckets)
	}
	b0 := resAvg.Buckets[0]
	if b0.Count != 2 || math.Abs(b0.Metrics["mean"]-650) > 1e-6 || b0.Metrics["min"] != 610 || b0.Metrics["max"] != 690 || math.Abs(b0.Metrics["p95"]-686) > 1e-6 {
		t.Fatalf("unexpected bucket 0 metrics: %+v", b0)
	}
	if len(resAvg.Groups) != 2 || resAvg.Groups[0].GroupKey != "A350" || resAvg.Groups[0].SeriesWithData != 2 || resAvg.Groups[1].GroupKey != "B787" || resAvg.Groups[1].EmptySeriesCount != 1 {
		t.Fatalf("unexpected groupBy cohorts: %+v", resAvg.Groups)
	}

	// 2. Verify perObjectAgg=last pushdown (AC-1 last=620, AC-2 last=700 -> mean=660).
	resLast, err := svc.RollupTimeSeries(ctxA, eastCaller, TimeSeriesRollupRequest{
		ObjectSet:    objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:     "egt",
		From:         base.Format(time.RFC3339),
		To:           base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:     "15m",
		PerObjectAgg: "last",
		FleetMetrics: []string{"mean"},
	})
	if err != nil {
		t.Fatalf("RollupTimeSeries PG last: %v", err)
	}
	if len(resLast.Buckets) != 2 || math.Abs(resLast.Buckets[0].Metrics["mean"]-660) > 1e-6 {
		t.Fatalf("expected perObjectAgg=last mean=660, got %+v", resLast.Buckets)
	}

	// 3. X-Onto-Scenario CoW overlay: move AC-2 into cohort B787 inside Scenario -> cohort B787 gains AC-2!
	ov := &objstore.ScenarioOverlay{
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"Aircraft": {
				"AC-2": {
					ObjectType: "Aircraft", ObjectPK: "AC-2", Op: objstore.OpModify, SimVersion: 2,
					FullProps: map[string]any{"tail": "AC-2", "region": "EAST", "fleet": "B787", "egt": map[string]any{"seriesId": "s-ac2"}},
				},
			},
		},
	}
	scRes, err := svc.RollupTimeSeries(objstore.WithScenarioOverlay(ctxA, ov), eastCaller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		From:      base.Format(time.RFC3339),
		To:        base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:  "15m",
		GroupBy:   "fleet",
	})
	if err != nil {
		t.Fatalf("RollupTimeSeries Scenario CoW: %v", err)
	}
	if len(scRes.Groups) != 2 || scRes.Groups[0].GroupKey != "A350" || scRes.Groups[0].SeriesWithData != 1 || scRes.Groups[1].GroupKey != "B787" || scRes.Groups[1].SeriesWithData != 1 {
		t.Fatalf("expected Scenario CoW cohort shift (1 A350, 1 B787 with data), got %+v", scRes.Groups)
	}

	// 4. Fail-closed 502/503 TIMESERIES_SOURCE_UNAVAILABLE when external table is missing/unavailable.
	_, err = svc.RollupTimeSeries(ctxA, eastCaller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "brokenEgt",
		From:      base.Format(time.RFC3339),
		To:        base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:  "15m",
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || (ae.HTTPStatus != http.StatusBadGateway && ae.HTTPStatus != http.StatusServiceUnavailable) || ae.Code != "TIMESERIES_SOURCE_UNAVAILABLE" {
		t.Fatalf("expected 502/503 TIMESERIES_SOURCE_UNAVAILABLE for broken external PG table, got %v", err)
	}

	// 5. Compass trash denial -> 409 RESOURCE_IN_TRASH.
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxA, `INSERT INTO oms.project (id, org_id, slug, display_name, trashed_at) VALUES ('proj-tsp-trash', $1, 'proj-tsp-trash', 'Trashed TSP', now())`, orgA); err != nil {
			return err
		}
		_, err := tx.Exec(ctxA, `INSERT INTO oms.project_resource (id, org_id, project_id, resource_kind, ontology, resource_id) VALUES ('pr-tsp-trash', $1, 'proj-tsp-trash', 'ONTOLOGY', $2, $2)`, orgA, ont.APIName)
		return err
	}); err != nil {
		t.Fatalf("seed trashed Compass folder: %v", err)
	}
	_, err = svc.RollupTimeSeries(ctxA, hqCaller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		Interval:  "15m",
	})
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusConflict || ae.Code != "RESOURCE_IN_TRASH" {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH, got %v", err)
	}
	_ = tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctxA, `DELETE FROM oms.project_resource WHERE org_id = $1 AND project_id = 'proj-tsp-trash'`, orgA)
		_, _ = tx.Exec(ctxA, `DELETE FROM oms.project WHERE org_id = $1 AND id = 'proj-tsp-trash'`, orgA)
		return nil
	})

	// 6. Zero unauthorized count leak: insert 205 NORTH rows so HQ sees > 200 -> 422 TIMESERIES_OBJECTSET_TOO_LARGE,
	//    while EAST still sees only 3 visible rows and SUCCEEDS with 200 OK!
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctxA, `
INSERT INTO `+ont.ObjectTypes["Aircraft"].TableName+` (_org_id, _pk, _rid, _version, _markings, _edited_props, _deleted, tail, region, fleet, egt)
SELECT $1, 'AC-N-' || g::text, 'ri.object.Aircraft.AC-N-' || g::text, 1, '{}'::text[], '{}'::jsonb, false,
       'AC-N-' || g::text, 'NORTH', 'B787', jsonb_build_object('seriesId', 's-n-' || g::text)
FROM generate_series(1, 205) AS g`, orgA)
		return err
	}); err != nil {
		t.Fatalf("bulk insert 205 NORTH aircraft: %v", err)
	}
	_, err = svc.RollupTimeSeries(ctxA, hqCaller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		From:      base.Format(time.RFC3339),
		To:        base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:  "15m",
	})
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "TIMESERIES_OBJECTSET_TOO_LARGE" {
		t.Fatalf("expected 422 TIMESERIES_OBJECTSET_TOO_LARGE for HQ (>200 visible), got %v", err)
	}
	eastStillOK, err := svc.RollupTimeSeries(ctxA, eastCaller, TimeSeriesRollupRequest{
		ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
		Property:  "egt",
		From:      base.Format(time.RFC3339),
		To:        base.Add(30 * time.Minute).Format(time.RFC3339),
		Interval:  "15m",
	})
	if err != nil || eastStillOK.EvaluatedObjects != 3 {
		t.Fatalf("expected EAST caller to remain trimmed to 3 visible objects without 422 leak, got err=%v res=%+v", err, eastStillOK)
	}

	// Clean up test rows.
	for _, oc := range []context.Context{ctxA, ctxB} {
		_ = tenant.WithTx(oc, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(oc, `DELETE FROM `+ont.ObjectTypes["Aircraft"].TableName+` WHERE _org_id = $1`, tenant.OrgFrom(oc))
			return nil
		})
	}
	_ = fmt.Sprintf("verified")
}
