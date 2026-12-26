package engine

import (
	"fmt"
	"testing"
)

// A watermark with more digits than the column has must not be rounded up to a value that was not read yet.
func TestWatermarksAreRoundedDownToTheDigitsOfTheColumn(t *testing.T) {
	for _, tc := range []struct {
		value string
		scale int
		want  string
	}{
		{"9", 0, "9"}, {"9.5", 0, "9"}, {"-9.5", 0, "-10"}, {"10.0", 0, "10"}, {"1e+20", 0, "100000000000000000000"},
		{"9007199254740993", 0, "9007199254740993"}, {"+7", 0, "7"}, {".5", 0, "0"},
		{"9.5", 2, "9.50"}, {"9.509", 2, "9.50"}, {"-9.501", 2, "-9.51"}, {"12", 2, "12.00"},
		{"", 0, ""}, {"abc", 0, ""}, {"1/3", 2, ""}, {"0x10", 0, ""}, {"NaN", 0, ""}, {"1e99999", 0, ""}, {"2026-01-01", 0, ""}, {"1; DROP", 0, ""},
	} {
		got := ""
		if number, ok := parseNumber(tc.value); ok {
			got = roundDown(number, tc.scale)
		}
		if got != tc.want {
			t.Errorf("%q with %d digits = %q; want %q", tc.value, tc.scale, got, tc.want)
		}
	}
}

// The rows of a dataset pass through JSON, which decides on the types of their columns anew in every run.
func TestIncrementalDatasetsAreComparedInTheTypeOfTheColumn(t *testing.T) {
	dataset := &DatasetPreviewResult{Columns: []string{"id", "batchSeq"}}
	eng := &Engine{Cfg: Config{MemoryLimit: "512MB", Threads: 2}, Iceberg: &stubIcebergBackend{branches: map[string]*DatasetPreviewResult{"main": dataset}}}
	run := func(mode, watermark string) *PreviewResult {
		t.Helper()
		res, err := eng.Execute(t.Context(), JobRequest{RunID: "prev_dataset", OrgID: "default", Ontology: "mro", Mode: "PREVIEW", Limit: 50,
			Definition: PipelineDefinition{ID: "pipe_dataset", APIName: "dataset", WatermarkColumn: "batchSeq", WatermarkValue: watermark,
				Nodes: []PipelineNode{{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "ICEBERG_DATASET", DatasetName: "orders", IncrementalMode: mode}}}}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Preview
	}
	if res := run("WATERMARK", "9"); len(res.PreviewRows) != 0 || res.WatermarkAfter != "9" {
		t.Errorf("an empty dataset: %+v", res)
	}
	for seq := 8; seq <= 11; seq++ {
		dataset.Rows = append(dataset.Rows, map[string]any{"id": fmt.Sprint("r", seq), "batchSeq": int64(seq)})
	}
	if res := run("WATERMARK", "9"); len(res.PreviewRows) != 2 || res.WatermarkAfter != "11" {
		t.Errorf("after 9: %+v; want 10 and 11", res)
	}
	if res := run("WATERMARK", "11"); len(res.PreviewRows) != 0 || res.WatermarkAfter != "11" {
		t.Errorf("after 11: %+v; want no rows", res)
	}
	if res := run("FULL", "9"); len(res.PreviewRows) != 4 {
		t.Errorf("a full read: %+v; want all rows", res)
	}
}
