//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/tenant"
)

func TestAssetUsageTelemetryAndSunsetProposalGatePGStrictRLSIntegration(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org-alpha"), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org-beta"), true)

	_, _ = pool.Exec(ctx, `TRUNCATE oms.asset_usage_daily, oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment CASCADE`)

	ontMeta := "ontology:\n  apiName: gov_fleet\n  displayName: Governed Fleet\n"
	futureSunset := time.Now().UTC().AddDate(0, 6, 0).Format(time.RFC3339)
	objectsYAML := `objectTypes:
  - apiName: Warehouse
    displayName: Warehouse
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      legacyCode:
        type: string
        status: DEPRECATED
        deprecatedReason: Use id instead
        replacedBy: id
        sunsetAt: ` + futureSunset + `
`
	if _, err := svc.Publish(ctxAlpha, PublishInput{
		Ontology:  "gov_fleet",
		GitCommit: "v1-alpha",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontMeta},
			{Path: "objects.yaml", Content: objectsYAML},
		},
	}); err != nil {
		t.Fatalf("publish v1 alpha: %v", err)
	}
	if _, err := svc.Publish(ctxBeta, PublishInput{
		Ontology:  "gov_fleet",
		GitCommit: "v1-beta",
		Actor:     "beta_admin",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontMeta},
			{Path: "objects.yaml", Content: objectsYAML},
		},
	}); err != nil {
		t.Fatalf("publish v1 beta: %v", err)
	}

	// Flush lock-free usage counters for both tenants and verify strict RLS tenant isolation.
	rec := usage.NewRecorder(pool)
	rec.RecordRead("org-alpha", "gov_fleet", usage.KindObjectType, "Warehouse", "", "osdk/ts/dispatch-app")
	rec.RecordRead("org-alpha", "gov_fleet", usage.KindProperty, "Warehouse", "legacyCode", "osdk/ts/dispatch-app")
	rec.RecordRead("org-alpha", "gov_fleet", usage.KindProperty, "Warehouse", "legacyCode", "osdk/ts/dispatch-app")
	rec.RecordRead("org-beta", "gov_fleet", usage.KindProperty, "Warehouse", "legacyCode", "osdk/python/beta-only-client")
	if err := rec.Flush(ctxAlpha); err != nil {
		t.Fatalf("rec.Flush: %v", err)
	}

	alphaUsage, err := svc.GetAssetUsage(ctxAlpha, "gov_fleet", 14, "", "")
	if err != nil {
		t.Fatalf("GetAssetUsage alpha: %v", err)
	}
	if alphaUsage.TotalReads != 3 || alphaUsage.DeprecatedActiveAssets != 1 {
		t.Fatalf("unexpected alpha usage: %+v", alphaUsage)
	}
	for _, it := range alphaUsage.Items {
		for _, c := range it.Consumers {
			if strings.Contains(c.ConsumerID, "beta-only") {
				t.Fatalf("strict RLS leak: org-alpha saw org-beta consumer %q", c.ConsumerID)
			}
		}
	}
	betaUsage, err := svc.GetAssetUsage(ctxBeta, "gov_fleet", 14, "", "")
	if err != nil {
		t.Fatalf("GetAssetUsage beta: %v", err)
	}
	if betaUsage.TotalReads != 1 || len(betaUsage.Items) != 1 || betaUsage.Items[0].Consumers[0].ConsumerID != "osdk/python/beta-only-client" {
		t.Fatalf("unexpected beta usage: %+v", betaUsage)
	}

	// HTTP contributor vs non-contributor RBAC check on GET /usage.
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path, orgID, actor, groups string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Org-Id", orgID)
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	resp := doReq(http.MethodGet, "/api/v1/ontologies/gov_fleet/usage?days=14", "org-alpha", "bob", "viewer", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-contributor GET /usage = %d, want 403", resp.StatusCode)
	}
	resp = doReq(http.MethodGet, "/api/v1/ontologies/gov_fleet/usage?days=14", "org-alpha", "alice", "sys_admin", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner GET /usage = %d, want 200", resp.StatusCode)
	}
	var gotUsage AssetUsageResponse
	_ = json.NewDecoder(resp.Body).Decode(&gotUsage)
	resp.Body.Close()
	if gotUsage.TotalReads != 3 {
		t.Fatalf("GET /usage totalReads = %d, want 3", gotUsage.TotalReads)
	}

	// Create branch dropping deprecated legacyCode (both active usage AND future sunsetAt).
	if _, err := svc.CreateBranch(ctxAlpha, "gov_fleet", "feat/drop-legacy-code", "alice"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}
	dropYAML := `objectTypes:
  - apiName: Warehouse
    displayName: Warehouse
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
`
	dropMigYAML := `migrations:
  - type: dropProperty
    objectType: Warehouse
    property: legacyCode
`
	if _, err := svc.PublishBranch(ctxAlpha, "gov_fleet", "feat/drop-legacy-code", []SourceFile{
		{Path: "ontology.yaml", Content: ontMeta},
		{Path: "objects.yaml", Content: dropYAML},
		{Path: "migrations.yaml", Content: dropMigYAML},
	}, "alice"); err != nil {
		t.Fatalf("PublishBranch: %v", err)
	}
	prop, err := svc.CreateProposal(ctxAlpha, "gov_fleet", CreateProposalInput{
		Title:             "Drop Warehouse.legacyCode",
		SourceBranch:      "feat/drop-legacy-code",
		SubmitImmediately: true,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}

	// Default protection (requireCleanSunset=false) -> active_usage_sunset MUST WARN.
	detail, err := svc.GetProposalDetail(ctxAlpha, "gov_fleet", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail default: %v", err)
	}
	if len(detail.Checks) != 10 {
		t.Fatalf("expected 10 proposal checks, got %d", len(detail.Checks))
	}
	var sunsetCheck *ProposalCheck
	for i := range detail.Checks {
		if detail.Checks[i].Name == "active_usage_sunset" {
			sunsetCheck = &detail.Checks[i]
		}
	}
	if sunsetCheck == nil || sunsetCheck.Status != CheckWarn {
		t.Fatalf("expected active_usage_sunset WARN by default, got %+v", sunsetCheck)
	}

	// Enable requireCleanSunset=true & minApprovalsForBreaking=1 -> active_usage_sunset MUST FAIL.
	prot := DefaultBranchProtection("org-alpha", "gov_fleet")
	prot.Mode = ProtectionProtected
	prot.MinApprovals = 1
	prot.MinApprovalsForBreaking = 1
	prot.RequireBreakingAck = false
	prot.RequireSDKCompat = false
	prot.RequireCleanSunset = true
	prot.UsageLookbackDays = 14
	if _, err := svc.UpdateBranchProtection(ctxAlpha, "gov_fleet", prot, "alice"); err != nil {
		t.Fatalf("UpdateBranchProtection: %v", err)
	}

	detail2, err := svc.GetProposalDetail(ctxAlpha, "gov_fleet", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail strict sunset: %v", err)
	}
	sunsetCheck = nil
	for i := range detail2.Checks {
		if detail2.Checks[i].Name == "active_usage_sunset" {
			sunsetCheck = &detail2.Checks[i]
		}
	}
	if sunsetCheck == nil || sunsetCheck.Status != CheckFail {
		t.Fatalf("expected active_usage_sunset FAIL with requireCleanSunset=true, got %+v", sunsetCheck)
	}

	// Approve by independent reviewer.
	if _, err := svc.ReviewProposal(ctxAlpha, "gov_fleet", prop.ID, ReviewProposalInput{
		Decision: ReviewApprove,
		Body:     "Reviewed sunset risk",
	}, "reviewer_chen"); err != nil {
		t.Fatalf("ReviewProposal: %v", err)
	}

	// Merge without acknowledgeBreaking MUST fail with HTTP 428 BREAKING_CHANGE_ACK_REQUIRED + activeUsageSunsetViolations.
	resp = doReq(http.MethodPost, "/api/v1/ontologies/gov_fleet/proposals/"+prop.ID+"/merge", "org-alpha", "alice", "sys_admin", map[string]any{})
	var mergeErr map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&mergeErr)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("merge without ack = %d (%v), want 428", resp.StatusCode, mergeErr)
	}
	if mergeErr["errorCode"] != "BREAKING_CHANGE_ACK_REQUIRED" {
		t.Fatalf("unexpected errorCode: %v", mergeErr)
	}
	detailsMap, _ := mergeErr["details"].(map[string]any)
	violations, _ := detailsMap["activeUsageSunsetViolations"].([]any)
	if len(violations) < 2 {
		t.Fatalf("expected >= 2 violations (SUNSET_NOT_REACHED + ACTIVE_USAGE), got %v", violations)
	}

	// Merge WITH acknowledgeBreaking + justification succeeds cleanly.
	resp = doReq(http.MethodPost, "/api/v1/ontologies/gov_fleet/proposals/"+prop.ID+"/merge", "org-alpha", "alice", "sys_admin", map[string]any{
		"acknowledgeBreaking": true,
		"justification":       "Emergency retirement approved by architecture council after consumer migration",
	})
	var mergeOK map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&mergeOK)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("merge with ack = %d (%v), want 200", resp.StatusCode, mergeOK)
	}
}
