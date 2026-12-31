// Package ratelimit keeps token buckets: in Redis, shared by every gateway
// replica (decision L2), or in memory for a single replica.
//
// A bucket holds up to perMinute tokens and refills at perMinute a minute.
// Take succeeds when the bucket holds the estimate (or is full, for an
// estimate larger than the bucket); it may drive the bucket below zero, and
// Settle corrects it by the real count, so heavy users pay back their debt
// before their next call.
package ratelimit

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Memory is a bucket store for one process.
type Memory struct {
	now func() time.Time

	mu sync.Mutex
	m  map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

func NewMemory() *Memory { return &Memory{now: time.Now, m: map[string]*bucket{}} }

func (s *Memory) refill(key string, perMinute int64) *bucket {
	now := s.now()
	b := s.m[key]
	if b == nil {
		b = &bucket{tokens: float64(perMinute), at: now}
		s.m[key] = b
	}
	rate := float64(perMinute) / float64(time.Minute)
	b.tokens = math.Min(float64(perMinute), b.tokens+float64(now.Sub(b.at))*rate)
	b.at = now
	return b
}

func (s *Memory) Take(_ context.Context, key string, perMinute, tokens int64) (bool, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.refill(key, perMinute)
	need := math.Min(float64(tokens), float64(perMinute))
	if b.tokens >= need {
		b.tokens -= float64(tokens)
		return true, 0, nil
	}
	rate := float64(perMinute) / float64(time.Minute)
	return false, time.Duration(math.Ceil((need - b.tokens) / rate)), nil
}

func (s *Memory) Settle(_ context.Context, key string, perMinute, delta int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.refill(key, perMinute)
	b.tokens = math.Min(float64(perMinute), b.tokens-float64(delta))
	return nil
}

// Redis is a bucket store shared by every replica. Each operation is one
// script call, atomic on the server, timed by the server's clock.
type Redis struct {
	client redis.UniversalClient
	prefix string
}

// NewRedis connects with a redis:// URL.
func NewRedis(url string) (*Redis, error) {
	opt, err := redis.ParseURL(url)
	if err != nil {
		return nil, err
	}
	opt.DialTimeout = 2 * time.Second
	opt.ReadTimeout = 500 * time.Millisecond
	opt.WriteTimeout = 500 * time.Millisecond
	return &Redis{client: redis.NewClient(opt), prefix: "llmgw:rl:"}, nil
}

func (s *Redis) Ping(ctx context.Context) error { return s.client.Ping(ctx).Err() }
func (s *Redis) Close() error                   { return s.client.Close() }

// ARGV: capacity, tokens, mode ("take" or "settle"). Returns {ok, wait_ms}.
var bucketScript = redis.NewScript(`
local cap = tonumber(ARGV[1])
local n = tonumber(ARGV[2])
local t0 = redis.call('TIME')
local now = tonumber(t0[1]) * 1000 + math.floor(tonumber(t0[2]) / 1000)
local rate = cap / 60000
local v = redis.call('HMGET', KEYS[1], 't', 'ts')
local t = tonumber(v[1])
local ts = tonumber(v[2])
if t == nil or ts == nil then t = cap; ts = now end
t = math.min(cap, t + (now - ts) * rate)
local ok, wait = 1, 0
if ARGV[3] == 'take' then
  local need = math.min(n, cap)
  if t >= need then t = t - n else ok = 0; wait = math.ceil((need - t) / rate) end
else
  t = math.min(cap, t - n)
end
redis.call('HSET', KEYS[1], 't', tostring(t), 'ts', tostring(now))
redis.call('PEXPIRE', KEYS[1], 300000)
return {ok, wait}
`)

func (s *Redis) Take(ctx context.Context, key string, perMinute, tokens int64) (bool, time.Duration, error) {
	res, err := bucketScript.Run(ctx, s.client, []string{s.prefix + key}, perMinute, tokens, "take").Int64Slice()
	if err != nil {
		return false, 0, err
	}
	if len(res) != 2 {
		return false, 0, redis.Nil
	}
	return res[0] == 1, time.Duration(res[1]) * time.Millisecond, nil
}

func (s *Redis) Settle(ctx context.Context, key string, perMinute, delta int64) error {
	return bucketScript.Run(ctx, s.client, []string{s.prefix + key}, perMinute, delta, "settle").Err()
}
