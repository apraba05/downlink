package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Redis token-bucket rate limiter, one bucket per backend key.
// TryTake returns true if a token was consumed.

// Atomic take: refill, then consume `requested` tokens if available.
const tokenBucketTakeLua = `
local key = KEYS[1]
local capacity = tonumber(ARGV[1])
local refill_per_ms = tonumber(ARGV[2])
local now_ms = tonumber(ARGV[3])
local requested = tonumber(ARGV[4])

local data = redis.call('HMGET', key, 'tokens', 'ts')
local tokens = tonumber(data[1])
local ts = tonumber(data[2])

if tokens == nil then
  tokens = capacity
  ts = now_ms
end

local elapsed = math.max(0, now_ms - ts)
tokens = math.min(capacity, tokens + elapsed * refill_per_ms)

local allowed = 0
if tokens >= requested then
  tokens = tokens - requested
  allowed = 1
end

redis.call('HMSET', key, 'tokens', tokens, 'ts', now_ms)
redis.call('PEXPIRE', key, 60000)
return allowed
`

// Refund a previously taken token (used when a raced backend loses).
const tokenBucketRefundLua = `
local key = KEYS[1]
local capacity = tonumber(ARGV[1])
local now_ms = tonumber(ARGV[2])
local amount = tonumber(ARGV[3])

local data = redis.call('HMGET', key, 'tokens', 'ts')
local tokens = tonumber(data[1])
if tokens == nil then
  tokens = capacity
end
tokens = math.min(capacity, tokens + amount)
redis.call('HMSET', key, 'tokens', tokens, 'ts', now_ms)
redis.call('PEXPIRE', key, 60000)
return tokens
`

type RateLimiter struct {
	rdb      *redis.Client
	capacity float64
	refillHz float64 // tokens per second
}

func NewRateLimiter(rdb *redis.Client, capacity int, refillPerSec float64) *RateLimiter {
	return &RateLimiter{
		rdb:      rdb,
		capacity: float64(capacity),
		refillHz: refillPerSec,
	}
}

func (l *RateLimiter) TryTake(ctx context.Context, backendName string) (bool, error) {
	key := "rl:" + backendName
	nowMs := float64(time.Now().UnixMilli())
	refillPerMs := l.refillHz / 1000.0

	res, err := l.rdb.Eval(ctx, tokenBucketTakeLua, []string{key},
		l.capacity, refillPerMs, nowMs, 1,
	).Result()
	if err != nil {
		return false, fmt.Errorf("rate limit redis: %w", err)
	}
	return redisInt(res) == 1, nil
}

func (l *RateLimiter) Refund(ctx context.Context, backendName string) error {
	key := "rl:" + backendName
	nowMs := float64(time.Now().UnixMilli())
	_, err := l.rdb.Eval(ctx, tokenBucketRefundLua, []string{key},
		l.capacity, nowMs, 1,
	).Result()
	if err != nil {
		return fmt.Errorf("rate limit refund: %w", err)
	}
	return nil
}

func redisInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	default:
		parsed, _ := strconv.ParseInt(fmt.Sprint(n), 10, 64)
		return parsed
	}
}
