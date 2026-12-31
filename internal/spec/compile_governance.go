package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// checkHealthChecks validates declarative Data Health checks on an ObjectType (HC001..HC005).
func (c *compiler) checkHealthChecks(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot.HealthChecks == nil {
		return
	}
	hc := ot.HealthChecks
	hn := fieldNode(n, "healthChecks")
	hp := p + ".healthChecks"
	if hn != nil {
		c.checkKeys(f, hn, hp, "freshness", "completeness", "referentialIntegrity", "uniqueness", "volumeDrift", "numericBounds", "distribution", "customPredicate", "crossObjectInvariants")
	}

	validateSeverityAndOnFailure := func(ruleCode, path string, sev *HealthSeverity, onFailure *HealthOnFailure) {
		if !(*onFailure).Valid() {
			c.errf("HC005", posOf(f, hn), path+".onFailure", "onFailure must be ALERT_ONLY or BLOCK_DOWNSTREAM; got %q", *onFailure)
		}
		*onFailure = (*onFailure).Effective()
		if !(*sev).Valid() {
			c.errf(ruleCode, posOf(f, hn), path+".severity", "invalid health severity %q", *sev)
		}
		if *onFailure == HealthOnFailureBlockDownstream {
			if *sev == "" {
				*sev = HealthSeverityCritical
			} else if *sev != HealthSeverityCritical {
				c.errf("HC005", posOf(f, hn), path+".severity", "onFailure=BLOCK_DOWNSTREAM requires severity CRITICAL (got %q)", *sev)
			}
		} else {
			*sev = (*sev).Effective()
		}
	}

	if hc.Freshness != nil {
		if hc.Freshness.MaxSyncLagMinutes <= 0 {
			c.errf("HC001", posOf(f, hn), hp+".freshness.maxSyncLagMinutes", "maxSyncLagMinutes must be > 0")
		}
		validateSeverityAndOnFailure("HC001", hp+".freshness", &hc.Freshness.Severity, &hc.Freshness.OnFailure)
	}

	for i := range hc.Completeness {
		chk := &hc.Completeness[i]
		cp := fmt.Sprintf("%s.completeness[%d]", hp, i)
		prop := ot.Properties[chk.Property]
		switch {
		case prop == nil:
			c.errf("HC002", posOf(f, hn), cp+".property", "completeness property %q not found on %s%s", chk.Property, ot.APIName, didYouMean(chk.Property, ot.PropertyOrder))
		case prop.IsDerived() || prop.Type.Base == TVector:
			c.errf("HC002", posOf(f, hn), cp+".property", "completeness property %s.%s must be a stored column", ot.APIName, chk.Property)
		}
		if chk.MaxNullRatio < 0 || chk.MaxNullRatio > 1 {
			c.errf("HC002", posOf(f, hn), cp+".maxNullRatio", "maxNullRatio must be between 0 and 1; got %v", chk.MaxNullRatio)
		}
		validateSeverityAndOnFailure("HC002", cp, &chk.Severity, &chk.OnFailure)
	}

	for i := range hc.ReferentialIntegrity {
		chk := &hc.ReferentialIntegrity[i]
		rp := fmt.Sprintf("%s.referentialIntegrity[%d]", hp, i)
		if chk.LinkType == "" && chk.Property == "" {
			c.errf("HC003", posOf(f, hn), rp, "referentialIntegrity check requires linkType or property")
			continue
		}
		if chk.LinkType != "" {
			lt, ok := c.out.LinkTypes[chk.LinkType]
			if !ok {
				c.errf("HC003", posOf(f, hn), rp+".linkType", "referentialIntegrity linkType %q not found%s", chk.LinkType, didYouMean(chk.LinkType, keys(c.out.LinkTypes)))
			} else if lt.ForeignKey == nil {
				c.errf("HC003", posOf(f, hn), rp+".linkType", "referentialIntegrity linkType %q must use foreignKey", chk.LinkType)
			} else if lt.ForeignKey.On != ot.APIName {
				c.errf("HC003", posOf(f, hn), rp+".linkType", "referentialIntegrity linkType %q foreignKey lives on %s, not %s", chk.LinkType, lt.ForeignKey.On, ot.APIName)
			} else if chk.Property == "" {
				chk.Property = lt.ForeignKey.Property
			}
		} else if chk.Property != "" {
			if ot.Properties[chk.Property] == nil {
				c.errf("HC003", posOf(f, hn), rp+".property", "referentialIntegrity property %q not found on %s", chk.Property, ot.APIName)
			} else {
				found := false
				for _, lt := range c.out.LinkTypes {
					if lt.ForeignKey != nil && lt.ForeignKey.On == ot.APIName && lt.ForeignKey.Property == chk.Property {
						chk.LinkType = lt.APIName
						found = true
						break
					}
				}
				if !found {
					c.errf("HC003", posOf(f, hn), rp+".property", "property %s.%s is not backed by any foreignKey linkType", ot.APIName, chk.Property)
				}
			}
		}
		validateSeverityAndOnFailure("HC003", rp, &chk.Severity, &chk.OnFailure)
	}

	for i := range hc.Uniqueness {
		chk := &hc.Uniqueness[i]
		up := fmt.Sprintf("%s.uniqueness[%d]", hp, i)
		prop := ot.Properties[chk.Property]
		switch {
		case prop == nil:
			c.errf("HC004", posOf(f, hn), up+".property", "uniqueness property %q not found on %s%s", chk.Property, ot.APIName, didYouMean(chk.Property, ot.PropertyOrder))
		case prop.IsDerived() || prop.Type.Base == TVector:
			c.errf("HC004", posOf(f, hn), up+".property", "uniqueness property %s.%s must be a stored column", ot.APIName, chk.Property)
		}
		validateSeverityAndOnFailure("HC004", up, &chk.Severity, &chk.OnFailure)
	}

	if hc.VolumeDrift != nil {
		vd := hc.VolumeDrift
		vp := hp + ".volumeDrift"
		if vd.MaxDropPercent == nil && vd.MaxSpikePercent == nil {
			c.errf("HC005", posOf(f, hn), vp, "volumeDrift requires at least one of maxDropPercent or maxSpikePercent")
		}
		if vd.MaxDropPercent != nil && (*vd.MaxDropPercent <= 0 || *vd.MaxDropPercent > 100) {
			c.errf("HC005", posOf(f, hn), vp+".maxDropPercent", "maxDropPercent must be in (0, 100]; got %v", *vd.MaxDropPercent)
		}
		if vd.MaxSpikePercent != nil && *vd.MaxSpikePercent <= 0 {
			c.errf("HC005", posOf(f, hn), vp+".maxSpikePercent", "maxSpikePercent must be > 0; got %v", *vd.MaxSpikePercent)
		}
		if vd.WindowRuns < 0 || vd.WindowRuns > 50 {
			c.errf("HC005", posOf(f, hn), vp+".windowRuns", "windowRuns must be between 1 and 50; got %d", vd.WindowRuns)
		}
		if vd.MinBaselineRows < 0 {
			c.errf("HC005", posOf(f, hn), vp+".minBaselineRows", "minBaselineRows must be >= 0; got %d", vd.MinBaselineRows)
		}
		validateSeverityAndOnFailure("HC005", vp, &vd.Severity, &vd.OnFailure)
	}

	validateNumericBounds := func(fieldKey string, list []NumericBoundsCheck) {
		for i := range list {
			chk := &list[i]
			np := fmt.Sprintf("%s.%s[%d]", hp, fieldKey, i)
			prop := ot.Properties[chk.Property]
			switch {
			case prop == nil:
				c.errf("HC005", posOf(f, hn), np+".property", "%s property %q not found on %s%s", fieldKey, chk.Property, ot.APIName, didYouMean(chk.Property, ot.PropertyOrder))
			case prop.IsDerived() || !isNumericHealthBase(prop.Type.Base):
				c.errf("HC005", posOf(f, hn), np+".property", "%s property %s.%s must be a stored numeric column (integer/long/double/decimal), got %s", fieldKey, ot.APIName, chk.Property, prop.Type.String())
			}
			if chk.Min == nil && chk.Max == nil {
				c.errf("HC005", posOf(f, hn), np, "%s check requires at least one of min or max", fieldKey)
			} else if chk.Min != nil && chk.Max != nil && *chk.Min > *chk.Max {
				c.errf("HC005", posOf(f, hn), np, "%s min (%v) must be <= max (%v)", fieldKey, *chk.Min, *chk.Max)
			}
			if chk.MaxOutlierRatio < 0 || chk.MaxOutlierRatio > 1 {
				c.errf("HC005", posOf(f, hn), np+".maxOutlierRatio", "maxOutlierRatio must be between 0 and 1; got %v", chk.MaxOutlierRatio)
			}
			validateSeverityAndOnFailure("HC005", np, &chk.Severity, &chk.OnFailure)
		}
	}
	validateNumericBounds("numericBounds", hc.NumericBounds)
	validateNumericBounds("distribution", hc.Distribution)

	seenPredNames := map[string]bool{}
	for i := range hc.CustomPredicate {
		chk := &hc.CustomPredicate[i]
		cp := fmt.Sprintf("%s.customPredicate[%d]", hp, i)
		name := strings.TrimSpace(chk.Name)
		if name == "" {
			c.errf("HC005", posOf(f, hn), cp+".name", "customPredicate requires a non-empty name")
		} else if seenPredNames[name] {
			c.errf("HC005", posOf(f, hn), cp+".name", "duplicate customPredicate name %q", name)
		} else {
			seenPredNames[name] = true
		}
		if chk.MaxViolationRatio < 0 || chk.MaxViolationRatio > 1 {
			c.errf("HC005", posOf(f, hn), cp+".maxViolationRatio", "maxViolationRatio must be between 0 and 1; got %v", chk.MaxViolationRatio)
		}
		if len(chk.Where) == 0 {
			c.errf("HC005", posOf(f, hn), cp+".where", "customPredicate requires a declarative where predicate")
		} else if err := validateHealthWhereMap(ot, chk.Where); err != nil {
			c.errf("HC005", posOf(f, hn), cp+".where", "%s", err.Error())
		}
		validateSeverityAndOnFailure("HC005", cp, &chk.Severity, &chk.OnFailure)
	}

	c.checkCrossObjectInvariants(f, hn, hp, ot, hc.CrossObjectInvariants, validateSeverityAndOnFailure)
}

