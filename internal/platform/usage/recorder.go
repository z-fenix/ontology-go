package usage

import (
	"context"
	"hash/fnv"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ClientHeader carries the semantic consumer identifier (e.g. "osdk/ts/mro", "web-console", "mcp/claude", "agent/triage").
const ClientHeader = "X-Onto-Client"

// Asset kind tokens stored in oms.asset_usage_daily.asset_kind.
const (
	KindObjectType    = "OBJECT_TYPE"
	KindProperty      = "PROPERTY"
	KindInterfaceType = "INTERFACE_TYPE"
	KindLinkType      = "LINK_TYPE"
	KindActionType    = "ACTION_TYPE"
	KindFunctionType  = "FUNCTION_TYPE"
)

const (
	defaultFlushInterval = 60 * time.Second
	numShards            = 32
	maxKeysPerFlush      = 65536
	maxConsumerLen       = 96
)

// ConsumerFromRequest extracts and sanitizes the caller's X-Onto-Client header.
// Untrusted control characters are stripped and overly long values are truncated to bound cardinality.
func ConsumerFromRequest(r *http.Request) string {
	if r == nil {
		return "direct-api"
	}
	return SanitizeConsumer(r.Header.Get(ClientHeader))
}

// SanitizeConsumer normalizes a consumer identifier to safe printable ASCII <= 96 bytes.
func SanitizeConsumer(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "direct-api"
	}
	var b strings.Builder
	b.Grow(min(len(s), maxConsumerLen))
	for i := 0; i < len(s) && b.Len() < maxConsumerLen; i++ {
		c := s[i]
		if c >= 0x21 && c <= 0x7e {
			b.WriteByte(c)
		} else if c == ' ' {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "direct-api"
	}
	return out
}

// UsageKey uniquely identifies one daily asset-usage counter bucket.
type UsageKey struct {
	OrgID        string
	Ontology     string
	UsageDate    string // YYYY-MM-DD (UTC)
	AssetKind    string
	AssetName    string
	PropertyName string
	ConsumerID   string
}

// Delta is one drained batch row ready for UPSERT into oms.asset_usage_daily.
type Delta struct {
	Key        UsageKey
	ReadCount  int64
	WriteCount int64
	ErrorCount int64
	LastSeenAt time.Time
}

type counterEntry struct {
	reads    atomic.Int64
	writes   atomic.Int64
	errors   atomic.Int64
	lastSeen atomic.Int64 // UnixNano
}

type usageShard struct {
	mu      sync.RWMutex
	entries map[UsageKey]*counterEntry
}

// Sink persists drained usage deltas (PostgreSQL oms.asset_usage_daily or an in-memory test double).
type Sink interface {
	FlushDeltas(ctx context.Context, deltas []Delta) error
}

// Recorder aggregates per-asset/property/consumer usage counts in lock-free sharded atomic counters
// and flushes them asynchronously every 60s and on SIGTERM/context cancellation so online request P99
// incurs zero database latency.
type Recorder struct {
	sink          Sink
	flushInterval time.Duration
	now           func() time.Time
	shards        [numShards]usageShard
	distinctCount atomic.Int64
}

// NewRecorder creates a Recorder backed by PostgreSQL oms.asset_usage_daily under tenant RLS.
func NewRecorder(pool *pgxpool.Pool) *Recorder {
	var sink Sink
	if pool != nil {
		sink = &pgSink{pool: pool}
	}
	return NewRecorderWithSink(sink, flushIntervalFromEnv())
}

// NewRecorderWithSink creates a Recorder with a custom Sink and flush interval (useful for tests).
func NewRecorderWithSink(sink Sink, interval time.Duration) *Recorder {
	if interval <= 0 {
		interval = defaultFlushInterval
	}
	r := &Recorder{
		sink:          sink,
		flushInterval: interval,
		now:           func() time.Time { return time.Now().UTC() },
	}
	for i := range r.shards {
		r.shards[i].entries = make(map[UsageKey]*counterEntry)
	}
	return r
}

func flushIntervalFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("ONTO_USAGE_FLUSH_INTERVAL"))
	if raw == "" {
		return defaultFlushInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 100*time.Millisecond {
		return defaultFlushInterval
	}
	return d
}

func shardFor(k UsageKey) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(k.OrgID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.Ontology))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.AssetKind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.AssetName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.PropertyName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(k.ConsumerID))
	return int(h.Sum32() % numShards)
}

