package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlFnCommands(t *testing.T) {
	var calls []string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		lastBody = nil
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/logs") {
			_, _ = w.Write([]byte(`{"logs":"line1\nline2\n"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(append([]string{"fn", "--oms", srv.URL, "--ontology", "supply_chain"}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl fn %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	run("list")
	run("get", "sc_fn")
	run("release", "sc_fn", "--image", "registry.local/sc-fn:v2", "--version", "v2", "--replicas", "2", "--cpu", "500", "--memory", "256")
	if lastBody["driver"] != "DOCKER" || lastBody["imageRef"] != "registry.local/sc-fn:v2" {
		t.Fatalf("unexpected release payload: %v", lastBody)
	}
	run("rollout", "sc_fn", "--canary", "v2", "--weight", "20", "--group", "canary_testers", "--branch", "feat-v2")
	if lastBody["canaryVersion"] != "v2" || lastBody["canaryWeight"] != float64(20) {
		t.Fatalf("unexpected rollout payload: %v", lastBody)
	}
	run("promote", "sc_fn", "--version", "v2")
	run("rollback", "sc_fn", "--to", "v1", "--reason", "latency")
	logsOut := run("logs", "sc_fn", "--version", "v2", "--tail", "50")
	if !strings.Contains(logsOut, "line1") || !strings.Contains(logsOut, "line2") {
		t.Fatalf("unexpected logs output: %q", logsOut)
	}
	run("retire", "sc_fn", "--version", "v1")
	run("rotate-token", "sc_fn")

	wantSuffixes := []string{
		"GET /api/v1/ontologies/supply_chain/functions/packages",
		"GET /api/v1/ontologies/supply_chain/functions/packages/sc_fn",
		"POST /api/v1/ontologies/supply_chain/functions/packages/sc_fn/releases",
		"PUT /api/v1/ontologies/supply_chain/functions/packages/sc_fn/rollout",
		"POST /api/v1/ontologies/supply_chain/functions/packages/sc_fn/promote",
		"POST /api/v1/ontologies/supply_chain/functions/packages/sc_fn/rollback",
		"GET /api/v1/ontologies/supply_chain/functions/packages/sc_fn/releases/v2/logs",
		"POST /api/v1/ontologies/supply_chain/functions/packages/sc_fn/releases/v1/retire",
		"POST /api/v1/ontologies/supply_chain/functions/packages/sc_fn/rotate-token",
	}
	if len(calls) != len(wantSuffixes) {
		t.Fatalf("calls = %v, want %v", calls, wantSuffixes)
	}
	for i, want := range wantSuffixes {
		if calls[i] != want {
			t.Errorf("call[%d] = %q, want %q", i, calls[i], want)
		}
	}
}
