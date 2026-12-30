package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

type kineticMemStore struct {
	*fakeObjects
	*fakeCommitter
}

func newKineticMemStore() *kineticMemStore {
	return &kineticMemStore{
		fakeObjects:   &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}},
		fakeCommitter: &fakeCommitter{},
	}
}

func (m *kineticMemStore) Commit(ctx context.Context, in *CommitInput) (*ApplyResult, error) {
	res, err := m.fakeCommitter.Commit(ctx, in)
	if err != nil {
		return nil, err
	}
	for _, ed := range in.Edits {
		switch ed.Op {
		case objstore.OpCreate:
			props := clonePropMap(ed.Changes)
			if ot := in.Ontology.ObjectTypes[ed.Ref.Type]; ot != nil {
				props[ot.PrimaryKey] = ed.Ref.PK
			}
			m.objs[ed.Ref] = &objstore.Object{
				Ref:      ed.Ref,
				Version:  1,
				Props:    props,
				Markings: append([]string(nil), ed.Markings...),
			}
		case objstore.OpModify:
			if cur := m.objs[ed.Ref]; cur != nil {
				cp := liveCopy(cur)
				for k, v := range ed.Changes {
					cp.Props[k] = v
				}
				cp.Version++
				m.objs[ed.Ref] = cp
			}
		case objstore.OpDelete:
			delete(m.objs, ed.Ref)
		}
	}
	return res, nil
}

type memActionJobStore struct {
	mu   sync.Mutex
	jobs map[string]*actionJobStored
}

func newMemActionJobStore() *memActionJobStore {
	return &memActionJobStore{jobs: map[string]*actionJobStored{}}
}

func (s *memActionJobStore) CreateJob(_ context.Context, rec actionJobStored) (*ActionJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Job.ID == "" {
		rec.Job.ID = newActionJobID()
	}
	now := time.Now().UTC()
	rec.Job.CreatedAt, rec.Job.UpdatedAt = now, now
	cp := rec
	s.jobs[rec.Job.ID] = &cp
	out := cp.Job
	return &out, nil
}

func (s *memActionJobStore) GetJob(_ context.Context, _, jobID string) (*actionJobStored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.jobs[jobID]
	if st == nil {
		return nil, nil
	}
	cp := *st
	return &cp, nil
}

func (s *memActionJobStore) ListJobs(_ context.Context, ont, actor, status string, _ int) ([]ActionJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ActionJob
	for _, st := range s.jobs {
		if ont != "" && st.Job.Ontology != ont {
			continue
		}
		if actor != "" && st.Job.ActorID != actor {
			continue
		}
		if status != "" && st.Job.Status != status {
			continue
		}
		out = append(out, st.Job)
	}
	return out, nil
}

func (s *memActionJobStore) RequestCancel(_ context.Context, _, jobID string) (*ActionJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.jobs[jobID]
	if st == nil {
		return nil, nil
	}
	st.Job.CancelRequested = true
	if st.Job.Status == ActionJobStatusQueued {
		st.Job.Status = ActionJobStatusCancelled
	}
	cp := st.Job
	return &cp, nil
}

func (s *memActionJobStore) ClaimJob(_ context.Context, _, jobID string, _ time.Duration) (*actionJobStored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.jobs[jobID]
	if st == nil || st.Job.Status != ActionJobStatusQueued {
		return nil, nil
	}
	st.Job.Status = ActionJobStatusRunning
	st.Claim = jobClaim{jobID: jobID, token: st.Claim.token + 1}
	st.Attempts++
	cp := *st
	return &cp, nil
}

func (s *memActionJobStore) RenewClaim(context.Context, jobClaim, time.Duration) error { return nil }

func (s *memActionJobStore) FixVersion(context.Context, jobClaim, int64) error { return nil }

func (s *memActionJobStore) Postpone(_ context.Context, claim jobClaim, status string, _ time.Duration, _ time.Time, summary string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[claim.jobID].Job.Status, s.jobs[claim.jobID].Job.ErrorSummary = status, summary
	return nil
}

func (s *memActionJobStore) UpdateProgress(_ context.Context, claim jobClaim, processed, succeeded, failed int, actionRIDs []string, errorsCSV string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.jobs[claim.jobID]
	st.Job.ProcessedItems = processed
	st.Job.SucceededItems = succeeded
	st.Job.FailedItems = failed
	st.Job.ActionRIDs = append([]string(nil), actionRIDs...)
	st.ErrorsCSV = errorsCSV
	return st.Job.CancelRequested, nil
}

