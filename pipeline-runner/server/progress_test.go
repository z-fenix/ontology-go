package server_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/pipeline-runner/engine"
	"github.com/acme/ontology/pipeline-runner/server"
)

const pipelineID = "pipe_progress_check"

type deployment struct {
	t       *testing.T
	db      *sql.DB
	engine  *engine.Engine
	runner  *httptest.Server
	oms     *httptest.Server
	written []engine.MaterializeRequest
	onWrite func() int // returns the HTTP status of the answer
	runs    int
}

// newDeployment starts the service with the tables of the platform, as the migrations declare them.
func newDeployment(t *testing.T) *deployment {
	t.Helper()
	dsn, extensions := os.Getenv("ONTO_DB_DSN"), os.Getenv("ONTO_DUCKDB_EXTENSION_DIR")
	if dsn == "" || extensions == "" {
		t.Skip("ONTO_DB_DSN or ONTO_DUCKDB_EXTENSION_DIR not set")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	d := &deployment{t: t, db: db}
	var migrated bool
	if err := db.QueryRow(`SELECT to_regclass('pipeline.watermark_object') IS NOT NULL AND to_regclass('pipeline.dataset') IS NOT NULL AND to_regclass('pipeline.run_output') IS NOT NULL`).Scan(&migrated); err != nil {
		t.Fatal(err)
	}
	if !migrated {
		for _, name := range []string{"000027_pipeline_dag_and_quality", "000039_pipeline_watermark_rows", "000045_pipeline_late_rows", "000052_pipeline_datasets_and_runner_jobs", "000115_dataset_branch_snapshots", "000124_multi_output_pipelines"} {
			migration, err := os.ReadFile("../../migrations/" + name + ".up.sql")
			if err != nil {
				t.Fatal(err)
			}
			d.sql(string(migration))
		}
	}
	clean := func() {
		d.sql(`DELETE FROM pipeline.definition WHERE id = '` + pipelineID + `'`)
		d.sql(`DROP TABLE IF EXISTS staging.progress_check`)
	}
	clean()
	t.Cleanup(func() { clean(); db.Close() })
	d.sql(`CREATE SCHEMA IF NOT EXISTS staging`)
	d.sql(`CREATE TABLE staging.progress_check (id text, at int)`)
	d.sql(`INSERT INTO pipeline.definition (id, ontology, api_name) VALUES ('` + pipelineID + `', 'mro', 'progress_check')`)

	d.oms = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req engine.MaterializeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		d.written = append(d.written, req)
		if d.onWrite != nil {
			if status := d.onWrite(); status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(engine.MaterializeResult{Status: "SUCCEEDED", OutputRows: len(req.Rows)})
	}))
	t.Cleanup(d.oms.Close)
	eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: extensions, LocalPGDSN: dsn}}
	d.engine = eng
	d.runner = httptest.NewServer(server.New(eng, nil, dsn, "", "", 1).Handler())
	t.Cleanup(d.runner.Close)
	return d
}

func (d *deployment) sql(q string) {
	d.t.Helper()
	if _, err := d.db.Exec(q); err != nil {
		d.t.Fatalf("%v\n%s", err, q)
	}
}

func (d *deployment) text(q string, args ...any) string {
	d.t.Helper()
	var s string
	if err := d.db.QueryRow(q, args...).Scan(&s); err != nil {
		d.t.Fatalf("%v\n%s", err, q)
	}
	return s
}

func (d *deployment) watermark() string {
	d.t.Helper()
	return d.text(`SELECT watermark_value FROM pipeline.definition WHERE id = $1`, pipelineID)
}

