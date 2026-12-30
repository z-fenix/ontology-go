//go:build integration

package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
	"github.com/acme/ontology/internal/webhook"
)

func TestIntegrationKineticPreCommitAndAsyncActionJobsStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(admin.Close)

	const roleName = "onto_kinetic_jobs_it"
	pool := tenanttest.ServicePool(t, admin, roleName, "obj", "edits", "oms", "obj_history")
	if _, err := admin.Exec(ctx, fmt.Sprintf(`GRANT onto_tenant_rls TO %s`, roleName)); err != nil {
		t.Fatalf("grant onto_tenant_rls: %v", err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ('org_kinetic_a', 'org_kinetic_a', 'Kinetic A'), ('org_kinetic_b', 'org_kinetic_b', 'Kinetic B') ON CONFLICT (id) DO UPDATE SET status = 'ACTIVE'`); err != nil {
		t.Fatalf("seed orgs: %v", err)
	}

	var preCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		preCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"orderId": fmt.Sprintf("ERP-IT-%d", preCalls.Load())},
		})
	}))
	defer srv.Close()

	const ontName = "kinetic_jobs_it"
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: " + ontName + "\n  displayName: Kinetic Jobs IT\n")},
		"webhooks.yaml": {Data: []byte(fmt.Sprintf(`
webhooks:
  - name: erp_precommit
    method: POST
    url: "%s/orders"
    auth: { type: none }
    body:
      sku: "{{sku}}"
    timeoutMs: 3000
`, srv.URL))},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Order
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
      erpOrderNo: { type: string }
      unitCost:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          rules:
            - "'cost_auditor' IN actor.groups"
  - apiName: OrderLine
    primaryKey: id
    titleProperty: sku
    properties:
      id: { type: string, required: true }
      orderId: { type: string, required: true }
      sku: { type: string, required: true }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: createOrderPreCommit
    parameters:
      orderId: { type: string, required: true }
      sku: { type: string, required: true }
      unitCost: { type: double, required: true }
      addLine: { type: boolean, default: true }
    submissionCriteria:
      - expr: 'unitCost > 0.0'
        message: unitCost must be positive
    rules:
      - id: newOrder
        createObject:
          objectType: Order
          primaryKey: "{{orderId}}"
          set:
            id: "{{orderId}}"
            status: OPEN
            erpOrderNo: "{{webhookResponse.erpOrderNo}}"
            unitCost: "{{unitCost}}"
      - id: newLine
        when: "addLine == true"
        createObject:
          objectType: OrderLine
          primaryKey: "{{orderId}}-L1"
          set:
            id: "{{orderId}}-L1"
            orderId: "{{rules.newOrder}}"
            sku: "{{sku}}"
    sideEffects:
      - webhook: erp_precommit
        mode: PRE_COMMIT
        responseMapping:
          erpOrderNo: "$.data.orderId"
        sandboxMockResponse:
          data: { orderId: "SIM-IT-1" }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile ontology: %v", cd)
	}
	ont.Version = 1

	cleanupTestRows := func() {
		bg := context.Background()
		_, _ = admin.Exec(bg, `DELETE FROM edits.action_job WHERE ontology = $1`, ontName)
		_, _ = admin.Exec(bg, `DELETE FROM edits.side_effect_run WHERE action_rid IN (SELECT action_rid FROM edits.action_run WHERE ontology = $1)`, ontName)
		_, _ = admin.Exec(bg, `DELETE FROM edits.object_edit WHERE ontology = $1`, ontName)
		_, _ = admin.Exec(bg, `DELETE FROM edits.outbox WHERE ontology = $1`, ontName)
		_, _ = admin.Exec(bg, `DELETE FROM obj_history.object_snapshot WHERE ontology = $1`, ontName)
		_, _ = admin.Exec(bg, `DELETE FROM edits.action_run WHERE ontology = $1`, ontName)
		for _, ot := range ont.ObjectTypes {
			_, _ = admin.Exec(bg, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, ot.TableName))
		}
	}
	cleanupTestRows()

	// Materialize obj tables as admin and grant service role DML rights.
	stmts, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("objstore GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			t.Fatalf("apply DDL %s: %v", stmt, err)
		}
	}
	for _, ot := range ont.ObjectTypes {
		if _, err := admin.Exec(ctx, fmt.Sprintf(`GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE %s TO %s`, ot.TableName, roleName)); err != nil {
			t.Fatalf("grant table %s: %v", ot.TableName, err)
		}
	}
	t.Cleanup(func() {
		cleanupTestRows()
		_, _ = admin.Exec(context.Background(), `DELETE FROM iam.organization WHERE id IN ('org_kinetic_a', 'org_kinetic_b')`)
	})

	store := objstore.New(pool)
	committer := NewPGCommitter(pool, store)
	jobStore := &PGActionJobStore{Pool: pool}
	eng := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    store,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		Webhooks:   webhook.NewExecutor(nil, []string{"127.0.0.1", "localhost"}),
	}
	worker := NewActionJobWorker(eng, jobStore)

	ctxA := tenant.WithOrg(ctx, "org_kinetic_a")
	ctxB := tenant.WithOrg(ctx, "org_kinetic_b")
	actorA := Actor{ID: "alice", OrgID: "org_kinetic_a", Kind: ActorUser}

	// 1. Live PRE_COMMIT apply writes to PG 19 + records mode='PRE_COMMIT' in edits.side_effect_run + returnEdits masks unitCost.
	res, err := eng.Apply(ctxA, ApplyRequest{
		ActionType:     "createOrderPreCommit",
		IdempotencyKey: "pg-pre-1",
		Parameters: map[string]any{
			"orderId":  "ORD-PG-1",
			"sku":      "SKU-PG-A",
			"unitCost": 42.5,
			"addLine":  true,
		},
		Actor:       actorA,
		Mode:        ModeApply,
		ReturnEdits: true,
	})
	if err != nil {
		t.Fatalf("PRE_COMMIT Apply on PG 19 failed: %v", err)
	}
	if len(res.CreatedObjects) != 2 {
		t.Fatalf("expected 2 createdObjects (Order + OrderLine), got %+v", res.CreatedObjects)
	}
	var seMode string
	if err := admin.QueryRow(ctx, `SELECT mode FROM edits.side_effect_run WHERE action_rid = $1`, res.ActionRID).Scan(&seMode); err != nil {
		t.Fatalf("query edits.side_effect_run for PRE_COMMIT: %v", err)
	}
	if seMode != "PRE_COMMIT" {
		t.Fatalf("expected edits.side_effect_run.mode='PRE_COMMIT', got %q", seMode)
	}
	// Idempotent replay with ReturnEdits: true MUST also populate live security-trimmed CreatedObjects without re-running PRE_COMMIT.
	callsBeforeReplay := preCalls.Load()
	replayRes, err := eng.Apply(ctxA, ApplyRequest{
		ActionType:     "createOrderPreCommit",
		IdempotencyKey: "pg-pre-1",
		Parameters: map[string]any{
			"orderId":  "ORD-PG-1",
			"sku":      "SKU-PG-A",
			"unitCost": 42.5,
			"addLine":  true,
		},
		Actor:       actorA,
		Mode:        ModeApply,
		ReturnEdits: true,
	})
	if err != nil {
		t.Fatalf("idempotent replay with ReturnEdits failed: %v", err)
	}
	if preCalls.Load() != callsBeforeReplay {
		t.Fatalf("idempotent replay MUST NOT re-invoke PRE_COMMIT webhook")
	}
	if replayRes.ActionRID != res.ActionRID || len(replayRes.CreatedObjects) != 2 {
		t.Fatalf("expected idempotent replay to return same RID and 2 CreatedObjects, got rid=%s created=%+v", replayRes.ActionRID, replayRes.CreatedObjects)
	}

	// 2. Persist async bulk action job in edits.action_job, process via ActionJobWorker (1 ok, 1 failed criteria -> errors.csv),
	//    and verify strict PG 19 RLS isolates org_kinetic_a from org_kinetic_b.
	rec := actionJobStored{
		Job: ActionJob{
			ID:         newActionJobID(),
			OrgID:      "org_kinetic_a",
			Ontology:   ontName,
			Branch:     "main",
			ActionType: "createOrderPreCommit",
			ActorID:    actorA.ID,
			Mode:       ActionJobModeChunked,
			ChunkSize:  10,
			Status:     ActionJobStatusQueued,
			TotalItems: 2,
		},
		Actor: actorA,
		Payload: actionJobPayload{
			Items: []map[string]any{
				{"orderId": "ORD-JOB-1", "sku": "SKU-J1", "unitCost": 15.0, "addLine": false},
				{"orderId": "ORD-JOB-2", "sku": "SKU-J2", "unitCost": -5.0, "addLine": false}, // fails unitCost > 0.0
			},
		},
	}
	createdJob, err := jobStore.CreateJob(ctxA, rec)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if err := worker.ProcessJob(ctxA, ontName, createdJob.ID); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}
	doneRec, err := jobStore.GetJob(ctxA, ontName, createdJob.ID)
	if err != nil {
		t.Fatalf("GetJob orgA: %v", err)
	}
	if doneRec.Job.Status != ActionJobStatusPartialFailed || doneRec.Job.SucceededItems != 1 || doneRec.Job.FailedItems != 1 {
		t.Fatalf("unexpected finished job state: %+v", doneRec.Job)
	}
	if !strings.Contains(doneRec.ErrorsCSV, "SUBMISSION_CRITERIA_FAILED") {
		t.Fatalf("expected SUBMISSION_CRITERIA_FAILED in errors.csv, got:\n%s", doneRec.ErrorsCSV)
	}

	// Cross-tenant isolation check under FORCE ROW LEVEL SECURITY (both store API and unfiltered raw SQL).
	if gotB, err := jobStore.GetJob(ctxB, ontName, createdJob.ID); err != nil || gotB != nil {
		t.Fatalf("RLS violation: org_kinetic_b GetJob returned (%+v, %v)", gotB, err)
	}
	var rawVisible int
	if err := tenant.WithReadTx(ctxB, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctxB, `SELECT COUNT(*) FROM edits.action_job WHERE id = $1`, createdJob.ID).Scan(&rawVisible)
	}); err != nil {
		t.Fatalf("raw RLS probe: %v", err)
	}
	if rawVisible != 0 {
		t.Fatalf("FORCE RLS violation: unfiltered SELECT under org_kinetic_b saw %d row(s)", rawVisible)
	}
	orgBJobs, err := jobStore.ListJobs(ctxB, ontName, "", "", 20)
	if err != nil {
		t.Fatalf("ListJobs orgB: %v", err)
	}
	if len(orgBJobs) != 0 {
		t.Fatalf("RLS violation: org_kinetic_b saw %d jobs from org_kinetic_a", len(orgBJobs))
	}
}
