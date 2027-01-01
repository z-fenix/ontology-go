package query

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// AsOfHeader allows callers to select a historical point-in-time read slice via HTTP header.
const AsOfHeader = "X-Onto-As-Of"

type asOfCtxKey struct{}

// WithAsOf attaches a point-in-time read timestamp to ctx.
func WithAsOf(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, asOfCtxKey{}, t.UTC())
}

// AsOfFromContext returns the point-in-time read timestamp bound on ctx, if any.
func AsOfFromContext(ctx context.Context) *time.Time {
	t, ok := ctx.Value(asOfCtxKey{}).(time.Time)
	if !ok || t.IsZero() {
		return nil
	}
	cp := t.UTC()
	return &cp
}

func parseAsOfString(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	return nil, apperr.BadRequest("INVALID_AS_OF", "asOf must be a valid RFC3339 timestamp")
}

func resolveAsOf(ctx context.Context, bodyAsOf string) (*time.Time, error) {
	asOf, err := parseAsOfString(bodyAsOf)
	if err != nil {
		return nil, err
	}
	if asOf == nil {
		asOf = AsOfFromContext(ctx)
	}
	if asOf != nil && objstore.ScenarioOverlayFromContext(ctx) != nil {
		return nil, apperr.BadRequest("ASOF_SCENARIO_CONFLICT",
			"point-in-time asOf queries cannot be combined with a Copy-on-Write Scenario (X-Onto-Scenario)")
	}
	return asOf, nil
}

// TemporalReconstructor is the optional point-in-time reconstruction interface satisfied by *objstore.Store.
type TemporalReconstructor interface {
	ReconstructObjectsAt(ctx context.Context, ont *spec.CompiledOntology, typ string, asOf time.Time, maxScan int) ([]*objstore.Object, error)
	ReconstructM2MLinksAt(ctx context.Context, ont *spec.CompiledOntology, lt *spec.LinkType, asOf time.Time) ([]objstore.TemporalLinkEdge, error)
}

// TemporalKeysetReconstructor is the zero-OFFSET keyset-paginated and O(1) point-lookup temporal
// reconstruction interface satisfied by *objstore.Store (eliminating 422 ASOF_SCAN_LIMIT_EXCEEDED).
type TemporalKeysetReconstructor interface {
	ReconstructObjectAt(ctx context.Context, ont *spec.CompiledOntology, typ, pk string, asOf time.Time) (*objstore.Object, error)
	ReconstructObjectsBatchAt(ctx context.Context, ont *spec.CompiledOntology, typ, afterPK string, asOf time.Time, batchSize int) ([]*objstore.Object, string, bool, error)
}

const asOfKeysetTokenPrefix = "asof_ks:"

type asOfKeysetCursor struct {
	PK   string `json:"pk"`
	Hash string `json:"h"`
	Ver  int64  `json:"v"`
}

func encodeAsOfKeysetToken(pk string, ver int64, hash string) string {
	b, _ := json.Marshal(asOfKeysetCursor{PK: pk, Hash: hash, Ver: ver})
	return asOfKeysetTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func decodeAsOfKeysetToken(tok string, ver int64, hash string) (string, error) {
	if tok == "" {
		return "", nil
	}
	if !strings.HasPrefix(tok, asOfKeysetTokenPrefix) {
		return "", apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid point-in-time keyset cursor")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tok, asOfKeysetTokenPrefix))
	if err != nil {
		return "", apperr.BadRequest("INVALID_PAGE_TOKEN", "malformed point-in-time keyset cursor")
	}
	var c asOfKeysetCursor
	if err := json.Unmarshal(raw, &c); err != nil || c.PK == "" {
		return "", apperr.BadRequest("INVALID_PAGE_TOKEN", "malformed point-in-time keyset cursor")
	}
	if c.Ver != ver || c.Hash != hash {
		return "", apperr.BadRequest("INVALID_PAGE_TOKEN", "point-in-time keyset cursor does not match query or ontology version")
	}
	return c.PK, nil
}

func canUseAsOfKeysetOrder(ot *spec.ObjectType, ob []objstore.OrderBy) bool {
	if len(ob) == 0 {
		return true
	}
	if len(ob) == 1 && (ob[0].Direction == "" || strings.EqualFold(ob[0].Direction, "asc")) && ot != nil && ob[0].Field == ot.PrimaryKey {
		return true
	}
	return false
}

func extractSimpleTemporalObjectSet(def *objstore.ObjectSetDef) (string, *objstore.Where, bool) {
	if def == nil {
		return "", nil, false
	}
	if def.Base != nil && def.Base.ObjectType != "" && !def.Base.Static {
		return def.Base.ObjectType, nil, true
	}
	if def.Filter != nil {
		typ, inner, ok := extractSimpleTemporalObjectSet(&def.Filter.From)
		if !ok {
			return "", nil, false
		}
		if inner == nil {
			return typ, def.Filter.Where, true
		}
		if def.Filter.Where == nil {
			return typ, inner, true
		}
		return typ, &objstore.Where{And: []objstore.Where{*inner, *def.Filter.Where}}, true
	}
	return "", nil, false
}

func (s *Service) temporalSearchKeyset(
	ctx context.Context,
	c Caller,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	ks TemporalKeysetReconstructor,
	where *objstore.Where,
	size int,
	pageToken, hash string,
	asOf time.Time,
) (*Page, error) {
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, err
	}
	if !ot.HasMaterializedTable() {
		return nil, apperr.New(http.StatusNotImplemented, "VIRTUAL_TABLE_UNSUPPORTED",
			"object type %q does not support point-in-time asOf queries", ot.APIName)
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}, nil
	}
	afterPK, err := decodeAsOfKeysetToken(pageToken, ont.Version, hash)
	if err != nil {
		return nil, err
	}

	var pushPKs map[string]bool
	usePushPKs := false
	if ot.Authz != nil {
		vis := s.sqlVisibilityFor(ctx, c, ont, ot)
		if vis.strategy == VisibilityPushdown && vis.scope == nil {
			ids := vis.ids()
			usePushPKs = true
			pushPKs = make(map[string]bool, len(ids))
			for _, pk := range ids {
				pushPKs[pk] = true
			}
		}
	}

	te, _ := newTemporalEvaluator(s, c, ont, asOf)
	batchSize := max(size*2, 250)
	if batchSize > 2000 {
		batchSize = 2000
	}

	collected := make([]*objstore.Object, 0, size+1)
	cursorPK := afterPK
	for len(collected) <= size {
		batch, lastRawPK, moreRaw, berr := ks.ReconstructObjectsBatchAt(ctx, ont, ot.APIName, cursorPK, asOf, batchSize)
		if berr != nil {
			return nil, queryErr(berr)
		}
		for _, o := range batch {
			ok, perr := s.permitted(c, ot, o)
			if perr != nil {
				return nil, perr
			}
			if !ok {
				continue
			}
			if ot.Authz != nil {
				allowed := false
				if usePushPKs {
					allowed = pushPKs[o.Ref.PK]
				} else {
					var verr error
					allowed, verr = s.visible(ctx, c, ot, o.Ref.PK)
					if verr != nil {
						return nil, verr
					}
				}
				if !allowed {
					continue
				}
			}
			if where != nil {
				var matched bool
				var werr error
				if te != nil {
					matched, werr = te.evalWhere(ctx, ot, o, where)
				} else {
					matched, werr = evalWhereForActor(ctx, ot, o.Props, where)
				}
				if werr != nil {
					return nil, queryErr(werr)
				}
				if !matched {
					continue
				}
			}
			collected = append(collected, o)
			if len(collected) > size {
				break
			}
		}
		if !moreRaw || lastRawPK == "" || lastRawPK == cursorPK {
			break
		}
		cursorPK = lastRawPK
	}

	more := len(collected) > size
	if more {
		collected = collected[:size]
	}
	vs, err := s.views(ctx, c, ont, collected)
	if err != nil {
		return nil, err
	}
	page := &Page{Data: vs, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}
	if more && len(collected) > 0 {
		page.NextPageToken = encodeAsOfKeysetToken(collected[len(collected)-1].Ref.PK, ont.Version, hash)
	}
	return page, nil
}

