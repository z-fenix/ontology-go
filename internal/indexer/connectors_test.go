package indexer

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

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

func TestKafkaSourceDebeziumWireProtocol(t *testing.T) {
	ts := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	batch0, err := EncodeKafkaRecordBatch(10, KafkaCodecSnappy, []KafkaRecord{
		{
			Key:       []byte(`{"id":"P-1"}`),
			Value:     []byte(`{"payload":{"op":"c","after":{"part_id":"P-1","name":"Turbine Blade","qty":5},"source":{"schema":"public","table":"parts","ts_ms":1765879200000}}}`),
			Timestamp: ts,
		},
		{
			Key:       []byte(`{"id":"P-1"}`),
			Value:     nil, // Kafka tombstone -> must be skipped cleanly
			Timestamp: ts,
		},
	})
	if err != nil {
		t.Fatalf("EncodeKafkaRecordBatch snappy: %v", err)
	}
	batch1, err := EncodeKafkaRecordBatch(12, KafkaCodecGzip, []KafkaRecord{
		{
			Key:       []byte(`{"id":"P-2"}`),
			Value:     []byte(`{"op":"d","before":{"part_id":"P-2","name":"Old Seal"},"source":{"table":"parts","ts_ms":1765879260000}}`),
			Timestamp: ts.Add(time.Minute),
		},
	})
	if err != nil {
		t.Fatalf("EncodeKafkaRecordBatch gzip: %v", err)
	}
	recordSet := append(append([]byte{}, batch0...), batch1...)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	portNum, _ := strconv.Atoi(portStr)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var reqLen int32
				if err := binary.Read(c, binary.BigEndian, &reqLen); err != nil {
					return
				}
				buf := make([]byte, reqLen)
				if _, err := io.ReadFull(c, buf); err != nil {
					return
				}
				apiKey := int16(binary.BigEndian.Uint16(buf[0:2]))
				corrID := int32(binary.BigEndian.Uint32(buf[4:8]))

				var resp bytes.Buffer
				_ = binary.Write(&resp, binary.BigEndian, corrID)
				switch apiKey {
				case 3: // Metadata v1
					_ = binary.Write(&resp, binary.BigEndian, int32(1)) // 1 broker
					_ = binary.Write(&resp, binary.BigEndian, int32(1)) // node_id = 1
					writeKafkaString(&resp, host)
					_ = binary.Write(&resp, binary.BigEndian, int32(portNum))
					_ = binary.Write(&resp, binary.BigEndian, int16(-1)) // rack = null
					_ = binary.Write(&resp, binary.BigEndian, int32(1))  // controller_id
					_ = binary.Write(&resp, binary.BigEndian, int32(1))  // 1 topic
					_ = binary.Write(&resp, binary.BigEndian, int16(0))  // err = 0
					writeKafkaString(&resp, "mro.cdc")
					resp.WriteByte(0)                                   // is_internal = false
					_ = binary.Write(&resp, binary.BigEndian, int32(1)) // 1 partition
					_ = binary.Write(&resp, binary.BigEndian, int16(0)) // partition err = 0
					_ = binary.Write(&resp, binary.BigEndian, int32(0)) // partition 0
					_ = binary.Write(&resp, binary.BigEndian, int32(1)) // leader = 1
					_ = binary.Write(&resp, binary.BigEndian, int32(0)) // replicas
					_ = binary.Write(&resp, binary.BigEndian, int32(0)) // isr

				case 2: // ListOffsets v1
					_ = binary.Write(&resp, binary.BigEndian, int32(1))
					writeKafkaString(&resp, "mro.cdc")
					_ = binary.Write(&resp, binary.BigEndian, int32(1))
					_ = binary.Write(&resp, binary.BigEndian, int32(0))
					_ = binary.Write(&resp, binary.BigEndian, int16(0))
					_ = binary.Write(&resp, binary.BigEndian, int64(-1))
					_ = binary.Write(&resp, binary.BigEndian, int64(10)) // earliest offset = 10

				case 1: // Fetch v4
					_ = binary.Write(&resp, binary.BigEndian, int32(0)) // throttle_time_ms
					_ = binary.Write(&resp, binary.BigEndian, int32(1)) // 1 topic
					writeKafkaString(&resp, "mro.cdc")
					_ = binary.Write(&resp, binary.BigEndian, int32(1))  // 1 partition
					_ = binary.Write(&resp, binary.BigEndian, int32(0))  // partition 0
					_ = binary.Write(&resp, binary.BigEndian, int16(0))  // err = 0
					_ = binary.Write(&resp, binary.BigEndian, int64(13)) // high_watermark
					_ = binary.Write(&resp, binary.BigEndian, int64(13)) // last_stable_offset
					_ = binary.Write(&resp, binary.BigEndian, int32(-1)) // aborted_transactions = null
					_ = binary.Write(&resp, binary.BigEndian, int32(len(recordSet)))
					resp.Write(recordSet)
				}

				var framed bytes.Buffer
				_ = binary.Write(&framed, binary.BigEndian, int32(resp.Len()))
				framed.Write(resp.Bytes())
				_, _ = c.Write(framed.Bytes())
			}(conn)
		}
	}()

	ks := &KafkaSource{Brokers: ParseKafkaBrokers("kafka://" + ln.Addr().String()), Topic: "mro.cdc"}
	offsets := map[int32]int64{}
	var gotEvents []*ChangeEvent

	n, err := ks.PollDebezium(context.Background(),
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
	if offsets[0] != 13 {
		t.Fatalf("checkpointed next_offset = %d, want 13", offsets[0])
	}
}

