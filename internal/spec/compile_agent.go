package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

type rawAgentModelConfig struct {
	Provider    string               `yaml:"provider"`
	Name        string               `yaml:"name"`
	Temperature *float64             `yaml:"temperature"`
	MaxTokens   int                  `yaml:"maxTokens"`
	Fallbacks   []AgentModelFallback `yaml:"fallbacks"`
}

type rawAgentCapabilities struct {
	ObjectTypes      []string               `yaml:"objectTypes"`
	LinkTypes        []string               `yaml:"linkTypes"`
	ActionTypes      []string               `yaml:"actionTypes"`
	FunctionTypes    []string               `yaml:"functionTypes"`
	Skills           []string               `yaml:"skills"`
	SavedObjectSets  []string               `yaml:"savedObjectSets"`
	MCPServers       []string               `yaml:"mcpServers"`
	KnowledgeSources []AgentKnowledgeSource `yaml:"knowledgeSources"`
	SubAgents        []string               `yaml:"subAgents"`
	AllowReadTools   *bool                  `yaml:"allowReadTools"`
}

type rawAgentBudgetConfig struct {
	MaxTurns   int     `yaml:"maxTurns"`
	MaxCostCNY float64 `yaml:"maxCostCny"`
}

type rawAgentGuardrailConfig struct {
	DirectInjection          string `yaml:"directInjection"`
	IndirectInjection        string `yaml:"indirectInjection"`
	TaintDowngradeToApproval *bool  `yaml:"taintDowngradeToApproval"`
	CanaryProtection         *bool  `yaml:"canaryProtection"`
	MaxPromptLeakChars       int    `yaml:"maxPromptLeakChars"`
	CitationPolicy           string `yaml:"citationPolicy"`
}

type rawAgentType struct {
	APIName          string                   `yaml:"apiName"`
	DisplayName      string                   `yaml:"displayName"`
	Description      string                   `yaml:"description"`
	I18n             I18nMap                  `yaml:"i18n"`
	SystemPrompt     string                   `yaml:"systemPrompt"`
	PromptVersionRef string                   `yaml:"promptVersionRef"`
	PermissionMode   string                   `yaml:"permissionMode"`
	Model            *rawAgentModelConfig     `yaml:"model"`
	Capabilities     *rawAgentCapabilities    `yaml:"capabilities"`
	Budgets          *rawAgentBudgetConfig    `yaml:"budgets"`
	Guardrails       *rawAgentGuardrailConfig `yaml:"guardrails"`
	Tags             []string                 `yaml:"tags"`
}

var validAgentPermissionModes = map[string]bool{
	"plan":      true,
	"default":   true,
	"auto_safe": true,
}

var validDirectInjectionModes = map[string]bool{
	"OFF":   true,
	"AUDIT": true,
	"BLOCK": true,
}

var validIndirectInjectionModes = map[string]bool{
	"OFF":      true,
	"AUDIT":    true,
	"SANITIZE": true,
	"BLOCK":    true,
}

func (c *compiler) addAgentType(f *File, n *yaml.Node) {
	var r rawAgentType
	if c.decode(f.Path, n, &r, "agentType") {
		c.agentTypes = append(c.agentTypes, located[rawAgentType]{r, n, f.Path})
	}
}

