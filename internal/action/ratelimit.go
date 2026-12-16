package action

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
)

// RateLimit is a token bucket: Burst requests at once, refilled at PerMinute.
type RateLimit struct {
	PerMinute float64
	Burst     int
}

// Store persists token-bucket state outside process memory, so a limit is exact across Action
// Service replicas rather than up to len(replicas) times looser. nil keeps Limiter's built-in
// in-memory buckets (the per-replica behaviour described above).
//
// Take consumes need tokens from the bucket named key, creating it full (capacity tokens) if it
// does not exist yet, refilling at ratePerSecond since it was last touched. It returns 0 when
// allowed, otherwise how long to wait. ttl is how long an idle bucket may be kept before it is
// safe to forget (callers pass roughly "time to refill from empty, plus a margin").
type Store interface {
	Take(ctx context.Context, key string, capacity, ratePerSecond, need float64, ttl time.Duration) (wait time.Duration, err error)
}

// Limiter limits action requests per actor and action type. With Store nil, buckets live in
// process memory (per replica: with N replicas behind a load balancer the effective limit is up
// to N times higher). With Store set, every replica shares the same bucket.
type Limiter struct {
	Default RateLimit
	// PerAction overrides Default for specific action types.
	PerAction map[string]RateLimit
	// Agents, when set, replaces Default for AGENT callers (per-action overrides still win).
	Agents *RateLimit
	// MaxKeys bounds memory for the in-memory path; when exceeded, idle buckets are dropped
	// (default 100000). Unused when Store is set.
	MaxKeys int

	// Store, when set, is consulted instead of the in-memory buckets.
	Store Store
	// FailClosed controls what happens when Store returns an error: false (default) allows the
	// request through (an unreachable Redis/PostgreSQL should not take the Action Service down
	// with it); true denies it. Either way the failure is counted in
	// onto_ratelimit_store_errors_total.
	FailClosed bool
	// StoreName labels that metric ("redis" | "postgres"); defaults to "store".
	StoreName string
	// StoreFailWait is the wait reported to the caller when FailClosed and Store errors
	// (default 1s).
	StoreFailWait time.Duration

	now     func() time.Time
	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func (l *Limiter) limitFor(actor Actor, actionType string) RateLimit {
	if rl, ok := l.PerAction[actionType]; ok {
		return rl
	}
	if actor.Kind == ActorAgent && l.Agents != nil {
		return *l.Agents
	}
	return l.Default
}

// Allow takes n tokens for (actor, actionType) using the in-memory buckets. It returns 0 when
// allowed, otherwise how long to wait before n tokens are available. A limit with PerMinute <= 0
// is unlimited. Equivalent to AllowContext(context.Background(), ...) when Store is nil; kept
// for callers (and tests) that have no context and never set Store.
func (l *Limiter) Allow(actor Actor, actionType string, n int) time.Duration {
	return l.AllowContext(context.Background(), actor, actionType, n)
}

// AllowContext is Allow, but consults Store when one is set (see Limiter.Store).
func (l *Limiter) AllowContext(ctx context.Context, actor Actor, actionType string, n int) time.Duration {
	if l == nil {
		return 0
	}
	rl := l.limitFor(actor, actionType)
	if rl.PerMinute <= 0 {
		return 0
	}
	burst := float64(rl.Burst)
	if burst < 1 {
		burst = math.Max(1, math.Ceil(rl.PerMinute/60))
	}
	need := float64(n)
	if need > burst {
		need = burst // a batch larger than the burst may still run once the bucket is full
	}
	rate := rl.PerMinute / 60 // tokens per second
	key := actor.ID + "\x00" + actionType
	if ont := omsclient.OntologyFromContext(ctx); ont != "" {
		key = ont + "\x00" + key
	}

	var wait time.Duration
	if l.Store != nil {
		ttl := time.Duration(burst/rate*float64(time.Second)) + time.Minute
		w, err := l.Store.Take(ctx, key, burst, rate, need, ttl)
		if err != nil {
			storeName := l.StoreName
			if storeName == "" {
				storeName = "store"
			}
			if l.FailClosed {
				metrics.CountRateLimitStoreError(storeName, "fail_closed")
				wait = l.StoreFailWait
				if wait <= 0 {
					wait = time.Second
				}
			} else {
				metrics.CountRateLimitStoreError(storeName, "fail_open")
				wait = 0
			}
		} else {
			wait = w
		}
	} else {
		wait = l.allowMemory(key, burst, rate, need)
	}
	if wait > 0 {
		metrics.CountRateLimited(actionType)
	}
	return wait
}

// allowMemory is the original in-memory token bucket, used when Store is nil.
func (l *Limiter) allowMemory(key string, burst, rate, need float64) time.Duration {
	now := time.Now
	if l.now != nil {
		now = l.now
	}
	t := now()

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]*bucket{}
	}
	b := l.buckets[key]
	if b == nil {
		l.evict(t, burst, rate)
		b = &bucket{tokens: burst, last: t}
		l.buckets[key] = b
	}
	b.tokens = math.Min(burst, b.tokens+t.Sub(b.last).Seconds()*rate)
	b.last = t
	if b.tokens >= need {
		b.tokens -= need
		return 0
	}
	return time.Duration((need - b.tokens) / rate * float64(time.Second))
}

// evict drops buckets that have refilled completely (indistinguishable from new ones).
func (l *Limiter) evict(t time.Time, burst, rate float64) {
	max := l.MaxKeys
	if max <= 0 {
		max = 100000
	}
	if len(l.buckets) < max {
		return
	}
	for k, b := range l.buckets {
		if b.tokens+t.Sub(b.last).Seconds()*rate >= burst {
			delete(l.buckets, k)
		}
	}
}

// RateLimited is the 429 returned when a limit is exceeded.
func RateLimited(w http.ResponseWriter, wait time.Duration) *apperr.Error {
	secs := int(math.Ceil(wait.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	return apperr.New(http.StatusTooManyRequests, "RATE_LIMITED", "too many requests; retry in %ds", secs).
		WithDetails(map[string]any{"retryAfterSeconds": secs})
}

// ParseRateLimit parses "<perMinute>[/<burst>]", e.g. "60/10". An empty string means unlimited.
func ParseRateLimit(s string) (RateLimit, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return RateLimit{}, nil
	}
	rate, burst, _ := strings.Cut(s, "/")
	pm, err := strconv.ParseFloat(rate, 64)
	if err != nil || pm < 0 {
		return RateLimit{}, fmt.Errorf("invalid rate limit %q: want <perMinute>[/<burst>]", s)
	}
	rl := RateLimit{PerMinute: pm}
	if burst != "" {
		if rl.Burst, err = strconv.Atoi(burst); err != nil || rl.Burst < 1 {
			return RateLimit{}, fmt.Errorf("invalid burst in rate limit %q", s)
		}
	}
	return rl, nil
}

// ParseActionRateLimits parses "actionA=60/10,actionB=5".
func ParseActionRateLimits(s string) (map[string]RateLimit, error) {
	out := map[string]RateLimit{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		name, spec, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("invalid per-action rate limit %q: want <action>=<perMinute>[/<burst>]", part)
		}
		rl, err := ParseRateLimit(spec)
		if err != nil {
			return nil, err
		}
		out[strings.TrimSpace(name)] = rl
	}
	return out, nil
}
