package spec

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// BoolCompiler validates a CEL boolean expression for an action type.
// It is injected by the expr package (via SetBoolCompiler) to avoid an import cycle.
type BoolCompiler func(at *ActionType, expr string) error

// TemplateChecker validates every embedded expression in a template string.
type TemplateChecker func(at *ActionType, template string) error

// TransformExprChecker validates a transformProperty CEL expression against an ObjectType (MG004).
type TransformExprChecker func(ot *ObjectType, expr string) error

var (
	boolCompiler         BoolCompiler
	templateChecker      TemplateChecker
	transformExprChecker TransformExprChecker
)

// SetExprHooks wires the CEL validators in. Called from an init in package expr's bridge file.
func SetExprHooks(bc BoolCompiler, tc TemplateChecker) {
	boolCompiler, templateChecker = bc, tc
}

// SetTransformExprHook wires the transformProperty CEL validator in from package expr.
func SetTransformExprHook(fn TransformExprChecker) {
	transformExprChecker = fn
}

type rawActionParam struct {
	DisplayName         string                    `yaml:"displayName"`
	Description         string                    `yaml:"description"`
	I18n                I18nMap                   `yaml:"i18n"`
	Type                string                    `yaml:"type"`
	Required            bool                      `yaml:"required"`
	Default             any                       `yaml:"default"`
	DefaultFromFunction *ParamDefaultFromFunction `yaml:"defaultFromFunction"`
	ValueType           string                    `yaml:"valueType"`
	Constraints         Constraints               `yaml:"constraints"`
	VisibleWhen         string                    `yaml:"visibleWhen"`
	OptionsFrom         *ParamOptionsFrom         `yaml:"optionsFrom"`
}

type rawRule struct {
	ID           string `yaml:"id"`
	When         string `yaml:"when"`
	ModifyObject *struct {
		Object string            `yaml:"object"`
		Set    map[string]string `yaml:"set"`
	} `yaml:"modifyObject"`
	CreateObject *struct {
		ObjectType string            `yaml:"objectType"`
		Set        map[string]string `yaml:"set"`
	} `yaml:"createObject"`
	CreateOrModifyObject *struct {
		ObjectType string            `yaml:"objectType"`
		Set        map[string]string `yaml:"set"`
		OnCreate   map[string]string `yaml:"onCreate"`
		OnModify   map[string]string `yaml:"onModify"`
	} `yaml:"createOrModifyObject"`
	DeleteObject *struct {
		Object string `yaml:"object"`
	} `yaml:"deleteObject"`
	AddLink *struct {
		LinkType string            `yaml:"linkType"`
		From     string            `yaml:"from"`
		To       string            `yaml:"to"`
		Set      map[string]string `yaml:"set"`
	} `yaml:"addLink"`
	UpdateLink *struct {
		LinkType string            `yaml:"linkType"`
		From     string            `yaml:"from"`
		To       string            `yaml:"to"`
		Set      map[string]string `yaml:"set"`
	} `yaml:"updateLink"`
	RemoveLink *struct {
		LinkType string `yaml:"linkType"`
		From     string `yaml:"from"`
		To       string `yaml:"to"`
	} `yaml:"removeLink"`
}

type rawActionType struct {
	APIName            string                     `yaml:"apiName"`
	DisplayName        string                     `yaml:"displayName"`
	Description        string                     `yaml:"description"`
	I18n               I18nMap                    `yaml:"i18n"`
	Status             string                     `yaml:"status"`
	DeprecatedReason   string                     `yaml:"deprecatedReason"`
	ReplacedBy         string                     `yaml:"replacedBy"`
	SunsetAt           string                     `yaml:"sunsetAt"`
	Parameters         map[string]*rawActionParam `yaml:"parameters"`
	Sections           []ActionFormSection        `yaml:"sections"`
	SubmissionCriteria []Criterion                `yaml:"submissionCriteria"`
	Rules              []rawRule                  `yaml:"rules"`
	Function           *ActionFunction            `yaml:"function"`
	SideEffects        []map[string]any           `yaml:"sideEffects"`
	Permission         *ActionPermission          `yaml:"permission"`
	Approval           *ActionApproval            `yaml:"approval"`
	AI                 ActionAI                   `yaml:"ai"`
	ActionLog          bool                       `yaml:"actionLog"`
	Undoable           *bool                      `yaml:"undoable"`
}

// checkSystemReader checks what the function of an action type reads as a service account (AT017). fn is the node of
// the function.
func (c *compiler) checkSystemReader(f string, fn *yaml.Node, p string, sr *SystemReader) {
	if sr == nil {
		return
	}
	pos := fieldPos(f, fn, "systemReader")
	c.checkKeys(f, fieldNode(fn, "systemReader"), p, "principalId", "objectTypes")
	if sr.PrincipalID = strings.TrimSpace(sr.PrincipalID); sr.PrincipalID == "" {
		c.errf("AT017", pos, p+".principalId", "the ID or username of an IAM service account is required")
	}
	if len(sr.ObjectTypes) == 0 {
		c.errf("AT017", pos, p+".objectTypes", "at least one object type is required")
	}
	for _, typ := range keys(sr.ObjectTypes) {
		path := p + ".objectTypes." + typ
		ot := c.out.ObjectTypes[typ]
		if ot == nil {
			c.errf("AT017", pos, path, "unknown object type %q%s", typ, didYouMean(typ, keys(c.out.ObjectTypes)))
			continue
		}
		if !ot.HasMaterializedTable() {
			c.errf("AT017", pos, path, "object type %q is virtual; only stored objects can be read as a service account", typ)
			continue
		}
		if len(sr.ObjectTypes[typ]) == 0 {
			c.errf("AT017", pos, path, "list the properties that the function needs")
		}
		seen := map[string]bool{}
		for _, name := range sr.ObjectTypes[typ] {
			prop := ot.Properties[name]
			switch {
			case prop == nil:
				c.errf("AT017", pos, path, "%s has no property %q%s", typ, name, didYouMean(name, keys(ot.Properties)))
			case seen[name]:
				c.errf("AT017", pos, path, "property %q is listed twice", name)
			case prop.Cipher != nil:
				c.errf("AT017", pos, path, "property %q is encrypted; a function cannot read its plaintext", name)
			case prop.IsDerived():
				c.errf("AT017", pos, path, "property %q is computed by queries and not stored", name)
			case prop.Type.Base == TVector:
				c.errf("AT017", pos, path, "property %q is a vector, which functions do not receive", name)
			}
			seen[name] = true
		}
	}
}

// ParamRef returns the parameter name in a bare "{{param}}" reference, or "" otherwise.
// Used at runtime by the action engine to resolve rule targets.
func ParamRef(s string) string { return paramRef(s) }

// paramRef extracts the single {{param}} identifier from s, or "" when s is not a bare param ref.
func paramRef(s string) string {
	m := reTemplate.FindStringSubmatch(s)
	if m == nil || reTemplate.FindString(s) != s {
		return ""
	}
	return m[1]
}

func (c *compiler) compileActionType(l located[rawActionType]) {
	r, f, n := l.v, l.file, l.node
	p := "actionTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "parameters", "sections",
		"submissionCriteria", "rules", "function", "sideEffects", "permission", "approval", "ai", "actionLog", "undoable")
	if !reMemberName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "action type apiName %q must match %s", r.APIName, reMemberName)
	}
	if prev, ok := c.out.ActionTypes[r.APIName]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate action type %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	at := &ActionType{
		APIName: r.APIName, DisplayName: r.DisplayName, Description: r.Description, I18n: r.I18n,
		Status:           SemanticStatus(strings.ToUpper(strings.TrimSpace(r.Status))),
		DeprecatedReason: strings.TrimSpace(r.DeprecatedReason),
		ReplacedBy:       strings.TrimSpace(r.ReplacedBy),
		SunsetAt:         strings.TrimSpace(r.SunsetAt),
		Parameters:       map[string]*ActionParam{}, Sections: r.Sections, SubmissionCriteria: r.SubmissionCriteria,
		Function: r.Function, Permission: r.Permission, Approval: r.Approval, AI: r.AI, ActionLog: r.ActionLog, Undoable: r.Undoable, Pos: posOf(f, n),
	}
	if at.DisplayName == "" {
		at.DisplayName = r.APIName
	}
	c.out.ActionTypes[r.APIName] = at
	c.compileActionParams(f, n, p, at, r.Parameters)
	c.checkActionDefaultFunctionsAndSections(f, n, p, at)
	c.checkActionParamDependencyDAG(f, n, p, at)
	c.compileSideEffects(f, n, p, at, r.SideEffects)
	c.compileActionRules(f, n, p, at, r.Rules)

	// AT001: exactly one of rules / function.
	hasRules, hasFn := len(at.Rules) > 0, at.Function != nil
	if hasRules == hasFn {
		c.errf("AT001", posOf(f, n), p, "an action type must have either rules or a function, but not both (and not neither)")
	}
	if hasFn {
		if problem := runtimeNameProblem(at.Function.Runtime); problem != "" {
			c.errf("AT001", fieldPos(f, n, "function"), p+".function.runtime", "%s", problem)
		}
		for _, wh := range at.Function.Webhooks {
			if c.out.Webhooks[wh] == nil {
				c.errf("AT007", fieldPos(f, n, "function"), p+".function.webhooks", "unknown webhook %q%s", wh, didYouMean(wh, keys(c.out.Webhooks)))
			}
		}
		for _, typ := range keys(at.Function.EditRelations) {
			path := p + ".function.editRelations." + typ
			switch ot := c.out.ObjectTypes[typ]; {
			case ot == nil:
				c.errf("AT014", fieldPos(f, n, "function"), path, "unknown object type %q%s", typ, didYouMean(typ, keys(c.out.ObjectTypes)))
			case ot.Authz == nil:
				c.errf("AT014", fieldPos(f, n, "function"), path, "object type %q has no authz block, so there is no relation to check", typ)
			case at.Function.EditRelations[typ] == "":
				c.errf("AT014", fieldPos(f, n, "function"), path, "a relation is required")
			}
		}
		c.checkSystemReader(f, fieldNode(n, "function"), p+".function.systemReader", at.Function.SystemReader)
	}

	// AT003 / AT016: submission criteria must declare either a boolean CEL expr or a hosted validation FunctionType.
	c.checkSubmissionCriteria(f, n, p, at)
	if boolCompiler != nil {
		for _, pn := range at.ParamOrder {
			if ap := at.Parameters[pn]; ap != nil && ap.VisibleWhen != "" {
				if err := boolCompiler(at, ap.VisibleWhen); err != nil {
					c.errf("AT013", ap.Pos, p+".parameters."+pn+".visibleWhen", "invalid visibleWhen expression: %v", err)
				}
			}
		}
	}
	for _, pn := range at.ParamOrder {
		if ap := at.Parameters[pn]; ap != nil {
			c.checkEncryptedReads(ap.Pos, p+".parameters."+pn+".visibleWhen", at, ap.VisibleWhen)
		}
	}
	c.checkActionApproval(f, n, p, at)

	// AT011: link traversal in expressions and templates must follow existing single-valued links.
	if _, err := c.out.ActionLinkPaths(at); err != nil {
		c.errf("AT011", posOf(f, n), p, "invalid link traversal: %v", err)
	}

	// AT009: permission.on references an objectRef parameter whose object type has authz. For an
	// interface-typed reference (objectRef<@I>), every implementing object type must have authz:
	// the engine resolves the actual type only at runtime, from the caller-supplied object, so the
	// static check must hold for all of them.
	if at.Permission != nil {
		ref := paramRef(at.Permission.On)
		pp, ok := at.Parameters[ref]
		switch {
		case ref == "" || !ok:
			c.errf("AT009", fieldPos(f, n, "permission"), p+".permission.on", "permission.on must reference an objectRef parameter as {{param}}; got %q", at.Permission.On)
		case pp.Type.Kind != KindObjectRef:
			c.errf("AT009", fieldPos(f, n, "permission"), p+".permission.on", "permission.on parameter %q must be an objectRef", ref)
		case pp.Type.Interface != "":
			for _, ot := range c.out.ObjectTypes {
				if implementsInterface(ot, pp.Type.Interface) && ot.Authz == nil {
					c.errf("AT009", fieldPos(f, n, "permission"), p+".permission.on",
						"object type %q implements interface %q used for permission.on, but has no authz block", ot.APIName, pp.Type.Interface)
				}
			}
		default:
			if ot, ok := c.out.ObjectTypes[pp.Type.ObjectType]; ok && ot.Authz == nil {
				c.errf("AT009", fieldPos(f, n, "permission"), p+".permission.on", "object type %q has no authz block, but is used for permission.on", pp.Type.ObjectType)
			}
		}
	}

	if at.AI.ExposeToAgents && at.Description == "" {
		c.warnf("AT010", posOf(f, n), p, "action %q is exposed to agents but has no description", at.APIName)
	}
}

