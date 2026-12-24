package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

const (
	promptAgentPrefix = "agent_"
	promptLogicPrefix = "logic_"
)

// PromptArgument describes one template parameter in prompts/list.
type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// Prompt describes one MCP Prompt template exposed by prompts/list.
type Prompt struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
}

var rePromptTemplateVar = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

func (s *Server) listPrompts(ont *spec.CompiledOntology) map[string]any {
	prompts := make([]Prompt, 0, len(ont.AgentTypes)+len(ont.FunctionTypes))

	agentNames := make([]string, 0, len(ont.AgentTypes))
	for name := range ont.AgentTypes {
		agentNames = append(agentNames, name)
	}
	sort.Strings(agentNames)
	for _, name := range agentNames {
		ag := ont.AgentTypes[name]
		if ag == nil {
			continue
		}
		title := strings.TrimSpace(ag.DisplayName)
		if title == "" {
			title = ag.APIName
		}
		desc := strings.TrimSpace(ag.Description)
		if desc == "" {
			desc = fmt.Sprintf("Governed AgentType %s prompt template on ontology %s.", ag.APIName, ont.APIName)
		}
		args := []PromptArgument{
			{
				Name:        "task",
				Description: "User question or operational task for this ontology agent.",
				Required:    true,
			},
		}
		ctxHint := "Optional primary key of an anchor object to attach authorized graph context."
		if len(ag.Capabilities.ObjectTypes) > 0 {
			ctxHint = fmt.Sprintf("Optional primary key of an anchor object (%s) to attach authorized graph context.",
				strings.Join(ag.Capabilities.ObjectTypes, ", "))
		}
		args = append(args, PromptArgument{
			Name:        "contextPk",
			Description: ctxHint,
			Required:    false,
		})
		if len(ag.Capabilities.ObjectTypes) != 1 {
			args = append(args, PromptArgument{
				Name:        "contextObjectType",
				Description: "Optional objectType for contextPk when multiple object types are allowed.",
				Required:    false,
			})
		}
		prompts = append(prompts, Prompt{
			Name:        promptAgentPrefix + ag.APIName,
			Title:       title,
			Description: desc,
			Arguments:   args,
		})
	}

	fnNames := make([]string, 0, len(ont.FunctionTypes))
	for name, ft := range ont.FunctionTypes {
		if ft != nil && ft.IsLLM() && ft.LLM != nil && ft.AI.ExposeToAgents {
			fnNames = append(fnNames, name)
		}
	}
	sort.Strings(fnNames)
	for _, name := range fnNames {
		ft := ont.FunctionTypes[name]
		title := strings.TrimSpace(ft.DisplayName)
		if title == "" {
			title = ft.APIName
		}
		desc := strings.TrimSpace(ft.Description)
		if desc == "" {
			desc = strings.TrimSpace(ft.AI.AgentHint)
		}
		if desc == "" {
			desc = fmt.Sprintf("Read-only AIP Logic prompt template for %s.", ft.APIName)
		}
		args := make([]PromptArgument, 0, len(ft.ParamOrder))
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			if fp == nil {
				continue
			}
			pdesc := strings.TrimSpace(fp.Description)
			if pdesc == "" {
				pdesc = strings.TrimSpace(fp.DisplayName)
			}
			if fp.Type.Kind == spec.FKindObjectRef && fp.Type.ObjectType != "" {
				suffix := fmt.Sprintf("Primary key of %s", fp.Type.ObjectType)
				if pdesc != "" {
					pdesc += " (" + suffix + ")"
				} else {
					pdesc = suffix
				}
			}
			args = append(args, PromptArgument{
				Name:        pn,
				Description: pdesc,
				Required:    fp.Required,
			})
		}
		prompts = append(prompts, Prompt{
			Name:        promptLogicPrefix + ft.APIName,
			Title:       title,
			Description: desc,
			Arguments:   args,
		})
	}

	return map[string]any{
		"resultType": "complete",
		"prompts":    prompts,
		"ttlMs":      60000,
		"cacheScope": "private",
	}
}

