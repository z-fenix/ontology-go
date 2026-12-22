package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuiverCLICommands(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/supply_chain/quiverBoards":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"boardId": "qvb_1", "name": "Delay Triage", "visibility": "SHARED", "myRole": "OWNER", "createdBy": "alice", "cards": []any{map[string]any{"id": "c1"}}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/supply_chain/quiverBoards":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"boardId": "qvb_new", "name": "Ops Board", "visibility": "ORG"})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/ontologies/supply_chain/quiverBoards/qvb_1/shares":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"principalKind": "GROUP", "principalId": "ops", "role": "VIEWER"}}})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/ontologies/supply_chain/quiverBoards/qvb_1":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected route: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	listOut := run("quiver", "list", "supply_chain", "--query", srv.URL)
	if !strings.Contains(listOut, "qvb_1") || !strings.Contains(listOut, "Delay Triage") {
		t.Fatalf("unexpected quiver list output:\n%s", listOut)
	}

	createOut := run("quiver", "create", "supply_chain", "--query", srv.URL, "--name", "Ops Board", "--visibility", "ORG")
	if !strings.Contains(createOut, "qvb_new") {
		t.Fatalf("unexpected quiver create output:\n%s", createOut)
	}

	shareOut := run("quiver", "share", "supply_chain", "qvb_1", "--query", srv.URL, "--grant", "GROUP:ops:VIEWER")
	if !strings.Contains(shareOut, "VIEWER") {
		t.Fatalf("unexpected quiver share output:\n%s", shareOut)
	}

	delOut := run("quiver", "delete", "supply_chain", "qvb_1", "--query", srv.URL)
	if !strings.Contains(delOut, "deleted quiver board qvb_1") {
		t.Fatalf("unexpected quiver delete output:\n%s", delOut)
	}
}
