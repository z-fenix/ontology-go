package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

var validWorkshopWidgetKinds = map[string]bool{
	"scenario_bar":     true,
	"filter_bar":       true,
	"metric_card":      true,
	"object_table":     true,
	"object_view":      true,
	"map":              true,
	"action_panel":     true,
	"timeseries_chart": true,
	"kanban_board":     true,
	"gantt_timeline":   true,
	"editable_grid":    true,
	"document_preview": true,
	"custom":           true,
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
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "objectType", "isDefault", "headerKpis", "propertyGroups", "linkedTables", "actions", "includeActionLogs", "timeseriesCharts")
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
	ot := c.out.ObjectTypes[ov.ObjectType]
	if ot == nil {
		c.errf("VW001", fieldPos(f, n, "objectType"), p+".objectType", "objectView %q references unknown objectType %q%s", ov.APIName, ov.ObjectType, didYouMean(ov.ObjectType, keys(c.out.ObjectTypes)))
		return
	}

	for i, kpi := range ov.HeaderKpis {
		if ot.Properties[kpi.Property] == nil {
			c.errf("VW002", fieldPos(f, n, "headerKpis"), fmt.Sprintf("%s.headerKpis[%d].property", p, i),
				"objectView %q references unknown property %q on %s", ov.APIName, kpi.Property, ot.APIName)
		}
	}
	for i, grp := range ov.PropertyGroups {
		for _, propName := range grp.Properties {
			if ot.Properties[propName] == nil {
				c.errf("VW002", fieldPos(f, n, "propertyGroups"), fmt.Sprintf("%s.propertyGroups[%d].properties", p, i),
					"objectView %q references unknown property %q on %s", ov.APIName, propName, ot.APIName)
			}
		}
	}
	for i, lt := range ov.LinkedTables {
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
	}
	for _, act := range ov.Actions {
		if c.out.ActionTypes[act] == nil {
			c.errf("VW002", fieldPos(f, n, "actions"), p+".actions",
				"objectView %q references unknown actionType %q%s", ov.APIName, act, didYouMean(act, keys(c.out.ActionTypes)))
		}
	}
	for i, ts := range ov.TimeSeriesCharts {
		pr := ot.Properties[ts.Property]
		if pr == nil {
			c.errf("VW002", fieldPos(f, n, "timeseriesCharts"), fmt.Sprintf("%s.timeseriesCharts[%d].property", p, i),
				"objectView %q references unknown timeseries property %q on %s", ov.APIName, ts.Property, ot.APIName)
		} else if pr.Type.Base != TTimeSeries {
			c.errf("VW002", fieldPos(f, n, "timeseriesCharts"), fmt.Sprintf("%s.timeseriesCharts[%d].property", p, i),
				"objectView %q timeseries slot %q has type %s, expected timeseries", ov.APIName, ts.Property, pr.Type)
		}
	}

	if ov.DisplayName == "" {
		ov.DisplayName = ov.APIName
	}
	ov.Pos = posOf(f, n)
	cp := ov
	c.out.ObjectViews[ov.APIName] = &cp
}

