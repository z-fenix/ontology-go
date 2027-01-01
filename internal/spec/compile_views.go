package spec

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var reWorkshopVarTemplate = regexp.MustCompile(`\{\{\s*vars?\.([a-zA-Z_][a-zA-Z0-9_]*)`)
var reWorkshopMustacheToken = regexp.MustCompile(`\{\{([^}]*)\}\}`)
var reWorkshopSafeExpr = regexp.MustCompile(`^(?:vars?\.)?([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*))?$`)
var reWorkshopURLParam = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

var reservedWorkshopURLParams = map[string]bool{
	"ontology":   true,
	"page":       true,
	"module":     true,
	"branch":     true,
	"scenario":   true,
	"scenarioid": true,
	"purpose":    true,
	"lang":       true,
	"locale":     true,
	"ui":         true,
	"tab":        true,
	"pk":         true,
	"type":       true,
	"objecttype": true,
	"app":        true,
	"view":       true,
	"cartid":     true,
}

var forbiddenMarkdownPatterns = []string{
	"<script", "</script", "<iframe", "<object", "<embed", "javascript:", "onerror=", "onload=",
}

var validWorkshopWidgetKinds = map[string]bool{
	"scenario_bar":      true,
	"scenario_matrix":   true,
	"filter_bar":        true,
	"metric_card":       true,
	"chart":             true,
	"object_table":      true,
	"tree_table":        true,
	"object_list":       true,
	"object_view":       true,
	"map":               true,
	"spatial_map":       true,
	"operational_queue": true,
	"pivot_table":       true,
	"aip_agent":         true,
	"action_panel":      true,
	"timeseries_chart":  true,
	"kanban_board":      true,
	"gantt_timeline":    true,
	"editable_grid":     true,
	"document_preview":  true,
	"button_group":      true,
	"semantic_search":   true,
	"markdown_card":     true,
	"object_diff":       true,
	"quiver_card":       true,
	"process_flow":      true,
	"embedded_module":   true,
	"custom":            true,
}

var validWorkshopVisibilityOps = map[string]bool{
	"eq":         true,
	"ne":         true,
	"gt":         true,
	"gte":        true,
	"lt":         true,
	"lte":        true,
	"in":         true,
	"contains":   true,
	"isEmpty":    true,
	"isNotEmpty": true,
	"truthy":     true,
	"falsy":      true,
}

var validWorkshopDerivedAggOps = map[string]bool{
	"count":         true,
	"sum":           true,
	"avg":           true,
	"min":           true,
	"max":           true,
	"countDistinct": true,
	"percentile":    true,
}

var validWorkshopChartTypes = map[string]bool{
	"bar":   true,
	"line":  true,
	"area":  true,
	"pie":   true,
	"donut": true,
}

var validWorkshopMetricOps = map[string]bool{
	"":              true,
	"count":         true,
	"sum":           true,
	"avg":           true,
	"min":           true,
	"max":           true,
	"countDistinct": true,
}

var validWorkshopEventKinds = map[string]bool{
	"navigatePage":     true,
	"navigateApp":      true,
	"setVariable":      true,
	"openDrawer":       true,
	"openActionDrawer": true,
	"closeDrawer":      true,
	"runAction":        true,
	"stageAction":      true,
	"generateDossier":  true,
	"refreshObjectSet": true,
	"resetFilters":     true,
}

func (c *compiler) addObjectView(f *File, n *yaml.Node) {
	var ov ObjectView
	if c.decode(f.Path, n, &ov, "objectView") {
		c.objectViews = append(c.objectViews, located[ObjectView]{ov, n, f.Path})
	}
}

func (c *compiler) addWorkshopApp(f *File, n *yaml.Node) {
	var app WorkshopApp
	if c.decode(f.Path, n, &app, "workshopApp") {
		c.workshopApps = append(c.workshopApps, located[WorkshopApp]{app, n, f.Path})
	}
}

func (c *compiler) compileObjectView(l located[ObjectView]) {
	ov, f, n := l.v, l.file, l.node
	p := "objectViews." + ov.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "objectType", "interfaceType", "isDefault", "headerKpis", "propertyGroups", "linkedTables", "actions", "includeActionLogs", "timeseriesCharts", "tabs")
	if !reMemberName.MatchString(ov.APIName) {
		c.errf("VW001", fieldPos(f, n, "apiName"), p+".apiName", "objectView apiName %q must match %s", ov.APIName, reMemberName)
	}
	if c.out.ObjectViews == nil {
		c.out.ObjectViews = map[string]*ObjectView{}
	}
	if prev, dup := c.out.ObjectViews[ov.APIName]; dup {
		c.errf("VW001", posOf(f, n), p, "duplicate objectView %q (first defined at %s)", ov.APIName, prev.Pos)
		return
	}
	hasObj := strings.TrimSpace(ov.ObjectType) != ""
	hasIf := strings.TrimSpace(ov.InterfaceType) != ""
	if hasObj && hasIf {
		c.errf("VW015", fieldPos(f, n, "interfaceType"), p+".interfaceType",
			"objectView %q cannot declare both objectType and interfaceType", ov.APIName)
		return
	}
	if !hasObj && !hasIf {
		c.errf("VW015", posOf(f, n), p,
			"objectView %q must declare either objectType or interfaceType", ov.APIName)
		return
	}

	var ot *ObjectType
	var it *InterfaceType
	if hasIf {
		it = c.out.InterfaceTypes[ov.InterfaceType]
		if it == nil {
			c.errf("VW015", fieldPos(f, n, "interfaceType"), p+".interfaceType",
				"objectView %q references unknown interfaceType %q%s", ov.APIName, ov.InterfaceType, didYouMean(ov.InterfaceType, keys(c.out.InterfaceTypes)))
			return
		}
	} else {
		ot = c.out.ObjectTypes[ov.ObjectType]
		if ot == nil {
			c.errf("VW001", fieldPos(f, n, "objectType"), p+".objectType", "objectView %q references unknown objectType %q%s", ov.APIName, ov.ObjectType, didYouMean(ov.ObjectType, keys(c.out.ObjectTypes)))
			return
		}
	}

	lookupProp := func(name string) (*Property, string) {
		if ot != nil {
			return ot.Properties[name], ot.APIName
		}
		return it.Properties[name], "@" + it.APIName
	}
	refCode := "VW002"
	if it != nil {
		refCode = "VW015"
	}

	for i, kpi := range ov.HeaderKpis {
		if pr, owner := lookupProp(kpi.Property); pr == nil {
			c.errf(refCode, fieldPos(f, n, "headerKpis"), fmt.Sprintf("%s.headerKpis[%d].property", p, i),
				"objectView %q references unknown property %q on %s", ov.APIName, kpi.Property, owner)
		}
	}
	for i, grp := range ov.PropertyGroups {
		for _, propName := range grp.Properties {
			if pr, owner := lookupProp(propName); pr == nil {
				c.errf(refCode, fieldPos(f, n, "propertyGroups"), fmt.Sprintf("%s.propertyGroups[%d].properties", p, i),
					"objectView %q references unknown property %q on %s", ov.APIName, propName, owner)
			}
		}
	}
	for i, lt := range ov.LinkedTables {
		if ot != nil {
			nav, ok := c.out.Navigate(ot.APIName, lt.Link)
			if !ok {
				c.errf("VW002", fieldPos(f, n, "linkedTables"), fmt.Sprintf("%s.linkedTables[%d].link", p, i),
					"objectView %q references unknown link navigation %q on %s", ov.APIName, lt.Link, ot.APIName)
				continue
			}
			if tgt := c.out.ObjectTypes[nav.Target]; tgt != nil {
				for _, col := range lt.Columns {
					if tgt.Properties[col] == nil {
						c.errf("VW002", fieldPos(f, n, "linkedTables"), fmt.Sprintf("%s.linkedTables[%d].columns", p, i),
							"linkedTable %q references unknown property %q on target %s", lt.Link, col, tgt.APIName)
					}
				}
			}
		} else {
			var found *InterfaceLink
			for li := range it.Links {
				if it.Links[li].APIName == lt.Link {
					found = &it.Links[li]
					break
				}
			}
			if found == nil {
				c.errf("VW015", fieldPos(f, n, "linkedTables"), fmt.Sprintf("%s.linkedTables[%d].link", p, i),
					"objectView %q references unknown interface link %q on @%s", ov.APIName, lt.Link, it.APIName)
				continue
			}
			if strings.HasPrefix(found.Target, "@") {
				if tgtIt := c.out.InterfaceTypes[strings.TrimPrefix(found.Target, "@")]; tgtIt != nil {
					for _, col := range lt.Columns {
						if tgtIt.Properties[col] == nil {
							c.errf("VW015", fieldPos(f, n, "linkedTables"), fmt.Sprintf("%s.linkedTables[%d].columns", p, i),
								"linkedTable %q references unknown property %q on target interface @%s", lt.Link, col, tgtIt.APIName)
						}
					}
				}
			} else if tgt := c.out.ObjectTypes[found.Target]; tgt != nil {
				for _, col := range lt.Columns {
					if tgt.Properties[col] == nil {
						c.errf("VW015", fieldPos(f, n, "linkedTables"), fmt.Sprintf("%s.linkedTables[%d].columns", p, i),
							"linkedTable %q references unknown property %q on target %s", lt.Link, col, tgt.APIName)
					}
				}
			}
		}
	}
	for _, act := range ov.Actions {
		if c.out.ActionTypes[act] == nil {
			if !c.checkImportedKineticRef(fieldPos(f, n, "actions"), p+".actions", "actionType", act) {
				c.errf("VW002", fieldPos(f, n, "actions"), p+".actions",
					"objectView %q references unknown actionType %q%s", ov.APIName, act, didYouMean(act, keys(c.out.ActionTypes)))
			}
		}
	}
	for i, ts := range ov.TimeSeriesCharts {
		pr, owner := lookupProp(ts.Property)
		if pr == nil {
			c.errf(refCode, fieldPos(f, n, "timeseriesCharts"), fmt.Sprintf("%s.timeseriesCharts[%d].property", p, i),
				"objectView %q references unknown timeseries property %q on %s", ov.APIName, ts.Property, owner)
		} else if pr.Type.Base != TTimeSeries {
			c.errf(refCode, fieldPos(f, n, "timeseriesCharts"), fmt.Sprintf("%s.timeseriesCharts[%d].property", p, i),
				"objectView %q timeseries slot %q has type %s, expected timeseries", ov.APIName, ts.Property, pr.Type)
		}
	}

	if len(ov.Tabs) > 0 {
		c.validateObjectViewTabs(f, n, p, ov, ot, it)
	}

	if ov.DisplayName == "" {
		ov.DisplayName = ov.APIName
	}
	ov.Pos = posOf(f, n)
	cp := ov
	c.out.ObjectViews[ov.APIName] = &cp
}

