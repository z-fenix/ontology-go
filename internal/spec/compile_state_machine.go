package spec

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// checkStateMachine validates ObjectType.stateMachine (rule OT040).
// It runs after ActionTypes are compiled so allowedActions can be verified against declared ActionTypes.
func (c *compiler) checkStateMachine(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot == nil || ot.StateMachine == nil {
		return
	}
	sm := ot.StateMachine
	smPath := p + ".stateMachine"
	smNode := fieldNode(n, "stateMachine")
	smPos := fieldPos(f, n, "stateMachine")

	if smNode != nil {
		c.checkKeys(f, smNode, smPath, "property", "initial", "terminalStates", "enforceOnSync", "transitions")
		if trNode := fieldNode(smNode, "transitions"); trNode != nil && trNode.Kind == yaml.SequenceNode {
			for i, item := range trNode.Content {
				c.checkKeys(f, item, fmt.Sprintf("%s.transitions[%d]", smPath, i), "from", "to", "allowedActions", "description")
			}
		}
	}

	if !ot.HasMaterializedTable() {
		c.errf("OT040", smPos, smPath, "stateMachine cannot be declared on virtual object type %q", ot.APIName)
	}

	sm.Property = strings.TrimSpace(sm.Property)
	sm.Initial = strings.TrimSpace(sm.Initial)
	var enumAllowed map[string]bool
	var enumList []string

	if sm.Property == "" {
		c.errf("OT040", smPos, smPath+".property", "stateMachine.property is required")
	} else {
		prop := ot.Properties[sm.Property]
		if prop == nil {
			c.errf("OT040", smPos, smPath+".property", "stateMachine.property references unknown property %q on %s%s", sm.Property, ot.APIName, didYouMean(sm.Property, ot.PropertyOrder))
		} else if prop.IsDerived() || prop.Type.Base != TString {
			c.errf("OT040", smPos, smPath+".property", "stateMachine.property %q must be a stored string property, got %s", sm.Property, prop.Type)
		} else {
			enumList = prop.Constraints.Enum
			if len(enumList) == 0 && prop.ValueType != "" {
				if vt := c.out.ValueTypes[prop.ValueType]; vt != nil {
					enumList = vt.Constraints.Enum
				}
			}
			if len(enumList) > 0 {
				enumAllowed = make(map[string]bool, len(enumList))
				for _, v := range enumList {
					enumAllowed[v] = true
				}
			}
		}
	}

	checkStateInEnum := func(path, state string) {
		if len(enumAllowed) > 0 && state != "" && !enumAllowed[state] {
			c.errf("OT040", smPos, path, "state %q is not in property %s.%s enum %v", state, ot.APIName, sm.Property, enumList)
		}
	}

	if sm.Initial == "" {
		c.errf("OT040", smPos, smPath+".initial", "stateMachine.initial is required")
	} else {
		checkStateInEnum(smPath+".initial", sm.Initial)
	}

	enforce := strings.ToUpper(strings.TrimSpace(sm.EnforceOnSync))
	if enforce == "" {
		enforce = "WARN"
	}
	if enforce != "WARN" && enforce != "BLOCK" {
		c.errf("OT040", smPos, smPath+".enforceOnSync", "stateMachine.enforceOnSync must be WARN or BLOCK; got %q", sm.EnforceOnSync)
	} else {
		sm.EnforceOnSync = enforce
	}

	terminalSet := make(map[string]bool, len(sm.TerminalStates))
	for i := range sm.TerminalStates {
		ts := strings.TrimSpace(sm.TerminalStates[i])
		sm.TerminalStates[i] = ts
		tp := fmt.Sprintf("%s.terminalStates[%d]", smPath, i)
		if ts == "" {
			c.errf("OT040", smPos, tp, "stateMachine.terminalStates entries must not be empty")
			continue
		}
		if terminalSet[ts] {
			c.errf("OT040", smPos, tp, "duplicate terminal state %q", ts)
			continue
		}
		terminalSet[ts] = true
		checkStateInEnum(tp, ts)
	}

	if len(sm.Transitions) == 0 {
		c.errf("OT040", smPos, smPath+".transitions", "stateMachine.transitions must declare at least one transition")
		return
	}

	for i := range sm.Transitions {
		tr := &sm.Transitions[i]
		tp := fmt.Sprintf("%s.transitions[%d]", smPath, i)
		tr.To = strings.TrimSpace(tr.To)
		if len(tr.From) == 0 {
			c.errf("OT040", smPos, tp+".from", "stateMachine transition.from must not be empty")
		}
		if tr.To == "" {
			c.errf("OT040", smPos, tp+".to", "stateMachine transition.to is required")
		} else {
			checkStateInEnum(tp+".to", tr.To)
		}
		seenFrom := map[string]bool{}
		for j := range tr.From {
			from := strings.TrimSpace(tr.From[j])
			tr.From[j] = from
			fp := fmt.Sprintf("%s.from[%d]", tp, j)
			if from == "" {
				c.errf("OT040", smPos, fp, "stateMachine transition.from entry must not be empty")
				continue
			}
			if seenFrom[from] {
				c.errf("OT040", smPos, fp, "duplicate from state %q in transition", from)
				continue
			}
			seenFrom[from] = true
			checkStateInEnum(fp, from)
			if terminalSet[from] {
				c.errf("OT040", smPos, fp, "terminal state %q cannot have outgoing transition to %q", from, tr.To)
			}
			if from == tr.To {
				c.errf("OT040", smPos, tp, "self-loop transition %q -> %q is not permitted", from, tr.To)
			}
		}
		for j := range tr.AllowedActions {
			act := strings.TrimSpace(tr.AllowedActions[j])
			tr.AllowedActions[j] = act
			ap := fmt.Sprintf("%s.allowedActions[%d]", tp, j)
			if act == "" {
				c.errf("OT040", smPos, ap, "allowedActions entry must not be empty")
				continue
			}
			if _, ok := c.out.ActionTypes[act]; !ok {
				c.errf("OT040", smPos, ap, "stateMachine allowedAction %q is not a declared actionType%s", act, didYouMean(act, keys(c.out.ActionTypes)))
			}
		}
	}

	// Warn/error if initial is not reachable or disconnected? Terminal initial without transitions is already rejected by len(transitions)==0,
	// and terminalSet[from] ensures terminalStates have zero outgoing edges.
	_ = slices.Contains(sm.TerminalStates, sm.Initial)
}
