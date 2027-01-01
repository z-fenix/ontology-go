package query

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// DefaultObjectSetTTL is the lifetime of a registered temporary ObjectSet handle.
const DefaultObjectSetTTL = 24 * time.Hour

// StoredObjectSet is a persisted 24h-TTL ObjectSet AST handle. It intentionally stores only the
// AST definition (never materialized primary keys), so every subsequent read evaluates live rows
// under the requesting caller's own authorization and clearance rules.
type StoredObjectSet struct {
	ID         string                 `json:"objectSetId"`
	Ontology   string                 `json:"-"`
	ObjectSet  objstore.ObjectSetDef  `json:"objectSet"`
	ResultKind objstore.SetTargetKind `json:"-"`
	ResultType string                 `json:"-"`
	CreatedBy  string                 `json:"createdBy,omitempty"`
	CreatedAt  time.Time              `json:"createdAt"`
	ExpiresAt  time.Time              `json:"expiresAt"`
}

// ObjectSetHandle is returned by CreateObjectSet and GetObjectSet.
type ObjectSetHandle struct {
	ObjectSetID     string                 `json:"objectSetId"`
	ObjectType      string                 `json:"objectType,omitempty"`
	InterfaceType   string                 `json:"interfaceType,omitempty"`
	ObjectSet       *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	OntologyVersion int64                  `json:"ontologyVersion,omitempty"`
	ExpiresAt       time.Time              `json:"expiresAt"`
}

// ObjectSetStore persists temporary 24h-TTL ObjectSet handles.
type ObjectSetStore interface {
	SaveObjectSet(ctx context.Context, rec StoredObjectSet) error
	LoadObjectSet(ctx context.Context, ontology, id string, now time.Time) (*StoredObjectSet, error)
}

// MemObjectSetStore is an in-memory ObjectSetStore with TTL expiry (used when no DB store is wired).
type MemObjectSetStore struct {
	mu              sync.Mutex
	items           map[string]StoredObjectSet
	saved           map[string]SavedObjectSet
	savedShares     map[string][]SavedObjectSetShare
	boards          map[string]QuiverBoard
	boardShares     map[string][]QuiverBoardShare
	graphViews      map[string]VertexGraphView
	graphViewShares map[string][]VertexGraphViewShare
	reports         map[string]LiveReport
	reportShares    map[string][]LiveReportShare
	dossierJobs     map[string][]LiveReportDossierJob
	reportSubs      map[string]LiveReportSubscription
	reportSubTicks  map[string]time.Time
	reportSnapshots map[string]LiveReportSnapshot
	savedViews      map[string]WorkshopSavedView
	savedViewShares map[string][]WorkshopSavedViewShare
}

// NewMemObjectSetStore creates an empty in-memory ObjectSetStore.
func NewMemObjectSetStore() *MemObjectSetStore {
	return &MemObjectSetStore{items: map[string]StoredObjectSet{}}
}

func (m *MemObjectSetStore) SaveObjectSet(ctx context.Context, rec StoredObjectSet) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for k, v := range m.items {
		if !now.Before(v.ExpiresAt) {
			delete(m.items, k)
		}
	}
	m.items[tenant.OrgFrom(ctx)+"\x00"+rec.Ontology+"\x00"+rec.ID] = rec
	return nil
}