func (c *compiler) validateObjectViewTabs(f string, n *yaml.Node, p string, ov ObjectView, ot *ObjectType, it *InterfaceType) {
	lookupProp := func(name string) (*Property, string) {
		if ot != nil {
			return ot.Properties[name], ot.APIName
		}
		return it.Properties[name], "@" + it.APIName
	}

	seenTabIDs := map[string]bool{}
	for ti, tab := range ov.Tabs {
		tp := fmt.Sprintf("%s.tabs[%d]", p, ti)
		if !reMemberName.MatchString(tab.ID) {
			c.errf("VW017", fieldPos(f, n, "tabs"), tp+".id",
				"objectView %q tab id %q must match %s", ov.APIName, tab.ID, reMemberName)
		} else if seenTabIDs[tab.ID] {
			c.errf("VW017", fieldPos(f, n, "tabs"), tp+".id",
				"objectView %q declares duplicate tab id %q", ov.APIName, tab.ID)
		} else {
			seenTabIDs[tab.ID] = true
		}
		if strings.TrimSpace(tab.Title) == "" {
			c.errf("VW017", fieldPos(f, n, "tabs"), tp+".title",
				"objectView %q tab %q title is required", ov.APIName, tab.ID)
		}
		if tab.Access != nil {
			for _, mk := range tab.Access.RequiredMarkings {
				parts := strings.SplitN(strings.TrimSpace(mk), ":", 2)
				if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
					c.errf("VW017", fieldPos(f, n, "tabs"), tp+".access.requiredMarkings",
						"objectView %q tab %q requiredMarking %q must follow CATEGORY:NAME format", ov.APIName, tab.ID, mk)
				}
			}
		}
		if tab.VisibleWhen != nil {
			if strings.TrimSpace(tab.VisibleWhen.Property) == "" {
				c.errf("VW017", fieldPos(f, n, "tabs"), tp+".visibleWhen.property",
					"objectView %q tab %q visibleWhen.property is required", ov.APIName, tab.ID)
			} else if pr, owner := lookupProp(tab.VisibleWhen.Property); pr == nil {
				c.errf("VW017", fieldPos(f, n, "tabs"), tp+".visibleWhen.property",
					"objectView %q tab %q visibleWhen references unknown property %q on %s", ov.APIName, tab.ID, tab.VisibleWhen.Property, owner)
			}
			if !validWorkshopVisibilityOps[tab.VisibleWhen.Op] {
				c.errf("VW017", fieldPos(f, n, "tabs"), tp+".visibleWhen.op",
					"objectView %q tab %q visibleWhen has invalid op %q", ov.APIName, tab.ID, tab.VisibleWhen.Op)
			}
		}

		blockCount := len(tab.PropertyGroups) + len(tab.LinkedTables) + len(tab.TimeSeriesCharts) +
			len(tab.SpatialMaps) + len(tab.ProcessFlows) + len(tab.MediaPreviews) + len(tab.QuiverCards)
		if blockCount == 0 && !tab.IncludeActionLogs {
			c.errf("VW017", fieldPos(f, n, "tabs"), tp,
				"objectView %q tab %q must declare at least one content block or includeActionLogs", ov.APIName, tab.ID)
		}

		for gi, grp := range tab.PropertyGroups {
			for _, propName := range grp.Properties {
				if pr, owner := lookupProp(propName); pr == nil {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.propertyGroups[%d].properties", tp, gi),
						"objectView %q tab %q references unknown property %q on %s", ov.APIName, tab.ID, propName, owner)
				}
			}
		}
		for li, lt := range tab.LinkedTables {
			if ot != nil {
				nav, ok := c.out.Navigate(ot.APIName, lt.Link)
				if !ok {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.linkedTables[%d].link", tp, li),
						"objectView %q tab %q references unknown link navigation %q on %s", ov.APIName, tab.ID, lt.Link, ot.APIName)
					continue
				}
				if tgt := c.out.ObjectTypes[nav.Target]; tgt != nil {
					for _, col := range lt.Columns {
						if tgt.Properties[col] == nil {
							c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.linkedTables[%d].columns", tp, li),
								"objectView %q tab %q linkedTable %q references unknown property %q on target %s", ov.APIName, tab.ID, lt.Link, col, tgt.APIName)
						}
					}
				}
			} else if it != nil {
				var found *InterfaceLink
				for idx := range it.Links {
					if it.Links[idx].APIName == lt.Link {
						found = &it.Links[idx]
						break
					}
				}
				if found == nil {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.linkedTables[%d].link", tp, li),
						"objectView %q tab %q references unknown interface link %q on @%s", ov.APIName, tab.ID, lt.Link, it.APIName)
				}
			}
		}
		for tsi, ts := range tab.TimeSeriesCharts {
			pr, owner := lookupProp(ts.Property)
			if pr == nil || pr.Type.Base != TTimeSeries {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.timeseriesCharts[%d].property", tp, tsi),
					"objectView %q tab %q timeseries slot %q must reference a timeseries property on %s", ov.APIName, tab.ID, ts.Property, owner)
			}
		}
		for si, sm := range tab.SpatialMaps {
			pr, owner := lookupProp(sm.GeoProperty)
			if pr == nil || (pr.Type.Base != TGeoPoint && pr.Type.Base != TGeoShape) {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.spatialMaps[%d].geoProperty", tp, si),
					"objectView %q tab %q spatialMap geoProperty %q must be a geopoint or geoshape property on %s", ov.APIName, tab.ID, sm.GeoProperty, owner)
			}
			if sm.FenceProperty != "" {
				fpr, owner := lookupProp(sm.FenceProperty)
				if fpr == nil || fpr.Type.Base != TGeoShape {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.spatialMaps[%d].fenceProperty", tp, si),
						"objectView %q tab %q spatialMap fenceProperty %q must be a geoshape property on %s", ov.APIName, tab.ID, sm.FenceProperty, owner)
				}
			}
		}
		for pi, pf := range tab.ProcessFlows {
			if ot == nil || !ot.HasMaterializedTable() {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.processFlows[%d]", tp, pi),
					"objectView %q tab %q process_flow requires a materialized concrete objectType", ov.APIName, tab.ID)
				continue
			}
			if pf.SLAThresholdSeconds < 0 {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.processFlows[%d].slaThresholdSeconds", tp, pi),
					"objectView %q tab %q process_flow slaThresholdSeconds must be >= 0", ov.APIName, tab.ID)
			}
			if pf.WindowDays < 0 {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.processFlows[%d].windowDays", tp, pi),
					"objectView %q tab %q process_flow windowDays must be >= 0", ov.APIName, tab.ID)
			}
			sp := strings.TrimSpace(pf.StateProperty)
			if sp == "" {
				if ot.StateMachine == nil || strings.TrimSpace(ot.StateMachine.Property) == "" {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.processFlows[%d].stateProperty", tp, pi),
						"objectView %q tab %q process_flow requires stateMachine on %s or an explicit stateProperty", ov.APIName, tab.ID, ot.APIName)
				}
			} else {
				pr := ot.Properties[sp]
				if pr == nil || pr.IsDerived() || pr.Cipher != nil || pr.Type.Base != TString {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.processFlows[%d].stateProperty", tp, pi),
						"objectView %q tab %q process_flow stateProperty %q must be a stored non-cipher string property on %s", ov.APIName, tab.ID, sp, ot.APIName)
				}
			}
		}
		for mi, mp := range tab.MediaPreviews {
			hasProp := strings.TrimSpace(mp.Property) != ""
			hasSet := strings.TrimSpace(mp.MediaSet) != ""
			if !hasProp && !hasSet {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.mediaPreviews[%d]", tp, mi),
					"objectView %q tab %q media_preview must specify property or mediaSet", ov.APIName, tab.ID)
				continue
			}
			if hasProp {
				pr, owner := lookupProp(mp.Property)
				isMedia := pr != nil && (pr.Type.Base == TAttachment || pr.Type.Base == TMediaReference ||
					(pr.Type.Base == TArray && pr.Type.Elem != nil && (pr.Type.Elem.Base == TMediaReference || pr.Type.Elem.Base == TAttachment)))
				if !isMedia {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.mediaPreviews[%d].property", tp, mi),
						"objectView %q tab %q media_preview property %q must be an attachment or mediaReference property on %s", ov.APIName, tab.ID, mp.Property, owner)
				}
			}
		}
		for qi, qc := range tab.QuiverCards {
			if strings.TrimSpace(qc.BoardID) == "" && strings.TrimSpace(qc.CardKind) == "" {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.quiverCards[%d]", tp, qi),
					"objectView %q tab %q quiver_card must specify boardId or inline cardKind", ov.APIName, tab.ID)
			}
			if qc.CardKind != "" && qc.CardKind != "aggregate_chart" && qc.CardKind != "metric" && qc.CardKind != "timeseries_formula" {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.quiverCards[%d].cardKind", tp, qi),
					"objectView %q tab %q quiver_card has invalid cardKind %q", ov.APIName, tab.ID, qc.CardKind)
			}
			if qc.ChartType != "" && !validWorkshopChartTypes[qc.ChartType] {
				c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.quiverCards[%d].chartType", tp, qi),
					"objectView %q tab %q quiver_card has invalid chartType %q", ov.APIName, tab.ID, qc.ChartType)
			}
			if qc.Link != "" && ot != nil {
				if _, ok := c.out.Navigate(ot.APIName, qc.Link); !ok {
					c.errf("VW017", fieldPos(f, n, "tabs"), fmt.Sprintf("%s.quiverCards[%d].link", tp, qi),
						"objectView %q tab %q quiver_card references unknown link %q on %s", ov.APIName, tab.ID, qc.Link, ot.APIName)
				}
			}
		}
		for _, act := range tab.Actions {
			if c.out.ActionTypes[act] == nil {
				if !c.checkImportedKineticRef(fieldPos(f, n, "tabs"), tp+".actions", "actionType", act) {
					c.errf("VW017", fieldPos(f, n, "tabs"), tp+".actions",
						"objectView %q tab %q references unknown actionType %q%s", ov.APIName, tab.ID, act, didYouMean(act, keys(c.out.ActionTypes)))
				}
			}
		}
	}
}

func (c *compiler) validateWorkshopAccess(f string, n *yaml.Node, field, path string, access *WorkshopAccessPolicy) {
	if access == nil {
		return
	}
	for _, mk := range access.RequiredMarkings {
		parts := strings.SplitN(strings.TrimSpace(mk), ":", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			c.errf("VW005", fieldPos(f, n, field), path+".requiredMarkings",
				"requiredMarking %q must follow CATEGORY:NAME format", mk)
		}
	}
}

func (c *compiler) compileWorkshopApp(l located[WorkshopApp]) {
	app, f, n := l.v, l.file, l.node
	p := "workshopApps." + app.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "icon", "navigation", "enableActionCart", "access", "variables", "pages", "widgets")
	if !reMemberName.MatchString(app.APIName) {
		c.errf("VW001", fieldPos(f, n, "apiName"), p+".apiName", "workshopApp apiName %q must match %s", app.APIName, reMemberName)
	}
	if c.out.WorkshopApps == nil {
		c.out.WorkshopApps = map[string]*WorkshopApp{}
	}
	if prev, dup := c.out.WorkshopApps[app.APIName]; dup {
		c.errf("VW001", posOf(f, n), p, "duplicate workshopApp %q (first defined at %s)", app.APIName, prev.Pos)
		return
	}

	if app.Navigation != "" && app.Navigation != "tabs" && app.Navigation != "sidebar" {
		c.errf("VW005", fieldPos(f, n, "navigation"), p+".navigation",
			"workshopApp %q navigation %q must be tabs or sidebar", app.APIName, app.Navigation)
	}
	c.validateWorkshopAccess(f, n, "access", p+".access", app.Access)

	vars := map[string]WorkshopVariable{}
	seenURLParams := map[string]string{}
	for i := range app.Variables {
		v := &app.Variables[i]
		vp := fmt.Sprintf("%s.variables[%d]", p, i)
		if !reMemberName.MatchString(v.Name) {
			c.errf("VW004", fieldPos(f, n, "variables"), vp+".name", "variable name %q must match %s", v.Name, reMemberName)
			continue
		}
		if _, dup := vars[v.Name]; dup {
			c.errf("VW004", fieldPos(f, n, "variables"), vp+".name", "duplicate variable %q in workshopApp %q", v.Name, app.APIName)
			continue
		}
		switch v.Kind {
		case "objectSet", "selectedObject":
			hasObj := strings.TrimSpace(v.ObjectType) != ""
			hasIf := strings.TrimSpace(v.InterfaceType) != ""
			if hasObj && hasIf {
				c.errf("VW015", fieldPos(f, n, "variables"), vp+".interfaceType",
					"variable %q of kind %s cannot declare both objectType and interfaceType", v.Name, v.Kind)
			} else if hasIf {
				if c.out.InterfaceTypes[v.InterfaceType] == nil {
					c.errf("VW015", fieldPos(f, n, "variables"), vp+".interfaceType",
						"variable %q of kind %s references unknown interfaceType %q%s", v.Name, v.Kind, v.InterfaceType, didYouMean(v.InterfaceType, keys(c.out.InterfaceTypes)))
				}
			} else if !hasObj || c.out.ObjectTypes[v.ObjectType] == nil {
				c.errf("VW003", fieldPos(f, n, "variables"), vp+".objectType",
					"variable %q of kind %s references unknown objectType %q%s", v.Name, v.Kind, v.ObjectType, didYouMean(v.ObjectType, keys(c.out.ObjectTypes)))
			}
		case "scalar", "function", "aggregation":
		default:
			c.errf("VW004", fieldPos(f, n, "variables"), vp+".kind", "variable %q has invalid kind %q (must be objectSet, selectedObject, scalar, function, or aggregation)", v.Name, v.Kind)
		}
		if v.Live && v.Kind != "objectSet" {
			c.errf("VW011", fieldPos(f, n, "variables"), vp+".live",
				"variable %q sets live=true but only objectSet variables support live SSE streaming", v.Name)
		}
		if v.DebounceMs != 0 {
			if v.Kind != "objectSet" {
				c.errf("VW011", fieldPos(f, n, "variables"), vp+".debounceMs",
					"variable %q sets debounceMs but only objectSet variables support live debounce", v.Name)
			} else if v.DebounceMs < 100 || v.DebounceMs > 60000 {
				c.errf("VW011", fieldPos(f, n, "variables"), vp+".debounceMs",
					"variable %q debounceMs must be between 100 and 60000; got %d", v.Name, v.DebounceMs)
			}
		}
		if v.SyncToURL || strings.TrimSpace(v.URLParam) != "" {
			if v.Kind != "scalar" && v.Kind != "selectedObject" {
				c.errf("VW019", fieldPos(f, n, "variables"), vp+".syncToUrl",
					"variable %q of kind %q cannot declare syncToUrl or urlParam; only scalar and selectedObject variables support URL synchronization", v.Name, v.Kind)
			} else {
				effParam := strings.TrimSpace(v.URLParam)
				if effParam == "" {
					effParam = v.Name
				}
				v.SyncToURL = true
				v.URLParam = effParam
				if !reWorkshopURLParam.MatchString(effParam) {
					c.errf("VW019", fieldPos(f, n, "variables"), vp+".urlParam",
						"variable %q urlParam %q must match %s", v.Name, effParam, reWorkshopURLParam.String())
				} else if reservedWorkshopURLParams[strings.ToLower(effParam)] {
					c.errf("VW019", fieldPos(f, n, "variables"), vp+".urlParam",
						"variable %q urlParam %q collides with reserved console query parameter", v.Name, effParam)
				} else if prevVar, dup := seenURLParams[strings.ToLower(effParam)]; dup {
					c.errf("VW019", fieldPos(f, n, "variables"), vp+".urlParam",
						"variable %q urlParam %q duplicates urlParam already bound to variable %q in workshopApp %q", v.Name, effParam, prevVar, app.APIName)
				} else {
					seenURLParams[strings.ToLower(effParam)] = v.Name
				}
			}
		}
		vars[v.Name] = *v
	}

	// VW009: second-pass validation for read-only derived variables (function & aggregation).
	for i, v := range app.Variables {
		vp := fmt.Sprintf("%s.variables[%d]", p, i)
		switch v.Kind {
		case "function":
			fnName := strings.TrimSpace(v.Function)
			if fnName == "" {
				c.errf("VW009", fieldPos(f, n, "variables"), vp+".function",
					"function variable %q must declare a read-only function name", v.Name)
			} else if c.out.FunctionTypes[fnName] == nil {
				if c.checkImportedKineticRef(fieldPos(f, n, "variables"), vp+".function", "functionType", fnName) {
					// FD004 already reported
				} else if c.out.ActionTypes[fnName] != nil {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".function",
						"function variable %q cannot bind write actionType %q; derived variables must bind read-only functionTypes", v.Name, fnName)
				} else {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".function",
						"function variable %q references unknown functionType %q%s", v.Name, fnName, didYouMean(fnName, keys(c.out.FunctionTypes)))
				}
			}
			for pk, pv := range v.Params {
				if s, ok := pv.(string); ok {
					for _, m := range reWorkshopVarTemplate.FindAllStringSubmatch(s, -1) {
						refVar := m[1]
						if refVar == v.Name {
							c.errf("VW009", fieldPos(f, n, "variables"), vp+".params."+pk,
								"function variable %q cannot reference itself", v.Name)
						} else if _, ok := vars[refVar]; !ok {
							c.errf("VW009", fieldPos(f, n, "variables"), vp+".params."+pk,
								"function variable %q param %q references undeclared variable %q", v.Name, pk, refVar)
						}
					}
				}
			}
		case "aggregation":
			var ot *ObjectType
			var it *InterfaceType
			if v.SourceVariable != "" {
				src, ok := vars[v.SourceVariable]
				if !ok {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".sourceVariable",
						"aggregation variable %q references undeclared sourceVariable %q", v.Name, v.SourceVariable)
				} else if src.Kind != "objectSet" {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".sourceVariable",
						"aggregation variable %q sourceVariable %q must be of kind objectSet (got %q)", v.Name, v.SourceVariable, src.Kind)
				} else if src.InterfaceType != "" {
					it = c.out.InterfaceTypes[src.InterfaceType]
				} else {
					ot = c.out.ObjectTypes[src.ObjectType]
				}
			} else if v.InterfaceType != "" {
				it = c.out.InterfaceTypes[v.InterfaceType]
				if it == nil {
					c.errf("VW015", fieldPos(f, n, "variables"), vp+".interfaceType",
						"aggregation variable %q references unknown interfaceType %q", v.Name, v.InterfaceType)
				}
			} else if v.ObjectType != "" {
				ot = c.out.ObjectTypes[v.ObjectType]
				if ot == nil {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".objectType",
						"aggregation variable %q references unknown objectType %q", v.Name, v.ObjectType)
				}
			} else {
				c.errf("VW009", fieldPos(f, n, "variables"), vp+".sourceVariable",
					"aggregation variable %q requires sourceVariable, objectType, or interfaceType", v.Name)
			}
			if v.Aggregation == nil {
				c.errf("VW009", fieldPos(f, n, "variables"), vp+".aggregation",
					"aggregation variable %q must declare an aggregation block", v.Name)
			} else {
				if !validWorkshopDerivedAggOps[v.Aggregation.Op] {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".aggregation.op",
						"aggregation variable %q has invalid op %q", v.Name, v.Aggregation.Op)
				}
				if v.Aggregation.Op != "count" && strings.TrimSpace(v.Aggregation.Field) == "" {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".aggregation.field",
						"aggregation variable %q with op=%s requires field", v.Name, v.Aggregation.Op)
				}
				if v.Aggregation.Op == "percentile" && (v.Aggregation.Percentile <= 0 || v.Aggregation.Percentile >= 1) {
					c.errf("VW009", fieldPos(f, n, "variables"), vp+".aggregation.percentile",
						"aggregation variable %q with op=percentile requires 0 < percentile < 1", v.Name)
				}
				if ot != nil {
					if v.Aggregation.Field != "" && ot.Properties[v.Aggregation.Field] == nil {
						c.errf("VW009", fieldPos(f, n, "variables"), vp+".aggregation.field",
							"aggregation variable %q field %q not declared on %s", v.Name, v.Aggregation.Field, ot.APIName)
					}
					if v.Aggregation.GroupBy != "" && ot.Properties[v.Aggregation.GroupBy] == nil {
						c.errf("VW009", fieldPos(f, n, "variables"), vp+".aggregation.groupBy",
							"aggregation variable %q groupBy %q not declared on %s", v.Name, v.Aggregation.GroupBy, ot.APIName)
					}
				} else if it != nil {
					if v.Aggregation.Field != "" && it.Properties[v.Aggregation.Field] == nil {
						c.errf("VW015", fieldPos(f, n, "variables"), vp+".aggregation.field",
							"aggregation variable %q field %q not declared on interface @%s", v.Name, v.Aggregation.Field, it.APIName)
					}
					if v.Aggregation.GroupBy != "" && it.Properties[v.Aggregation.GroupBy] == nil {
						c.errf("VW015", fieldPos(f, n, "variables"), vp+".aggregation.groupBy",
							"aggregation variable %q groupBy %q not declared on interface @%s", v.Name, v.Aggregation.GroupBy, it.APIName)
					}
				}
			}
		}
	}

	if len(app.Pages) == 0 && len(app.Widgets) == 0 {
		c.errf("VW004", fieldPos(f, n, "widgets"), p+".widgets", "workshopApp %q must declare at least one widget or page", app.APIName)
	}

	pageIDs := map[string]bool{}
	for pi, pg := range app.Pages {
		pp := fmt.Sprintf("%s.pages[%d]", p, pi)
		if !reMemberName.MatchString(pg.ID) {
			c.errf("VW005", fieldPos(f, n, "pages"), pp+".id", "page id %q must match %s", pg.ID, reMemberName)
		} else if pageIDs[pg.ID] {
			c.errf("VW005", fieldPos(f, n, "pages"), pp+".id", "duplicate page id %q in workshopApp %q", pg.ID, app.APIName)
		} else {
			pageIDs[pg.ID] = true
		}
		if strings.TrimSpace(pg.Title) == "" {
			c.errf("VW005", fieldPos(f, n, "pages"), pp+".title", "page %q title is required", pg.ID)
		}
		if len(pg.Widgets) == 0 {
			c.errf("VW005", fieldPos(f, n, "pages"), pp+".widgets", "page %q must declare at least one widget", pg.ID)
		}
		c.validateWorkshopAccess(f, n, "pages", pp+".access", pg.Access)
		c.validateWorkshopVisibility(f, n, "pages", pp+".visibleWhen", "page "+pg.ID, pg.VisibleWhen, vars)
	}

	seenWidgets := map[string]bool{}
	for i, w := range app.Widgets {
		c.validateWorkshopWidget(f, n, "widgets", fmt.Sprintf("%s.widgets[%d]", p, i), &app, w, vars, pageIDs, seenWidgets)
	}
	for pi, pg := range app.Pages {
		for wi, w := range pg.Widgets {
			c.validateWorkshopWidget(f, n, "pages", fmt.Sprintf("%s.pages[%d].widgets[%d]", p, pi, wi), &app, w, vars, pageIDs, seenWidgets)
		}
	}

	if app.DisplayName == "" {
		app.DisplayName = app.APIName
	}
	app.Pos = posOf(f, n)
	cp := app
	c.out.WorkshopApps[app.APIName] = &cp
}

