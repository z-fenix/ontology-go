package spec

import (
	"fmt"
	"sort"
)

// ChangeKind categorizes a single difference between two ontology versions.
type ChangeKind string

const (
	AddObjectType         ChangeKind = "add_object_type"
	DropObjectTypeC       ChangeKind = "drop_object_type"
	RenameObjectType      ChangeKind = "rename_object_type"
	AddProperty           ChangeKind = "add_property"
	AddRequiredProp       ChangeKind = "add_required_property"
	DropProperty          ChangeKind = "drop_property"
	ChangePropertyType    ChangeKind = "change_property_type"
	ChangePrimaryKey      ChangeKind = "change_primary_key"
	TightenConstraint     ChangeKind = "tighten_constraint"
	AddLinkType           ChangeKind = "add_link_type"
	DropLinkType          ChangeKind = "drop_link_type"
	AddInterfaceType      ChangeKind = "add_interface_type"
	DropInterfaceType     ChangeKind = "drop_interface_type"
	AddActionType         ChangeKind = "add_action_type"
	DropActionType        ChangeKind = "drop_action_type"
	ChangeActionParams    ChangeKind = "change_action_params"
	ChangeSystemReader    ChangeKind = "change_system_reader"
	AddFunctionType       ChangeKind = "add_function_type"
	DropFunctionType      ChangeKind = "drop_function_type"
	ChangeFunctionSig     ChangeKind = "change_function_signature"
	AddValueType          ChangeKind = "add_value_type"
	DropValueType         ChangeKind = "drop_value_type"
	AddObjectView         ChangeKind = "add_object_view"
	DropObjectView        ChangeKind = "drop_object_view"
	AddWorkshopApp        ChangeKind = "add_workshop_app"
	DropWorkshopApp       ChangeKind = "drop_workshop_app"
	AddWritebackSink      ChangeKind = "add_writeback_sink"
	DropWritebackSink     ChangeKind = "drop_writeback_sink"
	AddEventSubscription  ChangeKind = "add_event_subscription"
	DropEventSubscription ChangeKind = "drop_event_subscription"
	AddSkillType          ChangeKind = "add_skill_type"
	DropSkillType         ChangeKind = "drop_skill_type"
	ChangeSkillType       ChangeKind = "change_skill_type"
	AddAgentType          ChangeKind = "add_agent_type"
	DropAgentType         ChangeKind = "drop_agent_type"
	ChangeAgentType       ChangeKind = "change_agent_type"
	AddIndex              ChangeKind = "add_index"
	DropIndex             ChangeKind = "drop_index"
	ChangeStateMachine    ChangeKind = "change_state_machine"
)

// Change is one difference. Breaking changes require a matching migration to publish.
type Change struct {
	Kind     ChangeKind `json:"kind"`
	Path     string     `json:"path"`
	Breaking bool       `json:"breaking"`
	Detail   string     `json:"detail,omitempty"`
}

// ChangeSet is the ordered result of a diff.
type ChangeSet struct {
	Changes []Change `json:"changes"`
}

// HasBreaking reports whether any change is breaking.
func (cs ChangeSet) HasBreaking() bool {
	for _, c := range cs.Changes {
		if c.Breaking {
			return true
		}
	}
	return false
}

// numericWidening lists allowed widening casts (non-breaking when applied as a cast migration).
var numericWidening = map[BaseType]map[BaseType]bool{
	TInteger: {TLong: true, TDouble: true, TDecimal: true, TString: true},
	TLong:    {TDouble: true, TDecimal: true, TString: true},
	TDouble:  {TString: true},
	TDecimal: {TString: true},
	TUUID:    {TString: true},
}