func (m *MemObjectSetStore) LoadObjectSet(ctx context.Context, ontology, id string, now time.Time) (*StoredObjectSet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	rec, ok := m.items[key]
	if !ok || !now.Before(rec.ExpiresAt) {
		delete(m.items, key)
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

// PGObjectSetStore persists temporary ObjectSet handles in table query.object_set.
type PGObjectSetStore struct {
	DB objstore.DB
}

func (p *PGObjectSetStore) SaveObjectSet(ctx context.Context, rec StoredObjectSet) error {
	orgID := tenant.OrgFrom(ctx)
	raw, err := json.Marshal(rec.ObjectSet)
	if err != nil {
		return err
	}
	// Opportunistically sweep expired handles for this org (bounded, index-backed).
	_, _ = p.DB.Exec(ctx, `DELETE FROM query.object_set WHERE org_id = $1 AND expires_at <= now()`, orgID)
	_, err = p.DB.Exec(ctx, `INSERT INTO query.object_set (org_id, id, ontology, definition, result_kind, result_type, created_by, created_at, expires_at)
VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8, $9)`,
		orgID, rec.ID, rec.Ontology, string(raw), string(rec.ResultKind), rec.ResultType, rec.CreatedBy, rec.CreatedAt, rec.ExpiresAt)
	return err
}

func (p *PGObjectSetStore) LoadObjectSet(ctx context.Context, ontology, id string, now time.Time) (*StoredObjectSet, error) {
	orgID := tenant.OrgFrom(ctx)
	var raw string
	var kind string
	var rec StoredObjectSet
	rec.ID, rec.Ontology = id, ontology
	err := p.DB.QueryRow(ctx, `SELECT definition::text, result_kind, result_type, created_by, created_at, expires_at
FROM query.object_set WHERE org_id = $1 AND ontology = $2 AND id = $3 AND expires_at > $4`, orgID, ontology, id, now).
		Scan(&raw, &kind, &rec.ResultType, &rec.CreatedBy, &rec.CreatedAt, &rec.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.ResultKind = objstore.SetTargetKind(kind)
	if err := json.Unmarshal([]byte(raw), &rec.ObjectSet); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Service) objectSetStore() ObjectSetStore {
	if s.ObjectSets != nil {
		return s.ObjectSets
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

func newObjectSetID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "os_" + hex.EncodeToString(b[:])
}

func (s *Service) expandObjectSet(ctx context.Context, ontName string, c Caller, def *objstore.ObjectSetDef, depth int, seen map[string]bool) (*objstore.ObjectSetDef, error) {
	if def == nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "objectSet is required")
	}
	if depth > objstore.MaxObjectSetDepth {
		return nil, apperr.BadRequest("INVALID_QUERY", "objectSet exceeds maximum nesting depth %d", objstore.MaxObjectSetDepth)
	}
	if def.Ref != nil {
		if def.Base != nil || def.Filter != nil || def.SearchAround != nil || def.SpatialSearchAround != nil || def.NarrowTo != nil || def.Union != nil || def.Intersect != nil || def.Subtract != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "ref cannot be combined with other objectSet operators in the same node")
		}
		id := def.Ref.ObjectSetID
		if id == "" {
			return nil, apperr.BadRequest("INVALID_QUERY", "ref.objectSetId is required")
		}
		if seen[id] {
			return nil, apperr.BadRequest("INVALID_QUERY", "circular objectSet reference %q", id)
		}
		nextSeen := make(map[string]bool, len(seen)+1)
		for k := range seen {
			nextSeen[k] = true
		}
		nextSeen[id] = true

		// Resolve permanent saved/shared ObjectSet (sos_*) with strict ACL check before AST expansion.
		if strings.HasPrefix(id, "sos_") {
			savedRec, shares, err := s.savedObjectSetStore().GetSavedObjectSet(ctx, ontName, id)
			if err != nil {
				return nil, err
			}
			if savedRec == nil || s.effectiveSavedRole(savedRec, shares, c) == "" {
				return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "objectSet %q not found or not accessible", id)
			}
			inner, err := savedObjectSetToAST(savedRec)
			if err != nil {
				return nil, err
			}
			return s.expandObjectSet(ctx, ontName, c, inner, depth+1, nextSeen)
		}

		rec, err := s.objectSetStore().LoadObjectSet(ctx, ontName, id, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		if rec == nil {
			return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "objectSet %q not found or expired", id)
		}
		return s.expandObjectSet(ctx, ontName, c, &rec.ObjectSet, depth+1, nextSeen)
	}
	out := *def
	if def.Filter != nil {
		from, err := s.expandObjectSet(ctx, ontName, c, &def.Filter.From, depth+1, seen)
		if err != nil {
			return nil, err
		}
		out.Filter = &objstore.FilterObjectSet{From: *from, Where: def.Filter.Where}
	}
	if def.SearchAround != nil {
		from, err := s.expandObjectSet(ctx, ontName, c, &def.SearchAround.From, depth+1, seen)
		if err != nil {
			return nil, err
		}
		out.SearchAround = &objstore.SearchAroundObjectSet{
			From:      *from,
			Link:      def.SearchAround.Link,
			EdgeWhere: def.SearchAround.EdgeWhere,
		}
	}
	if def.SpatialSearchAround != nil {
		src, err := s.expandObjectSet(ctx, ontName, c, def.SpatialSearchAround.EffectiveSource(), depth+1, seen)
		if err != nil {
			return nil, err
		}
		saCopy := *def.SpatialSearchAround
		saCopy.Source = *src
		saCopy.From = nil
		out.SpatialSearchAround = &saCopy
	}
	if def.NarrowTo != nil {
		from, err := s.expandObjectSet(ctx, ontName, c, &def.NarrowTo.From, depth+1, seen)
		if err != nil {
			return nil, err
		}
		out.NarrowTo = &objstore.NarrowObjectSet{
			From:          *from,
			ObjectType:    def.NarrowTo.ObjectType,
			InterfaceType: def.NarrowTo.InterfaceType,
		}
	}
	if def.Union != nil {
		out.Union = make([]objstore.ObjectSetDef, len(def.Union))
		for i := range def.Union {
			ch, err := s.expandObjectSet(ctx, ontName, c, &def.Union[i], depth+1, seen)
			if err != nil {
				return nil, err
			}
			out.Union[i] = *ch
		}
	}
	if def.Intersect != nil {
		out.Intersect = make([]objstore.ObjectSetDef, len(def.Intersect))
		for i := range def.Intersect {
			ch, err := s.expandObjectSet(ctx, ontName, c, &def.Intersect[i], depth+1, seen)
			if err != nil {
				return nil, err
			}
			out.Intersect[i] = *ch
		}
	}
	if def.Subtract != nil {
		l, err := s.expandObjectSet(ctx, ontName, c, &def.Subtract.Left, depth+1, seen)
		if err != nil {
			return nil, err
		}
		r, err := s.expandObjectSet(ctx, ontName, c, &def.Subtract.Right, depth+1, seen)
		if err != nil {
			return nil, err
		}
		out.Subtract = &objstore.SubtractObjectSet{Left: *l, Right: *r}
	}
	return &out, nil
}

