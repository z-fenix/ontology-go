//go:build integration

package pipeline

import (
	"testing"
)

// workOrder writes a work order as if it had last changed at the given time.
func (f *fixture) workOrder(t *testing.T, id, status, updatedAt string) {
	t.Helper()
	f.sql(t, `INSERT INTO `+f.ont.ObjectTypes["WorkOrder"].TableName+` AS o ("_rid", "_pk", work_order_id, summary, status, "_updated_at")
VALUES (gen_random_uuid()::text, $1, $1, 'at ' || $3::text, $2, $3::timestamptz)
ON CONFLICT ("_org_id", "_pk") DO UPDATE SET summary = EXCLUDED.summary, status = EXCLUDED.status, "_updated_at" = EXCLUDED."_updated_at"`, id, status, updatedAt)
}

// ordersPipeline copies open work orders into Part objects and reads those that changed since the last run.
func (f *fixture) ordersPipeline(t *testing.T, change func(*PipelineDefinition)) *PipelineDefinition {
	t.Helper()
	return f.partsPipeline(t, func(d *PipelineDefinition) {
		d.WatermarkColumn = updatedAtColumn
		d.Nodes = []PipelineNode{
			{ID: "orders", Kind: NodeSource, Config: NodeConfig{SourceKind: "OBJECT_TYPE", ObjectType: "WorkOrder"}},
			{ID: "open", Kind: NodeFilter, Config: NodeConfig{Field: "status", Op: "eq", Value: "OPEN"}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetObjectType: "Part", PKField: "workOrderId",
				ColumnMapping: map[string]string{"workOrderId": "partSerialNumber", "summary": "description"}}},
		}
		d.Edges = []PipelineEdge{{ID: "e1", Source: "orders", Target: "open"}, {ID: "e2", Source: "open", Target: "out"}}
		if change != nil {
			change(d)
		}
	})
}

func TestIntegrationObjectsAreReadWhenTheyChange(t *testing.T) {
	for _, lookback := range []string{"", "2h"} {
		t.Run("lookback="+lookback, func(t *testing.T) {
			f := setup(t)
			f.workOrder(t, "W-1", "OPEN", "2026-03-01T08:00:00Z")
			f.workOrder(t, "W-2", "OPEN", "2026-03-01T09:00:00.5Z")
			f.workOrder(t, "W-3", "DONE", "2026-03-01T10:00:00Z")
			def := f.ordersPipeline(t, func(d *PipelineDefinition) { d.WatermarkLookback = lookback })

			preview, err := f.exec.Preview(f.ctx, f.ont, def, 10)
			if err != nil {
				t.Fatal(err)
			}
			if _, listed := preview.PreviewRows[0][updatedAtColumn]; listed || len(preview.PreviewRows) != 2 {
				t.Errorf("preview = %v; want the properties of 2 work orders", preview.PreviewRows)
			}
			first := f.run(t, def.ID)
			if first.InputRows != 2 || first.InsertedRows != 2 || first.WatermarkAfter != preview.WatermarkAfter {
				t.Fatalf("first run: read %d, inserted %d, watermark %q; the preview has %q", first.InputRows, first.InsertedRows, first.WatermarkAfter, preview.WatermarkAfter)
			}
			// Work orders that the filter drops were read as well.
			if got := query[bool](t, f, `SELECT watermark_value::timestamptz = '2026-03-01T10:00:00Z' FROM pipeline.definition`); !got {
				t.Fatalf("watermark = %q; want the latest change", f.watermark(t))
			}
			if run := f.run(t, def.ID); run.InputRows != 0 || f.watermark(t) != first.WatermarkAfter {
				t.Fatalf("a run without changes read %d, watermark %q", run.InputRows, f.watermark(t))
			}

			f.workOrder(t, "W-1", "OPEN", "2026-03-01T11:00:00Z") // changed
			f.workOrder(t, "W-4", "OPEN", "2026-03-01T10:00:00Z") // committed later, at the time of the watermark
			f.workOrder(t, "W-5", "OPEN", "2026-03-01T09:30:00Z") // committed later still, before the watermark
			want, inserted := 2, 1
			if lookback != "" {
				want, inserted = 3, 2
			}
			if run := f.run(t, def.ID); run.InputRows != want || run.InsertedRows != inserted || run.UpdatedRows != 1 {
				t.Fatalf("second run: read %d, inserted %d, updated %d; want %d, %d and 1", run.InputRows, run.InsertedRows, run.UpdatedRows, want, inserted)
			}
			if run := f.run(t, def.ID); run.InputRows != 0 {
				t.Fatalf("a run without changes read %d", run.InputRows)
			}
		})
	}
}

// Several sources share the watermark, whether or not they list the column.
func TestIntegrationSourcesReadByUpdatesShareTheWatermark(t *testing.T) {
	f := setup(t)
	f.workOrder(t, "W-1", "OPEN", "2026-03-01T08:00:00Z")
	f.workOrder(t, "W-2", "OPEN", "2026-03-01T10:00:00Z")
	f.sql(t, `DROP TABLE IF EXISTS staging.orders`)
	f.sql(t, `CREATE TABLE staging.orders ("workOrderId" TEXT, summary TEXT, status TEXT, "_updated_at" TIMESTAMPTZ)`)
	t.Cleanup(func() { f.sql(t, `DROP TABLE staging.orders`) })
	f.sql(t, `INSERT INTO staging.orders VALUES ('S-1', 'staged', 'OPEN', '2026-03-01T09:00:00Z')`)
	def := f.ordersPipeline(t, func(d *PipelineDefinition) {
		d.Nodes = append(d.Nodes,
			PipelineNode{ID: "staged", Kind: NodeSource, Config: NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.orders",
				Columns: []string{"workOrderId", "summary", "status", updatedAtColumn}}},
			PipelineNode{ID: "both", Kind: NodeUnion, Config: NodeConfig{UnionMode: "UNION_ALL"}})
		d.Edges = []PipelineEdge{{ID: "e1", Source: "staged", Target: "both"}, {ID: "e2", Source: "orders", Target: "both"},
			{ID: "e3", Source: "both", Target: "open"}, {ID: "e4", Source: "open", Target: "out"}}
	})
	if run := f.run(t, def.ID); run.InsertedRows != 3 {
		t.Fatalf("first run inserted %d; want 3", run.InsertedRows)
	}
	f.sql(t, `INSERT INTO staging.orders VALUES ('S-2', 'staged', 'OPEN', '2026-03-01T12:00:00Z')`)
	f.workOrder(t, "W-3", "OPEN", "2026-03-01T11:00:00Z")
	for _, want := range []int{2, 0} {
		if run := f.run(t, def.ID); run.InputRows != want {
			t.Fatalf("read %d; want %d (watermark %q)", run.InputRows, want, f.watermark(t))
		}
	}
	if !query[bool](t, f, `SELECT watermark_value::timestamptz = '2026-03-01T12:00:00Z' FROM pipeline.definition`) {
		t.Errorf("watermark = %q", f.watermark(t))
	}
}
