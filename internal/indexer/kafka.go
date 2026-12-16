package indexer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Kafka compression codecs in RecordBatch v2 attributes (bits 0..2).
const (
	KafkaCodecNone   = 0
	KafkaCodecGzip   = 1
	KafkaCodecSnappy = 2
)

var xerialSnappyMagic = []byte{0x82, 'S', 'N', 'A', 'P', 'P', 'Y', 0x00}

// KafkaRecord is one decoded Kafka record from a RecordBatch v2 stream.
type KafkaRecord struct {
	Topic     string
	Partition int32
	Offset    int64
	Timestamp time.Time
	Key       []byte
	Value     []byte
}

// KafkaSource consumes Debezium CDC events from a Kafka or Redpanda topic over pure-Go TCP wire protocol (Spec M3).
type KafkaSource struct {
	Brokers       []string
	Topic         string
	ClientID      string
	DialTimeout   time.Duration
	MaxFetchBytes int32
	MaxWaitMs     int32

	corrID atomic.Int32
}

// ParseKafkaBrokers splits a comma-separated broker list or kafka://host1:9092,host2:9092 URI.
func ParseKafkaBrokers(dsn string) []string {
	s := strings.TrimSpace(dsn)
	s = strings.TrimPrefix(s, "kafka://")
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		s = s[:idx]
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, ":") {
			part += ":9092"
		}
		out = append(out, part)
	}
	return out
}

func (k *KafkaSource) clientID() string {
	if k.ClientID != "" {
		return k.ClientID
	}
	return "ontology-indexer"
}

func (k *KafkaSource) maxBytes() int32 {
	if k.MaxFetchBytes > 0 {
		return k.MaxFetchBytes
	}
	return 4 << 20
}

func (k *KafkaSource) maxWait() int32 {
	if k.MaxWaitMs > 0 {
		return k.MaxWaitMs
	}
	return 50
}

func (k *KafkaSource) dial(ctx context.Context, addr string) (net.Conn, error) {
	timeout := k.DialTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	return d.DialContext(ctx, "tcp", addr)
}

func (k *KafkaSource) rpc(ctx context.Context, addr string, apiKey, apiVersion int16, payload []byte) ([]byte, error) {
	conn, err := k.dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}

	cid := k.corrID.Add(1)
	clientID := k.clientID()
	var hdr bytes.Buffer
	_ = binary.Write(&hdr, binary.BigEndian, apiKey)
	_ = binary.Write(&hdr, binary.BigEndian, apiVersion)
	_ = binary.Write(&hdr, binary.BigEndian, cid)
	_ = binary.Write(&hdr, binary.BigEndian, int16(len(clientID)))
	hdr.WriteString(clientID)
	hdr.Write(payload)

	frameLen := int32(hdr.Len())
	var frame bytes.Buffer
	_ = binary.Write(&frame, binary.BigEndian, frameLen)
	frame.Write(hdr.Bytes())

	if _, err := conn.Write(frame.Bytes()); err != nil {
		return nil, fmt.Errorf("kafka write api=%d: %w", apiKey, err)
	}
	var respLen int32
	if err := binary.Read(conn, binary.BigEndian, &respLen); err != nil {
		return nil, fmt.Errorf("kafka read length api=%d: %w", apiKey, err)
	}
	if respLen < 4 || respLen > 64<<20 {
		return nil, fmt.Errorf("kafka invalid response size %d", respLen)
	}
	resp := make([]byte, respLen)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return nil, fmt.Errorf("kafka read payload api=%d: %w", apiKey, err)
	}
	gotCID := int32(binary.BigEndian.Uint32(resp[:4]))
	if gotCID != cid {
		return nil, fmt.Errorf("kafka correlation ID mismatch: got %d, want %d", gotCID, cid)
	}
	return resp[4:], nil
}