func (c *compiler) compileActionParams(f string, n *yaml.Node, p string, at *ActionType, raw map[string]*rawActionParam) {
	pn := fieldNode(n, "parameters")
	for _, e := range mapEntries(pn) {
		name := e.key.Value
		pp := p + ".parameters." + name
		if !reMemberName.MatchString(name) {
			c.errf("G003", posOf(f, e.key), pp, "parameter name %q must match %s", name, reMemberName)
			continue
		}
		rp := raw[name]
		if rp == nil {
			c.errf("AT002", posOf(f, e.val), pp, "parameter %q must be a mapping with a type", name)
			continue
		}
		ap := &ActionParam{APIName: name, DisplayName: rp.DisplayName, Description: rp.Description, I18n: rp.I18n,
			Required: rp.Required, Default: rp.Default, DefaultFromFunction: rp.DefaultFromFunction,
			ValueType: rp.ValueType, Constraints: rp.Constraints,
			VisibleWhen: rp.VisibleWhen, OptionsFrom: rp.OptionsFrom, Pos: posOf(f, e.key)}
		ap.Type = c.parseParamType(f, e.val, pp, rp.Type)
		if ap.Type.Kind == KindPrimitive {
			ap.Fields, ap.FieldOrder = c.compileStructFieldsWithCode("AT022", f, e.val, pp, ap.Type.ToTypeRef(), 1)
			if ap.Default != nil {
				c.checkActionParamDefault(posOf(f, e.val), pp+".default", ap)
			}
		} else if fieldNode(e.val, "fields") != nil {
			c.errf("AT022", fieldPos(f, e.val, "fields"), pp+".fields",
				"fields can only be declared when type is struct or array<struct> (got %s)", ap.Type)
		}
		if ap.OptionsFrom != nil {
			of := ap.OptionsFrom
			targetOT, ok := c.out.ObjectTypes[of.ObjectType]
			if !ok {
				c.errf("AT013", posOf(f, e.val), pp+".optionsFrom.objectType", "optionsFrom references unknown object type %q%s", of.ObjectType, didYouMean(of.ObjectType, keys(c.out.ObjectTypes)))
			} else {
				if of.ValueField == "" {
					of.ValueField = targetOT.PrimaryKey
				} else if targetOT.Properties[of.ValueField] == nil {
					c.errf("AT013", posOf(f, e.val), pp+".optionsFrom.valueField", "optionsFrom.valueField %q not found on %s", of.ValueField, of.ObjectType)
				}
				if of.LabelField == "" {
					of.LabelField = targetOT.TitleProperty
				} else if targetOT.Properties[of.LabelField] == nil {
					c.errf("AT013", posOf(f, e.val), pp+".optionsFrom.labelField", "optionsFrom.labelField %q not found on %s", of.LabelField, of.ObjectType)
				}
				for _, fk := range keys(of.Filter) {
					if targetOT.Properties[fk] == nil {
						c.errf("AT013", posOf(f, e.val), pp+".optionsFrom.filter."+fk, "optionsFrom.filter field %q not found on %s", fk, of.ObjectType)
					}
				}
			}
		}
		if ap.Type.Kind == KindPrimitive && ap.ValueType != "" {
			if vt, ok := c.out.ValueTypes[ap.ValueType]; !ok {
				c.errf("AT002", posOf(f, e.val), pp, "valueType %q not found%s", ap.ValueType, didYouMean(ap.ValueType, keys(c.out.ValueTypes)))
			} else if vt.BaseType != ap.Type.Base {
				c.errf("AT002", posOf(f, e.val), pp, "valueType %q baseType %s != parameter type %s", ap.ValueType, vt.BaseType, ap.Type.Base)
			}
		}
		at.Parameters[name] = ap
		at.ParamOrder = append(at.ParamOrder, name)
	}

	// Second pass: validate dynamic {{param}} / {{objParam.prop}} cascading filter references once all parameters are known.
	for _, name := range at.ParamOrder {
		ap := at.Parameters[name]
		if ap == nil || ap.OptionsFrom == nil {
			continue
		}
		pp := p + ".parameters." + name
		for _, fk := range keys(ap.OptionsFrom.Filter) {
			fv := ap.OptionsFrom.Filter[fk]
			c.validateActionParamTemplateRefs("AT013", ap.Pos, pp+".optionsFrom.filter."+fk, at, fv)
		}
	}
}

var (
	reActionMustacheToken   = regexp.MustCompile(`\{\{([^}]*)\}\}`)
	reActionParamPath       = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*))?$`)
	reActionParamDottedPath = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z_][a-zA-Z0-9_]*)*))?$`)
	reActionIdentToken      = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

func (c *compiler) hasActionTypeNamed(name string) bool {
	if c.out.ActionTypes[name] != nil {
		return true
	}
	for _, l := range c.actionTypes {
		if l.v.APIName == name {
			return true
		}
	}
	return false
}

func (c *compiler) validateActionParamTemplateRefs(code string, pos SourcePos, path string, at *ActionType, raw string) {
	openN, closeN := countTemplates(raw)
	if openN != closeN {
		c.errf(code, pos, path, "unbalanced template braces in %q", raw)
		return
	}
	for _, m := range reActionMustacheToken.FindAllStringSubmatch(raw, -1) {
		inner := strings.TrimSpace(m[1])
		parsed := reActionParamDottedPath.FindStringSubmatch(inner)
		if parsed == nil {
			c.errf(code, pos, path, "template %q must reference {{param}}, {{objParam.prop}}, {{structParam.field}}, or {{geoParam.lat}}", m[0])
			continue
		}
		refName, rest := parsed[1], parsed[2]
		refParam := at.Parameters[refName]
		if refParam == nil {
			c.errf(code, pos, path, "references unknown parameter %q%s", refName, didYouMean(refName, at.ParamOrder))
			continue
		}
		if rest == "" {
			continue
		}
		subPath := strings.Split(rest, ".")
		c.validateActionParamSubpath(code, pos, path, refParam, subPath)
	}
}

func (c *compiler) validateActionParamSubpath(code string, pos SourcePos, path string, refParam *ActionParam, subPath []string) (*StructField, bool) {
	switch {
	case refParam.Type.Kind == KindObjectRef:
		if len(subPath) != 1 {
			c.errf(code, pos, path, "objectRef parameter %q only supports single-hop property access in this context (got %q)", refParam.APIName, strings.Join(subPath, "."))
			return nil, false
		}
		propName := subPath[0]
		if propName == "pk" {
			return nil, true
		}
		if refParam.Type.ObjectType != "" {
			if refOT := c.out.ObjectTypes[refParam.Type.ObjectType]; refOT != nil && refOT.Properties[propName] == nil {
				c.errf(code, pos, path, "property %q not found on %s (parameter %q)%s", propName, refOT.APIName, refParam.APIName, didYouMean(propName, refOT.PropertyOrder))
				return nil, false
			}
		} else if refParam.Type.Interface != "" {
			if iface := c.out.InterfaceTypes[refParam.Type.Interface]; iface != nil && iface.Properties[propName] == nil {
				c.errf(code, pos, path, "property %q not found on interface %s (parameter %q)%s", propName, iface.APIName, refParam.APIName, didYouMean(propName, iface.PropertyOrder))
				return nil, false
			}
		}
		return nil, true
	case refParam.Type.Kind == KindPrimitive && refParam.Type.Base == TStruct:
		if len(refParam.Fields) == 0 {
			return nil, true // untyped struct allows arbitrary dotted paths
		}
		sf, ok := LookupStructField(refParam.Fields, subPath)
		if !ok {
			c.errf("AT022", pos, path, "struct parameter %q has no declared field %q", refParam.APIName, strings.Join(subPath, "."))
			return nil, false
		}
		return sf, true
	case refParam.Type.Kind == KindPrimitive && refParam.Type.Base == TGeoPoint:
		if len(subPath) != 1 || (subPath[0] != "lat" && subPath[0] != "lon") {
			c.errf("AT022", pos, path, "geopoint parameter %q only supports .lat or .lon (got %q)", refParam.APIName, strings.Join(subPath, "."))
			return nil, false
		}
		return &StructField{APIName: subPath[0], Type: TypeRef{Base: TDouble}}, true
	default:
		c.errf(code, pos, path, "parameter %q of type %s cannot access sub-field %q", refParam.APIName, refParam.Type, strings.Join(subPath, "."))
		return nil, false
	}
}

func (c *compiler) checkSubmissionCriteria(f string, n *yaml.Node, p string, at *ActionType) {
	scNode := fieldNode(n, "submissionCriteria")
	for i, cr := range at.SubmissionCriteria {
		cp := fmt.Sprintf("%s.submissionCriteria[%d]", p, i)
		pos := posOf(f, n)
		var itemNode *yaml.Node
		if scNode != nil && scNode.Kind == yaml.SequenceNode && i < len(scNode.Content) {
			itemNode = scNode.Content[i]
			pos = posOf(f, itemNode)
			c.checkKeys(f, itemNode, cp, "expr", "function", "message")
		}
		hasExpr := strings.TrimSpace(cr.Expr) != ""
		hasFn := cr.Function != nil
		if hasExpr == hasFn {
			c.errf("AT016", pos, cp, "submissionCriteria[%d] must specify exactly one of expr or function", i)
			continue
		}
		if hasExpr {
			if boolCompiler != nil {
				if err := boolCompiler(at, cr.Expr); err != nil {
					c.errf("AT003", pos, cp, "invalid expression: %v", err)
				}
			}
			c.checkEncryptedReads(pos, cp, at, cr.Expr)
			continue
		}
		fnSpec := cr.Function
		fnPath := cp + ".function"
		if itemNode != nil {
			if fnNode := fieldNode(itemNode, "function"); fnNode != nil {
				c.checkKeys(f, fnNode, fnPath, "ref", "params", "timeoutMs")
			}
		}
		ref := strings.TrimSpace(fnSpec.Ref)
		if ref == "" {
			c.errf("AT016", pos, fnPath+".ref", "validation function ref is required")
			continue
		}
		ft := c.out.FunctionTypes[ref]
		switch {
		case ft == nil:
			if c.checkImportedKineticRef(pos, fnPath+".ref", "functionType", ref) {
				// FD004 already reported
			} else if c.hasActionTypeNamed(ref) {
				c.errf("AT016", pos, fnPath+".ref",
					"validation criterion cannot bind write actionType %q; only hosted read-only functionTypes are allowed", ref)
			} else {
				c.errf("AT016", pos, fnPath+".ref",
					"validation function references unknown functionType %q%s", ref, didYouMean(ref, keys(c.out.FunctionTypes)))
			}
		case ft.IsLLM():
			c.errf("AT016", pos, fnPath+".ref",
				"validation function %q cannot be a non-deterministic kind=llm AIP Logic function; use a hosted read-only functionType", ref)
		case ft.Function.Runtime == "" || ft.Function.Ref == "":
			c.errf("AT016", pos, fnPath+".ref",
				"validation function %q must be a hosted runtime functionType (with function.runtime and function.ref)", ref)
		}
		if fnSpec.TimeoutMs != 0 && (fnSpec.TimeoutMs < MinCriterionFunctionTimeoutMs || fnSpec.TimeoutMs > MaxCriterionFunctionTimeoutMs) {
			c.errf("AT016", pos, fnPath+".timeoutMs",
				"validation function timeoutMs must be between %d and %d (got %d)",
				MinCriterionFunctionTimeoutMs, MaxCriterionFunctionTimeoutMs, fnSpec.TimeoutMs)
		}
		for _, fpk := range keys(fnSpec.Params) {
			if ft != nil && ft.Parameters[fpk] == nil {
				c.errf("AT016", pos, fnPath+".params."+fpk,
					"validation function passes unknown parameter %q to functionType %s%s", fpk, ft.APIName, didYouMean(fpk, ft.ParamOrder))
			}
			raw := fnSpec.Params[fpk]
			c.validateCriterionFunctionParamTemplate(pos, fnPath+".params."+fpk, at, raw)
			normalized := normalizeParamsPrefixInTemplate(raw)
			c.checkEncryptedReads(pos, fnPath+".params."+fpk, at, normalized)
		}
		if ft != nil {
			for _, reqName := range ft.ParamOrder {
				fp := ft.Parameters[reqName]
				if fp != nil && fp.Required && fp.Default == nil {
					if _, provided := fnSpec.Params[reqName]; !provided {
						c.errf("AT016", pos, fnPath+".params",
							"validation function omits required parameter %q of functionType %s", reqName, ft.APIName)
					}
				}
			}
		}
	}
}

