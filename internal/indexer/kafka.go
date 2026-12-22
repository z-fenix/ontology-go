package indexer

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// KafkaSource consumes Debezium CDC events from a Kafka or Redpanda topic using franz-go (kgo/kadm).
type KafkaSource struct {
	Brokers       []string
	Topic         string
	ClientID      string
	DialTimeout   time.Duration
	MaxFetchBytes int32
	MaxWaitMs     int32
	ExtraOpts     []kgo.Opt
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

func (k *KafkaSource) baseOpts() []kgo.Opt {
	cid := k.ClientID
	if cid == "" {
		cid = "ontology-indexer"
	}
	dialTimeout := k.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 5 * time.Second
	}
	maxBytes := k.MaxFetchBytes
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	maxWait := time.Duration(k.MaxWaitMs) * time.Millisecond
	if maxWait <= 0 {
		maxWait = 100 * time.Millisecond
	}
	opts := []kgo.Opt{
		kgo.SeedBrokers(k.Brokers...),
		kgo.ClientID(cid),
		kgo.DialTimeout(dialTimeout),
		kgo.FetchMaxBytes(maxBytes),
		kgo.FetchMaxWait(maxWait),
		kgo.FetchIsolationLevel(kgo.ReadCommitted()),
	}
	return append(opts, k.ExtraOpts...)
}

// How long one PollDebezium call reads before it hands over what it has, and how long it waits for a fetch
// before it takes the remaining partitions as idle.
const (
	kafkaPollTime = 5 * time.Second
	kafkaIdleTime = 500 * time.Millisecond
)

