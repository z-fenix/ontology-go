package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var reTSColIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// TimeSeriesRollupDataset scans a managed Apache Iceberg dataset snapshot into an ephemeral
// zero-network DuckDB instance (`SET enable_external_access = false`) via Parquet streaming
// and computes vectorized time-bucket aggregations or raw range scans for 1..N series IDs.
func (e *Engine) TimeSeriesRollupDataset(ctx context.Context, req TimeSeriesRollupRequest) (*TimeSeriesRollupResult, error) {
	if e == nil || e.Iceberg == nil {
		return nil, NewAPIError(http.StatusServiceUnavailable, "ICEBERG_UNAVAILABLE", "iceberg catalog is not configured")
	}
	if strings.TrimSpace(req.Namespace) == "" || strings.TrimSpace(req.Dataset) == "" {
		return nil, NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "namespace and dataset are required")
	}
	if len(req.SeriesIDs) == 0 {
		return &TimeSeriesRollupResult{
			Dataset:   req.Dataset,
			Branch:    req.Branch,
			Series:    map[string][]TimeSeriesPoint{},
			Truncated: map[string]bool{},
		}, nil
	}
	sidCol := strings.TrimSpace(req.SeriesIDColumn)
	if sidCol == "" {
		sidCol = "series_id"
	}
	tsCol := strings.TrimSpace(req.TimestampColumn)
	if tsCol == "" {
		tsCol = "ts"
	}
	valCol := strings.TrimSpace(req.ValueColumn)
	if valCol == "" {
		valCol = "value"
	}
	for _, col := range []string{sidCol, tsCol, valCol} {
		if !reTSColIdent.MatchString(col) {
			return nil, NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "invalid timeseries column identifier %q", col)
		}
	}
	fromTime, err := parseTSRFC3339(req.From)
	if err != nil {
		return nil, NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "invalid from timestamp %q: %v", req.From, err)
	}
	toTime, err := parseTSRFC3339(req.To)
	if err != nil {
		return nil, NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "invalid to timestamp %q: %v", req.To, err)
	}
	agg := strings.ToLower(strings.TrimSpace(req.Agg))
	if agg == "" {
		if req.BucketSeconds > 0 {
			agg = "avg"
		} else {
			agg = "raw"
		}
	}
	switch agg {
	case "raw", "avg", "min", "max", "sum", "last", "count":
	default:
		return nil, NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "unsupported agg %q", req.Agg)
	}
	limit := req.LimitPerSeries
	if limit <= 0 {
		limit = 500
	}
	if limit > 5000 {
		limit = 5000
	}

	start := time.Now()
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = "main"
	}

	baseTmp := e.Cfg.TempBaseDir
	if baseTmp == "" {
		baseTmp = os.TempDir()
	}
	if err := os.MkdirAll(baseTmp, 0o755); err != nil {
		return nil, fmt.Errorf("create temp base dir: %w", err)
	}
	jobDir, err := os.MkdirTemp(baseTmp, "ts-rollup-*")
	if err != nil {
		return nil, fmt.Errorf("create rollup temp dir: %w", err)
	}
	defer os.RemoveAll(jobDir)
	spillDir := filepath.Join(jobDir, "spill")
	_ = os.MkdirAll(spillDir, 0o755)

	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, fmt.Errorf("open duckdb: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := e.configureDuckDB(ctx, db, spillDir); err != nil {
		return nil, err
	}

	var resolvedSnapID int64
	loaded := false
	if streamer, ok := e.Iceberg.(IcebergParquetBackend); ok {
		pqPath := filepath.Join(jobDir, "source.parquet")
		_, snapID, written, serr := streamer.ExportDatasetToParquet(ctx, req.Namespace, req.Dataset, branch, int64(req.SnapshotID), pqPath)
		if serr != nil && req.FallbackToMain && branch != "main" {
			var apiErr *APIError
			if errors.As(serr, &apiErr) && apiErr.Code == "BRANCH_NOT_FOUND" {
				branch = "main"
				_, snapID, written, serr = streamer.ExportDatasetToParquet(ctx, req.Namespace, req.Dataset, branch, int64(req.SnapshotID), pqPath)
			}
		}
		if serr != nil {
			return nil, serr
		}
		resolvedSnapID = snapID
		if written == 0 {
			return &TimeSeriesRollupResult{
				Dataset:    req.Dataset,
				Branch:     branch,
				SnapshotID: SnapshotID(resolvedSnapID),
				Series:     map[string][]TimeSeriesPoint{},
				Truncated:  map[string]bool{},
				DurationMs: time.Since(start).Milliseconds(),
			}, nil
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE iceberg_ts AS SELECT * FROM read_parquet('%s')`, strings.ReplaceAll(pqPath, "'", "''"))); err != nil {
			return nil, fmt.Errorf("load scratch parquet into duckdb: %w", err)
		}
		loaded = true
	}

	if !loaded {
		prev, serr := e.Iceberg.ScanDataset(ctx, req.Namespace, req.Dataset, branch, int64(req.SnapshotID), 0)
		if serr != nil && req.FallbackToMain && branch != "main" {
			var apiErr *APIError
			if errors.As(serr, &apiErr) && apiErr.Code == "BRANCH_NOT_FOUND" {
				branch = "main"
				prev, serr = e.Iceberg.ScanDataset(ctx, req.Namespace, req.Dataset, branch, int64(req.SnapshotID), 0)
			}
		}
		if serr != nil {
			return nil, serr
		}
		resolvedSnapID = int64(prev.SnapshotID)
		if len(prev.Rows) == 0 {
			return &TimeSeriesRollupResult{
				Dataset:    req.Dataset,
				Branch:     branch,
				SnapshotID: SnapshotID(resolvedSnapID),
				Series:     map[string][]TimeSeriesPoint{},
				Truncated:  map[string]bool{},
				DurationMs: time.Since(start).Milliseconds(),
			}, nil
		}
		if err := loadJSONRowsIntoTempTable(ctx, db, jobDir, "iceberg_ts", prev.Columns, prev.Rows); err != nil {
			return nil, fmt.Errorf("load iceberg snapshot into duckdb: %w", err)
		}
	}

	// HARD SECURITY BARRIER: disable all DuckDB filesystem, HTTP, S3, and external access before query execution.
	if _, err := db.ExecContext(ctx, `SET enable_external_access = false`); err != nil {
		return nil, fmt.Errorf("enable DuckDB external-access sandbox: %w", err)
	}

	sidQ := qIdent(sidCol)
	tsQ := qIdent(tsCol)
	valQ := qIdent(valCol)
	toOp := "<="
	if req.ToExclusive {
		toOp = "<"
	}

	args := make([]any, 0, len(req.SeriesIDs)+3)
	inMarks := make([]string, len(req.SeriesIDs))
	for i, sid := range req.SeriesIDs {
		inMarks[i] = "?"
		args = append(args, sid)
	}
	args = append(args, fromTime.UTC(), toTime.UTC())

	var sqlText string
	if req.BucketSeconds > 0 && agg != "raw" {
		bucketSec := req.BucketSeconds
		aggExpr := map[string]string{
			"avg":   fmt.Sprintf(`AVG(CAST(%s AS DOUBLE))`, valQ),
			"min":   fmt.Sprintf(`MIN(CAST(%s AS DOUBLE))`, valQ),
			"max":   fmt.Sprintf(`MAX(CAST(%s AS DOUBLE))`, valQ),
			"sum":   fmt.Sprintf(`SUM(CAST(%s AS DOUBLE))`, valQ),
			"last":  fmt.Sprintf(`ARG_MAX(CAST(%s AS DOUBLE), CAST(%s AS TIMESTAMPTZ))`, valQ, tsQ),
			"count": `CAST(COUNT(*) AS DOUBLE)`,
		}[agg]
		bucketExpr := fmt.Sprintf(`to_timestamp(floor(epoch(CAST(%s AS TIMESTAMPTZ)) / %d) * %d)`, tsQ, bucketSec, bucketSec)
		sqlText = fmt.Sprintf(`
SELECT CAST(%s AS VARCHAR) AS sid,
       %s AS bucket_ts,
       %s AS agg_val
FROM iceberg_ts
WHERE CAST(%s AS VARCHAR) IN (%s)
  AND CAST(%s AS TIMESTAMPTZ) >= CAST(? AS TIMESTAMPTZ)
  AND CAST(%s AS TIMESTAMPTZ) %s CAST(? AS TIMESTAMPTZ)
  AND %s IS NOT NULL
GROUP BY 1, 2
ORDER BY 1 ASC, 2 ASC`,
			sidQ, bucketExpr, aggExpr, sidQ, strings.Join(inMarks, ", "), tsQ, tsQ, toOp, valQ)
	} else {
		sqlText = fmt.Sprintf(`
SELECT CAST(%s AS VARCHAR) AS sid,
       CAST(%s AS TIMESTAMPTZ) AS sample_ts,
       CAST(%s AS DOUBLE) AS sample_val
FROM iceberg_ts
WHERE CAST(%s AS VARCHAR) IN (%s)
  AND CAST(%s AS TIMESTAMPTZ) >= CAST(? AS TIMESTAMPTZ)
  AND CAST(%s AS TIMESTAMPTZ) %s CAST(? AS TIMESTAMPTZ)
  AND %s IS NOT NULL
ORDER BY 1 ASC, 2 ASC`,
			sidQ, tsQ, valQ, sidQ, strings.Join(inMarks, ", "), tsQ, tsQ, toOp, valQ)
	}

	rows, err := db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, NewAPIError(http.StatusBadRequest, "TIMESERIES_QUERY_FAILED", "duckdb timeseries rollup on %q failed: %v", req.Dataset, err)
	}
	defer rows.Close()

	series := make(map[string][]TimeSeriesPoint, len(req.SeriesIDs))
	for rows.Next() {
		var sid string
		var tsRaw any
		var val float64
		if err := rows.Scan(&sid, &tsRaw, &val); err != nil {
			return nil, fmt.Errorf("scan duckdb timeseries row: %w", err)
		}
		var ts time.Time
		switch x := tsRaw.(type) {
		case time.Time:
			ts = x.UTC()
		case string:
			parsed, perr := parseTSRFC3339(x)
			if perr != nil {
				continue
			}
			ts = parsed.UTC()
		default:
			continue
		}
		if math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		series[sid] = append(series[sid], TimeSeriesPoint{
			Timestamp: ts,
			Value:     math.Round(val*10000) / 10000,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	truncated := map[string]bool{}
	for sid, pts := range series {
		if len(pts) > limit {
			truncated[sid] = true
			series[sid] = slices.Clone(pts[len(pts)-limit:])
		}
	}

	return &TimeSeriesRollupResult{
		Dataset:    req.Dataset,
		Branch:     branch,
		SnapshotID: SnapshotID(resolvedSnapID),
		Series:     series,
		Truncated:  truncated,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func parseTSRFC3339(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format %q", raw)
}
