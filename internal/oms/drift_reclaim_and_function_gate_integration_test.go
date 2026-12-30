//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationDriftProposeStorageReclaimTriggerRLSAndFunctionGate(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	_, _ = pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment, pipeline.trigger_subscription, pipeline.definition CASCADE`)

	baseOnt := "ontology:\n  apiName: ops_reclaim\n  displayName: Ops\n  connectors:\n    erp:\n      kind: postgres\n"
	objV1 := `objectTypes:
  - apiName: Asset
    displayName: Asset
    primaryKey: assetId
    titleProperty: name
    datasource:
      connector: erp
      table: erp_assets
      columnMapping:
        assetId: asset_id
        name: asset_name
    properties:
      assetId: { type: string, required: true }
      name: { type: string, required: true }
      legacyNotes: { type: string }
      qty: { type: integer }
`
	fnYAML := `functionTypes:
  - apiName: doubleQty
    displayName: Double Qty
    parameters:
      qty: { type: integer, required: true }
    output: integer
    expression: "qty * 2"
`
	fnTestPass := `functionTests:
  - apiName: doubleQtyBasic
    functionType: doubleQty
    inputs: { qty: 5 }
    expect: { output: 10, maxDurationMs: 200 }
`
	fnTestFail := `functionTests:
  - apiName: doubleQtyBasic
    functionType: doubleQty
    inputs: { qty: 5 }
    expect: { output: 99, maxDurationMs: 200 }
`
	// Publish v1 with legacyNotes.
	if out, err := svc.Publish(ctx, PublishInput{
		Ontology: "ops_reclaim", GitCommit: "v1", Actor: "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: baseOnt},
			{Path: "objects.yaml", Content: objV1},
			{Path: "functions.yaml", Content: fnYAML},
			{Path: "fn_tests.yaml", Content: fnTestPass},
		},
	}); err != nil {
		t.Fatalf("publish v1: %v (diags=%+v)", err, out.Diagnostics)
	}

	// Publish v2 dropping legacyNotes via dropProperty migration (physical column stays soft-deleted).
	objV2 := strings.ReplaceAll(objV1, "      legacyNotes: { type: string }\n", "")
	migDrop := "migrations:\n  - { type: dropProperty, objectType: Asset, property: legacyNotes }\n"
	if _, err := svc.Publish(ctx, PublishInput{
		Ontology: "ops_reclaim", GitCommit: "v2", Actor: "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: baseOnt},
			{Path: "objects.yaml", Content: objV2},
			{Path: "migrations.yaml", Content: migDrop},
			{Path: "functions.yaml", Content: fnYAML},
			{Path: "fn_tests.yaml", Content: fnTestPass},
		},
	}); err != nil {
		t.Fatalf("publish v2: %v", err)
	}

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	pStore := pipeline.NewPGStore(pool)
	pExec := pipeline.NewExecutor(pool, pStore)
	h.SetPipelineExecutor(pExec)
	h.SetOrchestrator(pipeline.NewOrchestrator(pool, pExec, nil))
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path, orgID, actor, groups string, body any) (*http.Response, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if orgID != "" {
			req.Header.Set(tenant.OrgHeader, orgID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp, out.Bytes()
	}

	// 1. Storage reclaim default dryRun=true with retainVersions=5 blocks legacy_notes (within_retention_window).
	resp, raw := doReq(http.MethodPost, "/api/v1/ontologies/ops_reclaim/storage/reclaim-columns", "", "alice", "sys_admin", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reclaim dryRun status=%d body=%s", resp.StatusCode, string(raw))
	}
	var dryRes StorageReclaimResponse
	_ = json.Unmarshal(raw, &dryRes)
	if !dryRes.DryRun || dryRes.BlockedCount < 1 || len(dryRes.Candidates) == 0 || dryRes.Candidates[0].Reason != "within_retention_window" {
		t.Fatalf("expected legacy_notes blocked by retention window, got %+v", dryRes)
	}

	// 2. Storage reclaim dryRun=false without justification -> HTTP 428 JUSTIFICATION_REQUIRED.
	resp, raw = doReq(http.MethodPost, "/api/v1/ontologies/ops_reclaim/storage/reclaim-columns", "", "alice", "sys_admin", map[string]any{
		"dryRun":         false,
		"retainVersions": 0,
	})
	if resp.StatusCode != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 without justification, got %d: %s", resp.StatusCode, string(raw))
	}

	// 3. Storage reclaim dryRun=false with valid justification & retainVersions=0 drops physical column and logs checkpoint_event.
	resp, raw = doReq(http.MethodPost, "/api/v1/ontologies/ops_reclaim/storage/reclaim-columns", "", "alice", "sys_admin", map[string]any{
		"dryRun":         false,
		"retainVersions": 0,
		"justification":  "Approved quarterly storage space reclamation for dropped legacy column",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 reclaim drop, got %d: %s", resp.StatusCode, string(raw))
	}
	var execRes StorageReclaimResponse
	_ = json.Unmarshal(raw, &execRes)
	if execRes.ReclaimedCount != 1 || execRes.CheckpointID == "" {
		t.Fatalf("expected 1 reclaimed column & checkpointId, got %+v", execRes)
	}

	// 4. Drift One-Click Proposal creates isolated draft branch & proposal without touching main.
	resp, raw = doReq(http.MethodPost, "/api/v1/ontologies/ops_reclaim/drift/propose", "", "alice", "sys_admin", map[string]any{
		"objectType":        "Asset",
		"extraColumns":      []string{"serial_number"},
		"sourceColumnTypes": map[string]string{"serial_number": "text", "qty": "bigint"},
		"submitImmediately": true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("drift propose status=%d body=%s", resp.StatusCode, string(raw))
	}
	var driftRes DriftProposeResponse
	_ = json.Unmarshal(raw, &driftRes)
	if driftRes.Branch == nil || driftRes.Proposal == nil || len(driftRes.AddedProperties) != 1 || len(driftRes.WidenedProperties) != 1 {
		t.Fatalf("unexpected drift propose result: %+v", driftRes)
	}
	if mainActive, _ := store.GetActiveCompiled(ctx, "ops_reclaim"); mainActive.ObjectTypes["Asset"].Properties["serialNumber"] != nil {
		t.Fatalf("drift propose must never mutate main directly")
	}

	// 5. Proposal Gate #9 function_contract_tests in BLOCK mode blocks failing branch test and passes valid test.
	if _, err := svc.UpdateBranchProtection(ctx, "ops_reclaim", BranchProtection{
		Mode:                 ProtectionProtected,
		MinApprovals:         0,
		FunctionTestGateMode: FunctionTestGateBlock,
	}, "alice"); err != nil {
		t.Fatalf("UpdateBranchProtection: %v", err)
	}
	if _, err := svc.CreateBranch(ctx, "ops_reclaim", "feat/fn-gate", "alice"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}
	if _, err := svc.PublishBranch(ctx, "ops_reclaim", "feat/fn-gate", []SourceFile{
		{Path: "ontology.yaml", Content: baseOnt},
		{Path: "objects.yaml", Content: objV2},
		{Path: "functions.yaml", Content: fnYAML},
		{Path: "fn_tests.yaml", Content: fnTestFail},
	}, "alice"); err != nil {
		t.Fatalf("PublishBranch failing test: %v", err)
	}
	prop, err := svc.CreateProposal(ctx, "ops_reclaim", CreateProposalInput{
		Title: "Test Gate 9", SourceBranch: "feat/fn-gate", SubmitImmediately: true,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	det, err := svc.GetProposalDetail(ctx, "ops_reclaim", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail: %v", err)
	}
	foundFail := false
	for _, ck := range det.Checks {
		if ck.Name == "function_contract_tests" && ck.Status == CheckFail {
			foundFail = true
		}
	}
	if !foundFail || det.CanMerge {
		t.Fatalf("expected Gate #9 function_contract_tests FAIL & CanMerge=false, got checks=%+v reasons=%v", det.Checks, det.BlockingReasons)
	}

	// Fix test on branch -> Gate #9 turns PASS!
	if _, err := svc.PublishBranch(ctx, "ops_reclaim", "feat/fn-gate", []SourceFile{
		{Path: "ontology.yaml", Content: baseOnt},
		{Path: "objects.yaml", Content: objV2},
		{Path: "functions.yaml", Content: fnYAML},
		{Path: "fn_tests.yaml", Content: fnTestPass},
	}, "alice"); err != nil {
		t.Fatalf("PublishBranch passing test: %v", err)
	}
	det2, err := svc.GetProposalDetail(ctx, "ops_reclaim", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail after fix: %v", err)
	}
	foundPass := false
	for _, ck := range det2.Checks {
		if ck.Name == "function_contract_tests" && ck.Status == CheckPass {
			foundPass = true
		}
	}
	if !foundPass || !det2.CanMerge {
		t.Fatalf("expected Gate #9 PASS & CanMerge=true after fix, got checks=%+v reasons=%v", det2.Checks, det2.BlockingReasons)
	}

	// 6. pipeline.trigger_subscription strict RLS & 409 PIPELINE_TRIGGER_CYCLE.
	resp, raw = doReq(http.MethodPost, "/api/v1/ontologies/ops_reclaim/pipelines", "", "alice", "sys_admin", pipeline.PipelineDefinition{
		APIName: "p_first",
		Status:  "ACTIVE",
		Triggers: pipeline.PipelineTriggers{
			Upstreams: []pipeline.PipelineUpstreamTrigger{{Kind: pipeline.TriggerUpstreamObjectType, Name: "Asset"}},
		},
		Nodes: []pipeline.PipelineNode{
			{ID: "s1", Kind: pipeline.NodeSource, Config: pipeline.NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
			{ID: "o1", Kind: pipeline.NodeOutput, Config: pipeline.NodeConfig{TargetKind: pipeline.TargetIcebergDataset, DatasetName: "asset_stage"}},
		},
		Edges: []pipeline.PipelineEdge{{ID: "e1", Source: "s1", Target: "o1"}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("save p_first status=%d body=%s", resp.StatusCode, string(raw))
	}
	// Saving second pipeline triggered by asset_stage that writes Asset creates cycle -> 409 PIPELINE_TRIGGER_CYCLE!
	resp, raw = doReq(http.MethodPost, "/api/v1/ontologies/ops_reclaim/pipelines", "", "alice", "sys_admin", pipeline.PipelineDefinition{
		APIName: "p_cycle",
		Status:  "ACTIVE",
		Triggers: pipeline.PipelineTriggers{
			Upstreams: []pipeline.PipelineUpstreamTrigger{{Kind: pipeline.TriggerUpstreamIcebergDataset, Name: "asset_stage"}},
		},
		Nodes: []pipeline.PipelineNode{
			{ID: "s1", Kind: pipeline.NodeSource, Config: pipeline.NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"assetId": "A1", "name": "A"}}}},
			{ID: "o1", Kind: pipeline.NodeOutput, Config: pipeline.NodeConfig{TargetKind: pipeline.TargetObjectType, TargetObjectType: "Asset", PKField: "assetId"}},
		},
		Edges: []pipeline.PipelineEdge{{ID: "e1", Source: "s1", Target: "o1"}},
	})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), "PIPELINE_TRIGGER_CYCLE") {
		t.Fatalf("expected 409 PIPELINE_TRIGGER_CYCLE, got %d: %s", resp.StatusCode, string(raw))
	}
	// Strict RLS: other org cannot see default org's trigger_subscription.
	otherSubs, err := h.orchestrator.ListTriggerSubscriptions(tenant.WithOrg(ctx, "org_isolated_other"), "ops_reclaim")
	if err != nil || len(otherSubs) != 0 {
		t.Fatalf("strict RLS leak on pipeline.trigger_subscription: err=%v count=%d", err, len(otherSubs))
	}
}
