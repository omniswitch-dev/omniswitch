package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/omniswitch-dev/omniswitch/internal/gateway"
	"github.com/omniswitch-dev/omniswitch/internal/provider"
	"github.com/omniswitch-dev/omniswitch/internal/router"
	"github.com/omniswitch-dev/omniswitch/internal/store"
)

func runDemo(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := os.MkdirTemp("", "omniswitch-demo-")
	if err != nil {
		return fmt.Errorf("create demo data directory: %w", err)
	}
	defer os.RemoveAll(data)
	st, err := store.New(data)
	if err != nil {
		return fmt.Errorf("open demo store: %w", err)
	}
	defer st.Close()

	var primaryUnavailable atomic.Bool
	primaryURL, closePrimary, err := startDemoProvider("primary-chat", primaryUnavailable.Load)
	if err != nil {
		return fmt.Errorf("start primary mock: %w", err)
	}
	defer closePrimary()
	backupURL, closeBackup, err := startDemoProvider("backup-chat", func() bool { return false })
	if err != nil {
		return fmt.Errorf("start backup mock: %w", err)
	}
	defer closeBackup()

	registry := provider.NewRegistry()
	registry.Register(provider.NewCustom("primary", primaryURL+"/v1", "", provider.WithCustomModels([]string{"primary-chat"})))
	registry.Register(provider.NewCustom("backup", backupURL+"/v1", "", provider.WithCustomModels([]string{"backup-chat"})))
	rtr := router.New(registry)
	rtr.SetRoute("support-chat", router.Route{
		Variants:        []router.Variant{{Provider: "primary", Model: "primary-chat", Weight: 100}},
		FallbackTargets: []router.FallbackTarget{{Provider: "backup", Model: "backup-chat"}},
		Timeout:         "4s",
	})
	gw := gateway.New(registry, rtr, st, nil)
	gw.SetSemanticCache(0)
	gw.SetLogPayloads(false)
	if _, err := fmt.Fprintln(out, "OmniSwitch demo | support-chat | local mock providers"); err != nil {
		return err
	}
	for _, step := range []struct {
		label       string
		unavailable bool
		model       string
		attempts    string
	}{
		{"Primary healthy", false, "primary-chat", "primary (ok)"},
		{"Primary returns 503", true, "backup-chat", "primary (error) -> backup (ok)"},
		{"Primary restored", false, "primary-chat", "primary (ok)"},
	} {
		primaryUnavailable.Store(step.unavailable)
		model, attempts, err := demoRequest(ctx, gw, st)
		if err != nil {
			return fmt.Errorf("%s: %w", step.label, err)
		}
		if model != step.model || attempts != step.attempts {
			return fmt.Errorf("%s: expected %s via %s, got %s via %s", step.label, step.model, step.attempts, model, attempts)
		}
		if _, err := fmt.Fprintf(out, "%s: %s | trace: %s\n", step.label, model, attempts); err != nil {
			return err
		}
	}
	return nil
}

func startDemoProvider(model string, unavailable func() bool) (string, func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	server := &http.Server{
		ReadHeaderTimeout: 2 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
				http.NotFound(w, r)
				return
			}
			var request struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil || request.Model != model {
				http.Error(w, "expected upstream model "+model, http.StatusBadRequest)
				return
			}
			if unavailable() {
				http.Error(w, "simulated provider outage", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(provider.ChatResponse{
				ID: "chat_demo", Object: "chat.completion", Model: model,
				Choices: []provider.Choice{{
					Message: provider.Message{Role: "assistant", Content: "Hello from " + model}, FinishReason: "stop",
				}},
			})
		}),
	}
	go func() { _ = server.Serve(listener) }()
	return "http://" + listener.Addr().String(), func() { _ = server.Close() }, nil
}

func demoRequest(ctx context.Context, gw *gateway.Handler, st *store.Store) (string, string, error) {
	const payload = `{"model":"support-chat","messages":[{"role":"user","content":"Hello, OmniSwitch."}]}`
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	gw.ChatCompletions(w, r)
	if w.Code != http.StatusOK {
		return "", "", fmt.Errorf("gateway returned HTTP %d: %s", w.Code, strings.TrimSpace(w.Body.String()))
	}
	var response provider.ChatResponse
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		return "", "", fmt.Errorf("decode chat response: %w", err)
	}
	trace, err := st.GetTrace(ctx, w.Header().Get("X-Omniswitch-Trace-Id"), "")
	if err != nil {
		return "", "", fmt.Errorf("read trace: %w", err)
	}
	if len(trace.Logs) != 1 {
		return "", "", fmt.Errorf("expected one request log, got %d", len(trace.Logs))
	}
	var metadata struct {
		Spans []store.TraceSpan `json:"_spans"`
	}
	if err := json.Unmarshal([]byte(trace.Logs[0].Metadata), &metadata); err != nil {
		return "", "", fmt.Errorf("decode trace: %w", err)
	}
	var attempts []string
	for _, span := range metadata.Spans {
		if span.Name == "provider_attempt" {
			attempts = append(attempts, fmt.Sprintf("%s (%s)", span.Provider, span.Status))
		}
	}
	return response.Model, strings.Join(attempts, " -> "), nil
}
