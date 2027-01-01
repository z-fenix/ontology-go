package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/spec"
)

// BuildToolsForSession returns the exact, permission-scoped tool catalog exposed to the model.
// Invariants enforced here:
//   - Actions with exposeToAgents == false are NEVER added.
//   - Subagents (sess.ParentSessionID != "") NEVER receive subagent_run (max depth = 1).
//   - Sessions in which nobody can answer NEVER receive ask_clarification, see Session.answersQuestions.
//   - explorer & auditor subagents NEVER receive write/mutation tools.
//   - Dev workspace tools are ONLY added when sess.ToolDomain == DomainDev and rt.Workspace != nil.
func (rt *Runtime) BuildToolsForSession(ont *spec.CompiledOntology, sess *Session) []ToolDef {
	readOnlyRole := sess.PermissionMode == ModePlan || sess.SubagentRole == "explorer" || sess.SubagentRole == "auditor"
	effCaps := EffectiveSessionCapabilities(ont, sess)
	allowRead := true
	restrictActions := false
	allowedActionSet := map[string]bool{}
	restrictFns := false
	allowedFnSet := map[string]bool{}
	restrictMCP := false
	allowedMCPSet := map[string]bool{}
	if effCaps != nil {
		allowRead = effCaps.AllowReadTools
		if effCaps.ActionTypes != nil {
			restrictActions = true
			for _, a := range effCaps.ActionTypes {
				allowedActionSet[a] = true
			}
		}
		if effCaps.FunctionTypes != nil {
			restrictFns = true
			for _, fn := range effCaps.FunctionTypes {
				allowedFnSet[fn] = true
			}
		}
		if effCaps.MCPServers != nil {
			restrictMCP = true
			for _, srv := range effCaps.MCPServers {
				allowedMCPSet[srv] = true
			}
		}
	}
	var tools []ToolDef

	// 1. Core Ontology Read Tools (always safe, parallelizable; omitted if AgentType sets allowReadTools=false)
	if allowRead {
		tools = append(tools,
			ToolDef{
				Name:        "ontology_describe",
				Description: "Inspect ontology schema overview or full properties, links, and constraints of one ObjectType.",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"objectType": propStr("Optional ObjectType apiName; omit for concise catalog."),
				}),
			},
			ToolDef{
				Name:        "ontology_get",
				Description: "Fetch one ontology object by ObjectType and primary key under the caller's OpenFGA permissions.",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"objectType": propStr("ObjectType apiName (e.g. WorkbenchTask, SupplyAlert, Aircraft)."),
					"pk":         propStr("Primary key of the object."),
				}, "objectType", "pk"),
			},
			ToolDef{
				Name:        "ontology_search",
				Description: "Search objects of an ObjectType with optional structured Where filters and pageSize (max 100).",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"objectType": propStr("ObjectType apiName."),
					"where":      map[string]any{"type": "object", "description": "Filter DSL (eq, in, gt, gte, lt, lte, contains, and, or, not)."},
					"pageSize":   map[string]any{"type": "integer", "description": "Page size (default 20, max 100)."},
				}, "objectType"),
			},
			ToolDef{
				Name:        "ontology_aggregate",
				Description: "Compute SQL-pushed count/sum/avg/min/max aggregations grouped by properties.",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"objectType": propStr("ObjectType apiName."),
					"where":      map[string]any{"type": "object"},
					"groupBy":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"metrics":    map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				}, "objectType"),
			},
			ToolDef{
				Name:        "ontology_links",
				Description: "Traverse a named LinkType from one object to its related objects.",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"objectType": propStr("Source ObjectType apiName."),
					"pk":         propStr("Source primary key."),
					"link":       propStr("Link apiName."),
					"pageSize":   map[string]any{"type": "integer"},
				}, "objectType", "pk", "link"),
			},
			ToolDef{
				Name:        "ontology_context",
				Description: "Assemble a deterministic, permission-filtered, token-budgeted knowledge subgraph around seed objects.",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"seeds":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"maxHops":     map[string]any{"type": "integer"},
					"maxTokens":   map[string]any{"type": "integer"},
					"includeLogs": map[string]any{"type": "boolean"},
				}, "seeds"),
			},
			ToolDef{
				Name:        "ontology_interface_search",
				Description: "Search across local and cross-ontology federated ObjectTypes implementing a declared or imported InterfaceType (strictly read-only, dual-side security trimmed).",
				ReadOnly:    true, Category: "ontology",
				InputSchema: objSchema(map[string]any{
					"interfaceType":    propStr("InterfaceType apiName (local or '<alias>.<InterfaceType>')."),
					"where":            map[string]any{"type": "object", "description": "Optional filter DSL over interface properties."},
					"includeFederated": map[string]any{"type": "boolean", "description": "Include same-org federated implementers (default true)."},
					"pageSize":         map[string]any{"type": "integer", "description": "Page size (default 20, max 100)."},
				}, "interfaceType"),
			},
			ToolDef{
				Name:        "search_media_chunks",
				Description: "Search governed Media Sets documents (PDF/Excel/CSV/Markdown) with pgvector hybrid RAG under the caller's Tenant RLS, Restricted View, OpenFGA, and CBAC Markings permissions. Returns traceable citations like [filename · 第 N 页].",
				ReadOnly:    true, Category: "media",
				InputSchema: objSchema(map[string]any{
					"query":         propStr("Natural language or keyword search query."),
					"mediaSetId":    propStr("Optional Media Set ID or apiName filter."),
					"objectType":    propStr("Optional bound ObjectType filter."),
					"objectPk":      propStr("Optional bound object primary key filter."),
					"mode":          propStr("Search mode: hybrid (default), semantic, or keyword."),
					"embeddingMode": propStr("Optional explicit embedding mode: live (default) or deterministic."),
					"topK":          map[string]any{"type": "integer", "description": "Maximum matching chunks (default 6, max 20)."},
				}, "query"),
			},
			ToolDef{
				Name:        "scenario_list",
				Description: "List Copy-on-Write sandbox Scenarios visible to the caller.",
				ReadOnly:    true, Category: "scenario",
				InputSchema: objSchema(map[string]any{"status": propStr("Optional status filter: OPEN, PENDING_APPROVAL, COMMITTED.")}),
			},
			ToolDef{
				Name:        "scenario_diff",
				Description: "Inspect accumulated CoW Scenario edits, steps, and deferred side effects.",
				ReadOnly:    true, Category: "scenario",
				InputSchema: objSchema(map[string]any{"scenarioId": propStr("Scenario ID.")}, "scenarioId"),
			},
		)
	}

	// 1b. Declarative AgentType Knowledge Sources (Media Set RAG with PDF bbox citations)
	if allowRead && effCaps != nil && len(effCaps.KnowledgeSources) > 0 {
		msNames := make([]string, 0, len(effCaps.KnowledgeSources))
		for _, ks := range effCaps.KnowledgeSources {
			msNames = append(msNames, ks.MediaSet)
		}
		tools = append(tools, ToolDef{
			Name:        "knowledge_search",
			Description: fmt.Sprintf("Search this AgentType's bound Media Set knowledge sources (%s) under the caller's OpenFGA, Restricted View, and CBAC Markings permissions. Preserves PDF page numbers and normalized bbox coordinates for visual citation highlighting.", strings.Join(msNames, ", ")),
			ReadOnly:    true,
			Category:    "media",
			InputSchema: objSchema(map[string]any{
				"query":      propStr("Natural language or keyword query to retrieve relevant passages."),
				"mediaSetId": map[string]any{"type": "string", "enum": msNames, "description": "Optional specific bound Media Set to query; omit to search all bound knowledge sources."},
				"topK":       map[string]any{"type": "integer", "description": "Maximum passages per knowledge source (default from AgentType spec, max 20)."},
				"minScore":   map[string]any{"type": "number", "description": "Minimum relevance score threshold (0..1)."},
			}, "query"),
		})
	}

	// 1c. Governed Multimodal Object Media Inspection (auto-injected when any in-scope ObjectType has mediaReference or attachment)
	if allowRead {
		if mmTypes := multimodalObjectTypesForSession(ont, sess); len(mmTypes) > 0 {
			tools = append(tools, ToolDef{
				Name:        "inspect_object_media",
				Description: fmt.Sprintf("Load governed inline image (PNG/JPEG/WebP/GIF) or PDF visual blocks from a mediaReference, array<mediaReference>, or attachment property on authorized object types (%s) under caller OpenFGA, Restricted View, and CBAC Markings. Zero presigned URLs are sent externally; loaded visual content taints the session so subsequent writes require approval.", strings.Join(mmTypes, ", ")),
				ReadOnly:    true,
				Category:    "media",
				InputSchema: objSchema(map[string]any{
					"objectType": propStr("ObjectType apiName owning the mediaReference or attachment property."),
					"pk":         propStr("Primary key of the target object."),
					"property":   propStr("Property apiName of type mediaReference, array<mediaReference>, or attachment."),
					"maxPages":   map[string]any{"type": "integer", "description": "Maximum PDF pages allowed (1..20, default 20)."},
				}, "objectType", "pk", "property"),
			})
		}
	}

	// 2. Exposed Read-Only FunctionTypes
	if ont != nil {
		var fnNames []string
		for k, ft := range ont.FunctionTypes {
			if !ft.AI.ExposeToAgents {
				continue
			}
			if restrictFns && !allowedFnSet[k] {
				continue
			}
			fnNames = append(fnNames, k)
		}
		sort.Strings(fnNames)
		for _, k := range fnNames {
			ft := ont.FunctionTypes[k]
			props := map[string]any{}
			var req []string
			for _, pn := range ft.ParamOrder {
				p := ft.Parameters[pn]
				props[pn] = funcParamSchema(p)
				if p.Required {
					req = append(req, pn)
				}
			}
			desc := ft.Description
			if ft.AI.AgentHint != "" {
				desc += " " + ft.AI.AgentHint
			}
			tools = append(tools, ToolDef{
				Name:         "fn_" + strings.ReplaceAll(ft.APIName, ".", "__"),
				Description:  strings.TrimSpace(desc),
				InputSchema:  objSchema(props, req...),
				ReadOnly:     true,
				FunctionName: ft.APIName,
				Category:     "function",
			})
		}
	}

	// 3. Exposed Mutating ActionTypes (ONLY when not strictly read-only role)
	if ont != nil && !readOnlyRole {
		var actNames []string
		for k, at := range ont.ActionTypes {
			if !at.AI.ExposeToAgents {
				continue
			}
			if restrictActions && !allowedActionSet[k] {
				continue
			}
			actNames = append(actNames, k)
		}
		sort.Strings(actNames)
		for _, k := range actNames {
			at := ont.ActionTypes[k]
			props := map[string]any{}
			var req []string
			for _, pn := range at.ParamOrder {
				p := at.Parameters[pn]
				props[pn] = paramSchema(p)
				if p.Required {
					req = append(req, pn)
				}
			}
			desc := at.Description
			if at.AI.AgentHint != "" {
				desc += " " + at.AI.AgentHint
			}
			tools = append(tools, ToolDef{
				Name:                     "action_" + strings.ReplaceAll(at.APIName, ".", "__"),
				Description:              strings.TrimSpace(desc),
				InputSchema:              objSchema(props, req...),
				ReadOnly:                 false,
				RequireHumanConfirmation: at.AI.RequireHumanConfirmation,
				ActionName:               at.APIName,
				Category:                 "action",
			})
		}

		// Scenario management tools
		tools = append(tools,
			ToolDef{
				Name:        "scenario_create",
				Description: "Create an isolated Copy-on-Write Scenario sandbox for safe multi-step simulation.",
				ReadOnly:    false, Category: "scenario",
				InputSchema: objSchema(map[string]any{
					"name":        propStr("Human-readable scenario title."),
					"description": propStr("Purpose of this simulation."),
				}, "name"),
			},
			ToolDef{
				Name:                     "scenario_commit",
				Description:              "Propose and commit a Copy-on-Write Scenario into live baseline data (requires human approval).",
				ReadOnly:                 false,
				RequireHumanConfirmation: true,
				Category:                 "scenario",
				InputSchema:              objSchema(map[string]any{"scenarioId": propStr("Scenario ID to commit.")}, "scenarioId"),
			},
		)
	}

	// 4. Meta Tools (Skills, Spill Reader, Memory, and depth-1 Subagent)
	tools = append(tools,
		ToolDef{
			Name:        "domain_memory_search",
			Description: "Recall cross-session tenant/ontology/object domain knowledge and historical operational insights via pgvector semantic search.",
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"query":      propStr("Semantic or keyword query to search tenant domain memory."),
				"objectType": propStr("Optional bound ObjectType filter."),
				"objectPk":   propStr("Optional bound object primary key filter."),
				"topK":       map[string]any{"type": "integer", "description": "Maximum memory items (default 5)."},
			}, "query"),
		},
		ToolDef{
			Name:        "skill_load",
			Description: "Load the full instructions of a declarative ontology SkillType or domain SKILL.md playbook by name.",
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{"name": propStr("Skill name from the Available Domain Skills list.")}, "name"),
		},
		ToolDef{
			Name:        "tool_output_read",
			Description: "Read a byte window from an oversized spilled tool output (spillRef).",
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"spillId": propStr("The spillRef ID returned in a truncated tool output."),
				"offset":  map[string]any{"type": "integer", "description": "Byte offset (default 0)."},
				"limit":   map[string]any{"type": "integer", "description": "Max bytes to read (default 4096, max 12288)."},
			}, "spillId"),
		},
		ToolDef{
			Name:        "memory_save",
			Description: "Persist a concise user/ontology preference or convention across future sessions.",
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"key":     propStr("Short semantic key."),
				"content": propStr("Concise memory note."),
			}, "key", "content"),
		},
	)
	if sess.answersQuestions() {
		tools = append(tools, ToolDef{
			Name:        ToolAskClarification,
			Description: "Suspend the current turn and present a typed structured form to the user when required non-default parameters for an action or query are missing. Supports enum options, optionsFrom dynamic dropdowns hydrated under caller permissions, and numeric/pattern validation.",
			ReadOnly:    false, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"question":         propStr("Clear question explaining what missing information is needed."),
				"targetActionType": propStr("Optional ActionType apiName whose missing required parameters should be auto-included."),
				"fields": map[string]any{
					"type":        "array",
					"description": "Typed structured fields to ask the user (name, label, type, required, enum, optionsFrom, min, max, pattern).",
					"items":       map[string]any{"type": "object"},
				},
			}, "question"),
		})
	}
	if sess.ParentSessionID == "" {
		tools = append(tools, ToolDef{
			Name:        "subagent_run",
			Description: "Spawn an isolated child agent (explorer, scenario_planner, or auditor) under the caller's exact permissions (max depth=1).",
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"role":   map[string]any{"type": "string", "enum": []string{"explorer", "scenario_planner", "auditor"}, "description": "Specialized subagent role."},
				"prompt": propStr("Self-contained research, planning, or audit prompt."),
			}, "role", "prompt"),
		})
	}
	if effCaps != nil && len(effCaps.SubAgents) > 0 && len(sess.DelegationChain) < maxDelegationDepth {
		tools = append(tools, ToolDef{
			Name:        "delegate_agent",
			Description: fmt.Sprintf("Delegate a sub-task to a declared specialist AgentType (%s) with strict capability intersection (parent ∩ child ∩ caller), inherited taint state, and shared session budgets.", strings.Join(effCaps.SubAgents, ", ")),
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"agentType": map[string]any{"type": "string", "enum": effCaps.SubAgents, "description": "Target specialist AgentType declared in capabilities.subAgents."},
				"prompt":    propStr("Self-contained task instructions for the specialist AgentType."),
			}, "agentType", "prompt"),
		})
		tools = append(tools, ToolDef{
			Name:        ToolDelegateParallelReadOnly,
			Description: fmt.Sprintf("Fan out 1 to %d concurrent read-only (ModePlan hard-locked) specialist sub-agents (%s) with strict capability/Marking/Purpose intersection and shared parent token/CNY quota.", maxParallelReadOnlyBranches, strings.Join(effCaps.SubAgents, ", ")),
			ReadOnly:    true, Category: "meta",
			InputSchema: objSchema(map[string]any{
				"tasks": map[string]any{
					"type":     "array",
					"minItems": 1,
					"maxItems": maxParallelReadOnlyBranches,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"label":     propStr("Optional short label for this parallel read-only branch."),
							"agentType": map[string]any{"type": "string", "enum": effCaps.SubAgents},
							"prompt":    propStr("Self-contained read-only research or analysis prompt."),
						},
						"required": []string{"agentType", "prompt"},
					},
				},
			}, "tasks"),
		})
	}

	// 5. Dev-mode Workspace Jail Tools (CLI / explicit Dev domain ONLY)
	if sess.ToolDomain == DomainDev && rt.Workspace != nil {
		tools = append(tools,
			ToolDef{
				Name:        "fs_read",
				Description: "Read lines from a file inside the jailed workspace (required before fs_edit).",
				ReadOnly:    true, Category: "dev",
				InputSchema: objSchema(map[string]any{
					"path":      propStr("Relative path inside workspace."),
					"startLine": map[string]any{"type": "integer"},
					"endLine":   map[string]any{"type": "integer"},
				}, "path"),
			},
			ToolDef{
				Name:        "fs_glob",
				Description: "Find files matching a glob pattern inside the workspace.",
				ReadOnly:    true, Category: "dev",
				InputSchema: objSchema(map[string]any{"pattern": propStr("Glob pattern, e.g. *.yaml or **/*.go.")}, "pattern"),
			},
			ToolDef{
				Name:        "fs_grep",
				Description: "Search text files in the workspace matching a regular expression.",
				ReadOnly:    true, Category: "dev",
				InputSchema: objSchema(map[string]any{
					"pattern": propStr("Go regular expression."),
					"dir":     propStr("Optional relative subdirectory."),
				}, "pattern"),
			},
		)
		if !readOnlyRole {
			tools = append(tools,
				ToolDef{
					Name:                     "fs_edit",
					Description:              "Edit a file inside the workspace using exact string replacement (requires prior fs_read and human Unified Diff approval).",
					ReadOnly:                 false,
					RequireHumanConfirmation: true,
					Category:                 "dev",
					InputSchema: objSchema(map[string]any{
						"path":       propStr("Relative path inside workspace."),
						"old_string": propStr("Exact text to replace (must occur once)."),
						"new_string": propStr("Replacement text."),
					}, "path", "old_string", "new_string"),
				},
				ToolDef{
					Name:                     "fs_write",
					Description:              "Create or overwrite a file inside the workspace (requires human Unified Diff approval).",
					ReadOnly:                 false,
					RequireHumanConfirmation: true,
					Category:                 "dev",
					InputSchema: objSchema(map[string]any{
						"path":    propStr("Relative path inside workspace."),
						"content": propStr("Full file contents."),
					}, "path", "content"),
				},
				ToolDef{
					Name:        "bash_exec",
					Description: "Run a shell command in the workspace root (read-only allowlist auto-runs in auto_safe mode; all other commands require human approval).",
					ReadOnly:    false,
					Category:    "dev",
					InputSchema: objSchema(map[string]any{
						"command": propStr("Command to execute."),
					}, "command"),
				},
			)
		}
	}

	// 6. External MCP Tools
	if rt.ExternalMCP != nil {
		for _, mt := range rt.ExternalMCP.Tools() {
			if readOnlyRole && !mt.ReadOnly {
				continue
			}
			if restrictMCP && !allowedMCPSet[mt.MCPServer] {
				continue
			}
			tools = append(tools, mt)
		}
	}

	return tools
}