func (c *compiler) validateWorkshopWidget(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	app *WorkshopApp,
	w WorkshopWidget,
	vars map[string]WorkshopVariable,
	pageIDs map[string]bool,
	seenWidgets map[string]bool,
) {
	if strings.TrimSpace(w.ID) == "" {
		c.errf("VW004", fieldPos(f, n, field), wp+".id", "widget id is required")
	} else if seenWidgets[w.ID] {
		c.errf("VW004", fieldPos(f, n, field), wp+".id", "duplicate widget id %q in workshopApp %q", w.ID, app.APIName)
	} else {
		seenWidgets[w.ID] = true
	}
	if !validWorkshopWidgetKinds[w.Kind] {
		c.errf("VW004", fieldPos(f, n, field), wp+".kind", "unknown widget kind %q", w.Kind)
		return
	}
	c.validateWorkshopVisibility(f, n, field, wp+".visibleWhen", "widget "+w.ID, w.VisibleWhen, vars)

	// Resolve widget target ObjectType or InterfaceType either explicitly or via bound inputVariable.
	otName := w.ObjectType
	itName := ""
	if w.InputVariable != "" {
		if v, ok := vars[w.InputVariable]; !ok {
			c.errf("VW003", fieldPos(f, n, field), wp+".inputVariable",
				"widget %q references undeclared inputVariable %q", w.ID, w.InputVariable)
		} else if otName == "" {
			otName = v.ObjectType
			itName = v.InterfaceType
		}
	}
	if w.OutputVariable != "" {
		if v, ok := vars[w.OutputVariable]; !ok {
			c.errf("VW003", fieldPos(f, n, field), wp+".outputVariable",
				"widget %q references undeclared outputVariable %q", w.ID, w.OutputVariable)
		} else if otName == "" && itName == "" && w.Kind == "filter_bar" {
			otName = v.ObjectType
			itName = v.InterfaceType
		}
	}
	if w.ObjectView != "" && c.out.ObjectViews[w.ObjectView] == nil {
		c.errf("VW003", fieldPos(f, n, field), wp+".objectView",
			"widget %q references unknown objectView %q", w.ID, w.ObjectView)
	}

	var ot *ObjectType
	var it *InterfaceType
	if otName != "" {
		ot = c.out.ObjectTypes[otName]
		if ot == nil {
			c.errf("VW003", fieldPos(f, n, field), wp+".objectType",
				"widget %q references unknown objectType %q%s", w.ID, otName, didYouMean(otName, keys(c.out.ObjectTypes)))
		}
	} else if itName != "" {
		it = c.out.InterfaceTypes[itName]
	}

	if v, ok := vars[w.InputVariable]; ok && workshopObjectTypeOnlyWidgets[w.Kind] && v.InterfaceType != "" &&
		(v.Kind == "objectSet" || v.Kind == "selectedObject") {
		c.errf("VW015", fieldPos(f, n, field), wp+".inputVariable",
			"widget %q: %s can only use a variable bound to an objectType, but inputVariable %q is bound to interface @%s",
			w.ID, w.Kind, w.InputVariable, v.InterfaceType)
	}

	// Actions on a row must match what the rows are, which is not always the objectType the widget names.
	rowSources := c.workshopRowSources(w, vars)
	rowOT, rowIT := ot, it
	if len(rowSources) == 1 && (rowSources[0].ot != nil || rowSources[0].it != nil) {
		rowOT, rowIT = rowSources[0].ot, rowSources[0].it
	}

	var targetProps map[string]*Property
	targetOwner := ""
	propErrCode := "VW003"
	if ot != nil {
		targetProps = ot.Properties
		targetOwner = ot.APIName
	} else if it != nil {
		targetProps = it.Properties
		targetOwner = "@" + it.APIName
		propErrCode = "VW015"
	}

	if targetProps != nil {
		for _, col := range w.Columns {
			if targetProps[col] == nil {
				c.errf(propErrCode, fieldPos(f, n, field), wp+".columns",
					"widget %q references unknown column %q on %s", w.ID, col, targetOwner)
			}
		}
		for _, col := range w.EditableColumns {
			if targetProps[col] == nil {
				c.errf(propErrCode, fieldPos(f, n, field), wp+".editableColumns",
					"widget %q references unknown editableColumn %q on %s", w.ID, col, targetOwner)
			}
		}
		for _, ff := range w.FilterFields {
			if targetProps[ff] == nil {
				c.errf(propErrCode, fieldPos(f, n, field), wp+".filterFields",
					"widget %q references unknown filterField %q on %s", w.ID, ff, targetOwner)
			}
		}
		if w.GroupByProperty != "" && targetProps[w.GroupByProperty] == nil {
			c.errf(propErrCode, fieldPos(f, n, field), wp+".groupByProperty",
				"widget %q references unknown groupByProperty %q on %s", w.ID, w.GroupByProperty, targetOwner)
		}
		if w.StartProperty != "" && targetProps[w.StartProperty] == nil {
			c.errf(propErrCode, fieldPos(f, n, field), wp+".startProperty",
				"widget %q references unknown startProperty %q on %s", w.ID, w.StartProperty, targetOwner)
		}
		if w.EndProperty != "" && targetProps[w.EndProperty] == nil {
			c.errf(propErrCode, fieldPos(f, n, field), wp+".endProperty",
				"widget %q references unknown endProperty %q on %s", w.ID, w.EndProperty, targetOwner)
		}
		if w.AttachmentProperty != "" && targetProps[w.AttachmentProperty] == nil {
			c.errf(propErrCode, fieldPos(f, n, field), wp+".attachmentProperty",
				"widget %q references unknown attachmentProperty %q on %s", w.ID, w.AttachmentProperty, targetOwner)
		}
		if w.Metric != nil && w.Metric.Field != "" && targetProps[w.Metric.Field] == nil {
			c.errf(propErrCode, fieldPos(f, n, field), wp+".metric.field",
				"widget %q metric references unknown property %q on %s", w.ID, w.Metric.Field, targetOwner)
		}
		if w.TimeSeriesProperty != "" {
			pr := targetProps[w.TimeSeriesProperty]
			if pr == nil || pr.Type.Base != TTimeSeries {
				c.errf(propErrCode, fieldPos(f, n, field), wp+".timeseriesProperty",
					"widget %q timeseriesProperty %q must be a declared timeseries property on %s", w.ID, w.TimeSeriesProperty, targetOwner)
			}
		}
		if w.GeoProperty != "" {
			pr := targetProps[w.GeoProperty]
			if pr == nil || (pr.Type.Base != TGeoPoint && pr.Type.Base != TGeoShape) {
				c.errf(propErrCode, fieldPos(f, n, field), wp+".geoProperty",
					"widget %q geoProperty %q must be a geopoint or geoshape property on %s", w.ID, w.GeoProperty, targetOwner)
			}
		}
	}
	if w.GeofenceTargetVariable != "" {
		if v, ok := vars[w.GeofenceTargetVariable]; !ok || v.Kind != "objectSet" {
			c.errf("VW003", fieldPos(f, n, field), wp+".geofenceTargetVariable",
				"widget %q geofenceTargetVariable %q must reference a declared objectSet variable", w.ID, w.GeofenceTargetVariable)
		}
	}

	// pivot_table configuration validation.
	if w.Kind == "pivot_table" {
		if w.Pivot == nil || w.Pivot.RowProperty == "" || w.Pivot.ColumnProperty == "" {
			c.errf("VW006", fieldPos(f, n, field), wp+".pivot",
				"pivot_table widget %q must declare pivot.rowProperty and pivot.columnProperty", w.ID)
		} else {
			if !validWorkshopMetricOps[w.Pivot.MetricOp] {
				c.errf("VW006", fieldPos(f, n, field), wp+".pivot.metricOp",
					"pivot_table widget %q has invalid metricOp %q", w.ID, w.Pivot.MetricOp)
			}
			if targetProps != nil {
				pivotCode := "VW006"
				if it != nil {
					pivotCode = "VW015"
				}
				if targetProps[w.Pivot.RowProperty] == nil {
					c.errf(pivotCode, fieldPos(f, n, field), wp+".pivot.rowProperty",
						"pivot_table widget %q rowProperty %q not declared on %s", w.ID, w.Pivot.RowProperty, targetOwner)
				}
				if targetProps[w.Pivot.ColumnProperty] == nil {
					c.errf(pivotCode, fieldPos(f, n, field), wp+".pivot.columnProperty",
						"pivot_table widget %q columnProperty %q not declared on %s", w.ID, w.Pivot.ColumnProperty, targetOwner)
				}
				if w.Pivot.MetricField != "" && targetProps[w.Pivot.MetricField] == nil {
					c.errf(pivotCode, fieldPos(f, n, field), wp+".pivot.metricField",
						"pivot_table widget %q metricField %q not declared on %s", w.ID, w.Pivot.MetricField, targetOwner)
				}
			}
		}
	}

	// Embedded aip_agent widget validation.
	if w.Kind == "aip_agent" {
		if strings.TrimSpace(w.AgentType) == "" {
			c.errf("VW003", fieldPos(f, n, field), wp+".agentType",
				"aip_agent widget %q must declare an agentType", w.ID)
		} else if c.out.AgentTypes[w.AgentType] == nil {
			c.errf("VW003", fieldPos(f, n, field), wp+".agentType",
				"aip_agent widget %q references unknown agentType %q%s", w.ID, w.AgentType, didYouMean(w.AgentType, keys(c.out.AgentTypes)))
		}
		for _, cv := range w.ContextVariables {
			if _, ok := vars[cv]; !ok {
				c.errf("VW003", fieldPos(f, n, field), wp+".contextVariables",
					"aip_agent widget %q contextVariable %q is not declared in variables", w.ID, cv)
			}
		}
	}

	// VW006: chart widget configuration validation.
	if w.Kind == "chart" {
		if w.Chart == nil {
			c.errf("VW006", fieldPos(f, n, field), wp+".chart",
				"chart widget %q must declare a chart configuration block", w.ID)
		} else {
			if !validWorkshopChartTypes[w.Chart.ChartType] {
				c.errf("VW006", fieldPos(f, n, field), wp+".chart.chartType",
					"chart widget %q has invalid chartType %q (expected bar, line, area, pie, or donut)", w.ID, w.Chart.ChartType)
			}
			if !validWorkshopMetricOps[w.Chart.MetricOp] {
				c.errf("VW006", fieldPos(f, n, field), wp+".chart.metricOp",
					"chart widget %q has invalid metricOp %q", w.ID, w.Chart.MetricOp)
			}
			groupProp := w.Chart.GroupBy
			if groupProp == "" {
				groupProp = w.GroupByProperty
			}
			if groupProp == "" {
				c.errf("VW006", fieldPos(f, n, field), wp+".chart.groupBy",
					"chart widget %q must declare chart.groupBy (or groupByProperty)", w.ID)
			} else if targetProps != nil && targetProps[groupProp] == nil {
				chartCode := "VW006"
				if it != nil {
					chartCode = "VW015"
				}
				c.errf(chartCode, fieldPos(f, n, field), wp+".chart.groupBy",
					"chart widget %q groupBy references unknown property %q on %s", w.ID, groupProp, targetOwner)
			}
			op := w.Chart.MetricOp
			if op == "" {
				op = "count"
			}
			if op != "count" && w.Chart.MetricField == "" {
				c.errf("VW006", fieldPos(f, n, field), wp+".chart.metricField",
					"chart widget %q with metricOp=%s requires metricField", w.ID, op)
			}
			if w.Chart.MetricField != "" && targetProps != nil && targetProps[w.Chart.MetricField] == nil {
				chartCode := "VW006"
				if it != nil {
					chartCode = "VW015"
				}
				c.errf(chartCode, fieldPos(f, n, field), wp+".chart.metricField",
					"chart widget %q metricField references unknown property %q on %s", w.ID, w.Chart.MetricField, targetOwner)
			}
		}
	}

	// VW008: editable Gantt bindings validation.
	if w.Kind == "gantt_timeline" && w.Editable {
		if w.ActionType == "" {
			c.errf("VW008", fieldPos(f, n, field), wp+".actionType",
				"editable gantt_timeline widget %q must bind an actionType", w.ID)
		}
		if w.StartParam == "" && w.EndParam == "" {
			c.errf("VW008", fieldPos(f, n, field), wp+".startParam",
				"editable gantt_timeline widget %q must declare startParam or endParam", w.ID)
		}
	}

	if w.ActionType != "" {
		at := c.out.ActionTypes[w.ActionType]
		if at == nil {
			if !c.checkImportedKineticRef(fieldPos(f, n, field), wp+".actionType", "actionType", w.ActionType) {
				c.errf("VW003", fieldPos(f, n, field), wp+".actionType",
					"widget %q references unknown actionType %q%s", w.ID, w.ActionType, didYouMean(w.ActionType, keys(c.out.ActionTypes)))
			}
		} else {
			if w.StatusParam != "" && at.Parameters[w.StatusParam] == nil {
				c.errf("VW003", fieldPos(f, n, field), wp+".statusParam",
					"widget %q statusParam %q not declared on actionType %s", w.ID, w.StatusParam, at.APIName)
			}
			if w.ObjectParam != "" && at.Parameters[w.ObjectParam] == nil {
				c.errf("VW003", fieldPos(f, n, field), wp+".objectParam",
					"widget %q objectParam %q not declared on actionType %s", w.ID, w.ObjectParam, at.APIName)
			}
			if w.StartParam != "" && at.Parameters[w.StartParam] == nil {
				c.errf("VW008", fieldPos(f, n, field), wp+".startParam",
					"widget %q startParam %q not declared on actionType %s", w.ID, w.StartParam, at.APIName)
			}
			if w.EndParam != "" && at.Parameters[w.EndParam] == nil {
				c.errf("VW008", fieldPos(f, n, field), wp+".endParam",
					"widget %q endParam %q not declared on actionType %s", w.ID, w.EndParam, at.APIName)
			}
			if w.LaneParam != "" && at.Parameters[w.LaneParam] == nil {
				c.errf("VW008", fieldPos(f, n, field), wp+".laneParam",
					"widget %q laneParam %q not declared on actionType %s", w.ID, w.LaneParam, at.APIName)
			}
			for paramName, bindExpr := range w.ParamBindings {
				if at.Parameters[paramName] == nil {
					c.errf("VW003", fieldPos(f, n, field), wp+".paramBindings",
						"widget %q binds unknown parameter %q of actionType %s", w.ID, paramName, at.APIName)
				}
				baseVar := strings.SplitN(strings.TrimSpace(bindExpr), ".", 2)[0]
				if baseVar != "" && !strings.HasPrefix(baseVar, "'") && !strings.HasPrefix(baseVar, "\"") && !strings.HasPrefix(baseVar, "{{") {
					if _, ok := vars[baseVar]; !ok {
						c.errf("VW003", fieldPos(f, n, field), wp+".paramBindings",
							"widget %q paramBinding %q references undeclared variable %q", w.ID, paramName, baseVar)
					}
				}
			}
			c.checkWorkshopActionObjects(f, n, field, wp, "VW003", fmt.Sprintf("widget %q", w.ID), at, w.ParamBindings, rowSources, vars)
			c.checkWorkshopBoardAction(f, n, field, wp, w, at, rowSources)
		}
	}

	// VW007: declarative event action pipeline validation (no arbitrary JS eval).
	if w.Events != nil {
		owner := fmt.Sprintf("widget %q", w.ID)
		c.validateWorkshopEvents(f, n, field, wp+".events.onRowClick", w.ID, owner, w.Events.OnRowClick, rowSources, vars, pageIDs, app)
		c.validateWorkshopEvents(f, n, field, wp+".events.onChartClick", w.ID, owner, w.Events.OnChartClick, rowSources, vars, pageIDs, app)
		c.validateWorkshopEvents(f, n, field, wp+".events.onCardClick", w.ID, owner, w.Events.OnCardClick, rowSources, vars, pageIDs, app)
		if w.Kind != "process_flow" {
			if len(w.Events.OnNodeClick) > 0 {
				c.errf("VW016", fieldPos(f, n, field), wp+".events.onNodeClick",
					"widget %q of kind %q does not support events.onNodeClick (only process_flow)", w.ID, w.Kind)
			}
			if len(w.Events.OnEdgeClick) > 0 {
				c.errf("VW016", fieldPos(f, n, field), wp+".events.onEdgeClick",
					"widget %q of kind %q does not support events.onEdgeClick (only process_flow)", w.ID, w.Kind)
			}
		}
		c.validateWorkshopEvents(f, n, field, wp+".events.onActionSuccess", w.ID, owner, w.Events.OnActionSuccess, rowSources, vars, pageIDs, app)
	}
	for li, layer := range w.Layers {
		if layer.Events != nil {
			rows := c.workshopLayerSources(layer, vars, "the row")
			c.validateWorkshopEvents(f, n, field, fmt.Sprintf("%s.layers[%d].events.onRowClick", wp, li), w.ID, workshopLayerOwner(layer, w), layer.Events.OnRowClick, rows, vars, pageIDs, app)
		}
	}
	if w.Kind == "button_group" && len(w.Buttons) == 0 {
		c.errf("VW007", fieldPos(f, n, field), wp+".buttons",
			"button_group widget %q must declare at least one button", w.ID)
	}
	for bi, btn := range w.Buttons {
		bp := fmt.Sprintf("%s.buttons[%d]", wp, bi)
		if strings.TrimSpace(btn.ID) == "" || strings.TrimSpace(btn.Label) == "" {
			c.errf("VW007", fieldPos(f, n, field), bp, "button in widget %q requires non-empty id and label", w.ID)
		}
		if len(btn.Events) == 0 {
			c.errf("VW007", fieldPos(f, n, field), bp+".events", "button %q in widget %q must declare at least one event action", btn.ID, w.ID)
		}
		c.validateWorkshopEvents(f, n, field, bp+".events", w.ID, fmt.Sprintf("button %q in widget %q", btn.ID, w.ID), btn.Events, nil, vars, pageIDs, app)
	}

	// VW011: multi-select bulk actions and action-governed inline cell editing.
	if len(w.BulkActions) > 0 {
		if w.Kind != "object_table" && w.Kind != "object_list" && w.Kind != "tree_table" {
			c.errf("VW011", fieldPos(f, n, field), wp+".bulkActions",
				"widget %q of kind %q does not support bulkActions (only object_table, tree_table, and object_list)", w.ID, w.Kind)
		}
		seenBulk := map[string]bool{}
		for bi, ba := range w.BulkActions {
			bp := fmt.Sprintf("%s.bulkActions[%d]", wp, bi)
			if strings.TrimSpace(ba.ID) == "" || strings.TrimSpace(ba.Label) == "" {
				c.errf("VW011", fieldPos(f, n, field), bp, "bulkAction in widget %q requires non-empty id and label", w.ID)
			} else if seenBulk[ba.ID] {
				c.errf("VW011", fieldPos(f, n, field), bp+".id", "duplicate bulkAction id %q in widget %q", ba.ID, w.ID)
			} else {
				seenBulk[ba.ID] = true
			}
			at := c.out.ActionTypes[ba.ActionType]
			if at == nil {
				if !c.checkImportedKineticRef(fieldPos(f, n, field), bp+".actionType", "actionType", ba.ActionType) {
					c.errf("VW011", fieldPos(f, n, field), bp+".actionType",
						"bulkAction %q references unknown actionType %q%s", ba.ID, ba.ActionType, didYouMean(ba.ActionType, keys(c.out.ActionTypes)))
				}
				continue
			}
			objParam := at.Parameters[ba.ObjectParam]
			if objParam == nil || objParam.Type.Kind != KindObjectRef {
				c.errf("VW011", fieldPos(f, n, field), bp+".objectParam",
					"bulkAction %q objectParam %q must be an objectRef parameter on actionType %s", ba.ID, ba.ObjectParam, at.APIName)
			} else if rowOT != nil && !actionParamMatchesObjectType(objParam.Type, rowOT) {
				c.errf("VW011", fieldPos(f, n, field), bp+".objectParam",
					"bulkAction %q objectParam %q targets incompatible type for widget objectType %s", ba.ID, ba.ObjectParam, rowOT.APIName)
			} else if rowIT != nil && !actionParamMatchesInterfaceType(objParam.Type, rowIT) {
				c.errf("VW015", fieldPos(f, n, field), bp+".objectParam",
					"bulkAction %q in widget %q: objectParam %q must bind objectRef<@%s> (or an ancestor interface) for polymorphic widget", ba.ID, w.ID, ba.ObjectParam, rowIT.APIName)
			}
			for paramName := range ba.ParamBindings {
				if at.Parameters[paramName] == nil {
					c.errf("VW011", fieldPos(f, n, field), bp+".paramBindings",
						"bulkAction %q binds unknown parameter %q on actionType %s", ba.ID, paramName, at.APIName)
				}
			}
		}
	}

	if len(w.InlineEdit) > 0 {
		if w.Kind != "object_table" && w.Kind != "editable_grid" && w.Kind != "tree_table" {
			c.errf("VW011", fieldPos(f, n, field), wp+".inlineEdit",
				"widget %q of kind %q does not support inlineEdit (only object_table, tree_table, and editable_grid)", w.ID, w.Kind)
		}
		seenInline := map[string]bool{}
		for ii, ie := range w.InlineEdit {
			ip := fmt.Sprintf("%s.inlineEdit[%d]", wp, ii)
			if strings.TrimSpace(ie.Property) == "" {
				c.errf("VW011", fieldPos(f, n, field), ip+".property", "inlineEdit entry in widget %q requires property", w.ID)
			} else if seenInline[ie.Property] {
				c.errf("VW011", fieldPos(f, n, field), ip+".property", "duplicate inlineEdit binding for property %q in widget %q", ie.Property, w.ID)
			} else {
				seenInline[ie.Property] = true
			}
			if ot != nil && ie.Property != "" {
				pr := ot.Properties[ie.Property]
				if pr == nil {
					c.errf("VW011", fieldPos(f, n, field), ip+".property",
						"inlineEdit property %q is not declared on %s", ie.Property, ot.APIName)
				} else {
					if ie.Property == ot.PrimaryKey {
						c.errf("VW011", fieldPos(f, n, field), ip+".property",
							"inlineEdit cannot bind primary key property %q on %s", ie.Property, ot.APIName)
					}
					if pr.IsDerived() {
						c.errf("VW011", fieldPos(f, n, field), ip+".property",
							"inlineEdit cannot bind read-only derived property %q on %s", ie.Property, ot.APIName)
					}
				}
			} else if it != nil && ie.Property != "" && it.Properties[ie.Property] == nil {
				c.errf("VW015", fieldPos(f, n, field), ip+".property",
					"inlineEdit property %q is not declared on interface @%s", ie.Property, it.APIName)
			}
			at := c.out.ActionTypes[ie.ActionType]
			if at == nil {
				if !c.checkImportedKineticRef(fieldPos(f, n, field), ip+".actionType", "actionType", ie.ActionType) {
					c.errf("VW011", fieldPos(f, n, field), ip+".actionType",
						"inlineEdit for %q references unknown actionType %q%s", ie.Property, ie.ActionType, didYouMean(ie.ActionType, keys(c.out.ActionTypes)))
				}
				continue
			}
			objParam := at.Parameters[ie.ObjectParam]
			if objParam == nil || objParam.Type.Kind != KindObjectRef {
				c.errf("VW011", fieldPos(f, n, field), ip+".objectParam",
					"inlineEdit for %q objectParam %q must be an objectRef parameter on actionType %s", ie.Property, ie.ObjectParam, at.APIName)
			} else if rowOT != nil && !actionParamMatchesObjectType(objParam.Type, rowOT) {
				c.errf("VW011", fieldPos(f, n, field), ip+".objectParam",
					"inlineEdit for %q objectParam %q targets incompatible type for widget objectType %s", ie.Property, ie.ObjectParam, rowOT.APIName)
			} else if rowIT != nil && !actionParamMatchesInterfaceType(objParam.Type, rowIT) {
				c.errf("VW015", fieldPos(f, n, field), ip+".objectParam",
					"inlineEdit for %q in widget %q: objectParam %q must bind objectRef<@%s> (or an ancestor interface) for polymorphic widget", ie.Property, w.ID, ie.ObjectParam, rowIT.APIName)
			}
			valParam := at.Parameters[ie.ValueParam]
			if valParam == nil {
				c.errf("VW011", fieldPos(f, n, field), ip+".valueParam",
					"inlineEdit for %q valueParam %q is not declared on actionType %s", ie.Property, ie.ValueParam, at.APIName)
			}
			for paramName := range ie.ParamBindings {
				if at.Parameters[paramName] == nil {
					c.errf("VW011", fieldPos(f, n, field), ip+".paramBindings",
						"inlineEdit for %q binds unknown parameter %q on actionType %s", ie.Property, paramName, at.APIName)
				}
			}
		}
	}

	// VW012: markdown_card declarative variable interpolation (zero-eval, XSS-safe) and object_diff validation.
	if w.MarkdownTemplate != "" && w.Kind != "markdown_card" {
		c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
			"widget %q of kind %q does not support markdownTemplate (only markdown_card)", w.ID, w.Kind)
	}
	if (w.DiffMode != "" || w.CompareVariable != "" || len(w.DiffProperties) > 0) && w.Kind != "object_diff" {
		c.errf("VW012", fieldPos(f, n, field), wp+".diffMode",
			"widget %q of kind %q does not support diffMode/compareVariable/diffProperties (only object_diff)", w.ID, w.Kind)
	}
	if w.Kind == "markdown_card" {
		c.validateWorkshopMarkdownCard(f, n, field, wp, w, vars)
	}
	if w.Kind == "object_diff" {
		c.validateWorkshopObjectDiff(f, n, field, wp, w, ot, vars)
	}

	// VW013: self-referential hierarchical tree_table widget validation.
	if (w.ParentProperty != "" || w.MaxDepth != 0) && w.Kind != "tree_table" {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"widget %q of kind %q does not support parentProperty/maxDepth (only tree_table)", w.ID, w.Kind)
	}
	if w.Kind == "tree_table" {
		c.validateWorkshopTreeTable(f, n, field, wp, w, ot, vars)
	}

	// VW014: multi-layer spatial_map and SLA-tracked operational_queue widget validation.
	if len(w.Layers) > 0 && w.Kind != "spatial_map" {
		c.errf("VW014", fieldPos(f, n, field), wp+".layers",
			"widget %q of kind %q does not support layers (only spatial_map)", w.ID, w.Kind)
	}
	if w.Queue != nil && w.Kind != "operational_queue" {
		c.errf("VW014", fieldPos(f, n, field), wp+".queue",
			"widget %q of kind %q does not support queue config (only operational_queue)", w.ID, w.Kind)
	}
	if w.Kind == "spatial_map" {
		c.validateWorkshopSpatialMap(f, n, field, wp, w, vars)
	}
	if w.Kind == "operational_queue" {
		c.validateWorkshopOperationalQueue(f, n, field, wp, w, ot, it, rowOT, rowIT, vars)
	}

	// VW015: parameterized quiver_card embed validation.
	if w.QuiverCard != nil && w.Kind != "quiver_card" {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard",
			"widget %q of kind %q does not support quiverCard config (only quiver_card)", w.ID, w.Kind)
	}
	if w.Kind == "quiver_card" {
		c.validateWorkshopQuiverCard(f, n, field, wp, w, vars)
	}

	// VW016: process_flow state-machine process mining widget validation.
	if w.ProcessFlow != nil && w.Kind != "process_flow" {
		c.errf("VW016", fieldPos(f, n, field), wp+".processFlow",
			"widget %q of kind %q does not support processFlow config (only process_flow)", w.ID, w.Kind)
	}
	if w.Kind == "process_flow" {
		c.validateWorkshopProcessFlow(f, n, field, wp, w, ot, rowSources, vars, pageIDs, app)
	}

	// VW018: embedded_module single-widget structure validation (cross-app targets, bindings, cycles, and depth > 3 checked in checkWorkshopEmbeddedModules).
	if w.EmbeddedModule != nil && w.Kind != "embedded_module" {
		c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule",
			"widget %q of kind %q does not support embeddedModule config (only embedded_module)", w.ID, w.Kind)
	}
	if w.Kind == "embedded_module" {
		if w.EmbeddedModule == nil || strings.TrimSpace(w.EmbeddedModule.TargetApp) == "" {
			c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.targetApp",
				"embedded_module widget %q must declare embeddedModule.targetApp", w.ID)
		}
	}

	// VW020: multi-scenario concurrent decision matrix validation.
	if w.ScenarioMatrix != nil && w.Kind != "scenario_matrix" {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix",
			"widget %q of kind %q does not support scenarioMatrix config (only scenario_matrix)", w.ID, w.Kind)
	}
	if w.Kind == "scenario_matrix" {
		c.validateWorkshopScenarioMatrix(f, n, field, wp, w, vars)
	}

	// VW021: sandboxed custom iframe widget bridge validation.
	if w.CustomIframe != nil && w.Kind != "custom" {
		c.errf("VW021", fieldPos(f, n, field), wp+".customIframe",
			"widget %q of kind %q does not support customIframe config (only custom)", w.ID, w.Kind)
	}
	if w.Kind == "custom" && w.CustomIframe != nil {
		c.validateWorkshopCustomIframe(f, n, field, wp, app, w, vars)
	}
}

