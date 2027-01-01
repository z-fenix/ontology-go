package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

type stubParquetIcebergBackend struct {
	writtenParquets map[string]int64
	writtenRows     map[string][]map[string]any
	nextSnap        int64
}

func (s *stubParquetIcebergBackend) WriteRows(_ context.Context, _, _, _, dataset, _, _, _, _ string, _ []string, _ map[string]string, rows []map[string]any) (int64, int64, error) {
	s.nextSnap++
	if s.writtenRows == nil {
		s.writtenRows = map[string][]map[string]any{}
	}
	s.writtenRows[dataset] = rows
	return s.nextSnap, int64(len(rows)), nil
}

func (s *stubParquetIcebergBackend) ScanDataset(_ context.Context, _, _, _ string, _ int64, _ int) (*DatasetPreviewResult, error) {
	return &DatasetPreviewResult{}, nil
}

func (s *stubParquetIcebergBackend) ScanDatasetIncremental(_ context.Context, _, _, _ string, _ int64) ([]map[string]any, []DatasetSchemaField, int64, bool, error) {
	return nil, nil, 0, false, nil
}

func (s *stubParquetIcebergBackend) WriteParquetWithOptions(_ context.Context, _, _, _, dataset, _, _, _, _ string, parquetPath string, _ []string, _ map[string]string, _ IcebergWriteOptions) (int64, int64, error) {
	s.nextSnap++
	if s.writtenParquets == nil {
		s.writtenParquets = map[string]int64{}
	}
	var count int64
	if parquetPath != "" {
		rows, _, err := readParquetPathForTest(parquetPath)
		if err != nil {
			return 0, 0, err
		}
		count = int64(len(rows))
		if s.writtenRows == nil {
			s.writtenRows = map[string][]map[string]any{}
		}
		s.writtenRows[dataset] = rows
	}
	s.writtenParquets[dataset] = count
	return s.nextSnap, count, nil
}

func (s *stubParquetIcebergBackend) ExportDatasetToParquet(_ context.Context, _, _, _ string, _ int64, _ string) ([]DatasetSchemaField, int64, int64, error) {
	return nil, 0, 0, nil
}

func readParquetPathForTest(path string) ([]map[string]any, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return decodeParquetToRows(context.Background(), raw)
}

