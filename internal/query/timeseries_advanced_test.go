package query

import (
	"context"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type fakeIcebergTSRunner struct {
	calls  atomic.Int32
	series map[string][]pipeline.RunnerTimeSeriesPoint
}

func (f *fakeIcebergTSRunner) QueryDataset(context.Context, pipeline.RunnerDatasetQueryRequest) (*pipeline.RunnerDatasetQueryResult, error) {
	return &pipeline.RunnerDatasetQueryResult{}, nil
}

func (f *fakeIcebergTSRunner) TimeSeriesRollupDataset(_ context.Context, req pipeline.RunnerTimeSeriesRollupRequest) (*pipeline.RunnerTimeSeriesRollupResult, error) {
	f.calls.Add(1)
	out := map[string][]pipeline.RunnerTimeSeriesPoint{}
	for _, sid := range req.SeriesIDs {
		if pts, ok := f.series[sid]; ok {
			out[sid] = pts
		}
	}
	return &pipeline.RunnerTimeSeriesRollupResult{
		Dataset: req.Dataset,
		Branch:  req.Branch,
		Series:  out,
	}, nil
}

func compileTimeSeriesAdvancedTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: fleet_ts
  displayName: Fleet Telemetry
  connectors:
    mysql_ts:
      kind: mysql
      dsnRef: env://MYSQL_TS_DSN
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Turbine
    displayName: Turbine
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      inletTemp:
        type: timeseries
        markings: [ORGANIZATION:OPS]
        timeseries:
          dataset: turbine_telemetry
          seriesIdColumn: sensor_key
          timestampColumn: sample_ts
          valueColumn: metric_val
          defaultUnit: C
          defaultInterval: 5m
      outletTemp:
        type: timeseries
        markings: [CLASSIFICATION:SECRET]
        timeseries:
          dataset: turbine_telemetry
          defaultUnit: C
          defaultInterval: 5m
      deltaTemp:
        type: timeseries
        timeseries:
          formula:
            inputs:
              - alias: inlet
                property: inletTemp
              - alias: outlet
                property: outletTemp
            steps:
              - output: diff
                op: binaryOp
                left: outlet
                right: inlet
                binaryOp: sub
              - output: diffF
                op: convertUnit
                input: diff
                fromUnit: C
                toUnit: F
            output: diffF
      mysqlVib:
        type: timeseries
        timeseries:
          connector: mysql_ts
          table: sensor_readings
          seriesIdColumn: dev_id
          timestampColumn: recorded_at
          valueColumn: reading_val
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology failed: %v", ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile ontology failed: %v", diags)
	}
	ont.Version = 1
	return ont
}

