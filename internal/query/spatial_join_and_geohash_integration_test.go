//go:build integration

package query

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"testing/fstest"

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

type spatialOrgSecrets map[string]string

func (s spatialOrgSecrets) Secret(_ context.Context, ref string) (string, error) {
	if v, ok := s[ref]; ok {
		return v, nil
	}
	return "", secrets.ErrNotFound
}

func (s spatialOrgSecrets) OrganizationSecret(_ context.Context, ref string) (string, error) {
	if v, ok := s[ref]; ok {
		return v, nil
	}
	return "", secrets.ErrNotFound
}

type spatialAuthzStub struct {
	deny map[string]bool
}

func (a *spatialAuthzStub) Check(_ context.Context, user, relation, object string) (bool, error) {
	if a.deny[user+"|"+relation+"|"+object] {
		return false, nil
	}
	return true, nil
}

func TestSpatialSearchAroundGeohashClusteringSecurityAndScenarioOverlay(t *testing.T) {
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

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: atlas_spatial_int
  displayName: Atlas Spatial Integration
  connectors:
    extPg:
      kind: postgres
      dsnRef: vault://extPg
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: StormZone
    primaryKey: zoneId
    titleProperty: name
    authz:
      fgaType: storm_zone
      tuples: []
    restrictedView:
      combine: ALL
      bypassRoles: ["hq_ops"]
      rules:
        - expr: "region == actor.department"
    properties:
      zoneId: { type: string, required: true }
      name: { type: string, required: true }
      severity: { type: string }
      region: { type: string }
      boundary:
        type: geoshape
        sensitivity: CONFIDENTIAL
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    authz:
      fgaType: aircraft
      tuples: []
    properties:
      tail: { type: string, required: true }
      currentPosition:
        type: geopoint
        sensitivity: INTERNAL
      fuelPct: { type: double }
      status: { type: string }
  - apiName: VirtualRadar
    primaryKey: id
    titleProperty: id
    datasource:
      connector: extPg
      table: v_radar
      mode: VIRTUAL
    properties:
      id: { type: string, required: true }
      pos: { type: geopoint }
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

	orgA := "org-atlas-a"
	orgB := "org-atlas-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	// Clean any prior test rows in orgA / orgB.
	for _, oc := range []context.Context{ctxA, ctxB} {
		_ = tenant.WithTx(oc, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(oc, `DELETE FROM `+ont.ObjectTypes["StormZone"].TableName+` WHERE _org_id = $1`, tenant.OrgFrom(oc))
			_, _ = tx.Exec(oc, `DELETE FROM `+ont.ObjectTypes["Aircraft"].TableName+` WHERE _org_id = $1`, tenant.OrgFrom(oc))
			_, _ = tx.Exec(oc, `DELETE FROM oms.project_resource WHERE org_id = $1 AND ontology = $2`, tenant.OrgFrom(oc), ont.APIName)
			_, _ = tx.Exec(oc, `DELETE FROM oms.project WHERE org_id = $1 AND id LIKE 'proj-atlas-%'`, tenant.OrgFrom(oc))
			return nil
		})
	}

	// Zone 1: Shanghai box [121.0..122.0, 31.0..32.0] (HIGH, EAST)
	shanghaiPoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{121.0, 31.0}, {122.0, 31.0}, {122.0, 32.0}, {121.0, 32.0}, {121.0, 31.0},
		}},
	}
	// Zone 2: Beijing box [116.0..117.0, 39.5..40.5] (HIGH, NORTH)
	beijingPoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{116.0, 39.5}, {117.0, 39.5}, {117.0, 40.5}, {116.0, 40.5}, {116.0, 39.5},
		}},
	}
	// Zone 3: Restricted CBAC Marking zone around Singapore [103.5..104.2, 1.0..1.6]
	singaporePoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.5, 1.0}, {104.2, 1.0}, {104.2, 1.6}, {103.5, 1.6}, {103.5, 1.0},
		}},
	}

	applyEdits := func(c context.Context, edits []objstore.Edit) {
		t.Helper()
		if err := tenant.WithTx(c, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(c, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatalf("seed ApplyEdits: %v", err)
		}
	}

	applyEdits(ctxA, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "StormZone", PK: "SZ-SHA"},
			Changes: map[string]any{"zoneId": "SZ-SHA", "name": "Shanghai Typhoon", "severity": "HIGH", "region": "EAST", "boundary": shanghaiPoly}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "StormZone", PK: "SZ-BJS"},
			Changes: map[string]any{"zoneId": "SZ-BJS", "name": "Beijing Squall", "severity": "HIGH", "region": "NORTH", "boundary": beijingPoly}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "StormZone", PK: "SZ-SIN"},
			Markings: []string{"CLASS:SECRET"},
			Changes:  map[string]any{"zoneId": "SZ-SIN", "name": "Singapore Classified", "severity": "HIGH", "region": "EAST", "boundary": singaporePoly}},
		// AC-IN-SHA: inside Shanghai zone
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-IN-SHA"},
			Changes: map[string]any{"tail": "AC-IN-SHA", "currentPosition": map[string]any{"lat": 31.2304, "lon": 121.4737}, "fuelPct": 80.0, "status": "AIRBORNE"}},
		// AC-NEAR-SHA: ~11 km south of Shanghai zone southern edge (30.9, 121.5)
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-NEAR-SHA"},
			Changes: map[string]any{"tail": "AC-NEAR-SHA", "currentPosition": map[string]any{"lat": 30.9, "lon": 121.5}, "fuelPct": 60.0, "status": "AIRBORNE"}},
		// AC-IN-SHA-DENY: inside Shanghai zone, denied by OpenFGA
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-IN-SHA-DENY"},
			Changes: map[string]any{"tail": "AC-IN-SHA-DENY", "currentPosition": map[string]any{"lat": 31.2305, "lon": 121.4738}, "fuelPct": 50.0, "status": "AIRBORNE"}},
		// AC-IN-BJS: inside Beijing zone
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-IN-BJS"},
			Changes: map[string]any{"tail": "AC-IN-BJS", "currentPosition": map[string]any{"lat": 40.0, "lon": 116.5}, "fuelPct": 90.0, "status": "AIRBORNE"}},
		// AC-IN-SIN: inside Singapore classified zone
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-IN-SIN"},
			Changes: map[string]any{"tail": "AC-IN-SIN", "currentPosition": map[string]any{"lat": 1.3521, "lon": 103.8198}, "fuelPct": 70.0, "status": "AIRBORNE"}},
		// AC-NULL-GEO: nil position (must be excluded from geohash buckets)
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-NULL-GEO"},
			Changes: map[string]any{"tail": "AC-NULL-GEO", "fuelPct": 40.0, "status": "MAINT"}},
	})

	// Seed orgB aircraft inside Shanghai coordinates to verify strict tenant isolation.
	applyEdits(ctxB, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-ORGB"},
			Changes: map[string]any{"tail": "AC-ORGB", "currentPosition": map[string]any{"lat": 31.2304, "lon": 121.4737}, "fuelPct": 99.0, "status": "AIRBORNE"}},
	})

	srcDSN, srcPool := sourceDatabase(t)
	srcURL, err := url.Parse(srcDSN)
	if err != nil {
		t.Fatalf("parse source DSN: %v", err)
	}
	egress := secrets.NewEgressStore(pool)
	if _, err := egress.UpsertPolicy(ctxA, "test", secrets.EgressPolicy{AllowedHosts: []string{srcURL.Hostname()}}); err != nil {
		t.Fatalf("upsert egress policy: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.egress_policy WHERE org_id = $1`, orgA)
	})
	vexec := NewVirtualTableExecutor(spatialOrgSecrets{"vault://extPg": srcDSN}, pool)
	vexec.Egress = egress
	t.Cleanup(vexec.Close)

	fgaDeny := &spatialAuthzStub{
		deny: map[string]bool{
			"user:hq_ops|viewer|" + authz.ObjectName(ctxA, "aircraft", "AC-IN-SHA-DENY"): true,
		},
	}
	svc := &Service{
		Ontologies: stubOntSource{ont: ont},
		Store:      store,
		Authz:      fgaDeny,
		Clearances: authz.Clearances{},
		Compass:    compassguard.New(pool),
		Virtual:    vexec,
	}

	hqCaller := Caller{ID: "hq_ops", OrgID: orgA, Kind: "USER", Clearance: "CONFIDENTIAL", Department: "HQ", Groups: []string{"hq_ops"}}
	eastCaller := Caller{ID: "east_ops", OrgID: orgA, Kind: "USER", Clearance: "CONFIDENTIAL", Department: "EAST"}
	lowClearanceCaller := Caller{ID: "intern", OrgID: orgA, Kind: "USER", Clearance: "INTERNAL", Department: "HQ"}

	// 1. spatialSearchAround withinDistance=25km for HQ (no CLASS:SECRET marking -> SZ-SIN hidden; OpenFGA denies AC-IN-SHA-DENY).
	dist25k := 25000.0
	joinWithinDist := objstore.ObjectSetDef{
		SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
			Source: objstore.ObjectSetDef{
				Filter: &objstore.FilterObjectSet{
					From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "StormZone"}},
					Where: &objstore.Where{Eq: &objstore.Cmp{Field: "severity", Value: "HIGH"}},
				},
			},
			SourceField:    "boundary",
			TargetType:     "Aircraft",
			TargetField:    "currentPosition",
			Predicate:      "withinDistance",
			DistanceMeters: &dist25k,
		},
	}
	page, err := svc.ObjectSetSearch(ctxA, hqCaller, ObjectSetSearchRequest{ObjectSet: joinWithinDist})
	if err != nil {
		t.Fatalf("ObjectSetSearch withinDistance: %v", err)
	}
	gotPKs := make([]string, len(page.Data))
	for i, d := range page.Data {
		gotPKs[i] = d.PK
	}
	slices.Sort(gotPKs)
	wantHQ := []string{"AC-IN-BJS", "AC-IN-SHA", "AC-NEAR-SHA"}
	if !slices.Equal(gotPKs, wantHQ) {
		t.Fatalf("withinDistance HQ mismatch: got %v, want %v", gotPKs, wantHQ)
	}

	// 2. RestrictedView on source StormZone: eastCaller (region=EAST) only sees SZ-SHA, never SZ-BJS!
	eastPage, err := svc.ObjectSetSearch(ctxA, eastCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
				Source:      objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "StormZone"}},
				SourceField: "boundary",
				TargetType:  "Aircraft",
				TargetField: "currentPosition",
				Predicate:   "within",
			},
		},
	})
	if err != nil {
		t.Fatalf("eastCaller within: %v", err)
	}
	if len(eastPage.Data) != 2 { // AC-IN-SHA and AC-IN-SHA-DENY (east_ops not denied on AC-IN-SHA-DENY)
		t.Fatalf("expected 2 EAST aircraft inside SZ-SHA, got %d (%+v)", len(eastPage.Data), eastPage.Data)
	}
	for _, d := range eastPage.Data {
		if d.PK == "AC-IN-BJS" || d.PK == "AC-IN-SIN" || d.PK == "AC-ORGB" {
			t.Fatalf("security trim leaked forbidden/cross-tenant aircraft %q", d.PK)
		}
	}

	// 3. Field sensitivity guardrail on sourceField (CONFIDENTIAL) -> 403 FIELD_NOT_PERMITTED for INTERNAL caller.
	if _, err := svc.ObjectSetSearch(ctxA, lowClearanceCaller, ObjectSetSearchRequest{ObjectSet: joinWithinDist}); err == nil {
		t.Fatal("expected 403 FIELD_NOT_PERMITTED when caller lacks clearance on sourceField")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED, got %v", err)
	}

	// 4. Cross-storage VIRTUAL <-> MATERIALIZED spatialSearchAround (bounding box SQL pre-filter + exact geometry + dual-side authz).
	if _, err := srcPool.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.v_radar (id TEXT PRIMARY KEY, pos JSONB)`); err != nil {
		t.Fatalf("create virtual radar table: %v", err)
	}
	t.Cleanup(func() { _, _ = srcPool.Exec(context.Background(), `DROP TABLE IF EXISTS public.v_radar`) })
	if _, err := srcPool.Exec(ctx, `TRUNCATE TABLE public.v_radar`); err != nil {
		t.Fatalf("truncate v_radar: %v", err)
	}
	if _, err := srcPool.Exec(ctx, `
