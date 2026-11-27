package router

import (
	"context"
	"time"
)

// ProviderAttempt describes one provider call or circuit-breaker skip.
// Stream timing ends when the upstream stream opens and sends its first chunk.
type ProviderAttempt struct {
	Provider   string
	Model      string
	Start      time.Time
	Duration   time.Duration
	Retry      int
	Fallback   bool
	Stream     bool
	Status     string
	StatusCode int
}

type providerAttemptObserverKey struct{}

// WithProviderAttemptObserver reports attempts for chat calls made with ctx.
func WithProviderAttemptObserver(ctx context.Context, observe func(ProviderAttempt)) context.Context {
	return context.WithValue(ctx, providerAttemptObserverKey{}, observe)
}
