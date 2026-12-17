// Package spec: compile_interface.go compiles interfaceType/interfaceTypes blocks (Spec 7.2) and
// checks that an object type's `implements` list is satisfied.
package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// compileInterfaceType compiles one interfaceType block into c.out.InterfaceTypes.
func (c *compiler) compileInterfaceType(l located[rawInterfaceType]) {
	r, f, n := l.v, l.file, l.node
	p := "interfaceTypes." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "properties", "links")
	if !reTypeName.MatchString(r.APIName) {
		c.errf("G003", fieldPos(f, n, "apiName"), p+".apiName", "interface type apiName %q must match %s", r.APIName, reTypeName)
	}
	if c.out.InterfaceTypes == nil {
		c.out.InterfaceTypes = map[string]*InterfaceType{}
	}
	if prev, ok := c.out.InterfaceTypes[r.APIName]; ok {
		c.errf("IF001", posOf(f, n), p, "duplicate interface type %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}
	it := &InterfaceType{
		APIName:     r.APIName,
		DisplayName: r.DisplayName,
		Description: r.Description,
		I18n:        r.I18n,
		Properties:  map[string]*Property{},
		Links:       r.Links,
		Pos:         posOf(f, n),
	}
	if it.DisplayName == "" {
		it.DisplayName = r.APIName
	}
	c.out.InterfaceTypes[r.APIName] = it
	c.compileInterfaceProperties(f, n, p, it)
}

// compileInterfaceProperties compiles interface properties (Interfaces v2: scalar, array, geopoint,
// attachment, struct, and sharedProperty inheritance are allowed; vector and derived are forbidden).
func (c *compiler) compileInterfaceProperties(f string, n *yaml.Node, p string, it *InterfaceType) {
	propsNode := fieldNode(n, "properties")
	if propsNode == nil || propsNode.Kind != yaml.MappingNode || len(propsNode.Content) == 0 {
		if len(it.Links) == 0 {
			c.warnf("IF003", fieldPos(f, n, "properties"), p, "interface %q has no properties; it cannot be used to filter or narrow a query", it.APIName)
		}
		return
	}
	for _, e := range mapEntries(propsNode) {
		name := e.key.Value
		pp := p + ".properties." + name
		if strings.HasPrefix(name, "_") {
			c.errf("G004", posOf(f, e.key), pp, "property name %q is reserved: names starting with '_' are system columns", name)
			continue
		}
		if !reMemberName.MatchString(name) {
			c.errf("G003", posOf(f, e.key), pp, "property name %q must match %s", name, reMemberName)
		}
		if _, dup := it.Properties[name]; dup {
			c.errf("G002", posOf(f, e.key), pp, "duplicate property %q", name)
			continue
		}
		var rp rawProperty
		if e.val.Kind == yaml.ScalarNode {
			rp.Type = e.val.Value
		} else {
			c.checkKeys(f, e.val, pp, "displayName", "description", "i18n", "type", "required", "sharedProperty", "valueType", "constraints", "sensitivity", "fields")
			if !c.decode(f, e.val, &rp, pp) {
				continue
			}
		}
		prop := &Property{APIName: name, DisplayName: rp.DisplayName, Description: rp.Description, I18n: rp.I18n,
			Required: rp.Required, ValueType: rp.ValueType,
			Constraints: rp.Constraints, Sensitivity: Sensitivity(rp.Sensitivity), Pos: posOf(f, e.key)}
		hasSharedType := c.resolveSharedProperty(f, e.val, pp, &rp, prop)
		if prop.Sensitivity == "" {
			prop.Sensitivity = SensInternal
		} else if !prop.Sensitivity.Valid() {
			c.errf("OT012", fieldPos(f, e.val, "sensitivity"), pp+".sensitivity", "sensitivity must be one of PUBLIC, INTERNAL, CONFIDENTIAL, RESTRICTED; got %q", prop.Sensitivity)
		}
		if !hasSharedType {
			tr, err := ParseTypeRef(rp.Type)
			switch {
			case err != nil:
				c.errf("IF002", fieldPos(f, e.val, "type"), pp+".type", "invalid property type: %v", err)
			case tr.Base == TVector:
				c.errf("IF002", fieldPos(f, e.val, "type"), pp+".type", "interface properties cannot have vector type %q", rp.Type)
			default:
				prop.Type = tr
			}
		}
		if prop.Type.Base != "" {
			if prop.ValueType != "" {
				if vt, ok := c.out.ValueTypes[prop.ValueType]; !ok || vt.BaseType != prop.Type.Base {
					c.errf("OT003", fieldPos(f, e.val, "valueType"), pp, "valueType %q not found or has a different baseType", prop.ValueType)
				}
			}
			for _, is := range checkConstraints(prop.Type.Base, prop.Constraints) {
				c.errf(is.code, fieldPos(f, e.val, "constraints"), pp+".constraints", "%s", is.msg)
			}
			if e.val.Kind == yaml.MappingNode && fieldNode(e.val, "fields") != nil {
				prop.Fields, prop.FieldOrder = c.compileStructFields(f, e.val, pp, prop.Type.Base, 1)
			}
		}
		it.Properties[name] = prop
		it.PropertyOrder = append(it.PropertyOrder, name)
	}
}

// checkInterfaceLinks validates interfaceType.links after all object types and interfaces exist.
func (c *compiler) checkInterfaceLinks() {
	for _, iname := range keys(c.out.InterfaceTypes) {
		it := c.out.InterfaceTypes[iname]
		seen := map[string]bool{}
		for i, il := range it.Links {
			lp := "interfaceTypes." + iname + ".links"
			if !reMemberName.MatchString(il.APIName) {
				c.errf("IF004", it.Pos, lp, "interface link #%d apiName %q must match %s", i, il.APIName, reMemberName)
				continue
			}
			if _, clash := it.Properties[il.APIName]; clash {
				c.errf("IF004", it.Pos, lp+"."+il.APIName, "interface link %q conflicts with a property of %s", il.APIName, iname)
				continue
			}
			if seen[il.APIName] {
				c.errf("IF004", it.Pos, lp+"."+il.APIName, "duplicate interface link %q on %s", il.APIName, iname)
				continue
			}
			seen[il.APIName] = true
			if il.Cardinality != CardOne && il.Cardinality != CardMany {
				c.errf("IF004", it.Pos, lp+"."+il.APIName+".cardinality", "cardinality must be ONE or MANY; got %q", il.Cardinality)
			}
			if strings.HasPrefix(il.Target, "@") {
				targetIf := strings.TrimPrefix(il.Target, "@")
				if _, ok := c.out.InterfaceTypes[targetIf]; !ok {
					c.errf("IF004", it.Pos, lp+"."+il.APIName+".target", "interface link target %q references unknown interface%s",
						il.Target, didYouMean(targetIf, keys(c.out.InterfaceTypes)))
				}
			} else if _, ok := c.out.ObjectTypes[il.Target]; !ok {
				c.errf("IF004", it.Pos, lp+"."+il.APIName+".target", "interface link target %q references unknown objectType%s",
					il.Target, didYouMean(il.Target, keys(c.out.ObjectTypes)))
			}
		}
	}
}

// checkImplements validates ot.Implements against known interfaces: IM001 for an unknown name,
// IM002 for every interface property or link ot does not satisfy. Run after compileLinkType so
// both ot.Properties and c.out.LinkTypes are populated.
func (c *compiler) checkImplements(f string, n *yaml.Node, p string, ot *ObjectType, names []string) {
	pos := fieldPos(f, n, "implements")
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			c.errf("IM001", pos, p+".implements", "object type %q implements %q more than once", ot.APIName, name)
			continue
		}
		seen[name] = true
		it, ok := c.out.InterfaceTypes[name]
		if !ok {
			c.errf("IM001", pos, p+".implements", "object type %q implements unknown interface %q%s", ot.APIName, name, didYouMean(name, keys(c.out.InterfaceTypes)))
			continue
		}
		for _, pname := range it.PropertyOrder {
			ip := it.Properties[pname]
			op, ok := ot.Properties[pname]
			switch {
			case !ok:
				c.errf("IM002", pos, p+".implements", "object type %q implements %q but has no property %q", ot.APIName, name, pname)
			case op.Type.String() != ip.Type.String():
				c.errf("IM002", pos, p+".implements", "%s.%s is %s, but interface %q declares it as %s", ot.APIName, pname, op.Type, name, ip.Type)
			case ip.Required && !op.Required:
				c.errf("IM002", pos, p+".implements", "interface %q requires %q to be required on %s", name, pname, ot.APIName)
			default:
				if ip.Type.Base == TStruct {
					if err := structFieldsCompatible(ip.Fields, op.Fields); err != nil {
						c.errf("IM002", pos, p+".implements", "%s.%s does not satisfy interface %q struct contract: %v", ot.APIName, pname, name, err)
					}
				}
			}
		}
		for _, il := range it.Links {
			nav, ok := c.out.Navigate(ot.APIName, il.APIName)
			if !ok {
				c.errf("IM002", pos, p+".implements", "object type %q implements %q but has no link %q", ot.APIName, name, il.APIName)
				continue
			}
			wantMany := il.Cardinality == CardMany
			if nav.Many != wantMany {
				c.errf("IM002", pos, p+".implements", "link %s.%s has cardinalityMANY=%v, but interface %q requires %s",
					ot.APIName, il.APIName, nav.Many, name, il.Cardinality)
				continue
			}
			if strings.HasPrefix(il.Target, "@") {
				targetIf := strings.TrimPrefix(il.Target, "@")
				tgtOT := c.out.ObjectTypes[nav.Target]
				if tgtOT == nil || !tgtOT.ImplementsInterface(targetIf) {
					c.errf("IM002", pos, p+".implements", "link %s.%s targets %s, which does not implement %s required by interface %q",
						ot.APIName, il.APIName, nav.Target, il.Target, name)
				}
			} else if nav.Target != il.Target {
				c.errf("IM002", pos, p+".implements", "link %s.%s targets %s, but interface %q requires target %s",
					ot.APIName, il.APIName, nav.Target, name, il.Target)
			}
		}
	}
}
