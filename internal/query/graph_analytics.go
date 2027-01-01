package query

import (
	"context"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const (
	// MaxSubgraphNodes hard-caps the visible nodes extracted for topology analytics or motif search.
	MaxSubgraphNodes = 10000
	// MaxSubgraphEdges hard-caps the visible edges extracted for topology analytics or motif search.
	MaxSubgraphEdges = 50000
	// MaxGraphAnalyticsHops hard-caps BFS expansion depth for subgraph topology analytics.
	MaxGraphAnalyticsHops = 5
	// DefaultGraphAnalyticsHops is used when maxHops is omitted in POST /graph/analytics.
	DefaultGraphAnalyticsHops = 3
	// MaxMotifHops hard-caps the hop count for typed motif path pattern matching.
	MaxMotifHops = 5
	// DefaultMotifLimit is the default maximum number of motif paths returned.
	DefaultMotifLimit = 100
	// MaxMotifLimit hard-caps motif matches returned per query.
	MaxMotifLimit = 1000
)

// GraphAnalyticsRequest runs security-trimmed subgraph topology algorithms (PageRank, degree,
// Brandes betweenness centrality, and weakly connected components) with optional CoW Scenario delta.
type GraphAnalyticsRequest struct {
	Seeds           []GraphNodeRef         `json:"seeds,omitempty"`
	ObjectSet       *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	LinkTypes       []string               `json:"linkTypes,omitempty"`
	MaxHops         int                    `json:"maxHops,omitempty"`
	MaxNodes        int                    `json:"maxNodes,omitempty"`
	MaxEdges        int                    `json:"maxEdges,omitempty"`
	Algorithms      []string               `json:"algorithms,omitempty"`
	Directed        bool                   `json:"directed,omitempty"`
	DampingFactor   float64                `json:"dampingFactor,omitempty"`
	WeightProperty  string                 `json:"weightProperty,omitempty"`
	ScenarioID      string                 `json:"scenarioId,omitempty"`
	CompareBaseline *bool                  `json:"compareBaseline,omitempty"`
	IncludeEdges    bool                   `json:"includeEdges,omitempty"`
	OntologyVersion *int64                 `json:"ontologyVersion,omitempty"`
}

// GraphNodeMetrics holds topology centrality and connected-component metrics for one visible node.
type GraphNodeMetrics struct {
	ObjectType          string   `json:"objectType"`
	PK                  string   `json:"pk"`
	Title               string   `json:"title"`
	Hop                 int      `json:"hop"`
	InDegree            int      `json:"inDegree"`
	OutDegree           int      `json:"outDegree"`
	TotalDegree         int      `json:"totalDegree"`
	DegreeDelta         *int     `json:"degreeDelta,omitempty"`
	PageRank            float64  `json:"pageRank"`
	PageRankDelta       *float64 `json:"pageRankDelta,omitempty"`
	Betweenness         float64  `json:"betweenness"`
	BetweennessDelta    *float64 `json:"betweennessDelta,omitempty"`
	ComponentID         int      `json:"componentId"`
	ComponentSize       int      `json:"componentSize"`
	BaselineComponentID *int     `json:"baselineComponentId,omitempty"`
}

// GraphComponentSummary summarizes one weakly connected component in the extracted subgraph.
type GraphComponentSummary struct {
	ComponentID int            `json:"componentId"`
	Size        int            `json:"size"`
	SampleNodes []GraphNodeRef `json:"sampleNodes"`
}

// GraphAnalyticsResult is returned by POST /api/v1/ontologies/{ont}/graph/analytics.
type GraphAnalyticsResult struct {
	OntologyVersion        int64                   `json:"ontologyVersion"`
	ScenarioID             string                  `json:"scenarioId,omitempty"`
	Algorithms             []string                `json:"algorithms"`
	NodeCount              int                     `json:"nodeCount"`
	EdgeCount              int                     `json:"edgeCount"`
	ComponentCount         int                     `json:"componentCount"`
	BaselineComponentCount *int                    `json:"baselineComponentCount,omitempty"`
	ComponentSplitDelta    *int                    `json:"componentSplitDelta,omitempty"`
	RemovedNodes           []GraphNodeRef          `json:"removedNodes,omitempty"`
	Nodes                  []GraphNodeMetrics      `json:"nodes"`
	Components             []GraphComponentSummary `json:"components"`
	Edges                  []GraphPathEdge         `json:"edges,omitempty"`
}

// GraphMotifHop declares one typed hop constraint in POST /api/v1/ontologies/{ont}/graph/motifs.
type GraphMotifHop struct {
	FromType  string          `json:"fromType"`
	Link      string          `json:"link"`
	Direction string          `json:"direction,omitempty"` // OUTBOUND | INBOUND | ANY (default OUTBOUND)
	ToType    string          `json:"toType"`
	NodeWhere *objstore.Where `json:"nodeWhere,omitempty"`
	EdgeWhere *objstore.Where `json:"edgeWhere,omitempty"`
}

// GraphMotifRequest finds all security-trimmed multi-hop paths matching an ordered typed motif.
type GraphMotifRequest struct {
	Seeds           []GraphNodeRef         `json:"seeds,omitempty"`
	ObjectSet       *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	StartWhere      *objstore.Where        `json:"startWhere,omitempty"`
	Hops            []GraphMotifHop        `json:"hops"`
	AllowCycles     bool                   `json:"allowCycles,omitempty"`
	Limit           int                    `json:"limit,omitempty"`
	MaxNodes        int                    `json:"maxNodes,omitempty"`
	MaxEdges        int                    `json:"maxEdges,omitempty"`
	ScenarioID      string                 `json:"scenarioId,omitempty"`
	OntologyVersion *int64                 `json:"ontologyVersion,omitempty"`
}

// GraphMotifMatch is one complete multi-hop instance path matching the requested motif.
type GraphMotifMatch struct {
	Nodes []GraphPathNode `json:"nodes"`
	Edges []GraphPathEdge `json:"edges"`
}

// GraphMotifResult is returned by POST /api/v1/ontologies/{ont}/graph/motifs.
type GraphMotifResult struct {
	OntologyVersion int64             `json:"ontologyVersion"`
	ScenarioID      string            `json:"scenarioId,omitempty"`
	MatchCount      int               `json:"matchCount"`
	Truncated       bool              `json:"truncated,omitempty"`
	ExploredNodes   int               `json:"exploredNodes"`
	ExploredEdges   int               `json:"exploredEdges"`
	Paths           []GraphMotifMatch `json:"paths"`
}

type graphNodeKey struct {
	typ string
	pk  string
}

func (k graphNodeKey) String() string {
	return k.typ + ":" + k.pk
}

type graphEdgeKey struct {
	fromTyp  string
	fromPK   string
	toTyp    string
	toPK     string
	linkType string
}

type extractedSubgraph struct {
	nodes     map[graphNodeKey]*ObjectView
	nodeHops  map[graphNodeKey]int
	edges     []GraphPathEdge
	edgeIndex map[graphEdgeKey]bool
}

func normalizeAnalyticsAlgorithms(raw []string) ([]string, map[string]bool, error) {
	if len(raw) == 0 {
		all := []string{"pagerank", "degree", "betweenness", "components"}
		return all, map[string]bool{
			"pagerank":    true,
			"degree":      true,
			"betweenness": true,
			"components":  true,
		}, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, a := range raw {
		norm := strings.ToLower(strings.TrimSpace(a))
		switch norm {
		case "pagerank", "degree", "betweenness", "components":
			if !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		default:
			return nil, nil, apperr.BadRequest("INVALID_GRAPH_QUERY",
				"unsupported graph algorithm %q (expected pagerank, degree, betweenness, or components)", a)
		}
	}
	return out, seen, nil
}

func (s *Service) resolveSubgraphSeeds(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	version *int64,
	seeds []GraphNodeRef,
	objectSet *objstore.ObjectSetDef,
	maxNodes int,
) ([]graphNodeKey, map[graphNodeKey]*ObjectView, error) {
	keys := make([]graphNodeKey, 0, len(seeds))
	views := make(map[graphNodeKey]*ObjectView, len(seeds))
	addView := func(v ObjectView) error {
		k := graphNodeKey{typ: v.Type, pk: v.PK}
		if _, exists := views[k]; exists {
			return nil
		}
		if len(views)+1 > maxNodes {
			return apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
				"graph subgraph exceeds maximum %d visible nodes; narrow objectSet/seeds or reduce maxHops", maxNodes)
		}
		cp := v
		views[k] = &cp
		keys = append(keys, k)
		return nil
	}

	if objectSet != nil {
		var token string
		for {
			pageSize := MaxPageSize
			remaining := maxNodes + 1 - len(views)
			if remaining <= 0 {
				return nil, nil, apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
					"graph subgraph exceeds maximum %d visible nodes; narrow objectSet or reduce maxHops", maxNodes)
			}
			if remaining < pageSize {
				pageSize = remaining
			}
			page, err := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
				ObjectSet:       *objectSet,
				PageSize:        pageSize,
				PageToken:       token,
				OntologyVersion: version,
			})
			if err != nil {
				return nil, nil, err
			}
			for i := range page.Data {
				if err := addView(page.Data[i]); err != nil {
					return nil, nil, err
				}
			}
			if page.NextPageToken == "" {
				break
			}
			token = page.NextPageToken
		}
	}

	for _, sr := range seeds {
		typ := strings.TrimSpace(sr.ObjectType)
		pk := strings.TrimSpace(sr.PK)
		if typ == "" || pk == "" {
			return nil, nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "each seed requires objectType and pk")
		}
		if _, err := objectType(ont, typ); err != nil {
			return nil, nil, err
		}
		v, _, err := s.Get(ctx, c, version, typ, pk)
		if err != nil {
			if isNotFoundOrForbidden(err) {
				continue
			}
			return nil, nil, err
		}
		if err := addView(*v); err != nil {
			return nil, nil, err
		}
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].typ != keys[j].typ {
			return keys[i].typ < keys[j].typ
		}
		return keys[i].pk < keys[j].pk
	})
	return keys, views, nil
}

