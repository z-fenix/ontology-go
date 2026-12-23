package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxGraphHops bounds BFS shortest-path depth to prevent combinatorial explosions.
	MaxGraphHops = 5
	// DefaultGraphHops is used when the caller omits maxHops.
	DefaultGraphHops = 4
	// MaxGraphVisited caps total visited nodes per shortest-path query to guard against hub-node OOM.
	MaxGraphVisited = 2000
	// MaxGraphTimelineNodes caps how many nodes can be merged into one timeline playback query.
	MaxGraphTimelineNodes = 50
	// MaxGraphTimelineEvents caps total timeline events returned in one response.
	MaxGraphTimelineEvents = 500
)

// GraphNodeRef identifies one ontology object in graph algorithms.
type GraphNodeRef struct {
	ObjectType string `json:"objectType"`
	PK         string `json:"pk"`
}

// ShortestPathRequest finds a security-trimmed shortest path between two objects.
type ShortestPathRequest struct {
	From            GraphNodeRef `json:"from"`
	To              GraphNodeRef `json:"to"`
	MaxHops         int          `json:"maxHops,omitempty"`
	MaxVisited      int          `json:"maxVisited,omitempty"`
	LinkTypes       []string     `json:"linkTypes,omitempty"`
	AsOf            string       `json:"asOf,omitempty"`
	OntologyVersion *int64       `json:"ontologyVersion,omitempty"`
}

// GraphPathNode is one security-trimmed node along a shortest path.
type GraphPathNode struct {
	ObjectType string         `json:"objectType"`
	PK         string         `json:"pk"`
	Title      string         `json:"title"`
	Properties map[string]any `json:"properties,omitempty"`
	Redacted   []string       `json:"__redacted,omitempty"`
	Markings   []string       `json:"markings,omitempty"`
}

// GraphPathEdge is one traversed relationship step along a shortest path.
type GraphPathEdge struct {
	FromObjectType string `json:"fromObjectType"`
	FromPK         string `json:"fromPk"`
	ToObjectType   string `json:"toObjectType"`
	ToPK           string `json:"toPk"`
	LinkType       string `json:"linkType"`
	NavName        string `json:"navName"`
}

// ShortestPathResult is returned by POST /api/v1/ontologies/{ont}/graph/shortestPath.
type ShortestPathResult struct {
	Found           bool            `json:"found"`
	Hops            int             `json:"hops"`
	VisitedCount    int             `json:"visitedCount"`
	Path            []GraphPathNode `json:"path"`
	Edges           []GraphPathEdge `json:"edges"`
	AsOf            string          `json:"asOf,omitempty"`
	OntologyVersion int64           `json:"ontologyVersion"`
}

// GraphTimelineRequest fetches merged chronological state transitions for selected graph nodes.
type GraphTimelineRequest struct {
	Nodes           []GraphNodeRef `json:"nodes"`
	From            string         `json:"from,omitempty"`
	To              string         `json:"to,omitempty"`
	Limit           int            `json:"limit,omitempty"`
	OntologyVersion *int64         `json:"ontologyVersion,omitempty"`
}

// GraphTimelineEvent is one security-trimmed historical frame for timeline playback.
type GraphTimelineEvent struct {
	Timestamp     time.Time      `json:"timestamp"`
	ObjectType    string         `json:"objectType"`
	PK            string         `json:"pk"`
	Title         string         `json:"title"`
	Version       int64          `json:"version"`
	Op            string         `json:"op"`
	Source        string         `json:"source"`
	Actor         string         `json:"actor"`
	ActionRID     string         `json:"actionRid,omitempty"`
	ChangedFields []string       `json:"changedFields"`
	Properties    map[string]any `json:"properties,omitempty"`
	Redacted      []string       `json:"__redacted,omitempty"`
}

// GraphTimelineResult is returned by POST /api/v1/ontologies/{ont}/graph/timeline.
type GraphTimelineResult struct {
	Events          []GraphTimelineEvent `json:"events"`
	NodeCount       int                  `json:"nodeCount"`
	From            string               `json:"from,omitempty"`
	To              string               `json:"to,omitempty"`
	OntologyVersion int64                `json:"ontologyVersion"`
}

func objectTitle(ot *spec.ObjectType, props map[string]any, pk string) string {
	if ot != nil && ot.TitleProperty != "" && props != nil {
		if v, ok := props[ot.TitleProperty]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" {
				return s
			}
		}
	}
	return pk
}

type linkTraversal struct {
	linkType   string
	navName    string
	targetType string
}

