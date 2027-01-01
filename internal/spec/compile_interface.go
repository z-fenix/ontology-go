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
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "extends", "properties", "links")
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
		APIName:          r.APIName,
		DisplayName:      r.DisplayName,
		Description:      r.Description,
		I18n:             r.I18n,
		Status:           SemanticStatus(strings.ToUpper(strings.TrimSpace(r.Status))),
		DeprecatedReason: strings.TrimSpace(r.DeprecatedReason),
		ReplacedBy:       strings.TrimSpace(r.ReplacedBy),
		SunsetAt:         strings.TrimSpace(r.SunsetAt),
		Extends:          r.Extends,
		Properties:       map[string]*Property{},
		Links:            r.Links,
		Pos:              posOf(f, n),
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
		if len(it.Links) == 0 && len(it.Extends) == 0 {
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
			c.checkKeys(f, e.val, pp, "displayName", "description", "i18n", "status", "deprecatedReason", "replacedBy", "sunsetAt", "aliases", "aiHints", "type", "required", "sharedProperty", "valueType", "constraints", "mediaConstraint", "sensitivity", "renderHints", "fields", "timeseries")
			if !c.decode(f, e.val, &rp, pp) {
				continue
			}
		}
		prop := &Property{APIName: name, DisplayName: rp.DisplayName, Description: rp.Description, I18n: rp.I18n,
			Status:           SemanticStatus(strings.ToUpper(strings.TrimSpace(rp.Status))),
			DeprecatedReason: strings.TrimSpace(rp.DeprecatedReason), ReplacedBy: strings.TrimSpace(rp.ReplacedBy),
			SunsetAt: strings.TrimSpace(rp.SunsetAt),
			Aliases:  normalizeAliases(rp.Aliases), AIHints: strings.TrimSpace(rp.AIHints),
			Required: rp.Required, ValueType: rp.ValueType,
			Constraints: rp.Constraints, MediaConstraint: rp.MediaConstraint, Sensitivity: Sensitivity(rp.Sensitivity), RenderHints: rp.RenderHints, TimeSeries: rp.TimeSeries, Pos: posOf(f, e.key)}
		if !prop.Status.Valid() {
			c.errf("OT034", fieldPos(f, e.val, "status"), pp+".status", "interface property status must be EXPERIMENTAL, ACTIVE, or DEPRECATED; got %q", rp.Status)
		}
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
			c.validateRenderHints(f, e.val, pp+".renderHints", prop.Type, prop.RenderHints)
			c.validateMediaConstraint(f, e.val, pp+".mediaConstraint", prop.Type, prop.MediaConstraint)
			if e.val.Kind == yaml.MappingNode && fieldNode(e.val, "fields") != nil {
				prop.Fields, prop.FieldOrder = c.compileStructFields(f, e.val, pp, prop.Type, 1)
			}
		}
		it.Properties[name] = prop
		it.PropertyOrder = append(it.PropertyOrder, name)
	}
}

