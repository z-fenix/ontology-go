package action

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// celVars builds the CEL activation: primitives as-is, objects as property maps, plus `user`, `params`, and `rules`.
func celVars(ont *spec.CompiledOntology, at *spec.ActionType, rp *resolvedParams, objs map[objstore.ObjectRef]*objstore.Object, actor Actor) map[string]any {
	vars := map[string]any{}
	paramsMap := map[string]any{}
	for _, name := range at.ParamOrder {
		p := at.Parameters[name]
		switch p.Type.Kind {
		case spec.KindObjectRef:
			if ref, ok := rp.refs[name]; ok {
				v := celObject(ont, objs[ref])
				vars[name] = v
				paramsMap[name] = v
			} else {
				vars[name] = map[string]any{}
				paramsMap[name] = map[string]any{}
			}
		case spec.KindObjectRefList:
			list := []any{}
			for _, ref := range rp.refLists[name] {
				list = append(list, celObject(ont, objs[ref]))
			}
			vars[name] = list
			paramsMap[name] = list
		case spec.KindObjectSet:
			list := []any{}
			for _, ref := range rp.objectSets[name] {
				list = append(list, celObject(ont, objs[ref]))
			}
			vars[name] = list
			paramsMap[name] = list
		default:
			v, ok := rp.values[name]
			if !ok {
				v = zeroValue(p.Type.Base) // optional and absent: typed zero value
			}
			if p.Type.Base == spec.TDecimal {
				if d, err := expr.DecimalNumber(v); err == nil {
					v = d
				}
			} else if p.Type.Base == spec.TStruct || p.Type.Base == spec.TArray {
				v = celValue(p.Type.ToTypeRef(), p.Fields, v)
			}
			vars[name] = v
			paramsMap[name] = v
		}
	}
	vars["params"] = paramsMap
	if at.HasRuleIDs() {
		vars["rules"] = map[string]any{}
	}
	groups := make([]any, len(actor.Groups))
	for i, g := range actor.Groups {
		groups[i] = g
	}
	vars["user"] = map[string]any{"id": actor.ID, "kind": string(actor.Kind), "groups": groups}
	return vars
}

// celObject returns the properties of o for CEL expressions, where decimals are calculated with exactly.
func celObject(ont *spec.CompiledOntology, o *objstore.Object) map[string]any {
	m := objectMap(o)
	if o == nil || ont.ObjectTypes[o.Ref.Type] == nil {
		return m
	}
	props := ont.ObjectTypes[o.Ref.Type].Properties
	for name, v := range m {
		if p := props[name]; p != nil {
			m[name] = celValue(p.Type, p.Fields, v)
		}
	}
	return m
}

func celValue(t spec.TypeRef, fields map[string]*spec.StructField, v any) any {
	switch t.Base {
	case spec.TDecimal:
		return expr.StoredDecimal(v)
	case spec.TInteger, spec.TLong:
		if n, ok := v.(json.Number); ok { // a long integer that was kept as JSON, as in a scenario
			if i, err := n.Int64(); err == nil {
				return i
			}
		}
	case spec.TArray:
		if items, ok := v.([]any); ok && t.Elem != nil {
			out := make([]any, len(items))
			for i, item := range items {
				out[i] = celValue(*t.Elem, fields, item)
			}
			return out
		}
	case spec.TStruct:
		if m, ok := v.(map[string]any); ok {
			out := make(map[string]any, len(m))
			for name, item := range m {
				if f := fields[name]; f != nil {
					item = celValue(f.Type, f.Fields, item)
				}
				out[name] = item
			}
			return out
		}
	}
	return v
}

func objectMap(o *objstore.Object) map[string]any {
	m := map[string]any{}
	if o == nil {
		return m
	}
	for k, v := range o.Props {
		m[k] = v
	}
	return m
}

