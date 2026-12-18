package automate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// AgentTaskDispatcher invokes agent-service's POST /api/v1/agent/autonomous/run endpoint
// when an AutomationType declares effect.agentTask instead of a direct action.
type AgentTaskDispatcher struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// AgentDispatchResult summarizes the autonomous background run returned by agent-service.
type AgentDispatchResult struct {
	RunID       string   `json:"id"`
	Status      string   `json:"status"`
	SessionID   string   `json:"sessionId"`
	Answer      string   `json:"answer"`
	ApprovalIDs []string `json:"approvalIds"`
	ErrorMsg    string   `json:"errorMessage"`
}

// Dispatch renders the prompt template with trigger variables and triggers a governed autonomous agent run.
func (d *AgentTaskDispatcher) Dispatch(
	ctx context.Context,
	ontology string,
	at *spec.AutomationType,
	triggerKind, objectType, pk string,
	vars map[string]any,
) (*AgentDispatchResult, error) {
	if d == nil || strings.TrimSpace(d.BaseURL) == "" {
		return nil, fmt.Errorf("agent-service URL (ONTO_AGENT_URL) is not configured for effect.agentTask")
	}
	if at == nil || at.Effect == nil || at.Effect.AgentTask == nil {
		return nil, fmt.Errorf("automation %q has no effect.agentTask", at.APIName)
	}
	task := at.Effect.AgentTask
	renderedAny, err := renderOne(task.Prompt, vars)
	if err != nil {
		return nil, fmt.Errorf("render agentTask prompt: %w", err)
	}
	prompt := strings.TrimSpace(fmt.Sprint(renderedAny))
	if prompt == "" {
		prompt = task.Prompt
	}

	payload := map[string]any{
		"ontology":       ontology,
		"automationName": at.APIName,
		"triggerKind":    triggerKind,
		"objectType":     objectType,
		"objectPk":       pk,
		"guardrailMode":  task.GuardrailMode,
		"prompt":         prompt,
		"maxTurns":       task.MaxTurns,
		"provider":       task.Provider,
		"model":          task.Model,
		"saveMemory":     task.SaveMemory,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	hc := d.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 90 * time.Second}
	}
	endpoint := strings.TrimRight(d.BaseURL, "/") + "/api/v1/agent/autonomous/run"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Actor", "automate:"+at.APIName)
	req.Header.Set("X-Actor-Kind", "SERVICE")
	if org := tenant.OrgFrom(ctx); org != "" {
		req.Header.Set(tenant.OrgHeader, org)
	}
	if tok := strings.TrimSpace(d.Token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("agent-service returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var res AgentDispatchResult
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
