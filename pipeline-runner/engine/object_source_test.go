package engine_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/pipeline-runner/engine"
)

// workOrderSource is what oms and automate-service send for the work orders of the example ontology:
// internal/pipeline checks the file.
func workOrderSource(t *testing.T) engine.ObjectSourceMeta {
	t.Helper()
	raw, err := os.ReadFile("testdata/work_order_source.json")
	if err != nil {
		t.Fatal(err)
	}
	var sources map[string]engine.ObjectSourceMeta
	if err := json.Unmarshal(raw, &sources); err != nil {
		t.Fatal(err)
	}
	return sources["WorkOrder"]
}

func workOrderJob(meta engine.ObjectSourceMeta, mode string, source engine.NodeConfig, watermarkColumn, watermark string) engine.JobRequest {
	source.SourceKind, source.ObjectType = "OBJECT_TYPE", "WorkOrder"
	return engine.JobRequest{
		RunID: "run_orders", OrgID: "acme", Ontology: "mro", Mode: mode, Limit: 50,
		ObjectSources: map[string]engine.ObjectSourceMeta{"WorkOrder": meta},
		Definition: engine.PipelineDefinition{ID: "pipe_orders", APIName: "orders", WatermarkColumn: watermarkColumn, WatermarkValue: watermark,
			Nodes: []engine.PipelineNode{
				{ID: "src", Kind: engine.NodeSource, Config: source},
				{ID: "of_aircraft", Kind: engine.NodeFilter, Config: engine.NodeConfig{Field: "tailNumber", Op: "neq", Value: "B-9999"}},
				{ID: "out", Kind: engine.NodeOutput, Config: engine.NodeConfig{TargetKind: "OBJECT_TYPE", TargetObjectType: "WorkOrder"}},
			},
			Edges: []engine.PipelineEdge{{ID: "e1", Source: "src", Target: "of_aircraft"}, {ID: "e2", Source: "of_aircraft", Target: "out"}}},
	}
}

// Without the columns of its properties, an object type with capital letters in them cannot be read.
func TestObjectSourcesWithoutColumnNamesAreRefused(t *testing.T) {
	s := tcpSource(t)
	eng := &engine.Engine{Cfg: engine.Config{LocalPGDSN: "postgres://onto:pw@" + s.host + "/ontology?sslmode=disable"}}
	complete := workOrderSource(t)
	older, partial := complete, complete
	older.ColumnNames = nil
	partial.ColumnNames = map[string]string{"workOrderId": "work_order_id"}
	for name, meta := range map[string]engine.ObjectSourceMeta{"older": older, "partial": partial} {
		_, err := eng.Execute(t.Context(), workOrderJob(meta, "PREVIEW", engine.NodeConfig{}, "", ""))
		var apiErr *engine.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "OBJECT_COLUMNS_MISSING" || !strings.Contains(apiErr.Message, "upgrade oms and automate-service") {
			t.Errorf("%s request: %v; want OBJECT_COLUMNS_MISSING", name, err)
		}
	}
	if n := s.calls.Load(); n != 0 {
		t.Errorf("%d connections to the database", n)
	}
}