func outgoingTraversals(ont *spec.CompiledOntology, objType string, allowed map[string]bool) []linkTraversal {
	if ont == nil {
		return nil
	}
	names := make([]string, 0, len(ont.LinkTypes))
	for name := range ont.LinkTypes {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []linkTraversal
	for _, name := range names {
		lt := ont.LinkTypes[name]
		if lt == nil {
			continue
		}
		if lt.From.ObjectType == objType && lt.From.APIName != "" {
			if len(allowed) == 0 || allowed[lt.APIName] || allowed[lt.From.APIName] {
				out = append(out, linkTraversal{
					linkType:   lt.APIName,
					navName:    lt.From.APIName,
					targetType: lt.To.ObjectType,
				})
			}
		}
		if lt.To.ObjectType == objType && lt.To.APIName != "" {
			if len(allowed) == 0 || allowed[lt.APIName] || allowed[lt.To.APIName] {
				out = append(out, linkTraversal{
					linkType:   lt.APIName,
					navName:    lt.To.APIName,
					targetType: lt.From.ObjectType,
				})
			}
		}
	}
	return out
}

// ShortestPath executes a permission-trimmed BFS shortest-path search between two ontology objects.
// Every single hop enforces OpenFGA, Restricted Views, CBAC Markings, and Scenario overlays.
func (s *Service) ShortestPath(ctx context.Context, c Caller, req ShortestPathRequest) (*ShortestPathResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if strings.TrimSpace(req.From.ObjectType) == "" || strings.TrimSpace(req.From.PK) == "" ||
		strings.TrimSpace(req.To.ObjectType) == "" || strings.TrimSpace(req.To.PK) == "" {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "from and to objectType and pk are required")
	}
	maxHops := req.MaxHops
	if maxHops == 0 {
		maxHops = DefaultGraphHops
	}
	if maxHops < 1 || maxHops > MaxGraphHops {
		return nil, apperr.BadRequest("INVALID_GRAPH_QUERY", "maxHops must be between 1 and %d", MaxGraphHops)
	}
	maxVisited := req.MaxVisited
	if maxVisited <= 0 || maxVisited > MaxGraphVisited {
		maxVisited = MaxGraphVisited
	}
	var asOf *time.Time
	if strings.TrimSpace(req.AsOf) != "" {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(req.AsOf))
		if err != nil {
			return nil, apperr.BadRequest("INVALID_TIMESTAMP", "asOf must be RFC3339: %v", err)
		}
		utc := parsed.UTC()
		asOf = &utc
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	fromOT, err := objectType(ont, req.From.ObjectType)
	if err != nil {
		return nil, err
	}
	toOT, err := objectType(ont, req.To.ObjectType)
	if err != nil {
		return nil, err
	}

	fetchNode := func(typ, pk string) (*ObjectView, error) {
		if asOf != nil {
			v, _, err := s.GetAt(ctx, c, req.OntologyVersion, typ, pk, *asOf)
			return v, err
		}
		v, _, err := s.Get(ctx, c, req.OntologyVersion, typ, pk)
		return v, err
	}

	startView, err := fetchNode(req.From.ObjectType, req.From.PK)
	if err != nil {
		return nil, err
	}
	endView, err := fetchNode(req.To.ObjectType, req.To.PK)
	if err != nil {
		return nil, err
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

	res := &ShortestPathResult{
		Found:           false,
		Path:            []GraphPathNode{},
		Edges:           []GraphPathEdge{},
		OntologyVersion: ont.Version,
	}
	if asOf != nil {
		res.AsOf = asOf.Format(time.RFC3339)
	}
	if req.From.ObjectType == req.To.ObjectType && req.From.PK == req.To.PK {
		res.Found = true
		res.Hops = 0
		res.VisitedCount = 1
		res.Path = []GraphPathNode{nodeFromView(fromOT.APIName, startView)}
		return res, nil
	}

	allowedLinks := map[string]bool{}
	for _, lt := range req.LinkTypes {
		if trimmed := strings.TrimSpace(lt); trimmed != "" {
			allowedLinks[trimmed] = true
		}
	}

	type nodeKey struct {
		typ string
		pk  string
	}
	type parentStep struct {
		prev nodeKey
		edge GraphPathEdge
	}
	type queueItem struct {
		key   nodeKey
		depth int
	}

	startKey := nodeKey{typ: fromOT.APIName, pk: startView.PK}
	targetKey := nodeKey{typ: toOT.APIName, pk: endView.PK}

	visited := map[nodeKey]*ObjectView{startKey: startView}
	parent := map[nodeKey]parentStep{}
	queue := []queueItem{{key: startKey, depth: 0}}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth >= maxHops {
			continue
		}
		traversals := outgoingTraversals(ont, cur.key.typ, allowedLinks)
		for _, tr := range traversals {
			page, err := s.Links(ctx, c, req.OntologyVersion, cur.key.typ, cur.key.pk, tr.navName, 200)
			if err != nil {
				// Skip links whose target type is inaccessible to caller without leaking details.
				if isForbiddenErr(err) {
					continue
				}
				return nil, err
			}
			for i := range page.Data {
				nbrView := page.Data[i]
				nbrKey := nodeKey{typ: tr.targetType, pk: nbrView.PK}
				if _, seen := visited[nbrKey]; seen {
					continue
				}
				if asOf != nil {
					histView, herr := fetchNode(nbrKey.typ, nbrKey.pk)
					if herr != nil {
						continue
					}
					nbrView = *histView
				}
				if len(visited)+1 > maxVisited {
					return nil, apperr.New(http.StatusUnprocessableEntity, "GRAPH_TRAVERSAL_LIMIT_EXCEEDED",
						"graph traversal exceeded maxVisited limit (%d nodes); narrow linkTypes or reduce maxHops", maxVisited)
				}
				cp := nbrView
				visited[nbrKey] = &cp
				parent[nbrKey] = parentStep{
					prev: cur.key,
					edge: GraphPathEdge{
						FromObjectType: cur.key.typ,
						FromPK:         cur.key.pk,
						ToObjectType:   nbrKey.typ,
						ToPK:           nbrKey.pk,
						LinkType:       tr.linkType,
						NavName:        tr.navName,
					},
				}
				if nbrKey == targetKey {
					// Reconstruct shortest path start -> target.
					var revKeys []nodeKey
					var revEdges []GraphPathEdge
					walk := targetKey
					for walk != startKey {
						revKeys = append(revKeys, walk)
						st := parent[walk]
						revEdges = append(revEdges, st.edge)
						walk = st.prev
					}
					revKeys = append(revKeys, startKey)
					slices.Reverse(revKeys)
					slices.Reverse(revEdges)

					pathNodes := make([]GraphPathNode, 0, len(revKeys))
					for _, k := range revKeys {
						pathNodes = append(pathNodes, nodeFromView(k.typ, visited[k]))
					}
					res.Found = true
					res.Hops = len(revEdges)
					res.VisitedCount = len(visited)
					res.Path = pathNodes
					res.Edges = revEdges
					return res, nil
				}
				queue = append(queue, queueItem{key: nbrKey, depth: cur.depth + 1})
			}
		}
	}

	res.VisitedCount = len(visited)
	return res, nil
}

