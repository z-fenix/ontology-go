package indexer

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/spec"
)

// SourceColumnMeta describes one column discovered by a zero-row datasource metadata probe.
type SourceColumnMeta struct {
	Name       string `json:"name"`
	SourceType string `json:"sourceType,omitempty"`
}

// ColumnInspector is implemented by RowSources capable of zero-row schema metadata inspection
// (PostgreSQL, MySQL, SQL Server, ClickHouse, and S3 Apache Parquet).
type ColumnInspector interface {
	InspectColumns(ctx context.Context, p *sourcePlan) ([]SourceColumnMeta, error)
}

// InspectDatasourceSchemaDrift probes source metadata without scanning rows across all 5 supported
// tabular connectors (postgres, mysql, mssql, clickhouse, s3_parquet) and compares discovered source
// columns against the object type's declared datasource mappings.
func InspectDatasourceSchemaDrift(
	ctx context.Context,
	connKind string,
	src RowSource,
	ot *spec.ObjectType,
	ds *spec.Datasource,
	idx int,
) (SchemaDriftReport, error) {
	plan, err := planForDatasource(ot, ds, idx)
	if err != nil {
		return SchemaDriftReport{}, err
	}
	kind := strings.ToLower(strings.TrimSpace(connKind))
	if kind == "" {
		kind = inferConnectorKind(src)
	}
	rep := SchemaDriftReport{
		ConnectorKind: kind,
		Policy:        plan.driftPolicy,
	}
	if plan.driftPolicy == "IGNORE" {
		return rep, nil
	}
	if src == nil {
		return rep, fmt.Errorf("connector %q has no source configured for schema drift inspection", ds.Connector)
	}
	inspector, ok := src.(ColumnInspector)
	if !ok {
		return rep, fmt.Errorf("connector %q (%s) does not support zero-row schema drift inspection", ds.Connector, kind)
	}
	cols, err := inspector.InspectColumns(ctx, plan)
	if err != nil {
		return rep, err
	}
	return compareSourceColumnsToPlan(plan, kind, cols), nil
}

func inferConnectorKind(src RowSource) string {
	switch src.(type) {
	case *PostgresSource, PostgresSource:
		return "postgres"
	case *MySQLSource:
		return "mysql"
	case *MSSQLSource:
		return "mssql"
	case *ClickHouseSource:
		return "clickhouse"
	case *ParquetSource:
		return "s3_parquet"
	default:
		return ""
	}
}

func compareSourceColumnsToPlan(plan *sourcePlan, kind string, cols []SourceColumnMeta) SchemaDriftReport {
	rep := SchemaDriftReport{
		ConnectorKind:     kind,
		Policy:            plan.driftPolicy,
		SourceColumnTypes: make(map[string]string, len(cols)),
	}
	actualSet := make(map[string]bool, len(cols))
	actualList := make([]string, 0, len(cols))
	for _, c := range cols {
		lc := strings.ToLower(c.Name)
		if actualSet[lc] {
			continue
		}
		actualSet[lc] = true
		actualList = append(actualList, c.Name)
		if c.SourceType != "" {
			rep.SourceColumnTypes[c.Name] = c.SourceType
		}
	}
	sort.Strings(actualList)
	rep.SourceColumns = actualList
	if len(rep.SourceColumnTypes) == 0 {
		rep.SourceColumnTypes = nil
	}

	expectedSet := map[string]bool{}
	for _, c := range plan.columns {
		lc := strings.ToLower(c.col)
		expectedSet[lc] = true
		if !actualSet[lc] {
			rep.MissingColumns = append(rep.MissingColumns, c.col)
		}
	}
	if plan.tsCol != "" {
		lc := strings.ToLower(plan.tsCol)
		expectedSet[lc] = true
		if !actualSet[lc] {
			rep.MissingColumns = append(rep.MissingColumns, plan.tsCol)
		}
	}
	for _, col := range actualList {
		if !expectedSet[strings.ToLower(col)] {
			rep.ExtraColumns = append(rep.ExtraColumns, col)
		}
	}
	sort.Strings(rep.MissingColumns)
	sort.Strings(rep.ExtraColumns)
	rep.Detected = len(rep.MissingColumns) > 0 || len(rep.ExtraColumns) > 0
	return rep
}

