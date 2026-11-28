package proxy

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/omniswitch-dev/omniswitch/internal/adapter/mcp"
)

const (
	modernMCPVersion  = "2026-07-28"
	mcpVersionHeader  = "Mcp-Protocol-Version"
	mcpMethodHeader   = "Mcp-Method"
	mcpNameHeader     = "Mcp-Name"
	mcpVersionMeta    = "io.modelcontextprotocol/protocolVersion"
	mcpHeaderMismatch = -32020
	mcpBase64Prefix   = "=?base64?"
	mcpBase64Suffix   = "?="
)

// The modern metadata rules apply to requests, not legacy JSON-RPC responses
// or notifications whose header requirements are undefined in this revision.
func hasModernMCPRouting(header http.Header, req mcp.Request) bool {
	return req.HasID && req.Method != "" && (header.Get(mcpVersionHeader) == modernMCPVersion || mcpBodyVersion(req) == modernMCPVersion)
}

func validateMCPRoutingHeaders(header http.Header, req mcp.Request) error {
	if !hasModernMCPRouting(header, req) {
		return nil
	}
	if len(header.Values(mcpVersionHeader)) != 1 || header.Get(mcpVersionHeader) != modernMCPVersion || mcpBodyVersion(req) != modernMCPVersion {
		return errors.New("Mcp-Protocol-Version must match the request metadata")
	}
	if len(header.Values(mcpMethodHeader)) != 1 || header.Get(mcpMethodHeader) != req.Method {
		return errors.New("Mcp-Method must match the request method")
	}
	if name, required := mcpRoutingName(req); required {
		value, err := decodeMCPName(header.Get(mcpNameHeader))
		if len(header.Values(mcpNameHeader)) != 1 || name == "" || err != nil || name != value {
			return errors.New("Mcp-Name must match the request name or URI")
		}
	}
	return nil
}

func mcpBodyVersion(req mcp.Request) string {
	var version string
	_ = json.Unmarshal(mcpRequestMetadata(req)[mcpVersionMeta], &version)
	return version
}

// setMCPRoutingHeaders uses parsed fields after gateway routing has resolved
// the upstream tool name. Caller-supplied routing headers are not forwarded.
func setMCPRoutingHeaders(header http.Header, req mcp.Request) {
	header.Set(mcpVersionHeader, modernMCPVersion)
	header.Set(mcpMethodHeader, req.Method)
	header.Del(mcpNameHeader)
	if name, required := mcpRoutingName(req); required {
		header.Set(mcpNameHeader, encodeMCPName(name))
	}
}

// Tool schema headers are for the upstream that owns the tool. The gateway
// leaves them and the matching arguments unchanged for upstream validation.
func forwardMCPParamHeaders(out, incoming http.Header) {
	for name, values := range incoming {
		if name = http.CanonicalHeaderKey(name); strings.HasPrefix(name, "Mcp-Param-") {
			out[name] = append([]string(nil), values...)
		}
	}
}

func mcpRoutingName(req mcp.Request) (string, bool) {
	var field string
	switch req.Method {
	case "tools/call":
		return req.Params.Name, true
	case "prompts/get":
		field = "name"
	case "resources/read":
		field = "uri"
	default:
		return "", false
	}
	var name string
	_ = json.Unmarshal(req.ParamFields[field], &name)
	return name, true
}

func mcpRequestMetadata(req mcp.Request) map[string]json.RawMessage {
	var meta map[string]json.RawMessage
	_ = json.Unmarshal(req.ParamFields["_meta"], &meta)
	return meta
}

// Federated list pages are gateway-generated requests, so only copy the MCP
// lifecycle fields to each HTTP target. Trace context is injected separately.
func mcpClientMetadata(req mcp.Request) json.RawMessage {
	incoming := mcpRequestMetadata(req)
	meta := map[string]json.RawMessage{}
	for _, key := range []string{mcpVersionMeta, "io.modelcontextprotocol/clientInfo", "io.modelcontextprotocol/clientCapabilities"} {
		if value, ok := incoming[key]; ok {
			meta[key] = value
		}
	}
	encoded, _ := json.Marshal(meta)
	return encoded
}

func mcpEncodedName(value string) bool {
	return strings.HasPrefix(value, mcpBase64Prefix) && strings.HasSuffix(value, mcpBase64Suffix)
}

func encodeMCPName(value string) string {
	if strings.TrimSpace(value) != value || mcpEncodedName(value) || strings.ContainsFunc(value, func(r rune) bool {
		return r != '\t' && (r < ' ' || r > '~')
	}) {
		return mcpBase64Prefix + base64.StdEncoding.EncodeToString([]byte(value)) + mcpBase64Suffix
	}
	return value
}

func decodeMCPName(value string) (string, error) {
	if !mcpEncodedName(value) {
		if encodeMCPName(value) != value {
			return "", errors.New("Mcp-Name requires base64 encoding")
		}
		return value, nil
	}
	value = strings.TrimSuffix(strings.TrimPrefix(value, mcpBase64Prefix), mcpBase64Suffix)
	decoded, err := base64.StdEncoding.DecodeString(value)
	return string(decoded), err
}
