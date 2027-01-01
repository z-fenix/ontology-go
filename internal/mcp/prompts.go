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
	promptSkillPrefix = "skill_"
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
	prompts := make([]Prompt, 0, len(ont.AgentTypes)+len(ont.FunctionTypes)+len(ont.SkillTypes))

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

	// First-class versioned SkillTypes exposed as MCP slash prompts (skill_<apiName>).
	skillNames := make([]string, 0, len(ont.SkillTypes))
	for name, sk := range ont.SkillTypes {
		if sk != nil {
			skillNames = append(skillNames, name)
		}
	}
	sort.Strings(skillNames)
	for _, name := range skillNames {
		sk := ont.SkillTypes[name]
		title := strings.TrimSpace(sk.DisplayName)
		if title == "" {
			title = sk.APIName
		}
		desc := strings.TrimSpace(sk.Description)
		if desc == "" {
			desc = fmt.Sprintf("Governed ontology SOP skill %s on %s.", sk.APIName, ont.APIName)
		}
		prompts = append(prompts, Prompt{
			Name:        promptSkillPrefix + sk.APIName,
			Title:       title,
			Description: desc,
			Arguments: []PromptArgument{
				{
					Name:        "task",
					Description: "Optional operator focus or incident details to apply this SOP skill against.",
					Required:    false,
				},
				{
					Name:        "contextObjectType",
					Description: "Optional anchor objectType to inject caller-authorized ontology context.",
					Required:    false,
				},
				{
					Name:        "contextPk",
					Description: "Optional primary key of the anchor object to inject caller-authorized 1-hop context.",
					Required:    false,
				},
			},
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
	if strings.HasPrefix(name, promptSkillPrefix) {
		skName := strings.TrimPrefix(name, promptSkillPrefix)
		sk := ont.SkillTypes[skName]
		if sk == nil {
			return nil, &protoErr{Code: CodeInvalidParams, Message: "unknown prompt: " + name}
		}
		return s.renderSkillPrompt(ctx, h, ont, sk, rawArgs)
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

func (s *Server) renderSkillPrompt(ctx context.Context, h http.Header, ont *spec.CompiledOntology, sk *spec.SkillType, args map[string]any) (map[string]any, *protoErr) {
	title := strings.TrimSpace(sk.DisplayName)
	if title == "" {
		title = sk.APIName
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Skill Playbook: %s (%s @ ontology %s v%d)\n", title, sk.APIName, ont.APIName, ont.Version)
	if desc := strings.TrimSpace(sk.Description); desc != "" {
		b.WriteString(desc)
		b.WriteString("\n")
	}
	if when := strings.TrimSpace(sk.When); when != "" {
		fmt.Fprintf(&b, "\n**When to apply:** %s\n", when)
	}
	if len(sk.Triggers) > 0 {
		fmt.Fprintf(&b, "**Triggers:** %s\n", strings.Join(sk.Triggers, ", "))
	}

	if len(sk.Steps) > 0 {
		b.WriteString("\n## Standard Operating Procedure Steps\n")
		for idx, st := range sk.Steps {
			fmt.Fprintf(&b, "%d. **%s** (`%s`): %s", idx+1, st.Title, st.ID, st.Instruction)
			var refs []string
			if st.ActionType != "" {
				refs = append(refs, "action_"+st.ActionType)
			}
			if st.FunctionType != "" {
				refs = append(refs, "fn_"+st.FunctionType)
			}
			if len(refs) > 0 {
				fmt.Fprintf(&b, " — MCP tools: `%s`", strings.Join(refs, "`, `"))
			}
			b.WriteString("\n")
		}
	}

	if body := strings.TrimSpace(sk.Body); body != "" {
		b.WriteString("\n## Playbook Guidance\n")
		b.WriteString(body)
		b.WriteString("\n")
	}

	if len(sk.ActionTypes) > 0 || len(sk.FunctionTypes) > 0 {
		b.WriteString("\n## Authorized SOP Tool Checklist\n")
		for _, fn := range sk.FunctionTypes {
			fmt.Fprintf(&b, "- Read-only function: `fn_%s`\n", fn)
		}
		for _, act := range sk.ActionTypes {
			fmt.Fprintf(&b, "- Governed action: `action_%s`\n", act)
		}
	}

	if ctxPK := promptArgString(args, "contextPk"); ctxPK != "" {
		ctxOT := promptArgString(args, "contextObjectType")
		if ctxOT == "" {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "contextObjectType" is required with "contextPk"`}
		}
		if ont.ObjectTypes[ctxOT] == nil {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown objectType %q in ontology %s", ctxOT, ont.APIName)}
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
					return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("context object %s/%s is not accessible to caller", ctxOT, ctxPK)}
				}
				return nil, &protoErr{Code: CodeInternal, Message: "cannot load authorized skill context: " + err.Error()}
			}
			if md, ok := out["markdown"].(string); ok && strings.TrimSpace(md) != "" {
				b.WriteString("\n## Authorized Ontology Context\n")
				b.WriteString(md)
				b.WriteString("\n")
			}
		}
	}

	if task := promptArgString(args, "task"); task != "" {
		b.WriteString("\n## Operator Task\n")
		b.WriteString(task)
		b.WriteString("\n")
	}

	desc := strings.TrimSpace(sk.Description)
	if desc == "" {
		desc = fmt.Sprintf("SkillType %s SOP prompt", sk.APIName)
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