func (c *compiler) compileAgentType(l located[rawAgentType]) {
	r, f, n := l.v, l.file, l.node
	p := "agentTypes." + r.APIName
	c.checkKeys(f, n, p,
		"apiName", "displayName", "description", "i18n",
		"systemPrompt", "promptVersionRef", "permissionMode",
		"model", "capabilities", "budgets", "guardrails", "tags",
	)
	if !reMemberName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "agentType apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.AgentTypes == nil {
		c.out.AgentTypes = map[string]*AgentType{}
	}
	if prev, ok := c.out.AgentTypes[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate agentType %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}

	if strings.TrimSpace(r.SystemPrompt) == "" && strings.TrimSpace(r.PromptVersionRef) == "" {
		c.errf("AG001", posOf(f, n), p, "agentType %q must specify systemPrompt or promptVersionRef", r.APIName)
	}

	permMode := strings.TrimSpace(r.PermissionMode)
	if permMode == "" {
		permMode = "default"
	}
	if !validAgentPermissionModes[permMode] {
		c.errf("AG001", fieldPos(f, n, "permissionMode"), p+".permissionMode",
			"permissionMode must be plan, default, or auto_safe; got %q", r.PermissionMode)
	}

	var modelCfg *AgentModelConfig
	if r.Model != nil {
		mn := fieldNode(n, "model")
		c.checkKeys(f, mn, p+".model", "provider", "name", "temperature", "maxTokens", "fallbacks")
		if r.Model.Temperature != nil && (*r.Model.Temperature < 0 || *r.Model.Temperature > 2) {
			c.errf("AG001", fieldPos(f, mn, "temperature"), p+".model.temperature",
				"temperature must be between 0 and 2; got %v", *r.Model.Temperature)
		}
		if r.Model.MaxTokens < 0 {
			c.errf("AG001", fieldPos(f, mn, "maxTokens"), p+".model.maxTokens",
				"maxTokens must be >= 0; got %d", r.Model.MaxTokens)
		}
		var fallbacks []AgentModelFallback
		for i, fb := range r.Model.Fallbacks {
			fb.Provider = strings.TrimSpace(fb.Provider)
			fb.Name = strings.TrimSpace(fb.Name)
			if fb.Provider == "" && fb.Name == "" {
				c.errf("AG005", fieldPos(f, mn, "fallbacks"), p+".model.fallbacks",
					"model.fallbacks[%d] must specify provider or name", i)
				continue
			}
			if strings.EqualFold(fb.Provider, "replay") || strings.EqualFold(fb.Provider, "deterministic_planner") {
				c.errf("AG005", fieldPos(f, mn, "fallbacks"), p+".model.fallbacks",
					"model.fallbacks[%d] must not target %q (live failover chain only)", i, fb.Provider)
				continue
			}
			fallbacks = append(fallbacks, fb)
		}
		modelCfg = &AgentModelConfig{
			Provider:    strings.TrimSpace(r.Model.Provider),
			Name:        strings.TrimSpace(r.Model.Name),
			Temperature: r.Model.Temperature,
			MaxTokens:   r.Model.MaxTokens,
			Fallbacks:   fallbacks,
		}
	}

	caps := AgentCapabilities{AllowReadTools: true}
	if r.Capabilities != nil {
		cn := fieldNode(n, "capabilities")
		c.checkKeys(f, cn, p+".capabilities",
			"objectTypes", "linkTypes", "actionTypes", "functionTypes", "skills",
			"savedObjectSets", "mcpServers", "knowledgeSources", "subAgents", "allowReadTools",
		)
		if r.Capabilities.AllowReadTools != nil {
			caps.AllowReadTools = *r.Capabilities.AllowReadTools
		}
		caps.ObjectTypes = append([]string(nil), r.Capabilities.ObjectTypes...)
		caps.LinkTypes = append([]string(nil), r.Capabilities.LinkTypes...)
		caps.ActionTypes = append([]string(nil), r.Capabilities.ActionTypes...)
		caps.FunctionTypes = append([]string(nil), r.Capabilities.FunctionTypes...)
		caps.Skills = append([]string(nil), r.Capabilities.Skills...)
		caps.SavedObjectSets = append([]string(nil), r.Capabilities.SavedObjectSets...)
		caps.MCPServers = append([]string(nil), r.Capabilities.MCPServers...)
		for i, ks := range r.Capabilities.KnowledgeSources {
			ks.MediaSet = strings.TrimSpace(ks.MediaSet)
			ks.Mode = strings.ToLower(strings.TrimSpace(ks.Mode))
			if ks.MediaSet == "" {
				c.errf("AG005", fieldPos(f, cn, "knowledgeSources"), p+".capabilities.knowledgeSources",
					"knowledgeSources[%d].mediaSet must not be empty", i)
				continue
			}
			if ks.TopK < 0 || ks.TopK > 20 {
				c.errf("AG005", fieldPos(f, cn, "knowledgeSources"), p+".capabilities.knowledgeSources",
					"knowledgeSources[%d].topK must be between 0 and 20; got %d", i, ks.TopK)
			}
			if ks.MinScore < 0 || ks.MinScore > 1 {
				c.errf("AG005", fieldPos(f, cn, "knowledgeSources"), p+".capabilities.knowledgeSources",
					"knowledgeSources[%d].minScore must be between 0 and 1; got %v", i, ks.MinScore)
			}
			if ks.Mode != "" && ks.Mode != "hybrid" && ks.Mode != "semantic" && ks.Mode != "keyword" {
				c.errf("AG005", fieldPos(f, cn, "knowledgeSources"), p+".capabilities.knowledgeSources",
					"knowledgeSources[%d].mode must be hybrid, semantic, or keyword; got %q", i, ks.Mode)
			}
			caps.KnowledgeSources = append(caps.KnowledgeSources, ks)
		}
		seenSub := map[string]bool{}
		for _, sub := range r.Capabilities.SubAgents {
			sub = strings.TrimSpace(sub)
			if sub == "" {
				c.errf("AG005", fieldPos(f, cn, "subAgents"), p+".capabilities.subAgents",
					"subAgents entry must not be empty")
				continue
			}
			if sub == r.APIName {
				c.errf("AG005", fieldPos(f, cn, "subAgents"), p+".capabilities.subAgents",
					"agentType %q cannot delegate to itself", r.APIName)
				continue
			}
			if seenSub[sub] {
				continue
			}
			seenSub[sub] = true
			caps.SubAgents = append(caps.SubAgents, sub)
		}

		for _, otName := range caps.ObjectTypes {
			if strings.HasPrefix(otName, "@") {
				ifName := strings.TrimPrefix(otName, "@")
				if _, ok := c.out.InterfaceTypes[ifName]; !ok {
					if alias, rem, hasDot := strings.Cut(ifName, "."); hasDot {
						if up, aliasOK := c.importByAlias[alias]; !aliasOK {
							c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
								"federated interfaceType %q uses undeclared import alias %q", ifName, alias)
						} else {
							c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
								"interfaceType %q is not exported by imported ontology %q", rem, up.APIName)
						}
					} else {
						c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
							"unknown interfaceType %q%s", ifName, didYouMean(ifName, keys(c.out.InterfaceTypes)))
					}
				}
				continue
			}
			if alias, remoteName, hasDot := strings.Cut(otName, "."); hasDot {
				up, aliasOK := c.importByAlias[alias]
				if !aliasOK {
					c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
						"federated objectType %q uses undeclared import alias %q", otName, alias)
					continue
				}
				targetOT := up.ObjectTypes[remoteName]
				if targetOT == nil {
					c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
						"federated objectType %q not found in imported ontology %q", remoteName, up.APIName)
					continue
				}
				if up.Exports == nil || !sliceContainsStr(up.Exports.ObjectTypes, remoteName) {
					c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
						"objectType %q is not exported by imported ontology %q (add it to %s ontology.exports.objectTypes)",
						remoteName, up.APIName, up.APIName)
					continue
				}
				c.snapshotImportedObjectType(alias, up, targetOT)
				continue
			}
			if _, ok := c.out.ObjectTypes[otName]; !ok {
				c.errf("AG002", fieldPos(f, cn, "objectTypes"), p+".capabilities.objectTypes",
					"unknown objectType %q%s", otName, didYouMean(otName, keys(c.out.ObjectTypes)))
			}
		}
		for _, ltName := range caps.LinkTypes {
			if _, ok := c.out.LinkTypes[ltName]; !ok {
				c.errf("AG002", fieldPos(f, cn, "linkTypes"), p+".capabilities.linkTypes",
					"unknown linkType %q%s", ltName, didYouMean(ltName, keys(c.out.LinkTypes)))
			}
		}
		for _, actName := range caps.ActionTypes {
			act, ok := c.out.ActionTypes[actName]
			if !ok {
				if alias, rem, hasDot := strings.Cut(actName, "."); hasDot {
					if up, aliasOK := c.importByAlias[alias]; !aliasOK {
						c.errf("AG002", fieldPos(f, cn, "actionTypes"), p+".capabilities.actionTypes",
							"federated actionType %q uses undeclared import alias %q (FD004)", actName, alias)
					} else {
						c.errf("AG002", fieldPos(f, cn, "actionTypes"), p+".capabilities.actionTypes",
							"actionType %q is not exported by imported ontology %q (add it to %s ontology.exports.actionTypes, FD004)", rem, up.APIName, up.APIName)
					}
					continue
				}
				c.errf("AG002", fieldPos(f, cn, "actionTypes"), p+".capabilities.actionTypes",
					"unknown actionType %q%s", actName, didYouMean(actName, keys(c.out.ActionTypes)))
				continue
			}
			if !act.AI.ExposeToAgents {
				c.errf("AG003", fieldPos(f, cn, "actionTypes"), p+".capabilities.actionTypes",
					"actionType %q must set ai.exposeToAgents=true before being granted to agentType %q", actName, r.APIName)
			}
		}
		for _, fnName := range caps.FunctionTypes {
			if _, ok := c.out.FunctionTypes[fnName]; !ok {
				if alias, rem, hasDot := strings.Cut(fnName, "."); hasDot {
					if up, aliasOK := c.importByAlias[alias]; !aliasOK {
						c.errf("AG002", fieldPos(f, cn, "functionTypes"), p+".capabilities.functionTypes",
							"federated functionType %q uses undeclared import alias %q (FD004)", fnName, alias)
					} else {
						c.errf("AG002", fieldPos(f, cn, "functionTypes"), p+".capabilities.functionTypes",
							"functionType %q is not exported by imported ontology %q (add it to %s ontology.exports.functionTypes, FD004)", rem, up.APIName, up.APIName)
					}
					continue
				}
				c.errf("AG002", fieldPos(f, cn, "functionTypes"), p+".capabilities.functionTypes",
					"unknown functionType %q%s", fnName, didYouMean(fnName, keys(c.out.FunctionTypes)))
			}
		}
		seenSkill := map[string]bool{}
		var normSkills []string
		for _, skName := range caps.Skills {
			skName = strings.TrimSpace(skName)
			if skName == "" {
				c.errf("SK001", fieldPos(f, cn, "skills"), p+".capabilities.skills", "skills entry must not be empty")
				continue
			}
			if seenSkill[skName] {
				continue
			}
			seenSkill[skName] = true
			sk, ok := c.out.SkillTypes[skName]
			if !ok {
				c.errf("SK001", fieldPos(f, cn, "skills"), p+".capabilities.skills",
					"unknown skillType %q%s", skName, didYouMean(skName, keys(c.out.SkillTypes)))
				continue
			}
			if r.Capabilities.ActionTypes != nil {
				for _, reqAct := range sk.ActionTypes {
					if !sliceContainsStr(caps.ActionTypes, reqAct) {
						c.errf("SK001", fieldPos(f, cn, "skills"), p+".capabilities.skills",
							"skillType %q requires actionType %q which is not granted in agentType %q capabilities.actionTypes",
							skName, reqAct, r.APIName)
					}
				}
			}
			if r.Capabilities.FunctionTypes != nil {
				for _, reqFn := range sk.FunctionTypes {
					if !sliceContainsStr(caps.FunctionTypes, reqFn) {
						c.errf("SK001", fieldPos(f, cn, "skills"), p+".capabilities.skills",
							"skillType %q requires functionType %q which is not granted in agentType %q capabilities.functionTypes",
							skName, reqFn, r.APIName)
					}
				}
			}
			normSkills = append(normSkills, skName)
		}
		if r.Capabilities.Skills != nil {
			caps.Skills = normSkills
		}
	}

	budgets := AgentBudgetConfig{MaxTurns: 15, MaxCostCNY: 20.0}
	if r.Budgets != nil {
		bn := fieldNode(n, "budgets")
		c.checkKeys(f, bn, p+".budgets", "maxTurns", "maxCostCny")
		if r.Budgets.MaxTurns < 0 {
			c.errf("AG003", fieldPos(f, bn, "maxTurns"), p+".budgets.maxTurns",
				"maxTurns must be >= 0; got %d", r.Budgets.MaxTurns)
		} else if r.Budgets.MaxTurns > 0 {
			budgets.MaxTurns = r.Budgets.MaxTurns
		}
		if r.Budgets.MaxCostCNY < 0 {
			c.errf("AG003", fieldPos(f, bn, "maxCostCny"), p+".budgets.maxCostCny",
				"maxCostCny must be >= 0; got %v", r.Budgets.MaxCostCNY)
		} else if r.Budgets.MaxCostCNY > 0 {
			budgets.MaxCostCNY = r.Budgets.MaxCostCNY
		}
	}

	guard := AgentGuardrailConfig{
		DirectInjection:          "BLOCK",
		IndirectInjection:        "SANITIZE",
		TaintDowngradeToApproval: true,
		CanaryProtection:         true,
		MaxPromptLeakChars:       120,
		CitationPolicy:           CitationPolicyAuditOnly,
	}
	if r.Guardrails != nil {
		gn := fieldNode(n, "guardrails")
		c.checkKeys(f, gn, p+".guardrails",
			"directInjection", "indirectInjection", "taintDowngradeToApproval",
			"canaryProtection", "maxPromptLeakChars", "citationPolicy",
		)
		if dm := strings.ToUpper(strings.TrimSpace(r.Guardrails.DirectInjection)); dm != "" {
			if !validDirectInjectionModes[dm] {
				c.errf("AG001", fieldPos(f, gn, "directInjection"), p+".guardrails.directInjection",
					"directInjection must be OFF, AUDIT, or BLOCK; got %q", r.Guardrails.DirectInjection)
			} else {
				guard.DirectInjection = dm
			}
		}
		if im := strings.ToUpper(strings.TrimSpace(r.Guardrails.IndirectInjection)); im != "" {
			if !validIndirectInjectionModes[im] {
				c.errf("AG001", fieldPos(f, gn, "indirectInjection"), p+".guardrails.indirectInjection",
					"indirectInjection must be OFF, AUDIT, SANITIZE, or BLOCK; got %q", r.Guardrails.IndirectInjection)
			} else {
				guard.IndirectInjection = im
			}
		}
		if r.Guardrails.TaintDowngradeToApproval != nil {
			guard.TaintDowngradeToApproval = *r.Guardrails.TaintDowngradeToApproval
		}
		if r.Guardrails.CanaryProtection != nil {
			guard.CanaryProtection = *r.Guardrails.CanaryProtection
		}
		if r.Guardrails.MaxPromptLeakChars < 0 {
			c.errf("AG003", fieldPos(f, gn, "maxPromptLeakChars"), p+".guardrails.maxPromptLeakChars",
				"maxPromptLeakChars must be >= 0; got %d", r.Guardrails.MaxPromptLeakChars)
		} else if r.Guardrails.MaxPromptLeakChars > 0 {
			guard.MaxPromptLeakChars = r.Guardrails.MaxPromptLeakChars
		}
		if cp := strings.ToUpper(strings.TrimSpace(r.Guardrails.CitationPolicy)); cp != "" {
			if !ValidCitationPolicy(cp) {
				c.errf("AG006", fieldPos(f, gn, "citationPolicy"), p+".guardrails.citationPolicy",
					"citationPolicy must be AUDIT_ONLY, STRIP_UNVERIFIED, or BLOCK_ON_UNVERIFIED; got %q", r.Guardrails.CitationPolicy)
			} else {
				guard.CitationPolicy = cp
			}
		}
	}

	if permMode == "auto_safe" && (guard.DirectInjection == "OFF" || !guard.TaintDowngradeToApproval) {
		c.warnf("AG004", posOf(f, n), p+".guardrails",
			"agentType %q uses permissionMode=auto_safe with weakened prompt injection guardrails (directInjection=%s, taintDowngradeToApproval=%v)",
			r.APIName, guard.DirectInjection, guard.TaintDowngradeToApproval)
	}

	displayName := r.DisplayName
	if displayName == "" {
		displayName = r.APIName
	}

	c.out.AgentTypes[r.APIName] = &AgentType{
		APIName:          r.APIName,
		DisplayName:      displayName,
		Description:      r.Description,
		I18n:             r.I18n,
		SystemPrompt:     r.SystemPrompt,
		PromptVersionRef: strings.TrimSpace(r.PromptVersionRef),
		PermissionMode:   permMode,
		Model:            modelCfg,
		Capabilities:     caps,
		Budgets:          budgets,
		Guardrails:       guard,
		Tags:             append([]string(nil), r.Tags...),
		Pos:              posOf(f, n),
	}
}

