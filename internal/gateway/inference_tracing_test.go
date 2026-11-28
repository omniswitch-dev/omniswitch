package gateway

import (
	"net/http"
	"slices"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/omniswitch-dev/omniswitch/internal/provider"
)

func TestInferenceSpansContinueIncomingTrace(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previousProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(tracerProvider)
	t.Cleanup(func() { otel.SetTracerProvider(previousProvider) })

	const (
		traceID    = "4bf92f3577b34da6a3ce929d0e0e4736"
		parentID   = "00f067aa0ba902b7"
		tracestate = "vendor=value"
	)
	headers := map[string]string{
		"traceparent": "00-" + traceID + "-" + parentID + "-01",
		"tracestate":  tracestate,
	}
	h, _ := newHardeningHandler(t, nil, scriptedProvider{
		name: "test", model: "test-model", content: "hello",
		chunks: []provider.ChatResponseChunk{contentChunk(0, "hello"), finishChunk(0)},
	}, embeddingGatewayProvider{}, rerankGatewayProvider{})

	for _, tc := range []struct {
		name, path, body string
		handler          http.HandlerFunc
		status           int
		providerCall     bool
		firstContent     bool
	}{
		{"chat", "/v1/chat/completions", `{"model":"test-model","messages":[{"role":"user","content":"chat"}]}`, h.ChatCompletions, http.StatusOK, true, false},
		{"responses stream", "/v1/responses", `{"model":"test-model","input":"response","stream":true}`, h.Responses, http.StatusOK, true, true},
		{"messages", "/v1/messages", `{"model":"test-model","max_tokens":50,"messages":[{"role":"user","content":"message"}]}`, h.Messages, http.StatusOK, true, false},
		{"invalid request", "/v1/responses", `{`, h.Responses, http.StatusBadRequest, false, false},
		{"embeddings", "/v1/embeddings", `{"model":"embedding-model","input":"embed this"}`, h.Embeddings, http.StatusOK, false, false},
		{"rerank", "/v1/rerank", `{"model":"rerank-model","query":"find this","documents":["document"]}`, h.Rerank, http.StatusOK, false, false},
		{"moderations", "/v1/moderations", `{"input":"moderate this"}`, h.Moderations, http.StatusOK, false, false},
		{"a2a", "/a2a", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"parts":[{"text":"agent message"}]},"metadata":{"model":"test-model"}}}`, h.A2A, http.StatusOK, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(recorder.Ended())
			rec := doRequest(tc.handler, tc.path, tc.body, headers)
			if rec.Code != tc.status {
				t.Fatalf("response: HTTP %d: %s", rec.Code, rec.Body)
			}

			var server, child sdktrace.ReadOnlySpan
			for _, span := range recorder.Ended()[before:] {
				switch span.SpanKind() {
				case oteltrace.SpanKindServer:
					if server != nil {
						t.Fatalf("unexpected second server span %q", span.Name())
					}
					server = span
				case oteltrace.SpanKindClient:
					child = span
				}
			}
			if server == nil || server.Name() != "POST "+tc.path {
				t.Fatalf("server span = %v, want POST %s", server, tc.path)
			}
			parent := server.Parent()
			if server.SpanContext().TraceID().String() != traceID || parent.SpanID().String() != parentID ||
				!parent.IsRemote() || parent.TraceState().String() != tracestate {
				t.Fatalf("server trace = %s, parent = %+v", server.SpanContext().TraceID(), parent)
			}
			if !slices.Contains(server.Attributes(), attribute.String("http.route", tc.path)) {
				t.Fatalf("server attributes = %v, want http.route=%s", server.Attributes(), tc.path)
			}
			if tc.providerCall && (child == nil || !child.Parent().Equal(server.SpanContext())) {
				t.Fatalf("provider span = %v, want a child of %s", child, server.Name())
			}
			if tc.firstContent && !slices.ContainsFunc(server.Attributes(), func(kv attribute.KeyValue) bool {
				return kv.Key == "omniswitch.stream.time_to_first_content_seconds" && kv.Value.AsFloat64() >= 0
			}) {
				t.Fatalf("server attributes = %v, want first-content latency", server.Attributes())
			}
		})
	}
}
