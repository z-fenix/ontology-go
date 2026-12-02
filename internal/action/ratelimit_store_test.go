package action

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// fakeStore lets Limiter tests control exactly what Store.Take returns.
type fakeStore struct {
	wait time.Duration
	err  error
	// calls records every (key, capacity, rate, need) tuple passed to Take.
	calls []fakeStoreCall
}

type fakeStoreCall struct {
	key      string
	capacity float64
	rate     float64
	need     float64
}

func (f *fakeStore) Take(_ context.Context, key string, capacity, rate, need float64, _ time.Duration) (time.Duration, error) {
	f.calls = append(f.calls, fakeStoreCall{key, capacity, rate, need})
	return f.wait, f.err
}

func TestLimiterUsesStoreWhenSet(t *testing.T) {
	fs := &fakeStore{wait: 2 * time.Second}
	l := &Limiter{Default: RateLimit{PerMinute: 60, Burst: 10}, Store: fs}
	wait := l.AllowContext(context.Background(), Actor{ID: "alice"}, "assignWorkOrder", 3)
	if wait != 2*time.Second {
		t.Fatalf("wait = %v", wait)
	}
	if len(fs.calls) != 1 {
		t.Fatalf("calls = %d", len(fs.calls))
	}
	c := fs.calls[0]
	if c.key != "alice\x00assignWorkOrder" || c.capacity != 10 || c.rate != 1 || c.need != 3 {
		t.Errorf("call = %+v", c)
	}
}

func TestLimiterStoreErrorFailOpenByDefault(t *testing.T) {
	fs := &fakeStore{err: errors.New("redis down")}
	l := &Limiter{Default: RateLimit{PerMinute: 60}, Store: fs}
	if wait := l.AllowContext(context.Background(), Actor{ID: "a"}, "x", 1); wait != 0 {
		t.Errorf("fail-open must allow the request, got wait %v", wait)
	}
}

func TestLimiterStoreErrorFailClosed(t *testing.T) {
	fs := &fakeStore{err: errors.New("redis down")}
	l := &Limiter{Default: RateLimit{PerMinute: 60}, Store: fs, FailClosed: true}
	if wait := l.AllowContext(context.Background(), Actor{ID: "a"}, "x", 1); wait <= 0 {
		t.Errorf("fail-closed must deny the request, got wait %v", wait)
	}
	l.StoreFailWait = 5 * time.Second
	if wait := l.AllowContext(context.Background(), Actor{ID: "a"}, "x", 1); wait != 5*time.Second {
		t.Errorf("wait = %v, want the configured StoreFailWait", wait)
	}
}

func TestLimiterUnlimitedSkipsStore(t *testing.T) {
	fs := &fakeStore{err: errors.New("must not be called")}
	l := &Limiter{Store: fs} // Default.PerMinute == 0: unlimited
	if wait := l.AllowContext(context.Background(), Actor{ID: "a"}, "x", 1); wait != 0 {
		t.Errorf("wait = %v", wait)
	}
	if len(fs.calls) != 0 {
		t.Error("an unlimited action type must never reach the store")
	}
}

func newMiniredis(t *testing.T) *redis.Client {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	return redis.NewClient(&redis.Options{Addr: mr.Addr()})
}

func TestRedisStoreTokenBucket(t *testing.T) {
	client := newMiniredis(t)
	s := &RedisStore{Client: client}
	ctx := context.Background()
	// capacity 5, rate 1/s: five requests of 1 token succeed immediately, the sixth must wait.
	for i := 0; i < 5; i++ {
		if wait, err := s.Take(ctx, "k", 5, 1, 1, time.Minute); err != nil || wait != 0 {
			t.Fatalf("request %d: wait=%v err=%v", i, wait, err)
		}
	}
	wait, err := s.Take(ctx, "k", 5, 1, 1, time.Minute)
	if err != nil || wait <= 0 || wait > time.Second+100*time.Millisecond {
		t.Fatalf("sixth request: wait=%v err=%v", wait, err)
	}
}

func TestRedisStoreRefillsOverTime(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	s := &RedisStore{Client: client}
	ctx := context.Background()
	if wait, err := s.Take(ctx, "k2", 2, 10, 2, time.Minute); err != nil || wait != 0 {
		t.Fatalf("drain: wait=%v err=%v", wait, err)
	}
	if wait, err := s.Take(ctx, "k2", 2, 10, 1, time.Minute); err != nil || wait <= 0 {
		t.Fatalf("immediately empty: wait=%v err=%v", wait, err)
	}
	mr.FastForward(200 * time.Millisecond) // 10 tokens/sec * 0.2s = 2 tokens refilled
	if wait, err := s.Take(ctx, "k2", 2, 10, 1, time.Minute); err != nil || wait != 0 {
		t.Fatalf("after refill: wait=%v err=%v", wait, err)
	}
}

func TestRedisStoreKeysAreIndependent(t *testing.T) {
	client := newMiniredis(t)
	s := &RedisStore{Client: client}
	ctx := context.Background()
	if wait, err := s.Take(ctx, "a", 1, 1, 1, time.Minute); err != nil || wait != 0 {
		t.Fatalf("a: wait=%v err=%v", wait, err)
	}
	if wait, err := s.Take(ctx, "b", 1, 1, 1, time.Minute); err != nil || wait != 0 {
		t.Fatalf("b must be independent of a: wait=%v err=%v", wait, err)
	}
}

func TestRedisStoreUnreachable(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond})
	s := &RedisStore{Client: client}
	if _, err := s.Take(context.Background(), "k", 1, 1, 1, time.Minute); err == nil {
		t.Error("an unreachable Redis must return an error")
	}
}
