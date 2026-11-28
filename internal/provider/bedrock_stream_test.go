package provider

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBedrockConverseStreamsBeforeMetadata(t *testing.T) {
	const model = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/model/"+url.PathEscape(model)+"/converse-stream" {
			t.Errorf("unexpected Bedrock stream request: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Accept") != "application/vnd.amazon.eventstream" ||
			!strings.Contains(r.Header.Get("Authorization"), "SignedHeaders=accept;content-type;host;x-amz-date;x-amz-security-token") ||
			r.Header.Get("X-Amz-Security-Token") != "token" {
			t.Error("stream request lacked signed Bedrock headers")
		}
		var req bedrockConverseRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 1 ||
			len(req.Messages[0].Content) != 1 || req.Messages[0].Content[0].Text != "hello" ||
			req.GuardrailConfig == nil || req.GuardrailConfig.GuardrailIdentifier != "guard" {
			t.Errorf("unexpected Bedrock request: %+v, %v", req, err)
		}
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(bedrockTestEvent("messageStart", `{"role":"assistant"}`))
		_, _ = w.Write(bedrockTestEvent("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"text":"hello"}}`))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-release:
		}
		_, _ = w.Write(bedrockTestEvent("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"reasoningContent":{"text":"reasoning"}}}`))
		_, _ = w.Write(bedrockTestEvent("contentBlockStart", `{"contentBlockIndex":3,"start":{"toolUse":{"toolUseId":"call-1","name":"weather"}}}`))
		_, _ = w.Write(bedrockTestEvent("contentBlockStart", `{"contentBlockIndex":8,"start":{"toolUse":{"toolUseId":"call-2","name":"clock"}}}`))
		_, _ = w.Write(bedrockTestEvent("contentBlockDelta", `{"contentBlockIndex":8,"delta":{"toolUse":{"input":"{}"}}}`))
		_, _ = w.Write(bedrockTestEvent("contentBlockDelta", `{"contentBlockIndex":3,"delta":{"toolUse":{"input":"{\"city\":"}}}`))
		_, _ = w.Write(bedrockTestEvent("contentBlockDelta", `{"contentBlockIndex":3,"delta":{"toolUse":{"input":"\"Dublin\"}"}}}`))
		_, _ = w.Write(bedrockTestEvent("messageStop", `{"stopReason":"tool_use"}`))
		_, _ = w.Write(bedrockTestEvent("metadata", `{"usage":{"inputTokens":7,"outputTokens":5,"totalTokens":12}}`))
	}))
	defer server.Close()
	defer cancel()

	b := NewBedrock("bedrock-test", "us-east-1", "AKID", "SECRET", "token", nil).WithGuardrail("guard", "1")
	b.endpoint = server.URL
	var adapter StreamProvider = b
	chunks, meta, err := adapter.ChatCompletionStream(ctx, ChatRequest{
		Model: model, Messages: []Message{{Role: "user", Content: "hello"}},
	})
	if err != nil || meta.Provider != "bedrock-test" || meta.ProviderType != "bedrock" || meta.Model != model {
		t.Fatalf("stream error = %v, metadata = %+v", err, meta)
	}
	first, ok := <-chunks
	if !ok || first.Err != nil || len(first.Choices) != 1 ||
		first.Choices[0].Delta.Content != "hello" || first.Choices[0].Delta.Role != "assistant" {
		t.Fatalf("wanted the first text chunk before releasing the upstream, got %+v", first)
	}
	close(release)
	rest := collectChunks(chunks)
	if len(rest) != 8 || len(rest[0].Choices) != 1 || rest[0].Choices[0].Delta.ReasoningContent != "reasoning" {
		t.Fatalf("unexpected reasoning and tool chunks: %+v", rest)
	}
	calls := []struct {
		index int
		id    string
		args  string
	}{
		{0, "call-1", ""}, {1, "call-2", ""}, {1, "", "{}"}, {0, "", `{"city":`}, {0, "", `"Dublin"}`},
	}
	for i, want := range calls {
		if len(rest[i+1].Choices) != 1 || len(rest[i+1].Choices[0].Delta.ToolCalls) != 1 {
			t.Fatalf("expected a tool delta, got %+v", rest[i+1])
		}
		got := rest[i+1].Choices[0].Delta.ToolCalls[0]
		if got.Index == nil || *got.Index != want.index || got.ID != want.id || got.Function.Arguments != want.args {
			t.Fatalf("tool delta %d = %+v, want %+v", i, got, want)
		}
	}
	if finish := rest[6]; len(finish.Choices) != 1 || finish.Choices[0].FinishReason != finishToolCalls {
		t.Fatalf("expected tool finish, got %+v", finish)
	}
	if usage := rest[7]; len(usage.Choices) != 0 || usage.Usage == nil || usage.Usage.TotalTokens != 12 {
		t.Fatalf("expected final usage, got %+v", usage)
	}
}

