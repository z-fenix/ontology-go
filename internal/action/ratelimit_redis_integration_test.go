//go:build integration

package action

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// TestIntegrationRedisRateLimitStore runs RedisStore against a real Redis (ONTO_TEST_REDIS_ADDR,
// e.g. localhost:6379 from the CI "redis" service, or localhost:6380 from
// `docker compose --profile ratelimit up -d` locally), as a cross-check on the miniredis unit
// tests in ratelimit_store_test.go: the Lua script runs unmodified either way, so this mainly
// guards against a miniredis Lua-compatibility gap hiding a real-Redis bug.
func TestIntegrationRedisRateLimitStore(t *testing.T) {
	addr := os.Getenv("ONTO_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("ONTO_TEST_REDIS_ADDR not set")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("ping %s: %v", addr, err)
	}
	s := &RedisStore{Client: client, Prefix: "onto:ratelimit:it:"}
	t.Cleanup(func() {
		keys, _ := client.Keys(context.Background(), "onto:ratelimit:it:*").Result()
		if len(keys) > 0 {
			client.Del(context.Background(), keys...)
		}
	})
	ctx := context.Background()

	for i := 0; i < 4; i++ {
		if wait, err := s.Take(ctx, "it-k1", 4, 1, 1, time.Minute); err != nil || wait != 0 {
			t.Fatalf("request %d: wait=%v err=%v", i, wait, err)
		}
	}
	if wait, err := s.Take(ctx, "it-k1", 4, 1, 1, time.Minute); err != nil || wait <= 0 {
		t.Fatalf("fifth request: wait=%v err=%v", wait, err)
	}

	// The two Action Service replicas sharing this store both see the same bucket.
	secondClient := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { _ = secondClient.Close() })
	other := &RedisStore{Client: secondClient, Prefix: "onto:ratelimit:it:"}
	if wait, err := other.Take(ctx, "it-k1", 4, 1, 1, time.Minute); err != nil || wait <= 0 {
		t.Fatalf("second client must see the first client's consumption: wait=%v err=%v", wait, err)
	}
}