// partitionLeader maps partitionID -> leader host:port.
func (k *KafkaSource) metadata(ctx context.Context) (map[int32]string, error) {
	if len(k.Brokers) == 0 {
		return nil, errors.New("kafka source has no bootstrap brokers")
	}
	if k.Topic == "" {
		return nil, errors.New("kafka source has no topic configured")
	}
	var req bytes.Buffer
	_ = binary.Write(&req, binary.BigEndian, int32(1))
	writeKafkaString(&req, k.Topic)

	var resp []byte
	var lastErr error
	for _, b := range k.Brokers {
		resp, lastErr = k.rpc(ctx, b, 3, 1, req.Bytes()) // Metadata v1
		if lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("kafka metadata %s: %w", k.Topic, lastErr)
	}

	r := &kafkaReader{b: resp}
	brokerCount := r.int32()
	brokers := make(map[int32]string, brokerCount)
	for i := int32(0); i < brokerCount && r.err == nil; i++ {
		nodeID := r.int32()
		host := r.str()
		port := r.int32()
		_ = r.nullableStr() // rack
		brokers[nodeID] = net.JoinHostPort(host, strconv.Itoa(int(port)))
	}
	_ = r.int32() // controller_id
	topicCount := r.int32()
	leaders := map[int32]string{}
	for i := int32(0); i < topicCount && r.err == nil; i++ {
		errCode := r.int16()
		tName := r.str()
		_ = r.int8() // is_internal
		if errCode != 0 {
			return nil, fmt.Errorf("kafka topic %q metadata error code %d", tName, errCode)
		}
		pCount := r.int32()
		for j := int32(0); j < pCount && r.err == nil; j++ {
			pErr := r.int16()
			pID := r.int32()
			leaderID := r.int32()
			r.skipInt32Array() // replicas
			r.skipInt32Array() // isr
			if pErr != 0 {
				return nil, fmt.Errorf("kafka partition %s/%d metadata error %d", tName, pID, pErr)
			}
			addr := brokers[leaderID]
			if addr == "" {
				addr = k.Brokers[0]
			}
			leaders[pID] = addr
		}
	}
	if r.err != nil {
		return nil, fmt.Errorf("decode kafka metadata: %w", r.err)
	}
	return leaders, nil
}

func (k *KafkaSource) earliestOffset(ctx context.Context, addr string, partition int32) (int64, error) {
	var req bytes.Buffer
	_ = binary.Write(&req, binary.BigEndian, int32(-1)) // replica_id
	_ = binary.Write(&req, binary.BigEndian, int32(1))  // 1 topic
	writeKafkaString(&req, k.Topic)
	_ = binary.Write(&req, binary.BigEndian, int32(1)) // 1 partition
	_ = binary.Write(&req, binary.BigEndian, partition)
	_ = binary.Write(&req, binary.BigEndian, int64(-2)) // -2 = earliest

	resp, err := k.rpc(ctx, addr, 2, 1, req.Bytes()) // ListOffsets v1
	if err != nil {
		return 0, err
	}
	r := &kafkaReader{b: resp}
	tCount := r.int32()
	for i := int32(0); i < tCount && r.err == nil; i++ {
		_ = r.str()
		pCount := r.int32()
		for j := int32(0); j < pCount && r.err == nil; j++ {
			pID := r.int32()
			errCode := r.int16()
			_ = r.int64() // timestamp
			off := r.int64()
			if pID == partition {
				if errCode != 0 {
					return 0, fmt.Errorf("kafka ListOffsets %s[%d] error code %d", k.Topic, partition, errCode)
				}
				return off, nil
			}
		}
	}
	if r.err != nil {
		return 0, r.err
	}
	return 0, fmt.Errorf("kafka ListOffsets missing partition %d", partition)
}