func isNotFoundOrForbidden(err error) bool {
	if err == nil {
		return false
	}
	if ae := apperr.As(err); ae != nil && ae.Code == "PURPOSE_REQUIRED" {
		return false
	}
	if isForbiddenErr(err) {
		return true
	}
	var ae *apperr.Error
	if asErr(err, &ae) && ae.HTTPStatus == http.StatusNotFound {
		return true
	}
	return false
}

func asErr[T error](err error, target *T) bool {
	for err != nil {
		if x, ok := err.(T); ok {
			*target = x
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// canonicalDirectedEdge maps a traversed link step onto the LinkType's canonical (from -> to) orientation
// when possible so directed PageRank and in/out degree are consistent regardless of BFS traversal side.
func canonicalDirectedEdge(ont *spec.CompiledOntology, cur graphNodeKey, tr linkTraversal, nbr graphNodeKey) (GraphPathEdge, graphEdgeKey) {
	lt := ont.LinkTypes[tr.linkType]
	if lt != nil && lt.From.ObjectType == nbr.typ && lt.To.ObjectType == cur.typ && tr.navName == lt.To.APIName {
		e := GraphPathEdge{
			FromObjectType: nbr.typ,
			FromPK:         nbr.pk,
			ToObjectType:   cur.typ,
			ToPK:           cur.pk,
			LinkType:       tr.linkType,
			NavName:        lt.From.APIName,
		}
		return e, graphEdgeKey{fromTyp: e.FromObjectType, fromPK: e.FromPK, toTyp: e.ToObjectType, toPK: e.ToPK, linkType: e.LinkType}
	}
	e := GraphPathEdge{
		FromObjectType: cur.typ,
		FromPK:         cur.pk,
		ToObjectType:   nbr.typ,
		ToPK:           nbr.pk,
		LinkType:       tr.linkType,
		NavName:        tr.navName,
	}
	return e, graphEdgeKey{fromTyp: e.FromObjectType, fromPK: e.FromPK, toTyp: e.ToObjectType, toPK: e.ToPK, linkType: e.LinkType}
}

func (s *Service) extractSecurityTrimmedSubgraph(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	version *int64,
	seeds []GraphNodeRef,
	objectSet *objstore.ObjectSetDef,
	allowedLinks map[string]bool,
	maxHops, maxNodes, maxEdges int,
	weightProp string,
	weightedLinks map[string]*spec.Property,
) (*extractedSubgraph, error) {
	seedKeys, views, err := s.resolveSubgraphSeeds(ctx, c, ont, version, seeds, objectSet, maxNodes)
	if err != nil {
		return nil, err
	}
	sg := &extractedSubgraph{
		nodes:     views,
		nodeHops:  make(map[graphNodeKey]int, len(views)),
		edges:     []GraphPathEdge{},
		edgeIndex: map[graphEdgeKey]bool{},
	}
	type qItem struct {
		key graphNodeKey
		hop int
	}
	queue := make([]qItem, 0, len(seedKeys))
	for _, k := range seedKeys {
		sg.nodeHops[k] = 0
		queue = append(queue, qItem{key: k, hop: 0})
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.hop >= maxHops {
			continue
		}
		traversals := outgoingTraversals(ont, cur.key.typ, allowedLinks)
		for _, tr := range traversals {
			if weightProp != "" && weightedLinks[tr.linkType] == nil {
				continue
			}
			// Request one above MaxPageSize ceiling or bounded page to detect large fanout.
			page, err := s.Links(ctx, c, version, cur.key.typ, cur.key.pk, tr.navName, MaxPageSize)
			if err != nil {
				if isNotFoundOrForbidden(err) {
					continue
				}
				return nil, err
			}
			for i := range page.Data {
				nbrView := page.Data[i]
				var edgeW *float64
				if weightProp != "" {
					w, werr := extractEdgeWeight(&nbrView, tr.linkType, weightProp)
					if werr != nil {
						return nil, werr
					}
					wCopy := w
					edgeW = &wCopy
				}
				nbrKey := graphNodeKey{typ: tr.targetType, pk: nbrView.PK}
				if _, seen := sg.nodes[nbrKey]; !seen {
					if len(sg.nodes)+1 > maxNodes {
						return nil, apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
							"graph subgraph exceeds maximum %d visible nodes; narrow seeds/linkTypes or reduce maxHops", maxNodes)
					}
					cp := nbrView
					sg.nodes[nbrKey] = &cp
					sg.nodeHops[nbrKey] = cur.hop + 1
					queue = append(queue, qItem{key: nbrKey, hop: cur.hop + 1})
				}
				edge, ek := canonicalDirectedEdge(ont, cur.key, tr, nbrKey)
				edge.Weight = edgeW
				if !sg.edgeIndex[ek] {
					if len(sg.edges)+1 > maxEdges {
						return nil, apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
							"graph subgraph exceeds maximum %d visible edges; narrow linkTypes or reduce maxHops", maxEdges)
					}
					sg.edgeIndex[ek] = true
					sg.edges = append(sg.edges, edge)
				}
			}
		}
	}

	// Sort edges deterministically for reproducible analytics & UI rendering.
	sort.Slice(sg.edges, func(i, j int) bool {
		a, b := sg.edges[i], sg.edges[j]
		if a.FromObjectType != b.FromObjectType {
			return a.FromObjectType < b.FromObjectType
		}
		if a.FromPK != b.FromPK {
			return a.FromPK < b.FromPK
		}
		if a.ToObjectType != b.ToObjectType {
			return a.ToObjectType < b.ToObjectType
		}
		if a.ToPK != b.ToPK {
			return a.ToPK < b.ToPK
		}
		return a.LinkType < b.LinkType
	})
	return sg, nil
}

type computedSubgraphMetrics struct {
	nodeMetrics map[graphNodeKey]GraphNodeMetrics
	components  []GraphComponentSummary
	ordered     []GraphNodeMetrics
}

func computeSubgraphTopology(
	ont *spec.CompiledOntology,
	sg *extractedSubgraph,
	algSet map[string]bool,
	directed bool,
	damping float64,
) *computedSubgraphMetrics {
	n := len(sg.nodes)
	if n == 0 {
		return &computedSubgraphMetrics{
			nodeMetrics: map[graphNodeKey]GraphNodeMetrics{},
			components:  []GraphComponentSummary{},
			ordered:     []GraphNodeMetrics{},
		}
	}

	keys := make([]graphNodeKey, 0, n)
	for k := range sg.nodes {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].typ != keys[j].typ {
			return keys[i].typ < keys[j].typ
		}
		return keys[i].pk < keys[j].pk
	})
	idxOf := make(map[graphNodeKey]int, n)
	for i, k := range keys {
		idxOf[k] = i
	}

	type weightedNbr struct {
		to     int
		weight float64
	}
	inDeg := make([]int, n)
	outDeg := make([]int, n)
	outAdj := make([][]int, n)
	outWeighted := make([][]weightedNbr, n)
	undirAdj := make([][]int, n)
	undirWeighted := make([]map[int]float64, n)
	undirSeen := make([]map[int]bool, n)
	for i := 0; i < n; i++ {
		undirSeen[i] = map[int]bool{}
		undirWeighted[i] = map[int]float64{}
	}

	hasWeights := false
	for _, e := range sg.edges {
		u, okU := idxOf[graphNodeKey{typ: e.FromObjectType, pk: e.FromPK}]
		v, okV := idxOf[graphNodeKey{typ: e.ToObjectType, pk: e.ToPK}]
		if !okU || !okV {
			continue
		}
		ew := 1.0
		if e.Weight != nil {
			ew = *e.Weight
			hasWeights = true
		}
		outDeg[u]++
		inDeg[v]++
		outAdj[u] = append(outAdj[u], v)
		outWeighted[u] = append(outWeighted[u], weightedNbr{to: v, weight: ew})
		if u != v {
			undirWeighted[u][v] += ew
			undirWeighted[v][u] += ew
			if !undirSeen[u][v] {
				undirSeen[u][v] = true
				undirAdj[u] = append(undirAdj[u], v)
			}
			if !undirSeen[v][u] {
				undirSeen[v][u] = true
				undirAdj[v] = append(undirAdj[v], u)
			}
		}
	}
	for i := 0; i < n; i++ {
		sort.Ints(outAdj[i])
		sort.Ints(undirAdj[i])
	}

	// 1. PageRank (weighted or unweighted power iteration with dangling-node redistribution).
	pr := make([]float64, n)
	if algSet["pagerank"] {
		prWeighted := make([][]weightedNbr, n)
		prOutSum := make([]float64, n)
		if directed {
			for u := 0; u < n; u++ {
				if hasWeights {
					prWeighted[u] = outWeighted[u]
				} else {
					for _, v := range outAdj[u] {
						prWeighted[u] = append(prWeighted[u], weightedNbr{to: v, weight: 1.0})
					}
				}
				for _, wn := range prWeighted[u] {
					prOutSum[u] += wn.weight
				}
			}
		} else {
			for u := 0; u < n; u++ {
				for _, v := range undirAdj[u] {
					w := 1.0
					if hasWeights {
						w = undirWeighted[u][v]
					}
					prWeighted[u] = append(prWeighted[u], weightedNbr{to: v, weight: w})
					prOutSum[u] += w
				}
			}
		}
		invN := 1.0 / float64(n)
		for i := 0; i < n; i++ {
			pr[i] = invN
		}
		next := make([]float64, n)
		for iter := 0; iter < 60; iter++ {
			danglingSum := 0.0
			for i := 0; i < n; i++ {
				next[i] = (1.0 - damping) * invN
				if prOutSum[i] <= 0 {
					danglingSum += pr[i]
				}
			}
			danglingShare := damping * danglingSum * invN
			for i := 0; i < n; i++ {
				next[i] += danglingShare
			}
			for u := 0; u < n; u++ {
				if prOutSum[u] <= 0 {
					continue
				}
				for _, wn := range prWeighted[u] {
					if wn.weight <= 0 {
						continue
					}
					next[wn.to] += damping * pr[u] * (wn.weight / prOutSum[u])
				}
			}
			diff := 0.0
			for i := 0; i < n; i++ {
				diff += math.Abs(next[i] - pr[i])
				pr[i] = next[i]
			}
			if diff < 1e-7 {
				break
			}
		}
	}

	// 2. Exact Brandes Betweenness Centrality O(V * E).
	btw := make([]float64, n)
	if algSet["betweenness"] && n > 2 {
		adj := undirAdj
		if directed {
			adj = outAdj
		}
		for sIdx := 0; sIdx < n; sIdx++ {
			stack := make([]int, 0, n)
			pred := make([][]int, n)
			sigma := make([]float64, n)
			dist := make([]int, n)
			for i := 0; i < n; i++ {
				dist[i] = -1
			}
			sigma[sIdx] = 1
			dist[sIdx] = 0
			q := []int{sIdx}
			for len(q) > 0 {
				v := q[0]
				q = q[1:]
				stack = append(stack, v)
				for _, w := range adj[v] {
					if dist[w] < 0 {
						q = append(q, w)
						dist[w] = dist[v] + 1
					}
					if dist[w] == dist[v]+1 {
						sigma[w] += sigma[v]
						pred[w] = append(pred[w], v)
					}
				}
			}
			delta := make([]float64, n)
			for i := len(stack) - 1; i >= 0; i-- {
				w := stack[i]
				for _, v := range pred[w] {
					if sigma[w] > 0 {
						delta[v] += (sigma[v] / sigma[w]) * (1.0 + delta[w])
					}
				}
				if w != sIdx {
					btw[w] += delta[w]
				}
			}
		}
		norm := float64((n - 1) * (n - 2))
		for i := 0; i < n; i++ {
			btw[i] = btw[i] / norm
		}
	}

	// 3. Weakly Connected Components (always numbered deterministically by descending size).
	compID := make([]int, n)
	compSize := make([]int, n)
	var comps []GraphComponentSummary
	if algSet["components"] {
		visited := make([]bool, n)
		type rawComp struct {
			members []int
		}
		var rawComps []rawComp
		for i := 0; i < n; i++ {
			if visited[i] {
				continue
			}
			visited[i] = true
			q := []int{i}
			members := []int{i}
			for len(q) > 0 {
				u := q[0]
				q = q[1:]
				for _, v := range undirAdj[u] {
					if !visited[v] {
						visited[v] = true
						q = append(q, v)
						members = append(members, v)
					}
				}
			}
			sort.Ints(members)
			rawComps = append(rawComps, rawComp{members: members})
		}
		sort.Slice(rawComps, func(i, j int) bool {
			if len(rawComps[i].members) != len(rawComps[j].members) {
				return len(rawComps[i].members) > len(rawComps[j].members)
			}
			return rawComps[i].members[0] < rawComps[j].members[0]
		})
		comps = make([]GraphComponentSummary, 0, len(rawComps))
		for cid, rc := range rawComps {
			sz := len(rc.members)
			sample := make([]GraphNodeRef, 0, min(10, sz))
			for idx, m := range rc.members {
				compID[m] = cid
				compSize[m] = sz
				if idx < 10 {
					sample = append(sample, GraphNodeRef{ObjectType: keys[m].typ, PK: keys[m].pk})
				}
			}
			comps = append(comps, GraphComponentSummary{
				ComponentID: cid,
				Size:        sz,
				SampleNodes: sample,
			})
		}
	}

	metricsMap := make(map[graphNodeKey]GraphNodeMetrics, n)
	ordered := make([]GraphNodeMetrics, 0, n)
	for i, k := range keys {
		v := sg.nodes[k]
		ot := ont.ObjectTypes[k.typ]
		m := GraphNodeMetrics{
			ObjectType:    k.typ,
			PK:            k.pk,
			Title:         objectTitle(ot, v.Properties, k.pk),
			Hop:           sg.nodeHops[k],
			InDegree:      inDeg[i],
			OutDegree:     outDeg[i],
			TotalDegree:   inDeg[i] + outDeg[i],
			PageRank:      roundTopoFloat(pr[i]),
			Betweenness:   roundTopoFloat(btw[i]),
			ComponentID:   compID[i],
			ComponentSize: compSize[i],
		}
		metricsMap[k] = m
		ordered = append(ordered, m)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].PageRank != ordered[j].PageRank {
			return ordered[i].PageRank > ordered[j].PageRank
		}
		if ordered[i].Betweenness != ordered[j].Betweenness {
			return ordered[i].Betweenness > ordered[j].Betweenness
		}
		if ordered[i].TotalDegree != ordered[j].TotalDegree {
			return ordered[i].TotalDegree > ordered[j].TotalDegree
		}
		if ordered[i].ObjectType != ordered[j].ObjectType {
			return ordered[i].ObjectType < ordered[j].ObjectType
		}
		return ordered[i].PK < ordered[j].PK
	})
	return &computedSubgraphMetrics{
		nodeMetrics: metricsMap,
		components:  comps,
		ordered:     ordered,
	}
}

func roundTopoFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1e6) / 1e6
}

// AnalyzeGraphTopology runs security-trimmed subgraph topology algorithms (PageRank, degree,
// Brandes betweenness centrality, and weakly connected components) with optional CoW Scenario delta comparison.
func (s *Service) AnalyzeGraphTopology(ctx context.Context, c Caller, req GraphAnalyticsRequest) (*GraphAnalyticsResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if len(req.Seeds) == 0 && req.ObjectSet == nil {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "either seeds or objectSet is required")
	}
	maxHops := req.MaxHops
	if maxHops == 0 {
		maxHops = DefaultGraphAnalyticsHops
	}
	if maxHops < 1 || maxHops > MaxGraphAnalyticsHops {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "maxHops must be between 1 and %d", MaxGraphAnalyticsHops)
	}
	maxNodes := req.MaxNodes
	if maxNodes <= 0 {
		maxNodes = MaxSubgraphNodes
	}
	if maxNodes > MaxSubgraphNodes {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "maxNodes must be <= %d", MaxSubgraphNodes)
	}
	maxEdges := req.MaxEdges
	if maxEdges <= 0 {
		maxEdges = MaxSubgraphEdges
	}
	if maxEdges > MaxSubgraphEdges {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "maxEdges must be <= %d", MaxSubgraphEdges)
	}
	damping := req.DampingFactor
	if damping == 0 {
		damping = 0.85
	}
	if damping <= 0 || damping >= 1 {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "dampingFactor must be strictly between 0 and 1")
	}
	algs, algSet, err := normalizeAnalyticsAlgorithms(req.Algorithms)
	if err != nil {
		return nil, err
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}

	if sid := strings.TrimSpace(req.ScenarioID); sid != "" {
		scCtx, serr := s.WithScenario(ctx, ont.APIName, sid, c)
		if serr != nil {
			return nil, serr
		}
		ctx = scCtx
	}

	allowedLinks := map[string]bool{}
	for _, lt := range req.LinkTypes {
		if t := strings.TrimSpace(lt); t != "" {
			allowedLinks[t] = true
		}
	}

	weightProp := strings.TrimSpace(req.WeightProperty)
	var weightedLinks map[string]*spec.Property
	if weightProp != "" {
		var werr error
		weightedLinks, werr = s.validateWeightedLinkProperty(ont, c, allowedLinks, weightProp)
		if werr != nil {
			return nil, werr
		}
	}

	sg, err := s.extractSecurityTrimmedSubgraph(ctx, c, ont, req.OntologyVersion, req.Seeds, req.ObjectSet, allowedLinks, maxHops, maxNodes, maxEdges, weightProp, weightedLinks)
	if err != nil {
		return nil, err
	}
	cur := computeSubgraphTopology(ont, sg, algSet, req.Directed, damping)

	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}

	res := &GraphAnalyticsResult{
		OntologyVersion: ont.Version,
		ScenarioID:      scenarioID,
		Algorithms:      algs,
		NodeCount:       len(sg.nodes),
		EdgeCount:       len(sg.edges),
		ComponentCount:  len(cur.components),
		Nodes:           cur.ordered,
		Components:      cur.components,
	}
	if req.IncludeEdges || len(sg.edges) <= 500 {
		res.Edges = sg.edges
	}

	compareBaseline := scenarioID != "" && (req.CompareBaseline == nil || *req.CompareBaseline)
	if compareBaseline {
		baseCtx := objstore.WithoutScenarioOverlay(ctx)
		baseSG, berr := s.extractSecurityTrimmedSubgraph(baseCtx, c, ont, req.OntologyVersion, req.Seeds, req.ObjectSet, allowedLinks, maxHops, maxNodes, maxEdges, weightProp, weightedLinks)
		if berr != nil {
			return nil, berr
		}
		base := computeSubgraphTopology(ont, baseSG, algSet, req.Directed, damping)
		baseCompCnt := len(base.components)
		splitDelta := len(cur.components) - baseCompCnt
		res.BaselineComponentCount = &baseCompCnt
		res.ComponentSplitDelta = &splitDelta

		for i := range res.Nodes {
			nm := &res.Nodes[i]
			k := graphNodeKey{typ: nm.ObjectType, pk: nm.PK}
			if bm, ok := base.nodeMetrics[k]; ok {
				dd := nm.TotalDegree - bm.TotalDegree
				prd := roundTopoFloat(nm.PageRank - bm.PageRank)
				bd := roundTopoFloat(nm.Betweenness - bm.Betweenness)
				bc := bm.ComponentID
				nm.DegreeDelta = &dd
				nm.PageRankDelta = &prd
				nm.BetweennessDelta = &bd
				nm.BaselineComponentID = &bc
			}
		}
		for k := range baseSG.nodes {
			if _, ok := sg.nodes[k]; !ok {
				res.RemovedNodes = append(res.RemovedNodes, GraphNodeRef{ObjectType: k.typ, PK: k.pk})
			}
		}
		sort.Slice(res.RemovedNodes, func(i, j int) bool {
			if res.RemovedNodes[i].ObjectType != res.RemovedNodes[j].ObjectType {
				return res.RemovedNodes[i].ObjectType < res.RemovedNodes[j].ObjectType
			}
			return res.RemovedNodes[i].PK < res.RemovedNodes[j].PK
		})
	}
	return res, nil
}

