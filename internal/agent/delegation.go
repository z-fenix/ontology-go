package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/spec"
)

const (
	maxDelegationDepth           = 4
	maxParallelReadOnlyBranches  = 4
	ToolDelegateParallelReadOnly = "delegate_parallel_readonly"
)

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

// ParallelDelegationTask describes one read-only specialist sub-agent branch in delegate_parallel_readonly.
type ParallelDelegationTask struct {
	Label     string `json:"label,omitempty"`
	AgentType string `json:"agentType"`
	Prompt    string `json:"prompt"`
}

// ParallelDelegationBranchResult reports the outcome of one read-only parallel sub-agent branch.
type ParallelDelegationBranchResult struct {
	Index                   int                    `json:"index"`
	Label                   string                 `json:"label,omitempty"`
	ChildSessionID          string                 `json:"childSessionId,omitempty"`
	DelegatedAgentType      string                 `json:"delegatedAgentType"`
	DelegationChain         []string               `json:"delegationChain,omitempty"`
	PermissionMode          PermissionMode         `json:"permissionMode"`
	Purpose                 string                 `json:"purpose,omitempty"`
	Status                  string                 `json:"status"`
	DurationMs              int64                  `json:"durationMs"`
	InputTokens             int64                  `json:"inputTokens"`
	OutputTokens            int64                  `json:"outputTokens"`
	CostCNY                 float64                `json:"costCny"`
	Tainted                 bool                   `json:"tainted"`
	Markings                []string               `json:"markings,omitempty"`
	IntersectedCapabilities spec.AgentCapabilities `json:"intersectedCapabilities"`
	Answer                  string                 `json:"answer,omitempty"`
	Error                   string                 `json:"error,omitempty"`
}

// intersectCallerPurpose narrows caller's PBAC purpose context when delegating to a sub-agent.
func intersectCallerPurpose(caller Caller, ont *spec.CompiledOntology, caps spec.AgentCapabilities) Caller {
	out := caller
	if out.Markings != nil {
		out.Markings = append([]string(nil), caller.Markings...)
	}
	if out.Groups != nil {
		out.Groups = append([]string(nil), caller.Groups...)
	}
	if out.Roles != nil {
		out.Roles = append([]string(nil), caller.Roles...)
	}
	if out.RawHeaders != nil {
		out.RawHeaders = caller.RawHeaders.Clone()
	}
	// If the caller holds a purpose and the child's narrowed object types require specific purposes,
	// ensure the active purpose is allowed by at least one allowed object type; otherwise keep caller's purpose strictly scoped.
	if ont != nil && strings.TrimSpace(out.Purpose) != "" && len(caps.ObjectTypes) > 0 {
		anyPurposeConstrained := false
		purposeAllowed := false
		for _, otName := range caps.ObjectTypes {
			ot := ont.ObjectTypes[otName]
			if ot == nil || len(ot.AllowedPurposes) == 0 {
				continue
			}
			anyPurposeConstrained = true
			for _, ap := range ot.AllowedPurposes {
				if strings.EqualFold(strings.TrimSpace(ap), strings.TrimSpace(out.Purpose)) {
					purposeAllowed = true
					break
				}
			}
		}
		if anyPurposeConstrained && !purposeAllowed {
			out.Purpose = ""
			if out.RawHeaders != nil {
				out.RawHeaders.Del("X-Onto-Purpose")
			}
		}
	}
	return out
}

