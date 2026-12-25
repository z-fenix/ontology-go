//go:build integration

package oms_test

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

	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s staticOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestCompassEnforcementTrashAndRoleInheritanceStrictRLS(t *testing.T) {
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

	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS unavailable: %v", err)
	}

	const (
		orgA = "org_compass_enforce_a"
		orgB = "org_compass_enforce_b"
		ont  = "compass_enforce_demo"
	)

	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			for i := 0; i < 10; i++ {
				_, _ = pool.Exec(ctx, `DELETE FROM oms.project WHERE org_id = $1 AND id NOT IN (SELECT parent_id FROM oms.project WHERE org_id = $1 AND parent_id IS NOT NULL)`, org)
			}
			_, _ = pool.Exec(ctx, `DELETE FROM oms.pipeline_def WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.branch WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.type_registry WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.applied_migration WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM query.quiver_board WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM query.live_report WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM agent.workflow_def WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.checkpoint_event WHERE org_id = $1`, org)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	ctxA := tenant.WithOrg(ctx, orgA)

	// 1. Setup OMS handler with Compass + Pipeline store and publish demo ontology with WorkshopApp.
	omsStore := oms.NewStore(pool)
	omsSvc := oms.NewService(omsStore)
	omsHandler := oms.NewHandler(omsSvc, omsStore, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	omsHandler.SetCompassStore(oms.NewCompassStore(pool))
	pipeStore := pipeline.NewPGStore(pool)
	omsHandler.SetPipelineExecutor(pipeline.NewExecutor(pool, pipeStore))
	omsRouter := omsHandler.Routes()

	files := []oms.SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: " + ont + "\n  displayName: Compass Demo\n"},
		{Path: "objects.yaml", Content: `objectTypes:
  - apiName: Asset
    displayName: Asset
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
`},
		{Path: "views/ops_board.yaml", Content: `workshopApps:
  - apiName: opsBoard
    displayName: Ops Board
    pages:
      - id: home
        title: Home
        widgets:
          - id: w1
            kind: scenario_bar
            title: Sandbox Bar
            colSpan: 12
`},
	}
	if _, err := omsSvc.Publish(ctxA, oms.PublishInput{Ontology: ont, Files: files, Actor: "alice"}); err != nil {
		t.Fatalf("publish ontology: %v", err)
	}
	compiled, err := omsStore.GetActiveCompiled(ctxA, ont)
	if err != nil {
		t.Fatalf("get active compiled: %v", err)
	}

	// Create a pipeline definition in OMS.
	pipeDef, err := pipeStore.UpsertDefinition(ctxA, pipeline.PipelineDefinition{
		Ontology:    ont,
		APIName:     "assetSyncPipe",
		DisplayName: "Asset Sync",
		Nodes: []pipeline.PipelineNode{
			{ID: "n1", Kind: pipeline.NodeSource, Label: "Source"},
		},
		CreatedBy: "alice",
	})
	if err != nil {
		t.Fatalf("create pipeline def: %v", err)
	}

	// Setup Query Service with CompassGuard and create QuiverBoard + LiveReport owned by alice.
	qSvc := &query.Service{
		Ontologies: staticOntSource{ont: compiled},
		Authz:      authz.AllowAll{},
		ObjectSets: &query.PGObjectSetStore{DB: pool},
		Compass:    compassguard.New(pool),
	}
	aliceCaller := query.Caller{ID: "alice", OrgID: orgA, Groups: []string{"sys_admin"}, Markings: []string{"FIN_CONFIDENTIAL", "PII_RESTRICTED"}}
	board, err := qSvc.CreateQuiverBoard(ctxA, aliceCaller, query.CreateQuiverBoardRequest{
		Name:       "Ops Telemetry Board",
		Visibility: query.SavedVisibilityPrivate,
		Cards:      []map[string]any{},
	})
	if err != nil {
		t.Fatalf("CreateQuiverBoard: %v", err)
	}
	report, err := qSvc.CreateLiveReport(ctxA, aliceCaller, query.CreateLiveReportRequest{
		Title:      "Executive Ops Briefing",
		Visibility: query.SavedVisibilityPrivate,
		Sections:   []query.LiveReportSection{{ID: "s1", Kind: "markdown", Title: "Summary", Markdown: "Hello"}},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}

	// Setup Agent Handler (NewRuntime auto-wires CompassGuard on PGStore) and create WorkflowDef owned by alice.
	agentRT := agent.NewRuntime(agent.NewPGStore(pool), staticOntSource{ont: compiled}, &agent.ProviderRouter{}, agent.RuntimeConfig{})
	agentHandler := &agent.Handler{Runtime: agentRT}
	agentRouter := agentHandler.Routes()

	wfDef, err := agentRT.Workflows.UpsertWorkflowDef(ctxA, agent.WorkflowDef{
		Ontology:    ont,
		APIName:     "triageWorkflow",
		DisplayName: "Triage Workflow",
		Nodes:       []agent.WorkflowNode{{ID: "start", Kind: agent.WFNodeStart, Label: "Start"}},
		CreatedBy:   "alice",
	})
	if err != nil {
		t.Fatalf("UpsertWorkflowDef: %v", err)
	}

	doHTTP := func(router http.Handler, method, path, org, actor, groups, markings, justification string, body any) *httptest.ResponseRecorder {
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
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		if justification != "" {
			req.Header.Set("X-Justification", justification)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 2. Create two Compass folders with disjoint CBAC markings and different roles for bob (VIEWER vs EDITOR).
	recA := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", map[string]any{
		"slug":           "fin-ops",
		"displayName":    "Finance Ops",
		"classification": "CONFIDENTIAL",
		"markings":       []string{"FIN_CONFIDENTIAL"},
		"members":        []map[string]string{{"principal": "bob", "role": "VIEWER"}},
	})
	if recA.Code != http.StatusOK {
		t.Fatalf("create folderA: %d %s", recA.Code, recA.Body.String())
	}
	var folderA oms.CompassProject
	_ = json.Unmarshal(recA.Body.Bytes(), &folderA)

	recB := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", map[string]any{
		"slug":           "pii-ops",
		"displayName":    "PII Ops",
		"classification": "CONFIDENTIAL",
		"markings":       []string{"PII_RESTRICTED"},
		"members":        []map[string]string{{"principal": "bob", "role": "EDITOR"}},
	})
	if recB.Code != http.StatusOK {
		t.Fatalf("create folderB: %d %s", recB.Code, recB.Body.String())
	}
	var folderB oms.CompassProject
	_ = json.Unmarshal(recB.Body.Bytes(), &folderB)

	// Mount all 6 resources in BOTH folderA and folderB.
	mounts := []map[string]any{
		{"resourceKind": compassguard.KindOntology, "ontology": ont, "resourceId": ont, "displayName": "Demo Ont"},
		{"resourceKind": compassguard.KindPipeline, "ontology": ont, "resourceId": pipeDef.ID, "displayName": pipeDef.DisplayName},
		{"resourceKind": compassguard.KindWorkshopApp, "ontology": ont, "resourceId": "opsBoard", "displayName": "Ops Board"},
		{"resourceKind": compassguard.KindQuiverAnalysis, "ontology": ont, "resourceId": board.ID, "displayName": board.Name},
		{"resourceKind": compassguard.KindLiveReport, "ontology": ont, "resourceId": report.ID, "displayName": report.Title},
		{"resourceKind": compassguard.KindAgentWorkflow, "ontology": ont, "resourceId": wfDef.ID, "displayName": wfDef.DisplayName},
	}
	for _, folderID := range []string{folderA.ID, folderB.ID} {
		for _, m := range mounts {
			mr := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects/"+folderID+"/resources", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", m)
			if mr.Code != http.StatusCreated {
				t.Fatalf("mount %v into %s failed: %d %s", m["resourceKind"], folderID, mr.Code, mr.Body.String())
			}
		}
	}

	// 3. Multi-folder marking UNION enforcement: bob with ONLY FIN_CONFIDENTIAL MUST be denied (403 COMPASS_MARKING_DENIED) & omitted from lists.
	bobPartial := query.Caller{ID: "bob", OrgID: orgA, Groups: []string{"analysts"}, Markings: []string{"FIN_CONFIDENTIAL"}}

	if r := doHTTP(omsRouter, http.MethodGet, "/api/v1/ontologies/"+ont+"/compiled", orgA, "bob", "analysts", "FIN_CONFIDENTIAL", "", nil); r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "COMPASS_MARKING_DENIED") {
		t.Fatalf("expected 403 COMPASS_MARKING_DENIED on OMS compiled, got %d %s", r.Code, r.Body.String())
	}
	if r := doHTTP(omsRouter, http.MethodGet, "/api/v1/ontologies", orgA, "bob", "analysts", "FIN_CONFIDENTIAL", "", nil); r.Code != http.StatusOK || strings.Contains(r.Body.String(), ont) {
		t.Fatalf("expected mounted ontology omitted from list for partial markings, got %d %s", r.Code, r.Body.String())
	}
	if r := doHTTP(omsRouter, http.MethodGet, "/api/v1/ontologies/"+ont+"/pipelines/"+pipeDef.ID, orgA, "bob", "analysts", "FIN_CONFIDENTIAL", "", nil); r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "COMPASS_MARKING_DENIED") {
		t.Fatalf("expected 403 COMPASS_MARKING_DENIED on pipeline, got %d %s", r.Code, r.Body.String())
	}
	if _, err := qSvc.GetQuiverBoard(ctxA, bobPartial, board.ID); apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "COMPASS_MARKING_DENIED" {
		t.Fatalf("expected 403 COMPASS_MARKING_DENIED on QuiverBoard, got %v", err)
	}
	if boards, err := qSvc.ListQuiverBoards(ctxA, bobPartial, query.QuiverBoardFilter{}); err != nil || len(boards) != 0 {
		t.Fatalf("expected QuiverBoard omitted from list, got len=%d err=%v", len(boards), err)
	}
	if _, err := qSvc.GetLiveReport(ctxA, bobPartial, report.ID); apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "COMPASS_MARKING_DENIED" {
		t.Fatalf("expected 403 COMPASS_MARKING_DENIED on LiveReport, got %v", err)
	}
	if r := doHTTP(agentRouter, http.MethodGet, "/api/v1/agent/workflows/"+wfDef.ID, orgA, "bob", "analysts", "FIN_CONFIDENTIAL", "", nil); r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "COMPASS_MARKING_DENIED") {
		t.Fatalf("expected 403 COMPASS_MARKING_DENIED on AgentWorkflow, got %d %s", r.Code, r.Body.String())
	}
	if r := doHTTP(agentRouter, http.MethodGet, "/api/v1/agent/workflows?ontology="+ont, orgA, "bob", "analysts", "FIN_CONFIDENTIAL", "", nil); r.Code != http.StatusOK || strings.Contains(r.Body.String(), wfDef.ID) {
		t.Fatalf("expected AgentWorkflow omitted from list, got %d %s", r.Code, r.Body.String())
	}

	// 4. Full markings + Compass highest member role inheritance (EDITOR from folderB > VIEWER from folderA):
	bobFull := query.Caller{ID: "bob", OrgID: orgA, Groups: []string{"analysts"}, Markings: []string{"FIN_CONFIDENTIAL", "PII_RESTRICTED"}}
	newBoardName := "Updated by Compass Editor Bob"
	updatedBoard, err := qSvc.UpdateQuiverBoard(ctxA, bobFull, board.ID, query.UpdateQuiverBoardRequest{Name: &newBoardName})
	if err != nil || updatedBoard.MyRole != query.ShareRoleEditor || updatedBoard.Name != newBoardName {
		t.Fatalf("expected Compass EDITOR role to edit private QuiverBoard, got board=%+v err=%v", updatedBoard, err)
	}
	newReportTitle := "Briefing Edited by Bob"
	updatedReport, err := qSvc.UpdateLiveReport(ctxA, bobFull, report.ID, query.UpdateLiveReportRequest{Title: &newReportTitle})
	if err != nil || updatedReport.MyRole != query.ShareRoleEditor || updatedReport.Title != newReportTitle {
		t.Fatalf("expected Compass EDITOR role to edit private LiveReport, got report=%+v err=%v", updatedReport, err)
	}
	if r := doHTTP(agentRouter, http.MethodPost, "/api/v1/agent/workflows", orgA, "bob", "analysts", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", map[string]any{
		"id":          wfDef.ID,
		"ontology":    ont,
		"apiName":     wfDef.APIName,
		"displayName": "Triage Workflow Edited by Bob",
		"nodes":       wfDef.Nodes,
	}); r.Code != http.StatusOK {
		t.Fatalf("expected Compass EDITOR bob to update alice's workflow, got %d %s", r.Code, r.Body.String())
	}

	// 5. 30-Day Soft-Delete Trash -> 409 RESOURCE_IN_TRASH -> Restore -> 428 Permanent Purge -> PurgeExpiredTrash.
	if r := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects/"+folderA.ID+"/trash", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusOK {
		t.Fatalf("trash folderA: %d %s", r.Code, r.Body.String())
	}
	if r := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects/"+folderB.ID+"/trash", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusOK {
		t.Fatalf("trash folderB: %d %s", r.Code, r.Body.String())
	}

	// GET /api/v1/projects/trash lists both folders with ~30 days remaining.
	trashRec := doHTTP(omsRouter, http.MethodGet, "/api/v1/projects/trash", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil)
	if trashRec.Code != http.StatusOK {
		t.Fatalf("list trash: %d %s", trashRec.Code, trashRec.Body.String())
	}
	var trashOut struct {
		Projects []oms.CompassProject `json:"projects"`
	}
	_ = json.Unmarshal(trashRec.Body.Bytes(), &trashOut)
	if len(trashOut.Projects) != 2 || trashOut.Projects[0].DaysRemaining < 29 {
		t.Fatalf("expected 2 trashed folders with >=29 days remaining, got %+v", trashOut.Projects)
	}

	// Cross-tenant strict RLS: orgB sees zero trashed folders from orgA.
	trashOrgB := doHTTP(omsRouter, http.MethodGet, "/api/v1/projects/trash", orgB, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil)
	if trashOrgB.Code != http.StatusOK || strings.Contains(trashOrgB.Body.String(), folderA.ID) {
		t.Fatalf("cross-tenant RLS violation on /projects/trash: %d %s", trashOrgB.Code, trashOrgB.Body.String())
	}

	// All mounts trashed -> direct access across OMS, Query, Agent MUST return 409 RESOURCE_IN_TRASH.
	if r := doHTTP(omsRouter, http.MethodGet, "/api/v1/ontologies/"+ont+"/compiled", orgA, "bob", "analysts", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "RESOURCE_IN_TRASH") {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH on OMS compiled, got %d %s", r.Code, r.Body.String())
	}
	if _, err := qSvc.GetQuiverBoard(ctxA, bobFull, board.ID); apperr.As(err).HTTPStatus != http.StatusConflict || apperr.As(err).Code != "RESOURCE_IN_TRASH" {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH on QuiverBoard, got %v", err)
	}
	if _, err := qSvc.GetLiveReport(ctxA, bobFull, report.ID); apperr.As(err).HTTPStatus != http.StatusConflict || apperr.As(err).Code != "RESOURCE_IN_TRASH" {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH on LiveReport, got %v", err)
	}
	if r := doHTTP(agentRouter, http.MethodGet, "/api/v1/agent/workflows/"+wfDef.ID, orgA, "bob", "analysts", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "RESOURCE_IN_TRASH") {
		t.Fatalf("expected 409 RESOURCE_IN_TRASH on AgentWorkflow, got %d %s", r.Code, r.Body.String())
	}

	// Restore folderB -> resources immediately become accessible again!
	if r := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects/"+folderB.ID+"/restore", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusOK {
		t.Fatalf("restore folderB: %d %s", r.Code, r.Body.String())
	}
	if _, err := qSvc.GetQuiverBoard(ctxA, bobFull, board.ID); err != nil {
		t.Fatalf("expected QuiverBoard accessible after restoring folderB, got %v", err)
	}

	// Permanent purge of folderA: HTTP 428 without justification, 200 with >=12 char justification + Checkpoint event.
	if r := doHTTP(omsRouter, http.MethodDelete, "/api/v1/projects/"+folderA.ID+"?permanent=true", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusPreconditionRequired || !strings.Contains(r.Body.String(), "JUSTIFICATION_REQUIRED") {
		t.Fatalf("expected 428 JUSTIFICATION_REQUIRED on permanent purge without justification, got %d %s", r.Code, r.Body.String())
	}
	if r := doHTTP(omsRouter, http.MethodDelete, "/api/v1/projects/"+folderA.ID+"?permanent=true", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "Compliance ticket #8801 permanent purge", nil); r.Code != http.StatusOK {
		t.Fatalf("permanent purge folderA failed: %d %s", r.Code, r.Body.String())
	}
	var ckCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM iam.checkpoint_event WHERE org_id = $1 AND scope_kind = 'DATA_ERASURE' AND action_name = 'compass_permanent_purge'`, orgA).Scan(&ckCount); err != nil || ckCount < 1 {
		t.Fatalf("expected DATA_ERASURE checkpoint event for compass_permanent_purge, got count=%d err=%v", ckCount, err)
	}

	// Verify PurgeExpiredTrash physically deletes expired trashed folders while keeping active folders intact.
	recExp := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", map[string]any{
		"slug":        "expired-trash-folder",
		"displayName": "Expired Trash Folder",
	})
	var folderExp oms.CompassProject
	_ = json.Unmarshal(recExp.Body.Bytes(), &folderExp)
	if r := doHTTP(omsRouter, http.MethodPost, "/api/v1/projects/"+folderExp.ID+"/trash", orgA, "alice", "sys_admin", "FIN_CONFIDENTIAL,PII_RESTRICTED", "", nil); r.Code != http.StatusOK {
		t.Fatalf("trash folderExp: %d %s", r.Code, r.Body.String())
	}
	if _, err := pool.Exec(ctx, `UPDATE oms.project SET purge_after = now() - interval '2 hours' WHERE org_id = $1 AND id = $2`, orgA, folderExp.ID); err != nil {
		t.Fatalf("backdate purge_after: %v", err)
	}
	purged, err := oms.PurgeExpiredTrash(ctxA, pool)
	if err != nil || purged < 1 {
		t.Fatalf("expected PurgeExpiredTrash to delete >=1 expired folder, got purged=%d err=%v", purged, err)
	}
	var activeCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM oms.project WHERE org_id = $1 AND id = $2`, orgA, folderB.ID).Scan(&activeCount); err != nil || activeCount != 1 {
		t.Fatalf("active folderB must remain intact after PurgeExpiredTrash, got count=%d err=%v", activeCount, err)
	}
}