type resolvedMotifHop struct {
	hop       GraphMotifHop
	traverses []linkTraversal
	toOT      *spec.ObjectType
}

func resolveMotifHopTraversals(ont *spec.CompiledOntology, hop GraphMotifHop, idx int) (resolvedMotifHop, error) {
	fromTyp := strings.TrimSpace(hop.FromType)
	toTyp := strings.TrimSpace(hop.ToType)
	linkName := strings.TrimSpace(hop.Link)
	if fromTyp == "" || toTyp == "" || linkName == "" {
		return resolvedMotifHop{}, apperr.BadRequest("INVALID_GRAPH_QUERY", "hops[%d] requires fromType, link, and toType", idx)
	}
	if _, err := objectType(ont, fromTyp); err != nil {
		return resolvedMotifHop{}, err
	}
	toOT, err := objectType(ont, toTyp)
	if err != nil {
		return resolvedMotifHop{}, err
	}
	dir := strings.ToUpper(strings.TrimSpace(hop.Direction))
	if dir == "" {
		dir = "OUTBOUND"
	}
	switch dir {
	case "OUTBOUND", "INBOUND", "ANY":
	default:
		return resolvedMotifHop{}, apperr.BadRequest("INVALID_GRAPH_QUERY",
			"hops[%d].direction must be OUTBOUND, INBOUND, or ANY, got %q", idx, hop.Direction)
	}

	var out []linkTraversal
	addUnique := func(tr linkTraversal) {
		for _, existing := range out {
			if existing.linkType == tr.linkType && existing.navName == tr.navName && existing.targetType == tr.targetType {
				return
			}
		}
		out = append(out, tr)
	}

	// Match by LinkType apiName or explicit nav name according to direction.
	for _, lt := range ont.LinkTypes {
		if lt == nil {
			continue
		}
		matchesOut := lt.From.ObjectType == fromTyp && lt.To.ObjectType == toTyp &&
			(lt.APIName == linkName || lt.From.APIName == linkName) && lt.From.APIName != ""
		matchesIn := lt.To.ObjectType == fromTyp && lt.From.ObjectType == toTyp &&
			(lt.APIName == linkName || lt.To.APIName == linkName) && lt.To.APIName != ""
		switch dir {
		case "OUTBOUND":
			if matchesOut {
				addUnique(linkTraversal{linkType: lt.APIName, navName: lt.From.APIName, targetType: toTyp})
			} else if lt.To.ObjectType == fromTyp && lt.From.ObjectType == toTyp && lt.To.APIName == linkName && lt.To.APIName != "" {
				// Explicit reverse navigation name requested as outbound traversal from fromTyp.
				addUnique(linkTraversal{linkType: lt.APIName, navName: lt.To.APIName, targetType: toTyp})
			}
		case "INBOUND":
			if matchesIn {
				addUnique(linkTraversal{linkType: lt.APIName, navName: lt.To.APIName, targetType: toTyp})
			}
		case "ANY":
			if matchesOut {
				addUnique(linkTraversal{linkType: lt.APIName, navName: lt.From.APIName, targetType: toTyp})
			}
			if matchesIn {
				addUnique(linkTraversal{linkType: lt.APIName, navName: lt.To.APIName, targetType: toTyp})
			}
		}
	}
	if len(out) == 0 {
		return resolvedMotifHop{}, apperr.BadRequest("INVALID_GRAPH_QUERY",
			"hops[%d]: no %s link %q connects %s -> %s", idx, dir, linkName, fromTyp, toTyp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].linkType != out[j].linkType {
			return out[i].linkType < out[j].linkType
		}
		return out[i].navName < out[j].navName
	})
	return resolvedMotifHop{hop: hop, traverses: out, toOT: toOT}, nil
}

