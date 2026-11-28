package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func streamBedrock(ctx context.Context, body io.ReadCloser, name, model string) <-chan ChatResponseChunk {
	chunks := make(chan ChatResponseChunk)
	go func() {
		defer close(chunks)
		defer body.Close()
		stream := bedrockStream{
			emit:         chunkEmitter{ctx: ctx, out: chunks},
			id:           fmt.Sprintf("bedrock-%d", time.Now().UnixNano()),
			model:        model,
			created:      time.Now().Unix(),
			toolOrdinals: make(map[int]int),
		}
		for ctx.Err() == nil {
			headers, data, err := readBedrockEvent(body)
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					err = ErrStreamTruncated
				}
				stream.emit.fail(fmt.Errorf("bedrock stream: %w", err))
				return
			}
			switch headers[":message-type"] {
			case "exception":
				stream.emit.fail(bedrockStreamException(name, headers[":exception-type"], data))
				return
			case "error":
				detail := headers[":error-code"] + ": " + headers[":error-message"]
				message, _ := readErrorBody(strings.NewReader(detail))
				stream.emit.fail(fmt.Errorf("bedrock stream error: %s", message))
				return
			case "event":
				done, err := stream.event(headers[":event-type"], data)
				if err != nil {
					stream.emit.fail(fmt.Errorf("bedrock stream: %w", err))
					return
				}
				if done {
					return
				}
			default:
				stream.emit.fail(fmt.Errorf("bedrock stream: invalid message type %q", headers[":message-type"]))
				return
			}
		}
	}()
	return chunks
}

type bedrockStream struct {
	emit         chunkEmitter
	id           string
	model        string
	created      int64
	sentRole     bool
	finish       string
	toolOrdinals map[int]int
}

func (s *bedrockStream) send(delta Message, finish string) bool {
	if !s.sentRole {
		delta.Role = "assistant"
		s.sentRole = true
	}
	return s.emit.send(ChatResponseChunk{
		ID:      s.id,
		Object:  "chat.completion.chunk",
		Created: s.created,
		Model:   s.model,
		Choices: []ChunkChoice{{Index: 0, Delta: delta, FinishReason: finish}},
	})
}

func (s *bedrockStream) event(kind string, data []byte) (done bool, err error) {
	switch kind {
	case "contentBlockStart":
		var event struct {
			Index int `json:"contentBlockIndex"`
			Start struct {
				Tool *bedrockToolUse `json:"toolUse"`
			} `json:"start"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return false, err
		}
		if event.Start.Tool == nil {
			return false, nil
		}
		ordinal := len(s.toolOrdinals)
		s.toolOrdinals[event.Index] = ordinal
		return !s.send(Message{ToolCalls: []ToolCall{{
			Index:    &ordinal,
			ID:       event.Start.Tool.ToolUseID,
			Type:     "function",
			Function: FunctionCall{Name: event.Start.Tool.Name},
		}}}, ""), nil
	case "contentBlockDelta":
		var event struct {
			Index int `json:"contentBlockIndex"`
			Delta struct {
				Text             string `json:"text"`
				ReasoningContent struct {
					Text string `json:"text"`
				} `json:"reasoningContent"`
				Tool *struct {
					Input string `json:"input"`
				} `json:"toolUse"`
			} `json:"delta"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return false, err
		}
		delta := Message{Content: event.Delta.Text, ReasoningContent: event.Delta.ReasoningContent.Text}
		if event.Delta.Tool != nil {
			ordinal, exists := s.toolOrdinals[event.Index]
			if !exists {
				return false, fmt.Errorf("received tool input before the start of content block %d", event.Index)
			}
			delta.ToolCalls = []ToolCall{{Index: &ordinal, Function: FunctionCall{Arguments: event.Delta.Tool.Input}}}
		}
		if delta.Content != "" || delta.ReasoningContent != "" || len(delta.ToolCalls) > 0 {
			return !s.send(delta, ""), nil
		}
	case "messageStop":
		var event struct {
			StopReason string `json:"stopReason"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return false, err
		}
		s.finish = mapBedrockStopReason(event.StopReason)
		if s.finish == finishStop && len(s.toolOrdinals) > 0 {
			s.finish = finishToolCalls
		}
	case "metadata":
		var event struct {
			Usage *bedrockTokenUsage `json:"usage"`
		}
		if err := json.Unmarshal(data, &event); err != nil {
			return false, err
		}
		if s.finish == "" || event.Usage == nil {
			return false, ErrStreamTruncated
		}
		if s.send(Message{}, s.finish) {
			s.emit.send(usageOnlyChunk(s.id, s.model, event.Usage.usage()))
		}
		return true, nil
	}
	// AWS can add new event types. messageStart and contentBlockStop do
	// not contain output, so the first emitted chunk carries model output
	// or a clean terminal reason.
	return false, nil
}

func bedrockStreamException(name, kind string, payload []byte) error {
	var status int
	switch strings.ToLower(kind) {
	case "throttlingexception":
		status = http.StatusTooManyRequests
	case "internalserverexception":
		status = http.StatusInternalServerError
	case "serviceunavailableexception":
		status = http.StatusServiceUnavailable
	case "modelstreamerrorexception":
		status = http.StatusFailedDependency
	case "validationexception":
		status = http.StatusBadRequest
	default:
		return upstreamStreamError(name, payload[:min(len(payload), maxErrorBodyBytes)])
	}
	body, truncated := readErrorBody(bytes.NewReader(payload))
	return &UpstreamError{
		Provider: name, Op: "bedrock stream " + kind, StatusCode: status,
		Body: body, Truncated: truncated,
	}
}
