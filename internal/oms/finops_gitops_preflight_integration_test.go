//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationFinOpsGitOpsConflictAndPackagePreflightDiff(t *testing.T) {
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

	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS role onto_tenant_rls unavailable: %v", err)
	}

	const (
		orgA = "org_finops_gitops_a"
		orgB = "org_finops_gitops_b"
	)

	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			_, _ = pool.Exec(ctx, `DELETE FROM oms.asset_usage_daily WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM agent.usage_ledger WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM pipeline.run WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM pipeline.definition WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.sync_run WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.sdk_application WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.tenant_secret WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_import_ref WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.package_install WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.package_release WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.branch WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version_file WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.type_registry WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.applied_migration WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE org_id = $1`, org)
		}
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.finops_asset CASCADE`)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.finops_asset__history CASCADE`)
	}
	cleanup()
	t.Cleanup(cleanup)

	store := NewStore(pool)
	svc := NewService(store)
	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	router := hd.Routes()

	doJSON := func(method, path, org, actor, groups string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tenant.OrgHeader, org)
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Seed base ontology in orgA for FinOps, GitOps conflict, and Preflight testing.
	baseFiles := []SourceFile{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: finops_demo
  displayName: FinOps Demo
  exports:
    objectTypes: [FinopsAsset]
`,
		},
		{
			Path: "objects.yaml",
			Content: `objectTypes:
  - apiName: FinopsAsset
    displayName: FinOps Asset
    primaryKey: id
    titleProperty: name
    properties:
      id:
        type: string
        required: true
      name:
        type: string
        required: true
`,
		},
	}

	recPub := doJSON(http.MethodPost, "/api/v1/ontologies/finops_demo/versions", orgA, "alice", "sys_admin", map[string]any{
		"gitCommit": "seed-1",
		"files":     baseFiles,
	})
	if recPub.Code != http.StatusCreated && recPub.Code != http.StatusOK {
		t.Fatalf("publish finops_demo = %d %s", recPub.Code, recPub.Body.String())
	}

	// 2. Seed multi-tenant FinOps records across orgA and orgB and verify strict RLS isolation.
	if _, err := pool.Exec(ctx, `
INSERT INTO oms.asset_usage_daily (org_id, ontology, asset_kind, asset_name, property_name, consumer_id, read_count, write_count, error_count)
VALUES
  ($1, 'finops_demo', 'OBJECT_TYPE', 'FinopsAsset', '', 'osdk-mobile', 120, 15, 2),
  ($1, 'finops_demo', 'FUNCTION_TYPE', 'scoreAsset', '', 'osdk-mobile', 30, 0, 0),
  ($2, 'finops_demo', 'OBJECT_TYPE', 'FinopsAsset', '', 'beta-client', 999, 99, 0)`, orgA, orgB); err != nil {
		t.Fatalf("seed asset_usage_daily: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO agent.usage_ledger (org_id, actor_id, ontology, source_kind, provider, model, input_tokens, output_tokens, cost_cny)
VALUES
  ($1, 'alice', 'finops_demo', 'AGENT_SESSION', 'openai', 'gpt-4o-mini', 1500, 500, 0.25),
  ($2, 'bob', 'finops_demo', 'AGENT_SESSION', 'openai', 'gpt-4o-mini', 90000, 10000, 99.99)`, orgA, orgB); err != nil {
		t.Fatalf("seed usage_ledger: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO oms.sync_run (id, org_id, ontology, object_type, mode, status, rows_synced)
VALUES ('sr_fin_a', $1, 'finops_demo', 'FinopsAsset', 'INCREMENTAL', 'SUCCEEDED', 450),
       ('sr_fin_b', $2, 'finops_demo', 'FinopsAsset', 'INCREMENTAL', 'SUCCEEDED', 8888)`, orgA, orgB); err != nil {
		t.Fatalf("seed sync_run: %v", err)
	}

	recFin := doJSON(http.MethodGet, "/api/v1/finops/summary?windowDays=30", orgA, "alice", "sys_admin", nil)
	if recFin.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/finops/summary = %d %s", recFin.Code, recFin.Body.String())
	}
	var fin FinOpsSummaryResponse
	if err := json.Unmarshal(recFin.Body.Bytes(), &fin); err != nil {
		t.Fatalf("decode finops: %v", err)
	}
	if fin.OrgID != orgA || fin.Totals.APIReads != 150 || fin.Totals.APIWrites != 15 || fin.Totals.FunctionCalls != 30 ||
		fin.Totals.AITotalTokens != 2000 || fin.Totals.AICostCNY != 0.25 || fin.Totals.SyncRows != 450 {
		t.Fatalf("unexpected orgA FinOps totals (possible RLS leak): %+v", fin.Totals)
	}
	if len(fin.ByConsumer) != 1 || fin.ByConsumer[0].ConsumerID != "osdk-mobile" {
		t.Fatalf("unexpected FinOps byConsumer: %+v", fin.ByConsumer)
	}

	// Non-owner MUST get 403 on /api/v1/finops/summary.
	recFinDeny := doJSON(http.MethodGet, "/api/v1/finops/summary", orgA, "staff1", "staff", nil)
	if recFinDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-owner finops summary, got %d", recFinDeny.Code)
	}

	// 3. Bi-Directional GitOps optimistic concurrency guard (409 BRANCH_HEAD_CONFLICT).
	recBr := doJSON(http.MethodPost, "/api/v1/ontologies/finops_demo/branches", orgA, "alice", "sys_admin", map[string]any{"name": "gitops-sync"})
	if recBr.Code != http.StatusCreated {
		t.Fatalf("create branch = %d %s", recBr.Code, recBr.Body.String())
	}
	// Publish with matching expectedHeadVersion=1 -> 201 (advances to v2).
	v2Files := []SourceFile{
		baseFiles[0],
		{
			Path: "objects.yaml",
			Content: baseFiles[1].Content + `      notes:
        type: string
`,
		},
	}
	v1 := int64(1)
	recBrPub1 := doJSON(http.MethodPost, "/api/v1/ontologies/finops_demo/branches/gitops-sync/versions", orgA, "alice", "sys_admin", map[string]any{
		"expectedHeadVersion": v1,
		"files":               v2Files,
	})
	if recBrPub1.Code != http.StatusCreated {
		t.Fatalf("branch publish v1->v2 = %d %s", recBrPub1.Code, recBrPub1.Body.String())
	}
	// Stale publish with expectedHeadVersion=1 MUST fail 409 BRANCH_HEAD_CONFLICT!
	recBrConflict := doJSON(http.MethodPost, "/api/v1/ontologies/finops_demo/branches/gitops-sync/versions", orgA, "alice", "sys_admin", map[string]any{
		"expectedHeadVersion": v1,
		"files":               v2Files,
	})
	if recBrConflict.Code != http.StatusConflict || !bytes.Contains(recBrConflict.Body.Bytes(), []byte("BRANCH_HEAD_CONFLICT")) {
		t.Fatalf("expected 409 BRANCH_HEAD_CONFLICT, got %d %s", recBrConflict.Code, recBrConflict.Body.String())
	}

	// 4. Cross-Environment .ontopkg Promotion Preflight (POST /api/v1/packages/preflight-diff):
	// Register an OSDK app referencing FinopsAsset, and build a package that drops FinopsAsset and adds a connector+webhook referencing vault://promo/erp-dsn & vault://promo/wh-token.
	recApp := doJSON(http.MethodPost, "/api/v1/ontologies/finops_demo/sdkApps", orgA, "alice", "sys_admin", map[string]any{
		"apiName":     "asset-portal",
		"displayName": "Asset Portal",
		"objectTypes": []string{"FinopsAsset"},
	})
	if recApp.Code != http.StatusCreated {
		t.Fatalf("create sdkApp = %d %s", recApp.Code, recApp.Body.String())
	}

	pkgEntries := []pkgbundle.FileEntry{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: finops_demo
  displayName: FinOps Demo v2
  connectors:
    erpPrimary:
      kind: postgres
      dsnRef: "vault://promo/erp-dsn"
`,
		},
		{
			Path: "objects.yaml",
			Content: `objectTypes:
  - apiName: FinopsContract
    displayName: FinOps Contract
    primaryKey: id
    titleProperty: title
    properties:
      id:
        type: string
        required: true
      title:
        type: string
        required: true
`,
		},
		{
			Path: "webhooks.yaml",
			Content: `webhooks:
  - name: erpNotify
    method: POST
    url: "https://erp.example.com/hook"
    auth:
      type: bearer
      secretRef: "vault://promo/wh-token"
`,
		},
	}
	archiveBytes, _, err := pkgbundle.BuildArchive(pkgbundle.BuildOptions{
		Name:    "finops-promo-pkg",
		Version: "2.0.0",
	}, pkgEntries)
	if err != nil {
		t.Fatalf("BuildArchive: %v", err)
	}

	recPre := doJSON(http.MethodPost, "/api/v1/packages/preflight-diff", orgA, "alice", "sys_admin", map[string]any{
		"targetOntology": "finops_demo",
		"archiveBase64":  base64.StdEncoding.EncodeToString(archiveBytes),
	})
	if recPre.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/packages/preflight-diff = %d %s", recPre.Code, recPre.Body.String())
	}
	var pre PackagePreflightResult
	if err := json.Unmarshal(recPre.Body.Bytes(), &pre); err != nil {
		t.Fatalf("decode preflight-diff: %v", err)
	}
	if pre.ReadyToInstall {
		t.Fatalf("expected ReadyToInstall=false due to missing vault secrets, got %+v", pre)
	}
	if len(pre.RequiredConnectors) != 1 || pre.RequiredConnectors[0].Name != "erpPrimary" {
		t.Fatalf("expected 1 required connector erpPrimary, got %+v", pre.RequiredConnectors)
	}
	if len(pre.RequiredWebhooks) != 1 || pre.RequiredWebhooks[0].Name != "erpNotify" {
		t.Fatalf("expected 1 required webhook erpNotify, got %+v", pre.RequiredWebhooks)
	}
	if len(pre.MissingSecrets) != 2 {
		t.Fatalf("expected 2 missing vault secrets, got %+v", pre.MissingSecrets)
	}
	if pre.SDKCompatible || len(pre.ImpactedSDKApps) != 1 || pre.ImpactedSDKApps[0].APIName != "asset-portal" {
		t.Fatalf("expected asset-portal OSDK drift detection, got sdkCompatible=%v impacted=%+v", pre.SDKCompatible, pre.ImpactedSDKApps)
	}
	if pre.SemanticDiffSummary.BreakingChanges == 0 || len(pre.SemanticDiffSummary.AddedObjectTypes) != 1 || len(pre.SemanticDiffSummary.RemovedObjectTypes) != 1 {
		t.Fatalf("unexpected semanticDiffSummary: %+v", pre.SemanticDiffSummary)
	}

	// Provision both secrets in oms.tenant_secret for orgA -> MissingSecrets becomes 0 and ReadyToInstall becomes true!
	if _, err := pool.Exec(ctx, `
INSERT INTO oms.tenant_secret (id, org_id, name, scope, ciphertext, nonce)
VALUES
  ('sec_promo_1', $1, 'promo/erp-dsn', 'CONNECTOR', 'x', 'x'),
  ('sec_promo_2', $1, 'promo/wh-token', 'WEBHOOK', 'x', 'x')`, orgA); err != nil {
		t.Fatalf("seed tenant secrets: %v", err)
	}
	recPre2 := doJSON(http.MethodPost, "/api/v1/packages/preflight-diff", orgA, "alice", "sys_admin", map[string]any{
		"targetOntology": "finops_demo",
		"archiveBase64":  base64.StdEncoding.EncodeToString(archiveBytes),
	})
	if recPre2.Code != http.StatusOK {
		t.Fatalf("second preflight-diff = %d %s", recPre2.Code, recPre2.Body.String())
	}
	var pre2 PackagePreflightResult
	_ = json.Unmarshal(recPre2.Body.Bytes(), &pre2)
	if len(pre2.MissingSecrets) != 0 || !pre2.ReadyToInstall {
		t.Fatalf("expected 0 missing secrets and ReadyToInstall=true after provisioning, got missing=%v blockers=%v", pre2.MissingSecrets, pre2.PromotionBlockers)
	}
}
