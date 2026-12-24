package spec

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// LineageNodeKind classifies a vertex in the static field-level ontology lineage DAG.
type LineageNodeKind string

const (
	LineageNodeConnector        LineageNodeKind = "CONNECTOR"
	LineageNodeDatasourceColumn LineageNodeKind = "DATASOURCE_COLUMN"
	LineageNodePipeline         LineageNodeKind = "PIPELINE"
	LineageNodeMaterialization  LineageNodeKind = "MATERIALIZATION"
	LineageNodeIcebergDataset   LineageNodeKind = "ICEBERG_DATASET"
	LineageNodeObjectType       LineageNodeKind = "OBJECT_TYPE"
	LineageNodeProperty         LineageNodeKind = "PROPERTY"
	LineageNodeCodeRule         LineageNodeKind = "CODE_RULE"
	LineageNodeLinkType         LineageNodeKind = "LINK_TYPE"
	LineageNodeLinkProperty     LineageNodeKind = "LINK_PROPERTY"
	LineageNodeInterfaceType    LineageNodeKind = "INTERFACE_TYPE"
	LineageNodeActionType       LineageNodeKind = "ACTION_TYPE"
	LineageNodeFunctionType     LineageNodeKind = "FUNCTION_TYPE"
	LineageNodeAutomationType   LineageNodeKind = "AUTOMATION_TYPE"
	LineageNodeWebhook          LineageNodeKind = "WEBHOOK"
	LineageNodeObjectView       LineageNodeKind = "OBJECT_VIEW"
	LineageNodeWorkshopApp      LineageNodeKind = "WORKSHOP_APP"
	LineageNodeQuiverBoard      LineageNodeKind = "QUIVER_BOARD"
	LineageNodeWritebackSink    LineageNodeKind = "WRITEBACK_SINK"
	LineageNodeAgentType        LineageNodeKind = "AGENT_TYPE"
	LineageNodeSDKApplication   LineageNodeKind = "SDK_APPLICATION"
)

// LineageLayerForKind maps every LineageNodeKind to its architectural tier (Layers 1..7):
// 1: Connectors & Datasource Columns, 2: Data Pipelines, 3: Iceberg Datasets,
// 4: Semantic Core (Object/Interface/Link/Property/CodeRule), 5: Logic & Automation,
// 6: Applications & Analytics (ObjectView/Workshop/Quiver), 7: AI & Developer Ecosystem (AgentType/SDK Apps).
func LineageLayerForKind(kind LineageNodeKind) int {
	switch kind {
	case LineageNodeConnector, LineageNodeDatasourceColumn:
		return 1
	case LineageNodePipeline, LineageNodeMaterialization:
		return 2
	case LineageNodeIcebergDataset:
		return 3
	case LineageNodeObjectType, LineageNodeInterfaceType, LineageNodeLinkType,
		LineageNodeProperty, LineageNodeLinkProperty, LineageNodeCodeRule:
		return 4
	case LineageNodeActionType, LineageNodeFunctionType, LineageNodeAutomationType,
		LineageNodeWritebackSink, LineageNodeWebhook:
		return 5
	case LineageNodeObjectView, LineageNodeWorkshopApp, LineageNodeQuiverBoard:
		return 6
	case LineageNodeAgentType, LineageNodeSDKApplication:
		return 7
	default:
		return 4
	}
}

// LineageNode is a single artifact or field inside the static or full 7-layer ontology dependency graph.
type LineageNode struct {
	ID         string            `json:"id"`
	Kind       LineageNodeKind   `json:"kind"`
	Layer      int               `json:"layer,omitempty"`
	Label      string            `json:"label"`
	ObjectType string            `json:"objectType,omitempty"`
	Property   string            `json:"property,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
}

// LineageEdge represents a directed dependency from upstream source to downstream consumer.
type LineageEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Relation string `json:"relation"`
}

// LineageGraph is the deterministically ordered static dependency DAG for a compiled ontology.
type LineageGraph struct {
	Nodes []LineageNode `json:"nodes"`
	Edges []LineageEdge `json:"edges"`
}

// ImpactItem describes one downstream node impacted by a schema change.
type ImpactItem struct {
	Node       LineageNode `json:"node"`
	Depth      int         `json:"depth"`
	Via        []string    `json:"via"`
	SourcePath string      `json:"sourcePath"`
}

// ImpactReport summarizes the blast radius of a ChangeSet against an ontology's lineage graph.
type ImpactReport struct {
	Ontology       string              `json:"ontology"`
	FromVersion    int64               `json:"fromVersion"`
	ToVersion      int64               `json:"toVersion,omitempty"`
	RiskLevel      string              `json:"riskLevel"` // LOW | MEDIUM | HIGH | CRITICAL
	BreakingCount  int                 `json:"breakingCount"`
	Changes        []Change            `json:"changes"`
	SeedNodes      []string            `json:"seedNodes"`
	Impacted       []ImpactItem        `json:"impacted"`
	ImpactedByKind map[string][]string `json:"impactedByKind"`
	Subgraph       LineageGraph        `json:"subgraph"`
}

var reIdentDot = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9_]*)\.([a-zA-Z][a-zA-Z0-9_]*)\b`)