func TestTimeSeriesHostedIcebergDerivedFormulaAndBatchPoints(t *testing.T) {
	ont := compileTimeSeriesAdvancedTestOntology(t)
	st := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref: objstore.ObjectRef{Type: "Turbine", PK: "T-1"},
				RID: "ri.fleet_ts.turbine.T-1",
				Props: map[string]any{
					"id":         "T-1",
					"inletTemp":  "T-1:inlet",
					"outletTemp": "T-1:outlet",
				},
			},
			{
				Ref: objstore.ObjectRef{Type: "Turbine", PK: "T-2"},
				RID: "ri.fleet_ts.turbine.T-2",
				Props: map[string]any{
					"id":         "T-2",
					"inletTemp":  "T-2:inlet",
					"outletTemp": "T-2:outlet",
				},
			},
		},
	}

	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Minute)
	runner := &fakeIcebergTSRunner{
		series: map[string][]pipeline.RunnerTimeSeriesPoint{
			"T-1:inlet":  {{Timestamp: t0, Value: 10}, {Timestamp: t1, Value: 20}},
			"T-1:outlet": {{Timestamp: t0, Value: 30}, {Timestamp: t1, Value: 50}},
			"T-2:inlet":  {{Timestamp: t0, Value: 15}, {Timestamp: t1, Value: 25}},
			"T-2:outlet": {{Timestamp: t0, Value: 25}, {Timestamp: t1, Value: 45}},
		},
	}
	vexec := NewVirtualTableExecutor(nil, nil)
	vexec.Runner = runner
	vexec.LookupDataset = func(_ context.Context, _, ds string) (*IcebergDatasetMeta, error) {
		return &IcebergDatasetMeta{
			CatalogNamespace: "default__fleet_ts",
			DefaultBranch:    "main",
			Markings:         []string{"ORGANIZATION:OPS"},
		}, nil
	}
	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      st,
		Virtual:    vexec,
	}

	from := t0.Add(-time.Minute)
	to := t1.Add(time.Minute)

	// 1. Caller missing dataset/property markings is denied cleanly (403).
	_, err := svc.GetTimeSeriesPoints(context.Background(), Caller{ID: "bob"}, "Turbine", "T-1", "inletTemp", TimeSeriesPointsRequest{
		From: &from, To: &to, Interval: "5m", Agg: "avg",
	})
	if err == nil || apperr.As(err) == nil || apperr.As(err).HTTPStatus != 403 {
		t.Fatalf("expected 403 for missing ORGANIZATION:OPS marking, got %v", err)
	}

	// 2. Caller with ORGANIZATION:OPS only can read inletTemp (Iceberg), but is blocked on derived deltaTemp
	// because deltaTemp monotonically inherited CLASSIFICATION:SECRET from outletTemp!
	opsCaller := Caller{ID: "alice", Markings: []string{"ORGANIZATION:OPS"}}
	inletRes, err := svc.GetTimeSeriesPoints(context.Background(), opsCaller, "Turbine", "T-1", "inletTemp", TimeSeriesPointsRequest{
		From: &from, To: &to, Interval: "5m", Agg: "avg",
	})
	if err != nil {
		t.Fatalf("GetTimeSeriesPoints inletTemp failed: %v", err)
	}
	if inletRes.Source != "dataset:turbine_telemetry" || len(inletRes.Points) != 2 || inletRes.Points[0].Value != 10 {
		t.Fatalf("unexpected inletTemp result: %+v", inletRes)
	}
	_, err = svc.GetTimeSeriesPoints(context.Background(), opsCaller, "Turbine", "T-1", "deltaTemp", TimeSeriesPointsRequest{
		From: &from, To: &to, Interval: "5m", Agg: "avg",
	})
	if err == nil || apperr.As(err) == nil || apperr.As(err).HTTPStatus != 403 {
		t.Fatalf("expected 403 on derived deltaTemp without CLASSIFICATION:SECRET, got %v", err)
	}

	// 3. Caller with both markings evaluates derived deltaTemp: (30-10)=20C -> 68F; (50-20)=30C -> 86F.
	fullCaller := Caller{ID: "alice", Markings: []string{"ORGANIZATION:OPS", "CLASSIFICATION:SECRET"}}
	derivedRes, err := svc.GetTimeSeriesPoints(context.Background(), fullCaller, "Turbine", "T-1", "deltaTemp", TimeSeriesPointsRequest{
		From: &from, To: &to, Interval: "5m", Agg: "avg",
	})
	if err != nil {
		t.Fatalf("GetTimeSeriesPoints deltaTemp failed: %v", err)
	}
	if derivedRes.Source != "formula:deltaTemp" || derivedRes.Unit != "F" || len(derivedRes.Points) != 2 {
		t.Fatalf("unexpected derivedRes: %+v", derivedRes)
	}
	if math.Abs(derivedRes.Points[0].Value-68.0) > 1e-4 || math.Abs(derivedRes.Points[1].Value-86.0) > 1e-4 {
		t.Fatalf("expected [68F, 86F], got %+v", derivedRes.Points)
	}

	// 4. Vectorized batch-points coalesces T-1 & T-2 inletTemp into a SINGLE Iceberg RPC!
	beforeCalls := runner.calls.Load()
	batchRes, err := svc.BatchTimeSeriesPoints(context.Background(), fullCaller, TimeSeriesBatchPointsRequest{
		From:     from.Format(time.RFC3339),
		To:       to.Format(time.RFC3339),
		Interval: "5m",
		Agg:      "avg",
		Items: []TimeSeriesBatchItemRequest{
			{ObjectType: "Turbine", PK: "T-1", Property: "inletTemp"},
			{ObjectType: "Turbine", PK: "T-2", Property: "inletTemp"},
			{ObjectType: "Turbine", PK: "T-MISSING", Property: "inletTemp"},
		},
	})
	if err != nil {
		t.Fatalf("BatchTimeSeriesPoints failed: %v", err)
	}
	afterCalls := runner.calls.Load()
	if afterCalls-beforeCalls != 1 {
		t.Fatalf("expected 1 vectorized Iceberg rollup RPC for 2 objects, got %d", afterCalls-beforeCalls)
	}
	if len(batchRes.Results) != 3 {
		t.Fatalf("expected 3 batch results, got %d", len(batchRes.Results))
	}
	if len(batchRes.Results[0].Points) != 2 || len(batchRes.Results[1].Points) != 2 {
		t.Fatalf("unexpected batch points: %+v", batchRes.Results)
	}
	if batchRes.Results[2].ErrorCode != "OBJECT_NOT_FOUND" && batchRes.Results[2].ErrorCode != "NOT_FOUND" {
		t.Fatalf("expected OBJECT_NOT_FOUND/NOT_FOUND item error for missing PK, got %+v", batchRes.Results[2])
	}
}

