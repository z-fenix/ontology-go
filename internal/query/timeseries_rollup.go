package query

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

const (
	// MaxTimeSeriesRollupObjects caps how many caller-visible objects one fleet rollup may evaluate.
	MaxTimeSeriesRollupObjects = 200
	// MinTimeSeriesRollupInterval is the finest bucket interval accepted by POST /timeseries/rollup.
	MinTimeSeriesRollupInterval = time.Minute
	// MaxTimeSeriesRollupInterval is the coarsest bucket interval accepted by POST /timeseries/rollup.
	MaxTimeSeriesRollupInterval = 24 * time.Hour
	// MaxTimeSeriesHTTPConcurrency caps concurrent outbound HTTP/function fetches during fleet rollups.
	MaxTimeSeriesHTTPConcurrency = 8
	// DefaultTimeSeriesRollupLimit is the default maximum number of time buckets returned per group.
	DefaultTimeSeriesRollupLimit = 500
	// MaxTimeSeriesRollupLimit is the hard upper bound on time buckets returned per group.
	MaxTimeSeriesRollupLimit = 5000
)

var defaultFleetMetrics = []string{"mean", "min", "max", "p50", "p95", "count"}

// TimeSeriesRollupRequest evaluates a zero-persistence federated timeseries rollup over an ObjectSet.
type TimeSeriesRollupRequest struct {
	ObjectSet       objstore.ObjectSetDef `json:"objectSet"`
	Property        string                `json:"property"`
	From            string                `json:"from,omitempty"`
	To              string                `json:"to,omitempty"`
	Interval        string                `json:"interval"`
	PerObjectAgg    string                `json:"perObjectAgg,omitempty"` // avg (default) | min | max | sum | last
	FleetMetrics    []string              `json:"fleetMetrics,omitempty"` // subset of [mean, min, max, p50, p95, count]
	GroupBy         string                `json:"groupBy,omitempty"`      // optional scalar property on target ObjectType
	Limit           int                   `json:"limit,omitempty"`
	OntologyVersion *int64                `json:"ontologyVersion,omitempty"`
}

// TimeSeriesRollupBucket holds cross-object fleet statistics for one aligned time bucket.
type TimeSeriesRollupBucket struct {
	Timestamp time.Time          `json:"ts"`
	Count     int                `json:"count"`
	Metrics   map[string]float64 `json:"metrics"`
}

// TimeSeriesRollupGroup holds fleet timeseries rollup buckets for one groupBy cohort.
type TimeSeriesRollupGroup struct {
	GroupKey         string                   `json:"groupKey"`
	GroupValue       any                      `json:"groupValue,omitempty"`
	ObjectCount      int                      `json:"objectCount"`
	SeriesWithData   int                      `json:"seriesWithData"`
	EmptySeriesCount int                      `json:"emptySeriesCount"`
	Buckets          []TimeSeriesRollupBucket `json:"buckets"`
	Truncated        bool                     `json:"truncated,omitempty"`
}

// TimeSeriesRollupResult is returned by POST /api/v1/ontologies/{ont}/timeseries/rollup.
type TimeSeriesRollupResult struct {
	ObjectType       string                   `json:"objectType"`
	Property         string                   `json:"property"`
	Source           string                   `json:"source"`
	Unit             string                   `json:"unit,omitempty"`
	Interval         string                   `json:"interval"`
	PerObjectAgg     string                   `json:"perObjectAgg"`
	FleetMetrics     []string                 `json:"fleetMetrics"`
	GroupBy          string                   `json:"groupBy,omitempty"`
	EvaluatedObjects int                      `json:"evaluatedObjects"`
	SeriesWithData   int                      `json:"seriesWithData"`
	EmptySeriesCount int                      `json:"emptySeriesCount"`
	OntologyVersion  int64                    `json:"ontologyVersion"`
	Buckets          []TimeSeriesRollupBucket `json:"buckets"`
	Groups           []TimeSeriesRollupGroup  `json:"groups,omitempty"`
	Truncated        bool                     `json:"truncated,omitempty"`
}

