package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/agent"
)

// ServerClient speaks to agent-service (:8086) over REST + resumable SSE.
type ServerClient struct {
	BaseURL string
	Actor   string
	Groups  string
	Token   string
	HTTP    *http.Client
}

func newServerClient(baseURL, actor, groups, token string) *ServerClient {
	return &ServerClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Actor:   actor,
		Groups:  groups,
		Token:   token,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
	}
}

func (c *ServerClient) applyHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Actor != "" {
		req.Header.Set("X-Actor", c.Actor)
	}
	if c.Groups != "" {
		req.Header.Set("X-Actor-Groups", c.Groups)
	}
}

func (c *ServerClient) doJSON(ctx context.Context, method, path string, body any, dst any) error {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.applyHeaders(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("agent-service %s %s HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if dst != nil && len(raw) > 0 {
		return json.Unmarshal(raw, dst)
	}
	return nil
}

func (c *ServerClient) Health(ctx context.Context) bool {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, c.BaseURL+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (c *ServerClient) CreateSession(ctx context.Context, in agent.CreateSessionInput) (*agent.Session, error) {
	var sess agent.Session
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/agent/sessions", map[string]any{
		"ontology":       in.Ontology,
		"taskId":         in.TaskID,
		"surface":        agent.SurfaceCLI,
		"toolDomain":     in.ToolDomain,
		"permissionMode": in.PermissionMode,
		"provider":       in.Provider,
		"model":          in.Model,
		"title":          in.Title,
	}, &sess)
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func (c *ServerClient) GetSession(ctx context.Context, sessionID string) (map[string]any, error) {
	var out map[string]any
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/agent/sessions/"+sessionID, nil, &out)
	return out, err
}

func (c *ServerClient) SendMessage(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string, sync bool) (map[string]any, error) {
	var out map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/agent/sessions/"+sessionID+"/messages", map[string]any{
		"text":           text,
		"permissionMode": mode,
		"provider":       provider,
		"model":          model,
		"sync":           sync,
	}, &out)
	return out, err
}

func (c *ServerClient) DecideApproval(ctx context.Context, approvalID string, approve bool, note string, sync bool) (map[string]any, error) {
	var out map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/agent/approvals/"+approvalID+"/decide", map[string]any{
		"approve": approve,
		"note":    note,
		"sync":    sync,
	}, &out)
	return out, err
}

func (c *ServerClient) AnswerClarification(ctx context.Context, sessionID, clarificationID string, answers map[string]any, sync bool) (map[string]any, error) {
	var out map[string]any
	body := map[string]any{
		"answers": answers,
		"sync":    sync,
	}
	if strings.TrimSpace(clarificationID) != "" {
		body["clarificationId"] = strings.TrimSpace(clarificationID)
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/agent/sessions/"+sessionID+"/clarify", body, &out)
	return out, err
}

func (c *ServerClient) Compact(ctx context.Context, sessionID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/agent/sessions/"+sessionID+"/compact", map[string]any{}, nil)
}

func (c *ServerClient) Fork(ctx context.Context, sessionID string) (*agent.Session, error) {
	var sess agent.Session
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/agent/sessions/"+sessionID+"/fork", map[string]any{}, &sess)
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func (c *ServerClient) Abort(ctx context.Context, sessionID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/agent/sessions/"+sessionID+"/abort", map[string]any{}, nil)
}

func (c *ServerClient) ListSkills(ctx context.Context, ontology string) ([]agent.Skill, error) {
	var res struct {
		Skills []agent.Skill `json:"skills"`
	}
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/agent/skills?ontology="+ontology, nil, &res)
	return res.Skills, err
}

// StreamEvents opens a resumable SSE connection to /api/v1/agent/sessions/{id}/events.
func (c *ServerClient) StreamEvents(ctx context.Context, sessionID string, afterID int64) (<-chan agent.StreamEvent, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/v1/agent/sessions/"+sessionID+"/events", nil)
	if err != nil {
		return nil, err
	}
	c.applyHeaders(req)
	req.Header.Set("Accept", "text/event-stream")
	if afterID > 0 {
		req.Header.Set("Last-Event-ID", fmt.Sprintf("%d", afterID))
	}
	streamHTTP := &http.Client{Timeout: 0}
	resp, err := streamHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("SSE HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	ch := make(chan agent.StreamEvent, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if raw == "" {
				continue
			}
			var ev agent.StreamEvent
			if json.Unmarshal([]byte(raw), &ev) == nil {
				select {
				case ch <- ev:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ch, nil
}
