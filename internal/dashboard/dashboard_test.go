package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/omniswitch-dev/omniswitch/internal/store"
	"github.com/omniswitch-dev/omniswitch/internal/telemetry"
)

func TestDashboardAPIRoutes(t *testing.T) {
	st := newDashboardTestStore(t)
	if err := st.InsertLog(context.Background(), store.RequestLog{
		ID:          "req_1",
		Timestamp:   time.Now().UTC(),
		TraceID:     "trace_1",
		Provider:    "openai",
		Model:       "gpt-4o-mini",
		Status:      "success",
		Decision:    "ALLOW",
		LatencyMs:   12,
		TotalTokens: 4,
	}); err != nil {
		t.Fatalf("InsertLog() error = %v", err)
	}

	mux := http.NewServeMux()
	New(st).RegisterRoutes(mux)

	tests := []struct {
		name       string
		path       string
		wantStatus int
		wantBody   string
	}{
		{name: "logs", path: "/api/logs?limit=1", wantStatus: http.StatusOK, wantBody: `"total":1`},
		{name: "metrics", path: "/api/metrics?window=1h", wantStatus: http.StatusOK, wantBody: `"total_requests":1`},
		{name: "provider metrics", path: "/api/metrics/providers", wantStatus: http.StatusOK, wantBody: `"provider":"openai"`},
		{name: "trace detail", path: "/api/traces/trace_1", wantStatus: http.StatusOK, wantBody: `"trace_id":"trace_1"`},
		{name: "health", path: "/api/health", wantStatus: http.StatusOK, wantBody: `"status":"healthy"`},
		{name: "static dashboard", path: "/", wantStatus: http.StatusOK, wantBody: "<title>OmniSwitch"},
		{name: "playground route", path: "/playground", wantStatus: http.StatusOK, wantBody: `id="playground"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d, body = %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("body = %q, want substring %q", rec.Body.String(), tt.wantBody)
			}
		})
	}
}

func TestPrometheusSeparatesRollingGaugesFromProcessCounter(t *testing.T) {
	st := newDashboardTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	older := store.RequestLog{ID: "older", Timestamp: now.Add(-25 * time.Hour), Decision: "DENY", TotalTokens: 10}
	recent := store.RequestLog{ID: "recent", Timestamp: now, Decision: "ALLOW", TotalTokens: 4, LatencyMs: 12}
	for _, row := range []store.RequestLog{older, recent} {
		if err := st.InsertLog(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.InsertLog(ctx, recent); err == nil {
		t.Fatal("duplicate request log insert succeeded")
	}

	mux := http.NewServeMux()
	New(st).RegisterPrometheus(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics returned %d: %s", rec.Code, rec.Body.String())
	}
	for _, line := range []string{
		"# TYPE omniswitch_requests_last_24h gauge",
		"omniswitch_requests_last_24h 1",
		"omniswitch_requests_denied_last_24h 0",
		"omniswitch_tokens_last_24h 4",
		"omniswitch_request_latency_last_24h_seconds 0.012",
		"# TYPE omniswitch_request_logs_written_total counter",
		"omniswitch_request_logs_written_total 2",
		"omniswitch_requests_total 1",
	} {
		if !strings.Contains(rec.Body.String(), "\n"+line+"\n") {
			t.Errorf("GET /metrics missing line %q", line)
		}
	}
}

func TestPrometheusExposesFirstContentHistogram(t *testing.T) {
	h := New(newDashboardTestStore(t))
	mux := http.NewServeMux()
	h.RegisterPrometheus(mux)

	histogram := &telemetry.StreamFirstContentHistogram{}
	h.SetStreamFirstContentHistogram(histogram)
	histogram.Observe(250 * time.Millisecond)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\nomniswitch_stream_first_content_seconds_count 1\n") ||
		!strings.Contains(rec.Body.String(), "\nomniswitch_stream_first_content_seconds_sum 0.25\n") {
		t.Fatalf("GET /metrics returned %d without first-content histogram:\n%s", rec.Code, rec.Body.String())
	}
}

func TestDashboardConfigTogglePreservesBody(t *testing.T) {
	st := newDashboardTestStore(t)
	mux := http.NewServeMux()
	New(st).RegisterRoutes(mux)

	body := `apiVersion: omniswitch.dev/v1
kind: GatewayConfig
routes:
  gpt-4o-mini:
    provider: openai
`
	createReq := httptest.NewRequest(http.MethodPost, "/api/configs", strings.NewReader(`{
		"name":"production-routing",
		"description":"prod",
		"format":"yaml",
		"body":`+strconvQuote(body)+`
	}`))
	createRec := httptest.NewRecorder()
	mux.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", createRec.Code, createRec.Body.String())
	}

	patchReq := httptest.NewRequest(http.MethodPatch, "/api/configs?name=production-routing", strings.NewReader(`{"enabled":false}`))
	patchRec := httptest.NewRecorder()
	mux.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("patch status = %d, body = %s", patchRec.Code, patchRec.Body.String())
	}

	records, err := st.ListGatewayConfigs(context.Background(), true)
	if err != nil {
		t.Fatalf("ListGatewayConfigs() error = %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records len = %d, want 1", len(records))
	}
	if records[0].Enabled {
		t.Fatalf("Enabled = true, want false")
	}
	if records[0].Body != body {
		t.Fatalf("body changed = %q, want %q", records[0].Body, body)
	}
}

func strconvQuote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(value) + `"`
}

func newDashboardTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}