// BuildLineage constructs a deterministic static field-level dependency graph for ont.
func BuildLineage(ont *CompiledOntology) *LineageGraph {
	if ont == nil {
		return &LineageGraph{}
	}
	nodes := map[string]LineageNode{}
	edgeSet := map[string]LineageEdge{}

	addNode := func(n LineageNode) {
		if n.Layer == 0 {
			n.Layer = LineageLayerForKind(n.Kind)
		}
		if _, exists := nodes[n.ID]; !exists {
			nodes[n.ID] = n
		}
	}
	addEdge := func(from, to, rel string) {
		if from == "" || to == "" || from == to {
			return
		}
		k := from + "->" + to + ":" + rel
		if _, exists := edgeSet[k]; !exists {
			edgeSet[k] = LineageEdge{From: from, To: to, Relation: rel}
		}
	}

	// 1. CodeRules
	for _, name := range sortedMapKeys(ont.CodeRules) {
		cr := ont.CodeRules[name]
		addNode(LineageNode{
			ID:    "code_rule:" + name,
			Kind:  LineageNodeCodeRule,
			Label: firstNonEmpty(cr.DisplayName, name),
			Metadata: map[string]string{
				"resetPolicy": cr.ResetPolicy,
			},
		})
	}

	// 2. Interfaces (including EXTENDS inheritance edges)
	for _, name := range sortedMapKeys(ont.InterfaceTypes) {
		it := ont.InterfaceTypes[name]
		meta := map[string]string{}
		if len(it.Extends) > 0 {
			meta["extends"] = strings.Join(it.Extends, ",")
		}
		addNode(LineageNode{
			ID:       "iface:" + name,
			Kind:     LineageNodeInterfaceType,
			Label:    firstNonEmpty(it.DisplayName, name),
			Metadata: meta,
		})
		for _, parent := range it.Extends {
			if ont.InterfaceTypes[parent] != nil {
				addEdge("iface:"+parent, "iface:"+name, "EXTENDS")
			}
		}
	}

	// 3. ObjectTypes, Datasource columns, Properties, CodeRule bindings, Interfaces
	for _, otName := range sortedMapKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[otName]
		if ot.IsVirtual() {
			continue
		}
		otID := "ot:" + otName
		meta := map[string]string{
			"tenantScope": string(ot.TenantScope.Effective()),
		}
		if len(ot.Markings) > 0 {
			meta["markings"] = strings.Join(ot.Markings, ",")
		}
		if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
			meta["restrictedView"] = fmt.Sprintf("%s(%d rules)", ot.RestrictedView.EffectiveCombine(), len(ot.RestrictedView.Rules))
		}
		addNode(LineageNode{
			ID:         otID,
			Kind:       LineageNodeObjectType,
			Label:      firstNonEmpty(ot.DisplayName, otName),
			ObjectType: otName,
			Metadata:   meta,
		})
		if ot.RestrictedView != nil {
			for _, rule := range ot.RestrictedView.Rules {
				if ast, err := ParseRestrictedExpr(rule.Expr); err == nil {
					props, _ := WalkRestrictedRefs(ast)
					for _, pn := range props {
						addEdge("prop:"+otName+"."+pn, otID, "RESTRICTED_VIEW_GOVERNS")
					}
				}
			}
		}

		for _, iface := range ot.Implements {
			if ont.InterfaceTypes[iface] != nil {
				addEdge(otID, "iface:"+iface, "IMPLEMENTS")
			}
		}

		for _, propName := range ot.PropertyOrder {
			prop := ot.Properties[propName]
			if prop == nil {
				continue
			}
			propID := "prop:" + otName + "." + propName
			pMeta := map[string]string{
				"type":        prop.Type.String(),
				"sensitivity": string(prop.Sensitivity),
			}
			if prop.IsDerived() {
				pMeta["derived"] = "true"
			}
			if len(prop.Markings) > 0 {
				pMeta["markings"] = strings.Join(prop.Markings, ",")
			}
			addNode(LineageNode{
				ID:         propID,
				Kind:       LineageNodeProperty,
				Label:      otName + "." + propName,
				ObjectType: otName,
				Property:   propName,
				Metadata:   pMeta,
			})
			addEdge(otID, propID, "OWNS_PROPERTY")

			// Datasource column -> Property (supports single and multi-datasource bindings)
			if !prop.IsDerived() && prop.Type.Base != TVector {
				for idx, ds := range ot.EffectiveDatasources() {
					col, ok := ds.ContributesProperty(ot, propName)
					if !ok {
						continue
					}
					dsID := fmt.Sprintf("ds:%s.%s.%s", ds.Connector, ds.Table, col)
					if ds.Connector != "" {
						connID := "conn:" + ds.Connector
						addNode(LineageNode{
							ID:    connID,
							Kind:  LineageNodeConnector,
							Label: ds.Connector,
							Metadata: map[string]string{
								"connector": ds.Connector,
							},
						})
						addEdge(connID, dsID, "PROVIDES_SOURCE")
					}
					addNode(LineageNode{
						ID:    dsID,
						Kind:  LineageNodeDatasourceColumn,
						Label: fmt.Sprintf("%s.%s.%s", ds.Connector, ds.Table, col),
						Metadata: map[string]string{
							"sourceId":  ds.EffectiveID(idx),
							"lifecycle": string(ds.Lifecycle.Effective()),
							"priority":  fmt.Sprintf("%d", ds.Priority),
							"connector": ds.Connector,
							"table":     ds.Table,
							"column":    col,
						},
					})
					addEdge(dsID, propID, "INGESTS_TO")
				}
			}

			// CodeRule -> Property
			if prop.CodeRule != "" {
				crID := "code_rule:" + prop.CodeRule
				addEdge(crID, propID, "GENERATES")
				if cr := ont.CodeRules[prop.CodeRule]; cr != nil {
					for _, sf := range cr.ScopeFields {
						if ot.Properties[sf] != nil && sf != propName {
							addEdge("prop:"+otName+"."+sf, crID, "SCOPES")
						}
					}
				}
			}

			// Vector derivedFrom -> Property
			if prop.DerivedFrom != "" && ot.Properties[prop.DerivedFrom] != nil {
				addEdge("prop:"+otName+"."+prop.DerivedFrom, propID, "DERIVES_VECTOR")
			}
		}
	}

	// 4. LinkTypes + Link Edge Properties
	for _, ltName := range sortedMapKeys(ont.LinkTypes) {
		lt := ont.LinkTypes[ltName]
		if lt.IsVirtual() {
			continue
		}
		ltID := "link:" + ltName
		ltMeta := map[string]string{
			"from": lt.From.ObjectType,
			"to":   lt.To.ObjectType,
		}
		if lt.JoinTable != nil {
			ltMeta["storage"] = "joinTable"
		} else if lt.ViaObjectType != nil {
			ltMeta["storage"] = "viaObjectType"
			ltMeta["viaObjectType"] = lt.ViaObjectType.ObjectType
		} else {
			ltMeta["storage"] = "foreignKey"
		}
		addNode(LineageNode{
			ID:       ltID,
			Kind:     LineageNodeLinkType,
			Label:    firstNonEmpty(lt.DisplayName, ltName),
			Metadata: ltMeta,
		})
		if lt.ViaObjectType != nil {
			addEdge("ot:"+lt.ViaObjectType.ObjectType, ltID, "BACKS_OBJECTIFIED_LINK")
		}
		addEdge("ot:"+lt.From.ObjectType, ltID, "LINKS_FROM")
		addEdge("ot:"+lt.To.ObjectType, ltID, "LINKS_TO")
		if lt.ForeignKey != nil {
			addEdge("prop:"+lt.ForeignKey.On+"."+lt.ForeignKey.Property, ltID, "FOREIGN_KEY")
		}
		for _, epName := range lt.PropertyOrder {
			ep := lt.Properties[epName]
			if ep == nil {
				continue
			}
			epID := "link_prop:" + ltName + "." + epName
			addNode(LineageNode{
				ID:       epID,
				Kind:     LineageNodeLinkProperty,
				Label:    ltName + "." + epName,
				Property: epName,
				Metadata: map[string]string{
					"linkType":    ltName,
					"type":        ep.Type.String(),
					"sensitivity": string(ep.Sensitivity),
				},
			})
			addEdge(ltID, epID, "HAS_EDGE_PROPERTY")
			if lt.JoinTable != nil {
				col := ep.Column
				if col == "" {
					col = ToSnake(epName)
				}
				dsID := fmt.Sprintf("ds:%s.%s.%s", lt.JoinTable.Connector, lt.JoinTable.Table, col)
				if lt.JoinTable.Connector != "" {
					connID := "conn:" + lt.JoinTable.Connector
					addNode(LineageNode{
						ID:    connID,
						Kind:  LineageNodeConnector,
						Label: lt.JoinTable.Connector,
						Metadata: map[string]string{
							"connector": lt.JoinTable.Connector,
						},
					})
					addEdge(connID, dsID, "PROVIDES_SOURCE")
				}
				addNode(LineageNode{
					ID:    dsID,
					Kind:  LineageNodeDatasourceColumn,
					Label: fmt.Sprintf("%s.%s.%s", lt.JoinTable.Connector, lt.JoinTable.Table, col),
					Metadata: map[string]string{
						"connector": lt.JoinTable.Connector,
						"table":     lt.JoinTable.Table,
						"column":    col,
					},
				})
				addEdge(dsID, epID, "INGESTS_TO")
			}
		}
	}

	// 5. Derived Property Dependencies (after LinkTypes are registered)
	for _, otName := range sortedMapKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[otName]
		if ot.IsVirtual() {
			continue
		}
		for _, propName := range ot.PropertyOrder {
			prop := ot.Properties[propName]
			if prop == nil || !prop.IsDerived() {
				continue
			}
			propID := "prop:" + otName + "." + propName
			d := prop.Derived
			switch {
			case d.Select != nil:
				targetOT, links := resolveLinkPathLineage(ont, otName, d.Select.Link)
				for _, l := range links {
					addEdge("link:"+l, propID, "DERIVES_VIA_LINK")
				}
				if targetOT != "" && d.Select.Property != "" {
					addEdge("prop:"+targetOT+"."+d.Select.Property, propID, "DERIVES_SELECT")
				}
			case d.Aggregate != nil:
				targetOT, links := resolveLinkPathLineage(ont, otName, d.Aggregate.Link)
				for _, l := range links {
					addEdge("link:"+l, propID, "DERIVES_VIA_LINK")
				}
				if targetOT != "" {
					if d.Aggregate.Property != "" {
						addEdge("prop:"+targetOT+"."+d.Aggregate.Property, propID, "DERIVES_AGGREGATE")
					} else {
						addEdge("ot:"+targetOT, propID, "DERIVES_COUNT")
					}
					if d.Aggregate.Where != nil && d.Aggregate.Where.Field != "" {
						addEdge("prop:"+targetOT+"."+d.Aggregate.Where.Field, propID, "DERIVES_FILTER")
					}
				}
			case d.Expr != nil:
				for _, arg := range d.Expr.Args {
					if arg.Property != "" {
						addEdge("prop:"+otName+"."+arg.Property, propID, "DERIVES_EXPR")
					}
				}
			}
		}
	}

	// 6. Webhooks
	for _, whName := range sortedMapKeys(ont.Webhooks) {
		wh := ont.Webhooks[whName]
		addNode(LineageNode{
			ID:    "webhook:" + whName,
			Kind:  LineageNodeWebhook,
			Label: whName,
			Metadata: map[string]string{
				"method": wh.Method,
				"url":    wh.URL,
			},
		})
	}

	// 7. FunctionTypes
	for _, fnName := range sortedMapKeys(ont.FunctionTypes) {
		fn := ont.FunctionTypes[fnName]
		fnID := "fn:" + fnName
		fnMeta := map[string]string{}
		if fn.IsLLM() {
			fnMeta["kind"] = "llm"
			if fn.LLM != nil && fn.LLM.Model.Name != "" {
				fnMeta["model"] = fn.LLM.Model.Name
			}
			if fn.LLM != nil && fn.LLM.PromptVersion != "" {
				fnMeta["promptVersion"] = fn.LLM.PromptVersion
			}
		} else if fn.Function.Runtime != "" {
			fnMeta["runtime"] = fn.Function.Runtime
		} else if fn.Expression != "" {
			fnMeta["runtime"] = "cel"
		}
		addNode(LineageNode{
			ID:       fnID,
			Kind:     LineageNodeFunctionType,
			Label:    firstNonEmpty(fn.DisplayName, fnName),
			Metadata: fnMeta,
		})
		for _, wh := range fn.AllowedWebhooks() {
			addEdge(fnID, "webhook:"+wh, "FUNCTION_WEBHOOK")
		}
		for _, pn := range fn.ParamOrder {
			fp := fn.Parameters[pn]
			if fp == nil {
				continue
			}
			if fp.Type.ObjectType != "" {
				addEdge("ot:"+fp.Type.ObjectType, fnID, "FUNCTION_INPUT")
			}
			if fp.Type.Interface != "" {
				addEdge("iface:"+fp.Type.Interface, fnID, "FUNCTION_INPUT")
			}
		}
		if fn.Output.Type.ObjectType != "" {
			addEdge(fnID, "ot:"+fn.Output.Type.ObjectType, "FUNCTION_OUTPUT")
		}
		if fn.Output.Type.Interface != "" {
			addEdge(fnID, "iface:"+fn.Output.Type.Interface, "FUNCTION_OUTPUT")
		}
	}

	// 8. ActionTypes
	for _, actName := range sortedMapKeys(ont.ActionTypes) {
		at := ont.ActionTypes[actName]
		actID := "action:" + actName
		aMeta := map[string]string{}
		if at.Approval != nil && len(at.Approval.Stages) > 0 {
			aMeta["approvalStages"] = fmt.Sprintf("%d", len(at.Approval.Stages))
		}
		if at.Function != nil {
			aMeta["runtime"] = at.Function.Runtime
		}
		addNode(LineageNode{
			ID:       actID,
			Kind:     LineageNodeActionType,
			Label:    firstNonEmpty(at.DisplayName, actName),
			Metadata: aMeta,
		})

		paramOT := map[string]string{}
		for _, pn := range at.ParamOrder {
			ap := at.Parameters[pn]
			if ap == nil {
				continue
			}
			if ap.Type.ObjectType != "" {
				paramOT[pn] = ap.Type.ObjectType
				addEdge("ot:"+ap.Type.ObjectType, actID, "ACTION_PARAM")
			}
			if ap.Type.Interface != "" {
				addEdge("iface:"+ap.Type.Interface, actID, "ACTION_PARAM")
			}
			if ap.OptionsFrom != nil && ap.OptionsFrom.ObjectType != "" {
				addEdge("ot:"+ap.OptionsFrom.ObjectType, actID, "PARAM_OPTIONS")
			}
			if ap.DefaultFromFunction != nil && ap.DefaultFromFunction.Function != "" {
				addEdge("fn:"+ap.DefaultFromFunction.Function, actID, "PARAM_DEFAULT_FN")
			}
		}

		// Submission criteria + approval.when + visibleWhen expression property reads
		var exprs []string
		for _, cr := range at.SubmissionCriteria {
			exprs = append(exprs, cr.Expr)
		}
		if at.Approval != nil && at.Approval.When != "" {
			exprs = append(exprs, at.Approval.When)
		}
		for _, pn := range at.ParamOrder {
			if ap := at.Parameters[pn]; ap != nil && ap.VisibleWhen != "" {
				exprs = append(exprs, ap.VisibleWhen)
			}
		}
		for _, expr := range exprs {
			for _, m := range reIdentDot.FindAllStringSubmatch(expr, -1) {
				if otName, ok := paramOT[m[1]]; ok {
					if ot := ont.ObjectTypes[otName]; ot != nil && ot.Properties[m[2]] != nil {
						addEdge("prop:"+otName+"."+m[2], actID, "ACTION_READS")
					}
				}
			}
		}

		// Built-in rules
		for _, rule := range at.Rules {
			switch rule.Kind {
			case RuleCreate:
				addEdge("ot:"+rule.ObjectType, actID, "ACTION_CREATES")
				for prop := range rule.Set {
					addEdge("prop:"+rule.ObjectType+"."+prop, actID, "ACTION_WRITES")
				}
			case RuleModify:
				if ref := ParamRef(rule.Object); ref != "" {
					if otName := paramOT[ref]; otName != "" {
						addEdge("ot:"+otName, actID, "ACTION_MODIFIES")
						for prop := range rule.Set {
							addEdge("prop:"+otName+"."+prop, actID, "ACTION_WRITES")
						}
					}
				}
			case RuleDelete:
				if ref := ParamRef(rule.Object); ref != "" {
					if otName := paramOT[ref]; otName != "" {
						addEdge("ot:"+otName, actID, "ACTION_DELETES")
					}
				}
			case RuleLink, RuleUnlink, RuleUpdateLink:
				if rule.LinkType != "" {
					addEdge("link:"+rule.LinkType, actID, "ACTION_MUTATES_LINK")
					for prop := range rule.Set {
						addEdge("link_prop:"+rule.LinkType+"."+prop, actID, "ACTION_WRITES_EDGE_PROP")
					}
				}
			}
		}

		for _, se := range at.SideEffects {
			if se.Webhook != "" {
				addEdge(actID, "webhook:"+se.Webhook, "SIDE_EFFECT")
			}
		}
		if at.Function != nil {
			for _, wh := range at.Function.Webhooks {
				addEdge(actID, "webhook:"+wh, "SIDE_EFFECT")
			}
		}
	}

	// 9. Automations
	for _, autoName := range sortedMapKeys(ont.Automations) {
		au := ont.Automations[autoName]
		auID := "automation:" + autoName
		addNode(LineageNode{
			ID:    auID,
			Kind:  LineageNodeAutomationType,
			Label: firstNonEmpty(au.DisplayName, autoName),
		})
		if au.Trigger.Event != nil && au.Trigger.Event.ObjectType != "" {
			otName := au.Trigger.Event.ObjectType
			addEdge("ot:"+otName, auID, "TRIGGERS_AUTOMATION")
			if au.Trigger.Event.Condition != "" {
				for _, m := range reIdentDot.FindAllStringSubmatch(au.Trigger.Event.Condition, -1) {
					if m[1] == "object" {
						if ot := ont.ObjectTypes[otName]; ot != nil && ot.Properties[m[2]] != nil {
							addEdge("prop:"+otName+"."+m[2], auID, "AUTOMATION_CONDITION")
						}
					}
				}
			}
		}
		if au.Trigger.ObjectSet != nil && au.Trigger.ObjectSet.ObjectType != "" {
			addEdge("ot:"+au.Trigger.ObjectSet.ObjectType, auID, "TRIGGERS_AUTOMATION")
		}
		if au.Trigger.TimeSeries != nil && au.Trigger.TimeSeries.ObjectType != "" {
			otName := au.Trigger.TimeSeries.ObjectType
			addEdge("ot:"+otName, auID, "TRIGGERS_AUTOMATION")
			if au.Trigger.TimeSeries.Property != "" {
				addEdge("prop:"+otName+"."+au.Trigger.TimeSeries.Property, auID, "TIMESERIES_THRESHOLD")
			}
		}
		if au.Action.Type != "" {
			addEdge(auID, "action:"+au.Action.Type, "INVOKES_ACTION")
		}
		if au.Effect != nil && au.Effect.AgentTask != nil && au.Effect.AgentTask.AgentType != "" {
			addEdge(auID, "agent:"+au.Effect.AgentTask.AgentType, "INVOKES_AGENT")
		}
	}

	// 9a. Versioned AgentTypes
	for _, agName := range sortedMapKeys(ont.AgentTypes) {
		ag := ont.AgentTypes[agName]
		agID := "agent:" + agName
		aMeta := map[string]string{
			"permissionMode":    ag.PermissionMode,
			"directInjection":   ag.Guardrails.DirectInjection,
			"indirectInjection": ag.Guardrails.IndirectInjection,
		}
		if ag.Model != nil && ag.Model.Name != "" {
			aMeta["model"] = ag.Model.Name
		}
		addNode(LineageNode{
			ID:       agID,
			Kind:     LineageNodeAgentType,
			Label:    firstNonEmpty(ag.DisplayName, agName),
			Metadata: aMeta,
		})
		for _, otName := range ag.Capabilities.ObjectTypes {
			if strings.HasPrefix(otName, "@") {
				addEdge("iface:"+strings.TrimPrefix(otName, "@"), agID, "AGENT_USES_INTERFACE")
			} else {
				addEdge("ot:"+otName, agID, "AGENT_USES_OBJECT_TYPE")
			}
		}
		for _, ltName := range ag.Capabilities.LinkTypes {
			addEdge("link:"+ltName, agID, "AGENT_USES_LINK")
		}
		for _, actName := range ag.Capabilities.ActionTypes {
			addEdge("action:"+actName, agID, "AGENT_USES_ACTION")
		}
		for _, fnName := range ag.Capabilities.FunctionTypes {
			addEdge("fn:"+fnName, agID, "AGENT_USES_FUNCTION")
		}
	}

	// 9b. Writeback Sinks
	for _, sinkName := range sortedMapKeys(ont.WritebackSinks) {
		ws := ont.WritebackSinks[sinkName]
		sinkID := "sink:" + sinkName
		sMeta := map[string]string{
			"objectType": ws.ObjectType,
		}
		if ws.Connector != "" {
			sMeta["connector"] = ws.Connector
		}
		if ws.TargetTable != "" {
			sMeta["targetTable"] = ws.TargetTable
		}
		if ws.Webhook != "" {
			sMeta["webhook"] = ws.Webhook
		}
		addNode(LineageNode{
			ID:         sinkID,
			Kind:       LineageNodeWritebackSink,
			Label:      firstNonEmpty(ws.DisplayName, sinkName),
			ObjectType: ws.ObjectType,
			Metadata:   sMeta,
		})
		if ws.ObjectType != "" {
			addEdge("ot:"+ws.ObjectType, sinkID, "WRITEBACK_SINK")
		}
		for _, propName := range sortedMapKeys(ws.ColumnMapping) {
			addEdge("prop:"+ws.ObjectType+"."+propName, sinkID, "WRITEBACK_MAPS_PROP")
		}
		if ws.Webhook != "" {
			addEdge(sinkID, "webhook:"+ws.Webhook, "SIDE_EFFECT")
		}
		if ws.Connector != "" {
			connID := "conn:" + ws.Connector
			addNode(LineageNode{
				ID:    connID,
				Kind:  LineageNodeConnector,
				Label: ws.Connector,
				Metadata: map[string]string{
					"connector": ws.Connector,
				},
			})
			addEdge(sinkID, connID, "WRITES_TO_CONNECTOR")
		}
	}

	// 10. Declarative ObjectViews
	defaultViewByOT := map[string]string{}
	for _, viewName := range sortedMapKeys(ont.ObjectViews) {
		ov := ont.ObjectViews[viewName]
		viewID := "view:" + viewName
		if ov.IsDefault || defaultViewByOT[ov.ObjectType] == "" {
			defaultViewByOT[ov.ObjectType] = viewName
		}
		vMeta := map[string]string{
			"objectType": ov.ObjectType,
		}
		if ov.IsDefault {
			vMeta["isDefault"] = "true"
		}
		addNode(LineageNode{
			ID:         viewID,
			Kind:       LineageNodeObjectView,
			Label:      firstNonEmpty(ov.DisplayName, viewName),
			ObjectType: ov.ObjectType,
			Metadata:   vMeta,
		})
		if ov.ObjectType != "" {
			addEdge("ot:"+ov.ObjectType, viewID, "RENDERS_OBJECT_VIEW")
		}
		ot := ont.ObjectTypes[ov.ObjectType]
		addViewProp := func(propName string) {
			if ot != nil && propName != "" && ot.Properties[propName] != nil {
				addEdge("prop:"+ov.ObjectType+"."+propName, viewID, "VIEW_DISPLAYS_PROP")
			}
		}
		for _, kpi := range ov.HeaderKpis {
			addViewProp(kpi.Property)
		}
		for _, grp := range ov.PropertyGroups {
			for _, pn := range grp.Properties {
				addViewProp(pn)
			}
		}
		for _, ts := range ov.TimeSeriesCharts {
			addViewProp(ts.Property)
		}
		for _, lt := range ov.LinkedTables {
			targetOT, links := resolveLinkPathLineage(ont, ov.ObjectType, lt.Link)
			for _, ln := range links {
				addEdge("link:"+ln, viewID, "VIEW_TRAVERSES_LINK")
			}
			if targetOT != "" {
				if tOT := ont.ObjectTypes[targetOT]; tOT != nil {
					for _, col := range lt.Columns {
						if tOT.Properties[col] != nil {
							addEdge("prop:"+targetOT+"."+col, viewID, "VIEW_DISPLAYS_PROP")
						}
					}
				}
			}
		}
		for _, act := range ov.Actions {
			if ont.ActionTypes[act] != nil {
				addEdge("action:"+act, viewID, "VIEW_EMBEDS_ACTION")
			}
		}
	}

	// 11. Declarative WorkshopApps (legacy top-level widgets + multi-page pages[].widgets)
	for _, appName := range sortedMapKeys(ont.WorkshopApps) {
		app := ont.WorkshopApps[appName]
		appID := "workshop:" + appName
		allWidgets := make([]WorkshopWidget, 0, len(app.Widgets))
		allWidgets = append(allWidgets, app.Widgets...)
		for _, pg := range app.Pages {
			allWidgets = append(allWidgets, pg.Widgets...)
		}
		addNode(LineageNode{
			ID:    appID,
			Kind:  LineageNodeWorkshopApp,
			Label: firstNonEmpty(app.DisplayName, appName),
			Metadata: map[string]string{
				"widgets": fmt.Sprintf("%d", len(allWidgets)),
				"pages":   fmt.Sprintf("%d", len(app.Pages)),
			},
		})
		varOT := map[string]string{}
		for _, v := range app.Variables {
			if v.ObjectType != "" {
				varOT[v.Name] = v.ObjectType
				addEdge("ot:"+v.ObjectType, appID, "WORKSHOP_USES_OBJECT_TYPE")
			}
		}
		for _, w := range allWidgets {
			widgetOT := w.ObjectType
			if widgetOT == "" && w.InputVariable != "" {
				widgetOT = varOT[w.InputVariable]
			}
			if widgetOT != "" {
				addEdge("ot:"+widgetOT, appID, "WORKSHOP_USES_OBJECT_TYPE")
				if ot := ont.ObjectTypes[widgetOT]; ot != nil {
					addWProp := func(propName string) {
						if propName != "" && ot.Properties[propName] != nil {
							addEdge("prop:"+widgetOT+"."+propName, appID, "WORKSHOP_USES_PROP")
						}
					}
					for _, col := range w.Columns {
						addWProp(col)
					}
					for _, col := range w.EditableColumns {
						addWProp(col)
					}
					for _, ff := range w.FilterFields {
						addWProp(ff)
					}
					addWProp(w.GroupByProperty)
					addWProp(w.StartProperty)
					addWProp(w.EndProperty)
					if w.Metric != nil && w.Metric.Field != "" {
						addWProp(w.Metric.Field)
					}
					if w.Chart != nil {
						addWProp(w.Chart.GroupBy)
						addWProp(w.Chart.MetricField)
					}
					if w.TimeSeriesProperty != "" {
						addWProp(w.TimeSeriesProperty)
					}
				}
				if w.Kind == "object_view" {
					viewName := w.ObjectView
					if viewName == "" && w.Config != nil {
						if vn, ok := w.Config["objectView"].(string); ok {
							viewName = vn
						}
					}
					if viewName == "" {
						viewName = defaultViewByOT[widgetOT]
					}
					if viewName != "" && ont.ObjectViews[viewName] != nil {
						addEdge("view:"+viewName, appID, "WORKSHOP_EMBEDS_VIEW")
					}
				}
			}
			if w.ActionType != "" && ont.ActionTypes[w.ActionType] != nil {
				addEdge("action:"+w.ActionType, appID, "WORKSHOP_INVOKES_ACTION")
			}
			addEventEdges := func(evs []WorkshopEventAction) {
				for _, ev := range evs {
					if ev.ActionType != "" && ont.ActionTypes[ev.ActionType] != nil {
						addEdge("action:"+ev.ActionType, appID, "WORKSHOP_INVOKES_ACTION")
					}
					if ev.ObjectView != "" && ont.ObjectViews[ev.ObjectView] != nil {
						addEdge("view:"+ev.ObjectView, appID, "WORKSHOP_EMBEDS_VIEW")
					}
				}
			}
			if w.Events != nil {
				addEventEdges(w.Events.OnRowClick)
				addEventEdges(w.Events.OnChartClick)
				addEventEdges(w.Events.OnCardClick)
				addEventEdges(w.Events.OnActionSuccess)
			}
			for _, btn := range w.Buttons {
				addEventEdges(btn.Events)
			}
		}
	}

	out := &LineageGraph{
		Nodes: make([]LineageNode, 0, len(nodes)),
		Edges: make([]LineageEdge, 0, len(edgeSet)),
	}
	for _, id := range sortedMapKeys(nodes) {
		out.Nodes = append(out.Nodes, nodes[id])
	}
	for _, k := range sortedMapKeys(edgeSet) {
		out.Edges = append(out.Edges, edgeSet[k])
	}
	return out
}