func TestObjectSourcesReadTheColumnsOfPropertiesLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_DB_DSN not set")
	}
	db := openSQL(t, "pgx", dsn)
	meta := workOrderSource(t)
	meta.TableName = "obj.object_source__work_order" // not the table of a deployment
	drop := `DROP TABLE IF EXISTS ` + meta.TableName
	t.Cleanup(func() { execSQL(t, db, drop) })
	// The columns that internal/objstore declares for the object type.
	execSQL(t, db, drop, `CREATE SCHEMA IF NOT EXISTS obj`,
		`CREATE TABLE `+meta.TableName+` ("_org_id" TEXT NOT NULL DEFAULT 'acme', "_deleted" BOOLEAN NOT NULL DEFAULT false, "_updated_at" TIMESTAMPTZ NOT NULL,
  work_order_id TEXT, summary TEXT, description TEXT, status TEXT, priority INTEGER, tail_number TEXT, technician_id TEXT, due_at TIMESTAMPTZ, estimated_cost NUMERIC(14,2))`,
		`INSERT INTO `+meta.TableName+` ("_updated_at", work_order_id, summary, status, priority, tail_number, technician_id, due_at, estimated_cost) VALUES
  ('2026-03-03T12:00:00Z', 'WO-1', 'Tyre', 'OPEN', 3, 'B-1001', 'T-1', '2026-04-01T12:00:00Z', 1200.50),
  ('2026-03-02T12:00:00Z', 'WO-2', 'Pump', 'OPEN', 4, 'B-1002', 'T-2', '2026-04-02T12:00:00Z', 80),
  ('2026-03-01T12:00:00Z', 'WO-3', 'Seat', 'OPEN', 1, 'B-1001', NULL, '2026-04-03T12:00:00Z', NULL),
  ('2026-03-04T12:00:00Z', 'WO-4', 'Sold', 'OPEN', 1, 'B-9999', NULL, '2026-04-04T12:00:00Z', NULL)`,
		`INSERT INTO `+meta.TableName+` ("_updated_at", "_deleted", work_order_id, tail_number) VALUES ('2026-03-05T12:00:00Z', true, 'WO-5', 'B-1001')`)

	eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn}}
	ids := func(rows []map[string]any) string {
		var out []string
		for _, row := range rows {
			out = append(out, fmt.Sprint(row["workOrderId"]))
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	preview := func(t *testing.T, source engine.NodeConfig, column, value string) *engine.PreviewResult {
		t.Helper()
		res, err := eng.Execute(t.Context(), workOrderJob(meta, "PREVIEW", source, column, value))
		if err != nil {
			t.Fatalf("watermark %q %q: %v", column, value, err)
		}
		return res.Preview
	}

	all := preview(t, engine.NodeConfig{}, "", "")
	if got := ids(all.PreviewRows); got != "WO-1 WO-2 WO-3" {
		t.Errorf("rows = %q", got)
	}
	properties := []string{"workOrderId", "summary", "description", "status", "priority", "tailNumber", "technicianId", "dueAt", "estimatedCost"}
	if !slices.Equal(all.Columns, properties) {
		t.Errorf("columns = %q; want the properties %q", all.Columns, properties)
	}

	for _, tc := range []struct{ pipeline, node, value, want string }{
		{"workOrderId", "", "WO-1", "WO-2 WO-3"},
		{"_updated_at", "", "2026-03-02", "WO-1 WO-2"},
		{"workOrderId", "_updated_at", "2026-03-03", "WO-1"}, // the node's own column counts
		{"_updated_at", "workOrderId", "WO-2", "WO-3"},
		{"batchSeq", "", "7", "WO-1 WO-2 WO-3"}, // the watermark of another source
	} {
		res := preview(t, engine.NodeConfig{WatermarkColumn: tc.node}, tc.pipeline, tc.value)
		if got := ids(res.PreviewRows); got != tc.want {
			t.Errorf("watermark %q, of the node %q, after %q: rows = %q; want %q", tc.pipeline, tc.node, tc.value, got, tc.want)
		}
	}

	// The next run starts where the last one ended.
	var written engine.MaterializeRequest
	oms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		written = engine.MaterializeRequest{}
		if err := json.NewDecoder(r.Body).Decode(&written); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(engine.MaterializeResult{Status: "SUCCEEDED", OutputRows: len(written.Rows)})
	}))
	t.Cleanup(oms.Close)
	var lookback string
	var progress *engine.Progress
	run := func(column, watermark string) *engine.PipelineRun {
		t.Helper()
		job := workOrderJob(meta, "RUN", engine.NodeConfig{}, column, watermark)
		job.CallbackURL, job.Definition.WatermarkLookback, job.Progress = oms.URL, lookback, progress
		res, err := eng.Execute(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		if res.Run.Status != "SUCCEEDED" {
			t.Fatalf("run = %s: %s", res.Run.Status, res.Run.ErrorMessage)
		}
		progress = res.Progress
		return res.Run
	}
	first := run("dueAt", "")
	if got := ids(written.Rows); got != "WO-1 WO-2 WO-3" || first.WatermarkAfter == "" {
		t.Fatalf("first run: rows = %q, watermark = %q", got, first.WatermarkAfter)
	}
	for _, row := range written.Rows {
		if row["workOrderId"] == "WO-1" && (row["tailNumber"] != "B-1001" || row["technicianId"] != "T-1" || row["dueAt"] == nil || row["estimatedCost"] == nil) {
			t.Errorf("WO-1 = %v", row)
		}
	}
	execSQL(t, db, `INSERT INTO `+meta.TableName+` ("_updated_at", work_order_id, tail_number, due_at) VALUES ('2026-03-06T12:00:00Z', 'WO-6', 'B-1003', '2026-04-06T12:00:00Z')`)
	second := run("dueAt", first.WatermarkAfter)
	if got := ids(written.Rows); got != "WO-6" || second.WatermarkAfter <= first.WatermarkAfter {
		t.Errorf("second run: rows = %q, watermark %q after %q", got, second.WatermarkAfter, first.WatermarkAfter)
	}

	// The rows do not contain when an object changed, and the filter drops WO-4, which changed last.
	execSQL(t, db, `UPDATE `+meta.TableName+` SET "_updated_at" = '2026-03-07T12:00:00Z' WHERE work_order_id = 'WO-4'`)
	watermark := run("_updated_at", "").WatermarkAfter
	if got := ids(written.Rows); got != "WO-1 WO-2 WO-3 WO-6" {
		t.Errorf("all changes: rows = %q", got)
	}
	for _, row := range written.Rows {
		if _, listed := row["_updated_at"]; listed {
			t.Errorf("row = %v; want the properties only", row)
		}
	}
	if after := run("_updated_at", watermark).WatermarkAfter; len(written.Rows) != 0 || after != watermark {
		t.Errorf("no changes since %q: rows = %v, watermark %q", watermark, written.Rows, after)
	}
	execSQL(t, db, `UPDATE `+meta.TableName+` SET "_updated_at" = '2026-03-07T12:00:00.5Z' WHERE work_order_id = 'WO-2'`)
	watermark = run("_updated_at", watermark).WatermarkAfter
	if got := ids(written.Rows); got != "WO-2" {
		t.Errorf("one change: rows = %q", got)
	}
	if run("_updated_at", watermark); len(written.Rows) != 0 {
		t.Errorf("no changes since %q: rows = %v", watermark, written.Rows)
	}

	// A transaction that took long commits changes with an earlier time.
	lookback = "24h"
	if run("_updated_at", watermark); ids(written.Rows) != "WO-2" { // all of it once
		t.Errorf("a new look-back: rows = %q", ids(written.Rows))
	}
	execSQL(t, db, `UPDATE `+meta.TableName+` SET "_updated_at" = '2026-03-07T11:00:00Z' WHERE work_order_id = 'WO-3'`)
	if after := run("_updated_at", watermark).WatermarkAfter; ids(written.Rows) != "WO-3" || after != watermark {
		t.Errorf("a late change: rows = %q, watermark %q after %q", ids(written.Rows), after, watermark)
	}
	execSQL(t, db, `UPDATE `+meta.TableName+` SET "_updated_at" = '2026-03-07T11:30:00Z' WHERE work_order_id = 'WO-1'`)
	if run("_updated_at", watermark); ids(written.Rows) != "WO-1" {
		t.Errorf("another late change: rows = %q", ids(written.Rows))
	}
	if run("_updated_at", watermark); len(written.Rows) != 0 {
		t.Errorf("no changes with a look-back: rows = %v", written.Rows)
	}
}
