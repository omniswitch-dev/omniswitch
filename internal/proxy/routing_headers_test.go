package proxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const modernClientMeta = `{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test-client"},"io.modelcontextprotocol/clientCapabilities":{},"private.example/note":"caller-only"}`

func TestModernMCPRoutingHeadersAfterToolRewrite(t *testing.T) {
	for _, name := range []string{"search", "天気", "=?base64?literal?="} {
		t.Run(name, func(t *testing.T) {
			asEncodedHeader := func(value string) string {
				return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(value)) + "?="
			}
			upstreamName, clientName := name, "docs__"+name
			clientHeader, upstreamHeader := clientName, upstreamName
			if name == "天気" {
				clientHeader = asEncodedHeader(clientName)
			}
			if name != "search" {
				upstreamHeader = asEncodedHeader(upstreamName)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Method string `json:"method"`
					Params struct {
						Name      string            `json:"name"`
						Arguments map[string]string `json:"arguments"`
					} `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Method != "tools/call" || request.Params.Name != upstreamName ||
					r.Header.Get("Mcp-Protocol-Version") != "2026-07-28" || r.Header.Get("Mcp-Method") != "tools/call" || r.Header.Get("Mcp-Name") != upstreamHeader ||
					r.Header.Get("Mcp-Param-Region") != request.Params.Arguments["region"] || request.Params.Arguments["region"] != "west" {
					t.Errorf("upstream request = %+v, headers = %v, error = %v", request, r.Header, err)
					http.Error(w, "header or body mismatch", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"tool accepted"}]}}`)
			}))
			t.Cleanup(upstream.Close)
			defaultUpstream := &recordingUpstream{}
			h, err := NewMultiHandler(defaultEngine(t), nil, []TargetConfig{
				{Name: "main", Upstream: defaultUpstream.server(t).URL},
				{Name: "docs", Upstream: upstream.URL, Headers: map[string]string{"Mcp-Name": "static"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(h.Close)
			body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{"region":"west"},"_meta":%s}}`, clientName, modernClientMeta)
			rec := serve(h, body, "Mcp-Protocol-Version", "2026-07-28", "Mcp-Method", "tools/call", "Mcp-Name", clientHeader, "Mcp-Param-Region", "west")
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "tool accepted") || defaultUpstream.count() != 0 {
				t.Fatalf("tool call = %d %s, default target called %d times", rec.Code, rec.Body.String(), defaultUpstream.count())
			}
		})
	}
}

func TestModernMCPFederatedListPreservesClientMetadataAcrossPages(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
				Meta   struct {
					Version string          `json:"io.modelcontextprotocol/protocolVersion"`
					Client  json.RawMessage `json:"io.modelcontextprotocol/clientInfo"`
					Caps    json.RawMessage `json:"io.modelcontextprotocol/clientCapabilities"`
					Private string          `json:"private.example/note"`
				} `json:"_meta"`
			} `json:"params"`
		}
		err := json.NewDecoder(r.Body).Decode(&request)
		meta := request.Params.Meta
		if err != nil || request.Method != "tools/list" || r.Header.Get("Mcp-Method") != "tools/list" || r.Header.Get("Mcp-Name") != "" ||
			r.Header.Get("Mcp-Protocol-Version") != "2026-07-28" || meta.Version != "2026-07-28" ||
			string(meta.Client) != `{"name":"test-client"}` || string(meta.Caps) != `{}` || meta.Private != "" {
			t.Errorf("upstream request = %+v, headers = %v, error = %v", request, r.Header, err)
			http.Error(w, "header or metadata mismatch", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Params.Cursor {
		case "":
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"}],"nextCursor":"second"}}`)
		case "second":
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"read"}]}}`)
		default:
			http.Error(w, "unknown cursor", http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	h, err := NewHandler(defaultEngine(t), nil, upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":` + modernClientMeta + `}}`
	rec := serve(h, body, "Mcp-Protocol-Version", "2026-07-28", "Mcp-Method", "tools/list")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"default__search"`) || !strings.Contains(rec.Body.String(), `"default__read"`) {
		t.Fatalf("tool list = %d %s, want both pages", rec.Code, rec.Body.String())
	}
}

func TestModernMCPRejectsMismatchedStandardHeaders(t *testing.T) {
	upstream := &recordingUpstream{}
	h, err := NewHandler(defaultEngine(t), nil, upstream.server(t).URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	body := `{"jsonrpc":"2.0","id":7,"method":"resources/read","params":{"uri":"file:///weather.json","_meta":` + modernClientMeta + `}}`
	for _, mismatched := range []struct{ method, name string }{
		{"resources/read", "file:///different.json"},
		{"prompts/get", "file:///weather.json"},
	} {
		rec := serve(h, body, "Mcp-Protocol-Version", "2026-07-28", "Mcp-Method", mismatched.method, "Mcp-Name", mismatched.name)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32020`) || upstream.count() != 0 {
			t.Fatalf("response = %d %s, upstream got %d requests", rec.Code, rec.Body.String(), upstream.count())
		}
	}
	for _, headers := range [][]string{
		nil,
		{"Mcp-Protocol-Version", "2025-11-25", "Mcp-Method", "resources/read", "Mcp-Name", "file:///weather.json"},
	} {
		rec := serve(h, body, headers...)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32020`) || upstream.count() != 0 {
			t.Fatalf("modern body without matching version header: %d %s; upstream calls %d", rec.Code, rec.Body.String(), upstream.count())
		}
	}
}