// Subgraph returns a filtered lineage view starting from nodeID along direction ("upstream", "downstream", or "both").
// If nodeID is empty, the full graph is returned.
func (g *LineageGraph) Subgraph(nodeID, direction string, maxDepth int) LineageGraph {
	if g == nil {
		return LineageGraph{}
	}
	if nodeID == "" {
		return *g
	}
	if maxDepth <= 0 {
		maxDepth = 8
	}
	dir := strings.ToLower(strings.TrimSpace(direction))
	if dir == "" {
		dir = "both"
	}

	nodeMap := make(map[string]LineageNode, len(g.Nodes))
	for _, n := range g.Nodes {
		nodeMap[n.ID] = n
	}
	if _, ok := nodeMap[nodeID]; !ok {
		return LineageGraph{}
	}

	outAdj := map[string][]LineageEdge{}
	inAdj := map[string][]LineageEdge{}
	for _, e := range g.Edges {
		outAdj[e.From] = append(outAdj[e.From], e)
		inAdj[e.To] = append(inAdj[e.To], e)
	}

	keepNodes := map[string]bool{nodeID: true}
	keepEdges := map[string]LineageEdge{}

	bfs := func(adj map[string][]LineageEdge, forward bool) {
		type item struct {
			id    string
			depth int
		}
		q := []item{{id: nodeID, depth: 0}}
		seen := map[string]bool{nodeID: true}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			if cur.depth >= maxDepth {
				continue
			}
			for _, e := range adj[cur.id] {
				next := e.To
				if !forward {
					next = e.From
				}
				keepNodes[next] = true
				keepEdges[e.From+"->"+e.To+":"+e.Relation] = e
				if !seen[next] {
					seen[next] = true
					q = append(q, item{id: next, depth: cur.depth + 1})
				}
			}
		}
	}

	if dir == "downstream" || dir == "both" {
		bfs(outAdj, true)
	}
	if dir == "upstream" || dir == "both" {
		bfs(inAdj, false)
	}

	res := LineageGraph{
		Nodes: make([]LineageNode, 0, len(keepNodes)),
		Edges: make([]LineageEdge, 0, len(keepEdges)),
	}
	for _, n := range g.Nodes {
		if keepNodes[n.ID] {
			res.Nodes = append(res.Nodes, n)
		}
	}
	for _, e := range g.Edges {
		if _, ok := keepEdges[e.From+"->"+e.To+":"+e.Relation]; ok {
			res.Edges = append(res.Edges, e)
		}
	}
	return res
}