// resolveFederatedObjectTarget splits "<alias>.<ObjectType>" or "<upstreamOnt>.<ObjectType>"
// into (targetOntology, remoteObjectType, alias, isFederated). Local objectTypes return ("", objectType, "", false).
func resolveFederatedObjectTarget(ont *spec.CompiledOntology, objectType string) (targetOnt, remoteType, alias string, isFed bool) {
	prefix, name, hasDot := strings.Cut(strings.TrimSpace(objectType), ".")
	if !hasDot || ont == nil {
		return "", strings.TrimSpace(objectType), "", false
	}
	for _, imp := range ont.Imports {
		if imp.Alias == prefix || imp.Ontology == prefix {
			return imp.Ontology, name, imp.Alias, true
		}
	}
	if impOT := ont.ImportedObjectTypes[prefix+"."+name]; impOT != nil {
		return impOT.Ontology, impOT.APIName, impOT.Alias, true
	}
	return "", strings.TrimSpace(objectType), "", false
}

// objectTypeAllowedByAgent verifies an AgentType's (or delegated session's intersected) capabilities.objectTypes
// allowlist, supporting local ObjectTypes, @InterfaceTypes, and federated <alias>.<ObjectType> / @<alias>.<InterfaceType>.
func objectTypeAllowedByAgent(ont *spec.CompiledOntology, sess *Session, objectType string) error {
	if ont == nil || sess == nil || objectType == "" {
		return nil
	}
	effCaps := EffectiveSessionCapabilities(ont, sess)
	if effCaps == nil || effCaps.ObjectTypes == nil {
		return nil
	}
	reqTargetOnt, reqRemoteType, reqAlias, isFed := resolveFederatedObjectTarget(ont, objectType)
	for _, allowed := range effCaps.ObjectTypes {
		if allowed == objectType {
			return nil
		}
		if isFed && strings.Contains(allowed, ".") && !strings.HasPrefix(allowed, "@") {
			aOnt, aRemote, aAlias, aFed := resolveFederatedObjectTarget(ont, allowed)
			if aFed && aRemote == reqRemoteType && (aOnt == reqTargetOnt || (aAlias != "" && aAlias == reqAlias)) {
				return nil
			}
		}
		if strings.HasPrefix(allowed, "@") {
			ifaceName := strings.TrimPrefix(allowed, "@")
			if !isFed {
				if ot := ont.ObjectTypes[objectType]; ot != nil {
					for _, impl := range ot.Implements {
						if impl == ifaceName {
							return nil
						}
					}
				}
			}
		}
	}
	return fmt.Errorf("CAPABILITY_DENIED: agentType %q is not authorized to read objectType %q", sess.AgentType, objectType)
}