func matchViewWhereSecurityTrimmed(ot *spec.ObjectType, v *ObjectView, w *objstore.Where) (bool, error) {
	if w == nil {
		return true, nil
	}
	redacted := make(map[string]bool, len(v.Redacted))
	for _, r := range v.Redacted {
		redacted[r] = true
	}
	return objstore.EvalWhereWithMask(ot, v.Properties, w, func(propName string) (bool, error) {
		return redacted[propName], nil
	})
}

func matchEdgeWhereSecurityTrimmed(lt *spec.LinkType, v *ObjectView, w *objstore.Where) (bool, error) {
	if w == nil {
		return true, nil
	}
	if lt == nil || len(lt.Properties) == 0 || v.LinkProperties == nil {
		return false, nil
	}
	synthOT := &spec.ObjectType{
		APIName:    lt.APIName,
		Properties: lt.Properties,
	}
	redacted := make(map[string]bool, len(v.LinkRedacted))
	for _, r := range v.LinkRedacted {
		redacted[r] = true
	}
	return objstore.EvalWhereWithMask(synthOT, v.LinkProperties, w, func(propName string) (bool, error) {
		return redacted[propName], nil
	})
}

// MotifSQLMatcher is the optional single-SQL multi-hop motif pushdown interface implemented by *objstore.Store.
type MotifSQLMatcher interface {
	MatchMotifsSQL(ctx context.Context, ont *spec.CompiledOntology, q objstore.MotifSQLQuery) ([]objstore.MotifSQLPathRow, bool, error)
}

