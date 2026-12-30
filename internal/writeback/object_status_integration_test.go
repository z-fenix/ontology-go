//go:build integration

package writeback_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/authz"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/writeback"
)

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s staticOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type scriptedTargetOpener struct {
	deliverFn func(ctx context.Context, ev writeback.DeliveryEvent) error
}

type scriptedTarget struct {
	deliverFn func(ctx context.Context, ev writeback.DeliveryEvent) error
}

func (o *scriptedTargetOpener) Open(_ context.Context, _ *spec.CompiledOntology, _ *spec.WritebackSink) (writeback.Target, error) {
	return &scriptedTarget{deliverFn: o.deliverFn}, nil
}

func (t *scriptedTarget) Deliver(ctx context.Context, ev writeback.DeliveryEvent) error {
	return t.deliverFn(ctx, ev)
}

func (t *scriptedTarget) Close() {}

func TestObjectWritebackStatusLifecycleScenarioIsolationAndStrictRLSIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	files, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: wb_status_it
  displayName: Writeback Status Integration
`)},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: erpHook
    method: POST
    url: https://erp.example.test/orders
    auth: { type: none }
    timeoutMs: 2000
    retry: { max: 1, backoff: fixed }
`)},
		"object-types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Order
    displayName: Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string }
`)},
		"action-types.yaml": {Data: []byte(`
actionTypes:
  - apiName: createOrder
    displayName: Create Order
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, required: true }
    rules:
      - createObject:
          objectType: Order
          set:
            id: "{{id}}"
            title: "{{title}}"
            status: "{{status}}"
`)},
		"sinks.yaml": {Data: []byte(`
writebackSinks:
  - apiName: erpSync
    objectType: Order
    webhook: erpHook
    operations: [CREATE, MODIFY, DELETE]