func interfaceTypeAllowedByAgent(ont *spec.CompiledOntology, sess *Session, ifaceName string) error {
	if ont == nil || sess == nil || ifaceName == "" {
		return nil
	}
	effCaps := EffectiveSessionCapabilities(ont, sess)
	if effCaps == nil || effCaps.ObjectTypes == nil {
		return nil
	}
	clean := strings.TrimPrefix(strings.TrimSpace(ifaceName), "@")
	for _, allowed := range effCaps.ObjectTypes {
		if strings.TrimPrefix(allowed, "@") == clean {
			return nil
		}
	}
	return fmt.Errorf("CAPABILITY_DENIED: agentType %q is not authorized to query interfaceType %q", sess.AgentType, clean)
}

// multimodalObjectTypesForSession returns the sorted list of in-scope ObjectTypes that declare
// at least one mediaReference, array<mediaReference>, or attachment property.
func multimodalObjectTypesForSession(ont *spec.CompiledOntology, sess *Session) []string {
	if ont == nil {
		return nil
	}
	var out []string
	for name, ot := range ont.ObjectTypes {
		if ot == nil {
			continue
		}
		if err := objectTypeAllowedByAgent(ont, sess, name); err != nil {
			continue
		}
		hasMM := false
		for _, pd := range ot.Properties {
			if pd != nil && spec.IsMultimodalPropertyType(pd.Type) {
				hasMM = true
				break
			}
		}
		if hasMM {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func agentClientHeader(agentOrFn string) string {
	name := strings.TrimSpace(agentOrFn)
	if name == "" {
		return "agent/aip-runtime"
	}
	return "agent/" + name
}

// executeReadOnlyTool runs any read-only tool and returns (outputText, isError).
func (rt *Runtime) executeReadOnlyTool(ctx context.Context, ont *spec.CompiledOntology, sess *Session, caller Caller, tool ToolDef, args map[string]any) (string, bool) {
	backend := rt.backendFor(sess.Ontology)
	hdrs := caller.Headers(sess.ActiveScenarioID)
	if hdrs.Get("X-Onto-Client") == "" {
		hdrs.Set("X-Onto-Client", agentClientHeader(sess.AgentType))
	}

	if otArg := strArg(args, "objectType"); otArg != "" {
		switch tool.Name {
		case "ontology_get", "ontology_search", "ontology_aggregate", "ontology_links":
			if err := objectTypeAllowedByAgent(ont, sess, otArg); err != nil {
				return err.Error(), true
			}
		}
	}
	if tool.Name == "ontology_interface_search" {
		if err := interfaceTypeAllowedByAgent(ont, sess, strArg(args, "interfaceType")); err != nil {
			return err.Error(), true
		}
	}

	resolveTargetBackend := func(otArg string) (*mcp.Backend, string, string) {
		targetOnt, remoteType, _, isFed := resolveFederatedObjectTarget(ont, otArg)
		if isFed && targetOnt != "" {
			return rt.backendFor(targetOnt), remoteType, targetOnt
		}
		return backend, otArg, sess.Ontology
	}

	switch tool.Name {
	case "ontology_describe":
		otArg := strArg(args, "objectType")
		if targetOnt, remoteType, _, isFed := resolveFederatedObjectTarget(ont, otArg); isFed && ont != nil {
			if imp := ont.ImportedObjectTypes[targetOnt+"."+remoteType]; imp != nil {
				b, _ := json.MarshalIndent(imp, "", "  ")
				return string(b), false
			}
		}
		_, md := mcp.Describe(ont, otArg)
		return md, false

	case "ontology_get":
		tb, targetType, targetOnt := resolveTargetBackend(strArg(args, "objectType"))
		out, err := tb.GetObject(ctx, hdrs, targetType, strArg(args, "pk"))
		if err == nil && out != nil && targetOnt != sess.Ontology {
			out["_ontology"] = targetOnt
		}
		return formatBackendOut(out, err)

	case "ontology_search":
		tb, targetType, targetOnt := resolveTargetBackend(strArg(args, "objectType"))
		body := map[string]any{}
		if w, ok := args["where"].(map[string]any); ok && w != nil {
			body["where"] = w
		}
		ps := intArgVal(args, "pageSize")
		if ps <= 0 {
			ps = 20
		} else if ps > 100 {
			ps = 100
		}
		body["pageSize"] = ps
		out, err := tb.Search(ctx, hdrs, targetType, body)
		if err == nil && out != nil && targetOnt != sess.Ontology {
			out["_ontology"] = targetOnt
		}
		return formatBackendOut(out, err)

	case "ontology_aggregate":
		tb, targetType, targetOnt := resolveTargetBackend(strArg(args, "objectType"))
		body := map[string]any{}
		for _, k := range []string{"where", "groupBy", "metrics", "limit"} {
			if v, ok := args[k]; ok {
				body[k] = v
			}
		}
		out, err := tb.Aggregate(ctx, hdrs, targetType, body)
		if err == nil && out != nil && targetOnt != sess.Ontology {
			out["_ontology"] = targetOnt
		}
		return formatBackendOut(out, err)

	case "ontology_links":
		tb, targetType, targetOnt := resolveTargetBackend(strArg(args, "objectType"))
		out, err := tb.Links(ctx, hdrs, targetType, strArg(args, "pk"), strArg(args, "link"), intArgVal(args, "pageSize"))
		if err == nil && out != nil && targetOnt != sess.Ontology {
			out["_ontology"] = targetOnt
		}
		return formatBackendOut(out, err)

	case "ontology_interface_search":
		ifaceName := strings.TrimPrefix(strings.TrimSpace(strArg(args, "interfaceType")), "@")
		if ifaceName == "" {
			return "interfaceType is required", true
		}
		body := map[string]any{"includeFederated": true}
		if incFed, ok := args["includeFederated"].(bool); ok {
			body["includeFederated"] = incFed
		}
		if w, ok := args["where"].(map[string]any); ok && w != nil {
			body["where"] = w
		}
		ps := intArgVal(args, "pageSize")
		if ps <= 0 {
			ps = 20
		} else if ps > 100 {
			ps = 100
		}
		body["pageSize"] = ps
		// If querying an imported upstream interface `<alias>.<Iface>`, route to the provider ontology
		// with includeFederated=true so both provider and downstream implementers are searched.
		if alias, remoteIface, hasDot := strings.Cut(ifaceName, "."); hasDot && ont != nil {
			for _, imp := range ont.Imports {
				if imp.Alias == alias || imp.Ontology == alias {
					out, err := rt.backendFor(imp.Ontology).InterfaceSearch(ctx, hdrs, remoteIface, body)
					return formatBackendOut(out, err)
				}
			}
		}
		out, err := backend.InterfaceSearch(ctx, hdrs, ifaceName, body)
		return formatBackendOut(out, err)

	case "ontology_context":
		out, err := backend.ObjectsContext(ctx, hdrs, args)
		if err != nil {
			return formatBackendOut(out, err)
		}
		if md, ok := out["markdown"].(string); ok && md != "" {
			return md, false
		}
		return formatBackendOut(out, nil)

	case "knowledge_search":
		return rt.executeKnowledgeSearch(ctx, ont, sess, backend, hdrs, args)

	case "search_media_chunks":
		effCaps := EffectiveSessionCapabilities(ont, sess)
		reqMS := strings.TrimSpace(strArg(args, "mediaSetId"))
		if effCaps != nil && len(effCaps.KnowledgeSources) > 0 {
			if reqMS != "" {
				allowed := false
				for _, ks := range effCaps.KnowledgeSources {
					if ks.MediaSet == reqMS {
						allowed = true
						break
					}
				}
				if !allowed {
					return fmt.Sprintf("CAPABILITY_DENIED: mediaSet %q is not in agentType %q knowledgeSources", reqMS, sess.AgentType), true
				}
			} else {
				return rt.executeKnowledgeSearch(ctx, ont, sess, backend, hdrs, args)
			}
		}
		body := map[string]any{
			"query": strArg(args, "query"),
		}
		for _, k := range []string{"mediaSetId", "objectType", "objectPk", "mode", "embeddingMode"} {
			if v := strings.TrimSpace(strArg(args, k)); v != "" {
				body[k] = v
			}
		}
		topK := intArgVal(args, "topK")
		if topK <= 0 {
			topK = 6
		} else if topK > 20 {
			topK = 20
		}
		body["topK"] = topK
		out, err := backend.SearchMediaChunks(ctx, hdrs, body)
		return formatBackendOut(out, err)

	case "scenario_list":
		out, err := backend.ListScenarios(ctx, hdrs, strArg(args, "status"))
		return formatBackendOut(out, err)

	case "scenario_diff":
		out, err := backend.GetScenario(ctx, hdrs, strArg(args, "scenarioId"))
		return formatBackendOut(out, err)

	case "domain_memory_search":
		if rt.DomainGov == nil {
			return `{"hits":[]}`, false
		}
		q := strings.TrimSpace(strArg(args, "query"))
		if q == "" {
			return "query is required", true
		}
		topK := intArgVal(args, "topK")
		if topK <= 0 {
			topK = 5
		}
		found := map[string]any{"query": q}
		qVec, err := rt.embed(ctx, "", q)
		if err != nil {
			found["note"] = "only memories containing the query text were searched: " + err.Error()
		}
		memCtx := WithMemoryAccess(ctx, MemoryAccessScope{
			Enforce:         true,
			CallerMarkings:  caller.Markings,
			ExcludeExpired:  true,
			ExcludeRejected: true,
			AllowedStatuses: []string{MemoryStatusVerified},
		})
		hits, err := rt.DomainGov.SearchDomainMemories(memCtx, sess.Ontology, q, qVec, strArg(args, "objectType"), strArg(args, "objectPk"), topK)
		if err != nil {
			return err.Error(), true
		}
		found["hits"] = hits
		b, _ := json.Marshal(found)
		return string(b), false

	case "skill_load":
		sk, ok := LoadSkillForSession(ont, sess, rt.Skills, strArg(args, "name"))
		if !ok {
			return fmt.Sprintf("skill %q not found", strArg(args, "name")), true
		}
		return fmt.Sprintf("# Skill: %s\n%s\n\n%s", sk.Name, sk.Description, sk.Body), false

	case "tool_output_read":
		sp, err := rt.Store.GetSpill(ctx, strArg(args, "spillId"))
		if err != nil || sp.SessionID != sess.SessionID {
			return fmt.Sprintf("spill %q not found in this session", strArg(args, "spillId")), true
		}
		off := intArgVal(args, "offset")
		lim := intArgVal(args, "limit")
		if off < 0 {
			off = 0
		}
		if lim <= 0 || lim > ToolSpillThresholdBytes {
			lim = 4096
		}
		if off >= len(sp.Content) {
			return fmt.Sprintf("offset %d >= total length %d", off, len(sp.Content)), false
		}
		end := min(len(sp.Content), off+lim)
		return fmt.Sprintf("[spill %s bytes %d..%d of %d]\n%s", sp.SpillID, off, end, len(sp.Content), sp.Content[off:end]), false

	case "memory_save":
		k := strings.TrimSpace(strArg(args, "key"))
		v := strings.TrimSpace(strArg(args, "content"))
		if k == "" || v == "" {
			return "key and content are required", true
		}
		if err := rt.Store.UpsertMemory(ctx, MemoryEntry{
			UserID: caller.ID, Ontology: sess.Ontology, Scope: "user", Key: k, Content: v,
		}); err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf(`{"saved":true,"key":%q}`, k), false

	case "subagent_run":
		return rt.runSubagentTool(ctx, sess, caller, strArg(args, "role"), strArg(args, "prompt"))

	case "delegate_agent":
		return rt.runDelegatedAgentTool(ctx, ont, sess, caller, strArg(args, "agentType"), strArg(args, "prompt"))

	case ToolDelegateParallelReadOnly:
		return rt.runParallelReadOnlyDelegationTool(ctx, ont, sess, caller, args)

	case "fs_read":
		if rt.Workspace == nil {
			return "dev workspace is not enabled", true
		}
		txt, err := rt.Workspace.Read(sess.SessionID, strArg(args, "path"), intArgVal(args, "startLine"), intArgVal(args, "endLine"))
		if err != nil {
			return err.Error(), true
		}
		return txt, false

	case "fs_glob":
		if rt.Workspace == nil {
			return "dev workspace is not enabled", true
		}
		files, err := rt.Workspace.Glob(strArg(args, "pattern"), 100)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(map[string]any{"count": len(files), "files": files}, "", "  ")
		return string(b), false

	case "fs_grep":
		if rt.Workspace == nil {
			return "dev workspace is not enabled", true
		}
		hits, err := rt.Workspace.Grep(strArg(args, "pattern"), strArg(args, "dir"), 80)
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(map[string]any{"count": len(hits), "matches": hits}, "", "  ")
		return string(b), false
	}

	if tool.FunctionName != "" {
		out, err := backend.ExecuteFunction(ctx, hdrs, tool.FunctionName, args)
		return formatBackendOut(out, err)
	}
	if strings.HasPrefix(tool.Name, "mcp__") && rt.ExternalMCP != nil {
		return rt.ExternalMCP.Call(ctx, tool.Name, args)
	}
	return fmt.Sprintf("unknown read-only tool %q", tool.Name), true
}

func formatBackendOut(out map[string]any, err error) (string, bool) {
	if err != nil {
		return err.Error(), true
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b), false
}

func objSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func propStr(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func paramSchema(p *spec.ActionParam) map[string]any {
	switch p.Type.Kind {
	case spec.KindObjectRef:
		if p.Type.Interface != "" {
			return objSchema(map[string]any{
				"type": propStr("Concrete object type implementing @" + p.Type.Interface),
				"pk":   propStr("Primary key"),
			}, "type", "pk")
		}
		return propStr("Primary key of " + p.Type.ObjectType)
	case spec.KindObjectRefList:
		if p.Type.Interface != "" {
			return map[string]any{
				"type": "array",
				"items": objSchema(map[string]any{
					"type": propStr("Concrete object type implementing @" + p.Type.Interface),
					"pk":   propStr("Primary key"),
				}, "type", "pk"),
			}
		}
		return map[string]any{"type": "array", "items": propStr("Primary key of " + p.Type.ObjectType)}
	case spec.KindObjectSet:
		return map[string]any{"type": "object", "description": "Composable ObjectSet AST"}
	default:
		return toolTypeRefJSONSchema(p.Type.ToTypeRef(), p.Fields, p.FieldOrder)
	}
}

func funcParamSchema(p *spec.FunctionParam) map[string]any {
	switch p.Type.Kind {
	case spec.FKindObjectRef:
		if p.Type.Interface != "" {
			return objSchema(map[string]any{
				"type": propStr("Concrete object type implementing @" + p.Type.Interface),
				"pk":   propStr("Primary key"),
			}, "type", "pk")
		}
		return propStr("Primary key of " + p.Type.ObjectType)
	case spec.FKindObjectRefList:
		if p.Type.Interface != "" {
			return map[string]any{
				"type": "array",
				"items": objSchema(map[string]any{
					"type": propStr("Concrete object type implementing @" + p.Type.Interface),
					"pk":   propStr("Primary key"),
				}, "type", "pk"),
			}
		}
		return map[string]any{"type": "array", "items": propStr("Primary key of " + p.Type.ObjectType)}
	case spec.FKindObjectSet:
		return map[string]any{"type": "object", "description": "Composable ObjectSet AST"}
	default:
		return toolTypeRefJSONSchema(p.Type.Value, p.Fields, p.FieldOrder)
	}
}

func toolTypeRefJSONSchema(tr spec.TypeRef, fields map[string]*spec.StructField, fieldOrder []string) map[string]any {
	switch tr.Base {
	case spec.TGeoPoint:
		return objSchema(map[string]any{
			"lat": map[string]any{"type": "number", "minimum": -90, "maximum": 90},
			"lon": map[string]any{"type": "number", "minimum": -180, "maximum": 180},
		}, "lat", "lon")
	case spec.TGeoShape:
		return objSchema(map[string]any{
			"type":        map[string]any{"type": "string", "enum": []string{"Point", "LineString", "Polygon", "MultiPolygon"}},
			"coordinates": map[string]any{},
		}, "type", "coordinates")
	case spec.TMediaReference:
		return objSchema(map[string]any{
			"mediaSet":   propStr("Media Set apiName or ID"),
			"documentId": propStr("Document ID"),
		}, "mediaSet", "documentId")
	case spec.TStruct:
		if len(fields) == 0 {
			return map[string]any{"type": "object"}
		}
		order := fieldOrder
		if len(order) == 0 {
			for k := range fields {
				order = append(order, k)
			}
			sort.Strings(order)
		}
		props := map[string]any{}
		var req []string
		for _, fn := range order {
			sf := fields[fn]
			if sf == nil {
				continue
			}
			props[fn] = toolTypeRefJSONSchema(sf.Type, sf.Fields, sf.FieldOrder)
			if sf.Required {
				req = append(req, fn)
			}
		}
		return objSchema(props, req...)
	case spec.TArray:
		elem := map[string]any{"type": "string"}
		if tr.Elem != nil {
			if tr.Elem.Base == spec.TStruct {
				elem = toolTypeRefJSONSchema(*tr.Elem, fields, fieldOrder)
			} else {
				elem = toolTypeRefJSONSchema(*tr.Elem, nil, nil)
			}
		}
		return map[string]any{"type": "array", "items": elem}
	case spec.TInteger, spec.TLong:
		return map[string]any{"type": "integer"}
	case spec.TDouble, spec.TDecimal:
		return map[string]any{"type": "number"}
	case spec.TBoolean:
		return map[string]any{"type": "boolean"}
	default:
		return map[string]any{"type": "string"}
	}
}

func strArg(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	s, _ := m[k].(string)
	return s
}

func intArgVal(m map[string]any, k string) int {
	if m == nil {
		return 0
	}
	switch x := m[k].(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		v, _ := x.Int64()
		return int(v)
	default:
		return 0
	}
}

func floatArgVal(m map[string]any, k string) float64 {
	if m == nil {
		return 0
	}
	switch x := m[k].(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		v, _ := x.Float64()
		return v
	default:
		return 0
	}
}

// executeKnowledgeSearch runs permission-trimmed RAG retrieval scoped strictly to the session's
// declared knowledgeSources Media Sets, enforcing minScore and preserving PDF bbox citations.
func (rt *Runtime) executeKnowledgeSearch(
	ctx context.Context,
	ont *spec.CompiledOntology,
	sess *Session,
	backend *mcp.Backend,
	hdrs map[string][]string,
	args map[string]any,
) (string, bool) {
	query := strings.TrimSpace(strArg(args, "query"))
	if query == "" {
		return "query is required", true
	}
	effCaps := EffectiveSessionCapabilities(ont, sess)
	if effCaps == nil || len(effCaps.KnowledgeSources) == 0 {
		return "CAPABILITY_DENIED: no knowledgeSources bound to this agentType", true
	}
	reqMS := strings.TrimSpace(strArg(args, "mediaSetId"))
	var targets []spec.AgentKnowledgeSource
	for _, ks := range effCaps.KnowledgeSources {
		if reqMS == "" || ks.MediaSet == reqMS {
			targets = append(targets, ks)
		}
	}
	if len(targets) == 0 {
		return fmt.Sprintf("CAPABILITY_DENIED: mediaSet %q is not in agentType %q knowledgeSources", reqMS, sess.AgentType), true
	}
	argTopK := intArgVal(args, "topK")
	argMinScore := floatArgVal(args, "minScore")

	allHits := []map[string]any{}
	allCitations := []map[string]any{}
	sourcesUsed := make([]string, 0, len(targets))
	var markings []string

	for _, ks := range targets {
		sourcesUsed = append(sourcesUsed, ks.MediaSet)
		topK := ks.TopK
		if argTopK > 0 {
			topK = argTopK
		}
		if topK <= 0 {
			topK = 6
		} else if topK > 20 {
			topK = 20
		}
		minScore := ks.MinScore
		if argMinScore > minScore {
			minScore = argMinScore
		}
		mode := ks.Mode
		if mode == "" {
			mode = "hybrid"
		}
		body := map[string]any{
			"query":      query,
			"mediaSetId": ks.MediaSet,
			"mode":       mode,
			"topK":       topK,
		}
		out, err := backend.SearchMediaChunks(ctx, hdrs, body)
		if err != nil {
			return formatBackendOut(out, err)
		}
		if rawHits, ok := out["hits"].([]any); ok {
			for _, rawHit := range rawHits {
				hm, ok := rawHit.(map[string]any)
				if !ok {
					continue
				}
				score := floatArgVal(hm, "score")
				if minScore > 0 && score < minScore {
					continue
				}
				hm["knowledgeSource"] = ks.MediaSet
				allHits = append(allHits, hm)
				cit := map[string]any{
					"mediaSetId": ks.MediaSet,
					"citation":   hm["citation"],
					"documentId": hm["documentId"],
					"filename":   hm["filename"],
					"pageNumber": hm["pageNumber"],
					"score":      score,
				}
				if bbox, ok := hm["bbox"]; ok && bbox != nil {
					cit["bbox"] = bbox
				}
				allCitations = append(allCitations, cit)
				if ms, ok := hm["markings"].([]any); ok {
					for _, m := range ms {
						if s, ok := m.(string); ok && s != "" {
							markings = append(markings, s)
						}
					}
				}
			}
		}
	}

	sort.Slice(allHits, func(i, j int) bool {
		return floatArgVal(allHits[i], "score") > floatArgVal(allHits[j], "score")
	})

	payload := map[string]any{
		"query":            query,
		"knowledgeSources": sourcesUsed,
		"hits":             allHits,
		"citations":        allCitations,
		"markings":         markings,
	}
	return formatBackendOut(payload, nil)
}