func TestMySQLAndMSSQLTimeSeriesSQLCompilation(t *testing.T) {
	from := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)

	mysqlAvg, mysqlArgs, err := compileMySQLBatchRollupSQL("sensor_readings", "dev_id", "recorded_at", "reading_val", []string{"S1", "S2"}, from, to, true, 5*time.Minute, "avg")
	if err != nil {
		t.Fatalf("compileMySQLBatchRollupSQL avg: %v", err)
	}
	if !strings.Contains(mysqlAvg, "FROM_UNIXTIME") || !strings.Contains(mysqlAvg, "`dev_id`") || len(mysqlArgs) != 6 {
		t.Fatalf("unexpected mysql avg SQL: %s args=%v", mysqlAvg, mysqlArgs)
	}

	mysqlLast, _, err := compileMySQLBatchRollupSQL("sensor_readings", "dev_id", "recorded_at", "reading_val", []string{"S1"}, from, to, false, 5*time.Minute, "last")
	if err != nil || !strings.Contains(mysqlLast, "ROW_NUMBER() OVER") {
		t.Fatalf("unexpected mysql last SQL: %s err=%v", mysqlLast, err)
	}

	mssqlAvg, mssqlArgs, err := compileMSSQLBatchRollupSQL("dbo.telemetry", "dev_id", "recorded_at", "reading_val", []string{"S1", "S2"}, from, to, true, 5*time.Minute, "avg")
	if err != nil {
		t.Fatalf("compileMSSQLBatchRollupSQL avg: %v", err)
	}
	if !strings.Contains(mssqlAvg, "DATEADD(SECOND") || !strings.Contains(mssqlAvg, "@p1") || !strings.Contains(mssqlAvg, "[dev_id]") || len(mssqlArgs) != 6 {
		t.Fatalf("unexpected mssql avg SQL: %s args=%v", mssqlAvg, mssqlArgs)
	}

	mssqlLast, _, err := compileMSSQLBatchRollupSQL("dbo.telemetry", "dev_id", "recorded_at", "reading_val", []string{"S1"}, from, to, false, 5*time.Minute, "last")
	if err != nil || !strings.Contains(mssqlLast, "ROW_NUMBER() OVER") {
		t.Fatalf("unexpected mssql last SQL: %s err=%v", mssqlLast, err)
	}
}