func validateFleetMetrics(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return slices.Clone(defaultFleetMetrics), nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, m := range raw {
		k := strings.ToLower(strings.TrimSpace(m))
		if k == "avg" {
			k = "mean"
		}
		switch k {
		case "mean", "min", "max", "p50", "p95", "count":
		default:
			return nil, apperr.BadRequest("INVALID_QUERY",
				"unsupported fleetMetric %q (expected mean, min, max, p50, p95, or count)", m)
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

func isRollupGroupByScalar(p *spec.Property) bool {
	if p == nil || p.Cipher != nil {
		return false
	}
	switch p.Type.Base {
	case spec.TString, spec.TInteger, spec.TLong, spec.TBoolean, spec.TDate, spec.TUUID, spec.TDecimal, spec.TDouble:
		return p.Type.Elem == nil
	default:
		return false
	}
}

func resolveRollupSeriesPointer(raw any, pk, propName string, cfg *spec.TimeSeriesConfig) (seriesID, source, unit string, explicitEmpty bool) {
	if cfg != nil {
		unit = cfg.DefaultUnit
		source = cfg.Connector
		if source == "" && cfg.FunctionRef != "" {
			source = "function:" + cfg.FunctionRef
		}
	}
	switch x := raw.(type) {
	case nil:
		return "", source, unit, true
	case string:
		if strings.TrimSpace(x) == "" {
			return "", source, unit, true
		}
	case map[string]any:
		if sidRaw, exists := x["seriesId"]; exists {
			sidStr, _ := sidRaw.(string)
			if strings.TrimSpace(sidStr) == "" {
				if s, ok := x["source"].(string); ok && strings.TrimSpace(s) != "" {
					source = strings.TrimSpace(s)
				}
				if s, ok := x["unit"].(string); ok && strings.TrimSpace(s) != "" {
					unit = strings.TrimSpace(s)
				}
				return "", source, unit, true
			}
		}
	}
	sid, src, u := parseTimeSeriesPointer(raw, pk, propName, cfg)
	return sid, src, u, false
}

func wrapRollupSourceErr(err error) error {
	if err == nil {
		return nil
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		if ae.HTTPStatus >= 400 && ae.HTTPStatus < 500 {
			return ae
		}
		if ae.HTTPStatus == http.StatusNotImplemented {
			return ae
		}
		status := ae.HTTPStatus
		if status != http.StatusBadGateway && status != http.StatusServiceUnavailable {
			status = http.StatusBadGateway
		}
		return apperr.New(status, "TIMESERIES_SOURCE_UNAVAILABLE", "%s", ae.Message).Wrap(ae)
	}
	var unusable *connector.Error
	var denied *secrets.EgressDenied
	if errors.As(err, &unusable) || errors.As(err, &denied) || errors.Is(err, context.DeadlineExceeded) {
		return apperr.New(http.StatusServiceUnavailable, "TIMESERIES_SOURCE_UNAVAILABLE", "timeseries source unavailable: %v", err).Wrap(err)
	}
	return apperr.New(http.StatusBadGateway, "TIMESERIES_SOURCE_UNAVAILABLE", "timeseries source query failed: %v", err).Wrap(err)
}

func formatRollupGroupKey(val any) string {
	if val == nil {
		return "(null)"
	}
	switch x := val.(type) {
	case string:
		if x == "" {
			return "(empty)"
		}
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return fmt.Sprintf("%v", x)
	}
}

func percentileSorted(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 || q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[n-1]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

func computeFleetRollupBuckets(perObjectSeries [][]TimeSeriesPoint, metrics []string, limit int) ([]TimeSeriesRollupBucket, bool) {
	byTS := map[int64][]float64{}
	tsOrder := []int64{}
	for _, pts := range perObjectSeries {
		for _, p := range pts {
			k := p.Timestamp.UTC().UnixNano()
			if _, exists := byTS[k]; !exists {
				tsOrder = append(tsOrder, k)
			}
			byTS[k] = append(byTS[k], p.Value)
		}
	}
	if len(tsOrder) == 0 {
		return []TimeSeriesRollupBucket{}, false
	}
	sort.Slice(tsOrder, func(i, j int) bool { return tsOrder[i] < tsOrder[j] })
	truncated := false
	if limit > 0 && len(tsOrder) > limit {
		truncated = true
		tsOrder = tsOrder[len(tsOrder)-limit:]
	}
	out := make([]TimeSeriesRollupBucket, 0, len(tsOrder))
	for _, k := range tsOrder {
		vals := byTS[k]
		sort.Float64s(vals)
		sum := 0.0
		for _, v := range vals {
			sum += v
		}
		m := make(map[string]float64, len(metrics))
		for _, name := range metrics {
			switch name {
			case "mean":
				m["mean"] = roundPoint(sum / float64(len(vals)))
			case "min":
				m["min"] = roundPoint(vals[0])
			case "max":
				m["max"] = roundPoint(vals[len(vals)-1])
			case "p50":
				m["p50"] = roundPoint(percentileSorted(vals, 0.50))
			case "p95":
				m["p95"] = roundPoint(percentileSorted(vals, 0.95))
			case "count":
				m["count"] = float64(len(vals))
			}
		}
		out = append(out, TimeSeriesRollupBucket{
			Timestamp: time.Unix(0, k).UTC(),
			Count:     len(vals),
			Metrics:   m,
		})
	}
	return out, truncated
}

// compilePGBatchRollupSQL constructs one parameterized PostgreSQL batch query over seriesIDs for [from, to) or [from, to].
func compilePGBatchRollupSQL(table, seriesCol, tsCol, valCol string, seriesIDs []string, from, to time.Time, toExclusive bool, bucket time.Duration, perObjectAgg string) (string, []any, error) {
	if strings.TrimSpace(table) == "" {
		return "", nil, apperr.BadRequest("INVALID_TIMESERIES_CONFIG", "postgres timeseries source requires table name")
	}
	if bucket%time.Microsecond != 0 {
		return "", nil, apperr.BadRequest("INVALID_QUERY", "timeseries interval %s is finer than PostgreSQL microsecond precision", bucket)
	}
	b := &virtualSQLBuilder{dialect: dialectPG}
	sidQ, tsQ, valQ := b.ident(seriesCol), b.ident(tsCol), b.ident(valCol)
	toOp := "<="
	if toExclusive {
		toOp = "<"
	}
	where := fmt.Sprintf(`FROM %s WHERE %s = ANY(%s::text[]) AND %s >= %s AND %s %s %s AND %s IS NOT NULL`,
		b.tableIdent(table), sidQ, b.arg(seriesIDs), tsQ, b.arg(from.UTC()), tsQ, toOp, b.arg(to.UTC()), valQ)
	if bucket == 0 || perObjectAgg == "raw" {
		sqlStr := fmt.Sprintf(`SELECT %s, %s, (%s)::float8 %s ORDER BY %s ASC, %s ASC`, sidQ, tsQ, valQ, where, sidQ, tsQ)
		return sqlStr, b.args, nil
	}
	bucketExpr := fmt.Sprintf(`date_bin(%s::bigint * interval '1 microsecond', %s, '0001-01-01 00:00:00+00')`, b.arg(bucket.Microseconds()), tsQ)
	if perObjectAgg == "last" {
		sqlStr := fmt.Sprintf(
			`SELECT DISTINCT ON (sid, bucket) sid, bucket, value::float8 FROM (SELECT %s AS sid, %s AS bucket, %s AS ts, (%s)::float8 AS value %s) p ORDER BY sid, bucket ASC, ts DESC`,
			sidQ, bucketExpr, tsQ, valQ, where,
		)
		return sqlStr, b.args, nil
	}
	aggExpr := map[string]string{
		"avg":   fmt.Sprintf("avg((%s)::float8)", valQ),
		"min":   fmt.Sprintf("min((%s)::float8)", valQ),
		"max":   fmt.Sprintf("max((%s)::float8)", valQ),
		"sum":   fmt.Sprintf("sum((%s)::float8)", valQ),
		"count": "count(*)::float8",
	}[perObjectAgg]
	sqlStr := fmt.Sprintf(
		`SELECT %s AS sid, %s AS bucket, %s AS val %s GROUP BY 1, 2 ORDER BY 2 ASC`,
		sidQ, bucketExpr, aggExpr, where,
	)
	return sqlStr, b.args, nil
}

// compileClickHouseBatchRollupSQL constructs one parameterized ClickHouse batch query over seriesIDs for [from, to).
func compileClickHouseBatchRollupSQL(table, seriesCol, tsCol, valCol string, seriesIDs []string, from, to time.Time, bucket time.Duration, perObjectAgg string) (string, []any, error) {
	if strings.TrimSpace(table) == "" {
		return "", nil, apperr.BadRequest("INVALID_TIMESERIES_CONFIG", "clickhouse timeseries source requires table name")
	}
	sec := int64(bucket.Seconds())
	if sec <= 0 {
		return "", nil, apperr.BadRequest("INVALID_QUERY", "clickhouse timeseries interval must be at least 1s")
	}
	b := &virtualSQLBuilder{dialect: dialectClickHouse}
	sidQ, tsQ, valQ := b.ident(seriesCol), b.ident(tsCol), b.ident(valCol)
	placeholders := make([]string, len(seriesIDs))
	for i, sid := range seriesIDs {
		placeholders[i] = b.arg(sid)
	}
	fromArg := b.arg(from.UTC())
	toArg := b.arg(to.UTC())
	aggExpr := map[string]string{
		"avg":  fmt.Sprintf("avg(toFloat64(%s))", valQ),
		"min":  fmt.Sprintf("min(toFloat64(%s))", valQ),
		"max":  fmt.Sprintf("max(toFloat64(%s))", valQ),
		"sum":  fmt.Sprintf("sum(toFloat64(%s))", valQ),
		"last": fmt.Sprintf("argMax(toFloat64(%s), %s)", valQ, tsQ),
	}[perObjectAgg]
	sqlStr := fmt.Sprintf(
		`SELECT %s, toStartOfInterval(%s, INTERVAL %d SECOND) AS bucket, %s AS val FROM %s WHERE %s IN (%s) AND %s >= %s AND %s < %s AND isNotNull(%s) GROUP BY %s, bucket ORDER BY bucket ASC`,
		sidQ, tsQ, sec, aggExpr, b.tableIdent(table), sidQ, strings.Join(placeholders, ", "), tsQ, fromArg, tsQ, toArg, valQ, sidQ,
	)
	return sqlStr, b.args, nil
}

// compileMySQLBatchRollupSQL constructs a parameterized MySQL 8+ timeseries rollup/range SQL query.
func compileMySQLBatchRollupSQL(table, seriesCol, tsCol, valCol string, seriesIDs []string, from, to time.Time, toExclusive bool, bucket time.Duration, agg string) (string, []any, error) {
	if strings.TrimSpace(table) == "" {
		return "", nil, apperr.BadRequest("INVALID_TIMESERIES_CONFIG", "mysql timeseries source requires table name")
	}
	b := &virtualSQLBuilder{dialect: dialectMySQL}
	sidQ, tsQ, valQ := b.ident(seriesCol), b.ident(tsCol), b.ident(valCol)
	toOp := "<="
	if toExclusive {
		toOp = "<"
	}
	buildWhere := func() string {
		ph := make([]string, len(seriesIDs))
		for i, sid := range seriesIDs {
			ph[i] = b.arg(sid)
		}
		return fmt.Sprintf(`FROM %s WHERE %s IN (%s) AND %s >= %s AND %s %s %s AND %s IS NOT NULL`,
			b.tableIdent(table), sidQ, strings.Join(ph, ", "), tsQ, b.arg(from.UTC()), tsQ, toOp, b.arg(to.UTC()), valQ)
	}
	if bucket == 0 || agg == "raw" {
		where := buildWhere()
		return fmt.Sprintf(`SELECT %s, %s, CAST(%s AS DOUBLE) %s ORDER BY %s ASC, %s ASC`, sidQ, tsQ, valQ, where, sidQ, tsQ), b.args, nil
	}
	sec := int64(bucket.Seconds())
	if sec <= 0 {
		return "", nil, apperr.BadRequest("INVALID_QUERY", "mysql timeseries interval must be at least 1s")
	}
	if agg == "last" {
		bucketExpr := fmt.Sprintf(`FROM_UNIXTIME(FLOOR(UNIX_TIMESTAMP(%s) / %s) * %s)`, tsQ, b.arg(sec), b.arg(sec))
		partExpr := fmt.Sprintf(`FLOOR(UNIX_TIMESTAMP(%s) / %s)`, tsQ, b.arg(sec))
		where := buildWhere()
		sqlStr := fmt.Sprintf(
			`SELECT sid, bucket, val FROM (SELECT %s AS sid, %s AS bucket, CAST(%s AS DOUBLE) AS val, ROW_NUMBER() OVER (PARTITION BY %s, %s ORDER BY %s DESC) AS rn %s) t WHERE rn = 1 ORDER BY sid ASC, bucket ASC`,
			sidQ, bucketExpr, valQ, sidQ, partExpr, tsQ, where,
		)
		return sqlStr, b.args, nil
	}
	bucketExpr := fmt.Sprintf(`FROM_UNIXTIME(FLOOR(UNIX_TIMESTAMP(%s) / %s) * %s)`, tsQ, b.arg(sec), b.arg(sec))
	where := buildWhere()
	aggExpr := map[string]string{
		"avg":   fmt.Sprintf("AVG(CAST(%s AS DOUBLE))", valQ),
		"min":   fmt.Sprintf("MIN(CAST(%s AS DOUBLE))", valQ),
		"max":   fmt.Sprintf("MAX(CAST(%s AS DOUBLE))", valQ),
		"sum":   fmt.Sprintf("SUM(CAST(%s AS DOUBLE))", valQ),
		"count": "CAST(COUNT(*) AS DOUBLE)",
	}[agg]
	sqlStr := fmt.Sprintf(
		`SELECT %s AS sid, %s AS bucket, %s AS val %s GROUP BY sid, bucket ORDER BY sid ASC, bucket ASC`,
		sidQ, bucketExpr, aggExpr, where,
	)
	return sqlStr, b.args, nil
}

// compileMSSQLBatchRollupSQL constructs a parameterized SQL Server timeseries rollup/range SQL query.
func compileMSSQLBatchRollupSQL(table, seriesCol, tsCol, valCol string, seriesIDs []string, from, to time.Time, toExclusive bool, bucket time.Duration, agg string) (string, []any, error) {
	if strings.TrimSpace(table) == "" {
		return "", nil, apperr.BadRequest("INVALID_TIMESERIES_CONFIG", "mssql timeseries source requires table name")
	}
	b := &virtualSQLBuilder{dialect: dialectMSSQL}
	sidQ, tsQ, valQ := b.ident(seriesCol), b.ident(tsCol), b.ident(valCol)
	toOp := "<="
	if toExclusive {
		toOp = "<"
	}
	buildWhere := func() string {
		ph := make([]string, len(seriesIDs))
		for i, sid := range seriesIDs {
			ph[i] = b.arg(sid)
		}
		return fmt.Sprintf(`FROM %s WHERE %s IN (%s) AND %s >= %s AND %s %s %s AND %s IS NOT NULL`,
			b.tableIdent(table), sidQ, strings.Join(ph, ", "), tsQ, b.arg(from.UTC()), tsQ, toOp, b.arg(to.UTC()), valQ)
	}
	if bucket == 0 || agg == "raw" {
		where := buildWhere()
		return fmt.Sprintf(`SELECT %s, %s, CAST(%s AS FLOAT) %s ORDER BY %s ASC, %s ASC`, sidQ, tsQ, valQ, where, sidQ, tsQ), b.args, nil
	}
	sec := int64(bucket.Seconds())
	if sec <= 0 {
		return "", nil, apperr.BadRequest("INVALID_QUERY", "mssql timeseries interval must be at least 1s")
	}
	bucketExpr := fmt.Sprintf(`DATEADD(SECOND, CAST(FLOOR(CAST(DATEDIFF_BIG(SECOND, '1970-01-01T00:00:00', %s) AS FLOAT) / %s) AS BIGINT) * %s, '1970-01-01T00:00:00')`,
		tsQ, b.arg(sec), b.arg(sec))
	if agg == "last" {
		partExpr := fmt.Sprintf(`CAST(FLOOR(CAST(DATEDIFF_BIG(SECOND, '1970-01-01T00:00:00', %s) AS FLOAT) / %s) AS BIGINT)`, tsQ, b.arg(sec))
		where := buildWhere()
		sqlStr := fmt.Sprintf(
			`SELECT sid, bucket, val FROM (SELECT %s AS sid, %s AS bucket, CAST(%s AS FLOAT) AS val, ROW_NUMBER() OVER (PARTITION BY %s, %s ORDER BY %s DESC) AS rn %s) s WHERE rn = 1 ORDER BY sid ASC, bucket ASC`,
			sidQ, bucketExpr, valQ, sidQ, partExpr, tsQ, where,
		)
		return sqlStr, b.args, nil
	}
	where := buildWhere()
	aggExpr := map[string]string{
		"avg":   "AVG(val)",
		"min":   "MIN(val)",
		"max":   "MAX(val)",
		"sum":   "SUM(val)",
		"count": "CAST(COUNT(*) AS FLOAT)",
	}[agg]
	sqlStr := fmt.Sprintf(
		`SELECT sid, bucket, %s AS agg_val FROM (SELECT %s AS sid, %s AS bucket, CAST(%s AS FLOAT) AS val %s) s GROUP BY sid, bucket ORDER BY sid ASC, bucket ASC`,
		aggExpr, sidQ, bucketExpr, valQ, where,
	)
	return sqlStr, b.args, nil
}

func (s *Service) fetchTimeSeriesBatchViaPG(ctx context.Context, cname string, conn spec.Connector, table, seriesCol, tsCol, valCol string, seriesIDs []string,
	from, to time.Time, toExclusive bool, bucket time.Duration, perObjectAgg string) (map[string][]TimeSeriesPoint, error) {
	sqlStr, args, err := compilePGBatchRollupSQL(table, seriesCol, tsCol, valCol, seriesIDs, from, to, toExclusive, bucket, perObjectAgg)
	if err != nil {
		return nil, err
	}
	pool, err := s.virtualExec().pgPool(ctx, cname, conn)
	if err != nil {
		return nil, wrapRollupSourceErr(err)
	}
	out := make(map[string][]TimeSeriesPoint, len(seriesIDs))
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, sqlStr, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sid string
			var ts time.Time
			var val float64
			if err := rows.Scan(&sid, &ts, &val); err != nil {
				return err
			}
			out[sid] = append(out[sid], TimeSeriesPoint{Timestamp: ts.UTC(), Value: roundPoint(val)})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_SOURCE_UNAVAILABLE", "postgres batch timeseries rollup query: %v", err).Wrap(err)
	}
	return out, nil
}

func (s *Service) fetchTimeSeriesBatchViaClickHouse(ctx context.Context, cname string, conn spec.Connector, table, seriesCol, tsCol, valCol string, seriesIDs []string,
	from, to time.Time, bucket time.Duration, perObjectAgg string) (map[string][]TimeSeriesPoint, error) {
	sqlStr, args, err := compileClickHouseBatchRollupSQL(table, seriesCol, tsCol, valCol, seriesIDs, from, to, bucket, perObjectAgg)
	if err != nil {
		return nil, err
	}
	db, err := s.virtualExec().clickhouseDB(ctx, cname, conn)
	if err != nil {
		return nil, wrapRollupSourceErr(err)
	}
	return querySQLBatchRollup(ctx, db, sqlStr, args, "clickhouse")
}

func (s *Service) fetchTimeSeriesBatchViaMySQL(ctx context.Context, cname string, conn spec.Connector, table, seriesCol, tsCol, valCol string, seriesIDs []string,
	from, to time.Time, toExclusive bool, bucket time.Duration, agg string) (map[string][]TimeSeriesPoint, error) {
	sqlStr, args, err := compileMySQLBatchRollupSQL(table, seriesCol, tsCol, valCol, seriesIDs, from, to, toExclusive, bucket, agg)
	if err != nil {
		return nil, err
	}
	db, err := s.virtualExec().mysqlDB(ctx, cname, conn)
	if err != nil {
		return nil, wrapRollupSourceErr(err)
	}
	return querySQLBatchRollup(ctx, db, sqlStr, args, "mysql")
}

func (s *Service) fetchTimeSeriesBatchViaMSSQL(ctx context.Context, cname string, conn spec.Connector, table, seriesCol, tsCol, valCol string, seriesIDs []string,
	from, to time.Time, toExclusive bool, bucket time.Duration, agg string) (map[string][]TimeSeriesPoint, error) {
	sqlStr, args, err := compileMSSQLBatchRollupSQL(table, seriesCol, tsCol, valCol, seriesIDs, from, to, toExclusive, bucket, agg)
	if err != nil {
		return nil, err
	}
	db, err := s.virtualExec().mssqlDB(ctx, cname, conn)
	if err != nil {
		return nil, wrapRollupSourceErr(err)
	}
	return querySQLBatchRollup(ctx, db, sqlStr, args, "mssql")
}

func querySQLBatchRollup(ctx context.Context, db *sql.DB, sqlStr string, args []any, driver string) (map[string][]TimeSeriesPoint, error) {
	rows, err := db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_SOURCE_UNAVAILABLE", "%s batch timeseries rollup query: %v", driver, err).Wrap(err)
	}
	defer rows.Close()
	out := map[string][]TimeSeriesPoint{}
	for rows.Next() {
		var sid string
		var tsRaw any
		var val float64
		if err := rows.Scan(&sid, &tsRaw, &val); err != nil {
			return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_SOURCE_UNAVAILABLE", "%s batch timeseries scan: %v", driver, err).Wrap(err)
		}
		var ts time.Time
		switch x := tsRaw.(type) {
		case time.Time:
			ts = x.UTC()
		case string:
			parsed, ok := parseTimestampAny(x)
			if !ok {
				continue
			}
			ts = parsed.UTC()
		case []byte:
			parsed, ok := parseTimestampAny(string(x))
			if !ok {
				continue
			}
			ts = parsed.UTC()
		default:
			continue
		}
		out[sid] = append(out[sid], TimeSeriesPoint{Timestamp: ts, Value: roundPoint(val)})
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "TIMESERIES_SOURCE_UNAVAILABLE", "%s batch timeseries rows: %v", driver, err).Wrap(err)
	}
	return out, nil
}

func filterHalfOpenAndSortPoints(pts []TimeSeriesPoint, from, to time.Time) []TimeSeriesPoint {
	out := make([]TimeSeriesPoint, 0, len(pts))
	for _, p := range pts {
		if p.Timestamp.Before(from) || !p.Timestamp.Before(to) {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Timestamp.Before(out[j].Timestamp) })
	return out
}

func (s *Service) fetchTimeSeriesBatchBounded(
	ctx context.Context,
	seriesIDs []string,
	fetchOne func(ctx context.Context, seriesID string) ([]TimeSeriesPoint, error),
	from, to time.Time,
	bucket time.Duration,
	perObjectAgg string,
) (map[string][]TimeSeriesPoint, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sem := make(chan struct{}, MaxTimeSeriesHTTPConcurrency)
	var mu sync.Mutex
	var firstErr error
	out := make(map[string][]TimeSeriesPoint, len(seriesIDs))
	var wg sync.WaitGroup

	for _, sid := range seriesIDs {
		if runCtx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-runCtx.Done():
			break
		}
		if runCtx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(seriesID string) {
			defer wg.Done()
			defer func() { <-sem }()
			rawPts, err := fetchOne(runCtx, seriesID)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = wrapRollupSourceErr(err)
					cancel()
				}
				mu.Unlock()
				return
			}
			down := downsamplePoints(filterHalfOpenAndSortPoints(rawPts, from, to), bucket, perObjectAgg)
			mu.Lock()
			if len(down) > 0 {
				out[seriesID] = down
			}
			mu.Unlock()
		}(sid)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// RollupTimeSeries evaluates a caller-authorized ObjectSet (<= 200 visible objects) and computes
