package indexer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/spec"
)

func connectorTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mro
  connectors:
    kafka_cdc: { kind: kafka, dsnRef: env://KAFKA_DSN, topic: mro.cdc, group: onto-ix }
    mysql_erp: { kind: mysql, dsnRef: env://MYSQL_DSN }
    s3_lake: { kind: s3_parquet, bucket: mro-lake, prefix: snapshots, region: us-east-1 }
`)},
		"part.yaml": {Data: []byte(`
objectType:
  apiName: Part
  primaryKey: partId
  titleProperty: name
  datasource:
    connector: s3_lake
    table: parts
    timestampColumn: updated_at
  properties:
    partId: { type: string, required: true }
    name: { type: string, required: true }
    qty: { type: integer }
    unitPrice: { type: double }
    active: { type: boolean }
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

func TestKafkaSourceDebeziumWithFranzGo(t *testing.T) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "mro.cdc"))
	if err != nil {
		t.Fatalf("kfake.NewCluster: %v", err)
	}
	defer cluster.Close()

	ctx := context.Background()
	prod, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ProducerBatchCompression(kgo.SnappyCompression()),
	)
	if err != nil {
		t.Fatalf("kgo producer: %v", err)
	}
	defer prod.Close()

	records := []*kgo.Record{
		{
			Topic: "mro.cdc",
			Key:   []byte(`{"id":"P-1"}`),
			Value: []byte(`{"payload":{"op":"c","after":{"part_id":"P-1","name":"Turbine Blade","qty":5},"source":{"schema":"public","table":"parts","ts_ms":1765879200000}}}`),
		},
		{
			Topic: "mro.cdc",
			Key:   []byte(`{"id":"P-1"}`),
			Value: nil, // Kafka tombstone -> skipped cleanly
		},
		{
			Topic: "mro.cdc",
			Key:   []byte(`{"id":"P-2"}`),
			Value: []byte(`{"op":"d","before":{"part_id":"P-2","name":"Old Seal"},"source":{"table":"parts","ts_ms":1765879260000}}`),
		},
	}
	if err := prod.ProduceSync(ctx, records...).FirstErr(); err != nil {
		t.Fatalf("ProduceSync: %v", err)
	}

	ks := &KafkaSource{
		Brokers: ParseKafkaBrokers("kafka://" + strings.Join(cluster.ListenAddrs(), ",")),
		Topic:   "mro.cdc",
	}
	offsets := map[int32]int64{}
	var gotEvents []*ChangeEvent

	n, err := ks.PollDebezium(ctx,
		func(_ context.Context, p int32) (int64, bool, error) {
			off, ok := offsets[p]
			return off, ok, nil
		},
		func(_ context.Context, p int32, nextOff int64, evs []*ChangeEvent) error {
			offsets[p] = nextOff
			gotEvents = append(gotEvents, evs...)
			return nil
		},
	)
	if err != nil {
		t.Fatalf("PollDebezium: %v", err)
	}
	if n != 2 || len(gotEvents) != 2 {
		t.Fatalf("expected 2 non-tombstone Debezium events, got %d (%+v)", n, gotEvents)
	}
	if gotEvents[0].Op != "c" || gotEvents[0].After["part_id"] != "P-1" {
		t.Fatalf("unexpected event[0]: %+v", gotEvents[0])
	}
	if gotEvents[1].Op != "d" || gotEvents[1].Before["part_id"] != "P-2" {
		t.Fatalf("unexpected event[1]: %+v", gotEvents[1])
	}
	if offsets[0] != 3 {
		t.Fatalf("checkpointed next_offset = %d, want 3", offsets[0])
	}

	// Subsequent poll with caught-up offset returns 0 events.
	n2, err := ks.PollDebezium(ctx,
		func(_ context.Context, p int32) (int64, bool, error) { return offsets[p], true, nil },
		func(_ context.Context, _ int32, _ int64, _ []*ChangeEvent) error {
			t.Fatal("caught-up partition should not emit new events")
			return nil
		},
	)
	if err != nil || n2 != 0 {
		t.Fatalf("second PollDebezium = (%d, %v), want (0, nil)", n2, err)
	}
}

