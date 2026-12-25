//go:build integration

package action

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

func openStrictRLSPool(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	ownerDSN := os.Getenv("ONTO_TEST_DSN")
	if ownerDSN == "" {
		ownerDSN = os.Getenv("ONTO_TEST_DB_DSN")
	}
	if ownerDSN == "" {
		ownerDSN = os.Getenv("ONTO_DB_DSN")
	}
	if ownerDSN == "" {
		t.Skip("ONTO_TEST_DSN / ONTO_TEST_DB_DSN / ONTO_DB_DSN not set")
	}
	ctx := context.Background()
	ownerPool, err := pgxpool.New(ctx, ownerDSN)
	if err != nil {
		t.Fatalf("connect owner pool: %v", err)
	}
	t.Cleanup(ownerPool.Close)

	rlsDSN := os.Getenv("ONTO_TEST_RLS_DSN")
	if rlsDSN == "" {
		return ownerPool, ownerPool
	}
	rlsPool, err := pgxpool.New(ctx, rlsDSN)
	if err != nil {
		t.Fatalf("connect rls pool: %v", err)
	}
	t.Cleanup(rlsPool.Close)
	return ownerPool, rlsPool
}

func compilePGKineticOntology(t *testing.T, ontName, enforceOnSync string) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(fmt.Sprintf(`
ontology:
  apiName: %s
  displayName: Kinetic PG Test
  connectors:
    erp:
      kind: postgres
      dsnRef: env://ERP_DSN
`, ontName))},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: notify_erp
    method: POST
    auth: { type: none }
    url: "http://127.0.0.1:9/orders/{{order.id}}"
    body:
      id: "{{order.id}}"
      priority: "{{order.priority}}"
      status: "{{order.status}}"
      notes: "{{order.notes}}"
`)},
		"objects.yaml": {Data: []byte(fmt.Sprintf(`
objectTypes:
  - apiName: Department
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      managerId: { type: string }
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    datasource:
      connector: erp
      table: work_orders
      primaryKeyColumn: id
    stateMachine:
      property: status
      initial: OPEN
      terminalStates: [CLOSED, CANCELLED]
      enforceOnSync: %s
      transitions:
        - from: OPEN
          to: ASSIGNED
          allowedActions: [assignWorkOrder]
        - from: ASSIGNED
          to: IN_PROGRESS
          allowedActions: [updateWorkOrderStatus]
        - from: [ASSIGNED, IN_PROGRESS]
          to: CLOSED
          allowedActions: [updateWorkOrderStatus]
        - from: [OPEN, ASSIGNED]
          to: CANCELLED
          allowedActions: [cancelWorkOrder]
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      priority: { type: string }
      notes: { type: string }
      departmentId: { type: string }
      status:
        type: string
        required: true
        constraints:
          enum: [OPEN, ASSIGNED, IN_PROGRESS, CLOSED, CANCELLED]
`, enforceOnSync))},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: workOrderDepartment
    from: { objectType: WorkOrder, apiName: department, cardinality: ONE }
    to: { objectType: Department, apiName: workOrders, cardinality: MANY }
    foreignKey:
      on: WorkOrder
      property: departmentId
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: createWorkOrder
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, required: true }
      priority: { type: string }
      notes: { type: string }
      departmentId: { type: string }
    rules:
      - createObject:
          objectType: WorkOrder
          set:
            id: "{{id}}"
            title: "{{title}}"
            status: "{{status}}"
            priority: "{{priority}}"
            notes: "{{notes}}"
            departmentId: "{{departmentId}}"
  - apiName: assignWorkOrder
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      notes: { type: string, required: true }
    submissionCriteria:
      - expr: 'order.status == "OPEN"'
        message: "Order must be OPEN to assign"
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: ASSIGNED
            notes: "{{notes}}"
    sideEffects:
      - webhook: notify_erp
        mode: SIDE_EFFECT
  - apiName: updateWorkOrderStatus
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      nextStatus: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: "{{nextStatus}}"
  - apiName: updateWorkOrderNotes
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      notes: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            notes: "{{notes}}"
    sideEffects:
      - webhook: notify_erp
        mode: SIDE_EFFECT
  - apiName: cancelWorkOrder
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: CANCELLED
  - apiName: expediteWorkOrder
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
    approval:
      stages:
        - name: dept_manager_review
          approverFromProperty: order.department.managerId
`)},
	}
	files, ld := spec.LoadFS(fs, ".")
	if ld.HasErrors(false) {
		t.Fatalf("LoadFS: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("Compile: %v", cd)
	}
	ont.Version = 1
	return ont
}

