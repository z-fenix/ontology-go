package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// checkHealthChecks validates declarative Data Health checks on an ObjectType (HC001..HC004).
func (c *compiler) checkHealthChecks(f string, n *yaml.Node, p string, ot *ObjectType) {
	if ot.HealthChecks == nil {
		return
	}
	hc := ot.HealthChecks
	hn := fieldNode(n, "healthChecks")
	hp := p + ".healthChecks"
	if hn != nil {
		c.checkKeys(f, hn, hp, "freshness", "completeness", "referentialIntegrity", "uniqueness")
	}

	if hc.Freshness != nil {
		if hc.Freshness.MaxSyncLagMinutes <= 0 {
			c.errf("HC001", posOf(f, hn), hp+".freshness.maxSyncLagMinutes", "maxSyncLagMinutes must be > 0")
		}
		if !hc.Freshness.Severity.Valid() {
			c.errf("HC001", posOf(f, hn), hp+".freshness.severity", "invalid health severity %q", hc.Freshness.Severity)
		}
		hc.Freshness.Severity = hc.Freshness.Severity.Effective()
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
		if !chk.Severity.Valid() {
			c.errf("HC002", posOf(f, hn), cp+".severity", "invalid health severity %q", chk.Severity)
		}
		chk.Severity = chk.Severity.Effective()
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
		if !chk.Severity.Valid() {
			c.errf("HC003", posOf(f, hn), rp+".severity", "invalid health severity %q", chk.Severity)
		}
		chk.Severity = chk.Severity.Effective()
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
		if !chk.Severity.Valid() {
			c.errf("HC004", posOf(f, hn), up+".severity", "invalid health severity %q", chk.Severity)
		}
		chk.Severity = chk.Severity.Effective()
	}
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
			c.checkKeys(f, e.val, pp, "displayName", "description", "i18n", "type", "required", "sharedProperty", "valueType", "constraints", "sensitivity", "markings", "fields")
			if !c.decode(f, e.val, &rp, pp) {
				continue
			}
		}
		prop := &Property{
			APIName:     name,
			DisplayName: rp.DisplayName,
			Description: rp.Description,
			I18n:        rp.I18n,
			Required:    rp.Required,
			ValueType:   rp.ValueType,
			Constraints: rp.Constraints,
			Sensitivity: Sensitivity(rp.Sensitivity),
			Markings:    c.compileMarkings(f, e.val, pp+".markings", rp.Markings),
			Pos:         posOf(f, e.key),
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
				prop.Fields, prop.FieldOrder = c.compileStructFields(f, e.val, pp, prop.Type.Base, 1)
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
}
