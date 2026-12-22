//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/tenant"
)

const safetyChecklistYAML = `
objectType:
  apiName: SafetyChecklist
  primaryKey: id
  titleProperty: title
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
    passed: { type: boolean }
`

// TestGlobalBranchCrossAssetOverlayZeroDDLPreviewAndAtomicMerge exercises:
// 1. Cross-asset CoW overlays on a non-main branch (YAML schema + pipeline.definition + oms.function_runtime + oms.code_rule)
// 2. Main-only isolation (main queries never see branch overlays; branch code-rule allocation returns 409)
// 3. Zero-DDL branch preview on PostgreSQL (virtual column projection + unmaterialized ObjectType + Scenario overlay)
// 4. Unified global-diff + single-transaction atomic MergeProposal + BRANCH_MERGED scenario transition
func TestGlobalBranchCrossAssetOverlayZeroDDLPreviewAndAtomicMerge(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	_, _ = pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment, oms.function_runtime, oms.code_rule, pipeline.definition, edits.scenario CASCADE`)

	pipeStore := pipeline.NewPGStore(pool)
	pipeExec := pipeline.NewExecutor(pool, pipeStore)
	codeStore := idgen.NewPGStore(pool)
	codeEngine := idgen.NewEngine(codeStore)
	svc.SetCodeEngine(codeEngine)

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	h.SetPipelineExecutor(pipeExec)
	h.SetCodeEngine(codeEngine)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path, actor, groups, branch string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if branch != "" {
			req.Header.Set(tenant.BranchHeader, branch)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// 1. Publish baseline v1 on main and seed baseline pipeline, runtime, code rule, and one live WorkOrder object.
	if _, err := svc.Publish(ctx, PublishInput{
		Ontology: "mro", GitCommit: "v1", Actor: "alice",
		Files: files(woYAML("")),
	}); err != nil {
		t.Fatalf("publish main v1: %v", err)
	}
	mainOnt, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatalf("GetActiveCompiled main: %v", err)
	}

	objStore := objstore.New(pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	if _, err := objStore.ApplyEdits(ctx, tx, mainOnt, []objstore.Edit{{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-100"},
		Changes: map[string]any{"status": "OPEN"},
	}}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("seed WorkOrder: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed WorkOrder: %v", err)
	}

	if _, err := pipeStore.UpsertDefinition(ctx, pipeline.PipelineDefinition{
		Ontology:         "mro",
		APIName:          "ingest_wo",
		DisplayName:      "Ingest WO v1",
		TargetObjectType: "WorkOrder",
		Status:           "ACTIVE",
		CreatedBy:        "alice",
	}); err != nil {
		t.Fatalf("seed main pipeline: %v", err)
	}
	if _, err := store.UpsertRuntime(ctx, FunctionRuntimeRecord{
		Ontology:    "mro",
		RuntimeName: "ts",
		BaseURL:     "http://ts-v1:8090",
		TimeoutMs:   5000,
		Status:      "ACTIVE",
		UpdatedBy:   "alice",
	}); err != nil {
		t.Fatalf("seed main runtime: %v", err)
	}
	if err := codeStore.UpsertRule(ctx, idgen.Rule{
		Ontology:    "mro",
		APIName:     "wo_code",
		DisplayName: "WO Code v1",
		ResetPolicy: idgen.ResetDaily,
		Timezone:    "UTC",
		Segments: []idgen.Segment{
			{Kind: idgen.SegConst, Value: "WO-"},
			{Kind: idgen.SegSeq, Width: 4},
		},
		Enabled:   true,
		UpdatedBy: "alice",
	}); err != nil {
		t.Fatalf("seed main code rule: %v", err)
	}

	// 2. Fork branch feat/global-ops and commit schema additions (riskTier + brand-new SafetyChecklist) WITHOUT DDL.
	if _, err := svc.CreateBranch(ctx, "mro", "feat/global-ops", "alice"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}
	branchFiles := append(files(woYAML("    riskTier: { type: string }\n")), SourceFile{
		Path:    "safety_checklist.yaml",
		Content: safetyChecklistYAML,
	})
	if _, err := svc.PublishBranch(ctx, "mro", "feat/global-ops", branchFiles, "alice"); err != nil {
		t.Fatalf("PublishBranch: %v", err)
	}

	// 3. Apply CoW overlays on feat/global-ops for pipeline, runtime, and code rule.
	branchCtx := tenant.WithBranch(ctx, "feat/global-ops")
	if _, err := pipeStore.UpsertDefinition(branchCtx, pipeline.PipelineDefinition{
		Ontology:         "mro",
		APIName:          "ingest_wo",
		DisplayName:      "Ingest WO v2 (branch)",
		TargetObjectType: "WorkOrder",
		Status:           "ACTIVE",
		CreatedBy:        "alice",
	}); err != nil {
		t.Fatalf("upsert branch pipeline ingest_wo: %v", err)
	}
	if _, err := pipeStore.UpsertDefinition(branchCtx, pipeline.PipelineDefinition{
		Ontology:         "mro",
		APIName:          "audit_feed",
		DisplayName:      "Audit Feed (branch only)",
		TargetObjectType: "SafetyChecklist",
		Status:           "ACTIVE",
		CreatedBy:        "alice",
	}); err != nil {
		t.Fatalf("upsert branch pipeline audit_feed: %v", err)
	}
	if _, err := store.UpsertRuntime(branchCtx, FunctionRuntimeRecord{
		Ontology:    "mro",
		RuntimeName: "ts",
		BaseURL:     "http://ts-v2-branch:8090",
		TimeoutMs:   8000,
		Status:      "ACTIVE",
		UpdatedBy:   "alice",
	}); err != nil {
		t.Fatalf("upsert branch runtime: %v", err)
	}
	if err := codeStore.UpsertRule(branchCtx, idgen.Rule{
		Ontology:    "mro",
		APIName:     "wo_code",
		DisplayName: "WO Code v2 (branch)",
		ResetPolicy: idgen.ResetDaily,
		Timezone:    "UTC",
		Segments: []idgen.Segment{
			{Kind: idgen.SegConst, Value: "WO2-"},
			{Kind: idgen.SegSeq, Width: 5},
		},
		Enabled:   true,
		UpdatedBy: "alice",
	}); err != nil {
		t.Fatalf("upsert branch code rule: %v", err)
	}

	// Verify main-only isolation: main listings must NOT see branch overlays.
	mainPipes, err := pipeStore.ListDefinitions(ctx, "mro")
	if err != nil || len(mainPipes) != 1 || mainPipes[0].DisplayName != "Ingest WO v1" {
		t.Fatalf("main pipelines leaked branch state: %+v, err=%v", mainPipes, err)
	}
	mainRts, err := store.ListRuntimes(ctx, "mro")
	if err != nil || len(mainRts) != 1 || mainRts[0].BaseURL != "http://ts-v1:8090" {
		t.Fatalf("main runtimes leaked branch state: %+v, err=%v", mainRts, err)
	}
	mainRule, err := codeStore.GetRule(ctx, "mro", "wo_code")
	if err != nil || mainRule == nil || mainRule.DisplayName != "WO Code v1" {
		t.Fatalf("main code rule leaked branch state: %+v, err=%v", mainRule, err)
	}
	// Branch code rule allocation must be blocked with 409 BRANCH_ALLOCATE_FORBIDDEN.
	resp := doReq(http.MethodPost, "/api/v1/ontologies/mro/code-rules/wo_code/allocate", "alice", "sys_admin", "feat/global-ops", map[string]any{})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("branch code rule allocate = %d, want 409", resp.StatusCode)
	}

	// 4. Verify GET /compiled?branch=feat/global-ops AND live PostgreSQL zero-DDL branch preview!
	resp = doReq(http.MethodGet, "/api/v1/ontologies/mro/compiled", "alice", "sys_admin", "feat/global-ops", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /compiled on branch = %d, want 200", resp.StatusCode)
	}
	var branchOnt *struct {
		Version int64 `json:"version"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&branchOnt)
	resp.Body.Close()

	branchCompiled, err := svc.GetBranchCompiled(ctx, "mro", "feat/global-ops")
	if err != nil {
		t.Fatalf("GetBranchCompiled: %v", err)
	}
	previewCtx := objstore.WithMainCompiled(ctx, mainOnt)

	// Zero-DDL read on existing WorkOrder (obj.work_order has NO risk_tier column yet!).
	woRows, _, err := objStore.Search(previewCtx, branchCompiled, "WorkOrder", objstore.SearchQuery{Limit: 10})
	if err != nil || len(woRows) != 1 || woRows[0].Ref.PK != "WO-100" || woRows[0].Props["riskTier"] != nil {
		t.Fatalf("zero-DDL WorkOrder search failed: rows=%+v err=%v", woRows, err)
	}
	// Zero-DDL read on brand-new unmaterialized SafetyChecklist (table obj.safety_checklist does NOT exist!).
	scRows, _, err := objStore.Search(previewCtx, branchCompiled, "SafetyChecklist", objstore.SearchQuery{Limit: 10})
	if err != nil || len(scRows) != 0 {
		t.Fatalf("zero-DDL SafetyChecklist search failed: rows=%+v err=%v", scRows, err)
	}

	// Create a branch-bound Scenario in PostgreSQL edits.scenario and verify SQL overlay reads BOTH virtual column & new ObjectType!
	pgScen := &objstore.PGScenarioStore{DB: pool}
	scMeta, err := pgScen.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "mro",
		BranchName:      "feat/global-ops",
		BaseOntologyVer: branchCompiled.Version,
		Name:            "Branch E2E Preview",
		Status:          objstore.ScenarioOpen,
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatalf("CreateScenario in PG: %v", err)
	}
	if _, err := pgScen.AppendScenarioAction(ctx, "mro", scMeta.ScenarioID, objstore.ScenarioActionEntry{
		ActionRID:  "ri.action-run.branch-preview-1",
		ActionType: "stagePreview",
		ActorID:    "alice",
	}, []objstore.ScenarioObjectOverlay{
		{
			ObjectType:  "WorkOrder",
			ObjectPK:    "WO-100",
			BaseVersion: 1,
			SimVersion:  2,
			Op:          objstore.OpModify,
			PropsDelta:  map[string]any{"riskTier": "HIGH"},
			FullProps:   map[string]any{"id": "WO-100", "status": "OPEN", "riskTier": "HIGH"},
		},
		{
			ObjectType:  "SafetyChecklist",
			ObjectPK:    "SC-1",
			BaseVersion: 0,
			SimVersion:  1,
			Op:          objstore.OpCreate,
			PropsDelta:  map[string]any{"id": "SC-1", "title": "Engine Inspection", "passed": true},
			FullProps:   map[string]any{"id": "SC-1", "title": "Engine Inspection", "passed": true},
		},
	}, nil); err != nil {
		t.Fatalf("AppendScenarioAction: %v", err)
	}
	scRec, err := pgScen.GetScenario(ctx, "mro", scMeta.ScenarioID)
	if err != nil {
		t.Fatalf("GetScenario: %v", err)
	}
	ovPreviewCtx := objstore.WithScenarioOverlay(previewCtx, scRec.Overlay)
	woOvRows, _, err := objStore.Search(ovPreviewCtx, branchCompiled, "WorkOrder", objstore.SearchQuery{
		Where: &objstore.Where{Eq: &objstore.Cmp{Field: "riskTier", Value: "HIGH"}},
		Limit: 10,
	})
	if err != nil || len(woOvRows) != 1 || woOvRows[0].Props["riskTier"] != "HIGH" {
		t.Fatalf("zero-DDL Scenario WorkOrder filter on virtual column failed: rows=%+v err=%v", woOvRows, err)
	}
	scOvRows, _, err := objStore.Search(ovPreviewCtx, branchCompiled, "SafetyChecklist", objstore.SearchQuery{Limit: 10})
	if err != nil || len(scOvRows) != 1 || scOvRows[0].Ref.PK != "SC-1" || scOvRows[0].Props["title"] != "Engine Inspection" {
		t.Fatalf("zero-DDL Scenario SafetyChecklist search failed: rows=%+v err=%v", scOvRows, err)
	}

	// 5. Verify unified global-diff endpoint.
	resp = doReq(http.MethodGet, "/api/v1/ontologies/mro/branches/feat/global-ops/global-diff", "alice", "sys_admin", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET global-diff = %d, want 200", resp.StatusCode)
	}
	var gdiff GlobalBranchDiff
	if err := json.NewDecoder(resp.Body).Decode(&gdiff); err != nil {
		t.Fatalf("decode global-diff: %v", err)
	}
	resp.Body.Close()
	if len(gdiff.Pipelines) != 2 || len(gdiff.Runtimes) != 1 || len(gdiff.CodeRules) != 1 || len(gdiff.Conflicts) != 0 {
		t.Fatalf("unexpected global-diff: pipes=%d rts=%d rules=%d conflicts=%d",
			len(gdiff.Pipelines), len(gdiff.Runtimes), len(gdiff.CodeRules), len(gdiff.Conflicts))
	}

	// 6. Open proposal, approve by independent reviewer, and merge atomically!
	prop, err := svc.CreateProposal(ctx, "mro", CreateProposalInput{
		Title:             "Global branch release",
		SourceBranch:      "feat/global-ops",
		SubmitImmediately: true,
	}, "alice")
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	if _, err := svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{Decision: ReviewApprove, Body: "LGTM"}, "bob"); err != nil {
		t.Fatalf("ReviewProposal: %v", err)
	}
	outcome, err := svc.MergeProposal(ctx, "mro", prop.ID, MergeProposalInput{}, auth.Principal{ID: "carol", Groups: []string{"sys_admin"}})
	if err != nil {
		t.Fatalf("MergeProposal: %v", err)
	}
	if outcome.Proposal.Status != ProposalMerged || outcome.Publish == nil || outcome.Publish.Version != 2 {
		t.Fatalf("unexpected merge outcome: %+v", outcome)
	}

	// 7. Verify ALL assets + DDL + Scenario BRANCH_MERGED landed atomically on main!
	mainPipes, err = pipeStore.ListDefinitions(ctx, "mro")
	if err != nil || len(mainPipes) != 2 {
		t.Fatalf("expected 2 merged main pipelines, got %+v, err=%v", mainPipes, err)
	}
	mainRts, err = store.ListRuntimes(ctx, "mro")
	if err != nil || len(mainRts) != 1 || mainRts[0].BaseURL != "http://ts-v2-branch:8090" {
		t.Fatalf("expected merged main runtime, got %+v, err=%v", mainRts, err)
	}
	mainRule, err = codeStore.GetRule(ctx, "mro", "wo_code")
	if err != nil || mainRule == nil || mainRule.DisplayName != "WO Code v2 (branch)" {
		t.Fatalf("expected merged main code rule, got %+v, err=%v", mainRule, err)
	}
	afterScen, err := pgScen.GetScenario(ctx, "mro", scMeta.ScenarioID)
	if err != nil || afterScen.Meta.Status != objstore.ScenarioBranchMerged {
		t.Fatalf("expected branch scenario transitioned to BRANCH_MERGED, got %+v, err=%v", afterScen, err)
	}
}

