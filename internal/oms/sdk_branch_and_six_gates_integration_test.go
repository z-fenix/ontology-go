//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

type stubEvalGateRunner struct {
	suites []EvalSuiteSummary
	runFn  func(ctx context.Context, ontology, branch string, suite EvalSuiteSummary, mode string) (*EvalSuiteGateRun, error)
}

func (s *stubEvalGateRunner) ListSuites(_ context.Context, _ string) ([]EvalSuiteSummary, error) {
	return s.suites, nil
}

func (s *stubEvalGateRunner) RunSuite(ctx context.Context, ontology, branch string, suite EvalSuiteSummary, mode string) (*EvalSuiteGateRun, error) {
	return s.runFn(ctx, ontology, branch, suite, mode)
}

func TestIntegrationBranchScopedOSDKAndSixGateProposals(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	ctx = tenant.WithStrictRLS(tenant.WithOrg(ctx, "default"), true)
	_, _ = pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment, oms.sdk_application, oms.sdk_application_release CASCADE`)

	ontMetaYAML := "ontology:\n  apiName: mro\n  displayName: MRO\n"
	baseObjectsYAML := `objectTypes:
  - apiName: WorkOrder
    displayName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      severity: { type: string }
      legacyCode: { type: string }
`
	baseFuncYAML := `functionTypes:
  - apiName: triageWorkOrder
    displayName: Triage WorkOrder
    kind: llm
    parameters:
      workOrderId: { type: string, required: true }
    output:
      type: struct
      fields:
        riskLevel: { type: string, required: true }
    llm:
      model: { name: gpt-4o-mini }
      prompt:
        system: "Classify work order risk."
        template: "Order {{workOrderId}}"
`

	if _, err := svc.Publish(ctx, PublishInput{
		Ontology:  "mro",
		GitCommit: "v1-main",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontMetaYAML},
			{Path: "objects/wo.yaml", Content: baseObjectsYAML},
			{Path: "functions/fn.yaml", Content: baseFuncYAML},
		},
	}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path, actor, groups, branchHdr string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if branchHdr != "" {
			req.Header.Set(tenant.BranchHeader, branchHdr)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// Register a least-privilege SDK application on main consuming WorkOrder.
	sdkApp, err := svc.CreateSDKApplication(ctx, "mro", SDKApplicationInput{
		APIName:          "dispatch-portal",
		DisplayName:      "Dispatch Portal",
		ObjectTypes:      []string{"WorkOrder"},
		LatestSDKVersion: "1.2.0",
	}, "alice")
	if err != nil {
		t.Fatalf("CreateSDKApplication: %v", err)
	}

	// --- Part 1: Draft-branch 5-language OSDK generation & 409 SDK_RELEASE_REQUIRES_MAIN lock ---
	resp := doReq(http.MethodPost, "/api/v1/ontologies/mro/branches", "alice", "sys_admin", "", map[string]string{"name": "feat/osdk-preview"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create branch feat/osdk-preview = %d, want 201", resp.StatusCode)
	}
	draftObjectsYAML := strings.Replace(baseObjectsYAML, "      legacyCode: { type: string }\n", "      legacyCode: { type: string }\n      fleetTag: { type: string }\n", 1)
	if _, err := svc.PublishBranch(ctx, "mro", "feat/osdk-preview", []SourceFile{
		{Path: "ontology.yaml", Content: ontMetaYAML},
		{Path: "objects/wo.yaml", Content: draftObjectsYAML},
		{Path: "functions/fn.yaml", Content: baseFuncYAML},
	}, "alice"); err != nil {
		t.Fatalf("PublishBranch feat/osdk-preview: %v", err)
	}

	// GET /sdkApps/{appId}?branch=feat/osdk-preview returns branch metadata + preReleaseVersion.
	resp = doReq(http.MethodGet, "/api/v1/ontologies/mro/sdkApps/"+sdkApp.ID+"?branch=feat/osdk-preview", "alice", "sys_admin", "", nil)
	var appDetail SDKApplicationDetail
	_ = json.NewDecoder(resp.Body).Decode(&appDetail)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || appDetail.Branch != "feat/osdk-preview" || !strings.HasPrefix(appDetail.PreReleaseVersion, "1.2.0-branch.feat-osdk-preview.v") {
		t.Fatalf("unexpected branch sdkApp detail: status=%d detail=%+v", resp.StatusCode, appDetail)
	}

	// POST /sdkApps/{appId}/generate across all 5 languages (+ react) on draft branch embeds pre-release SemVer & new field fleetTag.
	for _, lang := range []string{"ts", "react", "react-package", "python", "java", "go"} {
		resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/sdkApps/"+sdkApp.ID+"/generate?format=json", "alice", "sys_admin", "feat/osdk-preview", map[string]any{
			"lang": lang,
		})
		var gen struct {
			Lang         string `json:"lang"`
			Branch       string `json:"branch"`
			IsPreRelease bool   `json:"isPreRelease"`
			SDKVersion   string `json:"sdkVersion"`
			Code         string `json:"code"`
			IsBinary     bool   `json:"isBinary"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&gen)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("generate %s on branch: status=%d", lang, resp.StatusCode)
		}
		if gen.Branch != "feat/osdk-preview" || !gen.IsPreRelease || !strings.HasPrefix(gen.SDKVersion, "1.2.0-branch.feat-osdk-preview.v") {
			t.Fatalf("generate %s unexpected pre-release metadata: %+v", lang, gen)
		}
		if !gen.IsBinary && (!strings.Contains(gen.Code, gen.SDKVersion) || !strings.Contains(strings.ToLower(gen.Code), "fleettag") && !strings.Contains(strings.ToLower(gen.Code), "fleet_tag")) {
			t.Fatalf("generate %s missing pre-release SemVer or draft branch property fleetTag", lang)
		}
	}

	// Hard release lock: POST /sdkApps/{appId}/releases with non-main branch MUST fail with 409 SDK_RELEASE_REQUIRES_MAIN.
	for _, tc := range []struct {
		name string
		path string
		hdr  string
		body map[string]any
	}{
		{"bodyBranch", "/api/v1/ontologies/mro/sdkApps/" + sdkApp.ID + "/releases", "", map[string]any{"sdkVersion": "1.3.0", "branch": "feat/osdk-preview"}},
		{"headerBranch", "/api/v1/ontologies/mro/sdkApps/" + sdkApp.ID + "/releases", "feat/osdk-preview", map[string]any{"sdkVersion": "1.3.0"}},
		{"queryBranch", "/api/v1/ontologies/mro/sdkApps/" + sdkApp.ID + "/releases?branch=feat/osdk-preview", "", map[string]any{"sdkVersion": "1.3.0"}},
	} {
		resp = doReq(http.MethodPost, tc.path, "alice", "sys_admin", tc.hdr, tc.body)
		var errDoc map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&errDoc)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict || errDoc["errorCode"] != "SDK_RELEASE_REQUIRES_MAIN" {
			t.Fatalf("%s: expected 409 SDK_RELEASE_REQUIRES_MAIN, got %d %v", tc.name, resp.StatusCode, errDoc)
		}
	}

	// --- Part 2: 6-Gate Change Proposal (sdk_consumer_compatibility + aip_eval_regression) ---
	prot, err := svc.UpdateBranchProtection(ctx, "mro", BranchProtection{
		Mode:                    ProtectionProtected,
		MinApprovals:            1,
		MinApprovalsForBreaking: 2,
		RequireBreakingAck:      true,
		DisallowSelfApproval:    true,
		DismissStaleApprovals:   true,
		RequireSDKCompat:        true,
		EvalGateMode:            EvalGateModeReplay,
		ContributorGroups:       []string{"developers"},
		ReviewerGroups:          []string{"architects"},
		MergerGroups:            []string{"sys_admin"},
	}, "alice")
	if err != nil || !prot.RequireSDKCompat || prot.EvalGateMode != EvalGateModeReplay {
		t.Fatalf("UpdateBranchProtection: %+v, err=%v", prot, err)
	}

	// Create draft branch breaking WorkOrder.legacyCode AND modifying AIP Logic triageWorkOrder.
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/branches", "dev_bob", "developers", "", map[string]string{"name": "feat/breaking-triage"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create branch feat/breaking-triage = %d, want 201", resp.StatusCode)
	}
	breakingObjectsYAML := strings.Replace(baseObjectsYAML, "      legacyCode: { type: string }\n", "", 1)
	breakingFuncYAML := strings.Replace(baseFuncYAML, "Classify work order risk.", "Classify work order risk with strict SLA.", 1)
	if _, err := svc.PublishBranch(ctx, "mro", "feat/breaking-triage", []SourceFile{
		{Path: "ontology.yaml", Content: ontMetaYAML},
		{Path: "objects/wo.yaml", Content: breakingObjectsYAML},
		{Path: "functions/fn.yaml", Content: breakingFuncYAML},
		{Path: "migrations/drop_legacy.yaml", Content: "migrations:\n  - { type: dropProperty, objectType: WorkOrder, property: legacyCode }\n"},
	}, "dev_bob"); err != nil {
		t.Fatalf("PublishBranch feat/breaking-triage: %v", err)
	}

	evalShouldPass := false
	evalLiveNotConfigured := false
	svc.SetEvalGateRunner(&stubEvalGateRunner{
		suites: []EvalSuiteSummary{{
			ID:         "suite_triage_1",
			Ontology:   "mro",
			Name:       "mro-triage-regression",
			TargetKind: "AIP_LOGIC",
			TargetName: "triageWorkOrder",
		}},
		runFn: func(_ context.Context, _, branch string, suite EvalSuiteSummary, mode string) (*EvalSuiteGateRun, error) {
			if branch != "feat/breaking-triage" {
				t.Errorf("expected eval runner to receive branch feat/breaking-triage, got %q", branch)
			}
			if evalLiveNotConfigured && mode == EvalGateModeLive {
				return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED", "no live LLM key configured")
			}
			if !evalShouldPass {
				return &EvalSuiteGateRun{
					SuiteID:      suite.ID,
					SuiteName:    suite.Name,
					TargetKind:   suite.TargetKind,
					TargetName:   suite.TargetName,
					ProviderMode: mode,
					Status:       "FAILED",
					TotalCases:   2,
					PassedCases:  1,
					PassRate:     0.5,
					AvgScore:     0.5,
				}, nil
			}
			return &EvalSuiteGateRun{
				SuiteID:      suite.ID,
				SuiteName:    suite.Name,
				TargetKind:   suite.TargetKind,
				TargetName:   suite.TargetName,
				ProviderMode: mode,
				Status:       "PASSED",
				TotalCases:   2,
				PassedCases:  2,
				PassRate:     1.0,
				AvgScore:     0.98,
			}, nil
		},
	})

	prop, err := svc.CreateProposal(ctx, "mro", CreateProposalInput{
		Title:             "Drop legacyCode and tune triageWorkOrder",
		SourceBranch:      "feat/breaking-triage",
		SubmitImmediately: true,
	}, "dev_bob")
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}

	// Inspect 6 gates: sdk_consumer_compatibility MUST FAIL (impacting dispatch-portal), aip_eval_regression MUST FAIL, requiredApprovals = 2.
	detail, err := svc.GetProposalDetail(ctx, "mro", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail: %v", err)
	}
	if len(detail.Checks) != 10 {
		t.Fatalf("expected 10 pre-merge checks, got %d: %+v", len(detail.Checks), detail.Checks)
	}
	checkByName := map[string]ProposalCheck{}
	for _, ck := range detail.Checks {
		checkByName[ck.Name] = ck
	}
	if checkByName["sdk_consumer_compatibility"].Status != CheckFail {
		t.Fatalf("expected sdk_consumer_compatibility FAIL, got %+v", checkByName["sdk_consumer_compatibility"])
	}
	if checkByName["aip_eval_regression"].Status != CheckFail {
		t.Fatalf("expected aip_eval_regression FAIL, got %+v", checkByName["aip_eval_regression"])
	}
	if detail.RequiredApprovals != 2 || !detail.HasBreakingChanges {
		t.Fatalf("expected requiredApprovals=2 & hasBreakingChanges=true, got %d / %v", detail.RequiredApprovals, detail.HasBreakingChanges)
	}

	// Collect 2 approvals.
	if _, err := svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{Decision: ReviewApprove, Body: "r1 ok"}, "arch_1"); err != nil {
		t.Fatalf("review 1: %v", err)
	}
	if _, err := svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{Decision: ReviewApprove, Body: "r2 ok"}, "arch_2"); err != nil {
		t.Fatalf("review 2: %v", err)
	}

	// Merge MUST fail with 409 AIP_EVAL_REGRESSION_FAILED while replay eval suite is failing.
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/merge", "alice", "sys_admin", "", map[string]any{
		"acknowledgeBreaking": true,
		"justification":       "Approved breaking removal for dispatch portal v2",
	})
	var mergeErr map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&mergeErr)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || mergeErr["errorCode"] != "AIP_EVAL_REGRESSION_FAILED" {
		t.Fatalf("expected 409 AIP_EVAL_REGRESSION_FAILED, got %d %v", resp.StatusCode, mergeErr)
	}

	// Switch branch protection to eval_gate_mode=live without live key -> Merge MUST fail closed with 503 LLM_PROVIDER_NOT_CONFIGURED!
	evalLiveNotConfigured = true
	prot.EvalGateMode = EvalGateModeLive
	if _, err := svc.UpdateBranchProtection(ctx, "mro", *prot, "alice"); err != nil {
		t.Fatalf("UpdateBranchProtection live: %v", err)
	}
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/merge", "alice", "sys_admin", "", map[string]any{
		"acknowledgeBreaking": true,
		"justification":       "Approved breaking removal for dispatch portal v2",
	})
	mergeErr = map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&mergeErr)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || mergeErr["errorCode"] != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED in live mode without key, got %d %v", resp.StatusCode, mergeErr)
	}

	// Switch back to replay mode with passing eval suite -> Merge without ack MUST return 428 BREAKING_CHANGE_ACK_REQUIRED!
	evalShouldPass = true
	evalLiveNotConfigured = false
	prot.EvalGateMode = EvalGateModeReplay
	if _, err := svc.UpdateBranchProtection(ctx, "mro", *prot, "alice"); err != nil {
		t.Fatalf("UpdateBranchProtection replay: %v", err)
	}
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/merge", "alice", "sys_admin", "", map[string]any{})
	mergeErr = map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&mergeErr)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPreconditionRequired || mergeErr["errorCode"] != "BREAKING_CHANGE_ACK_REQUIRED" {
		t.Fatalf("expected 428 BREAKING_CHANGE_ACK_REQUIRED, got %d %v", resp.StatusCode, mergeErr)
	}

	// Merge WITH acknowledgeBreaking=true and justification succeeds and writes tamper-evident checkpoint!
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/merge", "alice", "sys_admin", "", map[string]any{
		"acknowledgeBreaking": true,
		"justification":       "Dispatch portal migrated off legacyCode; verified by 2 architects",
	})
	var outcome ProposalMergeOutcome
	_ = json.NewDecoder(resp.Body).Decode(&outcome)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || outcome.Proposal.Status != ProposalMerged || outcome.CheckpointID == "" {
		t.Fatalf("expected 200 MERGED with checkpointId, got status=%d outcome=%+v", resp.StatusCode, outcome)
	}
}
