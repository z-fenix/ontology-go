package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

func (c *compiler) checkEntityResolution(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot == nil || ot.EntityResolution == nil {
		return
	}
	er := ot.EntityResolution
	erPath := p + ".entityResolution"
	erNode := fieldNode(n, "entityResolution")
	erPos := fieldPos(f, n, "entityResolution")
	if erNode != nil {
		c.checkKeys(f, erNode, erPath, "enabled", "threshold", "matchFields")
		if mfNode := fieldNode(erNode, "matchFields"); mfNode != nil && mfNode.Kind == yaml.SequenceNode {
			for i, item := range mfNode.Content {
				c.checkKeys(f, item, fmt.Sprintf("%s.matchFields[%d]", erPath, i), "property", "weight", "matcher")
			}
		}
	}
	if er.Enabled && !ot.HasMaterializedTable() {
		c.errf("OT039", erPos, erPath, "entityResolution cannot be enabled on virtual object type %q", ot.APIName)
	}
	if er.Threshold < 0 || er.Threshold > 1 {
		c.errf("OT039", erPos, erPath+".threshold", "entityResolution.threshold must be in (0, 1]; got %v", er.Threshold)
	} else if er.Threshold == 0 {
		er.Threshold = 0.7
	}
	if er.Enabled && len(er.MatchFields) == 0 {
		c.errf("OT039", erPos, erPath+".matchFields", "entityResolution.matchFields must be non-empty when enabled")
		return
	}
	seen := make(map[string]bool, len(er.MatchFields))
	for i := range er.MatchFields {
		mf := &er.MatchFields[i]
		mfp := fmt.Sprintf("%s.matchFields[%d]", erPath, i)
		propName := strings.TrimSpace(mf.Property)
		mf.Property = propName
		if propName == "" {
			c.errf("OT039", erPos, mfp+".property", "entityResolution matchField property must not be empty")
			continue
		}
		if seen[propName] {
			c.errf("OT039", erPos, mfp+".property", "duplicate entityResolution matchField property %q", propName)
			continue
		}
		seen[propName] = true

		prop := ot.Properties[propName]
		if prop == nil {
			c.errf("OT039", erPos, mfp+".property", "entityResolution matchField references unknown property %q on %s%s", propName, ot.APIName, didYouMean(propName, ot.PropertyOrder))
			continue
		}
		if prop.Derived != nil || !isEntityResolutionScalar(prop.Type.Base) {
			c.errf("OT039", erPos, mfp+".property", "entityResolution matchField property %q must be a stored scalar property, got %s", propName, prop.Type)
			continue
		}
		if mf.Weight <= 0 {
			c.errf("OT039", erPos, mfp+".weight", "entityResolution matchField weight for %q must be > 0; got %v", propName, mf.Weight)
		}
		matcher := strings.ToLower(strings.TrimSpace(mf.Matcher))
		if matcher == "" {
			if prop.Type.Base == TString {
				matcher = "trigram"
			} else {
				matcher = "exact"
			}
		}
		switch matcher {
		case "exact":
		case "trigram", "levenshtein":
			if prop.Type.Base != TString {
				c.errf("OT039", erPos, mfp+".matcher", "matcher %q on %q is only valid for string properties (got %s)", matcher, propName, prop.Type)
			}
		default:
			c.errf("OT039", erPos, mfp+".matcher", "invalid entityResolution matcher %q; must be exact, trigram, or levenshtein", mf.Matcher)
		}
		mf.Matcher = matcher
	}
}

func isEntityResolutionScalar(b BaseType) bool {
	switch b {
	case TString, TUUID, TInteger, TLong, TDouble, TDecimal, TBoolean, TDate, TTimestamp:
		return true
	default:
		return false
	}
}