func computeCachingSHA2(password string, scramble []byte) []byte {
	h1 := sha256.Sum256([]byte(password))
	h2 := sha256.Sum256(h1[:])
	sh := sha256.New()
	sh.Write(h2[:])
	sh.Write(scramble)
	h3 := sh.Sum(nil)
	out := make([]byte, 32)
	for i := 0; i < 32; i++ {
		out[i] = h1[i] ^ h3[i]
	}
	return out
}

func encodeMySQLColumnDef(name string, colType byte) []byte {
	var b bytes.Buffer
	writeLV := func(s string) {
		b.WriteByte(byte(len(s)))
		b.WriteString(s)
	}
	writeLV("def")
	writeLV("erp")
	writeLV("parts")
	writeLV("parts")
	writeLV(name)
	writeLV(name)
	b.WriteByte(0x0c)                                      // length of fixed-length fields
	_ = binary.Write(&b, binary.LittleEndian, uint16(45))  // utf8mb4
	_ = binary.Write(&b, binary.LittleEndian, uint32(255)) // column length
	b.WriteByte(colType)                                   // column type (0xfd = VAR_STRING)
	_ = binary.Write(&b, binary.LittleEndian, uint16(0))   // flags
	b.WriteByte(0)                                         // decimals
	_ = binary.Write(&b, binary.LittleEndian, uint16(0))   // filler
	return b.Bytes()
}