// GraphTimeline collects chronological state evolution frames for up to MaxGraphTimelineNodes visible objects.
func (s *Service) GraphTimeline(ctx context.Context, c Caller, req GraphTimelineRequest) (*GraphTimelineResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if len(req.Nodes) == 0 {
		return nil, apperr.BadRequest("INVALID_TIMELINE_QUERY", "at least one node is required")
	}
	if len(req.Nodes) > MaxGraphTimelineNodes {
		return nil, apperr.BadRequest("INVALID_TIMELINE_QUERY", "at most %d nodes may be queried in one timeline", MaxGraphTimelineNodes)
	}
	var fromTS, toTS *time.Time
	if strings.TrimSpace(req.From) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(req.From))
		if err != nil {
			return nil, apperr.BadRequest("INVALID_TIMESTAMP", "from must be RFC3339: %v", err)
		}
		u := t.UTC()
		fromTS = &u
	}
	if strings.TrimSpace(req.To) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(req.To))
		if err != nil {
			return nil, apperr.BadRequest("INVALID_TIMESTAMP", "to must be RFC3339: %v", err)
		}
		u := t.UTC()
		toTS = &u
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 120
	}
	if limit > MaxGraphTimelineEvents {
		limit = MaxGraphTimelineEvents
	}

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}

	seenNode := map[string]bool{}
	var events []GraphTimelineEvent
	visibleNodes := 0
	for _, nr := range req.Nodes {
		typ := strings.TrimSpace(nr.ObjectType)
		pk := strings.TrimSpace(nr.PK)
		if typ == "" || pk == "" {
			continue
		}
		key := typ + "\x00" + pk
		if seenNode[key] {
			continue
		}
		seenNode[key] = true
		ot := ont.ObjectTypes[typ]
		if ot == nil {
			continue
		}
		hist, herr := s.History(ctx, c, req.OntologyVersion, typ, pk, 50)
		if herr != nil {
			// If history store isn't configured, fall back cleanly to current object state when visible.
			if ae := apperr.As(herr); ae != nil && ae.Code == "HISTORY_UNAVAILABLE" {
				cur, _, gerr := s.Get(ctx, c, req.OntologyVersion, typ, pk)
				if gerr != nil || cur == nil {
					continue
				}
				visibleNodes++
				events = append(events, GraphTimelineEvent{
					Timestamp:  time.Now().UTC(),
					ObjectType: typ,
					PK:         cur.PK,
					Title:      objectTitle(ot, cur.Properties, cur.PK),
					Version:    cur.Version,
					Op:         "CURRENT",
					Source:     "LIVE",
					Properties: cur.Properties,
					Redacted:   cur.Redacted,
				})
				continue
			}
			// Hidden or missing nodes are silently skipped to avoid existence leaks.
			continue
		}
		visibleNodes++
		for _, snap := range hist.Snapshots {
			if fromTS != nil && snap.RecordedAt.Before(*fromTS) {
				continue
			}
			if toTS != nil && snap.RecordedAt.After(*toTS) {
				continue
			}
			props := snap.AfterProps
			if props == nil {
				props = snap.BeforeProps
			}
			events = append(events, GraphTimelineEvent{
				Timestamp:     snap.RecordedAt,
				ObjectType:    typ,
				PK:            pk,
				Title:         objectTitle(ot, props, pk),
				Version:       snap.Version,
				Op:            snap.Op,
				Source:        snap.Source,
				Actor:         snap.Actor,
				ActionRID:     snap.ActionRID,
				ChangedFields: snap.ChangedFields,
				Properties:    props,
				Redacted:      snap.Redacted,
			})
		}
	}

	sort.Slice(events, func(i, j int) bool {
		if !events[i].Timestamp.Equal(events[j].Timestamp) {
			return events[i].Timestamp.Before(events[j].Timestamp)
		}
		if events[i].ObjectType != events[j].ObjectType {
			return events[i].ObjectType < events[j].ObjectType
		}
		return events[i].PK < events[j].PK
	})
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	if events == nil {
		events = []GraphTimelineEvent{}
	}
	out := &GraphTimelineResult{
		Events:          events,
		NodeCount:       visibleNodes,
		OntologyVersion: ont.Version,
	}
	if fromTS != nil {
		out.From = fromTS.Format(time.RFC3339)
	}
	if toTS != nil {
		out.To = toTS.Format(time.RFC3339)
	}
	return out, nil
}