func (c *compiler) checkCrossObjectInvariants(
	f string,
	hn *yaml.Node,
	hp string,
	ot *ObjectType,
	invariants []CrossObjectInvariantCheck,
	validateSeverityAndOnFailure func(ruleCode, path string, sev *HealthSeverity, onFailure *HealthOnFailure),
) {
	if len(invariants) == 0 {
		return
	}
	seenNames := map[string]bool{}
	invListNode := fieldNode(hn, "crossObjectInvariants")
	for i := range invariants {
		chk := &invariants[i]
		ip := fmt.Sprintf("%s.crossObjectInvariants[%d]", hp, i)
		var itemNode *yaml.Node
		if invListNode != nil && i < len(invListNode.Content) {
			itemNode = invListNode.Content[i]
			c.checkKeys(f, itemNode, ip,
				"name", "kind", "link", "where", "targetWhere",
				"minCount", "maxCount", "sourceProperty", "targetProperty", "operator", "aggregate", "tolerance",
				"maxViolationRatio", "severity", "onFailure",
			)
		}
		pos := posOf(f, hn)
		if itemNode != nil {
			pos = posOf(f, itemNode)
		}
		if ot.IsVirtual() || ot.IsVirtualTable() {
			c.errf("HC006", pos, ip, "crossObjectInvariants require a materialized PostgreSQL objectType; %s is virtual", ot.APIName)
			continue
		}

		name := strings.TrimSpace(chk.Name)
		if name == "" {
			c.errf("HC006", pos, ip+".name", "crossObjectInvariant requires a non-empty name")
		} else if seenNames[name] {
			c.errf("HC006", pos, ip+".name", "duplicate crossObjectInvariant name %q on %s", name, ot.APIName)
		} else {
			seenNames[name] = true
			chk.Name = name
		}

		if chk.MaxViolationRatio < 0 || chk.MaxViolationRatio > 1 {
			c.errf("HC006", pos, ip+".maxViolationRatio", "maxViolationRatio must be between 0 and 1; got %v", chk.MaxViolationRatio)
		}

		if len(chk.Where) > 0 {
			if err := validateHealthWhereMap(ot, chk.Where); err != nil {
				c.errf("HC006", pos, ip+".where", "%s", err.Error())
			}
		}

		// Resolve link either by navigation apiName on ot or by LinkType apiName anchored on ot.
		linkName := strings.TrimSpace(chk.Link)
		var targetOT *ObjectType
		var targetProps map[string]*Property
		var targetVirtual bool
		if linkName == "" {
			c.errf("HC006", pos, ip+".link", "crossObjectInvariant requires a non-empty link name")
		} else {
			nav, ok := c.out.Navigate(ot.APIName, linkName)
			if !ok {
				if lt := c.out.LinkTypes[linkName]; lt != nil {
					if lt.From.ObjectType == ot.APIName {
						nav = &Navigation{Link: lt, FromSide: true, Target: lt.To.ObjectType, TargetOntology: lt.TargetOntology, Many: lt.From.Cardinality == CardMany}
						ok = true
					} else if !lt.IsCrossOntology() && lt.To.ObjectType == ot.APIName {
						nav = &Navigation{Link: lt, FromSide: false, Target: lt.From.ObjectType, Many: lt.To.Cardinality == CardMany}
						ok = true
					}
				}
			}
			if !ok || nav == nil || nav.Link == nil {
				c.errf("HC006", pos, ip+".link", "crossObjectInvariant link %q not found on %s%s",
					linkName, ot.APIName, didYouMean(linkName, c.out.NavigationNames(ot.APIName)))
			} else if nav.Link.IsVirtual() {
				c.errf("HC006", pos, ip+".link", "crossObjectInvariant link %q cannot be a virtual link", linkName)
			} else if nav.TargetOntology != "" {
				imp := c.out.ImportedObjectTypes[nav.TargetOntology+"."+nav.Target]
				if imp == nil {
					c.errf("HC006", pos, ip+".link", "cross-ontology target %s.%s metadata unavailable", nav.TargetOntology, nav.Target)
				} else if imp.IsVirtualTable {
					targetVirtual = true
					c.errf("HC006", pos, ip+".link", "crossObjectInvariant target %s.%s is a VIRTUAL external table and cannot push down SQL", nav.TargetOntology, nav.Target)
				} else {
					targetProps = imp.Properties
					targetOT = &ObjectType{APIName: imp.APIName, Properties: imp.Properties, PrimaryKey: imp.PrimaryKey}
				}
			} else {
				targetOT = c.out.ObjectTypes[nav.Target]
				if targetOT == nil {
					c.errf("HC006", pos, ip+".link", "crossObjectInvariant link %q target objectType %q not found", linkName, nav.Target)
				} else if targetOT.IsVirtual() || targetOT.IsVirtualTable() {
					targetVirtual = true
					c.errf("HC006", pos, ip+".link", "crossObjectInvariant target objectType %q must be materialized (not virtual)", targetOT.APIName)
				} else {
					targetProps = targetOT.Properties
				}
			}
		}

		if len(chk.TargetWhere) > 0 && targetOT != nil && !targetVirtual {
			if err := validateHealthWhereMap(targetOT, chk.TargetWhere); err != nil {
				c.errf("HC006", pos, ip+".targetWhere", "%s", err.Error())
			}
		}

		kind := strings.ToUpper(strings.TrimSpace(chk.Kind))
		chk.Kind = kind
		switch kind {
		case "LINK_CARDINALITY":
			if chk.MinCount == nil && chk.MaxCount == nil {
				c.errf("HC006", pos, ip, "LINK_CARDINALITY invariant requires at least one of minCount or maxCount")
			}
			if chk.MinCount != nil && *chk.MinCount < 0 {
				c.errf("HC006", pos, ip+".minCount", "minCount must be >= 0; got %d", *chk.MinCount)
			}
			if chk.MaxCount != nil && *chk.MaxCount < 0 {
				c.errf("HC006", pos, ip+".maxCount", "maxCount must be >= 0; got %d", *chk.MaxCount)
			}
			if chk.MinCount != nil && chk.MaxCount != nil && *chk.MinCount > *chk.MaxCount {
				c.errf("HC006", pos, ip, "minCount (%d) must be <= maxCount (%d)", *chk.MinCount, *chk.MaxCount)
			}
		case "AGGREGATE_EQUALITY":
			srcPropName := strings.TrimSpace(chk.SourceProperty)
			srcProp := ot.Properties[srcPropName]
			switch {
			case srcPropName == "":
				c.errf("HC006", pos, ip+".sourceProperty", "AGGREGATE_EQUALITY invariant requires sourceProperty")
			case srcProp == nil:
				c.errf("HC006", pos, ip+".sourceProperty", "sourceProperty %q not found on %s%s", srcPropName, ot.APIName, didYouMean(srcPropName, ot.PropertyOrder))
			case srcProp.IsDerived() || srcProp.Cipher != nil || !isNumericHealthBase(srcProp.Type.Base):
				c.errf("HC006", pos, ip+".sourceProperty", "sourceProperty %s.%s must be a stored non-Cipher numeric column (integer/long/double/decimal), got %s", ot.APIName, srcPropName, srcProp.Type.String())
			}
			agg := strings.ToLower(strings.TrimSpace(chk.Aggregate))
			chk.Aggregate = agg
			switch agg {
			case "sum", "min", "max":
				tgtPropName := strings.TrimSpace(chk.TargetProperty)
				if tgtPropName == "" {
					c.errf("HC006", pos, ip+".targetProperty", "AGGREGATE_EQUALITY with aggregate=%q requires targetProperty", agg)
				} else if targetProps != nil {
					tp := targetProps[tgtPropName]
					switch {
					case tp == nil:
						c.errf("HC006", pos, ip+".targetProperty", "targetProperty %q not found on linked objectType %s", tgtPropName, targetOT.APIName)
					case tp.IsDerived() || tp.Cipher != nil || !isNumericHealthBase(tp.Type.Base):
						c.errf("HC006", pos, ip+".targetProperty", "targetProperty %s.%s must be a stored non-Cipher numeric column, got %s", targetOT.APIName, tgtPropName, tp.Type.String())
					}
				}
			case "count":
				// targetProperty is optional for count
			default:
				c.errf("HC006", pos, ip+".aggregate", "aggregate must be one of sum, count, min, max; got %q", chk.Aggregate)
			}
			if chk.Tolerance != nil && *chk.Tolerance < 0 {
				c.errf("HC006", pos, ip+".tolerance", "tolerance must be >= 0; got %v", *chk.Tolerance)
			}
		case "PROPERTY_COMPARISON":
			op := strings.TrimSpace(chk.Operator)
			switch op {
			case "==", "!=", "<", "<=", ">", ">=":
				chk.Operator = op
			default:
				c.errf("HC006", pos, ip+".operator", "PROPERTY_COMPARISON operator must be one of ==, !=, <, <=, >, >=; got %q", chk.Operator)
			}
			srcPropName := strings.TrimSpace(chk.SourceProperty)
			srcProp := ot.Properties[srcPropName]
			switch {
			case srcPropName == "":
				c.errf("HC006", pos, ip+".sourceProperty", "PROPERTY_COMPARISON invariant requires sourceProperty")
			case srcProp == nil:
				c.errf("HC006", pos, ip+".sourceProperty", "sourceProperty %q not found on %s%s", srcPropName, ot.APIName, didYouMean(srcPropName, ot.PropertyOrder))
			case srcProp.IsDerived() || srcProp.Cipher != nil || !isComparableHealthBase(srcProp.Type.Base):
				c.errf("HC006", pos, ip+".sourceProperty", "sourceProperty %s.%s must be a stored non-Cipher comparable scalar column, got %s", ot.APIName, srcPropName, srcProp.Type.String())
			}
			tgtPropName := strings.TrimSpace(chk.TargetProperty)
			var tgtProp *Property
			switch {
			case tgtPropName == "":
				c.errf("HC006", pos, ip+".targetProperty", "PROPERTY_COMPARISON invariant requires targetProperty")
			case targetProps != nil:
				tgtProp = targetProps[tgtPropName]
				switch {
				case tgtProp == nil:
					c.errf("HC006", pos, ip+".targetProperty", "targetProperty %q not found on linked objectType %s", tgtPropName, targetOT.APIName)
				case tgtProp.IsDerived() || tgtProp.Cipher != nil || !isComparableHealthBase(tgtProp.Type.Base):
					c.errf("HC006", pos, ip+".targetProperty", "targetProperty %s.%s must be a stored non-Cipher comparable scalar column, got %s", targetOT.APIName, tgtPropName, tgtProp.Type.String())
				}
			}
			if srcProp != nil && tgtProp != nil && !srcProp.IsDerived() && !tgtProp.IsDerived() && srcProp.Cipher == nil && tgtProp.Cipher == nil {
				if !healthBasesComparable(srcProp.Type.Base, tgtProp.Type.Base, chk.Operator) {
					c.errf("HC006", pos, ip, "PROPERTY_COMPARISON cannot compare %s.%s (%s) with %s.%s (%s) using operator %q",
						ot.APIName, srcPropName, srcProp.Type.String(), targetOT.APIName, tgtPropName, tgtProp.Type.String(), chk.Operator)
				}
			}
		default:
			c.errf("HC006", pos, ip+".kind", "crossObjectInvariant kind must be LINK_CARDINALITY, AGGREGATE_EQUALITY, or PROPERTY_COMPARISON; got %q", chk.Kind)
		}

		validateSeverityAndOnFailure("HC006", ip, &chk.Severity, &chk.OnFailure)
	}
}