func TestBedrockStreamFailuresAndUsage(t *testing.T) {
	event := bedrockTestEvent("messageStart", `{"role":"assistant"}`)
	stop := bedrockTestEvent("messageStop", `{"stopReason":"max_tokens"}`)
	meta := bedrockTestEvent("metadata", `{"usage":{"inputTokens":7,"outputTokens":5,"totalTokens":12}}`)
	chunks := func(data []byte) []ChatResponseChunk {
		return collectChunks(streamBedrock(context.Background(), io.NopCloser(bytes.NewReader(data)), "test", "model"))
	}
	got := chunks(bytes.Join([][]byte{event, stop, meta}, nil))
	if len(got) != 2 || len(got[0].Choices) != 1 || got[0].Choices[0].FinishReason != finishLength ||
		len(got[1].Choices) != 0 || got[1].Usage == nil || *got[1].Usage != (Usage{PromptTokens: 7, CompletionTokens: 5, TotalTokens: 12}) {
		t.Fatalf("wanted finish and usage chunks, got %+v", got)
	}
	got = chunks(bytes.Join([][]byte{event, stop}, nil))
	if len(got) != 1 || !errors.Is(got[0].Err, ErrStreamTruncated) {
		t.Fatalf("missing terminal metadata should report truncation, got %+v", got)
	}
	got = chunks(event[:len(event)-1])
	if len(got) != 1 || !errors.Is(got[0].Err, ErrStreamTruncated) {
		t.Fatalf("partial frame should report truncation, got %+v", got)
	}
	for _, offset := range []int{8, len(event) - 1} {
		corrupted := bytes.Clone(event)
		corrupted[offset] ^= 0xff
		got = chunks(corrupted)
		if len(got) != 1 || got[0].Err == nil || !strings.Contains(got[0].Err.Error(), "checksum") {
			t.Fatalf("expected a checksum error at byte %d, got %+v", offset, got)
		}
	}
	exception := bedrockTestFrame(`{"message":"too many requests"}`, ":message-type", "exception", ":exception-type", "throttlingException")
	got = chunks(bytes.Join([][]byte{event, exception}, nil))
	var upstream *UpstreamError
	if len(got) != 1 || !errors.As(got[0].Err, &upstream) || upstream.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected retryable upstream error before output, got %+v", got)
	}
}

func bedrockTestEvent(kind, payload string) []byte {
	return bedrockTestFrame(payload, ":message-type", "event", ":event-type", kind, ":content-type", "application/json")
}

func bedrockTestFrame(payload string, headers ...string) []byte {
	var encoded []byte
	for i := 0; i < len(headers); i += 2 {
		name, value := headers[i], headers[i+1]
		encoded = append(encoded, byte(len(name)))
		encoded = append(encoded, name...)
		encoded = append(encoded, 7)
		encoded = binary.BigEndian.AppendUint16(encoded, uint16(len(value)))
		encoded = append(encoded, value...)
	}
	frame := binary.BigEndian.AppendUint32(nil, uint32(16+len(encoded)+len(payload)))
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(encoded)))
	frame = binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
	frame = append(frame, encoded...)
	frame = append(frame, payload...)
	return binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
}