// CreateObjectSetRequest registers a temporary 24h-TTL ObjectSet handle.
type CreateObjectSetRequest struct {
	ObjectSet       objstore.ObjectSetDef `json:"objectSet"`
	OntologyVersion *int64                `json:"ontologyVersion,omitempty"`
}

// CreateObjectSet validates an ObjectSet AST and registers a 24-hour temporary handle.
func (s *Service) CreateObjectSet(ctx context.Context, c Caller, req CreateObjectSetRequest) (*ObjectSetHandle, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	expanded, err := s.expandObjectSet(ctx, ont.APIName, c, &req.ObjectSet, 0, nil)
	if err != nil {
		return nil, err
	}
	var resultKind objstore.SetTargetKind
	var resultType string
	if objectSetHasVirtualSpatialJoin(ont, expanded) {
		target, err := inspectCrossStorageTarget(ont, expanded, 0)
		if err != nil {
			return nil, err
		}
		resultKind, resultType = target.Kind, target.Name
	} else {
		plan, err := objstore.InspectObjectSet(ont, expanded, nil)
		if err != nil {
			return nil, queryErr(err)
		}
		resultKind, resultType = plan.Target.Kind, plan.Target.Name
	}
	now := time.Now().UTC()
	rec := StoredObjectSet{
		ID:         newObjectSetID(),
		Ontology:   ont.APIName,
		ObjectSet:  *expanded,
		ResultKind: resultKind,
		ResultType: resultType,
		CreatedBy:  c.ID,
		CreatedAt:  now,
		ExpiresAt:  now.Add(DefaultObjectSetTTL),
	}
	if err := s.objectSetStore().SaveObjectSet(ctx, rec); err != nil {
		return nil, err
	}
	h := &ObjectSetHandle{
		ObjectSetID:     rec.ID,
		OntologyVersion: ont.Version,
		ExpiresAt:       rec.ExpiresAt,
	}
	if rec.ResultKind == objstore.SetTargetObject {
		h.ObjectType = rec.ResultType
	} else {
		h.InterfaceType = rec.ResultType
	}
	return h, nil
}

