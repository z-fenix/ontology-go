package spec

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	reBlockTemplateRef = regexp.MustCompile(`\{\{\s*blocks\.([A-Za-z_][A-Za-z0-9_]*)(?:\.[^}\s]+)?\s*\}\}`)
	reBlockExprRef     = regexp.MustCompile(`\bblocks\.([A-Za-z_][A-Za-z0-9_]*)\b`)
)

// validateLLMLogicBlocks validates all block-based AIP Logic DAG pipelines (Rule FT011),
// checking block schemas, acyclic intra-function block dependencies, and inter-function call cycles.
func (c *compiler) validateLLMLogicBlocks() {
	fnLoc := make(map[string]located[rawFunctionType], len(c.functionTypes))
	for _, l := range c.functionTypes {
		fnLoc[l.v.APIName] = l
	}

	// Track call_function edges across LLM functions for inter-function cycle checks.
	fnCalls := map[string][]string{}

	fnNames := make([]string, 0, len(c.out.FunctionTypes))
	for name := range c.out.FunctionTypes {
		fnNames = append(fnNames, name)
	}
	sort.Strings(fnNames)

	for _, fnName := range fnNames {
		ft := c.out.FunctionTypes[fnName]
		if ft == nil || ft.LLM == nil || len(ft.LLM.Blocks) == 0 {
			continue
		}
		p := "functionTypes." + ft.APIName
		loc, hasLoc := fnLoc[fnName]
		var blocksNode *yaml.Node
		if hasLoc {
			if llmNode := fieldNode(loc.node, "llm"); llmNode != nil {
				blocksNode = fieldNode(llmNode, "blocks")
			}
		}

		seenIDs := map[string]int{}
		for i := range ft.LLM.Blocks {
			b := &ft.LLM.Blocks[i]
			bp := fmt.Sprintf("%s.llm.blocks[%d]", p, i)
			var itemNode *yaml.Node
			pos := ft.Pos
			if hasLoc && blocksNode != nil && blocksNode.Kind == yaml.SequenceNode && i < len(blocksNode.Content) {
				itemNode = blocksNode.Content[i]
				pos = posOf(loc.file, itemNode)
				c.checkKeys(loc.file, itemNode, bp,
					"id", "kind", "displayName", "dependsOn",
					"objectType", "interfaceType", "where", "orderBy", "limit",
					"functionType", "arguments",
					"expression",
					"model", "prompt", "outputSchema",
					"condition", "then", "else",
				)
			}
			b.ID = strings.TrimSpace(b.ID)
			b.Kind = strings.TrimSpace(b.Kind)
			if !reMemberName.MatchString(b.ID) {
				c.errf("FT011", pos, bp+".id", "logic block id %q must match %s", b.ID, reMemberName)
				continue
			}
			if prev, dup := seenIDs[b.ID]; dup {
				c.errf("FT011", pos, bp+".id", "duplicate logic block id %q (first declared at blocks[%d])", b.ID, prev)
				continue
			}
			seenIDs[b.ID] = i

			switch b.Kind {
			case LogicBlockQueryObjects:
				ot := strings.TrimSpace(b.ObjectType)
				it := strings.TrimSpace(b.InterfaceType)
				if (ot == "" && it == "") || (ot != "" && it != "") {
					c.errf("FT011", pos, bp, "query_objects block %q must declare exactly one of objectType or interfaceType", b.ID)
				} else if ot != "" && c.out.ObjectTypes[ot] == nil {
					c.errf("FT011", pos, bp+".objectType", "query_objects block %q references unknown objectType %q%s", b.ID, ot, didYouMean(ot, keys(c.out.ObjectTypes)))
				} else if it != "" && c.out.InterfaceTypes[it] == nil {
					c.errf("FT011", pos, bp+".interfaceType", "query_objects block %q references unknown interfaceType %q%s", b.ID, it, didYouMean(it, keys(c.out.InterfaceTypes)))
				}
				if b.Limit < 0 || b.Limit > 500 {
					c.errf("FT011", pos, bp+".limit", "query_objects block %q limit must be between 1 and 500 (got %d)", b.ID, b.Limit)
				}
			case LogicBlockCallFunction:
				target := strings.TrimSpace(b.FunctionType)
				if target == "" {
					c.errf("FT011", pos, bp+".functionType", "call_function block %q requires functionType", b.ID)
				} else if target == ft.APIName {
					c.errf("FT011", pos, bp+".functionType", "call_function block %q cannot recursively call itself (%q)", b.ID, target)
				} else if c.out.FunctionTypes[target] == nil {
					c.errf("FT011", pos, bp+".functionType", "call_function block %q references unknown read-only functionType %q%s", b.ID, target, didYouMean(target, keys(c.out.FunctionTypes)))
				} else {
					fnCalls[ft.APIName] = append(fnCalls[ft.APIName], target)
				}
			case LogicBlockCELCompute:
				exprSrc := strings.TrimSpace(b.Expression)
				if exprSrc == "" {
					c.errf("FT011", pos, bp+".expression", "cel_compute block %q requires a non-empty CEL expression", b.ID)
				} else if logicBlockExprHook != nil {
					if err := logicBlockExprHook(exprSrc, false); err != nil {
						c.errf("FT011", pos, bp+".expression", "cel_compute block %q expression is invalid: %v", b.ID, err)
					}
				}
			case LogicBlockLLMStructured:
				if b.Prompt == nil || strings.TrimSpace(b.Prompt.Template) == "" {
					c.errf("FT011", pos, bp+".prompt.template", "llm_structured block %q requires prompt.template", b.ID)
				}
			case LogicBlockConditional:
				cond := strings.TrimSpace(b.Condition)
				if cond == "" {
					c.errf("FT011", pos, bp+".condition", "conditional block %q requires a non-empty boolean condition", b.ID)
				} else if logicBlockExprHook != nil {
					if err := logicBlockExprHook(cond, true); err != nil {
						c.errf("FT011", pos, bp+".condition", "conditional block %q condition is invalid: %v", b.ID, err)
					}
				}
			default:
				c.errf("FT011", pos, bp+".kind", "logic block %q has unsupported kind %q (must be query_objects, call_function, cel_compute, llm_structured, or conditional)", b.ID, b.Kind)
			}
		}

		// Validate resultBlock references a declared block id.
		if rb := strings.TrimSpace(ft.LLM.ResultBlock); rb != "" {
			if _, ok := seenIDs[rb]; !ok {
				c.errf("FT011", ft.Pos, p+".llm.resultBlock", "llm.resultBlock %q does not match any block id in llm.blocks", rb)
			}
		}

		// Build merged dependency graph (explicit dependsOn + implicit blocks.<id> references) and verify DAG acyclicity.
		deps := make(map[string][]string, len(ft.LLM.Blocks))
		for i := range ft.LLM.Blocks {
			b := &ft.LLM.Blocks[i]
			if _, ok := seenIDs[b.ID]; !ok {
				continue
			}
			bp := fmt.Sprintf("%s.llm.blocks[%d]", p, i)
			depSet := map[string]bool{}
			addDep := func(ref, fieldPath string) {
				ref = strings.TrimSpace(ref)
				if ref == "" {
					return
				}
				if ref == b.ID {
					c.errf("FT011", ft.Pos, fieldPath, "logic block %q cannot depend on itself", b.ID)
					return
				}
				if _, exists := seenIDs[ref]; !exists {
					c.errf("FT011", ft.Pos, fieldPath, "logic block %q references unknown block %q", b.ID, ref)
					return
				}
				if !depSet[ref] {
					depSet[ref] = true
					deps[b.ID] = append(deps[b.ID], ref)
				}
			}
			for _, d := range b.DependsOn {
				addDep(d, bp+".dependsOn")
			}
			for _, ref := range extractImplicitBlockRefs(b) {
				addDep(ref, bp)
			}
			sort.Strings(deps[b.ID])
			b.DependsOn = deps[b.ID]
		}

		if cycle := detectStringCycle(seenIDs, deps); len(cycle) > 0 {
			c.errf("FT011", ft.Pos, p+".llm.blocks", "llm.blocks contains a dependency cycle: %s", strings.Join(cycle, " -> "))
		}
	}

	// Detect inter-function call_function cycles across LLM functions.
	if len(fnCalls) > 0 {
		nodes := map[string]int{}
		for name := range fnCalls {
			nodes[name] = 1
		}
		if cycle := detectStringCycle(nodes, fnCalls); len(cycle) > 0 {
			first := cycle[0]
			pos := SourcePos{}
			if ft := c.out.FunctionTypes[first]; ft != nil {
				pos = ft.Pos
			}
			c.errf("FT011", pos, "functionTypes."+first+".llm.blocks", "call_function across AIP Logic functions forms a cycle: %s", strings.Join(cycle, " -> "))
		}
	}
}

