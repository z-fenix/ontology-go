package spec

import (
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// RePurposeCode constrains PBAC compliance purpose codes (e.g. SAFETY_AUDIT, MAINTENANCE_OPS).
var RePurposeCode = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,63}$`)

func (c *compiler) normalizePurposeList(code string, pos SourcePos, path string, raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if !RePurposeCode.MatchString(trimmed) {
			c.errf(code, pos, path, "invalid compliance purpose code %q (must match %s)", entry, RePurposeCode)
			continue
		}
		if seen[trimmed] {
			c.errf(code, pos, path, "duplicate compliance purpose %q in allowedPurposes", trimmed)
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func (c *compiler) checkObjectTypePurposeBinding(f string, n *yaml.Node, p string, ot *ObjectType, rawRequirePurpose *bool) {
	if ot == nil {
		return
	}
	if len(ot.AllowedPurposes) > 0 {
		ot.AllowedPurposes = c.normalizePurposeList("OT047", fieldPos(f, n, "allowedPurposes"), p+".allowedPurposes", ot.AllowedPurposes)
		if rawRequirePurpose != nil && !*rawRequirePurpose {
			c.errf("OT047", fieldPos(f, n, "requirePurpose"), p+".requirePurpose",
				"objectType %s cannot set requirePurpose: false while declaring allowedPurposes", ot.APIName)
		}
		ot.RequirePurpose = true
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
		if prop == nil {
			continue
		}
		pp := p + ".properties." + propName
		var propNode *yaml.Node
		if propsNode != nil {
			propNode = fieldNode(propsNode, propName)
		}
		var explicitFalse bool
		if propNode != nil {
			if rn := fieldNode(propNode, "requirePurpose"); rn != nil && strings.EqualFold(strings.TrimSpace(rn.Value), "false") {
				explicitFalse = true
			}
		}
		if len(prop.AllowedPurposes) > 0 {
			pos := prop.Pos
			if propNode != nil {
				pos = fieldPos(f, propNode, "allowedPurposes")
			}
			prop.AllowedPurposes = c.normalizePurposeList("OT047", pos, pp+".allowedPurposes", prop.AllowedPurposes)
			if explicitFalse {
				c.errf("OT047", fieldPos(f, propNode, "requirePurpose"), pp+".requirePurpose",
					"property %s.%s cannot set requirePurpose: false while declaring allowedPurposes", ot.APIName, propName)
			} else {
				prop.RequirePurpose = true
			}
		}
		if !prop.RequirePurpose {
			continue
		}
		pos := prop.Pos
		if propNode != nil {
			pos = fieldPos(f, propNode, "requirePurpose")
		}
		if propName == ot.PrimaryKey {
			c.errf("OT047", pos, pp+".requirePurpose",
				"requirePurpose cannot be declared on primaryKey property %s.%s", ot.APIName, propName)
		}
		if prop.Type.Base == TVector {
			c.errf("OT047", pos, pp+".requirePurpose",
				"requirePurpose cannot be declared on vector property %s.%s", ot.APIName, propName)
		}
		if textFields[propName] {
			c.errf("OT047", pos, pp+".requirePurpose",
				"property %s.%s with requirePurpose cannot be included in search.textFields", ot.APIName, propName)
		}
		if derivedFromTargets[propName] {
			c.errf("OT047", pos, pp+".requirePurpose",
				"property %s.%s with requirePurpose cannot be referenced by vector derivedFrom", ot.APIName, propName)
		}
	}
}

func (c *compiler) checkAutomationPurposeBinding(f string, n *yaml.Node, p string, at *AutomationType) {
	if at == nil {
		return
	}
	purpose := strings.TrimSpace(at.Purpose)
	at.Purpose = purpose
	if purpose != "" && !RePurposeCode.MatchString(purpose) {
		c.errf("AU012", fieldPos(f, n, "purpose"), p+".purpose",
			"automation %q declares invalid purpose %q (must match %s)", at.APIName, purpose, RePurposeCode)
		return
	}

	touched := map[string]*ObjectType{}
	addOT := func(name string) {
		if ot := c.out.ObjectTypes[name]; ot != nil {
			touched[ot.APIName] = ot
		}
	}
	addIface := func(iface string) {
		if iface == "" {
			return
		}
		for _, ot := range c.out.ObjectTypes {
			if ot != nil && ot.ImplementsInterface(iface) {
				touched[ot.APIName] = ot
			}
		}
	}
	addAction := func(actionName string) {
		act := c.out.ActionTypes[actionName]
		if act == nil {
			return
		}
		for _, param := range act.Parameters {
			if param != nil {
				addOT(param.Type.ObjectType)
				addIface(param.Type.Interface)
			}
		}
		for _, r := range act.Rules {
			addOT(r.ObjectType)
		}
	}

	if ev := at.Trigger.Event; ev != nil {
		addOT(ev.ObjectType)
		addIface(ev.InterfaceType)
	}
	if osTr := at.Trigger.ObjectSet; osTr != nil {
		addOT(osTr.ObjectType)
		addIface(osTr.InterfaceType)
	}
	if ts := at.Trigger.TimeSeries; ts != nil {
		addOT(ts.ObjectType)
	}
	if gf := at.Trigger.Geofence; gf != nil {
		addOT(gf.ObjectType)
		addOT(gf.ZoneObjectType)
	}
	if sc := at.Trigger.Schedule; sc != nil && sc.ObjectSet != nil {
		addOT(sc.ObjectSet.ObjectType)
		addIface(sc.ObjectSet.InterfaceType)
	}
	if pe := at.Trigger.PlatformEvent; pe != nil && pe.ObjectType != "" {
		addOT(pe.ObjectType)
	}
	if at.Action.Type != "" {
		addAction(at.Action.Type)
	}
	for _, st := range at.Effects {
		if st.Action != nil && st.Action.Type != "" {
			addAction(st.Action.Type)
		}
	}

	otNames := make([]string, 0, len(touched))
	for name := range touched {
		otNames = append(otNames, name)
	}
	slices.Sort(otNames)
	for _, name := range otNames {
		ot := touched[name]
		if ot == nil || !ot.RequirePurpose {
			continue
		}
		if purpose == "" {
			c.errf("AU012", fieldPos(f, n, "purpose"), p+".purpose",
				"automation %q touches purpose-protected objectType %q and must declare a static compliance purpose",
				at.APIName, ot.APIName)
			continue
		}
		if len(ot.AllowedPurposes) > 0 && !slices.Contains(ot.AllowedPurposes, purpose) {
			c.errf("AU012", fieldPos(f, n, "purpose"), p+".purpose",
				"automation %q purpose %q is not in objectType %q allowedPurposes %v",
				at.APIName, purpose, ot.APIName, ot.AllowedPurposes)
		}
	}
}