// FetchPartition fetches records starting at offset from one partition leader using Kafka Fetch v4 (READ_COMMITTED).
func (k *KafkaSource) FetchPartition(ctx context.Context, addr string, partition int32, offset int64) ([]KafkaRecord, int64, error) {
	var req bytes.Buffer
	_ = binary.Write(&req, binary.BigEndian, int32(-1))    // replica_id
	_ = binary.Write(&req, binary.BigEndian, k.maxWait())  // max_wait_ms
	_ = binary.Write(&req, binary.BigEndian, int32(1))     // min_bytes
	_ = binary.Write(&req, binary.BigEndian, k.maxBytes()) // max_bytes
	_ = req.WriteByte(1)                                   // isolation_level = 1 (READ_COMMITTED)
	_ = binary.Write(&req, binary.BigEndian, int32(1))     // 1 topic
	writeKafkaString(&req, k.Topic)
	_ = binary.Write(&req, binary.BigEndian, int32(1)) // 1 partition
	_ = binary.Write(&req, binary.BigEndian, partition)
	_ = binary.Write(&req, binary.BigEndian, offset)
	_ = binary.Write(&req, binary.BigEndian, k.maxBytes())

	resp, err := k.rpc(ctx, addr, 1, 4, req.Bytes()) // Fetch v4
	if err != nil {
		return nil, offset, err
	}
	r := &kafkaReader{b: resp}
	_ = r.int32() // throttle_time_ms
	tCount := r.int32()
	nextOffset := offset
	var records []KafkaRecord
	for i := int32(0); i < tCount && r.err == nil; i++ {
		tName := r.str()
		pCount := r.int32()
		for j := int32(0); j < pCount && r.err == nil; j++ {
			pID := r.int32()
			errCode := r.int16()
			_ = r.int64() // high_watermark
			_ = r.int64() // last_stable_offset
			abortedCount := r.int32()
			for a := int32(0); a < abortedCount && r.err == nil; a++ {
				_ = r.int64() // producer_id
				_ = r.int64() // first_offset
			}
			rawSet := r.bytes32()
			if r.err != nil {
				return nil, offset, r.err
			}
			if errCode != 0 {
				return nil, offset, fmt.Errorf("kafka Fetch %s[%d] error code %d", tName, pID, errCode)
			}
			recs, batchEnd, err := DecodeKafkaRecordSet(tName, pID, offset, rawSet)
			if err != nil {
				return nil, offset, err
			}
			if batchEnd > nextOffset {
				nextOffset = batchEnd
			}
			records = append(records, recs...)
		}
	}
	return records, nextOffset, r.err
}

// DecodeKafkaRecordSet decodes a Kafka RecordBatch v2 (magic=2) stream into records >= minOffset.
func DecodeKafkaRecordSet(topic string, partition int32, minOffset int64, raw []byte) ([]KafkaRecord, int64, error) {
	var out []KafkaRecord
	nextOffset := minOffset
	pos := 0
	for pos+12 <= len(raw) {
		baseOffset := int64(binary.BigEndian.Uint64(raw[pos : pos+8]))
		batchLen := int(int32(binary.BigEndian.Uint32(raw[pos+8 : pos+12])))
		if batchLen <= 0 || pos+12+batchLen > len(raw) {
			break // trailing partial batch truncated by partition_max_bytes
		}
		batch := raw[pos : pos+12+batchLen]
		pos += 12 + batchLen
		if len(batch) < 17 {
			return nil, nextOffset, errors.New("kafka batch header too short")
		}
		magic := batch[16]
		if magic != 2 {
			return nil, nextOffset, fmt.Errorf("unsupported kafka record magic %d (want RecordBatch v2)", magic)
		}
		if len(batch) < 61 {
			return nil, nextOffset, errors.New("kafka RecordBatch v2 header < 61 bytes")
		}
		attrs := int16(binary.BigEndian.Uint16(batch[21:23]))
		lastOffsetDelta := int64(int32(binary.BigEndian.Uint32(batch[23:27])))
		baseTS := int64(binary.BigEndian.Uint64(batch[27:35]))
		recCount := int(int32(binary.BigEndian.Uint32(batch[57:61])))
		if end := baseOffset + lastOffsetDelta + 1; end > nextOffset {
			nextOffset = end
		}
		isControl := (attrs & 0x20) != 0
		if isControl {
			continue // transaction commit/abort marker batch; advance offset and skip
		}
		payload, err := decompressKafkaPayload(int(attrs&0x07), batch[61:])
		if err != nil {
			return nil, nextOffset, err
		}
		pr := payload
		for i := 0; i < recCount; i++ {
			recLen, n := readZigZagVarint(pr)
			if n <= 0 || recLen < 0 || int(recLen) > len(pr)-n {
				return nil, nextOffset, errors.New("corrupt kafka record length")
			}
			recBuf := pr[n : n+int(recLen)]
			pr = pr[n+int(recLen):]
			if len(recBuf) < 1 {
				return nil, nextOffset, errors.New("empty kafka record")
			}
			rb := recBuf[1:] // skip 1-byte record attributes
			tsDelta, n1 := readZigZagVarint(rb)
			if n1 <= 0 {
				return nil, nextOffset, errors.New("corrupt kafka timestampDelta")
			}
			rb = rb[n1:]
			offDelta, n2 := readZigZagVarint(rb)
			if n2 <= 0 {
				return nil, nextOffset, errors.New("corrupt kafka offsetDelta")
			}
			rb = rb[n2:]
			key, rb, err := readVarintBytes(rb)
			if err != nil {
				return nil, nextOffset, err
			}
			val, rb, err := readVarintBytes(rb)
			if err != nil {
				return nil, nextOffset, err
			}
			_ = rb // remaining bytes are headers
			recOff := baseOffset + offDelta
			if recOff >= nextOffset {
				nextOffset = recOff + 1
			}
			if recOff < minOffset {
				continue
			}
			out = append(out, KafkaRecord{
				Topic:     topic,
				Partition: partition,
				Offset:    recOff,
				Timestamp: time.UnixMilli(baseTS + tsDelta).UTC(),
				Key:       key,
				Value:     val,
			})
		}
	}
	return out, nextOffset, nil
}

