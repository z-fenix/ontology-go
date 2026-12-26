package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

func (c *compiler) checkRestrictedView(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot == nil || ot.RestrictedView == nil {
		return
	}
	rv := ot.RestrictedView
	rvPos := fieldPos(f, n, "restrictedView")
	if rv.Combine != "" {
		upper := strings.ToUpper(strings.TrimSpace(rv.Combine))
		if upper != "ALL" && upper != "ANY" {
			c.errf("RV001", rvPos, p+".restrictedView.combine", "restrictedView.combine must be ALL or ANY; got %q", rv.Combine)
		} else {
			rv.Combine = upper
		}
	}
	if len(rv.Rules) == 0 {
		c.errf("RV001", rvPos, p+".restrictedView.rules", "restrictedView must declare at least one rule")
		return
	}
	for i, rule := range rv.Rules {
		rp := fmt.Sprintf("%s.restrictedView.rules[%d]", p, i)
		ast, err := ParseRestrictedExpr(rule.Expr)
		if err != nil {
			c.errf("RV001", rvPos, rp+".expr", "invalid restrictedView expression %q: %v", rule.Expr, err)
			continue
		}
		props, actorPaths := WalkRestrictedRefs(ast)
		for _, propName := range props {
			prop := ot.Properties[propName]
			if prop == nil {
				c.errf("RV002", rvPos, rp+".expr", "restrictedView references unknown property %s.%s", ot.APIName, propName)
				continue
			}
			if prop.IsDerived() {
				c.errf("RV002", rvPos, rp+".expr", "restrictedView property %s.%s cannot be a derived property", ot.APIName, propName)
				continue
			}
			if prop.Cipher != nil { // rules read the stored ciphertext
				c.errf("OT043", rvPos, rp+".expr", "restrictedView cannot refer to %s.%s, which is a Cipher encrypted property", ot.APIName, propName)
				continue
			}
			if !restrictedViewSupports(prop.Type.Base) {
				c.errf("RV002", rvPos, rp+".expr", "restrictedView property %s.%s has unsupported type %s", ot.APIName, propName, prop.Type)
			}
		}
		for _, ap := range actorPaths {
			if !ValidActorPath(ap) {
				c.errf("RV003", rvPos, rp+".expr", "restrictedView references unsupported actor attribute %q (allowed: actor.id, actor.orgId, actor.email, actor.department, actor.groups, actor.roles, actor.attributes.<key>)", ap)
			}
		}
		if ot.IsVirtualTable() {
			continue // its rows are checked in memory, which can do every comparison
		}
		for _, cmp := range restrictedComparisons(ast) {
			if problem := sqlComparisonProblem(ot, cmp); problem != "" {
				c.errf("RV004", rvPos, rp+".expr", "restrictedView rule %q is not supported on the platform's own tables: %s", rule.Expr, problem)
			}
		}
	}
}

// restrictedViewSupports reports whether rules may refer to properties of type b.
func restrictedViewSupports(b BaseType) bool {
	switch b {
	case TString, TInteger, TLong, TDouble, TBoolean, TDate, TTimestamp, TArray:
		return true
	}
	return false
}

// restrictedViewType is the type of the property that o refers to, or nil if o is no property that restrictedView
// supports.
func restrictedViewType(ot *ObjectType, o RVOperand) *TypeRef {
	prop := ot.Properties[o.Name]
	if o.Kind != RVOperandProp || prop == nil || prop.IsDerived() || prop.Cipher != nil || !restrictedViewSupports(prop.Type.Base) {
		return nil
	}
	return &prop.Type
}

