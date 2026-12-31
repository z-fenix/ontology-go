//go:build integration

package oms

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func buildTestPackage(t *testing.T, opts pkgbundle.BuildOptions, files []pkgbundle.FileEntry) []byte {
	t.Helper()
	archive, _, err := pkgbundle.BuildArchive(opts, files)
	if err != nil {
		t.Fatalf("BuildArchive(%s@%s): %v", opts.Name, opts.Version, err)
	}
	return archive
}

func TestDeveloperEcosystemSDKAppsAndMultiPackageLifecycle(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	// Clean developer ecosystem tables in addition to setup()'s reset.
	for _, stmt := range []string{
		`TRUNCATE oms.sdk_application_release, oms.sdk_application, oms.package_release, oms.package_install CASCADE`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	// 1. Publish an ontology with WorkOrder, Technician, Aircraft, and assignWorkOrder action.
	mroFiles := []SourceFile{
		{Path: "ontology.yaml", Content: ontologyYAML},
		{Path: "work_order.yaml", Content: woYAML("    technicianId: { type: string }\n")},
		{Path: "technician.yaml", Content: `objectType:
  apiName: Technician
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
  datasource: { connector: mro_db, table: public.tech }
`},
		{Path: "aircraft.yaml", Content: `objectType:
  apiName: Aircraft
  primaryKey: tail
  titleProperty: tail
  properties:
    tail: { type: string, required: true }
  datasource: { connector: mro_db, table: public.aircraft }
`},
		{Path: "assign.yaml", Content: `actionType:
  apiName: assignWorkOrder
  displayName: Assign Work Order
  parameters:
    workOrder: { type: objectRef<WorkOrder>, required: true }
    technician: { type: objectRef<Technician>, required: true }
  rules:
    - modifyObject:
        object: "{{workOrder}}"
        set:
          technicianId: "{{technician.id}}"
`},
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "init", Actor: "alice", Files: mroFiles}); err != nil {
		t.Fatalf("publish mro: %v", err)
	}

	// 2. SDK Application CRUD, transitive closure, code generation, and immutable release.
	appDetail, err := svc.CreateSDKApplication(ctx, "mro", SDKApplicationInput{
		APIName:       "dispatch-mobile",
		DisplayName:   "Dispatch Mobile",
		OAuthClientID: "mro-mobile-client",
		ActionTypes:   []string{"assignWorkOrder"},
	}, "alice")
	if err != nil {
		t.Fatalf("CreateSDKApplication: %v", err)
	}
	if appDetail.DriftCount != 0 {
		t.Fatalf("expected 0 drift, got %+v", appDetail.Drift)
	}
	if len(appDetail.Closure.InferredObjectTypes) < 2 {
		t.Fatalf("expected WorkOrder and Technician inferred in closure, got %+v", appDetail.Closure)
	}

	// Verify React Hooks & TypeScript codegen exclude unselected Aircraft, AI Agents, and Media Sets.
	for _, lang := range []string{"ts", "react", "react-package", "python", "java", "go"} {
		art, gerr := svc.GenerateAppSDK(ctx, "mro", "dispatch-mobile", GenerateSDKInput{Lang: lang})
		if gerr != nil {
			t.Fatalf("GenerateAppSDK(%s): %v", lang, gerr)
		}
		if len(art.Bytes) == 0 || art.ChecksumSHA256 == "" {
			t.Fatalf("GenerateAppSDK(%s) produced empty artifact", lang)
		}
		if !art.IsBinary && (strings.Contains(string(art.Bytes), "Aircraft") || strings.Contains(string(art.Bytes), "MediaSetsClient") || strings.Contains(string(art.Bytes), "MediaSetsApi") || strings.Contains(string(art.Bytes), "MediaSetsAPI")) {
			t.Errorf("GenerateAppSDK(%s) leaked unselected Aircraft or MediaSets", lang)
		}
	}

	// Verify explicit IncludeMediaSets opt-in persists and emits MediaSets client.
	mediaApp, err := svc.CreateSDKApplication(ctx, "mro", SDKApplicationInput{
		APIName:          "rag-assistant",
		DisplayName:      "RAG Assistant",
		IncludeMediaSets: true,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateSDKApplication(rag-assistant): %v", err)
	}
	if !mediaApp.IncludeMediaSets || !mediaApp.Closure.IncludeMediaSets {
		t.Fatalf("expected IncludeMediaSets=true on rag-assistant, got %+v", mediaApp)
	}
	if tsArt, gerr := svc.GenerateAppSDK(ctx, "mro", "rag-assistant", GenerateSDKInput{Lang: "ts"}); gerr != nil || !strings.Contains(string(tsArt.Bytes), "class MediaSetsClient") {
		t.Fatalf("expected MediaSetsClient when IncludeMediaSets=true, err=%v", gerr)
	}

	rel, err := svc.PublishSDKRelease(ctx, "mro", appDetail.ID, CreateSDKReleaseInput{
		SDKVersion: "1.0.0",
		Notes:      "Initial dispatch mobile SDK",
	}, "alice")
	if err != nil {
		t.Fatalf("PublishSDKRelease: %v", err)
	}
	if rel.SDKVersion != "1.0.0" || rel.OntologyVersion != 1 {
		t.Fatalf("unexpected SDK release: %+v", rel)
	}
	// Duplicate version must return 409 SDK_RELEASE_EXISTS.
	if _, err := svc.PublishSDKRelease(ctx, "mro", appDetail.ID, CreateSDKReleaseInput{SDKVersion: "1.0.0"}, "alice"); apperr.As(err).Code != "SDK_RELEASE_EXISTS" {
		t.Fatalf("expected SDK_RELEASE_EXISTS, got %v", err)
	}

	// Drift blocks releasing broken SDK contracts.
	driftedApp, err := svc.CreateSDKApplication(ctx, "mro", SDKApplicationInput{
		APIName:     "legacy-app",
		DisplayName: "Legacy App",
		ObjectTypes: []string{"WorkOrder", "RemovedEntity"},
	}, "alice")
	if err != nil {
		t.Fatalf("CreateSDKApplication(legacy): %v", err)
	}
	if driftedApp.DriftCount != 1 {
		t.Fatalf("expected 1 drift issue, got %+v", driftedApp.Drift)
	}
	if _, err := svc.PublishSDKRelease(ctx, "mro", driftedApp.ID, CreateSDKReleaseInput{SDKVersion: "1.0.0"}, "alice"); apperr.As(err).Code != "SDK_SCOPE_DRIFT" {
		t.Fatalf("expected SDK_SCOPE_DRIFT, got %v", err)
	}

	// 3. Multi-package release registry, topological cascading install, ownership guard, upgrade, rollback, and uninstall.
	coreOntYAML := `ontology:
  apiName: core_assets
  displayName: Core Assets
  connectors: { plant_db: { kind: postgres, dsnRef: "vault://plant" } }
`
	coreV1 := buildTestPackage(t, pkgbundle.BuildOptions{
		Name: "core-assets", Version: "1.0.0", Description: "Core asset model v1", CreatedBy: "alice",
	}, []pkgbundle.FileEntry{
		{Path: "ontology.yaml", Content: coreOntYAML},
		{Path: "object-types/asset.yaml", Content: `objectType:
  apiName: Asset
  primaryKey: assetId
  titleProperty: name
  properties:
    assetId: { type: string, required: true }
    name: { type: string, required: true }
  datasource: { connector: plant_db, table: public.assets }
`},
	})
	coreV11 := buildTestPackage(t, pkgbundle.BuildOptions{
		Name: "core-assets", Version: "1.1.0", Description: "Core asset model v1.1 with serialNo", CreatedBy: "alice",
	}, []pkgbundle.FileEntry{
		{Path: "ontology.yaml", Content: coreOntYAML},
		{Path: "object-types/asset.yaml", Content: `objectType:
  apiName: Asset
  primaryKey: assetId
  titleProperty: name
  properties:
    assetId: { type: string, required: true }
    name: { type: string, required: true }
    serialNo: { type: string }
  datasource: { connector: plant_db, table: public.assets }
`},
	})
	opsExtV1 := buildTestPackage(t, pkgbundle.BuildOptions{
		Name: "ops-extension", Version: "1.0.0", Description: "Inspection extension", CreatedBy: "alice",
		Dependencies: []pkgbundle.PackageDependency{{Name: "core-assets", VersionRange: "^1.0.0"}},
	}, []pkgbundle.FileEntry{
		{Path: "ontology.yaml", Content: `ontology:
  apiName: ops_extension
  displayName: Ops Extension
  connectors: { plant_db: { kind: postgres, dsnRef: "vault://plant" } }
`},
		{Path: "object-types/inspection.yaml", Content: `objectType:
  apiName: Inspection
  primaryKey: inspId
  titleProperty: inspId
  properties:
    inspId: { type: string, required: true }
    assetId: { type: string, required: true }
  datasource: { connector: plant_db, table: public.inspections }
`},
		{Path: "link-types/asset-inspections.yaml", Content: `linkTypes:
  - apiName: assetInspections
    from: { objectType: Asset, apiName: inspections, cardinality: MANY }
    to: { objectType: Inspection, apiName: asset, cardinality: ONE }
    foreignKey: { on: Inspection, property: assetId }
`},
	})
	rogueConflict := buildTestPackage(t, pkgbundle.BuildOptions{
		Name: "rogue-pkg", Version: "1.0.0", Description: "Collides on Asset", CreatedBy: "alice",
	}, []pkgbundle.FileEntry{
		{Path: "ontology.yaml", Content: coreOntYAML},
		{Path: "object-types/asset.yaml", Content: `objectType:
  apiName: Asset
  primaryKey: assetId
  titleProperty: assetId
  properties:
    assetId: { type: string, required: true }
  datasource: { connector: plant_db, table: public.assets_alt }
`},
	})

	// Publish releases into tenant registry.
	if _, err := svc.PublishPackageRelease(ctx, coreV1, "alice"); err != nil {
		t.Fatalf("PublishPackageRelease core@1.0.0: %v", err)
	}
	// Duplicate release must return 409 RELEASE_ALREADY_EXISTS.
	if _, err := svc.PublishPackageRelease(ctx, coreV1, "alice"); apperr.As(err).Code != "RELEASE_ALREADY_EXISTS" {
		t.Fatalf("expected RELEASE_ALREADY_EXISTS, got %v", err)
	}
	if _, err := svc.PublishPackageRelease(ctx, opsExtV1, "alice"); err != nil {
		t.Fatalf("PublishPackageRelease ops-extension@1.0.0: %v", err)
	}

	// Plan installing ops-extension@1.0.0 into plant_ops -> must order core-assets@1.0.0 BEFORE ops-extension@1.0.0.
	plan, _, err := svc.PlanPackageInstall(ctx, nil, PackagePlanRequest{
		PackageName: "ops-extension", PackageVersion: "1.0.0", TargetOntology: "plant_ops",
	})
	if err != nil {
		t.Fatalf("PlanPackageInstall: %v", err)
	}
	if len(plan.Steps) != 2 || plan.Steps[0].PackageName != "core-assets" || plan.Steps[1].PackageName != "ops-extension" {
		t.Fatalf("unexpected topological plan: %+v", plan.Steps)
	}

	// Installing without installDependencies=true must block with 409 MISSING_DEPENDENCY.
	if _, err := svc.InstallPackage(ctx, nil, InstallPackageInput{
		PackageName: "ops-extension", PackageVersion: "1.0.0", TargetOntology: "plant_ops", InstallDependencies: false,
	}, "alice"); apperr.As(err).Code != "MISSING_DEPENDENCY" {
		t.Fatalf("expected MISSING_DEPENDENCY without installDependencies, got %v", err)
	}

	// Topological cascading install into plant_ops!
	instRes, err := svc.InstallPackage(ctx, nil, InstallPackageInput{
		PackageName: "ops-extension", PackageVersion: "1.0.0", TargetOntology: "plant_ops", InstallDependencies: true,
	}, "alice")
	if err != nil {
		t.Fatalf("cascading InstallPackage: %v", err)
	}
	if len(instRes.InstalledSteps) != 2 {
		t.Fatalf("expected 2 installed steps, got %+v", instRes.InstalledSteps)
	}
	compiledPlant, err := store.GetActiveCompiled(ctx, "plant_ops")
	if err != nil {
		t.Fatalf("GetActiveCompiled(plant_ops): %v", err)
	}
	if compiledPlant.ObjectTypes["Asset"] == nil || compiledPlant.ObjectTypes["Inspection"] == nil || compiledPlant.LinkTypes["assetInspections"] == nil {
		t.Fatalf("composed ontology missing expected assets: objs=%v links=%v", compiledPlant.ObjectTypes, compiledPlant.LinkTypes)
	}

	// Cross-package ownership conflict must fail with 409 PACKAGE_ASSET_CONFLICT.
	if _, err := svc.InstallPackage(ctx, rogueConflict, InstallPackageInput{
		TargetOntology: "plant_ops",
	}, "alice"); apperr.As(err).Code != "PACKAGE_ASSET_CONFLICT" {
		t.Fatalf("expected PACKAGE_ASSET_CONFLICT, got %v", err)
	}

	// Uninstalling core-assets while ops-extension depends on it must fail with 409 PACKAGE_STILL_REQUIRED.
	if _, err := svc.UninstallPackage(ctx, UninstallPackageInput{
		PackageName: "core-assets", TargetOntology: "plant_ops",
	}, "alice"); apperr.As(err).Code != "PACKAGE_STILL_REQUIRED" {
		t.Fatalf("expected PACKAGE_STILL_REQUIRED on uninstalling core-assets, got %v", err)
	}

	// Publish core-assets@1.1.0 and upgrade core-assets in plant_ops cleanly (keeping Inspection intact!).
	if _, err := svc.PublishPackageRelease(ctx, coreV11, "alice"); err != nil {
		t.Fatalf("PublishPackageRelease core@1.1.0: %v", err)
	}
	upRes, err := svc.UpgradePackage(ctx, UpgradePackageInput{
		PackageName: "core-assets", TargetOntology: "plant_ops", TargetVersion: "1.1.0",
	}, "alice")
	if err != nil {
		t.Fatalf("UpgradePackage core-assets -> 1.1.0: %v", err)
	}
	if upRes.FromVersion != "1.0.0" || upRes.ToVersion != "1.1.0" || upRes.Install.PreviousInstallID == "" {
		t.Fatalf("unexpected upgrade result: %+v", upRes)
	}
	compiledUp, err := store.GetActiveCompiled(ctx, "plant_ops")
	if err != nil {
		t.Fatalf("GetActiveCompiled after upgrade: %v", err)
	}
	if compiledUp.ObjectTypes["Asset"].Properties["serialNo"] == nil || compiledUp.ObjectTypes["Inspection"] == nil {
		t.Fatalf("upgrade lost Asset.serialNo or Inspection!")
	}

	// Rollback core-assets back to 1.0.0 (via previousInstallId chain) while keeping Inspection intact!
	rbRes, err := svc.RollbackPackage(ctx, RollbackPackageInput{
		PackageName: "core-assets", TargetOntology: "plant_ops",
	}, "alice")
	if err != nil {
		t.Fatalf("RollbackPackage core-assets: %v", err)
	}
	if rbRes.FromVersion != "1.1.0" || rbRes.ToVersion != "1.0.0" {
		t.Fatalf("unexpected rollback result: %+v", rbRes)
	}

	// Uninstall ops-extension first, then core-assets succeeds cleanly.
	if _, err := svc.UninstallPackage(ctx, UninstallPackageInput{PackageName: "ops-extension", TargetOntology: "plant_ops"}, "alice"); err != nil {
		t.Fatalf("UninstallPackage ops-extension: %v", err)
	}
	if _, err := svc.UninstallPackage(ctx, UninstallPackageInput{PackageName: "core-assets", TargetOntology: "plant_ops"}, "alice"); err != nil {
		t.Fatalf("UninstallPackage core-assets: %v", err)
	}

	// 4. Strict PostgreSQL 19 Row-Level Security verification across org-alpha and org-beta using onto_tenant_rls role!
	var hasRole bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls')`).Scan(&hasRole); err != nil {
		t.Fatalf("check onto_tenant_rls: %v", err)
	}
	if !hasRole {
		t.Fatalf("expected onto_tenant_rls role to exist in PG 19 test database")
	}
	verifyStrictDeveloperEcosystemRLS(t, ctx, pool, store, coreV1)
}

