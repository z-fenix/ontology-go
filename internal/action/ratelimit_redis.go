package action

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// takeScript refills a bucket since it was last touched and, if enough tokens are available,
// consumes need from it; otherwise it leaves the bucket at its refilled (but unconsumed) level
// and reports how long to wait. Refill-then-maybe-consume happens inside Redis, so concurrent
// callers across every Action Service replica see one consistent bucket.
//
// KEYS[1] = bucket key (a Redis hash with fields "tokens" and "ts")
// ARGV[1] = capacity, ARGV[2] = tokens/second, ARGV[3] = requested tokens
// ARGV[4] = TTL in seconds, ARGV[5] = now (Unix seconds, may have a fractional part)
//
// Returns the wait in seconds as a string (Lua numbers returned to Redis are truncated to
// integers; a string round-trips the fractional part — see redis-doc's Lua scripting guide).
var takeScript = redis.NewScript(`
local capacity = tonumber(ARGV[1])
local rate = tonumber(ARGV[2])
local need = tonumber(ARGV[3])
local ttl = tonumber(ARGV[4])
local now = tonumber(ARGV[5])
local data = redis.call("HMGET", KEYS[1], "tokens", "ts")
local tokens = tonumber(data[1])
local ts = tonumber(data[2])
if tokens == nil then
	tokens = capacity
	ts = now
end
local elapsed = now - ts
if elapsed < 0 then
	elapsed = 0
end
tokens = math.min(capacity, tokens + elapsed * rate)
local wait = 0
if tokens >= need then
	tokens = tokens - need
else
	wait = (need - tokens) / rate
end
redis.call("HSET", KEYS[1], "tokens", tostring(tokens), "ts", tostring(now))
redis.call("EXPIRE", KEYS[1], ttl)
return tostring(wait)
`)

// RedisStore implements Store on top of Redis (or anything that speaks the Redis protocol,
// including miniredis in tests), using takeScript for an atomic refill-and-consume.
type RedisStore struct {
	// Client is anything redis.Script.Run accepts: *redis.Client, *redis.ClusterClient, or a
	// *redis.Client pointed at a miniredis instance in tests.
	Client redis.Scripter
	// Prefix is prepended to every key (default "onto:ratelimit:").
	Prefix string
}

func (s *RedisStore) prefix() string {
	if s.Prefix != "" {
		return s.Prefix
	}
	return "onto:ratelimit:"
}

// Take implements Store.
func (s *RedisStore) Take(ctx context.Context, key string, capacity, ratePerSecond, need float64, ttl time.Duration) (time.Duration, error) {
	ttlSecs := int(ttl.Seconds())
	if ttlSecs < 1 {
		ttlSecs = 1
	}
	now := float64(time.Now().UnixNano()) / float64(time.Second)
	res, err := takeScript.Run(ctx, s.Client, []string{s.prefix() + key},
		strconv.FormatFloat(capacity, 'f', -1, 64),
		strconv.FormatFloat(ratePerSecond, 'f', -1, 64),
		strconv.FormatFloat(need, 'f', -1, 64),
		ttlSecs,
		strconv.FormatFloat(now, 'f', -1, 64),
	).Result()
	if err != nil {
		return 0, fmt.Errorf("redis rate limit: %w", err)
	}
	str, ok := res.(string)
	if !ok {
		return 0, fmt.Errorf("redis rate limit: unexpected script result %T", res)
	}
	waitSecs, err := strconv.ParseFloat(str, 64)
	if err != nil {
		return 0, fmt.Errorf("redis rate limit: parse wait %q: %w", str, err)
	}
	if waitSecs <= 0 {
		return 0, nil
	}
	return time.Duration(waitSecs * float64(time.Second)), nil
}
