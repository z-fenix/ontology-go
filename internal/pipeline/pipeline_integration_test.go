//go:build integration

package pipeline

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/outbox"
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
	f.sql(t, `TRUNCATE pipeline.definition, pipeline.run, pipeline.quarantine_row, pipeline.watermark_row, obj_history.object_snapshot, edits.outbox`)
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

func TestIntegrationLateRowsWithTheSameWatermarkAreRead(t *testing.T) {
	f := setup(t)
	f.ont.ObjectTypes["Part"].Datasource = nil // so that an action's change would be overwritten by a repeated row
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN-1', 'pump', 1, '2026-03-01 08:00+00'),
  ('SN-2', 'PN-2', 'valve', 2, '2026-03-01 09:00+00'), ('SN-BAD', NULL, 'seal', 3, '2026-03-01 09:00+00')`)
	def := f.partsPipeline(t, nil, partNumberRule)
	if run := f.run(t, def.ID); run.InsertedRows != 2 || run.QuarantinedRows != 1 {
		t.Fatalf("first run inserted %d and quarantined %d, want 2 and 1", run.InsertedRows, run.QuarantinedRows)
	}
	edit := func(pk, info string) {
		t.Helper()
		if err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
			_, err := f.exec.Objects.ApplyEdits(f.ctx, tx, f.ont, []objstore.Edit{{Op: objstore.OpModify,
				Ref: objstore.ObjectRef{Type: "Part", PK: pk}, Changes: map[string]any{"description": info}}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	edit("SN-2", "valve, checked")

	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-3', 'PN-3', 'hose', 4, '2026-03-01 09:00+00')`)
	preview, err := f.exec.Store.GetDefinition(f.ctx, f.ont.APIName, def.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := f.exec.Preview(f.ctx, f.ont, preview, 10); err != nil || len(res.PreviewRows) != 1 || res.PreviewRows[0]["sn"] != "SN-3" {
		t.Errorf("preview = %+v, %v, want the late row only", res, err)
	}
	if run := f.run(t, def.ID); run.InputRows != 1 || run.InsertedRows != 1 {
		t.Fatalf("a late row with the same watermark: read %d, inserted %d, want 1 and 1", run.InputRows, run.InsertedRows)
	}
	if run := f.run(t, def.ID); run.InputRows != 0 {
		t.Fatalf("a run without new rows read %d rows", run.InputRows)
	}
	// A changed row counts as new even if its watermark stays the same.
	f.sql(t, `UPDATE staging.parts SET info = 'long hose' WHERE sn = 'SN-3'`)
	if run := f.run(t, def.ID); run.InputRows != 1 || run.UpdatedRows != 1 {
		t.Fatalf("a changed row with the same watermark: read %d, updated %d, want 1 and 1", run.InputRows, run.UpdatedRows)
	}
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-4', 'PN-4', 'bolt', 5, '2026-03-01 10:00+00')`)
	f.run(t, def.ID)
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-5', 'PN-5', 'nut', 6, '2026-03-01 10:00+00')`)
	if run := f.run(t, def.ID); run.InputRows != 1 || run.InsertedRows != 1 {
		t.Fatalf("after the watermark moved on: read %d, inserted %d, want 1 and 1", run.InputRows, run.InsertedRows)
	}
	got := query[string](t, f, `SELECT string_agg("_pk" || '=' || description, ',' ORDER BY "_pk") FROM `+f.objs)
	if got != "SN-1=pump,SN-2=valve, checked,SN-3=long hose,SN-4=bolt,SN-5=nut" {
		t.Errorf("objects = %s", got)
	}
	if n := query[int](t, f, `SELECT count(*) FROM pipeline.watermark_row`); n != 2 {
		t.Errorf("%d rows kept for the watermark, want the 2 that have it", n)
	}
}

