package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type branchCall struct {
	method, path, auth string
	body               map[string]any
}

// fakeBranchOMS answers each "METHOD path" with a canned status and JSON body and records calls.
type fakeBranchOMS struct {
	mu    sync.Mutex
	calls []branchCall
	resp  map[string]func() (int, any)
}

func newFakeBranchOMS(t *testing.T, resp map[string]func() (int, any)) (*httptest.Server, *fakeBranchOMS) {
	t.Helper()
	f := &fakeBranchOMS{resp: resp}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("%s %s: bad body: %v", r.Method, r.URL.Path, err)
			}
		}
		f.mu.Lock()
		f.calls = append(f.calls, branchCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), body})
		f.mu.Unlock()
		h, ok := resp[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"errorCode": "NOT_FOUND", "message": "no route " + r.URL.Path})
			return
		}
		status, out := h()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

func reply(status int, body any) func() (int, any) {
	return func() (int, any) { return status, body }
}

var branchJSON = map[string]any{
	"ontology": "mro", "name": "feature-x", "parentBranch": "main", "baseVersion": 3, "headVersion": 4,
	"status": "OPEN", "createdBy": "alice", "createdAt": "2026-12-08T10:00:00Z",
}

const branchBase = "/api/v1/ontologies/mro/branches"

func TestBranchCreateAndList(t *testing.T) {
	t.Setenv("ONTO_TOKEN", "tok")
	srv, f := newFakeBranchOMS(t, map[string]func() (int, any){
		"POST " + branchBase: reply(http.StatusCreated, branchJSON),
		"GET " + branchBase:  reply(http.StatusOK, map[string]any{"branches": []any{branchJSON}}),
	})
	out, err := run("branch", "create", "feature-x", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "created branch feature-x from main version 3") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if c := f.calls[0]; c.body["name"] != "feature-x" || c.auth != "Bearer tok" {
		t.Errorf("create request = %+v", c)
	}
	out, err = run("branch", "list", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "NAME") || !strings.Contains(out, "feature-x") || !strings.Contains(out, "OPEN") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	out, err = run("branch", "list", "--oms", srv.URL, "--format", "json")
	var parsed struct {
		Branches []branchInfo `json:"branches"`
	}
	if err != nil || json.Unmarshal([]byte(out), &parsed) != nil || len(parsed.Branches) != 1 || parsed.Branches[0].HeadVersion != 4 {
		t.Fatalf("list json: %v\n%s", err, out)
	}
}

func TestBranchShowIncludesDiff(t *testing.T) {
	srv, _ := newFakeBranchOMS(t, map[string]func() (int, any){
		"GET " + branchBase + "/feature-x": reply(http.StatusOK, branchJSON),
		"GET " + branchBase + "/feature-x/diff": reply(http.StatusOK, map[string]any{"changes": []map[string]any{
			{"kind": "add_property", "path": "objectTypes.WorkOrder.properties.note"},
		}}),
	})
	out, err := run("branch", "show", "feature-x", "--oms", srv.URL)
	if err != nil {
		t.Fatalf("show: %v\n%s", err, out)
	}
	for _, want := range []string{"branch feature-x (OPEN) of mro", "forked from main version 3", "1 change(s)", "add_property"} {
		if !strings.Contains(out, want) {
			t.Errorf("show output lacks %q:\n%s", want, out)
		}
	}
}

func TestBranchPublishSendsSources(t *testing.T) {
	srv, f := newFakeBranchOMS(t, map[string]func() (int, any){
		"POST " + branchBase + "/feature-x/versions": reply(http.StatusCreated, map[string]any{"version": 5, "status": "ACTIVE"}),
	})
	out, err := run("branch", "publish", "feature-x", "../../examples/ontology", "--oms", srv.URL, "--git-commit", "abc")
	if err != nil || !strings.Contains(out, "published branch feature-x version 5 (ACTIVE)") {
		t.Fatalf("publish: %v\n%s", err, out)
	}
	body := f.calls[0].body
	files, _ := body["files"].([]any)
	if body["gitCommit"] != "abc" || len(files) < 8 {
		t.Errorf("publish body: commit=%v files=%d", body["gitCommit"], len(files))
	}
}

func TestBranchMergeConflictsExitNonZero(t *testing.T) {
	base, ours := "a", "b"
	srv, _ := newFakeBranchOMS(t, map[string]func() (int, any){
		"POST " + branchBase + "/feature-x/merge": reply(http.StatusConflict, map[string]any{"conflicts": []map[string]any{
			{"path": "object-types/work-order.yaml", "base": base, "ours": ours, "theirs": "c"},
			{"path": "object-types/new.yaml", "ours": ours, "theirs": "c"},
		}}),
	})
	out, err := run("branch", "merge", "feature-x", "--oms", srv.URL)
	if !errors.Is(err, errFailed) {
		t.Fatalf("expected errFailed, got %v\n%s", err, out)
	}
	for _, want := range []string{"2 file(s)", "CONFLICT object-types/work-order.yaml (changed on both sides)",
		"CONFLICT object-types/new.yaml (added on both sides)", "nothing was published"} {
		if !strings.Contains(out, want) {
			t.Errorf("merge output lacks %q:\n%s", want, out)
		}
	}
}

func TestBranchMergeSuccessAndNotOpen(t *testing.T) {
	merged := true
	srv, _ := newFakeBranchOMS(t, map[string]func() (int, any){
		"POST " + branchBase + "/feature-x/merge": func() (int, any) {
			if merged {
				return http.StatusOK, map[string]any{"publish": map[string]any{"version": 7, "status": "ACTIVE"}}
			}
			return http.StatusConflict, map[string]any{"errorCode": "BRANCH_NOT_OPEN", "message": "branch \"feature-x\" is MERGED, not OPEN"}
		},
	})
	out, err := run("branch", "merge", "feature-x", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "merged branch feature-x: published mro version 7 (ACTIVE)") {
		t.Fatalf("merge: %v\n%s", err, out)
	}
	merged = false
	out, err = run("branch", "merge", "feature-x", "--oms", srv.URL)
	if !errors.Is(err, errFailed) || !strings.Contains(out, "merge rejected: BRANCH_NOT_OPEN") {
		t.Fatalf("second merge: %v\n%s", err, out)
	}
}

func TestBranchDelete(t *testing.T) {
	closed := map[string]any{}
	for k, v := range branchJSON {
		closed[k] = v
	}
	closed["status"] = "CLOSED"
	srv, f := newFakeBranchOMS(t, map[string]func() (int, any){
		"DELETE " + branchBase + "/feature-x": reply(http.StatusOK, closed),
	})
	out, err := run("branch", "delete", "feature-x", "--oms", srv.URL, "--ontology", "mro")
	if err != nil || !strings.Contains(out, "closed branch feature-x (CLOSED)") || f.calls[0].method != http.MethodDelete {
		t.Fatalf("delete: %v\n%s", err, out)
	}
	out, err = run("branch", "delete", "nope", "--oms", srv.URL)
	if !errors.Is(err, errFailed) || !strings.Contains(out, "delete rejected: NOT_FOUND") {
		t.Fatalf("delete unknown: %v\n%s", err, out)
	}
}

func TestBranchRequiresOMS(t *testing.T) {
	t.Setenv("ONTO_OMS_URL", "")
	if _, err := run("branch", "list"); err == nil || !strings.Contains(err.Error(), "--oms") {
		t.Errorf("missing --oms: %v", err)
	}
	if _, err := run("branch", "list", "--oms", "http://x", "--format", "yaml"); err == nil {
		t.Error("an unsupported format must be rejected")
	}
}
