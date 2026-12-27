package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMigrationsBackfillStatusAndResumeCLI(t *testing.T) {
	var resumed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/migrations/backfills":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobs": []map[string]any{
					{
						"id":                "mbf_001",
						"ontology":          "mro",
						"ontologyVersion":   10,
						"objectType":        "WorkOrder",
						"property":          "priorityBand",
						"mode":              "TRANSFORM_EXPR",
						"status":            "FAILED",
						"totalEstimated":    25000,
						"processedRows":     15000,
						"skippedEditedRows": 12,
						"lastPk":            "WO-15000",
						"lastError":         "transient lock timeout",
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/migrations/backfills/mbf_001/resume":
			resumed = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"job": map[string]any{
					"id":                "mbf_001",
					"ontology":          "mro",
					"ontologyVersion":   10,
					"objectType":        "WorkOrder",
					"property":          "priorityBand",
					"mode":              "TRANSFORM_EXPR",
					"status":            "PENDING",
					"totalEstimated":    25000,
					"processedRows":     15000,
					"skippedEditedRows": 12,
					"lastPk":            "WO-15000",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	var out, errBuf bytes.Buffer
	cmd := newRootCmd(&out, &errBuf)
	cmd.SetArgs([]string{"migrations", "backfill-status", "--oms", srv.URL, "--ontology", "mro"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("backfill-status failed: %v", err)
	}
	if !strings.Contains(out.String(), "mbf_001") || !strings.Contains(out.String(), "skippedEdited=12") {
		t.Fatalf("unexpected status output: %s", out.String())
	}

	out.Reset()
	cmd2 := newRootCmd(&out, &errBuf)
	cmd2.SetArgs([]string{"migrations", "backfill-status", "--oms", srv.URL, "--ontology", "mro", "--resume", "mbf_001"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("backfill-status --resume failed: %v", err)
	}
	if !resumed || !strings.Contains(out.String(), "Resumed backfill job mbf_001") {
		t.Fatalf("unexpected resume output: resumed=%v out=%s", resumed, out.String())
	}
}
