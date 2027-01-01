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
	LineageNodeConnector         LineageNodeKind = "CONNECTOR"
	LineageNodeDatasourceColumn  LineageNodeKind = "DATASOURCE_COLUMN"
	LineageNodePipeline          LineageNodeKind = "PIPELINE"
	LineageNodePipelineColumn    LineageNodeKind = "PIPELINE_COLUMN"
	LineageNodeMaterialization   LineageNodeKind = "MATERIALIZATION"
	LineageNodeIcebergDataset    LineageNodeKind = "ICEBERG_DATASET"
	LineageNodeDatasetColumn     LineageNodeKind = "DATASET_COLUMN"
	LineageNodeObjectType        LineageNodeKind = "OBJECT_TYPE"
	LineageNodeSharedProperty    LineageNodeKind = "SHARED_PROPERTY"
	LineageNodeProperty          LineageNodeKind = "PROPERTY"
	LineageNodeCodeRule          LineageNodeKind = "CODE_RULE"
	LineageNodeLinkType          LineageNodeKind = "LINK_TYPE"
	LineageNodeLinkProperty      LineageNodeKind = "LINK_PROPERTY"
	LineageNodeInterfaceType     LineageNodeKind = "INTERFACE_TYPE"
	LineageNodeActionType        LineageNodeKind = "ACTION_TYPE"
	LineageNodeActionParam       LineageNodeKind = "ACTION_PARAMETER"
	LineageNodeActionWrite       LineageNodeKind = "ACTION_WRITE"
	LineageNodeFunctionType      LineageNodeKind = "FUNCTION_TYPE"
	LineageNodeAutomationType    LineageNodeKind = "AUTOMATION_TYPE"
	LineageNodeEventSubscription LineageNodeKind = "EVENT_SUBSCRIPTION"
	LineageNodeWebhook           LineageNodeKind = "WEBHOOK"
	LineageNodeObjectView        LineageNodeKind = "OBJECT_VIEW"
	LineageNodeWorkshopApp       LineageNodeKind = "WORKSHOP_APP"
	LineageNodeWorkshopWidget    LineageNodeKind = "WORKSHOP_WIDGET"
	LineageNodeQuiverBoard       LineageNodeKind = "QUIVER_BOARD"
	LineageNodeLiveReport        LineageNodeKind = "LIVE_REPORT"
	LineageNodeWritebackSink     LineageNodeKind = "WRITEBACK_SINK"
	LineageNodeSkillType         LineageNodeKind = "SKILL_TYPE"
	LineageNodeAgentType         LineageNodeKind = "AGENT_TYPE"
	LineageNodeSDKApplication    LineageNodeKind = "SDK_APPLICATION"
)

// LineageLayerForKind maps every LineageNodeKind to its architectural tier (Layers 1..7):
// 1: Connectors & Datasource Columns, 2: Data Pipelines & Pipeline Columns,
// 3: Iceberg Datasets & Dataset Columns, 4: Semantic Core (Object/Interface/Link/SharedProperty/Property/CodeRule),
// 5: Logic, Action Params/Writes & Automation, 6: Applications & Analytics (ObjectView/Workshop/Widget/Quiver/LiveReport),
// 7: AI & Developer Ecosystem (AgentType/SDK Apps).
func LineageLayerForKind(kind LineageNodeKind) int {
	switch kind {
	case LineageNodeConnector, LineageNodeDatasourceColumn:
		return 1
	case LineageNodePipeline, LineageNodePipelineColumn, LineageNodeMaterialization:
		return 2
	case LineageNodeIcebergDataset, LineageNodeDatasetColumn:
		return 3
	case LineageNodeObjectType, LineageNodeInterfaceType, LineageNodeLinkType,
		LineageNodeSharedProperty, LineageNodeProperty, LineageNodeLinkProperty, LineageNodeCodeRule:
		return 4
	case LineageNodeActionType, LineageNodeActionParam, LineageNodeActionWrite,
		LineageNodeFunctionType, LineageNodeAutomationType, LineageNodeEventSubscription,
		LineageNodeWritebackSink, LineageNodeWebhook:
		return 5
	case LineageNodeObjectView, LineageNodeWorkshopApp, LineageNodeWorkshopWidget,
		LineageNodeQuiverBoard, LineageNodeLiveReport:
		return 6
	case LineageNodeSkillType, LineageNodeAgentType, LineageNodeSDKApplication:
		return 7
	default:
		return 4
	}
}

// IsPropertyLevelKind reports whether kind represents a fine-grained field, column, parameter, or widget node.
func IsPropertyLevelKind(kind LineageNodeKind) bool {
	switch kind {
	case LineageNodeDatasourceColumn,
		LineageNodePipelineColumn,
		LineageNodeDatasetColumn,
		LineageNodeSharedProperty,
		LineageNodeProperty,
		LineageNodeLinkProperty,
		LineageNodeActionParam,
		LineageNodeActionWrite,
		LineageNodeWorkshopWidget:
		return true
	}
	return false
}