func (s *memActionJobStore) FinishJob(_ context.Context, claim jobClaim, status string, processed, succeeded, failed int, actionRIDs []string, errorsCSV, errorSummary, notifID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.jobs[claim.jobID]
	st.Job.Status = status
	st.Job.ProcessedItems = processed
	st.Job.SucceededItems = succeeded
	st.Job.FailedItems = failed
	st.Job.ActionRIDs = append([]string(nil), actionRIDs...)
	st.ErrorsCSV = errorsCSV
	st.Job.ErrorSummary = errorSummary
	st.Job.NotificationID = notifID
	return nil
}

func (s *memActionJobStore) ListClaimableJobs(_ context.Context, _ int) ([]actionJobStored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []actionJobStored
	for _, st := range s.jobs {
		if st.Job.Status == ActionJobStatusQueued {
			out = append(out, *st)
		}
	}
	return out, nil
}

func compileKineticTestOntology(t *testing.T, webhookURL string) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: kinetic_unit
  displayName: Kinetic Unit
`)},
		"interfaces.yaml": {Data: []byte(`interfaceTypes:
  - apiName: Trackable
    properties:
      status: { type: string }
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Order
    primaryKey: id
    titleProperty: id
    implements: [Trackable]
    restrictedView:
      combine: ANY
      rules:
        - "region == actor.attributes.region"
        - "'global_admin' IN actor.groups"
    properties:
      id: { type: string, required: true }
      region: { type: string, required: true }
      erpOrderNo: { type: string }
      status: { type: string }
      unitCost:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          rules:
            - "'cost_auditor' IN actor.groups"
  - apiName: OrderLine
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      orderId: { type: string, required: true }
      sku: { type: string, required: true }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: orderLines
    from: { objectType: Order, apiName: lines, cardinality: MANY }
    to: { objectType: OrderLine, apiName: order, cardinality: ONE }
    foreignKey: { on: OrderLine, property: orderId }
`)},
		"webhooks.yaml": {Data: []byte(`webhooks:
  - name: erpReserve
    method: POST
    url: "` + webhookURL + `"
    auth: { type: none }
    body:
      orderId: "{{params.orderId}}"
      sku: "{{sku}}"
`)},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: createOrderPreCommit
    parameters:
      orderId: { type: string, required: true }
      region: { type: string, required: true }
      sku: { type: string, required: true }
      unitCost: { type: double, required: true }
      addLine: { type: boolean, default: true }
    sideEffects:
      - webhook: erpReserve
        webhookMode: PRE_COMMIT
        timeoutMs: 2500
        responseMapping:
          erpOrderNo: "$.data.orderId"
        sandboxMockResponse:
          erpOrderNo: "SIM-ERP-999"
    rules:
      - id: newOrder
        createObject:
          objectType: Order
          set:
            id: "{{orderId}}"
            region: "{{region}}"
            erpOrderNo: "{{webhookResponse.erpOrderNo}}"
            status: "OPEN"
            unitCost: "{{unitCost}}"
      - id: newLine
        when: "addLine == true"
        createObject:
          objectType: OrderLine
          set:
            id: "LN-{{orderId}}"
            orderId: "{{rules.newOrder}}"
            sku: "{{sku}}"
      - addLink:
          linkType: orderLines
          from: "{{rules.newOrder}}"
          to: "{{rules.newLine}}"
  - apiName: bulkCloseTrackables
    parameters:
      targets: { type: "objectSet<@Trackable>", required: true }
      newStatus: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{targets}}"
          set:
            status: "{{newStatus}}"
  - apiName: closeOneOrder
    parameters:
      order: { type: objectRef<Order>, required: true }
      newStatus: { type: string, required: true }
    submissionCriteria:
      - expr: "order.status == 'OPEN'"
        message: "order must be OPEN"
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: "{{newStatus}}"
`)},
	}
	files, d1 := spec.LoadFS(fs, "")
	ont, d2 := spec.Compile(files)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("compile errors: %s", append(d1, d2...))
	}
	ont.Version = 1
	return ont
}