// EncodeKafkaRecordBatch encodes a valid RecordBatch v2 (magic=2) with CRC-32C for wire tests.
func EncodeKafkaRecordBatch(baseOffset int64, codec int, records []KafkaRecord) ([]byte, error) {
	baseTS := time.Now().UTC().UnixMilli()
	if len(records) > 0 && !records[0].Timestamp.IsZero() {
		baseTS = records[0].Timestamp.UTC().UnixMilli()
	}
	var rawRecs bytes.Buffer
	maxTS := baseTS
	for i, r := range records {
		ts := baseTS
		if !r.Timestamp.IsZero() {
			ts = r.Timestamp.UTC().UnixMilli()
		}
		if ts > maxTS {
			maxTS = ts
		}
		var one bytes.Buffer
		one.WriteByte(0) // attributes
		writeZigZagVarint(&one, ts-baseTS)
		writeZigZagVarint(&one, int64(i))
		writeVarintBytes(&one, r.Key)
		writeVarintBytes(&one, r.Value)
		writeZigZagVarint(&one, 0) // 0 headers

		writeZigZagVarint(&rawRecs, int64(one.Len()))
		rawRecs.Write(one.Bytes())
	}

	compPayload, err := compressKafkaPayload(codec, rawRecs.Bytes())
	if err != nil {
		return nil, err
	}

	var body bytes.Buffer // from attributes [21:] onwards (CRC-32C target)
	_ = binary.Write(&body, binary.BigEndian, int16(codec&0x07))
	lastDelta := int32(0)
	if len(records) > 0 {
		lastDelta = int32(len(records) - 1)
	}
	_ = binary.Write(&body, binary.BigEndian, lastDelta)
	_ = binary.Write(&body, binary.BigEndian, baseTS)
	_ = binary.Write(&body, binary.BigEndian, maxTS)
	_ = binary.Write(&body, binary.BigEndian, int64(-1)) // producerId
	_ = binary.Write(&body, binary.BigEndian, int16(-1)) // producerEpoch
	_ = binary.Write(&body, binary.BigEndian, int32(-1)) // baseSequence
	_ = binary.Write(&body, binary.BigEndian, int32(len(records)))
	body.Write(compPayload)

	crc := crc32.Checksum(body.Bytes(), crc32.MakeTable(crc32.Castagnoli))
	batchLen := int32(4 + 1 + 4 + body.Len()) // partitionLeaderEpoch(4) + magic(1) + crc(4) + body

	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, baseOffset)
	_ = binary.Write(&out, binary.BigEndian, batchLen)
	_ = binary.Write(&out, binary.BigEndian, int32(0)) // partitionLeaderEpoch
	out.WriteByte(2)                                   // magic = 2
	_ = binary.Write(&out, binary.BigEndian, crc)
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

func decompressKafkaPayload(codec int, data []byte) ([]byte, error) {
	switch codec {
	case KafkaCodecNone:
		return data, nil
	case KafkaCodecGzip:
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("kafka gzip: %w", err)
		}
		defer gr.Close()
		return io.ReadAll(io.LimitReader(gr, 64<<20))
	case KafkaCodecSnappy:
		if len(data) >= 16 && bytes.Equal(data[:8], xerialSnappyMagic) {
			// Xerial Snappy framing: 8B magic + 4B version + 4B compat + sequence of (4B BE chunkLen + raw snappy block)
			pos := 16
			var out bytes.Buffer
			for pos+4 <= len(data) {
				clen := int(binary.BigEndian.Uint32(data[pos : pos+4]))
				pos += 4
				if clen < 0 || pos+clen > len(data) {
					return nil, errors.New("corrupt xerial snappy frame")
				}
				dec, err := snappyDecode(data[pos : pos+clen])
				if err != nil {
					return nil, err
				}
				out.Write(dec)
				pos += clen
			}
			return out.Bytes(), nil
		}
		return snappyDecode(data)
	default:
		return nil, fmt.Errorf("unsupported kafka compression codec %d", codec)
	}
}

