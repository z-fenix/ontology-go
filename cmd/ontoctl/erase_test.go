package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlEraseObjectAndTombstones(t *testing.T) {
	var seenMethod, seenPath, seenJust string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenPath = r.URL.Path
		seenJust = r.Header.Get("X-Justification")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/erase"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             "ers_cli123",
				"receiptSha256":  "abc123deadbeef",
				"suppressResync": true,
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/erasure/tombstones"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tombstones": []map[string]any{
					{"objectType": "WorkOrder", "pk": "WO-55", "receiptId": "ers_cli123", "erasedBy": "alice", "erasedAt": "2026-12-21T00:00:00Z"},
				},
			})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/erasure/tombstones/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"cleared": "WorkOrder/WO-55"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	cmd := newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{"erase", "object", "mro", "WorkOrder", "WO-55", "--action", srv.URL, "--actor", "alice", "--justification", "GDPR deletion request #7788"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl erase object failed: %v (stderr=%s)", err, stderr.String())
	}
	if seenMethod != http.MethodPost || seenPath != "/api/v1/ontologies/mro/objects/WorkOrder/WO-55/erase" || seenJust != "GDPR deletion request #7788" {
		t.Fatalf("unexpected erase call: %s %s just=%q", seenMethod, seenPath, seenJust)
	}
	if !strings.Contains(stdout.String(), "ers_cli123") {
		t.Fatalf("expected receipt id in stdout, got %q", stdout.String())
	}

	stdout.Reset()
	cmd = newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{"erase", "tombstones", "mro", "--action", srv.URL, "--actor", "alice"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl erase tombstones failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "WO-55") {
		t.Fatalf("expected WO-55 in tombstone table, got %q", stdout.String())
	}

	stdout.Reset()
	cmd = newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{"erase", "tombstones", "mro", "--clear", "WorkOrder/WO-55", "--action", srv.URL, "--actor", "alice"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl erase tombstones --clear failed: %v", err)
	}
	if seenMethod != http.MethodDelete || seenPath != "/api/v1/ontologies/mro/erasure/tombstones/WorkOrder/WO-55" {
		t.Fatalf("unexpected clear call: %s %s", seenMethod, seenPath)
	}
}