// PollDebezium discovers topic partitions via kadm, fetches available committed records starting at
// getOffset(partition) via franz-go kgo, parses Debezium CDC events, and invokes onPartition for every
// partition whose position moved. nextOffset only passes offsets whose records were read, or that the broker
// confirmed to hold no committed record (transaction markers, aborted and compacted records).
func (k *KafkaSource) PollDebezium(ctx context.Context,
	getOffset func(ctx context.Context, partition int32) (offset int64, found bool, err error),
	onPartition func(ctx context.Context, partition int32, nextOffset int64, events []*ChangeEvent) error) (int, error) {

	if k.Topic == "" {
		return 0, errors.New("kafka topic is required")
	}
	adminKgo, err := kgo.NewClient(k.baseOpts()...)
	if err != nil {
		return 0, fmt.Errorf("kafka init client: %w", err)
	}
	defer adminKgo.Close()

	adm := kadm.NewClient(adminKgo)
	starts, err := adm.ListStartOffsets(ctx, k.Topic)
	if err != nil {
		return 0, fmt.Errorf("kafka list start offsets for %s: %w", k.Topic, err)
	}
	if err := starts.Error(); err != nil {
		return 0, fmt.Errorf("kafka start offsets for %s: %w", k.Topic, err)
	}
	// Up to the last stable offset: records of a transaction that is still open cannot be read yet.
	ends, err := adm.ListCommittedOffsets(ctx, k.Topic)
	if err != nil {
		return 0, fmt.Errorf("kafka list end offsets for %s: %w", k.Topic, err)
	}
	if err := ends.Error(); err != nil {
		return 0, fmt.Errorf("kafka end offsets for %s: %w", k.Topic, err)
	}

	topicEnds := ends[k.Topic]
	if len(topicEnds) == 0 {
		return 0, nil
	}
	partitions := make([]int32, 0, len(topicEnds))
	for p := range topicEnds {
		if p >= 0 {
			partitions = append(partitions, p)
		}
	}
	sort.Slice(partitions, func(i, j int) bool { return partitions[i] < partitions[j] })

	consumeMap := map[int32]kgo.Offset{}
	targetEnds := map[int32]int64{} // partitions that still have offsets to read
	position := map[int32]int64{}   // next offset to read
	started := map[int32]int64{}
	for _, p := range partitions {
		endOff := topicEnds[p].Offset
		off, ok, err := getOffset(ctx, p)
		if err != nil {
			return 0, err
		}
		if !ok {
			if st, has := starts.Lookup(k.Topic, p); has {
				off = st.Offset
			} else {
				off = 0
			}
		} else if st, has := starts.Lookup(k.Topic, p); has && off < st.Offset {
			off = st.Offset
		}
		if off >= endOff {
			continue
		}
		consumeMap[p] = kgo.NewOffset().At(off)
		targetEnds[p] = endOff
		position[p], started[p] = off, off
	}
	if len(consumeMap) == 0 {
		return 0, nil
	}

	// Control records are kept because a transaction marker moves the position like any other record.
	consumerOpts := append(k.baseOpts(), kgo.KeepControlRecords(), kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{
		k.Topic: consumeMap,
	}))
	consumer, err := kgo.NewClient(consumerOpts...)
	if err != nil {
		return 0, fmt.Errorf("kafka consumer init: %w", err)
	}
	defer consumer.Close()

	byPart := map[int32][]*kgo.Record{}
	for deadline := time.Now().Add(kafkaPollTime); len(targetEnds) > 0 && time.Now().Before(deadline); {
		pctx, cancel := context.WithTimeout(ctx, kafkaIdleTime)
		fetches := consumer.PollFetches(pctx)
		cancel()
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		for _, ferr := range fetches.Errors() {
			if !errors.Is(ferr.Err, context.DeadlineExceeded) {
				return 0, fmt.Errorf("kafka fetch %s[%d]: %w", ferr.Topic, ferr.Partition, ferr.Err)
			}
		}
		if fetches.NumRecords() == 0 {
			break
		}
		fetches.EachRecord(func(rec *kgo.Record) {
			p := rec.Partition
			end, open := targetEnds[p]
			if !open {
				return
			}
			if rec.Offset < end {
				position[p] = rec.Offset + 1
				if !rec.Attrs.IsControl() {
					byPart[p] = append(byPart[p], rec)
				}
			} else {
				position[p] = end // the records before this one are gone; this one waits for the next call
			}
			if position[p] >= end {
				delete(targetEnds, p)
			}
		})
	}
	for p, end := range targetEnds {
		next, err := k.skipEmpty(ctx, adm, p, position[p], end)
		if err != nil {
			return 0, err
		}
		position[p] = next
	}

	totalEvents := 0
	for _, p := range partitions {
		nextOff := position[p]
		if nextOff == started[p] {
			continue
		}
		var events []*ChangeEvent
		for _, rec := range byPart[p] {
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

// skipEmpty returns how far offset may move, at most to end, without passing a committed record. The consumer
// returns nothing both when a fetch was slow and when no record is left before end, so this asks the partition's
// leader directly: only a response that covers the offsets moves the position.
func (k *KafkaSource) skipEmpty(ctx context.Context, adm *kadm.Client, partition int32, offset, end int64) (int64, error) {
	md, err := adm.Metadata(ctx, k.Topic)
	if err != nil {
		return 0, fmt.Errorf("kafka metadata for %s: %w", k.Topic, err)
	}
	topic := md.Topics[k.Topic]
	leader := topic.Partitions[partition]
	if topic.Err != nil || leader.Err != nil || leader.Leader < 0 {
		return offset, nil // no leader at the moment; the next call tries again
	}
	client, err := kgo.NewClient(k.baseOpts()...)
	if err != nil {
		return 0, fmt.Errorf("kafka init client: %w", err)
	}
	defer client.Close()
	readCommitted := kgo.ReadCommitted()
	for offset < end {
		p := kmsg.NewFetchRequestTopicPartition()
		p.Partition, p.FetchOffset, p.PartitionMaxBytes = partition, offset, 1<<20
		t := kmsg.NewFetchRequestTopic()
		t.Topic, t.TopicID, t.Partitions = k.Topic, topic.ID, []kmsg.FetchRequestTopicPartition{p}
		req := kmsg.NewPtrFetchRequest()
		req.MaxBytes, req.IsolationLevel, req.Topics = 1<<20, 1, []kmsg.FetchRequestTopic{t}
		kresp, err := client.Broker(int(leader.Leader)).RetriableRequest(ctx, req)
		if err != nil {
			return 0, fmt.Errorf("kafka fetch %s[%d]: %w", k.Topic, partition, err)
		}
		resp := kresp.(*kmsg.FetchResponse)
		if resp.ErrorCode != 0 || len(resp.Topics) != 1 || len(resp.Topics[0].Partitions) != 1 {
			return offset, nil // throttled or refused: nothing is known about these offsets
		}
		rp := &resp.Topics[0].Partitions[0]
		if len(rp.RecordBatches) == 0 {
			if rp.ErrorCode == 0 && rp.LastStableOffset >= end {
				return end, nil // nothing is left between offset and the last stable offset
			}
			return offset, nil
		}
		got, next := kgo.ProcessFetchPartition(kgo.ProcessFetchPartitionOpts{
			KeepControlRecords: true, Offset: offset, IsolationLevel: readCommitted, Topic: k.Topic, Partition: partition,
		}, rp, kgo.DefaultDecompressor(), nil)
		if got.Err != nil {
			return offset, nil
		}
		for _, rec := range got.Records {
			if !rec.Attrs.IsControl() {
				return min(rec.Offset, end), nil // a record the consumer did not deliver in time
			}
		}
		if next <= offset {
			return offset, nil
		}
		offset = min(next, end)
	}
	return offset, nil
}

// SyncKafkaConnector drains available Debezium CDC batches for connector, applying object upserts/deletes
// and committing indexer.kafka_offset checkpoints atomically per partition.
func (ix *Indexer) SyncKafkaConnector(ctx context.Context, ont *spec.CompiledOntology, connector string) (res Result, err error) {
	source := "kafka:" + connector
	res = Result{Source: source, Mode: "incremental"}
	start := time.Now()
	defer func() { observeSync(ctx, ont, res, err, time.Since(start)) }()

	ks := ix.Kafka[connector]
	if ks == nil {
		err = fmt.Errorf("kafka connector %q is not configured", connector)
		if ix.Connections != nil && ix.Connections.failed[connector] != nil {
			err = ix.Connections.failed[connector]
			ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
		}
		res.Error = err.Error()
		return res, err
	}

	orgID := tenant.OrgFrom(ctx)
	_, err = ks.PollDebezium(ctx,
		func(ctx context.Context, partition int32) (int64, bool, error) {
			var off int64
			qerr := ix.DB.QueryRow(ctx, `
				SELECT next_offset FROM indexer.kafka_offset
				WHERE org_id = $1 AND ontology = $2 AND connector = $3 AND topic = $4 AND partition = $5`,
				orgID, ont.APIName, connector, ks.Topic, partition).Scan(&off)
			if errors.Is(qerr, pgx.ErrNoRows) {
				return 0, false, nil
			}
			return off, qerr == nil, qerr
		},
		func(ctx context.Context, partition int32, nextOffset int64, events []*ChangeEvent) error {
			return ix.write(ctx, func(tx pgx.Tx) error {
				if aerr := tenant.ApplyTx(ctx, tx); aerr != nil {
					return aerr
				}
				for _, ev := range events {
					st, aerr := ix.applyEventTx(ctx, tx, ont, connector, ev)
					if aerr != nil {
						return aerr
					}
					res.Stats.Add(st)
				}
				_, uerr := tx.Exec(ctx, `
					INSERT INTO indexer.kafka_offset (org_id, ontology, connector, topic, partition, next_offset, updated_at)
					VALUES ($1, $2, $3, $4, $5, $6, now())
					ON CONFLICT (org_id, ontology, connector, topic, partition) DO UPDATE
					SET next_offset = EXCLUDED.next_offset, updated_at = now()`,
					orgID, ont.APIName, connector, ks.Topic, partition, nextOffset)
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
		if !ix.supplies(ot) {
			continue
		}
		for idx, ds := range ot.EffectiveDatasources() {
			if ds.Connector != connector || !sameTable(ds.Table, ev.Table) {
				continue
			}
			p, err := planForDatasource(ot, ds, idx)
			if err != nil {
				return objstore.SyncStats{}, err
			}
			opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: ev.Op == "r", SourceID: p.sourceID}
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
	}
	return objstore.SyncStats{}, nil
}
