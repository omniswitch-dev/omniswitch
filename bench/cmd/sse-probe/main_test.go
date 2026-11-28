package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunOnce(t *testing.T) {
	const openAIText = "data: {\"choices\":[\n" +
		"data: {\"delta\":{\"content\":\"hello\"}}]}\n\n"
	const anthropicText = "event: content_block_delta\r\n" +
		"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\r\n\r\n"
	for _, test := range []struct {
		name        string
		shape       string
		contentType string
		body        string
		wantChunks  int
		wantText    bool
		wantError   string
	}{
		{
			name: "multiline OpenAI with role prelude", shape: "openai",
			body:       ": heartbeat\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" + openAIText + "data: [DONE]\n\n",
			wantChunks: 2, wantText: true,
		},
		{
			name: "Anthropic with ping", shape: "anthropic",
			body:       "event: ping\ndata: {\"type\":\"ping\"}\n\n" + anthropicText + "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			wantChunks: 1, wantText: true,
		},
		{
			name: "truncated OpenAI", shape: "openai", body: openAIText + "data: [DONE]\n",
			wantChunks: 1, wantText: true, wantError: "without a terminal event",
		},
		{
			name: "provider error after text", shape: "anthropic",
			body:       anthropicText + "event: error\ndata: {\"type\":\"error\"}\n\n",
			wantChunks: 1, wantText: true, wantError: "provider sent an SSE error event",
		},
		{
			name: "OpenAI without text", shape: "openai", body: "data: [DONE]\n\n",
			wantError: "without text output",
		},
		{
			name: "non-JSON SSE data", shape: "openai", body: "data: oops\n\n",
			wantError: "invalid SSE event JSON",
		},
		{
			name: "JSON instead of SSE", shape: "openai", contentType: "application/json", body: `{"choices":[]}`,
			wantError: "expected a text/event-stream response",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				contentType := test.contentType
				if contentType == "" {
					contentType = "text/event-stream; charset=utf-8"
				}
				w.Header().Set("Content-Type", contentType)
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			result := runOnce(server.Client(), server.URL, test.shape, "test-model", nil)
			if result.Chunks != test.wantChunks || (result.TTFTMillis != nil) != test.wantText {
				t.Fatalf("unexpected result %+v", result)
			}
			if test.wantError == "" && result.Error != "" || !strings.Contains(result.Error, test.wantError) {
				t.Fatalf("error %q, want %q", result.Error, test.wantError)
			}
			if result.TTFTMillis != nil && (*result.TTFTMillis < result.TTFBMillis || *result.TTFTMillis > result.TotalMillis) {
				t.Fatalf("TTFT %v outside first-event and total timing in %+v", *result.TTFTMillis, result)
			}
			if len(result.InterChunkMillis) != max(0, result.Chunks-1) {
				t.Fatalf("unexpected inter-chunk samples in %+v", result)
			}
		})
	}
}