// InspectColumns implements ColumnInspector for PostgreSQL (zero rows via WHERE false).
func (s PostgresSource) InspectColumns(ctx context.Context, p *sourcePlan) ([]SourceColumnMeta, error) {
	if s.Q == nil {
		return nil, errors.New("postgres source has no querier configured")
	}
	rows, err := s.Q.Query(ctx, fmt.Sprintf(`SELECT * FROM %s WHERE false`, p.fromClause()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	descs := rows.FieldDescriptions()
	out := make([]SourceColumnMeta, 0, len(descs))
	for _, fd := range descs {
		out = append(out, SourceColumnMeta{
			Name:       fd.Name,
			SourceType: pgOIDName(fd.DataTypeOID),
		})
	}
	return out, rows.Err()
}

func pgOIDName(oid uint32) string {
	switch oid {
	case 16:
		return "boolean"
	case 20:
		return "bigint"
	case 21:
		return "smallint"
	case 23:
		return "integer"
	case 25:
		return "text"
	case 114:
		return "json"
	case 700:
		return "real"
	case 701:
		return "double precision"
	case 1043:
		return "varchar"
	case 1082:
		return "date"
	case 1114:
		return "timestamp"
	case 1184:
		return "timestamptz"
	case 1700:
		return "numeric"
	case 2950:
		return "uuid"
	case 3802:
		return "jsonb"
	default:
		if oid == 0 {
			return ""
		}
		return fmt.Sprintf("oid:%d", oid)
	}
}

func sqlColumnTypesMeta(rows *sql.Rows) ([]SourceColumnMeta, error) {
	cts, err := rows.ColumnTypes()
	if err != nil {
		cols, cerr := rows.Columns()
		if cerr != nil {
			return nil, err
		}
		out := make([]SourceColumnMeta, 0, len(cols))
		for _, c := range cols {
			out = append(out, SourceColumnMeta{Name: c})
		}
		return out, nil
	}
	out := make([]SourceColumnMeta, 0, len(cts))
	for _, ct := range cts {
		out = append(out, SourceColumnMeta{
			Name:       ct.Name(),
			SourceType: ct.DatabaseTypeName(),
		})
	}
	return out, nil
}

// InspectColumns implements ColumnInspector for MySQL (zero rows via LIMIT 0 + sql.Rows.ColumnTypes).
func (s *MySQLSource) InspectColumns(ctx context.Context, p *sourcePlan) ([]SourceColumnMeta, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("mysql source has no db configured")
	}
	from := mysqlTableIdent(p.table)
	if p.transformSQL != "" {
		from = "(" + p.transformSQL + ") AS _onto_transform"
	}
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT * FROM %s LIMIT 0", from))
	if err != nil {
		return nil, fmt.Errorf("mysql inspect %s: %w", p.table, err)
	}
	defer rows.Close()
	return sqlColumnTypesMeta(rows)
}

// InspectColumns implements ColumnInspector for SQL Server (zero rows via SELECT TOP (0) + sql.Rows.ColumnTypes).
func (s *MSSQLSource) InspectColumns(ctx context.Context, p *sourcePlan) ([]SourceColumnMeta, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("mssql source has no db configured")
	}
	from := mssqlTableIdent(p.table)
	if p.transformSQL != "" {
		from = "(" + p.transformSQL + ") AS _onto_transform"
	}
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT TOP (0) * FROM %s", from))
	if err != nil {
		return nil, fmt.Errorf("mssql inspect %s: %w", p.table, err)
	}
	defer rows.Close()
	return sqlColumnTypesMeta(rows)
}

// InspectColumns implements ColumnInspector for ClickHouse (zero rows via WHERE 1=0 LIMIT 0 + sql.Rows.ColumnTypes).
func (s *ClickHouseSource) InspectColumns(ctx context.Context, p *sourcePlan) ([]SourceColumnMeta, error) {
	if s == nil || s.DB == nil {
		return nil, errors.New("clickhouse source has no db configured")
	}
	from := chTableIdent(p.table)
	if p.transformSQL != "" {
		from = "(" + p.transformSQL + ") AS _onto_transform"
	}
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT * FROM %s WHERE 1=0 LIMIT 0", from))
	if err != nil {
		return nil, fmt.Errorf("clickhouse inspect %s: %w", p.table, err)
	}
	defer rows.Close()
	return sqlColumnTypesMeta(rows)
}

