package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestA2AV1StreamingMessage(t *testing.T) {
	h := newA2ATestHandler(t)
	rec := a2aCall(t, h, `{"jsonrpc":"2.0","id":"rpc-stream","method":"SendStreamingMessage","params":{"message":{"messageId":"user-message","role":"ROLE_USER","parts":[{"text":"hello"}]},"metadata":{"model":"test-model"}}}`)
	frames := decodeA2AV1Stream(t, rec)
	if len(frames) != 3 {
		t.Fatalf("expected task, artifact, and status frames, got %s", rec.Body)
	}
	var task a2aTaskView
	if err := json.Unmarshal(frames[0]["task"], &task); err != nil || task.ID == "" || task.ContextID == "" ||
		task.Status.State != "TASK_STATE_WORKING" || task.Kind != "" {
		t.Fatalf("invalid initial task: %s (%v)", frames[0]["task"], err)
	}
	var update struct {
		TaskID    string      `json:"taskId"`
		ContextID string      `json:"contextId"`
		Artifact  a2aArtifact `json:"artifact"`
		LastChunk bool        `json:"lastChunk"`
	}
	err := json.Unmarshal(frames[1]["artifactUpdate"], &update)
	if err != nil || update.TaskID != task.ID || update.ContextID != task.ContextID || !update.LastChunk ||
		update.Artifact.ArtifactID == "" || len(update.Artifact.Parts) != 1 ||
		len(update.Artifact.Parts[0]) != 1 || update.Artifact.Parts[0]["text"] != "hello from a2a" {
		t.Fatalf("invalid artifact: %s (%v)", frames[1]["artifactUpdate"], err)
	}
	var final struct {
		TaskID    string        `json:"taskId"`
		ContextID string        `json:"contextId"`
		Status    a2aTaskStatus `json:"status"`
		Final     *bool         `json:"final"`
	}
	err = json.Unmarshal(frames[2]["statusUpdate"], &final)
	if err != nil || final.TaskID != task.ID || final.ContextID != task.ContextID ||
		final.Status.State != "TASK_STATE_COMPLETED" || final.Final != nil {
		t.Fatalf("invalid terminal status: %s (%v)", frames[2]["statusUpdate"], err)
	}
	poll := a2aCall(t, h, `{"jsonrpc":"2.0","id":2,"method":"GetTask","params":{"id":"`+task.ID+`"}}`)
	if !strings.Contains(poll.Body.String(), `"state":"completed"`) || !strings.Contains(poll.Body.String(), `"kind":"text"`) {
		t.Fatalf("legacy polling shape changed: %s", poll.Body)
	}
}

func TestA2AV1StreamFailureEndsWithTaskStatus(t *testing.T) {
	h := newA2ATestHandler(t)
	rec := a2aCall(t, h, `{"jsonrpc":"2.0","id":"rpc-stream","method":"SendStreamingMessage","params":{"message":{"messageId":"user-message","role":"ROLE_USER","contextId":"given-context","parts":[{"text":"hello"}]},"metadata":{"model":"missing-model"}}}`)
	frames := decodeA2AV1Stream(t, rec)
	if len(frames) != 2 {
		t.Fatalf("expected task and failed status, got %s", rec.Body)
	}
	var task a2aTaskView
	if err := json.Unmarshal(frames[0]["task"], &task); err != nil || task.ContextID != "given-context" {
		t.Fatalf("invalid initial task: %s (%v)", frames[0]["task"], err)
	}
	var final struct {
		Status a2aTaskStatus `json:"status"`
	}
	err := json.Unmarshal(frames[1]["statusUpdate"], &final)
	message := final.Status.Message
	if err != nil || final.Status.State != "TASK_STATE_FAILED" ||
		message["role"] != "ROLE_AGENT" || message["taskId"] != task.ID ||
		message["contextId"] != task.ContextID || message["messageId"] == "" || message["messageId"] == nil {
		t.Fatalf("invalid failed status: %s (%v)", frames[1]["statusUpdate"], err)
	}
}

func TestA2AV1StreamRejectsUnsupportedInputs(t *testing.T) {
	h := newA2ATestHandler(t)
	for _, tc := range []struct {
		name    string
		message string
		code    int
	}{
		{"existing task", `{"taskId":"old-task","parts":[{"text":"hello"}]}`, -32004},
		{"mixed text and file parts", `{"parts":[{"text":"hello"},{"url":"https://example.com/document"}]}`, -32005},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := a2aCall(t, h, `{"jsonrpc":"2.0","id":"rpc-stream","method":"SendStreamingMessage","params":{"message":`+tc.message+`,"metadata":{"model":"test-model"}}}`)
			var response struct {
				Error struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			err := json.Unmarshal(rec.Body.Bytes(), &response)
			if err != nil || rec.Header().Get("Content-Type") != "application/json" || response.Error.Code != tc.code {
				t.Fatalf("expected JSON-RPC error %d, got %s (%v)", tc.code, rec.Body, err)
			}
		})
	}
}

func decodeA2AV1Stream(t *testing.T, rec *httptest.ResponseRecorder) []map[string]json.RawMessage {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" || !rec.Flushed {
		t.Fatalf("expected a flushed SSE response, got %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	var results []map[string]json.RawMessage
	for _, frame := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n\n") {
		data, ok := strings.CutPrefix(frame, "data: ")
		if !ok {
			t.Fatalf("invalid SSE frame: %s", frame)
		}
		var message struct {
			JSONRPC string                     `json:"jsonrpc"`
			ID      string                     `json:"id"`
			Result  map[string]json.RawMessage `json:"result"`
		}
		err := json.Unmarshal([]byte(data), &message)
		if err != nil || message.JSONRPC != "2.0" || message.ID != "rpc-stream" || len(message.Result) != 1 {
			t.Fatalf("expected a JSON-RPC response with one stream result, got %s (%v)", data, err)
		}
		results = append(results, message.Result)
	}
	return results
}