// GetObjectSet returns a previously registered temporary ObjectSet handle, or 404 when missing/expired.
func (s *Service) GetObjectSet(ctx context.Context, c Caller, version *int64, id string) (*ObjectSetHandle, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	rec, err := s.objectSetStore().LoadObjectSet(ctx, ont.APIName, id, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "objectSet %q not found or expired", id)
	}
	def := rec.ObjectSet
	h := &ObjectSetHandle{
		ObjectSetID:     rec.ID,
		ObjectSet:       &def,
		OntologyVersion: ont.Version,
		ExpiresAt:       rec.ExpiresAt,
	}
	if rec.ResultKind == objstore.SetTargetObject {
		h.ObjectType = rec.ResultType
	} else {
		h.InterfaceType = rec.ResultType
	}
	return h, nil
}

// ObjectSetSearchRequest searches an inline or handle-referenced ObjectSet AST.
type ObjectSetSearchRequest struct {
	ObjectSet       objstore.ObjectSetDef `json:"objectSet"`
	OrderBy         []objstore.OrderBy    `json:"orderBy,omitempty"`
	PageSize        int                   `json:"pageSize,omitempty"`
	PageToken       string                `json:"pageToken,omitempty"`
	OntologyVersion *int64                `json:"ontologyVersion,omitempty"`
	AsOf            string                `json:"asOf,omitempty"`
}

// ObjectSetAggregateRequest aggregates an inline or handle-referenced ObjectSet AST.
type ObjectSetAggregateRequest struct {
	ObjectSet       objstore.ObjectSetDef  `json:"objectSet"`
	GroupBy         []string               `json:"groupBy,omitempty"`
	GroupByBuckets  []objstore.GroupBucket `json:"groupByBuckets,omitempty"`
	Metrics         []objstore.Metric      `json:"metrics,omitempty"`
	Limit           int                    `json:"limit,omitempty"`
	OntologyVersion *int64                 `json:"ontologyVersion,omitempty"`
	AsOf            string                 `json:"asOf,omitempty"`
}