func TestIntegrationWatermarkSetByHandSkipsItsRows(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g FROM generate_series(1, 9) g`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "seq" })
	f.run(t, def.ID)
	f.sql(t, `UPDATE pipeline.definition SET watermark_value = '6'`)
	if run := f.run(t, def.ID); run.InputRows != 3 || run.WatermarkAfter != "9" {
		t.Fatalf("from 6: read %d up to %q, want 7 to 9", run.InputRows, run.WatermarkAfter)
	}
}

// Rows are read exactly once while others are being written with the same watermark values.
func TestIntegrationRowsWrittenDuringRunsAreNotLost(t *testing.T) {
	f := setup(t)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "seq" })
	const batches = 60
	done := make(chan error, 1)
	go func() {
		for i := range batches {
			if _, err := f.pool.Exec(f.ctx, `INSERT INTO staging.parts SELECT 'SN-' || $1::int || '-' || g, 'PN', 'part', $1::int / 20
FROM generate_series(1, 50) g`, i); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	read := 0
	for writing := true; writing; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			writing = false
		default:
		}
		read += f.run(t, def.ID).InputRows
	}
	if n := query[int](t, f, `SELECT count(*) FROM `+f.objs); n != batches*50 || read != n {
		t.Fatalf("%d rows read, %d objects, want %d", read, n, batches*50)
	}
}

func TestIntegrationObjectsOfAPipelineSurviveAFullSync(t *testing.T) {
	f := setup(t)
	if f.ont.ObjectTypes["Part"].Datasource == nil {
		t.Fatal("the test needs a type with a datasource")
	}
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN-1', 'pump', 1)`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "" })
	sync := func(pks ...string) {
		t.Helper()
		if err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
			rows := []objstore.SourceRow{}
			for _, pk := range pks {
				rows = append(rows, objstore.SourceRow{PK: pk, TS: time.Now(), Props: map[string]any{"partSerialNumber": pk, "partNumber": "PN-1", "description": "pump"}})
			}
			if _, err := f.exec.Objects.UpsertFromSource(f.ctx, tx, f.ont, "Part", rows); err != nil {
				return err
			}
			_, err := f.exec.Objects.MarkMissingFromSource(f.ctx, tx, f.ont, "Part", pks)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	live := func() string {
		return query[string](t, f, `SELECT coalesce(string_agg("_pk", ',' ORDER BY "_pk"), '') FROM `+f.objs+` WHERE NOT "_deleted"`)
	}

	f.run(t, def.ID)
	sync("SN-0")
	if got := live(); got != "SN-0,SN-1" {
		t.Fatalf("after a full sync that does not know the pipeline's object: %s, want SN-0,SN-1", got)
	}
	if n, err := f.exec.Objects.CountSourced(f.ctx, f.pool, f.ont, "Part"); err != nil || n != 1 {
		t.Errorf("%d objects count as delivered by the datasource (%v), want 1", n, err)
	}
	history, err := f.exec.Objects.ListObjectHistory(f.ctx, f.ont.APIName, "Part", "SN-1", 10)
	if err != nil || len(history) != 1 || history[0].Source != "PIPELINE" || history[0].Actor != "alice" {
		t.Errorf("history = %+v, %v, want one entry of the pipeline", history, err)
	}

	// Once the datasource delivers the object too, even with the same values, it decides about it.
	sync("SN-0", "SN-1")
	sync("SN-0")
	if got := live(); got != "SN-0" {
		t.Fatalf("after the datasource dropped the object: %s, want SN-0", got)
	}
	// The pipeline brings it back, and the next full sync leaves it.
	f.run(t, def.ID)
	sync("SN-0")
	if got := live(); got != "SN-0,SN-1" {
		t.Fatalf("after the pipeline brought the object back: %s, want SN-0,SN-1", got)
	}
}

func TestIntegrationLongRunDoesNotHoldUpOutboxConsumers(t *testing.T) {
	for _, datasource := range []bool{true, false} {
		t.Run(fmt.Sprintf("datasource=%v", datasource), func(t *testing.T) {
			f := setup(t)
			if !datasource {
				f.ont.ObjectTypes["Part"].Datasource = nil
			}
			f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g FROM generate_series(1, 2500) g`)
			def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "seq" })
			// Another transaction holds the key of the last row, so that the run is stuck near its end.
			blocker, err := f.pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback(f.ctx) }()
			if _, err := f.exec.Objects.ApplyEdits(f.ctx, blocker, f.ont, []objstore.Edit{{Op: objstore.OpCreate,
				Ref: objstore.ObjectRef{Type: "Part", PK: "SN-2500"}, Changes: map[string]any{"partNumber": "PN"}}}); err != nil {
				t.Fatal(err)
			}
			done := make(chan *PipelineRun, 1)
			go func() {
				run, err := f.tryRun(def.ID)
				if err != nil {
					t.Error(err)
				}
				done <- run
			}()
			waiting := `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`
			for deadline := time.Now().Add(20 * time.Second); !query[bool](t, f, waiting); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the run never reached the last row")
				}
			}
			if settled, err := outbox.WaitForWriters(f.ctx, f.pool, 100*time.Millisecond); err != nil || !settled {
				t.Errorf("consumers of the outbox wait for the run: settled=%v err=%v", settled, err)
			}
			if err := blocker.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			if run := <-done; run == nil || run.InsertedRows != 2500 {
				t.Fatalf("run = %+v", run)
			}
			got := query[string](t, f, `SELECT count(*) || ' ' || count(DISTINCT aggregate_id) || ' ' || bool_and(payload->>'op' = 'CREATE')
FROM edits.outbox WHERE aggregate = 'Part'`)
			if got != "2500 2500 true" {
				t.Errorf("events = %s, want one CREATE for each of the 2500 objects", got)
			}
			if n := query[int](t, f, `SELECT count(*) FROM edits.held_event`); n != 0 {
				t.Errorf("%d events are still held", n)
			}
		})
	}
}
