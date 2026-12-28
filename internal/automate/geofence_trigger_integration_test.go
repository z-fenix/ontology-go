//go:build integration

package automate

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type stubViewer struct {
	objects map[string]map[string]ObjectView
}

func (v stubViewer) ViewObjects(_ context.Context, objectType string, pks []string) (map[string]ObjectView, error) {
	out := map[string]ObjectView{}
	byPK := v.objects[objectType]
	for _, pk := range pks {
		if ov, ok := byPK[pk]; ok {
			out[pk] = ov
		}
	}
	return out, nil
}

func TestGeofenceAutomationHysteresisStrictRLSAndDryRun(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: geofence_int
  displayName: Geofence Integration
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    properties:
      tail: { type: string, required: true }
      currentPosition: { type: geopoint }
      status: { type: string }
  - apiName: AirspaceZone
    primaryKey: zoneId
    titleProperty: name
    properties:
      zoneId: { type: string, required: true }
      name: { type: string, required: true }
      restricted: { type: boolean }
      boundary: { type: geoshape }
`)},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: alertDispatchControl
    parameters:
      aircraft: { type: objectRef<Aircraft>, required: true }
      transition: { type: string, required: true }
      zoneKey: { type: string, required: true }
      zoneName: { type: string, required: false }
    rules:
      - modifyObject:
          object: "{{aircraft}}"
          set:
            status: ALERTED
`)},
		"automations.yaml": {Data: []byte(`automationTypes:
  - apiName: aircraftZoneTransition
    trigger:
      geofence:
        objectType: Aircraft
        geometryProperty: currentPosition
        transition: BOTH
        zoneObjectType: AirspaceZone
        zoneGeometryProperty: boundary
        zoneWhere:
          eq: { field: restricted, value: true }
        bufferMeters: 100
        includeInitialSync: false
    action:
      type: alertDispatchControl
      parameters:
        aircraft: "{{pk}}"
        transition: "{{transition}}"
        zoneKey: "{{zoneKey}}"
        zoneName: "{{zone.name}}"
  - apiName: aircraftEnterMuted
    trigger:
      geofence:
        objectType: Aircraft
        geometryProperty: currentPosition
        transition: ENTER
        zoneObjectType: AirspaceZone
        zoneGeometryProperty: boundary
        zoneWhere:
          eq: { field: restricted, value: true }
        bufferMeters: 0
    muteWindow: 10m
    action:
      type: alertDispatchControl
      parameters:
        aircraft: "{{pk}}"
        transition: "{{transition}}"
        zoneKey: "{{zoneKey}}"
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatalf("load spec: %v", ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile spec: %v", diags)
	}

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}
	objects := objstore.New(pool)

	orgA := "org-geo-a"
	orgB := "org-geo-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)
	cleanup := func() {
		for _, oc := range []context.Context{ctxA, ctxB} {
			if err := tenant.WithTx(oc, pool, func(tx pgx.Tx) error {
				org := tenant.OrgFrom(oc)
				for _, q := range []string{
					`DELETE FROM automate.geofence_membership WHERE org_id = $1 AND ontology = $2`,
					`DELETE FROM automate.mute_window WHERE org_id = $1 AND ontology = $2`,
					`DELETE FROM automate.run_history WHERE org_id = $1 AND ontology = $2`,
					`DELETE FROM automate.run WHERE org_id = $1 AND ontology = $2`,
				} {
					if _, err := tx.Exec(oc, q, org, ont.APIName); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("cleanup automate tables: %v", err)
			}
			for _, tbl := range []string{ont.ObjectTypes["Aircraft"].TableName, ont.ObjectTypes["AirspaceZone"].TableName} {
				_ = tenant.WithTx(oc, pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(oc, `DELETE FROM `+tbl+` WHERE _org_id = $1`, tenant.OrgFrom(oc))
					return err
				})
			}
		}
	}
	cleanup()
	defer cleanup()

	// Restricted zone: square [121.00..121.10] x [31.00..31.10] (~11km x 9.5km).
	nfzPoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{121.00, 31.00}, {121.10, 31.00}, {121.10, 31.10}, {121.00, 31.10}, {121.00, 31.00},
		}},
	}
	// Unrestricted zone (must be filtered out by zoneWhere restricted=true).
	openPoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{120.00, 30.00}, {120.20, 30.00}, {120.20, 30.20}, {120.00, 30.20}, {120.00, 30.00},
		}},
	}
	applyEdits := func(c context.Context, edits []objstore.Edit) {
		t.Helper()
		if err := tenant.WithTx(c, pool, func(tx pgx.Tx) error {
			_, err := objects.ApplyEdits(c, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatalf("ApplyEdits: %v", err)
		}
	}
	applyEdits(ctxA, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "AirspaceZone", PK: "ZONE-NFZ"},
			Changes: map[string]any{"zoneId": "ZONE-NFZ", "name": "Restricted Core", "restricted": true, "boundary": nfzPoly}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "AirspaceZone", PK: "ZONE-OPEN"},
			Changes: map[string]any{"zoneId": "ZONE-OPEN", "name": "Open Corridor", "restricted": false, "boundary": openPoly}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-1"},
			Changes: map[string]any{"tail": "AC-1", "currentPosition": map[string]any{"lat": 30.90, "lon": 121.05}, "status": "FLYING"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-INIT"},
			Changes: map[string]any{"tail": "AC-INIT", "currentPosition": map[string]any{"lat": 31.05, "lon": 121.05}, "status": "PARKED"}},
	})

	applier := &fakePipelineApplier{}
	store := &Store{Pool: pool}
	cond, err := newConditionCache()
	if err != nil {
		t.Fatal(err)
	}
	poller := &Poller{
		Store:      store,
		Objects:    objects,
		Ontologies: staticOntSource{ont: ont},
		Applier:    applier,
		MaxDepth:   3,
		cond:       cond,
	}

	moveAC := func(pk string, lat, lon float64) {
		t.Helper()
		applyEdits(ctxA, []objstore.Edit{{
			Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Aircraft", PK: pk},
			Changes: map[string]any{"currentPosition": map[string]any{"lat": lat, "lon": lon}},
		}})
	}

	// Only evaluate aircraftZoneTransition for the hysteresis sequence first.
	ontTrans := *ont
	ontTrans.Automations = map[string]*spec.AutomationType{"aircraftZoneTransition": ont.Automations["aircraftZoneTransition"]}

	// 1. Initial sync of AC-INIT already inside ZONE-NFZ with includeInitialSync=false:
	//    must NOT fire, yet MUST seed automate.geofence_membership(inside=true)!
	if err := poller.handle(ctxA, &ontTrans, outboxRow{
		ID: 1001, ObjectType: "Aircraft", PK: "AC-INIT", Op: "CREATE", Source: objstore.OutboxSourceDatasource, InitialSync: true,
	}); err != nil {
		t.Fatalf("handle initialSync: %v", err)
	}
	if len(applier.calls) != 0 {
		t.Fatalf("expected 0 calls on initialSync, got %d", len(applier.calls))
	}
	memInit, err := store.LoadGeofenceMemberships(ctxA, ont.APIName, "aircraftZoneTransition", "Aircraft", "AC-INIT")
	if err != nil || !memInit["ZONE-NFZ"] {
		t.Fatalf("expected initialSync to persist inside=true for AC-INIT/ZONE-NFZ, got %v err=%v", memInit, err)
	}

	// Verify strict RLS tenant isolation on automate.geofence_membership: orgB sees zero rows!
	memOrgB, err := store.LoadGeofenceMemberships(ctxB, ont.APIName, "aircraftZoneTransition", "Aircraft", "AC-INIT")
	if err != nil || len(memOrgB) != 0 {
		t.Fatalf("RLS leak: orgB saw %v (err=%v)", memOrgB, err)
	}

	// 2. Datasource sync WITHOUT Before snapshot: AC-1 grazes 20m inside southern edge (31.00018, 121.05):
	//    20m < bufferMeters (100m) -> must NOT false-trigger ENTER!
	moveAC("AC-1", 31.00018, 121.05)
	if err := poller.handle(ctxA, &ontTrans, outboxRow{
		ID: 1002, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource,
	}); err != nil {
		t.Fatalf("handle shallow graze: %v", err)
	}
	if len(applier.calls) != 0 {
		t.Fatalf("expected bufferMeters=100 to suppress 20m edge graze ENTER, got %d calls", len(applier.calls))
	}

	// 3. AC-1 flies deep into ZONE-NFZ (31.05, 121.05, ~5.5km inside) WITHOUT Before snapshot -> fires ENTER once!
	moveAC("AC-1", 31.05, 121.05)
	if err := poller.handle(ctxA, &ontTrans, outboxRow{
		ID: 1003, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource,
	}); err != nil {
		t.Fatalf("handle deep enter: %v", err)
	}
	if len(applier.calls) != 1 || applier.calls[0].Parameters["transition"] != "ENTER" || applier.calls[0].Parameters["zoneKey"] != "ZONE-NFZ" || applier.calls[0].Parameters["zoneName"] != "Restricted Core" {
		t.Fatalf("expected 1 ENTER call for ZONE-NFZ, got %+v", applier.calls)
	}

	// 4. GPS drift moves AC-1 40m OUTSIDE southern edge (30.99964, 121.05): 40m <= bufferMeters (100m) -> must NOT fire EXIT!
	moveAC("AC-1", 30.99964, 121.05)
	if err := poller.handle(ctxA, &ontTrans, outboxRow{
		ID: 1004, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource,
	}); err != nil {
		t.Fatalf("handle jitter exit: %v", err)
	}
	if len(applier.calls) != 1 {
		t.Fatalf("expected bufferMeters=100 to suppress 40m GPS drift EXIT, got %d calls", len(applier.calls))
	}

	// 5. AC-1 exits clearly 500m outside southern edge (30.995, 121.05) -> fires EXIT!
	moveAC("AC-1", 30.995, 121.05)
	if err := poller.handle(ctxA, &ontTrans, outboxRow{
		ID: 1005, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource,
	}); err != nil {
		t.Fatalf("handle clear exit: %v", err)
	}
	if len(applier.calls) != 2 || applier.calls[1].Parameters["transition"] != "EXIT" {
		t.Fatalf("expected 2nd call EXIT, got %+v", applier.calls)
	}

	// 6. Verify causalDepth >= MaxDepth breaks cycles and writes FAILED run_history with trigger_kind='GEOFENCE'.
	moveAC("AC-1", 31.05, 121.05)
	if err := poller.handle(ctxA, &ontTrans, outboxRow{
		ID: 1006, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceAction, CausalDepth: 3,
	}); err != nil {
		t.Fatalf("handle cycle break: %v", err)
	}
	if len(applier.calls) != 2 {
		t.Fatalf("expected cycle breaker to block action invocation, got %d calls", len(applier.calls))
	}
	runs, err := ListRunHistory(ctxA, pool, ont.APIName, "aircraftZoneTransition", 10)
	if err != nil {
		t.Fatalf("ListRunHistory: %v", err)
	}
	sawCycle := false
	for _, r := range runs {
		if r.TriggerKind == "GEOFENCE" && r.Status == "FAILED" && strings.Contains(r.ErrorMessage, "CYCLE_LIMIT_EXCEEDED") {
			sawCycle = true
		}
	}
	if !sawCycle {
		t.Fatalf("expected GEOFENCE CYCLE_LIMIT_EXCEEDED run_history entry, got %+v", runs)
	}

	// 7. Verify muteWindow suppresses back-to-back ENTER oscillation within 10m.
	ontMuted := *ont
	ontMuted.Automations = map[string]*spec.AutomationType{"aircraftEnterMuted": ont.Automations["aircraftEnterMuted"]}
	moveAC("AC-1", 31.05, 121.05)
	if err := poller.handle(ctxA, &ontMuted, outboxRow{ID: 2001, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource}); err != nil {
		t.Fatal(err)
	}
	if len(applier.calls) != 3 {
		t.Fatalf("expected muted automation first ENTER to fire, got %d calls", len(applier.calls))
	}
	moveAC("AC-1", 30.80, 121.05)
	if err := poller.handle(ctxA, &ontMuted, outboxRow{ID: 2002, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource}); err != nil {
		t.Fatal(err)
	}
	moveAC("AC-1", 31.05, 121.05)
	if err := poller.handle(ctxA, &ontMuted, outboxRow{ID: 2003, ObjectType: "Aircraft", PK: "AC-1", Op: "MODIFY", Source: objstore.OutboxSourceDatasource}); err != nil {
		t.Fatal(err)
	}
	if len(applier.calls) != 3 {
		t.Fatalf("expected muteWindow: 10m to suppress second ENTER, got %d calls", len(applier.calls))
	}

	// 8. Verify DryRun redacts hidden AirspaceZone metadata when viewer cannot see ZONE-NFZ.
	viewer := stubViewer{
		objects: map[string]map[string]ObjectView{
			"Aircraft": {
				"AC-1":    {Properties: map[string]any{"tail": "AC-1", "currentPosition": map[string]any{"lat": 31.05, "lon": 121.05}}},
				"AC-INIT": {Properties: map[string]any{"tail": "AC-INIT", "currentPosition": map[string]any{"lat": 31.05, "lon": 121.05}}},
			},
			// AirspaceZone intentionally omitted -> caller cannot view ZONE-NFZ.
			"AirspaceZone": {},
		},
	}
	dr, err := DryRun(ctxA, ont, ont.Automations["aircraftZoneTransition"], objects, SeriesReader{}, viewer)
	if err != nil {
		t.Fatalf("DryRun geofence: %v", err)
	}
	if dr.TriggerKind != "GEOFENCE" || dr.EvaluationMode != "SPATIAL_GEOFENCE" || dr.MatchedCount != 2 {
		t.Fatalf("unexpected DryRun summary: %+v", dr)
	}
	for _, m := range dr.Matches {
		if strings.Contains(m.Note, "ZONE-NFZ") || m.RenderedParams["zoneKey"] != nil || m.RenderedParams["zoneName"] != nil {
			t.Fatalf("DryRun leaked hidden zone metadata: %+v", m)
		}
	}
}
