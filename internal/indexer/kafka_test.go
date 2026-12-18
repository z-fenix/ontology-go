package indexer

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const cdcTopic = "mro.cdc"

// cdcReader polls a topic and keeps the checkpoints the way SyncKafkaConnector does.
type cdcReader struct {
	source  *KafkaSource
	offsets map[int32]int64
	got     []string // part ids in the order they were delivered
	onStart func()   // runs once, after the end of the topic was determined
}

func newCDCReader(t *testing.T, partitions int32) (*kfake.Cluster, *cdcReader) {
	t.Helper()
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(partitions, cdcTopic))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cluster.Close)
	return cluster, &cdcReader{source: &KafkaSource{Brokers: cluster.ListenAddrs(), Topic: cdcTopic}, offsets: map[int32]int64{}}
}

func (r *cdcReader) poll(t *testing.T) {
	t.Helper()
	_, err := r.source.PollDebezium(context.Background(),
		func(_ context.Context, p int32) (int64, bool, error) {
			if f := r.onStart; f != nil {
				r.onStart = nil
				f()
			}
			off, ok := r.offsets[p]
			return off, ok, nil
		},
		func(_ context.Context, p int32, next int64, evs []*ChangeEvent) error {
			r.offsets[p] = next
			for _, ev := range evs {
				r.got = append(r.got, fmt.Sprint(ev.After["part_id"]))
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
}

func (r *cdcReader) want(t *testing.T, when string, offsets map[int32]int64, got ...string) {
	t.Helper()
	if fmt.Sprint(r.offsets) != fmt.Sprint(offsets) || fmt.Sprint(r.got) != fmt.Sprint(got) {
		t.Fatalf("%s: offsets %v and events %v, want %v and %v", when, r.offsets, r.got, offsets, got)
	}
}

func cdcRecord(partition int32, id string) *kgo.Record {
	return &kgo.Record{Topic: cdcTopic, Partition: partition,
		Value: fmt.Appendf(nil, `{"op":"c","after":{"part_id":%q},"source":{"table":"parts","ts_ms":1765879200000}}`, id)}
}

func cdcProducer(t *testing.T, cluster *kfake.Cluster, opts ...kgo.Opt) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(append(opts, kgo.SeedBrokers(cluster.ListenAddrs()...), kgo.RecordPartitioner(kgo.ManualPartitioner()))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	return cl
}

func produce(t *testing.T, cl *kgo.Client, records ...*kgo.Record) {
	t.Helper()
	if err := cl.ProduceSync(context.Background(), records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

func TestKafkaEmptyFetchKeepsOffsets(t *testing.T) {
	cluster, r := newCDCReader(t, 2)
	produce(t, cdcProducer(t, cluster), cdcRecord(0, "P-1"), cdcRecord(1, "P-2"))

	var stalled atomic.Bool
	stalled.Store(true)
	cluster.ControlKey(int16(kmsg.Fetch), func(req kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		if !stalled.Load() {
			return nil, nil, false
		}
		time.Sleep(20 * time.Millisecond)
		return req.ResponseKind(), nil, true // what a broker sends while it throttles a client
	})
	r.poll(t)
	r.want(t, "after empty fetches", map[int32]int64{})

	stalled.Store(false)
	r.poll(t)
	if len(r.got) != 2 || r.offsets[0] != 1 || r.offsets[1] != 1 {
		t.Fatalf("after the stall: offsets %v, events %v", r.offsets, r.got)
	}
}

func TestKafkaRecordsAfterTheEndOffsetAreNotLost(t *testing.T) {
	cluster, r := newCDCReader(t, 1)
	cl := cdcProducer(t, cluster)
	produce(t, cl, cdcRecord(0, "P-1"))
	r.onStart = func() { produce(t, cl, cdcRecord(0, "P-2"), cdcRecord(0, "P-3")) }
	r.poll(t)
	r.poll(t)
	r.want(t, "after two polls", map[int32]int64{0: 3}, "P-1", "P-2", "P-3")
}

func TestKafkaTransactionsMakeProgress(t *testing.T) {
	ctx := context.Background()
	cluster, r := newCDCReader(t, 1)
	cl := cdcProducer(t, cluster, kgo.TransactionalID("erp"))
	tx := func(commit kgo.TransactionEndTry, ids ...string) {
		t.Helper()
		if err := cl.BeginTransaction(); err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			produce(t, cl, cdcRecord(0, id))
		}
		if err := cl.EndTransaction(ctx, commit); err != nil {
			t.Fatal(err)
		}
	}
	tx(kgo.TryCommit, "P-1")
	r.poll(t)
	r.want(t, "after a commit", map[int32]int64{0: 2}, "P-1") // record and commit marker

	tx(kgo.TryAbort, "P-aborted", "P-aborted-too")
	r.poll(t)
	r.want(t, "after an abort", map[int32]int64{0: 5}, "P-1")

	if err := cl.BeginTransaction(); err != nil {
		t.Fatal(err)
	}
	produce(t, cl, cdcRecord(0, "P-2"))
	r.poll(t)
	r.want(t, "during an open transaction", map[int32]int64{0: 5}, "P-1")
	if err := cl.EndTransaction(ctx, kgo.TryCommit); err != nil {
		t.Fatal(err)
	}
	r.poll(t)
	r.want(t, "after it committed", map[int32]int64{0: 7}, "P-1", "P-2")
}

func TestKafkaCompactedTailMakesProgress(t *testing.T) {
	cluster, r := newCDCReader(t, 1)
	produce(t, cdcProducer(t, cluster), cdcRecord(0, "P-1"), cdcRecord(0, "P-2"), cdcRecord(0, "P-3"))
	// The broker has no batch left, but the offsets up to its last stable offset exist.
	cluster.ControlKey(int16(kmsg.Fetch), func(kreq kmsg.Request) (kmsg.Response, error, bool) {
		cluster.KeepControl()
		time.Sleep(20 * time.Millisecond)
		req := kreq.(*kmsg.FetchRequest)
		resp := req.ResponseKind().(*kmsg.FetchResponse)
		for _, rt := range req.Topics {
			st := kmsg.NewFetchResponseTopic()
			st.Topic, st.TopicID = rt.Topic, rt.TopicID
			sp := kmsg.NewFetchResponseTopicPartition()
			sp.HighWatermark, sp.LastStableOffset, sp.LogStartOffset = 3, 3, 0
			st.Partitions = append(st.Partitions, sp)
			resp.Topics = append(resp.Topics, st)
		}
		return resp, nil, true
	})
	r.poll(t)
	r.want(t, "after the empty tail", map[int32]int64{0: 3})
}
