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
	Scope       string             `json:"scope,omitempty"` // static | full
	Node        string             `json:"node,omitempty"`
	Direction   string             `json:"direction,omitempty"`
	Depth       int                `json:"depth,omitempty"`
	LayerCounts map[int]int        `json:"layerCounts,omitempty"`
	Nodes       []spec.LineageNode `json:"nodes"`
	Edges       []spec.LineageEdge `json:"edges"`
}

// ImpactRequest optionally specifies the comparison base or candidate draft files for blast-radius analysis.
type ImpactRequest struct {
	AgainstVersion *int64       `json:"againstVersion,omitempty"`
	TargetVersion  *int64       `json:"targetVersion,omitempty"`
	Branch         string       `json:"branch,omitempty"`
	Files          []SourceFile `json:"files,omitempty"`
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
	g := ont.Lineage
	if g == nil {
		g = spec.BuildLineage(ont)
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
		Node:        nodeID,
		Direction:   direction,
		Depth:       depth,
		LayerCounts: layerCounts,
		Nodes:       nodes,
		Edges:       sub.Edges,
	}
}

// GetFullLineage merges the static compiled lineage with runtime database artifacts across all 7 architectural layers:
// 1. Connectors & Datasource Columns, 2. Pipelines (pipeline.definition), 3. Iceberg Datasets (pipeline.dataset),
// 4. Semantic Core (Objects/Interfaces/Links/Properties/CodeRules), 5. Logic & Automation,
// 6. Applications & Analytics (ObjectViews/Workshop/Quiver Boards), 7. AI & Developer Ecosystem (AgentTypes/SDK Apps).
func (s *Service) GetFullLineage(ctx context.Context, ont *spec.CompiledOntology, nodeID, direction string, depth int) (LineageResponse, error) {
	base := ont.Lineage
	if base == nil {
		base = spec.BuildLineage(ont)
	}
	merged, err := s.mergeDynamicSevenLayerLineage(ctx, ont, base)
	if err != nil {
		return LineageResponse{}, err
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
		Node:        nodeID,
		Direction:   direction,
		Depth:       depth,
		LayerCounts: layerCounts,
		Nodes:       nodes,
		Edges:       sub.Edges,
	}, nil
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
		// and add Ontology -> Iceberg TTL cold-archive edges when declarative retention is configured.
		for otName, ot := range ont.ObjectTypes {
			if ot == nil || ot.IsVirtual() {
				continue
			}
			for _, ds := range ot.EffectiveDatasources() {
				if dsID, ok := datasetByTable[strings.ToLower(ds.Table)]; ok {
					addEdge(dsID, "ot:"+otName, "DATASET_FEEDS_OBJECT_TYPE")
				}
			}
			if ot.Retention != nil && strings.TrimSpace(ot.Retention.ArchiveDataset) != "" {
				dsID := ensureDataset(ot.Retention.ArchiveDataset, ot.Retention.ArchiveDataset, nil)
				addEdge("ot:"+otName, dsID, "TTL_ARCHIVES_TO_DATASET")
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
			if ont.ObjectTypes[otName] != nil {
				addEdge("ot:"+otName, matID, "OBJECT_TYPE_MATERIALIZED_BY")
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
SELECT api_name, display_name, target_object_type, nodes, schedule_cron, status, branch, deleted_in_branch
FROM pipeline.definition
WHERE org_id = $1 AND ontology = $2 AND branch IN ($3, 'main')
ORDER BY CASE WHEN branch = $3 THEN 0 ELSE 1 END, api_name ASC`, orgID, ont.APIName, branch)
		if err != nil {
			return err
		}
		seenPipe := map[string]bool{}
		for pipeRows.Next() {
			var apiName, displayName, targetOT, sched, status, pipeBranch string
			var nodesRaw []byte
			var deletedInBranch bool
			if err := pipeRows.Scan(&apiName, &displayName, &targetOT, &nodesRaw, &sched, &status, &pipeBranch, &deletedInBranch); err != nil {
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
				if ont.ObjectTypes[otName] != nil {
					addEdge("ot:"+otName, appID, "SDK_CONSUMES_OBJECT_TYPE")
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
				if ont.ActionTypes[act] != nil {
					addEdge("action:"+act, appID, "SDK_INVOKES_ACTION")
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

		return nil
	})
	if err != nil {
		return nil, err
	}
	return finalizeMergedLineage(nodes, edgeSet), nil
}

func extractQuiverCardLineage(card map[string]any, ont *spec.CompiledOntology, qbID string, addEdge func(from, to, rel string)) {
	var visit func(m map[string]any)
	visit = func(m map[string]any) {
		for _, k := range []string{"objectType", "sourceObjectType", "targetObjectType"} {
			if otName, ok := m[k].(string); ok && ont.ObjectTypes[otName] != nil {
				addEdge("ot:"+otName, qbID, "QUIVER_ANALYZES_OBJECT_TYPE")
			}
		}
		if ltName, ok := m["linkType"].(string); ok && ont.LinkTypes[ltName] != nil {
			addEdge("link:"+ltName, qbID, "QUIVER_TRAVERSES_LINK")
		}
		if nested, ok := m["config"].(map[string]any); ok {
			visit(nested)
		}
		if nested, ok := m["query"].(map[string]any); ok {
			visit(nested)
		}
	}
	visit(card)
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
		compiled, diags := compileFiles(req.Files)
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

	rep := spec.AnalyzeImpact(baseOnt, targetOnt)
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
		res, err = h.svc.GetFullLineage(r.Context(), c, nodeID, direction, depth)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	} else {
		res = h.svc.GetLineage(r.Context(), c, nodeID, direction, depth)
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