func TestPreCommitConditionalRulesObjectSetReturnEditsAndAsyncJobs(t *testing.T) {
	var webhookCalls atomic.Int32
	failMode := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookCalls.Add(1)
		if r.Header.Get("Idempotency-Key") == "" {
			http.Error(w, "missing idempotency key", http.StatusBadRequest)
			return
		}
		if failMode.Load() {
			http.Error(w, "erp down", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"orderId": "ERP-LIVE-42"},
		})
	}))
	defer srv.Close()

	ont := compileKineticTestOntology(t, srv.URL)
	mem := newKineticMemStore()
	exec := webhook.NewExecutor(nil, []string{"127.0.0.1", "localhost"})
	scStore := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    mem,
		Authz:      authz.AllowAll{},
		Committer:  mem,
		Webhooks:   exec,
		Scenarios:  scStore,
	}

	cnUser := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Attributes: map[string]any{"region": "CN"}}
	ctx := context.Background()

	// 1. Live PRE_COMMIT succeeds, injects {{webhookResponse.erpOrderNo}}, creates Order + OrderLine via {{rules.newOrder}},
	//    and returnEdits: true masks unitCost (maskingPolicy) and records it in __redacted.
	res, err := eng.Apply(ctx, ApplyRequest{
		ActionType:     "createOrderPreCommit",
		IdempotencyKey: "k-pre-1",
		Parameters: map[string]any{
			"orderId":  "ORD-1",
			"region":   "CN",
			"sku":      "SKU-A",
			"unitCost": 88.5,
			"addLine":  true,
		},
		Actor:       cnUser,
		Mode:        ModeApply,
		ReturnEdits: true,
	})
	if err != nil {
		t.Fatalf("PRE_COMMIT apply failed: %v", err)
	}
	if webhookCalls.Load() != 1 {
		t.Fatalf("expected 1 webhook call, got %d", webhookCalls.Load())
	}
	if len(res.CreatedObjects) != 2 {
		t.Fatalf("expected 2 returned createdObjects (Order + OrderLine), got %+v", res.CreatedObjects)
	}
	var ordObj *ReturnedObject
	for i := range res.CreatedObjects {
		if res.CreatedObjects[i].Type == "Order" {
			ordObj = &res.CreatedObjects[i]
		}
	}
	if ordObj == nil || ordObj.Properties["erpOrderNo"] != "ERP-LIVE-42" {
		t.Fatalf("expected erpOrderNo='ERP-LIVE-42', got %+v", ordObj)
	}
	if ordObj.Properties["unitCost"] != nil || !slices.Contains(ordObj.Redacted, "unitCost") {
		t.Fatalf("expected unitCost masked+redacted for non-auditor bob, got val=%v red=%v", ordObj.Properties["unitCost"], ordObj.Redacted)
	}

	// 2. Conditional Rule.when == false skips OrderLine AND automatically skips dependent addLink;
	//    returnEdits hides EU order from CN user (HiddenEditCount == 1).
	resSkip, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createOrderPreCommit",
		Parameters: map[string]any{
			"orderId":  "ORD-EU-2",
			"region":   "EU",
			"sku":      "SKU-B",
			"unitCost": 50.0,
			"addLine":  false,
		},
		Actor:       cnUser,
		Mode:        ModeApply,
		ReturnEdits: true,
	})
	if err != nil {
		t.Fatalf("conditional skip apply failed: %v", err)
	}
	if len(resSkip.Edits.Created) != 1 || len(resSkip.Edits.SkippedRules) != 2 {
		t.Fatalf("expected 1 created and 2 skipped rules (newLine + addLink), got edits=%+v", resSkip.Edits)
	}
	if len(resSkip.CreatedObjects) != 0 || resSkip.HiddenEditCount != 1 {
		t.Fatalf("expected EU order hidden from CN user in returnEdits (hiddenEditCount=1), got created=%+v hidden=%d",
			resSkip.CreatedObjects, resSkip.HiddenEditCount)
	}

	// 3. CoW Scenario sandbox NEVER invokes external PRE_COMMIT webhook; uses sandboxMockResponse + marks SimulatedWebhook.
	scRec, err := eng.CreateScenario(ctx, cnUser, CreateScenarioRequest{Name: "precommit-sim"})
	if err != nil {
		t.Fatalf("create scenario: %v", err)
	}
	callsBefore := webhookCalls.Load()
	scRes, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createOrderPreCommit",
		ScenarioID: scRec.ScenarioID,
		Parameters: map[string]any{
			"orderId": "ORD-SIM", "region": "CN", "sku": "SKU-SIM", "unitCost": 12.0, "addLine": false,
		},
		Actor:       cnUser,
		Mode:        ModeApply,
		ReturnEdits: true,
	})
	if err != nil {
		t.Fatalf("scenario PRE_COMMIT apply failed: %v", err)
	}
	if webhookCalls.Load() != callsBefore {
		t.Fatalf("CoW Scenario MUST NOT send external PRE_COMMIT webhook calls")
	}
	if !scRes.SimulatedWebhook || len(scRes.CreatedObjects) != 1 || scRes.CreatedObjects[0].Properties["erpOrderNo"] != "SIM-ERP-999" {
		t.Fatalf("unexpected scenario simulated PRE_COMMIT result: %+v", scRes)
	}

	// 4. PRE_COMMIT upstream failure returns 502 PRE_COMMIT_WEBHOOK_FAILED and writes ZERO objects.
	failMode.Store(true)
	_, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "createOrderPreCommit",
		Parameters: map[string]any{
			"orderId": "ORD-FAIL", "region": "CN", "sku": "SKU-X", "unitCost": 10.0,
		},
		Actor: cnUser,
		Mode:  ModeApply,
	})
	if err == nil || apperr.As(err).HTTPStatus != http.StatusBadGateway || apperr.As(err).Code != "PRE_COMMIT_WEBHOOK_FAILED" {
		t.Fatalf("expected 502 PRE_COMMIT_WEBHOOK_FAILED, got %v", err)
	}
	if got, _ := mem.GetMany(ctx, ont, []objstore.ObjectRef{{Type: "Order", PK: "ORD-FAIL"}}); len(got) != 0 {
		t.Fatalf("expected zero writes on PRE_COMMIT failure, found %+v", got)
	}

	// 5. objectSet<@Trackable> bulk action respects caller RestrictedView (only CN ORD-1 modified, EU ORD-EU-2 untouched).
	bulkRes, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "bulkCloseTrackables",
		Parameters: map[string]any{
			"targets":   map[string]any{"base": map[string]any{"objectType": "Order"}},
			"newStatus": "CLOSED",
		},
		Actor:       cnUser,
		Mode:        ModeApply,
		ReturnEdits: true,
	})
	if err != nil {
		t.Fatalf("objectSet<@Trackable> bulk action failed: %v", err)
	}
	if len(bulkRes.Edits.Modified) != 1 || bulkRes.Edits.Modified[0].PK != "ORD-1" {
		t.Fatalf("expected only visible CN Order ORD-1 modified, got %+v", bulkRes.Edits.Modified)
	}
	if len(bulkRes.ModifiedObjects) != 1 || bulkRes.ModifiedObjects[0].Properties["status"] != "CLOSED" {
		t.Fatalf("expected returned modified object with status=CLOSED, got %+v", bulkRes.ModifiedObjects)
	}
	afterEU, _ := mem.GetMany(ctx, ont, []objstore.ObjectRef{{Type: "Order", PK: "ORD-EU-2"}})
	if afterEU[objstore.ObjectRef{Type: "Order", PK: "ORD-EU-2"}].Props["status"] != "OPEN" {
		t.Fatalf("expected hidden EU order to remain OPEN, got %+v", afterEU)
	}

	// 6. Async ActionJobWorker CHUNKED execution produces PARTIAL_FAILED + RFC 4180 errors.csv.
	mem.objs[objstore.ObjectRef{Type: "Order", PK: "ORD-OPEN"}] = &objstore.Object{
		Ref: objstore.ObjectRef{Type: "Order", PK: "ORD-OPEN"}, Version: 1,
		Props: map[string]any{"id": "ORD-OPEN", "region": "CN", "status": "OPEN"},
	}
	jobStore := newMemActionJobStore()
	worker := NewActionJobWorker(eng, jobStore)
	job, err := jobStore.CreateJob(ctx, actionJobStored{
		Job: ActionJob{
			Ontology: ont.APIName, ActionType: "closeOneOrder", ActorID: cnUser.ID,
			Mode: ActionJobModeChunked, ChunkSize: 2, Status: ActionJobStatusQueued, TotalItems: 2,
		},
		Actor: cnUser,
		Payload: actionJobPayload{
			Items: []map[string]any{
				{"order": "ORD-OPEN", "newStatus": "CLOSED"},
				{"order": "ORD-1", "newStatus": "CLOSED"}, // already CLOSED -> submission criteria fail!
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if err := worker.ProcessJob(ctx, ont.APIName, job.ID); err != nil {
		t.Fatalf("ProcessJob: %v", err)
	}
	done, _ := jobStore.GetJob(ctx, ont.APIName, job.ID)
	if done == nil || done.Job.Status != ActionJobStatusPartialFailed || done.Job.SucceededItems != 1 || done.Job.FailedItems != 1 {
		t.Fatalf("expected PARTIAL_FAILED (1 ok, 1 fail), got %+v", done)
	}
	if !strings.Contains(done.ErrorsCSV, "item_index,object_ref,error_code,message") || !strings.Contains(done.ErrorsCSV, "SUBMISSION_CRITERIA_FAILED") {
		t.Fatalf("unexpected errors.csv: %q", done.ErrorsCSV)
	}
}
