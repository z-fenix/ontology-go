package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMaterializeCLIListCreateRunAndTTL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/materializations":
			_, _ = w.Write([]byte(`{"materializations":[{"id":"mat_1","ontology":"mro","objectType":"WorkOrder","datasetName":"wo_iceberg","mode":"INCREMENTAL","status":"ACTIVE","lastSnapshotId":"42","lastRowCount":10}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/materializations":
			_, _ = w.Write([]byte(`{"id":"mat_2","ontology":"mro","objectType":"WorkOrder","datasetName":"wo_snap","mode":"FULL","status":"ACTIVE"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/materializations/mat_1/run":
			_, _ = w.Write([]byte(`{"id":"mrun_1","kind":"MATERIALIZE","status":"SUCCEEDED","exportedRows":10,"snapshotId":"99","markingsInherited":["COMPARTMENT:PII"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/objectTypes/WorkOrder/ttl-archive/run":
			_, _ = w.Write([]byte(`{"id":"mrun_2","kind":"TTL_ARCHIVE","status":"SUCCEEDED","exportedRows":5,"prunedRows":5,"skippedReferencedRows":1,"skippedActiveRows":0,"snapshotId":"100"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/materializations/runs":
			_, _ = w.Write([]byte(`{"runs":[{"id":"mrun_2","kind":"TTL_ARCHIVE","objectType":"WorkOrder","datasetName":"wo_archive","status":"SUCCEEDED","snapshotId":"100","exportedRows":5,"prunedRows":5,"skippedReferencedRows":1,"skippedActiveRows":0}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	runCLI := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(append(args, "--oms", srv.URL, "--actor", "alice"))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("args %v failed: %v stderr=%s", args, err, errBuf.String())
		}
		return out.String()
	}

	if got := runCLI("materialize", "list", "mro"); !strings.Contains(got, "wo_iceberg") || !strings.Contains(got, "42") {
		t.Fatalf("unexpected list output: %s", got)
	}
	if got := runCLI("materialize", "create", "mro", "--object-type", "WorkOrder", "--dataset", "wo_snap", "--mode", "FULL"); !strings.Contains(got, "mat_2") {
		t.Fatalf("unexpected create output: %s", got)
	}
	if got := runCLI("materialize", "run", "mro", "mat_1"); !strings.Contains(got, "exported=10") || !strings.Contains(got, "snapshot=99") {
		t.Fatalf("unexpected run output: %s", got)
	}
	if got := runCLI("materialize", "ttl-run", "mro", "WorkOrder"); !strings.Contains(got, "pruned=5") || !strings.Contains(got, "skippedRef=1") {
		t.Fatalf("unexpected ttl-run output: %s", got)
	}
	if got := runCLI("materialize", "runs", "mro"); !strings.Contains(got, "TTL_ARCHIVE") || !strings.Contains(got, "1/0") {
		t.Fatalf("unexpected runs output: %s", got)
	}
}
