//go:build integration

package pipeline

import (
	"strings"
	"testing"
)

// batch sends rows such as SN-1@7, oldest first, the way pipeline-runner does. known says that it has recorded the
// rows of the look-back.
func (f *fixture) batch(t *testing.T, def *PipelineDefinition, last string, known bool, rows ...string) *RunnerMaterializeResult {
	t.Helper()
	req := RunnerMaterializeRequest{RunID: "prun_batch", OrgID: "default", Ontology: f.ont.APIName, PipelineID: def.ID,
		OutputNodeID: "out", WatermarkAfter: last, WatermarkType: "numeric", LookbackKnown: known, TriggeredBy: "alice"}
	for _, row := range rows {
		sn, at, _ := strings.Cut(row, "@")
		req.Rows = append(req.Rows, map[string]any{"sn": sn, "pn": "PN", "info": "version " + at})
		req.RowWatermarks = append(req.RowWatermarks, at)
	}
	res, err := f.exec.MaterializeBatch(f.ctx, f.ont, req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestIntegrationLateVersionFromTheRunnerDoesNotReplaceANewerOne(t *testing.T) {
	f := setup(t)
	f.ont.ObjectTypes["Part"].Datasource = nil
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn, d.WatermarkLookback = "seq", "5" })
	recorded := func(want int) {
		t.Helper()
		if n := query[int](t, f, `SELECT count(*) FROM pipeline.watermark_object`); n != want {
			t.Errorf("%d objects are recorded; want %d", n, want)
		}
	}
	f.batch(t, def, "100", false, "SN-1@99.5", "SN-2@100")
	recorded(2)
	f.batch(t, def, "100", true, "SN-1@98", "SN-3@98")
	if got := f.descriptions(t); got != "SN-1=version 99.5,SN-2=version 100,SN-3=version 98" {
		t.Errorf("parts = %s", got)
	}
	if got := f.watermark(t); got != "" {
		t.Errorf("watermark = %q; pipeline-runner sets it at the end of the run", got)
	}
	f.batch(t, def, "105", true, "SN-4@105")
	recorded(2) // the look-back starts at 100 now

	// From a lower watermark, or with a larger look-back, all rows come again and count anew.
	f.batch(t, def, "100", false, "SN-2@99")
	recorded(1)
	if got := f.descriptions(t); got != "SN-1=version 99.5,SN-2=version 99,SN-3=version 98,SN-4=version 105" {
		t.Errorf("parts = %s", got)
	}
}

func TestIntegrationRunnerNamesTheTypeOfWatermarks(t *testing.T) {
	f := setup(t)
	def := f.partsPipeline(t, func(d *PipelineDefinition) { d.WatermarkColumn, d.WatermarkLookback = "seq", "5" })
	for _, req := range []RunnerMaterializeRequest{
		{WatermarkType: "text); DROP TABLE pipeline.watermark_object; --", RowWatermarks: []string{"1"}},
		{WatermarkType: "numeric", RowWatermarks: []string{"1", "2"}},
	} {
		req.Ontology, req.PipelineID, req.OutputNodeID, req.WatermarkAfter = f.ont.APIName, def.ID, "out", "1"
		req.Rows = []map[string]any{{"sn": "SN-1", "pn": "PN"}}
		if _, err := f.exec.MaterializeBatch(f.ctx, f.ont, req); err == nil {
			t.Errorf("type %q with %d values for one row was accepted", req.WatermarkType, len(req.RowWatermarks))
		}
	}
	if got := f.descriptions(t); got != "" {
		t.Errorf("objects = %s", got)
	}
}

// UNION nodes return text, but the watermark is the highest value of the sources.
func TestIntegrationWatermarkAfterUnionHasTheTypeOfTheSources(t *testing.T) {
	for _, tc := range []struct{ typ, unit, lookback, last string }{
		{"integer", "", "2", "11"},
		{"numeric(14,2)", "0.5 + ", "2", "11.50"},
		{"date", "'2026-03-01'::date + ", "2d", "2026-03-12"},
		{"timestamptz", "'2026-03-01 00:00+00'::timestamptz + interval '1 hour' * ", "2h", "2026-03-01T11:00:00+00:00"},
	} {
		for _, lookback := range []string{"", tc.lookback} {
			t.Run(tc.typ+" "+lookback, func(t *testing.T) {
				f := setup(t)
				f.sql(t, `DROP TABLE IF EXISTS staging.more_parts`)
				t.Cleanup(func() { f.sql(t, `DROP TABLE IF EXISTS staging.more_parts`) })
				f.sql(t, `ALTER TABLE staging.parts DROP COLUMN changed_at`)
				f.sql(t, `ALTER TABLE staging.parts ADD COLUMN changed_at `+tc.typ)
				f.sql(t, `CREATE TABLE staging.more_parts (LIKE staging.parts)`)
				insert := func(table, sn, at string) {
					f.sql(t, `INSERT INTO staging.`+table+` (sn, pn, info, changed_at) VALUES ($1, 'PN', 'at ' || $2::text, `+tc.unit+at+`)`, sn, at)
				}
				insert("parts", "SN-9", "9")
				insert("more_parts", "SN-10", "10")
				insert("parts", "SN-11", "11")
				def := f.partsPipeline(t, func(d *PipelineDefinition) {
					d.WatermarkLookback = lookback
					columns := []string{"sn", "pn", "info", "changed_at"}
					d.Nodes = append(d.Nodes, PipelineNode{ID: "both", Kind: NodeUnion},
						PipelineNode{ID: "more", Kind: NodeSource, Config: NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.more_parts", Columns: columns}})
					d.Nodes[0].Config.Columns = columns
					d.Edges[0].Target = "both"
					d.Edges = append(d.Edges, PipelineEdge{ID: "e3", Source: "more", Target: "both"}, PipelineEdge{ID: "e4", Source: "both", Target: "rules"})
				})
				if run := f.run(t, def.ID); run.InputRows != 3 || run.WatermarkAfter != tc.last {
					t.Fatalf("first run: read %d up to %q; want 3 up to %q", run.InputRows, run.WatermarkAfter, tc.last)
				}
				if run := f.run(t, def.ID); run.InputRows != 0 {
					t.Fatalf("a run without new rows read %d", run.InputRows)
				}
				insert("more_parts", "SN-SAME", "11")
				insert("parts", "SN-LATE", "9")
				want := map[string]int{"": 1, tc.lookback: 2}[lookback]
				if run := f.run(t, def.ID); run.InputRows != want || run.WatermarkAfter != tc.last {
					t.Fatalf("late rows: read %d up to %q; want %d", run.InputRows, run.WatermarkAfter, want)
				}
				if run := f.run(t, def.ID); run.InputRows != 0 {
					t.Fatalf("a run without new rows read %d", run.InputRows)
				}
			})
		}
	}
}