`)},
	}, ".")
	ont, more := spec.Compile(files)
	if diags = append(diags, more...); diags.HasErrors(false) {
		t.Fatalf("compile failed: %v", diags)
	}

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range append([]string{
		`DROP SCHEMA IF EXISTS obj CASCADE`,
		`DELETE FROM edits.object_writeback_status`,
		`DELETE FROM edits.writeback_dlq`,
		`DELETE FROM edits.writeback_sink_cursor`,
		`DELETE FROM edits.outbox`,
		`DELETE FROM edits.object_edit`,
		`DELETE FROM edits.side_effect_run`,
		`DELETE FROM edits.action_run`,
		`DELETE FROM edits.scenario_action`,
		`DELETE FROM edits.scenario_object_overlay`,
		`DELETE FROM edits.scenario`,
	}, ddl...) {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}

	orgA := "org-wb-a"
	orgB := "org-wb-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)
	store := objstore.New(pool)
	scStore := &objstore.PGScenarioStore{DB: pool}
	actEng := &action.Engine{
		Ontologies: staticOntSource{ont},
		Objects:    store,
		Authz:      authz.AllowAll{},
		Committer:  action.NewPGCommitter(pool, store),
		Scenarios:  scStore,
	}

	var mode atomic.Int32 // 0 = succeed, 1 = permanent error -> DLQ
	opener := &scriptedTargetOpener{
		deliverFn: func(_ context.Context, ev writeback.DeliveryEvent) error {
			if mode.Load() == 1 {
				return errors.New("ERP 422 invalid tax code")
			}
			return nil
		},
	}
	wbEng := &writeback.Engine{
		Pool:       pool,
		Store:      store,
		Targets:    opener,
		MaxRetries: 1,
		SettleWait: 50 * time.Millisecond,
	}
	// Prime cursor before mainline actions so subsequent outbox rows are processed.
	if _, err := wbEng.ProcessOnce(ctxA, ont); err != nil {
		t.Fatalf("prime cursor: %v", err)
	}

	// 1. Mainline action commit atomically records PENDING in edits.object_writeback_status.
	actorA := action.Actor{ID: "alice", OrgID: orgA, Kind: action.ActorUser, Roles: []string{"role-org-admin"}}
	if _, err := actEng.Apply(ctxA, action.ApplyRequest{
		ActionType: "createOrder",
		Parameters: map[string]any{"id": "ORD-1", "title": "Engine Bolts", "status": "OPEN"},
		Actor:      actorA,
	}); err != nil {
		t.Fatalf("createOrder ORD-1: %v", err)
	}

	wbStatusStore := query.NewPGWritebackStatusStore(pool)
	got, err := wbStatusStore.ListObjectWritebackStatus(ctxA, ont.APIName, "Order", []string{"ORD-1"})
	if err != nil {
		t.Fatalf("list pending status: %v", err)
	}
	if len(got["ORD-1"]) != 1 || got["ORD-1"][0].Status != writeback.StatusPending {
		t.Fatalf("expected PENDING after mainline commit, got %+v", got["ORD-1"])
	}

	// Cross-tenant strict RLS: orgB sees zero rows for ORD-1.
	gotB, err := wbStatusStore.ListObjectWritebackStatus(ctxB, ont.APIName, "Order", []string{"ORD-1"})
	if err != nil {
		t.Fatalf("list cross-tenant: %v", err)
	}
	if len(gotB["ORD-1"]) != 0 {
		t.Fatalf("strict RLS violation: orgB saw %+v", gotB["ORD-1"])
	}

	// 2. CoW Scenario edit must NEVER touch edits.object_writeback_status.
	scMeta, err := scStore.CreateScenario(ctxA, objstore.ScenarioMeta{
		Ontology:        ont.APIName,
		BaseOntologyVer: ont.Version,
		Name:            "Draft Scenario",
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatalf("create scenario: %v", err)
	}
	if _, err := actEng.Apply(ctxA, action.ApplyRequest{
		ActionType: "createOrder",
		Parameters: map[string]any{"id": "ORD-SCENARIO", "title": "Simulated Order", "status": "DRAFT"},
		ScenarioID: scMeta.ScenarioID,
		Actor:      actorA,
	}); err != nil {
		t.Fatalf("stage scenario order: %v", err)
	}
	gotSc, err := wbStatusStore.ListObjectWritebackStatus(ctxA, ont.APIName, "Order", []string{"ORD-SCENARIO"})
	if err != nil {
		t.Fatalf("list scenario order status: %v", err)
	}
	if len(gotSc["ORD-SCENARIO"]) != 0 {
		t.Fatalf("scenario staging polluted mainline writeback status: %+v", gotSc["ORD-SCENARIO"])
	}

	// 3. ProcessOnce succeeds -> PENDING transitions to SYNCED with last_delivered_at set.
	if _, err := wbEng.ProcessOnce(ctxA, ont); err != nil {
		t.Fatalf("process synced: %v", err)
	}
	got, err = wbStatusStore.ListObjectWritebackStatus(ctxA, ont.APIName, "Order", []string{"ORD-1"})
	if err != nil {
		t.Fatalf("list synced status: %v", err)
	}
	if len(got["ORD-1"]) != 1 || got["ORD-1"][0].Status != writeback.StatusSynced || got["ORD-1"][0].LastDeliveredAt == nil {
		t.Fatalf("expected SYNCED with lastDeliveredAt, got %+v", got["ORD-1"])
	}

	// 4. Rejecting target -> FAILED_DLQ, then ReplayDLQ -> SYNCED, then another FAILED_DLQ -> DiscardDLQ -> DISCARDED.
	mode.Store(1)
	if _, err := actEng.Apply(ctxA, action.ApplyRequest{
		ActionType: "createOrder",
		Parameters: map[string]any{"id": "ORD-2", "title": "Bad Tax Order", "status": "OPEN"},
		Actor:      actorA,
	}); err != nil {
		t.Fatalf("createOrder ORD-2: %v", err)
	}
	if _, err := actEng.Apply(ctxA, action.ApplyRequest{
		ActionType: "createOrder",
		Parameters: map[string]any{"id": "ORD-3", "title": "Discardable Order", "status": "OPEN"},
		Actor:      actorA,
	}); err != nil {
		t.Fatalf("createOrder ORD-3: %v", err)
	}
	if _, err := wbEng.ProcessOnce(ctxA, ont); err != nil {
		t.Fatalf("process failed dlq: %v", err)
	}
	got, err = wbStatusStore.ListObjectWritebackStatus(ctxA, ont.APIName, "Order", []string{"ORD-2", "ORD-3"})
	if err != nil {
		t.Fatalf("list dlq status: %v", err)
	}
	if got["ORD-2"][0].Status != writeback.StatusFailedDLQ || got["ORD-2"][0].LastError == "" {
		t.Fatalf("expected ORD-2 FAILED_DLQ with lastError, got %+v", got["ORD-2"])
	}
	if got["ORD-3"][0].Status != writeback.StatusFailedDLQ {
		t.Fatalf("expected ORD-3 FAILED_DLQ, got %+v", got["ORD-3"])
	}

	// Query HTTP endpoint strips lastError for non-admin while returning FAILED_DLQ.
	qSvc := &query.Service{
		Ontologies:      staticOntSource{ont},
		Store:           store,
		Authz:           authz.AllowAll{},
		WritebackStatus: wbStatusStore,
	}
	opStatus, _, err := qSvc.GetObjectWritebackStatus(ctxA, query.Caller{ID: "bob", OrgID: orgA, Kind: "USER"}, nil, "Order", "ORD-2")
	if err != nil {
		t.Fatalf("operator get writeback status: %v", err)
	}
	if opStatus.OverallStatus != query.WritebackStatusFailedDLQ || opStatus.Sinks[0].LastError != "" {
		t.Fatalf("expected operator lastError stripped, got %+v", opStatus)
	}

	dlqRows, err := wbEng.ListDLQ(ctxA, ont.APIName, "PENDING", 20)
	if err != nil || len(dlqRows) < 2 {
		t.Fatalf("list dlq: rows=%d err=%v", len(dlqRows), err)
	}
	var dlqOrd2, dlqOrd3 string
	for _, d := range dlqRows {
		if d.PK == "ORD-2" {
			dlqOrd2 = d.ID
		}
		if d.PK == "ORD-3" {
			dlqOrd3 = d.ID
		}
	}

	// Replay ORD-2 with succeeding target -> SYNCED
	mode.Store(0)
	if _, err := wbEng.ReplayDLQ(ctxA, ont, dlqOrd2); err != nil {
		t.Fatalf("replay ORD-2: %v", err)
	}
	// Discard ORD-3 -> DISCARDED
	if err := wbEng.DiscardDLQ(ctxA, ont.APIName, dlqOrd3); err != nil {
		t.Fatalf("discard ORD-3: %v", err)
	}

	got, err = wbStatusStore.ListObjectWritebackStatus(ctxA, ont.APIName, "Order", []string{"ORD-2", "ORD-3"})
	if err != nil {
		t.Fatalf("list final statuses: %v", err)
	}
	if got["ORD-2"][0].Status != writeback.StatusSynced || got["ORD-2"][0].LastError != "" {
		t.Fatalf("expected ORD-2 SYNCED after replay, got %+v", got["ORD-2"])
	}
	if got["ORD-3"][0].Status != writeback.StatusDiscarded {
		t.Fatalf("expected ORD-3 DISCARDED after discard, got %+v", got["ORD-3"])
	}

	// Sanity check raw pgx query works under strict RLS read tx too.
	var total int64
	if err := tenant.WithReadTx(ctxA, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctxA, `SELECT count(*) FROM edits.object_writeback_status WHERE ontology = $1`, ont.APIName).Scan(&total)
	}); err != nil || total != 3 {
		t.Fatalf("expected 3 rows under orgA RLS tx, got total=%d err=%v", total, err)
	}
	_ = httptest.NewRecorder
	_ = http.StatusOK
}
