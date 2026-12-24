package indexer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/acme/ontology/internal/spec"
)

func mssqlSFTPTestOntology(t *testing.T, hostKeyFP string) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: supply
  connectors:
    erp_mssql:
      kind: mssql
      dsnRef: env://ERP_MSSQL_DSN
    partner_sftp:
      kind: sftp
      dsnRef: env://PARTNER_SFTP_DSN
      remotePath: /drops
      hostKeyFingerprint: ` + hostKeyFP + `
    partner_push:
      kind: webhook_push
      hmacSecretRef: env://PUSH_SECRET
`)},
		"item.yaml": {Data: []byte(`
objectType:
  apiName: Item
  primaryKey: itemId
  titleProperty: name
  datasource:
    connector: erp_mssql
    table: dbo.items
    timestampColumn: updated_at
  properties:
    itemId: { type: string, required: true }
    traceId: { type: uuid }
    name: { type: string, required: true }
    qty: { type: integer }
    cost: { type: decimal }
    active: { type: boolean }
`)},
		"supplier.yaml": {Data: []byte(`
objectType:
  apiName: Supplier
  primaryKey: supplierId
  titleProperty: name
  datasource:
    connector: partner_sftp
    table: suppliers
    timestampColumn: updated_at
  properties:
    supplierId: { type: string, required: true }
    name: { type: string, required: true }
    rating: { type: double }
    active: { type: boolean }
`)},
		"supplied_by.yaml": {Data: []byte(`
linkTypes:
  - apiName: suppliedBy
    from: { objectType: Item, apiName: suppliers, cardinality: MANY }
    to: { objectType: Supplier, apiName: items, cardinality: MANY }
    joinTable:
      connector: erp_mssql
      table: dbo.item_suppliers
      fromColumn: item_id
      toColumn: supplier_id
      columnMapping:
        leadDays: lead_days
    properties:
      leadDays: { type: integer }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	return ont
}

func TestParseMSSQLDriverConfig(t *testing.T) {
	cfg, err := ParseMSSQLDriverConfig("sqlserver://sa:Secret123@sql.internal:1433?database=erp")
	if err != nil {
		t.Fatalf("URL form: %v", err)
	}
	if cfg.Host != "sql.internal" || cfg.Port != 1433 || cfg.Database != "erp" || cfg.User != "sa" {
		t.Fatalf("unexpected URL config: %+v", cfg)
	}

	cfg2, err := ParseMSSQLDriverConfig("server=db.internal;port=1434;user id=reader;password=pw;database=warehouse")
	if err != nil {
		t.Fatalf("ADO form: %v", err)
	}
	if cfg2.Host != "db.internal" || cfg2.Port != 1434 || cfg2.Database != "warehouse" || cfg2.User != "reader" {
		t.Fatalf("unexpected ADO config: %+v", cfg2)
	}

	if _, err := ParseMSSQLDriverConfig(""); err == nil {
		t.Fatalf("expected error on empty DSN")
	}
}

// Minimal deterministic database/sql/driver stub for testing MSSQLSource SQL generation & scanning.
type stubSQLQuery struct {
	query string
	args  []driver.NamedValue
}

type stubSQLResponse struct {
	cols []string
	rows [][]driver.Value
}

type stubSQLDriver struct {
	mu        sync.Mutex
	queries   []stubSQLQuery
	responses []stubSQLResponse
}

func (d *stubSQLDriver) Open(_ string) (driver.Conn, error) { return &stubSQLConn{drv: d}, nil }

type stubSQLConn struct{ drv *stubSQLDriver }

