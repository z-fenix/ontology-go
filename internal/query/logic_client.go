package query

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// HeaderAIProviderMode identifies whether an AIP Logic call ran in live or explicit replay mode.
const HeaderAIProviderMode = "X-AI-Provider-Mode"

type forwardAuthCtxKey struct{}

func withForwardAuth(ctx context.Context, authHeader string) context.Context {
	if strings.TrimSpace(authHeader) == "" {
		return ctx
	}
	return context.WithValue(ctx, forwardAuthCtxKey{}, authHeader)
}

func forwardAuthFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(forwardAuthCtxKey{}).(string)
	return v
}

// LogicInvokeInput supplies validated inputs to an AIP Logic (kind: llm) executor.
type LogicInvokeInput struct {
	Ontology        string         `json:"ontology"`
	Function        string         `json:"function"`
	Parameters      map[string]any `json:"parameters,omitempty"`
	ResolvedObjects map[string]any `json:"resolvedObjects,omitempty"`
	ProviderMode    string         `json:"providerMode,omitempty"`
	Model           string         `json:"model,omitempty"`
	ScenarioID      string         `json:"scenarioId,omitempty"`
}

// LogicInvokeOutput carries the structured output and provider metadata from an AIP Logic run.
type LogicInvokeOutput struct {
	Output       any     `json:"output"`
	ProviderMode string  `json:"providerMode"`
	Provider     string  `json:"provider,omitempty"`
	Model        string  `json:"model,omitempty"`
	InputTokens  int64   `json:"inputTokens,omitempty"`
	OutputTokens int64   `json:"outputTokens,omitempty"`
	CostCNY      float64 `json:"costCny,omitempty"`
	LatencyMS    int     `json:"latencyMs,omitempty"`
}

// LogicExecutor executes declarative read-only AIP Logic (kind: llm) functions.
type LogicExecutor interface {
	ExecuteLogic(ctx context.Context, c Caller, ont *spec.CompiledOntology, ft *spec.FunctionType, in LogicInvokeInput) (*LogicInvokeOutput, error)
}

// HTTPLogicExecutor delegates AIP Logic executions over HTTP to agent-service.
type HTTPLogicExecutor struct {
	BaseURL string
	Client  *http.Client
}

func (e *HTTPLogicExecutor) ExecuteLogic(ctx context.Context, c Caller, ont *spec.CompiledOntology, ft *spec.FunctionType, in LogicInvokeInput) (*LogicInvokeOutput, error) {
	if e == nil || strings.TrimSpace(e.BaseURL) == "" {
		return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED",
			"agent-service URL (ONTO_AGENT_URL) is not configured for AIP Logic function %q", ft.APIName)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/api/v1/agent/logic/%s/%s/execute", strings.TrimRight(e.BaseURL, "/"), ont.APIName, ft.APIName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if in.ProviderMode != "" {
		req.Header.Set(HeaderAIProviderMode, in.ProviderMode)
	}
	if authHdr := forwardAuthFrom(ctx); authHdr != "" {
		req.Header.Set("Authorization", authHdr)
	} else if c.ID != "" {
		req.Header.Set("X-Actor", c.ID)
		if c.Kind != "" {
			req.Header.Set("X-Actor-Kind", c.Kind)
		}
		if len(c.Groups) > 0 {
			req.Header.Set("X-Actor-Groups", strings.Join(c.Groups, ","))
		}
		if len(c.Roles) > 0 {
			req.Header.Set("X-Actor-Roles", strings.Join(c.Roles, ","))
		}
		if c.Clearance != "" {
			req.Header.Set("X-Actor-Clearance", c.Clearance)
		}
		if len(c.Markings) > 0 {
			req.Header.Set("X-Actor-Markings", strings.Join(c.Markings, ","))
		}
	}
	orgID := c.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	if orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	}
	if in.ScenarioID != "" {
		req.Header.Set("X-Onto-Scenario", in.ScenarioID)
	}

	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "AGENT_SERVICE_UNAVAILABLE", "call agent-service for AIP Logic %s: %v", ft.APIName, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		var errBody struct {
			ErrorCode string         `json:"errorCode"`
			Message   string         `json:"message"`
			Details   map[string]any `json:"details,omitempty"`
		}
		if json.Unmarshal(raw, &errBody) == nil && errBody.ErrorCode != "" {
			ae := apperr.New(resp.StatusCode, errBody.ErrorCode, "%s", errBody.Message)
			if len(errBody.Details) > 0 {
				ae = ae.WithDetails(errBody.Details)
			}
			return nil, ae
		}
		return nil, apperr.New(resp.StatusCode, "LOGIC_EXECUTION_FAILED", "%s", strings.TrimSpace(string(raw)))
	}
	var out LogicInvokeOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "AGENT_SERVICE_BAD_RESPONSE", "decode AIP Logic output: %v", err)
	}
	if hdrMode := resp.Header.Get(HeaderAIProviderMode); hdrMode != "" && out.ProviderMode == "" {
		out.ProviderMode = hdrMode
	}
	return &out, nil
}
