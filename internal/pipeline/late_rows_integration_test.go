//go:build integration

package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
)

// lookBack changes the saved look-back of a pipeline the way the API does.
func (f *fixture) lookBack(t *testing.T, id, lookback string) {
	t.Helper()
	def, err := f.exec.Store.GetDefinition(f.ctx, f.ont.APIName, id)
	if err != nil {
		t.Fatal(err)
	}
	def.WatermarkLookback = lookback
	if saved, err := f.exec.Store.UpsertDefinition(f.ctx, *def); err != nil || saved.WatermarkLookback != lookback {
		t.Fatalf("saved look-back = %+v, %v", saved, err)
	}
}

func (f *fixture) edit(t *testing.T, pk, info string) {
	t.Helper()
	if err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.exec.Objects.ApplyEdits(f.ctx, tx, f.ont, []objstore.Edit{{Op: objstore.OpModify,
			Ref: objstore.ObjectRef{Type: "Part", PK: pk}, Changes: map[string]any{"description": info}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) descriptions(t *testing.T) string {
	t.Helper()
	return query[string](t, f, `SELECT COALESCE(string_agg("_pk" || '=' || description, ',' ORDER BY "_pk"), '') FROM `+f.objs)
}

func TestIntegrationLateRowsWithinTheLookbackAreRead(t *testing.T) {
	for _, tc := range []struct{ column, typ, lookback, unit string }{
		{"changed_at", "timestamptz", "2h", "'2026-03-01 00:00+00'::timestamptz + interval '1 hour' * "},
		{"changed_at", "timestamp", "120m", "'2026-03-01 00:00'::timestamp + interval '1 hour' * "},
		{"changed_at", "date", "2d", "'2026-03-01'::date + "},
		{"changed_at", "integer", "2", ""},
		{"changed_at", "numeric", "2.0", ""},
		{"changed_at", "double precision", "2", ""},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			f := setup(t)
			f.ont.ObjectTypes["Part"].Datasource = nil // so that a repeated row would overwrite an action's change
			f.sql(t, `ALTER TABLE staging.parts DROP COLUMN changed_at`)
			f.sql(t, `ALTER TABLE staging.parts ADD COLUMN changed_at `+tc.typ)
			insert := func(sn, info string, at int) {
				t.Helper()
				f.sql(t, fmt.Sprintf(`INSERT INTO staging.parts VALUES ($1, 'PN', $2, 0, %s%d)`, tc.unit, at), sn, info)
			}
			insert("SN-1", "pump", 8)
			insert("SN-2", "valve", 10)
			def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkLookback = tc.lookback })
			if run := f.run(t, def.ID); run.InsertedRows != 2 {
				t.Fatalf("first run inserted %d rows, want 2", run.InsertedRows)
			}
			watermark := f.watermark(t)
			f.edit(t, "SN-1", "pump, checked")
			f.edit(t, "SN-2", "valve, checked")

			insert("SN-3", "hose", 9)
			insert("SN-OLD", "older than the look-back", 7)
			run := f.run(t, def.ID)
			if run.InputRows != 1 || run.InsertedRows != 1 || f.watermark(t) != watermark {
				t.Fatalf("a late row: read %d, inserted %d, watermark %q -> %q, want the row and the same watermark",
					run.InputRows, run.InsertedRows, watermark, f.watermark(t))
			}
			if run := f.run(t, def.ID); run.InputRows != 0 {
				t.Fatalf("a run without new rows read %d", run.InputRows)
			}

			// A new row moves the look-back on; a late one in the same run is still read.
			insert("SN-4", "bolt", 12)
			insert("SN-5", "nut", 10)
			if run := f.run(t, def.ID); run.InputRows != 2 || run.InsertedRows != 2 {
				t.Fatalf("a new and a late row: read %d, inserted %d, want 2 and 2", run.InputRows, run.InsertedRows)
			}
			insert("SN-6", "outside by now", 9)
			if run := f.run(t, def.ID); run.InputRows != 0 {
				t.Fatalf("a row below the look-back: read %d", run.InputRows)
			}
			if got := f.descriptions(t); got != "SN-1=pump, checked,SN-2=valve, checked,SN-3=hose,SN-4=bolt,SN-5=nut" {
				t.Errorf("objects = %s", got)
			}
			if n := query[int](t, f, `SELECT count(*) FROM pipeline.watermark_row`); n != 3 {
				t.Errorf("%d rows recorded, want the 3 within the look-back", n)
			}
			if n := query[int](t, f, `SELECT count(*) FROM pipeline.watermark_object`); n != 3 {
				t.Errorf("%d objects recorded, want the 3 within the look-back", n)
			}
		})
	}
}