func TestGlobalBranchCrossAssetConflictDetection(t *testing.T) {
	ctx, pool, svc, _ := setup(t)
	_, _ = pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment, pipeline.definition CASCADE`)

	pipeStore := pipeline.NewPGStore(pool)
	svc.SetPipelineExecutor(pipeline.NewExecutor(pool, pipeStore))

	if _, err := svc.Publish(ctx, PublishInput{
		Ontology: "mro", GitCommit: "v1", Actor: "alice",
		Files: files(woYAML("")),
	}); err != nil {
		t.Fatalf("publish main v1: %v", err)
	}
	if _, err := pipeStore.UpsertDefinition(ctx, pipeline.PipelineDefinition{
		Ontology: "mro", APIName: "ingest_wo", DisplayName: "Main v1", TargetObjectType: "WorkOrder", Status: "ACTIVE", CreatedBy: "alice",
	}); err != nil {
		t.Fatalf("seed main pipeline: %v", err)
	}
	if _, err := svc.CreateBranch(ctx, "mro", "feat/pipe-conflict", "alice"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}

	// Modify ingest_wo on branch (captures base_hash of Main v1).
	branchCtx := tenant.WithBranch(ctx, "feat/pipe-conflict")
	if _, err := pipeStore.UpsertDefinition(branchCtx, pipeline.PipelineDefinition{
		Ontology: "mro", APIName: "ingest_wo", DisplayName: "Branch Edit", TargetObjectType: "WorkOrder", Status: "ACTIVE", CreatedBy: "alice",
	}); err != nil {
		t.Fatalf("branch pipeline edit: %v", err)
	}
	// Concurrently modify ingest_wo on main -> main hash drifts from branch's base_hash!
	if _, err := pipeStore.UpsertDefinition(ctx, pipeline.PipelineDefinition{
		Ontology: "mro", APIName: "ingest_wo", DisplayName: "Concurrent Main Edit", TargetObjectType: "WorkOrder", Status: "ACTIVE", CreatedBy: "bob",
	}); err != nil {
		t.Fatalf("concurrent main pipeline edit: %v", err)
	}

	diff, err := svc.ComputeGlobalBranchDiff(ctx, "mro", "feat/pipe-conflict")
	if err != nil {
		t.Fatalf("ComputeGlobalBranchDiff: %v", err)
	}
	if len(diff.Conflicts) != 1 || diff.Conflicts[0].AssetKind != "PIPELINE" || diff.Conflicts[0].Name != "ingest_wo" {
		t.Fatalf("expected 1 PIPELINE/ingest_wo conflict, got %+v", diff.Conflicts)
	}
}