// sqlComparisonProblem tells why n is not supported on the table of ot, where PostgreSQL evaluates it, or "" if it is.
// It follows the SQL of authz.CompileRestrictedViewSQL. What actor.attributes hold is not known yet, so they pass.
func sqlComparisonProblem(ot *ObjectType, n *RVNode) string {
	left, right := restrictedViewType(ot, n.LHS), restrictedViewType(ot, n.RHS)
	if left == nil && n.LHS.Kind == RVOperandProp || right == nil && n.RHS.Kind == RVOperandProp {
		return "" // reported already
	}
	if left != nil && right != nil {
		return sqlPropertiesProblem(n, left, right)
	}
	if right != nil && (n.Op == "CONTAINS" || n.Op == "STARTS_WITH") {
		return rightHandProblem(n)
	}

	array, other := n.LHS.Name, n.RHS
	switch {
	case left != nil && left.Base == TArray:
	case right != nil && right.Base == TArray:
		array, other = n.RHS.Name, n.LHS
	default:
		return ""
	}
	switch n.Op {
	case "CONTAINS":
		return ""
	case "IN":
		if right != nil {
			return ""
		}
		return fmt.Sprintf("IN cannot have array property %q on its left-hand side; use %s CONTAINS <value>", array, array)
	case "==", "!=":
		if !isSingleValue(other) {
			return ""
		}
		return fmt.Sprintf("it compares array property %q with a single value; use %s CONTAINS <value>", array, array)
	}
	return fmt.Sprintf("%s does not work on array property %q", n.Op, array)
}

// sqlPropertiesProblem is sqlComparisonProblem for two properties, of the types left and right.
func sqlPropertiesProblem(n *RVNode, left, right *TypeRef) string {
	switch {
	case n.Op == "IN" && right.Base == TArray:
		return sqlLookupProblem(n.LHS.Name, left, n.RHS.Name, right)
	case n.Op == "IN":
		return fmt.Sprintf("IN cannot look for property %q in property %q, which is no array", n.LHS.Name, n.RHS.Name)
	case n.Op == "CONTAINS" && left.Base == TArray:
		return sqlLookupProblem(n.RHS.Name, right, n.LHS.Name, left)
	case n.Op == "CONTAINS", n.Op == "STARTS_WITH":
		return rightHandProblem(n)
	case comparisonFamily(left.Base) != comparisonFamily(right.Base):
		return fmt.Sprintf("it compares property %q (%s) with property %q (%s)", n.LHS.Name, left, n.RHS.Name, right)
	case left.Base == TArray && n.Op != "==" && n.Op != "!=":
		return fmt.Sprintf("%s does not work on array property %q", n.Op, n.LHS.Name)
	}
	return ""
}

// sqlLookupProblem tells why a property cannot be looked for in an array property, or "" if it can.
func sqlLookupProblem(element string, elementType *TypeRef, array string, arrayType *TypeRef) string {
	among := arrayType.Elem
	switch {
	case elementType.Base == TTimestamp && among != nil && among.Base == TTimestamp:
		return fmt.Sprintf("it looks for timestamp property %q in property %q, whose elements may write the same moment in different ways", element, array)
	case among == nil, comparisonFamily(elementType.Base) != comparisonFamily(among.Base), elementType.Base.IsTemporal() && elementType.Base != among.Base:
		return fmt.Sprintf("it looks for property %q (%s) in property %q (%s)", element, elementType, array, arrayType)
	}
	return ""
}

func rightHandProblem(n *RVNode) string {
	if n.Op == "CONTAINS" {
		return fmt.Sprintf("CONTAINS cannot have property %q on its right-hand side, unless an array property is on the left", n.RHS.Name)
	}
	return fmt.Sprintf("%s cannot have property %q on its right-hand side, only a value", n.Op, n.RHS.Name)
}

// comparisonFamily is the same for the types whose properties PostgreSQL can compare with each other.
func comparisonFamily(b BaseType) BaseType {
	switch b {
	case TInteger, TLong:
		return TDouble
	case TDate:
		return TTimestamp
	}
	return b
}

// isSingleValue reports whether o is known to be neither a list nor null.
func isSingleValue(o RVOperand) bool {
	switch o.Kind {
	case RVOperandLiteral:
		return o.Literal != nil
	case RVOperandActor:
		return o.Name != "actor.groups" && o.Name != "actor.roles" && !strings.HasPrefix(o.Name, "actor.attributes.")
	}
	return false
}