func (c *stubSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (c *stubSQLConn) Close() error                        { return nil }
func (c *stubSQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }

func (c *stubSQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.drv.mu.Lock()
	defer c.drv.mu.Unlock()
	c.drv.queries = append(c.drv.queries, stubSQLQuery{query: query, args: args})
	if len(c.drv.responses) == 0 {
		return &stubSQLRows{}, nil
	}
	resp := c.drv.responses[0]
	c.drv.responses = c.drv.responses[1:]
	return &stubSQLRows{cols: resp.cols, rows: resp.rows}, nil
}

type stubSQLRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubSQLRows) Columns() []string { return r.cols }
func (r *stubSQLRows) Close() error      { return nil }
func (r *stubSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

type stubSQLConnector struct{ drv *stubSQLDriver }

func (c stubSQLConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubSQLConn{drv: c.drv}, nil
}
func (c stubSQLConnector) Driver() driver.Driver { return c.drv }

func TestMSSQLSourceQueriesAndScanning(t *testing.T) {
	ont := mssqlSFTPTestOntology(t, "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	plan, err := planFor(ont.ObjectTypes["Item"])
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}

	ts1 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	ts2 := time.Date(2026, 6, 1, 10, 5, 0, 0, time.UTC)
	drv := &stubSQLDriver{
		responses: []stubSQLResponse{
			{cols: []string{"item_id", "trace_id", "name", "qty", "cost", "active", "updated_at"}},
			{
				cols: []string{"item_id", "trace_id", "name", "qty", "cost", "active", "updated_at"},
				rows: [][]driver.Value{
					{"I-1", "11111111-1111-4111-8111-111111111111", "Valve", int64(4), []byte("12.50"), int64(1), ts1},
					{"I-2", "22222222-2222-4222-8222-222222222222", "Pump", int64(2), []byte("99.95"), []byte("0"), ts2},
				},
			},
			{
				cols: []string{"system_type_name", "collation_name"},
				rows: [][]driver.Value{{"varchar(20)", "SQL_Latin1_General_CP1_CI_AS"}},
			},
			{
				cols: []string{"item_id", "trace_id", "name", "qty", "cost", "active", "updated_at"},
				rows: [][]driver.Value{
					{"I-2", "22222222-2222-4222-8222-222222222222", "Pump", int64(2), []byte("99.95"), false, ts2},
				},
			},
			{
				cols: []string{"item_id", "supplier_id", "lead_days"},
				rows: [][]driver.Value{
					{"I-1", "SUP-1", int64(7)},
				},
			},
		},
	}
	db := sql.OpenDB(stubSQLConnector{drv: drv})
	defer db.Close()
	src := &MSSQLSource{DB: db}

	ctx := context.Background()
	cols, err := src.Columns(ctx, plan)
	if err != nil || len(cols) != 7 {
		t.Fatalf("Columns: %v %v", cols, err)
	}
	if !strings.Contains(drv.queries[0].query, "SELECT TOP (0) * FROM [dbo].[items]") {
		t.Fatalf("unexpected Columns SQL: %s", drv.queries[0].query)
	}

	changes, err := src.ReadChanges(ctx, plan, &ts1, "I-0", 100)
	if err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	if len(changes) != 2 || changes[0].PK != "I-1" || changes[0].Props["cost"] != "12.50" || changes[0].Props["active"] != true || changes[1].Props["active"] != false {
		t.Fatalf("unexpected ReadChanges rows: %+v", changes)
	}
	if !strings.Contains(drv.queries[1].query, "SELECT TOP (@p1)") ||
		!strings.Contains(drv.queries[1].query, "CAST([trace_id] AS NVARCHAR(64))") ||
		!strings.Contains(drv.queries[1].query, "CAST([cost] AS NVARCHAR(128))") ||
		!strings.Contains(drv.queries[1].query, "[updated_at] >= @p2 AND ([updated_at] > @p2 OR CAST([item_id] AS NVARCHAR(4000)) > @p3)") ||
		!strings.HasSuffix(drv.queries[1].query, "OPTION (RECOMPILE)") {
		t.Fatalf("unexpected ReadChanges SQL: %s", drv.queries[1].query)
	}

	page, err := src.ReadPage(ctx, plan, "I-1", 50)
	if err != nil || len(page) != 1 || page[0].PK != "I-2" {
		t.Fatalf("ReadPage: %+v err=%v", page, err)
	}
	if !strings.HasSuffix(drv.queries[3].query, "WHERE [item_id] > CAST(@p2 COLLATE SQL_Latin1_General_CP1_CI_AS AS varchar(20)) ORDER BY [item_id] ASC") {
		t.Fatalf("unexpected ReadPage SQL: %s", drv.queries[3].query)
	}

	links, err := src.ReadLinks(ctx, linkPlanFor(ont.LinkTypes["suppliedBy"]))
	if err != nil || len(links) != 1 || links[0].From != "I-1" || links[0].To != "SUP-1" || links[0].Props["leadDays"] != int64(7) {
		t.Fatalf("ReadLinks: %+v err=%v", links, err)
	}
}

// startTestSFTPServer launches an in-process SSH + SFTP server backed by dir and returns its
// TCP address, its SHA256 host key fingerprint, and a shutdown function.
func startTestSFTPServer(t *testing.T, dir, user, password string) (addr, fingerprint string, closeFn func()) {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519.GenerateKey: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("ssh.NewSignerFromKey: %v", err)
	}
	fp := ssh.FingerprintSHA256(signer.PublicKey())

	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == user && string(pass) == password {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("invalid credentials")
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					if newChan.ChannelType() != "session" {
						_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func() {
						for req := range chReqs {
							if req.Type == "subsystem" && len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp" {
								_ = req.Reply(true, nil)
								srv, serr := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(dir))
								if serr == nil {
									_ = srv.Serve()
									_ = srv.Close()
								}
								return
							}
							_ = req.Reply(false, nil)
						}
					}()
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), fp, func() {
		_ = ln.Close()
		wg.Wait()
	}
}

type sftpParquetSupplierRow struct {
	SupplierID string  `parquet:"supplier_id"`
	Name       string  `parquet:"name"`
	Rating     float64 `parquet:"rating"`
	Active     bool    `parquet:"active"`
	UpdatedAt  string  `parquet:"updated_at"`
}

