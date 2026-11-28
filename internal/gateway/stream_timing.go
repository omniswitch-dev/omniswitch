package gateway

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
)

// streamChunkSender times the first assistant text or tool call after it has
// been written through the response writer and flushed. Guardrail buffering
// and protocol translation therefore contribute to the measured duration.
func (h *Handler) streamChunkSender(w http.ResponseWriter, flusher http.Flusher, ctx context.Context, started time.Time, providerName string) func(provider.ChatResponseChunk) error {
	recorded := false
	return func(chunk provider.ChatResponseChunk) error {
		if err := writeSSE(w, chunk); err != nil {
			return err
		}
		flusher.Flush()
		if !recorded && streamChunkHasContent(chunk) {
			recorded = true
			elapsed := time.Since(started)
			h.streamFirstContent.Load().Observe(elapsed)
			recordTraceSpan(ctx, "stream_first_content", providerName, "ok", started, nil)
			oteltrace.SpanFromContext(ctx).SetAttributes(attribute.Float64("omniswitch.stream.time_to_first_content_seconds", elapsed.Seconds()))
		}
		return nil
	}
}

func streamChunkHasContent(chunk provider.ChatResponseChunk) bool {
	for _, choice := range chunk.Choices {
		if choice.Delta.Text() != "" || len(choice.Delta.ToolCalls) > 0 {
			return true
		}
	}
	return false
}
