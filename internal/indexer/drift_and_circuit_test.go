package indexer

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/spec"
)

// driftMockDriver is a minimal zero-row database/sql/driver stub used to verify MySQL, MSSQL, and
// ClickHouse zero-row metadata drift queries and ColumnTypes extraction without external servers.
type driftMockDriver struct {
	mu      sync.Mutex
	queries []string
	cols    []string
	types   []string
}

func (d *driftMockDriver) Open(_ string) (driver.Conn, error) {
	return &driftMockConn{drv: d}, nil
}

type driftMockConn struct{ drv *driftMockDriver }

func (c *driftMockConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *driftMockConn) Close() error                        { return nil }
func (c *driftMockConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *driftMockConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.drv.mu.Lock()
	c.drv.queries = append(c.drv.queries, query)
	cols := append([]string(nil), c.drv.cols...)
	types := append([]string(nil), c.drv.types...)
	c.drv.mu.Unlock()
	return &driftMockRows{cols: cols, types: types}, nil
}

type driftMockRows struct {
	cols  []string
	types []string
}

func (r *driftMockRows) Columns() []string                       { return r.cols }
func (r *driftMockRows) Close() error                            { return nil }
func (r *driftMockRows) Next([]driver.Value) error               { return io.EOF } // strictly zero rows!
func (r *driftMockRows) ColumnTypeDatabaseTypeName(i int) string { return r.types[i] }

var (
	registerMockDriverOnce sync.Once
	globalDriftMock        = &driftMockDriver{}
)

