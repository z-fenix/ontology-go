package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOntoctlImportStreamingJobWaitAndErrorsOut(t *testing.T) {
	dir := t.TempDir()
	csvPath := filepath.Join(dir, "orders.csv")
	if err := os.WriteFile(csvPath, []byte("woId,title\nWO-1,Inspect\nWO-2,\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errOutPath := filepath.Join(dir, "errors.csv")

	var (
		gotScenario string
		gotPurpose  string
		gotChunk    string
		gotFileBody string
		pollCount   int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actions/createWorkOrder/import/jobs":
			gotScenario = r.Header.Get("X-Onto-Scenario")
			gotPurpose = r.Header.Get("X-Onto-Purpose")
			mr, err := r.MultipartReader()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(p)
				switch p.FormName() {
				case "chunkSize":
					gotChunk = string(b)
				case "file":
					gotFileBody = string(b)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "ajob_import_1",
				"ontology":       "mro",
				"actionType":     "createWorkOrder",
				"status":         "QUEUED",
				"chunkSize":      500,
				"totalItems":     2,
				"processedItems": 0,
				"scenarioId":     gotScenario,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/actions/jobs/ajob_import_1":
			pollCount++
			status := "RUNNING"
			processed := 1
			if pollCount >= 2 {
				status = "PARTIAL_FAILED"
				processed = 2
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "ajob_import_1",
				"ontology":       "mro",
				"actionType":     "createWorkOrder",
				"status":         status,
				"chunkSize":      500,
				"totalItems":     2,
				"processedItems": processed,
				"succeededItems": 1,
				"failedItems":    1,
				"scenarioId":     gotScenario,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/actions/jobs/ajob_import_1/errors.csv":
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			_, _ = w.Write([]byte("woId,title,_row_number,_error_code,_error_message\nWO-2,,3,INVALID_PARAMETER,title required\n"))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	cmd := newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{
		"import",
		"--action-url", srv.URL,
		"--ontology", "mro",
		"--action", "createWorkOrder",
		"--file", csvPath,
		"--chunk-size", "500",
		"--scenario", "scn_import_1",
		"--purpose", "MAINTENANCE_OPS",
		"--actor", "alice",
		"--wait",
		"--poll-interval", "10ms",
		"--errors-out", errOutPath,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl import failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if gotScenario != "scn_import_1" || gotPurpose != "MAINTENANCE_OPS" || gotChunk != "500" {
		t.Fatalf("unexpected headers/chunk: scenario=%q purpose=%q chunk=%q", gotScenario, gotPurpose, gotChunk)
	}
	if !strings.Contains(gotFileBody, "WO-1,Inspect") {
		t.Fatalf("unexpected uploaded file content: %q", gotFileBody)
	}
	if !strings.Contains(stdout.String(), "status=PARTIAL_FAILED") || !strings.Contains(stdout.String(), "failed=1") {
		t.Fatalf("unexpected stdout: %s", stdout.String())
	}
	errCSV, err := os.ReadFile(errOutPath)
	if err != nil {
		t.Fatalf("read errors.csv: %v", err)
	}
	if !strings.Contains(string(errCSV), "_row_number,_error_code,_error_message") || !strings.Contains(string(errCSV), "WO-2") {
		t.Fatalf("unexpected errors.csv: %s", string(errCSV))
	}
}