var validScenarioMatrixDirections = map[string]bool{
	"":         true,
	"maximize": true,
	"minimize": true,
	"neutral":  true,
}

var validScenarioMatrixConstraintOps = map[string]bool{
	"eq":  true,
	"ne":  true,
	"gt":  true,
	"gte": true,
	"lt":  true,
	"lte": true,
}

func (c *compiler) validateWorkshopScenarioMatrix(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	vars map[string]WorkshopVariable,
) {
	if w.ScenarioMatrix == nil {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix",
			"scenario_matrix widget %q must declare a scenarioMatrix configuration block", w.ID)
		return
	}
	sm := w.ScenarioMatrix
	if sm.MaxScenarios != 0 && (sm.MaxScenarios < 2 || sm.MaxScenarios > 6) {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix.maxScenarios",
			"scenario_matrix widget %q maxScenarios must be between 2 and 6; got %d", w.ID, sm.MaxScenarios)
	}
	varName := strings.TrimSpace(sm.ObjectSetVariable)
	if varName == "" {
		varName = strings.TrimSpace(w.InputVariable)
	}
	var targetProps map[string]*Property
	var targetOwner string
	if varName == "" {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix.objectSetVariable",
			"scenario_matrix widget %q must bind an objectSet variable via scenarioMatrix.objectSetVariable or inputVariable", w.ID)
	} else if v, ok := vars[varName]; !ok {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix.objectSetVariable",
			"scenario_matrix widget %q references undeclared variable %q", w.ID, varName)
	} else if v.Kind != "objectSet" {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix.objectSetVariable",
			"scenario_matrix widget %q variable %q must have kind objectSet (got %q)", w.ID, varName, v.Kind)
	} else if v.InterfaceType != "" {
		if it := c.out.InterfaceTypes[v.InterfaceType]; it != nil {
			targetProps = it.Properties
			targetOwner = "@" + it.APIName
		}
	} else if v.ObjectType != "" {
		if ot := c.out.ObjectTypes[v.ObjectType]; ot != nil {
			targetProps = ot.Properties
			targetOwner = ot.APIName
		}
	}
	if len(sm.Metrics) == 0 {
		c.errf("VW020", fieldPos(f, n, field), wp+".scenarioMatrix.metrics",
			"scenario_matrix widget %q must declare at least one KPI metric", w.ID)
		return
	}
	seenMetricIDs := map[string]bool{}
	for mi, m := range sm.Metrics {
		mp := fmt.Sprintf("%s.scenarioMatrix.metrics[%d]", wp, mi)
		mid := strings.TrimSpace(m.ID)
		if !reMemberName.MatchString(mid) {
			c.errf("VW020", fieldPos(f, n, field), mp+".id",
				"scenario_matrix widget %q metric id %q must match %s", w.ID, m.ID, reMemberName)
		} else if seenMetricIDs[mid] {
			c.errf("VW020", fieldPos(f, n, field), mp+".id",
				"scenario_matrix widget %q declares duplicate metric id %q", w.ID, mid)
		} else {
			seenMetricIDs[mid] = true
		}
		if strings.TrimSpace(m.Label) == "" {
			c.errf("VW020", fieldPos(f, n, field), mp+".label",
				"scenario_matrix widget %q metric %q label is required", w.ID, mid)
		}
		if m.Op == "" || !validWorkshopMetricOps[m.Op] {
			c.errf("VW020", fieldPos(f, n, field), mp+".op",
				"scenario_matrix widget %q metric %q has invalid op %q", w.ID, mid, m.Op)
		}
		if m.Op != "count" && strings.TrimSpace(m.Field) == "" {
			c.errf("VW020", fieldPos(f, n, field), mp+".field",
				"scenario_matrix widget %q metric %q with op=%s requires field", w.ID, mid, m.Op)
		}
		if m.Field != "" && targetProps != nil && targetProps[m.Field] == nil {
			c.errf("VW020", fieldPos(f, n, field), mp+".field",
				"scenario_matrix widget %q metric %q field %q is not declared on %s", w.ID, mid, m.Field, targetOwner)
		}
		if m.Weight < 0 {
			c.errf("VW020", fieldPos(f, n, field), mp+".weight",
				"scenario_matrix widget %q metric %q weight must be >= 0; got %v", w.ID, mid, m.Weight)
		}
		if !validScenarioMatrixDirections[m.Direction] {
			c.errf("VW020", fieldPos(f, n, field), mp+".direction",
				"scenario_matrix widget %q metric %q has invalid direction %q (expected maximize, minimize, or neutral)", w.ID, mid, m.Direction)
		}
		if m.ConstraintOp != "" || m.ConstraintValue != nil {
			if !validScenarioMatrixConstraintOps[m.ConstraintOp] {
				c.errf("VW020", fieldPos(f, n, field), mp+".constraintOp",
					"scenario_matrix widget %q metric %q has invalid constraintOp %q (expected eq, ne, gt, gte, lt, or lte)", w.ID, mid, m.ConstraintOp)
			}
			if m.ConstraintValue == nil {
				c.errf("VW020", fieldPos(f, n, field), mp+".constraintValue",
					"scenario_matrix widget %q metric %q with constraintOp=%s requires constraintValue", w.ID, mid, m.ConstraintOp)
			}
		}
	}
}

func isValidWorkshopIframeURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	for _, blocked := range []string{"javascript:", "data:", "vbscript:", "file:", "blob:"} {
		if strings.HasPrefix(lower, blocked) {
			return false
		}
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return true
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return true
	}
	if scheme == "http" {
		host := strings.ToLower(u.Hostname())
		return host == "localhost" || host == "127.0.0.1"
	}
	return false
}

func (c *compiler) validateWorkshopCustomIframe(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	app *WorkshopApp,
	w WorkshopWidget,
	vars map[string]WorkshopVariable,
) {
	ci := w.CustomIframe
	if !isValidWorkshopIframeURL(ci.IframeURL) {
		c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.iframeUrl",
			"custom widget %q customIframe.iframeUrl %q must be an https:// URL, http://localhost, http://127.0.0.1, or relative / path", w.ID, ci.IframeURL)
	}
	if ci.Height != 0 && (ci.Height < 120 || ci.Height > 2400) {
		c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.height",
			"custom widget %q customIframe.height must be between 120 and 2400; got %d", w.ID, ci.Height)
	}
	for _, vn := range ci.InputVariables {
		if _, ok := vars[vn]; !ok {
			c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.inputVariables",
				"custom widget %q customIframe.inputVariables references undeclared variable %q", w.ID, vn)
		}
	}
	for _, vn := range ci.WritableVariables {
		v, ok := vars[vn]
		if !ok {
			c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.writableVariables",
				"custom widget %q customIframe.writableVariables references undeclared variable %q", w.ID, vn)
			continue
		}
		if v.Kind == "function" || v.Kind == "aggregation" {
			c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.writableVariables",
				"custom widget %q customIframe.writableVariables cannot write to read-only derived variable %q (kind=%s)", w.ID, vn, v.Kind)
		}
	}
	for _, act := range ci.AllowedActions {
		if c.out.ActionTypes[act] == nil {
			if !c.checkImportedKineticRef(fieldPos(f, n, field), wp+".customIframe.allowedActions", "actionType", act) {
				c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.allowedActions",
					"custom widget %q customIframe.allowedActions references unknown actionType %q%s", w.ID, act, didYouMean(act, keys(c.out.ActionTypes)))
			}
		}
	}
	if ci.AllowStageAction && !app.EnableActionCart {
		c.errf("VW021", fieldPos(f, n, field), wp+".customIframe.allowStageAction",
			"custom widget %q enables customIframe.allowStageAction, but workshopApp %q does not set enableActionCart: true", w.ID, app.APIName)
	}
}

func (c *compiler) validateWorkshopProcessFlow(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	ot *ObjectType,
	rowSources []workshopObjectSource,
	vars map[string]WorkshopVariable,
	pageIDs map[string]bool,
	app *WorkshopApp,
) {
	if strings.TrimSpace(w.InputVariable) == "" {
		c.errf("VW016", fieldPos(f, n, field), wp+".inputVariable",
			"process_flow widget %q requires an objectSet inputVariable bound to a materialized ObjectType", w.ID)
	} else if inVar, ok := vars[w.InputVariable]; ok {
		if inVar.Kind != "objectSet" {
			c.errf("VW016", fieldPos(f, n, field), wp+".inputVariable",
				"process_flow widget %q inputVariable %q must have kind objectSet (got %q)", w.ID, w.InputVariable, inVar.Kind)
		} else if strings.TrimSpace(inVar.InterfaceType) != "" {
			c.errf("VW016", fieldPos(f, n, field), wp+".inputVariable",
				"process_flow widget %q inputVariable %q cannot bind interfaceType @%s; process mining requires a materialized ObjectType", w.ID, w.InputVariable, inVar.InterfaceType)
		}
	}
	if ot != nil && !ot.HasMaterializedTable() {
		c.errf("VW016", fieldPos(f, n, field), wp+".inputVariable",
			"process_flow widget %q objectType %q is virtual; process mining requires a materialized ObjectType", w.ID, ot.APIName)
	}
	if w.ProcessFlow == nil {
		c.errf("VW016", fieldPos(f, n, field), wp+".processFlow",
			"process_flow widget %q requires a processFlow configuration block", w.ID)
		return
	}
	pf := w.ProcessFlow
	if pf.SLAThresholdSeconds <= 0 {
		c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.slaThresholdSeconds",
			"process_flow widget %q slaThresholdSeconds must be > 0; got %d", w.ID, pf.SLAThresholdSeconds)
	}
	if pf.WindowDays < 0 {
		c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.windowDays",
			"process_flow widget %q windowDays must be >= 0; got %d", w.ID, pf.WindowDays)
	}
	if pf.TopVariantsLimit < 0 || pf.TopVariantsLimit > 50 {
		c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.topVariantsLimit",
			"process_flow widget %q topVariantsLimit must be between 0 and 50; got %d", w.ID, pf.TopVariantsLimit)
	}
	if ot != nil {
		stateProp := strings.TrimSpace(pf.StateProperty)
		if stateProp == "" {
			if ot.StateMachine == nil || strings.TrimSpace(ot.StateMachine.Property) == "" {
				c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.stateProperty",
					"process_flow widget %q requires objectType %q to declare stateMachine or specify an enum processFlow.stateProperty", w.ID, ot.APIName)
			}
		} else {
			pr := ot.Properties[stateProp]
			if pr == nil {
				c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.stateProperty",
					"process_flow widget %q stateProperty %q not found on %s", w.ID, stateProp, ot.APIName)
			} else if pr.IsDerived() || pr.Cipher != nil || pr.Type.Base != TString {
				c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.stateProperty",
					"process_flow widget %q stateProperty %s.%s must be a stored non-cipher string property", w.ID, ot.APIName, stateProp)
			} else {
				isSM := ot.StateMachine != nil && strings.TrimSpace(ot.StateMachine.Property) == stateProp
				hasEnum := len(pr.Constraints.Enum) > 0
				if !hasEnum && pr.ValueType != "" {
					if vt := c.out.ValueTypes[pr.ValueType]; vt != nil && len(vt.Constraints.Enum) > 0 {
						hasEnum = true
					}
				}
				if !isSM && !hasEnum {
					c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.stateProperty",
						"process_flow widget %q stateProperty %s.%s must be backed by stateMachine or string enum constraints", w.ID, ot.APIName, stateProp)
				}
			}
		}
		if tgt := strings.TrimSpace(pf.TargetVariable); tgt != "" {
			tv, ok := vars[tgt]
			if !ok {
				c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.targetVariable",
					"process_flow widget %q targetVariable %q is not declared in workshopApp.variables", w.ID, tgt)
			} else if tv.Kind != "objectSet" || tv.ObjectType != ot.APIName {
				c.errf("VW016", fieldPos(f, n, field), wp+".processFlow.targetVariable",
					"process_flow widget %q targetVariable %q must be an objectSet variable of type %q", w.ID, tgt, ot.APIName)
			}
		}
	}
	if w.Events != nil {
		owner := fmt.Sprintf("widget %q", w.ID)
		validateProcessEvents := func(slot string, actions []WorkshopEventAction) {
			ep := wp + ".events." + slot
			var validOnly []WorkshopEventAction
			for i, ev := range actions {
				if !validWorkshopEventKinds[ev.Kind] {
					c.errf("VW016", fieldPos(f, n, field), fmt.Sprintf("%s[%d].kind", ep, i),
						"process_flow widget %q %s event has invalid declarative kind %q", w.ID, slot, ev.Kind)
					continue
				}
				validOnly = append(validOnly, ev)
			}
			c.validateWorkshopEvents(f, n, field, ep, w.ID, owner, validOnly, rowSources, vars, pageIDs, app)
		}
		validateProcessEvents("onNodeClick", w.Events.OnNodeClick)
		validateProcessEvents("onEdgeClick", w.Events.OnEdgeClick)
	}
}