// resolveInterfaceInheritance validates InterfaceType.Extends (multiple-inheritance DAG),
// detects unknown parents and cycles (IF005), merges inherited properties and links with diamond
// deduplication and covariant narrowing checks (IF006), and expands ObjectType.Implements into
// its transitive closure so all polymorphic queries, ObjectSets, actions, GraphQL, and SDKs
// inherit sub-interface polymorphism automatically.
func (c *compiler) resolveInterfaceInheritance() {
	if len(c.out.InterfaceTypes) == 0 {
		return
	}
	names := keys(c.out.InterfaceTypes)

	// 1. Validate parent references and detect duplicates / self-inheritance (IF005).
	for _, iname := range names {
		it := c.out.InterfaceTypes[iname]
		seen := map[string]bool{}
		for _, parent := range it.Extends {
			ep := "interfaceTypes." + iname + ".extends"
			if parent == iname {
				c.errf("IF005", it.Pos, ep, "interface %q cannot extend itself", iname)
				continue
			}
			if seen[parent] {
				c.errf("IF005", it.Pos, ep, "interface %q lists parent %q more than once in extends", iname, parent)
				continue
			}
			seen[parent] = true
			if _, ok := c.out.InterfaceTypes[parent]; !ok {
				c.errf("IF005", it.Pos, ep, "interface %q extends unknown interface %q%s", iname, parent, didYouMean(parent, names))
			}
		}
	}

	// 2. Topological sort + DFS cycle detection (IF005).
	state := map[string]int{} // 0=unvisited, 1=visiting, 2=done
	inCycle := map[string]bool{}
	var topo []string
	var visit func(name string, stack []string)
	visit = func(name string, stack []string) {
		state[name] = 1
		it := c.out.InterfaceTypes[name]
		for _, parent := range it.Extends {
			if _, ok := c.out.InterfaceTypes[parent]; !ok || parent == name {
				continue
			}
			if state[parent] == 1 {
				cyclePath := append(append([]string{}, stack...), name, parent)
				c.errf("IF005", it.Pos, "interfaceTypes."+name+".extends",
					"circular interface inheritance detected: %s", strings.Join(cyclePath, " -> "))
				inCycle[name] = true
				inCycle[parent] = true
				continue
			}
			if state[parent] == 0 {
				visit(parent, append(stack, name))
			}
		}
		state[name] = 2
		topo = append(topo, name)
	}
	for _, name := range names {
		if state[name] == 0 {
			visit(name, nil)
		}
	}

	// 3. Populate Ancestors in topological order (parents before children).
	for _, name := range topo {
		if inCycle[name] {
			continue
		}
		it := c.out.InterfaceTypes[name]
		if len(it.Extends) == 0 {
			continue
		}
		ancSeen := map[string]bool{}
		var ancestors []string
		addAnc := func(a string) {
			if !ancSeen[a] && a != name {
				ancSeen[a] = true
				ancestors = append(ancestors, a)
			}
		}
		for _, parent := range it.Extends {
			pit := c.out.InterfaceTypes[parent]
			if pit == nil || inCycle[parent] {
				continue
			}
			for _, gp := range pit.Ancestors {
				addAnc(gp)
			}
			addAnc(parent)
		}
		it.Ancestors = ancestors
	}

	// 4. Expand ObjectType.Implements into transitive closure (direct + all ancestors).
	for _, otName := range keys(c.out.ObjectTypes) {
		ot := c.out.ObjectTypes[otName]
		if ot == nil || len(ot.Implements) == 0 {
			continue
		}
		direct := append([]string(nil), ot.Implements...)
		seen := map[string]bool{}
		var full []string
		addImpl := func(iface string) {
			if !seen[iface] {
				seen[iface] = true
				full = append(full, iface)
			}
		}
		for _, iface := range direct {
			addImpl(iface)
			if it := c.out.InterfaceTypes[iface]; it != nil {
				for _, anc := range it.Ancestors {
					addImpl(anc)
				}
			}
		}
		if len(full) > len(direct) {
			ot.DirectImplements = direct
			ot.Implements = full
		}
	}

	// 5. Merge inherited properties and links top-down in topological order (parents before children).
	for _, name := range topo {
		if inCycle[name] {
			continue
		}
		it := c.out.InterfaceTypes[name]
		if len(it.Extends) == 0 {
			continue
		}

		// Collect merged inherited properties across all parents (diamond dedup + conflict detection IF006).
		inheritedProps := map[string]*Property{}
		var inheritedPropOrder []string
		for _, parent := range it.Extends {
			pit := c.out.InterfaceTypes[parent]
			if pit == nil || inCycle[parent] {
				continue
			}
			for _, pname := range pit.PropertyOrder {
				pp := pit.Properties[pname]
				if pp == nil {
					continue
				}
				origin := pp.InheritedFrom
				if origin == "" {
					origin = parent
				}
				if existing, dup := inheritedProps[pname]; dup {
					if errMsg := checkInheritedPropCompat(existing, pp); errMsg != "" {
						c.errf("IF006", it.Pos, "interfaceTypes."+name+".extends",
							"inherited property %q conflicts between parent interfaces (%s vs %s): %s",
							pname, existing.InheritedFrom, origin, errMsg)
						continue
					}
					if pp.Required && !existing.Required {
						existing.Required = true
					}
					continue
				}
				cp := *pp
				cp.InheritedFrom = origin
				inheritedProps[pname] = &cp
				inheritedPropOrder = append(inheritedPropOrder, pname)
			}
		}

		// Merge own properties over inherited properties (covariant required tightening allowed; weakening -> IF006).
		finalProps := make(map[string]*Property, len(inheritedProps)+len(it.Properties))
		var finalOrder []string
		for _, pname := range inheritedPropOrder {
			inh := inheritedProps[pname]
			if own, overrides := it.Properties[pname]; overrides {
				if errMsg := checkInheritedPropCompat(inh, own); errMsg != "" {
					c.errf("IF006", own.Pos, "interfaceTypes."+name+".properties."+pname,
						"property %q conflicts with inherited definition from %q: %s", pname, inh.InheritedFrom, errMsg)
				} else if inh.Required && !own.Required {
					c.errf("IF006", own.Pos, "interfaceTypes."+name+".properties."+pname,
						"property %q cannot relax required: true inherited from interface %q", pname, inh.InheritedFrom)
				}
				finalProps[pname] = own
			} else {
				finalProps[pname] = inh
			}
			finalOrder = append(finalOrder, pname)
		}
		for _, pname := range it.PropertyOrder {
			if _, already := finalProps[pname]; !already {
				finalProps[pname] = it.Properties[pname]
				finalOrder = append(finalOrder, pname)
			}
		}
		it.Properties = finalProps
		it.PropertyOrder = finalOrder

		// Merge inherited links across all parents with diamond dedup and covariant target narrowing.
		inheritedLinks := map[string]InterfaceLink{}
		var inheritedLinkOrder []string
		for _, parent := range it.Extends {
			pit := c.out.InterfaceTypes[parent]
			if pit == nil || inCycle[parent] {
				continue
			}
			for _, pl := range pit.Links {
				origin := pl.InheritedFrom
				if origin == "" {
					origin = parent
				}
				if existing, dup := inheritedLinks[pl.APIName]; dup {
					if existing.Cardinality != pl.Cardinality {
						c.errf("IF006", it.Pos, "interfaceTypes."+name+".extends",
							"inherited link %q has conflicting cardinalities (%s vs %s) across parents",
							pl.APIName, existing.Cardinality, pl.Cardinality)
						continue
					}
					narrower, ok := c.narrowerLinkTarget(existing.Target, pl.Target)
					if !ok {
						c.errf("IF006", it.Pos, "interfaceTypes."+name+".extends",
							"inherited link %q has incompatible targets (%s vs %s) across parents",
							pl.APIName, existing.Target, pl.Target)
						continue
					}
					existing.Target = narrower
					inheritedLinks[pl.APIName] = existing
					continue
				}
				cp := pl
				cp.InheritedFrom = origin
				inheritedLinks[pl.APIName] = cp
				inheritedLinkOrder = append(inheritedLinkOrder, pl.APIName)
			}
		}

		ownLinks := map[string]InterfaceLink{}
		for _, ol := range it.Links {
			ownLinks[ol.APIName] = ol
		}
		var finalLinks []InterfaceLink
		addedLinks := map[string]bool{}
		for _, lname := range inheritedLinkOrder {
			inh := inheritedLinks[lname]
			if own, overrides := ownLinks[lname]; overrides {
				if inh.Cardinality != own.Cardinality {
					c.errf("IF006", it.Pos, "interfaceTypes."+name+".links."+lname,
						"link %q cannot change cardinality %s inherited from %q to %s", lname, inh.Cardinality, inh.InheritedFrom, own.Cardinality)
				} else if !c.isLinkTargetAssignable(own.Target, inh.Target) {
					c.errf("IF006", it.Pos, "interfaceTypes."+name+".links."+lname,
						"link %q target %q does not covariantly satisfy target %q inherited from %q", lname, own.Target, inh.Target, inh.InheritedFrom)
				}
				finalLinks = append(finalLinks, own)
			} else {
				finalLinks = append(finalLinks, inh)
			}
			addedLinks[lname] = true
		}
		for _, ol := range it.Links {
			if !addedLinks[ol.APIName] {
				finalLinks = append(finalLinks, ol)
				addedLinks[ol.APIName] = true
			}
		}
		it.Links = finalLinks

		if len(it.Properties) == 0 && len(it.Links) == 0 {
			c.warnf("IF003", it.Pos, "interfaceTypes."+name, "interface %q has no properties; it cannot be used to filter or narrow a query", it.APIName)
		}
	}
}