func TestKineticGovernanceStateMachineScenarioRebaseAndDelegationStrictRLS(t *testing.T) {
	ownerPool, rlsPool := openStrictRLSPool(t)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	ontName := "kinetic_" + suffix
	orgA := "org_kin_a_" + suffix
	orgB := "org_kin_b_" + suffix

	ontWarn := compilePGKineticOntology(t, ontName, "WARN")
	ontBlock := compilePGKineticOntology(t, ontName, "BLOCK")

	// Create physical object tables with ownerPool (standard DDL migration path).
	stmts, err := objstore.GenerateDDL(ontWarn)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := ownerPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL %s: %v", stmt, err)
		}
	}
	// Grant onto_tenant_rls on the newly created test object tables if role exists.
	_, _ = ownerPool.Exec(ctx, fmt.Sprintf(`
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON obj.%s_department, obj.%s_work_order TO onto_tenant_rls;
  END IF;
END $$;`, ontName, ontName))

	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = ownerPool.Exec(cleanupCtx, fmt.Sprintf(`DROP TABLE IF EXISTS obj.%s_work_order, obj.%s_department CASCADE`, ontName, ontName))
		for _, q := range []string{
			`DELETE FROM edits.approval_delegation WHERE org_id IN ($1, $2)`,
			`DELETE FROM edits.approval_request WHERE org_id IN ($1, $2)`,
			`DELETE FROM edits.scenario WHERE org_id IN ($1, $2)`,
			`DELETE FROM edits.action_run WHERE org_id IN ($1, $2)`,
			`DELETE FROM indexer.sync_quarantine WHERE org_id IN ($1, $2)`,
			`DELETE FROM ops.health_alert WHERE org_id IN ($1, $2)`,
			`DELETE FROM pipeline.definition WHERE org_id IN ($1, $2)`,
		} {
			_, _ = ownerPool.Exec(cleanupCtx, q, orgA, orgB)
		}
	})

	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	store := objstore.New(rlsPool)
	committer := NewPGCommitter(rlsPool, store)
	scenStore := &objstore.PGScenarioStore{DB: rlsPool}
	apprStore := &PGApprovalStore{DB: rlsPool}
	delStore := &PGApprovalDelegationStore{DB: rlsPool}
	now := time.Now().UTC().Truncate(time.Second)

	eng := &Engine{
		Ontologies:  fakeOnt{o: ontBlock},
		Objects:     store,
		Authz:       fakeAuthz{},
		Committer:   committer,
		Scenarios:   scenStore,
		Approvals:   apprStore,
		Delegations: delStore,
		Webhooks:    webhook.NewExecutor(webhook.Secrets{}, []string{"127.0.0.1"}),
		Now:         func() time.Time { return now },
	}

	// 1. State Machine Sync Gate: WARN (writes row + opens STATE_MACHINE_DRIFT alert) vs BLOCK (skips obj.* + writes indexer.sync_quarantine + alert).
	err = tenant.WithTx(ctxA, rlsPool, func(tx pgx.Tx) error {
		st, uerr := store.UpsertFromSourceWith(ctxA, tx, ontWarn, "WorkOrder", []objstore.SourceRow{{
			PK:    "WO-WARN-1",
			Props: map[string]any{"id": "WO-WARN-1", "title": "Legacy Closed", "status": "CLOSED"},
			TS:    now,
		}}, objstore.SyncOptions{})
		if uerr != nil {
			return uerr
		}
		if st.Inserted != 1 || st.StateMachineDrifts != 1 {
			return fmt.Errorf("WARN sync stats = %+v, want Inserted=1 StateMachineDrifts=1", st)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WARN state machine sync: %v", err)
	}

	err = tenant.WithTx(ctxA, rlsPool, func(tx pgx.Tx) error {
		st, uerr := store.UpsertFromSourceWith(ctxA, tx, ontBlock, "WorkOrder", []objstore.SourceRow{{
			PK:    "WO-BLK-1",
			Props: map[string]any{"id": "WO-BLK-1", "title": "Bad Init Blocked", "status": "CLOSED"},
			TS:    now,
		}}, objstore.SyncOptions{})
		if uerr != nil {
			return uerr
		}
		if st.Inserted != 0 || st.Quarantined != 1 {
			return fmt.Errorf("BLOCK sync stats = %+v, want Inserted=0 Quarantined=1", st)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("BLOCK state machine sync: %v", err)
	}

	// Verify ops.health_alert & indexer.sync_quarantine rows exist in orgA and are invisible in orgB under non-superuser onto_tenant_rls!
	var alertCountA, quarCountA, quarCountB int
	_ = tenant.WithReadTx(ctxA, rlsPool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctxA, `SET LOCAL ROLE onto_tenant_rls`)
		_ = tx.QueryRow(ctxA, `SELECT count(*) FROM ops.health_alert WHERE ontology = $1 AND check_kind = 'STATE_MACHINE_DRIFT'`, ontName).Scan(&alertCountA)
		_ = tx.QueryRow(ctxA, `SELECT count(*) FROM indexer.sync_quarantine WHERE ontology = $1 AND row_pk = 'WO-BLK-1'`, ontName).Scan(&quarCountA)
		return nil
	})
	_ = tenant.WithReadTx(ctxB, rlsPool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctxB, `SET LOCAL ROLE onto_tenant_rls`)
		_ = tx.QueryRow(ctxB, `SELECT count(*) FROM indexer.sync_quarantine WHERE ontology = $1`, ontName).Scan(&quarCountB)
		return nil
	})
	if alertCountA == 0 || quarCountA != 1 || quarCountB != 0 {
		t.Fatalf("unexpected alert/quarantine RLS counts: alertA=%d quarA=%d quarB=%d", alertCountA, quarCountA, quarCountB)
	}

	// Verify Pipeline BLOCK quarantine path into pipeline.quarantine_row.
	pipeStore := pipeline.NewPGStore(rlsPool)
	pipeDef := &pipeline.PipelineDefinition{
		ID:               "pipe_" + suffix,
		OrgID:            orgA,
		Ontology:         ontName,
		APIName:          "sm_pipe",
		DisplayName:      "SM Pipe",
		TargetObjectType: "WorkOrder",
		Nodes: []pipeline.PipelineNode{
			{ID: "src", Kind: pipeline.NodeSource, Config: pipeline.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: "work_orders"}},
			{ID: "out", Kind: pipeline.NodeOutput, Config: pipeline.NodeConfig{TargetKind: pipeline.TargetObjectType, TargetObjectType: "WorkOrder", PKField: "id"}},
		},
		Edges: []pipeline.PipelineEdge{
			{ID: "e1", Source: "src", Target: "out"},
		},
	}
	savedPipe, err := pipeStore.UpsertDefinition(ctxA, *pipeDef)
	if err != nil {
		t.Fatalf("UpsertDefinition: %v", err)
	}
	pipeDef = savedPipe
	pipeExec := &pipeline.Executor{Store: pipeStore, Pool: rlsPool, Objects: store}
	matRes, err := pipeExec.MaterializeBatch(ctxA, ontBlock, pipeline.RunnerMaterializeRequest{
		PipelineID:       pipeDef.ID,
		PipelineName:     pipeDef.APIName,
		RunID:            "run_" + suffix,
		OrgID:            orgA,
		Ontology:         ontName,
		TargetObjectType: "WorkOrder",
		OutputNodeID:     "out",
		TriggeredBy:      "alice",
		Rows: []map[string]any{
			{"id": "WO-PIPE-OK", "title": "Valid Open", "status": "OPEN"},
			{"id": "WO-PIPE-BAD", "title": "Invalid Closed", "status": "CLOSED"},
		},
	})
	if err != nil {
		t.Fatalf("MaterializeBatch: %v", err)
	}
	if matRes.InsertedRows != 1 || matRes.QuarantinedRows != 1 {
		t.Fatalf("expected 1 inserted + 1 quarantined in pipeline BLOCK mode, got %+v", matRes)
	}

	// 2. Seed Department & WorkOrder in orgA for collaborative Scenario, concurrent append, Fork, Rebase & Delegation tests.
	if err := tenant.WithTx(ctxA, rlsPool, func(tx pgx.Tx) error {
		_, aerr := store.ApplyEdits(ctxA, tx, ontBlock, []objstore.Edit{{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Department", PK: "DEPT-1"},
			Changes: map[string]any{"name": "Ops", "managerId": "mgr_chen"},
		}})
		return aerr
	}); err != nil {
		t.Fatalf("seed Department: %v", err)
	}
	alice := Actor{ID: "alice", OrgID: orgA, Kind: ActorUser}
	bob := Actor{ID: "bob", OrgID: orgA, Kind: ActorUser}
	carol := Actor{ID: "carol", OrgID: orgA, Kind: ActorUser}
	if _, err := eng.Apply(ctxA, ApplyRequest{
		ActionType: "createWorkOrder",
		Parameters: map[string]any{
			"id": "WO-1", "title": "Turbine", "status": "OPEN",
			"priority": "NORMAL", "notes": "base-notes", "departmentId": "DEPT-1",
		},
		Actor: alice, Mode: ModeApply,
	}); err != nil {
		t.Fatalf("createWorkOrder WO-1: %v", err)
	}
	if _, err := eng.Apply(ctxA, ApplyRequest{
		ActionType: "createWorkOrder",
		Parameters: map[string]any{
			"id": "WO-2", "title": "Gearbox", "status": "OPEN",
			"priority": "NORMAL", "notes": "base-2", "departmentId": "DEPT-1",
		},
		Actor: alice, Mode: ModeApply,
	}); err != nil {
		t.Fatalf("createWorkOrder WO-2: %v", err)
	}

	// Collaborative Scenario share + strict RLS check + concurrent AppendScenarioActionSerial under FOR UPDATE.
	sc, err := eng.CreateScenario(ctxA, alice, CreateScenarioRequest{Name: "Collab PG Scenario"})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, _, err := eng.UpsertScenarioShare(ctxA, ontName, sc.ScenarioID, alice, UpsertScenarioShareRequest{
		SubjectType: "USER", SubjectID: "bob", Role: objstore.ScenarioRoleContributor,
	}); err != nil {
		t.Fatalf("UpsertScenarioShare bob: %v", err)
	}
	// Cross-tenant RLS isolation on edits.scenario_share under onto_tenant_rls (non-bypassrls).
	var sharesInOrgB int
	if err := tenant.WithReadTx(ctxB, rlsPool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxB, `SET LOCAL ROLE onto_tenant_rls`); err != nil {
			return err
		}
		return tx.QueryRow(ctxB, `SELECT count(*) FROM edits.scenario_share WHERE scenario_id = $1`, sc.ScenarioID).Scan(&sharesInOrgB)
	}); err != nil {
		t.Fatalf("strict RLS check on edits.scenario_share: %v", err)
	}
	if sharesInOrgB != 0 {
		t.Fatalf("expected 0 shares visible to orgB under strict RLS, got %d", sharesInOrgB)
	}

	// Concurrent contributors append to the same OPEN scenario simultaneously (different objects) -> both survive under FOR UPDATE!
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = eng.Apply(ctxA, ApplyRequest{
			ActionType: "updateWorkOrderNotes",
			Parameters: map[string]any{"order": "WO-1", "notes": "alice-scn-notes"},
			ScenarioID: sc.ScenarioID, Actor: alice, Mode: ModeApply,
		})
	}()
	go func() {
		defer wg.Done()
		_, errs[1] = eng.Apply(ctxA, ApplyRequest{
			ActionType: "updateWorkOrderNotes",
			Parameters: map[string]any{"order": "WO-2", "notes": "bob-scn-notes"},
			ScenarioID: sc.ScenarioID, Actor: bob, Mode: ModeApply,
		})
	}()
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent scenario appends failed: %v, %v", errs[0], errs[1])
	}
	det, err := eng.GetScenarioDetail(ctxA, ontName, sc.ScenarioID, bob)
	if err != nil || len(det.Steps) != 2 || len(det.Objects) != 2 {
		t.Fatalf("expected 2 serialized steps & 2 overlays after concurrent append, got err=%v steps=%d objs=%d", err, len(det.Steps), len(det.Objects))
	}

	// Fork & 3-Way Property Rebase on real PG 19!
	forked, err := eng.ForkScenario(ctxA, ontName, sc.ScenarioID, bob, ForkScenarioRequest{Name: "Bob Fork"})
	if err != nil || forked.ParentScenarioID != sc.ScenarioID {
		t.Fatalf("ForkScenario PG: err=%v forked=%+v", err, forked)
	}
	// Baseline updates WO-1.priority (non-overlapping) directly in PG.
	if err := tenant.WithTx(ctxA, rlsPool, func(tx pgx.Tx) error {
		_, aerr := store.ApplyEdits(ctxA, tx, ontBlock, []objstore.Edit{{
			Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			Changes: map[string]any{"priority": "HIGH"},
		}})
		return aerr
	}); err != nil {
		t.Fatalf("baseline update priority: %v", err)
	}
	rebased, err := eng.RebaseScenario(ctxA, ontName, sc.ScenarioID, alice, RebaseScenarioRequest{})
	if err != nil {
		t.Fatalf("PG fast-forward RebaseScenario: %v", err)
	}
	if rebased.RebasedObjects != 1 || len(rebased.Scenario.PendingEffects) == 0 {
		t.Fatalf("unexpected PG rebase result: %+v", rebased)
	}
	if _, err := eng.CommitScenario(ctxA, ontName, sc.ScenarioID, alice); err != nil {
		t.Fatalf("CommitScenario after PG rebase: %v", err)
	}

	// 3. Approval Vacation Delegation + 1-hop FK approverFromProperty + strict RLS isolation!
	mgr := Actor{ID: "mgr_chen", OrgID: orgA, Kind: ActorUser}
	deputy := Actor{ID: "deputy_li", OrgID: orgA, Kind: ActorUser}
	del, err := eng.CreateApprovalDelegation(ctxA, mgr, CreateApprovalDelegationRequest{
		DelegateID: "deputy_li",
		Ontologies: []string{ontName},
		StartsAt:   now.Add(-time.Hour),
		EndsAt:     now.Add(24 * time.Hour),
		Reason:     "PG Vacation",
	})
	if err != nil {
		t.Fatalf("PG CreateApprovalDelegation: %v", err)
	}
	// Cross-tenant RLS isolation on edits.approval_delegation under onto_tenant_rls (non-bypassrls).
	var delInOrgB int
	if err := tenant.WithReadTx(ctxB, rlsPool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxB, `SET LOCAL ROLE onto_tenant_rls`); err != nil {
			return err
		}
		return tx.QueryRow(ctxB, `SELECT count(*) FROM edits.approval_delegation WHERE id = $1`, del.ID).Scan(&delInOrgB)
	}); err != nil {
		t.Fatalf("strict RLS check on edits.approval_delegation: %v", err)
	}
	if delInOrgB != 0 {
		t.Fatalf("expected 0 delegations visible to orgB under strict RLS, got %d", delInOrgB)
	}
	orgBList, err := eng.ListApprovalDelegations(ctxB, Actor{ID: "deputy_li", OrgID: orgB, Kind: ActorUser})
	if err != nil || len(orgBList) != 0 {
		t.Fatalf("expected 0 delegations in orgB under strict RLS, got err=%v list=%+v", err, orgBList)
	}
	// 2-hop chain rejection.
	if _, err := eng.CreateApprovalDelegation(ctxA, deputy, CreateApprovalDelegationRequest{
		DelegateID: carol.ID, StartsAt: now, EndsAt: now.Add(12 * time.Hour),
	}); err == nil || apperr.As(err).Code != "DELEGATION_CHAIN_FORBIDDEN" {
		t.Fatalf("expected DELEGATION_CHAIN_FORBIDDEN, got %v", err)
	}
	// Submit expediteWorkOrder (1-hop FK order.department.managerId -> mgr_chen) and approve via deputy_li.
	aprRes, err := eng.Apply(ctxA, ApplyRequest{
		ActionType: "expediteWorkOrder",
		Parameters: map[string]any{"order": "WO-1", "priority": "URGENT"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil || aprRes.Status != StatusPendingApproval {
		t.Fatalf("expediteWorkOrder pending approval: res=%+v err=%v", aprRes, err)
	}
	decRes, err := eng.DecideApproval(ctxA, ontName, aprRes.ApprovalID, deputy, "APPROVE", "Delegated PG approval")
	if err != nil || decRes.Request.Status != ApprovalApplied {
		t.Fatalf("PG delegated DecideApproval: res=%+v err=%v", decRes, err)
	}
	if len(decRes.Request.Decisions) != 1 || decRes.Request.Decisions[0].DelegatedFrom != "mgr_chen" {
		t.Fatalf("expected persisted delegated_from=mgr_chen, got %+v", decRes.Request.Decisions)
	}
	if _, err := eng.RevokeApprovalDelegation(ctxA, mgr, del.ID); err != nil {
		t.Fatalf("RevokeApprovalDelegation: %v", err)
	}
}
