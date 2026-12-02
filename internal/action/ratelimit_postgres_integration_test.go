//go:build integration

package action

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func ratelimitPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE ratelimit.bucket`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestIntegrationPGRateLimitStore(t *testing.T) {
	pool := ratelimitPool(t)
	s := &PGRateLimitStore{Pool: pool}
	ctx := context.Background()

	// capacity 3, rate 1/s: three requests of one token succeed, the fourth must wait.
	for i := 0; i < 3; i++ {
		if wait, err := s.Take(ctx, "k1", 3, 1, 1, time.Minute); err != nil || wait != 0 {
			t.Fatalf("request %d: wait=%v err=%v", i, wait, err)
		}
	}
	wait, err := s.Take(ctx, "k1", 3, 1, 1, time.Minute)
	if err != nil || wait <= 0 || wait > 2*time.Second {
		t.Fatalf("fourth request: wait=%v err=%v", wait, err)
	}

	// a different key starts with its own full bucket
	if wait, err := s.Take(ctx, "k2", 3, 1, 1, time.Minute); err != nil || wait != 0 {
		t.Fatalf("k2: wait=%v err=%v", wait, err)
	}
}

func TestIntegrationPGRateLimitStoreConcurrent(t *testing.T) {
	pool := ratelimitPool(t)
	s := &PGRateLimitStore{Pool: pool}
	ctx := context.Background()
	// Seed the bucket first so every goroutine sees an existing row (the bucket-creation race
	// documented on PGRateLimitStore only affects the very first request to a brand new key).
	if _, err := s.Take(ctx, "concurrent", 100, 1, 100, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(ctx, "concurrent", 100, 1, 0, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ratelimit.bucket SET tokens = 10 WHERE key = $1`, "concurrent"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	allowed := make([]bool, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			wait, err := s.Take(ctx, "concurrent", 100, 1, 1, time.Minute)
			if err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			allowed[i] = wait == 0
		}(i)
	}
	wg.Wait()
	var n int
	for _, a := range allowed {
		if a {
			n++
		}
	}
	if n != 10 {
		t.Errorf("allowed = %d of 20 concurrent requests against 10 tokens, want exactly 10", n)
	}
}
