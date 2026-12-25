package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/query"
)

func TestReportSubscriptionAndSnapshotCLI(t *testing.T) {
	now := time.Now().UTC()
	next := now.Add(24 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/supply_chain/reports/rpt_1/subscriptions":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(query.LiveReportSubscription{
				ID:        "rsub_1",
				Name:      "Weekly Ops",
				CronExpr:  "0 8 * * 1",
				Timezone:  "Asia/Shanghai",
				Enabled:   true,
				NextRunAt: &next,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/supply_chain/reports/rpt_1/subscriptions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []query.LiveReportSubscription{{
					ID:                     "rsub_1",
					Name:                   "Weekly Ops",
					CronExpr:               "0 8 * * 1",
					Timezone:               "Asia/Shanghai",
					Enabled:                true,
					AttachPDFOnDirectEmail: true,
					NextRunAt:              &next,
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/supply_chain/reports/rpt_1/subscriptions/rsub_1/run":
			_ = json.NewEncoder(w).Encode(query.ReportSubscriptionRunResult{
				SubscriptionID:     "rsub_1",
				RecipientsResolved: 2,
				SnapshotsCreated:   2,
				GroupNoticesQueued: 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/supply_chain/reports/rpt_1/snapshots":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []query.LiveReportSnapshot{{
					ID:          "rsnp_alice",
					RecipientID: "alice",
					SizeBytes:   128,
					SHA256:      "abcdef1234567890",
					RenderedAt:  now,
					ExpiresAt:   next,
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/supply_chain/reports/snapshots/rsnp_alice/download":
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set(query.HeaderReportSHA256, "abcdef1234567890")
			_, _ = w.Write([]byte("%PDF-1.4\n%watermark\n%%EOF\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		var out, errBuf bytes.Buffer
		root := newRootCmd(&out, &errBuf)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("args %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	gotCreate := run("report", "subscription", "create", "supply_chain", "rpt_1",
		"--query", srv.URL, "--name", "Weekly Ops", "--cron", "0 8 * * 1",
		"--timezone", "Asia/Shanghai", "--users", "alice", "--attach-pdf-on-direct-email")
	if !strings.Contains(gotCreate, "rsub_1") {
		t.Fatalf("unexpected create output: %s", gotCreate)
	}

	gotList := run("report", "subscription", "list", "supply_chain", "rpt_1", "--query", srv.URL)
	if !strings.Contains(gotList, "Weekly Ops") {
		t.Fatalf("unexpected list output: %s", gotList)
	}

	gotRun := run("report", "subscription", "run", "supply_chain", "rpt_1", "rsub_1", "--query", srv.URL)
	if !strings.Contains(gotRun, "snapshots=2") {
		t.Fatalf("unexpected run output: %s", gotRun)
	}

	gotSnaps := run("report", "snapshot", "list", "supply_chain", "rpt_1", "--query", srv.URL)
	if !strings.Contains(gotSnaps, "rsnp_alice") {
		t.Fatalf("unexpected snapshot list output: %s", gotSnaps)
	}

	outPath := filepath.Join(t.TempDir(), "alice.pdf")
	gotDL := run("report", "snapshot", "download", "supply_chain", "rsnp_alice", "--query", srv.URL, "-o", outPath)
	if !strings.Contains(gotDL, "downloaded") {
		t.Fatalf("unexpected download output: %s", gotDL)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil || !bytes.HasPrefix(raw, []byte("%PDF-1.4")) {
		t.Fatalf("expected PDF bytes written to %s, got %q err=%v", outPath, string(raw), err)
	}
}
