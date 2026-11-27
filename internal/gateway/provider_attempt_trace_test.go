package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
	"github.com/omniswitch-dev/omniswitch/internal/router"
	"github.com/omniswitch-dev/omniswitch/internal/store"
)

type attemptTraceProvider struct {
	gatewayProvider
	err error
}

func (p attemptTraceProvider) ChatCompletion(ctx context.Context, req provider.ChatRequest) (provider.ChatResponse, provider.ProviderMeta, error) {
	if p.err != nil {
		return provider.ChatResponse{}, provider.ProviderMeta{}, p.err
	}
	return p.gatewayProvider.ChatCompletion(ctx, req)
}

func (p attemptTraceProvider) ChatCompletionStream(ctx context.Context, req provider.ChatRequest) (<-chan provider.ChatResponseChunk, provider.ProviderMeta, error) {
	resp, meta, err := p.ChatCompletion(ctx, req)
	if err != nil {
		return nil, meta, err
	}
	return provider.StreamFromResponse(ctx, resp), meta, nil
}

func TestProviderAttemptsAreRecordedInTrace(t *testing.T) {
	const upstreamBody = "private upstream response"
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			st := newGatewayTestStore(t)
			registry := provider.NewRegistry()
			registry.Register(attemptTraceProvider{
				gatewayProvider: gatewayProvider{name: "primary", model: "requested"},
				err:             &provider.UpstreamError{StatusCode: http.StatusTooManyRequests, Body: upstreamBody},
			})
			registry.Register(attemptTraceProvider{gatewayProvider: gatewayProvider{name: "backup", model: "fallback-model", content: "backup response"}})
			rt := router.New(registry)
			rt.SetRoute("requested", router.Route{
				Provider:        "primary",
				FallbackTargets: []router.FallbackTarget{{Provider: "backup", Model: "fallback-model"}},
				MaxRetries:      1,
				RetryBackoff:    "1ns",
			})
			rt.SetCircuitBreaker(router.NewCircuitBreaker(2, time.Minute))
			h := New(registry, rt, st, nil)
			request := func(traceID string) []store.TraceSpan {
				t.Helper()
				body := fmt.Sprintf(`{"model":"requested","stream":%t,"messages":[{"role":"user","content":%q}]}`, stream, traceID)
				rec := doRequest(h.ChatCompletions, "/v1/chat/completions", body, map[string]string{
					"x-omniswitch-trace-id": traceID,
					"x-omniswitch-metadata": `{"team":"infra","_spans":[{"name":"client-injected"}]}`,
				})
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "backup response") {
					t.Fatalf("chat = %d %s, want backup response", rec.Code, rec.Body)
				}
				trace, err := st.GetTrace(context.Background(), traceID, "")
				if err != nil || len(trace.Logs) != 1 {
					t.Fatalf("GetTrace() = %+v, %v, want one log", trace, err)
				}
				var metadata struct {
					Team  string            `json:"team"`
					Spans []store.TraceSpan `json:"_spans"`
				}
				raw := trace.Logs[0].Metadata
				if err := json.Unmarshal([]byte(raw), &metadata); err != nil || metadata.Team != "infra" {
					t.Fatalf("metadata = %s, %v", raw, err)
				}
				if strings.Contains(raw, upstreamBody) || strings.Contains(raw, "client-injected") {
					t.Fatalf("trace metadata includes raw provider error or a client-injected span: %s", raw)
				}
				var attempts []store.TraceSpan
				for _, span := range metadata.Spans {
					if span.Name == "provider_attempt" {
						attempts = append(attempts, span)
					}
				}
				return attempts
			}
			check := func(traceID string, statuses []string) {
				t.Helper()
				attempts := request(traceID)
				if len(attempts) != len(statuses) {
					t.Fatalf("attempts = %+v, want %d attempts", attempts, len(statuses))
				}
				for i, span := range attempts {
					wantProvider, wantModel := "primary", "requested"
					isFallback := i == len(attempts)-1
					if isFallback {
						wantProvider, wantModel = "backup", "fallback-model"
					}
					if span.Status != statuses[i] || span.Provider != wantProvider || span.Metadata["model"] != wantModel ||
						span.Metadata["fallback"] != isFallback || span.Metadata["stream"] != stream ||
						span.Metadata["sequence"] != float64(i+1) || span.Start.IsZero() || span.DurationMs < 0 ||
						(i > 0 && span.Start.Before(attempts[i-1].Start)) {
						t.Fatalf("attempt %d = %+v, want %s (%s) %s", i, span, wantProvider, wantModel, statuses[i])
					}
					if span.Status == "error" && (span.Metadata["status_code"] != float64(http.StatusTooManyRequests) || span.Metadata["retry"] != float64(i)) {
						t.Fatalf("attempt %d has wrong retry or HTTP status: %+v", i, span.Metadata)
					}
				}
			}
			check("trace-retry", []string{"error", "error", "ok"})
			check("trace-circuit-open", []string{"skipped", "ok"})
		})
	}
}

func TestClientMetadataCannotSupplyTraceSpans(t *testing.T) {
	ctx := WithMetadataJSON(context.Background(), `{"_spans":[{"name":"client"}],"team":"infra"}`)
	if got := MetadataJSONFromContext(ctx); got != `{"team":"infra"}` {
		t.Fatalf("metadata = %s, want only caller-owned data", got)
	}
	raw := metadataWithSpans("null", []store.TraceSpan{{Name: "server"}})
	if !strings.Contains(raw, `"name":"server"`) {
		t.Fatalf("trace metadata = %s, want server trace even with null incoming metadata", raw)
	}
}
