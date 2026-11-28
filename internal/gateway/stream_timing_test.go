package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/omniswitch-dev/omniswitch/internal/guardrail"
	"github.com/omniswitch-dev/omniswitch/internal/provider"
	"github.com/omniswitch-dev/omniswitch/internal/store"
	"github.com/omniswitch-dev/omniswitch/internal/telemetry"
)

func TestStreamFirstContentTrace(t *testing.T) {
	const (
		chatBody     = `{"model":"test-model","stream":true,"messages":[{"role":"user","content":"user prompt"}]}`
		responseBody = `{"model":"test-model","stream":true,"input":"user prompt"}`
		messagesBody = `{"model":"test-model","stream":true,"max_tokens":100,"messages":[{"role":"user","content":"user prompt"}]}`
	)
	role := provider.ChatResponseChunk{Choices: []provider.ChunkChoice{{Delta: provider.Message{Role: "assistant"}}}}
	usage := provider.ChatResponseChunk{Usage: &provider.Usage{CompletionTokens: 2}}
	tool := provider.ChatResponseChunk{Choices: []provider.ChunkChoice{{Delta: provider.Message{ToolCalls: []provider.ToolCall{{
		ID: "call_1", Type: "function", Function: provider.FunctionCall{Name: "lookup", Arguments: `{}`},
	}}}}}}
	textChunks := []provider.ChatResponseChunk{role, contentChunk(0, "hello"), contentChunk(0, " again"), finishChunk(0), usage}

	for _, tc := range []struct {
		name, path, body string
		chunks           []provider.ChatResponseChunk
		guardrail        string
		cache            bool
		status           int
		wantBody         string
		wantProvider     string
	}{
		{"live", "/v1/chat/completions", chatBody, textChunks, "", false, http.StatusOK, `"content":"hello"`, "test"},
		{"responses tool", "/v1/responses", responseBody, []provider.ChatResponseChunk{role, tool, finishChunk(0)}, "", false, http.StatusOK, "response.function_call_arguments.delta", "test"},
		{"messages text", "/v1/messages", messagesBody, textChunks, "", false, http.StatusOK, "content_block_delta", "test"},
		{"cache replay", "/v1/chat/completions", chatBody, nil, "", true, http.StatusOK, "cached answer", "semantic-cache"},
		{"buffered", "/v1/chat/completions", chatBody, textChunks, "allow", false, http.StatusOK, `"content":"hello"`, "test"},
		{"redacted replay", "/v1/chat/completions", chatBody, textChunks, "redact", false, http.StatusOK, "REDACTED", "test"},
		{"denied", "/v1/chat/completions", chatBody, textChunks, "deny", false, http.StatusForbidden, "guardrail_triggered", ""},
		{"no content", "/v1/chat/completions", chatBody, []provider.ChatResponseChunk{role, finishChunk(0), usage}, "", false, http.StatusOK, "[DONE]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var guardrails *guardrail.Engine
			if tc.guardrail == "deny" || tc.guardrail == "redact" {
				guardrails = guardrail.NewEngineWithConfig(guardrail.Config{Rules: []guardrail.Rule{{
					Name: "fixture-rule", Stage: "output", Pattern: "hello", Action: tc.guardrail,
				}}})
			}
			h, st := newHardeningHandler(t, guardrails, scriptedProvider{
				name: "test", model: "test-model", content: "cached answer", chunks: tc.chunks,
			})
			histogram := &telemetry.StreamFirstContentHistogram{}
			h.SetStreamFirstContentHistogram(histogram)
			h.SetStreamGuardrailBuffer(tc.guardrail != "")
			if tc.cache {
				warm := doRequest(h.ChatCompletions, tc.path, strings.Replace(tc.body, `"stream":true`, `"stream":false`, 1), nil)
				if warm.Code != http.StatusOK {
					t.Fatalf("warm cache: HTTP %d: %s", warm.Code, warm.Body)
				}
			}
			handle := h.ChatCompletions
			switch tc.path {
			case "/v1/responses":
				handle = h.Responses
			case "/v1/messages":
				handle = h.Messages
			}
			rec := doRequest(handle, tc.path, tc.body, nil)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Fatalf("response: HTTP %d: %s", rec.Code, rec.Body)
			}
			if tc.cache && rec.Header().Get("x-omniswitch-cache") != "HIT" {
				t.Fatalf("expected cache hit; headers: %v", rec.Header())
			}
			traceID := rec.Header().Get("x-omniswitch-trace-id")
			detail, err := st.GetTrace(context.Background(), traceID, "")
			if err != nil || len(detail.Logs) != 1 {
				t.Fatalf("trace: %+v, error: %v", detail, err)
			}
			var metadata struct {
				Spans []store.TraceSpan `json:"_spans"`
			}
			if err := json.Unmarshal([]byte(detail.Logs[0].Metadata), &metadata); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, span := range metadata.Spans {
				if span.Name == "stream_first_content" {
					count++
					if span.Provider != tc.wantProvider || span.Status != "ok" || span.DurationMs < 0 || span.Start.IsZero() {
						t.Fatalf("first-content span: %+v, want provider %q", span, tc.wantProvider)
					}
				}
			}
			if want := tc.wantProvider != ""; count > 1 || (count == 1) != want {
				t.Fatalf("first-content span count = %d; want one: %v", count, want)
			}
			metrics := string(histogram.AppendPrometheus(nil))
			if want := "omniswitch_stream_first_content_seconds_count " + strconv.Itoa(count) + "\n"; !strings.Contains(metrics, want) {
				t.Fatalf("histogram count should match first-content spans (%d):\n%s", count, metrics)
			}
		})
	}
}
