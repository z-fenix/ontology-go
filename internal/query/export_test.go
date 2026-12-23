package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type memReadAudit struct {
	events []audit.ReadAuditEvent
}

func (m *memReadAudit) RecordRead(_ context.Context, evt audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	m.events = append(m.events, evt)
	return &evt, nil
}

func (m *memReadAudit) ListReads(_ context.Context, _ audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error) {
	return m.events, nil
}

func (m *memReadAudit) VerifyChain(_ context.Context, _ string) (bool, int, int, error) {
	return true, len(m.events), len(m.events), nil
}

type exportTestStore struct {
	objs []*objstore.Object
}

func (s *exportTestStore) GetMany(context.Context, *spec.CompiledOntology, []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	return map[objstore.ObjectRef]*objstore.Object{}, nil
}
func (s *exportTestStore) Links(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int) ([]*objstore.Object, error) {
	return nil, nil
}
func (s *exportTestStore) Search(_ context.Context, _ *spec.CompiledOntology, _ string, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	start := 0
	if q.After != nil && q.After.PK != "" {
		for i, o := range s.objs {
			if o.Ref.PK == q.After.PK {
				start = i + 1
				break
			}
		}
	}
	if start >= len(s.objs) {
		return nil, false, nil
	}
	end := start + q.Limit
	more := false
	if end < len(s.objs) {
		more = true
	} else {
		end = len(s.objs)
	}
	return s.objs[start:end], more, nil
}
func (s *exportTestStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

type exportStaticOntSource struct{ ont *spec.CompiledOntology }

func (s exportStaticOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}
func (s exportStaticOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func buildExportTestHandler(t *testing.T, objs []*objstore.Object) (*Handler, *MemExportStore, *memReadAudit) {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mro
  displayName: MRO
  connectors:
    erp: { kind: postgres, dsnRef: env://ERP_DSN }
`)},
		"wo.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  displayName: Work Order
  datasource: { connector: erp, table: work_orders }
  primaryKey: workOrderId
  titleProperty: summary
  properties:
    workOrderId: { type: string, required: true }
    summary: { type: string, required: true }
    status: { type: string }
    estimatedCost:
      type: double
      sensitivity: CONFIDENTIAL
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	expStore := NewMemExportStore()
	readAud := &memReadAudit{}
	clearances, _ := authz.ParseClearances("sys_admin:RESTRICTED,engineers:INTERNAL")
	h := &Handler{
		Service: &Service{
			Ontologies: exportStaticOntSource{ont: ont},
			Store:      &exportTestStore{objs: objs},
			Authz:      authz.AllowAll{},
			Clearances: clearances,
			Exports:    expStore,
			ReadAudit:  readAud,
		},
		Ontology:         "mro",
		AllowAnyOntology: true,
		Auth:             auth.HeaderAuthenticator{},
	}
	return h, expStore, readAud
}

func TestGovernedExport428RedactionWatermarksRowCapAndFourEyesApproval(t *testing.T) {
	objs := []*objstore.Object{
		{
			Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-101"},
			Position: &objstore.Position{PK: "WO-101"},
			Version:  1,
			Props:    map[string]any{"workOrderId": "WO-101", "summary": "Replace turbine blade", "status": "OPEN", "estimatedCost": 98500.5},
		},
		{
			Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-102"},
			Position: &objstore.Position{PK: "WO-102"},
			Version:  1,
			Props:    map[string]any{"workOrderId": "WO-102", "summary": "Inspect hydraulic pump", "status": "CLOSED", "estimatedCost": 42000.0},
		},
	}
	h, expStore, readAud := buildExportTestHandler(t, objs)
	routes := h.Routes()

	// 1. Sensitive WorkOrder without justification MUST strictly return HTTP 428 EXPORT_JUSTIFICATION_REQUIRED.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/export", strings.NewReader(`{"format":"csv"}`))
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Groups", "engineers")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionRequired || !strings.Contains(rec.Body.String(), "EXPORT_JUSTIFICATION_REQUIRED") {
		t.Fatalf("expected 428 EXPORT_JUSTIFICATION_REQUIRED, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. With valid justification as INTERNAL engineer -> CSV with UTF-8 BOM + watermark + estimatedCost STRIPPED completely!
	req = httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/export", strings.NewReader(`{"format":"csv"}`))
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Groups", "engineers")
	req.Header.Set(audit.HeaderJustification, "Quarterly reliability audit review")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 CSV export, got %d %s", rec.Code, rec.Body.String())
	}
	bodyBytes := rec.Body.Bytes()
	if !bytes.HasPrefix(bodyBytes, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM on CSV export")
	}
	csvText := string(bodyBytes[3:])
	if !strings.Contains(csvText, "# ONTO_EXPORT_WATERMARK: actor=bob") {
		t.Fatalf("expected watermark header in CSV, got: %s", csvText)
	}
	if strings.Contains(csvText, "estimatedCost") || strings.Contains(csvText, "98500") {
		t.Fatalf("CONFIDENTIAL redacted column leaked into CSV export: %s", csvText)
	}
	if rec.Header().Get(HeaderExportRedacted) != "estimatedCost" {
		t.Fatalf("expected redacted header estimatedCost, got %q", rec.Header().Get(HeaderExportRedacted))
	}
	if len(readAud.events) != 1 || readAud.events[0].Channel != ExportAuditChannel || readAud.events[0].ReturnedCount != 2 {
		t.Fatalf("expected audit.read_log(channel='export') with 2 rows, got %+v", readAud.events)
	}

	// 3. XLSX export produces valid workbook with watermark header + stripped redacted column.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/export", strings.NewReader(`{"format":"xlsx"}`))
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Groups", "engineers")
	req.Header.Set(audit.HeaderJustification, "Monthly fleet readiness workbook")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 XLSX export, got %d %s", rec.Code, rec.Body.String())
	}
	wb, err := excelize.OpenReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("invalid xlsx export: %v", err)
	}
	defer func() { _ = wb.Close() }()
	sheet := wb.GetSheetName(0)
	wmCell, _ := wb.GetCellValue(sheet, "A1")
	if !strings.Contains(wmCell, "ONTO_EXPORT_WATERMARK: actor=bob") {
		t.Fatalf("missing watermark row in xlsx: %q", wmCell)
	}
	rowsMatrix, _ := wb.GetRows(sheet)
	if len(rowsMatrix) != 4 {
		t.Fatalf("expected 1 watermark + 1 header + 2 data rows, got %d", len(rowsMatrix))
	}
	for _, hCell := range rowsMatrix[1] {
		if hCell == "estimatedCost" {
			t.Fatalf("CONFIDENTIAL column leaked into xlsx header: %v", rowsMatrix[1])
		}
	}

	// 4. Exceeding maxRows returns 400 EXPORT_ROW_LIMIT_EXCEEDED.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/export", strings.NewReader(`{"format":"csv","maxRows":1}`))
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Groups", "engineers")
	req.Header.Set(audit.HeaderJustification, "Testing row cap rejection")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "EXPORT_ROW_LIMIT_EXCEEDED") {
		t.Fatalf("expected 400 EXPORT_ROW_LIMIT_EXCEEDED, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Row-threshold Four-Eyes approval flow + 403 SELF_APPROVAL_FORBIDDEN.
	expStore.SetExportPolicy(ExportPolicy{
		OrgID:                       "default",
		ExportMaxRows:               50000,
		ExportApprovalThresholdRows: 1,
		ExportRequire428OnSensitive: true,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/objects/WorkOrder/export", strings.NewReader(`{"format":"csv"}`))
	req.Header.Set("X-Actor", "alice_admin")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	req.Header.Set(audit.HeaderJustification, "Bulk compliance export over threshold")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 PENDING_APPROVAL, got %d %s", rec.Code, rec.Body.String())
	}
	var pend struct {
		Job ExportJob `json:"job"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &pend)
	if pend.Job.ID == "" || pend.Job.Status != "PENDING_APPROVAL" {
		t.Fatalf("unexpected pending export job: %+v", pend.Job)
	}

	// Self-approval MUST fail with 403 SELF_APPROVAL_FORBIDDEN.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/exports/"+pend.Job.ID+"/decide", strings.NewReader(`{"approve":true,"note":"self"}`))
	req.Header.Set("X-Actor", "alice_admin")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "SELF_APPROVAL_FORBIDDEN") {
		t.Fatalf("expected 403 SELF_APPROVAL_FORBIDDEN, got %d %s", rec.Code, rec.Body.String())
	}

	// Second admin approves -> requester downloads watermarked CSV!
	req = httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/exports/"+pend.Job.ID+"/decide", strings.NewReader(`{"approve":true,"note":"verified"}`))
	req.Header.Set("X-Actor", "carol_admin")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 second-admin approval, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/mro/exports/"+pend.Job.ID+"/download", nil)
	req.Header.Set("X-Actor", "alice_admin")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	rec = httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ONTO_EXPORT_WATERMARK: actor=alice_admin") {
		t.Fatalf("expected 200 approved export download, got %d %s", rec.Code, rec.Body.String())
	}
}
