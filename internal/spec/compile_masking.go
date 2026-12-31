package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

func (c *compiler) checkPropertyMaskingPolicies(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot == nil {
		return
	}
	propsNode := fieldNode(n, "properties")

	textFields := map[string]bool{}
	if ot.Search != nil {
		for _, tf := range ot.Search.TextFields {
			textFields[tf] = true
		}
	}
	derivedFromTargets := map[string]bool{}
	for _, pn := range ot.PropertyOrder {
		if prop := ot.Properties[pn]; prop != nil && prop.DerivedFrom != "" {
			derivedFromTargets[prop.DerivedFrom] = true
		}
	}

	for _, propName := range ot.PropertyOrder {
		prop := ot.Properties[propName]
		if prop == nil || prop.MaskingPolicy == nil {
			continue
		}
		mp := prop.MaskingPolicy
		pp := p + ".properties." + propName
		var propNode *yaml.Node
		if propsNode != nil {
			propNode = fieldNode(propsNode, propName)
		}
		mpPos := prop.Pos
		if propNode != nil {
			mpPos = fieldPos(f, propNode, "maskingPolicy")
		}

		if propName == ot.PrimaryKey {
			c.errf("OT046", mpPos, pp+".maskingPolicy",
				"maskingPolicy cannot be declared on primaryKey property %s.%s", ot.APIName, propName)
		}
		if prop.Cipher != nil {
			c.errf("OT046", mpPos, pp+".maskingPolicy",
				"maskingPolicy cannot be declared on Cipher-encrypted property %s.%s", ot.APIName, propName)
		}
		if prop.IsFunctionDerived() {
			c.errf("OT046", mpPos, pp+".maskingPolicy",
				"maskingPolicy cannot be declared on function-derived property %s.%s", ot.APIName, propName)
		}
		if prop.Type.Base == TVector || !prop.Type.Base.IsScalar() {
			c.errf("OT046", mpPos, pp+".maskingPolicy",
				"maskingPolicy can only be declared on scalar properties; %s.%s has type %s", ot.APIName, propName, prop.Type)
		}
		if textFields[propName] {
			c.errf("OT046", mpPos, pp+".maskingPolicy",
				"property %s.%s with maskingPolicy cannot be included in search.textFields", ot.APIName, propName)
		}
		if derivedFromTargets[propName] {
			c.errf("OT046", mpPos, pp+".maskingPolicy",
				"property %s.%s with maskingPolicy cannot be referenced by vector derivedFrom", ot.APIName, propName)
		}

		if mp.Combine != "" {
			upper := strings.ToUpper(strings.TrimSpace(mp.Combine))
			if upper != "ALL" && upper != "ANY" {
				c.errf("OT046", mpPos, pp+".maskingPolicy.combine",
					"maskingPolicy.combine must be ALL or ANY; got %q", mp.Combine)
			} else {
				mp.Combine = upper
			}
		}

		mode := MaskModeNull
		if mp.MaskMode != "" {
			upper := strings.ToUpper(strings.TrimSpace(mp.MaskMode))
			switch upper {
			case MaskModeNull, MaskModeLast4, MaskModeEmail, MaskModeSHA256Prefix:
				mp.MaskMode = upper
				mode = upper
			default:
				c.errf("OT046", mpPos, pp+".maskingPolicy.maskMode",
					"maskingPolicy.maskMode must be NULL, LAST4, EMAIL, or SHA256_PREFIX; got %q", mp.MaskMode)
			}
		}
		if (mode == MaskModeLast4 || mode == MaskModeEmail) && prop.Type.Base != TString {
			c.errf("OT046", mpPos, pp+".maskingPolicy.maskMode",
				"maskingPolicy.maskMode %s is only valid on string properties; %s.%s has type %s",
				mode, ot.APIName, propName, prop.Type)
		}

		if len(mp.Rules) == 0 {
			c.errf("OT046", mpPos, pp+".maskingPolicy.rules",
				"maskingPolicy must declare at least one rule")
			continue
		}

		for i, rule := range mp.Rules {
			rp := fmt.Sprintf("%s.maskingPolicy.rules[%d]", pp, i)
			ast, err := ParseRestrictedExpr(rule.Expr)
			if err != nil {
				c.errf("OT046", mpPos, rp, "invalid maskingPolicy expression %q: %v", rule.Expr, err)
				continue
			}
			refs, actorPaths := WalkRestrictedRefs(ast)
			for _, refName := range refs {
				refProp := ot.Properties[refName]
				if refProp == nil {
					c.errf("OT046", mpPos, rp, "maskingPolicy references unknown property %s.%s", ot.APIName, refName)
					continue
				}
				if refName == ot.PrimaryKey {
					c.errf("OT046", mpPos, rp, "maskingPolicy cannot reference primaryKey property %s.%s", ot.APIName, refName)
					continue
				}
				if refProp.IsDerived() {
					c.errf("OT046", mpPos, rp, "maskingPolicy cannot reference derived property %s.%s", ot.APIName, refName)
					continue
				}
				if refProp.Cipher != nil {
					c.errf("OT046", mpPos, rp, "maskingPolicy cannot reference Cipher-encrypted property %s.%s", ot.APIName, refName)
					continue
				}
				if refProp.Type.Base == TVector || !restrictedViewSupports(refProp.Type.Base) {
					c.errf("OT046", mpPos, rp, "maskingPolicy property %s.%s has unsupported type %s", ot.APIName, refName, refProp.Type)
				}
			}
			for _, ap := range actorPaths {
				if !ValidActorPath(ap) {
					c.errf("OT046", mpPos, rp, "maskingPolicy references unsupported actor attribute %q", ap)
				}
			}
			if ot.IsVirtualTable() {
				continue
			}
			for _, cmp := range restrictedComparisons(ast) {
				if problem := sqlComparisonProblem(ot, cmp); problem != "" {
					c.errf("OT046", mpPos, rp, "maskingPolicy rule %q is not supported on materialized tables: %s", rule.Expr, problem)
				}
			}
		}
	}
}