// normalizeParamsPrefixInTemplate strips an optional leading "params." inside {{...}} tokens so
// {{params.workOrder.prop}} and {{workOrder.prop}} share the same parameter and cipher validation.
func normalizeParamsPrefixInTemplate(raw string) string {
	return reActionMustacheToken.ReplaceAllStringFunc(raw, func(tok string) string {
		inner := strings.TrimSpace(tok[2 : len(tok)-2])
		if strings.HasPrefix(inner, "params.") {
			return "{{" + strings.TrimSpace(strings.TrimPrefix(inner, "params.")) + "}}"
		}
		return tok
	})
}

func (c *compiler) validateCriterionFunctionParamTemplate(pos SourcePos, path string, at *ActionType, raw string) {
	openN, closeN := countTemplates(raw)
	if openN != closeN {
		c.errf("AT016", pos, path, "unbalanced template braces in %q", raw)
		return
	}
	for _, m := range reActionMustacheToken.FindAllStringSubmatch(raw, -1) {
		inner := strings.TrimSpace(m[1])
		inner = strings.TrimPrefix(inner, "params.")
		parsed := reActionParamDottedPath.FindStringSubmatch(inner)
		if parsed == nil {
			c.errf("AT016", pos, path, "template %q must reference {{params.param}}, {{params.objParam.prop}}, {{param}}, {{objParam.prop}}, or {{structParam.field}}", m[0])
			continue
		}
		refName, rest := parsed[1], parsed[2]
		refParam := at.Parameters[refName]
		if refParam == nil {
			c.errf("AT016", pos, path, "references unknown action parameter %q%s", refName, didYouMean(refName, at.ParamOrder))
			continue
		}
		if rest == "" || rest == "pk" {
			continue
		}
		c.validateActionParamSubpath("AT016", pos, path, refParam, strings.Split(rest, "."))
	}
}

func (c *compiler) checkActionDefaultFunctionsAndSections(f string, n *yaml.Node, p string, at *ActionType) {
	for _, pn := range at.ParamOrder {
		ap := at.Parameters[pn]
		if ap == nil || ap.DefaultFromFunction == nil {
			continue
		}
		dff := ap.DefaultFromFunction
		dp := p + ".parameters." + pn + ".defaultFromFunction"
		fnName := strings.TrimSpace(dff.Function)
		if fnName == "" {
			c.errf("AT015", ap.Pos, dp+".function", "parameter %q defaultFromFunction.function is required", pn)
			continue
		}
		fn := c.out.FunctionTypes[fnName]
		if fn == nil {
			if c.checkImportedKineticRef(ap.Pos, dp+".function", "functionType", fnName) {
				// FD004 already reported
			} else if c.hasActionTypeNamed(fnName) {
				c.errf("AT015", ap.Pos, dp+".function",
					"parameter %q defaultFromFunction cannot bind write actionType %q; only read-only functionTypes are allowed", pn, fnName)
			} else {
				c.errf("AT015", ap.Pos, dp+".function",
					"parameter %q defaultFromFunction references unknown functionType %q%s", pn, fnName, didYouMean(fnName, keys(c.out.FunctionTypes)))
			}
			continue
		}
		for _, fpk := range keys(dff.Params) {
			if fn.Parameters[fpk] == nil {
				c.errf("AT015", ap.Pos, dp+".params."+fpk,
					"parameter %q defaultFromFunction passes unknown parameter %q to functionType %s%s", pn, fpk, fn.APIName, didYouMean(fpk, fn.ParamOrder))
			}
			c.validateActionParamTemplateRefs("AT015", ap.Pos, dp+".params."+fpk, at, dff.Params[fpk])
		}
		for _, reqName := range fn.ParamOrder {
			fp := fn.Parameters[reqName]
			if fp != nil && fp.Required && fp.Default == nil {
				if _, provided := dff.Params[reqName]; !provided {
					c.errf("AT015", ap.Pos, dp+".params",
						"parameter %q defaultFromFunction omits required parameter %q of functionType %s", pn, reqName, fn.APIName)
				}
			}
		}
		isStructOutput := fn.Output.Type.Kind == FKindValue && fn.Output.Type.Value.Base == TStruct
		if strings.TrimSpace(dff.Field) != "" {
			if !isStructOutput {
				c.errf("AT015", ap.Pos, dp+".field",
					"parameter %q defaultFromFunction.field %q is only valid when functionType %s returns a struct", pn, dff.Field, fn.APIName)
			} else if _, ok := LookupStructField(fn.Output.Fields, strings.Split(strings.TrimSpace(dff.Field), ".")); !ok {
				c.errf("AT015", ap.Pos, dp+".field",
					"parameter %q defaultFromFunction.field %q not found on struct output of functionType %s", pn, dff.Field, fn.APIName)
			}
		} else if isStructOutput {
			c.errf("AT015", ap.Pos, dp+".field",
				"parameter %q defaultFromFunction binds struct-returning functionType %s and must declare field", pn, fn.APIName)
		}
	}

	if len(at.Sections) == 0 {
		return
	}
	sn := fieldNode(n, "sections")
	seenSecIDs := map[string]bool{}
	seenSecParams := map[string]string{}
	for i, sec := range at.Sections {
		sp := fmt.Sprintf("%s.sections[%d]", p, i)
		id := strings.TrimSpace(sec.ID)
		if id == "" || !reMemberName.MatchString(id) {
			c.errf("AT015", posOf(f, sn), sp+".id", "section id %q must match %s", sec.ID, reMemberName)
		} else if seenSecIDs[id] {
			c.errf("AT015", posOf(f, sn), sp+".id", "duplicate section id %q in action %q", id, at.APIName)
		} else {
			seenSecIDs[id] = true
		}
		if strings.TrimSpace(sec.Title) == "" {
			c.errf("AT015", posOf(f, sn), sp+".title", "section %q title is required", sec.ID)
		}
		if len(sec.Parameters) == 0 {
			c.errf("AT015", posOf(f, sn), sp+".parameters", "section %q must list at least one parameter", sec.ID)
		}
		for _, paramName := range sec.Parameters {
			if at.Parameters[paramName] == nil {
				c.errf("AT015", posOf(f, sn), sp+".parameters",
					"section %q references unknown parameter %q%s", sec.ID, paramName, didYouMean(paramName, at.ParamOrder))
			} else if prevSec, dup := seenSecParams[paramName]; dup {
				c.errf("AT015", posOf(f, sn), sp+".parameters",
					"parameter %q is listed in multiple sections (%q and %q)", paramName, prevSec, sec.ID)
			} else {
				seenSecParams[paramName] = sec.ID
			}
		}
	}
}

func extractRootParamRefsFromCEL(expr string, params map[string]*ActionParam) []string {
	stripped := reStringLit.ReplaceAllString(expr, " ")
	locs := reActionIdentToken.FindAllStringIndex(stripped, -1)
	seen := map[string]bool{}
	var out []string
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		// Skip property names after '.' (e.g. `order.priority` only depends on root `order`, not a sibling param `priority`).
		j := start - 1
		for j >= 0 && (stripped[j] == ' ' || stripped[j] == '\t') {
			j--
		}
		if j >= 0 && stripped[j] == '.' {
			continue
		}
		ident := stripped[start:end]
		if _, ok := params[ident]; ok && !seen[ident] {
			seen[ident] = true
			out = append(out, ident)
		}
	}
	sort.Strings(out)
	return out
}

func extractTemplateParamRoots(raw string, params map[string]*ActionParam) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range reActionMustacheToken.FindAllStringSubmatch(raw, -1) {
		inner := strings.TrimSpace(m[1])
		parsed := reActionParamPath.FindStringSubmatch(inner)
		if parsed == nil {
			continue
		}
		root := parsed[1]
		if _, ok := params[root]; ok && !seen[root] {
			seen[root] = true
			out = append(out, root)
		}
	}
	sort.Strings(out)
	return out
}

func (c *compiler) checkActionParamDependencyDAG(f string, n *yaml.Node, p string, at *ActionType) {
	deps := make(map[string][]string, len(at.Parameters))
	for _, pn := range at.ParamOrder {
		ap := at.Parameters[pn]
		if ap == nil {
			continue
		}
		depSet := map[string]bool{}
		if ap.VisibleWhen != "" {
			for _, ref := range extractRootParamRefsFromCEL(ap.VisibleWhen, at.Parameters) {
				depSet[ref] = true
			}
		}
		if ap.OptionsFrom != nil {
			for _, fk := range keys(ap.OptionsFrom.Filter) {
				for _, ref := range extractTemplateParamRoots(ap.OptionsFrom.Filter[fk], at.Parameters) {
					depSet[ref] = true
				}
			}
		}
		if ap.DefaultFromFunction != nil {
			for _, fpk := range keys(ap.DefaultFromFunction.Params) {
				for _, ref := range extractTemplateParamRoots(ap.DefaultFromFunction.Params[fpk], at.Parameters) {
					depSet[ref] = true
				}
			}
		}
		if len(depSet) > 0 {
			list := make([]string, 0, len(depSet))
			for k := range depSet {
				list = append(list, k)
			}
			sort.Strings(list)
			deps[pn] = list
		}
	}

	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	color := map[string]int{}
	reported := map[string]bool{}
	var stack []string
	var dfs func(cur string)
	dfs = func(cur string) {
		color[cur] = visiting
		stack = append(stack, cur)
		for _, next := range deps[cur] {
			switch color[next] {
			case visiting:
				cycleStart := 0
				for i, s := range stack {
					if s == next {
						cycleStart = i
						break
					}
				}
				cycle := append(append([]string{}, stack[cycleStart:]...), next)
				key := strings.Join(cycle, " -> ")
				if !reported[key] {
					reported[key] = true
					pos := posOf(f, n)
					if ap := at.Parameters[next]; ap != nil {
						pos = ap.Pos
					}
					c.errf("AT015", pos, p+".parameters."+next,
						"action %q has cyclic parameter dependency: %s", at.APIName, key)
				}
			case unvisited:
				dfs(next)
			}
		}
		stack = stack[:len(stack)-1]
		color[cur] = visited
	}

	for _, pn := range at.ParamOrder {
		if color[pn] == unvisited {
			dfs(pn)
		}
	}
}

var reObjectRefList = regexp.MustCompile(`^objectRefList<([A-Za-z0-9]+)>$`)
var reObjectRef = regexp.MustCompile(`^objectRef<([A-Za-z0-9]+)>$`)
var reObjectSet = regexp.MustCompile(`^objectSet<([A-Za-z0-9]+)>$`)

// reObjectRefIface / reObjectRefListIface / reObjectSetIface match the interface form
// objectRef<@Name> / objectRefList<@Name> / objectSet<@Name>.
var reObjectRefListIface = regexp.MustCompile(`^objectRefList<@([A-Za-z0-9]+)>$`)
var reObjectRefIface = regexp.MustCompile(`^objectRef<@([A-Za-z0-9]+)>$`)
var reObjectSetIface = regexp.MustCompile(`^objectSet<@([A-Za-z0-9]+)>$`)

var (
	reRuleRefBare      = regexp.MustCompile(`^\{\{\s*rules\.([a-zA-Z_][a-zA-Z0-9_]*)(?:\.pk)?\s*\}\}$`)
	reRuleRefAny       = regexp.MustCompile(`\brules\.([a-zA-Z_][a-zA-Z0-9_]*)`)
	reWebhookRespRef   = regexp.MustCompile(`\bwebhookResponse\.([a-zA-Z_][a-zA-Z0-9_]*)`)
	rePreCommitJSONPth = regexp.MustCompile(`^\$(?:\.[a-zA-Z0-9_-]+|\[\d+\])*$`)
)

// RuleRef extracts the rule ID from a bare "{{rules.<id>}}" or "{{rules.<id>.pk}}" reference, or "" otherwise.
func RuleRef(s string) string {
	m := reRuleRefBare.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return ""
	}
	return m[1]
}