func (r *Recorder) record(orgID, ontology, kind, assetName, propName, consumer string, dr, dw, de int64) {
	if r == nil || strings.TrimSpace(ontology) == "" || strings.TrimSpace(assetName) == "" {
		return
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	now := r.now().UTC()
	k := UsageKey{
		OrgID:        orgID,
		Ontology:     ontology,
		UsageDate:    now.Format("2006-01-02"),
		AssetKind:    kind,
		AssetName:    assetName,
		PropertyName: propName,
		ConsumerID:   SanitizeConsumer(consumer),
	}
	sh := &r.shards[shardFor(k)]

	// Fast path: read-lock lookup + lock-free atomic increment.
	sh.mu.RLock()
	e := sh.entries[k]
	sh.mu.RUnlock()
	if e == nil {
		if r.distinctCount.Load() >= maxKeysPerFlush {
			// Collapse overflow keys into an "other" consumer bucket so high-cardinality headers cannot OOM.
			k.ConsumerID = "other"
			sh = &r.shards[shardFor(k)]
		}
		sh.mu.Lock()
		e = sh.entries[k]
		if e == nil {
			if r.distinctCount.Load() < maxKeysPerFlush+256 {
				e = &counterEntry{}
				sh.entries[k] = e
				r.distinctCount.Add(1)
			}
		}
		sh.mu.Unlock()
		if e == nil {
			return
		}
	}
	if dr > 0 {
		e.reads.Add(dr)
	}
	if dw > 0 {
		e.writes.Add(dw)
	}
	if de > 0 {
		e.errors.Add(de)
	}
	ns := now.UnixNano()
	for {
		cur := e.lastSeen.Load()
		if ns <= cur || e.lastSeen.CompareAndSwap(cur, ns) {
			break
		}
	}
}

// RecordRead increments read_count for one semantic asset (and optional property).
func (r *Recorder) RecordRead(orgID, ontology, kind, assetName, propName, consumer string) {
	r.record(orgID, ontology, kind, assetName, propName, consumer, 1, 0, 0)
}

// RecordWrite increments write_count for one semantic asset (and optional property).
func (r *Recorder) RecordWrite(orgID, ontology, kind, assetName, propName, consumer string) {
	r.record(orgID, ontology, kind, assetName, propName, consumer, 0, 1, 0)
}

// RecordError increments error_count for one semantic asset (and optional property).
func (r *Recorder) RecordError(orgID, ontology, kind, assetName, propName, consumer string) {
	r.record(orgID, ontology, kind, assetName, propName, consumer, 0, 0, 1)
}

// RecordObjectRead records a read of an ObjectType along with each touched/selected property.
func (r *Recorder) RecordObjectRead(orgID, ontology string, ot *spec.ObjectType, props []string, consumer string) {
	if r == nil || ot == nil {
		return
	}
	r.RecordRead(orgID, ontology, KindObjectType, ot.APIName, "", consumer)
	seen := map[string]bool{}
	for _, p := range props {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] || ot.Properties[p] == nil {
			continue
		}
		seen[p] = true
		r.RecordRead(orgID, ontology, KindProperty, ot.APIName, p, consumer)
	}
}

// Drain atomically swaps out all buffered counters and returns deterministic sorted deltas.
func (r *Recorder) Drain() []Delta {
	if r == nil {
		return nil
	}
	var out []Delta
	for i := range r.shards {
		sh := &r.shards[i]
		sh.mu.Lock()
		if len(sh.entries) == 0 {
			sh.mu.Unlock()
			continue
		}
		old := sh.entries
		sh.entries = make(map[UsageKey]*counterEntry)
		sh.mu.Unlock()
		for k, e := range old {
			rc := e.reads.Load()
			wc := e.writes.Load()
			ec := e.errors.Load()
			if rc == 0 && wc == 0 && ec == 0 {
				continue
			}
			ts := time.Unix(0, e.lastSeen.Load()).UTC()
			out = append(out, Delta{
				Key:        k,
				ReadCount:  rc,
				WriteCount: wc,
				ErrorCount: ec,
				LastSeenAt: ts,
			})
		}
	}
	r.distinctCount.Store(0)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Key, out[j].Key
		if a.OrgID != b.OrgID {
			return a.OrgID < b.OrgID
		}
		if a.Ontology != b.Ontology {
			return a.Ontology < b.Ontology
		}
		if a.UsageDate != b.UsageDate {
			return a.UsageDate < b.UsageDate
		}
		if a.AssetKind != b.AssetKind {
			return a.AssetKind < b.AssetKind
		}
		if a.AssetName != b.AssetName {
			return a.AssetName < b.AssetName
		}
		if a.PropertyName != b.PropertyName {
			return a.PropertyName < b.PropertyName
		}
		return a.ConsumerID < b.ConsumerID
	})
	return out
}

