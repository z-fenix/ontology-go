package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// LineageResponse is returned by GET /api/v1/ontologies/{ont}/lineage.
type LineageResponse struct {
	Ontology    string             `json:"ontology"`
	Version     int64              `json:"version"`
	Scope       string             `json:"scope,omitempty"`       // static | full
	Granularity string             `json:"granularity,omitempty"` // asset | property
	Node        string             `json:"node,omitempty"`
	Direction   string             `json:"direction,omitempty"`
	Depth       int                `json:"depth,omitempty"`
	LayerCounts map[int]int        `json:"layerCounts,omitempty"`
	Nodes       []spec.LineageNode `json:"nodes"`
	Edges       []spec.LineageEdge `json:"edges"`
}

// ImpactRequest optionally specifies the comparison base, candidate draft files, or a focused field/node for blast-radius analysis.
type ImpactRequest struct {
	AgainstVersion *int64       `json:"againstVersion,omitempty"`
	TargetVersion  *int64       `json:"targetVersion,omitempty"`
	Branch         string       `json:"branch,omitempty"`
	Files          []SourceFile `json:"files,omitempty"`
	Node           string       `json:"node,omitempty"`
	Scope          string       `json:"scope,omitempty"`       // static | full
	Granularity    string       `json:"granularity,omitempty"` // asset | property
}

func normalizeLineageNodes(nodes []spec.LineageNode) ([]spec.LineageNode, map[int]int) {
	if nodes == nil {
		nodes = []spec.LineageNode{}
	}
	counts := map[int]int{}
	out := make([]spec.LineageNode, len(nodes))
	for i, n := range nodes {
		if n.Layer == 0 {
			n.Layer = spec.LineageLayerForKind(n.Kind)
		}
		out[i] = n
		counts[n.Layer]++
	}
	return out, counts
}

// GetLineage returns the full or node-filtered static lineage graph for a compiled ontology.
func (s *Service) GetLineage(ctx context.Context, ont *spec.CompiledOntology, nodeID, direction string, depth int) LineageResponse {
	return s.GetLineageWithGranularity(ctx, ont, nodeID, direction, depth, "property")
}

// GetLineageWithGranularity returns the static lineage graph projected to asset or property granularity.
func (s *Service) GetLineageWithGranularity(ctx context.Context, ont *spec.CompiledOntology, nodeID, direction string, depth int, granularity string) LineageResponse {
	g := ont.Lineage
	if g == nil {
		g = spec.BuildLineage(ont)
	}
	gran := normalizeGranularity(granularity)
	if gran == "asset" {
		g = g.ProjectGranularity("asset")
	}
	sub := g.Subgraph(nodeID, direction, depth)
	nodes, layerCounts := normalizeLineageNodes(sub.Nodes)
	if sub.Edges == nil {
		sub.Edges = []spec.LineageEdge{}
	}
	return LineageResponse{
		Ontology:    ont.APIName,
		Version:     ont.Version,
		Scope:       "static",
		Granularity: gran,
		Node:        nodeID,
		Direction:   direction,
		Depth:       depth,
		LayerCounts: layerCounts,
		Nodes:       nodes,
		Edges:       sub.Edges,
	}
}

// GetFullLineage merges the static compiled lineage with runtime database artifacts across all 7 architectural layers:
// 1. Connectors & Datasource Columns, 2. Pipelines & Pipeline Columns, 3. Iceberg Datasets & Dataset Columns,
// 4. Semantic Core (Objects/Interfaces/Links/SharedProperties/Properties/CodeRules), 5. Logic, Action Params/Writes & Automation,
// 6. Applications & Analytics (ObjectViews/Workshop/Widgets/Quiver Boards/Live Reports), 7. AI & Developer Ecosystem (AgentTypes/SDK Apps).
func (s *Service) GetFullLineage(ctx context.Context, ont *spec.CompiledOntology, nodeID, direction string, depth int) (LineageResponse, error) {
	return s.GetFullLineageWithGranularity(ctx, ont, nodeID, direction, depth, "property")
}

// GetFullLineageWithGranularity merges static + runtime 7-layer lineage and projects to asset or property granularity.
func (s *Service) GetFullLineageWithGranularity(ctx context.Context, ont *spec.CompiledOntology, nodeID, direction string, depth int, granularity string) (LineageResponse, error) {
	base := ont.Lineage
	if base == nil {
		base = spec.BuildLineage(ont)
	}
	merged, err := s.mergeDynamicSevenLayerLineage(ctx, ont, base)
	if err != nil {
		return LineageResponse{}, err
	}
	gran := normalizeGranularity(granularity)
	if gran == "asset" {
		merged = merged.ProjectGranularity("asset")
	}
	sub := merged.Subgraph(nodeID, direction, depth)
	nodes, layerCounts := normalizeLineageNodes(sub.Nodes)
	if sub.Edges == nil {
		sub.Edges = []spec.LineageEdge{}
	}
	return LineageResponse{
		Ontology:    ont.APIName,
		Version:     ont.Version,
		Scope:       "full",
		Granularity: gran,
		Node:        nodeID,
		Direction:   direction,
		Depth:       depth,
		LayerCounts: layerCounts,
		Nodes:       nodes,
		Edges:       sub.Edges,
	}, nil
}

func normalizeGranularity(g string) string {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case "asset":
		return "asset"
	default:
		return "property"
	}
}