var validWorkshopQuiverCardKinds = map[string]bool{
	"aggregate_chart":    true,
	"metric":             true,
	"timeseries_formula": true,
}

func (c *compiler) validateWorkshopQuiverCard(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	vars map[string]WorkshopVariable,
) {
	if w.QuiverCard == nil {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard",
			"quiver_card widget %q must declare a quiverCard configuration block", w.ID)
		return
	}
	qc := w.QuiverCard
	hasBoard := strings.TrimSpace(qc.BoardID) != ""
	hasKind := strings.TrimSpace(qc.CardKind) != ""
	if !hasBoard && !hasKind {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard",
			"quiver_card widget %q must declare either quiverCard.boardId or inline quiverCard.cardKind", w.ID)
	}
	if hasKind && !validWorkshopQuiverCardKinds[qc.CardKind] {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.cardKind",
			"quiver_card widget %q has invalid cardKind %q (expected aggregate_chart, metric, or timeseries_formula)", w.ID, qc.CardKind)
	}
	if qc.ChartType != "" && !validWorkshopChartTypes[qc.ChartType] {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.chartType",
			"quiver_card widget %q has invalid chartType %q (expected bar, line, area, pie, or donut)", w.ID, qc.ChartType)
	}
	if !validWorkshopMetricOps[qc.MetricOp] {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.metricOp",
			"quiver_card widget %q has invalid metricOp %q", w.ID, qc.MetricOp)
	}

	hasObj := strings.TrimSpace(qc.ObjectType) != ""
	hasIf := strings.TrimSpace(qc.InterfaceType) != ""
	if hasObj && hasIf {
		c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.interfaceType",
			"quiver_card widget %q cannot declare both objectType and interfaceType", w.ID)
	}
	var targetProps map[string]*Property
	var targetOwner string
	if hasObj {
		ot := c.out.ObjectTypes[qc.ObjectType]
		if ot == nil {
			c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.objectType",
				"quiver_card widget %q references unknown objectType %q%s", w.ID, qc.ObjectType, didYouMean(qc.ObjectType, keys(c.out.ObjectTypes)))
		} else {
			targetProps = ot.Properties
			targetOwner = ot.APIName
		}
	} else if hasIf {
		it := c.out.InterfaceTypes[qc.InterfaceType]
		if it == nil {
			c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.interfaceType",
				"quiver_card widget %q references unknown interfaceType %q%s", w.ID, qc.InterfaceType, didYouMean(qc.InterfaceType, keys(c.out.InterfaceTypes)))
		} else {
			targetProps = it.Properties
			targetOwner = "interface " + it.APIName
		}
	}
	if targetProps != nil {
		if qc.GroupBy != "" && targetProps[qc.GroupBy] == nil {
			c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.groupBy",
				"quiver_card widget %q groupBy %q not declared on %s", w.ID, qc.GroupBy, targetOwner)
		}
		if qc.MetricField != "" && targetProps[qc.MetricField] == nil {
			c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.metricField",
				"quiver_card widget %q metricField %q not declared on %s", w.ID, qc.MetricField, targetOwner)
		}
	}
	for paramName, rawBinding := range qc.ParameterBindings {
		if strings.TrimSpace(paramName) == "" {
			c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.parameterBindings",
				"quiver_card widget %q parameterBindings key must be non-empty", w.ID)
			continue
		}
		ref := strings.TrimSpace(rawBinding)
		if ref == "" {
			continue
		}
		varName := ref
		if strings.HasPrefix(ref, "{{") && strings.HasSuffix(ref, "}}") {
			inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(ref, "{{"), "}}"))
			m := reWorkshopSafeExpr.FindStringSubmatch(inner)
			if len(m) < 2 {
				c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.parameterBindings."+paramName,
					"quiver_card widget %q parameterBinding %q has invalid expression %q", w.ID, paramName, rawBinding)
				continue
			}
			varName = m[1]
		} else if idx := strings.IndexByte(ref, '.'); idx > 0 {
			prefix := ref[:idx]
			if prefix == "var" || prefix == "vars" {
				rest := ref[idx+1:]
				if dot := strings.IndexByte(rest, '.'); dot > 0 {
					varName = rest[:dot]
				} else {
					varName = rest
				}
			} else {
				varName = prefix
			}
		}
		if _, ok := vars[varName]; !ok {
			c.errf("VW015", fieldPos(f, n, field), wp+".quiverCard.parameterBindings."+paramName,
				"quiver_card widget %q parameterBinding %q references undeclared variable %q", w.ID, paramName, varName)
		}
	}
}

func propsHaveGeoProperty(props map[string]*Property) bool {
	for _, pr := range props {
		if pr != nil && (pr.Type.Base == TGeoPoint || pr.Type.Base == TGeoShape) {
			return true
		}
	}
	return false
}

func objectTypeHasGeoProperty(ot *ObjectType) bool {
	if ot == nil {
		return false
	}
	return propsHaveGeoProperty(ot.Properties)
}

func (c *compiler) validateWorkshopSpatialMap(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	vars map[string]WorkshopVariable,
) {
	if len(w.Layers) == 0 {
		c.errf("VW014", fieldPos(f, n, field), wp+".layers",
			"spatial_map widget %q must declare at least one layer", w.ID)
	}
	seenLayers := map[string]bool{}
	for li, layer := range w.Layers {
		lp := fmt.Sprintf("%s.layers[%d]", wp, li)
		lid := strings.TrimSpace(layer.ID)
		if lid == "" {
			c.errf("VW014", fieldPos(f, n, field), lp+".id",
				"spatial_map widget %q layer[%d] requires non-empty id", w.ID, li)
		} else if seenLayers[lid] {
			c.errf("VW014", fieldPos(f, n, field), lp+".id",
				"duplicate spatial_map layer id %q in widget %q", lid, w.ID)
		} else {
			seenLayers[lid] = true
		}
		if layer.Opacity < 0 || layer.Opacity > 1 {
			c.errf("VW014", fieldPos(f, n, field), lp+".opacity",
				"spatial_map layer %q opacity must be between 0 and 1; got %v", lid, layer.Opacity)
		}
		cm := strings.ToLower(strings.TrimSpace(layer.ClusterMode))
		if cm != "" && cm != "none" && cm != "geohash" {
			c.errf("VW014", fieldPos(f, n, field), lp+".clusterMode",
				"spatial_map layer %q clusterMode must be none or geohash; got %q", lid, layer.ClusterMode)
		}
		if layer.GeohashPrecision < 0 || layer.GeohashPrecision > 8 {
			c.errf("VW014", fieldPos(f, n, field), lp+".geohashPrecision",
				"spatial_map layer %q geohashPrecision must be between 1 and 8; got %d", lid, layer.GeohashPrecision)
		}
		vName := strings.TrimSpace(layer.InputVariable)
		v, ok := vars[vName]
		if vName == "" || !ok {
			c.errf("VW014", fieldPos(f, n, field), lp+".inputVariable",
				"spatial_map layer %q references undeclared inputVariable %q", lid, vName)
			continue
		}
		if v.Kind != "objectSet" {
			c.errf("VW014", fieldPos(f, n, field), lp+".inputVariable",
				"spatial_map layer %q inputVariable %q must be of kind objectSet (got %q)", lid, vName, v.Kind)
			continue
		}
		var lProps map[string]*Property
		var lOwner string
		if v.InterfaceType != "" {
			lit := c.out.InterfaceTypes[v.InterfaceType]
			if lit == nil {
				c.errf("VW015", fieldPos(f, n, field), lp+".inputVariable",
					"spatial_map layer %q inputVariable %q references unknown interfaceType %q", lid, vName, v.InterfaceType)
				continue
			}
			lProps = lit.Properties
			lOwner = "@" + lit.APIName
		} else {
			lot := c.out.ObjectTypes[v.ObjectType]
			if lot == nil {
				c.errf("VW014", fieldPos(f, n, field), lp+".inputVariable",
					"spatial_map layer %q inputVariable %q references unknown objectType %q", lid, vName, v.ObjectType)
				continue
			}
			lProps = lot.Properties
			lOwner = lot.APIName
		}
		if gp := strings.TrimSpace(layer.GeoProperty); gp != "" {
			pr := lProps[gp]
			if pr == nil {
				c.errf("VW014", fieldPos(f, n, field), lp+".geoProperty",
					"spatial_map layer %q geoProperty %q not found on %s", lid, gp, lOwner)
			} else if pr.Type.Base != TGeoPoint && pr.Type.Base != TGeoShape {
				c.errf("VW014", fieldPos(f, n, field), lp+".geoProperty",
					"spatial_map layer %q geoProperty %s.%s has type %s, expected geopoint or geoshape", lid, lOwner, gp, pr.Type)
			}
		} else if !propsHaveGeoProperty(lProps) {
			c.errf("VW014", fieldPos(f, n, field), lp+".geoProperty",
				"spatial_map layer %q %s declares no geopoint or geoshape property", lid, lOwner)
		}
		if cp := strings.TrimSpace(layer.ColorProperty); cp != "" && lProps[cp] == nil {
			c.errf("VW014", fieldPos(f, n, field), lp+".colorProperty",
				"spatial_map layer %q colorProperty %q not found on %s", lid, cp, lOwner)
		}
	}
	if targetVar := strings.TrimSpace(w.GeofenceTargetVariable); targetVar != "" {
		tv, ok := vars[targetVar]
		if !ok {
			c.errf("VW014", fieldPos(f, n, field), wp+".geofenceTargetVariable",
				"spatial_map widget %q geofenceTargetVariable %q is not declared in variables", w.ID, targetVar)
		} else if tv.Kind != "objectSet" {
			c.errf("VW014", fieldPos(f, n, field), wp+".geofenceTargetVariable",
				"spatial_map widget %q geofenceTargetVariable %q must be of kind objectSet (got %q)", w.ID, targetVar, tv.Kind)
		} else if tv.InterfaceType != "" {
			if tit := c.out.InterfaceTypes[tv.InterfaceType]; tit == nil || !propsHaveGeoProperty(tit.Properties) {
				c.errf("VW015", fieldPos(f, n, field), wp+".geofenceTargetVariable",
					"spatial_map widget %q geofenceTargetVariable %q interfaceType @%s declares no geopoint or geoshape property", w.ID, targetVar, tv.InterfaceType)
			}
		} else if tot := c.out.ObjectTypes[tv.ObjectType]; !objectTypeHasGeoProperty(tot) {
			c.errf("VW014", fieldPos(f, n, field), wp+".geofenceTargetVariable",
				"spatial_map widget %q geofenceTargetVariable %q objectType %s declares no geopoint or geoshape property", w.ID, targetVar, tv.ObjectType)
		}
	}
}

func (c *compiler) validateWorkshopOperationalQueue(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	ot *ObjectType,
	it *InterfaceType,
	rowOT *ObjectType,
	rowIT *InterfaceType,
	vars map[string]WorkshopVariable,
) {
	if ot == nil && it == nil {
		c.errf("VW014", fieldPos(f, n, field), wp+".inputVariable",
			"operational_queue widget %q requires objectType or an objectSet inputVariable", w.ID)
	}
	if w.InputVariable != "" {
		if inVar, ok := vars[w.InputVariable]; ok && inVar.Kind != "objectSet" {
			c.errf("VW014", fieldPos(f, n, field), wp+".inputVariable",
				"operational_queue widget %q inputVariable %q must be of kind objectSet (got %q)", w.ID, w.InputVariable, inVar.Kind)
		}
	}
	if w.Queue == nil {
		c.errf("VW014", fieldPos(f, n, field), wp+".queue",
			"operational_queue widget %q requires a queue configuration block", w.ID)
		return
	}
	q := w.Queue
	if q.AtRiskMinutes < 0 {
		c.errf("VW014", fieldPos(f, n, field), wp+".queue.atRiskMinutes",
			"operational_queue widget %q atRiskMinutes must be >= 0; got %d", w.ID, q.AtRiskMinutes)
	}
	var qProps map[string]*Property
	qOwner := ""
	qErrCode := "VW014"
	if ot != nil {
		qProps = ot.Properties
		qOwner = ot.APIName
	} else if it != nil {
		qProps = it.Properties
		qOwner = "@" + it.APIName
		qErrCode = "VW015"
	}
	slaProp := strings.TrimSpace(q.SLADueProperty)
	if slaProp == "" {
		c.errf("VW014", fieldPos(f, n, field), wp+".queue.slaDueProperty",
			"operational_queue widget %q requires queue.slaDueProperty", w.ID)
	} else if qProps != nil {
		pr := qProps[slaProp]
		if pr == nil {
			c.errf(qErrCode, fieldPos(f, n, field), wp+".queue.slaDueProperty",
				"operational_queue widget %q slaDueProperty %q not found on %s", w.ID, slaProp, qOwner)
		} else if pr.Type.Base != TTimestamp && pr.Type.Base != TDate {
			c.errf(qErrCode, fieldPos(f, n, field), wp+".queue.slaDueProperty",
				"operational_queue widget %q slaDueProperty %s.%s has type %s, expected timestamp or date", w.ID, qOwner, slaProp, pr.Type)
		}
	}
	if qProps != nil {
		for _, pair := range []struct{ key, name string }{
			{"priorityProperty", q.PriorityProperty},
			{"assigneeProperty", q.AssigneeProperty},
			{"statusProperty", q.StatusProperty},
		} {
			if p := strings.TrimSpace(pair.name); p != "" && qProps[p] == nil {
				c.errf(qErrCode, fieldPos(f, n, field), wp+".queue."+pair.key,
					"operational_queue widget %q %s %q not found on %s", w.ID, pair.key, p, qOwner)
			}
		}
	}
	validateQueueAct := func(slot string, act *WorkshopQueueAction, requireAssignee bool) {
		if act == nil {
			return
		}
		ap := wp + ".queue." + slot
		at := c.out.ActionTypes[strings.TrimSpace(act.ActionType)]
		if at == nil {
			if !c.checkImportedKineticRef(fieldPos(f, n, field), ap+".actionType", "actionType", strings.TrimSpace(act.ActionType)) {
				c.errf("VW014", fieldPos(f, n, field), ap+".actionType",
					"operational_queue %s references unknown actionType %q%s", slot, act.ActionType, didYouMean(act.ActionType, keys(c.out.ActionTypes)))
			}
			return
		}
		objParam := at.Parameters[strings.TrimSpace(act.ObjectParam)]
		if objParam == nil || objParam.Type.Kind != KindObjectRef {
			c.errf("VW014", fieldPos(f, n, field), ap+".objectParam",
				"operational_queue %s objectParam %q must be an objectRef parameter on %s", slot, act.ObjectParam, at.APIName)
		} else if rowOT != nil && !actionParamMatchesObjectType(objParam.Type, rowOT) {
			c.errf("VW014", fieldPos(f, n, field), ap+".objectParam",
				"operational_queue %s objectParam %q targets incompatible type for %s", slot, act.ObjectParam, rowOT.APIName)
		} else if rowIT != nil && !actionParamMatchesInterfaceType(objParam.Type, rowIT) {
			c.errf("VW015", fieldPos(f, n, field), ap+".objectParam",
				"operational_queue widget %q: %s objectParam %q must bind objectRef<@%s> (or an ancestor interface) for polymorphic queue", w.ID, slot, act.ObjectParam, rowIT.APIName)
		}
		if requireAssignee && strings.TrimSpace(act.AssigneeParam) == "" {
			c.errf("VW014", fieldPos(f, n, field), ap+".assigneeParam",
				"operational_queue %s requires assigneeParam on %s", slot, at.APIName)
		} else if apName := strings.TrimSpace(act.AssigneeParam); apName != "" && at.Parameters[apName] == nil {
			c.errf("VW014", fieldPos(f, n, field), ap+".assigneeParam",
				"operational_queue %s assigneeParam %q not declared on %s", slot, apName, at.APIName)
		}
		for paramName := range act.ParamBindings {
			if at.Parameters[paramName] == nil {
				c.errf("VW014", fieldPos(f, n, field), ap+".paramBindings."+paramName,
					"operational_queue %s binds unknown parameter %q on %s", slot, paramName, at.APIName)
			}
		}
	}
	validateQueueAct("claimAction", q.ClaimAction, false)
	validateQueueAct("reassignAction", q.ReassignAction, true)
	validateQueueAct("resolveAction", q.ResolveAction, false)
}