// MergeTargetResolver is the optional merge-redirection lookup satisfied by *objstore.Store.
type MergeTargetResolver interface {
	ResolveMergedTargetPK(ctx context.Context, ontology, objectType, sourcePK string) (string, bool, error)
}

// temporalEvaluator caches reconstructed point-in-time objects and M2M edges for one HTTP request,
// enforcing caller's current OpenFGA + RestrictedView + Clearance + historical CBAC Markings intersection.
type temporalEvaluator struct {
	svc        *Service
	recon      TemporalReconstructor
	caller     Caller
	ont        *spec.CompiledOntology
	asOf       time.Time
	objects    map[string][]*objstore.Object
	objectsMap map[string]map[string]*objstore.Object
	m2mEdges   map[string][]objstore.TemporalLinkEdge
}

func newTemporalEvaluator(svc *Service, c Caller, ont *spec.CompiledOntology, asOf time.Time) (*temporalEvaluator, error) {
	recon, ok := svc.Store.(TemporalReconstructor)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "TEMPORAL_QUERY_UNAVAILABLE", "point-in-time queries require a PostgreSQL object store")
	}
	return &temporalEvaluator{
		svc:        svc,
		recon:      recon,
		caller:     c,
		ont:        ont,
		asOf:       asOf.UTC(),
		objects:    map[string][]*objstore.Object{},
		objectsMap: map[string]map[string]*objstore.Object{},
		m2mEdges:   map[string][]objstore.TemporalLinkEdge{},
	}, nil
}

func (te *temporalEvaluator) visibleObjects(ctx context.Context, typ string) ([]*objstore.Object, map[string]*objstore.Object, error) {
	if list, ok := te.objects[typ]; ok {
		return list, te.objectsMap[typ], nil
	}
	ot, err := objectType(te.ont, typ)
	if err != nil {
		return nil, nil, err
	}
	if err := te.svc.checkObjectTypePurpose(te.ont, te.caller, ot); err != nil {
		return nil, nil, err
	}
	if !ot.HasMaterializedTable() {
		return nil, nil, apperr.New(http.StatusNotImplemented, "VIRTUAL_TABLE_UNSUPPORTED",
			"object type %q does not support point-in-time asOf queries", typ)
	}
	if !authz.ObjectTypePermittedByMarkings(ot, te.caller.Markings) {
		te.objects[typ] = []*objstore.Object{}
		te.objectsMap[typ] = map[string]*objstore.Object{}
		return te.objects[typ], te.objectsMap[typ], nil
	}

	raw, err := te.recon.ReconstructObjectsAt(ctx, te.ont, typ, te.asOf, objstore.MaxAsOfScan)
	if err != nil {
		return nil, nil, queryErr(err)
	}

	// Evaluate caller's CURRENT OpenFGA visibility once via pushdown set when available; fall back per object.
	var pushPKs map[string]bool
	usePushPKs := false
	if ot.Authz != nil {
		vis := te.svc.sqlVisibilityFor(ctx, te.caller, te.ont, ot)
		if vis.strategy == VisibilityPushdown && vis.scope == nil {
			ids := vis.ids()
			usePushPKs = true
			pushPKs = make(map[string]bool, len(ids))
			for _, pk := range ids {
				pushPKs[pk] = true
			}
		}
	}

	list := make([]*objstore.Object, 0, len(raw))
	byPK := make(map[string]*objstore.Object, len(raw))
	for _, o := range raw {
		// 1. Historical CBAC Markings + current RestrictedView on reconstructed properties.
		ok, err := te.svc.permitted(te.caller, ot, o)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		// 2. Caller's CURRENT OpenFGA viewer relation.
		if ot.Authz != nil {
			allowed := false
			if usePushPKs {
				allowed = pushPKs[o.Ref.PK]
			} else {
				var verr error
				allowed, verr = te.svc.visible(ctx, te.caller, ot, o.Ref.PK)
				if verr != nil {
					return nil, nil, verr
				}
			}
			if !allowed {
				continue
			}
		}
		list = append(list, o)
		byPK[o.Ref.PK] = o
	}
	te.objects[typ] = list
	te.objectsMap[typ] = byPK
	return list, byPK, nil
}

