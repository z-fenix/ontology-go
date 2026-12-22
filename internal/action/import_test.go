package action

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func buildImportTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"workorder.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  primaryKey: woId
  titleProperty: title
  authz:
    fgaType: work_order
  properties:
    woId: { type: string, required: true }
    title: { type: string, required: true }
    priority: { type: integer, constraints: { min: 1, max: 5 } }
    urgent: { type: boolean }
`)},
		"action.yaml": {Data: []byte(`
actionType:
  apiName: createWorkOrder
  displayName: Create Work Order
  parameters:
    woId:
      displayName: Work Order ID
      i18n:
        zh-CN: { displayName: 工单编号 }
      type: string
      required: true
    title:
      displayName: Title
      i18n:
        zh-CN: { displayName: 工单标题 }
      type: string
      required: true
    priority:
      displayName: Priority
      i18n:
        zh-CN: { displayName: 优先级 }
      type: integer
      required: true
      constraints: { min: 1, max: 5 }
    urgent:
      displayName: Urgent
      type: boolean
      required: false
  rules:
    - createObject:
        objectType: WorkOrder
        set:
          woId: "{{woId}}"
          title: "{{title}}"
          priority: "{{priority}}"
          urgent: "{{urgent}}"
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load spec: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile spec: %v", cd)
	}
	ont.Version = 1
	return ont
}

func makeMultipartImportRequest(t *testing.T, url, filename string, fileBytes []byte, fields map[string]string, headers map[string]string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(fileBytes); err != nil {
		t.Fatalf("write file: %v", err)
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField %s: %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Actor", "alice")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func buildTestXLSX(t *testing.T) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	defaultSheet := f.GetSheetName(0)
	_ = f.SetSheetName(defaultSheet, "Notes")
	_ = f.SetCellValue("Notes", "A1", "Ignore this sheet")

	idx, err := f.NewSheet("WorkOrders")
	if err != nil {
		t.Fatalf("NewSheet: %v", err)
	}
	f.SetActiveSheet(idx)
	rows := [][]any{
		{"工单编号", "工单标题", "优先级", "Urgent"},
		{"WO-1001", "Inspect landing gear", 2, "true"},
		{"WO-1002", "Replace hydraulic valve", 9, "false"}, // invalid: priority > 5
		{"WO-1003", "Check avionics bus", 4, "是"},
	}
	for rIdx, row := range rows {
		for cIdx, val := range row {
			cell, _ := excelize.CoordinatesToCellName(cIdx+1, rIdx+1)
			_ = f.SetCellValue("WorkOrders", cell, val)
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatalf("Write xlsx: %v", err)
	}
	return buf.Bytes()
}

func TestBulkImportPreviewAndCommitXLSX(t *testing.T) {
	ont := buildImportTestOntology(t)
	committer := &fakeCommitter{}
	eng := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}},
		Authz:      fakeAuthz{},
		Committer:  committer,
	}
	h := &Handler{
		Engine:   eng,
		Ontology: "mro",
		Identity: HeaderIdentity,
	}
	router := h.Routes()
	xlsxBytes := buildTestXLSX(t)

	// 1. Preview Excel sheet with localized Chinese headers -> auto-maps to ActionParams and validates every row.
	req := makeMultipartImportRequest(t, "/api/v1/ontologies/mro/import/preview", "workorders.xlsx", xlsxBytes, map[string]string{
		"actionType": "createWorkOrder",
		"sheet":      "WorkOrders",
	}, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var prev ImportPreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if prev.Format != "xlsx" || prev.SelectedSheet != "WorkOrders" {
		t.Fatalf("unexpected format/sheet: %+v", prev)
	}
	if prev.SuggestedMapping["工单编号"] != "woId" || prev.SuggestedMapping["工单标题"] != "title" || prev.SuggestedMapping["优先级"] != "priority" {
		t.Fatalf("expected localized Chinese headers to auto-map, got %+v", prev.SuggestedMapping)
	}
	if prev.TotalRows != 3 || prev.ValidRows != 2 || prev.InvalidRows != 1 {
		t.Fatalf("expected 3 total / 2 valid / 1 invalid, got %d/%d/%d", prev.TotalRows, prev.ValidRows, prev.InvalidRows)
	}
	if len(prev.RowErrors) != 1 || prev.RowErrors[0].RowNumber != 3 {
		t.Fatalf("expected row 3 error, got %+v", prev.RowErrors)
	}
	// Verify RFC 4180 Error CSV includes original columns + _row + _error.
	csvRows, err := csv.NewReader(strings.NewReader(prev.ErrorCSV)).ReadAll()
	if err != nil || len(csvRows) != 2 {
		t.Fatalf("unexpected errorCsv (%v): %q", err, prev.ErrorCSV)
	}
	if csvRows[0][4] != "_row" || csvRows[0][5] != "_error" || csvRows[1][0] != "WO-1002" || csvRows[1][4] != "3" {
		t.Fatalf("unexpected errorCsv rows: %+v", csvRows)
	}
	if len(committer.commits) != 0 {
		t.Fatalf("preview must not commit edits, got %d commits", len(committer.commits))
	}

	// 2. Non-atomic commit executes strictly via Engine.Apply: commits 2 valid rows and reports 1 invalid row.
	commitReq := makeMultipartImportRequest(t, "/api/v1/ontologies/mro/import/commit", "workorders.xlsx", xlsxBytes, map[string]string{
		"actionType": "createWorkOrder",
		"sheet":      "WorkOrders",
	}, map[string]string{
		"Idempotency-Key": "imp-batch-1",
	})
	commitRec := httptest.NewRecorder()
	router.ServeHTTP(commitRec, commitReq)
	if commitRec.Code != http.StatusOK {
		t.Fatalf("commit status=%d body=%s", commitRec.Code, commitRec.Body.String())
	}
	var cres ImportCommitResponse
	if err := json.Unmarshal(commitRec.Body.Bytes(), &cres); err != nil {
		t.Fatalf("decode commit: %v", err)
	}
	if cres.TotalRows != 3 || cres.Committed != 2 || cres.Failed != 1 {
		t.Fatalf("unexpected commit summary: %+v", cres)
	}
	if len(committer.commits) != 2 {
		t.Fatalf("expected 2 real Engine.Apply commits, got %d", len(committer.commits))
	}
	if cres.ErrorCSV == "" || !strings.Contains(cres.ErrorCSV, "WO-1002") {
		t.Fatalf("expected errorCsv with failed row WO-1002, got %q", cres.ErrorCSV)
	}
}