func (c *compiler) validateWorkshopTreeTable(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	ot *ObjectType,
	vars map[string]WorkshopVariable,
) {
	if ot == nil {
		c.errf("VW013", fieldPos(f, n, field), wp+".objectType",
			"tree_table widget %q requires objectType or an objectSet inputVariable", w.ID)
	}
	if w.InputVariable != "" {
		if inVar, ok := vars[w.InputVariable]; ok && inVar.Kind != "objectSet" {
			c.errf("VW013", fieldPos(f, n, field), wp+".inputVariable",
				"tree_table widget %q inputVariable %q must be of kind objectSet (got %q)", w.ID, w.InputVariable, inVar.Kind)
		}
	}
	if w.MaxDepth != 0 && (w.MaxDepth < 1 || w.MaxDepth > 10) {
		c.errf("VW013", fieldPos(f, n, field), wp+".maxDepth",
			"tree_table widget %q maxDepth must be between 1 and 10; got %d", w.ID, w.MaxDepth)
	}
	parentPropName := strings.TrimSpace(w.ParentProperty)
	if parentPropName == "" {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"tree_table widget %q requires parentProperty referencing a self-referential foreign key", w.ID)
		return
	}
	if ot == nil {
		return
	}
	parentProp := ot.Properties[parentPropName]
	if parentProp == nil {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"tree_table widget %q parentProperty %q not found on %s%s", w.ID, parentPropName, ot.APIName, didYouMean(parentPropName, ot.PropertyOrder))
		return
	}
	if parentPropName == ot.PrimaryKey {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"tree_table widget %q parentProperty %q cannot be the primary key of %s", w.ID, parentPropName, ot.APIName)
		return
	}
	if parentProp.IsDerived() || !parentProp.Type.Base.IsScalar() {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"tree_table widget %q parentProperty %s.%s must be a stored single-valued scalar property", w.ID, ot.APIName, parentPropName)
		return
	}
	if pkProp := ot.Properties[ot.PrimaryKey]; pkProp != nil && parentProp.Type.Base != pkProp.Type.Base {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"tree_table widget %q parentProperty %s.%s (%s) must match primary key type (%s)", w.ID, ot.APIName, parentPropName, parentProp.Type, pkProp.Type)
		return
	}
	hasSelfFKLink := false
	for _, lt := range c.out.LinkTypes {
		if lt.From.ObjectType == ot.APIName && lt.To.ObjectType == ot.APIName &&
			lt.ForeignKey != nil && lt.ForeignKey.On == ot.APIName && lt.ForeignKey.Property == parentPropName &&
			(lt.From.Cardinality == CardOne || lt.To.Cardinality == CardOne) {
			hasSelfFKLink = true
			break
		}
	}
	if !hasSelfFKLink {
		c.errf("VW013", fieldPos(f, n, field), wp+".parentProperty",
			"tree_table widget %q parentProperty %q on %s must be backed by a self-referential single-valued foreignKey linkType", w.ID, parentPropName, ot.APIName)
	}
}

func (c *compiler) validateWorkshopMarkdownCard(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	vars map[string]WorkshopVariable,
) {
	tpl := strings.TrimSpace(w.MarkdownTemplate)
	if tpl == "" {
		c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
			"markdown_card widget %q must declare a non-empty markdownTemplate", w.ID)
		return
	}
	lower := strings.ToLower(tpl)
	for _, pat := range forbiddenMarkdownPatterns {
		if strings.Contains(lower, pat) {
			c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
				"markdown_card widget %q markdownTemplate contains forbidden raw HTML or script markup %q", w.ID, pat)
		}
	}
	if strings.Count(tpl, "{{") != strings.Count(tpl, "}}") {
		c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
			"markdown_card widget %q markdownTemplate has unbalanced {{ }} delimiters", w.ID)
		return
	}
	for _, m := range reWorkshopMustacheToken.FindAllStringSubmatch(tpl, -1) {
		rawExpr := strings.TrimSpace(m[1])
		parsed := reWorkshopSafeExpr.FindStringSubmatch(rawExpr)
		if parsed == nil {
			c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
				"markdown_card widget %q interpolation %q must be a declarative variable path like {{var}} or {{selectedObj.prop}}", w.ID, rawExpr)
			continue
		}
		varName, propName := parsed[1], parsed[2]
		v, ok := vars[varName]
		if !ok {
			c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
				"markdown_card widget %q references undeclared variable %q", w.ID, varName)
			continue
		}
		if propName == "" {
			continue
		}
		switch v.Kind {
		case "selectedObject":
			if propName != "pk" && propName != "rid" && propName != "type" {
				if v.InterfaceType != "" {
					if it := c.out.InterfaceTypes[v.InterfaceType]; it != nil && it.Properties[propName] == nil {
						c.errf("VW015", fieldPos(f, n, field), wp+".markdownTemplate",
							"markdown_card widget %q references unknown property %q on interface @%s (variable %q)", w.ID, propName, it.APIName, varName)
					}
				} else if ot := c.out.ObjectTypes[v.ObjectType]; ot != nil && ot.Properties[propName] == nil {
					c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
						"markdown_card widget %q references unknown property %q on %s (variable %q)", w.ID, propName, ot.APIName, varName)
				}
			}
		case "objectSet":
			if propName != "count" {
				c.errf("VW012", fieldPos(f, n, field), wp+".markdownTemplate",
					"markdown_card widget %q objectSet variable %q only supports .count property (got %q)", w.ID, varName, propName)
			}
		}
	}
}

func (c *compiler) validateWorkshopObjectDiff(
	f string,
	n *yaml.Node,
	field string,
	wp string,
	w WorkshopWidget,
	ot *ObjectType,
	vars map[string]WorkshopVariable,
) {
	mode := strings.TrimSpace(w.DiffMode)
	if mode != "" && mode != "objects" && mode != "scenario" {
		c.errf("VW012", fieldPos(f, n, field), wp+".diffMode",
			"object_diff widget %q has invalid diffMode %q (expected objects or scenario)", w.ID, mode)
	}
	if mode == "" {
		if w.CompareVariable != "" {
			mode = "objects"
		} else {
			mode = "scenario"
		}
	}
	if strings.TrimSpace(w.InputVariable) == "" {
		c.errf("VW012", fieldPos(f, n, field), wp+".inputVariable",
			"object_diff widget %q requires inputVariable referencing a selectedObject variable", w.ID)
	} else if inVar, ok := vars[w.InputVariable]; ok && inVar.Kind != "selectedObject" {
		c.errf("VW012", fieldPos(f, n, field), wp+".inputVariable",
			"object_diff widget %q inputVariable %q must be of kind selectedObject (got %q)", w.ID, w.InputVariable, inVar.Kind)
	}
	if mode == "objects" {
		if strings.TrimSpace(w.CompareVariable) == "" {
			c.errf("VW012", fieldPos(f, n, field), wp+".compareVariable",
				"object_diff widget %q with diffMode=objects requires compareVariable", w.ID)
		} else if cmpVar, ok := vars[w.CompareVariable]; !ok {
			c.errf("VW012", fieldPos(f, n, field), wp+".compareVariable",
				"object_diff widget %q references undeclared compareVariable %q", w.ID, w.CompareVariable)
		} else if cmpVar.Kind != "selectedObject" {
			c.errf("VW012", fieldPos(f, n, field), wp+".compareVariable",
				"object_diff widget %q compareVariable %q must be of kind selectedObject (got %q)", w.ID, w.CompareVariable, cmpVar.Kind)
		} else if inVar, okIn := vars[w.InputVariable]; okIn && inVar.ObjectType != "" && cmpVar.ObjectType != "" && inVar.ObjectType != cmpVar.ObjectType {
			c.errf("VW012", fieldPos(f, n, field), wp+".compareVariable",
				"object_diff widget %q compares incompatible objectTypes %q and %q", w.ID, inVar.ObjectType, cmpVar.ObjectType)
		}
	} else if mode == "scenario" && strings.TrimSpace(w.CompareVariable) != "" {
		c.errf("VW012", fieldPos(f, n, field), wp+".compareVariable",
			"object_diff widget %q with diffMode=scenario cannot also declare compareVariable", w.ID)
	}
	if ot != nil {
		for _, propName := range w.DiffProperties {
			if ot.Properties[propName] == nil {
				c.errf("VW012", fieldPos(f, n, field), wp+".diffProperties",
					"object_diff widget %q diffProperties references unknown property %q on %s", w.ID, propName, ot.APIName)
			}
		}
	}
}

func actionParamMatchesObjectType(pt ParamType, ot *ObjectType) bool {
	if ot == nil {
		return true
	}
	if pt.ObjectType != "" {
		return pt.ObjectType == ot.APIName
	}
	if pt.Interface != "" {
		for _, impl := range ot.Implements {
			if impl == pt.Interface {
				return true
			}
		}
		return false
	}
	return false
}

func actionParamMatchesInterfaceType(pt ParamType, it *InterfaceType) bool {
	if it == nil {
		return true
	}
	if pt.Interface == "" {
		return false
	}
	return pt.Interface == it.APIName || it.ExtendsInterface(pt.Interface)
}

func (c *compiler) validateWorkshopEvents(
	f string,
	n *yaml.Node,
	field string,
	ep string,
	widgetID string,
	owner string,
	actions []WorkshopEventAction,
	rows []workshopObjectSource,
	vars map[string]WorkshopVariable,
	pageIDs map[string]bool,
	app *WorkshopApp,
) {
	for i, ev := range actions {
		p := fmt.Sprintf("%s[%d]", ep, i)
		if !validWorkshopEventKinds[ev.Kind] {
			c.errf("VW007", fieldPos(f, n, field), p+".kind",
				"widget %q event has invalid kind %q", widgetID, ev.Kind)
			continue
		}
		switch ev.Kind {
		case "navigatePage":
			if ev.PageID == "" || !pageIDs[ev.PageID] {
				c.errf("VW007", fieldPos(f, n, field), p+".pageId",
					"widget %q navigatePage references unknown pageId %q", widgetID, ev.PageID)
			}
		case "navigateApp":
			if strings.TrimSpace(ev.TargetApp) == "" {
				c.errf("VW007", fieldPos(f, n, field), p+".targetApp",
					"widget %q navigateApp requires targetApp", widgetID)
			}
			for _, bk := range keys(ev.VariableBindings) {
				bindExpr := ev.VariableBindings[bk]
				for _, m := range reWorkshopVarTemplate.FindAllStringSubmatch(bindExpr, -1) {
					if _, ok := vars[m[1]]; !ok {
						c.errf("VW007", fieldPos(f, n, field), p+".variableBindings."+bk,
							"widget %q navigateApp binding %q references undeclared variable %q", widgetID, bk, m[1])
					}
				}
			}
		case "setVariable", "refreshObjectSet", "resetFilters":
			if ev.TargetVariable == "" {
				c.errf("VW007", fieldPos(f, n, field), p+".targetVariable",
					"widget %q event %s requires targetVariable", widgetID, ev.Kind)
			} else if _, ok := vars[ev.TargetVariable]; !ok {
				c.errf("VW007", fieldPos(f, n, field), p+".targetVariable",
					"widget %q event %s references undeclared variable %q", widgetID, ev.Kind, ev.TargetVariable)
			}
		case "openDrawer":
			if ev.ObjectView == "" && ev.ActionType == "" {
				c.errf("VW007", fieldPos(f, n, field), p,
					"widget %q openDrawer event must specify objectView or actionType", widgetID)
			}
			if ev.ObjectView != "" && c.out.ObjectViews[ev.ObjectView] == nil {
				c.errf("VW007", fieldPos(f, n, field), p+".objectView",
					"widget %q openDrawer references unknown objectView %q", widgetID, ev.ObjectView)
			}
			if ev.ActionType != "" && c.out.ActionTypes[ev.ActionType] == nil {
				if !c.checkImportedKineticRef(fieldPos(f, n, field), p+".actionType", "actionType", ev.ActionType) {
					c.errf("VW007", fieldPos(f, n, field), p+".actionType",
						"widget %q openDrawer references unknown actionType %q", widgetID, ev.ActionType)
				}
			} else if ev.ActionType != "" && ev.ObjectView == "" {
				c.checkWorkshopActionObjects(f, n, field, p, "VW007", owner, c.out.ActionTypes[ev.ActionType], ev.ParamBindings, rows, vars)
			}
		case "openActionDrawer":
			at := c.out.ActionTypes[ev.ActionType]
			if at == nil {
				if !c.checkImportedKineticRef(fieldPos(f, n, field), p+".actionType", "actionType", ev.ActionType) {
					c.errf("VW007", fieldPos(f, n, field), p+".actionType",
						"widget %q openActionDrawer references unknown actionType %q%s", widgetID, ev.ActionType, didYouMean(ev.ActionType, keys(c.out.ActionTypes)))
				}
			} else {
				for _, paramName := range keys(ev.ParamBindings) {
					if at.Parameters[paramName] == nil {
						c.errf("VW007", fieldPos(f, n, field), p+".paramBindings."+paramName,
							"widget %q openActionDrawer binds unknown parameter %q on %s", widgetID, paramName, at.APIName)
					}
					for _, m := range reWorkshopVarTemplate.FindAllStringSubmatch(ev.ParamBindings[paramName], -1) {
						if _, ok := vars[m[1]]; !ok {
							c.errf("VW007", fieldPos(f, n, field), p+".paramBindings."+paramName,
								"widget %q openActionDrawer binding %q references undeclared variable %q", widgetID, paramName, m[1])
						}
					}
				}
				c.checkWorkshopActionObjects(f, n, field, p, "VW007", owner, at, ev.ParamBindings, rows, vars)
			}
		case "runAction", "stageAction":
			if ev.Kind == "stageAction" && !app.EnableActionCart {
				c.errf("VW007", fieldPos(f, n, field), p+".kind",
					"%s uses stageAction, but workshopApp %q does not set enableActionCart: true, so the staged action could be neither seen nor submitted",
					owner, app.APIName)
			}
			at := c.out.ActionTypes[ev.ActionType]
			if at == nil {
				if !c.checkImportedKineticRef(fieldPos(f, n, field), p+".actionType", "actionType", ev.ActionType) {
					c.errf("VW007", fieldPos(f, n, field), p+".actionType",
						"widget %q %s references unknown actionType %q", widgetID, ev.Kind, ev.ActionType)
				}
			} else {
				for paramName := range ev.ParamBindings {
					if at.Parameters[paramName] == nil {
						c.errf("VW007", fieldPos(f, n, field), p+".paramBindings",
							"widget %q %s binds unknown parameter %q on %s", widgetID, ev.Kind, paramName, at.APIName)
					}
				}
				c.checkWorkshopActionObjects(f, n, field, p, "VW007", owner, at, ev.ParamBindings, rows, vars)
			}
		case "generateDossier":
			if strings.TrimSpace(ev.ReportID) == "" {
				c.errf("VW007", fieldPos(f, n, field), p+".reportId",
					"widget %q generateDossier requires non-empty reportId", widgetID)
			}
			for _, bk := range keys(ev.ParamBindings) {
				bindExpr := ev.ParamBindings[bk]
				for _, m := range reWorkshopVarTemplate.FindAllStringSubmatch(bindExpr, -1) {
					if _, ok := vars[m[1]]; !ok {
						c.errf("VW007", fieldPos(f, n, field), p+".paramBindings."+bk,
							"widget %q generateDossier binding %q references undeclared variable %q", widgetID, bk, m[1])
					}
				}
			}
		}
	}
}

