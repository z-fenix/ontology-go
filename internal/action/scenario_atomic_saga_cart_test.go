package action

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

func testBatchSagaOntology(t *testing.T, ontName, wb1URL, wb1CompURL, wb2URL string) *spec.CompiledOntology {
	t.Helper()
	if ontName == "" {
		ontName = "ops_batch"
	}
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: " + ontName + "\n  displayName: Ops Batch\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string }
    healthChecks:
      crossObjectInvariants:
        - name: order_requires_line
          kind: LINK_CARDINALITY
          link: lines
          minCount: 1
          severity: CRITICAL
  - apiName: OrderLine
    primaryKey: lineId
    titleProperty: lineId
    properties:
      lineId: { type: string, required: true }
      orderId: { type: string, required: true }
      sku: { type: string, required: true }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: orderHasLines
    from: { objectType: Order, apiName: lines, cardinality: MANY }
    to: { objectType: OrderLine, apiName: order, cardinality: ONE }
    foreignKey:
      on: OrderLine
      property: orderId
`)},
		"webhooks.yaml": {Data: []byte(fmt.Sprintf(`webhooks:
  - name: erpCreateOrder
    method: POST
    url: %q
    auth: { type: none }
    body:
      orderId: "{{orderId}}"
    timeoutMs: 3000
    retry: { max: 1 }
    compensate:
      method: POST
      url: %q
      body:
        compensateOrderId: "{{orderId}}"
  - name: erpCreateLine
    method: POST
    url: %q
    auth: { type: none }
    body:
      lineId: "{{lineId}}"
      orderId: "{{orderId}}"
    timeoutMs: 3000
    retry: { max: 1 }