func (c *compiler) parseParamType(f string, n *yaml.Node, p, s string) ParamType {
	if m := reObjectRefIface.FindStringSubmatch(s); m != nil {
		if _, ok := c.out.InterfaceTypes[m[1]]; !ok {
			c.errf("AT002", posOf(f, n), p, "objectRef<@%s> references unknown interface type%s", m[1], didYouMean(m[1], keys(c.out.InterfaceTypes)))
		}
		return ParamType{Kind: KindObjectRef, Interface: m[1]}
	}
	if m := reObjectRefListIface.FindStringSubmatch(s); m != nil {
		if _, ok := c.out.InterfaceTypes[m[1]]; !ok {
			c.errf("AT002", posOf(f, n), p, "objectRefList<@%s> references unknown interface type", m[1])
		}
		return ParamType{Kind: KindObjectRefList, Interface: m[1]}
	}
	if m := reObjectSetIface.FindStringSubmatch(s); m != nil {
		if _, ok := c.out.InterfaceTypes[m[1]]; !ok {
			c.errf("AT002", posOf(f, n), p, "objectSet<@%s> references unknown interface type%s", m[1], didYouMean(m[1], keys(c.out.InterfaceTypes)))
		}
		return ParamType{Kind: KindObjectSet, Interface: m[1]}
	}
	if m := reObjectRef.FindStringSubmatch(s); m != nil {
		if _, ok := c.out.ObjectTypes[m[1]]; !ok {
			c.errf("AT002", posOf(f, n), p, "objectRef references unknown object type %q%s", m[1], didYouMean(m[1], keys(c.out.ObjectTypes)))
		}
		return ParamType{Kind: KindObjectRef, ObjectType: m[1]}
	}
	if m := reObjectRefList.FindStringSubmatch(s); m != nil {
		if _, ok := c.out.ObjectTypes[m[1]]; !ok {
			c.errf("AT002", posOf(f, n), p, "objectRefList references unknown object type %q", m[1])
		}
		return ParamType{Kind: KindObjectRefList, ObjectType: m[1]}
	}
	if m := reObjectSet.FindStringSubmatch(s); m != nil {
		if _, ok := c.out.ObjectTypes[m[1]]; !ok {
			c.errf("AT002", posOf(f, n), p, "objectSet references unknown object type %q%s", m[1], didYouMean(m[1], keys(c.out.ObjectTypes)))
		}
		return ParamType{Kind: KindObjectSet, ObjectType: m[1]}
	}
	tr, err := ParseTypeRef(s)
	if err != nil || !isAllowedActionParamType(tr) {
		c.errf("AT002", posOf(f, n), p,
			"parameter type must be a scalar, geopoint, geoshape, struct, array<scalar|geopoint|geoshape|attachment|mediaReference|struct>, attachment, mediaReference, objectRef<T/@I>, objectRefList<T/@I>, or objectSet<T/@I>; got %q", s)
		return ParamType{Kind: KindPrimitive, Base: TString}
	}
	return ParamType{
		Kind:      KindPrimitive,
		Base:      tr.Base,
		Elem:      tr.Elem,
		Precision: tr.Precision,
		Scale:     tr.Scale,
	}
}

func isAllowedActionParamType(tr TypeRef) bool {
	if tr.Base.IsScalar() {
		return true
	}
	switch tr.Base {
	case TAttachment, TMediaReference, TGeoPoint, TGeoShape, TStruct:
		return true
	case TArray:
		if tr.Elem == nil {
			return false
		}
		eb := tr.Elem.Base
		return eb.IsScalar() || eb == TGeoPoint || eb == TGeoShape || eb == TAttachment || eb == TMediaReference || eb == TStruct
	}
	return false
}

func isComplexOrSpatialBase(b BaseType) bool {
	return b == TStruct || b == TArray || b == TGeoPoint || b == TGeoShape
}

func (c *compiler) checkActionParamDefault(pos SourcePos, path string, ap *ActionParam) {
	if ap == nil || ap.Default == nil || ap.Type.Kind != KindPrimitive {
		return
	}
	switch ap.Type.Base {
	case TStruct:
		m, ok := ap.Default.(map[string]any)
		if !ok {
			c.errf("AT022", pos, path, "default for struct parameter %q must be a mapping", ap.APIName)
			return
		}
		c.checkDefaultStructMap(pos, path, ap.Fields, m)
	case TArray:
		sl, ok := ap.Default.([]any)
		if !ok {
			c.errf("AT022", pos, path, "default for %s parameter %q must be a list", ap.Type, ap.APIName)
			return
		}
		if ap.Type.Elem != nil && ap.Type.Elem.Base == TStruct {
			for i, item := range sl {
				m, ok := item.(map[string]any)
				if !ok {
					c.errf("AT022", pos, fmt.Sprintf("%s[%d]", path, i), "element %d of array<struct> default must be a mapping", i)
					continue
				}
				c.checkDefaultStructMap(pos, fmt.Sprintf("%s[%d]", path, i), ap.Fields, m)
			}
		}
	case TGeoPoint:
		m, ok := ap.Default.(map[string]any)
		if !ok {
			c.errf("AT022", pos, path, "default for geopoint parameter %q must be a {lat, lon} mapping", ap.APIName)
			return
		}
		if _, hasLat := m["lat"]; !hasLat {
			c.errf("AT022", pos, path, "geopoint default for %q requires lat", ap.APIName)
		}
		if _, hasLon := m["lon"]; !hasLon {
			c.errf("AT022", pos, path, "geopoint default for %q requires lon", ap.APIName)
		}
	case TGeoShape:
		m, ok := ap.Default.(map[string]any)
		if !ok {
			c.errf("AT022", pos, path, "default for geoshape parameter %q must be a GeoJSON geometry object", ap.APIName)
			return
		}
		if t, _ := m["type"].(string); strings.TrimSpace(t) == "" {
			c.errf("AT022", pos, path, "geoshape default for %q requires a GeoJSON type field", ap.APIName)
		}
	}
}

func (c *compiler) checkDefaultStructMap(pos SourcePos, path string, fields map[string]*StructField, m map[string]any) {
	if len(fields) == 0 {
		return
	}
	for k, v := range m {
		sf, ok := fields[k]
		if !ok {
			c.errf("AT022", pos, path+"."+k, "default contains undeclared struct field %q", k)
			continue
		}
		if sf.Type.Base == TStruct && len(sf.Fields) > 0 && v != nil {
			sub, ok := v.(map[string]any)
			if !ok {
				c.errf("AT022", pos, path+"."+k, "nested struct field %q default must be a mapping", k)
				continue
			}
			c.checkDefaultStructMap(pos, path+"."+k, sf.Fields, sub)
		}
	}
}

// checkActionSetTemplateTypes validates struct/geopoint dotted field paths and whole-expression type
// compatibility when assigning complex or spatial action parameters to ObjectType/InterfaceType properties (AT022).
func (c *compiler) checkActionSetTemplateTypes(pos SourcePos, path string, at *ActionType, targetProp *Property, raw string) {
	if targetProp == nil {
		return
	}
	trimmed := strings.TrimSpace(raw)
	// 1. Validate any dotted struct/geopoint references inside templates (e.g. {{addr.city}}, {{loc.lat}}).
	for _, m := range reActionMustacheToken.FindAllStringSubmatch(trimmed, -1) {
		inner := strings.TrimSpace(m[1])
		parsed := reActionParamDottedPath.FindStringSubmatch(inner)
		if parsed == nil || parsed[2] == "" {
			continue
		}
		ap := at.Parameters[parsed[1]]
		if ap == nil || ap.Type.Kind != KindPrimitive {
			continue
		}
		if ap.Type.Base == TStruct || ap.Type.Base == TGeoPoint {
			c.validateActionParamSubpath("AT022", pos, path, ap, strings.Split(parsed[2], "."))
		}
	}

	// 2. If the entire template is a bare {{param}} or {{param.sub.path}}, check complex/spatial compatibility.
	if !strings.HasPrefix(trimmed, "{{") || !strings.HasSuffix(trimmed, "}}") || countSub(trimmed, "{{") != 1 || countSub(trimmed, "}}") != 1 {
		return
	}
	inner := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
	parsed := reActionParamDottedPath.FindStringSubmatch(inner)
	if parsed == nil {
		return
	}
	ap := at.Parameters[parsed[1]]
	if ap == nil || ap.Type.Kind != KindPrimitive {
		return
	}
	srcTR := ap.Type.ToTypeRef()
	srcFields := ap.Fields
	if parsed[2] != "" {
		if ap.Type.Base != TStruct && ap.Type.Base != TGeoPoint {
			return
		}
		sf, ok := c.validateActionParamSubpath("AT022", pos, path, ap, strings.Split(parsed[2], "."))
		if !ok || sf == nil {
			return
		}
		srcTR = sf.Type
		srcFields = sf.Fields
	}

	tgtTR := targetProp.Type
	if !isComplexOrSpatialBase(srcTR.Base) && !isComplexOrSpatialBase(tgtTR.Base) {
		return
	}
	// Allow string-typed parameters for legacy JSON coercion only if source is string? No: strict AT022
	// for mismatched complex/spatial assignments, except allow TString parameter into TArray/TStruct only when non-complex?
	// Check: if source is complex/spatial, target MUST match! If target is complex/spatial and source is scalar, reject!
	if srcTR.Base != tgtTR.Base {
		c.errf("AT022", pos, path, "property %q expects %s, but template %q evaluates to %s", targetProp.APIName, tgtTR, raw, srcTR)
		return
	}
	switch srcTR.Base {
	case TArray:
		if srcTR.Elem != nil && tgtTR.Elem != nil {
			sameBase := srcTR.Elem.Base == tgtTR.Elem.Base || (srcTR.Elem.Base.IsNumeric() && tgtTR.Elem.Base.IsNumeric())
			if !sameBase {
				c.errf("AT022", pos, path, "property %q expects %s, but template %q evaluates to %s", targetProp.APIName, tgtTR, raw, srcTR)
				return
			}
			if srcTR.Elem.Base == TStruct && len(srcFields) > 0 && len(targetProp.Fields) > 0 {
				if err := actionStructFieldsCompatible(srcFields, targetProp.Fields); err != nil {
					c.errf("AT022", pos, path, "array<struct> assignment to %q is incompatible: %v", targetProp.APIName, err)
				}
			}
		}
	case TStruct:
		if len(srcFields) > 0 && len(targetProp.Fields) > 0 {
			if err := actionStructFieldsCompatible(srcFields, targetProp.Fields); err != nil {
				c.errf("AT022", pos, path, "struct assignment to %q is incompatible: %v", targetProp.APIName, err)
			}
		}
	}
}

func actionStructFieldsCompatible(src, tgt map[string]*StructField) error {
	for name, sf := range src {
		tf := tgt[name]
		if tf == nil {
			return fmt.Errorf("source field %q does not exist on target struct", name)
		}
		same := sf.Type.String() == tf.Type.String() || (sf.Type.Base.IsNumeric() && tf.Type.Base.IsNumeric())
		if !same {
			return fmt.Errorf("field %q has type %s, target expects %s", name, sf.Type, tf.Type)
		}
		if len(sf.Fields) > 0 && len(tf.Fields) > 0 {
			if err := actionStructFieldsCompatible(sf.Fields, tf.Fields); err != nil {
				return fmt.Errorf("field %q: %w", name, err)
			}
		}
	}
	for name, tf := range tgt {
		if tf.Required && src[name] == nil {
			return fmt.Errorf("missing required target struct field %q", name)
		}
	}
	return nil
}

