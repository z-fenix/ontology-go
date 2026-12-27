package spec

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var validWritePolicyOps = map[string]bool{
	"CREATE": true,
	"MODIFY": true,
	"DELETE": true,
}

func (c *compiler) checkMarkingInheritanceAndWritePolicy(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot == nil {
		return
	}
	if ot.MarkingInheritance != nil {
		mi := ot.MarkingInheritance
		miNode := fieldNode(n, "markingInheritance")
		miPos := fieldPos(f, n, "markingInheritance")
		if miNode != nil {
			c.checkKeys(f, miNode, p+".markingInheritance", "defaultMarkings", "inheritFromLinks")
		}
		if len(mi.DefaultMarkings) == 0 && len(mi.InheritFromLinks) == 0 {
			c.errf("OT038", miPos, p+".markingInheritance",
				"markingInheritance must specify at least one defaultMarking or inheritFromLinks entry")
		}
		if len(mi.DefaultMarkings) > 0 {
			seen := map[string]bool{}
			norm := make([]string, 0, len(mi.DefaultMarkings))
			for _, raw := range mi.DefaultMarkings {
				m := strings.ToUpper(strings.TrimSpace(raw))
				if !reMarkingToken.MatchString(m) {
					c.errf("OT038", miPos, p+".markingInheritance.defaultMarkings",
						"invalid default marking %q: must be CATEGORY:NAME where CATEGORY is CLASSIFICATION, COMPARTMENT, EXPORT_CONTROL, or ORGANIZATION", raw)
					continue
				}
				if !seen[m] {
					seen[m] = true
					norm = append(norm, m)
				}
			}
			sort.Strings(norm)
			mi.DefaultMarkings = norm
		}
		if len(mi.InheritFromLinks) > 0 {
			seenLinks := map[string]bool{}
			normLinks := make([]string, 0, len(mi.InheritFromLinks))
			for i, raw := range mi.InheritFromLinks {
				linkRef := strings.TrimSpace(raw)
				lp := fmt.Sprintf("%s.markingInheritance.inheritFromLinks[%d]", p, i)
				if linkRef == "" {
					c.errf("OT038", miPos, lp, "inheritFromLinks entry must not be empty")
					continue
				}
				if seenLinks[linkRef] {
					c.errf("OT038", miPos, lp, "duplicate inheritFromLinks entry %q", linkRef)
					continue
				}
				seenLinks[linkRef] = true
				lt := c.findAttachedLink(ot.APIName, linkRef)
				if lt == nil {
					c.errf("OT038", miPos, lp,
						"markingInheritance.inheritFromLinks references unknown or unattached link %q on object type %q",
						linkRef, ot.APIName)
					continue
				}
				if lt.IsCrossOntology() {
					c.errf("FD002", miPos, lp,
						"markingInheritance.inheritFromLinks cannot traverse cross-ontology link %q targeting %q",
						linkRef, lt.TargetOntology)
					continue
				}
				normLinks = append(normLinks, linkRef)
			}
			mi.InheritFromLinks = normLinks
		}
	}

	if ot.WritePolicy != nil {
		wp := ot.WritePolicy
		wpNode := fieldNode(n, "writePolicy")
		wpPos := fieldPos(f, n, "writePolicy")
		if wpNode != nil {
			c.checkKeys(f, wpNode, p+".writePolicy", "combine", "bypassRoles", "rules")
		}
		if wp.Combine != "" {
			upper := strings.ToUpper(strings.TrimSpace(wp.Combine))
			if upper != "ALL" && upper != "ANY" {
				c.errf("OT038", wpPos, p+".writePolicy.combine",
					"writePolicy.combine must be ALL or ANY; got %q", wp.Combine)
			} else {
				wp.Combine = upper
			}
		}
		if len(wp.Rules) == 0 {
			c.errf("OT038", wpPos, p+".writePolicy.rules",
				"writePolicy must declare at least one rule")
			return
		}
		for i := range wp.Rules {
			rule := &wp.Rules[i]
			rp := fmt.Sprintf("%s.writePolicy.rules[%d]", p, i)
			if len(rule.Operations) > 0 {
				seenOps := map[string]bool{}
				normOps := make([]string, 0, len(rule.Operations))
				for _, rawOp := range rule.Operations {
					op := strings.ToUpper(strings.TrimSpace(rawOp))
					if !validWritePolicyOps[op] {
						c.errf("OT038", wpPos, rp+".operations",
							"writePolicy operation must be CREATE, MODIFY, or DELETE; got %q", rawOp)
						continue
					}
					if !seenOps[op] {
						seenOps[op] = true
						normOps = append(normOps, op)
					}
				}
				rule.Operations = normOps
			}
			ast, err := ParseRestrictedExpr(rule.Expr)
			if err != nil {
				c.errf("OT038", wpPos, rp+".expr",
					"invalid writePolicy expression %q: %v", rule.Expr, err)
				continue
			}
			props, actorPaths := WalkRestrictedRefs(ast)
			for _, propName := range props {
				prop := ot.Properties[propName]
				if prop == nil {
					c.errf("OT038", wpPos, rp+".expr",
						"writePolicy references unknown property %s.%s", ot.APIName, propName)
					continue
				}
				if prop.IsDerived() {
					c.errf("OT038", wpPos, rp+".expr",
						"writePolicy property %s.%s cannot be a derived property", ot.APIName, propName)
					continue
				}
				if prop.Cipher != nil { // rules read the stored ciphertext
					c.errf("OT043", wpPos, rp+".expr",
						"writePolicy cannot refer to %s.%s, which is a Cipher encrypted property", ot.APIName, propName)
					continue
				}
				switch prop.Type.Base {
				case TString, TInteger, TLong, TDouble, TBoolean, TDate, TTimestamp, TArray:
				default:
					c.errf("OT038", wpPos, rp+".expr",
						"writePolicy property %s.%s has unsupported type %s", ot.APIName, propName, prop.Type)
				}
			}
			for _, ap := range actorPaths {
				if !ValidActorPath(ap) {
					c.errf("OT038", wpPos, rp+".expr",
						"writePolicy references unsupported actor attribute %q (allowed: actor.id, actor.orgId, actor.email, actor.department, actor.groups, actor.roles, actor.attributes.<key>)",
						ap)
				}
			}
		}
	}
}

func (c *compiler) findAttachedLink(otName, linkRef string) *LinkType {
	if lt, ok := c.out.LinkTypes[linkRef]; ok {
		if lt.From.ObjectType == otName || lt.To.ObjectType == otName {
			return lt
		}
	}
	for _, lt := range c.out.LinkTypes {
		if lt.From.ObjectType == otName && lt.From.APIName == linkRef {
			return lt
		}
		if lt.To.ObjectType == otName && lt.To.APIName == linkRef {
			return lt
		}
	}
	return nil
}