// Diff compares two compiled ontologies (old may be nil for a first publish).
func Diff(old, new *CompiledOntology) ChangeSet {
	var cs ChangeSet
	add := func(k ChangeKind, path string, breaking bool, detail string) {
		cs.Changes = append(cs.Changes, Change{Kind: k, Path: path, Breaking: breaking, Detail: detail})
	}
	if old == nil {
		old = &CompiledOntology{}
	}

	diffMapKeys(old.ValueTypes, new.ValueTypes,
		func(name string) { add(AddValueType, "valueTypes."+name, false, "") },
		func(name string) { add(DropValueType, "valueTypes."+name, true, "value type removed") })

	// Pair active renameObjectType migrations so Diff emits RenameObjectType (and diffs properties
	// across the rename) rather than an unrelated drop + add pair.
	renameToFrom := map[string]string{}
	renameFromTo := map[string]string{}
	for _, m := range new.Migrations {
		if m.Type != MigRenameObjectType || m.From == "" || m.To == "" || m.From == m.To {
			continue
		}
		o, no := old.ObjectTypes[m.From], new.ObjectTypes[m.To]
		if o != nil && !o.IsVirtual() && no != nil && !no.IsVirtual() &&
			new.ObjectTypes[m.From] == nil && old.ObjectTypes[m.To] == nil {
			renameFromTo[m.From] = m.To
			renameToFrom[m.To] = m.From
		}
	}

	// Object types (skip synthesized virtual types, which hold no physical obj.* tables).
	for _, name := range sortedUnion(keys(old.ObjectTypes), keys(new.ObjectTypes)) {
		if _, renamedAway := renameFromTo[name]; renamedAway {
			continue
		}
		if fromName, renamedHere := renameToFrom[name]; renamedHere {
			o := old.ObjectTypes[fromName]
			no := new.ObjectTypes[name]
			path := "objectTypes." + name
			add(RenameObjectType, path, true, fmt.Sprintf("renamed from %s", fromName))
			diffObjectType(o, no, path, add)
			continue
		}
		o, no := old.ObjectTypes[name], new.ObjectTypes[name]
		if o.IsVirtual() {
			o = nil
		}
		if no.IsVirtual() {
			no = nil
		}
		if o == nil && no == nil {
			continue
		}
		path := "objectTypes." + name
		switch {
		case o == nil:
			add(AddObjectType, path, false, "")
			diffIndexes(nil, no.Indexes, path, add)
		case no == nil:
			add(DropObjectTypeC, path, true, "object type removed")
		default:
			diffObjectType(o, no, path, add)
		}
	}

	// Link types (skip synthesized virtual links).
	for _, name := range sortedUnion(keys(old.LinkTypes), keys(new.LinkTypes)) {
		ol, nl := old.LinkTypes[name], new.LinkTypes[name]
		if ol.IsVirtual() {
			ol = nil
		}
		if nl.IsVirtual() {
			nl = nil
		}
		switch {
		case ol == nil && nl != nil:
			add(AddLinkType, "linkTypes."+name, false, "")
		case ol != nil && nl == nil:
			add(DropLinkType, "linkTypes."+name, true, "link type removed")
		case ol != nil && nl != nil:
			for _, pn := range sortedUnion(keys(ol.Properties), keys(nl.Properties)) {
				op, np := ol.Properties[pn], nl.Properties[pn]
				pp := "linkTypes." + name + ".properties." + pn
				switch {
				case op == nil:
					add(AddProperty, pp, false, "")
				case np == nil:
					add(DropProperty, pp, true, "edge property removed")
				case op.Type.String() != np.Type.String():
					add(ChangePropertyType, pp, true, fmt.Sprintf("%s -> %s", op.Type, np.Type))
				}
			}
		}
	}

	// Interface types: removing an interface breaks polymorphic callers.
	for _, name := range sortedUnion(keys(old.InterfaceTypes), keys(new.InterfaceTypes)) {
		o, no := old.InterfaceTypes[name], new.InterfaceTypes[name]
		path := "interfaceTypes." + name
		switch {
		case o == nil:
			add(AddInterfaceType, path, false, "")
		case no == nil:
			add(DropInterfaceType, path, true, "interface type removed")
		}
	}

	// Action types: add/drop non-breaking (actions hold no stored data); param changes are a warning-level change.
	for _, name := range sortedUnion(keys(old.ActionTypes), keys(new.ActionTypes)) {
		o, no := old.ActionTypes[name], new.ActionTypes[name]
		path := "actionTypes." + name
		switch {
		case o == nil:
			add(AddActionType, path, false, "")
		case no == nil:
			add(DropActionType, path, false, "action type removed")
		default:
			if !sameParams(o, no) {
				add(ChangeActionParams, path, false, "action parameters changed")
			}
		}
		// Reviewers have to see what a function may read as a service account.
		before, after := o.systemReader(), no.systemReader()
		switch {
		case after == nil && before != nil:
			add(ChangeSystemReader, path+".function.systemReader", false, "the function no longer reads as a service account")
		case !before.Covers(after) || !after.Covers(before):
			add(ChangeSystemReader, path+".function.systemReader", false, "the function reads as service account "+after.String())
		}
	}
	// Function types: read-only compute functions hold no stored data, so changes are non-breaking.
	for _, name := range sortedUnion(keys(old.FunctionTypes), keys(new.FunctionTypes)) {
		o, no := old.FunctionTypes[name], new.FunctionTypes[name]
		path := "functionTypes." + name
		switch {
		case o == nil:
			add(AddFunctionType, path, false, "")
		case no == nil:
			add(DropFunctionType, path, false, "function type removed")
		default:
			if !sameFunctionSig(o, no) {
				add(ChangeFunctionSig, path, false, "function signature changed")
			}
		}
	}
	// Declarative ObjectViews & WorkshopApps: metadata-only UI definitions, non-breaking.
	diffMapKeys(old.ObjectViews, new.ObjectViews,
		func(name string) { add(AddObjectView, "objectViews."+name, false, "") },
		func(name string) { add(DropObjectView, "objectViews."+name, false, "object view removed") })
	diffMapKeys(old.WorkshopApps, new.WorkshopApps,
		func(name string) { add(AddWorkshopApp, "workshopApps."+name, false, "") },
		func(name string) { add(DropWorkshopApp, "workshopApps."+name, false, "workshop app removed") })
	diffMapKeys(old.WritebackSinks, new.WritebackSinks,
		func(name string) { add(AddWritebackSink, "writebackSinks."+name, false, "") },
		func(name string) { add(DropWritebackSink, "writebackSinks."+name, false, "writeback sink removed") })
	diffMapKeys(old.EventSubscriptions, new.EventSubscriptions,
		func(name string) { add(AddEventSubscription, "eventSubscriptions."+name, false, "") },
		func(name string) {
			add(DropEventSubscription, "eventSubscriptions."+name, false, "event subscription removed")
		})

	// Declarative SkillTypes: removing a skillType or changing its required capabilities is surfaced in Diff.
	for _, name := range sortedUnion(keys(old.SkillTypes), keys(new.SkillTypes)) {
		o, no := old.SkillTypes[name], new.SkillTypes[name]
		path := "skillTypes." + name
		switch {
		case o == nil:
			add(AddSkillType, path, false, "")
		case no == nil:
			add(DropSkillType, path, false, "skill type removed")
		default:
			if o.Description != no.Description || o.When != no.When || o.Body != no.Body ||
				fmt.Sprint(o.Steps) != fmt.Sprint(no.Steps) ||
				fmt.Sprint(o.ActionTypes) != fmt.Sprint(no.ActionTypes) ||
				fmt.Sprint(o.FunctionTypes) != fmt.Sprint(no.FunctionTypes) {
				add(ChangeSkillType, path, false, "skill definition changed")
			}
		}
	}

	// Versioned AgentTypes: removing an agentType or weakening guardrails under auto_safe is breaking.
	for _, name := range sortedUnion(keys(old.AgentTypes), keys(new.AgentTypes)) {
		o, no := old.AgentTypes[name], new.AgentTypes[name]
		path := "agentTypes." + name
		switch {
		case o == nil:
			add(AddAgentType, path, false, "")
		case no == nil:
			add(DropAgentType, path, true, "agent type removed")
		default:
			if detail, weakened := diffAgentType(o, no); detail != "" {
				add(ChangeAgentType, path, weakened, detail)
			}
		}
	}
	return cs
}