func (c *compiler) compileActionRules(f string, n *yaml.Node, p string, at *ActionType, raws []rawRule) {
	// Pre-register declared rule IDs so expr.NewEnv(at) binds `rules` while validating templates/when.
	preIDs := map[string]int{}
	for i, raw := range raws {
		id := strings.TrimSpace(raw.ID)
		if id == "" {
			continue
		}
		rp := fmt.Sprintf("%s.rules[%d].id", p, i)
		if !reMemberName.MatchString(id) {
			c.errf("AT019", posOf(f, n), rp, "rule id %q must match %s", id, reMemberName)
			continue
		}
		if prevIdx, dup := preIDs[id]; dup {
			c.errf("AT019", posOf(f, n), rp, "duplicate rule id %q (first used at rules[%d])", id, prevIdx)
			continue
		}
		preIDs[id] = i
	}
	if len(preIDs) > 0 {
		// Temporarily seed IDs on at.Rules? Instead, build at.Rules incrementally while pre-seeding one sentinel
		// so HasRuleIDs() returns true during templateChecker / boolCompiler validation.
		at.Rules = make([]Rule, 0, len(raws))
		for _, raw := range raws {
			at.Rules = append(at.Rules, Rule{ID: strings.TrimSpace(raw.ID)})
		}
		defer func() {
			// at.Rules is overwritten cleanly below.
		}()
	}

	preCommit := at.PreCommitEffect()
	createdRuleType := map[string]string{} // earlier create/upsert rule id -> objectType
	seenRuleKind := map[string]RuleKind{}  // earlier rule id -> kind

	checkWebhookRespRefs := func(ppath, text string) {
		for _, m := range reWebhookRespRef.FindAllStringSubmatch(text, -1) {
			key := m[1]
			if preCommit == nil {
				c.errf("AT018", posOf(f, n), ppath, "references webhookResponse.%s without a PRE_COMMIT webhook sideEffect", key)
				continue
			}
			if _, ok := preCommit.ResponseMapping[key]; !ok {
				c.errf("AT018", posOf(f, n), ppath, "webhookResponse.%s is not declared in PRE_COMMIT responseMapping", key)
			}
		}
	}

	checkRuleRefsInExpr := func(ppath, text string, targetProp *Property) {
		for _, m := range reRuleRefAny.FindAllStringSubmatch(text, -1) {
			rid := m[1]
			if prevType, ok := createdRuleType[rid]; ok {
				if targetProp != nil && RuleRef(text) == rid {
					if targetOT := c.out.ObjectTypes[prevType]; targetOT != nil {
						if pkProp := targetOT.Properties[targetOT.PrimaryKey]; pkProp != nil {
							if targetProp.Type.Base != pkProp.Type.Base && targetProp.Type.Base != TString {
								c.errf("AT019", posOf(f, n), ppath,
									"property type %s is incompatible with {{rules.%s}} primary key type %s (%s.%s)",
									targetProp.Type, rid, pkProp.Type, targetOT.APIName, targetOT.PrimaryKey)
							}
						}
					}
				}
				continue
			}
			if kind, seenEarlier := seenRuleKind[rid]; seenEarlier {
				c.errf("AT019", posOf(f, n), ppath, "{{rules.%s}} references %s rule %q; only createObject or createOrModifyObject rules can be referenced", rid, kind, rid)
			} else if _, declaredLater := preIDs[rid]; declaredLater {
				c.errf("AT019", posOf(f, n), ppath, "{{rules.%s}} references a later or current rule; rules must be referenced in topological order", rid)
			} else {
				c.errf("AT019", posOf(f, n), ppath, "{{rules.%s}} references unknown rule id %q", rid, rid)
			}
		}
	}

	checkObjParam := func(ppath, ref string) *ActionParam {
		name := paramRef(ref)
		ap, ok := at.Parameters[name]
		if name == "" || !ok {
			c.errf("AT005", posOf(f, n), ppath, "rule object must reference an objectRef, objectRefList, or objectSet parameter as {{param}}; got %q", ref)
			return nil
		}
		if ap.Type.Kind != KindObjectRef && ap.Type.Kind != KindObjectRefList && ap.Type.Kind != KindObjectSet {
			c.errf("AT005", posOf(f, n), ppath, "rule parameter %q must be an objectRef, objectRefList, or objectSet", name)
			return nil
		}
		return ap
	}
	checkSet := func(ppath, objType string, set map[string]string, forCreate bool) {
		ot, ok := c.out.ObjectTypes[objType]
		if !ok {
			return
		}
		assigned := map[string]bool{}
		for _, prop := range keys(set) {
			pr, ok := ot.Properties[prop]
			if !ok {
				c.errf("AT004", posOf(f, n), ppath+"."+prop, "property %q not found on %s%s", prop, objType, didYouMean(prop, ot.PropertyOrder))
				continue
			}
			if pr.IsDerived() {
				c.errf("AT004", posOf(f, n), ppath+"."+prop, "derived property %s.%s is read-only and cannot be set by an action", objType, prop)
				continue
			}
			assigned[prop] = true
			checkWebhookRespRefs(ppath+"."+prop, set[prop])
			checkRuleRefsInExpr(ppath+"."+prop, set[prop], pr)
			c.checkActionSetTemplateTypes(posOf(f, n), ppath+"."+prop, at, pr, set[prop])
			if templateChecker != nil {
				if err := templateChecker(at, set[prop]); err != nil {
					c.errf("AT004", posOf(f, n), ppath+"."+prop, "invalid value template: %v", err)
				}
			}
		}
		if forCreate {
			for _, name := range ot.PropertyOrder {
				pr := ot.Properties[name]
				if assigned[name] {
					continue
				}
				// Auto-generated primary keys and codeRule properties may be omitted in createObject.
				if name == ot.PrimaryKey && ot.PrimaryKeyStrategy.IsAuto() {
					continue
				}
				if pr.CodeRule != "" {
					continue
				}
				if pr.Required || name == ot.PrimaryKey {
					c.errf("AT006", posOf(f, n), ppath, "createObject must set required property %q", name)
				}
			}
		}
	}
	checkInterfaceSet := func(ppath, ifaceName string, set map[string]string) {
		it := c.out.InterfaceTypes[ifaceName]
		if it == nil {
			return
		}
		for _, prop := range keys(set) {
			ip := it.Properties[prop]
			if ip == nil {
				c.errf("AT019", posOf(f, n), ppath+"."+prop, "property %q is not declared on interface @%s%s", prop, ifaceName, didYouMean(prop, it.PropertyOrder))
				continue
			}
			for _, otName := range keys(c.out.ObjectTypes) {
				ot := c.out.ObjectTypes[otName]
				if !implementsInterface(ot, ifaceName) {
					continue
				}
				if ot.PrimaryKey == prop {
					c.errf("AT019", posOf(f, n), ppath+"."+prop, "interface property %q is the primaryKey on implementing type %s and cannot be modified", prop, ot.APIName)
				} else if pDef := ot.Properties[prop]; pDef != nil && pDef.IsDerived() {
					c.errf("AT019", posOf(f, n), ppath+"."+prop, "interface property %q is derived/read-only on implementing type %s", prop, ot.APIName)
				}
			}
			checkWebhookRespRefs(ppath+"."+prop, set[prop])
			checkRuleRefsInExpr(ppath+"."+prop, set[prop], nil)
			c.checkActionSetTemplateTypes(posOf(f, n), ppath+"."+prop, at, ip, set[prop])
			if templateChecker != nil {
				if err := templateChecker(at, set[prop]); err != nil {
					c.errf("AT004", posOf(f, n), ppath+"."+prop, "invalid value template: %v", err)
				}
			}
		}
	}
	checkLinkEndpoint := func(ppath, exprStr, expectedOT string) {
		if rid := RuleRef(exprStr); rid != "" {
			if prevType, ok := createdRuleType[rid]; ok {
				if expectedOT != "" && prevType != expectedOT {
					c.errf("AT019", posOf(f, n), ppath,
						"{{rules.%s}} creates %s, which does not match link endpoint object type %s", rid, prevType, expectedOT)
				}
				return
			}
			checkRuleRefsInExpr(ppath, exprStr, nil)
			return
		}
		if strings.Contains(exprStr, "rules.") {
			checkRuleRefsInExpr(ppath, exprStr, nil)
		}
		if pname := paramRef(exprStr); pname != "" {
			if ap := at.Parameters[pname]; ap != nil {
				if (ap.Type.Kind == KindObjectRef || ap.Type.Kind == KindObjectRefList || ap.Type.Kind == KindObjectSet) &&
					ap.Type.ObjectType != "" && expectedOT != "" && ap.Type.ObjectType != expectedOT {
					c.errf("AT019", posOf(f, n), ppath,
						"parameter %q targets %s, which does not match link endpoint object type %s", pname, ap.Type.ObjectType, expectedOT)
				}
			}
		}
	}

	compiledRules := make([]Rule, 0, len(raws))
	for i, raw := range raws {
		rp := fmt.Sprintf("%s.rules[%d]", p, i)
		rid := strings.TrimSpace(raw.ID)
		whenExpr := strings.TrimSpace(raw.When)
		if whenExpr != "" {
			checkWebhookRespRefs(rp+".when", whenExpr)
			checkRuleRefsInExpr(rp+".when", whenExpr, nil)
			c.checkEncryptedReads(posOf(f, n), rp+".when", at, whenExpr)
			if boolCompiler != nil {
				if err := boolCompiler(at, whenExpr); err != nil {
					c.errf("AT019", posOf(f, n), rp+".when", "invalid rule when expression: %v", err)
				}
			}
		}
		set := 0
		var built Rule
		if raw.ModifyObject != nil {
			set++
			if ap := checkObjParam(rp+".modifyObject.object", raw.ModifyObject.Object); ap != nil {
				if ap.Type.Interface != "" {
					checkInterfaceSet(rp+".modifyObject.set", ap.Type.Interface, raw.ModifyObject.Set)
				} else {
					checkSet(rp+".modifyObject.set", ap.Type.ObjectType, raw.ModifyObject.Set, false)
				}
			}
			built = Rule{ID: rid, When: whenExpr, Kind: RuleModify, Object: raw.ModifyObject.Object, Set: raw.ModifyObject.Set, Pos: posOf(f, n)}
		}
		if raw.CreateObject != nil {
			set++
			checkSet(rp+".createObject.set", raw.CreateObject.ObjectType, raw.CreateObject.Set, true)
			if _, ok := c.out.ObjectTypes[raw.CreateObject.ObjectType]; !ok {
				c.errf("AT004", posOf(f, n), rp+".createObject.objectType", "unknown object type %q", raw.CreateObject.ObjectType)
			}
			built = Rule{ID: rid, When: whenExpr, Kind: RuleCreate, ObjectType: raw.CreateObject.ObjectType, Set: raw.CreateObject.Set, Pos: posOf(f, n)}
		}
		if raw.CreateOrModifyObject != nil {
			set++
			cm := raw.CreateOrModifyObject
			if _, ok := c.out.ObjectTypes[cm.ObjectType]; !ok {
				c.errf("AT004", posOf(f, n), rp+".createOrModifyObject.objectType", "unknown object type %q", cm.ObjectType)
			} else {
				mergedCreate := make(map[string]string, len(cm.Set)+len(cm.OnCreate))
				for k, v := range cm.Set {
					mergedCreate[k] = v
				}
				for k, v := range cm.OnCreate {
					mergedCreate[k] = v
				}
				checkSet(rp+".createOrModifyObject.set", cm.ObjectType, mergedCreate, true)
				if len(cm.OnModify) > 0 {
					checkSet(rp+".createOrModifyObject.onModify", cm.ObjectType, cm.OnModify, false)
				}
			}
			built = Rule{
				ID:         rid,
				When:       whenExpr,
				Kind:       RuleCreateOrModify,
				ObjectType: cm.ObjectType,
				Set:        cm.Set,
				OnCreate:   cm.OnCreate,
				OnModify:   cm.OnModify,
				Pos:        posOf(f, n),
			}
		}
		if raw.DeleteObject != nil {
			set++
			checkObjParam(rp+".deleteObject.object", raw.DeleteObject.Object)
			built = Rule{ID: rid, When: whenExpr, Kind: RuleDelete, Object: raw.DeleteObject.Object, Pos: posOf(f, n)}
		}
		if raw.AddLink != nil {
			set++
			c.checkLinkRule(f, n, rp+".addLink", at, raw.AddLink.LinkType, raw.AddLink.Set, false)
			if lt := c.out.LinkTypes[raw.AddLink.LinkType]; lt != nil {
				checkLinkEndpoint(rp+".addLink.from", raw.AddLink.From, lt.From.ObjectType)
				checkLinkEndpoint(rp+".addLink.to", raw.AddLink.To, lt.To.ObjectType)
			}
			for _, pv := range raw.AddLink.Set {
				checkWebhookRespRefs(rp+".addLink.set", pv)
				checkRuleRefsInExpr(rp+".addLink.set", pv, nil)
			}
			built = Rule{ID: rid, When: whenExpr, Kind: RuleLink, LinkType: raw.AddLink.LinkType, From: raw.AddLink.From, To: raw.AddLink.To, Set: raw.AddLink.Set, Pos: posOf(f, n)}
		}
		if raw.UpdateLink != nil {
			set++
			c.checkLinkRule(f, n, rp+".updateLink", at, raw.UpdateLink.LinkType, raw.UpdateLink.Set, true)
			if lt := c.out.LinkTypes[raw.UpdateLink.LinkType]; lt != nil {
				checkLinkEndpoint(rp+".updateLink.from", raw.UpdateLink.From, lt.From.ObjectType)
				checkLinkEndpoint(rp+".updateLink.to", raw.UpdateLink.To, lt.To.ObjectType)
			}
			for _, pv := range raw.UpdateLink.Set {
				checkWebhookRespRefs(rp+".updateLink.set", pv)
				checkRuleRefsInExpr(rp+".updateLink.set", pv, nil)
			}
			built = Rule{ID: rid, When: whenExpr, Kind: RuleUpdateLink, LinkType: raw.UpdateLink.LinkType, From: raw.UpdateLink.From, To: raw.UpdateLink.To, Set: raw.UpdateLink.Set, Pos: posOf(f, n)}
		}
		if raw.RemoveLink != nil {
			set++
			c.checkLinkRule(f, n, rp+".removeLink", at, raw.RemoveLink.LinkType, nil, false)
			if lt := c.out.LinkTypes[raw.RemoveLink.LinkType]; lt != nil {
				checkLinkEndpoint(rp+".removeLink.from", raw.RemoveLink.From, lt.From.ObjectType)
				checkLinkEndpoint(rp+".removeLink.to", raw.RemoveLink.To, lt.To.ObjectType)
			}
			built = Rule{ID: rid, When: whenExpr, Kind: RuleUnlink, LinkType: raw.RemoveLink.LinkType, From: raw.RemoveLink.From, To: raw.RemoveLink.To, Pos: posOf(f, n)}
		}
		if set != 1 {
			c.errf("AT004", posOf(f, n), rp, "each rule must contain exactly one of modifyObject, createObject, createOrModifyObject, deleteObject, addLink, updateLink, removeLink")
		} else {
			compiledRules = append(compiledRules, built)
			if rid != "" {
				seenRuleKind[rid] = built.Kind
				if built.Kind == RuleCreate || built.Kind == RuleCreateOrModify {
					createdRuleType[rid] = built.ObjectType
				}
			}
		}
	}
	at.Rules = compiledRules
}