func (te *temporalEvaluator) m2m(ctx context.Context, lt *spec.LinkType) ([]objstore.TemporalLinkEdge, error) {
	if cached, ok := te.m2mEdges[lt.APIName]; ok {
		return cached, nil
	}
	edges, err := te.recon.ReconstructM2MLinksAt(ctx, te.ont, lt, te.asOf)
	if err != nil {
		return nil, queryErr(err)
	}
	te.m2mEdges[lt.APIName] = edges
	return edges, nil
}

func (te *temporalEvaluator) linksFrom(ctx context.Context, from objstore.ObjectRef, nav string, limit int) ([]*objstore.Object, error) {
	n, ok := te.ont.Navigate(from.Type, nav)
	if !ok {
		return nil, apperr.BadRequest("INVALID_LINK", "unknown link navigation %q on %s", nav, from.Type)
	}
	lt := n.Link
	if lt.ViaObjectType != nil {
		via := lt.ViaObjectType
		selfProp, otherProp := via.FromProperty, via.ToProperty
		if !n.FromSide {
			selfProp, otherProp = otherProp, selfProp
		}
		midObjs, _, err := te.visibleObjects(ctx, via.ObjectType)
		if err != nil {
			return nil, err
		}
		_, tgtByPK, err := te.visibleObjects(ctx, n.Target)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		var out []*objstore.Object
		for _, mid := range midObjs {
			if mid.Props[selfProp] == nil || fmt.Sprint(mid.Props[selfProp]) != from.PK {
				continue
			}
			if mid.Props[otherProp] == nil {
				continue
			}
			tpk := fmt.Sprint(mid.Props[otherProp])
			if tpk == "" || seen[tpk] {
				continue
			}
			tgt := tgtByPK[tpk]
			if tgt == nil {
				continue
			}
			seen[tpk] = true
			cp := *tgt
			ep := make(map[string]any, len(mid.Props)+2)
			for k, v := range mid.Props {
				ep[k] = v
			}
			ep["_viaPk"] = mid.Ref.PK
			ep["_viaType"] = via.ObjectType
			cp.EdgeProps = ep
			out = append(out, &cp)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
		return out, nil
	}

	if lt.ForeignKey != nil {
		fkProp := lt.ForeignKey.Property
		srcHoldsFK := n.FromSide == objstore.FKHolderIsFrom(lt)
		if srcHoldsFK {
			_, srcByPK, err := te.visibleObjects(ctx, from.Type)
			if err != nil {
				return nil, err
			}
			src := srcByPK[from.PK]
			if src == nil || src.Props[fkProp] == nil {
				return nil, nil
			}
			_, tgtByPK, err := te.visibleObjects(ctx, n.Target)
			if err != nil {
				return nil, err
			}
			if tgt := tgtByPK[fmt.Sprint(src.Props[fkProp])]; tgt != nil {
				return []*objstore.Object{tgt}, nil
			}
			return nil, nil
		}
		tgtList, _, err := te.visibleObjects(ctx, n.Target)
		if err != nil {
			return nil, err
		}
		var out []*objstore.Object
		for _, tgt := range tgtList {
			if tgt.Props[fkProp] != nil && fmt.Sprint(tgt.Props[fkProp]) == from.PK {
				out = append(out, tgt)
				if limit > 0 && len(out) >= limit {
					break
				}
			}
		}
		return out, nil
	}

	// Many-to-many join-table link reconstructed at asOf.
	edges, err := te.m2m(ctx, lt)
	if err != nil {
		return nil, err
	}
	_, tgtByPK, err := te.visibleObjects(ctx, n.Target)
	if err != nil {
		return nil, err
	}
	var out []*objstore.Object
	for _, e := range edges {
		self, other := e.FromPK, e.ToPK
		if !n.FromSide {
			self, other = other, self
		}
		if self != from.PK {
			continue
		}
		tgt := tgtByPK[other]
		if tgt == nil {
			continue
		}
		cp := *tgt
		if len(e.Props) > 0 {
			cp.EdgeProps = make(map[string]any, len(e.Props))
			for k, v := range e.Props {
				cp.EdgeProps[k] = v
			}
		}
		out = append(out, &cp)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (te *temporalEvaluator) evalWhere(ctx context.Context, ot *spec.ObjectType, o *objstore.Object, w *objstore.Where) (bool, error) {
	if w == nil {
		return true, nil
	}
	if len(w.And) > 0 {
		for i := range w.And {
			ok, err := te.evalWhere(ctx, ot, o, &w.And[i])
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	}
	if len(w.Or) > 0 {
		for i := range w.Or {
			ok, err := te.evalWhere(ctx, ot, o, &w.Or[i])
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	}
	if w.Not != nil {
		ok, err := te.evalWhere(ctx, ot, o, w.Not)
		if err != nil {
			return false, err
		}
		return !ok, nil
	}
	if w.Link != nil {
		linked, err := te.linksFrom(ctx, o.Ref, w.Link.Path, 0)
		if err != nil {
			return false, err
		}
		if w.Link.Where == nil {
			return len(linked) > 0, nil
		}
		for _, lo := range linked {
			lot := te.ont.ObjectTypes[lo.Ref.Type]
			if lot == nil {
				continue
			}
			ok, err := te.evalWhere(ctx, lot, lo, w.Link.Where)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	}
	return evalWhereForActor(ctx, ot, o.Props, w)
}

func (te *temporalEvaluator) resolveFieldVal(ctx context.Context, o *objstore.Object, field string) any {
	if lf, isLinked, err := objstore.ResolveLinkedField(te.ont, o.Ref.Type, field); err == nil && isLinked && lf != nil {
		linked, lerr := te.linksFrom(ctx, o.Ref, lf.NavName, 1)
		if lerr != nil || len(linked) == 0 || linked[0] == nil {
			return nil
		}
		return linked[0].Props[lf.TargetProp.APIName]
	}
	return nestedFieldVal(o.Props, field)
}

func (te *temporalEvaluator) searchSlice(ctx context.Context, typ string, objs []*objstore.Object, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	ot := te.ont.ObjectTypes[typ]
	var matched []*objstore.Object
	for _, o := range objs {
		if q.Where != nil && ot != nil {
			ok, err := te.evalWhere(ctx, ot, o, q.Where)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
		}
		matched = append(matched, o)
	}
	var linkedOrder []string
	for _, ob := range q.OrderBy {
		if _, isLinked, lerr := objstore.ResolveLinkedField(te.ont, typ, ob.Field); lerr == nil && isLinked {
			linkedOrder = append(linkedOrder, ob.Field)
		}
	}
	if len(linkedOrder) > 0 {
		enriched := make([]*objstore.Object, len(matched))
		for i, o := range matched {
			cp := *o
			props := make(map[string]any, len(o.Props)+len(linkedOrder))
			for k, v := range o.Props {
				props[k] = v
			}
			for _, lf := range linkedOrder {
				props[lf] = te.resolveFieldVal(ctx, o, lf)
			}
			cp.Props = props
			enriched[i] = &cp
		}
		page, more, perr := pageObjects(enriched, q, compareNullsLast)
		for _, o := range page {
			for _, lf := range linkedOrder {
				delete(o.Props, lf)
			}
		}
		return page, more, perr
	}
	return pageObjects(matched, q, compareNullsLast)
}

func (te *temporalEvaluator) aggregateSlice(ctx context.Context, typ string, objs []*objstore.Object, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	ot := te.ont.ObjectTypes[typ]
	var matched []*objstore.Object
	for _, o := range objs {
		if q.Where != nil && ot != nil {
			ok, err := te.evalWhere(ctx, ot, o, q.Where)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
		}
		matched = append(matched, o)
	}
	reqMetrics := q.Metrics
	if len(reqMetrics) == 0 {
		reqMetrics = []objstore.Metric{{Op: "count"}}
	}
	for _, mt := range reqMetrics {
		if _, isPct, perr := objstore.ResolvePercentile(mt); isPct && perr != nil {
			return nil, false, perr
		}
	}
	hasGeohash := false
	for _, gb := range q.GroupByBuckets {
		kind := strings.ToLower(strings.TrimSpace(gb.Kind))
		if kind == "datehistogram" || kind == "date_histogram" {
			if _, verr := objstore.ValidateDateInterval(gb.Interval); verr != nil {
				return nil, false, verr
			}
			if _, _, zerr := objstore.ValidateTimeZone(gb.TimeZone); zerr != nil {
				return nil, false, zerr
			}
		} else if kind == "geohash" {
			if verr := objstore.ValidateGeohashPrecision(gb.Precision); verr != nil {
				return nil, false, verr
			}
			hasGeohash = true
		}
	}
	if hasGeohash {
		hasCount := false
		for _, mt := range reqMetrics {
			if objstore.MetricName(mt) == "count" {
				hasCount = true
				break
			}
		}
		if !hasCount {
			reqMetrics = append([]objstore.Metric{{Op: "count", Name: "count"}}, reqMetrics...)
		}
	}
	hasGrouping := len(q.GroupBy) > 0 || len(q.GroupByBuckets) > 0
	type bucket struct {
		key      string
		group    map[string]any
		objs     []*objstore.Object
		geohash  string
		sumLat   float64
		sumLon   float64
		geoCount int
	}
	buckets := map[string]*bucket{}
	var order []string
	for _, o := range matched {
		var grp map[string]any
		key := ""
		var rowGeohash string
		var rowPt objstore.GeoPoint
		hasRowPt := false
		skipRow := false
		if hasGrouping {
			grp = make(map[string]any, len(q.GroupBy)+len(q.GroupByBuckets))
			parts := make([]string, 0, len(q.GroupBy)+len(q.GroupByBuckets))
			for _, g := range q.GroupBy {
				v := te.resolveFieldVal(ctx, o, g)
				grp[g] = v
				parts = append(parts, fmt.Sprintf("%v", v))
			}
			for _, gb := range q.GroupByBuckets {
				raw := te.resolveFieldVal(ctx, o, gb.Field)
				var bv any
				kind := strings.ToLower(strings.TrimSpace(gb.Kind))
				switch kind {
				case "", "exact":
					bv = raw
				case "datehistogram", "date_histogram":
					var prop *spec.Property
					if lf, isLinked, _ := objstore.ResolveLinkedField(te.ont, o.Ref.Type, gb.Field); isLinked && lf != nil {
						prop = lf.TargetProp
					} else if curOT := te.ont.ObjectTypes[o.Ref.Type]; curOT != nil {
						prop = curOT.Properties[gb.Field]
					}
					var berr error
					bv, berr = objstore.EvalDateHistogramBucket(raw, prop, gb.Interval, gb.TimeZone)
					if berr != nil {
						return nil, false, berr
					}
				case "range", "rangebuckets", "range_buckets":
					bv = objstore.EvalRangeBucket(raw, gb.Ranges)
				case "geohash":
					var prop *spec.Property
					if lf, isLinked, _ := objstore.ResolveLinkedField(te.ont, o.Ref.Type, gb.Field); isLinked && lf != nil {
						prop = lf.TargetProp
					} else if curOT := te.ont.ObjectTypes[o.Ref.Type]; curOT != nil {
						prop = curOT.Properties[gb.Field]
					}
					if prop == nil {
						return nil, false, fmt.Errorf("%w: unknown property %s", objstore.ErrInvalidQuery, gb.Field)
					}
					pt, okPt, gerr := objstore.ExtractObjectGeoPoint(prop.Type.Base, raw)
					if gerr != nil {
						return nil, false, gerr
					}
					if !okPt {
						skipRow = true
						break
					}
					gh, herr := objstore.EncodeGeohash(pt.Lat, pt.Lon, gb.Precision)
					if herr != nil {
						return nil, false, herr
					}
					bv = gh
					if !hasRowPt {
						rowGeohash = gh
						rowPt = pt
						hasRowPt = true
					}
				default:
					return nil, false, fmt.Errorf("%w: unsupported groupByBuckets kind %q", objstore.ErrInvalidQuery, gb.Kind)
				}
				if skipRow {
					break
				}
				k := objstore.GroupBucketKey(gb)
				grp[k] = bv
				parts = append(parts, fmt.Sprintf("%v", bv))
			}
			if skipRow {
				continue
			}
			key = strings.Join(parts, "\x00")
		}
		b := buckets[key]
		if b == nil {
			b = &bucket{key: key, group: grp, geohash: rowGeohash}
			buckets[key] = b
			order = append(order, key)
		}
		b.objs = append(b.objs, o)
		if hasRowPt {
			b.sumLat += rowPt.Lat
			b.sumLon += rowPt.Lon
			b.geoCount++
		}
	}
	if !hasGrouping && len(order) == 0 {
		buckets[""] = &bucket{}
		order = []string{""}
	}
	sort.Strings(order)
	limit := q.Limit
	if limit <= 0 {
		if hasGeohash {
			limit = objstore.MaxGeohashBuckets
		} else {
			limit = objstore.DefaultAggLimit
		}
	}
	if limit > objstore.MaxAggLimit {
		limit = objstore.MaxAggLimit
	}
	more := len(order) > limit
	if more {
		order = order[:limit]
	}
	rows := make([]objstore.AggRow, 0, len(order))
	for _, k := range order {
		b := buckets[k]
		metricsMap := make(map[string]any, len(reqMetrics))
		for _, mt := range reqMetrics {
			name := objstore.MetricName(mt)
			op := strings.ToLower(strings.TrimSpace(mt.Op))
			if p, isPct, _ := objstore.ResolvePercentile(mt); isPct {
				vals := make([]float64, 0, len(b.objs))
				for _, o := range b.objs {
					if f, ok := asFloat(te.resolveFieldVal(ctx, o, mt.Field)); ok {
						vals = append(vals, f)
					}
				}
				metricsMap[name] = objstore.EvalPercentile(vals, p)
				continue
			}
			switch op {
			case "count":
				if mt.Field == "" {
					metricsMap[name] = int64(len(b.objs))
				} else {
					var cnt int64
					for _, o := range b.objs {
						if te.resolveFieldVal(ctx, o, mt.Field) != nil {
							cnt++
						}
					}
					metricsMap[name] = cnt
				}
			case "countdistinct", "distinct_count", "count_distinct":
				uniq := map[string]bool{}
				for _, o := range b.objs {
					v := te.resolveFieldVal(ctx, o, mt.Field)
					if v != nil {
						uniq[fmt.Sprintf("%T:%v", v, v)] = true
					}
				}
				metricsMap[name] = int64(len(uniq))
			case "sum", "avg":
				var sum float64
				var cnt int64
				for _, o := range b.objs {
					if f, ok := asFloat(te.resolveFieldVal(ctx, o, mt.Field)); ok {
						sum += f
						cnt++
					}
				}
				if cnt == 0 {
					metricsMap[name] = nil
				} else if op == "sum" {
					metricsMap[name] = sum
				} else {
					metricsMap[name] = sum / float64(cnt)
				}
			case "min", "max":
				var best any
				for _, o := range b.objs {
					v := te.resolveFieldVal(ctx, o, mt.Field)
					if v == nil {
						continue
					}
					if best == nil || (op == "min" && compareAny(v, best) < 0) || (op == "max" && compareAny(v, best) > 0) {
						best = v
					}
				}
				metricsMap[name] = best
			}
		}
		row := objstore.AggRow{Group: b.group, Metrics: metricsMap}
		if b.geohash != "" {
			if b.geoCount > 0 {
				row.Centroid = &objstore.GeoPoint{
					Lat: b.sumLat / float64(b.geoCount),
					Lon: b.sumLon / float64(b.geoCount),
				}
			}
			if bbox, center, err := objstore.DecodeGeohashBounds(b.geohash); err == nil {
				row.BBox = &bbox
				if row.Centroid == nil {
					row.Centroid = &center
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, more, nil
}

func (te *temporalEvaluator) evalObjectSet(ctx context.Context, def *objstore.ObjectSetDef) ([]*objstore.Object, string, error) {
	if def == nil {
		return nil, "", apperr.BadRequest("INVALID_QUERY", "objectSet is required")
	}
	switch {
	case def.Base != nil:
		if def.Base.ObjectType != "" {
			if def.Base.Static {
				_, byPK, err := te.visibleObjects(ctx, def.Base.ObjectType)
				if err != nil {
					return nil, "", err
				}
				out := make([]*objstore.Object, 0, len(def.Base.StaticPKs))
				seen := map[string]bool{}
				for _, pk := range def.Base.StaticPKs {
					if seen[pk] {
						continue
					}
					if o := byPK[pk]; o != nil {
						seen[pk] = true
						out = append(out, o)
					}
				}
				return out, def.Base.ObjectType, nil
			}
			list, _, err := te.visibleObjects(ctx, def.Base.ObjectType)
			return list, def.Base.ObjectType, err
		}
		if def.Base.InterfaceType != "" {
			impls := implementingTypes(te.ont, def.Base.InterfaceType)
			var out []*objstore.Object
			for _, otName := range impls {
				list, _, err := te.visibleObjects(ctx, otName)
				if err != nil {
					return nil, "", err
				}
				out = append(out, list...)
			}
			return out, "", nil
		}
	case def.Filter != nil:
		src, typ, err := te.evalObjectSet(ctx, &def.Filter.From)
		if err != nil {
			return nil, "", err
		}
		var out []*objstore.Object
		for _, o := range src {
			ot := te.ont.ObjectTypes[o.Ref.Type]
			if ot == nil {
				continue
			}
			ok, err := te.evalWhere(ctx, ot, o, def.Filter.Where)
			if err != nil {
				return nil, "", err
			}
			if ok {
				out = append(out, o)
			}
		}
		return out, typ, nil
	case def.SearchAround != nil:
		src, _, err := te.evalObjectSet(ctx, &def.SearchAround.From)
		if err != nil {
			return nil, "", err
		}
		rawLink := strings.TrimSpace(def.SearchAround.Link)
		hops := strings.Split(rawLink, ".")
		if len(hops) > 1 && def.SearchAround.EdgeWhere != nil {
			return nil, "", apperr.BadRequest("INVALID_QUERY", "edgeWhere cannot be combined with multi-hop dotted link %q; use nested searchAround nodes", rawLink)
		}
		cur := src
		var targetTyp string
		for _, hop := range hops {
			hop = strings.TrimSpace(hop)
			if hop == "" {
				continue
			}
			seen := map[objstore.ObjectRef]bool{}
			next := make([]*objstore.Object, 0)
			targetTyp = ""
			for _, o := range cur {
				linked, err := te.linksFrom(ctx, o.Ref, hop, 0)
				if err != nil {
					return nil, "", err
				}
				var edgeOT *spec.ObjectType
				if def.SearchAround.EdgeWhere != nil {
					nav, ok := te.ont.Navigate(o.Ref.Type, hop)
					if !ok || nav.Link == nil {
						return nil, "", apperr.BadRequest("INVALID_LINK", "unknown link navigation %q on %s", hop, o.Ref.Type)
					}
					switch {
					case nav.Link.ViaObjectType != nil:
						edgeOT = te.ont.ObjectTypes[nav.Link.ViaObjectType.ObjectType]
					case nav.Link.JoinTable != nil:
						edgeOT = &spec.ObjectType{
							APIName:       "link:" + nav.Link.APIName,
							Properties:    nav.Link.Properties,
							PropertyOrder: nav.Link.PropertyOrder,
						}
					default:
						return nil, "", apperr.BadRequest("INVALID_QUERY", "edgeWhere is only supported on joinTable or viaObjectType links; %q has no edge properties", nav.Link.APIName)
					}
				}
				for _, lo := range linked {
					if def.SearchAround.EdgeWhere != nil {
						okEdge, eerr := evalWhereForActor(ctx, edgeOT, lo.EdgeProps, def.SearchAround.EdgeWhere)
						if eerr != nil {
							return nil, "", eerr
						}
						if !okEdge {
							continue
						}
					}
					if !seen[lo.Ref] {
						seen[lo.Ref] = true
						next = append(next, lo)
						if targetTyp == "" {
							targetTyp = lo.Ref.Type
						}
					}
				}
			}
			cur = next
		}
		return cur, targetTyp, nil
	case def.SpatialSearchAround != nil:
		sa := def.SpatialSearchAround
		pred, dist, err := objstore.ValidateSpatialJoinPredicate(sa.Predicate, sa.DistanceMeters)
		if err != nil {
			return nil, "", err
		}
		tgtOT := te.ont.ObjectTypes[strings.TrimSpace(sa.TargetType)]
		if tgtOT == nil {
			return nil, "", fmt.Errorf("%w: object type %q", objstore.ErrUnknownType, sa.TargetType)
		}
		if tgtOT.IsVirtualTable() || tgtOT.IsVirtual() {
			return nil, "", fmt.Errorf("%w: targetType %q is virtual", objstore.ErrVirtualSpatialJoinUnsupported, sa.TargetType)
		}
		src, _, err := te.evalObjectSet(ctx, sa.EffectiveSource())
		if err != nil {
			return nil, "", err
		}
		if len(src) > objstore.MaxSpatialJoinSourceObjects {
			return nil, "", fmt.Errorf("%w: source objectSet has %d visible objects (max %d)",
				objstore.ErrSpatialJoinSourceTooLarge, len(src), objstore.MaxSpatialJoinSourceObjects)
		}
		srcShapes := make([]*objstore.GeoShape, 0, len(src))
		for _, so := range src {
			sot := te.ont.ObjectTypes[so.Ref.Type]
			if sot == nil {
				continue
			}
			sp := sot.Properties[strings.Split(sa.SourceField, ".")[0]]
			if sp == nil {
				continue
			}
			raw := nestedFieldVal(so.Props, sa.SourceField)
			if raw == nil {
				continue
			}
			if sh, serr := objstore.ShapeFromPropertyValue(sp.Type.Base, raw); serr == nil && sh != nil {
				srcShapes = append(srcShapes, sh)
			}
		}
		if len(srcShapes) == 0 {
			return nil, tgtOT.APIName, nil
		}
		targets, _, err := te.visibleObjects(ctx, tgtOT.APIName)
		if err != nil {
			return nil, "", err
		}
		tp := tgtOT.Properties[strings.Split(sa.TargetField, ".")[0]]
		if tp == nil {
			return nil, "", fmt.Errorf("%w: unknown property %s.%s", objstore.ErrInvalidQuery, tgtOT.APIName, sa.TargetField)
		}
		var out []*objstore.Object
		for _, to := range targets {
			raw := nestedFieldVal(to.Props, sa.TargetField)
			if raw == nil {
				continue
			}
			tShape, serr := objstore.ShapeFromPropertyValue(tp.Type.Base, raw)
			if serr != nil || tShape == nil {
				continue
			}
			for _, sShape := range srcShapes {
				if hit, herr := objstore.EvalSpatialJoinPredicate(pred, dist, sShape, tShape); herr == nil && hit {
					out = append(out, to)
					break
				}
			}
		}
		return out, tgtOT.APIName, nil
	case def.NarrowTo != nil:
		src, _, err := te.evalObjectSet(ctx, &def.NarrowTo.From)
		if err != nil {
			return nil, "", err
		}
		targetObj, targetIf, err := objstore.ResolveNarrowTarget(def.NarrowTo)
		if err != nil {
			return nil, "", err
		}
		var out []*objstore.Object
		if targetObj != "" {
			for _, o := range src {
				if o.Ref.Type == targetObj {
					out = append(out, o)
				}
			}
			return out, targetObj, nil
		}
		for _, o := range src {
			if ot := te.ont.ObjectTypes[o.Ref.Type]; ot != nil && ot.ImplementsInterface(targetIf) {
				out = append(out, o)
			}
		}
		return out, "", nil
	case len(def.Union) > 0:
		seen := map[objstore.ObjectRef]bool{}
		var out []*objstore.Object
		var typ string
		for i := range def.Union {
			part, t, err := te.evalObjectSet(ctx, &def.Union[i])
			if err != nil {
				return nil, "", err
			}
			if typ == "" {
				typ = t
			}
			for _, o := range part {
				if !seen[o.Ref] {
					seen[o.Ref] = true
					out = append(out, o)
				}
			}
		}
		return out, typ, nil
	case len(def.Intersect) > 0:
		first, typ, err := te.evalObjectSet(ctx, &def.Intersect[0])
		if err != nil {
			return nil, "", err
		}
		cur := make(map[objstore.ObjectRef]*objstore.Object, len(first))
		for _, o := range first {
			cur[o.Ref] = o
		}
		for i := 1; i < len(def.Intersect); i++ {
			part, _, err := te.evalObjectSet(ctx, &def.Intersect[i])
			if err != nil {
				return nil, "", err
			}
			next := map[objstore.ObjectRef]*objstore.Object{}
			for _, o := range part {
				if _, ok := cur[o.Ref]; ok {
					next[o.Ref] = o
				}
			}
			cur = next
		}
		out := make([]*objstore.Object, 0, len(cur))
		for _, o := range first {
			if _, ok := cur[o.Ref]; ok {
				out = append(out, o)
			}
		}
		return out, typ, nil
	case def.Subtract != nil:
		left, typ, err := te.evalObjectSet(ctx, &def.Subtract.Left)
		if err != nil {
			return nil, "", err
		}
		right, _, err := te.evalObjectSet(ctx, &def.Subtract.Right)
		if err != nil {
			return nil, "", err
		}
		drop := make(map[objstore.ObjectRef]bool, len(right))
		for _, o := range right {
			drop[o.Ref] = true
		}
		var out []*objstore.Object
		for _, o := range left {
			if !drop[o.Ref] {
				out = append(out, o)
			}
		}
		return out, typ, nil
	}
	return nil, "", apperr.BadRequest("INVALID_QUERY", "unsupported objectSet node for point-in-time query")
}

// temporalSearch executes a point-in-time Search over one object type.
func (s *Service) temporalSearch(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, req SearchRequest, asOf time.Time) (*Page, error) {
	extra := make([]string, len(req.OrderBy))
	for i, o := range req.OrderBy {
		extra[i] = o.Field
	}
	fields, err := objstore.QueryFields(ont, ot.APIName, req.Where, extra)
	if err != nil {
		return nil, queryErr(err)
	}
	if _, err := s.checkFieldsWithScope(ctx, c, ont, fields); err != nil {
		return nil, err
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}
	hash := temporalSearchHash(ot.APIName, req.Where, req.OrderBy, asOf)
	// Fast path: zero-OFFSET keyset cursor pagination over obj_history.object_snapshot (no 422 ASOF_SCAN_LIMIT_EXCEEDED).
	if ks, ok := s.Store.(TemporalKeysetReconstructor); ok && canUseAsOfKeysetOrder(ot, req.OrderBy) {
		return s.temporalSearchKeyset(ctx, c, ont, ot, ks, req.Where, size, req.PageToken, hash, asOf)
	}
	te, err := newTemporalEvaluator(s, c, ont, asOf)
	if err != nil {
		return nil, err
	}
	all, _, err := te.visibleObjects(ctx, ot.APIName)
	if err != nil {
		return nil, err
	}
	after, err := s.pageTokens().decode(req.PageToken, ont.Version, hash)
	if err != nil {
		return nil, err
	}
	objs, more, err := te.searchSlice(ctx, ot.APIName, all, objstore.SearchQuery{
		Where: req.Where, OrderBy: req.OrderBy, After: after, Limit: size,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	vs, err := s.views(ctx, c, ont, objs)
	if err != nil {
		return nil, err
	}
	page := &Page{Data: vs, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}
	if more && len(objs) > 0 {
		page.NextPageToken = s.pageTokens().encode(objs[len(objs)-1].Position, ont.Version, hash)
	}
	return page, nil
}

// temporalAggregate executes a point-in-time Aggregate over one object type.
func (s *Service) temporalAggregate(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, req AggregateRequest, asOf time.Time) (*AggregateResult, error) {
	extra := objstore.GroupFields(req.GroupBy, req.GroupByBuckets)
	for _, m := range req.Metrics {
		if m.Field != "" {
			extra = append(extra, m.Field)
		}
	}
	fields, err := objstore.QueryFields(ont, ot.APIName, req.Where, extra)
	if err != nil {
		return nil, queryErr(err)
	}
	if _, err := s.checkFieldsWithScope(ctx, c, ont, fields); err != nil {
		return nil, err
	}
	te, err := newTemporalEvaluator(s, c, ont, asOf)
	if err != nil {
		return nil, err
	}
	all, _, err := te.visibleObjects(ctx, ot.APIName)
	if err != nil {
		return nil, err
	}
	rows, more, err := te.aggregateSlice(ctx, ot.APIName, all, objstore.AggQuery{
		Where: req.Where, GroupBy: req.GroupBy, GroupByBuckets: req.GroupByBuckets, Metrics: req.Metrics, Limit: req.Limit,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	if rows == nil {
		rows = []objstore.AggRow{}
	}
	return &AggregateResult{Groups: rows, Truncated: more, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}, nil
}

// temporalLinks executes a point-in-time 1-hop link traversal as of asOf.
func (s *Service) temporalLinks(ctx context.Context, c Caller, ont *spec.CompiledOntology, typ, pk, nav string, limit int, asOf time.Time) (*Page, error) {
	te, err := newTemporalEvaluator(s, c, ont, asOf)
	if err != nil {
		return nil, err
	}
	_, srcByPK, err := te.visibleObjects(ctx, typ)
	if err != nil {
		return nil, err
	}
	if srcByPK[pk] == nil {
		return nil, notFound(objstore.ObjectRef{Type: typ, PK: pk})
	}
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	objs, err := te.linksFrom(ctx, objstore.ObjectRef{Type: typ, PK: pk}, nav, limit)
	if err != nil {
		return nil, queryErr(err)
	}
	vs, err := s.views(ctx, c, ont, objs)
	if err != nil {
		return nil, err
	}
	if n, ok := ont.Navigate(typ, nav); ok && n.Link != nil && len(n.Link.Properties) > 0 {
		level := s.Clearances.LevelFor(c.Groups, c.Clearance)
		actor := c.ActorContext()
		for i, o := range objs {
			if len(o.EdgeProps) > 0 {
				lp, lred, merr := authz.RedactLinkWithMasking(n.Link, o.EdgeProps, level, c.Markings, actor)
				if merr != nil {
					return nil, apperr.New(http.StatusInternalServerError, "MASKING_POLICY_ERROR", "edge maskingPolicy evaluation failed").Wrap(merr)
				}
				vs[i].LinkProperties = lp
				vs[i].LinkRedacted = lred
			}
		}
	}
	return &Page{Data: vs, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}, nil
}

// temporalObjectSetSearch executes a point-in-time composable ObjectSet search as of asOf.
func (s *Service) temporalObjectSetSearch(ctx context.Context, c Caller, ont *spec.CompiledOntology, expanded *objstore.ObjectSetDef, req ObjectSetSearchRequest, asOf time.Time) (*Page, error) {
	var sortFields []string
	for _, ob := range req.OrderBy {
		sortFields = append(sortFields, ob.Field)
	}
	plan, err := objstore.InspectObjectSet(ont, expanded, sortFields)
	if err != nil {
		return nil, queryErr(err)
	}
	if _, err := s.checkFieldsWithScope(ctx, c, ont, plan.Fields); err != nil {
		return nil, err
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}
	hash := temporalObjectSetHash(expanded, req.OrderBy, asOf)
	if simpleTyp, simpleWhere, isSimple := extractSimpleTemporalObjectSet(expanded); isSimple {
		if ot := ont.ObjectTypes[simpleTyp]; ot != nil && canUseAsOfKeysetOrder(ot, req.OrderBy) {
			if ks, ok := s.Store.(TemporalKeysetReconstructor); ok {
				return s.temporalSearchKeyset(ctx, c, ont, ot, ks, simpleWhere, size, req.PageToken, hash, asOf)
			}
		}
	}
	te, err := newTemporalEvaluator(s, c, ont, asOf)
	if err != nil {
		return nil, err
	}
	objsAll, targetTyp, err := te.evalObjectSet(ctx, expanded)
	if err != nil {
		return nil, queryErr(err)
	}
	if targetTyp == "" && plan.Target.Kind == objstore.SetTargetObject {
		targetTyp = plan.Target.Name
	}
	after, err := s.pageTokens().decode(req.PageToken, ont.Version, hash)
	if err != nil {
		return nil, err
	}
	objs, more, err := te.searchSlice(ctx, targetTyp, objsAll, objstore.SearchQuery{
		OrderBy: req.OrderBy, After: after, Limit: size,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	vs, err := s.views(ctx, c, ont, objs)
	if err != nil {
		return nil, err
	}
	vis := VisibilityPerObject
	if plan.Target.Kind == objstore.SetTargetInterface {
		vis = VisibilityScatter
	}
	page := &Page{Data: vs, OntologyVersion: ont.Version, Visibility: vis}
	if more && len(objs) > 0 {
		page.NextPageToken = s.pageTokens().encode(objs[len(objs)-1].Position, ont.Version, hash)
	}
	return page, nil
}

// temporalObjectSetAggregate executes a point-in-time composable ObjectSet aggregation as of asOf.
func (s *Service) temporalObjectSetAggregate(ctx context.Context, c Caller, ont *spec.CompiledOntology, expanded *objstore.ObjectSetDef, req ObjectSetAggregateRequest, asOf time.Time) (*AggregateResult, error) {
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
	if _, err := s.checkFieldsWithScope(ctx, c, ont, plan.Fields); err != nil {
		return nil, err
	}
	te, err := newTemporalEvaluator(s, c, ont, asOf)
	if err != nil {
		return nil, err
	}
	objsAll, targetTyp, err := te.evalObjectSet(ctx, expanded)
	if err != nil {
		return nil, queryErr(err)
	}
	if targetTyp == "" && plan.Target.Kind == objstore.SetTargetObject {
		targetTyp = plan.Target.Name
	}
	rows, more, err := te.aggregateSlice(ctx, targetTyp, objsAll, objstore.AggQuery{
		GroupBy: req.GroupBy, GroupByBuckets: req.GroupByBuckets, Metrics: req.Metrics, Limit: req.Limit,
	})
	if err != nil {
		return nil, queryErr(err)
	}
	if rows == nil {
		rows = []objstore.AggRow{}
	}
	return &AggregateResult{Groups: rows, Truncated: more, OntologyVersion: ont.Version, Visibility: VisibilityPerObject}, nil
}

func temporalSearchHash(typ string, w *objstore.Where, ob []objstore.OrderBy, asOf time.Time) string {
	b, _ := json.Marshal(struct {
		T string
		W any
		O any
		A string
	}{typ, w, ob, asOf.UTC().Format(time.RFC3339Nano)})
	return hashBytes8(b)
}

func temporalObjectSetHash(def *objstore.ObjectSetDef, ob []objstore.OrderBy, asOf time.Time) string {
	b, _ := json.Marshal(struct {
		S any
		O any
		A string
	}{def, ob, asOf.UTC().Format(time.RFC3339Nano)})
	return hashBytes8(b)
}

func hashBytes8(b []byte) string {
	return objectSetHash(&objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: string(b)}}, nil)
}

func isAsOfScanLimitError(err error) bool {
	return errors.Is(err, objstore.ErrAsOfScanLimitExceeded)
}
