package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniswitch-dev/omniswitch/internal/gatewayconfig"
	"github.com/omniswitch-dev/omniswitch/internal/provider"
	"github.com/omniswitch-dev/omniswitch/internal/router"
	"github.com/omniswitch-dev/omniswitch/internal/store"
)

func TestModelFallbackThroughHTTP(t *testing.T) {
	var primaryCalls, backupCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req provider.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode upstream request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/primary/chat/completions":
			primaryCalls.Add(1)
			if req.Model != "primary-model" {
				t.Errorf("primary got model %q", req.Model)
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case "/backup/chat/completions":
			backupCalls.Add(1)
			if req.Model != "backup-model" {
				t.Errorf("backup got model %q", req.Model)
			}
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"id":"chat-backup","model":"backup-model","choices":[{"index":0,"delta":{"content":"backup answer"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chat-backup","model":"backup-model","choices":[{"index":0,"message":{"role":"assistant","content":"backup answer"},"finish_reason":"stop"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	cfg, err := gatewayconfig.Parse([]byte(`routes:
  support-chat:
    variants:
      - {provider: primary, model: primary-model, weight: 1}
    fallback_targets:
      - {provider: backup, model: backup-model}
`), ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	registry := provider.NewRegistry()
	registry.Register(provider.NewCustom("primary", upstream.URL+"/primary", ""))
	registry.Register(provider.NewCustom("backup", upstream.URL+"/backup", ""))
	rt := router.New(registry)
	rt.ReplaceRoutes(cfg.Routes)
	handler := New(registry, rt, newGatewayTestStore(t), nil)

	for _, tc := range []struct {
		name     string
		stream   bool
		allowed  []string
		status   int
		contains string
	}{
		{"chat", false, nil, http.StatusOK, "backup answer"},
		{"stream", true, nil, http.StatusOK, "[DONE]"},
		{"backup prohibited", false, []string{"primary"}, http.StatusBadGateway, "unavailable"},
		{"only backup allowed", false, []string{"backup"}, http.StatusOK, "backup answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":"support-chat","messages":[{"role":"user","content":%q}],"stream":%t}`, tc.name, tc.stream)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req = req.WithContext(withIdentity(req.Context(), Identity{AllowedProviders: tc.allowed}))
			rec := httptest.NewRecorder()
			handler.ChatCompletions(rec, req)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.contains) {
				t.Fatalf("response = %d %s", rec.Code, rec.Body)
			}
			if tc.status == http.StatusOK && !strings.Contains(rec.Body.String(), `"model":"backup-model"`) {
				t.Fatalf("response did not identify the backup model: %s", rec.Body)
			}
		})
	}
	if primaryCalls.Load() != 3 || backupCalls.Load() != 3 {
		t.Fatalf("upstream attempts = %d primary, %d backup, want 3 each", primaryCalls.Load(), backupCalls.Load())
	}
}

func TestModelFallbackBudgetIncludesPricedBackup(t *testing.T) {
	st := newGatewayTestStore(t)
	var primaryCalls, backupCalls int
	registry := provider.NewRegistry()
	registry.Register(gatewayProvider{name: "openai", model: "support-chat", calls: &primaryCalls})
	registry.Register(provider.NewAlias("backup", gatewayProvider{name: "anthropic", calls: &backupCalls}))
	rt := router.New(registry)
	rt.SetRoute("support-chat", router.Route{Provider: "openai", FallbackTargets: []router.FallbackTarget{
		{Provider: "@backup", Model: "claude-sonnet-4-20250514"},
	}})
	const allowedKey, restrictedKey = "model-fallback-budget", "model-fallback-budget-restricted"
	insertBudgetKey(t, st, allowedKey, store.APIKey{BudgetUSD: 0.0001})
	insertBudgetKey(t, st, restrictedKey, store.APIKey{
		BudgetUSD: 0.0001, AllowedProviders: []string{"openai"},
	})
	handler := New(registry, rt, st, nil)
	chain := NewAuthMiddleware(st, true).Wrap(http.HandlerFunc(handler.ChatCompletions))
	for _, tc := range []struct {
		key    string
		status int
	}{
		{allowedKey, http.StatusPaymentRequired},
		{restrictedKey, http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"support-chat","messages":[{"role":"user","content":"hello"}],"max_tokens":1000}`))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		rec := httptest.NewRecorder()
		chain.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("response = %d %s, want status %d", rec.Code, rec.Body, tc.status)
		}
	}
	if primaryCalls != 1 || backupCalls != 0 {
		t.Fatalf("upstream calls = %d primary, %d backup, want 1 primary", primaryCalls, backupCalls)
	}
}
