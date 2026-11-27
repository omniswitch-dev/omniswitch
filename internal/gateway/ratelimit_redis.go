package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisRateLimitBackend coordinates a fixed-window request quota across
// gateway replicas. The Lua script creates the window and increments its
// counter atomically, so concurrent replicas cannot over-admit a request.
type RedisRateLimitBackend struct {
	client *redis.Client
	prefix string
	script *redis.Script
	now    func() time.Time
}

func NewRedisRateLimitBackend(redisURL, prefix string) (*RedisRateLimitBackend, error) {
	options, err := redis.ParseURL(strings.TrimSpace(redisURL))
	if err != nil {
		return nil, fmt.Errorf("parse Redis URL: %w", err)
	}
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		prefix = "omniswitch:ratelimit"
	}
	return &RedisRateLimitBackend{
		client: redis.NewClient(options),
		prefix: prefix,
		now:    time.Now,
		script: redis.NewScript(`
local count = redis.call('INCR', KEYS[1])
if count == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return count`),
	}, nil
}

func (backend *RedisRateLimitBackend) Allow(ctx context.Context, key string, limit int, interval time.Duration) (bool, time.Duration, error) {
	decision, err := backend.rateLimitDecision(ctx, key, limit, interval)
	return decision.allowed, decision.resetAfter, err
}

func (backend *RedisRateLimitBackend) rateLimitDecision(ctx context.Context, key string, limit int, interval time.Duration) (rateLimitDecision, error) {
	if limit <= 0 || interval <= 0 {
		return rateLimitDecision{allowed: true}, nil
	}
	intervalMilliseconds := max(int64(1), interval.Milliseconds())
	window := backend.now().UnixMilli() / intervalMilliseconds
	redisKey := fmt.Sprintf("%s:%d:%s", backend.prefix, window, key)
	count, err := backend.script.Run(ctx, backend.client, []string{redisKey}, intervalMilliseconds).Int64()
	if err != nil {
		return rateLimitDecision{}, fmt.Errorf("run Redis rate-limit script: %w", err)
	}
	if count <= 0 {
		return rateLimitDecision{}, fmt.Errorf("invalid Redis rate-limit script result")
	}
	// Redis TTL only controls cleanup. The next request is counted against a
	// fresh key at the wall-clock boundary, even if the old key still exists.
	resetAt := time.UnixMilli((window + 1) * intervalMilliseconds)
	resetAfter := max(0, resetAt.Sub(backend.now()))
	decision := rateLimitDecision{
		allowed:    count <= int64(limit),
		remaining:  int(max(0, int64(limit)-count)),
		resetAfter: resetAfter,
	}
	if !decision.allowed {
		decision.retryAfter = resetAfter
	}
	return decision, nil
}

// Ping verifies that Redis is reachable before the gateway starts serving
// requests. This avoids a healthy-looking process that rejects every request
// in fail-closed mode after its first live call.
func (backend *RedisRateLimitBackend) Ping(ctx context.Context) error {
	if err := backend.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("ping Redis: %w", err)
	}
	return nil
}

func (backend *RedisRateLimitBackend) Close() error {
	return backend.client.Close()
}