func TestDuckDBAdvancedOperatorsAggregateWindowPivotUnpivotAndSixModeJoin(t *testing.T) {
	eng := &Engine{Cfg: Config{MemoryLimit: "256MB", Threads: 2, TempBaseDir: t.TempDir()}}

	// 1. AGGREGATE (COUNT, SUM, COUNT_DISTINCT, PERCENTILE)
	p50 := 0.5
	aggRes, err := eng.Execute(context.Background(), JobRequest{
		RunID: "run_agg", OrgID: "default", Ontology: "mro", Mode: "PREVIEW",
		Definition: PipelineDefinition{
			ID: "p_agg", APIName: "p_agg",
			Nodes: []PipelineNode{
				{ID: "src", Kind: NodeSource, Config: NodeConfig{
					SourceKind: "INLINE",
					InlineRows: []map[string]any{
						{"dept": "ENG", "owner": "a", "cost": 100.0},
						{"dept": "ENG", "owner": "a", "cost": 200.0},
						{"dept": "ENG", "owner": "b", "cost": 300.0},
						{"dept": "OPS", "owner": "c", "cost": 50.0},
					},
				}},
				{ID: "agg", Kind: NodeAggregate, Config: NodeConfig{
					GroupBy: []string{"dept"},
					Aggregations: []AggregateExpr{
						{OutputField: "cnt", Op: "COUNT"},
						{OutputField: "total_cost", Op: "SUM", Field: "cost"},
						{OutputField: "uniq_owners", Op: "COUNT_DISTINCT", Field: "owner"},
						{OutputField: "median_cost", Op: "PERCENTILE", Field: "cost", Percentile: &p50},
					},
				}},
			},
			Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "agg"}},
		},
	})
	if err != nil {
		t.Fatalf("AGGREGATE preview failed: %v", err)
	}
	byDept := map[string]map[string]any{}
	for _, r := range aggRes.Preview.PreviewRows {
		byDept[fmt.Sprint(r["dept"])] = r
	}
	if byDept["ENG"]["cnt"] != int64(3) || byDept["ENG"]["total_cost"] != float64(600) || byDept["ENG"]["uniq_owners"] != int64(2) || byDept["ENG"]["median_cost"] != float64(200) {
		t.Fatalf("unexpected ENG aggregate row: %+v", byDept["ENG"])
	}

	// 2. WINDOW DEDUPLICATE + COMPUTE (ROW_NUMBER, LAG, sliding SUM)
	prec1 := 1
	foll0 := 0
	winRes, err := eng.Execute(context.Background(), JobRequest{
		RunID: "run_win", OrgID: "default", Ontology: "mro", Mode: "PREVIEW",
		Definition: PipelineDefinition{
			ID: "p_win", APIName: "p_win",
			Nodes: []PipelineNode{
				{ID: "src", Kind: NodeSource, Config: NodeConfig{
					SourceKind: "INLINE",
					InlineRows: []map[string]any{
						{"k": "A", "seq": int64(1), "v": 10.0},
						{"k": "A", "seq": int64(2), "v": 25.0},
						{"k": "A", "seq": int64(3), "v": 40.0},
						{"k": "B", "seq": int64(1), "v": 5.0},
					},
				}},
				{ID: "win", Kind: NodeWindow, Config: NodeConfig{
					WindowMode:    "COMPUTE",
					PartitionBy:   []string{"k"},
					WindowOrderBy: []WindowOrderField{{Field: "seq", Direction: "ASC"}},
					Windows: []WindowExpr{
						{OutputField: "rn", Fn: "ROW_NUMBER"},
						{OutputField: "prev_v", Fn: "LAG", Field: "v", Offset: 1},
						{OutputField: "roll2", Fn: "SUM", Field: "v", FramePreceding: &prec1, FrameFollowing: &foll0},
					},
				}},
			},
			Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "win"}},
		},
	})
	if err != nil {
		t.Fatalf("WINDOW COMPUTE preview failed: %v", err)
	}
	foundSeq3 := false
	for _, r := range winRes.Preview.PreviewRows {
		if r["k"] == "A" && r["seq"] == int64(3) {
			foundSeq3 = true
			pv, ok := toFloatOrder(r["prev_v"])
			if r["rn"] != int64(3) || !ok || pv != 25 || r["roll2"] != float64(65) {
				t.Fatalf("unexpected WINDOW row for A seq=3: %+v", r)
			}
		}
	}
	if !foundSeq3 {
		t.Fatalf("missing A seq=3 in WINDOW output: %+v", winRes.Preview.PreviewRows)
	}

	dedupRes, err := eng.Execute(context.Background(), JobRequest{
		RunID: "run_dedup", OrgID: "default", Ontology: "mro", Mode: "PREVIEW",
		Definition: PipelineDefinition{
			ID: "p_dedup", APIName: "p_dedup",
			Nodes: []PipelineNode{
				{ID: "src", Kind: NodeSource, Config: NodeConfig{
					SourceKind: "INLINE",
					InlineRows: []map[string]any{
						{"k": "A", "seq": int64(1), "v": "old"},
						{"k": "A", "seq": int64(2), "v": "latest"},
						{"k": "B", "seq": int64(1), "v": "only"},
					},
				}},
				{ID: "dedup", Kind: NodeWindow, Config: NodeConfig{
					WindowMode:    "DEDUPLICATE",
					PartitionBy:   []string{"k"},
					WindowOrderBy: []WindowOrderField{{Field: "seq", Direction: "DESC"}},
				}},
			},
			Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "dedup"}},
		},
	})
	if err != nil {
		t.Fatalf("WINDOW DEDUPLICATE failed: %v", err)
	}
	if len(dedupRes.Preview.PreviewRows) != 2 {
		t.Fatalf("expected 2 deduplicated rows, got %+v", dedupRes.Preview.PreviewRows)
	}

	// 3. PIVOT -> UNPIVOT round-trip
	pivRes, err := eng.Execute(context.Background(), JobRequest{
		RunID: "run_piv", OrgID: "default", Ontology: "mro", Mode: "PREVIEW",
		Definition: PipelineDefinition{
			ID: "p_piv", APIName: "p_piv",
			Nodes: []PipelineNode{
				{ID: "src", Kind: NodeSource, Config: NodeConfig{
					SourceKind: "INLINE",
					InlineRows: []map[string]any{
						{"site": "SIN", "qtr": "Q1", "rev": 100.0},
						{"site": "SIN", "qtr": "Q2", "rev": 150.0},
					},
				}},
				{ID: "piv", Kind: NodePivot, Config: NodeConfig{
					PivotGroupBy:    []string{"site"},
					PivotOnField:    "qtr",
					PivotValueField: "rev",
					PivotValues:     []string{"Q1", "Q2"},
					PivotAgg:        "SUM",
				}},
				{ID: "unpiv", Kind: NodeUnpivot, Config: NodeConfig{
					UnpivotKeepColumns:  []string{"site"},
					UnpivotValueColumns: []string{"Q1", "Q2"},
					UnpivotNameColumn:   "period",
					UnpivotValueColumn:  "amount",
				}},
			},
			Edges: []PipelineEdge{
				{ID: "e1", Source: "src", Target: "piv"},
				{ID: "e2", Source: "piv", Target: "unpiv"},
			},
		},
	})
	if err != nil {
		t.Fatalf("PIVOT/UNPIVOT preview failed: %v", err)
	}
	if len(pivRes.Preview.PreviewRows) != 2 {
		t.Fatalf("expected 2 unpivoted rows, got %+v", pivRes.Preview.PreviewRows)
	}

	// 4. 6-mode JOIN: INNER, LEFT, RIGHT, FULL, SEMI, ANTI
	joinExpect := map[string]int{
		"INNER": 1,
		"LEFT":  2,
		"RIGHT": 2,
		"FULL":  3,
		"SEMI":  1,
		"ANTI":  1,
	}
	for mode, wantCount := range joinExpect {
		jRes, err := eng.Execute(context.Background(), JobRequest{
			RunID: "run_join_" + mode, OrgID: "default", Ontology: "mro", Mode: "PREVIEW",
			Definition: PipelineDefinition{
				ID: "p_join", APIName: "p_join",
				Nodes: []PipelineNode{
					{ID: "l", Kind: NodeSource, Config: NodeConfig{
						SourceKind: "INLINE",
						InlineRows: []map[string]any{{"id": "1", "lv": "a"}, {"id": "2", "lv": "b"}},
					}},
					{ID: "r", Kind: NodeSource, Config: NodeConfig{
						SourceKind: "INLINE",
						InlineRows: []map[string]any{{"id": "1", "rv": "x"}, {"id": "3", "rv": "z"}},
					}},
					{ID: "j", Kind: NodeJoin, Config: NodeConfig{
						JoinType: mode, LeftNodeID: "l", RightNodeID: "r", LeftKey: "id", RightKey: "id", RightPrefix: "r_",
					}},
				},
				Edges: []PipelineEdge{{ID: "e1", Source: "l", Target: "j"}, {ID: "e2", Source: "r", Target: "j"}},
			},
		})
		if err != nil {
			t.Fatalf("JOIN %s failed: %v", mode, err)
		}
		if len(jRes.Preview.PreviewRows) != wantCount {
			t.Fatalf("JOIN %s rows = %d, want %d (%+v)", mode, len(jRes.Preview.PreviewRows), wantCount, jRes.Preview.PreviewRows)
		}
	}
}

