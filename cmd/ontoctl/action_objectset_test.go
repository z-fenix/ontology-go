package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlActionUndoAndObjectSetCLI(t *testing.T) {
	var seenUndoBody map[string]any
	var seenCreateBody map[string]any
	var seenShareBody map[string]any
	var seenDeletePath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/actionRuns/act_123/undo":
			_ = json.NewDecoder(r.Body).Decode(&seenUndoBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"undoActionRid":         "act_undo_999",
				"revertedActionRid":     "act_123",
				"status":                "COMMITTED",
				"ontologyVersion":       1,
				"compensatedWritebacks": []string{"erp_sync"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/savedObjectSets":
			_ = json.NewDecoder(r.Body).Decode(&seenCreateBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectSetId": "sos_abc",
				"name":        "Critical Orders",
				"kind":        "STATIC",
				"resultType":  "WorkOrder",
				"visibility":  "PRIVATE",
				"myRole":      "OWNER",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/savedObjectSets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"objectSetId": "sos_abc",
					"name":        "Critical Orders",
					"kind":        "STATIC",
					"resultType":  "WorkOrder",
					"visibility":  "SHARED",
					"myRole":      "OWNER",
				}},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/ontologies/mro/savedObjectSets/sos_abc/shares":
			_ = json.NewDecoder(r.Body).Decode(&seenShareBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": seenShareBody["shares"]})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/ontologies/mro/savedObjectSets/sos_abc":
			seenDeletePath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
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

	undoOut := run("action", "undo", "mro", "act_123", "--action", srv.URL, "--actor", "alice", "--groups", "sys_admin", "--reason", "operator error", "--force")
	if !strings.Contains(undoOut, "act_undo_999") || seenUndoBody["reason"] != "operator error" || seenUndoBody["force"] != true {
		t.Fatalf("unexpected undo output=%q body=%+v", undoOut, seenUndoBody)
	}

	createOut := run("objectset", "create", "mro", "--query", srv.URL, "--actor", "alice", "--name", "Critical Orders", "--kind", "STATIC", "--type", "WorkOrder", "--pks", "WO-1,WO-2")
	if !strings.Contains(createOut, "sos_abc") || seenCreateBody["kind"] != "STATIC" {
		t.Fatalf("unexpected create output=%q body=%+v", createOut, seenCreateBody)
	}

	listOut := run("objectset", "list", "mro", "--query", srv.URL, "--actor", "alice")
	if !strings.Contains(listOut, "sos_abc") || !strings.Contains(listOut, "Critical Orders") {
		t.Fatalf("unexpected list output=%q", listOut)
	}

	shareOut := run("objectset", "share", "mro", "sos_abc", "--query", srv.URL, "--actor", "alice", "--grant", "USER:bob:VIEWER", "--grant", "GROUP:ops:EDITOR", "--visibility", "SHARED")
	if !strings.Contains(shareOut, "updated 2 share(s)") || seenShareBody["visibility"] != "SHARED" {
		t.Fatalf("unexpected share output=%q body=%+v", shareOut, seenShareBody)
	}

	delOut := run("objectset", "delete", "mro", "sos_abc", "--query", srv.URL, "--actor", "alice")
	if !strings.Contains(delOut, "deleted sos_abc") || seenDeletePath != "/api/v1/ontologies/mro/savedObjectSets/sos_abc" {
		t.Fatalf("unexpected delete output=%q path=%q", delOut, seenDeletePath)
	}
}
