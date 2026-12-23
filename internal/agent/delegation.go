package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/spec"
)

const maxDelegationDepth = 4

// StricterPermissionMode returns the more restrictive of two permission modes (plan < default < auto_safe).
func StricterPermissionMode(a, b PermissionMode) PermissionMode {
	rank := func(m PermissionMode) int {
		switch m {
		case ModePlan:
			return 0
		case ModeDefault, "":
			return 1
		case ModeAutoSafe:
			return 2
		default:
			return 1
		}
	}
	if rank(a) <= rank(b) {
		if a == "" {
			return ModeDefault
		}
		return a
	}
	if b == "" {
		return ModeDefault
	}
	return b
}

// intersectStringAllowlist enforces strict least-privilege capability intersection.
// Empty allowlist on a side means "unrestricted on that side", EXCEPT when the other side
// declares an explicit allowlist, in which case the child is bounded by that allowlist.
// When both sides declare explicit allowlists, ONLY items present in both survive.
func intersectStringAllowlist(parent, child []string) []string {
	if len(parent) == 0 && len(child) == 0 {
		return nil
	}
	if len(parent) == 0 {
		return append([]string(nil), child...)
	}
	if len(child) == 0 {
		return append([]string(nil), parent...)
	}
	pSet := make(map[string]bool, len(parent))
	for _, s := range parent {
		pSet[s] = true
	}
	out := make([]string, 0, len(child))
	for _, s := range child {
		if pSet[s] {
			out = append(out, s)
		}
	}
	// Preserve non-nil empty slice when both sides were non-empty but disjoint,
	// so callers can distinguish "empty intersection (deny all)" from "unrestricted".
	return out
}

func intersectKnowledgeSources(parent, child []spec.AgentKnowledgeSource) []spec.AgentKnowledgeSource {
	if len(parent) == 0 && len(child) == 0 {
		return nil
	}
	if len(parent) == 0 {
		return append([]spec.AgentKnowledgeSource(nil), child...)
	}
	if len(child) == 0 {
		return append([]spec.AgentKnowledgeSource(nil), parent...)
	}
	pMap := make(map[string]spec.AgentKnowledgeSource, len(parent))
	for _, ks := range parent {
		pMap[ks.MediaSet] = ks
	}
	out := make([]spec.AgentKnowledgeSource, 0, len(child))
	for _, cks := range child {
		if pks, ok := pMap[cks.MediaSet]; ok {
			merged := cks
			if pks.TopK > 0 && (merged.TopK == 0 || pks.TopK < merged.TopK) {
				merged.TopK = pks.TopK
			}
			if pks.MinScore > merged.MinScore {
				merged.MinScore = pks.MinScore
			}
			out = append(out, merged)
		}
	}
	return out
}

// IntersectCapabilities computes the strict capability intersection between a parent agent's
// effective capabilities and a delegated child AgentType's declared capabilities.
// Returns (intersected, actionsDisjoint, functionsDisjoint, objectsDisjoint, knowledgeDisjoint).
func IntersectCapabilities(parent, child spec.AgentCapabilities) spec.AgentCapabilities {
	return spec.AgentCapabilities{
		AllowReadTools:   parent.AllowReadTools && child.AllowReadTools,
		ObjectTypes:      intersectStringAllowlist(parent.ObjectTypes, child.ObjectTypes),
		LinkTypes:        intersectStringAllowlist(parent.LinkTypes, child.LinkTypes),
		ActionTypes:      intersectStringAllowlist(parent.ActionTypes, child.ActionTypes),
		FunctionTypes:    intersectStringAllowlist(parent.FunctionTypes, child.FunctionTypes),
		SavedObjectSets:  intersectStringAllowlist(parent.SavedObjectSets, child.SavedObjectSets),
		MCPServers:       intersectStringAllowlist(parent.MCPServers, child.MCPServers),
		KnowledgeSources: intersectKnowledgeSources(parent.KnowledgeSources, child.KnowledgeSources),
		SubAgents:        append([]string(nil), child.SubAgents...),
	}
}

// EffectiveSessionCapabilities resolves the effective capability set for sess (preferring
// intersected delegation capabilities when set, otherwise the pinned AgentType's capabilities).
func EffectiveSessionCapabilities(ont *spec.CompiledOntology, sess *Session) *spec.AgentCapabilities {
	if sess == nil {
		return nil
	}
	if sess.EffectiveCaps != nil {
		return sess.EffectiveCaps
	}
	if ont != nil && sess.AgentType != "" {
		if ag := ont.AgentTypes[sess.AgentType]; ag != nil {
			cp := ag.Capabilities
			return &cp
		}
	}
	return nil
}