func (c *compiler) checkLinkPropertyMaskingPolicies(f string, n *yaml.Node, p string, lt *LinkType) {
	if lt == nil || len(lt.Properties) == 0 {
		return
	}
	propsNode := fieldNode(n, "properties")
	syntheticOT := &ObjectType{
		APIName:       "link:" + lt.APIName,
		Properties:    lt.Properties,
		PropertyOrder: lt.PropertyOrder,
	}
	for _, propName := range lt.PropertyOrder {
		prop := lt.Properties[propName]
		if prop == nil || prop.MaskingPolicy == nil {
			continue
		}
		mp := prop.MaskingPolicy
		pp := p + ".properties." + propName
		var propNode *yaml.Node
		if propsNode != nil {
			propNode = fieldNode(propsNode, propName)
		}
		mpPos := prop.Pos
		if propNode != nil {
			mpPos = fieldPos(f, propNode, "maskingPolicy")
		}
		if prop.Cipher != nil {
			c.errf("LT010", mpPos, pp+".maskingPolicy",
				"maskingPolicy cannot be declared on Cipher-encrypted edge property %s.%s", lt.APIName, propName)
		}
		if prop.Type.Base == TVector || !prop.Type.Base.IsScalar() {
			c.errf("LT010", mpPos, pp+".maskingPolicy",
				"maskingPolicy can only be declared on scalar edge properties; %s.%s has type %s", lt.APIName, propName, prop.Type)
		}
		if mp.Combine != "" {
			upper := strings.ToUpper(strings.TrimSpace(mp.Combine))
			if upper != "ALL" && upper != "ANY" {
				c.errf("LT010", mpPos, pp+".maskingPolicy.combine",
					"maskingPolicy.combine must be ALL or ANY; got %q", mp.Combine)
			} else {
				mp.Combine = upper
			}
		}
		mode := MaskModeNull
		if mp.MaskMode != "" {
			upper := strings.ToUpper(strings.TrimSpace(mp.MaskMode))
			switch upper {
			case MaskModeNull, MaskModeLast4, MaskModeEmail, MaskModeSHA256Prefix:
				mp.MaskMode = upper
				mode = upper
			default:
				c.errf("LT010", mpPos, pp+".maskingPolicy.maskMode",
					"maskingPolicy.maskMode must be NULL, LAST4, EMAIL, or SHA256_PREFIX; got %q", mp.MaskMode)
			}
		}
		if (mode == MaskModeLast4 || mode == MaskModeEmail) && prop.Type.Base != TString {
			c.errf("LT010", mpPos, pp+".maskingPolicy.maskMode",
				"maskingPolicy.maskMode %s is only valid on string edge properties; %s.%s has type %s",
				mode, lt.APIName, propName, prop.Type)
		}
		if len(mp.Rules) == 0 {
			c.errf("LT010", mpPos, pp+".maskingPolicy.rules",
				"maskingPolicy must declare at least one rule")
			continue
		}
		for i, rule := range mp.Rules {
			rp := fmt.Sprintf("%s.maskingPolicy.rules[%d]", pp, i)
			ast, err := ParseRestrictedExpr(rule.Expr)
			if err != nil {
				c.errf("LT010", mpPos, rp, "invalid edge maskingPolicy expression %q: %v", rule.Expr, err)
				continue
			}
			refs, actorPaths := WalkRestrictedRefs(ast)
			for _, refName := range refs {
				refProp := lt.Properties[refName]
				if refProp == nil {
					c.errf("LT010", mpPos, rp, "edge maskingPolicy references unknown edge property %s.%s", lt.APIName, refName)
					continue
				}
				if refProp.Cipher != nil {
					c.errf("LT010", mpPos, rp, "edge maskingPolicy cannot reference Cipher-encrypted property %s.%s", lt.APIName, refName)
					continue
				}
				if refProp.Type.Base == TVector || !restrictedViewSupports(refProp.Type.Base) {
					c.errf("LT010", mpPos, rp, "edge maskingPolicy property %s.%s has unsupported type %s", lt.APIName, refName, refProp.Type)
				}
			}
			for _, ap := range actorPaths {
				if !ValidActorPath(ap) {
					c.errf("LT010", mpPos, rp, "edge maskingPolicy references unsupported actor attribute %q", ap)
				}
			}
			for _, cmp := range restrictedComparisons(ast) {
				if problem := sqlComparisonProblem(syntheticOT, cmp); problem != "" {
					c.errf("LT010", mpPos, rp, "edge maskingPolicy rule %q is not supported on materialized link tables: %s", rule.Expr, problem)
				}
			}
		}
	}
}