func isNumericHealthBase(b BaseType) bool {
	switch b {
	case TInteger, TLong, TDouble, TDecimal:
		return true
	}
	return false
}

func isTemporalHealthBase(b BaseType) bool {
	return b == TDate || b == TTimestamp
}

func isComparableHealthBase(b BaseType) bool {
	switch b {
	case TInteger, TLong, TDouble, TDecimal, TDate, TTimestamp, TString, TUUID, TBoolean:
		return true
	}
	return false
}

func healthBasesComparable(a, b BaseType, op string) bool {
	if isNumericHealthBase(a) && isNumericHealthBase(b) {
		return true
	}
	if isTemporalHealthBase(a) && isTemporalHealthBase(b) {
		return true
	}
	if a == b {
		if a == TBoolean {
			return op == "==" || op == "!="
		}
		return true
	}
	return false
}

func validateHealthWhereMap(ot *ObjectType, w map[string]any) error {
	if len(w) != 1 {
		return fmt.Errorf("where condition must specify exactly one operator, got %d keys", len(w))
	}
	for op, raw := range w {
		switch op {
		case "and", "or":
			items, ok := raw.([]any)
			if !ok || len(items) == 0 {
				return fmt.Errorf("operator %q requires a non-empty list of where conditions", op)
			}
			for idx, it := range items {
				sub, ok := it.(map[string]any)
				if !ok {
					return fmt.Errorf("operator %q[%d] must be a mapping", op, idx)
				}
				if err := validateHealthWhereMap(ot, sub); err != nil {
					return err
				}
			}
			return nil
		case "not":
			sub, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("operator \"not\" requires a nested where condition")
			}
			return validateHealthWhereMap(ot, sub)
		case "isNull":
			m, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("operator \"isNull\" requires {field}")
			}
			field, _ := m["field"].(string)
			return checkHealthWhereField(ot, field, op)
		case "in":
			m, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("operator \"in\" requires {field, values}")
			}
			field, _ := m["field"].(string)
			if err := checkHealthWhereField(ot, field, op); err != nil {
				return err
			}
			vals, ok := m["values"].([]any)
			if !ok || len(vals) == 0 {
				return fmt.Errorf("operator \"in\" requires a non-empty values array")
			}
			return nil
		case "eq", "gt", "gte", "lt", "lte", "contains", "startsWith":
			m, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("operator %q requires {field, value}", op)
			}
			field, _ := m["field"].(string)
			if err := checkHealthWhereField(ot, field, op); err != nil {
				return err
			}
			if _, hasVal := m["value"]; !hasVal {
				return fmt.Errorf("operator %q requires a value", op)
			}
			prop := ot.Properties[strings.Split(field, ".")[0]]
			if prop != nil {
				if op == "startsWith" && prop.Type.Base != TString {
					return fmt.Errorf("operator \"startsWith\" requires a string property, got %s", prop.Type.String())
				}
				if op == "contains" && prop.Type.Base != TString && prop.Type.Base != TArray {
					return fmt.Errorf("operator \"contains\" requires a string or array property, got %s", prop.Type.String())
				}
			}
			return nil
		default:
			return fmt.Errorf("unsupported where operator %q in healthChecks.customPredicate", op)
		}
	}
	return nil
}

