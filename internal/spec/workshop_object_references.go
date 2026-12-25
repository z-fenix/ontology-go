package spec

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Primary keys are unique within one object type only: a factory and a warehouse may both be "100".
// Every place that hands an object to an action parameter or to a variable of another app must
// accept its type, and for a variable bound to an interface every type it can hold.

var reWorkshopWholeToken = regexp.MustCompile(`^\{\{([^{}]+)\}\}$`)

// workshopObjectTypeOnlyWidgets read titles, columns and formats from one object type, so they
// cannot show an interface variable. tree_table has its own check (VW013).
var workshopObjectTypeOnlyWidgets = map[string]bool{
	"map":             true,
	"semantic_search": true,
	"kanban_board":    true,
	"gantt_timeline":  true,
	"editable_grid":   true,
	"object_list":     true,
	"pivot_table":     true,
	"custom":          true,
}

// workshopObjectSource says which objects a binding can stand for: one object type or an interface.
type workshopObjectSource struct {
	ot    *ObjectType
	it    *InterfaceType
	label string // how diagnostics name it, e.g. `variable "selectedNode"`
}

func (c *compiler) workshopVariableSource(v WorkshopVariable, label string) workshopObjectSource {
	src := workshopObjectSource{label: label}
	if v.InterfaceType != "" {
		src.it = c.out.InterfaceTypes[v.InterfaceType]
	} else {
		src.ot = c.out.ObjectTypes[v.ObjectType]
	}
	return src
}

// workshopLayerSources returns what `row` is on a click in layer.
func (c *compiler) workshopLayerSources(layer WorkshopMapLayer, vars map[string]WorkshopVariable, label string) []workshopObjectSource {
	v, ok := vars[strings.TrimSpace(layer.InputVariable)]
	if !ok || v.Kind != "objectSet" {
		return nil
	}
	return []workshopObjectSource{c.workshopVariableSource(v, label)}
}

func workshopLayerOwner(layer WorkshopMapLayer, w WorkshopWidget) string {
	return fmt.Sprintf("layer %q in widget %q", layer.ID, w.ID)
}

// workshopRowSources returns what `row` can be in the events and row actions of w. The rows come
// from the bound variable, also when the widget names an objectType of its own; only tree_table
// and semantic_search query that type instead. Map layers with click events of their own do not
// run those of the widget.
func (c *compiler) workshopRowSources(w WorkshopWidget, vars map[string]WorkshopVariable) []workshopObjectSource {
	var out []workshopObjectSource
	if w.Kind == "spatial_map" {
		for _, layer := range w.Layers {
			if !layer.hasOwnClickEvents() {
				out = append(out, c.workshopLayerSources(layer, vars, fmt.Sprintf("layer %q", layer.ID))...)
			}
		}
		return out
	}
	v, ok := vars[w.InputVariable]
	bound := ok && v.Kind == "objectSet"
	if w.ObjectType != "" && (!bound || w.Kind == "tree_table" || w.Kind == "semantic_search") {
		return []workshopObjectSource{{ot: c.out.ObjectTypes[w.ObjectType], label: "the row"}}
	}
	if bound {
		out = append(out, c.workshopVariableSource(v, fmt.Sprintf("variable %q", v.Name)))
	}
	return out
}

