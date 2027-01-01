package query

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ScenarioHeader selects a Copy-on-Write Scenario overlay for read/search/aggregate requests.
const ScenarioHeader = "X-Onto-Scenario"

func (s *Service) isScenarioApprover(c Caller) bool {
	if s.isAuditor(c) {
		return true
	}
	for _, g := range c.Groups {
		for _, ag := range s.ApproverGroups {
			if g == ag {
				return true
			}
		}
	}
	return false
}

// WithScenario resolves scenarioID, checks caller access and lifecycle state, and returns a
// context carrying the Scenario's Copy-on-Write overlay.
func (s *Service) WithScenario(ctx context.Context, ontology, scenarioID string, c Caller) (context.Context, error) {
	scenarioID = strings.TrimSpace(scenarioID)
	if scenarioID == "" {
		return ctx, nil
	}
	if existing := objstore.ScenarioOverlayFromContext(ctx); existing != nil && existing.ScenarioID == scenarioID {
		return ctx, nil
	}
	if s.Scenarios == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCENARIOS_UNAVAILABLE", "scenarios are not configured on this service")
	}
	rec, err := s.Scenarios.GetScenario(ctx, ontology, scenarioID)
	if errors.Is(err, objstore.ErrScenarioNotFound) {
		if childRec, cerr := s.Scenarios.GetCrossOntologyChildScenario(ctx, scenarioID, ontology); cerr == nil && childRec != nil {
			rec, err = childRec, nil
		}
	}
	if err != nil {
		if errors.Is(err, objstore.ErrScenarioNotFound) {
			return nil, apperr.New(http.StatusNotFound, "SCENARIO_NOT_FOUND", "scenario not found")
		}
		return nil, err
	}
	allowed := (c.ID != "" && rec.Meta.CreatedBy == c.ID) ||
		(c.Kind == "AGENT" && c.OnBehalfOf != "" && rec.Meta.CreatedBy == c.OnBehalfOf) ||
		rec.Meta.Visibility == objstore.ScenarioVisibilityOrg ||
		s.isScenarioApprover(c)
	if !allowed {
		if shares, serr := s.Scenarios.ListScenarioShares(ctx, ontology, scenarioID); serr == nil {
			effUser := c.ID
			if c.Kind == "AGENT" && c.OnBehalfOf != "" {
				effUser = c.OnBehalfOf
			}
			for _, sh := range shares {
				if (sh.SubjectType == "USER" && sh.SubjectID == effUser) ||
					(sh.SubjectType == "GROUP" && slices.Contains(c.Groups, sh.SubjectID)) {
					allowed = true
					break
				}
			}
		}
	}
	if !allowed {
		return nil, apperr.New(http.StatusNotFound, "SCENARIO_NOT_FOUND", "scenario not found")
	}
	reqBranch := tenant.BranchFrom(ctx)
	scBranch := tenant.NormalizeBranch(rec.Meta.BranchName)
	if rec.Meta.Status == objstore.ScenarioBranchMerged {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MERGED",
			"scenario %s was created on branch %q which has been merged; upgrade it to main via POST /scenarios/%s/upgrade or discard it",
			scenarioID, scBranch, scenarioID)
	}
	if scBranch != reqBranch {
		return nil, apperr.New(http.StatusConflict, "SCENARIO_BRANCH_MISMATCH",
			"scenario %s belongs to branch %q, not %q", scenarioID, scBranch, reqBranch).
			WithDetails(map[string]any{
				"scenarioId":     scenarioID,
				"scenarioBranch": scBranch,
				"requestBranch":  reqBranch,
			})
	}
	switch rec.Meta.Status {
	case objstore.ScenarioOpen, objstore.ScenarioPendingApproval:
		if rec.Meta.BaseOntologyVer > 0 && s.Ontologies != nil {
			if activeOnt, err := s.Ontologies.Active(ctx); err == nil && activeOnt != nil && activeOnt.Version != rec.Meta.BaseOntologyVer {
				// If a breaking change (such as renameObjectType or dropObjectType) removed or renamed a
				// touched object type between baseOntologyVer and activeOnt, fail closed with 409 SCENARIO_SCHEMA_OUTDATED.
				if rec.Overlay != nil {
					outdated := false
					for _, typ := range rec.Overlay.TouchedTypes() {
						if activeOnt.ObjectTypes[typ] == nil {
							outdated = true
							break
						}
						for _, mig := range activeOnt.Migrations {
							if mig.Type == spec.MigRenameObjectType && (mig.From == typ || mig.To == typ) {
								outdated = true
								break
							}
						}
						if outdated {
							break
						}
					}
					if outdated {
						_, _ = s.Scenarios.UpdateScenarioStatus(ctx, rec.Meta.Ontology, rec.Meta.ScenarioID,
							[]string{objstore.ScenarioOpen, objstore.ScenarioPendingApproval}, objstore.ScenarioSchemaOutdated, "", "")
						return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
							"scenario %s is outdated due to breaking ontology schema changes between v%d and v%d",
							scenarioID, rec.Meta.BaseOntologyVer, activeOnt.Version)
					}
				}
				return nil, apperr.New(http.StatusConflict, "SCENARIO_VERSION_CHANGED",
					"scenario %s was created on ontology v%d while active version is v%d; confirm version adaptation via POST /scenarios/%s/upgrade before querying",
					scenarioID, rec.Meta.BaseOntologyVer, activeOnt.Version, scenarioID).
					WithDetails(map[string]any{
						"scenarioId":            scenarioID,
						"baseOntologyVersion":   rec.Meta.BaseOntologyVer,
						"activeOntologyVersion": activeOnt.Version,
					})
			}
		}
		outCtx := objstore.WithScenarioOverlay(ctx, rec.Overlay)
		parentID := rec.Meta.ScenarioID
		parentOnt := rec.Meta.Ontology
		if rec.Meta.IsCrossOntologyChild && rec.Meta.ParentScenarioID != "" {
			parentID = rec.Meta.ParentScenarioID
			if rec.Meta.ParentOntology != "" {
				parentOnt = rec.Meta.ParentOntology
			}
		}
		fedOverlays := map[string]*objstore.ScenarioOverlay{}
		if rec.Meta.IsCrossOntologyChild && rec.Meta.ParentScenarioID != "" && rec.Meta.ParentOntology != "" {
			if pRec, perr := s.Scenarios.GetScenario(ctx, rec.Meta.ParentOntology, rec.Meta.ParentScenarioID); perr == nil && pRec != nil &&
				(pRec.Meta.Status == objstore.ScenarioOpen || pRec.Meta.Status == objstore.ScenarioPendingApproval) {
				fedOverlays[rec.Meta.ParentOntology] = pRec.Overlay
			}
		}
		if children, cerr := s.Scenarios.ListCrossOntologyChildScenarios(ctx, parentOnt, parentID); cerr == nil {
			for _, cRec := range children {
				if cRec == nil || cRec.Meta.Ontology == ontology {
					continue
				}
				if cRec.Meta.Status != objstore.ScenarioOpen && cRec.Meta.Status != objstore.ScenarioPendingApproval {
					continue
				}
				fedOverlays[cRec.Meta.Ontology] = cRec.Overlay
			}
		}
		if len(fedOverlays) > 0 {
			outCtx = objstore.WithFederatedScenarioOverlays(outCtx, fedOverlays)
		}
		return outCtx, nil
	case objstore.ScenarioCommitted:
		// Edits are already materialized in baseline obj.*; read baseline directly to avoid double-applying.
		return ctx, nil
	case objstore.ScenarioSchemaOutdated:
		return nil, apperr.New(http.StatusConflict, "SCENARIO_SCHEMA_OUTDATED",
			"scenario %s is outdated due to breaking ontology schema changes", scenarioID)
	default:
		return nil, apperr.New(http.StatusConflict, "SCENARIO_STATE_CONFLICT",
			"scenario %s is %s and cannot be queried", scenarioID, rec.Meta.Status)
	}
}