func checkHealthWhereField(ot *ObjectType, field, op string) error {
	field = strings.TrimSpace(field)
	if field == "" {
		return fmt.Errorf("operator %q requires a non-empty field name", op)
	}
	root := strings.Split(field, ".")[0]
	prop := ot.Properties[root]
	if prop == nil {
		return fmt.Errorf("operator %q references unknown property %q on %s", op, field, ot.APIName)
	}
	if prop.Type.Base == TVector {
		return fmt.Errorf("operator %q cannot query vector property %s.%s", op, ot.APIName, root)
	}
	return nil
}

// compileLinkProperties parses and validates first-class edge properties on a joinTable LinkType (LT006).
func (c *compiler) compileLinkProperties(f string, n *yaml.Node, p string, lt *LinkType) {
	propsNode := fieldNode(n, "properties")
	if propsNode == nil {
		return
	}
	if propsNode.Kind != yaml.MappingNode {
		c.errf("LT006", posOf(f, propsNode), p+".properties", "link properties must be a mapping")
		return
	}
	lt.Properties = map[string]*Property{}
	reserved := map[string]bool{"from_pk": true, "to_pk": true}
	owner := map[string]string{}
	for _, e := range mapEntries(propsNode) {
		name := e.key.Value
		pp := p + ".properties." + name
		if strings.HasPrefix(name, "_") || reserved[ToSnake(name)] {
			c.errf("G004", posOf(f, e.key), pp, "edge property name %q conflicts with reserved link columns", name)
			continue
		}
		if !reMemberName.MatchString(name) {
			c.errf("G003", posOf(f, e.key), pp, "edge property name %q must match %s", name, reMemberName)
		}
		if _, dup := lt.Properties[name]; dup {
			c.errf("G002", posOf(f, e.key), pp, "duplicate edge property %q", name)
			continue
		}
		var rp rawProperty
		if e.val.Kind == yaml.ScalarNode {
			rp.Type = e.val.Value
		} else {
			c.checkKeys(f, e.val, pp, "displayName", "description", "i18n", "type", "required", "sharedProperty", "valueType", "constraints", "sensitivity", "markings", "maskingPolicy", "fields")
			if !c.decode(f, e.val, &rp, pp) {
				continue
			}
		}
		prop := &Property{
			APIName:       name,
			DisplayName:   rp.DisplayName,
			Description:   rp.Description,
			I18n:          rp.I18n,
			Required:      rp.Required,
			ValueType:     rp.ValueType,
			Constraints:   rp.Constraints,
			Sensitivity:   Sensitivity(rp.Sensitivity),
			Markings:      c.compileMarkings(f, e.val, pp+".markings", rp.Markings),
			MaskingPolicy: rp.MaskingPolicy,
			Pos:           posOf(f, e.key),
		}
		hasSharedType := c.resolveSharedProperty(f, e.val, pp, &rp, prop)
		if prop.Sensitivity == "" {
			prop.Sensitivity = SensInternal
		} else if !prop.Sensitivity.Valid() {
			c.errf("LT006", fieldPos(f, e.val, "sensitivity"), pp+".sensitivity", "sensitivity must be PUBLIC, INTERNAL, CONFIDENTIAL or RESTRICTED; got %q", prop.Sensitivity)
		}
		if !hasSharedType {
			tr, err := ParseTypeRef(rp.Type)
			if err != nil {
				c.errf("LT006", fieldPos(f, e.val, "type"), pp+".type", "invalid edge property type: %v", err)
			} else {
				prop.Type = tr
			}
		}
		if prop.Type.Base == TVector {
			c.errf("LT006", fieldPos(f, e.val, "type"), pp+".type", "vector properties are not supported on link types")
		}
		if prop.Type.Base != "" {
			if prop.ValueType != "" {
				vt, ok := c.out.ValueTypes[prop.ValueType]
				switch {
				case !ok:
					c.errf("LT006", fieldPos(f, e.val, "valueType"), pp, "valueType %q not found", prop.ValueType)
				case vt.BaseType != prop.Type.Base:
					c.errf("LT006", fieldPos(f, e.val, "valueType"), pp, "valueType %q baseType %s != %s", prop.ValueType, vt.BaseType, prop.Type)
				}
			}
			for _, is := range checkConstraints(prop.Type.Base, prop.Constraints) {
				c.errf(is.code, fieldPos(f, e.val, "constraints"), pp+".constraints", "%s", is.msg)
			}
			if e.val.Kind == yaml.MappingNode && fieldNode(e.val, "fields") != nil {
				prop.Fields, prop.FieldOrder = c.compileStructFields(f, e.val, pp, prop.Type, 1)
			}
		}
		col := ToSnake(name)
		if lt.JoinTable != nil && lt.JoinTable.ColumnMapping[name] != "" {
			col = lt.JoinTable.ColumnMapping[name]
		}
		prop.Column = col
		if other, ok := owner[col]; ok {
			c.errf("LT006", prop.Pos, pp, "edge properties %q and %q both map to column %q", other, name, col)
			continue
		}
		owner[col] = name
		lt.Properties[name] = prop
		lt.PropertyOrder = append(lt.PropertyOrder, name)
	}
	if lt.JoinTable != nil {
		for prop := range lt.JoinTable.ColumnMapping {
			if lt.Properties[prop] == nil {
				c.errf("LT006", posOf(f, n), p+".joinTable.columnMapping."+prop, "columnMapping references unknown edge property %q", prop)
			}
		}
	}
	c.checkLinkPropertyMaskingPolicies(f, n, p, lt)
}