func compressKafkaPayload(codec int, data []byte) ([]byte, error) {
	switch codec {
	case KafkaCodecNone:
		return data, nil
	case KafkaCodecGzip:
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		if _, err := gw.Write(data); err != nil {
			return nil, err
		}
		if err := gw.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	case KafkaCodecSnappy:
		return snappyEncodeLiteral(data), nil
	default:
		return nil, fmt.Errorf("unsupported kafka compression codec %d", codec)
	}
}

// PollDebezium discovers topic partitions, fetches records from getOffset(partition), parses Debezium
// CDC payloads, and invokes onPartition(partition, nextOffset, events).
func (k *KafkaSource) PollDebezium(ctx context.Context,
	getOffset func(ctx context.Context, partition int32) (offset int64, found bool, err error),
	onPartition func(ctx context.Context, partition int32, nextOffset int64, events []*ChangeEvent) error) (int, error) {

	leaders, err := k.metadata(ctx)
	if err != nil {
		return 0, err
	}
	var partitions []int32
	for p := range leaders {
		partitions = append(partitions, p)
	}
	// Deterministic partition order
	for i := 0; i < len(partitions); i++ {
		for j := i + 1; j < len(partitions); j++ {
			if partitions[j] < partitions[i] {
				partitions[i], partitions[j] = partitions[j], partitions[i]
			}
		}
	}

	totalEvents := 0
	for _, p := range partitions {
		addr := leaders[p]
		off, ok, err := getOffset(ctx, p)
		if err != nil {
			return totalEvents, err
		}
		if !ok {
			off, err = k.earliestOffset(ctx, addr, p)
			if err != nil {
				return totalEvents, err
			}
		}
		recs, nextOff, err := k.FetchPartition(ctx, addr, p, off)
		if err != nil {
			return totalEvents, err
		}
		if len(recs) == 0 && nextOff == off {
			continue
		}
		var events []*ChangeEvent
		for _, rec := range recs {
			ev, perr := ParseDebezium(rec.Value)
			if errors.Is(perr, ErrTombstone) {
				continue
			}
			if perr != nil {
				return totalEvents, fmt.Errorf("kafka %s[%d]@%d: %w", k.Topic, p, rec.Offset, perr)
			}
			events = append(events, ev)
		}
		if err := onPartition(ctx, p, nextOff, events); err != nil {
			return totalEvents, err
		}
		totalEvents += len(events)
	}
	return totalEvents, nil
}

// SyncKafkaConnector drains available Debezium CDC batches for connector, applying object upserts/deletes
// and committing indexer.kafka_offset checkpoints atomically per partition.
func (ix *Indexer) SyncKafkaConnector(ctx context.Context, ont *spec.CompiledOntology, connector string) (res Result, err error) {
	source := "kafka:" + connector
	res = Result{Source: source, Mode: "incremental"}
	start := time.Now()
	defer func() { observeSync(res, err, time.Since(start)) }()

	ks := ix.Kafka[connector]
	if ks == nil {
		err = fmt.Errorf("kafka connector %q is not configured", connector)
		res.Error = err.Error()
		return res, err
	}

	_, err = ks.PollDebezium(ctx,
		func(ctx context.Context, partition int32) (int64, bool, error) {
			var off int64
			qerr := ix.DB.QueryRow(ctx, `
				SELECT next_offset FROM indexer.kafka_offset
				WHERE ontology = $1 AND connector = $2 AND topic = $3 AND partition = $4`,
				ont.APIName, connector, ks.Topic, partition).Scan(&off)
			if errors.Is(qerr, pgx.ErrNoRows) {
				return 0, false, nil
			}
			return off, qerr == nil, qerr
		},
		func(ctx context.Context, partition int32, nextOffset int64, events []*ChangeEvent) error {
			return pgx.BeginFunc(ctx, ix.DB, func(tx pgx.Tx) error {
				for _, ev := range events {
					st, aerr := ix.applyEventTx(ctx, tx, ont, connector, ev)
					if aerr != nil {
						return aerr
					}
					res.Stats.Add(st)
				}
				_, uerr := tx.Exec(ctx, `
					INSERT INTO indexer.kafka_offset (ontology, connector, topic, partition, next_offset, updated_at)
					VALUES ($1, $2, $3, $4, $5, now())
					ON CONFLICT (ontology, connector, topic, partition) DO UPDATE
					SET next_offset = EXCLUDED.next_offset, updated_at = now()`,
					ont.APIName, connector, ks.Topic, partition, nextOffset)
				return uerr
			})
		},
	)
	ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
	if err != nil {
		res.Error = err.Error()
	}
	return res, err
}

