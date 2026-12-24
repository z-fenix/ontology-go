package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/audit"
)

func TestCompassCLI(t *testing.T) {
	var seenMethods, seenPaths, seenJust []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethods = append(seenMethods, r.Method)
		seenPaths = append(seenPaths, r.URL.RequestURI())
		seenJust = append(seenJust, r.Header.Get(audit.HeaderJustification))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects":
			_, _ = w.Write([]byte(`{"projects":[{"id":"prj_1","slug":"ops-root","displayName":"Ops Root","depth":0,"effectiveMarkings":["SECRET"],"resourceCount":2}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/ops-root/trash":
			_, _ = w.Write([]byte(`{"trashed":true,"projectIds":["prj_1"],"purgeAfter":"2027-01-24T00:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/trash":
			_, _ = w.Write([]byte(`{"projects":[{"id":"prj_1","slug":"ops-root","displayName":"Ops Root","trashedBy":"alice","daysRemaining":30}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/ops-root/restore":
			_, _ = w.Write([]byte(`{"id":"prj_1","slug":"ops-root","displayName":"Ops Root"}`))
		case r.Method == http.MethodDelete && r.URL.RequestURI() == "/api/v1/projects/ops-root?permanent=true":
			_, _ = w.Write([]byte(`{"deleted":"ops-root","permanent":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) (string, error) {
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	out, err := run("compass", "list", "--oms", srv.URL, "--actor", "alice")
	if err != nil || !strings.Contains(out, "ops-root") || !strings.Contains(out, "SECRET") {
		t.Fatalf("compass list failed: out=%q err=%v", out, err)
	}
	out, err = run("compass", "trash", "ops-root", "--oms", srv.URL, "--actor", "alice")
	if err != nil || !strings.Contains(out, "moved 1 Compass folder") {
		t.Fatalf("compass trash failed: out=%q err=%v", out, err)
	}
	out, err = run("compass", "list-trash", "--oms", srv.URL, "--actor", "alice")
	if err != nil || !strings.Contains(out, "ops-root") || !strings.Contains(out, "30") {
		t.Fatalf("compass list-trash failed: out=%q err=%v", out, err)
	}
	out, err = run("compass", "restore", "ops-root", "--oms", srv.URL, "--actor", "alice")
	if err != nil || !strings.Contains(out, "restored Compass folder ops-root") {
		t.Fatalf("compass restore failed: out=%q err=%v", out, err)
	}
	if _, err := run("compass", "purge", "ops-root", "--oms", srv.URL, "--actor", "alice"); err == nil {
		t.Fatal("expected compass purge without --justification to fail")
	}
	out, err = run("compass", "purge", "ops-root", "--oms", srv.URL, "--actor", "alice", "--justification", "Compliance ticket #404 permanent purge")
	if err != nil || !strings.Contains(out, "permanently purged Compass folder ops-root") {
		t.Fatalf("compass purge failed: out=%q err=%v", out, err)
	}
	if len(seenJust) < 5 || seenJust[4] != "Compliance ticket #404 permanent purge" {
		t.Fatalf("expected X-Justification header propagated on purge, got %+v", seenJust)
	}
}