// AnalyzeImpact computes the downstream blast radius of upgrading oldOnt to newOnt.
func AnalyzeImpact(oldOnt, newOnt *CompiledOntology) ImpactReport {
	base := oldOnt
	if base == nil {
		base = newOnt
	}
	rep := ImpactReport{
		ImpactedByKind: map[string][]string{},
	}
	if base == nil {
		rep.RiskLevel = "LOW"
		return rep
	}
	rep.Ontology = base.APIName
	if oldOnt != nil {
		rep.FromVersion = oldOnt.Version
	}
	if newOnt != nil {
		rep.ToVersion = newOnt.Version
	}
	cs := Diff(oldOnt, newOnt)
	rep.Changes = cs.Changes
	for _, c := range cs.Changes {
		if c.Breaking {
			rep.BreakingCount++
		}
	}

	graph := base.Lineage
	if graph == nil {
		graph = BuildLineage(base)
	}
	// Merge new ontology's lineage nodes when analyzing additions so newly impacted nodes resolve cleanly.
	nodeMap := make(map[string]LineageNode, len(graph.Nodes))
	outAdj := map[string][]LineageEdge{}
	for _, n := range graph.Nodes {
		nodeMap[n.ID] = n
	}
	for _, e := range graph.Edges {
		outAdj[e.From] = append(outAdj[e.From], e)
	}

	seedMap := map[string]string{} // nodeID -> change path
	for _, ch := range cs.Changes {
		if id := changePathToLineageNode(ch.Path); id != "" {
			if _, ok := nodeMap[id]; ok {
				if _, seen := seedMap[id]; !seen {
					seedMap[id] = ch.Path
				}
			}
		}
	}
	rep.SeedNodes = sortedMapKeys(seedMap)

	type bfsItem struct {
		id         string
		depth      int
		via        []string
		sourcePath string
	}
	q := make([]bfsItem, 0, len(rep.SeedNodes))
	visited := map[string]bool{}
	keepNodes := map[string]bool{}
	keepEdges := map[string]LineageEdge{}

	for _, s := range rep.SeedNodes {
		visited[s] = true
		keepNodes[s] = true
		q = append(q, bfsItem{id: s, depth: 0, via: []string{s}, sourcePath: seedMap[s]})
	}

	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		if cur.depth >= 8 {
			continue
		}
		for _, e := range outAdj[cur.id] {
			keepNodes[e.To] = true
			keepEdges[e.From+"->"+e.To+":"+e.Relation] = e
			if visited[e.To] {
				continue
			}
			visited[e.To] = true
			nextVia := append(append([]string(nil), cur.via...), e.To)
			n := nodeMap[e.To]
			rep.Impacted = append(rep.Impacted, ImpactItem{
				Node:       n,
				Depth:      cur.depth + 1,
				Via:        nextVia,
				SourcePath: cur.sourcePath,
			})
			k := string(n.Kind)
			rep.ImpactedByKind[k] = append(rep.ImpactedByKind[k], n.Label)
			q = append(q, bfsItem{id: e.To, depth: cur.depth + 1, via: nextVia, sourcePath: cur.sourcePath})
		}
	}

	for k := range rep.ImpactedByKind {
		sort.Strings(rep.ImpactedByKind[k])
	}
	for _, n := range graph.Nodes {
		if keepNodes[n.ID] {
			rep.Subgraph.Nodes = append(rep.Subgraph.Nodes, n)
		}
	}
	for _, e := range graph.Edges {
		if _, ok := keepEdges[e.From+"->"+e.To+":"+e.Relation]; ok {
			rep.Subgraph.Edges = append(rep.Subgraph.Edges, e)
		}
	}

	switch {
	case rep.BreakingCount > 0 && len(rep.Impacted) >= 5:
		rep.RiskLevel = "CRITICAL"
	case rep.BreakingCount > 0:
		rep.RiskLevel = "HIGH"
	case len(rep.Impacted) > 0:
		rep.RiskLevel = "MEDIUM"
	default:
		rep.RiskLevel = "LOW"
	}
	return rep
}

