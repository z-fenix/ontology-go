//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/tenant"
)

func TestCompassHierarchyCatalogAndPackageSignaturesStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PG: %v", err)
	}
	t.Cleanup(pool.Close)

	// Enable strict PostgreSQL 19 RLS enforcement via onto_tenant_rls role.
	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS role onto_tenant_rls unavailable: %v", err)
	}

	const (
		orgA = "org_compass_sig_a"
		orgB = "org_compass_sig_b"
	)
	cleanup := func() {
		// Delete children deepest-first to honor parent_id ON DELETE RESTRICT.
		for _, org := range []string{orgA, orgB} {
			for i := 0; i < 10; i++ {
				_, _ = pool.Exec(ctx, `DELETE FROM oms.project WHERE org_id = $1 AND id NOT IN (SELECT parent_id FROM oms.project WHERE org_id = $1 AND parent_id IS NOT NULL)`, org)
			}
			_, _ = pool.Exec(ctx, `DELETE FROM oms.package_install WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.package_release WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.branch WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.type_registry WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.applied_migration WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE org_id = $1`, org)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	store := NewStore(pool)
	svc := NewService(store)
	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	hd.SetCompassStore(NewCompassStore(pool))
	router := hd.Routes()

	doJSON := func(method, path, org, actor, groups, markings string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, merr := json.Marshal(body)
			if merr != nil {
				t.Fatalf("marshal body: %v", merr)
			}
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tenant.OrgHeader, org)
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// -------------------------------------------------------------------------
	// 1. Compass 8-Level Folder Hierarchy, Cycle Check, Depth Check, Monotonic Markings & Strict RLS
	// -------------------------------------------------------------------------
	var chainIDs []string
	for lvl := 1; lvl <= MaxCompassFolderDepth; lvl++ {
		payload := map[string]any{
			"slug":        fmt.Sprintf("lvl_%d_folder", lvl),
			"displayName": fmt.Sprintf("Hierarchy Level %d", lvl),
		}
		if lvl > 1 {
			payload["parentId"] = chainIDs[lvl-2]
		}
		switch lvl {
		case 1:
			payload["classification"] = "CONFIDENTIAL"
			payload["markings"] = []string{"EXPORT_CONTROL"}
		case 2:
			// Intentionally lower own classification ("PUBLIC") to verify monotonic inheritance keeps CONFIDENTIAL!
			payload["classification"] = "PUBLIC"
			payload["markings"] = []string{"AVIATION_MRO"}
		default:
			payload["classification"] = "INTERNAL"
		}
		rec := doJSON(http.MethodPost, "/api/v1/projects", orgA, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("create level %d failed: %d %s", lvl, rec.Code, rec.Body.String())
		}
		var proj CompassProject
		if err := json.Unmarshal(rec.Body.Bytes(), &proj); err != nil {
			t.Fatalf("decode level %d: %v", lvl, err)
		}
		if proj.Depth != lvl {
			t.Fatalf("level %d depth = %d", lvl, proj.Depth)
		}
		if len(proj.PathSlugs) != lvl {
			t.Fatalf("level %d pathSlugs = %v", lvl, proj.PathSlugs)
		}
		if lvl >= 2 {
			if proj.EffectiveClassification != "CONFIDENTIAL" {
				t.Fatalf("level %d effectiveClassification = %q, want CONFIDENTIAL", lvl, proj.EffectiveClassification)
			}
			if !slices.Contains(proj.InheritedMarkings, "EXPORT_CONTROL") {
				t.Fatalf("level %d missing inherited EXPORT_CONTROL: %v", lvl, proj.InheritedMarkings)
			}
			if !slices.Contains(proj.EffectiveMarkings, "EXPORT_CONTROL") || !slices.Contains(proj.EffectiveMarkings, "AVIATION_MRO") {
				t.Fatalf("level %d effectiveMarkings = %v, want union [AVIATION_MRO EXPORT_CONTROL]", lvl, proj.EffectiveMarkings)
			}
		}
		chainIDs = append(chainIDs, proj.ID)
	}

	// Depth 9 must fail closed with 400 FOLDER_DEPTH_EXCEEDED.
	recDepth9 := doJSON(http.MethodPost, "/api/v1/projects", orgA, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", map[string]any{
		"parentId":    chainIDs[7],
		"slug":        "lvl_9_too_deep",
		"displayName": "Too Deep Level 9",
	})
	if recDepth9.Code != http.StatusBadRequest || !strings.Contains(recDepth9.Body.String(), "FOLDER_DEPTH_EXCEEDED") {
		t.Fatalf("level 9 = %d %s, want 400 FOLDER_DEPTH_EXCEEDED", recDepth9.Code, recDepth9.Body.String())
	}

	// Reparenting level 1 under level 3 must fail closed with 400 FOLDER_CYCLE_DETECTED.
	recCycle := doJSON(http.MethodPut, "/api/v1/projects/"+chainIDs[0], orgA, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", map[string]any{
		"parentId": chainIDs[2],
	})
	if recCycle.Code != http.StatusBadRequest || !strings.Contains(recCycle.Body.String(), "FOLDER_CYCLE_DETECTED") {
		t.Fatalf("cycle reparent = %d %s, want 400 FOLDER_CYCLE_DETECTED", recCycle.Code, recCycle.Body.String())
	}

	// Deleting a parent folder that still has children must fail with 409 FOLDER_NOT_EMPTY.
	recNonEmpty := doJSON(http.MethodDelete, "/api/v1/projects/"+chainIDs[0], orgA, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", nil)
	if recNonEmpty.Code != http.StatusConflict || !strings.Contains(recNonEmpty.Body.String(), "FOLDER_NOT_EMPTY") {
		t.Fatalf("delete non-empty parent = %d %s, want 409 FOLDER_NOT_EMPTY", recNonEmpty.Code, recNonEmpty.Body.String())
	}

	// Caller possessing ONLY AVIATION_MRO (lacking ancestor's EXPORT_CONTROL) must NOT see level 2 or level 8!
	recUnclearedList := doJSON(http.MethodGet, "/api/v1/projects", orgA, "bob", "staff", "AVIATION_MRO", nil)
	if recUnclearedList.Code != http.StatusOK {
		t.Fatalf("uncleared list = %d %s", recUnclearedList.Code, recUnclearedList.Body.String())
	}
	if strings.Contains(recUnclearedList.Body.String(), "lvl_2_folder") || strings.Contains(recUnclearedList.Body.String(), "lvl_8_folder") {
		t.Fatalf("uncleared caller leaked ancestor-marked folders: %s", recUnclearedList.Body.String())
	}
	recUnclearedGet := doJSON(http.MethodGet, "/api/v1/projects/"+chainIDs[7], orgA, "bob", "staff", "AVIATION_MRO", nil)
	if recUnclearedGet.Code != http.StatusNotFound {
		t.Fatalf("uncleared get leaf = %d, want 404", recUnclearedGet.Code)
	}

	// Strict PG 19 RLS: Tenant B with all markings must see ZERO Tenant A projects.
	recTenantB := doJSON(http.MethodGet, "/api/v1/projects", orgB, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", nil)
	if recTenantB.Code != http.StatusOK || strings.Contains(recTenantB.Body.String(), "lvl_1_folder") {
		t.Fatalf("tenant B leaked tenant A folders: %d %s", recTenantB.Code, recTenantB.Body.String())
	}

	// -------------------------------------------------------------------------
	// 2. Global Cross-Asset Catalog Search (GET /api/v1/search/catalog)
	// -------------------------------------------------------------------------
	recCatAllowed := doJSON(http.MethodGet, "/api/v1/search/catalog?q=Hierarchy+Level+8", orgA, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", nil)
	if recCatAllowed.Code != http.StatusOK {
		t.Fatalf("catalog search allowed = %d %s", recCatAllowed.Code, recCatAllowed.Body.String())
	}
	if !strings.Contains(recCatAllowed.Body.String(), `"COMPASS_FOLDER"`) || !strings.Contains(recCatAllowed.Body.String(), `"lvl_8_folder"`) {
		t.Fatalf("catalog search missed cleared Compass folder: %s", recCatAllowed.Body.String())
	}

	// Uncleared caller searching for same query must get 0 hits for ancestor-marked folder.
	recCatTrimmed := doJSON(http.MethodGet, "/api/v1/search/catalog?q=Hierarchy+Level+8", orgA, "bob", "staff", "AVIATION_MRO", nil)
	if recCatTrimmed.Code != http.StatusOK {
		t.Fatalf("catalog search trimmed = %d %s", recCatTrimmed.Code, recCatTrimmed.Body.String())
	}
	if strings.Contains(recCatTrimmed.Body.String(), `"lvl_8_folder"`) {
		t.Fatalf("catalog search leaked CBAC-protected Compass folder to uncleared user: %s", recCatTrimmed.Body.String())
	}

	// Tenant B catalog search must not see Tenant A folder.
	recCatTenantB := doJSON(http.MethodGet, "/api/v1/search/catalog?q=Hierarchy+Level+8", orgB, "alice", "sys_admin", "EXPORT_CONTROL,AVIATION_MRO", nil)
	if recCatTenantB.Code != http.StatusOK || strings.Contains(recCatTenantB.Body.String(), `"lvl_8_folder"`) {
		t.Fatalf("catalog search leaked across tenants: %d %s", recCatTenantB.Code, recCatTenantB.Body.String())
	}

	// -------------------------------------------------------------------------
	// 3. Dual-Profile Package Signatures (ed25519 + sm2-sm3), Fail-Closed & Preflight
	// -------------------------------------------------------------------------
	srcFiles := []pkgbundle.FileEntry{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: pkg_sig_demo
  displayName: Signed Package Demo
`,
		},
		{
			Path: "objects.yaml",
			Content: `objectTypes:
  - apiName: AssetItem
    displayName: Asset Item
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
`,
		},
	}
	// Compile minimal ontology to build a real .ontopkg.tar.gz bundle.
	omsFiles := make([]SourceFile, 0, len(srcFiles))
	for _, f := range srcFiles {
		omsFiles = append(omsFiles, SourceFile{Path: f.Path, Content: f.Content})
	}
	compiled, diags := compileFiles(omsFiles)
	if diags.HasErrors(false) {
		t.Fatalf("compile package fixtures: %v", diags)
	}
	unsignedArchive, _, err := pkgbundle.BuildArchive(pkgbundle.BuildOptions{
		Name:      "signed-demo-pkg",
		Version:   "1.0.0",
		CreatedBy: "release-bot",
		Compiled:  compiled,
	}, srcFiles)
	if err != nil {
		t.Fatalf("build archive: %v", err)
	}

	edPriv, edPubPEM, edKeyID, _, err := pkgbundle.GenerateSigningKeyPair(pkgbundle.AlgEd25519)
	if err != nil {
		t.Fatalf("ed25519 keygen: %v", err)
	}
	smPriv, smPubPEM, smKeyID, _, err := pkgbundle.GenerateSigningKeyPair(pkgbundle.AlgSM2SM3)
	if err != nil {
		t.Fatalf("sm2-sm3 keygen: %v", err)
	}
	untrustedPriv, _, _, _, err := pkgbundle.GenerateSigningKeyPair(pkgbundle.AlgEd25519)
	if err != nil {
		t.Fatalf("untrusted keygen: %v", err)
	}

	edSignedArchive, _, err := pkgbundle.SignArchive(unsignedArchive, edPriv, pkgbundle.SignOptions{SignedBy: "ci-ed25519"})
	if err != nil {
		t.Fatalf("sign ed25519: %v", err)
	}
	// Build a second SemVer release (1.0.1) signed with SM2-SM3.
	unsignedArchiveV2, _, err := pkgbundle.BuildArchive(pkgbundle.BuildOptions{
		Name:      "signed-demo-pkg",
		Version:   "1.0.1",
		CreatedBy: "release-bot-gm",
		Compiled:  compiled,
	}, srcFiles)
	if err != nil {
		t.Fatalf("build archive v2: %v", err)
	}
	smSignedArchive, _, err := pkgbundle.SignArchive(unsignedArchiveV2, smPriv, pkgbundle.SignOptions{SignedBy: "ci-sm2-sm3"})
	if err != nil {
		t.Fatalf("sign sm2-sm3: %v", err)
	}
	untrustedSigned, _, err := pkgbundle.SignArchive(unsignedArchive, untrustedPriv, pkgbundle.SignOptions{SignedBy: "rogue"})
	if err != nil {
		t.Fatalf("sign untrusted: %v", err)
	}

	trustedKeys, err := pkgbundle.ParseTrustedPublicKeys(string(edPubPEM) + "\n" + string(smPubPEM))
	if err != nil {
		t.Fatalf("parse trusted keys: %v", err)
	}
	svc.SetPackageVerifyPolicy(pkgbundle.VerifyPolicy{
		Mode:        pkgbundle.VerifyModeRequired,
		TrustedKeys: trustedKeys,
	})

	// 3a. Unsigned package rejected with 403 PACKAGE_SIGNATURE_INVALID under required mode.
	recUnsigned := doJSON(http.MethodPost, "/api/v1/packages/releases", orgA, "alice", "sys_admin", "", map[string]any{
		"archiveBase64": base64.StdEncoding.EncodeToString(unsignedArchive),
	})
	if recUnsigned.Code != http.StatusForbidden || !strings.Contains(recUnsigned.Body.String(), "PACKAGE_SIGNATURE_INVALID") {
		t.Fatalf("unsigned publish under required mode = %d %s, want 403 PACKAGE_SIGNATURE_INVALID", recUnsigned.Code, recUnsigned.Body.String())
	}

	// 3b. Untrusted key rejected with 403 PACKAGE_SIGNATURE_INVALID.
	recUntrusted := doJSON(http.MethodPost, "/api/v1/packages/releases", orgA, "alice", "sys_admin", "", map[string]any{
		"archiveBase64": base64.StdEncoding.EncodeToString(untrustedSigned),
	})
	if recUntrusted.Code != http.StatusForbidden || !strings.Contains(recUntrusted.Body.String(), "PACKAGE_SIGNATURE_INVALID") {
		t.Fatalf("untrusted publish under required mode = %d %s, want 403 PACKAGE_SIGNATURE_INVALID", recUntrusted.Code, recUntrusted.Body.String())
	}

	// 3c. Trusted Ed25519 package publishes 201 and persists signature metadata.
	recEd := doJSON(http.MethodPost, "/api/v1/packages/releases", orgA, "alice", "sys_admin", "", map[string]any{
		"archiveBase64": base64.StdEncoding.EncodeToString(edSignedArchive),
	})
	if recEd.Code != http.StatusCreated {
		t.Fatalf("ed25519 publish = %d %s", recEd.Code, recEd.Body.String())
	}
	var edRel PackageReleaseRecord
	if err := json.Unmarshal(recEd.Body.Bytes(), &edRel); err != nil {
		t.Fatalf("decode ed release: %v", err)
	}
	if edRel.SignatureAlg != pkgbundle.AlgEd25519 || edRel.SignerKeyID != edKeyID || edRel.SignatureStatus != pkgbundle.SigStatusVerified {
		t.Fatalf("unexpected ed25519 persisted signature: %+v", edRel)
	}

	// 3d. Trusted SM2-SM3 package publishes 201 and persists signature metadata.
	recSM := doJSON(http.MethodPost, "/api/v1/packages/releases", orgA, "alice", "sys_admin", "", map[string]any{
		"archiveBase64": base64.StdEncoding.EncodeToString(smSignedArchive),
	})
	if recSM.Code != http.StatusCreated {
		t.Fatalf("sm2-sm3 publish = %d %s", recSM.Code, recSM.Body.String())
	}
	var smRel PackageReleaseRecord
	if err := json.Unmarshal(recSM.Body.Bytes(), &smRel); err != nil {
		t.Fatalf("decode sm2 release: %v", err)
	}
	if smRel.SignatureAlg != pkgbundle.AlgSM2SM3 || smRel.SignerKeyID != smKeyID || smRel.SignatureStatus != pkgbundle.SigStatusVerified {
		t.Fatalf("unexpected sm2-sm3 persisted signature: %+v", smRel)
	}

	// 3e. Zero-side-effect Promotion Preflight on trusted SM2-SM3 release returns readyToInstall=true without writing DB!
	recPreOK := doJSON(http.MethodPost, "/api/v1/ontologies/pkg_sig_target_a/packages/preflight", orgA, "alice", "sys_admin", "", map[string]any{
		"packageName":    "signed-demo-pkg",
		"packageVersion": "1.0.1",
	})
	if recPreOK.Code != http.StatusOK {
		t.Fatalf("preflight trusted = %d %s", recPreOK.Code, recPreOK.Body.String())
	}
	var preOK PackagePreflightResult
	if err := json.Unmarshal(recPreOK.Body.Bytes(), &preOK); err != nil {
		t.Fatalf("decode preflight ok: %v", err)
	}
	if !preOK.ReadyToInstall || !preOK.Signature.Allowed || preOK.Signature.Status != pkgbundle.SigStatusVerified || preOK.Signature.Algorithm != pkgbundle.AlgSM2SM3 {
		t.Fatalf("unexpected preflight trusted verdict: %+v", preOK)
	}

	// Verify ZERO side effects in oms.package_install and oms.ontology for orgA.
	var installCount, ontCount int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM oms.package_install WHERE org_id = $1`, orgA).Scan(&installCount)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM oms.ontology WHERE org_id = $1 AND api_name = 'pkg_sig_target_a'`, orgA).Scan(&ontCount)
	if installCount != 0 || ontCount != 0 {
		t.Fatalf("preflight mutated database! installs=%d ontologies=%d", installCount, ontCount)
	}

	// 3f. Preflight on unsigned archive under required mode returns HTTP 200 with readyToInstall=false & allowed=false.
	recPreBlock := doJSON(http.MethodPost, "/api/v1/ontologies/pkg_sig_target_a/packages/preflight", orgA, "alice", "sys_admin", "", map[string]any{
		"archiveBase64": base64.StdEncoding.EncodeToString(unsignedArchive),
	})
	if recPreBlock.Code != http.StatusOK {
		t.Fatalf("preflight unsigned = %d %s", recPreBlock.Code, recPreBlock.Body.String())
	}
	var preBlock PackagePreflightResult
	if err := json.Unmarshal(recPreBlock.Body.Bytes(), &preBlock); err != nil {
		t.Fatalf("decode preflight blocked: %v", err)
	}
	if preBlock.ReadyToInstall || preBlock.Signature.Allowed || preBlock.Signature.Status != pkgbundle.SigStatusUnsigned {
		t.Fatalf("expected unsigned preflight blocked under required mode, got %+v", preBlock)
	}

	// Keep filepath import meaningful if needed or remove unused imports cleanly.
	_ = filepath.Clean(".")
}