`, wb1URL, wb1CompURL, wb2URL))},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: createOrder
    parameters:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
    rules:
      - createObject:
          objectType: Order
          primaryKey: "{{orderId}}"
          set:
            orderId: "{{orderId}}"
            title: "{{title}}"
            status: OPEN
  - apiName: addLine
    parameters:
      lineId: { type: string, required: true }
      orderId: { type: objectRef<Order>, required: true }
      sku: { type: string, required: true }
    rules:
      - createObject:
          objectType: OrderLine
          primaryKey: "{{lineId}}"
          set:
            lineId: "{{lineId}}"
            orderId: "{{orderId.orderId}}"
            sku: "{{sku}}"
  - apiName: createOrderWB
    parameters:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
    rules:
      - createObject:
          objectType: Order
          primaryKey: "{{orderId}}"
          set:
            orderId: "{{orderId}}"
            title: "{{title}}"
            status: OPEN
    sideEffects:
      - { webhook: erpCreateOrder, mode: WRITEBACK }
  - apiName: addLineWB
    parameters:
      lineId: { type: string, required: true }
      orderId: { type: objectRef<Order>, required: true }
      sku: { type: string, required: true }
    rules:
      - createObject:
          objectType: OrderLine
          primaryKey: "{{lineId}}"
          set:
            lineId: "{{lineId}}"
            orderId: "{{orderId.orderId}}"
            sku: "{{sku}}"
    sideEffects:
      - { webhook: erpCreateLine, mode: WRITEBACK }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load batch saga ontology: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile batch saga ontology: %v", cd)
	}
	ont.Version = 1
	return ont
}

type memSagaBatchCommitter struct {
	mu         sync.Mutex
	store      *fakeObjects
	steps      map[string][]BatchWritebackStep
	wbStatuses map[string]string // objectType:pk:sinkName -> status
	nextID     int64
}

func newMemSagaBatchCommitter(st *fakeObjects) *memSagaBatchCommitter {
	return &memSagaBatchCommitter{
		store:      st,
		steps:      map[string][]BatchWritebackStep{},
		wbStatuses: map[string]string{},
	}
}

func (m *memSagaBatchCommitter) FindByIdempotency(context.Context, string, string, string) (*PriorRun, error) {
	return nil, nil
}
func (m *memSagaBatchCommitter) Reserve(context.Context, *CommitInput) error { return nil }
func (m *memSagaBatchCommitter) MarkRun(context.Context, string, string, string, string) error {
	return nil
}
func (m *memSagaBatchCommitter) GetRun(context.Context, string) (*RunRecord, error) { return nil, nil }
func (m *memSagaBatchCommitter) Commit(_ context.Context, in *CommitInput) (*ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applyEditsLocked(in.Edits)
	res := *in.Result
	res.ActionRID = in.ActionRID
	res.Status = StatusCommitted
	return &res, nil
}

func (m *memSagaBatchCommitter) CommitBatch(_ context.Context, inputs []*CommitInput) ([]*ApplyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*ApplyResult, 0, len(inputs))
	for _, in := range inputs {
		m.applyEditsLocked(in.Edits)
		touched := touchedObjectRefsForEdits(in.Edits)
		for _, ef := range in.Effects {
			if ef.Mode == ModeWriteback && in.BatchID != "" {
				m.nextID++
				m.steps[in.BatchID] = append(m.steps[in.BatchID], BatchWritebackStep{
					ID:             m.nextID,
					OrgID:          in.Actor.OrgID,
					Ontology:       in.Ontology.APIName,
					ActionRID:      in.ActionRID,
					BatchID:        in.BatchID,
					BatchStepIndex: in.BatchStepIndex,
					Kind:           ef.Kind,
					Name:           ef.Name,
					Status:         "PENDING",
					Request:        ef.Request,
					Compensate:     ef.Compensate,
					TouchedObjects: touched,
				})
				for _, ref := range touched {
					m.wbStatuses[ref.Type+":"+ref.PK+":"+webhookSinkName(ef.Name)] = "PENDING"
				}
			}
		}
		res := *in.Result
		res.ActionRID = in.ActionRID
		res.BatchID = in.BatchID
		res.Status = StatusCommitted
		out = append(out, &res)
	}
	return out, nil
}

func (m *memSagaBatchCommitter) applyEditsLocked(edits []objstore.Edit) {
	for _, ed := range edits {
		switch ed.Op {
		case objstore.OpCreate:
			props := clonePropMap(ed.Changes)
			if ed.Ref.Type == "Order" {
				props["orderId"] = ed.Ref.PK
			} else if ed.Ref.Type == "OrderLine" {
				props["lineId"] = ed.Ref.PK
			}
			m.store.objs[ed.Ref] = &objstore.Object{Ref: ed.Ref, Version: 1, Props: props}
		case objstore.OpModify:
			if o := m.store.objs[ed.Ref]; o != nil {
				for k, v := range ed.Changes {
					o.Props[k] = v
				}
				o.Version++
			}
		case objstore.OpDelete:
			delete(m.store.objs, ed.Ref)
		}
	}
}

func (m *memSagaBatchCommitter) LoadBatchWritebacks(_ context.Context, batchID string) ([]BatchWritebackStep, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.steps[batchID]
	out := make([]BatchWritebackStep, len(list))
	copy(out, list)
	return out, nil
}

func (m *memSagaBatchCommitter) MarkBatchWritebackStep(_ context.Context, step BatchWritebackStep, status, compStatus string, attempt int, _ *webhook.Response, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.steps[step.BatchID]
	for i := range list {
		if list[i].ID == step.ID {
			list[i].Status = status
			if compStatus != "" {
				list[i].CompensationStatus = compStatus
			}
			list[i].Attempt = attempt
		}
	}
	return nil
}

func (m *memSagaBatchCommitter) RecordBatchCompensation(context.Context, BatchWritebackStep, string, int, *webhook.Response, string) error {
	return nil
}

func (m *memSagaBatchCommitter) UpsertWebhookWritebackStatus(_ context.Context, _, _, sinkName string, touched []RefJSON, status, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ref := range touched {
		m.wbStatuses[ref.Type+":"+ref.PK+":"+sinkName] = status
	}
	return nil
}

func TestScenarioAtomicBatchRollbackAndCrossObjectInvariantGate(t *testing.T) {
	ont := testBatchSagaOntology(t, "ops_batch", "http://unused", "http://unused", "http://unused")
	st := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	scStore := objstore.NewMemScenarioStore()
	comm := newMemSagaBatchCommitter(st)
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    st,
		Authz:      authz.AllowAll{},
		Committer:  comm,
		Scenarios:  scStore,
	}
	actor := Actor{ID: "alice", OrgID: "default", Kind: ActorUser}
	ctx := tenant.WithOrg(context.Background(), "default")

	sc, err := eng.CreateScenario(ctx, actor, CreateScenarioRequest{Name: "Atomic Rollback Plan"})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}

	// 1. Failing second step in Scenario atomic batch must roll back step 1 completely (0 steps persisted).
	_, err = eng.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "createOrder", StepID: "ord", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"orderId": "ORD-FAIL", "title": "Should Roll Back"}},
		{ActionType: "addLine", StepID: "ln", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"lineId": "LN-FAIL", "orderId": "{{$batch.ord}}"}}, // missing required sku!
	})
	if err == nil {
		t.Fatalf("expected error on missing sku in step 2")
	}
	rec, err := scStore.GetScenario(ctx, ont.APIName, sc.ScenarioID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Actions) != 0 || len(rec.Overlay.Objects["Order"]) != 0 {
		t.Fatalf("expected 0 persisted actions/overlays after failed atomic scenario batch, got actions=%d overlays=%+v", len(rec.Actions), rec.Overlay.Objects)
	}

	// 2. Stage only an Order (without OrderLine) -> violates CRITICAL HC006 invariant `order_requires_line`.
	_, err = eng.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "createOrder", StepID: "ord", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"orderId": "ORD-1", "title": "Valve Purchase"}},
	})
	if err != nil {
		t.Fatalf("stage order atomically: %v", err)
	}
	invRes, err := eng.ValidateScenarioInvariants(ctx, ont.APIName, sc.ScenarioID, actor)
	if err != nil {
		t.Fatalf("ValidateScenarioInvariants: %v", err)
	}
	if invRes.Valid || invRes.CriticalViolations != 1 || invRes.Checks[0].ViolationCount != 1 {
		t.Fatalf("expected 1 critical invariant violation, got %+v", invRes)
	}

	// Attempting CommitScenario MUST fail with 422 SCENARIO_INVARIANT_VIOLATED.
	_, err = eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, actor)
	ae := apperr.As(err)
	if err == nil || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "SCENARIO_INVARIANT_VIOLATED" {
		t.Fatalf("expected 422 SCENARIO_INVARIANT_VIOLATED, got err=%v", err)
	}

	// 3. Stage the missing OrderLine referencing existing scenario Order -> invariant passes and CommitScenario succeeds!
	_, err = eng.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "addLine", StepID: "ln1", ScenarioID: sc.ScenarioID, Actor: actor, Parameters: map[string]any{"lineId": "LN-1", "orderId": "ORD-1", "sku": "SKU-V1"}},
	})
	if err != nil {
		t.Fatalf("stage line atomically: %v", err)
	}
	invAfter, err := eng.ValidateScenarioInvariants(ctx, ont.APIName, sc.ScenarioID, actor)
	if err != nil || !invAfter.Valid || invAfter.CriticalViolations != 0 {
		t.Fatalf("expected valid invariants after adding line, got res=%+v err=%v", invAfter, err)
	}
	commitRes, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, actor)
	if err != nil || commitRes.Scenario.Status != objstore.ScenarioCommitted {
		t.Fatalf("expected CommitScenario to succeed, got res=%+v err=%v", commitRes, err)
	}
	if st.objs[objstore.ObjectRef{Type: "Order", PK: "ORD-1"}] == nil || st.objs[objstore.ObjectRef{Type: "OrderLine", PK: "LN-1"}] == nil {
		t.Fatalf("expected baseline Order and OrderLine committed, got %+v", st.objs)
	}
}

func TestAtomicBatchWritebackOutboxSagaAndReverseCompensation(t *testing.T) {
	var callOrder []string
	var failStep2 bool
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		callOrder = append(callOrder, r.URL.Path)
		shouldFail := failStep2 && r.URL.Path == "/wb2"
		mu.Unlock()
		if shouldFail {
			http.Error(w, "downstream rejected permanently", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	ont := testBatchSagaOntology(t, "ops_batch", srv.URL+"/wb1", srv.URL+"/wb1-compensate", srv.URL+"/wb2")
	st := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	comm := newMemSagaBatchCommitter(st)
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    st,
		Authz:      authz.AllowAll{},
		Committer:  comm,
		Webhooks:   webhook.NewExecutor(nil, []string{"127.0.0.1", "localhost"}),
	}
	actor := Actor{ID: "alice", OrgID: "default", Kind: ActorUser}
	ctx := tenant.WithOrg(context.Background(), "default")

	// Case A: Both WRITEBACK steps succeed in order -> both SYNCED.
	failStep2 = false
	resA, err := eng.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "createOrderWB", StepID: "ord", Actor: actor, Parameters: map[string]any{"orderId": "ORD-OK", "title": "Happy Saga"}},
		{ActionType: "addLineWB", StepID: "ln", Actor: actor, Parameters: map[string]any{"lineId": "LN-OK", "orderId": "{{$batch.ord}}", "sku": "SKU-1"}},
	})
	if err != nil {
		t.Fatalf("happy atomic batch writeback failed: %v", err)
	}
	if len(resA) != 2 || resA[0].BatchID == "" || resA[0].BatchID != resA[1].BatchID {
		t.Fatalf("expected shared batchId across steps, got %+v", resA)
	}
	if comm.wbStatuses["Order:ORD-OK:webhook:erpCreateOrder"] != "SYNCED" || comm.wbStatuses["OrderLine:LN-OK:webhook:erpCreateLine"] != "SYNCED" {
		t.Fatalf("expected both SYNCED, got %+v", comm.wbStatuses)
	}

	// Case B: Step 2 permanently fails -> Step 1 compensationWebhook executes in reverse, statuses become COMPENSATED & FAILED.
	callOrder = nil
	failStep2 = true
	resB, err := eng.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "createOrderWB", StepID: "ord", Actor: actor, Parameters: map[string]any{"orderId": "ORD-COMP", "title": "Compensated Saga"}},
		{ActionType: "addLineWB", StepID: "ln", Actor: actor, Parameters: map[string]any{"lineId": "LN-COMP", "orderId": "{{$batch.ord}}", "sku": "SKU-2"}},
	})
	if err != nil {
		t.Fatalf("expected DB commit to succeed before post-commit outbox saga runs, got %v", err)
	}
	if got := strings.Join(callOrder, ","); got != "/wb1,/wb2,/wb1-compensate" {
		t.Fatalf("expected ordered delivery then reverse compensation [/wb1,/wb2,/wb1-compensate], got [%s]", got)
	}
	if comm.wbStatuses["Order:ORD-COMP:webhook:erpCreateOrder"] != "COMPENSATED" {
		t.Fatalf("expected step 1 status COMPENSATED, got %+v", comm.wbStatuses)
	}
	if comm.wbStatuses["OrderLine:LN-COMP:webhook:erpCreateLine"] != "FAILED" {
		t.Fatalf("expected step 2 status FAILED, got %+v", comm.wbStatuses)
	}
	stepsB, _ := comm.LoadBatchWritebacks(ctx, resB[0].BatchID)
	if len(stepsB) != 2 || stepsB[0].Status != "COMPENSATED" || stepsB[0].CompensationStatus != "SUCCEEDED" || stepsB[1].Status != "FAILED" {
		t.Fatalf("unexpected saga step states: %+v", stepsB)
	}
}

func TestStreamingImportCSVAndXLSXOver10kRowsAndDiagnosticStripping(t *testing.T) {
	ont := testBatchSagaOntology(t, "ops_batch", "http://unused", "http://unused", "http://unused")
	st := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	scStore := objstore.NewMemScenarioStore()
	comm := newMemSagaBatchCommitter(st)
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    st,
		Authz:      authz.AllowAll{},
		Committer:  comm,
		Scenarios:  scStore,
	}
	jobStore := newMemActionJobStore()
	worker := NewActionJobWorker(eng, jobStore)
	h := &Handler{
		Engine:    eng,
		Committer: comm,
		Ontology:  ont.APIName,
		Identity:  HeaderIdentity,
		JobStore:  jobStore,
		JobWorker: worker,
	}

	// Build a 10,050-row CSV (exceeding sync 10,000 cap) containing a diagnostic column from a prior error export
	// AND 1 invalid row (missing required title) to verify re-uploadable errors.csv formatting.
	var csvBuf bytes.Buffer
	csvBuf.WriteString("orderId,title,_row_number,_error_code,_error_message\n")
	for i := 1; i <= 10049; i++ {
		fmt.Fprintf(&csvBuf, "ORD-%d,Title %d,%d,OLD_ERR,old\n", i, i, i+1)
	}
	csvBuf.WriteString("ORD-BAD,,10051,OLD_ERR,old\n")

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("chunkSize", "500")
	fw, _ := mw.CreateFormFile("file", "orders_10050.csv")
	_, _ = fw.Write(csvBuf.Bytes())
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/ops_batch/actions/createOrder/import/jobs", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Onto-Purpose", "MAINTENANCE_OPS")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for 10,050-row streaming CSV import, got %d body=%s", rec.Code, rec.Body.String())
	}
	var job ActionJob
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.TotalItems != 10050 || job.ChunkSize != 500 || job.SourceFormat != "csv" || job.ImportFilename != "orders_10050.csv" {
		t.Fatalf("unexpected import job metadata: %+v", job)
	}

	// Wait for background worker to finish processing 10,050 rows in 500-row chunks (allow headroom under -race).
	deadline := time.Now().Add(60 * time.Second)
	var finalJob *actionJobStored
	for time.Now().Before(deadline) {
		js, _ := jobStore.GetJob(context.Background(), ont.APIName, job.ID)
		if js != nil && (js.Job.Status == ActionJobStatusSucceeded || js.Job.Status == ActionJobStatusPartialFailed || js.Job.Status == ActionJobStatusFailed) {
			finalJob = js
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalJob == nil {
		t.Fatalf("timed out waiting for 10,050-row import job to finish")
	}
	if finalJob.Job.Status != ActionJobStatusPartialFailed || finalJob.Job.SucceededItems != 10049 || finalJob.Job.FailedItems != 1 {
		t.Fatalf("unexpected final job counters: %+v", finalJob.Job)
	}
	if !strings.HasPrefix(finalJob.ErrorsCSV, "orderId,title,_row_number,_error_code,_error_message\n") || !strings.Contains(finalJob.ErrorsCSV, "ORD-BAD,,10051,") {
		t.Fatalf("expected re-uploadable errors.csv with original headers + diagnostic cols, got: %q", finalJob.ErrorsCSV)
	}

	// Verify XLSX streaming via excelize.Rows cursor also works cleanly with X-Onto-Scenario.
	sc, _ := eng.CreateScenario(tenant.WithOrg(context.Background(), "default"), Actor{ID: "alice", OrgID: "default", Kind: ActorUser}, CreateScenarioRequest{Name: "XLSX Import"})
	xl := excelize.NewFile()
	_ = xl.SetSheetRow("Sheet1", "A1", &[]any{"orderId", "title"})
	_ = xl.SetSheetRow("Sheet1", "A2", &[]any{"XL-1", "Excel Row 1"})
	_ = xl.SetSheetRow("Sheet1", "A3", &[]any{"XL-2", "Excel Row 2"})
	xlBytes, err := xl.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	var xlBody bytes.Buffer
	mw2 := multipart.NewWriter(&xlBody)
	fw2, _ := mw2.CreateFormFile("file", "orders.xlsx")
	_, _ = fw2.Write(xlBytes.Bytes())
	_ = mw2.Close()

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/ops_batch/actions/createOrder/import/jobs", &xlBody)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	req2.Header.Set("X-Actor", "alice")
	req2.Header.Set(ScenarioHeader, sc.ScenarioID)
	rec2 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for XLSX streaming import, got %d body=%s", rec2.Code, rec2.Body.String())
	}
	var xlJob ActionJob
	_ = json.Unmarshal(rec2.Body.Bytes(), &xlJob)
	if xlJob.SourceFormat != "xlsx" || xlJob.ScenarioID != sc.ScenarioID || xlJob.TotalItems != 2 {
		t.Fatalf("unexpected XLSX job metadata: %+v", xlJob)
	}
}

func TestCollaborativeWorkshopActionCartLockingAndSubmitterPreflight(t *testing.T) {
	ont := testBatchSagaOntology(t, "ops_batch", "http://unused", "http://unused", "http://unused")
	ont.ObjectTypes["Order"].Markings = []string{"COMPARTMENT:OPS"}
	st := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	scStore := objstore.NewMemScenarioStore()
	comm := newMemSagaBatchCommitter(st)
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    st,
		Authz:      authz.AllowAll{},
		Committer:  comm,
		Scenarios:  scStore,
	}
	cartStore := NewMemWorkshopCartStore()
	h := &Handler{
		Engine:    eng,
		Committer: comm,
		Ontology:  ont.APIName,
		Identity:  HeaderIdentity,
		CartStore: cartStore,
	}

	// 1. Alice saves cart with Bob as collaborator -> version 1.
	putBody := `{"collaborators":["bob"],"items":[{"id":"i1","actionType":"createOrder","parameters":{"orderId":"CART-1","title":"Shared Plan"}}]}`
	req1 := httptest.NewRequest(http.MethodPut, "/api/v1/ontologies/ops_batch/workshop-apps/opsApp/cart", strings.NewReader(putBody))
	req1.Header.Set("X-Actor", "alice")
	req1.Header.Set("X-Actor-Markings", "COMPARTMENT:OPS")
	rec1 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("alice PUT cart: %d %s", rec1.Code, rec1.Body.String())
	}
	var resp1 workshopCartResponse
	_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
	if resp1.Cart.Version != 1 || len(resp1.Cart.Collaborators) != 1 || resp1.Cart.Collaborators[0] != "bob" {
		t.Fatalf("unexpected cart v1: %+v", resp1.Cart)
	}

	// 2. Bob edits Alice's shared cart with expectedVersion=1 -> version 2.
	bobPut := fmt.Sprintf(`{"cartId":%q,"expectedVersion":1,"items":[{"id":"i1","actionType":"createOrder","parameters":{"orderId":"CART-1","title":"Shared Plan"}},{"id":"i2","actionType":"createOrder","parameters":{"orderId":"CART-2","title":"Bob Added"}}]}`, resp1.Cart.ID)
	req2 := httptest.NewRequest(http.MethodPut, "/api/v1/ontologies/ops_batch/workshop-apps/opsApp/cart", strings.NewReader(bobPut))
	req2.Header.Set("X-Actor", "bob")
	rec2 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("bob PUT cart: %d %s", rec2.Code, rec2.Body.String())
	}

	// 3. Stale save by Alice with expectedVersion=1 MUST return 409 CART_VERSION_CONFLICT.
	stalePut := fmt.Sprintf(`{"cartId":%q,"expectedVersion":1,"items":[]}`, resp1.Cart.ID)
	req3 := httptest.NewRequest(http.MethodPut, "/api/v1/ontologies/ops_batch/workshop-apps/opsApp/cart", strings.NewReader(stalePut))
	req3.Header.Set("X-Actor", "alice")
	rec3 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusConflict || !strings.Contains(rec3.Body.String(), "CART_VERSION_CONFLICT") {
		t.Fatalf("expected 409 CART_VERSION_CONFLICT, got %d %s", rec3.Code, rec3.Body.String())
	}

	// 4. Bob lacks COMPARTMENT:OPS marking -> POST /cart/submit MUST fail live ModeValidate preflight with 422 CART_PREFLIGHT_FAILED!
	bobSubmit := fmt.Sprintf(`{"cartId":%q,"expectedVersion":2}`, resp1.Cart.ID)
	req4 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/ops_batch/workshop-apps/opsApp/cart/submit", strings.NewReader(bobSubmit))
	req4.Header.Set("X-Actor", "bob")
	rec4 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusUnprocessableEntity || !strings.Contains(rec4.Body.String(), "CART_PREFLIGHT_FAILED") {
		t.Fatalf("expected 422 CART_PREFLIGHT_FAILED for unauthorized collaborator, got %d %s", rec4.Code, rec4.Body.String())
	}
	if len(st.objs) != 0 {
		t.Fatalf("zero objects should be committed after preflight failure")
	}

	// 5. Alice (with COMPARTMENT:OPS) submits into a new CoW Scenario atomically -> 200 OK and cart cleared!
	aliceSubmit := fmt.Sprintf(`{"cartId":%q,"expectedVersion":2,"createScenarioName":"Collaborative Cart Plan"}`, resp1.Cart.ID)
	req5 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/ops_batch/workshop-apps/opsApp/cart/submit", strings.NewReader(aliceSubmit))
	req5.Header.Set("X-Actor", "alice")
	req5.Header.Set("X-Actor-Markings", "COMPARTMENT:OPS")
	rec5 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK {
		t.Fatalf("alice submit cart to scenario: %d %s", rec5.Code, rec5.Body.String())
	}
	var submitOut map[string]any
	_ = json.Unmarshal(rec5.Body.Bytes(), &submitOut)
	if submitOut["atomic"] != true || fmt.Sprint(submitOut["scenarioId"]) == "" || submitOut["succeeded"] != float64(2) {
		t.Fatalf("unexpected cart submit output: %+v", submitOut)
	}
}