func TestMySQLSourceDriverEndToEnd(t *testing.T) {
	ont := connectorTestOntology(t)
	plan, err := planFor(ont.ObjectTypes["Part"])
	if err != nil {
		t.Fatal(err)
	}

	if cfg, err := ParseMySQLDriverConfig("mysql://erp_reader:pw@db.internal:3307/erp"); err != nil || cfg.Addr != "db.internal:3307" || cfg.DBName != "erp" {
		t.Fatalf("ParseMySQLDriverConfig URL = %+v, err=%v", cfg, err)
	}

	scramble := []byte("12345678901234567890")
	password := "s3cr3t!"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	const (
		capProtocol41       uint32 = 0x00000200
		capSecureConnection uint32 = 0x00008000
		capPluginAuth       uint32 = 0x00080000
		capConnectWithDB    uint32 = 0x00000008
	)

	writePkt := func(c net.Conn, seq byte, payload []byte) {
		l := len(payload)
		hdr := [4]byte{byte(l), byte(l >> 8), byte(l >> 16), seq}
		_, _ = c.Write(hdr[:])
		_, _ = c.Write(payload)
	}
	readPkt := func(c net.Conn) ([]byte, byte, error) {
		var hdr [4]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return nil, 0, err
		}
		l := int(uint32(hdr[0]) | uint32(hdr[1])<<8 | uint32(hdr[2])<<16)
		buf := make([]byte, l)
		_, err := io.ReadFull(c, buf)
		return buf, hdr[3], err
	}
	encodeTextRow := func(vals []*string) []byte {
		var b bytes.Buffer
		for _, v := range vals {
			if v == nil {
				b.WriteByte(0xfb)
				continue
			}
			b.WriteByte(byte(len(*v)))
			b.WriteString(*v)
		}
		return b.Bytes()
	}
	strPtr := func(s string) *string { return &s }

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var greet bytes.Buffer
				greet.WriteByte(10)
				greet.WriteString("8.0.36-ontology-mock\x00")
				_ = binary.Write(&greet, binary.LittleEndian, uint32(42))
				greet.Write(scramble[:8])
				greet.WriteByte(0)
				caps := capProtocol41 | capSecureConnection | capPluginAuth | capConnectWithDB
				_ = binary.Write(&greet, binary.LittleEndian, uint16(caps&0xffff))
				greet.WriteByte(45)
				_ = binary.Write(&greet, binary.LittleEndian, uint16(0x0002))
				_ = binary.Write(&greet, binary.LittleEndian, uint16(caps>>16))
				greet.WriteByte(21)
				greet.Write(make([]byte, 10))
				greet.Write(scramble[8:20])
				greet.WriteByte(0)
				greet.WriteString("caching_sha2_password\x00")
				writePkt(c, 0, greet.Bytes())

				resp, seq, err := readPkt(c)
				if err != nil || len(resp) < 34 {
					return
				}
				pos := 32
				nul := bytes.IndexByte(resp[pos:], 0)
				user := string(resp[pos : pos+nul])
				pos += nul + 1
				authLen := int(resp[pos])
				pos++
				gotAuth := resp[pos : pos+authLen]
				wantAuth := computeCachingSHA2(password, scramble)
				if user != "erp_reader" || !bytes.Equal(gotAuth, wantAuth) {
					writePkt(c, seq+1, []byte{0xff, 0x15, 0x04, '#', '2', '8', '0', '0', '0', 'A', 'c', 'c', 'e', 's', 's', ' ', 'd', 'e', 'n', 'i', 'e', 'd'})
					return
				}
				writePkt(c, seq+1, []byte{0x01, 0x03})
				writePkt(c, seq+2, []byte{0x00, 0, 0, 2, 0, 0, 0})

				for {
					cmd, cseq, err := readPkt(c)
					if err != nil || len(cmd) == 0 || cmd[0] == 0x01 {
						return
					}
					if cmd[0] == 0x0e { // COM_PING
						writePkt(c, cseq+1, []byte{0x00, 0, 0, 2, 0, 0, 0})
						continue
					}
					sqlText := string(cmd[1:])
					if strings.HasPrefix(strings.ToUpper(sqlText), "SET ") {
						writePkt(c, cseq+1, []byte{0x00, 0, 0, 2, 0, 0, 0})
						continue
					}
					if strings.Contains(sqlText, "aircraft_parts") {
						s := cseq + 1
						writePkt(c, s, []byte{2})
						s++
						writePkt(c, s, encodeMySQLColumnDef("tail_no", 0xfd))
						s++
						writePkt(c, s, encodeMySQLColumnDef("part_id", 0xfd))
						s++
						writePkt(c, s, []byte{0xfe, 0, 0, 2, 0})
						s++
						writePkt(c, s, encodeTextRow([]*string{strPtr("B-101"), strPtr("P-1")}))
						s++
						writePkt(c, s, []byte{0xfe, 0, 0, 2, 0})
						continue
					}
					s := cseq + 1
					writePkt(c, s, []byte{6})
					s++
					for i := 0; i < 6; i++ {
						writePkt(c, s, encodeMySQLColumnDef(fmt.Sprintf("c%d", i), 0xfd))
						s++
					}
					writePkt(c, s, []byte{0xfe, 0, 0, 2, 0})
					s++
					writePkt(c, s, encodeTextRow([]*string{
						strPtr("P-1"), strPtr("Hydraulic Pump"), strPtr("12"), strPtr("4500.50"), strPtr("1"), strPtr("2026-12-16 09:30:00"),
					}))
					s++
					writePkt(c, s, encodeTextRow([]*string{
						strPtr("P-2"), strPtr("O-Ring Kit"), nil, strPtr("19.99"), strPtr("0"), strPtr("2026-12-16 10:00:00"),
					}))
					s++
					writePkt(c, s, []byte{0xfe, 0, 0, 2, 0})
				}
			}(conn)
		}
	}()

	ms, err := NewMySQLSource(fmt.Sprintf("erp_reader:%s@tcp(%s)/erp", password, ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer ms.Close()

	rows, err := ms.ReadPage(context.Background(), plan, "", 100)
	if err != nil {
		t.Fatalf("MySQL ReadPage: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("MySQL ReadPage rows = %d, want 2", len(rows))
	}
	if rows[0].PK != "P-1" || rows[0].Props["qty"] != int64(12) || rows[0].Props["active"] != true {
		t.Fatalf("unexpected MySQL row[0]: %+v", rows[0])
	}
	if rows[1].PK != "P-2" || rows[1].Props["qty"] != nil || rows[1].Props["active"] != false {
		t.Fatalf("unexpected MySQL row[1]: %+v", rows[1])
	}

	links, err := ms.ReadLinks(context.Background(), &linkPlan{JoinTable: &spec.JoinTable{
		Connector: "mysql_erp", Table: "aircraft_parts", FromColumn: "tail_no", ToColumn: "part_id",
	}})
	if err != nil || len(links) != 1 || links[0].From != "B-101" || links[0].To != "P-1" {
		t.Fatalf("MySQL ReadLinks = %v, %v", links, err)
	}
}

type testParquetPartRow struct {
	PartID    string    `parquet:"part_id"`
	Name      string    `parquet:"name"`
	Qty       *int32    `parquet:"qty,optional"`
	UnitPrice *float64  `parquet:"unit_price,optional"`
	Active    bool      `parquet:"active"`
	UpdatedAt time.Time `parquet:"updated_at,timestamp(millisecond)"`
}

func writeTestParquetFile(t *testing.T, rows []testParquetPartRow, opt parquet.WriterOption) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[testParquetPartRow](&buf, opt)
	if _, err := w.Write(rows); err != nil {
		t.Fatalf("parquet write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("parquet close: %v", err)
	}
	return buf.Bytes()
}

func TestS3ParquetSourceEndToEnd(t *testing.T) {
	ont := connectorTestOntology(t)
	plan, err := planFor(ont.ObjectTypes["Part"])
	if err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	i32 := func(v int32) *int32 { return &v }
	f64 := func(v float64) *float64 { return &v }

	part1Bytes := writeTestParquetFile(t, []testParquetPartRow{
		{PartID: "P-10", Name: "Landing Gear Strut", Qty: i32(4), UnitPrice: f64(18500.25), Active: true, UpdatedAt: t1},
		{PartID: "P-20", Name: "Brake Assembly", Qty: nil, UnitPrice: f64(3200.0), Active: false, UpdatedAt: t2},
	}, parquet.Compression(&parquet.Snappy))

	part2Bytes := writeTestParquetFile(t, []testParquetPartRow{
		{PartID: "P-30", Name: "APU Starter", Qty: i32(2), UnitPrice: f64(9400.0), Active: true, UpdatedAt: t2},
	}, parquet.Compression(&parquet.Gzip))

	objects := map[string][]byte{
		"snapshots/parts/part-0000.parquet": part1Bytes,
		"snapshots/parts/part-0001.parquet": part2Bytes,
	}

	etag := `"first"`
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			http.Error(w, "missing SigV4 header", http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			w.Header().Set("Content-Type", "application/xml")
			var items strings.Builder
			for k := range objects {
				if strings.HasPrefix(k, prefix) {
					items.WriteString("<Contents><Key>" + k + "</Key><Size>" + fmt.Sprint(len(objects[k])) + "</Size><ETag>" + etag + "</ETag><LastModified>2026-12-16T10:00:00.000Z</LastModified></Contents>")
				}
			}
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IsTruncated>false</IsTruncated>`+items.String()+`</ListBucketResult>`)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/mro-lake/")
		b, ok := objects[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(b)))
		_, _ = w.Write(b)
	}))
	defer s3Srv.Close()

	s3 := &attachment.S3Client{
		Endpoint:        s3Srv.URL,
		Region:          "us-east-1",
		Bucket:          "mro-lake",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secretkeyexample",
		PathStyle:       true,
	}
	ps := NewS3ParquetSource(s3, "snapshots")

	page, err := ps.ReadPage(context.Background(), plan, "", 10)
	if err != nil {
		t.Fatalf("Parquet ReadPage: %v", err)
	}
	if len(page) != 3 {
		t.Fatalf("Parquet ReadPage count = %d, want 3", len(page))
	}
	if page[0].PK != "P-10" || page[0].Props["qty"] != int64(4) || page[0].Props["unitPrice"] != 18500.25 {
		t.Fatalf("unexpected Parquet row[0]: %+v", page[0])
	}
	if page[1].PK != "P-20" || page[1].Props["qty"] != nil || page[1].Props["active"] != false {
		t.Fatalf("unexpected Parquet row[1] (with OPTIONAL null): %+v", page[1])
	}

	changes, err := ps.ReadChanges(context.Background(), plan, &t1, "P-10", 10)
	if err != nil {
		t.Fatalf("Parquet ReadChanges: %v", err)
	}
	if len(changes) != 2 || changes[0].PK != "P-20" || changes[1].PK != "P-30" {
		t.Fatalf("Parquet ReadChanges = %+v, want [P-20, P-30]", changes)
	}

	files := func() []sourceFile {
		t.Helper()
		set, err := ps.openFiles(context.Background(), plan)
		if err != nil {
			t.Fatal(err)
		}
		if len(set.files) != 2 || set.files[0].key != "snapshots/parts/part-0000.parquet" || set.files[0].size != int64(len(part1Bytes)) {
			t.Fatalf("files = %+v", set.files)
		}
		return set.files
	}
	before := files()
	if again := files(); again[0] != before[0] {
		t.Errorf("an unchanged file is listed as %+v, then as %+v", before[0], again[0])
	}
	etag = `"second"`
	if files()[0].fingerprint == before[0].fingerprint {
		t.Error("the fingerprint does not change with the ETag")
	}
}