// Flush drains accumulated usage deltas and writes them to the configured Sink.
// If the sink write fails, the drained counts are re-queued into memory so no telemetry is silently dropped.
func (r *Recorder) Flush(ctx context.Context) error {
	if r == nil || r.sink == nil {
		return nil
	}
	deltas := r.Drain()
	if len(deltas) == 0 {
		return nil
	}
	if err := r.sink.FlushDeltas(ctx, deltas); err != nil {
		// Re-queue failed deltas into the in-memory shards for the next flush tick.
		for _, d := range deltas {
			r.record(d.Key.OrgID, d.Key.Ontology, d.Key.AssetKind, d.Key.AssetName, d.Key.PropertyName, d.Key.ConsumerID,
				d.ReadCount, d.WriteCount, d.ErrorCount)
		}
		return err
	}
	return nil
}

// Run flushes buffered telemetry periodically until ctx is cancelled, then performs a final
// bounded flush (5s) so SIGTERM graceful shutdown persists all in-memory counts cleanly.
func (r *Recorder) Run(ctx context.Context) {
	if r == nil {
		return
	}
	t := time.NewTicker(r.flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := r.Flush(flushCtx); err != nil {
				slog.Warn("usage telemetry shutdown flush failed", "err", err)
			}
			cancel()
			return
		case <-t.C:
			flushCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := r.Flush(flushCtx); err != nil {
				slog.Warn("usage telemetry periodic flush failed", "err", err)
			}
			cancel()
		}
	}
}

type pgSink struct {
	pool *pgxpool.Pool
}

func (s *pgSink) FlushDeltas(ctx context.Context, deltas []Delta) error {
	if s == nil || s.pool == nil || len(deltas) == 0 {
		return nil
	}
	// Group by org_id so each transaction sets app.current_org_id strictly under PG 19 RLS.
	byOrg := map[string][]Delta{}
	var orgs []string
	for _, d := range deltas {
		org := d.Key.OrgID
		if org == "" {
			org = tenant.DefaultOrgID
		}
		if _, ok := byOrg[org]; !ok {
			orgs = append(orgs, org)
		}
		byOrg[org] = append(byOrg[org], d)
	}
	sort.Strings(orgs)

	const upsertSQL = `
INSERT INTO oms.asset_usage_daily
  (org_id, ontology, usage_date, asset_kind, asset_name, property_name, consumer_id, read_count, write_count, error_count, last_seen_at)
VALUES ($1, $2, $3::date, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (org_id, ontology, usage_date, asset_kind, asset_name, property_name, consumer_id) DO UPDATE SET
  read_count   = oms.asset_usage_daily.read_count + EXCLUDED.read_count,
  write_count  = oms.asset_usage_daily.write_count + EXCLUDED.write_count,
  error_count  = oms.asset_usage_daily.error_count + EXCLUDED.error_count,
  last_seen_at = GREATEST(oms.asset_usage_daily.last_seen_at, EXCLUDED.last_seen_at)`

	for _, org := range orgs {
		rows := byOrg[org]
		orgCtx := tenant.WithOrg(ctx, org)
		if err := tenant.WithTx(orgCtx, s.pool, func(tx pgx.Tx) error {
			batch := &pgx.Batch{}
			for _, d := range rows {
				batch.Queue(upsertSQL,
					org, d.Key.Ontology, d.Key.UsageDate, d.Key.AssetKind, d.Key.AssetName,
					d.Key.PropertyName, d.Key.ConsumerID, d.ReadCount, d.WriteCount, d.ErrorCount, d.LastSeenAt,
				)
			}
			br := tx.SendBatch(orgCtx, batch)
			defer br.Close()
			for range rows {
				if _, err := br.Exec(); err != nil {
					return err
				}
			}
			return br.Close()
		}); err != nil {
			return err
		}
	}
	return nil
}