// InspectColumns implements ColumnInspector for S3 Apache Parquet by fetching ONLY the trailing
// Parquet Footer FileMetaData via HTTP Range GET (zero row-group scans).
func (s *ParquetSource) InspectColumns(ctx context.Context, p *sourcePlan) ([]SourceColumnMeta, error) {
	keys, err := s.resolveKeys(ctx, p.table)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("parquet inspect %s: no .parquet files found", p.table)
	}
	// Inspect the newest sorted partition file's footer metadata.
	key := keys[len(keys)-1]
	if rr, ok := s.Storage.(ParquetRangeReader); ok {
		cols, _, _, err := InspectParquetFooterColumns(ctx, rr, key)
		return cols, err
	}
	// Fallback when custom test reader only implements ParquetObjectReader (still inspects FileMetaData only).
	data, err := s.Storage.GetObject(ctx, key, s.maxBytes())
	if err != nil {
		return nil, fmt.Errorf("parquet inspect %q: %w", key, err)
	}
	return parquetSchemaColumns(bytes.NewReader(data), int64(len(data)))
}

const parquetFooterPrefetchBytes int64 = 64 * 1024

// InspectParquetFooterColumns reads ONLY the trailing Parquet Footer FileMetaData bytes using
// HeadObject + HTTP Range GET (zero row-group reads) and returns discovered columns plus telemetry.
func InspectParquetFooterColumns(ctx context.Context, rr ParquetRangeReader, key string) ([]SourceColumnMeta, int64, int, error) {
	size, exists, err := rr.HeadObject(ctx, key)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("parquet head %q: %w", key, err)
	}
	if !exists || size < 12 {
		return nil, 0, 0, fmt.Errorf("parquet object %q not found or too small (%d bytes)", key, size)
	}
	ra := &parquetFooterReaderAt{
		ctx:  ctx,
		rr:   rr,
		key:  key,
		size: size,
	}
	// Prefetch only the trailing window (<= 64 KiB) which holds the 8-byte trailer and FileMetaData footer
	// for almost all Parquet files in a single S3 Range GET without touching row-group data pages.
	tailStart := size - parquetFooterPrefetchBytes
	if tailStart < 0 {
		tailStart = 0
	}
	tail, err := rr.GetObjectRange(ctx, key, tailStart, size-1)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("parquet range footer %q: %w", key, err)
	}
	ra.tailStart = tailStart
	ra.tailBuf = tail
	ra.bytesRead = int64(len(tail))
	ra.rangeCalls = 1

	cols, err := parquetSchemaColumns(ra, size)
	return cols, ra.bytesRead, ra.rangeCalls, err
}

type parquetFooterReaderAt struct {
	ctx        context.Context
	rr         ParquetRangeReader
	key        string
	size       int64
	mu         sync.Mutex
	tailStart  int64
	tailBuf    []byte
	bytesRead  int64
	rangeCalls int
}

func (r *parquetFooterReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= r.size {
		return 0, io.EOF
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if off >= r.tailStart && off < r.tailStart+int64(len(r.tailBuf)) {
		n := copy(p, r.tailBuf[off-r.tailStart:])
		if n == len(p) || off+int64(n) >= r.size {
			if n < len(p) {
				return n, io.EOF
			}
			return n, nil
		}
	}
	end := off + int64(len(p)) - 1
	if end >= r.size {
		end = r.size - 1
	}
	chunk, err := r.rr.GetObjectRange(r.ctx, r.key, off, end)
	if err != nil {
		return 0, err
	}
	r.bytesRead += int64(len(chunk))
	r.rangeCalls++
	n := copy(p, chunk)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func parquetSchemaColumns(r io.ReaderAt, size int64) ([]SourceColumnMeta, error) {
	f, err := parquet.OpenFile(r, size)
	if err != nil {
		return nil, fmt.Errorf("open parquet footer: %w", err)
	}
	fields := f.Schema().Fields()
	out := make([]SourceColumnMeta, 0, len(fields))
	for _, fld := range fields {
		typStr := ""
		if fld.Type() != nil {
			typStr = fld.Type().String()
		}
		out = append(out, SourceColumnMeta{
			Name:       fld.Name(),
			SourceType: typStr,
		})
	}
	return out, nil
}