func diffAgentType(o, no *AgentType) (string, bool) {
	var parts []string
	weakened := false
	if o.PermissionMode != no.PermissionMode {
		parts = append(parts, fmt.Sprintf("permissionMode %s -> %s", o.PermissionMode, no.PermissionMode))
		if no.PermissionMode == "auto_safe" {
			weakened = true
		}
	}
	if o.Guardrails != no.Guardrails {
		parts = append(parts, "guardrails changed")
		if no.Guardrails.DirectInjection == "OFF" && o.Guardrails.DirectInjection != "OFF" {
			weakened = true
		}
		if !no.Guardrails.TaintDowngradeToApproval && o.Guardrails.TaintDowngradeToApproval {
			weakened = true
		}
		if o.Guardrails.CitationPolicy == CitationPolicyBlockOnUnverified && no.Guardrails.CitationPolicy != CitationPolicyBlockOnUnverified {
			weakened = true
		}
	}
	if o.SystemPrompt != no.SystemPrompt || o.PromptVersionRef != no.PromptVersionRef {
		parts = append(parts, "prompt changed")
	}
	if fmt.Sprint(o.Capabilities) != fmt.Sprint(no.Capabilities) {
		parts = append(parts, "capabilities changed")
	}
	if fmt.Sprint(o.Model) != fmt.Sprint(no.Model) {
		parts = append(parts, "model changed")
	}
	if len(parts) == 0 {
		return "", false
	}
	detail := parts[0]
	for _, p := range parts[1:] {
		detail += "; " + p
	}
	return detail, weakened
}