func paramObjects(rp *resolvedParams, objs map[objstore.ObjectRef]*objstore.Object, ruleObjs map[string]*objstore.Object, tmpl string) ([]*objstore.Object, error) {
	if rid := spec.RuleRef(tmpl); rid != "" {
		o, ok := ruleObjs[rid]
		if !ok || o == nil {
			return nil, fmt.Errorf("rule references {{rules.%s}}, which did not produce an object", rid)
		}
		return []*objstore.Object{o}, nil
	}
	name := spec.ParamRef(tmpl)
	if ref, ok := rp.refs[name]; ok {
		return []*objstore.Object{objs[ref]}, nil
	}
	if list, ok := rp.refLists[name]; ok {
		out := make([]*objstore.Object, 0, len(list))
		for _, ref := range list {
			if o := objs[ref]; o != nil {
				out = append(out, o)
			}
		}
		return out, nil
	}
	if list, ok := rp.objectSets[name]; ok {
		out := make([]*objstore.Object, 0, len(list))
		for _, ref := range list {
			if o := objs[ref]; o != nil {
				out = append(out, o)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("rule references parameter %q, which was not provided", name)
}

func ruleSkippedDependency(r spec.Rule, skipped map[string]bool) string {
	if len(skipped) == 0 {
		return ""
	}
	check := func(s string) string {
		if rid := spec.RuleRef(s); rid != "" && skipped[rid] {
			return rid
		}
		for sid := range skipped {
			if sid != "" && strings.Contains(s, "rules."+sid) {
				return sid
			}
		}
		return ""
	}
	if dep := check(r.From); dep != "" {
		return dep
	}
	if dep := check(r.To); dep != "" {
		return dep
	}
	for _, v := range r.Set {
		if dep := check(v); dep != "" {
			return dep
		}
	}
	for _, v := range r.OnCreate {
		if dep := check(v); dep != "" {
			return dep
		}
	}
	for _, v := range r.OnModify {
		if dep := check(v); dep != "" {
			return dep
		}
	}
	return ""
}

func renderValue(env *expr.Env, vars map[string]any, tmpl string, prop *spec.Property) (any, error) {
	t := expr.ParseTemplate(tmpl)
	if len(t.Exprs()) == 0 {
		return coerceLiteral(prop, tmpl), nil
	}
	return t.Render(env, vars)
}

// renderSet evaluates a rule's `set:` block; keys are visited in sorted order for determinism.
func renderSet(env *expr.Env, vars map[string]any, at *spec.ActionType, rp *resolvedParams, ot *spec.ObjectType, set map[string]string) (map[string]any, error) {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, len(set))
	for _, k := range keys {
		prop := ot.Properties[k]
		if prop == nil {
			return nil, fmt.Errorf("unknown property %q on %s", k, ot.APIName)
		}
		if paramName := spec.ParamRef(set[k]); paramName != "" && at != nil && rp != nil {
			if pDef := at.Parameters[paramName]; pDef != nil && !pDef.Required {
				if _, provided := rp.values[paramName]; !provided {
					switch prop.Type.Base {
					case spec.TMediaReference, spec.TStruct, spec.TGeoPoint, spec.TGeoShape, spec.TArray:
						continue
					}
				}
			}
		}
		v, err := renderValue(env, vars, set[k], prop)
		if err != nil {
			return nil, fmt.Errorf("property %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// renderLinkSet evaluates a link rule's `set:` block against a joinTable LinkType's edge properties
// or a viaObjectType LinkType's intermediary ObjectType properties.
func renderLinkSet(ont *spec.CompiledOntology, env *expr.Env, vars map[string]any, lt *spec.LinkType, set map[string]string) (map[string]any, error) {
	if len(set) == 0 {
		return nil, nil
	}
	propMap := lt.Properties
	if lt.ViaObjectType != nil {
		if midOT := ont.ObjectTypes[lt.ViaObjectType.ObjectType]; midOT != nil {
			propMap = midOT.Properties
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, len(set))
	for _, k := range keys {
		prop := propMap[k]
		if prop == nil {
			return nil, fmt.Errorf("unknown edge property %q on link %s", k, lt.APIName)
		}
		v, err := renderValue(env, vars, set[k], prop)
		if err != nil {
			return nil, fmt.Errorf("edge property %s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

// expandRules turns built-in rules into edits (Spec §7.3 step 8), evaluating conditional Rule.when,
// objectSet/objectRefList fan-out, and symbolic {{rules.<id>}} cross-rule primary key references.
// lookupExisting resolves the current live object (if any) for createOrModifyObject rules.
func expandRules(ont *spec.CompiledOntology, at *spec.ActionType, env *expr.Env, vars map[string]any,
	rp *resolvedParams, objs map[objstore.ObjectRef]*objstore.Object,
	lookupExisting func(objstore.ObjectRef) (*objstore.Object, error)) ([]objstore.Edit, []string, error) {

	fail := func(i int, err error) error {
		return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED", "rule %d: %v", i, err)
	}
	var edits []objstore.Edit
	var skippedList []string
	skippedByID := map[string]bool{}
	ruleObjs := map[string]*objstore.Object{}
	ruleVars, _ := vars["rules"].(map[string]any)
	if ruleVars == nil {
		ruleVars = map[string]any{}
		vars["rules"] = ruleVars
	}
	// Track intra-action creates/deletes so subsequent createOrModifyObject rules see earlier rules in the same action.
	localCreated := map[objstore.ObjectRef]bool{}
	localDeleted := map[objstore.ObjectRef]bool{}

	recordSkip := func(i int, r spec.Rule) {
		label := r.ID
		if label == "" {
			label = fmt.Sprintf("rules[%d]", i)
		} else {
			skippedByID[r.ID] = true
		}
		skippedList = append(skippedList, label)
	}

	for i, r := range at.Rules {
		if dep := ruleSkippedDependency(r, skippedByID); dep != "" {
			recordSkip(i, r)
			continue
		}
		if r.When != "" {
			prg, err := env.Compile(r.When)
			if err != nil {
				return nil, nil, fail(i, fmt.Errorf("when: %w", err))
			}
			ok, err := prg.EvalBool(vars)
			if err != nil {
				return nil, nil, fail(i, fmt.Errorf("when: %w", err))
			}
			if !ok {
				recordSkip(i, r)
				continue
			}
		}
		switch r.Kind {
		case spec.RuleModify, spec.RuleDelete:
			targets, err := paramObjects(rp, objs, ruleObjs, r.Object)
			if err != nil {
				return nil, nil, fail(i, err)
			}
			for _, o := range targets {
				if o == nil {
					continue
				}
				if r.Kind == spec.RuleDelete {
					edits = append(edits, objstore.Edit{Op: objstore.OpDelete, Ref: o.Ref, ExpectedVersion: o.Version})
					localDeleted[o.Ref] = true
					delete(localCreated, o.Ref)
					continue
				}
				changes, err := renderSet(env, vars, at, rp, ont.ObjectTypes[o.Ref.Type], r.Set)
				if err != nil {
					return nil, nil, fail(i, err)
				}
				edits = append(edits, objstore.Edit{Op: objstore.OpModify, Ref: o.Ref, Changes: changes, ExpectedVersion: o.Version})
			}
		case spec.RuleCreate:
			ot := ont.ObjectTypes[r.ObjectType]
			if ot == nil {
				return nil, nil, fail(i, fmt.Errorf("unknown object type %q", r.ObjectType))
			}
			changes, err := renderSet(env, vars, at, rp, ot, r.Set)
			if err != nil {
				return nil, nil, fail(i, err)
			}
			pk, ok := changes[ot.PrimaryKey]
			pkStr := ""
			if ok && pk != nil {
				pkStr = fmtPK(pk)
			}
			if isAutoSentinel(pkStr) {
				if !ot.PrimaryKeyStrategy.IsAuto() {
					return nil, nil, fail(i, fmt.Errorf("createObject must set primary key %q", ot.PrimaryKey))
				}
				if r.ID != "" {
					pkStr = idgen.AutoSentinel + ":rule_" + r.ID
					changes[ot.PrimaryKey] = pkStr
				} else if pkStr == "" {
					pkStr = idgen.AutoSentinel
				}
			}
			ref := objstore.ObjectRef{Type: ot.APIName, PK: pkStr}
			edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: ref, Changes: changes})
			if r.ID != "" {
				ruleVars[r.ID] = pkStr
				ruleObjs[r.ID] = &objstore.Object{Ref: ref, Props: changes}
			}
			if !isAutoSentinel(pkStr) {
				localCreated[ref] = true
				delete(localDeleted, ref)
			}
		case spec.RuleCreateOrModify:
			ot := ont.ObjectTypes[r.ObjectType]
			if ot == nil {
				return nil, nil, fail(i, fmt.Errorf("unknown object type %q", r.ObjectType))
			}
			baseChanges, err := renderSet(env, vars, at, rp, ot, r.Set)
			if err != nil {
				return nil, nil, fail(i, err)
			}
			// Resolve candidate primary key from set or onCreate.
			pkVal, hasPK := baseChanges[ot.PrimaryKey]
			if !hasPK && len(r.OnCreate) > 0 {
				if tmpl, ok := r.OnCreate[ot.PrimaryKey]; ok {
					pkVal, err = renderValue(env, vars, tmpl, ot.Properties[ot.PrimaryKey])
					if err != nil {
						return nil, nil, fail(i, fmt.Errorf("property %s: %w", ot.PrimaryKey, err))
					}
					hasPK = true
				}
			}
			pkStr := ""
			if hasPK && pkVal != nil {
				pkStr = fmtPK(pkVal)
			}
			var existing *objstore.Object
			exists := false
			if !isAutoSentinel(pkStr) {
				ref := objstore.ObjectRef{Type: ot.APIName, PK: pkStr}
				if localCreated[ref] {
					exists = true
				} else if !localDeleted[ref] {
					if o, ok := objs[ref]; ok && o != nil && !o.Deleted {
						existing = o
						exists = true
					} else if lookupExisting != nil {
						o, lerr := lookupExisting(ref)
						if lerr != nil {
							return nil, nil, lerr
						}
						if o != nil && !o.Deleted {
							existing = o
							exists = true
						}
					}
				}
			}
			if exists {
				modChanges := make(map[string]any, len(baseChanges)+len(r.OnModify))
				for k, v := range baseChanges {
					if k == ot.PrimaryKey {
						continue
					}
					modChanges[k] = v
				}
				if len(r.OnModify) > 0 {
					extra, err := renderSet(env, vars, at, rp, ot, r.OnModify)
					if err != nil {
						return nil, nil, fail(i, err)
					}
					for k, v := range extra {
						if k == ot.PrimaryKey {
							continue
						}
						modChanges[k] = v
					}
				}
				ref := objstore.ObjectRef{Type: ot.APIName, PK: pkStr}
				var expVer int64
				if existing != nil {
					expVer = existing.Version
					objs[ref] = existing
				}
				edits = append(edits, objstore.Edit{Op: objstore.OpModify, Ref: ref, Changes: modChanges, ExpectedVersion: expVer})
				if r.ID != "" {
					ruleVars[r.ID] = pkStr
					ruleObjs[r.ID] = &objstore.Object{Ref: ref, Version: expVer, Props: modChanges}
				}
			} else {
				if isAutoSentinel(pkStr) {
					if !ot.PrimaryKeyStrategy.IsAuto() {
						return nil, nil, fail(i, fmt.Errorf("createOrModifyObject must set primary key %q when creating", ot.PrimaryKey))
					}
					if r.ID != "" {
						pkStr = idgen.AutoSentinel + ":rule_" + r.ID
					} else if pkStr == "" {
						pkStr = idgen.AutoSentinel
					}
				}
				createChanges := make(map[string]any, len(baseChanges)+len(r.OnCreate))
				for k, v := range baseChanges {
					createChanges[k] = v
				}
				if len(r.OnCreate) > 0 {
					extra, err := renderSet(env, vars, at, rp, ot, r.OnCreate)
					if err != nil {
						return nil, nil, fail(i, err)
					}
					for k, v := range extra {
						createChanges[k] = v
					}
				}
				if r.ID != "" && isAutoSentinel(pkStr) {
					createChanges[ot.PrimaryKey] = pkStr
				}
				ref := objstore.ObjectRef{Type: ot.APIName, PK: pkStr}
				edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: ref, Changes: createChanges})
				if r.ID != "" {
					ruleVars[r.ID] = pkStr
					ruleObjs[r.ID] = &objstore.Object{Ref: ref, Props: createChanges}
				}
				if !isAutoSentinel(pkStr) {
					localCreated[ref] = true
					delete(localDeleted, ref)
				}
			}
		case spec.RuleLink, spec.RuleUpdateLink, spec.RuleUnlink:
			fromList, err := paramObjects(rp, objs, ruleObjs, r.From)
			if err != nil {
				return nil, nil, fail(i, err)
			}
			toList, err := paramObjects(rp, objs, ruleObjs, r.To)
			if err != nil {
				return nil, nil, fail(i, err)
			}
			op := objstore.OpLink
			if r.Kind == spec.RuleUnlink {
				op = objstore.OpUnlink
			} else if r.Kind == spec.RuleUpdateLink {
				op = objstore.OpUpdateLink
			}
			var edgeChanges map[string]any
			if len(r.Set) > 0 {
				lt := ont.LinkTypes[r.LinkType]
				if lt == nil {
					return nil, nil, fail(i, fmt.Errorf("unknown link type %q", r.LinkType))
				}
				edgeChanges, err = renderLinkSet(ont, env, vars, lt, r.Set)
				if err != nil {
					return nil, nil, fail(i, err)
				}
			}
			for _, from := range fromList {
				if from == nil {
					continue
				}
				for _, to := range toList {
					if to == nil {
						continue
					}
					ed := objstore.Edit{Op: op, LinkType: r.LinkType, Ref: from.Ref, Target: to.Ref, Changes: edgeChanges, ExpectedVersion: from.Version}
					if objstore.EditedObject(ont, ed) == to.Ref {
						ed.ExpectedVersion = to.Version
					}
					edits = append(edits, ed)
				}
			}
		default:
			return nil, nil, fail(i, fmt.Errorf("unsupported rule kind %q", r.Kind))
		}
	}
	return edits, skippedList, nil
}