// ---------- Persisted Vertex Graph Views (with PG 19 strict RLS & sharing ACL) ----------

// VertexGraphViewShare grants one user or group VIEWER, EDITOR, or OWNER access to a VertexGraphView.
type VertexGraphViewShare = SavedObjectSetShare

// VertexGraphView persists a shareable Vertex graph workspace (node coordinates, active links, layout,
// optional asOf time-slice, and filters). Opening a shared view always reloads nodes under the viewer's permissions.
type VertexGraphView struct {
	ID          string                 `json:"viewId"`
	OrgID       string                 `json:"orgId,omitempty"`
	Ontology    string                 `json:"ontology"`
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Tags        []string               `json:"tags"`
	Visibility  string                 `json:"visibility"` // PRIVATE | SHARED | ORG
	State       map[string]any         `json:"state"`
	CreatedBy   string                 `json:"createdBy"`
	UpdatedBy   string                 `json:"updatedBy,omitempty"`
	CreatedAt   time.Time              `json:"createdAt"`
	UpdatedAt   time.Time              `json:"updatedAt"`
	MyRole      string                 `json:"myRole,omitempty"`
	Shares      []VertexGraphViewShare `json:"shares,omitempty"`
}

// CreateVertexGraphViewRequest creates a persisted Vertex graph view.
type CreateVertexGraphViewRequest struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Visibility  string                 `json:"visibility,omitempty"`
	State       map[string]any         `json:"state"`
	Shares      []VertexGraphViewShare `json:"shares,omitempty"`
}

// UpdateVertexGraphViewRequest updates an existing Vertex graph view.
type UpdateVertexGraphViewRequest struct {
	Name        *string         `json:"name,omitempty"`
	Description *string         `json:"description,omitempty"`
	Tags        *[]string       `json:"tags,omitempty"`
	Visibility  *string         `json:"visibility,omitempty"`
	State       *map[string]any `json:"state,omitempty"`
}

// VertexGraphViewFilter filters visible Vertex graph views.
type VertexGraphViewFilter struct {
	Search     string
	Visibility string
}

