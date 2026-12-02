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
	c.checkKeys(f, n, p, "apiName", "displayName", "properties")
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
	it := &InterfaceType{APIName: r.APIName, DisplayName: r.DisplayName, Properties: map[string]*Property{}, Pos: posOf(f, n)}
	if it.DisplayName == "" {
		it.DisplayName = r.APIName
	}
	c.out.InterfaceTypes[r.APIName] = it
	c.compileInterfaceProperties(f, n, p, it)
}

// compileInterfaceProperties mirrors compileProperties but restricts property types to scalars
// (IF002): an interface is a contract queries and action parameters can rely on across several
// object types, so it cannot carry an objectRef, array, struct, or derivedFrom vector — those are
// meaningful only in the context of one concrete table.
func (c *compiler) compileInterfaceProperties(f string, n *yaml.Node, p string, it *InterfaceType) {
	propsNode := fieldNode(n, "properties")
	if propsNode == nil || propsNode.Kind != yaml.MappingNode || len(propsNode.Content) == 0 {
		c.warnf("IF003", fieldPos(f, n, "properties"), p, "interface %q has no properties; it cannot be used to filter or narrow a query", it.APIName)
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
			c.checkKeys(f, e.val, pp, "type", "required", "valueType", "constraints", "sensitivity")
			if !c.decode(f, e.val, &rp, pp) {
				continue
			}
		}
		prop := &Property{APIName: name, Required: rp.Required, ValueType: rp.ValueType,
			Constraints: rp.Constraints, Sensitivity: Sensitivity(rp.Sensitivity), Pos: posOf(f, e.key)}
		if prop.Sensitivity == "" {
			prop.Sensitivity = SensInternal
		} else if !prop.Sensitivity.Valid() {
			c.errf("OT012", fieldPos(f, e.val, "sensitivity"), pp+".sensitivity", "sensitivity must be one of PUBLIC, INTERNAL, CONFIDENTIAL, RESTRICTED; got %q", prop.Sensitivity)
		}
		tr, err := ParseTypeRef(rp.Type)
		switch {
		case err != nil:
			c.errf("IF002", fieldPos(f, e.val, "type"), pp+".type", "invalid property type: %v", err)
		case !tr.Base.IsScalar():
			c.errf("IF002", fieldPos(f, e.val, "type"), pp+".type",
				"interface properties must be scalar (string, integer, long, double, decimal, boolean, date or timestamp); got %q", rp.Type)
		default:
			prop.Type = tr
			if prop.ValueType != "" {
				if vt, ok := c.out.ValueTypes[prop.ValueType]; !ok || vt.BaseType != tr.Base {
					c.errf("OT003", fieldPos(f, e.val, "valueType"), pp, "valueType %q not found or has a different baseType", prop.ValueType)
				}
			}
			for _, is := range checkConstraints(tr.Base, rp.Constraints) {
				c.errf(is.code, fieldPos(f, e.val, "constraints"), pp+".constraints", "%s", is.msg)
			}
		}
		it.Properties[name] = prop
		it.PropertyOrder = append(it.PropertyOrder, name)
	}
}

// checkImplements validates ot.Implements (set on ot already) against known interfaces: IM001 for
// an unknown name, IM002 for every interface property ot does not satisfy. Run after
// compileProperties so ot.Properties is populated.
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
			case op.Type.Base != ip.Type.Base || op.Type.Dim != ip.Type.Dim:
				c.errf("IM002", pos, p+".implements", "%s.%s is %s, but interface %q declares it as %s", ot.APIName, pname, op.Type, name, ip.Type)
			case ip.Required && !op.Required:
				c.errf("IM002", pos, p+".implements", "interface %q requires %q to be required on %s", name, pname, ot.APIName)
			}
		}
	}
}