func (s *Service) tryMatchGraphMotifsSQL(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	req GraphMotifRequest,
	resolved []resolvedMotifHop,
	limit int,
) (*GraphMotifResult, bool, error) {
	matcher, ok := s.storeFor(ctx).(MotifSQLMatcher)
	if !ok {
		return nil, false, nil
	}
	// Verify every participating ObjectType, LinkType, and ViaObjectType is local and materialized in PG.
	startType := strings.TrimSpace(req.Hops[0].FromType)
	startOT := ont.ObjectTypes[startType]
	if startOT == nil || !startOT.HasMaterializedTable() {
		return nil, false, nil
	}
	typeSet := map[string]bool{startType: true}
	var allQueryFields []objstore.QueryField
	if req.StartWhere != nil {
		if qf, qerr := objstore.QueryFields(ont, startType, req.StartWhere, nil); qerr == nil {
			allQueryFields = append(allQueryFields, qf...)
		}
	}
	// Cap Cartesian expansion across multi-traversal hops (e.g. direction=ANY) to 16 branches.
	combos := 1
	for _, rh := range resolved {
		if !rh.toOT.HasMaterializedTable() || len(rh.traverses) == 0 {
			return nil, false, nil
		}
		combos *= len(rh.traverses)
		if combos > 16 {
			return nil, false, nil
		}
		typeSet[rh.toOT.APIName] = true
		for _, tr := range rh.traverses {
			lt := ont.LinkTypes[tr.linkType]
			if lt == nil || lt.IsCrossOntology() || lt.IsVirtual() {
				return nil, false, nil
			}
			if lt.ViaObjectType != nil {
				viaOT := ont.ObjectTypes[lt.ViaObjectType.ObjectType]
				if viaOT == nil || !viaOT.HasMaterializedTable() {
					return nil, false, nil
				}
				typeSet[viaOT.APIName] = true
			}
		}
		if rh.hop.NodeWhere != nil {
			if qf, qerr := objstore.QueryFields(ont, rh.toOT.APIName, rh.hop.NodeWhere, nil); qerr == nil {
				allQueryFields = append(allQueryFields, qf...)
			}
		}
	}

	typesList := make([]string, 0, len(typeSet))
	for t := range typeSet {
		ot := ont.ObjectTypes[t]
		if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
			return nil, true, err
		}
		typesList = append(typesList, t)
	}
	sort.Strings(typesList)

	// Resolve caller visibility (OpenFGA + field scopes) across all participating types.
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, allQueryFields)
	if err != nil {
		return nil, true, err
	}
	visMap, _, err := s.resolveTypesVisMap(ctx, c, ont, typesList, extraVis)
	if err != nil {
		return nil, true, err
	}

	// Resolve optional seed PK restriction.
	var seedPKs []string
	if len(req.Seeds) > 0 || req.ObjectSet != nil {
		rawKeys, _, serr := s.resolveSubgraphSeeds(ctx, c, ont, req.OntologyVersion, req.Seeds, req.ObjectSet, MaxSubgraphNodes)
		if serr != nil {
			return nil, true, serr
		}
		for _, k := range rawKeys {
			if k.typ == startType {
				seedPKs = append(seedPKs, k.pk)
			}
		}
		if len(seedPKs) == 0 {
			scenarioID := ""
			if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
				scenarioID = ov.ScenarioID
			}
			return &GraphMotifResult{
				OntologyVersion: ont.Version,
				ScenarioID:      scenarioID,
				MatchCount:      0,
				Paths:           []GraphMotifMatch{},
			}, true, nil
		}
	}

	// Expand hop traversal combinations (usually 1 combination; >1 only for direction=ANY).
	type branchSpec struct {
		traverses []linkTraversal
	}
	branches := []branchSpec{{}}
	for _, rh := range resolved {
		var next []branchSpec
		for _, b := range branches {
			for _, tr := range rh.traverses {
				cp := slices.Clone(b.traverses)
				cp = append(cp, tr)
				next = append(next, branchSpec{traverses: cp})
			}
		}
		branches = next
	}

	type rawPathMatch struct {
		pks       []string
		traverses []linkTraversal
	}
	var allMatches []rawPathMatch
	seenPath := map[string]bool{}
	truncated := false

	for _, br := range branches {
		sqlHops := make([]objstore.MotifSQLHop, len(resolved))
		for i, rh := range resolved {
			sqlHops[i] = objstore.MotifSQLHop{
				FromType:  strings.TrimSpace(rh.hop.FromType),
				ToType:    rh.toOT.APIName,
				NavName:   br.traverses[i].navName,
				LinkType:  br.traverses[i].linkType,
				NodeWhere: rh.hop.NodeWhere,
				EdgeWhere: rh.hop.EdgeWhere,
			}
		}
		rows, trunc, qerr := matcher.MatchMotifsSQL(ctx, ont, objstore.MotifSQLQuery{
			StartType:   startType,
			SeedPKs:     seedPKs,
			StartWhere:  req.StartWhere,
			Hops:        sqlHops,
			AllowCycles: req.AllowCycles,
			Limit:       limit,
			Vis:         visMap,
		})
		if qerr != nil {
			return nil, true, queryErr(qerr)
		}
		if trunc {
			truncated = true
		}
		for _, row := range rows {
			sigParts := make([]string, 0, len(row.PKs)+len(br.traverses))
			sigParts = append(sigParts, row.PKs...)
			for _, tr := range br.traverses {
				sigParts = append(sigParts, tr.linkType+":"+tr.navName)
			}
			sig := strings.Join(sigParts, "\x00")
			if seenPath[sig] {
				continue
			}
			seenPath[sig] = true
			allMatches = append(allMatches, rawPathMatch{pks: row.PKs, traverses: br.traverses})
		}
	}
	sort.Slice(allMatches, func(i, j int) bool {
		a, b := allMatches[i].pks, allMatches[j].pks
		for k := 0; k < len(a) && k < len(b); k++ {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return len(a) < len(b)
	})
	if len(allMatches) > limit {
		truncated = true
		allMatches = allMatches[:limit]
	}

	// Batch-hydrate all distinct matched objects with full property redaction & cell masking.
	nodeTypes := make([]string, len(resolved)+1)
	nodeTypes[0] = startType
	for i, rh := range resolved {
		nodeTypes[i+1] = rh.toOT.APIName
	}
	pksByType := map[string][]string{}
	seenRef := map[graphNodeKey]bool{}
	for _, m := range allMatches {
		for idx, pk := range m.pks {
			k := graphNodeKey{typ: nodeTypes[idx], pk: pk}
			if !seenRef[k] {
				seenRef[k] = true
				pksByType[k.typ] = append(pksByType[k.typ], pk)
			}
		}
	}
	hydrated := make(map[graphNodeKey]*ObjectView, len(seenRef))
	for typ, pks := range pksByType {
		ot := ont.ObjectTypes[typ]
		found, gerr := s.getObjects(ctx, ont, ot, pks, visMap)
		if gerr != nil {
			return nil, true, queryErr(gerr)
		}
		objs := make([]*objstore.Object, 0, len(found))
		for _, o := range found {
			objs = append(objs, o)
		}
		vs, verr := s.views(ctx, c, ont, objs)
		if verr != nil {
			return nil, true, verr
		}
		for i := range vs {
			v := vs[i]
			hydrated[graphNodeKey{typ: typ, pk: v.PK}] = &v
		}
	}

	nodeFromView := func(typ string, v *ObjectView) GraphPathNode {
		ot := ont.ObjectTypes[typ]
		return GraphPathNode{
			ObjectType: typ,
			PK:         v.PK,
			Title:      objectTitle(ot, v.Properties, v.PK),
			Properties: v.Properties,
			Redacted:   v.Redacted,
			Markings:   v.Markings,
		}
	}

	paths := make([]GraphMotifMatch, 0, len(allMatches))
	uniqueEdges := map[graphEdgeKey]bool{}
	for _, m := range allMatches {
		nodes := make([]GraphPathNode, len(m.pks))
		okPath := true
		for idx, pk := range m.pks {
			v := hydrated[graphNodeKey{typ: nodeTypes[idx], pk: pk}]
			if v == nil {
				okPath = false
				break
			}
			nodes[idx] = nodeFromView(nodeTypes[idx], v)
		}
		if !okPath {
			continue
		}
		edges := make([]GraphPathEdge, len(m.traverses))
		for i, tr := range m.traverses {
			edges[i] = GraphPathEdge{
				FromObjectType: nodeTypes[i],
				FromPK:         m.pks[i],
				ToObjectType:   nodeTypes[i+1],
				ToPK:           m.pks[i+1],
				LinkType:       tr.linkType,
				NavName:        tr.navName,
			}
			uniqueEdges[graphEdgeKey{
				fromTyp: nodeTypes[i], fromPK: m.pks[i],
				toTyp: nodeTypes[i+1], toPK: m.pks[i+1],
				linkType: tr.linkType,
			}] = true
		}
		paths = append(paths, GraphMotifMatch{Nodes: nodes, Edges: edges})
	}

	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}
	return &GraphMotifResult{
		OntologyVersion: ont.Version,
		ScenarioID:      scenarioID,
		MatchCount:      len(paths),
		Truncated:       truncated,
		ExploredNodes:   len(hydrated),
		ExploredEdges:   len(uniqueEdges),
		Paths:           paths,
	}, true, nil
}

