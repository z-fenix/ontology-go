package query

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type fakeProcessFlowStore struct {
	*fakeStore
	lastQuery objstore.ProcessFlowQuery
	lastScen  string
	result    *objstore.ProcessFlowResult
	err       error
}

func (f *fakeProcessFlowStore) AnalyzeProcessFlow(ctx context.Context, _ *spec.CompiledOntology, q objstore.ProcessFlowQuery) (*objstore.ProcessFlowResult, error) {
	f.lastQuery = q
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		f.lastScen = ov.ScenarioID
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.result != nil {
		return f.result, nil
	}
	return &objstore.ProcessFlowResult{
		Nodes: []objstore.ProcessFlowNode{
			{State: "OPEN", EnteredCount: 5, CurrentWIPCount: 2, AvgDwellSeconds: 1200, P50DwellSeconds: 1000, P90DwellSeconds: 2400, P95DwellSeconds: 3000, SLABreachCount: 1, SLABreachRate: 0.2, IsTerminal: false},
			{State: "CLOSED", EnteredCount: 3, CurrentWIPCount: 0, IsTerminal: true},
		},
		Edges: []objstore.ProcessFlowEdge{
			{FromState: "OPEN", ToState: "CLOSED", Count: 3, Ratio: 1.0, MedianTransitionSeconds: 1000, IsRework: false},
		},
		TopVariants: []objstore.ProcessFlowVariant{
			{Path: []string{"OPEN", "CLOSED"}, CaseCount: 3, Share: 0.6, MedianEndToEndSeconds: 1000, SamplePKs: []string{"WO-1", "WO-2", "WO-3"}},
		},
		Summary: objstore.ProcessFlowSummary{
			TotalCases:         5,
			TotalTransitions:   3,
			ReworkRate:         0.0,
			MedianCycleSeconds: 1000,
			ScenarioID:         f.lastScen,
		},
	}, nil
}

func compileProcessMiningTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: mro_proc
  displayName: MRO Process
  connectors:
    live_pg:
      kind: postgres
  cipherChannels:
    - apiName: piiChannel
      displayName: PII Channel
      defaultMaskPattern: last4
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      status:
        type: string
        required: true
        constraints:
          enum: [OPEN, IN_PROGRESS, REVIEW, CLOSED]
      priorityBand:
        type: string
        constraints:
          enum: [P1, P2, P3]
      secretStage:
        type: string
        sensitivity: RESTRICTED
        constraints:
          enum: [INIT, SEALED]
      cipherStage:
        type: string
        cipher:
          channel: piiChannel
        constraints:
          enum: [LOCKED, UNLOCKED]
      freeNote:
        type: string
    stateMachine:
      property: status
      initial: OPEN
      terminalStates: [CLOSED]
      transitions:
        - from: OPEN
          to: IN_PROGRESS
        - from: IN_PROGRESS
          to: REVIEW
        - from: [IN_PROGRESS, REVIEW]
          to: CLOSED
        - from: REVIEW
          to: IN_PROGRESS
  - apiName: LiveTelemetry
    primaryKey: id
    titleProperty: id
    datasource:
      connector: live_pg
      table: telemetry
      mode: VIRTUAL
    properties:
      id: { type: string, required: true }
      status:
        type: string
        constraints:
          enum: [OK, ALERT]
`)},
		"interfaces.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: Trackable
    displayName: Trackable
    properties:
      title: { type: string }
`)},
	}, "")
	ont, d2 := spec.Compile(files)
	if all := append(d1, d2...); all.HasErrors(false) {
		t.Fatalf("compile process ontology: %s", all)
	}
	ont.Version = 3
	return ont
}