// checkWorkshopCrossAppNavigation runs after all WorkshopApps are registered so navigateApp
// targets, pageIds, and variableBindings work regardless of YAML file load order.
func (c *compiler) checkWorkshopCrossAppNavigation() {
	checkActions := func(f string, n *yaml.Node, field, ep, widgetID, owner string, actions []WorkshopEventAction, rows []workshopObjectSource, vars map[string]WorkshopVariable) {
		for i, ev := range actions {
			if ev.Kind != "navigateApp" || strings.TrimSpace(ev.TargetApp) == "" {
				continue
			}
			p := fmt.Sprintf("%s[%d]", ep, i)
			target := c.out.WorkshopApps[ev.TargetApp]
			if target == nil {
				c.errf("VW007", fieldPos(f, n, field), p+".targetApp",
					"widget %q navigateApp references unknown targetApp %q%s", widgetID, ev.TargetApp, didYouMean(ev.TargetApp, keys(c.out.WorkshopApps)))
				continue
			}
			if ev.PageID != "" {
				foundPage := false
				for _, pg := range target.Pages {
					if pg.ID == ev.PageID {
						foundPage = true
						break
					}
				}
				if !foundPage {
					c.errf("VW007", fieldPos(f, n, field), p+".pageId",
						"widget %q navigateApp references unknown pageId %q on targetApp %q", widgetID, ev.PageID, ev.TargetApp)
				}
			}
			targetVars := make(map[string]WorkshopVariable, len(target.Variables))
			for _, v := range target.Variables {
				targetVars[v.Name] = v
			}
			for _, tvName := range keys(ev.VariableBindings) {
				tv, ok := targetVars[tvName]
				if !ok {
					c.errf("VW007", fieldPos(f, n, field), p+".variableBindings."+tvName,
						"widget %q navigateApp binds undeclared variable %q on targetApp %q", widgetID, tvName, ev.TargetApp)
				} else if tv.Kind != "scalar" && tv.Kind != "selectedObject" {
					c.errf("VW007", fieldPos(f, n, field), p+".variableBindings."+tvName,
						"widget %q navigateApp variable %q on targetApp %q has kind %q; only scalar and selectedObject variables may be bound across apps",
						widgetID, tvName, ev.TargetApp, tv.Kind)
				} else if tv.Kind == "selectedObject" {
					c.checkWorkshopNavigationObject(f, n, field, p+".variableBindings."+tvName, owner, ev.TargetApp, tv, ev.VariableBindings[tvName], rows, vars)
				}
			}
		}
	}

	checkWidget := func(f string, n *yaml.Node, field, wp string, w WorkshopWidget, vars map[string]WorkshopVariable) {
		if w.Events != nil {
			owner := fmt.Sprintf("widget %q", w.ID)
			rows := c.workshopRowSources(w, vars)
			checkActions(f, n, field, wp+".events.onRowClick", w.ID, owner, w.Events.OnRowClick, rows, vars)
			checkActions(f, n, field, wp+".events.onChartClick", w.ID, owner, w.Events.OnChartClick, rows, vars)
			checkActions(f, n, field, wp+".events.onCardClick", w.ID, owner, w.Events.OnCardClick, rows, vars)
			checkActions(f, n, field, wp+".events.onNodeClick", w.ID, owner, w.Events.OnNodeClick, rows, vars)
			checkActions(f, n, field, wp+".events.onEdgeClick", w.ID, owner, w.Events.OnEdgeClick, rows, vars)
			checkActions(f, n, field, wp+".events.onActionSuccess", w.ID, owner, w.Events.OnActionSuccess, rows, vars)
		}
		for li, layer := range w.Layers {
			if layer.Events != nil {
				rows := c.workshopLayerSources(layer, vars, "the row")
				checkActions(f, n, field, fmt.Sprintf("%s.layers[%d].events.onRowClick", wp, li), w.ID, workshopLayerOwner(layer, w), layer.Events.OnRowClick, rows, vars)
			}
		}
		for bi, btn := range w.Buttons {
			checkActions(f, n, field, fmt.Sprintf("%s.buttons[%d].events", wp, bi), w.ID, fmt.Sprintf("button %q in widget %q", btn.ID, w.ID), btn.Events, nil, vars)
		}
	}

	for _, l := range c.workshopApps {
		app := l.v
		p := "workshopApps." + app.APIName
		vars := make(map[string]WorkshopVariable, len(app.Variables))
		for _, v := range app.Variables {
			vars[v.Name] = v
		}
		for i, w := range app.Widgets {
			checkWidget(l.file, l.node, "widgets", fmt.Sprintf("%s.widgets[%d]", p, i), w, vars)
		}
		for pi, pg := range app.Pages {
			for wi, w := range pg.Widgets {
				checkWidget(l.file, l.node, "pages", fmt.Sprintf("%s.pages[%d].widgets[%d]", p, pi, wi), w, vars)
			}
		}
	}
}

// workshopVariablesCompatible verifies two WorkshopVariables can be bound across an embedded_module seam.
func (c *compiler) workshopVariablesCompatible(src, dst WorkshopVariable) bool {
	if src.Kind != dst.Kind {
		return false
	}
	switch src.Kind {
	case "scalar":
		return true
	case "selectedObject", "objectSet":
		if dst.ObjectType != "" {
			return src.ObjectType == dst.ObjectType
		}
		if dst.InterfaceType != "" {
			if src.InterfaceType != "" {
				if src.InterfaceType == dst.InterfaceType {
					return true
				}
				if srcIt := c.out.InterfaceTypes[src.InterfaceType]; srcIt != nil {
					return srcIt.ExtendsInterface(dst.InterfaceType)
				}
				return false
			}
			if srcOt := c.out.ObjectTypes[src.ObjectType]; srcOt != nil {
				for _, impl := range srcOt.Implements {
					if impl == dst.InterfaceType {
						return true
					}
				}
			}
			return false
		}
		return false
	default:
		return false
	}
}

// checkWorkshopEmbeddedModules validates embedded_module cross-app targets, bidirectional typed variable
// bindings, acyclicity, and max nesting depth <= 3 (rule VW018).
func (c *compiler) checkWorkshopEmbeddedModules() {
	type embedEdge struct {
		target string
		file   string
		node   *yaml.Node
		field  string
		path   string
		wid    string
	}
	graph := map[string][]embedEdge{}

	checkEmbed := func(app WorkshopApp, f string, n *yaml.Node, field, wp string, w WorkshopWidget, parentVars map[string]WorkshopVariable) {
		if w.Kind != "embedded_module" || w.EmbeddedModule == nil {
			return
		}
		em := w.EmbeddedModule
		targetName := strings.TrimSpace(em.TargetApp)
		if targetName == "" {
			return
		}
		if targetName == app.APIName {
			c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.targetApp",
				"embedded_module widget %q in workshopApp %q cannot embed itself", w.ID, app.APIName)
			return
		}
		target := c.out.WorkshopApps[targetName]
		if target == nil {
			c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.targetApp",
				"embedded_module widget %q references unknown targetApp %q%s", w.ID, targetName, didYouMean(targetName, keys(c.out.WorkshopApps)))
			return
		}
		graph[app.APIName] = append(graph[app.APIName], embedEdge{
			target: targetName, file: f, node: n, field: field, path: wp + ".embeddedModule", wid: w.ID,
		})
		if em.PageID != "" {
			found := false
			for _, pg := range target.Pages {
				if pg.ID == em.PageID {
					found = true
					break
				}
			}
			if !found {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.pageId",
					"embedded_module widget %q references unknown pageId %q on targetApp %q", w.ID, em.PageID, targetName)
			}
		}

		childVars := make(map[string]WorkshopVariable, len(target.Variables))
		for _, v := range target.Variables {
			childVars[v.Name] = v
		}

		// inputBindings: childVar -> parentVar (parent pushes value into child)
		for _, childVarName := range keys(em.InputBindings) {
			parentVarName := strings.TrimSpace(em.InputBindings[childVarName])
			cv, cok := childVars[childVarName]
			if !cok {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.inputBindings."+childVarName,
					"embedded_module widget %q inputBindings references undeclared child variable %q on %q", w.ID, childVarName, targetName)
				continue
			}
			if cv.Kind == "function" || cv.Kind == "aggregation" {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.inputBindings."+childVarName,
					"embedded_module widget %q cannot bind into read-only derived child variable %q (kind=%s)", w.ID, childVarName, cv.Kind)
				continue
			}
			pv, pok := parentVars[parentVarName]
			if !pok {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.inputBindings."+childVarName,
					"embedded_module widget %q inputBindings.%s references undeclared parent variable %q", w.ID, childVarName, parentVarName)
				continue
			}
			if !c.workshopVariablesCompatible(pv, cv) {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.inputBindings."+childVarName,
					"embedded_module widget %q inputBindings.%s type mismatch: parent %q (%s/%s%s) cannot bind child %q (%s/%s%s)",
					w.ID, childVarName, parentVarName, pv.Kind, pv.ObjectType, pv.InterfaceType, childVarName, cv.Kind, cv.ObjectType, cv.InterfaceType)
			}
		}

		// outputBindings: childVar -> parentVar (child emits updates back into parent)
		for _, childVarName := range keys(em.OutputBindings) {
			parentVarName := strings.TrimSpace(em.OutputBindings[childVarName])
			cv, cok := childVars[childVarName]
			if !cok {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.outputBindings."+childVarName,
					"embedded_module widget %q outputBindings references undeclared child variable %q on %q", w.ID, childVarName, targetName)
				continue
			}
			pv, pok := parentVars[parentVarName]
			if !pok {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.outputBindings."+childVarName,
					"embedded_module widget %q outputBindings.%s references undeclared parent variable %q", w.ID, childVarName, parentVarName)
				continue
			}
			if pv.Kind == "function" || pv.Kind == "aggregation" {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.outputBindings."+childVarName,
					"embedded_module widget %q cannot emit into read-only derived parent variable %q (kind=%s)", w.ID, parentVarName, pv.Kind)
				continue
			}
			if !c.workshopVariablesCompatible(cv, pv) {
				c.errf("VW018", fieldPos(f, n, field), wp+".embeddedModule.outputBindings."+childVarName,
					"embedded_module widget %q outputBindings.%s type mismatch: child %q (%s/%s%s) cannot write back to parent %q (%s/%s%s)",
					w.ID, childVarName, childVarName, cv.Kind, cv.ObjectType, cv.InterfaceType, parentVarName, pv.Kind, pv.ObjectType, pv.InterfaceType)
			}
		}
	}

	for _, l := range c.workshopApps {
		app := l.v
		p := "workshopApps." + app.APIName
		parentVars := make(map[string]WorkshopVariable, len(app.Variables))
		for _, v := range app.Variables {
			parentVars[v.Name] = v
		}
		for i, w := range app.Widgets {
			checkEmbed(app, l.file, l.node, "widgets", fmt.Sprintf("%s.widgets[%d]", p, i), w, parentVars)
		}
		for pi, pg := range app.Pages {
			for wi, w := range pg.Widgets {
				checkEmbed(app, l.file, l.node, "pages", fmt.Sprintf("%s.pages[%d].widgets[%d]", p, pi, wi), w, parentVars)
			}
		}
	}

	// Cycle detection + max nesting depth <= 3 across the embedded_module graph.
	const maxEmbedDepth = 3
	reportedCycle := map[string]bool{}
	reportedDepth := map[string]bool{}
	var dfs func(root string, cur string, depth int, stack []string, inStack map[string]bool, firstEdge embedEdge)
	dfs = func(root, cur string, depth int, stack []string, inStack map[string]bool, firstEdge embedEdge) {
		for _, e := range graph[cur] {
			if depth == 0 {
				firstEdge = e
			}
			if inStack[e.target] {
				key := root + "->" + e.target
				if !reportedCycle[key] {
					reportedCycle[key] = true
					c.errf("VW018", fieldPos(e.file, e.node, e.field), e.path+".targetApp",
						"embedded_module cycle detected: %s -> %s", strings.Join(stack, " -> "), e.target)
				}
				continue
			}
			nextDepth := depth + 1
			if nextDepth > maxEmbedDepth {
				key := root + ":" + firstEdge.wid
				if !reportedDepth[key] {
					reportedDepth[key] = true
					c.errf("VW018", fieldPos(firstEdge.file, firstEdge.node, firstEdge.field), firstEdge.path+".targetApp",
						"embedded_module nesting depth %d exceeds maximum allowed depth %d (%s -> %s)",
						nextDepth, maxEmbedDepth, strings.Join(stack, " -> "), e.target)
				}
				continue
			}
			inStack[e.target] = true
			dfs(root, e.target, nextDepth, append(stack, e.target), inStack, firstEdge)
			delete(inStack, e.target)
		}
	}
	for _, appName := range keys(graph) {
		inStack := map[string]bool{appName: true}
		dfs(appName, appName, 0, []string{appName}, inStack, embedEdge{})
	}
}

func (c *compiler) validateWorkshopVisibility(
	f string,
	n *yaml.Node,
	field string,
	vp string,
	ownerLabel string,
	rule *WorkshopVisibilityRule,
	vars map[string]WorkshopVariable,
) {
	if rule == nil {
		return
	}
	baseVar := strings.SplitN(strings.TrimSpace(rule.Variable), ".", 2)[0]
	if baseVar == "" {
		c.errf("VW010", fieldPos(f, n, field), vp+".variable",
			"%s visibleWhen.variable is required", ownerLabel)
	} else if _, ok := vars[baseVar]; !ok {
		c.errf("VW010", fieldPos(f, n, field), vp+".variable",
			"%s visibleWhen references undeclared variable %q", ownerLabel, baseVar)
	}
	if !validWorkshopVisibilityOps[rule.Op] {
		c.errf("VW010", fieldPos(f, n, field), vp+".op",
			"%s visibleWhen has invalid op %q", ownerLabel, rule.Op)
	}
}
