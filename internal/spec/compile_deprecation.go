package spec

import (
	"strings"
	"time"
)

// ParseSunsetAt parses an RFC 3339 sunsetAt timestamp declared on a deprecated semantic asset.
func ParseSunsetAt(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

// validateLifecycleAndSunsets enforces DP001 across all six semantic asset kinds
// (ObjectType, Property, InterfaceType, LinkType, ActionType, FunctionType):
//   - InterfaceType, LinkType, ActionType, and FunctionType status must be EXPERIMENTAL, ACTIVE, or DEPRECATED;
//   - sunsetAt must be a valid RFC 3339 timestamp and may only coexist with status=DEPRECATED;
//   - deprecatedReason and replacedBy may only coexist with status=DEPRECATED;
//   - replacedBy (when set) must reference an existing non-deprecated asset of the same kind (never self).
func (c *compiler) validateLifecycleAndSunsets() {
	checkAsset := func(
		kindLabel, apiName, path string,
		pos SourcePos,
		status SemanticStatus,
		reason, replacedBy, sunsetAt string,
		checkStatusEnum bool,
		lookupReplacement func(name string) (exists bool, targetStatus SemanticStatus),
	) {
		if checkStatusEnum && !status.Valid() {
			c.errf("DP001", pos, path+".status",
				"%s %q status must be EXPERIMENTAL, ACTIVE, or DEPRECATED; got %q", kindLabel, apiName, status)
		}
		if sunsetAt != "" {
			if _, err := ParseSunsetAt(sunsetAt); err != nil {
				c.errf("DP001", pos, path+".sunsetAt",
					"%s %q sunsetAt %q must be a valid RFC 3339 timestamp (e.g. 2027-06-01T00:00:00Z): %v",
					kindLabel, apiName, sunsetAt, err)
			}
			if status != StatusDeprecated {
				c.errf("DP001", pos, path+".sunsetAt",
					"%s %q declares sunsetAt=%q but status is %q; sunsetAt requires status=DEPRECATED",
					kindLabel, apiName, sunsetAt, status)
			}
		}
		if reason != "" && status != StatusDeprecated {
			c.errf("DP001", pos, path+".deprecatedReason",
				"%s %q declares deprecatedReason but status is %q; requires status=DEPRECATED",
				kindLabel, apiName, status)
		}
		if replacedBy != "" {
			if status != StatusDeprecated {
				c.errf("DP001", pos, path+".replacedBy",
					"%s %q declares replacedBy=%q but status is %q; requires status=DEPRECATED",
					kindLabel, apiName, replacedBy, status)
			}
			if replacedBy == apiName {
				c.errf("DP001", pos, path+".replacedBy",
					"%s %q cannot reference itself in replacedBy", kindLabel, apiName)
				return
			}
			exists, tgtStatus := lookupReplacement(replacedBy)
			if !exists {
				c.errf("DP001", pos, path+".replacedBy",
					"%s %q replacedBy %q does not reference an existing %s", kindLabel, apiName, replacedBy, kindLabel)
			} else if tgtStatus == StatusDeprecated {
				c.errf("DP001", pos, path+".replacedBy",
					"%s %q replacedBy %q points to a DEPRECATED %s; replacement must be active", kindLabel, apiName, replacedBy, kindLabel)
			}
		}
	}

	// 1. ObjectTypes & their Properties.
	for _, name := range keys(c.out.ObjectTypes) {
		ot := c.out.ObjectTypes[name]
		if ot == nil {
			continue
		}
		p := "objectTypes." + name
		checkAsset("objectType", name, p, ot.Pos, ot.Status, ot.DeprecatedReason, ot.ReplacedBy, ot.SunsetAt, false,
			func(rb string) (bool, SemanticStatus) {
				t, ok := c.out.ObjectTypes[rb]
				if !ok || t == nil {
					return false, ""
				}
				return true, t.Status
			})
		for _, pn := range ot.PropertyOrder {
			prop := ot.Properties[pn]
			if prop == nil {
				continue
			}
			checkAsset("property", pn, p+".properties."+pn, prop.Pos, prop.Status, prop.DeprecatedReason, prop.ReplacedBy, prop.SunsetAt, false,
				func(rb string) (bool, SemanticStatus) {
					t, ok := ot.Properties[rb]
					if !ok || t == nil {
						return false, ""
					}
					return true, t.Status
				})
		}
	}

	// 2. InterfaceTypes & their Properties.
	for _, name := range keys(c.out.InterfaceTypes) {
		it := c.out.InterfaceTypes[name]
		if it == nil {
			continue
		}
		p := "interfaceTypes." + name
		checkAsset("interfaceType", name, p, it.Pos, it.Status, it.DeprecatedReason, it.ReplacedBy, it.SunsetAt, true,
			func(rb string) (bool, SemanticStatus) {
				t, ok := c.out.InterfaceTypes[rb]
				if !ok || t == nil {
					return false, ""
				}
				return true, t.Status
			})
		for _, pn := range it.PropertyOrder {
			prop := it.Properties[pn]
			if prop == nil {
				continue
			}
			checkAsset("property", pn, p+".properties."+pn, prop.Pos, prop.Status, prop.DeprecatedReason, prop.ReplacedBy, prop.SunsetAt, false,
				func(rb string) (bool, SemanticStatus) {
					t, ok := it.Properties[rb]
					if !ok || t == nil {
						return false, ""
					}
					return true, t.Status
				})
		}
	}

	// 3. LinkTypes & their edge Properties.
	for _, name := range keys(c.out.LinkTypes) {
		lt := c.out.LinkTypes[name]
		if lt == nil {
			continue
		}
		p := "linkTypes." + name
		checkAsset("linkType", name, p, lt.Pos, lt.Status, lt.DeprecatedReason, lt.ReplacedBy, lt.SunsetAt, true,
			func(rb string) (bool, SemanticStatus) {
				t, ok := c.out.LinkTypes[rb]
				if !ok || t == nil {
					return false, ""
				}
				return true, t.Status
			})
		for _, pn := range lt.PropertyOrder {
			prop := lt.Properties[pn]
			if prop == nil {
				continue
			}
			checkAsset("property", pn, p+".properties."+pn, prop.Pos, prop.Status, prop.DeprecatedReason, prop.ReplacedBy, prop.SunsetAt, false,
				func(rb string) (bool, SemanticStatus) {
					t, ok := lt.Properties[rb]
					if !ok || t == nil {
						return false, ""
					}
					return true, t.Status
				})
		}
	}

	// 4. ActionTypes.
	for _, name := range keys(c.out.ActionTypes) {
		at := c.out.ActionTypes[name]
		if at == nil {
			continue
		}
		checkAsset("actionType", name, "actionTypes."+name, at.Pos, at.Status, at.DeprecatedReason, at.ReplacedBy, at.SunsetAt, true,
			func(rb string) (bool, SemanticStatus) {
				t, ok := c.out.ActionTypes[rb]
				if !ok || t == nil {
					return false, ""
				}
				return true, t.Status
			})
	}

	// 5. FunctionTypes.
	for _, name := range keys(c.out.FunctionTypes) {
		ft := c.out.FunctionTypes[name]
		if ft == nil {
			continue
		}
		checkAsset("functionType", name, "functionTypes."+name, ft.Pos, ft.Status, ft.DeprecatedReason, ft.ReplacedBy, ft.SunsetAt, true,
			func(rb string) (bool, SemanticStatus) {
				t, ok := c.out.FunctionTypes[rb]
				if !ok || t == nil {
					return false, ""
				}
				return true, t.Status
			})
	}
}