func (ix *Indexer) applyEventTx(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, connector string, ev *ChangeEvent) (objstore.SyncStats, error) {
	for _, name := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[name]
		if ot.Datasource == nil || ot.Datasource.Connector != connector || !sameTable(ot.Datasource.Table, ev.Table) {
			continue
		}
		p, err := planFor(ot)
		if err != nil {
			return objstore.SyncStats{}, err
		}
		opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: ev.Op == "r"}
		if ev.Op == "d" {
			r, err := rowFromColumns(p, ev.Before, ev.TS)
			if err != nil {
				return objstore.SyncStats{}, err
			}
			n, err := ix.Store.DeleteFromSourceWith(ctx, tx, ont, name, []string{r.PK}, opts)
			return objstore.SyncStats{Deleted: n}, err
		}
		r, err := rowFromColumns(p, ev.After, ev.TS)
		if err != nil {
			return objstore.SyncStats{}, err
		}
		return ix.Store.UpsertFromSourceWith(ctx, tx, ont, name, []objstore.SourceRow{r}, opts)
	}
	return objstore.SyncStats{}, nil
}

// ---------- Pure-Go Snappy Block Codec (shared by Kafka & Parquet) ----------

// snappyDecode decompresses a raw Snappy block using only Go stdlib.
func snappyDecode(src []byte) ([]byte, error) {
	uLen, n := binary.Uvarint(src)
	if n <= 0 || uLen > 128<<20 {
		return nil, errors.New("snappy: invalid uncompressed length")
	}
	dst := make([]byte, 0, int(uLen))
	pos := n
	for pos < len(src) {
		tag := src[pos]
		pos++
		switch tag & 0x03 {
		case 0: // Literal
			litLen := int(tag>>2) + 1
			if tag>>2 >= 60 {
				extraBytes := int(tag>>2) - 59
				if pos+extraBytes > len(src) {
					return nil, errors.New("snappy: truncated literal length")
				}
				var l uint32
				for i := 0; i < extraBytes; i++ {
					l |= uint32(src[pos+i]) << (8 * i)
				}
				pos += extraBytes
				litLen = int(l) + 1
			}
			if pos+litLen > len(src) || len(dst)+litLen > int(uLen) {
				return nil, errors.New("snappy: literal overflows output")
			}
			dst = append(dst, src[pos:pos+litLen]...)
			pos += litLen

		case 1: // Copy with 1-byte offset (11-bit offset, length 4..11)
			if pos >= len(src) {
				return nil, errors.New("snappy: truncated copy-1")
			}
			length := int((tag>>2)&0x07) + 4
			offset := (int(tag&0xe0) << 3) | int(src[pos])
			pos++
			var err error
			dst, err = snappyCopy(dst, offset, length, int(uLen))
			if err != nil {
				return nil, err
			}

		case 2: // Copy with 2-byte LE offset
			if pos+2 > len(src) {
				return nil, errors.New("snappy: truncated copy-2")
			}
			length := int(tag>>2) + 1
			offset := int(binary.LittleEndian.Uint16(src[pos : pos+2]))
			pos += 2
			var err error
			dst, err = snappyCopy(dst, offset, length, int(uLen))
			if err != nil {
				return nil, err
			}

		case 3: // Copy with 4-byte LE offset
			if pos+4 > len(src) {
				return nil, errors.New("snappy: truncated copy-4")
			}
			length := int(tag>>2) + 1
			offset := int(binary.LittleEndian.Uint32(src[pos : pos+4]))
			pos += 4
			var err error
			dst, err = snappyCopy(dst, offset, length, int(uLen))
			if err != nil {
				return nil, err
			}
		}
	}
	if len(dst) != int(uLen) {
		return nil, fmt.Errorf("snappy: decoded %d bytes, expected %d", len(dst), uLen)
	}
	return dst, nil
}