func objectSetHash(def *objstore.ObjectSetDef, ob []objstore.OrderBy) string {
	b, _ := json.Marshal(struct {
		S any
		O any
	}{def, ob})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// ObjectSetSearch evaluates a composable ObjectSet AST with full row-level visibility and field redaction.
func (s *Service) ObjectSetSearch(ctx context.Context, c Caller, req ObjectSetSearchRequest) (*Page, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	asOf, err := resolveAsOf(ctx, req.AsOf)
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
	expanded, err := s.expandObjectSet(ctx, ont.APIName, c, &req.ObjectSet, 0, nil)
	if err != nil {
		return nil, err
	}
	if asOf != nil {
		return s.temporalObjectSetSearch(ctx, c, ont, expanded, req, *asOf)
	}
	if fedPage, handled, ferr := s.tryCrossOntologySearchAround(ctx, c, ont, expanded, req); handled {
		return fedPage, ferr
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	if vType, vWhere, isVirt := extractSimpleVirtualObjectSet(ont, expanded); isVirt {
		return s.Search(ctx, c, vType, SearchRequest{
			Where:           vWhere,
			OrderBy:         req.OrderBy,
			PageSize:        req.PageSize,
			PageToken:       req.PageToken,
			OntologyVersion: req.OntologyVersion,
		})
	}
	if objectSetHasVirtualSpatialJoin(ont, expanded) {
		return s.crossStorageObjectSetSearch(ctx, c, ont, expanded, req)
	}
	ss, ok := s.Store.(SetStore)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "OBJECT_SET_UNAVAILABLE", "objectSet queries require a SQL store")
	}
	var sortFields []string
	for _, ob := range req.OrderBy {
		sortFields = append(sortFields, ob.Field)
	}
	plan, err := objstore.InspectObjectSet(ont, expanded, sortFields)
	if err != nil {
		return nil, queryErr(err)
	}
	for _, tname := range plan.Types {
		if err := s.checkObjectTypePurpose(ont, c, ont.ObjectTypes[tname]); err != nil {
			return nil, err
		}
	}
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, plan.Fields)
	if err != nil {
		return nil, err
	}
	visMap, vis, err := s.resolveTypesVisMap(ctx, c, ont, plan.Types, extraVis)
	if err != nil {
		return nil, err
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}
	hash := objectSetHash(expanded, req.OrderBy)
	after, err := s.pageTokens().decode(req.PageToken, ont.Version, hash)
	if err != nil {
		return nil, err
	}
	objs, next, err := ss.ObjectSetSearch(ctx, ont, objstore.ObjectSetSearchQuery{
		Set: expanded, OrderBy: req.OrderBy, After: after, Limit: size, Vis: visMap,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	vs, err := s.views(ctx, c, ont, objs)
	if err != nil {
		return nil, err
	}
	if plan.Target.Kind == objstore.SetTargetInterface {
		vis = VisibilityScatter
	}
	page := &Page{Data: vs, OntologyVersion: ont.Version, Visibility: vis}
	if next != nil {
		page.NextPageToken = s.pageTokens().encode(next, ont.Version, hash)
	}
	return page, nil
}

// ObjectSetAggregate computes metrics over a composable ObjectSet AST.
func (s *Service) ObjectSetAggregate(ctx context.Context, c Caller, req ObjectSetAggregateRequest) (*AggregateResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	asOf, err := resolveAsOf(ctx, req.AsOf)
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
	expanded, err := s.expandObjectSet(ctx, ont.APIName, c, &req.ObjectSet, 0, nil)
	if err != nil {
		return nil, err
	}
	if asOf != nil {
		return s.temporalObjectSetAggregate(ctx, c, ont, expanded, req, *asOf)
	}
	if fedAgg, handled, ferr := s.tryCrossOntologyObjectSetAggregate(ctx, c, ont, expanded, req); handled {
		return fedAgg, ferr
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	if vType, vWhere, isVirt := extractSimpleVirtualObjectSet(ont, expanded); isVirt {
		return s.Aggregate(ctx, c, vType, AggregateRequest{
			Where:           vWhere,
			GroupBy:         req.GroupBy,
			GroupByBuckets:  req.GroupByBuckets,
			Metrics:         req.Metrics,
			Limit:           req.Limit,
			OntologyVersion: req.OntologyVersion,
		})
	}
	if objectSetHasVirtualSpatialJoin(ont, expanded) {
		return s.crossStorageObjectSetAggregate(ctx, c, ont, expanded, req)
	}
	ss, ok := s.Store.(SetStore)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "OBJECT_SET_UNAVAILABLE", "objectSet queries require a SQL store")
	}
	extraFields := objstore.GroupFields(req.GroupBy, req.GroupByBuckets)
	for _, m := range req.Metrics {
		if m.Field != "" {
			extraFields = append(extraFields, m.Field)
		}
	}
	plan, err := objstore.InspectObjectSet(ont, expanded, extraFields)
	if err != nil {
		return nil, queryErr(err)
	}
	for _, tname := range plan.Types {
		if err := s.checkObjectTypePurpose(ont, c, ont.ObjectTypes[tname]); err != nil {
			return nil, err
		}
	}
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, plan.Fields)
	if err != nil {
		return nil, err
	}
	visMap, vis, err := s.resolveTypesVisMap(ctx, c, ont, plan.Types, extraVis)
	if err != nil {
		return nil, err
	}
	rows, truncated, err := ss.ObjectSetAggregate(ctx, ont, objstore.ObjectSetAggQuery{
		Set: expanded, GroupBy: req.GroupBy, GroupByBuckets: req.GroupByBuckets, Metrics: req.Metrics, Limit: req.Limit, Vis: visMap,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	if rows == nil {
		rows = []objstore.AggRow{}
	}
	return &AggregateResult{Groups: rows, Truncated: truncated, OntologyVersion: ont.Version, Visibility: vis}, nil
}
