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
			switch prop.Type.Base {
			case TString, TInteger, TLong, TDouble, TBoolean, TDate, TTimestamp, TArray:
				// supported for SQL pushdown and in-memory evaluation
			default:
				c.errf("RV002", rvPos, rp+".expr", "restrictedView property %s.%s has unsupported type %s", ot.APIName, propName, prop.Type)
			}
		}
		for _, ap := range actorPaths {
			if !ValidActorPath(ap) {
				c.errf("RV003", rvPos, rp+".expr", "restrictedView references unsupported actor attribute %q (allowed: actor.id, actor.orgId, actor.email, actor.department, actor.groups, actor.roles, actor.attributes.<key>)", ap)
			}
		}
	}
}
