package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestWorkbenchAuthAndGovernedActionBoundaries(t *testing.T) {
	var actionCalls []string
	var lastActionBody map[string]any
	actionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actionCalls = append(actionCalls, r.URL.Path)
		_ = json.NewDecoder(r.Body).Decode(&lastActionBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"actionRid":"ri.action.1","edits":{"created":[],"modified":[]}}`))
	}))
	defer actionSrv.Close()

	srv := &Server{
		ActionURL:   actionSrv.URL,
		Ontology:    "enterprise_agent",
		Auth:        auth.HeaderAuthenticator{},
		AdminGroups: []string{"sys_admin"},
		HTTP:        actionSrv.Client(),
	}
	h := srv.Routes()

	// 1. Anonymous request to protected route MUST return 401 (no default finance_zhang impersonation).
	req := httptest.NewRequest(http.MethodPost, "/api/workbench/recon/compute", strings.NewReader(`{"taskId":"TASK-1","useSample":true}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /recon/compute = %d, want 401", rec.Code)
	}

	// 2. Authenticated /recon/compute routes persistence strictly through governed action-service Action.
	req = httptest.NewRequest(http.MethodPost, "/api/workbench/recon/compute", strings.NewReader(`{"taskId":"TASK-FIN-1","useSample":true}`))
	req.Header.Set("X-Actor", "finance_zhang")
	req.Header.Set("X-Actor-Groups", "finance")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated /recon/compute = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(actionCalls) != 1 || !strings.HasSuffix(actionCalls[0], "/actions/upsertReconciliationItems/apply") {
		t.Fatalf("expected upsertReconciliationItems action call, got %v", actionCalls)
	}

	// 3. managePermission rejects non-sys_admin users (including hardcoded "alice" without sys_admin group!).
	body, _ := json.Marshal(map[string]any{"op": "grant", "userId": "sales_li", "relation": "viewer", "object": "wb_task:T1"})
	req = httptest.NewRequest(http.MethodPost, "/api/workbench/admin/permissions", bytes.NewReader(body))
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "finance")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin managePermission = %d, want 403", rec.Code)
	}

	// 4. Sample download stays publicly accessible without credentials.
	req = httptest.NewRequest(http.MethodGet, "/api/workbench/samples/inbound.xlsx", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sample download = %d, want 200", rec.Code)
	}
	_ = context.Background()
}

func TestExportFailsFastWhenS3UploadFails(t *testing.T) {
	// Mock broken S3 server returning 503 (reproduces MinIO unavailable / OOMKill).
	source, err := BuildSampleQuestionnaireWorkbook()
	if err != nil {
		t.Fatal(err)
	}
	brokenS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write(source)
			return
		}
		http.Error(w, "minio unavailable", http.StatusServiceUnavailable)
	}))
	defer brokenS3.Close()

	var actionCalls int
	actionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		actionCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"actionRid":"ri.action.1","edits":{"created":[]}}`))
	}))
	defer actionSrv.Close()

	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/objects/WorkbenchTask/"):
			_, _ = w.Write([]byte(`{"pk":"TASK-FIN-1","properties":{"title":"Test","period":"2026-11","ruleVersion":1,"sourceAttachmentId":"att-source","scopeSummary":{"workshops":"W1"}}}`))
		case strings.HasSuffix(r.URL.Path, "/objects/ReconciliationItem/search"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case strings.HasSuffix(r.URL.Path, "/objects/QuestionItem/search"):
			_, _ = w.Write([]byte(`{"data":[]}`))
		case strings.HasSuffix(r.URL.Path, "/attachments/att-source/download"):
			_ = json.NewEncoder(w).Encode(map[string]any{"downloadUrl": brokenS3.URL + "/source"})
		case strings.HasSuffix(r.URL.Path, "/attachments/upload"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"attachmentId": "att-broken-s3",
				"uploadUrl":    brokenS3.URL + "/put-target",
				"headers":      map[string]string{},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer querySrv.Close()

	srv := &Server{
		QueryURL:  querySrv.URL,
		ActionURL: actionSrv.URL,
		Ontology:  "enterprise_agent",
		Auth:      auth.HeaderAuthenticator{},
		HTTP:      querySrv.Client(),
	}
	h := srv.Routes()

	for _, tc := range []struct {
		name string
		path string
	}{
		{"recon_export", "/api/workbench/recon/export"},
		{"questionnaire_export", "/api/workbench/questionnaire/export"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"taskId":"TASK-FIN-1","deliveryKind":"DRAFT"}`))
			req.Header.Set("X-Actor", "finance_zhang")
			req.Header.Set("X-Actor-Groups", "finance")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("%s with broken S3 = HTTP %d body=%s, want 502 S3_UPLOAD_FAILED", tc.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "S3_UPLOAD_FAILED") {
				t.Fatalf("%s body=%s, want errorCode S3_UPLOAD_FAILED", tc.name, rec.Body.String())
			}
		})
	}
	if actionCalls != 0 {
		t.Fatalf("finalizeTaskDelivery action must NOT be invoked when S3 upload fails, got %d calls", actionCalls)
	}
}