// VertexGraphViewStore persists Vertex graph views and their share ACLs.
type VertexGraphViewStore interface {
	CreateVertexGraphView(ctx context.Context, rec VertexGraphView, shares []VertexGraphViewShare) error
	GetVertexGraphView(ctx context.Context, ontology, id string) (*VertexGraphView, []VertexGraphViewShare, error)
	ListVertexGraphViews(ctx context.Context, ontology string) ([]VertexGraphView, map[string][]VertexGraphViewShare, error)
	UpdateVertexGraphView(ctx context.Context, rec VertexGraphView) error
	DeleteVertexGraphView(ctx context.Context, ontology, id string) error
	ReplaceVertexGraphViewShares(ctx context.Context, ontology, id string, shares []VertexGraphViewShare) error
}

func newVertexGraphViewID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "vgv_" + hex.EncodeToString(b[:])
}

func (s *Service) graphViewStore() VertexGraphViewStore {
	if st, ok := s.objectSetStore().(VertexGraphViewStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

func (s *Service) effectiveGraphViewRole(rec *VertexGraphView, shares []VertexGraphViewShare, c Caller) string {
	if rec == nil {
		return ""
	}
	if c.ID != "" && (rec.CreatedBy == c.ID || s.isSavedSetAdmin(c)) {
		return ShareRoleOwner
	}
	best := ""
	for _, sh := range shares {
		matched := false
		switch sh.PrincipalKind {
		case SharePrincipalUser:
			matched = c.ID != "" && sh.PrincipalID == c.ID
		case SharePrincipalGroup:
			matched = slices.Contains(c.Groups, sh.PrincipalID)
		}
		if matched && roleRank(sh.Role) > roleRank(best) {
			best = sh.Role
		}
	}
	if best != "" {
		return best
	}
	if rec.Visibility == SavedVisibilityOrg {
		return ShareRoleViewer
	}
	return ""
}

// ---------- In-memory VertexGraphViewStore on MemObjectSetStore ----------

func (m *MemObjectSetStore) ensureGraphViewMaps() {
	if m.graphViews == nil {
		m.graphViews = map[string]VertexGraphView{}
	}
	if m.graphViewShares == nil {
		m.graphViewShares = map[string][]VertexGraphViewShare{}
	}
}

func (m *MemObjectSetStore) CreateVertexGraphView(ctx context.Context, rec VertexGraphView, shares []VertexGraphViewShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureGraphViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	m.graphViews[k] = rec
	m.graphViewShares[k] = append([]VertexGraphViewShare(nil), shares...)
	return nil
}

func (m *MemObjectSetStore) GetVertexGraphView(ctx context.Context, ontology, id string) (*VertexGraphView, []VertexGraphViewShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureGraphViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	rec, ok := m.graphViews[k]
	if !ok {
		return nil, nil, apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	cp := rec
	return &cp, append([]VertexGraphViewShare(nil), m.graphViewShares[k]...), nil
}

func (m *MemObjectSetStore) ListVertexGraphViews(ctx context.Context, ontology string) ([]VertexGraphView, map[string][]VertexGraphViewShare, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureGraphViewMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var out []VertexGraphView
	sharesMap := map[string][]VertexGraphViewShare{}
	for k, rec := range m.graphViews {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		out = append(out, rec)
		sharesMap[rec.ID] = append([]VertexGraphViewShare(nil), m.graphViewShares[k]...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, sharesMap, nil
}

func (m *MemObjectSetStore) UpdateVertexGraphView(ctx context.Context, rec VertexGraphView) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureGraphViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + rec.Ontology + "\x00" + rec.ID
	if _, ok := m.graphViews[k]; !ok {
		return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", rec.ID)
	}
	m.graphViews[k] = rec
	return nil
}

func (m *MemObjectSetStore) DeleteVertexGraphView(ctx context.Context, ontology, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureGraphViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.graphViews[k]; !ok {
		return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	delete(m.graphViews, k)
	delete(m.graphViewShares, k)
	return nil
}

func (m *MemObjectSetStore) ReplaceVertexGraphViewShares(ctx context.Context, ontology, id string, shares []VertexGraphViewShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureGraphViewMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	if _, ok := m.graphViews[k]; !ok {
		return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	m.graphViewShares[k] = append([]VertexGraphViewShare(nil), shares...)
	return nil
}

// ---------- PostgreSQL 19 strict-RLS VertexGraphViewStore on PGObjectSetStore ----------

func (p *PGObjectSetStore) CreateVertexGraphView(ctx context.Context, rec VertexGraphView, shares []VertexGraphViewShare) error {
	stateRaw, err := json.Marshal(rec.State)
	if err != nil {
		return err
	}
	orgID := tenant.OrgFrom(ctx)
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `
INSERT INTO query.vertex_graph_view
  (id, org_id, ontology, name, description, tags, visibility, state_json, created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12)`,
			rec.ID, orgID, rec.Ontology, rec.Name, rec.Description, tags,
			rec.Visibility, string(stateRaw), rec.CreatedBy, rec.UpdatedBy, rec.CreatedAt, rec.UpdatedAt)
		if err != nil {
			return err
		}
		for _, sh := range shares {
			_, err := db.Exec(ctx, `
INSERT INTO query.vertex_graph_view_share (view_id, org_id, principal_kind, principal_id, role, granted_by)
VALUES ($1, $2, $3, $4, $5, $6)`,
				rec.ID, orgID, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *PGObjectSetStore) GetVertexGraphView(ctx context.Context, ontology, id string) (*VertexGraphView, []VertexGraphViewShare, error) {
	var rec VertexGraphView
	var shares []VertexGraphViewShare
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		var stateRaw []byte
		err := db.QueryRow(ctx, `
SELECT id, org_id, ontology, name, description, tags, visibility, state_json, created_by, updated_by, created_at, updated_at
FROM query.vertex_graph_view
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id).Scan(
			&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Name, &rec.Description, &rec.Tags,
			&rec.Visibility, &stateRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
		}
		if err != nil {
			return err
		}
		if rec.Tags == nil {
			rec.Tags = []string{}
		}
		rec.State = map[string]any{}
		if len(stateRaw) > 0 {
			_ = json.Unmarshal(stateRaw, &rec.State)
		}
		rows, err := db.Query(ctx, `
SELECT principal_kind, principal_id, role, granted_by, created_at
FROM query.vertex_graph_view_share
WHERE org_id = $1 AND view_id = $2
ORDER BY principal_kind, principal_id`, orgID, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sh VertexGraphViewShare
			if err := rows.Scan(&sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			shares = append(shares, sh)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, err
	}
	return &rec, shares, nil
}

func (p *PGObjectSetStore) ListVertexGraphViews(ctx context.Context, ontology string) ([]VertexGraphView, map[string][]VertexGraphViewShare, error) {
	var out []VertexGraphView
	sharesMap := map[string][]VertexGraphViewShare{}
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, name, description, tags, visibility, state_json, created_by, updated_by, created_at, updated_at
FROM query.vertex_graph_view
WHERE org_id = $1 AND ontology = $2
ORDER BY updated_at DESC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rec VertexGraphView
			var stateRaw []byte
			if err := rows.Scan(&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Name, &rec.Description, &rec.Tags,
				&rec.Visibility, &stateRaw, &rec.CreatedBy, &rec.UpdatedBy, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
				return err
			}
			if rec.Tags == nil {
				rec.Tags = []string{}
			}
			rec.State = map[string]any{}
			if len(stateRaw) > 0 {
				_ = json.Unmarshal(stateRaw, &rec.State)
			}
			out = append(out, rec)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		srows, err := db.Query(ctx, `
SELECT s.view_id, s.principal_kind, s.principal_id, s.role, s.granted_by, s.created_at
FROM query.vertex_graph_view_share s
JOIN query.vertex_graph_view v ON v.id = s.view_id AND v.org_id = s.org_id
WHERE s.org_id = $1 AND v.ontology = $2
ORDER BY s.view_id, s.principal_kind, s.principal_id`, orgID, ontology)
		if err != nil {
			return err
		}
		defer srows.Close()
		for srows.Next() {
			var vid string
			var sh VertexGraphViewShare
			if err := srows.Scan(&vid, &sh.PrincipalKind, &sh.PrincipalID, &sh.Role, &sh.GrantedBy, &sh.CreatedAt); err != nil {
				return err
			}
			sharesMap[vid] = append(sharesMap[vid], sh)
		}
		return srows.Err()
	})
	return out, sharesMap, err
}

func (p *PGObjectSetStore) UpdateVertexGraphView(ctx context.Context, rec VertexGraphView) error {
	stateRaw, err := json.Marshal(rec.State)
	if err != nil {
		return err
	}
	orgID := tenant.OrgFrom(ctx)
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
UPDATE query.vertex_graph_view
SET name = $4, description = $5, tags = $6, visibility = $7, state_json = $8::jsonb, updated_by = $9, updated_at = $10
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, rec.Ontology, rec.ID, rec.Name, rec.Description, tags,
			rec.Visibility, string(stateRaw), rec.UpdatedBy, rec.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", rec.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteVertexGraphView(ctx context.Context, ontology, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
DELETE FROM query.vertex_graph_view
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
		}
		return nil
	})
}

func (p *PGObjectSetStore) ReplaceVertexGraphViewShares(ctx context.Context, ontology, id string, shares []VertexGraphViewShare) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		var exists bool
		if err := db.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM query.vertex_graph_view WHERE org_id = $1 AND ontology = $2 AND id = $3)`,
			orgID, ontology, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
		}
		if _, err := db.Exec(ctx, `DELETE FROM query.vertex_graph_view_share WHERE org_id = $1 AND view_id = $2`, orgID, id); err != nil {
			return err
		}
		for _, sh := range shares {
			if _, err := db.Exec(ctx, `
INSERT INTO query.vertex_graph_view_share (view_id, org_id, principal_kind, principal_id, role, granted_by)
VALUES ($1, $2, $3, $4, $5, $6)`,
				id, orgID, sh.PrincipalKind, sh.PrincipalID, sh.Role, sh.GrantedBy); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---------- Service Methods for VertexGraphView ----------

func (s *Service) CreateVertexGraphView(ctx context.Context, c Caller, req CreateVertexGraphViewRequest) (*VertexGraphView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, apperr.BadRequest("INVALID_GRAPH_VIEW", "graph view name is required")
	}
	shares, err := normalizeShares(req.Shares, c.ID)
	if err != nil {
		return nil, err
	}
	vis, err := normalizeVisibility(req.Visibility, len(shares) > 0)
	if err != nil {
		return nil, err
	}
	state := req.State
	if state == nil {
		state = map[string]any{}
	}
	now := time.Now().UTC()
	rec := VertexGraphView{
		ID:          newVertexGraphViewID(),
		OrgID:       tenant.OrgFrom(ctx),
		Ontology:    ont.APIName,
		Name:        name,
		Description: strings.TrimSpace(req.Description),
		Tags:        dedupeStrings(req.Tags),
		Visibility:  vis,
		State:       state,
		CreatedBy:   c.ID,
		UpdatedBy:   c.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
		MyRole:      ShareRoleOwner,
		Shares:      shares,
	}
	if err := s.graphViewStore().CreateVertexGraphView(ctx, rec, shares); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Service) ListVertexGraphViews(ctx context.Context, c Caller, f VertexGraphViewFilter) ([]VertexGraphView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	all, sharesByID, err := s.graphViewStore().ListVertexGraphViews(ctx, ont.APIName)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(f.Search))
	visFilter := strings.ToUpper(strings.TrimSpace(f.Visibility))
	out := make([]VertexGraphView, 0, len(all))
	for _, rec := range all {
		shares := sharesByID[rec.ID]
		role := s.effectiveGraphViewRole(&rec, shares, c)
		if role == "" {
			continue
		}
		if visFilter != "" && rec.Visibility != visFilter {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(rec.Name), q) && !strings.Contains(strings.ToLower(rec.Description), q) {
			continue
		}
		rec.MyRole = role
		if role == ShareRoleOwner {
			rec.Shares = shares
		}
		out = append(out, rec)
	}
	return out, nil
}

func (s *Service) GetVertexGraphView(ctx context.Context, c Caller, id string) (*VertexGraphView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.graphViewStore().GetVertexGraphView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveGraphViewRole(rec, shares, c)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	rec.MyRole = role
	if role == ShareRoleOwner {
		rec.Shares = shares
	}
	return rec, nil
}

func (s *Service) UpdateVertexGraphView(ctx context.Context, c Caller, id string, req UpdateVertexGraphViewRequest) (*VertexGraphView, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.graphViewStore().GetVertexGraphView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveGraphViewRole(rec, shares, c)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleEditor) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "editing graph view %q requires EDITOR or OWNER role", id)
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return nil, apperr.BadRequest("INVALID_GRAPH_VIEW", "graph view name cannot be empty")
		}
		rec.Name = n
	}
	if req.Description != nil {
		rec.Description = strings.TrimSpace(*req.Description)
	}
	if req.Tags != nil {
		rec.Tags = dedupeStrings(*req.Tags)
	}
	if req.Visibility != nil {
		if roleRank(role) < roleRank(ShareRoleOwner) {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "changing visibility of graph view %q requires OWNER role", id)
		}
		vis, err := normalizeVisibility(*req.Visibility, len(shares) > 0)
		if err != nil {
			return nil, err
		}
		rec.Visibility = vis
	}
	if req.State != nil {
		if *req.State == nil {
			rec.State = map[string]any{}
		} else {
			rec.State = *req.State
		}
	}
	rec.UpdatedBy = c.ID
	rec.UpdatedAt = time.Now().UTC()
	if err := s.graphViewStore().UpdateVertexGraphView(ctx, *rec); err != nil {
		return nil, err
	}
	rec.MyRole = role
	if role == ShareRoleOwner {
		rec.Shares = shares
	}
	return rec, nil
}

func (s *Service) DeleteVertexGraphView(ctx context.Context, c Caller, id string) error {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return err
	}
	rec, shares, err := s.graphViewStore().GetVertexGraphView(ctx, ont.APIName, id)
	if err != nil {
		return err
	}
	role := s.effectiveGraphViewRole(rec, shares, c)
	if role == "" {
		return apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "deleting graph view %q requires OWNER role", id)
	}
	return s.graphViewStore().DeleteVertexGraphView(ctx, ont.APIName, id)
}