func (s *Server) getPrompt(ctx context.Context, h http.Header, ont *spec.CompiledOntology, name string, rawArgs map[string]any) (map[string]any, *protoErr) {
	if rawArgs == nil {
		rawArgs = map[string]any{}
	}
	if strings.HasPrefix(name, promptAgentPrefix) {
		agName := strings.TrimPrefix(name, promptAgentPrefix)
		ag := ont.AgentTypes[agName]
		if ag == nil {
			return nil, &protoErr{Code: CodeInvalidParams, Message: "unknown prompt: " + name}
		}
		return s.renderAgentPrompt(ctx, h, ont, ag, rawArgs)
	}
	if strings.HasPrefix(name, promptLogicPrefix) {
		fnName := strings.TrimPrefix(name, promptLogicPrefix)
		ft := ont.FunctionTypes[fnName]
		if ft == nil || !ft.IsLLM() || ft.LLM == nil || !ft.AI.ExposeToAgents {
			return nil, &protoErr{Code: CodeInvalidParams, Message: "unknown prompt: " + name}
		}
		return s.renderLogicPrompt(ctx, h, ont, ft, rawArgs)
	}
	return nil, &protoErr{Code: CodeInvalidParams, Message: "unknown prompt: " + name}
}

func (s *Server) renderAgentPrompt(ctx context.Context, h http.Header, ont *spec.CompiledOntology, ag *spec.AgentType, args map[string]any) (map[string]any, *protoErr) {
	task := promptArgString(args, "task")
	if task == "" {
		return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "task" is required`}
	}
	var b strings.Builder
	if sys := strings.TrimSpace(ag.SystemPrompt); sys != "" {
		b.WriteString(sys)
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "## Governance Profile (%s @ ontology %s v%d)\n", ag.APIName, ont.APIName, ont.Version)
	if ag.PermissionMode != "" {
		fmt.Fprintf(&b, "- Permission mode: %s\n", ag.PermissionMode)
	}
	if len(ag.Capabilities.ObjectTypes) > 0 {
		fmt.Fprintf(&b, "- Allowed objectTypes: %s\n", strings.Join(ag.Capabilities.ObjectTypes, ", "))
	}
	if len(ag.Capabilities.ActionTypes) > 0 {
		fmt.Fprintf(&b, "- Allowed actionTypes: %s\n", strings.Join(ag.Capabilities.ActionTypes, ", "))
	}
	if ctxPK := promptArgString(args, "contextPk"); ctxPK != "" {
		ctxOT := promptArgString(args, "contextObjectType")
		if ctxOT == "" && len(ag.Capabilities.ObjectTypes) > 0 {
			ctxOT = ag.Capabilities.ObjectTypes[0]
		}
		if ctxOT == "" {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "contextObjectType" is required with "contextPk"`}
		}
		if len(ag.Capabilities.ObjectTypes) > 0 && !containsString(ag.Capabilities.ObjectTypes, ctxOT) {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("objectType %q is outside agent %q capabilities", ctxOT, ag.APIName)}
		}
		if backend := s.backendFor(ont); backend != nil {
			out, err := backend.ObjectsContext(ctx, h, map[string]any{
				"seeds":     []map[string]any{{"type": ctxOT, "pk": ctxPK}},
				"maxHops":   1,
				"maxTokens": 2048,
			})
			if err != nil {
				var be *BackendError
				if errors.As(err, &be) && (be.Status == http.StatusNotFound || be.Status == http.StatusForbidden) {
					return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("context object %s/%s is not accessible", ctxOT, ctxPK)}
				}
				return nil, &protoErr{Code: CodeInternal, Message: "cannot load authorized context: " + err.Error()}
			}
			if md, ok := out["markdown"].(string); ok && strings.TrimSpace(md) != "" {
				b.WriteString("\n## Authorized Ontology Context\n")
				b.WriteString(md)
				b.WriteString("\n")
			}
		}
	}
	b.WriteString("\n## Task\n")
	b.WriteString(task)

	desc := strings.TrimSpace(ag.Description)
	if desc == "" {
		desc = fmt.Sprintf("AgentType %s prompt", ag.APIName)
	}
	return map[string]any{
		"resultType":  "complete",
		"description": desc,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": b.String(),
				},
			},
		},
	}, nil
}