// runParallelReadOnlyDelegationTool fans out up to 4 concurrent specialist sub-agents strictly
// locked to ModePlan (read-only), enforcing per-branch capability + Markings + Purpose intersection
// and deducting all concurrent token/CNY spend from the parent session's shared quota ceiling.
func (rt *Runtime) runParallelReadOnlyDelegationTool(
	ctx context.Context,
	ont *spec.CompiledOntology,
	parent *Session,
	caller Caller,
	args map[string]any,
) (string, bool) {
	if ont == nil || parent.AgentType == "" {
		return "DELEGATION_DENIED: delegate_parallel_readonly requires a session bound to an ontology AgentType", true
	}
	parentSpec := ont.AgentTypes[parent.AgentType]
	if parentSpec == nil {
		return fmt.Sprintf("DELEGATION_DENIED: parent agentType %q not found", parent.AgentType), true
	}
	rawTasks, ok := args["tasks"]
	if !ok || rawTasks == nil {
		return "INVALID_DELEGATION: tasks array (1..4 items) is required", true
	}
	var tasks []ParallelDelegationTask
	if b, err := json.Marshal(rawTasks); err != nil || json.Unmarshal(b, &tasks) != nil {
		return "INVALID_DELEGATION: tasks must be a JSON array of {agentType, prompt, label?}", true
	}
	if len(tasks) == 0 {
		return "INVALID_DELEGATION: at least 1 task is required", true
	}
	if len(tasks) > maxParallelReadOnlyBranches {
		return fmt.Sprintf("DELEGATION_MAX_PARALLEL_EXCEEDED: at most %d parallel read-only branches are allowed per turn (got %d)", maxParallelReadOnlyBranches, len(tasks)), true
	}

	chain := append([]string(nil), parent.DelegationChain...)
	if len(chain) == 0 {
		chain = []string{parent.AgentType}
	}
	if len(chain) >= maxDelegationDepth {
		return fmt.Sprintf("DELEGATION_MAX_DEPTH: maximum delegation depth (%d) exceeded (%s)", maxDelegationDepth, strings.Join(chain, " -> ")), true
	}

	parentCaps := EffectiveSessionCapabilities(ont, parent)
	if parentCaps == nil {
		cp := parentSpec.Capabilities
		parentCaps = &cp
	}

	// Pre-validate every branch authorization and compute strict read-only capability intersections.
	type preparedBranch struct {
		index        int
		task         ParallelDelegationTask
		childSpec    *spec.AgentType
		intersected  spec.AgentCapabilities
		branchCaller Caller
		nextChain    []string
	}
	branches := make([]preparedBranch, 0, len(tasks))
	for i, task := range tasks {
		task.AgentType = strings.TrimSpace(task.AgentType)
		task.Prompt = strings.TrimSpace(task.Prompt)
		task.Label = strings.TrimSpace(task.Label)
		if task.AgentType == "" || task.Prompt == "" {
			return fmt.Sprintf("INVALID_DELEGATION: tasks[%d] requires non-empty agentType and prompt", i), true
		}
		if !slices.Contains(parentSpec.Capabilities.SubAgents, task.AgentType) {
			return fmt.Sprintf("DELEGATION_DENIED: agentType %q is not authorized to delegate to %q", parent.AgentType, task.AgentType), true
		}
		childSpec := ont.AgentTypes[task.AgentType]
		if childSpec == nil {
			return fmt.Sprintf("DELEGATION_DENIED: target subAgent %q is not declared in ontology %q", task.AgentType, ont.APIName), true
		}
		if slices.Contains(chain, task.AgentType) {
			return fmt.Sprintf("DELEGATION_CYCLE_DENIED: runtime cycle detected (%s -> %s)", strings.Join(chain, " -> "), task.AgentType), true
		}
		intersected := IntersectCapabilities(*parentCaps, childSpec.Capabilities)
		// Hard-lock read-only: clear ActionTypes so no mutating tool can ever be offered.
		intersected.ActionTypes = []string{}
		branchCaller := intersectCallerPurpose(caller, ont, intersected)
		nextChain := append(append([]string(nil), chain...), task.AgentType)
		branches = append(branches, preparedBranch{
			index:        i,
			task:         task,
			childSpec:    childSpec,
			intersected:  intersected,
			branchCaller: branchCaller,
			nextChain:    nextChain,
		})
	}

	// Compute shared remaining turn and CNY cost budgets from the parent session.
	parentMaxTurns := rt.Config.MaxTurns
	if parentMaxTurns <= 0 {
		parentMaxTurns = 8
	}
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

	parentMaxCost := rt.Config.MaxCostCNY
	if parent.MaxCostCNYOverride > 0 && (parentMaxCost <= 0 || parent.MaxCostCNYOverride < parentMaxCost) {
		parentMaxCost = parent.MaxCostCNYOverride
	}
	if parentSpec.Budgets.MaxCostCNY > 0 && (parentMaxCost <= 0 || parentSpec.Budgets.MaxCostCNY < parentMaxCost) {
		parentMaxCost = parentSpec.Budgets.MaxCostCNY
	}
	remCost := parentMaxCost - parent.TotalCostCNY
	if parentMaxCost > 0 && remCost <= 0 {
		return "DELEGATION_BUDGET_EXHAUSTED: parent session cost budget exhausted", true
	}

	branchCtx, cancelBranches := context.WithCancel(ctx)
	defer cancelBranches()

	var (
		wg            sync.WaitGroup
		budgetMu      sync.Mutex
		spentCost     float64
		budgetTripped bool
		results       = make([]ParallelDelegationBranchResult, len(branches))
	)

	perBranchMaxCost := remCost
	if parentMaxCost > 0 && len(branches) > 1 {
		// Fair initial slice per concurrent branch while keeping global ceiling strictly enforced.
		perBranchMaxCost = remCost / float64(len(branches))
		if perBranchMaxCost <= 0 {
			perBranchMaxCost = remCost
		}
	}

	for _, br := range branches {
		wg.Add(1)
		go func(br preparedBranch) {
			defer wg.Done()
			bStart := time.Now()
			out := ParallelDelegationBranchResult{
				Index:                   br.index,
				Label:                   br.task.Label,
				DelegatedAgentType:      br.childSpec.APIName,
				DelegationChain:         br.nextChain,
				PermissionMode:          ModePlan, // Unconditionally hard-locked read-only!
				Purpose:                 br.branchCaller.Purpose,
				IntersectedCapabilities: br.intersected,
			}

			budgetMu.Lock()
			if parentMaxCost > 0 && (spentCost >= remCost || budgetTripped) {
				budgetMu.Unlock()
				out.Status = "BUDGET_EXCEEDED"
				out.Error = "shared parent session cost budget exhausted"
				out.DurationMs = time.Since(bStart).Milliseconds()
				results[br.index] = out
				return
			}
			bCostCap := perBranchMaxCost
			if br.childSpec.Budgets.MaxCostCNY > 0 && (bCostCap <= 0 || br.childSpec.Budgets.MaxCostCNY < bCostCap) {
				bCostCap = br.childSpec.Budgets.MaxCostCNY
			}
			bTurnsCap := remTurns
			if br.childSpec.Budgets.MaxTurns > 0 && br.childSpec.Budgets.MaxTurns < bTurnsCap {
				bTurnsCap = br.childSpec.Budgets.MaxTurns
			}
			budgetMu.Unlock()

			provName, modName := parent.ProviderName, parent.ModelName
			if br.childSpec.Model != nil && (br.childSpec.Model.Provider != "" || br.childSpec.Model.Name != "") {
				if p, m, ok := rt.Providers.resolveNamedProvider(br.childSpec.Model.Provider, br.childSpec.Model.Name); ok && p != nil {
					provName, modName = p.Name(), m
				}
			}
			canary := ""
			if br.childSpec.Guardrails.CanaryProtection {
				canary = NewCanaryToken()
			}
			capsCopy := br.intersected
			child := &Session{
				OrgID:              parent.OrgID,
				SessionID:          "psub-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
				ParentSessionID:    parent.SessionID,
				Ontology:           parent.Ontology,
				AgentType:          br.childSpec.APIName,
				AgentVersion:       parent.AgentVersion,
				CanaryToken:        canary,
				Tainted:            parent.Tainted,
				TaintReason:        parent.TaintReason,
				TaskID:             parent.TaskID,
				ActorID:            br.branchCaller.ID,
				ActorGroups:        br.branchCaller.Groups,
				Markings:           append([]string(nil), parent.Markings...),
				Surface:            SurfaceSubagent,
				ToolDomain:         DomainBusiness,
				PermissionMode:     ModePlan, // Hard-locked read-only!
				SubagentRole:       "parallel_readonly:" + br.childSpec.APIName,
				DelegationChain:    br.nextChain,
				EffectiveCaps:      &capsCopy,
				MaxTurnsOverride:   bTurnsCap,
				MaxCostCNYOverride: bCostCap,
				ProviderName:       provName,
				ModelName:          modName,
				ActiveScenarioID:   parent.ActiveScenarioID,
				Status:             SessionRunning,
				Title:              fmt.Sprintf("ParallelRO [%s]: %s", br.childSpec.APIName, truncateStr(br.task.Prompt, 40)),
			}
			out.ChildSessionID = child.SessionID
			if err := rt.Store.CreateSession(branchCtx, child); err != nil {
				out.Status = "ERROR"
				out.Error = err.Error()
				out.DurationMs = time.Since(bStart).Milliseconds()
				results[br.index] = out
				return
			}

			rt.emit(branchCtx, parent.SessionID, "subagent.started", map[string]any{
				"childSessionId":     child.SessionID,
				"delegatedAgentType": br.childSpec.APIName,
				"delegationChain":    br.nextChain,
				"permissionMode":     ModePlan,
				"parallel":           true,
				"branchIndex":        br.index,
				"label":              br.task.Label,
				"prompt":             truncateStr(br.task.Prompt, 120),
			})

			_ = rt.Store.AppendMessage(branchCtx, &Message{
				SessionID: child.SessionID,
				Role:      "user",
				Content:   []ContentBlock{{Type: "text", Text: br.task.Prompt}},
			})
			runErr := rt.runLoop(branchCtx, child, br.branchCaller)

			finalChild, _ := rt.Store.GetSession(ctx, child.SessionID)
			childMsgs, _ := rt.Store.ListMessages(ctx, child.SessionID)
			out.Answer = lastAssistantText(childMsgs)
			out.DurationMs = time.Since(bStart).Milliseconds()
			if finalChild != nil {
				out.Status = string(finalChild.Status)
				out.InputTokens = finalChild.TotalInputTokens
				out.OutputTokens = finalChild.TotalOutputTokens
				out.CostCNY = finalChild.TotalCostCNY
				out.Tainted = finalChild.Tainted
				out.Markings = append([]string(nil), finalChild.Markings...)
			} else {
				out.Status = string(child.Status)
			}
			if runErr != nil {
				out.Error = runErr.Error()
			}

			budgetMu.Lock()
			spentCost += out.CostCNY
			if parentMaxCost > 0 && spentCost >= remCost {
				budgetTripped = true
				cancelBranches()
			}
			budgetMu.Unlock()

			rt.emit(ctx, parent.SessionID, "subagent.finished", map[string]any{
				"childSessionId":     child.SessionID,
				"delegatedAgentType": br.childSpec.APIName,
				"permissionMode":     ModePlan,
				"parallel":           true,
				"branchIndex":        br.index,
				"status":             out.Status,
				"durationMs":         out.DurationMs,
				"tainted":            out.Tainted,
				"costCny":            out.CostCNY,
			})
			results[br.index] = out
		}(br)
	}
	wg.Wait()

	// Atomically reconcile all concurrent branches' tokens, CNY spend, Markings, and taint into parent.
	var totalIn, totalOut int64
	var totalCost float64
	for _, r := range results {
		totalIn += r.InputTokens
		totalOut += r.OutputTokens
		totalCost += r.CostCNY
		if len(r.Markings) > 0 {
			parent.Markings = authz.UnionMarkings(parent.Markings, r.Markings)
		}
		if r.Tainted && !parent.Tainted {
			parent.Tainted = true
			parent.TaintReason = fmt.Sprintf("inherited from parallel subAgent %s", r.DelegatedAgentType)
		}
	}
	parent.TotalInputTokens += totalIn
	parent.TotalOutputTokens += totalOut
	parent.TotalCostCNY += totalCost
	_ = rt.Store.UpdateSession(ctx, parent)

	payload := map[string]any{
		"mode":              string(ModePlan),
		"parallelBranches":  len(results),
		"totalInputTokens":  totalIn,
		"totalOutputTokens": totalOut,
		"totalCostCny":      totalCost,
		"budgetExhausted":   budgetTripped,
		"results":           results,
	}
	return string(mustJSON(payload)), false
}
