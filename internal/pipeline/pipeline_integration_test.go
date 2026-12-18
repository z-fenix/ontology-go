//go:build integration

package pipeline

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Requires ONTO_TEST_DSN with migrations applied (make dev-up). Resets obj and the pipeline tables.

type fixture struct {
	ctx  context.Context
	pool *pgxpool.Pool
	ont  *spec.CompiledOntology
	exec *Executor
	objs string // table of the Part objects
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ont := loadExampleOntology(t)
	ont.Version = 1
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{ctx: ctx, pool: pool, ont: ont, exec: NewExecutor(pool, NewPGStore(pool)), objs: ont.ObjectTypes["Part"].TableName}
	f.sql(t, `DROP SCHEMA IF EXISTS obj CASCADE`)
	for _, s := range ddl {
		f.sql(t, s)
	}
	f.sql(t, `TRUNCATE pipeline.definition, pipeline.run, pipeline.quarantine_row, obj_history.object_snapshot, edits.outbox`)
	f.sql(t, `CREATE SCHEMA IF NOT EXISTS staging`)
	f.sql(t, `DROP TABLE IF EXISTS staging.parts`)
	f.sql(t, `CREATE TABLE staging.parts (sn TEXT, pn TEXT, info TEXT, seq BIGINT, changed_at TIMESTAMPTZ)`)
	return f
}

func (f *fixture) sql(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(f.ctx, q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func query[T any](t *testing.T, f *fixture, q string, args ...any) T {
	t.Helper()
	var v T
	if err := f.pool.QueryRow(f.ctx, q, args...).Scan(&v); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return v
}

// partsPipeline copies staging.parts into Part objects.
func (f *fixture) partsPipeline(t *testing.T, change func(*PipelineDefinition), rules ...QualityRule) *PipelineDefinition {
	t.Helper()
	def := PipelineDefinition{
		Ontology: f.ont.APIName, APIName: "parts", TargetObjectType: "Part", WatermarkColumn: "changed_at",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.parts"}},
			{ID: "rules", Kind: NodeExpectations, Config: NodeConfig{Rules: rules}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetObjectType: "Part", PKField: "sn",
				ColumnMapping: map[string]string{"sn": "partSerialNumber", "pn": "partNumber", "info": "description"}}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "rules"}, {ID: "e2", Source: "rules", Target: "out"}},
	}
	if change != nil {
		change(&def)
	}
	saved, err := f.exec.Store.UpsertDefinition(f.ctx, def)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// run starts the saved definition the way the API does.
func (f *fixture) run(t *testing.T, id string) *PipelineRun {
	t.Helper()
	run, err := f.tryRun(id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *fixture) tryRun(id string) (*PipelineRun, error) {
	def, err := f.exec.Store.GetDefinition(f.ctx, f.ont.APIName, id)
	if err != nil {
		return nil, err
	}
	return f.exec.Run(f.ctx, f.ont, def, "alice")
}

func (f *fixture) watermark(t *testing.T) string {
	t.Helper()
	return query[string](t, f, `SELECT watermark_value FROM pipeline.definition`)
}

var partNumberRule = QualityRule{Name: "has_pn", Kind: RuleNotNull, Field: "pn", Severity: SeverityQuarantine}

func TestIntegrationRunProcessesEveryRow(t *testing.T) {
	f := setup(t)
	const total = 12_500
	// The last 4,000 rows share one timestamp; one more row past them fails its quality rule.
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN-' || g % 7, 'part', g,
  '2026-03-01 08:00:00.25+00'::timestamptz + LEAST(g, $1::int - 4000) * interval '1 second' FROM generate_series(1, $1::int) g`, total)
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-BAD', NULL, 'part', 0, '2026-03-01 23:00:00.5+00')`)
	def := f.partsPipeline(t, nil, partNumberRule,
		QualityRule{Name: "sn_unique", Kind: RuleUnique, Field: "sn", Severity: SeverityFail})

	run := f.run(t, def.ID)
	if run.Status != "SUCCEEDED" || run.InputRows != total+1 || run.InsertedRows != total || run.QuarantinedRows != 1 {
		t.Fatalf("first run = %s, input %d, inserted %d, quarantined %d (%s)",
			run.Status, run.InputRows, run.InsertedRows, run.QuarantinedRows, run.ErrorMessage)
	}
	if n := query[int](t, f, `SELECT count(*) FROM `+f.objs); n != total {
		t.Fatalf("%d objects, want %d", n, total)
	}
	if n := query[int](t, f, `SELECT count(*) FROM pipeline.quarantine_row`); n != 1 {
		t.Fatalf("%d quarantine rows, want 1", n)
	}

	run = f.run(t, def.ID)
	if run.InputRows != 0 || run.WatermarkAfter != run.WatermarkBefore {
		t.Fatalf("a run without new rows read %d rows and moved the watermark from %q to %q", run.InputRows, run.WatermarkBefore, run.WatermarkAfter)
	}

	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-LATE', 'PN-1', 'part', 0, '2026-03-01 23:00:01+00')`)
	if run = f.run(t, def.ID); run.InputRows != 1 || run.InsertedRows != 1 {
		t.Fatalf("a row later on the same day: read %d, inserted %d, want 1 and 1", run.InputRows, run.InsertedRows)
	}
}

func TestIntegrationWatermarkFollowsTheColumnType(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g FROM generate_series(1, 9) g`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "seq" })
	f.run(t, def.ID)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g FROM generate_series(10, 11) g`)
	if run := f.run(t, def.ID); run.InsertedRows != 2 || run.WatermarkAfter != "11" {
		t.Fatalf("after 9 come 10 and 11: inserted %d, watermark %q", run.InsertedRows, run.WatermarkAfter)
	}
}