func sameFunctionSig(o, no *FunctionType) bool {
	if o.Output.Type.String() != no.Output.Type.String() || len(o.Parameters) != len(no.Parameters) {
		return false
	}
	for name, p := range o.Parameters {
		q, ok := no.Parameters[name]
		if !ok || p.Type.String() != q.Type.String() || p.Required != q.Required {
			return false
		}
	}
	return true
}

func diffObjectType(o, no *ObjectType, path string, add func(ChangeKind, string, bool, string)) {
	if o.PrimaryKey != no.PrimaryKey {
		add(ChangePrimaryKey, path+".primaryKey", true,
			fmt.Sprintf("primary key changed from %q to %q", o.PrimaryKey, no.PrimaryKey))
	}
	for _, pname := range sortedUnion(o.PropertyOrder, no.PropertyOrder) {
		op, np := o.Properties[pname], no.Properties[pname]
		pp := path + ".properties." + pname
		switch {
		case op == nil:
			if np.Required {
				add(AddRequiredProp, pp, true, "new required property needs a backfill migration or default")
			} else {
				add(AddProperty, pp, false, "")
			}
		case np == nil:
			// Dropping a query-time derived property loses no stored user edits.
			add(DropProperty, pp, !op.IsDerived(), "property removed")
		default:
			if op.Type.String() != np.Type.String() {
				breaking := !op.IsDerived() && !np.IsDerived()
				detail := fmt.Sprintf("type changed %s -> %s", op.Type, np.Type)
				if numericWidening[op.Type.Base][np.Type.Base] {
					detail += " (widening; needs castProperty migration)"
				}
				add(ChangePropertyType, pp, breaking, detail)
			}
			if tightened(op.Constraints, np.Constraints) {
				add(TightenConstraint, pp, true, "constraint tightened")
			}
			if op.Type.Base == TStruct && np.Type.Base == TStruct && structTightened(op.Fields, np.Fields) {
				add(TightenConstraint, pp+".fields", true, "struct field contract tightened")
			}
		}
	}
	diffIndexes(o.Indexes, no.Indexes, path, add)
	if fmt.Sprint(o.StateMachine) != fmt.Sprint(no.StateMachine) {
		add(ChangeStateMachine, path+".stateMachine", false, "state machine configuration changed")
	}
}

// diffIndexes compares declared indexes. They only change how fast searches are, and follow after the publish.
func diffIndexes(old, new []ObjectIndex, path string, add func(ChangeKind, string, bool, string)) {
	byFields := func(list []ObjectIndex) map[string]bool {
		m := make(map[string]bool, len(list))
		for _, ix := range list {
			m[ix.String()] = true
		}
		return m
	}
	diffMapKeys(byFields(old), byFields(new),
		func(fields string) {
			add(AddIndex, path+".indexes", false, "index on "+fields+", created in the background")
		},
		func(fields string) { add(DropIndex, path+".indexes", false, "index on "+fields+" removed") })
}