// parseWorkshopBinding splits a binding such as "{{vars.node.pk}}", "node" or "row.pk" into the
// variable (or "row") and the property. ok is false for literals and texts with several tokens.
func parseWorkshopBinding(expr string) (head, path string, ok bool) {
	expr = strings.TrimSpace(expr)
	if m := reWorkshopWholeToken.FindStringSubmatch(expr); m != nil {
		expr = strings.TrimSpace(m[1])
	}
	m := reWorkshopSafeExpr.FindStringSubmatch(expr)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// workshopBindingSources returns the objects that head stands for: the rows of the widget or one
// selectedObject variable.
func (c *compiler) workshopBindingSources(head string, rows []workshopObjectSource, vars map[string]WorkshopVariable) []workshopObjectSource {
	if head == "row" {
		return rows
	}
	if v, ok := vars[head]; ok && v.Kind == "selectedObject" {
		return []workshopObjectSource{c.workshopVariableSource(v, fmt.Sprintf("variable %q", v.Name))}
	}
	return nil
}

// workshopTargetAccepts reports whether target takes every object of src that is identified by path.
// A property other than the key is a plain value, often a foreign key. For an interface it is the
// object itself again where it is the primary key of an implementing type. Types that share keys on
// purpose can bind that property, so for one object type it stays a plain value.
func (c *compiler) workshopTargetAccepts(target ParamType, src workshopObjectSource, path string) bool {
	isObject := path == "" || path == "pk"
	switch {
	case src.it != nil && isObject:
		return actionParamMatchesInterfaceType(target, src.it)
	case src.it != nil:
		for _, ot := range c.out.ObjectTypes {
			if ot.PrimaryKey == path && ot.ImplementsInterface(src.it.APIName) && !actionParamMatchesObjectType(target, ot) {
				return false
			}
		}
		return true
	default: // actionParamMatchesObjectType accepts an unknown type, which has its own diagnostic
		return !isObject || actionParamMatchesObjectType(target, src.ot)
	}
}

func workshopReferenceTarget(target ParamType) string {
	if target.Interface != "" {
		return "@" + target.Interface
	}
	return target.ObjectType
}

// describe names the type of the source, for diagnostics.
func (src workshopObjectSource) describe() string {
	if src.it != nil {
		return "interface @" + src.it.APIName
	}
	return "objectType " + src.ot.APIName
}

// checkWorkshopActionObjects requires the object parameters of an action to accept the object
// bound to them. owner names the widget, and the button when there is one. code is reported for an
// object of one type; an interface variable reports VW015.
func (c *compiler) checkWorkshopActionObjects(
	f string,
	n *yaml.Node,
	field string,
	p string,
	code string,
	owner string,
	at *ActionType,
	bindings map[string]string,
	rows []workshopObjectSource,
	vars map[string]WorkshopVariable,
) {
	for _, paramName := range keys(bindings) {
		param := at.Parameters[paramName]
		if param == nil || param.Type.Kind != KindObjectRef {
			continue
		}
		head, path, ok := parseWorkshopBinding(bindings[paramName])
		if !ok {
			continue
		}
		for _, src := range c.workshopBindingSources(head, rows, vars) {
			if c.workshopTargetAccepts(param.Type, src, path) {
				continue
			}
			errCode, hint := code, "use an action that accepts this objectType"
			if src.it != nil {
				errCode, hint = "VW015", "use an action that accepts this interface or one of its ancestors"
			}
			c.errf(errCode, fieldPos(f, n, field), p+".paramBindings."+paramName,
				"%s: parameter %q of actionType %s accepts only %s, but %s is bound to %s; %s",
				owner, paramName, at.APIName, workshopReferenceTarget(param.Type), src.label, src.describe(), hint)
		}
	}
}

// checkWorkshopBoardAction checks the action that a board, timeline or grid runs on an edited row.
// Without an objectParam the console takes the first object parameter that accepts the row.
func (c *compiler) checkWorkshopBoardAction(f string, n *yaml.Node, field, wp string, w WorkshopWidget, at *ActionType, rows []workshopObjectSource) {
	runs := w.Kind == "kanban_board" || w.Kind == "editable_grid" || (w.Kind == "gantt_timeline" && w.Editable)
	if !runs || len(rows) != 1 || rows[0].ot == nil {
		return
	}
	ot := rows[0].ot
	if w.ObjectParam != "" {
		param := at.Parameters[w.ObjectParam]
		if param != nil && param.Type.Kind == KindObjectRef && !actionParamMatchesObjectType(param.Type, ot) {
			c.errf("VW003", fieldPos(f, n, field), wp+".objectParam",
				"widget %q: objectParam %q of actionType %s accepts only %s, but %s is bound to objectType %s; use an action that accepts this objectType",
				w.ID, w.ObjectParam, at.APIName, workshopReferenceTarget(param.Type), rows[0].label, ot.APIName)
		}
		return
	}
	objectParams := 0
	for _, param := range at.Parameters {
		if param.Type.Kind != KindObjectRef {
			continue
		}
		if actionParamMatchesObjectType(param.Type, ot) {
			return
		}
		objectParams++
	}
	if objectParams > 0 {
		c.errf("VW003", fieldPos(f, n, field), wp+".actionType",
			"widget %q: no object parameter of actionType %s accepts objectType %s, to which %s is bound",
			w.ID, at.APIName, ot.APIName, rows[0].label)
	}
}

// checkWorkshopNavigationObject requires a selectedObject variable of the target app to accept the
// object bound to it: the same object type, or for an interface the same interface, a sub-interface
// or an implementing object type.
func (c *compiler) checkWorkshopNavigationObject(
	f string,
	n *yaml.Node,
	field string,
	p string,
	owner string,
	targetApp string,
	tv WorkshopVariable,
	bindExpr string,
	rows []workshopObjectSource,
	vars map[string]WorkshopVariable,
) {
	target := ParamType{Kind: KindObjectRef, ObjectType: tv.ObjectType, Interface: tv.InterfaceType}
	head, path, ok := parseWorkshopBinding(bindExpr)
	var sources []workshopObjectSource
	if ok {
		sources = c.workshopBindingSources(head, rows, vars)
	}
	if tv.InterfaceType != "" && (len(sources) == 0 || (path != "" && path != "pk")) {
		c.errf("VW015", fieldPos(f, n, field), p,
			"%s: variable %q of app %q is bound to interface @%s and needs an object with its type, but %q is a plain value; bind the row or a selectedObject variable",
			owner, tv.Name, targetApp, tv.InterfaceType, bindExpr)
		return
	}
	for _, src := range sources {
		if c.workshopTargetAccepts(target, src, path) {
			continue
		}
		code := "VW007"
		if src.it != nil || target.Interface != "" {
			code = "VW015"
		}
		c.errf(code, fieldPos(f, n, field), p,
			"%s: variable %q of app %q accepts only %s, but %s is bound to %s",
			owner, tv.Name, targetApp, workshopReferenceTarget(target), src.label, src.describe())
	}
}