func verifyStrictDeveloperEcosystemRLS(t *testing.T, ctx context.Context, pool *pgxpool.Pool, store *Store, sampleArchive []byte) {
	t.Helper()
	alphaCtx := tenant.WithOrg(ctx, "org-alpha")
	betaCtx := tenant.WithOrg(ctx, "org-beta")

	// Seed rows into org-alpha via Store methods.
	alphaApp, err := store.CreateSDKApplication(alphaCtx, SDKApplication{
		Ontology:         "mro",
		APIName:          "alpha-portal",
		DisplayName:      "Alpha Portal",
		ObjectTypes:      []string{"WorkOrder"},
		LatestSDKVersion: "1.0.0",
		CreatedBy:        "alice",
		UpdatedBy:        "alice",
	})
	if err != nil {
		t.Fatalf("CreateSDKApplication(org-alpha): %v", err)
	}
	if _, err := store.CreateSDKRelease(alphaCtx, SDKApplicationRelease{
		AppID:           alphaApp.ID,
		Ontology:        "mro",
		SDKVersion:      "1.0.0",
		OntologyVersion: 1,
		Languages:       []string{"ts", "react"},
		ChecksumSHA256:  "abc123",
		CreatedBy:       "alice",
	}); err != nil {
		t.Fatalf("CreateSDKRelease(org-alpha): %v", err)
	}
	parsed, err := pkgbundle.ReadAndVerifyArchive(sampleArchive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertPackageRelease(alphaCtx, PackageReleaseRecord{
		PackageName:    "alpha-core",
		PackageVersion: "1.0.0",
		SourceOntology: "core_assets",
		FormatVersion:  "2",
		ChecksumSHA256: parsed.Manifest.ChecksumSHA256,
		Manifest:       parsed.Manifest,
		PublishedBy:    "alice",
	}, sampleArchive); err != nil {
		t.Fatalf("InsertPackageRelease(org-alpha): %v", err)
	}
	if _, err := store.InsertPackageInstall(alphaCtx, PackageInstallRecord{
		PackageName:      "alpha-core",
		PackageVersion:   "1.0.0",
		SourceOntology:   "core_assets",
		TargetOntology:   "alpha_ops",
		InstalledVersion: 1,
		ChecksumSHA256:   parsed.Manifest.ChecksumSHA256,
		Manifest:         parsed.Manifest,
		InstalledBy:      "alice",
		Status:           PackageStatusActive,
	}); err != nil {
		t.Fatalf("InsertPackageInstall(org-alpha): %v", err)
	}

	// Verify Store-level isolation for org-beta.
	if apps, err := store.ListSDKApplications(betaCtx, "mro"); err != nil || len(apps) != 0 {
		t.Fatalf("org-beta leaked sdk_application rows: len=%d err=%v", len(apps), err)
	}
	if _, err := store.GetSDKApplication(betaCtx, "mro", alphaApp.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("org-beta expected 404 on GetSDKApplication, got %v", err)
	}
	if rels, err := store.ListPackageReleases(betaCtx, "", true); err != nil || len(rels) != 0 {
		t.Fatalf("org-beta leaked package_release rows: len=%d err=%v", len(rels), err)
	}
	if insts, err := store.ListPackageInstalls(betaCtx, ""); err != nil || len(insts) != 0 {
		t.Fatalf("org-beta leaked package_install rows: len=%d err=%v", len(insts), err)
	}

	// Verify PostgreSQL engine-level FORCE ROW LEVEL SECURITY under non-superuser role onto_tenant_rls
	// WITHOUT any WHERE org_id filter!
	for _, tbl := range []string{
		"oms.sdk_application",
		"oms.sdk_application_release",
		"oms.package_release",
		"oms.package_install",
	} {
		// As org-alpha under onto_tenant_rls -> must see >= 1 row.
		txA, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := txA.Exec(ctx, `SET LOCAL ROLE onto_tenant_rls`); err != nil {
			txA.Rollback(ctx)
			t.Fatalf("SET LOCAL ROLE onto_tenant_rls: %v", err)
		}
		if err := tenant.ApplyTx(alphaCtx, txA); err != nil {
			txA.Rollback(ctx)
			t.Fatal(err)
		}
		var cntA int
		if err := txA.QueryRow(ctx, `SELECT count(*) FROM `+tbl).Scan(&cntA); err != nil {
			txA.Rollback(ctx)
			t.Fatalf("SELECT %s as onto_tenant_rls(org-alpha): %v", tbl, err)
		}
		_ = txA.Rollback(ctx)
		if cntA == 0 {
			t.Errorf("onto_tenant_rls(org-alpha) saw 0 rows in %s, expected >= 1", tbl)
		}

		// As org-beta under onto_tenant_rls -> MUST see strictly 0 rows even with bare SELECT count(*)!
		txB, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := txB.Exec(ctx, `SET LOCAL ROLE onto_tenant_rls`); err != nil {
			txB.Rollback(ctx)
			t.Fatalf("SET LOCAL ROLE onto_tenant_rls: %v", err)
		}
		if err := tenant.ApplyTx(betaCtx, txB); err != nil {
			txB.Rollback(ctx)
			t.Fatal(err)
		}
		var cntB int
		if err := txB.QueryRow(ctx, `SELECT count(*) FROM `+tbl).Scan(&cntB); err != nil {
			txB.Rollback(ctx)
			t.Fatalf("SELECT %s as onto_tenant_rls(org-beta): %v", tbl, err)
		}
		_ = txB.Rollback(ctx)
		if cntB != 0 {
			t.Errorf("STRICT RLS VIOLATION: onto_tenant_rls(org-beta) saw %d row(s) in %s!", cntB, tbl)
		}
	}
}
