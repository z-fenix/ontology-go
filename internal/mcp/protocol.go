// Package mcp exposes the ontology to AI agents over the Model Context Protocol, supporting
// both stateless Streamable HTTP revision 2026-07-28 and standard initialize-handshake revisions
// 2024-11-05, 2025-03-26, and 2025-11-25 via HMAC-signed stateless Mcp-Session-Id tokens.
package mcp

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
)

// Supported MCP protocol revisions.
const (
	ProtocolVersion         = "2026-07-28"
	ProtocolVersion20251125 = "2025-11-25"
	ProtocolVersion20250326 = "2025-03-26"
	ProtocolVersion20241105 = "2024-11-05"

	// SessionHeader carries the stateless HMAC-signed MCP session token for handshake revisions.
	SessionHeader = "Mcp-Session-Id"
)

// SupportedProtocolVersions enumerates every MCP revision accepted by this server, newest first.
var SupportedProtocolVersions = []string{
	ProtocolVersion,
	ProtocolVersion20251125,
	ProtocolVersion20250326,
	ProtocolVersion20241105,
}

// IsSupportedProtocolVersion reports whether v is one of the four supported MCP revisions.
func IsSupportedProtocolVersion(v string) bool {
	return slices.Contains(SupportedProtocolVersions, strings.TrimSpace(v))
}

func isHandshakeProtocolVersion(v string) bool {
	switch strings.TrimSpace(v) {
	case ProtocolVersion20241105, ProtocolVersion20250326, ProtocolVersion20251125:
		return true
	default:
		return false
	}
}

// _meta keys defined by the protocol.
const (
	MetaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	MetaClientInfo         = "io.modelcontextprotocol/clientInfo"
	MetaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	MetaServerInfo         = "io.modelcontextprotocol/serverInfo"
)

// JSON-RPC and MCP error codes.
const (
	CodeParseError                 = -32700
	CodeInvalidRequest             = -32600
	CodeMethodNotFound             = -32601
	CodeInvalidParams              = -32602
	CodeInternal                   = -32603
	CodeHeaderMismatch             = -32020
	CodeMissingClientCapability    = -32021
	CodeUnsupportedProtocolVersion = -32022
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (r *rpcRequest) isNotification() bool { return len(r.ID) == 0 || string(r.ID) == "null" }

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// requestMeta is the per-request metadata common to every modern request.
type requestMeta struct {
	ProtocolVersion    string                     `json:"io.modelcontextprotocol/protocolVersion"`
	ClientCapabilities map[string]json.RawMessage `json:"io.modelcontextprotocol/clientCapabilities"`
}

type baseParams struct {
	Meta *requestMeta `json:"_meta"`
	Name string       `json:"name"`
	URI  string       `json:"uri"`
}

// decodeHeaderValue undoes the "=?base64?...?=" sentinel used for non-ASCII header values.
func decodeHeaderValue(v string) (string, bool) {
	if strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?=") && len(v) >= len("=?base64??=") {
		b, err := base64.StdEncoding.DecodeString(v[len("=?base64?") : len(v)-2])
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	for _, r := range v {
		if r < 0x20 || r > 0x7e {
			return "", false
		}
	}
	return v, true
}

// Tool is a tool definition as returned by tools/list.
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// textResult is a completed tool result: human/LLM-readable text plus structured content.
func textResult(text string, structured any, isError bool) map[string]any {
	r := map[string]any{
		"resultType": "complete",
		"content":    []map[string]any{{"type": "text", "text": text}},
		"isError":    isError,
	}
	if structured != nil {
		r["structuredContent"] = structured
	}
	return r
}