func TestAnalyzeProcessFlowValidationSecurityAndHTTPHandler(t *testing.T) {
	ont := compileProcessMiningTestOntology(t)
	st := &fakeProcessFlowStore{fakeStore: &fakeStore{}}
	readAudit := audit.NewMemoryReadAuditStore()
	clearances, _ := authz.ParseClearances("sec_admin=RESTRICTED")

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Clearances: clearances,
		ReadAudit:  readAudit,
	}

	caller := Caller{ID: "alice", OrgID: "default", Groups: []string{"ops"}}

	// 1. Default stateMachine.property resolution and terminalStates propagation.
	res, err := svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{
		ObjectType:          "WorkOrder",
		SLAThresholdSeconds: 3600,
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow default stateMachine: %v", err)
	}
	if res.StateProperty != "status" {
		t.Fatalf("expected stateProperty=status, got %q", res.StateProperty)
	}
	if len(st.lastQuery.TerminalStates) != 1 || st.lastQuery.TerminalStates[0] != "CLOSED" {
		t.Fatalf("expected terminalStates=[CLOSED], got %v", st.lastQuery.TerminalStates)
	}
	if res.Summary.TotalCases != 5 {
		t.Fatalf("expected totalCases=5, got %d", res.Summary.TotalCases)
	}

	// 2. Explicit enum stateProperty works.
	resEnum, err := svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "priorityBand",
	})
	if err != nil {
		t.Fatalf("AnalyzeProcessFlow explicit enum: %v", err)
	}
	if resEnum.StateProperty != "priorityBand" {
		t.Fatalf("expected priorityBand, got %q", resEnum.StateProperty)
	}

	// 3. Cipher state property is rejected with 400 CIPHER_FIELD_NOT_QUERYABLE.
	_, err = svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "cipherStage",
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "CIPHER_FIELD_NOT_QUERYABLE" {
		t.Fatalf("expected 400 CIPHER_FIELD_NOT_QUERYABLE, got %v", err)
	}

	// 4. Sensitive state property is rejected with 403 FIELD_NOT_PERMITTED for low-clearance caller.
	_, err = svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "secretStage",
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED, got %v", err)
	}

	// 5. High-clearance caller can query sensitive enum state property.
	adminCaller := Caller{ID: "bob", OrgID: "default", Groups: []string{"sec_admin"}}
	if _, err := svc.AnalyzeProcessFlow(context.Background(), adminCaller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "secretStage",
	}); err != nil {
		t.Fatalf("expected sec_admin to query secretStage, got %v", err)
	}

	// 6. Non-enum string property rejected with 400 INVALID_QUERY.
	_, err = svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{
		ObjectType:    "WorkOrder",
		StateProperty: "freeNote",
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "INVALID_QUERY" {
		t.Fatalf("expected 400 INVALID_QUERY for non-enum freeNote, got %v", err)
	}

	// 7. Virtual ObjectType rejected with 422 VIRTUAL_OBJECT_TYPE_UNSUPPORTED.
	_, err = svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{
		ObjectType:    "LiveTelemetry",
		StateProperty: "status",
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "VIRTUAL_OBJECT_TYPE_UNSUPPORTED" {
		t.Fatalf("expected 422 VIRTUAL_OBJECT_TYPE_UNSUPPORTED, got %v", err)
	}

	// 8. Window guardrail maps ErrProcessWindowTooLarge -> 422 PROCESS_QUERY_WINDOW_TOO_LARGE.
	st.err = fmt.Errorf("%w: visible objects exceed maxCases=50000", objstore.ErrProcessWindowTooLarge)
	_, err = svc.AnalyzeProcessFlow(context.Background(), caller, ProcessAnalyzeRequest{ObjectType: "WorkOrder"})
	st.err = nil
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "PROCESS_QUERY_WINDOW_TOO_LARGE" {
		t.Fatalf("expected 422 PROCESS_QUERY_WINDOW_TOO_LARGE, got %v", err)
	}

	// 9. HTTP route POST /api/v1/ontologies/{ont}/process/analyze returns 200 and writes audit.read_log.
	h := &Handler{
		Service:  svc,
		Ontology: "mro_proc",
		Auth:     auth.HeaderAuthenticator{},
	}
	reqBody := `{"objectType":"WorkOrder","slaThresholdSeconds":1800}`
	httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro_proc/process/analyze", bytes.NewBufferString(reqBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Actor", "alice")
	httpReq.Header.Set("X-Actor-Groups", "ops")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var httpOut ProcessAnalyzeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &httpOut); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if httpOut.ObjectType != "WorkOrder" || httpOut.StateProperty != "status" || httpOut.Summary.TotalCases != 5 {
		t.Fatalf("unexpected HTTP response: %+v", httpOut)
	}
	events, err := readAudit.ListReads(context.Background(), audit.ReadAuditFilter{Operation: "PROCESS_ANALYZE"})
	if err != nil || len(events) == 0 {
		t.Fatalf("expected PROCESS_ANALYZE read audit entry, got len=%d err=%v", len(events), err)
	}
}