func (c *compiler) checkLinkRule(f string, n *yaml.Node, p string, at *ActionType, linkType string, set map[string]string, requireSet bool) {
	lt, ok := c.out.LinkTypes[linkType]
	if !ok {
		c.errf("AT004", posOf(f, n), p+".linkType", "unknown link type %q%s", linkType, didYouMean(linkType, keys(c.out.LinkTypes)))
		return
	}
	if lt.IsCrossOntology() {
		c.errf("FD002", posOf(f, n), p+".linkType", "action cannot mutate read-only cross-ontology link %q targeting %q", linkType, lt.TargetOntology)
		return
	}
	if requireSet && len(set) == 0 {
		c.errf("AT004", posOf(f, n), p+".set", "updateLink must set at least one edge property")
	}
	if len(set) > 0 && lt.JoinTable == nil && lt.ViaObjectType == nil {
		c.errf("AT004", posOf(f, n), p+".set", "edge properties can only be set on joinTable or viaObjectType link types; %q uses foreignKey", linkType)
		return
	}
	if lt.ViaObjectType != nil {
		midOT := c.out.ObjectTypes[lt.ViaObjectType.ObjectType]
		if midOT == nil {
			return
		}
		for _, prop := range keys(set) {
			pDef := midOT.Properties[prop]
			if pDef == nil {
				c.errf("AT004", posOf(f, n), p+".set."+prop, "property %q not found on intermediary object type %q%s", prop, midOT.APIName, didYouMean(prop, midOT.PropertyOrder))
				continue
			}
			if pDef.IsDerived() {
				c.errf("AT004", posOf(f, n), p+".set."+prop, "cannot set derived property %s.%s", midOT.APIName, prop)
				continue
			}
			if templateChecker != nil {
				if err := templateChecker(at, set[prop]); err != nil {
					c.errf("AT004", posOf(f, n), p+".set."+prop, "invalid value template: %v", err)
				}
			}
		}
		return
	}
	for _, prop := range keys(set) {
		if lt.Properties[prop] == nil {
			c.errf("AT004", posOf(f, n), p+".set."+prop, "edge property %q not found on link type %q%s", prop, linkType, didYouMean(prop, lt.PropertyOrder))
			continue
		}
		if templateChecker != nil {
			if err := templateChecker(at, set[prop]); err != nil {
				c.errf("AT004", posOf(f, n), p+".set."+prop, "invalid value template: %v", err)
			}
		}
	}
}

func (c *compiler) checkActionApproval(f string, n *yaml.Node, p string, at *ActionType) {
	if at.Approval == nil {
		return
	}
	an := fieldNode(n, "approval")
	ap := p + ".approval"
	if an != nil {
		c.checkKeys(f, an, ap, "when", "stages")
	}
	if at.Approval.When != "" && boolCompiler != nil {
		if err := boolCompiler(at, at.Approval.When); err != nil {
			c.errf("AT012", posOf(f, an), ap+".when", "invalid approval.when expression: %v", err)
		}
	}
	c.checkEncryptedReads(posOf(f, an), ap+".when", at, at.Approval.When)
	if len(at.Approval.Stages) == 0 {
		c.errf("AT012", posOf(f, an), ap+".stages", "approval must declare at least one stage")
		return
	}
	for i := range at.Approval.Stages {
		st := &at.Approval.Stages[i]
		sp := fmt.Sprintf("%s.stages[%d]", ap, i)
		if st.Name == "" {
			c.errf("AT012", posOf(f, an), sp+".name", "approval stage name is required")
		}
		if st.Mode == "" {
			st.Mode = "ANY"
		}
		if st.Mode != "ANY" && st.Mode != "ALL" {
			c.errf("AT012", posOf(f, an), sp+".mode", "approval stage mode must be ANY or ALL; got %q", st.Mode)
		}
		if st.RequiredApprovals <= 0 {
			st.RequiredApprovals = 1
		}
		st.ApproverFromProperty = strings.TrimSpace(st.ApproverFromProperty)
		if len(st.ApproverGroups) == 0 && st.ApproverRelation == "" && st.ApproverFromProperty == "" {
			c.errf("AT012", posOf(f, an), sp, "approval stage must specify approverGroups, approverRelation, or approverFromProperty")
		}
		if st.ApproverFromProperty != "" {
			c.checkEncryptedReads(posOf(f, an), sp+".approverFromProperty", at, st.ApproverFromProperty)
			c.checkApproverFromProperty(f, an, sp+".approverFromProperty", at, st)
		}
		if st.OnTimeout == "" {
			st.OnTimeout = "EXPIRE"
		}
		if st.OnTimeout != "EXPIRE" && st.OnTimeout != "ESCALATE" {
			c.errf("AT012", posOf(f, an), sp+".onTimeout", "onTimeout must be EXPIRE or ESCALATE; got %q", st.OnTimeout)
		}
		if st.OnTimeout == "ESCALATE" && len(st.EscalateToGroups) == 0 {
			c.errf("AT012", posOf(f, an), sp+".escalateToGroups", "escalateToGroups is required when onTimeout is ESCALATE")
		}
	}
}

func (c *compiler) checkApproverFromProperty(f string, n *yaml.Node, sp string, at *ActionType, st *ApprovalStage) {
	raw := strings.TrimSpace(st.ApproverFromProperty)
	if strings.HasPrefix(raw, "{{") && strings.HasSuffix(raw, "}}") {
		raw = strings.TrimSpace(raw[2 : len(raw)-2])
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 && len(parts) != 3 {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty %q must have form <objectParam>.<property> or <objectParam>.<singleValuedFKLink>.<property>", st.ApproverFromProperty)
		return
	}
	for _, seg := range parts {
		if strings.TrimSpace(seg) == "" {
			c.errf("AT012", posOf(f, n), sp, "approverFromProperty %q contains an empty path segment", st.ApproverFromProperty)
			return
		}
	}
	paramName := strings.TrimSpace(parts[0])
	param, ok := at.Parameters[paramName]
	if !ok {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty references unknown parameter %q%s", paramName, didYouMean(paramName, at.ParamOrder))
		return
	}
	if param.Type.Kind != KindObjectRef {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty parameter %q must be an objectRef, got %s", paramName, param.Type.Kind)
		return
	}

	isApproverType := func(t TypeRef) bool {
		return t.Base == TString || (t.Base == TArray && t.Elem != nil && t.Elem.Base == TString)
	}

	if len(parts) == 2 {
		propName := strings.TrimSpace(parts[1])
		if param.Type.Interface != "" {
			it := c.out.InterfaceTypes[param.Type.Interface]
			if it == nil {
				return
			}
			p := it.Properties[propName]
			if p == nil {
				c.errf("AT012", posOf(f, n), sp, "approverFromProperty references unknown property %q on interface @%s", propName, it.APIName)
				return
			}
			if !isApproverType(p.Type) {
				c.errf("AT012", posOf(f, n), sp, "approverFromProperty property %s.%s must be string or array<string>, got %s", it.APIName, propName, p.Type)
				return
			}
		} else {
			ot := c.out.ObjectTypes[param.Type.ObjectType]
			if ot == nil {
				return
			}
			p := ot.Properties[propName]
			if p == nil {
				c.errf("AT012", posOf(f, n), sp, "approverFromProperty references unknown property %q on %s%s", propName, ot.APIName, didYouMean(propName, ot.PropertyOrder))
				return
			}
			if !isApproverType(p.Type) {
				c.errf("AT012", posOf(f, n), sp, "approverFromProperty property %s.%s must be string or array<string>, got %s", ot.APIName, propName, p.Type)
				return
			}
		}
		st.ApproverFromProperty = paramName + "." + propName
		return
	}

	// 3-segment form: <objectParam>.<singleValuedFKNav>.<property>
	navName := strings.TrimSpace(parts[1])
	propName := strings.TrimSpace(parts[2])
	if param.Type.Interface != "" {
		c.errf("AT012", posOf(f, n), sp, "1-hop approverFromProperty %q requires a concrete objectRef parameter (not interface @%s)", st.ApproverFromProperty, param.Type.Interface)
		return
	}
	ot := c.out.ObjectTypes[param.Type.ObjectType]
	if ot == nil {
		return
	}
	nav, ok := c.out.Navigate(ot.APIName, navName)
	if !ok {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty references unknown link navigation %q on %s", navName, ot.APIName)
		return
	}
	if nav.TargetOntology != "" {
		c.errf("FD002", posOf(f, n), sp, "approverFromProperty cannot traverse cross-ontology link %s.%s targeting %q", ot.APIName, navName, nav.TargetOntology)
		return
	}
	if nav.Many || nav.Link == nil || nav.Link.ForeignKey == nil {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty navigation %s.%s must be a single-valued foreign-key link", ot.APIName, navName)
		return
	}
	targetOT := c.out.ObjectTypes[nav.Target]
	if targetOT == nil {
		return
	}
	p := targetOT.Properties[propName]
	if p == nil {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty references unknown property %q on linked %s%s", propName, targetOT.APIName, didYouMean(propName, targetOT.PropertyOrder))
		return
	}
	if !isApproverType(p.Type) {
		c.errf("AT012", posOf(f, n), sp, "approverFromProperty property %s.%s must be string or array<string>, got %s", targetOT.APIName, propName, p.Type)
		return
	}
	st.ApproverFromProperty = paramName + "." + navName + "." + propName
}

func (c *compiler) compileSideEffects(f string, n *yaml.Node, p string, at *ActionType, raws []map[string]any) {
	writeback := 0
	preCommit := 0
	for i, raw := range raws {
		sp := fmt.Sprintf("%s.sideEffects[%d]", p, i)
		se := SideEffect{Pos: posOf(f, n)}
		if wh, ok := raw["webhook"]; ok {
			name, _ := wh.(string)
			se.Webhook = name
			modeStr, hasMode := raw["mode"].(string)
			wmStr, hasWM := raw["webhookMode"].(string)
			if hasMode && hasWM && modeStr != "" && wmStr != "" && modeStr != wmStr {
				c.errf("AT018", posOf(f, n), sp+".webhookMode", "sideEffect specifies conflicting mode %q and webhookMode %q", modeStr, wmStr)
			}
			mode := WebhookSideEffect
			if wmStr != "" {
				mode = WebhookMode(wmStr)
			} else if modeStr != "" {
				mode = WebhookMode(modeStr)
			}
			se.WebhookMode = mode
			if mode != WebhookWriteback && mode != WebhookSideEffect && mode != WebhookPreCommit {
				c.errf("AT004", posOf(f, n), sp+".mode", "webhook mode must be WRITEBACK, SIDE_EFFECT, or PRE_COMMIT; got %q", mode)
			}
			if mode == WebhookWriteback {
				writeback++
			}
			if mode == WebhookPreCommit {
				preCommit++
			}
			if rawTimeout, ok := raw["timeoutMs"]; ok && rawTimeout != nil {
				if mode != WebhookPreCommit {
					c.errf("AT018", posOf(f, n), sp+".timeoutMs", "timeoutMs is only supported on PRE_COMMIT webhook sideEffects")
				} else {
					var tv int
					switch v := rawTimeout.(type) {
					case int:
						tv = v
					case int64:
						tv = int(v)
					case float64:
						tv = int(v)
					default:
						c.errf("AT018", posOf(f, n), sp+".timeoutMs", "timeoutMs must be an integer between %d and %d", MinPreCommitTimeoutMs, MaxPreCommitTimeoutMs)
					}
					if tv < MinPreCommitTimeoutMs || tv > MaxPreCommitTimeoutMs {
						c.errf("AT018", posOf(f, n), sp+".timeoutMs", "PRE_COMMIT timeoutMs must be between %d and %d (got %d)", MinPreCommitTimeoutMs, MaxPreCommitTimeoutMs, tv)
					}
					se.TimeoutMs = tv
				}
			}
			if rawMap, ok := raw["responseMapping"]; ok && rawMap != nil {
				if mode != WebhookPreCommit {
					c.errf("AT018", posOf(f, n), sp+".responseMapping", "responseMapping is only supported on PRE_COMMIT webhook sideEffects")
				} else if rm, isMap := rawMap.(map[string]any); !isMap {
					c.errf("AT018", posOf(f, n), sp+".responseMapping", "responseMapping must be a map of variable names to JSONPath strings")
				} else {
					se.ResponseMapping = make(map[string]string, len(rm))
					for _, k := range keysAny(rm) {
						if !reMemberName.MatchString(k) {
							c.errf("AT018", posOf(f, n), sp+".responseMapping."+k, "responseMapping key %q must match %s", k, reMemberName)
							continue
						}
						pathStr, isStr := rm[k].(string)
						pathStr = strings.TrimSpace(pathStr)
						if !isStr || pathStr == "" || !rePreCommitJSONPth.MatchString(pathStr) {
							c.errf("AT018", posOf(f, n), sp+".responseMapping."+k, "responseMapping path %q must be a deterministic JSONPath starting with '$' (e.g. $.data.orderId)", pathStr)
							continue
						}
						se.ResponseMapping[k] = pathStr
					}
				}
			}
			if rawMock, ok := raw["sandboxMockResponse"]; ok && rawMock != nil {
				if mode != WebhookPreCommit {
					c.errf("AT018", posOf(f, n), sp+".sandboxMockResponse", "sandboxMockResponse is only supported on PRE_COMMIT webhook sideEffects")
				} else if m, isMap := rawMock.(map[string]any); !isMap {
					c.errf("AT018", posOf(f, n), sp+".sandboxMockResponse", "sandboxMockResponse must be an object map")
				} else {
					se.SandboxMockResponse = m
				}
			}
			whDef, exists := c.out.Webhooks[name]
			if !exists {
				c.errf("AT007", posOf(f, n), sp+".webhook", "webhook %q is not defined%s", name, didYouMean(name, keys(c.out.Webhooks)))
			} else {
				c.validateActionWebhookTemplates(posOf(f, n), sp, at, whDef)
			}
		} else if to, ok := raw["notifyTo"]; ok {
			se.NotifyTo, _ = to.(string)
			if tpl, ok := raw["template"].(string); ok {
				se.Template = tpl
			}
			if d, ok := raw["data"]; ok && d != nil {
				m, isMap := d.(map[string]any)
				if !isMap {
					c.errf("AT004", posOf(f, n), sp+".data", "data must be a map of names to values or templates")
				} else {
					se.Data = m
					for _, s := range bodyStrings(m) {
						if openN, closeN := countTemplates(s); openN != closeN {
							c.errf("AT004", posOf(f, n), sp+".data", "unbalanced template braces in %q", s)
						}
					}
				}
			}
		} else {
			c.errf("AT004", posOf(f, n), sp, "side effect must have either a webhook or notifyTo")
		}
		at.SideEffects = append(at.SideEffects, se)
	}
	if writeback > 1 {
		c.errf("AT008", posOf(f, n), p+".sideEffects", "an action type may have at most one WRITEBACK webhook, found %d", writeback)
	}
	if preCommit > 1 {
		c.errf("AT018", posOf(f, n), p+".sideEffects", "an action type may have at most one PRE_COMMIT webhook, found %d", preCommit)
	}
}

func collectAllBodyStrings(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case map[string]any:
		var out []string
		for _, k := range keysAny(x) {
			out = append(out, collectAllBodyStrings(x[k])...)
		}
		return out
	case []any:
		var out []string
		for _, item := range x {
			out = append(out, collectAllBodyStrings(item)...)
		}
		return out
	default:
		return nil
	}
}

