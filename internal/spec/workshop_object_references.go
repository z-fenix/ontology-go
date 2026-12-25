package spec

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Primary keys are unique within one object type only. A Workshop variable bound to an interface
// holds objects of several types, so every place that hands its object to an action parameter or
// to a variable of another app must accept all of them (VW015).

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

// workshopRowSources returns what `row` can be in the events and row actions of w. The rows come
// from the bound variable, also when the widget names an objectType of its own; only tree_table
// queries that type instead.
func (c *compiler) workshopRowSources(w WorkshopWidget, vars map[string]WorkshopVariable) []workshopObjectSource {
	var out []workshopObjectSource
	if w.Kind == "spatial_map" {
		for _, layer := range w.Layers {
			if v, ok := vars[strings.TrimSpace(layer.InputVariable)]; ok && v.Kind == "objectSet" {
				out = append(out, c.workshopVariableSource(v, fmt.Sprintf("layer %q", layer.ID)))
			}
		}
		return out
	}
	v, ok := vars[w.InputVariable]
	bound := ok && v.Kind == "objectSet"
	if w.ObjectType != "" && (!bound || v.InterfaceType == "" || w.Kind == "tree_table") {
		return []workshopObjectSource{{ot: c.out.ObjectTypes[w.ObjectType], label: fmt.Sprintf("objectType %q", w.ObjectType)}}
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

// workshopTargetAccepts reports whether target takes every object of an interface source that is
// identified by path. A property other than the key is a plain value, often a foreign key, unless
// it is the primary key of an implementing type: there it is the object itself again.
func (c *compiler) workshopTargetAccepts(target ParamType, it *InterfaceType, path string) bool {
	if path == "" || path == "pk" {
		return actionParamMatchesInterfaceType(target, it)
	}
	for _, ot := range c.out.ObjectTypes {
		if ot.PrimaryKey == path && ot.ImplementsInterface(it.APIName) && !actionParamMatchesObjectType(target, ot) {
			return false
		}
	}
	return true
}

func workshopReferenceTarget(target ParamType) string {
	if target.Interface != "" {
		return "@" + target.Interface
	}
	return target.ObjectType
}

// checkWorkshopActionObjects requires the object parameters of an action to accept the interface
// of the object bound to them. owner names the widget, and the button when there is one.
func (c *compiler) checkWorkshopActionObjects(
	f string,
	n *yaml.Node,
	field string,
	p string,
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
			if src.it == nil || c.workshopTargetAccepts(param.Type, src.it, path) {
				continue
			}
			c.errf("VW015", fieldPos(f, n, field), p+".paramBindings."+paramName,
				"%s: parameter %q of actionType %s accepts only %s, but %s is bound to interface @%s; use an action that accepts @%s or one of its ancestor interfaces",
				owner, paramName, at.APIName, workshopReferenceTarget(param.Type), src.label, src.it.APIName, src.it.APIName)
		}
	}
}

// checkWorkshopNavigationObject requires a selectedObject variable of the target app to accept the
// object bound to it: the same interface, a sub-interface or an implementing object type.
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
		from := ""
		switch {
		case src.it != nil && !c.workshopTargetAccepts(target, src.it, path):
			from = "interface @" + src.it.APIName
		case src.ot != nil && target.Interface != "" && !src.ot.ImplementsInterface(target.Interface):
			from = "objectType " + src.ot.APIName
		default:
			continue
		}
		c.errf("VW015", fieldPos(f, n, field), p,
			"%s: variable %q of app %q accepts only %s, but %s is bound to %s",
			owner, tv.Name, targetApp, workshopReferenceTarget(target), src.label, from)
	}
}