func extractImplicitBlockRefs(b *LLMLogicBlock) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	scanTemplate := func(s string) {
		for _, m := range reBlockTemplateRef.FindAllStringSubmatch(s, -1) {
			if len(m) >= 2 {
				add(m[1])
			}
		}
	}
	scanExpr := func(s string) {
		for _, m := range reBlockExprRef.FindAllStringSubmatch(s, -1) {
			if len(m) >= 2 {
				add(m[1])
			}
		}
	}
	var scanAny func(v any)
	scanAny = func(v any) {
		switch x := v.(type) {
		case string:
			scanTemplate(x)
		case map[string]any:
			for _, mv := range x {
				scanAny(mv)
			}
		case []any:
			for _, iv := range x {
				scanAny(iv)
			}
		}
	}
	scanAny(b.Where)
	scanAny(b.Arguments)
	scanAny(b.Then)
	scanAny(b.Else)
	if b.Prompt != nil {
		scanTemplate(b.Prompt.System)
		scanTemplate(b.Prompt.Template)
	}
	if b.Expression != "" {
		scanExpr(b.Expression)
	}
	if b.Condition != "" {
		scanExpr(b.Condition)
	}
	sort.Strings(out)
	return out
}

// TopologicalOrderLogicBlocks returns the deterministic topological order of blocks for execution.
func TopologicalOrderLogicBlocks(blocks []LLMLogicBlock) ([]LLMLogicBlock, error) {
	byID := make(map[string]LLMLogicBlock, len(blocks))
	origIdx := make(map[string]int, len(blocks))
	inDeg := make(map[string]int, len(blocks))
	dependents := make(map[string][]string, len(blocks))
	for i, b := range blocks {
		byID[b.ID] = b
		origIdx[b.ID] = i
		inDeg[b.ID] = 0
	}
	for _, b := range blocks {
		seen := map[string]bool{}
		for _, dep := range b.DependsOn {
			if _, ok := byID[dep]; !ok || seen[dep] {
				continue
			}
			seen[dep] = true
			inDeg[b.ID]++
			dependents[dep] = append(dependents[dep], b.ID)
		}
	}
	ready := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if inDeg[b.ID] == 0 {
			ready = append(ready, b.ID)
		}
	}
	sort.Slice(ready, func(i, j int) bool { return origIdx[ready[i]] < origIdx[ready[j]] })

	out := make([]LLMLogicBlock, 0, len(blocks))
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		out = append(out, byID[cur])
		for _, nxt := range dependents[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				ready = append(ready, nxt)
				sort.Slice(ready, func(i, j int) bool { return origIdx[ready[i]] < origIdx[ready[j]] })
			}
		}
	}
	if len(out) != len(blocks) {
		return nil, fmt.Errorf("llm.blocks dependency graph contains a cycle")
	}
	return out, nil
}

func detectStringCycle(nodes map[string]int, adj map[string][]string) []string {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := map[string]int{}
	var stack []string
	var dfs func(u string) []string
	dfs = func(u string) []string {
		state[u] = visiting
		stack = append(stack, u)
		for _, v := range adj[u] {
			if state[v] == visiting {
				for i, n := range stack {
					if n == v {
						cyc := append([]string{}, stack[i:]...)
						cyc = append(cyc, v)
						return cyc
					}
				}
			}
			if state[v] == unvisited {
				if cyc := dfs(v); len(cyc) > 0 {
					return cyc
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[u] = visited
		return nil
	}
	ordered := make([]string, 0, len(nodes))
	for k := range nodes {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)
	for _, u := range ordered {
		if state[u] == unvisited {
			if cyc := dfs(u); len(cyc) > 0 {
				return cyc
			}
		}
	}
	return nil
}
