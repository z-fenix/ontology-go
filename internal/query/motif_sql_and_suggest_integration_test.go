//go:build integration

package query

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestSQLMotifsPushdownAndPGTrgmSuggestIntegration(t *testing.T) {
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
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: motif_suggest_it\n  displayName: Motif & Suggest IT\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      tier: { type: string }
      secretNote: { type: string, sensitivity: CONFIDENTIAL }
  - apiName: Part
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      supplierId: { type: string }
  - apiName: Assembly
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      partId: { type: string }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: supplierParts
    from: { objectType: Supplier, apiName: parts, cardinality: MANY }
    to: { objectType: Part, apiName: supplier, cardinality: ONE }
    foreignKey: { on: Part, property: supplierId }
  - apiName: partAssemblies
    from: { objectType: Part, apiName: assemblies, cardinality: MANY }
    to: { objectType: Assembly, apiName: part, cardinality: ONE }
    foreignKey: { on: Assembly, property: partId }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatal(cd)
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

	orgID := "org-motif-it"
	orgCtx := tenant.WithOrg(ctx, orgID)
	store := objstore.New(pool)
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(orgCtx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-1"}, Markings: []string{"ORGANIZATION:OPS"},
				Changes: map[string]any{"id": "SUP-1", "name": "AeroForge Metals", "tier": "GOLD", "secretNote": "CLASSIFIED-ALPHA"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-2"}, Markings: []string{"ORGANIZATION:OPS", "CLASSIFICATION:SECRET"},
				Changes: map[string]any{"id": "SUP-2", "name": "AeroForge Defense", "tier": "GOLD", "secretNote": "TOP-SECRET"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Part", PK: "PRT-1"},
				Changes: map[string]any{"id": "PRT-1", "name": "Rotor Disc", "supplierId": "SUP-1"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Part", PK: "PRT-2"},
				Changes: map[string]any{"id": "PRT-2", "name": "Stealth Wing", "supplierId": "SUP-2"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Assembly", PK: "ASM-1"},
				Changes: map[string]any{"id": "ASM-1", "name": "Engine Core", "partId": "PRT-1"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Assembly", PK: "ASM-2"},
				Changes: map[string]any{"id": "ASM-2", "name": "Classified Wing", "partId": "PRT-2"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed objects: %v", err)
	}

	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      store,
		Clearances: authz.Clearances{},
	}

	opsCaller := Caller{ID: "ops", OrgID: orgID, Clearance: "INTERNAL", Markings: []string{"ORGANIZATION:OPS"}}
	fullCaller := Caller{ID: "lead", OrgID: orgID, Clearance: "CONFIDENTIAL", Markings: []string{"ORGANIZATION:OPS", "CLASSIFICATION:SECRET"}}

	// 1. SQL multi-hop /graph/motifs pushdown: opsCaller sees only SUP-1 -> PRT-1 -> ASM-1 (SUP-2 trimmed by dual-mode Markings!).
	motifReq := GraphMotifRequest{
		StartWhere: &objstore.Where{Eq: &objstore.Cmp{Field: "tier", Value: "GOLD"}},
		Hops: []GraphMotifHop{
			{FromType: "Supplier", Link: "parts", ToType: "Part"},
			{FromType: "Part", Link: "assemblies", ToType: "Assembly"},
		},
	}
	resOps, err := svc.MatchGraphMotifs(orgCtx, opsCaller, motifReq)
	if err != nil {
		t.Fatalf("MatchGraphMotifs SQL opsCaller: %v", err)
	}
	if resOps.MatchCount != 1 || len(resOps.Paths) != 1 || resOps.Paths[0].Nodes[0].PK != "SUP-1" || resOps.Paths[0].Nodes[2].PK != "ASM-1" {
		t.Fatalf("unexpected opsCaller SQL motif paths: %+v", resOps)
	}

	// 2. CoW Scenario overlay fused directly into SQL /graph/motifs pushdown!
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(orgCtx, `DELETE FROM edits.scenario WHERE scenario_id = 'sc_motif_1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(orgCtx, `
INSERT INTO edits.scenario (scenario_id, org_id, ontology, base_ontology_ver, name, status, created_by)
VALUES ('sc_motif_1', $1, 'motif_suggest_it', 1, 'Motif Overlay', 'OPEN', 'ops')`, orgID); err != nil {
			return err
		}
		_, err := tx.Exec(orgCtx, `
INSERT INTO edits.scenario_object_overlay (scenario_id, org_id, object_type, object_pk, base_version, sim_version, op, full_props, deleted)
VALUES ('sc_motif_1', $1, 'Assembly', 'ASM-SCEN', 0, 1, 'CREATE', '{"id":"ASM-SCEN","name":"Simulated Core","partId":"PRT-1"}'::jsonb, false)`, orgID)
		return err
	}); err != nil {
		t.Fatalf("seed scenario overlay: %v", err)
	}
	scCtx := objstore.WithScenarioOverlay(orgCtx, &objstore.ScenarioOverlay{
		ScenarioID: "sc_motif_1",
		Objects: map[string]map[string]objstore.ScenarioObjectOverlay{
			"Assembly": {
				"ASM-SCEN": {
					ObjectType: "Assembly", ObjectPK: "ASM-SCEN", Op: objstore.OpCreate, SimVersion: 1,
					FullProps: map[string]any{"id": "ASM-SCEN", "name": "Simulated Core", "partId": "PRT-1"},
				},
			},
		},
	})
	resScen, err := svc.MatchGraphMotifs(scCtx, opsCaller, motifReq)
	if err != nil {
		t.Fatalf("MatchGraphMotifs SQL scenario: %v", err)
	}
	if resScen.MatchCount != 2 {
		t.Fatalf("expected 2 motif paths including simulated ASM-SCEN, got %+v", resScen)
	}

	// 3. PG pg_trgm /objects/{type}/suggest: fuzzy typo "AeroFrge" matches AeroForge Metals only for opsCaller,
	// and never leaks CONFIDENTIAL secretNote!
	sugOps, err := svc.SuggestObjects(orgCtx, opsCaller, "Supplier", SuggestObjectsRequest{
		Prefix: "AeroFrge",
		Fuzzy:  true,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("PG SuggestObjects fuzzy opsCaller: %v", err)
	}
	if len(sugOps.Suggestions) != 1 || sugOps.Suggestions[0].PK != "SUP-1" {
		t.Fatalf("expected [SUP-1] from PG pg_trgm suggest, got %+v", sugOps.Suggestions)
	}
	leakOps, err := svc.SuggestObjects(orgCtx, opsCaller, "Supplier", SuggestObjectsRequest{
		Prefix: "CLASSIFIED-ALPHA",
		Limit:  10,
	})
	if err != nil || len(leakOps.Suggestions) != 0 {
		t.Fatalf("expected 0 hits when searching CONFIDENTIAL secretNote as INTERNAL caller, got %+v err=%v", leakOps, err)
	}
	sugFull, err := svc.SuggestObjects(orgCtx, fullCaller, "Supplier", SuggestObjectsRequest{
		Prefix: "AeroForge",
		Limit:  10,
	})
	if err != nil || len(sugFull.Suggestions) != 2 {
		t.Fatalf("expected 2 hits for fullCaller, got %+v err=%v", sugFull, err)
	}
}
