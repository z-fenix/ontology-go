//go:build integration

package query

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationPolymorphicInterfaceSearchAroundNarrowToScenarioAndRLS(t *testing.T) {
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
	orgA := "org_poly_a_" + suffix
	orgB := "org_poly_b_" + suffix

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: poly_iface_it
  displayName: Polymorphic Interface Integration
  connectors:
    db: { kind: postgres, dsnRef: "vault://db" }
`)},
		"interfaces/all.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: Asset
    properties:
      serialNumber: { type: string, required: true }
      status: { type: string, required: true }
    links:
      - apiName: homeFacility
        target: PolyFacility
        cardinality: ONE
      - apiName: linkedMaintainables
        target: "@Maintainable"
        cardinality: MANY
  - apiName: FlyingAsset
    extends: [Asset]
    properties:
      flightHours: integer
  - apiName: Maintainable
    properties:
      serialNumber: { type: string, required: true }
      status: { type: string, required: true }
`)},
		"objects/all.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PolyFacility
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string, required: true }
    restrictedView:
      combine: ALL
      rules:
        - { expr: "region in actor.groups" }
  - apiName: PolyAircraft
    primaryKey: id
    titleProperty: serialNumber
    implements: [FlyingAsset, Maintainable]
    properties:
      id: { type: string, required: true }
      serialNumber: { type: string, required: true }
      status: { type: string, required: true }
      flightHours: integer
      wingspan: integer
      facilityId: string
  - apiName: PolyDrone
    primaryKey: id
    titleProperty: serialNumber
    implements: [Asset, Maintainable]
    properties:
      id: { type: string, required: true }
      serialNumber: { type: string, required: true }
      status: { type: string, required: true }
      batteryPct: integer
      facilityId: string
  - apiName: PolyUnrelated
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`)},
		"links/all.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: polyAircraftHomeFacility
    from: { objectType: PolyAircraft, apiName: homeFacility, cardinality: ONE }
    to: { objectType: PolyFacility, apiName: aircraftList, cardinality: MANY }
    foreignKey: { on: PolyAircraft, property: facilityId }
  - apiName: polyDroneHomeFacility
    from: { objectType: PolyDrone, apiName: homeFacility, cardinality: ONE }
    to: { objectType: PolyFacility, apiName: droneList, cardinality: MANY }
    foreignKey: { on: PolyDrone, property: facilityId }
  - apiName: polyAircraftLinkedDrones
    from: { objectType: PolyAircraft, apiName: linkedMaintainables, cardinality: MANY }
    to: { objectType: PolyDrone, apiName: linkedMaintainables, cardinality: MANY }
    joinTable: { connector: db, table: public.poly_asset_links, fromColumn: aircraft_id, toColumn: drone_id }
`)},
	}

	loaded, ldiags := spec.LoadFS(files, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("load: %v", ldiags)
	}
	ont, cdiags := spec.Compile(loaded)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ddl {
		if _, err := pool.Exec(baseCtx, s); err != nil {
			t.Fatalf("ddl %v\n%s", err, s)
		}
	}
	t.Cleanup(func() {
		for _, ot := range ont.ObjectTypes {
			_, _ = pool.Exec(baseCtx, fmt.Sprintf(`DROP TABLE IF EXISTS obj.%q CASCADE`, ot.TableName))
		}
		for _, lt := range ont.LinkTypes {
			if lt.JoinTable != nil {
				_, _ = pool.Exec(baseCtx, fmt.Sprintf(`DROP TABLE IF EXISTS obj.%q CASCADE`, lt.TableName))
			}
		}
		_, _ = pool.Exec(baseCtx, `DELETE FROM query.object_set WHERE org_id = ANY($1)`, []string{orgA, orgB})
	})

	store := objstore.New(pool)
	seedTenant := func(orgID string, prefix string) {
		tctx := tenant.WithOrg(baseCtx, orgID)
		if err := tenant.WithTx(tctx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(tctx, tx, ont, []objstore.Edit{
				{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PolyFacility", PK: prefix + "FAC-APAC"},
					Changes: map[string]any{"id": prefix + "FAC-APAC", "name": "Singapore Hangar", "region": "APAC"}},
				{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PolyFacility", PK: prefix + "FAC-EU"},
					Changes: map[string]any{"id": prefix + "FAC-EU", "name": "Frankfurt Hangar", "region": "EU"}},
				{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PolyAircraft", PK: prefix + "AC-1"},
					Changes: map[string]any{"id": prefix + "AC-1", "serialNumber": "SN-AC-1", "status": "ACTIVE", "flightHours": int64(500), "wingspan": int64(36), "facilityId": prefix + "FAC-APAC"}},
				{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PolyDrone", PK: prefix + "DR-1"},
					Changes: map[string]any{"id": prefix + "DR-1", "serialNumber": "SN-DR-1", "status": "ACTIVE", "batteryPct": int64(90), "facilityId": prefix + "FAC-EU"}},
				{Op: objstore.OpLink, LinkType: "polyAircraftLinkedDrones",
					Ref:    objstore.ObjectRef{Type: "PolyAircraft", PK: prefix + "AC-1"},
					Target: objstore.ObjectRef{Type: "PolyDrone", PK: prefix + "DR-1"}},
			})
			return err
		}); err != nil {
			t.Fatalf("seed %s: %v", orgID, err)
		}
	}
	seedTenant(orgA, "A-")
	seedTenant(orgB, "B-")

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		ObjectSets: &PGObjectSetStore{DB: pool},
		Authz:      authz.AllowAll{},
	}

	ctxA := tenant.WithOrg(baseCtx, orgA)
	ctxB := tenant.WithOrg(baseCtx, orgB)
	apacAlice := Caller{ID: "alice", Kind: "USER", OrgID: orgA, Groups: []string{"APAC"}}
	globalAlice := Caller{ID: "alice", Kind: "USER", OrgID: orgA, Groups: []string{"APAC", "EU"}}
	bobTenantB := Caller{ID: "bob", Kind: "USER", OrgID: orgB, Groups: []string{"APAC", "EU"}}

	// 1. Interface searchAround targeting concrete ObjectType (PolyFacility) with RestrictedView pushdown!
	// apacAlice only has group APAC -> only A-FAC-APAC is visible; A-FAC-EU is filtered out.
	saConcrete, err := svc.ObjectSetSearch(ctxA, apacAlice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
				Link: "homeFacility",
			},
		},
	})
	if err != nil {
		t.Fatalf("interface searchAround concrete target: %v", err)
	}
	if len(saConcrete.Data) != 1 || saConcrete.Data[0].PK != "A-FAC-APAC" {
		t.Fatalf("expected RestrictedView-filtered [A-FAC-APAC], got %+v", saConcrete.Data)
	}

	// 2. Interface searchAround targeting another interface (@Maintainable) across heterogeneous types (Aircraft -> Drone AND Drone -> Aircraft)!
	saIface, err := svc.ObjectSetSearch(ctxA, globalAlice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
				Link: "linkedMaintainables",
			},
		},
	})
	if err != nil {
		t.Fatalf("interface searchAround @Maintainable: %v", err)
	}
	if len(saIface.Data) != 2 {
		t.Fatalf("expected 2 polymorphic @Maintainable targets (PolyAircraft + PolyDrone), got %+v", saIface.Data)
	}

	// 3. CoW Scenario overlay fusion inside interface searchAround (unlink in scenario -> 0 results!).
	ov := &objstore.ScenarioOverlay{
		ScenarioID: "scn_poly_test",
		Links: map[string][]objstore.ScenarioLinkOverlay{
			"polyAircraftLinkedDrones": {
				{
					Op:       objstore.OpUnlink,
					LinkType: "polyAircraftLinkedDrones",
					FromPK:   "A-AC-1",
					ToPK:     "A-DR-1",
				},
			},
		},
	}
	saScenario, err := svc.ObjectSetSearch(objstore.WithScenarioOverlay(ctxA, ov), globalAlice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
				Link: "linkedMaintainables",
			},
		},
	})
	if err != nil {
		t.Fatalf("interface searchAround with ScenarioOverlay: %v", err)
	}
	if len(saScenario.Data) != 0 {
		t.Fatalf("expected 0 linked targets after Scenario UNLINK overlay, got %+v", saScenario.Data)
	}

	// 4. narrowTo concrete ObjectType (PolyAircraft) -> allows filtering & aggregating on concrete-only property `wingspan`!
	narrowedObj, err := svc.ObjectSetSearch(ctxA, globalAlice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From: objstore.ObjectSetDef{
					NarrowTo: &objstore.NarrowObjectSet{
						From:       objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
						ObjectType: "PolyAircraft",
					},
				},
				Where: &objstore.Where{Gte: &objstore.Cmp{Field: "wingspan", Value: 30}},
			},
		},
	})
	if err != nil {
		t.Fatalf("narrowTo PolyAircraft + concrete wingspan filter: %v", err)
	}
	if len(narrowedObj.Data) != 1 || narrowedObj.Data[0].Type != "PolyAircraft" || narrowedObj.Data[0].PK != "A-AC-1" {
		t.Fatalf("expected [PolyAircraft/A-AC-1], got %+v", narrowedObj.Data)
	}

	// 5. narrowTo sub-interface (FlyingAsset) -> allows filtering on FlyingAsset property `flightHours`!
	narrowedSub, err := svc.ObjectSetSearch(ctxA, globalAlice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From: objstore.ObjectSetDef{
					NarrowTo: &objstore.NarrowObjectSet{
						From:          objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
						InterfaceType: "FlyingAsset",
					},
				},
				Where: &objstore.Where{Gte: &objstore.Cmp{Field: "flightHours", Value: 100}},
			},
		},
	})
	if err != nil || len(narrowedSub.Data) != 1 || narrowedSub.Data[0].Type != "PolyAircraft" {
		t.Fatalf("narrowTo sub-interface FlyingAsset: %+v, err=%v", narrowedSub, err)
	}

	// 6. Fail-closed 400 INVALID_INTERFACE_NARROWING on non-implementing target (PolyUnrelated) and non-extending interface!
	_, err = svc.ObjectSetSearch(ctxA, globalAlice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			NarrowTo: &objstore.NarrowObjectSet{
				From:       objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
				ObjectType: "PolyUnrelated",
			},
		},
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != 400 || ae.Code != "INVALID_INTERFACE_NARROWING" {
		t.Fatalf("expected 400 INVALID_INTERFACE_NARROWING, got %v", err)
	}

	// 7. InterfaceSearch with Where.Link on declared interface link `homeFacility` (lifted interface.go restriction!).
	ifLinkPage, err := svc.InterfaceSearch(ctxA, globalAlice, "Asset", SearchRequest{
		Where: &objstore.Where{
			Link: &objstore.LinkCmp{
				Path:  "homeFacility",
				Where: &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: "APAC"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("InterfaceSearch with Where.Link homeFacility: %v", err)
	}
	if len(ifLinkPage.Data) != 1 || ifLinkPage.Data[0].PK != "A-AC-1" {
		t.Fatalf("expected [A-AC-1] via interface Where.Link, got %+v", ifLinkPage.Data)
	}

	// 8. Strict cross-tenant isolation on registered ObjectSet handles and queries.
	handleA, err := svc.CreateObjectSet(ctxA, globalAlice, CreateObjectSetRequest{
		ObjectSet: objstore.ObjectSetDef{
			NarrowTo: &objstore.NarrowObjectSet{
				From:       objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
				ObjectType: "PolyAircraft",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateObjectSet tenant A: %v", err)
	}
	if _, err := svc.GetObjectSet(ctxB, bobTenantB, nil, handleA.ObjectSetID); err == nil {
		t.Fatalf("expected tenant B NOT to read tenant A ObjectSet handle %s", handleA.ObjectSetID)
	}
	resB, err := svc.ObjectSetSearch(ctxB, bobTenantB, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			NarrowTo: &objstore.NarrowObjectSet{
				From:       objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
				ObjectType: "PolyAircraft",
			},
		},
	})
	if err != nil || len(resB.Data) != 1 || resB.Data[0].PK != "B-AC-1" {
		t.Fatalf("expected tenant B isolated result [B-AC-1], got %+v, err=%v", resB, err)
	}
}