INSERT INTO public.v_radar (id, pos) VALUES
  ('RADAR-SHA', '{"lat": 31.2304, "lon": 121.4737}'::jsonb),
  ('RADAR-FAR', '{"lat": 48.8566, "lon": 2.3522}'::jsonb)`); err != nil {
		t.Fatalf("seed v_radar: %v", err)
	}
	dist5k := 5000.0
	virtToMat := objstore.ObjectSetDef{
		SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
			Source:         objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "VirtualRadar"}},
			SourceField:    "pos",
			TargetType:     "Aircraft",
			TargetField:    "currentPosition",
			Predicate:      "withinDistance",
			DistanceMeters: &dist5k,
		},
	}
	v2mPage, err := svc.ObjectSetSearch(ctxA, hqCaller, ObjectSetSearchRequest{ObjectSet: virtToMat})
	if err != nil {
		t.Fatalf("VIRTUAL -> MATERIALIZED spatialSearchAround failed: %v", err)
	}
	if len(v2mPage.Data) != 1 || v2mPage.Data[0].PK != "AC-IN-SHA" {
		t.Fatalf("expected [AC-IN-SHA] from VIRTUAL->MATERIALIZED join (with OpenFGA denying AC-IN-SHA-DENY), got %+v", v2mPage.Data)
	}
	matToVirt := objstore.ObjectSetDef{
		SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
			Source:      objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "StormZone"}},
			SourceField: "boundary",
			TargetType:  "VirtualRadar",
			TargetField: "pos",
			Predicate:   "within",
		},
	}
	m2vPage, err := svc.ObjectSetSearch(ctxA, hqCaller, ObjectSetSearchRequest{ObjectSet: matToVirt})
	if err != nil {
		t.Fatalf("MATERIALIZED -> VIRTUAL spatialSearchAround failed: %v", err)
	}
	if len(m2vPage.Data) != 1 || m2vPage.Data[0].PK != "RADAR-SHA" {
		t.Fatalf("expected [RADAR-SHA] from MATERIALIZED->VIRTUAL join, got %+v", m2vPage.Data)
	}
	if _, err := svc.ObjectSetSearch(ctxA, lowClearanceCaller, ObjectSetSearchRequest{ObjectSet: matToVirt}); err == nil {
		t.Fatal("expected 403 FIELD_NOT_PERMITTED for low-clearance caller on MATERIALIZED->VIRTUAL join")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED, got %v", err)
	}

	// 5. X-Onto-Scenario CoW pure-Go spatial overlay: move AC-NEAR-SHA deep inside Shanghai zone and delete AC-IN-BJS.
	ov := &objstore.ScenarioOverlay{
		ScenarioID: "", // exercise pure-Go in-memory overlay reconciliation path as well
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"Aircraft": {
				"AC-NEAR-SHA": {
					ObjectType: "Aircraft", ObjectPK: "AC-NEAR-SHA", Op: objstore.OpModify, SimVersion: 2,
					FullProps: map[string]any{"tail": "AC-NEAR-SHA", "currentPosition": map[string]any{"lat": 31.5, "lon": 121.5}, "fuelPct": 55.0, "status": "DIVERTED"},
				},
				"AC-IN-BJS": {
					ObjectType: "Aircraft", ObjectPK: "AC-IN-BJS", Op: objstore.OpDelete, Deleted: true, SimVersion: 2,
				},
				"AC-SCEN-NEW": {
					ObjectType: "Aircraft", ObjectPK: "AC-SCEN-NEW", Op: objstore.OpCreate, SimVersion: 1,
					FullProps: map[string]any{"tail": "AC-SCEN-NEW", "currentPosition": map[string]any{"lat": 31.4, "lon": 121.4}, "fuelPct": 85.0, "status": "SIMULATED"},
				},
			},
		},
	}
	scCtx := objstore.WithScenarioOverlay(ctxA, ov)
	scPage, err := svc.ObjectSetSearch(scCtx, hqCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
				Source:      objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "StormZone"}},
				SourceField: "boundary",
				TargetType:  "Aircraft",
				TargetField: "currentPosition",
				Predicate:   "within",
			},
		},
	})
	if err != nil {
		t.Fatalf("Scenario spatialSearchAround within: %v", err)
	}
	scPKs := make([]string, len(scPage.Data))
	for i, d := range scPage.Data {
		scPKs[i] = d.PK
	}
	slices.Sort(scPKs)
	wantScen := []string{"AC-IN-SHA", "AC-NEAR-SHA", "AC-SCEN-NEW"}
	if !slices.Equal(scPKs, wantScen) {
		t.Fatalf("Scenario CoW spatial overlay mismatch: got %v, want %v", scPKs, wantScen)
	}

	// 6. Server-side Geohash grid clustering on geopoint (PostGIS ST_GeoHash == pure-Go EncodeGeohash parity) + custom metrics.
	aggRes, err := svc.Aggregate(ctxA, hqCaller, "Aircraft", AggregateRequest{
		GroupByBuckets: []objstore.GroupBucket{{Field: "currentPosition", Kind: "geohash", Name: "cell", Precision: 5}},
		Metrics:        []objstore.Metric{{Op: "avg", Field: "fuelPct", Name: "avgFuel"}, {Op: "p95", Field: "fuelPct", Name: "p95Fuel"}},
	})
	if err != nil {
		t.Fatalf("Aggregate geohash geopoint: %v", err)
	}
	// AC-IN-SHA (wtw3s), AC-NEAR-SHA, AC-IN-BJS, AC-IN-SIN -> 4 non-null visible aircraft (AC-NULL-GEO excluded, AC-IN-SHA-DENY excluded).
	wantShaHash, _ := objstore.EncodeGeohash(31.2304, 121.4737, 5)
	foundSha := false
	totalCount := int64(0)
	for _, g := range aggRes.Groups {
		cell, _ := g.Group["cell"].(string)
		if cell == "" {
			t.Fatalf("expected non-empty geohash cell, got %+v", g)
		}
		if g.Centroid == nil || g.BBox == nil {
			t.Fatalf("expected centroid and bbox on geohash group %+v", g)
		}
		cnt, _ := g.Metrics["count"].(int64)
		totalCount += cnt
		if cell == wantShaHash {
			foundSha = true
			if math.Abs(g.Centroid.Lat-31.2304) > 1e-4 || math.Abs(g.Centroid.Lon-121.4737) > 1e-4 {
				t.Fatalf("unexpected centroid for %s: %+v", cell, g.Centroid)
			}
			if g.BBox.MinLat > g.Centroid.Lat || g.BBox.MaxLat < g.Centroid.Lat {
				t.Fatalf("centroid outside bbox: centroid=%+v bbox=%+v", g.Centroid, g.BBox)
			}
		}
	}
	if !foundSha || totalCount != 4 {
		t.Fatalf("expected geohash %q and totalCount=4 (excluding NULL & denied), got foundSha=%v total=%d groups=%+v",
			wantShaHash, foundSha, totalCount, aggRes.Groups)
	}

	// 7. Server-side Geohash grid clustering on geoshape (ST_Centroid automatic extraction).
	shapeAgg, err := svc.Aggregate(ctxA, hqCaller, "StormZone", AggregateRequest{
		GroupByBuckets: []objstore.GroupBucket{{Field: "boundary", Kind: "geohash", Name: "zoneCell", Precision: 4}},
	})
	if err != nil {
		t.Fatalf("Aggregate geohash geoshape: %v", err)
	}
	wantShaZoneHash, _ := objstore.EncodeGeohash(31.5, 121.5, 4)
	foundZoneHash := false
	for _, g := range shapeAgg.Groups {
		if g.Group["zoneCell"] == wantShaZoneHash {
			foundZoneHash = true
			if g.Centroid == nil || math.Abs(g.Centroid.Lat-31.5) > 1e-3 || math.Abs(g.Centroid.Lon-121.5) > 1e-3 {
				t.Fatalf("unexpected geoshape centroid: %+v", g.Centroid)
			}
		}
	}
	if !foundZoneHash {
		t.Fatalf("expected StormZone geoshape geohash %q in %+v", wantShaZoneHash, shapeAgg.Groups)
	}

	// 8. Compass trash denial on Ontology blocks spatialSearchAround with 409 RESOURCE_IN_TRASH.
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxA, `INSERT INTO oms.project (id, org_id, slug, display_name, trashed_at) VALUES ('proj-atlas-trash', $1, 'proj-atlas-trash', 'Trashed Atlas', now())`, orgA); err != nil {
			return err
		}
		_, err := tx.Exec(ctxA, `INSERT INTO oms.project_resource (id, org_id, project_id, resource_kind, ontology, resource_id) VALUES ('pr-atlas-trash', $1, 'proj-atlas-trash', 'ONTOLOGY', $2, $2)`, orgA, ont.APIName)
		return err
	}); err != nil {
		t.Fatalf("seed trashed Compass folder: %v", err)
	}
	if _, err := svc.ObjectSetSearch(ctxA, hqCaller, ObjectSetSearchRequest{ObjectSet: joinWithinDist}); err == nil {
		t.Fatal("expected Compass trash denial")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.HTTPStatus != http.StatusConflict || ae.Code != "RESOURCE_IN_TRASH" {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH, got %v", err)
	}
	_ = tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctxA, `DELETE FROM oms.project_resource WHERE org_id = $1 AND project_id = 'proj-atlas-trash'`, orgA)
		_, _ = tx.Exec(ctxA, `DELETE FROM oms.project WHERE org_id = $1 AND id = 'proj-atlas-trash'`, orgA)
		return nil
	})

	// 9. Source cardinality guardrail (> 5,000 visible source objects -> 422 SPATIAL_JOIN_SOURCE_TOO_LARGE).
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctxA, `
INSERT INTO `+ont.ObjectTypes["StormZone"].TableName+` (_org_id, _pk, _rid, _version, _markings, _edited_props, _deleted, zone_id, name, severity, region, boundary)
SELECT $1,
       'SZ-BULK-' || g::text,
       'ri.object.StormZone.SZ-BULK-' || g::text,
       1,
       '{}'::text[],
       '{}'::jsonb,
       false,
       'SZ-BULK-' || g::text,
       'Bulk Zone ' || g::text,
       'BULK',
       'HQ',
       ST_SetSRID(ST_MakeEnvelope(100.0, 20.0, 100.1, 20.1, 4326), 4326)
