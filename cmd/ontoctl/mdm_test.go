package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMDMSubcommands(t *testing.T) {
	var seenPaths []string
	var seenMethods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethods = append(seenMethods, r.Method)
		seenPaths = append(seenPaths, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/duplicates/scan"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType": "Supplier", "threshold": 0.78, "scannedObjects": 1200,
				"candidatePairsEvaluated": 14, "matchedPairs": 3, "newlyCreated": 2,
				"reactivated": 1, "suppressedDismissed": 4,
			})
		case strings.HasSuffix(r.URL.Path, "/duplicates/candidates"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType": "Supplier", "status": "PENDING_REVIEW",
				"candidates": []any{
					map[string]any{
						"left": map[string]any{"pk": "SUP-1"}, "right": map[string]any{"pk": "SUP-2"},
						"score": 0.91, "status": "PENDING_REVIEW",
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/duplicates/candidates/dismiss"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"leftPk": "SUP-1", "rightPk": "SUP-2", "status": "DISMISSED", "pairFingerprint": "abc123",
			})
		case strings.HasSuffix(r.URL.Path, "/duplicates/preview-merge"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType": "Supplier",
				"fields": []any{
					map[string]any{"property": "creditLimit", "strategy": "SOURCE_PRIORITY", "winnerPk": "SUP-2", "resolvedValue": 90000, "explanation": "highest priority source erp_master"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	out1 := run("mdm", "scan", "Supplier", "--query-url", srv.URL, "--ontology", "supply", "--max-objects", "50000", "--actor", "alice")
	if !strings.Contains(out1, "scanned=1200") || !strings.Contains(out1, "reactivated=1") {
		t.Fatalf("unexpected scan output: %s", out1)
	}
	out2 := run("mdm", "candidates", "Supplier", "--query-url", srv.URL, "--ontology", "supply", "--status", "PENDING_REVIEW", "--limit", "25", "--actor", "alice")
	if !strings.Contains(out2, "SUP-1 <-> SUP-2") {
		t.Fatalf("unexpected candidates output: %s", out2)
	}
	out3 := run("mdm", "dismiss", "Supplier", "--query-url", srv.URL, "--ontology", "supply", "--left", "SUP-1", "--right", "SUP-2", "--reason", "distinct legal entities", "--actor", "alice")
	if !strings.Contains(out3, "DISMISSED") || !strings.Contains(out3, "abc123") {
		t.Fatalf("unexpected dismiss output: %s", out3)
	}
	out4 := run("mdm", "preview", "Supplier", "--query-url", srv.URL, "--ontology", "supply", "--target", "SUP-1", "--source", "SUP-2", "--actor", "alice")
	if !strings.Contains(out4, "SOURCE_PRIORITY") || !strings.Contains(out4, "SUP-2") {
		t.Fatalf("unexpected preview output: %s", out4)
	}
	if len(seenPaths) != 4 || seenMethods[1] != http.MethodGet || !strings.Contains(seenPaths[1], "limit=25") {
		t.Fatalf("unexpected requests: methods=%v paths=%v", seenMethods, seenPaths)
	}
}