func snappyCopy(dst []byte, offset, length, capLimit int) ([]byte, error) {
	if offset <= 0 || offset > len(dst) || len(dst)+length > capLimit {
		return nil, errors.New("snappy: invalid copy offset/length")
	}
	start := len(dst) - offset
	for i := 0; i < length; i++ {
		dst = append(dst, dst[start+i])
	}
	return dst, nil
}

// snappyEncodeLiteral produces a valid raw Snappy block (literal framing) for tests without external deps.
func snappyEncodeLiteral(src []byte) []byte {
	var out bytes.Buffer
	var lenBuf [10]byte
	n := binary.PutUvarint(lenBuf[:], uint64(len(src)))
	out.Write(lenBuf[:n])
	if len(src) == 0 {
		return out.Bytes()
	}
	l := len(src) - 1
	switch {
	case l < 60:
		out.WriteByte(byte(l << 2))
	case l < 1<<8:
		out.WriteByte(60 << 2)
		out.WriteByte(byte(l))
	case l < 1<<16:
		out.WriteByte(61 << 2)
		out.WriteByte(byte(l))
		out.WriteByte(byte(l >> 8))
	default:
		out.WriteByte(63 << 2)
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], uint32(l))
		out.Write(b[:])
	}
	out.Write(src)
	return out.Bytes()
}

// ---------- Kafka Binary Wire Primitives ----------

func writeKafkaString(buf *bytes.Buffer, s string) {
	_ = binary.Write(buf, binary.BigEndian, int16(len(s)))
	buf.WriteString(s)
}

func readZigZagVarint(b []byte) (int64, int) {
	u, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, n
	}
	return int64(u>>1) ^ -int64(u&1), n
}

func writeZigZagVarint(buf *bytes.Buffer, v int64) {
	u := uint64((v << 1) ^ (v >> 63))
	var tmp [10]byte
	n := binary.PutUvarint(tmp[:], u)
	buf.Write(tmp[:n])
}

func readVarintBytes(b []byte) ([]byte, []byte, error) {
	l, n := readZigZagVarint(b)
	if n <= 0 {
		return nil, nil, errors.New("corrupt kafka varint bytes length")
	}
	b = b[n:]
	if l < 0 {
		return nil, b, nil
	}
	if int(l) > len(b) {
		return nil, nil, errors.New("truncated kafka varint bytes")
	}
	out := make([]byte, int(l))
	copy(out, b[:int(l)])
	return out, b[int(l):], nil
}

func writeVarintBytes(buf *bytes.Buffer, b []byte) {
	if b == nil {
		writeZigZagVarint(buf, -1)
		return
	}
	writeZigZagVarint(buf, int64(len(b)))
	buf.Write(b)
}

type kafkaReader struct {
	b   []byte
	pos int
	err error
}

func (r *kafkaReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || r.pos+n > len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	s := r.b[r.pos : r.pos+n]
	r.pos += n
	return s
}

func (r *kafkaReader) int8() int8 {
	b := r.take(1)
	if len(b) == 0 {
		return 0
	}
	return int8(b[0])
}

func (r *kafkaReader) int16() int16 {
	b := r.take(2)
	if len(b) < 2 {
		return 0
	}
	return int16(binary.BigEndian.Uint16(b))
}

func (r *kafkaReader) int32() int32 {
	b := r.take(4)
	if len(b) < 4 {
		return 0
	}
	return int32(binary.BigEndian.Uint32(b))
}

func (r *kafkaReader) int64() int64 {
	b := r.take(8)
	if len(b) < 8 {
		return 0
	}
	return int64(binary.BigEndian.Uint64(b))
}

func (r *kafkaReader) str() string {
	l := int(r.int16())
	if l < 0 {
		r.err = errors.New("unexpected null kafka string")
		return ""
	}
	return string(r.take(l))
}

func (r *kafkaReader) nullableStr() string {
	l := int(r.int16())
	if l < 0 {
		return ""
	}
	return string(r.take(l))
}

func (r *kafkaReader) bytes32() []byte {
	l := int(r.int32())
	if l <= 0 {
		return nil
	}
	return r.take(l)
}

func (r *kafkaReader) skipInt32Array() {
	n := r.int32()
	if n > 0 {
		_ = r.take(int(n) * 4)
	}
}