// validateActionWebhookTemplates checks that every {{...}} template inside a webhook's URL or body
// references declared parameters and properties of at (AT018) and never reads Cipher-encrypted columns.
func (c *compiler) validateActionWebhookTemplates(pos SourcePos, sp string, at *ActionType, wh *Webhook) {
	if wh == nil {
		return
	}
	templates := append([]string{wh.URL}, collectAllBodyStrings(wh.Body)...)
	if wh.Compensate != nil {
		templates = append(templates, wh.Compensate.URL)
		templates = append(templates, collectAllBodyStrings(wh.Compensate.Body)...)
	}
	builtins := map[string]bool{
		"user": true, "now": true, "uuid": true, "convertUnit": true,
		"true": true, "false": true, "null": true,
	}
	for _, raw := range templates {
		if !strings.Contains(raw, "{{") {
			continue
		}
		if openN, closeN := countTemplates(raw); openN != closeN {
			c.errf("AT018", pos, sp+".webhook", "webhook %q has unbalanced template braces in %q", wh.Name, raw)
			continue
		}
		c.checkEncryptedReads(pos, sp+".webhook", at, normalizeParamsPrefixInTemplate(raw))
		for _, m := range reActionMustacheToken.FindAllStringSubmatch(raw, -1) {
			inner := strings.TrimSpace(m[1])
			if inner == "" {
				continue
			}
			// Check simple identifier or dotted selector chain rooted at params.* or an action parameter.
			norm := strings.TrimPrefix(inner, "params.")
			if strings.HasPrefix(inner, "params.") {
				parts := strings.Split(norm, ".")
				pname := strings.TrimSpace(parts[0])
				ap := at.Parameters[pname]
				if ap == nil {
					c.errf("AT018", pos, sp+".webhook", "webhook %q template %q references unknown action parameter %q%s", wh.Name, m[0], pname, didYouMean(pname, at.ParamOrder))
					continue
				}
				if len(parts) >= 2 && ap.Type.Kind == KindObjectRef {
					propName := strings.TrimSpace(parts[1])
					if propName != "pk" && ap.Type.ObjectType != "" {
						if ot := c.out.ObjectTypes[ap.Type.ObjectType]; ot != nil {
							if ot.Properties[propName] == nil {
								if _, isNav := c.out.Navigate(ot.APIName, propName); !isNav {
									c.errf("AT018", pos, sp+".webhook", "webhook %q template %q references unknown property %q on %s", wh.Name, m[0], propName, ot.APIName)
								}
							}
						}
					}
				}
				continue
			}
			if parsed := reActionParamPath.FindStringSubmatch(inner); parsed != nil {
				root, propName := parsed[1], parsed[2]
				if builtins[root] {
					continue
				}
				ap := at.Parameters[root]
				if ap == nil {
					c.errf("AT018", pos, sp+".webhook", "webhook %q template %q references unknown action parameter %q%s", wh.Name, m[0], root, didYouMean(root, at.ParamOrder))
					continue
				}
				if propName != "" && propName != "pk" && ap.Type.Kind == KindObjectRef && ap.Type.ObjectType != "" {
					if ot := c.out.ObjectTypes[ap.Type.ObjectType]; ot != nil && ot.Properties[propName] == nil {
						if _, isNav := c.out.Navigate(ot.APIName, propName); !isNav {
							c.errf("AT018", pos, sp+".webhook", "webhook %q template %q references unknown property %q on %s", wh.Name, m[0], propName, ot.APIName)
						}
					}
				}
			}
		}
		if templateChecker != nil {
			if err := templateChecker(at, raw); err != nil {
				c.errf("AT018", pos, sp+".webhook", "webhook %q template %q is invalid for action %q: %v", wh.Name, raw, at.APIName, err)
			}
		}
	}
}

// ---------- webhooks ----------

func isValidSecretRef(ref string) bool {
	ref = strings.TrimSpace(ref)
	return strings.HasPrefix(ref, "vault://") || strings.HasPrefix(ref, "env://")
}

// checkTLSSpec enforces rule WH003 on Connector and Webhook TLS blocks.
func (c *compiler) checkTLSSpec(pos SourcePos, path string, tlsSpec *TLSSpec) {
	if tlsSpec == nil {
		return
	}
	caRef := strings.TrimSpace(tlsSpec.CACertSecretRef)
	certRef := strings.TrimSpace(tlsSpec.ClientCertSecretRef)
	keyRef := strings.TrimSpace(tlsSpec.ClientKeySecretRef)
	if caRef != "" && !isValidSecretRef(caRef) {
		c.errf("WH003", pos, path+".caCertSecretRef", "tls.caCertSecretRef must start with vault:// or env://; got %q", tlsSpec.CACertSecretRef)
	}
	if (certRef == "") != (keyRef == "") {
		c.errf("WH003", pos, path, "tls.clientCertSecretRef and tls.clientKeySecretRef must be provided together as a pair")
	}
	if certRef != "" && !isValidSecretRef(certRef) {
		c.errf("WH003", pos, path+".clientCertSecretRef", "tls.clientCertSecretRef must start with vault:// or env://; got %q", tlsSpec.ClientCertSecretRef)
	}
	if keyRef != "" && !isValidSecretRef(keyRef) {
		c.errf("WH003", pos, path+".clientKeySecretRef", "tls.clientKeySecretRef must start with vault:// or env://; got %q", tlsSpec.ClientKeySecretRef)
	}
}

func (c *compiler) compileWebhook(l located[Webhook]) {
	w, f, n := l.v, l.file, l.node
	p := "webhooks." + w.Name
	if w.Name == "" {
		c.errf("G005", posOf(f, n), p, "webhook name is required")
		return
	}
	if prev, ok := c.out.Webhooks[w.Name]; ok {
		c.errf("G002", posOf(f, n), p, "duplicate webhook %q (first defined at %s)", w.Name, prev.Pos)
		return
	}
	if w.TimeoutMs == 0 {
		w.TimeoutMs = 5000
	}
	if w.Retry.Max == 0 {
		w.Retry = WebhookRetry{Max: 3, Backoff: "exponential"}
	}
	// Normalize top-level webhook.oauth2 into auth.oauth2 (with auth.type="oauth2") for runtime parity.
	if w.OAuth2 != nil && w.Auth.OAuth2 == nil {
		w.Auth.OAuth2 = w.OAuth2
	}
	if w.Auth.OAuth2 != nil && (w.Auth.Type == "" || w.Auth.Type == "none") {
		w.Auth.Type = "oauth2"
	}
	w.Pos = posOf(f, n)
	wp := &w
	c.out.Webhooks[w.Name] = wp

	// WH003: unified mTLS and inline RFC 6749 OAuth2 validation.
	if w.TLS != nil {
		c.checkTLSSpec(posOf(f, n), p+".tls", w.TLS)
	}
	if w.Auth.Type == "oauth2" || w.Auth.OAuth2 != nil {
		oa := w.Auth.OAuth2
		if oa == nil {
			c.errf("WH003", posOf(f, n), p+".oauth2", "webhook auth type oauth2 requires an oauth2 configuration block (tokenUrl, clientId, clientSecretRef)")
		} else {
			if strings.TrimSpace(oa.TokenURL) == "" {
				c.errf("WH003", posOf(f, n), p+".oauth2.tokenUrl", "webhook oauth2.tokenUrl is required")
			}
			if strings.TrimSpace(oa.ClientID) == "" {
				c.errf("WH003", posOf(f, n), p+".oauth2.clientId", "webhook oauth2.clientId is required")
			}
			if !isValidSecretRef(oa.ClientSecretRef) {
				c.errf("WH003", posOf(f, n), p+".oauth2.clientSecretRef", "webhook oauth2.clientSecretRef must start with vault:// or env://; got %q", oa.ClientSecretRef)
			}
		}
	} else if w.Auth.Type != "" && w.Auth.Type != "none" {
		// WH002: secretRef must use vault:// or env://
		if sr := w.Auth.SecretRef; !isValidSecretRef(sr) {
			c.errf("WH002", posOf(f, n), p+".auth.secretRef", "auth.secretRef must start with vault:// or env://; got %q", sr)
		}
	}
	// WH001: URL/body templates may only reference parameters of actions, which we cannot
	// bind to a single action here; we instead validate that templates are syntactically closed.
	for _, s := range append([]string{w.URL}, bodyStrings(w.Body)...) {
		if openN, closeN := countTemplates(s); openN != closeN {
			c.errf("WH001", posOf(f, n), p, "unbalanced template braces in %q", s)
		}
	}
}