func (s *Service) ListVertexGraphViewShares(ctx context.Context, c Caller, id string) ([]VertexGraphViewShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.graphViewStore().GetVertexGraphView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveGraphViewRole(rec, shares, c)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "viewing shares of graph view %q requires OWNER role", id)
	}
	if shares == nil {
		shares = []VertexGraphViewShare{}
	}
	return shares, nil
}

func (s *Service) ReplaceVertexGraphViewShares(ctx context.Context, c Caller, id string, in []VertexGraphViewShare, visibility string) ([]VertexGraphViewShare, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, existing, err := s.graphViewStore().GetVertexGraphView(ctx, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	role := s.effectiveGraphViewRole(rec, existing, c)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "GRAPH_VIEW_NOT_FOUND", "graph view %q not found", id)
	}
	if roleRank(role) < roleRank(ShareRoleOwner) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "managing shares of graph view %q requires OWNER role", id)
	}
	shares, err := normalizeShares(in, c.ID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(visibility) != "" {
		vis, err := normalizeVisibility(visibility, len(shares) > 0)
		if err != nil {
			return nil, err
		}
		rec.Visibility = vis
		rec.UpdatedBy = c.ID
		rec.UpdatedAt = time.Now().UTC()
		if err := s.graphViewStore().UpdateVertexGraphView(ctx, *rec); err != nil {
			return nil, err
		}
	}
	if err := s.graphViewStore().ReplaceVertexGraphViewShares(ctx, ont.APIName, id, shares); err != nil {
		return nil, err
	}
	return shares, nil
}

