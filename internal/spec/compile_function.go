package spec

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var reRuntimeName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ValidRuntimeName reports whether runtime is a valid logical runtime identifier
// (typescript, python, or a domain-scoped function service such as mro_fn).
func ValidRuntimeName(runtime string) bool {
	return reRuntimeName.MatchString(runtime)
}

// runtimeNameProblem says why no function service can have this name, or "".
func runtimeNameProblem(runtime string) string {
	switch {
	case !ValidRuntimeName(runtime):
		return fmt.Sprintf("invalid function runtime %q (must match %s)", runtime, reRuntimeName)
	case runtime == "go":
		return `function runtime "go" has no service behind it: run the Go function in a function service of its own (functionsdk), and use the name that service is registered under`
	}
	return ""
}

type rawStructField struct {
	Type        string      `yaml:"type"`
	Required    bool        `yaml:"required"`
	ValueType   string      `yaml:"valueType"`
	Constraints Constraints `yaml:"constraints"`
}

// allowsStructFields reports whether tr is struct or array<struct>.
func allowsStructFields(tr TypeRef) bool {
	return tr.Base == TStruct || (tr.Base == TArray && tr.Elem != nil && tr.Elem.Base == TStruct)
}

// compileStructFields parses and validates `fields:` on a struct or array<struct> property, parameter, or output (OT020).
func (c *compiler) compileStructFields(f string, parentNode *yaml.Node, p string, tr TypeRef, depth int) (map[string]*StructField, []string) {
	return c.compileStructFieldsWithCode("OT020", f, parentNode, p, tr, depth)
}

// compileStructFieldsWithCode parses and validates `fields:` on a struct or array<struct> schema using the given error code
// (OT020 for ObjectType/FunctionType fields, AT022 for ActionParam fields).
func (c *compiler) compileStructFieldsWithCode(code, f string, parentNode *yaml.Node, p string, tr TypeRef, depth int) (map[string]*StructField, []string) {
	fieldsNode := fieldNode(parentNode, "fields")
	if fieldsNode == nil {
		return nil, nil
	}
	if !allowsStructFields(tr) {
		c.errf(code, fieldPos(f, parentNode, "fields"), p+".fields", "fields can only be declared when type is struct or array<struct> (got %s)", tr)
		return nil, nil
	}
	if depth > MaxStructDepth {
		c.errf(code, posOf(f, fieldsNode), p+".fields", "struct fields exceed maximum nesting depth %d", MaxStructDepth)
		return nil, nil
	}
	if fieldsNode.Kind != yaml.MappingNode || len(fieldsNode.Content) == 0 {
		c.errf(code, posOf(f, fieldsNode), p+".fields", "fields must be a non-empty mapping of fieldName -> definition")
		return nil, nil
	}
	fields := map[string]*StructField{}
	var order []string
	for _, e := range mapEntries(fieldsNode) {
		name := e.key.Value
		fp := p + ".fields." + name
		if !reMemberName.MatchString(name) {
			c.errf(code, posOf(f, e.key), fp, "struct field name %q must match %s", name, reMemberName)
			continue
		}
		if _, dup := fields[name]; dup {
			c.errf("G002", posOf(f, e.key), fp, "duplicate struct field %q", name)
			continue
		}
		var rf rawStructField
		if e.val.Kind == yaml.ScalarNode {
			rf.Type = e.val.Value
		} else {
			c.checkKeys(f, e.val, fp, "type", "required", "valueType", "constraints", "fields")
			if !c.decode(f, e.val, &rf, fp) {
				continue
			}
		}
		tr, err := ParseTypeRef(rf.Type)
		if err != nil || tr.Base == TVector || tr.Base == TTimeSeries {
			if err != nil {
				c.errf(code, posOf(f, e.val), fp+".type", "invalid struct field type: %v", err)
			} else {
				c.errf(code, posOf(f, e.val), fp+".type", "struct fields cannot have type %q", rf.Type)
			}
			continue
		}
		if rf.ValueType != "" {
			vt, ok := c.out.ValueTypes[rf.ValueType]
			switch {
			case !ok:
				c.errf("OT003", fieldPos(f, e.val, "valueType"), fp+".valueType", "valueType %q not found%s", rf.ValueType, didYouMean(rf.ValueType, keys(c.out.ValueTypes)))
			case vt.BaseType != tr.Base:
				c.errf("OT003", fieldPos(f, e.val, "valueType"), fp+".valueType", "valueType %q has baseType %s but field type is %s", rf.ValueType, vt.BaseType, tr)
			}
		}
		for _, is := range checkConstraints(tr.Base, rf.Constraints) {
			c.errf(is.code, fieldPos(f, e.val, "constraints"), fp+".constraints", "%s", is.msg)
		}
		sf := &StructField{
			APIName:     name,
			Type:        tr,
			Required:    rf.Required,
			ValueType:   rf.ValueType,
			Constraints: rf.Constraints,
		}
		if e.val.Kind == yaml.MappingNode {
			sf.Fields, sf.FieldOrder = c.compileStructFieldsWithCode(code, f, e.val, fp, tr, depth+1)
		}
		fields[name] = sf
		order = append(order, name)
	}
	return fields, order
}