func TestMySQLSourceWireProtocol(t *testing.T) {
	ont := connectorTestOntology(t)
	plan, err := planFor(ont.ObjectTypes["Part"])
	if err != nil {
		t.Fatal(err)
	}

	scramble := []byte("12345678901234567890")
	password := "s3cr3t!"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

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
				// Send Initial Handshake v10 with caching_sha2_password
				var greet bytes.Buffer
				greet.WriteByte(10) // protocol v10
				greet.WriteString("8.0.36-ontology-mock\x00")
				_ = binary.Write(&greet, binary.LittleEndian, uint32(42))
				greet.Write(scramble[:8])
				greet.WriteByte(0)
				caps := mysqlCapProtocol41 | mysqlCapSecureConnection | mysqlCapPluginAuth | mysqlCapConnectWithDB
				_ = binary.Write(&greet, binary.LittleEndian, uint16(caps&0xffff))
				greet.WriteByte(45) // utf8mb4
				_ = binary.Write(&greet, binary.LittleEndian, uint16(0x0002))
				_ = binary.Write(&greet, binary.LittleEndian, uint16(caps>>16))
				greet.WriteByte(21) // auth_plugin_data_len
				greet.Write(make([]byte, 10))
				greet.Write(scramble[8:20])
				greet.WriteByte(0)
				greet.WriteString("caching_sha2_password\x00")
				writePkt(c, 0, greet.Bytes())

				// Read HandshakeResponse41 and verify password hash!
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
				wantAuth := computeMySQLAuth("caching_sha2_password", password, scramble)
				if user != "erp_reader" || !bytes.Equal(gotAuth, wantAuth) {
					writePkt(c, seq+1, []byte{0xff, 0x15, 0x04, '#', '2', '8', '0', '0', '0', 'A', 'c', 'c', 'e', 's', 's', ' ', 'd', 'e', 'n', 'i', 'e', 'd'})
					return
				}
				// Fast-auth success (0x01 0x03) followed by OK (0x00)
				writePkt(c, seq+1, []byte{0x01, 0x03})
				writePkt(c, seq+2, []byte{0x00, 0, 0, 2, 0, 0, 0})

				for {
					cmd, cseq, err := readPkt(c)
					if err != nil || len(cmd) == 0 || cmd[0] == 0x01 {
						return
					}
					sql := string(cmd[1:])
					if strings.HasPrefix(sql, "SET SESSION") {
						writePkt(c, cseq+1, []byte{0x00, 0, 0, 2, 0, 0, 0})
						continue
					}
					if strings.Contains(sql, "aircraft_parts") {
						s := cseq + 1
						writePkt(c, s, []byte{2})
						s++
						writePkt(c, s, []byte("col1"))
						s++
						writePkt(c, s, []byte("col2"))
						s++
						writePkt(c, s, []byte{0xfe, 0, 0, 2, 0})
						s++
						writePkt(c, s, encodeTextRow([]*string{strPtr("B-101"), strPtr("P-1")}))
						s++
						writePkt(c, s, []byte{0xfe, 0, 0, 2, 0})
						continue
					}
					// 6 columns: part_id, name, qty, unit_price, active, updated_at
					s := cseq + 1
					writePkt(c, s, []byte{6})
					s++
					for i := 0; i < 6; i++ {
						writePkt(c, s, []byte(fmt.Sprintf("c%d", i)))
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

	from, to, err := ms.ReadJoinPairs(context.Background(), &spec.JoinTable{
		Connector: "mysql_erp", Table: "aircraft_parts", FromColumn: "tail_no", ToColumn: "part_id",
	})
	if err != nil || len(from) != 1 || from[0] != "B-101" || to[0] != "P-1" {
		t.Fatalf("MySQL ReadJoinPairs = (%v, %v, %v)", from, to, err)
	}
}

func TestS3ParquetSourceEndToEnd(t *testing.T) {
	ont := connectorTestOntology(t)
	plan, err := planFor(ont.ObjectTypes["Part"])
	if err != nil {
		t.Fatal(err)
	}

	cols := []ParquetColumnDef{
		{Name: "part_id", PhysType: ParquetByteArray},
		{Name: "name", PhysType: ParquetByteArray},
		{Name: "qty", PhysType: ParquetInt32, Optional: true},
		{Name: "unit_price", PhysType: ParquetDouble, Optional: true},
		{Name: "active", PhysType: ParquetBoolean},
		{Name: "updated_at", PhysType: ParquetInt64, TimestampMs: true},
	}
	t1 := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	part1Bytes, err := WriteParquetBytes(cols, []map[string]any{
		{"part_id": "P-10", "name": "Landing Gear Strut", "qty": 4, "unit_price": 18500.25, "active": true, "updated_at": t1},
		{"part_id": "P-20", "name": "Brake Assembly", "qty": nil, "unit_price": 3200.0, "active": false, "updated_at": t2},
	}, ParquetSnappy)
	if err != nil {
		t.Fatalf("WriteParquetBytes snappy: %v", err)
	}
	part2Bytes, err := WriteParquetBytes(cols, []map[string]any{
		{"part_id": "P-30", "name": "APU Starter", "qty": 2, "unit_price": 9400.0, "active": true, "updated_at": t2},
	}, ParquetGzip)
	if err != nil {
		t.Fatalf("WriteParquetBytes gzip: %v", err)
	}

	objects := map[string][]byte{
		"snapshots/parts/part-0000.parquet": part1Bytes,
		"snapshots/parts/part-0001.parquet": part2Bytes,
	}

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
					items.WriteString("<Contents><Key>" + k + "</Key></Contents>")
				}
			}
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><IsTruncated>false</IsTruncated>`+items.String()+`</ListBucketResult>`)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/mro-lake/")
		b, ok := objects[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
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
}