// ---------- HTTP Handlers for Graph Algorithms & Vertex Graph Views ----------

func (h *Handler) graphShortestPath(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ShortestPathRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.ShortestPath(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "GRAPH_SHORTEST_PATH", req.From.ObjectType, req.From.PK, err)
		httpx.WriteError(w, r, err)
		return
	}
	markSet := map[string]struct{}{}
	redSet := map[string]struct{}{}
	var samplePKs []string
	for i, n := range res.Path {
		if i < audit.MaxSamplePKs {
			samplePKs = append(samplePKs, n.ObjectType+":"+n.PK)
		}
		for _, m := range n.Markings {
			markSet[m] = struct{}{}
		}
		for _, rd := range n.Redacted {
			redSet[rd] = struct{}{}
		}
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "GRAPH_SHORTEST_PATH",
		ObjectType:     req.From.ObjectType,
		ObjectPK:       req.From.PK,
		ReturnedCount:  len(res.Path),
		SamplePKs:      samplePKs,
		Markings:       sortedKeys(markSet),
		RedactedFields: sortedKeys(redSet),
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"toObjectType": req.To.ObjectType,
			"toPk":         req.To.PK,
			"found":        res.Found,
			"hops":         res.Hops,
			"visitedCount": res.VisitedCount,
		},
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) graphTimeline(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req GraphTimelineRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.GraphTimeline(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var objType string
	if len(req.Nodes) > 0 {
		objType = req.Nodes[0].ObjectType
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "GRAPH_TIMELINE",
		ObjectType:    objType,
		ReturnedCount: len(res.Events),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"nodeCount": res.NodeCount},
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) listVertexGraphViews(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := h.Service.ListVertexGraphViews(r.Context(), c, VertexGraphViewFilter{
		Search:     q.Get("q"),
		Visibility: q.Get("visibility"),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) createVertexGraphView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateVertexGraphViewRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.CreateVertexGraphView(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) getVertexGraphView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	rec, err := h.Service.GetVertexGraphView(r.Context(), c, chi.URLParam(r, "viewId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) updateVertexGraphView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req UpdateVertexGraphViewRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.UpdateVertexGraphView(r.Context(), c, chi.URLParam(r, "viewId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) deleteVertexGraphView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteVertexGraphView(r.Context(), c, chi.URLParam(r, "viewId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listVertexGraphViewShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	shares, err := h.Service.ListVertexGraphViewShares(r.Context(), c, chi.URLParam(r, "viewId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) replaceVertexGraphViewShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		Shares     []VertexGraphViewShare `json:"shares"`
		Visibility string                 `json:"visibility,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	shares, err := h.Service.ReplaceVertexGraphViewShares(r.Context(), c, chi.URLParam(r, "viewId"), body.Shares, body.Visibility)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}