func TestAttachmentContentProxyEnforcesAuthAndStreamsBytes(t *testing.T) {
	const payload = "MEIJIA MEDTECH EVIDENCE CONTENT"
	s3Called := false
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s3Called = true
		if r.URL.Path == "/fail" {
			http.Error(w, "backend down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(payload))
	}))
	defer s3Srv.Close()

	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Actor") == "sales_li" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errorCode":"FIELD_NOT_PERMITTED","message":"property KnowledgeEntry.sourceAttachmentId is above your clearance"}`))
			return
		}
		if strings.Contains(r.URL.Path, "/att-s3-down/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"attachmentId": "att-s3-down",
				"filename":     "broken.txt",
				"contentType":  "text/plain",
				"downloadUrl":  s3Srv.URL + "/fail",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"attachmentId": "att-ok",
			"filename":     "FY2026_Evidence.txt",
			"contentType":  "text/plain; charset=utf-8",
			"downloadUrl":  s3Srv.URL + "/ok",
		})
	}))
	defer querySrv.Close()

	srv := &Server{
		QueryURL: querySrv.URL,
		Ontology: "enterprise_agent",
		Auth:     auth.HeaderAuthenticator{},
		HTTP:     querySrv.Client(),
	}
	h := srv.Routes()

	// 1. Anonymous request rejected with 401.
	req := httptest.NewRequest(http.MethodGet, "/api/workbench/attachments/att-ok/content", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous download = %d, want 401", rec.Code)
	}

	// 2. Unauthorized actor (P02) gets exact 403 from query-service without ever hitting S3.
	req = httptest.NewRequest(http.MethodGet, "/api/workbench/attachments/att-ok/content", nil)
	req.Header.Set("X-Actor", "sales_li")
	req.Header.Set("X-Actor-Groups", "sales")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("P02 forbidden download = %d body=%s, want 403", rec.Code, rec.Body.String())
	}
	if s3Called {
		t.Fatalf("S3 must not be fetched when query-service denies authorization")
	}

	// 3. Authorized actor receives streamed bytes with attachment disposition headers.
	req = httptest.NewRequest(http.MethodGet, "/api/workbench/attachments/att-ok/content", nil)
	req.Header.Set("X-Actor", "kb_admin_zhao")
	req.Header.Set("X-Actor-Groups", "kb_admin")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized download = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != payload {
		t.Fatalf("body = %q, want %q", rec.Body.String(), payload)
	}
	if !strings.Contains(rec.Header().Get("Content-Disposition"), "FY2026_Evidence.txt") {
		t.Fatalf("Content-Disposition = %q, want filename FY2026_Evidence.txt", rec.Header().Get("Content-Disposition"))
	}

	// 4. Upstream S3 error returns 502 S3_DOWNLOAD_FAILED instead of corrupting the file stream.
	req = httptest.NewRequest(http.MethodGet, "/api/workbench/attachments/att-s3-down/content", nil)
	req.Header.Set("X-Actor", "kb_admin_zhao")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "S3_DOWNLOAD_FAILED") {
		t.Fatalf("s3 failure download = %d body=%s, want 502 S3_DOWNLOAD_FAILED", rec.Code, rec.Body.String())
	}
}

func TestSplitHorizonS3PresignedProxy(t *testing.T) {
	var seenHost string
	internalS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		_, _ = w.Write([]byte("split-horizon-bytes"))
	}))
	defer internalS3.Close()

	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"attachmentId": "att-split",
			"filename":     "evidence.txt",
			"contentType":  "text/plain",
			"downloadUrl":  "http://127.0.0.1:9000/ontology-attachments/evidence.txt?X-Amz-Signature=deadbeef",
		})
	}))
	defer querySrv.Close()

	srv := &Server{
		QueryURL:           querySrv.URL,
		Ontology:           "enterprise_agent",
		Auth:               auth.HeaderAuthenticator{},
		HTTP:               internalS3.Client(),
		S3InternalEndpoint: internalS3.URL,
		S3PublicEndpoint:   "http://127.0.0.1:9000",
	}
	req := httptest.NewRequest(http.MethodGet, "/api/workbench/attachments/att-split/content", nil)
	req.Header.Set("X-Actor", "alice")
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "split-horizon-bytes" {
		t.Fatalf("body = %q, want split-horizon-bytes", rec.Body.String())
	}
	if seenHost != "127.0.0.1:9000" {
		t.Fatalf("wire Host header = %q, want 127.0.0.1:9000 to preserve SigV4 signature", seenHost)
	}
}
