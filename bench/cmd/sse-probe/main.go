// Command sse-probe is the harness's custom SSE client for scenario S4
// (streaming TTFT and inter-chunk timing) and for the B4 harness self-test
// when k6 is not available. k6/wrk2 do not expose per-chunk timing, so this
// is a small, published, independently testable program per the benchmark
// plan section 3.4: it must reproduce the mock's chunk cadence within 1ms
// against the direct baseline before its numbers are trusted for a gateway
// comparison.
//
// Usage:
//
//	sse-probe -url http://localhost:PORT/v1/chat/completions \
//	  -shape openai -n 20 -header 'Authorization: Bearer x'
//
// Output is newline-delimited JSON, one object per request, to stdout:
//
//	{"ttfb_ms":1.2,"ttft_ms":1.2,"chunks":40,"inter_chunk_ms":[20.1,19.8,...],"total_ms":812.3}
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"
)

type probeResult struct {
	TTFBMillis       float64   `json:"ttfb_ms"`
	TTFTMillis       *float64  `json:"ttft_ms,omitempty"`
	Chunks           int       `json:"chunks"`
	InterChunkMillis []float64 `json:"inter_chunk_ms"`
	TotalMillis      float64   `json:"total_ms"`
	Error            string    `json:"error,omitempty"`
}

func main() {
	url := flag.String("url", "http://localhost:4000/v1/chat/completions", "target URL")
	shape := flag.String("shape", "openai", "request shape: openai or anthropic")
	n := flag.Int("n", 1, "number of sequential requests to run")
	model := flag.String("model", "bench-model", "model name to send")
	var headers headerList
	flag.Var(&headers, "header", "extra request header, may be repeated (Name: value)")
	flag.Parse()
	if (*shape != "openai" && *shape != "anthropic") || *n < 1 {
		fmt.Fprintln(os.Stderr, "provide -shape openai or anthropic and a positive -n")
		os.Exit(2)
	}

	client := &http.Client{Timeout: 90 * time.Second}
	encoder := json.NewEncoder(os.Stdout)
	failed := false
	for i := 0; i < *n; i++ {
		res := runOnce(client, *url, *shape, *model, headers)
		if err := encoder.Encode(res); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		failed = failed || res.Error != ""
	}
	if failed {
		os.Exit(1)
	}
}

type headerList []string

func (h *headerList) String() string { return strings.Join(*h, ",") }
func (h *headerList) Set(v string) error {
	*h = append(*h, v)
	return nil
}

func runOnce(client *http.Client, url, shape, model string, headers headerList) (result probeResult) {
	body := chatBody(shape, model)
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return probeResult{Error: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if shape == "anthropic" {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	for _, h := range headers {
		parts := strings.SplitN(h, ":", 2)
		if len(parts) != 2 {
			continue
		}
		req.Header.Set(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]))
	}

	start := time.Now()
	defer func() { result.TotalMillis = milliseconds(time.Since(start)) }()
	resp, err := client.Do(req)
	if err != nil {
		return probeResult{Error: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return probeResult{Error: fmt.Sprintf("status %d", resp.StatusCode)}
	}
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType != "text/event-stream" {
		return probeResult{Error: "expected a text/event-stream response"}
	}

	const maxEventSize = 1024 * 1024
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxEventSize)

	var last time.Time
	var data strings.Builder
	var eventName string
	result.InterChunkMillis = make([]float64, 0, 64)

	for scanner.Scan() {
		line := scanner.Text()
		if line != "" {
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				eventName = value
			case "data":
				if data.Len()+len(value)+1 > maxEventSize {
					result.Error = "SSE event exceeds size limit"
					return result
				}
				data.WriteString(value)
				data.WriteByte('\n')
			}
			continue
		}
		payload := strings.TrimSpace(data.String())
		name := eventName
		data.Reset()
		eventName = ""
		if payload == "" {
			continue
		}
		now := time.Now()
		event, err := parseStreamEvent(shape, name, payload)
		if err != nil {
			result.Error = err.Error()
			return result
		}
		if event.done {
			if result.TTFTMillis == nil {
				result.Error = "stream ended without text output"
			}
			return result
		}
		if event.ping {
			continue
		}
		if result.Chunks == 0 {
			result.TTFBMillis = milliseconds(now.Sub(start))
		} else {
			result.InterChunkMillis = append(result.InterChunkMillis, milliseconds(now.Sub(last)))
		}
		if event.text && result.TTFTMillis == nil {
			ttft := milliseconds(now.Sub(start))
			result.TTFTMillis = &ttft
		}
		last = now
		result.Chunks++
	}
	if err := scanner.Err(); err != nil {
		result.Error = err.Error()
	} else {
		result.Error = "stream ended without a terminal event"
	}
	return result
}

type streamEvent struct {
	done bool
	ping bool
	text bool
}

func parseStreamEvent(shape, name, payload string) (streamEvent, error) {
	if shape == "openai" && payload == "[DONE]" {
		return streamEvent{done: true}, nil
	}
	var event struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
		Delta struct {
			Text string `json:"text"`
		} `json:"delta"`
		ContentBlock struct {
			Text string `json:"text"`
		} `json:"content_block"`
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		return streamEvent{}, fmt.Errorf("invalid SSE event JSON: %w", err)
	}
	if name == "error" || event.Type == "error" || (len(event.Error) != 0 && string(event.Error) != "null") {
		return streamEvent{}, fmt.Errorf("provider sent an SSE error event")
	}
	if shape == "anthropic" {
		return streamEvent{
			done: event.Type == "message_stop",
			ping: event.Type == "ping",
			text: (event.Type == "content_block_delta" && event.Delta.Text != "") ||
				(event.Type == "content_block_start" && event.ContentBlock.Text != ""),
		}, nil
	}
	for _, choice := range event.Choices {
		if choice.Delta.Content != "" {
			return streamEvent{text: true}, nil
		}
	}
	return streamEvent{}, nil
}

func milliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func chatBody(shape, model string) string {
	if shape == "anthropic" {
		return fmt.Sprintf(`{"model":%q,"max_tokens":64,"stream":true,"messages":[{"role":"user","content":"bench probe"}]}`, model)
	}
	return fmt.Sprintf(`{"model":%q,"stream":true,"messages":[{"role":"user","content":"bench probe"}]}`, model)
}