func changePathToLineageNode(path string) string {
	parts := strings.Split(path, ".")
	if len(parts) < 2 {
		return ""
	}
	switch parts[0] {
	case "objectTypes":
		if len(parts) >= 4 && parts[2] == "properties" {
			return "prop:" + parts[1] + "." + parts[3]
		}
		return "ot:" + parts[1]
	case "linkTypes":
		if len(parts) >= 4 && parts[2] == "properties" {
			return "link_prop:" + parts[1] + "." + parts[3]
		}
		return "link:" + parts[1]
	case "actionTypes":
		return "action:" + parts[1]
	case "functionTypes":
		return "fn:" + parts[1]
	case "interfaceTypes":
		return "iface:" + parts[1]
	case "codeRules":
		return "code_rule:" + parts[1]
	case "automations":
		return "automation:" + parts[1]
	case "objectViews":
		return "view:" + parts[1]
	case "workshopApps":
		return "workshop:" + parts[1]
	case "writebackSinks":
		return "sink:" + parts[1]
	}
	return ""
}

func resolveLinkPathLineage(ont *CompiledOntology, startOT, linkPath string) (string, []string) {
	if linkPath == "" {
		return startOT, nil
	}
	cur := startOT
	var traversed []string
	for _, hop := range strings.Split(linkPath, ".") {
		matched := false
		for _, ltName := range sortedMapKeys(ont.LinkTypes) {
			lt := ont.LinkTypes[ltName]
			if lt.From.ObjectType == cur && lt.From.APIName == hop {
				traversed = append(traversed, ltName)
				cur = lt.To.ObjectType
				matched = true
				break
			}
			if lt.To.ObjectType == cur && lt.To.APIName == hop {
				traversed = append(traversed, ltName)
				cur = lt.From.ObjectType
				matched = true
				break
			}
		}
		if !matched {
			return "", traversed
		}
	}
	return cur, traversed
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