// MatchGraphMotifs finds all security-trimmed multi-hop instance paths matching an ordered typed motif
// (up to MaxMotifHops=5 hops), pushing materialized motifs down into a single parameterized PostgreSQL
// multi-hop JOIN query and falling back to bounded DFS only for virtual/cross-ontology hops.
func (s *Service) MatchGraphMotifs(ctx context.Context, c Caller, req GraphMotifRequest) (*GraphMotifResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if len(req.Hops) == 0 {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "hops must declare at least 1 motif hop")
	}
	if len(req.Hops) > MaxMotifHops {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "hops exceeds maximum %d", MaxMotifHops)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultMotifLimit
	}
	if limit > MaxMotifLimit {
		limit = MaxMotifLimit
	}
	maxNodes := req.MaxNodes
	if maxNodes <= 0 {
		maxNodes = MaxSubgraphNodes
	}
	if maxNodes > MaxSubgraphNodes {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "maxNodes must be <= %d", MaxSubgraphNodes)
	}
	maxEdges := req.MaxEdges
	if maxEdges <= 0 {
		maxEdges = MaxSubgraphEdges
	}
	if maxEdges > MaxSubgraphEdges {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "maxEdges must be <= %d", MaxSubgraphEdges)
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	if sid := strings.TrimSpace(req.ScenarioID); sid != "" {
		scCtx, serr := s.WithScenario(ctx, ont.APIName, sid, c)
		if serr != nil {
			return nil, serr
		}
		ctx = scCtx
	}

	resolved := make([]resolvedMotifHop, len(req.Hops))
	var checkedFields []objstore.QueryField
	for i, hop := range req.Hops {
		if i > 0 && strings.TrimSpace(hop.FromType) != strings.TrimSpace(req.Hops[i-1].ToType) {
			return nil, apperr.BadRequest("INVALID_GRAPH_QUERY",
				"hops[%d].fromType %q must equal hops[%d].toType %q", i, hop.FromType, i-1, req.Hops[i-1].ToType)
		}
		rh, rerr := resolveMotifHopTraversals(ont, hop, i)
		if rerr != nil {
			return nil, rerr
		}
		resolved[i] = rh
		if hop.NodeWhere != nil {
			qf, qerr := objstore.QueryFields(ont, rh.toOT.APIName, hop.NodeWhere, nil)
			if qerr != nil {
				return nil, queryErr(qerr)
			}
			checkedFields = append(checkedFields, qf...)
		}
	}
	startType := strings.TrimSpace(req.Hops[0].FromType)
	startOT := ont.ObjectTypes[startType]
	if req.StartWhere != nil {
		qf, qerr := objstore.QueryFields(ont, startType, req.StartWhere, nil)
		if qerr != nil {
			return nil, queryErr(qerr)
		}
		checkedFields = append(checkedFields, qf...)
	}
	if len(checkedFields) > 0 {
		if _, ferr := s.checkFieldsWithScope(ctx, c, ont, checkedFields); ferr != nil {
			return nil, ferr
		}
	}

	// Fast path: push fully materialized motifs down into PostgreSQL multi-hop JOIN SQL
	// (no 10,000-node in-memory BFS cap; automatically enforces RLS, dual-mode Markings,
	// RestrictedView, OpenFGA VisMap, CoW Scenario overlays, and cycle avoidance).
	if sqlRes, handled, serr := s.tryMatchGraphMotifsSQL(ctx, c, ont, req, resolved, limit); handled {
		return sqlRes, serr
	}

	// Collect hop-0 candidate nodes.
	var startKeys []graphNodeKey
	var startViews map[graphNodeKey]*ObjectView
	if len(req.Seeds) > 0 || req.ObjectSet != nil {
		rawKeys, rawViews, serr := s.resolveSubgraphSeeds(ctx, c, ont, req.OntologyVersion, req.Seeds, req.ObjectSet, maxNodes)
		if serr != nil {
			return nil, serr
		}
		startViews = make(map[graphNodeKey]*ObjectView, len(rawKeys))
		for _, k := range rawKeys {
			if k.typ != startType {
				continue
			}
			v := rawViews[k]
			ok, merr := matchViewWhereSecurityTrimmed(startOT, v, req.StartWhere)
			if merr != nil {
				return nil, queryErr(merr)
			}
			if ok {
				startKeys = append(startKeys, k)
				startViews[k] = v
			}
		}
	} else {
		startViews = map[graphNodeKey]*ObjectView{}
		var token string
		for {
			rem := maxNodes + 1 - len(startViews)
			if rem <= 0 {
				return nil, apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
					"motif exploration exceeds maximum %d visible nodes; add startWhere or seeds", maxNodes)
			}
			ps := MaxPageSize
			if rem < ps {
				ps = rem
			}
			page, serr := s.Search(ctx, c, startType, SearchRequest{
				Where:           req.StartWhere,
				PageSize:        ps,
				PageToken:       token,
				OntologyVersion: req.OntologyVersion,
			})
			if serr != nil {
				return nil, serr
			}
			for i := range page.Data {
				v := page.Data[i]
				k := graphNodeKey{typ: startType, pk: v.PK}
				if _, seen := startViews[k]; seen {
					continue
				}
				if len(startViews)+1 > maxNodes {
					return nil, apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
						"motif exploration exceeds maximum %d visible nodes; add startWhere or seeds", maxNodes)
				}
				cp := v
				startViews[k] = &cp
				startKeys = append(startKeys, k)
			}
			if page.NextPageToken == "" {
				break
			}
			token = page.NextPageToken
		}
		sort.Slice(startKeys, func(i, j int) bool { return startKeys[i].pk < startKeys[j].pk })
	}

	exploredNodes := make(map[graphNodeKey]*ObjectView, len(startViews))
	for k, v := range startViews {
		exploredNodes[k] = v
	}
	exploredEdges := map[graphEdgeKey]bool{}

	type cachedNeighborsKey struct {
		node graphNodeKey
		nav  string
	}
	nbrCache := map[cachedNeighborsKey][]ObjectView{}

	nodeFromView := func(typ string, v *ObjectView) GraphPathNode {
		ot := ont.ObjectTypes[typ]
		return GraphPathNode{
			ObjectType: typ,
			PK:         v.PK,
			Title:      objectTitle(ot, v.Properties, v.PK),
			Properties: v.Properties,
			Redacted:   v.Redacted,
			Markings:   v.Markings,
		}
	}

	matches := make([]GraphMotifMatch, 0, min(limit, 32))
	truncated := false

	var dfs func(hopIdx int, curKey graphNodeKey, curNodes []GraphPathNode, curEdges []GraphPathEdge, inPath map[graphNodeKey]bool) error
	dfs = func(hopIdx int, curKey graphNodeKey, curNodes []GraphPathNode, curEdges []GraphPathEdge, inPath map[graphNodeKey]bool) error {
		if len(matches) >= limit {
			truncated = true
			return nil
		}
		if hopIdx == len(resolved) {
			matches = append(matches, GraphMotifMatch{
				Nodes: slices.Clone(curNodes),
				Edges: slices.Clone(curEdges),
			})
			return nil
		}
		rh := resolved[hopIdx]
		for _, tr := range rh.traverses {
			ck := cachedNeighborsKey{node: curKey, nav: tr.navName}
			nbrs, cached := nbrCache[ck]
			if !cached {
				page, lerr := s.Links(ctx, c, req.OntologyVersion, curKey.typ, curKey.pk, tr.navName, MaxPageSize)
				if lerr != nil {
					if isNotFoundOrForbidden(lerr) {
						nbrCache[ck] = nil
						continue
					}
					return lerr
				}
				nbrs = page.Data
				nbrCache[ck] = nbrs
			}
			lt := ont.LinkTypes[tr.linkType]
			for i := range nbrs {
				nv := nbrs[i]
				nk := graphNodeKey{typ: tr.targetType, pk: nv.PK}
				if _, seen := exploredNodes[nk]; !seen {
					if len(exploredNodes)+1 > maxNodes {
						return apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
							"motif exploration exceeds maximum %d visible nodes; add nodeWhere or seeds", maxNodes)
					}
					cp := nv
					exploredNodes[nk] = &cp
				}
				ek := graphEdgeKey{fromTyp: curKey.typ, fromPK: curKey.pk, toTyp: nk.typ, toPK: nk.pk, linkType: tr.linkType}
				if !exploredEdges[ek] {
					if len(exploredEdges)+1 > maxEdges {
						return apperr.New(http.StatusUnprocessableEntity, "GRAPH_SUBGRAPH_LIMIT_EXCEEDED",
							"motif exploration exceeds maximum %d visible edges; narrow motif constraints", maxEdges)
					}
					exploredEdges[ek] = true
				}
				if !req.AllowCycles && inPath[nk] {
					continue
				}
				okNode, merr := matchViewWhereSecurityTrimmed(rh.toOT, &nv, rh.hop.NodeWhere)
				if merr != nil {
					return queryErr(merr)
				}
				if !okNode {
					continue
				}
				if rh.hop.EdgeWhere != nil {
					okEdge, eerr := matchEdgeWhereSecurityTrimmed(lt, &nv, rh.hop.EdgeWhere)
					if eerr != nil {
						return queryErr(eerr)
					}
					if !okEdge {
						continue
					}
				}
				edge := GraphPathEdge{
					FromObjectType: curKey.typ,
					FromPK:         curKey.pk,
					ToObjectType:   nk.typ,
					ToPK:           nk.pk,
					LinkType:       tr.linkType,
					NavName:        tr.navName,
				}
				wasInPath := inPath[nk]
				inPath[nk] = true
				if err := dfs(
					hopIdx+1,
					nk,
					append(curNodes, nodeFromView(nk.typ, &nv)),
					append(curEdges, edge),
					inPath,
				); err != nil {
					return err
				}
				if !wasInPath {
					delete(inPath, nk)
				}
				if truncated {
					return nil
				}
			}
		}
		return nil
	}

	for _, sk := range startKeys {
		if len(matches) >= limit {
			truncated = true
			break
		}
		sv := startViews[sk]
		inPath := map[graphNodeKey]bool{sk: true}
		if err := dfs(0, sk, []GraphPathNode{nodeFromView(sk.typ, sv)}, nil, inPath); err != nil {
			return nil, err
		}
	}

	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}
	return &GraphMotifResult{
		OntologyVersion: ont.Version,
		ScenarioID:      scenarioID,
		MatchCount:      len(matches),
		Truncated:       truncated,
		ExploredNodes:   len(exploredNodes),
		ExploredEdges:   len(exploredEdges),
		Paths:           matches,
	}, nil
}

func (h *Handler) graphAnalytics(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req GraphAnalyticsRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.AnalyzeGraphTopology(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GRAPH_ANALYTICS", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "GRAPH_ANALYTICS",
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: res.NodeCount,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"edgeCount":      res.EdgeCount,
			"componentCount": res.ComponentCount,
			"scenarioId":     res.ScenarioID,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) graphMotifs(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req GraphMotifRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.OntologyVersion == nil {
		v, err := versionParam(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		req.OntologyVersion = v
	}
	res, err := h.Service.MatchGraphMotifs(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GRAPH_MOTIFS", "", "", err)
		httpx.WriteError(w, r, err)
		return
	}
	firstType := ""
	if len(req.Hops) > 0 {
		firstType = req.Hops[0].FromType
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "GRAPH_MOTIFS",
		ObjectType:    firstType,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: res.MatchCount,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"hops":          len(req.Hops),
			"exploredNodes": res.ExploredNodes,
			"exploredEdges": res.ExploredEdges,
			"scenarioId":    res.ScenarioID,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