// cloneStructFields makes a deep copy of a StructField map (used when inheriting from SharedProperty).
func cloneStructFields(in map[string]*StructField, order []string) (map[string]*StructField, []string) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]*StructField, len(in))
	for k, v := range in {
		cp := *v
		cp.Fields, cp.FieldOrder = cloneStructFields(v.Fields, v.FieldOrder)
		out[k] = &cp
	}
	ord := append([]string(nil), order...)
	return out, ord
}

// structFieldsCompatible checks whether impl satisfies iface's declared struct fields (IM002).
func structFieldsCompatible(iface, impl map[string]*StructField) error {
	if len(iface) == 0 {
		return nil // interface left struct untyped
	}
	if len(impl) == 0 {
		return fmt.Errorf("interface declares typed struct fields, so implementing property must also declare matching fields")
	}
	for fname, ifield := range iface {
		of := impl[fname]
		if of == nil {
			return fmt.Errorf("missing struct field %q", fname)
		}
		if of.Type.String() != ifield.Type.String() {
			return fmt.Errorf("struct field %q has type %s, want %s", fname, of.Type, ifield.Type)
		}
		if ifield.Required && !of.Required {
			return fmt.Errorf("struct field %q must be required", fname)
		}
		if err := structFieldsCompatible(ifield.Fields, of.Fields); err != nil {
			return fmt.Errorf("struct field %q: %w", fname, err)
		}
	}
	return nil
}

type rawFunctionParam struct {
	DisplayName string      `yaml:"displayName"`
	Description string      `yaml:"description"`
	I18n        I18nMap     `yaml:"i18n"`
	Type        string      `yaml:"type"`
	Required    bool        `yaml:"required"`
	Default     any         `yaml:"default"`
	ValueType   string      `yaml:"valueType"`
	Constraints Constraints `yaml:"constraints"`
}

type rawFunctionOutput struct {
	Type string `yaml:"type"`
}

type rawFunctionType struct {
	APIName          string           `yaml:"apiName"`
	Kind             string           `yaml:"kind"`
	DisplayName      string           `yaml:"displayName"`
	Description      string           `yaml:"description"`
	I18n             I18nMap          `yaml:"i18n"`
	Status           string           `yaml:"status"`
	DeprecatedReason string           `yaml:"deprecatedReason"`
	ReplacedBy       string           `yaml:"replacedBy"`
	SunsetAt         string           `yaml:"sunsetAt"`
	Function         *ActionFunction  `yaml:"function"`
	Expression       string           `yaml:"expression"`
	LLM              *LLMFunctionSpec `yaml:"llm"`
	Webhooks         []string         `yaml:"webhooks"`
	AI               FunctionAI       `yaml:"ai"`
}

func (c *compiler) addFunctionType(f *File, n *yaml.Node) {
	var r rawFunctionType
	if c.decode(f.Path, n, &r, "functionType") {
		c.functionTypes = append(c.functionTypes, located[rawFunctionType]{r, n, f.Path})
	}
}