func (s *Service) mergeDynamicSevenLayerLineage(ctx context.Context, ont *spec.CompiledOntology, base *spec.LineageGraph) (*spec.LineageGraph, error) {
	nodes := map[string]spec.LineageNode{}
	edgeSet := map[string]spec.LineageEdge{}

	addNode := func(n spec.LineageNode) {
		if n.Layer == 0 {
			n.Layer = spec.LineageLayerForKind(n.Kind)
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
			edgeSet[k] = spec.LineageEdge{From: from, To: to, Relation: rel}
		}
	}
	ensureConnector := func(name string) string {
		name = strings.TrimSpace(name)
		if name == "" {
			return ""
		}
		id := "conn:" + name
		addNode(spec.LineageNode{
			ID:       id,
			Kind:     spec.LineageNodeConnector,
			Layer:    1,
			Label:    name,
			Metadata: map[string]string{"connector": name},
		})
		return id
	}
	ensureDataset := func(name, label string, meta map[string]string) string {
		name = strings.TrimSpace(name)
		if name == "" {
			return ""
		}
		id := "dataset:" + name
		if existing, ok := nodes[id]; ok {
			if existing.Metadata == nil && len(meta) > 0 {
				existing.Metadata = meta
				nodes[id] = existing
			}
			return id
		}
		if strings.TrimSpace(label) == "" {
			label = name
		}
		addNode(spec.LineageNode{
			ID:       id,
			Kind:     spec.LineageNodeIcebergDataset,
			Layer:    3,
			Label:    label,
			Metadata: meta,
		})
		return id
	}
	ensureDatasetCol := func(dsName, col string) string {
		dsName = strings.TrimSpace(dsName)
		col = strings.TrimSpace(col)
		if dsName == "" || col == "" {
			return ""
		}
		dsID := ensureDataset(dsName, dsName, nil)
		id := "dscol:" + dsName + "." + col
		addNode(spec.LineageNode{
			ID:       id,
			Kind:     spec.LineageNodeDatasetColumn,
			Layer:    3,
			Label:    dsName + "." + col,
			Property: col,
			Metadata: map[string]string{"dataset": dsName, "column": col},
		})
		addEdge(dsID, id, "OWNS_DATASET_COLUMN")
		return id
	}
	ensureDatasourceCol := func(conn, table, col string) string {
		conn = strings.TrimSpace(conn)
		table = strings.TrimSpace(table)
		col = strings.TrimSpace(col)
		if col == "" {
			return ""
		}
		if table == "" {
			table = "source"
		}
		id := fmt.Sprintf("column:%s.%s.%s", conn, table, col)
		if conn != "" {
			connID := ensureConnector(conn)
			addEdge(connID, id, "PROVIDES_SOURCE")
		}
		addNode(spec.LineageNode{
			ID:       id,
			Kind:     spec.LineageNodeDatasourceColumn,
			Layer:    1,
			Label:    fmt.Sprintf("%s.%s.%s", conn, table, col),
			Property: col,
			Metadata: map[string]string{"connector": conn, "table": table, "column": col},
		})
		return id
	}
	ensurePipeCol := func(pipeName, nodeID, col string) string {
		pipeName = strings.TrimSpace(pipeName)
		nodeID = strings.TrimSpace(nodeID)
		col = strings.TrimSpace(col)
		if pipeName == "" || nodeID == "" || col == "" {
			return ""
		}
		id := fmt.Sprintf("pipecol:%s.%s.%s", pipeName, nodeID, col)
		addNode(spec.LineageNode{
			ID:       id,
			Kind:     spec.LineageNodePipelineColumn,
			Layer:    2,
			Label:    fmt.Sprintf("%s.%s.%s", pipeName, nodeID, col),
			Property: col,
			Metadata: map[string]string{"pipeline": pipeName, "nodeId": nodeID, "column": col},
		})
		addEdge("pipeline:"+pipeName, id, "OWNS_PIPELINE_COLUMN")
		return id
	}

	if base != nil {
		for _, n := range base.Nodes {
			addNode(n)
		}
		for _, e := range base.Edges {
			addEdge(e.From, e.To, e.Relation)
		}
	}

	if s == nil || s.store == nil || s.store.db == nil {
		return finalizeMergedLineage(nodes, edgeSet), nil
	}

	orgID := tenant.OrgFrom(ctx)
	branch := tenant.BranchFrom(ctx)
	if branch == "" {
		branch = MainBranch
	}

	runQuery := func(fn func(q DB) error) error {
		if pool, ok := s.store.db.(*pgxpool.Pool); ok {
			return tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
				return fn(tx)
			})
		}
		return fn(s.store.db)
	}

	datasetByTable := map[string]string{}

	err := runQuery(func(q DB) error {
		// Layer 3: Apache Iceberg Datasets (pipeline.dataset)
		dsRows, err := q.Query(ctx, `
SELECT name, display_name, catalog_namespace, table_name, default_branch, schema_evolution_policy, last_snapshot_id
FROM pipeline.dataset
WHERE org_id = $1 AND ontology = $2
ORDER BY name ASC`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		for dsRows.Next() {
			var name, displayName, ns, tbl, defBranch, schemaPol string
			var snapID int64
			if err := dsRows.Scan(&name, &displayName, &ns, &tbl, &defBranch, &schemaPol, &snapID); err != nil {
				dsRows.Close()
				return err
			}
			lbl := strings.TrimSpace(displayName)
			if lbl == "" {
				lbl = name
			}
			dsID := ensureDataset(name, lbl, map[string]string{
				"catalogNamespace":      ns,
				"tableName":             tbl,
				"defaultBranch":         defBranch,
				"schemaEvolutionPolicy": schemaPol,
				"lastSnapshotId":        strconv.FormatInt(snapID, 10),
			})
			datasetByTable[strings.ToLower(name)] = dsID
			if tbl != "" {
				datasetByTable[strings.ToLower(tbl)] = dsID
				if ns != "" {
					datasetByTable[strings.ToLower(ns+"."+tbl)] = dsID
				}
			}
		}
		if err := dsRows.Err(); err != nil {
			dsRows.Close()
			return err
		}
		dsRows.Close()

		// Link Iceberg datasets to ObjectTypes whose datasource table matches a registered dataset,
		// and add Ontology -> Iceberg TTL cold-archive edges (both asset- and column-level).
		for otName, ot := range ont.ObjectTypes {
			if ot == nil || ot.IsVirtual() {
				continue
			}
			for _, ds := range ot.EffectiveDatasources() {
				if dsID, ok := datasetByTable[strings.ToLower(ds.Table)]; ok {
					addEdge(dsID, "ot:"+otName, "DATASET_FEEDS_OBJECT_TYPE")
					dsName := strings.TrimPrefix(dsID, "dataset:")
					for _, propName := range ot.PropertyOrder {
						prop := ot.Properties[propName]
						if prop == nil || prop.IsDerived() || prop.Type.Base == spec.TVector {
							continue
						}
						if col, okCol := ds.ContributesProperty(ot, propName); okCol {
							if colID := ensureDatasetCol(dsName, col); colID != "" {
								addEdge(colID, "prop:"+otName+"."+propName, "DATASET_COLUMN_FEEDS_PROP")
							}
						}
					}
				}
			}
			if ot.Retention != nil && strings.TrimSpace(ot.Retention.ArchiveDataset) != "" {
				dsName := strings.TrimSpace(ot.Retention.ArchiveDataset)
				dsID := ensureDataset(dsName, dsName, nil)
				addEdge("ot:"+otName, dsID, "TTL_ARCHIVES_TO_DATASET")
				for _, propName := range ot.PropertyOrder {
					prop := ot.Properties[propName]
					if prop == nil || prop.IsDerived() || prop.Type.Base == spec.TVector {
						continue
					}
					if colID := ensureDatasetCol(dsName, propName); colID != "" {
						addEdge("prop:"+otName+"."+propName, colID, "TTL_ARCHIVES_PROP_TO_DATASET_COL")
					}
				}
			}
		}

		// Layer 2 (reverse): Ontology -> Iceberg Materialization jobs (oms.materialization_job)
		matRows, err := q.Query(ctx, `
SELECT id, object_type, dataset_name, mode, schedule_cron, status, last_snapshot_id
FROM oms.materialization_job
WHERE org_id = $1 AND ontology = $2
ORDER BY object_type ASC, dataset_name ASC`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		for matRows.Next() {
			var id, otName, dsName, mode, sched, status string
			var lastSnap int64
			if err := matRows.Scan(&id, &otName, &dsName, &mode, &sched, &status, &lastSnap); err != nil {
				matRows.Close()
				return err
			}
			matID := "mat:" + id
			meta := map[string]string{
				"objectType":     otName,
				"datasetName":    dsName,
				"mode":           mode,
				"status":         status,
				"lastSnapshotId": strconv.FormatInt(lastSnap, 10),
			}
			if sched != "" {
				meta["scheduleCron"] = sched
			}
			addNode(spec.LineageNode{
				ID:         matID,
				Kind:       spec.LineageNodeMaterialization,
				Layer:      2,
				Label:      otName + " -> " + dsName,
				ObjectType: otName,
				Metadata:   meta,
			})
			if ot := ont.ObjectTypes[otName]; ot != nil {
				addEdge("ot:"+otName, matID, "OBJECT_TYPE_MATERIALIZED_BY")
				if dsName != "" {
					for _, propName := range ot.PropertyOrder {
						prop := ot.Properties[propName]
						if prop == nil || prop.IsDerived() || prop.Type.Base == spec.TVector {
							continue
						}
						if colID := ensureDatasetCol(dsName, propName); colID != "" {
							addEdge("prop:"+otName+"."+propName, colID, "MATERIALIZES_PROP_TO_DATASET_COL")
						}
					}
				}
			}
			if dsID := ensureDataset(dsName, dsName, nil); dsID != "" {
				addEdge(matID, dsID, "MATERIALIZATION_WRITES_DATASET")
			}
		}
		if err := matRows.Err(); err != nil {
			matRows.Close()
			return err
		}
		matRows.Close()

		// Layer 2: Data Pipelines (pipeline.definition, branch-aware with fallback to main)
		pipeRows, err := q.Query(ctx, `
SELECT api_name, display_name, target_object_type, nodes, edges, triggers_json, schedule_cron, status, branch, deleted_in_branch
FROM pipeline.definition
WHERE org_id = $1 AND ontology = $2 AND branch IN ($3, 'main')
ORDER BY CASE WHEN branch = $3 THEN 0 ELSE 1 END, api_name ASC`, orgID, ont.APIName, branch)
		if err != nil {
			return err
		}
		seenPipe := map[string]bool{}
		for pipeRows.Next() {
			var apiName, displayName, targetOT, sched, status, pipeBranch string
			var nodesRaw, edgesRaw, triggersRaw []byte
			var deletedInBranch bool
			if err := pipeRows.Scan(&apiName, &displayName, &targetOT, &nodesRaw, &edgesRaw, &triggersRaw, &sched, &status, &pipeBranch, &deletedInBranch); err != nil {
				pipeRows.Close()
				return err
			}
			if seenPipe[apiName] {
				continue
			}
			seenPipe[apiName] = true
			if deletedInBranch {
				continue
			}
			pipeID := "pipeline:" + apiName
			lbl := strings.TrimSpace(displayName)
			if lbl == "" {
				lbl = apiName
			}
			meta := map[string]string{
				"status": status,
				"branch": pipeBranch,
			}
			if sched != "" {
				meta["scheduleCron"] = sched
			}
			if targetOT != "" {
				meta["targetObjectType"] = targetOT
			}
			addNode(spec.LineageNode{
				ID:       pipeID,
				Kind:     spec.LineageNodePipeline,
				Layer:    2,
				Label:    lbl,
				Metadata: meta,
			})
			if targetOT != "" && ont.ObjectTypes[targetOT] != nil {
				addEdge(pipeID, "ot:"+targetOT, "PIPELINE_MATERIALIZES_OBJECT_TYPE")
			}

			var pNodes []pipeline.PipelineNode
			if len(nodesRaw) > 0 {
				_ = json.Unmarshal(nodesRaw, &pNodes)
			}
			var pEdges []pipeline.PipelineEdge
			if len(edgesRaw) > 0 {
				_ = json.Unmarshal(edgesRaw, &pEdges)
			}
			for _, pn := range pNodes {
				switch pn.Kind {
				case pipeline.NodeSource:
					srcKind := strings.ToUpper(strings.TrimSpace(pn.Config.SourceKind))
					if pn.Config.ConnectorName != "" {
						connID := ensureConnector(pn.Config.ConnectorName)
						addEdge(connID, pipeID, "PIPELINE_SOURCE_CONNECTOR")
					}
					if srcKind == "ICEBERG_DATASET" || pn.Config.DatasetName != "" {
						if dsID := ensureDataset(pn.Config.DatasetName, pn.Config.DatasetName, nil); dsID != "" {
							addEdge(dsID, pipeID, "PIPELINE_READS_DATASET")
						}
					}
					if (srcKind == "OBJECT_TYPE" || pn.Config.ObjectType != "") && ont.ObjectTypes[pn.Config.ObjectType] != nil {
						addEdge("ot:"+pn.Config.ObjectType, pipeID, "PIPELINE_READS_OBJECT_TYPE")
					}
				case pipeline.NodeOutput:
					tgtKind := strings.ToUpper(strings.TrimSpace(pn.Config.TargetKind))
					if tgtKind == pipeline.TargetIcebergDataset || pn.Config.DatasetName != "" {
						if dsID := ensureDataset(pn.Config.DatasetName, pn.Config.DatasetName, nil); dsID != "" {
							addEdge(pipeID, dsID, "PIPELINE_WRITES_DATASET")
						}
					}
					if pn.Config.TargetObjectType != "" && ont.ObjectTypes[pn.Config.TargetObjectType] != nil {
						addEdge(pipeID, "ot:"+pn.Config.TargetObjectType, "PIPELINE_MATERIALIZES_OBJECT_TYPE")
					}
				}
			}
			var pTriggers pipeline.PipelineTriggers
			if len(triggersRaw) > 0 {
				_ = json.Unmarshal(triggersRaw, &pTriggers)
			}
			for _, up := range pTriggers.Upstreams {
				if !up.EffectiveEnabled() || strings.TrimSpace(up.Name) == "" {
					continue
				}
				switch strings.ToUpper(strings.TrimSpace(up.Kind)) {
				case pipeline.TriggerUpstreamIcebergDataset:
					if dsID := ensureDataset(up.Name, up.Name, nil); dsID != "" {
						addEdge(dsID, pipeID, "PIPELINE_TRIGGERED_BY_DATASET")
					}
				case pipeline.TriggerUpstreamObjectType:
					if ont.ObjectTypes[up.Name] != nil {
						addEdge("ot:"+up.Name, pipeID, "PIPELINE_TRIGGERED_BY_OBJECT_TYPE")
					}
				}
			}
			extractPipelineColumnLineage(apiName, pNodes, pEdges, ont, ensureDatasourceCol, ensurePipeCol, ensureDatasetCol, addEdge)
		}
		if err := pipeRows.Err(); err != nil {
			pipeRows.Close()
			return err
		}
		pipeRows.Close()

		// Layer 6: Persisted Quiver Analytics Boards (query.quiver_board)
		qbRows, err := q.Query(ctx, `
SELECT id, name, visibility, cards, created_by
FROM query.quiver_board
WHERE org_id = $1 AND ontology = $2
ORDER BY name ASC, id ASC`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		for qbRows.Next() {
			var id, name, visibility, createdBy string
			var cardsRaw []byte
			if err := qbRows.Scan(&id, &name, &visibility, &cardsRaw, &createdBy); err != nil {
				qbRows.Close()
				return err
			}
			var cards []map[string]any
			if len(cardsRaw) > 0 {
				_ = json.Unmarshal(cardsRaw, &cards)
			}
			qbID := "quiver:" + id
			addNode(spec.LineageNode{
				ID:    qbID,
				Kind:  spec.LineageNodeQuiverBoard,
				Layer: 6,
				Label: name,
				Metadata: map[string]string{
					"visibility": visibility,
					"createdBy":  createdBy,
					"cardCount":  fmt.Sprintf("%d", len(cards)),
				},
			})
			for _, card := range cards {
				extractQuiverCardLineage(card, ont, qbID, addEdge)
			}
		}
		if err := qbRows.Err(); err != nil {
			qbRows.Close()
			return err
		}
		qbRows.Close()

		// Layer 6b: Persisted Live Reports (query.live_report)
		lrRows, err := q.Query(ctx, `
SELECT id, title, visibility, sections_json, created_by
FROM query.live_report
WHERE org_id = $1 AND ontology = $2
ORDER BY title ASC, id ASC`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		for lrRows.Next() {
			var id, title, visibility, createdBy string
			var sectionsRaw []byte
			if err := lrRows.Scan(&id, &title, &visibility, &sectionsRaw, &createdBy); err != nil {
				lrRows.Close()
				return err
			}
			var sections []map[string]any
			if len(sectionsRaw) > 0 {
				_ = json.Unmarshal(sectionsRaw, &sections)
			}
			repID := "report:" + id
			addNode(spec.LineageNode{
				ID:    repID,
				Kind:  spec.LineageNodeLiveReport,
				Layer: 6,
				Label: title,
				Metadata: map[string]string{
					"visibility":   visibility,
					"createdBy":    createdBy,
					"sectionCount": fmt.Sprintf("%d", len(sections)),
				},
			})
			for _, sec := range sections {
				extractLiveReportSectionLineage(sec, ont, repID, addEdge)
			}
		}
		if err := lrRows.Err(); err != nil {
			lrRows.Close()
			return err
		}
		lrRows.Close()

		// Layer 7: Scoped Developer SDK Applications (oms.sdk_application)
		appRows, err := q.Query(ctx, `
SELECT id, api_name, display_name, oauth_client_id, object_types, interfaces, link_types, action_types, function_types
FROM oms.sdk_application
WHERE org_id = $1 AND ontology = $2
ORDER BY api_name ASC`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		for appRows.Next() {
			var id, apiName, displayName, clientID string
			var objTypes, ifaces, linkTypes, actTypes, fnTypes []string
			if err := appRows.Scan(&id, &apiName, &displayName, &clientID, &objTypes, &ifaces, &linkTypes, &actTypes, &fnTypes); err != nil {
				appRows.Close()
				return err
			}
			appID := "sdk_app:" + apiName
			lbl := strings.TrimSpace(displayName)
			if lbl == "" {
				lbl = apiName
			}
			meta := map[string]string{"appId": id}
			if clientID != "" {
				meta["oauthClientId"] = clientID
			}
			addNode(spec.LineageNode{
				ID:       appID,
				Kind:     spec.LineageNodeSDKApplication,
				Layer:    7,
				Label:    lbl,
				Metadata: meta,
			})
			for _, otName := range objTypes {
				if ot := ont.ObjectTypes[otName]; ot != nil {
					addEdge("ot:"+otName, appID, "SDK_CONSUMES_OBJECT_TYPE")
					for _, pn := range ot.PropertyOrder {
						addEdge("prop:"+otName+"."+pn, appID, "SDK_EXPOSES_PROP")
					}
				}
			}
			for _, iface := range ifaces {
				if ont.InterfaceTypes[iface] != nil {
					addEdge("iface:"+iface, appID, "SDK_CONSUMES_INTERFACE")
				}
			}
			for _, lt := range linkTypes {
				if ont.LinkTypes[lt] != nil {
					addEdge("link:"+lt, appID, "SDK_CONSUMES_LINK")
				}
			}
			for _, act := range actTypes {
				if at := ont.ActionTypes[act]; at != nil {
					addEdge("action:"+act, appID, "SDK_INVOKES_ACTION")
					for _, pn := range at.ParamOrder {
						addEdge("actionParam:"+act+"."+pn, appID, "SDK_BINDS_ACTION_PARAM")
					}
				}
			}
			for _, fn := range fnTypes {
				if ont.FunctionTypes[fn] != nil {
					addEdge("fn:"+fn, appID, "SDK_INVOKES_FUNCTION")
				}
			}
		}
		if err := appRows.Err(); err != nil {
			appRows.Close()
			return err
		}
		appRows.Close()

		// Cross-Ontology Federation 2.0 downstream consumers (oms.ontology_import_ref):
		// wires reverse links, cross-ontology derived properties, and federated interface implementers
		// so provider lineage & POST /diff/impact capture cross-ontology blast radius.
		var hasImportRef bool
		if err := q.QueryRow(ctx, `SELECT to_regclass('oms.ontology_import_ref') IS NOT NULL`).Scan(&hasImportRef); err == nil && hasImportRef {
			fedRows, err := q.Query(ctx, `
SELECT consumer_ontology, consumer_version, alias, referenced_assets
FROM oms.ontology_import_ref
WHERE org_id = $1 AND provider_ontology = $2
ORDER BY consumer_ontology ASC`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			for fedRows.Next() {
				var consumerOnt, alias string
				var consumerVer int64
				var refRaw []byte
				if err := fedRows.Scan(&consumerOnt, &consumerVer, &alias, &refRaw); err != nil {
					fedRows.Close()
					return err
				}
				var ref ReferencedExportAssets
				if len(refRaw) > 0 {
					_ = json.Unmarshal(refRaw, &ref)
				}
				ensureFedOT := func(otName string) string {
					key := consumerOnt + "." + otName
					id := "ot:" + key
					addNode(spec.LineageNode{
						ID:         id,
						Kind:       spec.LineageNodeObjectType,
						Layer:      4,
						Label:      key,
						ObjectType: key,
						Metadata: map[string]string{
							"federatedOntology": consumerOnt,
							"consumerVersion":   strconv.FormatInt(consumerVer, 10),
							"alias":             alias,
						},
					})
					return id
				}
				for _, rl := range ref.ReverseLinks {
					if ont.ObjectTypes[rl.ProviderObjectType] == nil {
						continue
					}
					cOTID := ensureFedOT(rl.ConsumerObjectType)
					rlID := "link:" + consumerOnt + "." + rl.LinkType
					addNode(spec.LineageNode{
						ID:    rlID,
						Kind:  spec.LineageNodeLinkType,
						Layer: 4,
						Label: consumerOnt + "." + rl.LinkType,
						Metadata: map[string]string{
							"federatedOntology": consumerOnt,
							"reverseNavName":    rl.ReverseNavName,
							"consumerNavName":   rl.ConsumerNavName,
							"cardinality":       string(rl.Cardinality),
						},
					})
					addEdge("ot:"+rl.ProviderObjectType, rlID, "FEDERATED_REVERSE_LINK")
					addEdge(rlID, cOTID, "CONSUMED_BY_FEDERATED_OBJECT")
				}
				for _, dd := range ref.DerivedDependencies {
					if ot := ont.ObjectTypes[dd.TargetType]; ot == nil || ot.Properties[dd.TargetField] == nil {
						continue
					}
					cOTID := ensureFedOT(dd.LocalType)
					cPropID := "prop:" + consumerOnt + "." + dd.LocalType + "." + dd.LocalProperty
					addNode(spec.LineageNode{
						ID:         cPropID,
						Kind:       spec.LineageNodeProperty,
						Layer:      4,
						Label:      consumerOnt + "." + dd.LocalType + "." + dd.LocalProperty,
						ObjectType: consumerOnt + "." + dd.LocalType,
						Property:   dd.LocalProperty,
						Metadata: map[string]string{
							"federatedOntology": consumerOnt,
							"linkName":          dd.LinkName,
							"derived":           "true",
						},
					})
					addEdge(cOTID, cPropID, "OWNS_PROPERTY")
					addEdge("prop:"+dd.TargetType+"."+dd.TargetField, cPropID, "FEDERATED_DERIVED_CONSUMER")
				}
				for ifaceName, consumerOTs := range ref.InterfaceImplementations {
					if ont.InterfaceTypes[ifaceName] == nil {
						continue
					}
					for _, cot := range consumerOTs {
						cOTID := ensureFedOT(cot)
						addEdge("iface:"+ifaceName, cOTID, "FEDERATED_INTERFACE_CONSUMER")
					}
				}
			}
			if err := fedRows.Err(); err != nil {
				fedRows.Close()
				return err
			}
			fedRows.Close()
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return finalizeMergedLineage(nodes, edgeSet), nil
}

func extractPipelineColumnLineage(
	pipeName string,
	pNodes []pipeline.PipelineNode,
	pEdges []pipeline.PipelineEdge,
	ont *spec.CompiledOntology,
	ensureDatasourceCol func(conn, table, col string) string,
	ensurePipeCol func(pipeName, nodeID, col string) string,
	ensureDatasetCol func(dsName, col string) string,
	addEdge func(from, to, rel string),
) {
	if len(pNodes) == 0 {
		return
	}
	nodeByID := make(map[string]pipeline.PipelineNode, len(pNodes))
	inEdges := make(map[string][]string, len(pNodes))
	outEdges := make(map[string][]string, len(pNodes))
	indeg := make(map[string]int, len(pNodes))
	for _, n := range pNodes {
		nodeByID[n.ID] = n
		indeg[n.ID] = 0
	}
	for _, e := range pEdges {
		if _, okS := nodeByID[e.Source]; !okS {
			continue
		}
		if _, okT := nodeByID[e.Target]; !okT {
			continue
		}
		outEdges[e.Source] = append(outEdges[e.Source], e.Target)
		inEdges[e.Target] = append(inEdges[e.Target], e.Source)
		indeg[e.Target]++
	}

	// Collect any column names explicitly referenced downstream so source nodes without explicit
	// config.columns still emit accurate column-level lineages.
	inferredCols := map[string]bool{}
	for _, n := range pNodes {
		for _, c := range n.Config.Columns {
			if strings.TrimSpace(c) != "" {
				inferredCols[strings.TrimSpace(c)] = true
			}
		}
		if f := strings.TrimSpace(n.Config.Field); f != "" {
			inferredCols[f] = true
		}
		for _, ex := range n.Config.Expressions {
			if lf := strings.TrimSpace(ex.LeftField); lf != "" {
				inferredCols[lf] = true
			}
			if rf := strings.TrimSpace(ex.RightField); rf != "" {
				inferredCols[rf] = true
			}
		}
		for _, col := range n.Config.ColumnMapping {
			if strings.TrimSpace(col) != "" {
				inferredCols[strings.TrimSpace(col)] = true
			}
		}
		for srcCol := range n.Config.ColumnMapping {
			if strings.TrimSpace(srcCol) != "" {
				inferredCols[strings.TrimSpace(srcCol)] = true
			}
		}
		if pk := strings.TrimSpace(n.Config.PKField); pk != "" {
			inferredCols[pk] = true
		}
	}

	// Kahn topological order (fallback to slice order on any disconnected nodes).
	var order []string
	var ready []string
	for _, n := range pNodes {
		if indeg[n.ID] == 0 {
			ready = append(ready, n.ID)
		}
	}
	sort.Strings(ready)
	seen := map[string]bool{}
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		order = append(order, cur)
		seen[cur] = true
		for _, nxt := range outEdges[cur] {
			indeg[nxt]--
			if indeg[nxt] == 0 {
				ready = append(ready, nxt)
				sort.Strings(ready)
			}
		}
	}
	for _, n := range pNodes {
		if !seen[n.ID] {
			order = append(order, n.ID)
		}
	}

	// nodeCols[nodeID][colName] = lineageNodeID
	nodeCols := make(map[string]map[string]string, len(pNodes))

	for _, nid := range order {
		n := nodeByID[nid]
		cols := map[string]string{}
		parents := inEdges[nid]

		switch n.Kind {
		case pipeline.NodeSource:
			srcCols := append([]string(nil), n.Config.Columns...)
			srcKind := strings.ToUpper(strings.TrimSpace(n.Config.SourceKind))
			if len(srcCols) == 0 && (srcKind == "OBJECT_TYPE" || n.Config.ObjectType != "") {
				if ot := ont.ObjectTypes[n.Config.ObjectType]; ot != nil {
					srcCols = append(srcCols, ot.PropertyOrder...)
				}
			}
			if len(srcCols) == 0 {
				for c := range inferredCols {
					srcCols = append(srcCols, c)
				}
				sort.Strings(srcCols)
			}
			table := strings.TrimSpace(n.Config.ResourcePath)
			if table == "" {
				table = strings.TrimSpace(n.Config.TableName)
			}
			for _, col := range srcCols {
				col = strings.TrimSpace(col)
				if col == "" {
					continue
				}
				pcID := ensurePipeCol(pipeName, nid, col)
				cols[col] = pcID
				switch {
				case srcKind == "ICEBERG_DATASET" || n.Config.DatasetName != "":
					if dsColID := ensureDatasetCol(n.Config.DatasetName, col); dsColID != "" {
						addEdge(dsColID, pcID, "PIPELINE_READS_DATASET_COLUMN")
					}
				case (srcKind == "OBJECT_TYPE" || n.Config.ObjectType != "") && ont.ObjectTypes[n.Config.ObjectType] != nil:
					if ont.ObjectTypes[n.Config.ObjectType].Properties[col] != nil {
						addEdge("prop:"+n.Config.ObjectType+"."+col, pcID, "PIPELINE_READS_PROPERTY")
					}
				case n.Config.ConnectorName != "" || table != "":
					if colID := ensureDatasourceCol(n.Config.ConnectorName, table, col); colID != "" {
						addEdge(colID, pcID, "SOURCE_READS_COLUMN")
					}
				}
			}

		case pipeline.NodeFilter, pipeline.NodeExpectations, pipeline.NodeUnion, pipeline.NodePython:
			for _, pid := range parents {
				for c, upID := range nodeCols[pid] {
					pcID := ensurePipeCol(pipeName, nid, c)
					cols[c] = pcID
					addEdge(upID, pcID, "PROPAGATES_COLUMN")
				}
			}
			if n.Kind == pipeline.NodeFilter && strings.TrimSpace(n.Config.Field) != "" {
				f := strings.TrimSpace(n.Config.Field)
				pcID := ensurePipeCol(pipeName, nid, f)
				cols[f] = pcID
				for _, pid := range parents {
					if upID := nodeCols[pid][f]; upID != "" {
						addEdge(upID, pcID, "FILTERS_COLUMN")
					}
				}
			}
			if n.Kind == pipeline.NodeExpectations {
				for _, rule := range n.Config.Rules {
					if f := strings.TrimSpace(rule.Field); f != "" {
						pcID := ensurePipeCol(pipeName, nid, f)
						cols[f] = pcID
						for _, pid := range parents {
							if upID := nodeCols[pid][f]; upID != "" {
								addEdge(upID, pcID, "VALIDATES_COLUMN")
							}
						}
					}
				}
			}

		case pipeline.NodeDerive:
			for _, pid := range parents {
				for c, upID := range nodeCols[pid] {
					pcID := ensurePipeCol(pipeName, nid, c)
					cols[c] = pcID
					addEdge(upID, pcID, "PROPAGATES_COLUMN")
				}
			}
			for _, ex := range n.Config.Expressions {
				outCol := strings.TrimSpace(ex.OutputField)
				if outCol == "" {
					continue
				}
				pcID := ensurePipeCol(pipeName, nid, outCol)
				cols[outCol] = pcID
				rel := "DERIVES_COLUMN"
				if strings.EqualFold(ex.Op, "RENAME") {
					rel = "RENAMES_COLUMN"
				}
				for _, ref := range []string{strings.TrimSpace(ex.LeftField), strings.TrimSpace(ex.RightField)} {
					if ref == "" {
						continue
					}
					for _, pid := range parents {
						if upID := nodeCols[pid][ref]; upID != "" {
							addEdge(upID, pcID, rel)
						}
					}
				}
			}

		case pipeline.NodeJoin:
			for _, pid := range parents {
				isRight := pid == n.Config.RightNodeID
				for c, upID := range nodeCols[pid] {
					outCol := c
					if isRight && n.Config.RightPrefix != "" {
						outCol = n.Config.RightPrefix + c
					}
					pcID := ensurePipeCol(pipeName, nid, outCol)
					cols[outCol] = pcID
					rel := "JOINS_COLUMN"
					if (!isRight && c == n.Config.LeftKey) || (isRight && c == n.Config.RightKey) {
						rel = "JOINS_ON_KEY"
					}
					addEdge(upID, pcID, rel)
				}
			}

		case pipeline.NodeSQL:
			projs := spec.ParseSQLSelectProjections(n.Config.SQL)
			if len(projs) == 0 {
				for _, pid := range parents {
					for c, upID := range nodeCols[pid] {
						pcID := ensurePipeCol(pipeName, nid, c)
						cols[c] = pcID
						addEdge(upID, pcID, "SQL_PROJECTS_COLUMN")
					}
				}
			} else {
				for outCol, srcRefs := range projs {
					pcID := ensurePipeCol(pipeName, nid, outCol)
					cols[outCol] = pcID
					for _, ref := range srcRefs {
						for _, pid := range parents {
							if upID := lookupColCaseInsensitive(nodeCols[pid], ref); upID != "" {
								addEdge(upID, pcID, "SQL_PROJECTS_COLUMN")
							}
						}
					}
				}
			}

		case pipeline.NodeAIPLogic:
			for _, pid := range parents {
				for c, upID := range nodeCols[pid] {
					pcID := ensurePipeCol(pipeName, nid, c)
					cols[c] = pcID
					addEdge(upID, pcID, "PROPAGATES_COLUMN")
				}
			}
			for _, targetCol := range n.Config.OutputColumns {
				targetCol = strings.TrimSpace(targetCol)
				if targetCol == "" {
					continue
				}
				pcID := ensurePipeCol(pipeName, nid, targetCol)
				cols[targetCol] = pcID
				if n.Config.LogicFunction != "" {
					addEdge("fn:"+n.Config.LogicFunction, pcID, "AIP_LOGIC_PRODUCES_COLUMN")
				}
				for _, inCol := range n.Config.InputMapping {
					for _, pid := range parents {
						if upID := lookupColCaseInsensitive(nodeCols[pid], inCol); upID != "" {
							addEdge(upID, pcID, "AIP_LOGIC_DERIVES_COLUMN")
						}
					}
				}
			}

		case pipeline.NodeOutput:
			// Gather upstream columns from parents (or fallback to any earlier node when edges were omitted).
			upstream := map[string]string{}
			for _, pid := range parents {
				for c, upID := range nodeCols[pid] {
					upstream[c] = upID
				}
			}
			if len(upstream) == 0 {
				for _, otherCols := range nodeCols {
					for c, upID := range otherCols {
						if _, exists := upstream[c]; !exists {
							upstream[c] = upID
						}
					}
				}
			}
			tgtKind := strings.ToUpper(strings.TrimSpace(n.Config.TargetKind))
			if tgtKind == pipeline.TargetIcebergDataset || n.Config.DatasetName != "" {
				dsName := strings.TrimSpace(n.Config.DatasetName)
				if len(n.Config.ColumnMapping) > 0 {
					for srcCol, dstCol := range n.Config.ColumnMapping {
						pcID := ensurePipeCol(pipeName, nid, dstCol)
						cols[dstCol] = pcID
						if upID := lookupColCaseInsensitive(upstream, srcCol); upID != "" {
							addEdge(upID, pcID, "MAPS_OUTPUT_COLUMN")
						}
						if dsColID := ensureDatasetCol(dsName, dstCol); dsColID != "" {
							addEdge(pcID, dsColID, "WRITES_DATASET_COLUMN")
						}
					}
				} else {
					for col, upID := range upstream {
						pcID := ensurePipeCol(pipeName, nid, col)
						cols[col] = pcID
						addEdge(upID, pcID, "MAPS_OUTPUT_COLUMN")
						if dsColID := ensureDatasetCol(dsName, col); dsColID != "" {
							addEdge(pcID, dsColID, "WRITES_DATASET_COLUMN")
						}
					}
				}
			}
			if ot := ont.ObjectTypes[n.Config.TargetObjectType]; ot != nil {
				mappedProps := map[string]bool{}
				for srcCol, tgtProp := range n.Config.ColumnMapping {
					if ot.Properties[tgtProp] == nil {
						continue
					}
					mappedProps[tgtProp] = true
					pcID := ensurePipeCol(pipeName, nid, srcCol)
					cols[srcCol] = pcID
					if upID := lookupColCaseInsensitive(upstream, srcCol); upID != "" && upID != pcID {
						addEdge(upID, pcID, "MAPS_OUTPUT_COLUMN")
					}
					addEdge(pcID, "prop:"+ot.APIName+"."+tgtProp, "MATERIALIZES_TO_PROPERTY")
				}
				if pk := strings.TrimSpace(n.Config.PKField); pk != "" && !mappedProps[ot.PrimaryKey] {
					pcID := ensurePipeCol(pipeName, nid, pk)
					cols[pk] = pcID
					if upID := lookupColCaseInsensitive(upstream, pk); upID != "" && upID != pcID {
						addEdge(upID, pcID, "MAPS_OUTPUT_COLUMN")
					}
					addEdge(pcID, "prop:"+ot.APIName+"."+ot.PrimaryKey, "MATERIALIZES_TO_PROPERTY")
				}
				for col, upID := range upstream {
					if ot.Properties[col] != nil && !mappedProps[col] {
						pcID := ensurePipeCol(pipeName, nid, col)
						cols[col] = pcID
						if upID != pcID {
							addEdge(upID, pcID, "MAPS_OUTPUT_COLUMN")
						}
						addEdge(pcID, "prop:"+ot.APIName+"."+col, "MATERIALIZES_TO_PROPERTY")
					}
				}
			}
		}
		nodeCols[nid] = cols
	}
}

func lookupColCaseInsensitive(cols map[string]string, name string) string {
	if id, ok := cols[name]; ok {
		return id
	}
	for k, v := range cols {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func extractQuiverCardLineage(card map[string]any, ont *spec.CompiledOntology, qbID string, addEdge func(from, to, rel string)) {
	var visit func(m map[string]any, activeOT string)
	visit = func(m map[string]any, activeOT string) {
		curOT := activeOT
		for _, k := range []string{"objectType", "sourceObjectType", "targetObjectType"} {
			if otName, ok := m[k].(string); ok && ont.ObjectTypes[otName] != nil {
				addEdge("ot:"+otName, qbID, "QUIVER_ANALYZES_OBJECT_TYPE")
				if curOT == "" || k == "objectType" {
					curOT = otName
				}
			}
		}
		if ltName, ok := m["linkType"].(string); ok && ont.LinkTypes[ltName] != nil {
			addEdge("link:"+ltName, qbID, "QUIVER_TRAVERSES_LINK")
		}
		if curOT != "" {
			if ot := ont.ObjectTypes[curOT]; ot != nil {
				addProp := func(field string) {
					field = strings.TrimSpace(field)
					if field != "" && ot.Properties[field] != nil {
						addEdge("prop:"+curOT+"."+field, qbID, "QUIVER_ANALYZES_PROP")
					}
				}
				for _, fk := range []string{"property", "field", "groupBy", "metricField", "xField", "yField", "valueField", "seriesProperty", "timeProperty", "sortBy"} {
					if fv, ok := m[fk].(string); ok {
						addProp(fv)
					}
				}
				for _, lk := range []string{"columns", "fields", "properties"} {
					if arr, ok := m[lk].([]any); ok {
						for _, item := range arr {
							if s, ok := item.(string); ok {
								addProp(s)
							}
						}
					}
				}
				if w, ok := m["where"].(map[string]any); ok {
					for _, wf := range collectWhereFields(w) {
						addProp(wf)
					}
				}
			}
		}
		if nested, ok := m["config"].(map[string]any); ok {
			visit(nested, curOT)
		}
		if nested, ok := m["query"].(map[string]any); ok {
			visit(nested, curOT)
		}
	}
	visit(card, "")
}

func extractLiveReportSectionLineage(sec map[string]any, ont *spec.CompiledOntology, repID string, addEdge func(from, to, rel string)) {
	if qbID, ok := sec["quiverBoardId"].(string); ok && strings.TrimSpace(qbID) != "" {
		addEdge("quiver_board:"+strings.TrimSpace(qbID), repID, "REPORT_EMBEDS_QUIVER_BOARD")
	}
	otName, _ := sec["objectType"].(string)
	ot := ont.ObjectTypes[otName]
	if ot == nil {
		return
	}
	addEdge("ot:"+otName, repID, "REPORT_QUERIES_OBJECT_TYPE")
	addProp := func(field string) {
		field = strings.TrimSpace(field)
		if field != "" && ot.Properties[field] != nil {
			addEdge("prop:"+otName+"."+field, repID, "REPORT_DISPLAYS_PROP")
		}
	}
	for _, fk := range []string{"field", "groupBy", "geoProperty", "stateProperty"} {
		if fv, ok := sec[fk].(string); ok {
			addProp(fv)
		}
	}
	if cols, ok := sec["columns"].([]any); ok {
		for _, item := range cols {
			if s, ok := item.(string); ok {
				addProp(s)
			}
		}
	}
	if w, ok := sec["where"].(map[string]any); ok {
		for _, wf := range collectWhereFields(w) {
			addProp(wf)
		}
	}
}

func collectWhereFields(w map[string]any) []string {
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
	walk(w)
	sort.Strings(out)
	return out
}

func finalizeMergedLineage(nodes map[string]spec.LineageNode, edgeSet map[string]spec.LineageEdge) *spec.LineageGraph {
	nodeIDs := make([]string, 0, len(nodes))
	for id := range nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Strings(nodeIDs)

	edgeKeys := make([]string, 0, len(edgeSet))
	for k := range edgeSet {
		edgeKeys = append(edgeKeys, k)
	}
	sort.Strings(edgeKeys)

	out := &spec.LineageGraph{
		Nodes: make([]spec.LineageNode, 0, len(nodeIDs)),
		Edges: make([]spec.LineageEdge, 0, len(edgeKeys)),
	}
	for _, id := range nodeIDs {
		out.Nodes = append(out.Nodes, nodes[id])
	}
	for _, k := range edgeKeys {
		out.Edges = append(out.Edges, edgeSet[k])
	}
	return out
}

// AnalyzeImpact compares baseOnt against candidateOnt (which may be a published version, a branch head,
// or newly supplied draft YAML files) and returns the downstream blast radius report.
func (s *Service) AnalyzeImpact(ctx context.Context, ontology string, baseVer int64, req ImpactRequest) (*spec.ImpactReport, error) {
	var baseOnt *spec.CompiledOntology
	var err error
	if req.AgainstVersion != nil && *req.AgainstVersion > 0 {
		baseOnt, err = s.store.GetCompiled(ctx, ontology, *req.AgainstVersion)
		if err != nil {
			return nil, err
		}
		if baseOnt == nil {
			return nil, apperr.NotFound("base version %d not found", *req.AgainstVersion)
		}
	} else if baseVer > 0 {
		baseOnt, err = s.store.GetCompiled(ctx, ontology, baseVer)
		if err != nil {
			return nil, err
		}
		if baseOnt == nil {
			return nil, apperr.NotFound("version %d not found", baseVer)
		}
	} else {
		baseOnt, err = s.store.GetActiveCompiled(ctx, ontology)
		if err != nil {
			return nil, err
		}
	}

	var targetOnt *spec.CompiledOntology
	switch {
	case len(req.Files) > 0:
		compiled, diags := s.compileFilesForOrg(ctx, req.Files)
		if diags.HasErrors(false) {
			return nil, apperr.BadRequest("VALIDATION_FAILED", "candidate ontology failed validation").
				WithDetails(map[string]any{"diagnostics": diags})
		}
		targetOnt = compiled
	case req.Branch != "":
		b, berr := s.store.GetBranch(ctx, ontology, req.Branch)
		if berr != nil {
			return nil, berr
		}
		if b == nil {
			return nil, apperr.NotFound("branch %q not found", req.Branch)
		}
		targetOnt, err = s.branchCompiled(ctx, ontology, req.Branch, b.HeadVersion)
		if err != nil {
			return nil, err
		}
	case req.TargetVersion != nil && *req.TargetVersion > 0:
		targetOnt, err = s.store.GetCompiled(ctx, ontology, *req.TargetVersion)
		if err != nil {
			return nil, err
		}
		if targetOnt == nil {
			return nil, apperr.NotFound("target version %d not found", *req.TargetVersion)
		}
	default:
		// Comparing version V against V-1 when invoked on /versions/{v}/impact with an empty body.
		if baseVer > 1 {
			prev, perr := s.store.GetCompiled(ctx, ontology, baseVer-1)
			if perr != nil {
				return nil, perr
			}
			if prev != nil {
				targetOnt = baseOnt
				baseOnt = prev
			} else {
				targetOnt = baseOnt
			}
		} else {
			targetOnt = baseOnt
		}
	}

	var graph *spec.LineageGraph
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" && s != nil && s.store != nil && s.store.db != nil {
		scope = "full"
	}
	if scope == "full" {
		base := baseOnt.Lineage
		if base == nil {
			base = spec.BuildLineage(baseOnt)
		}
		merged, merr := s.mergeDynamicSevenLayerLineage(ctx, baseOnt, base)
		if merr != nil {
			return nil, merr
		}
		graph = merged
	}
	rep := spec.AnalyzeImpactOnGraph(baseOnt, targetOnt, graph, req.Node, req.Granularity)
	return &rep, nil
}

func (h *Handler) getLineage(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	nodeID := r.URL.Query().Get("node")
	direction := r.URL.Query().Get("direction")
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope != "" && scope != "static" && scope != "full" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "scope must be 'static' or 'full'"))
		return
	}
	granularity := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("granularity")))
	if granularity != "" && granularity != "asset" && granularity != "property" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "granularity must be 'asset' or 'property'"))
		return
	}
	depth := 0
	if ds := r.URL.Query().Get("depth"); ds != "" {
		d, perr := strconv.Atoi(ds)
		if perr != nil || d < 1 || d > 20 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "depth must be between 1 and 20"))
			return
		}
		depth = d
	}
	var res LineageResponse
	if scope == "full" {
		res, err = h.svc.GetFullLineageWithGranularity(r.Context(), c, nodeID, direction, depth, granularity)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	} else {
		res = h.svc.GetLineageWithGranularity(r.Context(), c, nodeID, direction, depth, granularity)
	}
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) versionImpact(w http.ResponseWriter, r *http.Request) {
	v, err := parseVersion(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req ImpactRequest
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	rep, err := h.svc.AnalyzeImpact(r.Context(), chi.URLParam(r, "ont"), v, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) diffImpact(w http.ResponseWriter, r *http.Request) {
	var req ImpactRequest
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	rep, err := h.svc.AnalyzeImpact(r.Context(), chi.URLParam(r, "ont"), 0, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) branchImpact(w http.ResponseWriter, r *http.Request) {
	rep, err := h.svc.AnalyzeImpact(r.Context(), chi.URLParam(r, "ont"), 0, ImpactRequest{
		Branch: branchParam(r),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}
