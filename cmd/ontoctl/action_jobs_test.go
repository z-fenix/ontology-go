package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestActionJobAndWritebackReconcileCLI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actions/assignWorkOrder/jobs":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if items, ok := req["items"].([]any); !ok || len(items) != 2 {
				http.Error(w, "bad items", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "job-1", "ontology": "mro", "actionType": "assignWorkOrder", "mode": "CHUNKED",
				"status": "QUEUED", "totalItems": 2, "processedItems": 0,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/actionJobs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobs": []any{map[string]any{
					"id": "job-1", "ontology": "mro", "actionType": "assignWorkOrder", "mode": "CHUNKED",
					"status": "PARTIAL_FAILED", "totalItems": 2, "processedItems": 2, "succeededItems": 1, "failedItems": 1,
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/actionJobs/job-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "job-1", "ontology": "mro", "actionType": "assignWorkOrder", "mode": "CHUNKED",
				"status": "PARTIAL_FAILED", "totalItems": 2, "processedItems": 2, "succeededItems": 1, "failedItems": 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/actionJobs/job-1/errors.csv":
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			_, _ = w.Write([]byte("item_index,error_code,message\n1,SUBMISSION_CRITERIA_FAILED,closed\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actionJobs/job-1/cancel":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "job-1", "ontology": "mro", "actionType": "assignWorkOrder",
				"status": "CANCELLED", "totalItems": 2, "processedItems": 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/writeback/sinks/erp_rest/reconcile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "dr-1", "sinkName": "erp_rest", "status": "DRIFT_DETECTED",
				"checkedCount": 3, "matchedCount": 1, "driftedCount": 1, "missingExternalCount": 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/writeback/drift-reports":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"reports": []any{map[string]any{
					"id": "dr-1", "sinkName": "erp_rest", "status": "DRIFT_DETECTED",
					"checkedCount": 3, "matchedCount": 1, "driftedCount": 1, "missingExternalCount": 1,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	runCLI := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	got := runCLI("action", "job", "submit", "mro", "assignWorkOrder", "--action", srv.URL, "--actor", "alice",
		"--items", `[{"workOrder":"WO-1"},{"workOrder":"WO-2"}]`)
	if !strings.Contains(got, "submitted job job-1") {
		t.Fatalf("unexpected submit output: %s", got)
	}
	got = runCLI("action", "job", "list", "mro", "--action", srv.URL, "--actor", "alice")
	if !strings.Contains(got, "PARTIAL_FAILED") {
		t.Fatalf("unexpected list output: %s", got)
	}
	got = runCLI("action", "job", "status", "mro", "job-1", "--action", srv.URL, "--actor", "alice")
	if !strings.Contains(got, "mode=CHUNKED") {
		t.Fatalf("unexpected status output: %s", got)
	}
	got = runCLI("action", "job", "errors", "mro", "job-1", "--action", srv.URL, "--actor", "alice")
	if !strings.Contains(got, "SUBMISSION_CRITERIA_FAILED") {
		t.Fatalf("unexpected errors csv output: %s", got)
	}
	got = runCLI("action", "job", "cancel", "mro", "job-1", "--action", srv.URL, "--actor", "alice")
	if !strings.Contains(got, "CANCELLED") {
		t.Fatalf("unexpected cancel output: %s", got)
	}
	got = runCLI("writeback", "reconcile", "mro", "erp_rest", "--oms", srv.URL, "--pks", "WO-1,WO-2", "--actor", "alice")
	if !strings.Contains(got, "checked=3") || !strings.Contains(got, "missingExternal=1") {
		t.Fatalf("unexpected reconcile output: %s", got)
	}
	got = runCLI("writeback", "drift-reports", "mro", "--oms", srv.URL, "--actor", "alice")
	if !strings.Contains(got, "dr-1") || !strings.Contains(got, "drifted=1") || !strings.Contains(got, "matched=1") {
		t.Fatalf("unexpected drift-reports output: %s", got)
	}
}
