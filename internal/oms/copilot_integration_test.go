//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

type stubRepairingCopilotGen struct {
	calls          int
	seenDiagCounts []int
}

func (g *stubRepairingCopilotGen) Generate(_ context.Context, req CopilotGeneratorRequest) (*CopilotGeneratorResponse, error) {
	g.calls++
	g.seenDiagCounts = append(g.seenDiagCounts, len(req.Diagnostics))
	if req.ProviderMode == "live" {
		return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED", "no live LLM key configured")
	}
	if req.Attempt == 1 {
		// Attempt 1 intentionally emits an invalid property type to exercise the compiler self-repair loop.
		badWO := `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string }
    inspectionNote: { type: invalid_type_xyz }
  datasource: { connector: mro_db, table: public.copilot_wo }
`
		return &CopilotGeneratorResponse{
			ProviderMode: "replay",
			Provider:     "stub-repair",
			Model:        "stub-copilot-v1",
			Summary:      "Attempt 1 draft with type error",
			Files:        []CopilotFilePatch{{Path: "wo.yaml", Op: "upsert", Content: badWO}},
		}, nil
	}
	// Attempt 2 repairs the invalid type using the compiler diagnostics fed back by OMS.
	fixedWO := `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string }
    inspectionNote: { type: string }
  datasource: { connector: mro_db, table: public.copilot_wo }
`
	return &CopilotGeneratorResponse{
		ProviderMode: "replay",
		Provider:     "stub-repair",
		Model:        "stub-copilot-v1",
		Summary:      "Added inspectionNote string property after compiler self-repair",
		Files:        []CopilotFilePatch{{Path: "wo.yaml", Op: "upsert", Content: fixedWO}},
	}, nil
}

func TestBranchOnlyYAMLModelingCopilotGuardrailsSelfRepairAndZeroAutoSave(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("ONTO_DB_DSN")
	}
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN / ONTO_DB_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PG: %v", err)
	}
	t.Cleanup(pool.Close)

	const (
		orgID      = "org_copilot_test"
		ontName    = "copilot_demo"
		branchName = "feat/copilot-verify"
	)
	orgCtx := tenant.WithOrg(ctx, orgID)
	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM oms.branch WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_file WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.studio_audit WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.copilot_demo__work_order CASCADE`)
	}
	cleanup()
	t.Cleanup(cleanup)

	store := NewStore(pool)
	svc := NewService(store)
	stub := &stubRepairingCopilotGen{}
	svc.SetCopilotGenerator(stub)

	ontYAML := `ontology:
  apiName: copilot_demo
  displayName: Copilot Demo
  connectors: { mro_db: { kind: postgres, dsnRef: "vault://x" } }
`
	baseWO := `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string }
  datasource: { connector: mro_db, table: public.copilot_wo }
`
	baseFiles := []SourceFile{
		{Path: "ontology.yaml", Content: ontYAML},
		{Path: "wo.yaml", Content: baseWO},
	}
	if _, err := svc.Publish(orgCtx, PublishInput{
		Ontology:  ontName,
		GitCommit: "c1",
		Actor:     "alice",
		Files:     baseFiles,
	}); err != nil {
		t.Fatalf("publish main v1: %v", err)
	}
	b, err := svc.CreateBranch(orgCtx, ontName, branchName, "alice")
	if err != nil {
		t.Fatalf("create draft branch: %v", err)
	}
	initialHead := b.HeadVersion

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"}).Routes()
	call := func(branch string, body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/"+ontName+"/branches/"+branch+"/copilot/propose", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		req.Header.Set(tenant.OrgHeader, orgID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Main branch hard lock: MUST return 403 COPILOT_MAIN_BRANCH_FORBIDDEN without calling generator.
	rec := call("main", map[string]any{"prompt": "Add inspectionNote", "providerMode": "replay"})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "COPILOT_MAIN_BRANCH_FORBIDDEN") {
		t.Fatalf("expected 403 COPILOT_MAIN_BRANCH_FORBIDDEN on main, got %d: %s", rec.Code, rec.Body.String())
	}
	if stub.calls != 0 {
		t.Fatalf("generator must never be called for main branch; calls=%d", stub.calls)
	}

	// 2. Live mode without LLM key MUST return 503 LLM_PROVIDER_NOT_CONFIGURED.
	rec = call(branchName, map[string]any{"prompt": "Add inspectionNote", "providerMode": "live"})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "LLM_PROVIDER_NOT_CONFIGURED") {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED on live mode, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Draft slash-branch self-repair loop + zero auto-save.
	stub.calls = 0
	stub.seenDiagCounts = nil
	rec = call(branchName, map[string]any{"prompt": "Add inspectionNote string property", "providerMode": "replay"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on draft branch replay copilot, got %d: %s", rec.Code, rec.Body.String())
	}
	var out BranchCopilotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode copilot response: %v", err)
	}
	if !out.Valid || out.Attempts != 2 {
		t.Fatalf("expected valid=true after 2 attempts (1 repair round), got valid=%v attempts=%d diags=%+v", out.Valid, out.Attempts, out.Diagnostics)
	}
	if len(stub.seenDiagCounts) != 2 || stub.seenDiagCounts[0] != 0 || stub.seenDiagCounts[1] == 0 {
		t.Fatalf("expected diagnostics fed back on repair attempt 2, got seenDiagCounts=%v", stub.seenDiagCounts)
	}
	if !strings.Contains(out.UnifiedDiff, "+    inspectionNote: { type: string }") {
		t.Fatalf("expected unifiedDiff to include repaired property, got:\n%s", out.UnifiedDiff)
	}
	if out.BlastRadius == nil || len(out.ChangedFiles) != 1 || out.ChangedFiles[0] != "wo.yaml" {
		t.Fatalf("expected blastRadius and changedFiles=[wo.yaml], got changed=%v blast=%+v", out.ChangedFiles, out.BlastRadius)
	}

	// 4. Verify ZERO auto-save: branch HeadVersion and persisted files are untouched in PostgreSQL!
	afterBranch, err := store.GetBranch(orgCtx, ontName, branchName)
	if err != nil {
		t.Fatalf("get branch after copilot: %v", err)
	}
	if afterBranch.HeadVersion != initialHead {
		t.Fatalf("copilot must never auto-save: headVersion changed from %d to %d", initialHead, afterBranch.HeadVersion)
	}
	persistedFiles, err := store.LoadFiles(orgCtx, ontName, branchName, afterBranch.HeadVersion)
	if err != nil {
		t.Fatalf("load persisted files: %v", err)
	}
	for _, f := range persistedFiles {
		if strings.Contains(f.Content, "inspectionNote") {
			t.Fatalf("copilot must never persist candidate files automatically; found inspectionNote in %s", f.Path)
		}
	}
}