func TestDuckDBMultiInputTransformAndMultiOutputFanOut(t *testing.T) {
	// Mock runtime supporting multi-input POST /transforms/joinOrdersAndRates.
	runtimeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transforms/joinOrdersAndRates" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req struct {
			Inputs map[string][]map[string]any `json:"inputs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rateByCode := map[string]float64{}
		for _, rr := range req.Inputs["rates"] {
			rateByCode[fmt.Sprint(rr["code"])] = rr["rate"].(float64)
		}
		out := make([]map[string]any, 0, len(req.Inputs["orders"]))
		for _, or := range req.Inputs["orders"] {
			code := fmt.Sprint(or["code"])
			qty := or["qty"].(float64)
			out = append(out, map[string]any{
				"order_id": or["order_id"],
				"code":     code,
				"total":    qty * rateByCode[code],
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"rows": out})
	}))
	defer runtimeSrv.Close()

	// Mock OMS materialize callback for OBJECT_TYPE output branch.
	var materializedCalls []MaterializeRequest
	omsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req MaterializeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		materializedCalls = append(materializedCalls, req)
		_ = json.NewEncoder(w).Encode(MaterializeResult{
			Status:       "SUCCEEDED",
			InputRows:    len(req.Rows),
			OutputRows:   len(req.Rows),
			InsertedRows: len(req.Rows),
		})
	}))
	defer omsSrv.Close()

	icebergStub := &stubParquetIcebergBackend{nextSnap: 100}
	eng := &Engine{
		Cfg:     Config{MemoryLimit: "256MB", Threads: 2, TempBaseDir: t.TempDir()},
		Iceberg: icebergStub,
	}

	def := PipelineDefinition{
		ID: "pipe_multi", APIName: "multi_output_fanout", Ontology: "mro",
		Nodes: []PipelineNode{
			{ID: "src_orders", Kind: NodeSource, Config: NodeConfig{
				SourceKind: "INLINE",
				InlineRows: []map[string]any{
					{"order_id": "O-1", "code": "ENG", "qty": 2.0},
					{"order_id": "O-2", "code": "AVN", "qty": 3.0},
				},
			}},
			{ID: "src_rates", Kind: NodeSource, Config: NodeConfig{
				SourceKind: "INLINE",
				InlineRows: []map[string]any{
					{"code": "ENG", "rate": 500.0},
					{"code": "AVN", "rate": 200.0},
				},
			}},
			{ID: "xf_join", Kind: NodeTransform, Label: "Multi-Input Transform", Config: NodeConfig{
				RuntimeName:  "go_xform",
				FunctionRef:  "joinOrdersAndRates",
				TransferMode: "JSON_BATCH",
				InputAliases: map[string]string{"src_orders": "orders", "src_rates": "rates"},
			}},
			{ID: "agg_totals", Kind: NodeAggregate, Label: "Totals by Code", Config: NodeConfig{
				GroupBy:      []string{"code"},
				Aggregations: []AggregateExpr{{OutputField: "sum_total", Op: "SUM", Field: "total"}},
			}},
			{ID: "out_iceberg", Kind: NodeOutput, Label: "Detail Dataset", Config: NodeConfig{
				TargetKind: "ICEBERG_DATASET", DatasetName: "order_details", DatasetBranch: "main", DatasetWriteMode: "OVERWRITE",
			}},
			{ID: "out_obj", Kind: NodeOutput, Label: "Summary Objects", Config: NodeConfig{
				TargetKind: "OBJECT_TYPE", TargetObjectType: "CostSummary", PKField: "code", WriteMode: "UPSERT",
			}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src_orders", Target: "xf_join"},
			{ID: "e2", Source: "src_rates", Target: "xf_join"},
			{ID: "e3", Source: "xf_join", Target: "out_iceberg"},
			{ID: "e4", Source: "xf_join", Target: "agg_totals"},
			{ID: "e5", Source: "agg_totals", Target: "out_obj"},
		},
	}

	// 1. PREVIEW populates OutputPreviews for both OUTPUT nodes.
	prevRes, err := eng.Execute(context.Background(), JobRequest{
		RunID: "prun_prev", OrgID: "default", Ontology: "mro", Mode: "PREVIEW",
		Definition:    def,
		PythonTargets: map[string]PythonTarget{"go_xform": {RuntimeName: "go_xform", BaseURL: runtimeSrv.URL}},
	})
	if err != nil {
		t.Fatalf("multi-output PREVIEW failed: %v", err)
	}
	if len(prevRes.Preview.OutputPreviews["out_iceberg"]) != 2 || len(prevRes.Preview.OutputPreviews["out_obj"]) != 2 {
		t.Fatalf("expected OutputPreviews for both outputs, got %+v", prevRes.Preview.OutputPreviews)
	}

	// 2. RUN streams detail branch to IcebergParquetBackend AND materializes summary branch to OMS, recording both in run.Outputs.
	runRes, err := eng.Execute(context.Background(), JobRequest{
		RunID: "prun_multi_1", OrgID: "default", Ontology: "mro", CatalogNamespace: "default__mro", Mode: "RUN",
		Definition:    def,
		PythonTargets: map[string]PythonTarget{"go_xform": {RuntimeName: "go_xform", BaseURL: runtimeSrv.URL}},
		CallbackURL:   omsSrv.URL,
	})
	if err != nil {
		t.Fatalf("multi-output RUN failed: %v", err)
	}
	if runRes.Run.Status != "SUCCEEDED" {
		t.Fatalf("expected SUCCEEDED, got %s: %s", runRes.Run.Status, runRes.Run.ErrorMessage)
	}
	if len(runRes.Run.Outputs) != 2 {
		t.Fatalf("expected 2 run.Outputs records, got %d: %+v", len(runRes.Run.Outputs), runRes.Run.Outputs)
	}
	if icebergStub.writtenParquets["order_details"] != 2 {
		t.Fatalf("expected IcebergParquetBackend streaming write of 2 rows, got %+v", icebergStub.writtenParquets)
	}
	if len(materializedCalls) != 1 || materializedCalls[0].OutputNodeID != "out_obj" || len(materializedCalls[0].Rows) != 2 {
		t.Fatalf("unexpected OMS materialize callback: %+v", materializedCalls)
	}
}