func TestSFTPSourceHostKeyPinningAndCSVParquetIngest(t *testing.T) {
	root := t.TempDir()
	dropDir := filepath.Join(root, "drops", "suppliers")
	if err := os.MkdirAll(dropDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Write a UTF-8 BOM CSV drop containing SUP-1 (old) and SUP-2.
	csvContent := "\xEF\xBB\xBFsupplier_id,name,rating,active,updated_at\n" +
		"SUP-1,Acme Legacy,4.1,true,2026-06-01T08:00:00Z\n" +
		"SUP-2,Nordic Aero,4.8,false,2026-06-01T09:00:00Z\n"
	if err := os.WriteFile(filepath.Join(dropDir, "01_batch.csv"), []byte(csvContent), 0o644); err != nil {
		t.Fatalf("write csv: %v", err)
	}
	// Write a Parquet drop updating SUP-1 with a newer timestamp and adding SUP-3.
	var pqBuf bytes.Buffer
	if err := parquet.Write(&pqBuf, []sftpParquetSupplierRow{
		{SupplierID: "SUP-1", Name: "Acme Precision", Rating: 4.9, Active: true, UpdatedAt: "2026-06-01T10:00:00Z"},
		{SupplierID: "SUP-3", Name: "Pacific Forge", Rating: 4.5, Active: true, UpdatedAt: "2026-06-01T11:00:00Z"},
	}); err != nil {
		t.Fatalf("parquet.Write: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dropDir, "02_delta.parquet"), pqBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write parquet: %v", err)
	}

	addr, fp, shutdown := startTestSFTPServer(t, root, "ingest", "s3cr3t")
	defer shutdown()

	ont := mssqlSFTPTestOntology(t, fp)
	plan, err := planFor(ont.ObjectTypes["Supplier"])
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}

	// 1. Missing fingerprint MUST be rejected before any network dial.
	if _, err := ParseSFTPConfig("sftp://ingest:s3cr3t@"+addr+"/drops", spec.Connector{Kind: "sftp"}); !errors.Is(err, ErrMissingHostKeyFingerprint) {
		t.Fatalf("expected ErrMissingHostKeyFingerprint, got %v", err)
	}

	// 2. Wrong fingerprint MUST fail MITM check during SSH handshake.
	wrongSrc, err := NewSFTPSource(SFTPConfig{
		Address:            addr,
		User:               "ingest",
		Password:           "s3cr3t",
		HostKeyFingerprint: "SHA256:WrongFingerprintValue0000000000000000000000",
		RemotePath:         "drops",
	})
	if err != nil {
		t.Fatalf("NewSFTPSource wrong fp: %v", err)
	}
	if _, err := wrongSrc.ReadPage(context.Background(), plan, "", 10); err == nil || !errors.Is(err, ErrHostKeyFingerprintMismatch) {
		t.Fatalf("expected ErrHostKeyFingerprintMismatch, got %v", err)
	}

	// 3. Matching fingerprint succeeds via ParseSFTPConfig and merges CSV + Parquet with latest-TS PK dedup.
	connSpec := ont.Connectors["partner_sftp"]
	connSpec.RemotePath = "drops"
	cfg, err := ParseSFTPConfig("sftp://ingest:s3cr3t@"+addr, connSpec)
	if err != nil {
		t.Fatalf("ParseSFTPConfig: %v", err)
	}
	src, err := NewSFTPSource(cfg)
	if err != nil {
		t.Fatalf("NewSFTPSource: %v", err)
	}

	allRows, err := src.ReadPage(context.Background(), plan, "", 10)
	if err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if len(allRows) != 3 {
		t.Fatalf("want 3 deduplicated suppliers, got %d: %+v", len(allRows), allRows)
	}
	if allRows[0].PK != "SUP-1" || allRows[0].Props["name"] != "Acme Precision" || allRows[0].Props["rating"] != 4.9 {
		t.Fatalf("SUP-1 should come from newer parquet file: %+v", allRows[0])
	}
	if allRows[1].PK != "SUP-2" || allRows[1].Props["active"] != false {
		t.Fatalf("SUP-2 should come from BOM CSV: %+v", allRows[1])
	}
	if allRows[2].PK != "SUP-3" || allRows[2].Props["name"] != "Pacific Forge" {
		t.Fatalf("SUP-3 mismatch: %+v", allRows[2])
	}

	// 4. Incremental cursor read filters strictly after (afterTS, afterPK).
	afterTS := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	incRows, err := src.ReadChanges(context.Background(), plan, &afterTS, "SUP-2", 10)
	if err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	if len(incRows) != 2 || incRows[0].PK != "SUP-1" || incRows[1].PK != "SUP-3" {
		t.Fatalf("unexpected incremental rows after 09:00: %+v", incRows)
	}
}