// NormalizeLineageNodeID resolves legacy or short lineage node ID aliases (ds: -> column:, sdk: -> sdk_app:).
func NormalizeLineageNodeID(id string) string {
	id = strings.TrimSpace(id)
	switch {
	case strings.HasPrefix(id, "ds:"):
		return "column:" + strings.TrimPrefix(id, "ds:")
	case strings.HasPrefix(id, "sdk:"):
		return "sdk_app:" + strings.TrimPrefix(id, "sdk:")
	default:
		return id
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

	// 1b. SharedProperties
	for _, spName := range sortedMapKeys(ont.SharedProperties) {
		sp := ont.SharedProperties[spName]
		addNode(LineageNode{
			ID:       "shared_prop:" + spName,
			Kind:     LineageNodeSharedProperty,
			Label:    firstNonEmpty(sp.DisplayName, spName),
			Property: spName,
			Metadata: map[string]string{
				"type":        sp.Type.String(),
				"sensitivity": string(sp.Sensitivity),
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

	// 2b. Imported cross-ontology ObjectTypes (read-only federated lineage anchors)
	for _, impKey := range sortedMapKeys(ont.ImportedObjectTypes) {
		imp := ont.ImportedObjectTypes[impKey]
		if imp == nil {
			continue
		}
		otKey := imp.Ontology + "." + imp.APIName
		otID := "ot:" + otKey
		addNode(LineageNode{
			ID:         otID,
			Kind:       LineageNodeObjectType,
			Label:      firstNonEmpty(imp.DisplayName, otKey),
			ObjectType: otKey,
			Metadata: map[string]string{
				"federatedOntology": imp.Ontology,
				"alias":             imp.Alias,
			},
		})
		for _, pn := range imp.PropertyOrder {
			pr := imp.Properties[pn]
			if pr == nil {
				continue
			}
			propID := "prop:" + otKey + "." + pn
			addNode(LineageNode{
				ID:         propID,
				Kind:       LineageNodeProperty,
				Label:      firstNonEmpty(pr.DisplayName, pn),
				ObjectType: otKey,
				Property:   pn,
				Metadata: map[string]string{
					"federatedOntology": imp.Ontology,
					"type":              pr.Type.String(),
					"sensitivity":       string(pr.Sensitivity),
				},
			})
			addEdge(otID, propID, "HAS_PROPERTY")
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
			if alias, bare, ok := strings.Cut(iface, "."); ok {
				for _, imp := range ont.Imports {
					if imp.Alias == alias && imp.Ontology != "" {
						fedIfID := "iface:" + imp.Ontology + "." + bare
						addNode(LineageNode{
							ID:    fedIfID,
							Kind:  LineageNodeInterfaceType,
							Label: imp.Ontology + "." + bare,
							Metadata: map[string]string{
								"federatedOntology": imp.Ontology,
								"alias":             alias,
							},
						})
						addEdge(fedIfID, otID, "FEDERATED_INTERFACE_CONTRACT")
						break
					}
				}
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
			if prop.SharedProperty != "" {
				pMeta["sharedProperty"] = prop.SharedProperty
			}
			if ot.StateMachine != nil && ot.StateMachine.Property == propName {
				pMeta["stateMachine"] = "true"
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
			if prop.SharedProperty != "" && ont.SharedProperties[prop.SharedProperty] != nil {
				addEdge("shared_prop:"+prop.SharedProperty, propID, "BINDS_SHARED_PROPERTY")
			}

			// Datasource column -> Property (supports single, multi-datasource, and transformSql projection bindings)
			if !prop.IsDerived() && prop.Type.Base != TVector {
				for idx, ds := range ot.EffectiveDatasources() {
					col, ok := ds.ContributesProperty(ot, propName)
					if !ok {
						continue
					}
					addColNode := func(srcCol, rel string) {
						dsID := fmt.Sprintf("column:%s.%s.%s", ds.Connector, ds.Table, srcCol)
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
							Label: fmt.Sprintf("%s.%s.%s", ds.Connector, ds.Table, srcCol),
							Metadata: map[string]string{
								"sourceId":  ds.EffectiveID(idx),
								"lifecycle": string(ds.Lifecycle.Effective()),
								"priority":  fmt.Sprintf("%d", ds.Priority),
								"connector": ds.Connector,
								"table":     ds.Table,
								"column":    srcCol,
							},
						})
						addEdge(dsID, propID, rel)
					}
					if strings.TrimSpace(ds.TransformSQL) != "" {
						projs := ParseSQLSelectProjections(ds.TransformSQL)
						if srcCols := projs[strings.ToLower(col)]; len(srcCols) > 0 {
							for _, sc := range srcCols {
								addColNode(sc, "TRANSFORM_PROJECTS_TO")
							}
						} else {
							addColNode(col, "INGESTS_TO")
						}
					} else {
						addColNode(col, "INGESTS_TO")
					}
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
		if lt.IsCrossOntology() {
			ltMeta["targetOntology"] = lt.TargetOntology
			if lt.To.APIName != "" {
				ltMeta["reverseNavName"] = lt.To.APIName
			}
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
		if lt.IsCrossOntology() {
			fedOTKey := lt.TargetOntology + "." + lt.To.ObjectType
			fedOTID := "ot:" + fedOTKey
			addNode(LineageNode{
				ID:         fedOTID,
				Kind:       LineageNodeObjectType,
				Label:      fedOTKey,
				ObjectType: fedOTKey,
				Metadata:   map[string]string{"federatedOntology": lt.TargetOntology},
			})
			addEdge(fedOTID, ltID, "LINKS_TO")
		} else {
			addEdge("ot:"+lt.To.ObjectType, ltID, "LINKS_TO")
		}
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
				dsID := fmt.Sprintf("column:%s.%s.%s", lt.JoinTable.Connector, lt.JoinTable.Table, col)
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
				for _, propRef := range d.Expr.ReferencedProperties() {
					addEdge("prop:"+otName+"."+propRef, propID, "DERIVES_EXPR")
				}
			}
			// Cross-ontology derived property sources (FD003): anchor federated upstream property nodes and link edges.
			for _, cr := range ont.CrossOntologyDerivedSources(otName, propName) {
				fedOTKey := cr.TargetOntology + "." + cr.TargetType
				fedOTID := "ot:" + fedOTKey
				fedPropID := "prop:" + fedOTKey + "." + cr.TargetField
				addNode(LineageNode{
					ID:         fedOTID,
					Kind:       LineageNodeObjectType,
					Label:      fedOTKey,
					ObjectType: fedOTKey,
					Metadata:   map[string]string{"federatedOntology": cr.TargetOntology},
				})
				addNode(LineageNode{
					ID:         fedPropID,
					Kind:       LineageNodeProperty,
					Label:      fedOTKey + "." + cr.TargetField,
					ObjectType: fedOTKey,
					Property:   cr.TargetField,
					Metadata:   map[string]string{"federatedOntology": cr.TargetOntology},
				})
				addEdge(fedOTID, fedPropID, "HAS_PROPERTY")
				addEdge(fedPropID, propID, "CROSS_ONTOLOGY_DERIVES")
				if cr.LinkName != "" && ont.LinkTypes[cr.LinkName] != nil {
					addEdge("link:"+cr.LinkName, propID, "DERIVES_VIA_LINK")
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
			apID := "actionParam:" + actName + "." + pn
			addNode(LineageNode{
				ID:       apID,
				Kind:     LineageNodeActionParam,
				Label:    actName + "." + pn,
				Property: pn,
				Metadata: map[string]string{
					"actionType": actName,
					"type":       ap.Type.String(),
				},
			})
			addEdge(actID, apID, "HAS_PARAMETER")
			if ap.Type.ObjectType != "" {
				paramOT[pn] = ap.Type.ObjectType
				addEdge("ot:"+ap.Type.ObjectType, actID, "ACTION_PARAM")
				addEdge("ot:"+ap.Type.ObjectType, apID, "BINDS_OBJECT_REF")
			}
			if ap.Type.Interface != "" {
				addEdge("iface:"+ap.Type.Interface, actID, "ACTION_PARAM")
				addEdge("iface:"+ap.Type.Interface, apID, "BINDS_INTERFACE_REF")
			}
			if ap.OptionsFrom != nil && ap.OptionsFrom.ObjectType != "" {
				addEdge("ot:"+ap.OptionsFrom.ObjectType, actID, "PARAM_OPTIONS")
				if optOT := ont.ObjectTypes[ap.OptionsFrom.ObjectType]; optOT != nil {
					if ap.OptionsFrom.ValueField != "" && optOT.Properties[ap.OptionsFrom.ValueField] != nil {
						addEdge("prop:"+optOT.APIName+"."+ap.OptionsFrom.ValueField, apID, "POPULATES_PARAM_OPTIONS")
					}
					if ap.OptionsFrom.LabelField != "" && optOT.Properties[ap.OptionsFrom.LabelField] != nil {
						addEdge("prop:"+optOT.APIName+"."+ap.OptionsFrom.LabelField, apID, "POPULATES_PARAM_OPTIONS")
					}
				}
			}
			if ap.DefaultFromFunction != nil && ap.DefaultFromFunction.Function != "" {
				addEdge("fn:"+ap.DefaultFromFunction.Function, actID, "PARAM_DEFAULT_FN")
				addEdge("fn:"+ap.DefaultFromFunction.Function, apID, "PARAM_DEFAULT_FN")
			}
		}

		// Dynamic approverFromProperty dependencies
		if at.Approval != nil {
			for _, st := range at.Approval.Stages {
				path := strings.TrimSpace(st.ApproverFromProperty)
				if path == "" {
					continue
				}
				parts := strings.Split(path, ".")
				if len(parts) == 2 {
					if otName := paramOT[parts[0]]; otName != "" {
						if ot := ont.ObjectTypes[otName]; ot != nil && ot.Properties[parts[1]] != nil {
							addEdge("prop:"+otName+"."+parts[1], actID, "APPROVER_FROM_PROP")
						}
					}
				} else if len(parts) == 3 {
					if otName := paramOT[parts[0]]; otName != "" {
						targetOT, links := resolveLinkPathLineage(ont, otName, parts[1])
						for _, ln := range links {
							addEdge("link:"+ln, actID, "APPROVER_VIA_LINK")
						}
						if targetOT != "" {
							if tOT := ont.ObjectTypes[targetOT]; tOT != nil && tOT.Properties[parts[2]] != nil {
								addEdge("prop:"+targetOT+"."+parts[2], actID, "APPROVER_FROM_PROP")
							}
						}
					}
				}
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

		addActionWrite := func(targetOT, propName string, rawVal any) {
			if targetOT == "" || propName == "" {
				return
			}
			awID := "actionWrite:" + actName + "." + targetOT + "." + propName
			addNode(LineageNode{
				ID:         awID,
				Kind:       LineageNodeActionWrite,
				Label:      actName + " -> " + targetOT + "." + propName,
				ObjectType: targetOT,
				Property:   propName,
				Metadata: map[string]string{
					"actionType": actName,
				},
			})
			addEdge(actID, awID, "PERFORMS_WRITE")
			addEdge(awID, "prop:"+targetOT+"."+propName, "ACTION_WRITES_PROP")
			addEdge("prop:"+targetOT+"."+propName, actID, "ACTION_WRITES")
			if s, ok := rawVal.(string); ok {
				for _, pn := range extractTemplateParamRefs(s) {
					if at.Parameters[pn] != nil {
						addEdge("actionParam:"+actName+"."+pn, awID, "PARAM_FEEDS_WRITE")
					}
				}
			}
		}

		// Built-in rules
		for _, rule := range at.Rules {
			switch rule.Kind {
			case RuleCreate:
				addEdge("ot:"+rule.ObjectType, actID, "ACTION_CREATES")
				for _, prop := range sortedMapKeys(rule.Set) {
					addActionWrite(rule.ObjectType, prop, rule.Set[prop])
				}
			case RuleModify:
				if ref := ParamRef(rule.Object); ref != "" {
					if otName := paramOT[ref]; otName != "" {
						addEdge("ot:"+otName, actID, "ACTION_MODIFIES")
						for _, prop := range sortedMapKeys(rule.Set) {
							addActionWrite(otName, prop, rule.Set[prop])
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
			if sr := at.Function.SystemReader; sr != nil {
				for _, typ := range sortedMapKeys(sr.ObjectTypes) {
					for _, prop := range sr.ObjectTypes[typ] {
						addEdge("prop:"+typ+"."+prop, actID, "SYSTEM_READ")
					}
				}
			}
		}
	}

	// 8b. StateMachine allowedActions -> property transitions (captures function-backed action state writes too)
	for _, otName := range sortedMapKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[otName]
		if ot == nil || ot.IsVirtual() || ot.StateMachine == nil || ot.StateMachine.Property == "" {
			continue
		}
		smProp := ot.StateMachine.Property
		propID := "prop:" + otName + "." + smProp
		for _, tr := range ot.StateMachine.Transitions {
			for _, actName := range tr.AllowedActions {
				if ont.ActionTypes[actName] == nil {
					continue
				}
				awID := "actionWrite:" + actName + "." + otName + "." + smProp
				addNode(LineageNode{
					ID:         awID,
					Kind:       LineageNodeActionWrite,
					Label:      actName + " -> " + otName + "." + smProp,
					ObjectType: otName,
					Property:   smProp,
					Metadata: map[string]string{
						"actionType":   actName,
						"stateMachine": "true",
					},
				})
				addEdge("action:"+actName, awID, "PERFORMS_WRITE")
				addEdge(awID, propID, "TRANSITIONS_STATE_PROP")
				addEdge(propID, "action:"+actName, "STATE_MACHINE_GOVERNS_TRANSITION")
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

	// 9.1 EventSubscriptions (Layer 5: ObjectType/Properties -> EventSubscription -> Webhook/Kafka Connector)
	for _, subName := range sortedMapKeys(ont.EventSubscriptions) {
		es := ont.EventSubscriptions[subName]
		if es == nil {
			continue
		}
		subID := "eventsub:" + subName
		esMeta := map[string]string{
			"objectType":  es.ObjectType,
			"principalId": es.PrincipalID,
			"envelope":    firstNonEmpty(es.Envelope, EventEnvelopeNative),
		}
		if es.Target.Webhook != "" {
			esMeta["webhook"] = es.Target.Webhook
		}
		if es.Target.Kafka != nil {
			esMeta["kafkaConnector"] = es.Target.Kafka.Connector
			esMeta["kafkaTopic"] = es.Target.Kafka.Topic
		}
		addNode(LineageNode{
			ID:         subID,
			Kind:       LineageNodeEventSubscription,
			Label:      firstNonEmpty(es.DisplayName, subName),
			ObjectType: es.ObjectType,
			Metadata:   esMeta,
		})
		if ot := ont.ObjectTypes[es.ObjectType]; ot != nil {
			addEdge("ot:"+es.ObjectType, subID, "FEEDS_EVENT_SUBSCRIPTION")
			for _, wf := range collectSpecFilterFields(es.Filter) {
				if ot.Properties[wf] != nil {
					addEdge("prop:"+es.ObjectType+"."+wf, subID, "FILTERS_EVENT_SUBSCRIPTION")
				}
			}
			if es.Target.Kafka != nil && es.Target.Kafka.KeyField != "" && ot.Properties[es.Target.Kafka.KeyField] != nil {
				addEdge("prop:"+es.ObjectType+"."+es.Target.Kafka.KeyField, subID, "EVENT_PARTITION_KEY")
			}
		}
		if es.Target.Webhook != "" && ont.Webhooks[es.Target.Webhook] != nil {
			addEdge(subID, "webhook:"+es.Target.Webhook, "DELIVERS_EVENT_WEBHOOK")
		}
		if es.Target.Kafka != nil && es.Target.Kafka.Connector != "" {
			connID := "conn:" + es.Target.Kafka.Connector
			addNode(LineageNode{
				ID:       connID,
				Kind:     LineageNodeConnector,
				Label:    es.Target.Kafka.Connector,
				Metadata: map[string]string{"connector": es.Target.Kafka.Connector},
			})
			addEdge(subID, connID, "STREAMS_EVENT_TO_KAFKA")
		}
	}

	// 9.2 Declarative SkillTypes (Layer 7: ActionType/FunctionType -> SkillType)
	for _, skName := range sortedMapKeys(ont.SkillTypes) {
		sk := ont.SkillTypes[skName]
		if sk == nil {
			continue
		}
		skID := "skill:" + skName
		addNode(LineageNode{
			ID:    skID,
			Kind:  LineageNodeSkillType,
			Label: firstNonEmpty(sk.DisplayName, skName),
			Metadata: map[string]string{
				"steps": fmt.Sprintf("%d", len(sk.Steps)),
			},
		})
		for _, actName := range sk.ActionTypes {
			if ont.ActionTypes[actName] != nil {
				addEdge("action:"+actName, skID, "SKILL_USES_ACTION")
			}
		}
		for _, fnName := range sk.FunctionTypes {
			if ont.FunctionTypes[fnName] != nil {
				addEdge("fn:"+fnName, skID, "SKILL_USES_FUNCTION")
			}
		}
		for _, st := range sk.Steps {
			if st.ActionType != "" && ont.ActionTypes[st.ActionType] != nil {
				addEdge("action:"+st.ActionType, skID, "SKILL_USES_ACTION")
			}
			if st.FunctionType != "" && ont.FunctionTypes[st.FunctionType] != nil {
				addEdge("fn:"+st.FunctionType, skID, "SKILL_USES_FUNCTION")
			}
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
				ifaceName := strings.TrimPrefix(otName, "@")
				addEdge("iface:"+ifaceName, agID, "AGENT_USES_INTERFACE")
				for _, candidateName := range sortedMapKeys(ont.ObjectTypes) {
					cot := ont.ObjectTypes[candidateName]
					if cot == nil || cot.IsVirtual() {
						continue
					}
					for _, impl := range cot.Implements {
						if impl == ifaceName {
							for _, pn := range cot.PropertyOrder {
								addEdge("prop:"+candidateName+"."+pn, agID, "AGENT_READS_PROP")
							}
						}
					}
				}
			} else {
				addEdge("ot:"+otName, agID, "AGENT_USES_OBJECT_TYPE")
				if ot := ont.ObjectTypes[otName]; ot != nil {
					for _, pn := range ot.PropertyOrder {
						addEdge("prop:"+otName+"."+pn, agID, "AGENT_READS_PROP")
					}
				}
			}
		}
		for _, ltName := range ag.Capabilities.LinkTypes {
			addEdge("link:"+ltName, agID, "AGENT_USES_LINK")
		}
		for _, actName := range ag.Capabilities.ActionTypes {
			addEdge("action:"+actName, agID, "AGENT_USES_ACTION")
			if at := ont.ActionTypes[actName]; at != nil {
				for _, pn := range at.ParamOrder {
					addEdge("actionParam:"+actName+"."+pn, agID, "AGENT_SUPPLIES_ACTION_PARAM")
				}
			}
		}
		for _, fnName := range ag.Capabilities.FunctionTypes {
			addEdge("fn:"+fnName, agID, "AGENT_USES_FUNCTION")
		}
		if len(ag.Capabilities.Skills) > 0 {
			for _, skName := range ag.Capabilities.Skills {
				if ont.SkillTypes[skName] != nil {
					addEdge("skill:"+skName, agID, "AGENT_USES_SKILL")
				}
			}
		} else {
			for _, skName := range sortedMapKeys(ont.SkillTypes) {
				addEdge("skill:"+skName, agID, "AGENT_INHERITS_SKILL")
			}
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
		if ov.ObjectType != "" && (ov.IsDefault || defaultViewByOT[ov.ObjectType] == "") {
			defaultViewByOT[ov.ObjectType] = viewName
		}
		vMeta := map[string]string{}
		if ov.ObjectType != "" {
			vMeta["objectType"] = ov.ObjectType
		}
		if ov.InterfaceType != "" {
			vMeta["interfaceType"] = ov.InterfaceType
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
		if ov.InterfaceType != "" {
			if ont.InterfaceTypes[ov.InterfaceType] != nil {
				addEdge("iface:"+ov.InterfaceType, viewID, "RENDERS_INTERFACE_VIEW")
			}
			for _, otName := range sortedMapKeys(ont.ObjectTypes) {
				if ont.ObjectTypes[otName].ImplementsInterface(ov.InterfaceType) {
					addEdge("ot:"+otName, viewID, "INHERITS_INTERFACE_VIEW")
				}
			}
		}
		ot := ont.ObjectTypes[ov.ObjectType]
		addViewProp := func(propName string) {
			if propName == "" {
				return
			}
			if ot != nil && ot.Properties[propName] != nil {
				addEdge("prop:"+ov.ObjectType+"."+propName, viewID, "VIEW_DISPLAYS_PROP")
				return
			}
			if ov.InterfaceType != "" {
				for _, otName := range sortedMapKeys(ont.ObjectTypes) {
					impl := ont.ObjectTypes[otName]
					if impl.ImplementsInterface(ov.InterfaceType) && impl.Properties[propName] != nil {
						addEdge("prop:"+otName+"."+propName, viewID, "VIEW_DISPLAYS_PROP")
					}
				}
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
			if ov.ObjectType != "" {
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
			} else if ov.InterfaceType != "" {
				for _, otName := range sortedMapKeys(ont.ObjectTypes) {
					if !ont.ObjectTypes[otName].ImplementsInterface(ov.InterfaceType) {
						continue
					}
					targetOT, links := resolveLinkPathLineage(ont, otName, lt.Link)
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
		varIface := map[string]string{}
		for _, v := range app.Variables {
			if v.ObjectType != "" {
				varOT[v.Name] = v.ObjectType
				addEdge("ot:"+v.ObjectType, appID, "WORKSHOP_USES_OBJECT_TYPE")
			} else if v.InterfaceType != "" {
				varIface[v.Name] = v.InterfaceType
				if ont.InterfaceTypes[v.InterfaceType] != nil {
					addEdge("iface:"+v.InterfaceType, appID, "WORKSHOP_USES_INTERFACE_TYPE")
				}
				for _, otName := range sortedMapKeys(ont.ObjectTypes) {
					if ont.ObjectTypes[otName].ImplementsInterface(v.InterfaceType) {
						addEdge("ot:"+otName, appID, "WORKSHOP_USES_OBJECT_TYPE")
					}
				}
			}
		}
		for idx, w := range allWidgets {
			widgetKey := strings.TrimSpace(w.ID)
			if widgetKey == "" {
				widgetKey = fmt.Sprintf("w%d", idx+1)
			}
			widgetID := "widget:" + appName + "." + widgetKey
			widgetOT := w.ObjectType
			widgetIface := ""
			if widgetOT == "" && w.InputVariable != "" {
				widgetOT = varOT[w.InputVariable]
				widgetIface = varIface[w.InputVariable]
			}
			if widgetOT == "" && w.ScenarioMatrix != nil && w.ScenarioMatrix.ObjectSetVariable != "" {
				widgetOT = varOT[w.ScenarioMatrix.ObjectSetVariable]
				widgetIface = varIface[w.ScenarioMatrix.ObjectSetVariable]
			}
			wMeta := map[string]string{
				"workshopApp": appName,
				"widgetId":    widgetKey,
				"widgetKind":  w.Kind,
			}
			if widgetIface != "" {
				wMeta["interfaceType"] = widgetIface
			}
			addNode(LineageNode{
				ID:         widgetID,
				Kind:       LineageNodeWorkshopWidget,
				Label:      firstNonEmpty(w.Title, appName+"."+widgetKey),
				ObjectType: widgetOT,
				Metadata:   wMeta,
			})
			addEdge(appID, widgetID, "CONTAINS_WIDGET")
			if widgetIface != "" && ont.InterfaceTypes[widgetIface] != nil {
				addEdge("iface:"+widgetIface, widgetID, "WIDGET_BINDS_INTERFACE_TYPE")
			}
			if widgetOT != "" {
				addEdge("ot:"+widgetOT, appID, "WORKSHOP_USES_OBJECT_TYPE")
				addEdge("ot:"+widgetOT, widgetID, "WIDGET_BINDS_OBJECT_TYPE")
				if ot := ont.ObjectTypes[widgetOT]; ot != nil {
					addWProp := func(propName string) {
						if propName != "" && ot.Properties[propName] != nil {
							addEdge("prop:"+widgetOT+"."+propName, appID, "WORKSHOP_USES_PROP")
							addEdge("prop:"+widgetOT+"."+propName, widgetID, "WIDGET_BINDS_PROP")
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
					if w.Queue != nil {
						addWProp(w.Queue.SLADueProperty)
						addWProp(w.Queue.PriorityProperty)
						addWProp(w.Queue.AssigneeProperty)
						addWProp(w.Queue.StatusProperty)
					}
					if w.ScenarioMatrix != nil {
						for _, m := range w.ScenarioMatrix.Metrics {
							addWProp(m.Field)
						}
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
						addEdge("view:"+viewName, widgetID, "WIDGET_EMBEDS_VIEW")
					}
				}
			}
			if w.ActionType != "" && ont.ActionTypes[w.ActionType] != nil {
				addEdge("action:"+w.ActionType, appID, "WORKSHOP_INVOKES_ACTION")
				addEdge("action:"+w.ActionType, widgetID, "WIDGET_INVOKES_ACTION")
			}
			if w.CustomIframe != nil {
				for _, act := range w.CustomIframe.AllowedActions {
					if act != "" && ont.ActionTypes[act] != nil {
						addEdge("action:"+act, appID, "WORKSHOP_INVOKES_ACTION")
						addEdge("action:"+act, widgetID, "WIDGET_INVOKES_ACTION")
					}
				}
			}
			for _, layer := range w.Layers {
				layerOT := varOT[layer.InputVariable]
				if layerOT == "" {
					continue
				}
				addEdge("ot:"+layerOT, appID, "WORKSHOP_USES_OBJECT_TYPE")
				addEdge("ot:"+layerOT, widgetID, "WIDGET_BINDS_OBJECT_TYPE")
				if lot := ont.ObjectTypes[layerOT]; lot != nil {
					if layer.GeoProperty != "" && lot.Properties[layer.GeoProperty] != nil {
						addEdge("prop:"+layerOT+"."+layer.GeoProperty, appID, "WORKSHOP_USES_PROP")
						addEdge("prop:"+layerOT+"."+layer.GeoProperty, widgetID, "WIDGET_BINDS_PROP")
					}
					if layer.ColorProperty != "" && lot.Properties[layer.ColorProperty] != nil {
						addEdge("prop:"+layerOT+"."+layer.ColorProperty, appID, "WORKSHOP_USES_PROP")
						addEdge("prop:"+layerOT+"."+layer.ColorProperty, widgetID, "WIDGET_BINDS_PROP")
					}
				}
			}
			if w.Queue != nil {
				for _, qAct := range []*WorkshopQueueAction{w.Queue.ClaimAction, w.Queue.ReassignAction, w.Queue.ResolveAction} {
					if qAct != nil && qAct.ActionType != "" && ont.ActionTypes[qAct.ActionType] != nil {
						addEdge("action:"+qAct.ActionType, appID, "WORKSHOP_INVOKES_ACTION")
						addEdge("action:"+qAct.ActionType, widgetID, "WIDGET_INVOKES_ACTION")
					}
				}
			}
			addEventEdges := func(evs []WorkshopEventAction) {
				for _, ev := range evs {
					if ev.ActionType != "" && ont.ActionTypes[ev.ActionType] != nil {
						addEdge("action:"+ev.ActionType, appID, "WORKSHOP_INVOKES_ACTION")
						addEdge("action:"+ev.ActionType, widgetID, "WIDGET_INVOKES_ACTION")
					}
					if ev.ObjectView != "" && ont.ObjectViews[ev.ObjectView] != nil {
						addEdge("view:"+ev.ObjectView, appID, "WORKSHOP_EMBEDS_VIEW")
						addEdge("view:"+ev.ObjectView, widgetID, "WIDGET_EMBEDS_VIEW")
					}
				}
			}
			if w.Events != nil {
				addEventEdges(w.Events.OnRowClick)
				addEventEdges(w.Events.OnChartClick)
				addEventEdges(w.Events.OnCardClick)
				addEventEdges(w.Events.OnActionSuccess)
			}
			for _, layer := range w.Layers {
				if layer.Events != nil {
					addEventEdges(layer.Events.OnRowClick)
				}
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
		alt := NormalizeLineageNodeID(nodeID)
		if _, okAlt := nodeMap[alt]; okAlt {
			nodeID = alt
		} else {
			return LineageGraph{}
		}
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

// ProjectGranularity returns either the full property/column-level graph (granularity == "" or "property")
// or an asset-only projection (granularity == "asset") where fine-grained property/column/parameter/widget
// nodes are collapsed while preserving cross-asset reachability.
func (g *LineageGraph) ProjectGranularity(granularity string) *LineageGraph {
	if g == nil {
		return &LineageGraph{}
	}
	gran := strings.ToLower(strings.TrimSpace(granularity))
	if gran == "" || gran == "property" {
		return g
	}
	if gran != "asset" {
		return g
	}
	isAsset := make(map[string]bool, len(g.Nodes))
	outAdj := make(map[string][]LineageEdge, len(g.Nodes))
	keptNodes := make([]LineageNode, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		if !IsPropertyLevelKind(n.Kind) {
			isAsset[n.ID] = true
			keptNodes = append(keptNodes, n)
		}
	}
	for _, e := range g.Edges {
		outAdj[e.From] = append(outAdj[e.From], e)
	}

	edgeSet := map[string]LineageEdge{}
	addEdge := func(from, to, rel string) {
		if from == "" || to == "" || from == to {
			return
		}
		k := from + "->" + to + ":" + rel
		if _, exists := edgeSet[k]; !exists {
			edgeSet[k] = LineageEdge{From: from, To: to, Relation: rel}
		}
	}
	for _, src := range keptNodes {
		// Direct edges between assets stay as-is; paths through only property-level nodes contract to asset->asset.
		type qItem struct {
			id    string
			rel   string
			depth int
		}
		visitedField := map[string]bool{}
		q := []qItem{}
		for _, e := range outAdj[src.ID] {
			if isAsset[e.To] {
				addEdge(src.ID, e.To, e.Relation)
			} else if !visitedField[e.To] {
				visitedField[e.To] = true
				q = append(q, qItem{id: e.To, rel: e.Relation, depth: 1})
			}
		}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			if cur.depth >= 6 {
				continue
			}
			for _, e := range outAdj[cur.id] {
				if isAsset[e.To] {
					if e.To != src.ID {
						addEdge(src.ID, e.To, e.Relation)
					}
					continue
				}
				if !visitedField[e.To] {
					visitedField[e.To] = true
					q = append(q, qItem{id: e.To, rel: e.Relation, depth: cur.depth + 1})
				}
			}
		}
	}

	edgeKeys := sortedMapKeys(edgeSet)
	keptEdges := make([]LineageEdge, 0, len(edgeKeys))
	for _, k := range edgeKeys {
		keptEdges = append(keptEdges, edgeSet[k])
	}
	return &LineageGraph{
		Nodes: keptNodes,
		Edges: keptEdges,
	}
}

// AnalyzeImpact computes the downstream blast radius of upgrading oldOnt to newOnt.
func AnalyzeImpact(oldOnt, newOnt *CompiledOntology) ImpactReport {
	return AnalyzeImpactOnGraph(oldOnt, newOnt, nil, "", "")
}

// AnalyzeImpactOnGraph computes the downstream blast radius on an explicit (potentially full 7-layer)
// lineage graph, supporting both diff-based analysis and single-node/property drill-down (focusNode).
func AnalyzeImpactOnGraph(oldOnt, newOnt *CompiledOntology, graph *LineageGraph, focusNode, granularity string) ImpactReport {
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

	if graph == nil {
		graph = base.Lineage
		if graph == nil {
			graph = BuildLineage(base)
		}
	}
	if strings.EqualFold(strings.TrimSpace(granularity), "asset") {
		graph = graph.ProjectGranularity("asset")
	}

	nodeMap := make(map[string]LineageNode, len(graph.Nodes))
	outAdj := map[string][]LineageEdge{}
	for _, n := range graph.Nodes {
		nodeMap[n.ID] = n
	}
	for _, e := range graph.Edges {
		outAdj[e.From] = append(outAdj[e.From], e)
	}

	seedMap := map[string]string{} // nodeID -> change path
	if trimmedFocus := strings.TrimSpace(focusNode); trimmedFocus != "" {
		resolved := trimmedFocus
		if _, ok := nodeMap[resolved]; !ok {
			alt := NormalizeLineageNodeID(resolved)
			if _, okAlt := nodeMap[alt]; okAlt {
				resolved = alt
			}
		}
		if _, ok := nodeMap[resolved]; ok {
			seedMap[resolved] = resolved
		}
	} else {
		cs := Diff(oldOnt, newOnt)
		rep.Changes = cs.Changes
		for _, c := range cs.Changes {
			if c.Breaking {
				rep.BreakingCount++
			}
		}
		for _, ch := range cs.Changes {
			if ch.Kind == RenameObjectType && strings.HasPrefix(ch.Detail, "renamed from ") {
				oldName := strings.TrimSpace(strings.TrimPrefix(ch.Detail, "renamed from "))
				if id := changePathToLineageNode("objectTypes." + oldName); id != "" {
					if _, ok := nodeMap[id]; ok {
						if _, seen := seedMap[id]; !seen {
							seedMap[id] = ch.Path
						}
					}
				}
			}
			if id := changePathToLineageNode(ch.Path); id != "" {
				if _, ok := nodeMap[id]; ok {
					if _, seen := seedMap[id]; !seen {
						seedMap[id] = ch.Path
					}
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
		if cur.depth >= 10 {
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
	case rep.BreakingCount > 0 || len(rep.Impacted) >= 8:
		rep.RiskLevel = "HIGH"
	case len(rep.Impacted) > 0:
		rep.RiskLevel = "MEDIUM"
	default:
		rep.RiskLevel = "LOW"
	}
	return rep
}

var (
	reTemplateParam   = regexp.MustCompile(`\{\{\s*([a-zA-Z][a-zA-Z0-9_]*)`)
	reSQLIdentToken   = regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_]*`)
	reSQLAliasTail    = regexp.MustCompile(`(?is)^(.+?)\s+AS\s+["` + "`" + `\[]?([a-zA-Z_][a-zA-Z0-9_]*)["` + "`" + `\]]?\s*$`)
	reSQLBareAliasEnd = regexp.MustCompile(`(?is)^(.+?)\s+["` + "`" + `\[]?([a-zA-Z_][a-zA-Z0-9_]*)["` + "`" + `\]]?\s*$`)
	sqlKeywords       = map[string]bool{
		"select": true, "from": true, "where": true, "as": true, "and": true, "or": true, "not": true,
		"case": true, "when": true, "then": true, "else": true, "end": true, "null": true, "true": true,
		"false": true, "is": true, "in": true, "like": true, "ilike": true, "between": true, "distinct": true,
		"cast": true, "coalesce": true, "nullif": true, "concat": true, "upper": true, "lower": true,
		"trim": true, "ltrim": true, "rtrim": true, "substring": true, "substr": true, "replace": true,
		"left": true, "right": true, "length": true, "round": true, "floor": true, "ceil": true, "abs": true,
		"sum": true, "avg": true, "min": true, "max": true, "count": true, "over": true, "partition": true,
		"by": true, "order": true, "asc": true, "desc": true, "extract": true, "epoch": true, "text": true,
		"varchar": true, "char": true, "int": true, "integer": true, "bigint": true, "smallint": true,
		"double": true, "precision": true, "numeric": true, "decimal": true, "float": true, "real": true,
		"boolean": true, "bool": true, "date": true, "timestamp": true, "timestamptz": true, "json": true,
		"jsonb": true, "uuid": true, "now": true, "current_timestamp": true, "current_date": true,
		"interval": true, "day": true, "days": true, "hour": true, "hours": true, "month": true, "year": true,
	}
)

func extractTemplateParamRefs(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range reTemplateParam.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// ParseSQLSelectProjections extracts output-column -> upstream-source-column dependencies from
// the final top-level SELECT clause of a read-only SQL query (transformSql or pipeline SQL node).
func ParseSQLSelectProjections(sql string) map[string][]string {
	cleaned := stripSQLStringLiterals(sql)
	selectBody := extractFinalSelectList(cleaned)
	if selectBody == "" {
		return nil
	}
	parts := splitTopLevelCSV(selectBody)
	out := make(map[string][]string, len(parts))
	for _, raw := range parts {
		item := strings.TrimSpace(raw)
		if item == "" || item == "*" || strings.HasSuffix(item, ".*") {
			continue
		}
		expr := item
		alias := ""
		if m := reSQLAliasTail.FindStringSubmatch(item); len(m) == 3 {
			expr = strings.TrimSpace(m[1])
			alias = strings.ToLower(m[2])
		} else if !strings.ContainsAny(item, "()+-*/|") {
			if m := reSQLBareAliasEnd.FindStringSubmatch(item); len(m) == 3 && !sqlKeywords[strings.ToLower(m[2])] {
				expr = strings.TrimSpace(m[1])
				alias = strings.ToLower(m[2])
			}
		}
		refs := extractSQLColumnRefs(expr)
		if alias == "" && len(refs) == 1 {
			alias = strings.ToLower(refs[0])
		}
		if alias == "" {
			continue
		}
		if len(refs) == 0 {
			refs = []string{alias}
		}
		out[alias] = refs
	}
	return out
}

func stripSQLStringLiterals(s string) string {
	var b strings.Builder
	inSingle := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '\'' {
			if inSingle && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			inSingle = !inSingle
			b.WriteByte(' ')
			continue
		}
		if !inSingle {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func extractFinalSelectList(sql string) string {
	upper := strings.ToUpper(sql)
	depth := 0
	lastSelect := -1
	for i := 0; i < len(upper); i++ {
		switch upper[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && strings.HasPrefix(upper[i:], "SELECT") && isWordBoundary(upper, i, 6) {
				lastSelect = i + 6
			}
		}
	}
	if lastSelect < 0 {
		return ""
	}
	depth = 0
	for i := lastSelect; i < len(upper); i++ {
		switch upper[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && strings.HasPrefix(upper[i:], "FROM") && isWordBoundary(upper, i, 4) {
				return strings.TrimSpace(sql[lastSelect:i])
			}
		}
	}
	return strings.TrimSpace(sql[lastSelect:])
}

func isWordBoundary(s string, idx, length int) bool {
	if idx > 0 {
		prev := s[idx-1]
		if (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' {
			return false
		}
	}
	end := idx + length
	if end < len(s) {
		nxt := s[end]
		if (nxt >= 'A' && nxt <= 'Z') || (nxt >= '0' && nxt <= '9') || nxt == '_' {
			return false
		}
	}
	return true
}

func splitTopLevelCSV(s string) []string {
	var parts []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func extractSQLColumnRefs(expr string) []string {
	seen := map[string]bool{}
	var out []string
	// Handle table.col by keeping col, and skip function names followed immediately by '('.
	locs := reSQLIdentToken.FindAllStringIndex(expr, -1)
	for i, loc := range locs {
		tok := expr[loc[0]:loc[1]]
		low := strings.ToLower(tok)
		if sqlKeywords[low] {
			continue
		}
		// Skip type casts (::type)
		if loc[0] >= 2 && expr[loc[0]-2:loc[0]] == "::" {
			continue
		}
		// Skip function names followed by '('
		after := strings.TrimSpace(expr[loc[1]:])
		if strings.HasPrefix(after, "(") {
			continue
		}
		// Skip table/alias prefix before '.' (keep the column right after '.')
		if strings.HasPrefix(after, ".") && i+1 < len(locs) {
			continue
		}
		if !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	sort.Strings(out)
	return out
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
	case "eventSubscriptions":
		return "eventsub:" + parts[1]
	case "skillTypes":
		return "skill:" + parts[1]
	case "agentTypes":
		return "agent:" + parts[1]
	case "sharedProperties":
		return "shared_prop:" + parts[1]
	case "objectViews":
		return "view:" + parts[1]
	case "workshopApps":
		return "workshop:" + parts[1]
	case "writebackSinks":
		return "sink:" + parts[1]
	}
	return ""
}

func collectSpecFilterFields(filter map[string]any) []string {
	if len(filter) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if f, ok := x["field"].(string); ok && strings.TrimSpace(f) != "" {
				root := strings.Split(strings.TrimSpace(f), ".")[0]
				if !seen[root] {
					seen[root] = true
					out = append(out, root)
				}
			}
			for _, sub := range x {
				walk(sub)
			}
		case []any:
			for _, it := range x {
				walk(it)
			}
		}
	}
	walk(filter)
	sort.Strings(out)
	return out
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
				if lt.IsCrossOntology() {
					cur = lt.TargetOntology + "." + lt.To.ObjectType
				} else {
					cur = lt.To.ObjectType
				}
				matched = true
				break
			}
			if !lt.IsCrossOntology() && lt.To.ObjectType == cur && lt.To.APIName == hop {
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
