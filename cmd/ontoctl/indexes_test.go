package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIndexesShowsProgressAndFailures(t *testing.T) {
	var calls []string
	failed := `{"name":"qx_b","objectType":"WorkOrder","fields":[{"field":"note"}],"status":"FAILED","attempts":2,"error":"index row too large","nextAttemptAt":"2026-12-18T10:00:00Z"}`
	body := `{"ontology":"mro","version":3,"indexes":[
 {"name":"qx_a","objectType":"WorkOrder","fields":[{"field":"status"},{"field":"priority","direction":"desc"}],"status":"BUILDING","attempts":1,
  "progress":{"phase":"building index: scanning table","unit":"blocks","done":50,"total":200}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `{"name":"qx_b","status":"PENDING"}`)
			return
		}
		_, _ = io.WriteString(w, body+`]}`)
	}))
	defer srv.Close()

	out, err := run("indexes", "mro", "--oms", srv.URL, "--retry", "qx_b")
	if err != nil || !strings.Contains(out, "status, priority desc") || !strings.Contains(out, "building index: scanning table; 25% of 200 blocks") {
		t.Errorf("running build: %v\n%s", err, out)
	}
	if want := "POST /api/v1/ontologies/mro/indexes/qx_b/retry | GET /api/v1/ontologies/mro/indexes"; strings.Join(calls, " | ") != want {
		t.Errorf("calls = %v", calls)
	}

	body += "," + failed
	out, err = run("indexes", "mro", "--oms", srv.URL)
	if !errors.Is(err, errFailed) || !strings.Contains(out, "index row too large; next attempt at 2026-12-18") {
		t.Errorf("failed build: %v\n%s", err, out)
	}
}

func TestDDLPrintsDeclaredIndexes(t *testing.T) {
	out, err := run("ddl", "../../examples/ontology")
	if err != nil || !strings.Contains(out, `CREATE INDEX CONCURRENTLY "qx_mro__work_order_status_priority_`) {
		t.Errorf("ddl: %v, declared indexes missing", err)
	}
}