func (c *compiler) parseFunctionDataType(raw string, allowObjectSet bool) (FunctionDataType, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return FunctionDataType{}, fmt.Errorf("type is required")
	}
	parseTarget := func(kind FunctionDataKind, inner string) (FunctionDataType, error) {
		inner = strings.TrimSpace(inner)
		if strings.HasPrefix(inner, "@") {
			iname := inner[1:]
			if c.out.InterfaceTypes[iname] == nil {
				return FunctionDataType{}, fmt.Errorf("unknown interface type %q%s", iname, didYouMean(iname, keys(c.out.InterfaceTypes)))
			}
			return FunctionDataType{Kind: kind, Interface: iname}, nil
		}
		if c.out.ObjectTypes[inner] == nil {
			return FunctionDataType{}, fmt.Errorf("unknown object type %q%s", inner, didYouMean(inner, keys(c.out.ObjectTypes)))
		}
		return FunctionDataType{Kind: kind, ObjectType: inner}, nil
	}
	switch {
	case strings.HasPrefix(s, "objectRef<") && strings.HasSuffix(s, ">"):
		return parseTarget(FKindObjectRef, s[len("objectRef<"):len(s)-1])
	case strings.HasPrefix(s, "objectRefList<") && strings.HasSuffix(s, ">"):
		return parseTarget(FKindObjectRefList, s[len("objectRefList<"):len(s)-1])
	case strings.HasPrefix(s, "objectSet<") && strings.HasSuffix(s, ">"):
		if !allowObjectSet {
			return FunctionDataType{}, fmt.Errorf("objectSet<...> is only valid as a function parameter, not as an output type")
		}
		return parseTarget(FKindObjectSet, s[len("objectSet<"):len(s)-1])
	}
	tr, err := ParseTypeRef(s)
	if err != nil {
		return FunctionDataType{}, err
	}
	if tr.Base == TVector {
		return FunctionDataType{}, fmt.Errorf("vector types are not permitted in function signatures")
	}
	return FunctionDataType{Kind: FKindValue, Value: tr}, nil
}

