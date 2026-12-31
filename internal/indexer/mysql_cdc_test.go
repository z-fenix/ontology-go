package indexer

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/go-mysql-org/go-mysql/replication"

	"github.com/acme/ontology/internal/spec"
)

type stubMySQLDriver struct {
	gtidMode  string
	binlogFmt string
	rowImage  string
}

func (d *stubMySQLDriver) Open(_ string) (driver.Conn, error) {
	return &stubMySQLConn{drv: d}, nil
}

type stubMySQLConn struct{ drv *stubMySQLDriver }

func (c *stubMySQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stubMySQLConn) Close() error                        { return nil }
func (c *stubMySQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func (c *stubMySQLConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &stubMySQLRows{
		cols: []string{"gtid_mode", "binlog_format", "binlog_row_image"},
		vals: []driver.Value{c.drv.gtidMode, c.drv.binlogFmt, c.drv.rowImage},
	}, nil
}

type stubMySQLRows struct {
	cols []string
	vals []driver.Value
	done bool
}

func (r *stubMySQLRows) Columns() []string { return r.cols }
func (r *stubMySQLRows) Close() error      { return nil }
func (r *stubMySQLRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	copy(dest, r.vals)
	r.done = true
	return nil
}

func openStubMySQL(t *testing.T, gtidMode, binlogFmt, rowImage string) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("stub_mysql_preflight_%s_%s_%s_%d", gtidMode, binlogFmt, rowImage, time.Now().UnixNano())
	sql.Register(name, &stubMySQLDriver{gtidMode: gtidMode, binlogFmt: binlogFmt, rowImage: rowImage})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestMySQLBinlogGTIDPreflightFailClosed(t *testing.T) {
	cases := []struct {
		name      string
		gtid      string
		format    string
		rowImage  string
		wantErr   bool
		wantSubst string
	}{
		{"valid", "ON", "ROW", "FULL", false, ""},
		{"gtid_off", "OFF", "ROW", "FULL", true, "gtid_mode"},
		{"gtid_permissive", "ON_PERMISSIVE", "ROW", "FULL", true, "gtid_mode"},
		{"statement_format", "ON", "STATEMENT", "FULL", true, "binlog_format"},
		{"minimal_row_image", "ON", "ROW", "MINIMAL", true, "binlog_row_image"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openStubMySQL(t, tc.gtid, tc.format, tc.rowImage)
			got, err := CheckMySQLBinlogGTIDPreflight(context.Background(), db)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected fail-closed error, got nil (%+v)", got)
				}
				if !errors.Is(err, ErrMySQLBinlogGTIDRequired) {
					t.Fatalf("expected ErrMySQLBinlogGTIDRequired, got %v", err)
				}
				if !strings.Contains(err.Error(), tc.wantSubst) {
					t.Fatalf("expected %q in error %q", tc.wantSubst, err.Error())
				}
			} else if err != nil {
				t.Fatalf("unexpected preflight error: %v", err)
			}
		})
	}
}

func TestDecodeMySQLRowsEventToCDCOpsInsertUpdatePKChangeAndDelete(t *testing.T) {
	ot := &spec.ObjectType{
		APIName:    "Part",
		PrimaryKey: "partId",
		Properties: map[string]*spec.Property{
			"partId": {APIName: "partId", Type: spec.TypeRef{Base: spec.TString}, Column: "part_id"},
			"name":   {APIName: "name", Type: spec.TypeRef{Base: spec.TString}, Column: "name"},
			"qty":    {APIName: "qty", Type: spec.TypeRef{Base: spec.TInteger}, Column: "qty"},
		},
	}
	plan := &sourcePlan{
		ot:    ot,
		pkCol: "part_id",
		tsCol: "updated_at",
		columns: []column{
			{prop: "partId", col: "part_id", base: spec.TString},
			{prop: "name", col: "name", base: spec.TString},
			{prop: "qty", col: "qty", base: spec.TInteger},
		},
	}
	colNames := []string{"part_id", "name", "qty", "updated_at"}
	commitTS := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	rowTS := time.Date(2026, 12, 31, 10, 5, 0, 0, time.UTC)

	// 1. WRITE_ROWS_EVENTv2 with explicit updated_at timestamp (MOST_RECENT_VALUE)
	ops, err := decodeMySQLRowsEventToCDCOps(replication.WRITE_ROWS_EVENTv2, [][]any{
		{[]byte("P-1"), []byte("Valve"), int32(10), rowTS},
	}, colNames, plan, commitTS)
	if err != nil {
		t.Fatalf("write rows decode: %v", err)
	}
	if len(ops) != 1 || ops[0].delete || ops[0].row.PK != "P-1" || !ops[0].row.TS.Equal(rowTS) {
		t.Fatalf("unexpected write op: %+v", ops)
	}

	// 2. UPDATE_ROWS_EVENTv2 with PK change produces delete(oldPK) + upsert(newPK)
	ops, err = decodeMySQLRowsEventToCDCOps(replication.UPDATE_ROWS_EVENTv2, [][]any{
		{"P-1", "Valve", int32(10), commitTS},
		{"P-2", "Valve-Pro", int32(15), rowTS},
	}, colNames, plan, commitTS)
	if err != nil {
		t.Fatalf("update rows decode: %v", err)
	}
	if len(ops) != 2 || !ops[0].delete || ops[0].pk != "P-1" || ops[1].delete || ops[1].row.PK != "P-2" {
		t.Fatalf("expected PK-change delete+upsert, got %+v", ops)
	}

	// 3. DELETE_ROWS_EVENTv2
	ops, err = decodeMySQLRowsEventToCDCOps(replication.DELETE_ROWS_EVENTv2, [][]any{
		{"P-2", "Valve-Pro", int32(15), commitTS},
	}, colNames, plan, commitTS)
	if err != nil {
		t.Fatalf("delete rows decode: %v", err)
	}
	if len(ops) != 1 || !ops[0].delete || ops[0].pk != "P-2" {
		t.Fatalf("expected delete op for P-2, got %+v", ops)
	}
}