func checkInheritedPropCompat(a, b *Property) string {
	if a.Type.String() != b.Type.String() {
		return a.Type.String() + " vs " + b.Type.String()
	}
	if a.Type.Base == TStruct {
		if err := structFieldsCompatible(a.Fields, b.Fields); err != nil {
			return err.Error()
		}
	}
	return ""
}

// isLinkTargetAssignable reports whether subTarget is equal to or covariantly narrower than superTarget.
func (c *compiler) isLinkTargetAssignable(subTarget, superTarget string) bool {
	if subTarget == superTarget {
		return true
	}
	if !strings.HasPrefix(superTarget, "@") {
		return false // concrete ObjectType cannot be narrowed to a different concrete ObjectType
	}
	superIf := strings.TrimPrefix(superTarget, "@")
	if strings.HasPrefix(subTarget, "@") {
		subIf := strings.TrimPrefix(subTarget, "@")
		if sit := c.out.InterfaceTypes[subIf]; sit != nil {
			return sit.ExtendsInterface(superIf)
		}
		return false
	}
	if ot := c.out.ObjectTypes[subTarget]; ot != nil {
		return ot.ImplementsInterface(superIf)
	}
	return false
}

func (c *compiler) narrowerLinkTarget(a, b string) (string, bool) {
	if c.isLinkTargetAssignable(a, b) {
		return a, true
	}
	if c.isLinkTargetAssignable(b, a) {
		return b, true
	}
	return "", false
}