func TestIntegrationBlockedRunWritesNothing(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, CASE WHEN g <> 11000 THEN 'PN' END, 'part', g,
  '2026-03-01'::timestamptz + g * interval '1 second' FROM generate_series(1, 11500) g`)
	strict := partNumberRule
	strict.Severity = SeverityFail
	def := f.partsPipeline(t, nil, strict)
	for range 2 { // a schedule repeats the blocked run
		run := f.run(t, def.ID)
		if run.Status != "BLOCKED_BY_QUALITY" || run.QualityReport.BlockingErrors != 1 || run.InsertedRows != 0 {
			t.Fatalf("run = %s with %d blocking errors, %d inserted", run.Status, run.QualityReport.BlockingErrors, run.InsertedRows)
		}
	}
	if n := query[int](t, f, `SELECT count(*) FROM `+f.objs); n != 0 {
		t.Errorf("a blocked run wrote %d objects", n)
	}
	if wm := f.watermark(t); wm != "" {
		t.Errorf("a blocked run moved the watermark to %q", wm)
	}
	if n := query[int](t, f, `SELECT count(*) FROM pipeline.quarantine_row`); n != 1 {
		t.Errorf("%d quarantine rows for one bad record, want 1", n)
	}
}

func TestIntegrationFailedRunKeepsTheWatermark(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g,
  '2026-03-01'::timestamptz + g * interval '1 second' FROM generate_series(1, 1500) g`)
	f.sql(t, `ALTER TABLE `+f.objs+` ADD CONSTRAINT no_1400 CHECK ("_pk" <> 'SN-1400')`)
	def := f.partsPipeline(t, nil)
	run, err := f.tryRun(def.ID)
	if err == nil || run == nil || run.Status != "FAILED" || run.InsertedRows != 0 {
		t.Fatalf("run = %+v, err = %v, want a FAILED run", run, err)
	}
	if n, wm := query[int](t, f, `SELECT count(*) FROM `+f.objs), f.watermark(t); n != 0 || wm != "" {
		t.Fatalf("a failed run left %d objects and the watermark %q", n, wm)
	}
	if n := query[int](t, f, `SELECT count(*) FROM pipeline.run WHERE status = 'FAILED'`); n != 1 {
		t.Fatalf("%d FAILED runs recorded, want 1", n)
	}
	f.sql(t, `ALTER TABLE `+f.objs+` DROP CONSTRAINT no_1400`)
	if run := f.run(t, def.ID); run.InsertedRows != 1500 {
		t.Fatalf("the repeated run inserted %d rows, want 1500", run.InsertedRows)
	}
}

func TestIntegrationRunsOfOnePipelineDoNotOverlap(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, NULL, 'part', g,
  '2026-03-01'::timestamptz + g * interval '1 second' FROM generate_series(1, 300) g`)
	def := f.partsPipeline(t, nil, partNumberRule)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, err := f.exec.Run(f.ctx, f.ont, def, "alice"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := query[int](t, f, `SELECT count(*) FROM pipeline.quarantine_row`); n != 300 {
		t.Fatalf("%d quarantine rows for 300 bad records", n)
	}
}

func TestIntegrationRowWithoutKeyIsQuarantined(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts VALUES (NULL, 'PN', 'part', 1, now()), ('SN-1', 'PN', 'part', 2, now())`)
	run := f.run(t, f.partsPipeline(t, nil).ID)
	if run.InsertedRows != 1 || run.QuarantinedRows != 1 {
		t.Fatalf("inserted %d, quarantined %d, want 1 and 1", run.InsertedRows, run.QuarantinedRows)
	}
	if reason := query[string](t, f, `SELECT failure_reason FROM pipeline.quarantine_row`); !strings.Contains(reason, "primary key") {
		t.Errorf("reason = %q", reason)
	}
}

