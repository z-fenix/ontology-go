package engine

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

type stubIcebergBackend struct {
	branches map[string]*DatasetPreviewResult
}

func (s *stubIcebergBackend) WriteRows(context.Context, string, string, string, string, string, string, string, string, []string, map[string]string, []map[string]any) (int64, int64, error) {
	return 0, 0, nil
}

func (s *stubIcebergBackend) ScanDataset(_ context.Context, _, dataset, branch string, _ int64, _ int) (*DatasetPreviewResult, error) {
	if res, ok := s.branches[branch]; ok {
		return res, nil
	}
	return nil, NewAPIError(http.StatusNotFound, "BRANCH_NOT_FOUND", "branch %q not found in dataset %q", branch, dataset)
}

func (s *stubIcebergBackend) ScanDatasetIncremental(context.Context, string, string, string, int64) ([]map[string]any, []DatasetSchemaField, int64, bool, error) {
	return nil, nil, 0, false, nil
}

func TestEngineQueryDatasetZeroNetworkSandboxAndBranchFallback(t *testing.T) {
	eng := &Engine{
		Cfg: Config{MemoryLimit: "256MB", Threads: 2, TempBaseDir: t.TempDir()},
		Iceberg: &stubIcebergBackend{
			branches: map[string]*DatasetPreviewResult{
				"main": {
					Dataset:    "fleet_metrics",
					Branch:     "main",
					SnapshotID: 101,
					Columns:    []string{"tail_number", "region", "hours"},
					Rows: []map[string]any{
						{"tail_number": "9V-SKA", "region": "APAC", "hours": 120.0},
						{"tail_number": "9V-SKB", "region": "EU", "hours": 80.0},
						{"tail_number": "9V-SKC", "region": "APAC", "hours": 200.0},
					},
				},
				"draft-exp": {
					Dataset:    "fleet_metrics",
					Branch:     "draft-exp",
					SnapshotID: 202,
					Columns:    []string{"tail_number", "region", "hours"},
					Rows: []map[string]any{
						{"tail_number": "9V-EXP", "region": "APAC", "hours": 999.0},
					},
				},
			},
		},
	}

	ctx := context.Background()

	// 1. Parameterized filter + ORDER BY over isolated draft branch.
	res, err := eng.QueryDataset(ctx, DatasetQueryRequest{
		Namespace: "ns",
		Dataset:   "fleet_metrics",
		Branch:    "draft-exp",
		SQL:       `SELECT "tail_number", "hours" FROM "iceberg_source" AS source_row WHERE "region" = $1 ORDER BY source_row."tail_number" ASC LIMIT $2`,
		Args:      []any{"APAC", 10},
	})
	if err != nil {
		t.Fatalf("QueryDataset draft-exp failed: %v", err)
	}
	if res.Branch != "draft-exp" || res.SnapshotID != 202 || len(res.Rows) != 1 || res.Rows[0][0] != "9V-EXP" {
		t.Fatalf("unexpected draft-exp query result: %+v", res)
	}

	// 2. FallbackToMain resolves unknown draft branch cleanly onto main snapshot + GROUP BY aggregate.
	agg, err := eng.QueryDataset(ctx, DatasetQueryRequest{
		Namespace:      "ns",
		Dataset:        "fleet_metrics",
		Branch:         "unforked-draft",
		FallbackToMain: true,
		SQL:            `SELECT "region", SUM("hours") FROM "iceberg_source" GROUP BY "region" ORDER BY "region" ASC`,
	})
	if err != nil {
		t.Fatalf("QueryDataset fallback aggregate failed: %v", err)
	}
	if agg.Branch != "main" || agg.SnapshotID != 101 || len(agg.Rows) != 2 {
		t.Fatalf("unexpected fallback aggregate result: %+v", agg)
	}
	if agg.Rows[0][0] != "APAC" || fmt.Sprint(agg.Rows[0][1]) != "320" {
		t.Errorf("expected APAC sum 320, got %v", agg.Rows[0])
	}

	// 3. Hard zero-network / zero-filesystem barrier: enable_external_access=false blocks host file reads.
	_, err = eng.QueryDataset(ctx, DatasetQueryRequest{
		Namespace: "ns",
		Dataset:   "fleet_metrics",
		Branch:    "main",
		SQL:       `SELECT * FROM read_csv_auto('/etc/hosts')`,
	})
	if err == nil || (!strings.Contains(strings.ToLower(err.Error()), "external access") && !strings.Contains(strings.ToLower(err.Error()), "disabled")) {
		t.Fatalf("expected DuckDB external_access sandbox denial for /etc/hosts, got: %v", err)
	}

	// 4. Rejects mutating SQL statements before opening DuckDB.
	_, err = eng.QueryDataset(ctx, DatasetQueryRequest{
		Namespace: "ns",
		Dataset:   "fleet_metrics",
		Branch:    "main",
		SQL:       `DROP TABLE iceberg_source`,
	})
	if err == nil {
		t.Fatalf("expected mutating DROP statement to be rejected")
	}
}