// tightened reports whether new constraints reject values the old ones accepted (conservative).
func tightened(o, n Constraints) bool {
	if o.Regex == nil && n.Regex != nil {
		return true
	}
	if n.Max != nil && (o.Max == nil || *n.Max < *o.Max) {
		return true
	}
	if n.Min != nil && (o.Min == nil || *n.Min > *o.Min) {
		return true
	}
	if n.MaxLen != nil && (o.MaxLen == nil || *n.MaxLen < *o.MaxLen) {
		return true
	}
	if len(o.Enum) > 0 && len(n.Enum) > 0 {
		set := map[string]bool{}
		for _, e := range n.Enum {
			set[e] = true
		}
		for _, e := range o.Enum {
			if !set[e] {
				return true // a previously allowed value is no longer permitted
			}
		}
	}
	return false
}

func structTightened(o, n map[string]*StructField) bool {
	if len(n) == 0 {
		return false
	}
	if len(o) == 0 {
		// Adding required subfields to an previously untyped struct rejects existing rows missing them.
		for _, nf := range n {
			if nf.Required {
				return true
			}
		}
		return false
	}
	for name, nf := range n {
		of, ok := o[name]
		if !ok {
			if nf.Required {
				return true
			}
			continue
		}
		if of.Type.String() != nf.Type.String() || (!of.Required && nf.Required) || tightened(of.Constraints, nf.Constraints) {
			return true
		}
		if structTightened(of.Fields, nf.Fields) {
			return true
		}
	}
	return false
}

func sameParams(o, no *ActionType) bool {
	if len(o.Parameters) != len(no.Parameters) {
		return false
	}
	for name, p := range o.Parameters {
		q, ok := no.Parameters[name]
		if !ok || p.Type != q.Type || p.Required != q.Required {
			return false
		}
	}
	return true
}

func diffMapKeys[V any](old, new map[string]V, onAdd, onDrop func(string)) {
	for _, k := range sortedUnion(keys(old), keys(new)) {
		_, inOld := old[k]
		_, inNew := new[k]
		switch {
		case !inOld:
			onAdd(k)
		case !inNew:
			onDrop(k)
		}
	}
}

func sortedUnion(a, b []string) []string {
	set := map[string]bool{}
	for _, x := range a {
		set[x] = true
	}
	for _, x := range b {
		set[x] = true
	}
	out := make([]string, 0, len(set))
	for x := range set {
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}

// MigrationCoverage reports breaking changes that lack a declared migration.
// This enforces Spec §3.6 / PUB002 at publish time. A renameProperty covers both halves of the
// rename as seen by Diff: the dropped old name and the new name when it is required.
func MigrationCoverage(cs ChangeSet, migrations []Migration) []Change {
	covered := func(c Change) bool {
		for _, m := range migrations {
			switch c.Kind {
			case DropProperty:
				if m.Type == MigDropProperty && pathHasProp(c.Path, m.ObjectType, m.Property) {
					return true
				}
				if m.Type == MigRenameProperty && pathHasProp(c.Path, m.ObjectType, m.From) {
					return true
				}
			case ChangePropertyType:
				if m.Type == MigCastProperty && pathHasProp(c.Path, m.ObjectType, m.Property) {
					return true
				}
			case AddRequiredProp:
				if (m.Type == MigBackfill || m.Type == MigTransformProperty) && pathHasProp(c.Path, m.ObjectType, m.Property) {
					return true
				}
				if m.Type == MigRenameProperty && pathHasProp(c.Path, m.ObjectType, m.To) {
					return true
				}
			case DropObjectTypeC:
				if m.Type == MigDropObjectType && m.ObjectType != "" && c.Path == "objectTypes."+m.ObjectType {
					return true
				}
			case RenameObjectType:
				if m.Type == MigRenameObjectType && m.From != "" && m.To != "" && c.Path == "objectTypes."+m.To {
					return true
				}
			case ChangePrimaryKey:
				return false // never coverable in MVP
			case TightenConstraint, DropValueType, DropLinkType:
				return false // require explicit flag, handled by caller
			}
		}
		return false
	}
	var missing []Change
	for _, c := range cs.Changes {
		if c.Breaking && !covered(c) {
			missing = append(missing, c)
		}
	}
	return missing
}

func pathHasProp(path, objType, prop string) bool {
	return objType != "" && prop != "" &&
		path == "objectTypes."+objType+".properties."+prop
}
