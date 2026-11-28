package router

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
)

func TestFailoverTimeoutCoversAllAttempts(t *testing.T) {
	for _, path := range []string{"chat", "native stream", "buffered stream"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				registry := provider.NewRegistry()
				for _, name := range []string{"primary", "backup"} {
					var upstream provider.Provider = &blockingProvider{name: name, model: "m"}
					switch path {
					case "native stream":
						upstream = &scriptedStreamer{name: name, model: "m", firstDelay: time.Hour, chunks: 1}
					case "buffered stream":
						// Retain just the non-streaming provider methods.
						upstream = struct{ provider.Provider }{upstream}
					}
					registry.Register(upstream)
				}
				breaker := NewCircuitBreaker(1, time.Hour)
				r := New(registry)
				r.SetCircuitBreaker(breaker)
				r.SetRoute("m", Route{
					Provider: "primary", Fallbacks: []string{"backup"},
					Timeout: "1s", FailoverTimeout: "1500ms",
				})
				start := time.Now()
				req := provider.ChatRequest{Model: "m"}
				var err error
				if path == "chat" {
					_, _, err = r.Execute(context.Background(), req, "")
				} else {
					_, _, err = r.ExecuteStream(context.Background(), req, "")
				}
				if !errors.Is(err, ErrFailoverTimeout) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("route returned %v, want failover deadline", err)
				}
				if elapsed := time.Since(start); elapsed != 1500*time.Millisecond {
					t.Fatalf("elapsed = %s, want 1.5s across both providers", elapsed)
				}
				if breaker.Available("primary") || !breaker.Available("backup") {
					t.Fatal("per-attempt timeout should open the primary circuit and the shared deadline should leave the backup circuit closed")
				}
			})
		})
	}
}

func TestFailoverTimeoutSkipsRetryDelayThatCannotFit(t *testing.T) {
	for _, stream := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			registry := provider.NewRegistry()
			calls := 0
			registry.Register(&fakeProvider{
				name: "primary", model: "m", calls: &calls,
				err: &provider.UpstreamError{StatusCode: 429, RetryAfter: 2 * time.Second},
			})
			registry.Register(&fakeProvider{name: "backup", model: "m"})
			r := New(registry)
			r.SetRoute("m", Route{
				Provider: "primary", Fallbacks: []string{"backup"},
				FailoverTimeout: "1s", MaxRetries: 2,
			})
			req := provider.ChatRequest{Model: "m"}
			var meta provider.ProviderMeta
			var err error
			if stream {
				var chunks <-chan provider.ChatResponseChunk
				chunks, meta, err = r.ExecuteStream(context.Background(), req, "")
				if err == nil {
					_, err = collect(t, chunks)
				}
			} else {
				_, meta, err = r.Execute(context.Background(), req, "")
			}
			if err != nil || meta.Provider != "backup" || !meta.Fallback || calls != 1 {
				t.Fatalf("stream=%v: provider=%q fallback=%v calls=%d error=%v, want one primary attempt and successful backup", stream, meta.Provider, meta.Fallback, calls, err)
			}
		})
	}
}

func TestFailoverTimeoutLeavesEstablishedStreamOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := provider.NewRegistry()
		registry.Register(&scriptedStreamer{name: "primary", model: "m", firstDelay: 100 * time.Millisecond, delay: time.Second, chunks: 3})
		r := New(registry)
		r.SetRoute("m", Route{Provider: "primary", Timeout: "2s", FailoverTimeout: "1s"})
		chunks, _, err := r.ExecuteStream(context.Background(), provider.ChatRequest{Model: "m"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if count, err := collect(t, chunks); count != 3 || err != nil {
			t.Fatalf("received %d chunks with error %v, want all three chunks", count, err)
		}
	})
}

func TestFailoverTimeoutPreservesEarlierCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := provider.NewRegistry()
		registry.Register(&blockingProvider{name: "primary", model: "m"})
		r := New(registry)
		r.SetRoute("m", Route{Provider: "primary", FailoverTimeout: "1m"})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _, err := r.ExecuteStream(ctx, provider.ChatRequest{Model: "m"}, "")
		if err != context.DeadlineExceeded {
			t.Fatalf("error = %v, want caller deadline", err)
		}
	})
}
