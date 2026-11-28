package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const listRequestBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func TestFederatedListQueriesTargetsConcurrently(t *testing.T) {
	fastResponded := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-fastResponded:
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"slow"}]}}`)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"fast"}]}}`)
		w.(http.Flusher).Flush()
		close(fastResponded)
	}))
	t.Cleanup(fast.Close)
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(unavailable.Close)
	h, err := NewMultiHandler(defaultEngine(t), nil, []TargetConfig{
		{Name: "first", Upstream: slow.URL, Timeout: 3 * time.Second},
		{Name: "offline", Upstream: unavailable.URL},
		{Name: "last", Upstream: fast.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)

	rec := serve(h, listRequestBody)
	var response struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode tools/list response: %v", err)
	}
	var names []string
	for _, tool := range response.Result.Tools {
		names = append(names, tool.Name)
	}
	if want := []string{"first__slow", "last__fast"}; rec.Code != http.StatusOK || !slices.Equal(names, want) {
		t.Fatalf("status and tools = %d, %v, want HTTP 200 and %v", rec.Code, names, want)
	}
}

type listRoundTripper func(*http.Request) (*http.Response, error)

func (f listRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFederatedListSharesTargetDeadlineAcrossPages(t *testing.T) {
	h, err := NewHandler(defaultEngine(t), nil, "http://upstream.example/mcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	var deadlines []time.Time
	h.client.Transport = listRoundTripper(func(r *http.Request) (*http.Response, error) {
		deadline, _ := r.Context().Deadline()
		deadlines = append(deadlines, deadline)
		payload := `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"second"}]}}`
		if len(deadlines) == 1 {
			payload = `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"first"}],"nextCursor":"next"}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})

	rec := serve(h, listRequestBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"default__second"`) {
		t.Fatalf("status/body = %d/%s, want the second page included", rec.Code, rec.Body)
	}
	if len(deadlines) != 2 || deadlines[0].IsZero() || !deadlines[0].Equal(deadlines[1]) {
		t.Fatalf("page deadlines = %v, want the same nonzero deadline", deadlines)
	}
}
