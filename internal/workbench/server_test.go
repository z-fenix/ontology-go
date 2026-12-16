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