// checkAgentDelegationDAG validates that every declared subAgent exists and that subAgents
// form a strict directed acyclic graph (AG005).
func (c *compiler) checkAgentDelegationDAG() {
	if len(c.out.AgentTypes) == 0 {
		return
	}
	names := keys(c.out.AgentTypes)
	for _, name := range names {
		ag := c.out.AgentTypes[name]
		if ag == nil {
			continue
		}
		for _, sub := range ag.Capabilities.SubAgents {
			if _, ok := c.out.AgentTypes[sub]; !ok {
				c.errf("AG005", ag.Pos, "agentTypes."+name+".capabilities.subAgents",
					"agentType %q references unknown subAgent %q%s", name, sub, didYouMean(sub, names))
			}
		}
	}

	// 3-color DFS cycle detection (0=unvisited, 1=visiting, 2=visited).
	color := make(map[string]int, len(names))
	reportedCycle := map[string]bool{}
	var dfs func(cur string, stack []string)
	dfs = func(cur string, stack []string) {
		color[cur] = 1
		ag := c.out.AgentTypes[cur]
		if ag != nil {
			for _, next := range ag.Capabilities.SubAgents {
				if c.out.AgentTypes[next] == nil {
					continue
				}
				switch color[next] {
				case 1:
					if !reportedCycle[cur+"->"+next] {
						reportedCycle[cur+"->"+next] = true
						path := append(append([]string(nil), stack...), next)
						c.errf("AG005", ag.Pos, "agentTypes."+cur+".capabilities.subAgents",
							"subAgent delegation cycle detected: %s", strings.Join(path, " -> "))
					}
				case 0:
					dfs(next, append(stack, next))
				}
			}
		}
		color[cur] = 2
	}
	for _, name := range names {
		if color[name] == 0 {
			dfs(name, []string{name})
		}
	}
}
