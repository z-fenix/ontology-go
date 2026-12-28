//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticOntologyLoader struct {
	active *spec.CompiledOntology
	byVer  map[int64]*spec.CompiledOntology
}

func (l *staticOntologyLoader) Active(context.Context) (*spec.CompiledOntology, error) {
	return l.active, nil
}

func (l *staticOntologyLoader) Get(_ context.Context, ver int64) (*spec.CompiledOntology, error) {
	if ont, ok := l.byVer[ver]; ok {
		return ont, nil
	}
	return nil, apperr.NotFound("version %d not found", ver)
}

func TestRenameObjectTypeZeroLockTemporalProcessAndProposalGate(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	ctx = tenant.WithStrictRLS(tenant.WithOrg(ctx, tenant.DefaultOrgID), true)
	for _, stmt := range []string{
		`TRUNCATE obj_history.object_snapshot, edits.scenario, edits.scenario_action, edits.scenario_object_overlay, edits.scenario_link_overlay, edits.scenario_share, oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment, oms.sdk_application, oms.sdk_application_release, indexer.sync_state, authz.derived_tuple CASCADE`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	const ontMeta = "ontology:\n  apiName: mro\n  displayName: MRO\n"
	const v1WO = `objectType:
  apiName: WorkOrder
  displayName: Work Order
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, constraints: { enum: [OPEN, IN_PROGRESS, DONE] } }
    priority: { type: integer }
  stateMachine:
    property: status
    initial: OPEN
    terminalStates: [DONE]
    transitions:
      - from: OPEN
        to: IN_PROGRESS
      - from: IN_PROGRESS
        to: DONE
`
	const v2MO = `objectType:
  apiName: MaintenanceOrder
  displayName: Maintenance Order
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, constraints: { enum: [OPEN, IN_PROGRESS, DONE] } }
    priority: { type: integer }
  stateMachine:
    property: status
    initial: OPEN
    terminalStates: [DONE]
    transitions:
      - from: OPEN
        to: IN_PROGRESS
      - from: IN_PROGRESS
        to: DONE
`
	const renameMigYAML = "migrations:\n  - renameObjectType: { from: WorkOrder, to: MaintenanceOrder }\n"

	// 1. Publish v1 (WorkOrder).
	res1, err := svc.Publish(ctx, PublishInput{
		Ontology:  "mro",
		GitCommit: "c1",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontMeta},
			{Path: "wo.yaml", Content: v1WO},
		},
	})
	if err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	v1Ont, err := store.GetCompiled(ctx, "mro", res1.Version)
	if err != nil {
		t.Fatalf("GetVersion v1: %v", err)
	}
	var ridBefore string
	if err := pool.QueryRow(ctx, `SELECT rid FROM oms.type_registry WHERE org_id = $1 AND ontology = 'mro' AND kind = 'object-type' AND api_name = 'WorkOrder'`, tenant.DefaultOrgID).Scan(&ridBefore); err != nil {
		t.Fatalf("read initial rid: %v", err)
	}

	// Seed physical row with _edited_props, metadata rows, and pre-rename snapshots under WorkOrder.
	t0 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	t1 := t0.Add(30 * time.Minute)
	t2 := t0.Add(90 * time.Minute)
	t3 := t0.Add(120 * time.Minute)
	for _, stmt := range []string{
		`INSERT INTO obj.mro__work_order ("_org_id", "_pk", "_rid", "id", "status", "priority", "_edited_props")
VALUES ('default', 'WO-1', 'ri.obj.wo.1', 'WO-1', 'IN_PROGRESS', 2, '{"status":"2026-12-27T00:00:00Z"}'::jsonb)`,
		`INSERT INTO indexer.sync_state (org_id, ontology, source, last_full_sync)
VALUES ('default', 'mro', 'object:WorkOrder', now())
ON CONFLICT (org_id, ontology, source) DO UPDATE SET last_full_sync = now()`,
		`INSERT INTO authz.derived_tuple (org_id, ontology, object_type, object_pk, fga_user, relation, fga_object)
VALUES ('default', 'mro', 'WorkOrder', 'WO-1', 'user:alice', 'viewer', 'work_order:WO-1')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	for _, snap := range []struct {
		ver  int64
		op   string
		prev string
		next string
		ts   time.Time
	}{
		{1, "CREATE", `null`, `{"id":"WO-1","status":"OPEN","priority":2}`, t0},
		{2, "MODIFY", `{"id":"WO-1","status":"OPEN","priority":2}`, `{"id":"WO-1","status":"IN_PROGRESS","priority":2}`, t1},
	} {
		if _, err := pool.Exec(ctx, `
INSERT INTO obj_history.object_snapshot
  (org_id, ontology, object_type, pk, version, op, source, actor, action_rid, before_props, after_props, changed_fields, recorded_at)
VALUES ('default', 'mro', 'WorkOrder', 'WO-1', $1, $2, 'ACTION', 'alice', 'ri.act.1', $3::jsonb, $4::jsonb, ARRAY['status'], $5)`,
			snap.ver, snap.op, snap.prev, snap.next, snap.ts); err != nil {
			t.Fatalf("seed pre-rename snapshot v%d: %v", snap.ver, err)
		}
	}

	// Open a v1 CoW Scenario touching WorkOrder before the rename happens.
	osStore := objstore.New(pool)
	scStore := &objstore.PGScenarioStore{DB: pool}
	scMeta, err := scStore.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "mro",
		Name:            "pre-rename-scenario",
		BaseOntologyVer: v1Ont.Version,
		BranchName:      tenant.DefaultBranch,
		CreatedBy:       "alice",
		Visibility:      objstore.ScenarioVisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, err := scStore.AppendScenarioAction(ctx, "mro", scMeta.ScenarioID, objstore.ScenarioActionEntry{
		ActionRID:  "ri.act.sim.1",
		ActionType: "editWO",
		ActorID:    "alice",
		Parameters: map[string]any{"id": "WO-1"},
	}, []objstore.ScenarioObjectOverlay{{
		ObjectType: "WorkOrder",
		ObjectPK:   "WO-1",
		Op:         objstore.OpModify,
		PropsDelta: map[string]any{"priority": 5},
		FullProps:  map[string]any{"id": "WO-1", "status": "IN_PROGRESS", "priority": 5},
	}}, nil); err != nil {
		t.Fatalf("AppendScenarioAction: %v", err)
	}

	// 2. Register an SDK app bound to WorkOrder + enable branch protection to verify Gate 4 & HTTP 428 on MergeProposal.
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	doReq := func(method, path, actor, groups string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	resp := doReq(http.MethodPost, "/api/v1/ontologies/mro/sdkApps", "alice", "sys_admin", map[string]any{
		"apiName":     "work-order-app",
		"displayName": "Work Order App",
		"objectTypes": []string{"WorkOrder"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create sdkApp = %d, want 201", resp.StatusCode)
	}
	if _, err := svc.UpdateBranchProtection(ctx, "mro", BranchProtection{
		Mode:                    ProtectionProtected,
		MinApprovals:            1,
		MinApprovalsForBreaking: 1,
		RequireBreakingAck:      true,
		DisallowSelfApproval:    false,
		RequireSDKCompat:        true,
		ContributorGroups:       []string{"sys_admin"},
		ReviewerGroups:          []string{"sys_admin"},
		MergerGroups:            []string{"sys_admin"},
	}, "alice"); err != nil {
		t.Fatalf("UpdateBranchProtection: %v", err)
	}

	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/branches", "alice", "sys_admin", map[string]string{"name": "feat/rename-wo"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create branch = %d, want 201", resp.StatusCode)
	}
	if _, err := svc.PublishBranch(ctx, "mro", "feat/rename-wo", []SourceFile{
		{Path: "ontology.yaml", Content: ontMeta},
		{Path: "mo.yaml", Content: v2MO},
		{Path: "migrations.yaml", Content: renameMigYAML},
	}, "alice"); err != nil {
		t.Fatalf("PublishBranch feat/rename-wo: %v", err)
	}
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals", "alice", "sys_admin", map[string]any{
		"title":        "Rename WorkOrder to MaintenanceOrder",
		"sourceBranch": "feat/rename-wo",
	})
	var prop struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&prop)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || prop.ID == "" {
		t.Fatalf("create proposal = %d id=%q", resp.StatusCode, prop.ID)
	}
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/submit", "alice", "sys_admin", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submit proposal = %d, want 200", resp.StatusCode)
	}
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/reviews", "alice", "sys_admin", map[string]any{
		"decision": "APPROVE",
		"body":     "Approved rename migration",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("review proposal = %d", resp.StatusCode)
	}

	// Gate 4 must report RENAMED_OBJECT_TYPE on work-order-app.
	resp = doReq(http.MethodGet, "/api/v1/ontologies/mro/proposals/"+prop.ID, "alice", "sys_admin", nil)
	var detail struct {
		Checks []struct {
			Name    string         `json:"name"`
			Status  string         `json:"status"`
			Details map[string]any `json:"details"`
		} `json:"checks"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&detail)
	resp.Body.Close()
	foundSDKGate := false
	for _, g := range detail.Checks {
		if g.Name == "sdk_consumer_compatibility" {
			foundSDKGate = true
			rawDetails, _ := json.Marshal(g.Details)
			if !bytes.Contains(rawDetails, []byte("RENAMED_OBJECT_TYPE")) {
				t.Fatalf("sdk_consumer_compatibility missing RENAMED_OBJECT_TYPE: %s", string(rawDetails))
			}
		}
	}
	if !foundSDKGate {
		t.Fatalf("missing sdk_consumer_compatibility check in proposal detail: %+v", detail.Checks)
	}

	// MergeProposal without acknowledgeBreaking MUST fail with HTTP 428 BREAKING_CHANGE_ACK_REQUIRED.
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/merge", "alice", "sys_admin", map[string]any{})
	var err428 map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&err428)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPreconditionRequired || err428["errorCode"] != "BREAKING_CHANGE_ACK_REQUIRED" {
		t.Fatalf("unacked merge = %d %v, want 428 BREAKING_CHANGE_ACK_REQUIRED", resp.StatusCode, err428)
	}

	// MergeProposal with acknowledgeBreaking + justification succeeds and publishes v2 cleanly.
	resp = doReq(http.MethodPost, "/api/v1/ontologies/mro/proposals/"+prop.ID+"/merge", "alice", "sys_admin", map[string]any{
		"acknowledgeBreaking": true,
		"justification":       "Consumers migrated to MaintenanceOrder",
	})
	var merged map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&merged)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("acked merge = %d %v, want 200", resp.StatusCode, merged)
	}

	// 3. Verify zero-lock physical table reuse, preserved _edited_props, preserved RID + aliases, and metadata migration.
	var oldTableExists, newTableExists bool
	_ = pool.QueryRow(ctx, `SELECT to_regclass('obj.mro__work_order') IS NOT NULL, to_regclass('obj.mro__maintenance_order') IS NOT NULL`).Scan(&oldTableExists, &newTableExists)
	if !oldTableExists || newTableExists {
		t.Fatalf("expected physical table obj.mro__work_order reused without creating obj.mro__maintenance_order; old=%v new=%v", oldTableExists, newTableExists)
	}
	var edited map[string]any
	if err := pool.QueryRow(ctx, `SELECT "_edited_props" FROM obj.mro__work_order WHERE "_pk" = 'WO-1'`).Scan(&edited); err != nil {
		t.Fatalf("query _edited_props: %v", err)
	}
	if edited["status"] == nil {
		t.Fatalf("_edited_props lost after renameObjectType: %v", edited)
	}
	var ridAfter, storageTable string
	var prevNames []string
	if err := pool.QueryRow(ctx, `
SELECT rid, storage_table, previous_api_names
FROM oms.type_registry
WHERE org_id = $1 AND ontology = 'mro' AND kind = 'object-type' AND api_name = 'MaintenanceOrder'`, tenant.DefaultOrgID).Scan(&ridAfter, &storageTable, &prevNames); err != nil {
		t.Fatalf("query renamed type_registry: %v", err)
	}
	if ridAfter != ridBefore || storageTable != "obj.mro__work_order" || !slices.Equal(prevNames, []string{"WorkOrder"}) {
		t.Fatalf("type_registry mismatch: rid=%q (want %q), storage=%q, prev=%v", ridAfter, ridBefore, storageTable, prevNames)
	}
	var syncMigrated, derivedMigrated int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM indexer.sync_state WHERE org_id = $1 AND ontology = 'mro' AND source = 'object:MaintenanceOrder'`, tenant.DefaultOrgID).Scan(&syncMigrated)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM authz.derived_tuple WHERE org_id = $1 AND ontology = 'mro' AND object_type = 'MaintenanceOrder' AND object_pk = 'WO-1'`, tenant.DefaultOrgID).Scan(&derivedMigrated)
	if syncMigrated != 1 || derivedMigrated != 1 {
		t.Fatalf("metadata not migrated: sync=%d derived=%d", syncMigrated, derivedMigrated)
	}

	v2Ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatalf("GetActive v2: %v", err)
	}
	if v2Ont.ObjectTypes["MaintenanceOrder"].TableName != "obj.mro__work_order" || !slices.Equal(v2Ont.ObjectTypes["MaintenanceOrder"].PreviousAPINames, []string{"WorkOrder"}) {
		t.Fatalf("compiled v2 MaintenanceOrder = %+v", v2Ont.ObjectTypes["MaintenanceOrder"])
	}

	// 4. Record post-rename snapshot under MaintenanceOrder, assert zero UPDATE on pre-rename history rows,
	//    and verify temporal reconstruction + process mining span WorkOrder -> MaintenanceOrder seamlessly.
	if _, err := pool.Exec(ctx, `UPDATE obj.mro__work_order SET "status" = 'DONE' WHERE "_pk" = 'WO-1'`); err != nil {
		t.Fatalf("update status: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO obj_history.object_snapshot
  (org_id, ontology, object_type, pk, version, op, source, actor, action_rid, before_props, after_props, changed_fields, recorded_at)
VALUES ('default', 'mro', 'MaintenanceOrder', 'WO-1', 1, 'MODIFY', 'ACTION', 'alice', 'ri.act.2',
        '{"id":"WO-1","status":"IN_PROGRESS","priority":2}'::jsonb,
        '{"id":"WO-1","status":"DONE","priority":2}'::jsonb,
        ARRAY['status'], $1)`, t2); err != nil {
		t.Fatalf("seed post-rename snapshot: %v", err)
	}
	var oldSnapCount int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM obj_history.object_snapshot WHERE org_id = $1 AND ontology = 'mro' AND object_type = 'WorkOrder' AND pk = 'WO-1'`, tenant.DefaultOrgID).Scan(&oldSnapCount)
	if oldSnapCount != 2 {
		t.Fatalf("expected 2 untouched pre-rename WorkOrder snapshots (zero rewrite), got %d", oldSnapCount)
	}

	hist, err := osStore.ListObjectHistoryForTypes(ctx, "mro", v2Ont.ObjectTypes["MaintenanceOrder"].AllAPINames(), "WO-1", 20)
	if err != nil || len(hist) != 3 {
		t.Fatalf("ListObjectHistoryForTypes len=%d err=%v", len(hist), err)
	}
	atT0, _, err := osStore.GetObjectAtTimestamp(ctx, v2Ont, "MaintenanceOrder", "WO-1", t0.Add(5*time.Minute))
	if err != nil || atT0 == nil || atT0.Props["status"] != "OPEN" {
		t.Fatalf("GetObjectAtTimestamp pre-rename = %+v err=%v", atT0, err)
	}
	atT3, _, err := osStore.GetObjectAtTimestamp(ctx, v2Ont, "MaintenanceOrder", "WO-1", t3)
	if err != nil || atT3 == nil || atT3.Props["status"] != "DONE" {
		t.Fatalf("GetObjectAtTimestamp post-rename = %+v err=%v", atT3, err)
	}
	reconstructed, err := osStore.ReconstructObjectsAt(ctx, v2Ont, "MaintenanceOrder", t0.Add(5*time.Minute), 100)
	if err != nil || len(reconstructed) != 1 || reconstructed[0].Props["status"] != "OPEN" {
		t.Fatalf("ReconstructObjectsAt pre-rename = %+v err=%v", reconstructed, err)
	}
	pf, err := osStore.AnalyzeProcessFlow(ctx, v2Ont, objstore.ProcessFlowQuery{
		ObjectType:    "MaintenanceOrder",
		StateProperty: "status",
		Set:           &objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "MaintenanceOrder"}},
		From:          t0.Add(-10 * time.Minute),
		To:            t3,
		Vis:           objstore.VisMap{"MaintenanceOrder": {All: true}},
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow across rename: %v", err)
	}
	if pf.Summary.TotalCases != 1 || pf.Summary.TotalTransitions != 2 || len(pf.TopVariants) != 1 || !slices.Equal(pf.TopVariants[0].Path, []string{"OPEN", "IN_PROGRESS", "DONE"}) {
		t.Fatalf("AnalyzeProcessFlow across rename unexpected result: %+v", pf)
	}

	// 5. Stale CoW Scenario touching WorkOrder MUST fail closed with 409 SCENARIO_SCHEMA_OUTDATED.
	qSvc := &query.Service{
		Ontologies: &staticOntologyLoader{
			active: v2Ont,
			byVer:  map[int64]*spec.CompiledOntology{v1Ont.Version: v1Ont, v2Ont.Version: v2Ont},
		},
		Store:     osStore,
		Scenarios: scStore,
	}
	_, qerr := qSvc.WithScenario(ctx, "mro", scMeta.ScenarioID, query.Caller{ID: "alice", OrgID: tenant.DefaultOrgID, Groups: []string{"sys_admin"}})
	if errCode(qerr) != "SCENARIO_SCHEMA_OUTDATED" {
		t.Fatalf("stale scenario after renameObjectType: got %v (code %q), want SCENARIO_SCHEMA_OUTDATED", qerr, errCode(qerr))
	}

	// 6. Publishing v3 after removing renameObjectType migration preserves storage_table and previous_api_names.
	const v3MO = `objectType:
  apiName: MaintenanceOrder
  displayName: Maintenance Order
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, constraints: { enum: [OPEN, IN_PROGRESS, DONE] } }
    priority: { type: integer }
    note: { type: string }
`
	res3, err := svc.Publish(ctx, PublishInput{
		Ontology:  "mro",
		GitCommit: "c3",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontMeta},
			{Path: "mo.yaml", Content: v3MO},
		},
	})
	if err != nil || res3.Version != 3 {
		t.Fatalf("publish v3 after removing renameObjectType: res=%+v err=%v", res3, err)
	}
	v3Ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatalf("GetActive v3: %v", err)
	}
	if v3Ont.ObjectTypes["MaintenanceOrder"].TableName != "obj.mro__work_order" || !slices.Equal(v3Ont.ObjectTypes["MaintenanceOrder"].PreviousAPINames, []string{"WorkOrder"}) {
		t.Fatalf("v3 MaintenanceOrder lost storage/aliases: %+v", v3Ont.ObjectTypes["MaintenanceOrder"])
	}

	// 7. Rolling back across renameObjectType to v1 is refused.
	if err := svc.ActivateVersion(ctx, "mro", 1); errCode(err) != "ROLLBACK_INCOMPATIBLE" {
		t.Fatalf("rollback across renameObjectType = %v, want ROLLBACK_INCOMPATIBLE", err)
	}
}