// zero-persistence fleet timeseries percentiles and optional groupBy cohort curves directly from the external source.
func (s *Service) RollupTimeSeries(ctx context.Context, c Caller, req TimeSeriesRollupRequest) (*TimeSeriesRollupResult, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}

	expanded, err := s.expandObjectSet(ctx, ont.APIName, c, &req.ObjectSet, 0, map[string]bool{})
	if err != nil {
		return nil, err
	}
	plan, err := objstore.InspectObjectSet(ont, expanded, nil)
	if err != nil {
		return nil, queryErr(err)
	}
	if plan.Target.Kind != objstore.SetTargetObject {
		return nil, apperr.BadRequest("INVALID_QUERY", "timeseries rollup requires an ObjectSet targeting a concrete ObjectType (use narrowTo for interfaces)")
	}
	ot, err := objectType(ont, plan.Target.Name)
	if err != nil {
		return nil, err
	}
	propName := strings.TrimSpace(req.Property)
	if propName == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "property is required")
	}
	prop := ot.Properties[propName]
	if prop == nil {
		return nil, apperr.New(http.StatusNotFound, "PROPERTY_NOT_FOUND", "property %q not found on %s", propName, ot.APIName)
	}
	if prop.Type.Base != spec.TTimeSeries {
		return nil, apperr.BadRequest("NOT_A_TIMESERIES_PROPERTY", "property %s.%s has type %s, expected timeseries", ot.APIName, propName, prop.Type)
	}

	groupBy := strings.TrimSpace(req.GroupBy)
	var gbProp *spec.Property
	if groupBy != "" {
		gbProp = ot.Properties[groupBy]
		if gbProp == nil {
			return nil, apperr.New(http.StatusNotFound, "PROPERTY_NOT_FOUND", "groupBy property %q not found on %s", groupBy, ot.APIName)
		}
		if !isRollupGroupByScalar(gbProp) {
			return nil, apperr.BadRequest("INVALID_QUERY", "groupBy property %s.%s must be a non-encrypted scalar property", ot.APIName, groupBy)
		}
	}

	// Enforce property-level Markings and Clearance upfront (zero side-channel leakage).
	if !authz.PropertyPermittedByMarkings(prop, c.Markings) {
		return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"caller lacks required markings %v for timeseries property %s.%s", prop.Markings, ot.APIName, propName)
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	if authz.NeedsRedaction(prop, level) && prop.VisibleToRelation == "" {
		return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"caller lacks clearance for timeseries property %s.%s (%s)", ot.APIName, propName, prop.Sensitivity)
	}
	if gbProp != nil {
		if !authz.PropertyPermittedByMarkings(gbProp, c.Markings) {
			return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"caller lacks required markings %v for groupBy property %s.%s", gbProp.Markings, ot.APIName, groupBy)
		}
		if authz.NeedsRedaction(gbProp, level) && gbProp.VisibleToRelation == "" {
			return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"caller lacks clearance for groupBy property %s.%s (%s)", ot.APIName, groupBy, gbProp.Sensitivity)
		}
	}

	// Validate interval (1m..1d), perObjectAgg, fleetMetrics, time range [from, to), and limit.
	interval := strings.TrimSpace(req.Interval)
	if interval == "" && prop.TimeSeries != nil {
		interval = strings.TrimSpace(prop.TimeSeries.DefaultInterval)
	}
	if interval == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "interval is required (1m..1d)")
	}
	bucket, ierr := parseTimeSeriesInterval(interval)
	if ierr != nil || bucket < MinTimeSeriesRollupInterval || bucket > MaxTimeSeriesRollupInterval {
		return nil, apperr.BadRequest("INVALID_QUERY", "timeseries rollup interval %q must be between 1m and 1d", interval)
	}

	perObjectAgg := strings.ToLower(strings.TrimSpace(req.PerObjectAgg))
	if perObjectAgg == "" {
		perObjectAgg = "avg"
	}
	switch perObjectAgg {
	case "avg", "min", "max", "sum", "last":
	default:
		return nil, apperr.BadRequest("INVALID_QUERY", "unsupported perObjectAgg %q (use avg, min, max, sum, or last)", req.PerObjectAgg)
	}

	fleetMetrics, err := validateFleetMetrics(req.FleetMetrics)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	from := now.Add(-6 * time.Hour)
	to := now
	if fs := strings.TrimSpace(req.From); fs != "" {
		t, ok := parseTimestampAny(fs)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q (use RFC3339)", fs)
		}
		from = t.UTC()
	}
	if ts := strings.TrimSpace(req.To); ts != "" {
		t, ok := parseTimestampAny(ts)
		if !ok {
			return nil, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q (use RFC3339)", ts)
		}
		to = t.UTC()
	}
	if !to.After(from) {
		return nil, apperr.BadRequest("INVALID_QUERY", "timeseries rollup 'to' must be strictly after 'from'")
	}

	limit := req.Limit
	if limit <= 0 {
		limit = DefaultTimeSeriesRollupLimit
	}
	limit = min(limit, MaxTimeSeriesRollupLimit)

	// Validate configured timeseries source upfront so misconfigured properties always fail explicitly.
	tsCfg := prop.TimeSeries
	sourceName := ""
	var conn spec.Connector
	useFunction := false
	useDataset := false
	useFormula := false
	switch {
	case tsCfg != nil && tsCfg.Formula != nil:
		useFormula = true
		sourceName = "formula:" + propName
	case tsCfg != nil && strings.TrimSpace(tsCfg.Dataset) != "":
		useDataset = true
		sourceName = "dataset:" + strings.TrimSpace(tsCfg.Dataset)
	case tsCfg != nil && strings.TrimSpace(tsCfg.FunctionRef) != "":
		useFunction = true
		sourceName = "function:" + strings.TrimSpace(tsCfg.FunctionRef)
	case tsCfg != nil && strings.TrimSpace(tsCfg.Connector) != "":
		var ok bool
		conn, ok = ont.Connectors[tsCfg.Connector]
		if !ok {
			return nil, apperr.New(http.StatusInternalServerError, "CONNECTOR_NOT_FOUND", "timeseries connector %q not found", tsCfg.Connector)
		}
		sourceName = tsCfg.Connector
	default:
		return nil, apperr.New(http.StatusNotImplemented, "TIMESERIES_SOURCE_UNCONFIGURED",
			"timeseries property %s.%s has neither connector, dataset, formula, nor functionRef configured", ot.APIName, propName)
	}

	// Resolve caller-visible ObjectSet with 201 short-circuit (strict 422 TIMESERIES_OBJECTSET_TOO_LARGE > 200).
	var visibleObjs []ObjectView
	pageToken := ""
	for {
		remaining := (MaxTimeSeriesRollupObjects + 1) - len(visibleObjs)
		page, serr := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
			ObjectSet:       req.ObjectSet,
			PageSize:        remaining,
			PageToken:       pageToken,
			OntologyVersion: req.OntologyVersion,
		})
		if serr != nil {
			return nil, serr
		}
		visibleObjs = append(visibleObjs, page.Data...)
		if len(visibleObjs) > MaxTimeSeriesRollupObjects {
			return nil, apperr.New(http.StatusUnprocessableEntity, "TIMESERIES_OBJECTSET_TOO_LARGE",
				"timeseries rollup objectSet exceeds maximum %d visible objects", MaxTimeSeriesRollupObjects)
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}

	// Verify per-object redaction (covers properties unlocked only via VisibleToRelation).
	for _, ov := range visibleObjs {
		for _, red := range ov.Redacted {
			if red == propName {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"caller is not permitted to read timeseries property %s.%s", ot.APIName, propName)
			}
			if groupBy != "" && red == groupBy {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"caller is not permitted to read groupBy property %s.%s", ot.APIName, groupBy)
			}
		}
	}

	type objSeriesBinding struct {
		obj           ObjectView
		seriesID      string
		explicitEmpty bool
	}
	bindings := make([]objSeriesBinding, len(visibleObjs))
	uniqueSIDs := make([]string, 0, len(visibleObjs))
	seenSID := map[string]bool{}
	sidToPK := map[string]string{}
	unit := ""
	if tsCfg != nil {
		unit = tsCfg.DefaultUnit
	}
	for i, ov := range visibleObjs {
		sid, ptrSrc, ptrUnit, empty := resolveRollupSeriesPointer(ov.Properties[propName], ov.PK, propName, tsCfg)
		if useFormula {
			sid = ov.PK + ":" + propName
			empty = false
		}
		if unit == "" && ptrUnit != "" {
			unit = ptrUnit
		}
		if sourceName == "" && ptrSrc != "" {
			sourceName = ptrSrc
		}
		bindings[i] = objSeriesBinding{obj: ov, seriesID: sid, explicitEmpty: empty}
		if !empty && sid != "" && !seenSID[sid] {
			seenSID[sid] = true
			uniqueSIDs = append(uniqueSIDs, sid)
			sidToPK[sid] = ov.PK
		}
	}
	sort.Strings(uniqueSIDs)

	seriesCol, tsCol, valCol := tsCfg.EffectiveColumns()
	seriesBuckets := map[string][]TimeSeriesPoint{}
	if len(uniqueSIDs) > 0 {
		switch {
		case useFormula:
			fromCopy, toCopy := from, to
			seriesBuckets, err = s.fetchTimeSeriesBatchBounded(ctx, uniqueSIDs, func(fctx context.Context, sid string) ([]TimeSeriesPoint, error) {
				res, gerr := s.GetTimeSeriesPoints(fctx, c, ot.APIName, sidToPK[sid], propName, TimeSeriesPointsRequest{
					From:            &fromCopy,
					To:              &toCopy,
					Interval:        interval,
					Agg:             perObjectAgg,
					Limit:           MaxTimeSeriesRollupLimit,
					OntologyVersion: req.OntologyVersion,
				})
				if gerr != nil {
					return nil, gerr
				}
				return res.Points, nil
			}, from, to, bucket, perObjectAgg)
		case useDataset:
			seriesBuckets, _, err = s.fetchTimeSeriesBatchViaIceberg(ctx, ont, tsCfg, uniqueSIDs, from, to, true, bucket, perObjectAgg, MaxTimeSeriesRollupLimit)
		case useFunction:
			fnRef := strings.TrimSpace(tsCfg.FunctionRef)
			seriesBuckets, err = s.fetchTimeSeriesBatchBounded(ctx, uniqueSIDs, func(fctx context.Context, sid string) ([]TimeSeriesPoint, error) {
				return s.fetchTimeSeriesViaFunction(fctx, c, req.OntologyVersion, fnRef, ot.APIName, sidToPK[sid], propName, sid, from, to, interval, perObjectAgg)
			}, from, to, bucket, perObjectAgg)
		default:
			switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
			case "postgres":
				seriesBuckets, err = s.fetchTimeSeriesBatchViaPG(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, from, to, true, bucket, perObjectAgg)
			case "clickhouse":
				seriesBuckets, err = s.fetchTimeSeriesBatchViaClickHouse(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, from, to, bucket, perObjectAgg)
			case "mysql":
				seriesBuckets, err = s.fetchTimeSeriesBatchViaMySQL(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, from, to, true, bucket, perObjectAgg)
			case "mssql":
				seriesBuckets, err = s.fetchTimeSeriesBatchViaMSSQL(ctx, tsCfg.Connector, conn, tsCfg.Table, seriesCol, tsCol, valCol, uniqueSIDs, from, to, true, bucket, perObjectAgg)
			case "timeseries_http", "rest":
				// Validate outbound connector address & allowlist upfront even before dispatching workers.
				if _, aerr := s.virtualExec().addresses().BaseURL(ctx, tsCfg.Connector, conn); aerr != nil {
					return nil, wrapRollupSourceErr(connectorError("TIMESERIES_SOURCE_UNAVAILABLE", "timeseries connector", tsCfg.Connector, aerr))
				}
				seriesBuckets, err = s.fetchTimeSeriesBatchBounded(ctx, uniqueSIDs, func(fctx context.Context, sid string) ([]TimeSeriesPoint, error) {
					return s.fetchTimeSeriesViaHTTP(fctx, tsCfg.Connector, conn, tsCfg.Endpoint, sid, from, to, interval, perObjectAgg)
				}, from, to, bucket, perObjectAgg)
			default:
				return nil, apperr.New(http.StatusNotImplemented, "TIMESERIES_CONNECTOR_UNSUPPORTED",
					"timeseries connector kind %q is not supported", conn.Kind)
			}
		}
		if err != nil {
			return nil, wrapRollupSourceErr(err)
		}
	}

	allSeries := make([][]TimeSeriesPoint, 0, len(bindings))
	seriesWithData := 0
	emptySeriesCount := 0
	type groupAccum struct {
		groupValue       any
		objectCount      int
		seriesWithData   int
		emptySeriesCount int
		series           [][]TimeSeriesPoint
	}
	groupMap := map[string]*groupAccum{}

	for _, b := range bindings {
		var pts []TimeSeriesPoint
		if !b.explicitEmpty && b.seriesID != "" {
			pts = seriesBuckets[b.seriesID]
		}
		hasData := len(pts) > 0
		if hasData {
			seriesWithData++
			allSeries = append(allSeries, pts)
		} else {
			emptySeriesCount++
		}
		if groupBy != "" {
			gv := b.obj.Properties[groupBy]
			gk := formatRollupGroupKey(gv)
			ga := groupMap[gk]
			if ga == nil {
				ga = &groupAccum{groupValue: gv}
				groupMap[gk] = ga
			}
			ga.objectCount++
			if hasData {
				ga.seriesWithData++
				ga.series = append(ga.series, pts)
			} else {
				ga.emptySeriesCount++
			}
		}
	}

	overallBuckets, overallTrunc := computeFleetRollupBuckets(allSeries, fleetMetrics, limit)
	var groups []TimeSeriesRollupGroup
	if groupBy != "" {
		keys := make([]string, 0, len(groupMap))
		for k := range groupMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		groups = make([]TimeSeriesRollupGroup, 0, len(keys))
		for _, k := range keys {
			ga := groupMap[k]
			gbBuckets, gbTrunc := computeFleetRollupBuckets(ga.series, fleetMetrics, limit)
			groups = append(groups, TimeSeriesRollupGroup{
				GroupKey:         k,
				GroupValue:       ga.groupValue,
				ObjectCount:      ga.objectCount,
				SeriesWithData:   ga.seriesWithData,
				EmptySeriesCount: ga.emptySeriesCount,
				Buckets:          gbBuckets,
				Truncated:        gbTrunc,
			})
		}
	}

	return &TimeSeriesRollupResult{
		ObjectType:       ot.APIName,
		Property:         propName,
		Source:           sourceName,
		Unit:             unit,
		Interval:         interval,
		PerObjectAgg:     perObjectAgg,
		FleetMetrics:     fleetMetrics,
		GroupBy:          groupBy,
		EvaluatedObjects: len(bindings),
		SeriesWithData:   seriesWithData,
		EmptySeriesCount: emptySeriesCount,
		OntologyVersion:  ont.Version,
		Buckets:          overallBuckets,
		Groups:           groups,
		Truncated:        overallTrunc,
	}, nil
}

func (h *Handler) timeseriesRollup(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req TimeSeriesRollupRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.RollupTimeSeries(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "TIMESERIES_ROLLUP", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "TIMESERIES_ROLLUP",
		ObjectType:    res.ObjectType,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: len(res.Buckets),
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"property":         res.Property,
			"interval":         res.Interval,
			"perObjectAgg":     res.PerObjectAgg,
			"evaluatedObjects": res.EvaluatedObjects,
			"seriesWithData":   res.SeriesWithData,
			"emptySeriesCount": res.EmptySeriesCount,
			"groupBy":          res.GroupBy,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