func (c *compiler) compileFunctionType(l located[rawFunctionType]) {
	r, f, n := l.v, l.file, l.node
	p := "functionTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "kind", "displayName", "description", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "parameters", "output", "function", "expression", "llm", "webhooks", "ai")
	if !reMemberName.MatchString(r.APIName) {
		c.errf("FT001", fieldPos(f, n, "apiName"), p+".apiName", "functionType apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.FunctionTypes == nil {
		c.out.FunctionTypes = map[string]*FunctionType{}
	}
	if prev, dup := c.out.FunctionTypes[r.APIName]; dup {
		c.errf("FT001", posOf(f, n), p, "duplicate functionType %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	kind := FunctionKind(strings.ToLower(strings.TrimSpace(r.Kind)))
	hasFn := r.Function != nil
	hasExpr := strings.TrimSpace(r.Expression) != ""
	hasLLM := r.LLM != nil
	if kind == "" {
		if hasLLM {
			kind = FunctionKindLLM
		} else {
			kind = FunctionKindRuntime
		}
	}
	if kind != FunctionKindRuntime && kind != FunctionKindLLM {
		c.errf("FT006", fieldPos(f, n, "kind"), p+".kind", "functionType kind must be runtime or llm; got %q", r.Kind)
	}
	modes := 0
	if hasFn {
		modes++
	}
	if hasExpr {
		modes++
	}
	if hasLLM {
		modes++
	}
	if modes != 1 {
		c.errf("FT001", posOf(f, n), p, "functionType %q must define exactly one of function (runtime+ref), expression (CEL), or llm (AIP Logic)", r.APIName)
	}
	if kind == FunctionKindLLM && !hasLLM {
		c.errf("FT006", posOf(f, n), p+".llm", "functionType %q with kind=llm requires an llm block", r.APIName)
	}
	if kind == FunctionKindRuntime && hasLLM {
		c.errf("FT006", fieldPos(f, n, "kind"), p+".kind", "functionType %q defines an llm block so kind must be llm (or omitted)", r.APIName)
	}
	if hasFn {
		fnNode := fieldNode(n, "function")
		if fnNode != nil {
			c.checkKeys(f, fnNode, p+".function", "runtime", "ref", "webhooks")
		}
		if problem := runtimeNameProblem(r.Function.Runtime); problem != "" {
			c.errf("FT001", fieldPos(f, n, "function"), p+".function.runtime", "%s", problem)
		}
		if strings.TrimSpace(r.Function.Ref) == "" {
			c.errf("FT001", fieldPos(f, n, "function"), p+".function.ref", "function.ref is required")
		}
	}
	if hasLLM {
		if llmNode := fieldNode(n, "llm"); llmNode != nil {
			c.checkKeys(f, llmNode, p+".llm", "model", "prompt", "blocks", "resultBlock", "mediaInputs", "allowedTools", "outputSchema", "maxRetries", "promptVersion", "citationPolicy", "replayFixtures")
		}
		if len(r.LLM.Blocks) == 0 && strings.TrimSpace(r.LLM.Prompt.Template) == "" {
			c.errf("FT006", fieldPos(f, n, "llm"), p+".llm.prompt.template", "llm.prompt.template is required when llm.blocks is empty")
		}
		if r.LLM.MaxRetries < 0 || r.LLM.MaxRetries > 3 {
			c.errf("FT006", fieldPos(f, n, "llm"), p+".llm.maxRetries", "llm.maxRetries must be between 0 and 3")
		}
		cp := strings.ToUpper(strings.TrimSpace(r.LLM.CitationPolicy))
		if cp == "" {
			r.LLM.CitationPolicy = CitationPolicyAuditOnly
		} else if !ValidCitationPolicy(cp) {
			c.errf("FT009", fieldPos(f, fieldNode(n, "llm"), "citationPolicy"), p+".llm.citationPolicy",
				"llm.citationPolicy must be AUDIT_ONLY, STRIP_UNVERIFIED, or BLOCK_ON_UNVERIFIED; got %q", r.LLM.CitationPolicy)
		} else {
			r.LLM.CitationPolicy = cp
		}
		for _, tool := range r.LLM.AllowedTools {
			t := strings.TrimSpace(tool)
			if !AllowedReadOnlyLogicTools[t] {
				c.errf("FT007", fieldPos(f, n, "llm"), p+".llm.allowedTools", "tool %q is not in the read-only AIP Logic allowlist (mutating tools are strictly forbidden)", tool)
			}
		}
	}

	ft := &FunctionType{
		APIName:          r.APIName,
		Kind:             kind,
		DisplayName:      r.DisplayName,
		Description:      r.Description,
		I18n:             r.I18n,
		Status:           SemanticStatus(strings.ToUpper(strings.TrimSpace(r.Status))),
		DeprecatedReason: strings.TrimSpace(r.DeprecatedReason),
		ReplacedBy:       strings.TrimSpace(r.ReplacedBy),
		SunsetAt:         strings.TrimSpace(r.SunsetAt),
		Parameters:       map[string]*FunctionParam{},
		Expression:       strings.TrimSpace(r.Expression),
		LLM:              r.LLM,
		Webhooks:         r.Webhooks,
		AI:               r.AI,
		Pos:              posOf(f, n),
	}
	if ft.DisplayName == "" {
		ft.DisplayName = r.APIName
	}
	if r.Function != nil {
		ft.Function = *r.Function
	}

	// Parameters (in YAML declaration order).
	if paramsNode := fieldNode(n, "parameters"); paramsNode != nil {
		if paramsNode.Kind != yaml.MappingNode {
			c.errf("G005", posOf(f, paramsNode), p+".parameters", "parameters must be a mapping")
		} else {
			for _, e := range mapEntries(paramsNode) {
				pname := e.key.Value
				pp := p + ".parameters." + pname
				if !reMemberName.MatchString(pname) {
					c.errf("G003", posOf(f, e.key), pp, "parameter name %q must match %s", pname, reMemberName)
					continue
				}
				var rp rawFunctionParam
				if e.val.Kind == yaml.ScalarNode {
					rp.Type = e.val.Value
				} else {
					c.checkKeys(f, e.val, pp, "displayName", "description", "i18n", "type", "required", "default", "valueType", "constraints", "fields")
					if !c.decode(f, e.val, &rp, pp) {
						continue
					}
				}
				dt, err := c.parseFunctionDataType(rp.Type, true)
				if err != nil {
					c.errf("FT002", posOf(f, e.val), pp+".type", "invalid parameter type %q: %v", rp.Type, err)
					continue
				}
				fp := &FunctionParam{
					APIName:     pname,
					DisplayName: rp.DisplayName,
					Description: rp.Description,
					I18n:        rp.I18n,
					Type:        dt,
					Required:    rp.Required,
					Default:     rp.Default,
					ValueType:   rp.ValueType,
					Constraints: rp.Constraints,
					Pos:         posOf(f, e.key),
				}
				if dt.Kind == FKindValue {
					if fp.ValueType != "" {
						vt, ok := c.out.ValueTypes[fp.ValueType]
						if !ok || vt.BaseType != dt.Value.Base {
							c.errf("OT003", fieldPos(f, e.val, "valueType"), pp+".valueType", "valueType %q not found or baseType mismatch", fp.ValueType)
						}
					}
					for _, is := range checkConstraints(dt.Value.Base, fp.Constraints) {
						c.errf(is.code, fieldPos(f, e.val, "constraints"), pp+".constraints", "%s", is.msg)
					}
					if e.val.Kind == yaml.MappingNode {
						fp.Fields, fp.FieldOrder = c.compileStructFields(f, e.val, pp, dt.Value, 1)
					}
				} else if e.val.Kind == yaml.MappingNode && fieldNode(e.val, "fields") != nil {
					c.errf("OT020", fieldPos(f, e.val, "fields"), pp+".fields", "fields can only be declared when type is struct")
				}
				ft.Parameters[pname] = fp
				ft.ParamOrder = append(ft.ParamOrder, pname)
			}
		}
	}

	// FT008: validate declarative multimodal mediaInputs bindings on kind: llm functions.
	if hasLLM && len(r.LLM.MediaInputs) > 0 {
		llmNode := fieldNode(n, "llm")
		mediaNode := fieldNode(llmNode, "mediaInputs")
		mediaPos := posOf(f, mediaNode)
		if mediaNode == nil {
			mediaPos = fieldPos(f, n, "llm")
		}
		if kind != FunctionKindLLM {
			c.errf("FT008", mediaPos, p+".llm.mediaInputs", "llm.mediaInputs is only permitted on kind=llm functionTypes")
		}
		if len(r.LLM.MediaInputs) > MaxLLMMediaInputs {
			c.errf("FT008", mediaPos, p+".llm.mediaInputs", "llm.mediaInputs cannot exceed %d bindings per function (got %d)", MaxLLMMediaInputs, len(r.LLM.MediaInputs))
		}
		seenBindings := map[string]bool{}
		for i, mi := range r.LLM.MediaInputs {
			mp := fmt.Sprintf("%s.llm.mediaInputs[%d]", p, i)
			var itemNode *yaml.Node
			if mediaNode != nil && mediaNode.Kind == yaml.SequenceNode && i < len(mediaNode.Content) {
				itemNode = mediaNode.Content[i]
				c.checkKeys(f, itemNode, mp, "param", "property", "maxPages")
			}
			itemPos := mediaPos
			if itemNode != nil {
				itemPos = posOf(f, itemNode)
			}
			paramName := strings.TrimSpace(mi.Param)
			propName := strings.TrimSpace(mi.Property)
			if paramName == "" {
				c.errf("FT008", itemPos, mp+".param", "mediaInputs[%d].param is required", i)
				continue
			}
			if propName == "" {
				c.errf("FT008", itemPos, mp+".property", "mediaInputs[%d].property is required", i)
				continue
			}
			// Check explicit maxPages <= 0 in YAML as well as out-of-range values.
			hasMaxPagesField := itemNode != nil && fieldNode(itemNode, "maxPages") != nil
			if hasMaxPagesField && (mi.MaxPages < MinLLMMediaMaxPages || mi.MaxPages > MaxLLMMediaMaxPages) {
				c.errf("FT008", fieldPos(f, itemNode, "maxPages"), mp+".maxPages", "mediaInputs[%d].maxPages must be between %d and %d (got %d)", i, MinLLMMediaMaxPages, MaxLLMMediaMaxPages, mi.MaxPages)
			} else if !hasMaxPagesField && mi.MaxPages != 0 && (mi.MaxPages < MinLLMMediaMaxPages || mi.MaxPages > MaxLLMMediaMaxPages) {
				c.errf("FT008", itemPos, mp+".maxPages", "mediaInputs[%d].maxPages must be between %d and %d (got %d)", i, MinLLMMediaMaxPages, MaxLLMMediaMaxPages, mi.MaxPages)
			}
			fp := ft.Parameters[paramName]
			if fp == nil {
				c.errf("FT008", itemPos, mp+".param", "mediaInputs[%d].param %q does not reference a declared parameter", i, paramName)
				continue
			}
			if fp.Type.Kind != FKindObjectRef || fp.Type.ObjectType == "" {
				c.errf("FT008", itemPos, mp+".param", "mediaInputs[%d].param %q must have concrete objectRef<T> type (got %s)", i, paramName, fp.Type)
				continue
			}
			ot := c.out.ObjectTypes[fp.Type.ObjectType]
			if ot == nil {
				c.errf("FT008", itemPos, mp+".param", "mediaInputs[%d].param %q references unknown objectType %q", i, paramName, fp.Type.ObjectType)
				continue
			}
			pd := ot.Properties[propName]
			if pd == nil {
				c.errf("FT008", itemPos, mp+".property", "mediaInputs[%d].property %q does not exist on objectType %q%s", i, propName, ot.APIName, didYouMean(propName, keys(ot.Properties)))
				continue
			}
			if !IsMultimodalPropertyType(pd.Type) {
				c.errf("FT008", itemPos, mp+".property", "mediaInputs[%d].property %s.%s has type %s; must be mediaReference, array<mediaReference>, or attachment", i, ot.APIName, propName, pd.Type)
				continue
			}
			bindKey := paramName + "." + propName
			if seenBindings[bindKey] {
				c.errf("FT008", itemPos, mp, "duplicate mediaInputs binding for %s", bindKey)
				continue
			}
			seenBindings[bindKey] = true
		}
	}

	// Output (required).
	outNode := fieldNode(n, "output")
	if outNode == nil {
		c.errf("FT003", posOf(f, n), p+".output", "functionType %q requires an output block", r.APIName)
	} else if outNode.Kind == yaml.ScalarNode {
		dt, err := c.parseFunctionDataType(outNode.Value, false)
		if err != nil {
			c.errf("FT003", posOf(f, outNode), p+".output", "invalid output type %q: %v", outNode.Value, err)
		} else {
			ft.Output = FunctionOutput{Type: dt}
		}
	} else {
		c.checkKeys(f, outNode, p+".output", "type", "fields")
		var ro rawFunctionOutput
		if c.decode(f, outNode, &ro, p+".output") {
			dt, err := c.parseFunctionDataType(ro.Type, false)
			if err != nil {
				c.errf("FT003", fieldPos(f, outNode, "type"), p+".output.type", "invalid output type %q: %v", ro.Type, err)
			} else {
				ft.Output = FunctionOutput{Type: dt}
				if dt.Kind == FKindValue {
					ft.Output.Fields, ft.Output.FieldOrder = c.compileStructFields(f, outNode, p+".output", dt.Value, 1)
				} else if fieldNode(outNode, "fields") != nil {
					c.errf("OT020", fieldPos(f, outNode, "fields"), p+".output.fields", "fields can only be declared when output.type is struct or array<struct>")
				}
			}
		}
	}

	// FT004: declared webhooks must exist.
	for _, wh := range ft.AllowedWebhooks() {
		if c.out.Webhooks[wh] == nil {
			c.errf("FT004", fieldPos(f, n, "webhooks"), p+".webhooks", "unknown webhook %q%s", wh, didYouMean(wh, keys(c.out.Webhooks)))
		}
	}

	// FT005: agent-exposed function should have a description.
	if ft.AI.ExposeToAgents && strings.TrimSpace(ft.Description) == "" {
		c.warnf("FT005", fieldPos(f, n, "ai"), p+".description", "functionType %q has ai.exposeToAgents=true and should include a description", ft.APIName)
	}

	c.out.FunctionTypes[r.APIName] = ft
}