// runDelegatedAgentTool executes a declared specialist subAgent with strict capability
// intersection, inherited taint state, shared parent budgets, and full trace telemetry.
func (rt *Runtime) runDelegatedAgentTool(ctx context.Context, ont *spec.CompiledOntology, parent *Session, caller Caller, targetAgentType, prompt string) (string, bool) {
	start := time.Now()
	targetAgentType = strings.TrimSpace(targetAgentType)
	prompt = strings.TrimSpace(prompt)
	if targetAgentType == "" || prompt == "" {
		return "INVALID_DELEGATION: agentType and prompt are required", true
	}
	if ont == nil || parent.AgentType == "" {
		return "DELEGATION_DENIED: delegate_agent requires a session bound to an ontology AgentType", true
	}
	parentSpec := ont.AgentTypes[parent.AgentType]
	if parentSpec == nil {
		return fmt.Sprintf("DELEGATION_DENIED: parent agentType %q not found", parent.AgentType), true
	}
	if !slices.Contains(parentSpec.Capabilities.SubAgents, targetAgentType) {
		return fmt.Sprintf("DELEGATION_DENIED: agentType %q is not authorized to delegate to %q", parent.AgentType, targetAgentType), true
	}
	childSpec := ont.AgentTypes[targetAgentType]
	if childSpec == nil {
		return fmt.Sprintf("DELEGATION_DENIED: target subAgent %q is not declared in ontology %q", targetAgentType, ont.APIName), true
	}

	chain := append([]string(nil), parent.DelegationChain...)
	if len(chain) == 0 {
		chain = []string{parent.AgentType}
	}
	if len(chain) >= maxDelegationDepth {
		return fmt.Sprintf("DELEGATION_MAX_DEPTH: maximum delegation depth (%d) exceeded (%s)", maxDelegationDepth, strings.Join(chain, " -> ")), true
	}
	if slices.Contains(chain, targetAgentType) {
		return fmt.Sprintf("DELEGATION_CYCLE_DENIED: runtime cycle detected (%s -> %s)", strings.Join(chain, " -> "), targetAgentType), true
	}
	nextChain := append(chain, targetAgentType)

	// Strict capability intersection: parent effective caps ∩ child declared caps.
	parentCaps := EffectiveSessionCapabilities(ont, parent)
	if parentCaps == nil {
		cp := parentSpec.Capabilities
		parentCaps = &cp
	}
	intersected := IntersectCapabilities(*parentCaps, childSpec.Capabilities)

	// Permission mode ceiling: stricter of parent mode and child declared mode.
	childMode := StricterPermissionMode(parent.PermissionMode, PermissionMode(childSpec.PermissionMode))

	// Share parent's remaining turn and cost budgets.
	parentMaxTurns := rt.Config.MaxTurns
	if parent.MaxTurnsOverride > 0 && parent.MaxTurnsOverride < parentMaxTurns {
		parentMaxTurns = parent.MaxTurnsOverride
	}
	if parentSpec.Budgets.MaxTurns > 0 && parentSpec.Budgets.MaxTurns < parentMaxTurns {
		parentMaxTurns = parentSpec.Budgets.MaxTurns
	}
	parentTurns, _ := rt.Store.ListTurns(ctx, parent.SessionID)
	remTurns := parentMaxTurns - len(parentTurns)
	if remTurns < 1 {
		remTurns = 1
	}
	if childSpec.Budgets.MaxTurns > 0 && childSpec.Budgets.MaxTurns < remTurns {
		remTurns = childSpec.Budgets.MaxTurns
	}

	parentMaxCost := rt.Config.MaxCostCNY
	if parent.MaxCostCNYOverride > 0 && parent.MaxCostCNYOverride < parentMaxCost {
		parentMaxCost = parent.MaxCostCNYOverride
	}
	if parentSpec.Budgets.MaxCostCNY > 0 && parentSpec.Budgets.MaxCostCNY < parentMaxCost {
		parentMaxCost = parentSpec.Budgets.MaxCostCNY
	}
	remCost := parentMaxCost - parent.TotalCostCNY
	if remCost <= 0 {
		return "DELEGATION_BUDGET_EXHAUSTED: parent session cost budget exhausted", true
	}
	if childSpec.Budgets.MaxCostCNY > 0 && childSpec.Budgets.MaxCostCNY < remCost {
		remCost = childSpec.Budgets.MaxCostCNY
	}

	// Choose provider/model for delegated child (prefer child's configured model if available, else inherit parent).
	provName, modName := parent.ProviderName, parent.ModelName
	if childSpec.Model != nil && (childSpec.Model.Provider != "" || childSpec.Model.Name != "") {
		if p, m, ok := rt.Providers.resolveNamedProvider(childSpec.Model.Provider, childSpec.Model.Name); ok && p != nil {
			provName, modName = p.Name(), m
		}
	}

	canary := ""
	if childSpec.Guardrails.CanaryProtection {
		canary = NewCanaryToken()
	}

	child := &Session{
		OrgID:              parent.OrgID,
		SessionID:          "sub-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		ParentSessionID:    parent.SessionID,
		Ontology:           parent.Ontology,
		AgentType:          childSpec.APIName,
		AgentVersion:       parent.AgentVersion,
		CanaryToken:        canary,
		Tainted:            parent.Tainted, // Always inherit parent taint!
		TaintReason:        parent.TaintReason,
		TaskID:             parent.TaskID,
		ActorID:            caller.ID,
		ActorGroups:        caller.Groups,
		Markings:           append([]string(nil), parent.Markings...),
		Surface:            SurfaceSubagent,
		ToolDomain:         DomainBusiness,
		PermissionMode:     childMode,
		SubagentRole:       "delegate:" + childSpec.APIName,
		DelegationChain:    nextChain,
		EffectiveCaps:      &intersected,
		MaxTurnsOverride:   remTurns,
		MaxCostCNYOverride: remCost,
		ProviderName:       provName,
		ModelName:          modName,
		ActiveScenarioID:   parent.ActiveScenarioID,
		Status:             SessionRunning,
		Title:              fmt.Sprintf("Delegate [%s]: %s", childSpec.APIName, truncateStr(prompt, 40)),
	}
	if err := rt.Store.CreateSession(ctx, child); err != nil {
		return err.Error(), true
	}

	rt.emit(ctx, parent.SessionID, "subagent.started", map[string]any{
		"childSessionId":          child.SessionID,
		"delegatedAgentType":      childSpec.APIName,
		"delegationChain":         nextChain,
		"permissionMode":          childMode,
		"inheritedTaint":          child.Tainted,
		"intersectedCapabilities": intersected,
		"prompt":                  truncateStr(prompt, 120),
	})

	_ = rt.Store.AppendMessage(ctx, &Message{
		SessionID: child.SessionID,
		Role:      "user",
		Content:   []ContentBlock{{Type: "text", Text: prompt}},
	})
	_ = rt.runLoop(ctx, child, caller)

	finalChild, _ := rt.Store.GetSession(ctx, child.SessionID)
	childMsgs, _ := rt.Store.ListMessages(ctx, child.SessionID)
	answer := lastAssistantText(childMsgs)
	durationMs := time.Since(start).Milliseconds()

	if finalChild != nil {
		parent.TotalInputTokens += finalChild.TotalInputTokens
		parent.TotalOutputTokens += finalChild.TotalOutputTokens
		parent.TotalCacheReadTokens += finalChild.TotalCacheReadTokens
		parent.TotalCostCNY += finalChild.TotalCostCNY
		if len(finalChild.Markings) > 0 {
			parent.Markings = authz.UnionMarkings(parent.Markings, finalChild.Markings)
		}
		if finalChild.Tainted && !parent.Tainted {
			parent.Tainted = true
			parent.TaintReason = fmt.Sprintf("inherited from subAgent %s: %s", childSpec.APIName, finalChild.TaintReason)
		}
		_ = rt.Store.UpdateSession(ctx, parent)
	}

	rt.emit(ctx, parent.SessionID, "subagent.finished", map[string]any{
		"childSessionId":     child.SessionID,
		"delegatedAgentType": childSpec.APIName,
		"status":             child.Status,
		"durationMs":         durationMs,
		"tainted":            child.Tainted,
		"costCny":            child.TotalCostCNY,
	})

	out := map[string]any{
		"childSessionId":          child.SessionID,
		"delegatedAgentType":      childSpec.APIName,
		"delegationChain":         nextChain,
		"permissionMode":          childMode,
		"durationMs":              durationMs,
		"tainted":                 child.Tainted,
		"intersectedCapabilities": intersected,
		"markings":                child.Markings,
		"answer":                  answer,
	}
	return string(mustJSON(out)), false
}