func bodyStrings(m map[string]any) []string {
	var out []string
	for _, k := range keysAny(m) {
		if s, ok := m[k].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func keysAny(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func countTemplates(s string) (open, close int) {
	return countSub(s, "{{"), countSub(s, "}}")
}

func countSub(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
			i += len(sub) - 1
		}
	}
	return n
}

// ---------- migrations ----------

func (c *compiler) compileMigration(l located[Migration], i int) {
	m := l.v
	m.Pos = posOf(l.file, l.node)
	p := fmt.Sprintf("migrations[%d]", i)
	if fieldNode(l.node, "renameObjectType") != nil {
		c.checkKeys(l.file, l.node, p, "id", "renameObjectType")
		c.checkKeys(l.file, fieldNode(l.node, "renameObjectType"), p+".renameObjectType", "from", "to")
	} else {
		c.checkKeys(l.file, l.node, p, "type", "id", "objectType", "from", "to", "property", "default", "expr", "timezone")
	}
	c.out.Migrations = append(c.out.Migrations, m)
	if code, msg := c.migrationProblemWithCode(m); msg != "" {
		c.errf(code, m.Pos, p, "%s", msg)
		return
	}
	for _, prev := range c.out.Migrations[:len(c.out.Migrations)-1] {
		if prev.Key() == m.Key() {
			c.errf("MG001", m.Pos, p, "duplicate migration %s (first declared at %s); give one of them a distinct id", m.Key(), prev.Pos)
			return
		}
	}
	if m.Type == MigRenameObjectType {
		for _, prev := range c.out.Migrations[:len(c.out.Migrations)-1] {
			if prev.Type != MigRenameObjectType {
				continue
			}
			switch {
			case prev.From == m.From:
				c.errf("MG005", m.Pos, p, "renameObjectType: duplicate source object type %q (already renamed at %s)", m.From, prev.Pos)
				return
			case prev.To == m.To:
				c.errf("MG005", m.Pos, p, "renameObjectType: duplicate target object type %q (already targeted at %s)", m.To, prev.Pos)
				return
			case prev.To == m.From || prev.From == m.To:
				c.errf("MG005", m.Pos, p, "renameObjectType: chained or cyclic rename involving %q -> %q conflicts with %q -> %q (%s)", m.From, m.To, prev.From, prev.To, prev.Pos)
				return
			}
		}
		if ot := c.out.ObjectTypes[m.To]; ot != nil {
			if !slices.Contains(ot.PreviousAPINames, m.From) {
				ot.PreviousAPINames = append(ot.PreviousAPINames, m.From)
			}
		}
		return
	}
	if m.Type == MigRenameProperty {
		ot := c.out.ObjectTypes[m.ObjectType]
		if np := ot.Properties[m.To]; ot.Datasource != nil && np.Column != "" && np.Column != ToSnake(m.From) {
			c.warnf("MG003", m.Pos, p, "after the rename %s.%s is read from source column %q instead of %q; "+
				"if the source table did not change, add datasource.columnMapping: { %s: %s }",
				m.ObjectType, m.To, np.Column, ToSnake(m.From), m.To, ToSnake(m.From))
		}
	}
}

func (c *compiler) migrationProblemWithCode(m Migration) (string, string) {
	if m.Type == MigTransformProperty {
		if msg := c.transformMigrationProblem(m); msg != "" {
			return "MG004", msg
		}
		return "", ""
	}
	if m.Type == MigRenameObjectType {
		if msg := c.renameObjectTypeProblem(m); msg != "" {
			return "MG005", msg
		}
		return "", ""
	}
	if msg := c.migrationProblem(m); msg != "" {
		return "MG001", msg
	}
	return "", ""
}

func (c *compiler) renameObjectTypeProblem(m Migration) string {
	if m.ObjectType != "" && m.ObjectType != m.To {
		return fmt.Sprintf("renameObjectType: objectType %q conflicts with to %q (omit objectType and set from/to)", m.ObjectType, m.To)
	}
	if m.Property != "" || m.Default != nil || m.Expr != "" {
		return "renameObjectType accepts only from, to, and optional id"
	}
	if m.From == "" || m.To == "" {
		return "renameObjectType requires non-empty from and to object type names"
	}
	if !reTypeName.MatchString(m.From) {
		return fmt.Sprintf("renameObjectType: from %q must match %s", m.From, reTypeName)
	}
	if !reTypeName.MatchString(m.To) {
		return fmt.Sprintf("renameObjectType: to %q must match %s", m.To, reTypeName)
	}
	if m.From == m.To {
		return fmt.Sprintf("renameObjectType: from and to are identical (%q)", m.From)
	}
	if c.out.ObjectTypes[m.From] != nil {
		return fmt.Sprintf("renameObjectType: old object type %q is still defined; remove %q and define %q instead", m.From, m.From, m.To)
	}
	ot := c.out.ObjectTypes[m.To]
	if ot == nil {
		return fmt.Sprintf("renameObjectType: target object type %q is not defined%s", m.To, didYouMean(m.To, keys(c.out.ObjectTypes)))
	}
	if !ot.HasMaterializedTable() {
		return fmt.Sprintf("renameObjectType: target object type %q must be a materialized object type (virtual types cannot be renamed with renameObjectType)", m.To)
	}
	return ""
}

func (c *compiler) transformMigrationProblem(m Migration) string {
	if m.ObjectType == "" {
		return "transformProperty: objectType is required"
	}
	ot := c.out.ObjectTypes[m.ObjectType]
	if ot == nil {
		return fmt.Sprintf("transformProperty: object type %q is not defined%s", m.ObjectType, didYouMean(m.ObjectType, keys(c.out.ObjectTypes)))
	}
	if ot.IsVirtual() || ot.IsVirtualTable() {
		return fmt.Sprintf("transformProperty: object type %q is virtual and cannot run persisted backfill migrations", m.ObjectType)
	}
	if m.Property == "" {
		return "transformProperty needs property"
	}
	prop := ot.Properties[m.Property]
	switch {
	case prop == nil:
		return fmt.Sprintf("transformProperty: %s has no property %q%s", m.ObjectType, m.Property, didYouMean(m.Property, ot.PropertyOrder))
	case m.Property == ot.PrimaryKey:
		return fmt.Sprintf("transformProperty: %s.%s cannot target primaryKey", m.ObjectType, m.Property)
	case prop.IsDerived():
		return fmt.Sprintf("transformProperty: %s.%s cannot target a derived property", m.ObjectType, m.Property)
	case prop.Cipher != nil:
		return fmt.Sprintf("transformProperty: %s.%s cannot target a Cipher-encrypted property", m.ObjectType, m.Property)
	case prop.Type.Base == TVector:
		return fmt.Sprintf("transformProperty: %s.%s cannot target a vector property", m.ObjectType, m.Property)
	}
	if strings.TrimSpace(m.Expr) == "" {
		return "transformProperty needs expr (sandboxed CEL expression over object.* persisted properties)"
	}
	if transformExprChecker != nil {
		if err := transformExprChecker(ot, m.Expr); err != nil {
			return fmt.Sprintf("transformProperty: %v", err)
		}
	}
	return ""
}

// migrationProblem checks a migration against the version being compiled (MG001). Whether it
// matches the change from the active version is checked at publish time by PlanMigrations.
func (c *compiler) migrationProblem(m Migration) string {
	if m.ObjectType == "" {
		return "objectType is required"
	}
	ot := c.out.ObjectTypes[m.ObjectType]
	needType := func() string {
		if ot == nil {
			return fmt.Sprintf("object type %q is not defined%s", m.ObjectType, didYouMean(m.ObjectType, keys(c.out.ObjectTypes)))
		}
		return ""
	}
	switch m.Type {
	case MigRenameProperty:
		if msg := needType(); msg != "" {
			return msg
		}
		switch {
		case m.From == "" || m.To == "":
			return "renameProperty needs from and to"
		case m.From == m.To:
			return "renameProperty: from and to are the same"
		case ot.Properties[m.To] == nil:
			return fmt.Sprintf("renameProperty: %s has no property %q%s", m.ObjectType, m.To, didYouMean(m.To, ot.PropertyOrder))
		case ot.Properties[m.From] != nil:
			return fmt.Sprintf("renameProperty: %s still declares %q; remove it from the object type", m.ObjectType, m.From)
		case m.To == ot.PrimaryKey:
			return "renameProperty cannot rename the primary key"
		}
	case MigDropProperty:
		if msg := needType(); msg != "" {
			return msg
		}
		if m.Property == "" {
			return "dropProperty needs property"
		}
		if ot.Properties[m.Property] != nil {
			return fmt.Sprintf("dropProperty: %s still declares %q", m.ObjectType, m.Property)
		}
	case MigCastProperty, MigBackfill:
		if msg := needType(); msg != "" {
			return msg
		}
		if m.Property == "" {
			return fmt.Sprintf("%s needs property", m.Type)
		}
		prop := ot.Properties[m.Property]
		if prop == nil {
			return fmt.Sprintf("%s: %s has no property %q%s", m.Type, m.ObjectType, m.Property, didYouMean(m.Property, ot.PropertyOrder))
		}
		if prop.Type.Base == TVector {
			return fmt.Sprintf("%s: vector properties are not stored in PostgreSQL", m.Type)
		}
		if m.Type == MigCastProperty && strings.TrimSpace(m.Timezone) != "" {
			if _, err := time.LoadLocation(strings.TrimSpace(m.Timezone)); err != nil {
				return fmt.Sprintf("castProperty: invalid IANA timezone %q: %v", m.Timezone, err)
			}
		}
		if m.Type == MigBackfill {
			if m.Default == nil {
				return "backfill needs default (the value written to existing objects)"
			}
			if !literalFits(prop.Type.Base, m.Default) {
				return fmt.Sprintf("backfill: default %v is not a valid %s", m.Default, prop.Type)
			}
		}
	case MigDropObjectType:
		if ot != nil {
			return fmt.Sprintf("dropObjectType: %s is still defined", m.ObjectType)
		}
	case MigDropAllEdits:
		if msg := needType(); msg != "" {
			return msg
		}
		if ot.Datasource == nil {
			return fmt.Sprintf("dropAllEdits: %s has no datasource, so every object would be deleted", m.ObjectType)
		}
	case MigRenameObjectType:
		return c.renameObjectTypeProblem(m)
	default:
		return fmt.Sprintf("unknown migration type %q (one of renameProperty, dropProperty, castProperty, backfill, transformProperty, dropObjectType, renameObjectType, dropAllEdits)", m.Type)
	}
	return ""
}

// literalFits reports whether a YAML literal can be stored in a property of type base.
func literalFits(base BaseType, v any) bool {
	switch base {
	case TString, TUUID, TAttachment, TDate, TTimestamp:
		_, ok := v.(string)
		return ok
	case TInteger, TLong:
		switch v.(type) {
		case int, int64:
			return true
		}
		if f, ok := v.(float64); ok {
			return f == float64(int64(f))
		}
		return false
	case TDouble, TDecimal:
		switch v.(type) {
		case int, int64, float64:
			return true
		}
		_, ok := v.(string)
		return ok && base == TDecimal
	case TBoolean:
		_, ok := v.(bool)
		return ok
	}
	return true // JSON-typed properties (geopoint, array, struct) accept any literal
}