// A source can list several versions of a record. One that arrives late must not replace a newer one.
func TestIntegrationLateVersionDoesNotReplaceANewerOne(t *testing.T) {
	for _, datasource := range []bool{true, false} {
		t.Run(fmt.Sprintf("datasource=%v", datasource), func(t *testing.T) {
			f := setup(t)
			if !datasource {
				f.ont.ObjectTypes["Part"].Datasource = nil
			}
			def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn, d.WatermarkLookback = "seq", "5" })
			f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN', 'version 4', 4), ('SN-1', 'PN', 'version 9', 9), ('SN-2', 'PN', 'first', 10)`)
			f.run(t, def.ID)
			f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN', 'version 7', 7), ('SN-3', 'PN', 'late', 7)`)
			if run := f.run(t, def.ID); run.InputRows != 2 || run.InsertedRows != 1 || run.UpdatedRows != 0 {
				t.Fatalf("read %d, inserted %d, updated %d, want 2, 1 and 0", run.InputRows, run.InsertedRows, run.UpdatedRows)
			}
			f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN', 'version 8', 8), ('SN-1', 'PN', 'version 12', 12)`)
			f.run(t, def.ID)
			if got := f.descriptions(t); got != "SN-1=version 12,SN-2=first,SN-3=late" {
				t.Errorf("objects = %s", got)
			}
		})
	}
}

func TestIntegrationEnlargedLookbackIsReadOnceInFull(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN', 'old', 1), ('SN-1', 'PN', 'new', 8), ('SN-2', 'PN', 'valve', 10)`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn = "seq" })
	f.run(t, def.ID)
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-LATE', 'PN', 'lost so far', 5)`)
	if run := f.run(t, def.ID); run.InputRows != 0 {
		t.Fatalf("without a look-back a run read %d late rows", run.InputRows)
	}

	f.lookBack(t, def.ID, "5")
	saved, err := f.exec.Store.GetDefinition(f.ctx, f.ont.APIName, def.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := f.exec.Preview(f.ctx, f.ont, saved, 10); err != nil || len(res.PreviewRows) != 3 {
		t.Errorf("preview = %+v, %v, want the 3 rows of the look-back", res, err)
	}
	if run := f.run(t, def.ID); run.InputRows != 3 || run.InsertedRows != 1 || run.WatermarkAfter != "10" {
		t.Fatalf("after the change: read %d, inserted %d, watermark %q, want 3, 1 and 10", run.InputRows, run.InsertedRows, run.WatermarkAfter)
	}
	for _, lookback := range []string{"5", "3", ""} { // a smaller one needs nothing again
		f.lookBack(t, def.ID, lookback)
		if run := f.run(t, def.ID); run.InputRows != 0 {
			t.Fatalf("look-back %q: read %d rows again", lookback, run.InputRows)
		}
	}
	if got := f.descriptions(t); got != "SN-1=new,SN-2=valve,SN-LATE=lost so far" {
		t.Errorf("objects = %s", got)
	}
}

// Whoever lowers the watermark wants the rows above it once more, whatever was written since.
func TestIntegrationWatermarkSetByHandIgnoresTheLookback(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts SELECT 'SN-' || g, 'PN', 'part', g FROM generate_series(1, 9) g`)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn, d.WatermarkLookback = "seq", "4" })
	f.run(t, def.ID)
	f.sql(t, `DELETE FROM staging.parts WHERE sn = 'SN-9'`)
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-9', 'PN', 'corrected', 8)`)
	f.sql(t, `UPDATE pipeline.definition SET watermark_value = '6'`)
	if run := f.run(t, def.ID); run.InputRows != 3 || run.WatermarkAfter != "8" {
		t.Fatalf("from 6: read %d up to %q, want the 3 rows up to 8", run.InputRows, run.WatermarkAfter)
	}
	if got := query[string](t, f, `SELECT description FROM `+f.objs+` WHERE "_pk" = 'SN-9'`); got != "corrected" {
		t.Errorf("SN-9 = %q", got)
	}
}

func TestIntegrationLookbackHasToFitTheColumn(t *testing.T) {
	f := setup(t)
	f.sql(t, `INSERT INTO staging.parts VALUES ('SN-1', 'PN', 'pump', 1, now())`)
	for column, lookback := range map[string]string{"seq": "24h", "changed_at": "24", "info": "24"} {
		def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn, d.WatermarkLookback = column, lookback })
		for name, do := range map[string]func() error{
			"preview": func() error { _, err := f.exec.Preview(f.ctx, f.ont, def, 10); return err },
			"run":     func() error { _, err := f.tryRun(def.ID); return err },
		} {
			if err := do(); err == nil || !strings.Contains(err.Error(), "watermarkLookback needs a duration") {
				t.Errorf("%s with %s on %s: %v", name, lookback, column, err)
			}
		}
	}
}