// checkInterfaceLinks validates interfaceType.links after all object types and interfaces exist.
func (c *compiler) checkInterfaceLinks() {
	for _, iname := range keys(c.out.InterfaceTypes) {
		if strings.Contains(iname, ".") {
			continue // imported upstream interface links were validated in their provider ontology
		}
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
			if !c.checkImportedAssetRef(pos, p+".implements", "interfaceType", name) {
				c.errf("IM001", pos, p+".implements", "object type %q implements unknown interface %q%s", ot.APIName, name, didYouMean(name, keys(c.out.InterfaceTypes)))
			}
			continue
		}
		if strings.Contains(name, ".") && ot.IsVirtual() {
			c.errf("FD003", pos, p+".implements", "virtual object type %q cannot implement imported cross-ontology interface %q", ot.APIName, name)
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
				if nav.TargetOntology == "" {
					tgtOT := c.out.ObjectTypes[nav.Target]
					if tgtOT == nil || !tgtOT.ImplementsInterface(targetIf) {
						c.errf("IM002", pos, p+".implements", "link %s.%s targets %s, which does not implement %s required by interface %q",
							ot.APIName, il.APIName, nav.Target, il.Target, name)
					}
				} else {
					alias, bareIf, hasDot := strings.Cut(targetIf, ".")
					up := c.importByAlias[alias]
					if !hasDot || up == nil || up.APIName != nav.TargetOntology || up.ObjectTypes[nav.Target] == nil || !up.ObjectTypes[nav.Target].ImplementsInterface(bareIf) {
						c.errf("IM002", pos, p+".implements", "link %s.%s targets %s.%s, which does not implement %s required by interface %q",
							ot.APIName, il.APIName, nav.TargetOntology, nav.Target, il.Target, name)
					}
				}
			} else if alias, bareOT, hasDot := strings.Cut(il.Target, "."); hasDot {
				up := c.importByAlias[alias]
				if up == nil || nav.TargetOntology != up.APIName || nav.Target != bareOT {
					c.errf("IM002", pos, p+".implements", "link %s.%s targets %s (ontology %q), but imported interface %q requires target %s",
						ot.APIName, il.APIName, nav.Target, nav.TargetOntology, name, il.Target)
				}
			} else if nav.TargetOntology != "" || nav.Target != il.Target {
				c.errf("IM002", pos, p+".implements", "link %s.%s targets %s, but interface %q requires target %s",
					ot.APIName, il.APIName, nav.Target, name, il.Target)
			}
		}
	}
}
