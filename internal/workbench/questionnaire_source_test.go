package workbench

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/auth"
)

// questionnaireBackend stands in for query-service, action-service and the object
// store of one questionnaire task.
type questionnaireBackend struct {
	files    map[string][]byte // by attachment id
	source   string            // WorkbenchTask.sourceAttachmentId
	items    []map[string]any
	storeUp  bool
	uploaded string // the last attachment uploaded
}

func (b *questionnaireBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	var in map[string]any
	switch path := r.URL.Path; {
	case strings.HasPrefix(path, "/store/") && !b.storeUp:
		http.Error(w, "store is down", http.StatusServiceUnavailable)
	case strings.HasPrefix(path, "/store/"):
		id := strings.TrimPrefix(path, "/store/")
		if r.Method == http.MethodPut {
			b.files[id], _ = io.ReadAll(r.Body)
			return
		}
		_, _ = w.Write(b.files[id])
	case strings.HasSuffix(path, "/attachments/upload"):
		_ = json.NewDecoder(r.Body).Decode(&in)
		b.uploaded = "att-" + in["filename"].(string)
		reply(map[string]any{"attachmentId": b.uploaded, "uploadUrl": "http://" + r.Host + "/store/" + b.uploaded})
	case strings.HasSuffix(path, "/download"):
		id := strings.TrimSuffix(path[strings.Index(path, "/attachments/")+len("/attachments/"):], "/download")
		if id != b.source && id != b.uploaded {
			http.Error(w, `{"errorCode":"ATTACHMENT_NOT_FOUND"}`, http.StatusNotFound)
			return
		}
		reply(map[string]any{"filename": id, "downloadUrl": "http://" + r.Host + "/store/" + id})
	case strings.HasSuffix(path, "/objects/WorkbenchTask/T1"):
		props := map[string]any{"title": "Questionnaire"}
		if b.source != "" {
			props["sourceAttachmentId"] = b.source
		}
		reply(map[string]any{"pk": "T1", "properties": props})
	case strings.HasSuffix(path, "/objects/QuestionItem/search"):
		rows := []any{}
		for _, it := range b.items {
			rows = append(rows, map[string]any{"pk": it["itemId"], "properties": it})
		}
		reply(map[string]any{"data": rows})
	case strings.HasSuffix(path, "/search"):
		reply(map[string]any{"data": []any{}})
	case strings.HasSuffix(path, "/actions/upsertQuestionItems/apply"):
		_ = json.NewDecoder(r.Body).Decode(&in)
		params := in["parameters"].(map[string]any)
		b.source, _ = params["sourceAttachmentId"].(string)
		_ = json.Unmarshal([]byte(params["itemsJson"].(string)), &b.items)
		reply(map[string]any{})
	case strings.HasSuffix(path, "/apply"):
		reply(map[string]any{"edits": map[string]any{"created": []any{}}})
	default:
		http.NotFound(w, r)
	}
}

func TestQuestionnaireExportFillsInTheUploadedWorkbook(t *testing.T) {
	// The customer's workbook is the sample with a sheet of its own.
	sample, err := BuildSampleQuestionnaireWorkbook()
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	const sheet, mark = "Customer_Notes", "only in the file of the customer"
	if _, err := f.NewSheet(sheet); err != nil {
		t.Fatal(err)
	}
	if err := f.SetCellValue(sheet, "B2", mark); err != nil {
		t.Fatal(err)
	}
	var customer bytes.Buffer
	if err := f.Write(&customer); err != nil {
		t.Fatal(err)
	}

	backend := &questionnaireBackend{files: map[string][]byte{}}
	upstream := httptest.NewServer(backend)
	defer upstream.Close()
	h := (&Server{QueryURL: upstream.URL, ActionURL: upstream.URL, Ontology: "enterprise_agent", Auth: auth.HeaderAuthenticator{}, HTTP: upstream.Client()}).Routes()
	call := func(path, contentType string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-Actor", "sales_li")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	export := func() *httptest.ResponseRecorder {
		return call("/api/workbench/questionnaire/export", "application/json", strings.NewReader(`{"taskId":"T1","downloadDirect":true}`))
	}
	parse := func() *httptest.ResponseRecorder {
		var form bytes.Buffer
		mw := multipart.NewWriter(&form)
		part, _ := mw.CreateFormFile("file", "customer.xlsx")
		_, _ = part.Write(customer.Bytes())
		_ = mw.WriteField("taskId", "T1")
		_ = mw.Close()
		return call("/api/workbench/questionnaire/parse", mw.FormDataContentType(), &form)
	}

	if rec := export(); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "SOURCE_ATTACHMENT_MISSING") {
		t.Errorf("export before an upload: %d %.200s, want 409 SOURCE_ATTACHMENT_MISSING", rec.Code, rec.Body)
	}
	if rec := parse(); rec.Code != http.StatusBadGateway || backend.items != nil {
		t.Errorf("parse while the file cannot be kept: %d %.200s, %d questions written; want 502 and none", rec.Code, rec.Body, len(backend.items))
	}

	backend.storeUp = true
	if rec := parse(); rec.Code != http.StatusOK || backend.source != "att-customer.xlsx" || len(backend.items) == 0 {
		t.Fatalf("parse: %d %.300s, source %q", rec.Code, rec.Body, backend.source)
	}
	rec := export()
	if rec.Code != http.StatusOK {
		t.Fatalf("export: %d %.300s", rec.Code, rec.Body)
	}
	out, err := excelize.OpenReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := out.GetCellValue(sheet, "B2"); err != nil || got != mark {
		t.Errorf("the exported workbook has %q (%v) in %s!B2, want %q", got, err, sheet, mark)
	}
}