// storeFor returns s.Store directly for SQL-backed *objstore.Store (which rewrites SQL using
// ScenarioOverlayFromContext(ctx)), or wraps in-memory fake Store implementations with an overlay merger.
func (s *Service) storeFor(ctx context.Context) Store {
	ov := objstore.ScenarioOverlayFromContext(ctx)
	if ov == nil {
		return s.Store
	}
	if _, isPG := s.Store.(*objstore.Store); isPG {
		return s.Store
	}
	return &memOverlayStore{base: s.Store, ov: ov}
}

type memOverlayStore struct {
	base Store
	ov   *objstore.ScenarioOverlay
}

func (m *memOverlayStore) GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	base, err := m.base.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	merged := objstore.OverlayGetMany(base, m.ov, refs)
	if ont != nil {
		for _, o := range merged {
			if o != nil {
				if ot := ont.ObjectTypes[o.Ref.Type]; ot != nil {
					objstore.PopulateExprDerivedProps(ot, o.Props)
				}
			}
		}
	}
	return merged, nil
}

func (m *memOverlayStore) Links(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int) ([]*objstore.Object, error) {
	n, ok := ont.Navigate(from.Type, nav)
	if !ok {
		return m.base.Links(ctx, ont, from, nav, limit)
	}
	lt := n.Link
	if lt.ViaObjectType != nil {
		via := lt.ViaObjectType
		selfProp, otherProp := via.FromProperty, via.ToProperty
		if !n.FromSide {
			selfProp, otherProp = otherProp, selfProp
		}
		midObjs, _, err := m.Search(ctx, ont, via.ObjectType, objstore.SearchQuery{
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: selfProp, Value: from.PK}},
			Limit: limit,
		})
		if err != nil || len(midObjs) == 0 {
			return nil, err
		}
		var refs []objstore.ObjectRef
		seen := map[string]bool{}
		edges := map[string]map[string]any{}
		for _, mid := range midObjs {
			if mid.Props[otherProp] == nil {
				continue
			}
			pk := fmt.Sprint(mid.Props[otherProp])
			if pk == "" || seen[pk] {
				continue
			}
			seen[pk] = true
			refs = append(refs, objstore.ObjectRef{Type: n.Target, PK: pk})
			ep := make(map[string]any, len(mid.Props)+2)
			for k, v := range mid.Props {
				ep[k] = v
			}
			ep["_viaPk"] = mid.Ref.PK
			ep["_viaType"] = via.ObjectType
			edges[pk] = ep
		}
		found, err := m.GetMany(ctx, ont, refs)
		if err != nil {
			return nil, err
		}
		out := make([]*objstore.Object, 0, len(refs))
		for _, r := range refs {
			if o := found[r]; o != nil {
				cp := *o
				cp.EdgeProps = edges[r.PK]
				out = append(out, &cp)
			}
		}
		return out, nil
	}
	if lt.ForeignKey != nil {
		fkProp := lt.ForeignKey.Property
		srcHoldsFK := n.FromSide == objstore.FKHolderIsFrom(lt)
		if srcHoldsFK {
			found, err := m.GetMany(ctx, ont, []objstore.ObjectRef{from})
			if err != nil {
				return nil, err
			}
			src := found[from]
			if src == nil || src.Props[fkProp] == nil {
				return nil, nil
			}
			tRef := objstore.ObjectRef{Type: n.Target, PK: fmt.Sprint(src.Props[fkProp])}
			tf, err := m.GetMany(ctx, ont, []objstore.ObjectRef{tRef})
			if err != nil {
				return nil, err
			}
			if o := tf[tRef]; o != nil {
				return []*objstore.Object{o}, nil
			}
			return nil, nil
		}
		objs, _, err := m.Search(ctx, ont, n.Target, objstore.SearchQuery{
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: fkProp, Value: from.PK}},
			Limit: limit,
		})
		return objs, err
	}
	base, err := m.base.Links(ctx, ont, from, nav, limit)
	if err != nil {
		return nil, err
	}
	lovs := m.ov.Links[lt.APIName]
	if len(lovs) == 0 {
		return objstore.OverlaySlice(base, m.ov, n.Target), nil
	}
	pks := map[string]bool{}
	edgeProps := map[string]map[string]any{}
	for _, o := range base {
		pks[o.Ref.PK] = true
		if len(o.EdgeProps) > 0 {
			cp := make(map[string]any, len(o.EdgeProps))
			for k, v := range o.EdgeProps {
				cp[k] = v
			}
			edgeProps[o.Ref.PK] = cp
		}
	}
	for _, lov := range lovs {
		self, other := lov.FromPK, lov.ToPK
		if !n.FromSide {
			self, other = other, self
		}
		if self != from.PK {
			continue
		}
		switch lov.Op {
		case objstore.OpLink, objstore.OpUpdateLink:
			pks[other] = true
			if len(lov.Props) > 0 {
				cur := edgeProps[other]
				if cur == nil {
					cur = map[string]any{}
				}
				for k, v := range lov.Props {
					cur[k] = v
				}
				edgeProps[other] = cur
			}
		default:
			delete(pks, other)
			delete(edgeProps, other)
		}
	}
	var refs []objstore.ObjectRef
	for pk := range pks {
		refs = append(refs, objstore.ObjectRef{Type: n.Target, PK: pk})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].PK < refs[j].PK })
	if limit > 0 && len(refs) > limit {
		refs = refs[:limit]
	}
	found, err := m.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	var out []*objstore.Object
	for _, r := range refs {
		if o := found[r]; o != nil {
			if ep := edgeProps[r.PK]; len(ep) > 0 {
				cp := *o
				cp.EdgeProps = ep
				o = &cp
			}
			out = append(out, o)
		}
	}
	return out, nil
}

