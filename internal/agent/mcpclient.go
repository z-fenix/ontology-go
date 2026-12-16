package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ExternalMCPServer configures one external MCP server connected via Streamable HTTP or CLI stdio.
type ExternalMCPServer struct {
	Name      string   `json:"name"`
	Transport string   `json:"transport"` // http | stdio
	URL       string   `json:"url,omitempty"`
	Command   []string `json:"command,omitempty"`
	Token     string   `json:"token,omitempty"`
}

// ExternalMCPManager discovers tools from configured external MCP servers and routes mcp__<server>__<tool> calls.
type ExternalMCPManager struct {
	servers map[string]ExternalMCPServer
	http    *http.Client

	mu    sync.RWMutex
	tools []ToolDef
}

// NewExternalMCPManager creates an external MCP client manager.
func NewExternalMCPManager(servers []ExternalMCPServer) *ExternalMCPManager {
	m := &ExternalMCPManager{
		servers: map[string]ExternalMCPServer{},
		http:    &http.Client{Timeout: 15 * time.Second},
	}
	for _, s := range servers {
		if s.Name != "" {
			if s.Transport == "" {
				if s.URL != "" {
					s.Transport = "http"
				} else if len(s.Command) > 0 {
					s.Transport = "stdio"
				}
			}
			m.servers[s.Name] = s
		}
	}
	return m
}

// ParseExternalMCPServers parses "name=http://host:port/mcp,other=https://..." env strings.
func ParseExternalMCPServers(raw string) []ExternalMCPServer {
	var out []ExternalMCPServer
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, target, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		name, target = strings.TrimSpace(name), strings.TrimSpace(target)
		if name == "" || target == "" {
			continue
		}
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			out = append(out, ExternalMCPServer{Name: name, Transport: "http", URL: target})
		} else {
			out = append(out, ExternalMCPServer{Name: name, Transport: "stdio", Command: strings.Fields(target)})
		}
	}
	return out
}

// ServerNames returns names of all configured external MCP servers.
func (m *ExternalMCPManager) ServerNames() []string {
	out := make([]string, 0, len(m.servers))
	for k := range m.servers {
		out = append(out, k)
	}
	return out
}

// Discover refreshes the cached list of tools from every configured external MCP server.
func (m *ExternalMCPManager) Discover(ctx context.Context, caller Caller) []ToolDef {
	if m == nil || len(m.servers) == 0 {
		return nil
	}
	var all []ToolDef
	for _, srv := range m.servers {
		resp, err := m.rpc(ctx, srv, caller, "tools/list", map[string]any{})
		if err != nil {
			continue
		}
		rawTools, _ := resp["tools"].([]any)
		for _, item := range rawTools {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, _ := tm["name"].(string)
			if name == "" {
				continue
			}
			desc, _ := tm["description"].(string)
			schema, _ := tm["inputSchema"].(map[string]any)
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			ro := false
			if ann, ok := tm["annotations"].(map[string]any); ok {
				ro, _ = ann["readOnlyHint"].(bool)
			}
			all = append(all, ToolDef{
				Name:                     "mcp__" + srv.Name + "__" + name,
				Description:              fmt.Sprintf("[MCP:%s] %s", srv.Name, desc),
				InputSchema:              schema,
				ReadOnly:                 ro,
				RequireHumanConfirmation: !ro,
				Category:                 "mcp",
			})
		}
	}
	m.mu.Lock()
	m.tools = all
	m.mu.Unlock()
	return all
}

// Tools returns the latest discovered external MCP tools.
func (m *ExternalMCPManager) Tools() []ToolDef {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ToolDef, len(m.tools))
	copy(out, m.tools)
	return out
}

// Call routes mcp__<server>__<tool> to the matching external MCP server.
func (m *ExternalMCPManager) Call(ctx context.Context, caller Caller, fullToolName string, args map[string]any) (string, bool) {
	rest := strings.TrimPrefix(fullToolName, "mcp__")
	srvName, toolName, ok := strings.Cut(rest, "__")
	if !ok {
		return fmt.Sprintf("invalid external MCP tool name %q", fullToolName), true
	}
	srv, ok := m.servers[srvName]
	if !ok {
		return fmt.Sprintf("external MCP server %q is not registered", srvName), true
	}
	res, err := m.rpc(ctx, srv, caller, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": args,
	})
	if err != nil {
		return fmt.Sprintf("MCP %s/%s failed: %v", srvName, toolName, err), true
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	isErr, _ := res["isError"].(bool)
	return string(b), isErr
}

func (m *ExternalMCPManager) rpc(ctx context.Context, srv ExternalMCPServer, caller Caller, method string, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"}
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	}
	body, _ := json.Marshal(payload)

	if srv.Transport == "stdio" && len(srv.Command) > 0 {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, srv.Command[0], srv.Command[1:]...)
		cmd.Stdin = bytes.NewReader(append(body, '\n'))
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
		var line []byte
		if sc.Scan() {
			line = append([]byte(nil), sc.Bytes()...)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if len(line) == 0 {
			return nil, fmt.Errorf("empty stdio MCP response from %s", srv.Name)
		}
		return decodeRPCResult(line)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", method)
	if n, ok := params["name"].(string); ok && n != "" {
		req.Header.Set("Mcp-Name", n)
	}
	if srv.Token != "" {
		req.Header.Set("Authorization", "Bearer "+srv.Token)
	} else if caller.RawAuthHeader != "" {
		req.Header.Set("Authorization", caller.RawAuthHeader)
	}
	if caller.ID != "" {
		req.Header.Set("X-Actor", caller.ID)
	}
	if len(caller.Groups) > 0 {
		req.Header.Set("X-Actor-Groups", joinComma(caller.Groups))
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return decodeRPCResult(raw)
}

func decodeRPCResult(raw []byte) (map[string]any, error) {
	var env struct {
		Result map[string]any `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", env.Error.Code, env.Error.Message)
	}
	if env.Result == nil {
		env.Result = map[string]any{}
	}
	return env.Result, nil
}