func (s *Server) renderLogicPrompt(ctx context.Context, h http.Header, ont *spec.CompiledOntology, ft *spec.FunctionType, args map[string]any) (map[string]any, *protoErr) {
	resolved := map[string]any{}
	var seeds []map[string]any
	backend := s.backendFor(ont)

	for _, pn := range ft.ParamOrder {
		fp := ft.Parameters[pn]
		if fp == nil {
			continue
		}
		val, present := args[pn]
		strVal := promptArgString(args, pn)
		if fp.Required && (!present || strVal == "") {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("argument %q is required for prompt %s", pn, promptLogicPrefix+ft.APIName)}
		}
		if !present || strVal == "" {
			continue
		}
		if fp.Type.Kind == spec.FKindObjectRef && fp.Type.ObjectType != "" && backend != nil {
			obj, err := backend.GetObject(ctx, h, fp.Type.ObjectType, strVal)
			if err != nil {
				var be *BackendError
				if errors.As(err, &be) && (be.Status == http.StatusNotFound || be.Status == http.StatusForbidden) {
					return nil, &protoErr{
						Code:    CodeInvalidParams,
						Message: fmt.Sprintf("object %s/%s is not accessible to caller", fp.Type.ObjectType, strVal),
					}
				}
				return nil, &protoErr{Code: CodeInternal, Message: "cannot resolve object parameter: " + err.Error()}
			}
			resolved[pn] = obj
			seeds = append(seeds, map[string]any{"type": fp.Type.ObjectType, "pk": strVal})
		} else {
			resolved[pn] = val
		}
	}

	rendered := renderPromptTemplate(ft.LLM.Prompt.Template, args, resolved)
	var b strings.Builder
	if sys := strings.TrimSpace(ft.LLM.Prompt.System); sys != "" {
		b.WriteString(sys)
		b.WriteString("\n\n")
	}
	b.WriteString("STRICT READ-ONLY AIP LOGIC PROMPT: Do not mutate ontology objects.\n\n")
	b.WriteString(rendered)

	if ft.LLM.Prompt.ContextMaxHops > 0 && len(seeds) > 0 && backend != nil {
		maxTok := ft.LLM.Prompt.ContextMaxTokens
		if maxTok <= 0 {
			maxTok = 2048
		}
		if out, err := backend.ObjectsContext(ctx, h, map[string]any{
			"seeds":     seeds,
			"maxHops":   ft.LLM.Prompt.ContextMaxHops,
			"maxTokens": maxTok,
		}); err == nil {
			if md, ok := out["markdown"].(string); ok && strings.TrimSpace(md) != "" {
				b.WriteString("\n\n## Authorized Ontology Context\n")
				b.WriteString(md)
			}
		}
	}
	if len(ft.LLM.OutputSchema) > 0 {
		rawSchema, _ := json.MarshalIndent(ft.LLM.OutputSchema, "", "  ")
		b.WriteString("\n\n## Expected JSON Output Schema\n```json\n")
		b.WriteString(string(rawSchema))
		b.WriteString("\n```")
	}

	desc := strings.TrimSpace(ft.Description)
	if desc == "" {
		desc = strings.TrimSpace(ft.AI.AgentHint)
	}
	if desc == "" {
		desc = fmt.Sprintf("Read-only AIP Logic %s prompt", ft.APIName)
	}
	return map[string]any{
		"resultType":  "complete",
		"description": desc,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": b.String(),
				},
			},
		},
	}, nil
}

func renderPromptTemplate(tmpl string, params, resolved map[string]any) string {
	return rePromptTemplateVar.ReplaceAllStringFunc(tmpl, func(match string) string {
		m := rePromptTemplateVar.FindStringSubmatch(match)
		if len(m) < 2 {
			return match
		}
		path := strings.Split(m[1], ".")
		if len(path) == 1 {
			if v, ok := params[path[0]]; ok {
				return promptValString(v)
			}
			if v, ok := resolved[path[0]]; ok {
				return promptValString(v)
			}
			return ""
		}
		cur, ok := resolved[path[0]]
		if !ok {
			cur = params[path[0]]
		}
		for _, seg := range path[1:] {
			mp, ok := cur.(map[string]any)
			if !ok {
				return ""
			}
			if next, exists := mp[seg]; exists {
				cur = next
			} else if props, hasProps := mp["properties"].(map[string]any); hasProps {
				cur = props[seg]
			} else {
				return ""
			}
		}
		return promptValString(cur)
	})
}

func promptArgString(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(promptValString(v))
}

func promptValString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64, int, int64, bool:
		return fmt.Sprint(x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