func (m *memOverlayStore) allMerged(ctx context.Context, ont *spec.CompiledOntology, typ string, restrict []string, w *objstore.Where) ([]*objstore.Object, error) {
	var baseAll []*objstore.Object
	var after *objstore.Position
	for {
		chunk, more, err := m.base.Search(ctx, ont, typ, objstore.SearchQuery{After: after, Limit: 1000})
		if err != nil {
			return nil, err
		}
		baseAll = append(baseAll, chunk...)
		if !more || len(chunk) == 0 {
			break
		}
		after = chunk[len(chunk)-1].Position
	}
	merged := objstore.OverlaySlice(baseAll, m.ov, typ)
	var allow map[string]bool
	if restrict != nil {
		allow = make(map[string]bool, len(restrict))
		for _, pk := range restrict {
			allow[pk] = true
		}
	}
	ot := ont.ObjectTypes[typ]
	var out []*objstore.Object
	for _, o := range merged {
		if allow != nil && !allow[o.Ref.PK] {
			continue
		}
		if w != nil && ot != nil {
			ok, err := evalWhereForActor(ctx, ot, o.Props, w)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		out = append(out, o)
	}
	return out, nil
}

func (m *memOverlayStore) resolveFieldVal(ctx context.Context, ont *spec.CompiledOntology, o *objstore.Object, field string, vis objstore.VisMap) any {
	if lf, isLinked, err := objstore.ResolveLinkedField(ont, o.Ref.Type, field); err == nil && isLinked && lf != nil {
		linked, lerr := m.Links(ctx, ont, o.Ref, lf.NavName, 1)
		if lerr != nil || len(linked) == 0 || linked[0] == nil {
			return nil
		}
		target := linked[0]
		if ta, ok := vis[lf.TargetType]; ok && !ta.All && ta.PKs != nil {
			found := false
			for _, pk := range ta.PKs {
				if pk == target.Ref.PK {
					found = true
					break
				}
			}
			if !found {
				return nil
			}
		}
		if marks, enforce := objstore.CallerMarkingsFrom(ctx); enforce {
			if tgtOT := ont.ObjectTypes[lf.TargetType]; tgtOT != nil {
				for _, req := range append(append([]string(nil), tgtOT.Markings...), target.Markings...) {
					held := false
					for _, hm := range marks {
						if hm == req {
							held = true
							break
						}
					}
					if !held {
						return nil
					}
				}
			}
		}
		return target.Props[lf.TargetProp.APIName]
	}
	return nestedFieldVal(o.Props, field)
}

func (m *memOverlayStore) Search(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	matched, err := m.allMerged(ctx, ont, typ, q.RestrictPKs, q.Where)
	if err != nil {
		return nil, false, err
	}
	// Pre-populate synthetic props keys for any 1-hop linked orderBy fields so pageObjects sorts accurately.
	var linkedOrder []string
	for _, ob := range q.OrderBy {
		if _, isLinked, lerr := objstore.ResolveLinkedField(ont, typ, ob.Field); lerr == nil && isLinked {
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
				props[lf] = m.resolveFieldVal(ctx, ont, o, lf, q.Vis)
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

// compareNullsLast orders values as the SQL store does.
func compareNullsLast(a, b any, desc bool) int {
	c := compareAny(a, b)
	if desc && a != nil && b != nil {
		return -c
	}
	return c
}

func (m *memOverlayStore) Aggregate(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	matched, err := m.allMerged(ctx, ont, typ, q.RestrictPKs, q.Where)
	if err != nil {
		return nil, false, err
	}
	ot := ont.ObjectTypes[typ]
	reqMetrics := q.Metrics
	if len(reqMetrics) == 0 {
		reqMetrics = []objstore.Metric{{Op: "count"}}
	}
	// Validate percentile & bucket configs upfront so invalid queries always fail consistently.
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
			type rowCombo struct {
				grp     map[string]any
				parts   []string
				geohash string
				pt      objstore.GeoPoint
				hasPt   bool
			}
			combos := []rowCombo{{
				grp:   make(map[string]any, len(q.GroupBy)+len(q.GroupByBuckets)),
				parts: make([]string, 0, len(q.GroupBy)+len(q.GroupByBuckets)),
			}}
			for _, g := range q.GroupBy {
				v := m.resolveFieldVal(ctx, ont, o, g, q.Vis)
				for i := range combos {
					combos[i].grp[g] = v
					combos[i].parts = append(combos[i].parts, fmt.Sprintf("%v", v))
				}
			}
			for _, gb := range q.GroupByBuckets {
				raw := m.resolveFieldVal(ctx, ont, o, gb.Field, q.Vis)
				kind := strings.ToLower(strings.TrimSpace(gb.Kind))
				k := objstore.GroupBucketKey(gb)
				if kind == "arrayunnest" || kind == "array_unnest" {
					var prop *spec.Property
					if lf, isLinked, _ := objstore.ResolveLinkedField(ont, typ, gb.Field); isLinked && lf != nil {
						prop = lf.TargetProp
					} else if ot != nil {
						prop = ot.Properties[gb.Field]
					}
					if prop == nil || prop.Type.Base != spec.TArray || prop.Type.Elem == nil || !prop.Type.Elem.Base.IsScalar() {
						return nil, false, fmt.Errorf("%w: arrayUnnest bucket requires an array<scalar> field", objstore.ErrInvalidQuery)
					}
					var elems []any
					switch arr := raw.(type) {
					case []any:
						elems = arr
					case []string:
						for _, s := range arr {
							elems = append(elems, s)
						}
					}
					if len(elems) == 0 {
						combos = nil
						break
					}
					next := make([]rowCombo, 0, len(combos)*len(elems))
					for _, cb := range combos {
						for _, el := range elems {
							cpGrp := make(map[string]any, len(cb.grp)+1)
							for gk, gv := range cb.grp {
								cpGrp[gk] = gv
							}
							cpGrp[k] = el
							cpParts := append(append([]string(nil), cb.parts...), fmt.Sprintf("%v", el))
							next = append(next, rowCombo{grp: cpGrp, parts: cpParts, geohash: cb.geohash, pt: cb.pt, hasPt: cb.hasPt})
						}
					}
					combos = next
					continue
				}
				var bv any
				switch kind {
				case "", "exact":
					bv = raw
				case "datehistogram", "date_histogram":
					var prop *spec.Property
					if lf, isLinked, _ := objstore.ResolveLinkedField(ont, typ, gb.Field); isLinked && lf != nil {
						prop = lf.TargetProp
					} else if ot != nil {
						prop = ot.Properties[gb.Field]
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
					if lf, isLinked, _ := objstore.ResolveLinkedField(ont, typ, gb.Field); isLinked && lf != nil {
						prop = lf.TargetProp
					} else if ot != nil {
						prop = ot.Properties[gb.Field]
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
				for i := range combos {
					combos[i].grp[k] = bv
					combos[i].parts = append(combos[i].parts, fmt.Sprintf("%v", bv))
					if hasRowPt && !combos[i].hasPt {
						combos[i].geohash = rowGeohash
						combos[i].pt = rowPt
						combos[i].hasPt = true
					}
				}
			}
			if skipRow || len(combos) == 0 {
				continue
			}
			for _, cb := range combos {
				ck := strings.Join(cb.parts, "\x00")
				b := buckets[ck]
				if b == nil {
					b = &bucket{key: ck, group: cb.grp, geohash: cb.geohash}
					buckets[ck] = b
					order = append(order, ck)
				}
				b.objs = append(b.objs, o)
				if cb.hasPt {
					b.sumLat += cb.pt.Lat
					b.sumLon += cb.pt.Lon
					b.geoCount++
				}
			}
			continue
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
					if f, ok := asFloat(m.resolveFieldVal(ctx, ont, o, mt.Field, q.Vis)); ok {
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
						if m.resolveFieldVal(ctx, ont, o, mt.Field, q.Vis) != nil {
							cnt++
						}
					}
					metricsMap[name] = cnt
				}
			case "countdistinct", "distinct_count", "count_distinct":
				uniq := map[string]bool{}
				for _, o := range b.objs {
					v := m.resolveFieldVal(ctx, ont, o, mt.Field, q.Vis)
					if v != nil {
						uniq[fmt.Sprintf("%T:%v", v, v)] = true
					}
				}
				metricsMap[name] = int64(len(uniq))
			case "sum", "avg":
				var sum float64
				var cnt int64
				for _, o := range b.objs {
					if f, ok := asFloat(m.resolveFieldVal(ctx, ont, o, mt.Field, q.Vis)); ok {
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
					v := m.resolveFieldVal(ctx, ont, o, mt.Field, q.Vis)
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

func nestedFieldVal(props map[string]any, field string) any {
	cur := any(props)
	for _, part := range strings.Split(field, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	}
	return 0, false
}

func compareAny(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return 1
	}
	if b == nil {
		return -1
	}
	if fa, oka := asFloat(a); oka {
		if fb, okb := asFloat(b); okb {
			switch {
			case fa < fb:
				return -1
			case fa > fb:
				return 1
			default:
				return 0
			}
		}
	}
	sa, sb := fmt.Sprint(a), fmt.Sprint(b)
	switch {
	case sa < sb:
		return -1
	case sa > sb:
		return 1
	default:
		return 0
	}
}

// ---------- Search Scenario Overlay Patching ----------

func isScenarioCreated(ctx context.Context, typ, pk string) bool {
	ov := objstore.ScenarioOverlayFromContext(ctx)
	if ov == nil {
		return false
	}
	item, ok := ov.Objects[typ][pk]
	return ok && !item.Deleted && item.Op == objstore.OpCreate
}

func hasScenarioOverlay(ctx context.Context, typ string) bool {
	ov := objstore.ScenarioOverlayFromContext(ctx)
	return ov != nil && len(ov.Objects[typ]) > 0
}

func (s *Service) scenarioItemVisible(ctx context.Context, c Caller, ot *spec.ObjectType, pk string, item objstore.ScenarioObjectOverlay, vis visibility) (bool, error) {
	synth := objstore.OverlayToObject(item)
	if synth == nil {
		return false, nil
	}
	if ok, err := s.permitted(c, ot, synth); err != nil || !ok {
		return false, err
	}
	if item.Op == objstore.OpCreate {
		// Caller access to the Scenario was authorized by WithScenario and s.permitted above
		// enforced Markings & RestrictedView on the uncommitted simulated object.
		return true, nil
	}
	switch vis.strategy {
	case VisibilityNone:
		return true, nil
	case VisibilityPushdown:
		if vis.set != nil {
			return vis.set.Has(pk), nil
		}
		return s.visible(ctx, c, ot, pk)
	default:
		return s.visible(ctx, c, ot, pk)
	}
}

func (s *Service) patchTextSearchHits(ctx context.Context, c Caller, ot *spec.ObjectType, typ string, hits []search.Hit,
	where *objstore.Where, queryText string, vis visibility, allStringFields bool) ([]search.Hit, error) {
	ov := objstore.ScenarioOverlayFromContext(ctx)
	if ov == nil || len(ov.Objects[typ]) == 0 {
		return hits, nil
	}
	touched := ov.Objects[typ]
	var out []search.Hit
	maxBaseScore := 1.0
	for _, h := range hits {
		if h.Score > maxBaseScore {
			maxBaseScore = h.Score
		}
		if _, dirty := touched[h.ID]; !dirty {
			out = append(out, h)
		}
	}
	tokens := tokenizeSearch(queryText)
	if len(tokens) == 0 {
		return out, nil
	}
	for pk, item := range touched {
		if item.Deleted {
			continue
		}
		okVis, err := s.scenarioItemVisible(ctx, c, ot, pk, item, vis)
		if err != nil {
			return nil, err
		}
		if !okVis {
			continue
		}
		if where != nil {
			ok, err := evalWhereForActor(ctx, ot, item.FullProps, where)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		matched := matchTextTokens(ot, item.FullProps, tokens, allStringFields)
		if matched == 0 {
			continue
		}
		ratio := float64(matched) / float64(len(tokens))
		out = append(out, search.Hit{ID: pk, Score: maxBaseScore*(0.5+0.6*ratio) + ratio})
	}
	sortSearchHits(out)
	return out, nil
}

func (s *Service) patchVectorSearchHits(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ string, hits []search.Hit,
	where *objstore.Where, vecProp *spec.Property, embedder search.Embedder, queryVec []float32, vis visibility) ([]search.Hit, error) {
	ov := objstore.ScenarioOverlayFromContext(ctx)
	if ov == nil || len(ov.Objects[typ]) == 0 {
		return hits, nil
	}
	if embedder == nil {
		embedder = s.Embedder
	}
	touched := ov.Objects[typ]
	var out []search.Hit
	for _, h := range hits {
		if _, dirty := touched[h.ID]; !dirty {
			out = append(out, h)
		}
	}
	for pk, item := range touched {
		if item.Deleted {
			continue
		}
		okVis, err := s.scenarioItemVisible(ctx, c, ot, pk, item, vis)
		if err != nil {
			return nil, err
		}
		if !okVis {
			continue
		}
		if where != nil {
			ok, err := evalWhereForActor(ctx, ot, item.FullProps, where)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		var srcText string
		if vecProp != nil {
			srcText = s.extractOverlaySourceText(ctx, ont.APIName, ot, vecProp, item.FullProps)
		} else {
			srcText = objectSearchableText(ot, objstore.OverlayToObject(item))
		}
		if srcText == "" || embedder == nil {
			continue
		}
		vecs, err := embedder.Embed(ctx, []string{srcText})
		if err != nil || len(vecs) == 0 {
			continue
		}
		score := (cosineSimilarity(queryVec, vecs[0]) + 1.0) / 2.0
		out = append(out, search.Hit{ID: pk, Score: score})
	}
	sortSearchHits(out)
	return out, nil
}

func (s *Service) extractOverlaySourceText(ctx context.Context, ontology string, ot *spec.ObjectType, vecProp *spec.Property, props map[string]any) string {
	if vecProp == nil || vecProp.DerivedFrom == "" {
		return ""
	}
	raw, _ := props[vecProp.DerivedFrom].(string)
	if raw == "" {
		return ""
	}
	srcProp := ot.Properties[vecProp.DerivedFrom]
	if srcProp != nil && srcProp.Type.Base == spec.TAttachment {
		if s.Attachments == nil {
			return ""
		}
		txt, _ := s.Attachments.ExtractText(ctx, ontology, raw, true)
		return strings.TrimSpace(txt)
	}
	return strings.TrimSpace(raw)
}

func tokenizeSearch(q string) []string {
	var out []string
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	}) {
		if tok != "" && !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out
}

func matchTextTokens(ot *spec.ObjectType, props map[string]any, tokens []string, allStringFields bool) int {
	if ot == nil {
		return 0
	}
	var corpus string
	if !allStringFields && ot.Search != nil && len(ot.Search.TextFields) > 0 {
		var sb strings.Builder
		for _, f := range ot.Search.TextFields {
			if v := props[f]; v != nil {
				sb.WriteString(strings.ToLower(fmt.Sprint(v)))
				sb.WriteByte(' ')
			}
		}
		corpus = sb.String()
	} else {
		corpus = strings.ToLower(objectSearchableText(ot, &objstore.Object{Props: props}))
	}
	matched := 0
	for _, tok := range tokens {
		if strings.Contains(corpus, tok) {
			matched++
		}
	}
	return matched
}

func cosineSimilarity(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := 0; i < n; i++ {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		na += fa * fa
		nb += fb * fb
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func sortSearchHits(hits []search.Hit) {
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
}