func openDriftMockSQLDB(t *testing.T, cols, types []string) *sql.DB {
	t.Helper()
	registerMockDriverOnce.Do(func() {
		sql.Register("onto_drift_mock", globalDriftMock)
	})
	globalDriftMock.mu.Lock()
	globalDriftMock.queries = nil
	globalDriftMock.cols = cols
	globalDriftMock.types = types
	globalDriftMock.mu.Unlock()
	db, err := sql.Open("onto_drift_mock", "")
	if err != nil {
		t.Fatalf("sql.Open mock: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testDriftObjectType(connName, policy string) *spec.ObjectType {
	return &spec.ObjectType{
		APIName:       "Shipment",
		PrimaryKey:    "shipmentId",
		PropertyOrder: []string{"shipmentId", "status", "weightKg"},
		Properties: map[string]*spec.Property{
			"shipmentId": {APIName: "shipmentId", Type: spec.TypeRef{Base: spec.TString}},
			"status":     {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
			"weightKg":   {APIName: "weightKg", Type: spec.TypeRef{Base: spec.TDouble}},
		},
		Datasource: &spec.Datasource{
			Connector:         connName,
			Table:             "public.shipments",
			SchemaDriftPolicy: policy,
		},
	}
}

func TestZeroRowSchemaDriftAcrossMySQLMSSQLClickHouse(t *testing.T) {
	ctx := context.Background()
	ot := testDriftObjectType("warehouse_db", "BLOCK")

	cases := []struct {
		name      string
		kind      string
		wantSub   string
		makeSrc   func(*sql.DB) RowSource
		mockCols  []string
		mockTypes []string
	}{
		{
			name:      "mysql",
			kind:      "mysql",
			wantSub:   "LIMIT 0",
			makeSrc:   func(db *sql.DB) RowSource { return &MySQLSource{DB: db} },
			mockCols:  []string{"shipment_id", "status", "extra_carrier_code"},
			mockTypes: []string{"VARCHAR", "VARCHAR", "VARCHAR"},
		},
		{
			name:      "mssql",
			kind:      "mssql",
			wantSub:   "SELECT TOP (0)",
			makeSrc:   func(db *sql.DB) RowSource { return &MSSQLSource{DB: db} },
			mockCols:  []string{"shipment_id", "status", "extra_carrier_code"},
			mockTypes: []string{"NVARCHAR", "NVARCHAR", "NVARCHAR"},
		},
		{
			name:      "clickhouse",
			kind:      "clickhouse",
			wantSub:   "WHERE 1=0 LIMIT 0",
			makeSrc:   func(db *sql.DB) RowSource { return &ClickHouseSource{DB: db} },
			mockCols:  []string{"shipment_id", "status", "extra_carrier_code"},
			mockTypes: []string{"String", "String", "String"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openDriftMockSQLDB(t, tc.mockCols, tc.mockTypes)
			rep, err := InspectDatasourceSchemaDrift(ctx, tc.kind, tc.makeSrc(db), ot, ot.Datasource, 0)
			if err != nil {
				t.Fatalf("InspectDatasourceSchemaDrift(%s): %v", tc.kind, err)
			}
			globalDriftMock.mu.Lock()
			queries := append([]string(nil), globalDriftMock.queries...)
			globalDriftMock.mu.Unlock()
			if len(queries) != 1 || !strings.Contains(queries[0], tc.wantSub) {
				t.Fatalf("%s expected zero-row query containing %q, got %v", tc.kind, tc.wantSub, queries)
			}
			if !rep.Detected || rep.ConnectorKind != tc.kind || rep.Policy != "BLOCK" {
				t.Fatalf("%s unexpected report header: %+v", tc.kind, rep)
			}
			if len(rep.MissingColumns) != 1 || rep.MissingColumns[0] != "weight_kg" {
				t.Fatalf("%s expected missingColumns=[weight_kg], got %v", tc.kind, rep.MissingColumns)
			}
			if len(rep.ExtraColumns) != 1 || rep.ExtraColumns[0] != "extra_carrier_code" {
				t.Fatalf("%s expected extraColumns=[extra_carrier_code], got %v", tc.kind, rep.ExtraColumns)
			}
			if rep.SourceColumnTypes["shipment_id"] != tc.mockTypes[0] {
				t.Fatalf("%s expected SourceColumnTypes[shipment_id]=%q, got %+v", tc.kind, tc.mockTypes[0], rep.SourceColumnTypes)
			}
		})
	}
}

type countingRangeParquetStore struct {
	mu           sync.Mutex
	files        map[string][]byte
	fullGetCalls int
	headCalls    int
	rangeCalls   int
	bytesRead    int64
}

func (s *countingRangeParquetStore) ListObjects(_ context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for k := range s.files {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func (s *countingRangeParquetStore) GetObject(_ context.Context, key string, _ int64) ([]byte, error) {
	s.mu.Lock()
	s.fullGetCalls++
	s.mu.Unlock()
	return nil, fmt.Errorf("unexpected full GetObject(%q): zero-row Parquet drift must use Range GET", key)
}

func (s *countingRangeParquetStore) HeadObject(_ context.Context, key string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.headCalls++
	b, ok := s.files[key]
	return int64(len(b)), ok, nil
}

func (s *countingRangeParquetStore) GetObjectRange(_ context.Context, key string, start, end int64) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rangeCalls++
	b, ok := s.files[key]
	if !ok {
		return nil, fmt.Errorf("not found: %s", key)
	}
	if end >= int64(len(b)) {
		end = int64(len(b)) - 1
	}
	chunk := make([]byte, end-start+1)
	copy(chunk, b[start:end+1])
	s.bytesRead += int64(len(chunk))
	return chunk, nil
}

func TestS3ParquetZeroRowFooterRangeDriftInspection(t *testing.T) {
	type bigParquetRow struct {
		ShipmentID string  `parquet:"shipment_id"`
		Status     string  `parquet:"status"`
		ExtraNote  string  `parquet:"extra_note"`
		Payload    string  `parquet:"payload"`
		Weight     float64 `parquet:"gross_weight"` // renamed from weight_kg -> triggers missing + extra
	}

	// Build a multi-hundred-KB Parquet file (> 256 KiB) with 4,000 rows so we prove Range GET only
	// transfers the trailing footer window (<= 64 KiB) and NEVER touches row groups or calls GetObject.
	rows := make([]bigParquetRow, 4000)
	for i := range rows {
		rows[i] = bigParquetRow{
			ShipmentID: fmt.Sprintf("SHP-%06d", i),
			Status:     "IN_TRANSIT",
			ExtraNote:  fmt.Sprintf("hub-%03d-route-%04d", i%97, i),
			Payload:    fmt.Sprintf("blob-%06d-%s", i, strings.Repeat("ABCDEFGH01234567", 12)),
			Weight:     float64(i) * 1.25,
		}
	}
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[bigParquetRow](&buf, parquet.Compression(&parquet.Uncompressed))
	if _, err := w.Write(rows); err != nil {
		t.Fatalf("parquet write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("parquet close: %v", err)
	}
	fileSize := int64(buf.Len())
	if fileSize < 256*1024 {
		t.Fatalf("expected Parquet test file >= 256 KiB to prove footer-only Range GET, got %d bytes", fileSize)
	}

	store := &countingRangeParquetStore{
		files: map[string][]byte{
			"lake/shipments/part-000.parquet": buf.Bytes(),
		},
	}
	pqSrc := &ParquetSource{Storage: store, BasePrefix: "lake"}
	ot := testDriftObjectType("s3_lake", "BLOCK")

	rep, err := InspectDatasourceSchemaDrift(context.Background(), "s3_parquet", pqSrc, ot, ot.Datasource, 0)
	if err != nil {
		t.Fatalf("InspectDatasourceSchemaDrift(s3_parquet): %v", err)
	}
	if store.fullGetCalls != 0 {
		t.Fatalf("expected 0 full GetObject calls, got %d", store.fullGetCalls)
	}
	if store.headCalls != 1 || store.rangeCalls > 2 {
		t.Fatalf("expected 1 HeadObject + at most 2 Range GET calls (4-byte PAR1 header + footer tail), got head=%d range=%d", store.headCalls, store.rangeCalls)
	}
	if store.bytesRead > parquetFooterPrefetchBytes+16 || store.bytesRead >= fileSize/2 {
		t.Fatalf("expected Range GET to transfer only header magic + footer tail (<= %d bytes), transferred %d of %d bytes",
			parquetFooterPrefetchBytes+16, store.bytesRead, fileSize)
	}
	if !rep.Detected || rep.ConnectorKind != "s3_parquet" {
		t.Fatalf("expected drift detected on s3_parquet, got %+v", rep)
	}
	if len(rep.MissingColumns) != 1 || rep.MissingColumns[0] != "weight_kg" {
		t.Fatalf("expected missingColumns=[weight_kg], got %v", rep.MissingColumns)
	}
	if len(rep.ExtraColumns) < 2 {
		t.Fatalf("expected extraColumns to include extra_note/gross_weight/payload, got %v", rep.ExtraColumns)
	}
}