func (c *compiler) compileWorkshopApp(l located[WorkshopApp]) {
	app, f, n := l.v, l.file, l.node
	p := "workshopApps." + app.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "icon", "variables", "widgets")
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

	vars := map[string]WorkshopVariable{}
	for i, v := range app.Variables {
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
			if v.ObjectType == "" || c.out.ObjectTypes[v.ObjectType] == nil {
				c.errf("VW003", fieldPos(f, n, "variables"), vp+".objectType",
					"variable %q of kind %s references unknown objectType %q%s", v.Name, v.Kind, v.ObjectType, didYouMean(v.ObjectType, keys(c.out.ObjectTypes)))
			}
		case "scalar":
		default:
			c.errf("VW004", fieldPos(f, n, "variables"), vp+".kind", "variable %q has invalid kind %q (must be objectSet, selectedObject, or scalar)", v.Name, v.Kind)
		}
		vars[v.Name] = v
	}

	if len(app.Widgets) == 0 {
		c.errf("VW004", fieldPos(f, n, "widgets"), p+".widgets", "workshopApp %q must declare at least one widget", app.APIName)
	}

	seenWidgets := map[string]bool{}
	for i, w := range app.Widgets {
		wp := fmt.Sprintf("%s.widgets[%d]", p, i)
		if strings.TrimSpace(w.ID) == "" {
			c.errf("VW004", fieldPos(f, n, "widgets"), wp+".id", "widget id is required")
		} else if seenWidgets[w.ID] {
			c.errf("VW004", fieldPos(f, n, "widgets"), wp+".id", "duplicate widget id %q in workshopApp %q", w.ID, app.APIName)
		} else {
			seenWidgets[w.ID] = true
		}
		if !validWorkshopWidgetKinds[w.Kind] {
			c.errf("VW004", fieldPos(f, n, "widgets"), wp+".kind", "unknown widget kind %q", w.Kind)
			continue
		}

		// Resolve widget target ObjectType either explicitly or via bound inputVariable.
		otName := w.ObjectType
		if w.InputVariable != "" {
			if v, ok := vars[w.InputVariable]; !ok {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".inputVariable",
					"widget %q references undeclared inputVariable %q", w.ID, w.InputVariable)
			} else if otName == "" {
				otName = v.ObjectType
			}
		}
		if w.OutputVariable != "" {
			if _, ok := vars[w.OutputVariable]; !ok {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".outputVariable",
					"widget %q references undeclared outputVariable %q", w.ID, w.OutputVariable)
			}
		}

		var ot *ObjectType
		if otName != "" {
			ot = c.out.ObjectTypes[otName]
			if ot == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".objectType",
					"widget %q references unknown objectType %q%s", w.ID, otName, didYouMean(otName, keys(c.out.ObjectTypes)))
			}
		}
		if ot != nil {
			for _, col := range w.Columns {
				if ot.Properties[col] == nil {
					c.errf("VW003", fieldPos(f, n, "widgets"), wp+".columns",
						"widget %q references unknown column %q on %s", w.ID, col, ot.APIName)
				}
			}
			for _, col := range w.EditableColumns {
				if ot.Properties[col] == nil {
					c.errf("VW003", fieldPos(f, n, "widgets"), wp+".editableColumns",
						"widget %q references unknown editableColumn %q on %s", w.ID, col, ot.APIName)
				}
			}
			for _, ff := range w.FilterFields {
				if ot.Properties[ff] == nil {
					c.errf("VW003", fieldPos(f, n, "widgets"), wp+".filterFields",
						"widget %q references unknown filterField %q on %s", w.ID, ff, ot.APIName)
				}
			}
			if w.GroupByProperty != "" && ot.Properties[w.GroupByProperty] == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".groupByProperty",
					"widget %q references unknown groupByProperty %q on %s", w.ID, w.GroupByProperty, ot.APIName)
			}
			if w.StartProperty != "" && ot.Properties[w.StartProperty] == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".startProperty",
					"widget %q references unknown startProperty %q on %s", w.ID, w.StartProperty, ot.APIName)
			}
			if w.EndProperty != "" && ot.Properties[w.EndProperty] == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".endProperty",
					"widget %q references unknown endProperty %q on %s", w.ID, w.EndProperty, ot.APIName)
			}
			if w.AttachmentProperty != "" && ot.Properties[w.AttachmentProperty] == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".attachmentProperty",
					"widget %q references unknown attachmentProperty %q on %s", w.ID, w.AttachmentProperty, ot.APIName)
			}
			if w.Metric != nil && w.Metric.Field != "" && ot.Properties[w.Metric.Field] == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".metric.field",
					"widget %q metric references unknown property %q on %s", w.ID, w.Metric.Field, ot.APIName)
			}
			if w.TimeSeriesProperty != "" {
				pr := ot.Properties[w.TimeSeriesProperty]
				if pr == nil || pr.Type.Base != TTimeSeries {
					c.errf("VW003", fieldPos(f, n, "widgets"), wp+".timeseriesProperty",
						"widget %q timeseriesProperty %q must be a declared timeseries property on %s", w.ID, w.TimeSeriesProperty, ot.APIName)
				}
			}
		}
		if w.ActionType != "" {
			at := c.out.ActionTypes[w.ActionType]
			if at == nil {
				c.errf("VW003", fieldPos(f, n, "widgets"), wp+".actionType",
					"widget %q references unknown actionType %q%s", w.ID, w.ActionType, didYouMean(w.ActionType, keys(c.out.ActionTypes)))
			} else {
				if w.StatusParam != "" && at.Parameters[w.StatusParam] == nil {
					c.errf("VW003", fieldPos(f, n, "widgets"), wp+".statusParam",
						"widget %q statusParam %q not declared on actionType %s", w.ID, w.StatusParam, at.APIName)
				}
				if w.ObjectParam != "" && at.Parameters[w.ObjectParam] == nil {
					c.errf("VW003", fieldPos(f, n, "widgets"), wp+".objectParam",
						"widget %q objectParam %q not declared on actionType %s", w.ID, w.ObjectParam, at.APIName)
				}
				for paramName, bindExpr := range w.ParamBindings {
					if at.Parameters[paramName] == nil {
						c.errf("VW003", fieldPos(f, n, "widgets"), wp+".paramBindings",
							"widget %q binds unknown parameter %q of actionType %s", w.ID, paramName, at.APIName)
					}
					// If binding references a variable name (e.g. "selectedOrder" or "selectedOrder.pk"), verify variable exists.
					baseVar := strings.SplitN(strings.TrimSpace(bindExpr), ".", 2)[0]
					if baseVar != "" && !strings.HasPrefix(baseVar, "'") && !strings.HasPrefix(baseVar, "\"") {
						if _, ok := vars[baseVar]; !ok {
							c.errf("VW003", fieldPos(f, n, "widgets"), wp+".paramBindings",
								"widget %q paramBinding %q references undeclared variable %q", w.ID, paramName, baseVar)
						}
					}
				}
			}
		}
	}

	if app.DisplayName == "" {
		app.DisplayName = app.APIName
	}
	app.Pos = posOf(f, n)
	cp := app
	c.out.WorkshopApps[app.APIName] = &cp
}