func TestBulkImportCSVBOMDefaultsScenarioAndRowLimit(t *testing.T) {
	ont := buildImportTestOntology(t)
	committer := &fakeCommitter{}
	scStore := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}},
		Authz:      fakeAuthz{},
		Committer:  committer,
		Scenarios:  scStore,
	}
	h := &Handler{
		Engine:   eng,
		Ontology: "mro",
		Identity: HeaderIdentity,
	}
	router := h.Routes()

	scReq := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/scenarios", strings.NewReader(`{"name":"Import Sandbox"}`))
	scReq.Header.Set("Content-Type", "application/json")
	scReq.Header.Set("X-Actor", "alice")
	scRec := httptest.NewRecorder()
	router.ServeHTTP(scRec, scReq)
	if scRec.Code != http.StatusCreated && scRec.Code != http.StatusOK {
		t.Fatalf("create scenario status=%d body=%s", scRec.Code, scRec.Body.String())
	}
	var sc struct {
		ScenarioID string `json:"scenarioId"`
	}
	if err := json.Unmarshal(scRec.Body.Bytes(), &sc); err != nil || sc.ScenarioID == "" {
		t.Fatalf("decode scenario: err=%v body=%s", err, scRec.Body.String())
	}

	// 1. UTF-8 BOM CSV with defaults + Scenario header -> writes strictly into Scenario overlay, zero baseline commits.
	csvData := append([]byte{0xEF, 0xBB, 0xBF}, []byte("id_col,summary_col\nWO-S1,Scenario task 1\nWO-S2,Scenario task 2\n")...)
	colMap, _ := json.Marshal(map[string]string{"id_col": "woId", "summary_col": "title"})
	defaults, _ := json.Marshal(map[string]any{"priority": 3, "urgent": true})
	req := makeMultipartImportRequest(t, "/api/v1/ontologies/mro/import/commit", "tasks.csv", csvData, map[string]string{
		"actionType":    "createWorkOrder",
		"columnMapping": string(colMap),
		"defaults":      string(defaults),
	}, map[string]string{
		ScenarioHeader: sc.ScenarioID,
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scenario import status=%d body=%s", rec.Code, rec.Body.String())
	}
	var cres ImportCommitResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &cres)
	if cres.Committed != 2 || cres.Failed != 0 || cres.ScenarioID != sc.ScenarioID {
		t.Fatalf("unexpected scenario import result: %+v", cres)
	}
	if len(committer.commits) != 0 {
		t.Fatalf("scenario import must not mutate baseline committer, got %d", len(committer.commits))
	}
	scRecLoaded, err := scStore.GetScenario(context.Background(), "mro", sc.ScenarioID)
	if err != nil || scRecLoaded == nil || scRecLoaded.Overlay == nil || len(scRecLoaded.Overlay.Objects["WorkOrder"]) != 2 {
		t.Fatalf("expected 2 WorkOrders in scenario overlay, got err=%v rec=%+v", err, scRecLoaded)
	}

	// 2. Enforce strict 10,000-row ceiling -> 10,001 rows must return 400 IMPORT_ROW_LIMIT_EXCEEDED.
	var big bytes.Buffer
	big.WriteString("woId,title,priority\n")
	for i := 1; i <= MaxImportRows+1; i++ {
		fmt.Fprintf(&big, "WO-%d,Task %d,2\n", i, i)
	}
	limitReq := makeMultipartImportRequest(t, "/api/v1/ontologies/mro/import/preview", "too_many.csv", big.Bytes(), map[string]string{
		"actionType": "createWorkOrder",
	}, nil)
	limitRec := httptest.NewRecorder()
	router.ServeHTTP(limitRec, limitReq)
	if limitRec.Code != http.StatusBadRequest || !strings.Contains(limitRec.Body.String(), "IMPORT_ROW_LIMIT_EXCEEDED") {
		t.Fatalf("expected 400 IMPORT_ROW_LIMIT_EXCEEDED, got status=%d body=%s", limitRec.Code, limitRec.Body.String())
	}
}