FROM generate_series(1, 5001) AS g`, orgA)
		return err
	}); err != nil {
		t.Fatalf("bulk insert 5001 storm zones: %v", err)
	}
	bulkOS := objstore.ObjectSetDef{
		SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
			Source: objstore.ObjectSetDef{
				Filter: &objstore.FilterObjectSet{
					From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "StormZone"}},
					Where: &objstore.Where{Eq: &objstore.Cmp{Field: "severity", Value: "BULK"}},
				},
			},
			SourceField: "boundary",
			TargetType:  "Aircraft",
			TargetField: "currentPosition",
			Predicate:   "intersects",
		},
	}
	if _, err := svc.ObjectSetSearch(ctxA, hqCaller, ObjectSetSearchRequest{ObjectSet: bulkOS}); err == nil {
		t.Fatal("expected 422 SPATIAL_JOIN_SOURCE_TOO_LARGE for 5001 visible source objects")
	} else if ae, ok := err.(*apperr.Error); !ok || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "SPATIAL_JOIN_SOURCE_TOO_LARGE" {
		t.Fatalf("expected 422 SPATIAL_JOIN_SOURCE_TOO_LARGE, got %v", err)
	}

	// Clean up test rows.
	for _, oc := range []context.Context{ctxA, ctxB} {
		_ = tenant.WithTx(oc, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(oc, `DELETE FROM `+ont.ObjectTypes["StormZone"].TableName+` WHERE _org_id = $1`, tenant.OrgFrom(oc))
			_, _ = tx.Exec(oc, `DELETE FROM `+ont.ObjectTypes["Aircraft"].TableName+` WHERE _org_id = $1`, tenant.OrgFrom(oc))
			return nil
		})
	}
	_ = fmt.Sprintf("verified")
}