func TestIntegrationTypeWithoutDatasource(t *testing.T) {
	f := setup(t)
	f.ont.ObjectTypes["Part"].Datasource = nil
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN-1', 'pump', 1), ('SN-2', 'PN-2', 'valve', 2), ('SN-3', 'PN-3', 'seal', 3)`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "" })
	if run := f.run(t, def.ID); run.Status != "SUCCEEDED" || run.InsertedRows != 3 {
		t.Fatalf("run = %s, inserted %d (%s)", run.Status, run.InsertedRows, run.ErrorMessage)
	}
	if err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.exec.Objects.ApplyEdits(f.ctx, tx, f.ont, []objstore.Edit{{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "Part", PK: "SN-3"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.sql(t, `UPDATE staging.parts SET info = 'fuel pump' WHERE sn = 'SN-1'`)
	if run := f.run(t, def.ID); run.InsertedRows != 0 || run.UpdatedRows != 1 {
		t.Fatalf("second run inserted %d and updated %d, want 0 and 1", run.InsertedRows, run.UpdatedRows)
	}
	history, err := f.exec.Objects.ListObjectHistory(f.ctx, f.ont.APIName, "Part", "SN-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Source != "PIPELINE" || history[0].Actor != "alice" ||
		history[0].BeforeProps["description"] != "pump" || history[0].AfterProps["description"] != "fuel pump" ||
		history[0].AfterProps["partNumber"] != "PN-1" || fmt.Sprint(history[0].ChangedFields) != "[description]" {
		t.Fatalf("history = %+v", history)
	}
	if n := query[int](t, f, `SELECT count(*) FROM edits.outbox WHERE aggregate = 'Part'`); n != 4 {
		t.Errorf("%d change events, want 4", n)
	}
}

func TestIntegrationAppendOnlyLeavesObjectsUntouched(t *testing.T) {
	for _, datasource := range []bool{true, false} {
		t.Run(fmt.Sprintf("datasource=%v", datasource), func(t *testing.T) {
			f := setup(t)
			if !datasource {
				f.ont.ObjectTypes["Part"].Datasource = nil
			}
			f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN-1', 'pump', 1)`)
			def := f.partsPipeline(t, func(d *PipelineDefinition) {
				d.WatermarkColumn = ""
				d.Nodes[2].Config.WriteMode = "APPEND_ONLY"
			})
			f.run(t, def.ID)
			f.sql(t, `UPDATE staging.parts SET info = 'changed'`)
			f.sql(t, `INSERT INTO staging.parts VALUES ('SN-2', 'PN-2', 'valve', 2), ('SN-2', 'PN-2', 'second valve', 3)`)
			if run := f.run(t, def.ID); run.InsertedRows != 1 || run.UpdatedRows != 0 {
				t.Fatalf("inserted %d, updated %d, want 1 and 0", run.InsertedRows, run.UpdatedRows)
			}
			got := query[string](t, f, `SELECT string_agg("_pk" || '=' || description || '@' || "_version", ',' ORDER BY "_pk") FROM `+f.objs)
			if got != "SN-1=pump@1,SN-2=valve@1" {
				t.Fatalf("objects = %s", got)
			}
		})
	}
}

func TestIntegrationPreviewReadsOnly(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g,
  '2026-03-01'::timestamptz + g * interval '1 second' FROM generate_series(1, 20) g`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "seq" })
	res, err := f.exec.Preview(f.ctx, f.ont, def, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PreviewRows) != 5 || res.WatermarkAfter != "20" || fmt.Sprint(res.Columns) != "[sn pn info seq changed_at]" || len(res.PreviewRows[0]) != 5 {
		t.Fatalf("preview = %+v", res)
	}
	if wm := f.watermark(t); wm != "" {
		t.Fatalf("a preview moved the watermark to %q", wm)
	}
}

func TestIntegrationValuesArriveUnchanged(t *testing.T) {
	f := setup(t)
	f.sql(t, `DROP TABLE IF EXISTS staging.orders`)
	f.sql(t, `CREATE TABLE staging.orders (id UUID, cost NUMERIC, due TIMESTAMPTZ)`)
	const id, due = "6f1c1b0e-3a56-4f0e-9c39-0d6a3f3c9a11", "2026-03-01T08:00:00.123456Z"
	f.sql(t, `INSERT INTO staging.orders VALUES ($1, 1234.56, $2::text::timestamptz)`, id, due)
	saved, err := f.exec.Store.UpsertDefinition(f.ctx, PipelineDefinition{
		Ontology: f.ont.APIName, APIName: "orders", TargetObjectType: "WorkOrder",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.orders"}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetObjectType: "WorkOrder", PKField: "id",
				ColumnMapping: map[string]string{"id": "workOrderId", "cost": "estimatedCost", "due": "dueAt"}}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run := f.run(t, saved.ID); run.InsertedRows != 1 {
		t.Fatalf("inserted %d rows, want 1 (%s)", run.InsertedRows, run.ErrorMessage)
	}
	got := query[string](t, f, `SELECT "_pk" || ' ' || "estimated_cost"::text || ' ' || ("due_at" = $1::text::timestamptz)::text FROM `+
		f.ont.ObjectTypes["WorkOrder"].TableName, due)
	if want := id + " 1234.56 true"; got != want {
		t.Errorf("stored key, cost and equal time = %q, want %q", got, want)
	}
}
