package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestNewRedisRateLimitBackendRejectsInvalidURL(t *testing.T) {
	if _, err := NewRedisRateLimitBackend(":// bad", ""); err == nil {
		t.Fatal("NewRedisRateLimitBackend() error = nil, want invalid URL error")
	}
}

type redisQuotaHook struct {
	process redis.ProcessHook
}

func (hook redisQuotaHook) DialHook(next redis.DialHook) redis.DialHook     { return next }
func (hook redisQuotaHook) ProcessHook(redis.ProcessHook) redis.ProcessHook { return hook.process }
func (hook redisQuotaHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRedisRateLimitHeadersUseWindowBoundary(t *testing.T) {
	backend, err := NewRedisRateLimitBackend("redis://127.0.0.1:6379/0", "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	var now, resultTime time.Time
	backend.now = func() time.Time { return now }
	var key string
	counts := make(map[string]int64)
	backend.client.AddHook(redisQuotaHook{process: func(_ context.Context, command redis.Cmder) error {
		args := command.Args()
		want := []any{"evalsha", backend.script.Hash(), 1, key, int64(10000)}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("Redis command = %v, want %v", args, want)
		}
		counts[key]++
		command.(*redis.Cmd).SetVal(counts[key])
		now = resultTime
		return nil
	}})
	handler := NewRateLimiterWithBackend(2, 10*time.Second, backend, false).Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, step := range []struct {
		startMillis, resultMillis int64
		window                    string
		limit, remaining          int
		status                    int
		reset, retry              string
	}{
		{18600, 18600, "1", 2, 1, http.StatusNoContent, "1.4s", ""},
		{19750, 19750, "1", 1, 0, http.StatusTooManyRequests, "250ms", "1"},
		{19900, 20050, "1", 1, 0, http.StatusTooManyRequests, "0s", "0"},
		{20050, 20050, "2", 2, 1, http.StatusNoContent, "9.95s", ""},
	} {
		now = time.UnixMilli(step.startMillis)
		resultTime = time.UnixMilli(step.resultMillis)
		key = "test:" + step.window + ":key"
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("X-Omniswitch-Key-Id", "key")
		req.Header.Set("X-Omniswitch-Rate-Limit", strconv.Itoa(step.limit))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != step.status {
			t.Fatalf("at %dms: status = %d, want %d", step.startMillis, recorder.Code, step.status)
		}
		for header, want := range map[string]string{
			rateLimitRequestsHeader:  strconv.Itoa(step.limit),
			rateLimitRemainingHeader: strconv.Itoa(step.remaining),
			rateLimitResetHeader:     step.reset,
			"Retry-After":            step.retry,
		} {
			if got := recorder.Header().Get(header); got != want {
				t.Errorf("at %dms: %s = %q, want %q", step.startMillis, header, got, want)
			}
		}
	}
}