// post sends a job from the saved watermark.
func (d *deployment) post(path, runID, lookback string) []byte {
	d.t.Helper()
	job := engine.JobRequest{RunID: runID, OrgID: "default", Ontology: "mro", CallbackURL: d.oms.URL, Limit: 100,
		Definition: engine.PipelineDefinition{ID: pipelineID, APIName: "progress_check", Ontology: "mro",
			WatermarkColumn: "at", WatermarkValue: d.watermark(), WatermarkLookback: lookback,
			Nodes: []engine.PipelineNode{
				{ID: "src", Kind: engine.NodeSource, Config: engine.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.progress_check"}},
				{ID: "one", Kind: engine.NodeOutput, Config: engine.NodeConfig{TargetKind: "OBJECT_TYPE", TargetObjectType: "One"}},
				{ID: "two", Kind: engine.NodeOutput, Config: engine.NodeConfig{TargetKind: "OBJECT_TYPE", TargetObjectType: "Two"}},
			},
			Edges: []engine.PipelineEdge{{ID: "e1", Source: "src", Target: "one"}, {ID: "e2", Source: "src", Target: "two"}}}}
	body, err := json.Marshal(job)
	if err != nil {
		d.t.Fatal(err)
	}
	res, err := http.Post(d.runner.URL+path, "application/json", bytes.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	defer res.Body.Close()
	var answer bytes.Buffer
	if _, err := answer.ReadFrom(res.Body); err != nil || res.StatusCode >= 300 {
		d.t.Fatalf("%s: %d %s, %v", path, res.StatusCode, answer.String(), err)
	}
	return answer.Bytes()
}

// run returns the status of a run and the ids of the rows that each output got.
func (d *deployment) run(lookback string) (status, rows string) {
	d.t.Helper()
	d.runs++
	id := fmt.Sprint("prun_progress_", d.runs)
	d.sql(`INSERT INTO pipeline.run (id, pipeline_id, ontology, pipeline_name, status) VALUES ('` + id + `', '` + pipelineID + `', 'mro', 'progress_check', 'QUEUED')`)
	d.written = nil
	d.post("/v1/jobs", id, lookback)
	for range 600 {
		status = d.text(`SELECT status FROM pipeline.run WHERE id = $1`, id)
		if status != "QUEUED" && status != "RUNNING" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var outputs []string
	for _, w := range d.written {
		outputs = append(outputs, ids(w.Rows))
	}
	return status, strings.Join(outputs, " | ")
}

func ids(rows []map[string]any) string {
	var out []string
	for _, row := range rows {
		out = append(out, fmt.Sprint(row["id"]))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func (d *deployment) want(when, lookback, rows, watermark string) {
	d.t.Helper()
	status, got := d.run(lookback)
	if status != "SUCCEEDED" || got != rows || d.watermark() != watermark {
		d.t.Fatalf("%s: %s, rows %q, watermark %q; want %q and %q", when, status, got, d.watermark(), rows, watermark)
	}
}

func TestRunsContinueWhereTheLastOneEndedLive(t *testing.T) {
	d := newDeployment(t)
	d.sql(`INSERT INTO staging.progress_check VALUES ('r8', 8), ('r10', 10)`)
	d.want("at first", "5", "r10 r8 | r10 r8", "10")
	d.sql(`INSERT INTO staging.progress_check VALUES ('late', 7), ('same', 10), ('too late', 4)`)

	for range 2 { // a preview records nothing
		var preview engine.PreviewResult
		if err := json.Unmarshal(d.post("/v1/preview", "", "5"), &preview); err != nil {
			t.Fatal(err)
		}
		if got := ids(preview.PreviewRows); got != "late same" {
			t.Errorf("preview = %q", got)
		}
	}
	d.want("with late rows", "5", "late same | late same", "10")
	d.want("without a new row", "5", " | ", "10")
	if known := d.written[0].LookbackKnown; !known {
		t.Error("the look-back is not known")
	}
	d.sql(`INSERT INTO staging.progress_check VALUES ('r14', 14)`)
	d.want("with a new row", "5", "r14 | r14", "14")
	if n := d.text(`SELECT count(*) FROM pipeline.watermark_row WHERE pipeline_id = $1`, pipelineID); n != "3" {
		t.Errorf("%s rows are recorded; want the 3 from 9 to 14", n)
	}
	d.want("with a larger look-back", "7", "late r10 r14 r8 same | late r10 r14 r8 same", "14")
	d.want("without a new row", "7", " | ", "14")
	d.sql(`INSERT INTO staging.progress_check VALUES ('again', 14)`)
	d.want("without a look-back", "", "again | again", "14")

	// Whoever lowers the watermark wants the rows above it once more.
	d.sql(`UPDATE pipeline.definition SET watermark_value = '10' WHERE id = '` + pipelineID + `'`)
	d.want("from 10", "", "again r14 | again r14", "14")
}

func TestTheWatermarkMovesOnlyWithAllOutputsLive(t *testing.T) {
	d := newDeployment(t)
	d.sql(`INSERT INTO staging.progress_check VALUES ('r8', 8)`)
	d.want("at first", "", "r8 | r8", "8")
	d.sql(`INSERT INTO staging.progress_check VALUES ('r9', 9)`)

	d.onWrite = func() int { // the second output fails
		if len(d.written) == 2 {
			return http.StatusInternalServerError
		}
		return http.StatusOK
	}
	if status, rows := d.run(""); status != "FAILED" || rows != "r9 | r9" || d.watermark() != "8" {
		t.Errorf("run = %s, rows %q, watermark %q; want a failed run and 8", status, rows, d.watermark())
	}
	d.onWrite = nil
	d.want("after a failed run", "", "r9 | r9", "9")

	d.sql(`INSERT INTO staging.progress_check VALUES ('r10', 10)`)
	d.onWrite = func() int { // an operator steps in while the run is under way
		d.sql(`UPDATE pipeline.definition SET watermark_value = '7' WHERE id = '` + pipelineID + `'`)
		return http.StatusOK
	}
	d.want("while the watermark is changed", "", "r10 | r10", "7")
	d.onWrite = nil
	d.want("from the changed watermark", "", "r10 r8 r9 | r10 r8 r9", "10")
}
