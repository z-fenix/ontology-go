// Package query: interface.go answers queries scoped to an interface type (Spec 7.2) instead of
// one concrete object type: "every object implementing Taggable", for instance. It is a thin
// layer over Search/Aggregate — each implementing type is queried with the caller's normal
// visibility strategy (pushdown, per-object, or none), so permission handling is not duplicated
// here.
package query

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// VisibilityScatter marks a result assembled by scanning several implementing types in turn
// (Spec 7.2's interface search), each under its own visibility strategy. It intentionally does
// not collapse to none/pushdown/per_object: those describe a single object type's read, and a
// caller may see one implementing type by pushdown and another per-object in the same page.
const VisibilityScatter = "scatter"

// implementingTypes returns ont's object types that implement iface, sorted for a stable scatter
// order (so the same page token always resumes at the same place).
func implementingTypes(ont *spec.CompiledOntology, iface string) []string {
	var out []string
	for name, ot := range ont.ObjectTypes {
		if ot.ImplementsInterface(iface) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func interfaceType(ont *spec.CompiledOntology, iface string) (*spec.InterfaceType, []string, error) {
	it := ont.InterfaceTypes[iface]
	if it == nil {
		return nil, nil, apperr.New(http.StatusNotFound, "INTERFACE_TYPE_NOT_FOUND", "interface type %q not found", iface)
	}
	types := implementingTypes(ont, iface)
	if len(types) == 0 {
		return it, nil, apperr.New(http.StatusUnprocessableEntity, "INTERFACE_NOT_IMPLEMENTED",
			"interface %q has no implementing object type", iface)
	}
	return it, types, nil
}

// checkInterfaceWhere rejects a filter or sort that reaches outside the interface's own
// properties or declared interface links: the interface is the query's whole surface, since a
// field only one implementing type has would behave inconsistently across implementing types.
func checkInterfaceWhere(ont *spec.CompiledOntology, it *spec.InterfaceType, w *objstore.Where, orderBy []objstore.OrderBy) error {
	var checkIface func(curIt *spec.InterfaceType, w *objstore.Where, depth int) error
	var checkObj func(curOT *spec.ObjectType, w *objstore.Where, depth int) error

	checkObj = func(curOT *spec.ObjectType, w *objstore.Where, depth int) error {
		if w == nil || curOT == nil {
			return nil
		}
		for i := range w.And {
			if err := checkObj(curOT, &w.And[i], depth); err != nil {
				return err
			}
		}
		for i := range w.Or {
			if err := checkObj(curOT, &w.Or[i], depth); err != nil {
				return err
			}
		}
		if err := checkObj(curOT, w.Not, depth); err != nil {
			return err
		}
		if w.Link != nil {
			hops := strings.Split(strings.TrimSpace(w.Link.Path), ".")
			if len(hops) == 0 || hops[0] == "" {
				return apperr.BadRequest("INVALID_QUERY", "link path is required")
			}
			if depth+len(hops) > objstore.MaxLinkDepth {
				return apperr.BadRequest("INVALID_QUERY", "link filter exceeds maximum depth %d", objstore.MaxLinkDepth)
			}
			curName := curOT.APIName
			for _, rawHop := range hops {
				nav, ok := ont.Navigate(curName, strings.TrimSpace(rawHop))
				if !ok {
					return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED", "objectType %q has no link %q", curName, rawHop)
				}
				curName = nav.Target
			}
			return checkObj(ont.ObjectTypes[curName], w.Link.Where, depth+len(hops))
		}
		return nil
	}

	checkIface = func(curIt *spec.InterfaceType, w *objstore.Where, depth int) error {
		if w == nil {
			return nil
		}
		allowed := func(field string) error {
			root := field
			if head, _, dotted := strings.Cut(field, "."); dotted {
				root = head
			}
			if _, ok := curIt.Properties[root]; !ok {
				return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
					"%q is not a property of interface %q; interface queries can only filter and sort on the interface's own properties", root, curIt.APIName)
			}
			return nil
		}
		for i := range w.And {
			if err := checkIface(curIt, &w.And[i], depth); err != nil {
				return err
			}
		}
		for i := range w.Or {
			if err := checkIface(curIt, &w.Or[i], depth); err != nil {
				return err
			}
		}
		if err := checkIface(curIt, w.Not, depth); err != nil {
			return err
		}
		if w.Link != nil {
			hops := strings.Split(strings.TrimSpace(w.Link.Path), ".")
			if len(hops) == 0 || hops[0] == "" {
				return apperr.BadRequest("INVALID_QUERY", "link path is required")
			}
			if depth+len(hops) > objstore.MaxLinkDepth {
				return apperr.BadRequest("INVALID_QUERY", "link filter exceeds maximum depth %d", objstore.MaxLinkDepth)
			}
			curKind := objstore.SetTargetInterface
			curName := curIt.APIName
			for _, rawHop := range hops {
				hop := strings.TrimSpace(rawHop)
				if hop == "" {
					return apperr.BadRequest("INVALID_QUERY", "empty link path segment in %q", w.Link.Path)
				}
				if curKind == objstore.SetTargetInterface {
					cIt := ont.InterfaceTypes[curName]
					if cIt == nil {
						return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED", "interface %q not found", curName)
					}
					var found *spec.InterfaceLink
					for i := range cIt.Links {
						if cIt.Links[i].APIName == hop {
							found = &cIt.Links[i]
							break
						}
					}
					if found == nil {
						return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
							"interface %q declares no link %q", curName, hop)
					}
					if strings.HasPrefix(found.Target, "@") {
						curKind = objstore.SetTargetInterface
						curName = strings.TrimPrefix(found.Target, "@")
					} else {
						curKind = objstore.SetTargetObject
						curName = found.Target
					}
				} else {
					nav, ok := ont.Navigate(curName, hop)
					if !ok {
						return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
							"objectType %q has no link %q", curName, hop)
					}
					curKind = objstore.SetTargetObject
					curName = nav.Target
				}
			}
			if w.Link.Where != nil {
				if curKind == objstore.SetTargetInterface {
					return checkIface(ont.InterfaceTypes[curName], w.Link.Where, depth+len(hops))
				}
				return checkObj(ont.ObjectTypes[curName], w.Link.Where, depth+len(hops))
			}
			return nil
		}
		for _, ref := range []*objstore.Cmp{w.Eq, w.Gt, w.Gte, w.Lt, w.Lte, w.Contains, w.StartsWith} {
			if ref != nil {
				if err := allowed(ref.Field); err != nil {
					return err
				}
			}
		}
		if w.In != nil {
			if err := allowed(w.In.Field); err != nil {
				return err
			}
		}
		if w.IsNull != nil {
			if err := allowed(w.IsNull.Field); err != nil {
				return err
			}
		}
		if w.WithinDistance != nil {
			if err := allowed(w.WithinDistance.Field); err != nil {
				return err
			}
		}
		if w.WithinBoundingBox != nil {
			if err := allowed(w.WithinBoundingBox.Field); err != nil {
				return err
			}
		}
		if w.WithinPolygon != nil {
			if err := allowed(w.WithinPolygon.Field); err != nil {
				return err
			}
		}
		if w.Intersects != nil {
			if err := allowed(w.Intersects.Field); err != nil {
				return err
			}
		}
		if w.GeoContains != nil {
			if err := allowed(w.GeoContains.Field); err != nil {
				return err
			}
		}
		if w.ElemMatch != nil {
			if err := allowed(w.ElemMatch.Field); err != nil {
				return err
			}
		}
		return nil
	}
	if err := checkIface(it, w, 0); err != nil {
		return err
	}
	for _, ob := range orderBy {
		root := ob.Field
		if head, _, dotted := strings.Cut(ob.Field, "."); dotted {
			root = head
		}
		if _, ok := it.Properties[root]; !ok {
			return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
				"%q is not a property of interface %q; interface queries can only filter and sort on the interface's own properties", root, it.APIName)
		}
	}
	return nil
}

// scatterToken is the page token for a multi-type scan: Idx selects implementingTypes()[Idx],
// Inner is that type's own page token (empty: start that type from its first page).
type scatterToken struct {
	Idx   int    `json:"i"`
	Inner string `json:"t"`
}

func encodeScatterToken(idx int, inner string) string {
	if inner == "" && idx == 0 {
		return ""
	}
	b, _ := json.Marshal(scatterToken{Idx: idx, Inner: inner})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeScatterToken(s string) (scatterToken, error) {
	if s == "" {
		return scatterToken{}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return scatterToken{}, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken")
	}
	var t scatterToken
	if err := json.Unmarshal(b, &t); err != nil || t.Idx < 0 {
		return scatterToken{}, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken")
	}
	return t, nil
}

func interfaceQueryFields(ont *spec.CompiledOntology, types []string, w *objstore.Where, extra []string) []objstore.QueryField {
	seen := map[objstore.QueryField]bool{}
	var out []objstore.QueryField
	addMode := func(typ, field string, nullCheckOnly bool) {
		if typ == "" || field == "" {
			return
		}
		qf := objstore.QueryField{Type: typ, Field: field, NullCheckOnly: nullCheckOnly}
		if !seen[qf] {
			seen[qf] = true
			out = append(out, qf)
		}
	}
	add := func(typ, field string) { addMode(typ, field, false) }
	var walk func(curType string, w *objstore.Where)
	walk = func(curType string, w *objstore.Where) {
		if w == nil {
			return
		}
		for i := range w.And {
			walk(curType, &w.And[i])
		}
		for i := range w.Or {
			walk(curType, &w.Or[i])
		}
		walk(curType, w.Not)
		if w.Link != nil && ont != nil {
			next := curType
			okPath := true
			for _, rawHop := range strings.Split(strings.TrimSpace(w.Link.Path), ".") {
				nav, ok := ont.Navigate(next, strings.TrimSpace(rawHop))
				if !ok {
					okPath = false
					break
				}
				next = nav.Target
			}
			if okPath {
				walk(next, w.Link.Where)
			}
			return
		}
		for _, c := range []*objstore.Cmp{w.Eq, w.Gt, w.Gte, w.Lt, w.Lte, w.Contains, w.StartsWith} {
			if c != nil && c.Field != "" {
				add(curType, c.Field)
			}
		}
		if w.In != nil && w.In.Field != "" {
			add(curType, w.In.Field)
		}
		if w.IsNull != nil && w.IsNull.Field != "" {
			addMode(curType, w.IsNull.Field, true)
		}
		if w.WithinDistance != nil && w.WithinDistance.Field != "" {
			add(curType, w.WithinDistance.Field)
		}
		if w.WithinBoundingBox != nil && w.WithinBoundingBox.Field != "" {
			add(curType, w.WithinBoundingBox.Field)
		}
		if w.WithinPolygon != nil && w.WithinPolygon.Field != "" {
			add(curType, w.WithinPolygon.Field)
		}
		if w.Intersects != nil && w.Intersects.Field != "" {
			add(curType, w.Intersects.Field)
		}
		if w.GeoContains != nil && w.GeoContains.Field != "" {
			add(curType, w.GeoContains.Field)
		}
		if w.ElemMatch != nil && w.ElemMatch.Field != "" {
			add(curType, w.ElemMatch.Field)
		}
	}
	for _, t := range types {
		walk(t, w)
		for _, f := range extra {
			add(t, f)
		}
	}
	return out
}

// resolveTypesVisMap narrows extra to what the caller may view of types and of the sources of their derived
// properties and any link filters in w. The strategy is the one shared by all of types, or scatter.
func (s *Service) resolveTypesVisMap(ctx context.Context, c Caller, ont *spec.CompiledOntology, types []string, extra objstore.VisMap) (objstore.VisMap, string, error) {
	return s.resolveTypesVisMapForWhere(ctx, c, ont, types, nil, extra)
}

func (s *Service) resolveTypesVisMapForWhere(ctx context.Context, c Caller, ont *spec.CompiledOntology, types []string, w *objstore.Where, extra objstore.VisMap) (objstore.VisMap, string, error) {
	all := slices.Clone(types)
	if _, ok := s.Store.(SetStore); ok {
		for _, typ := range types {
			all = append(all, objstore.LinkedTypes(ont, typ, w)...)
		}
	}
	visMap, strategies, err := s.resolveVisibility(ctx, c, ont, all, extra)
	if err != nil {
		return nil, "", err
	}
	visMap, err = s.resolveCrossOntologyDerivedVis(ctx, c, ont, all, visMap)
	if err != nil {
		return nil, "", err
	}
	combined := ""
	for _, typ := range types {
		switch strategy := strategies[typ]; {
		case strategy == "":
		case combined == "":
			combined = strategy
		case combined != strategy:
			return visMap, VisibilityScatter, nil
		}
	}
	if combined == "" {
		combined = VisibilityScatter
	}
	return visMap, combined, nil
}

// InterfaceSearch returns one page of objects of any type implementing iface. When backed by a SQL
// SetStore (*objstore.Store), it compiles a single UNION ALL query with exact cross-type ORDER BY;
// otherwise it falls back to per-type scatter pagination.
func (s *Service) InterfaceSearch(ctx context.Context, c Caller, iface string, req SearchRequest) (*Page, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	if req.IncludeFederated {
		return s.federatedInterfaceSearch(ctx, c, ont, iface, req)
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	it, types, err := interfaceType(ont, iface)
	if err != nil {
		return nil, err
	}
	for _, tname := range types {
		if err := s.checkObjectTypePurpose(ont, c, ont.ObjectTypes[tname]); err != nil {
			return nil, err
		}
	}
	if err := checkInterfaceWhere(ont, it, req.Where, req.OrderBy); err != nil {
		return nil, err
	}
	var sortFields []string
	for _, ob := range req.OrderBy {
		sortFields = append(sortFields, ob.Field)
	}
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, interfaceQueryFields(ont, types, req.Where, sortFields))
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

	if ss, ok := s.Store.(SetStore); ok {
		visMap, _, verr := s.resolveTypesVisMapForWhere(ctx, c, ont, types, req.Where, extraVis)
		if verr == nil {
			hash := queryHash("@"+iface, req)
			after, terr := s.pageTokens().decode(req.PageToken, ont.Version, hash)
			if terr != nil {
				return nil, terr
			}
			objs, next, qerr := ss.InterfaceSearch(ctx, ont, iface, objstore.InterfaceSearchQuery{
				Types: types, Where: req.Where, OrderBy: req.OrderBy, After: after, Limit: size, Vis: visMap,
			})
			if qerr != nil {
				return nil, queryErr(qerr)
			}
			vs, verr := s.views(ctx, c, ont, objs)
			if verr != nil {
				return nil, verr
			}
			page := &Page{Data: vs, OntologyVersion: ont.Version, Visibility: VisibilityScatter}
			if next != nil {
				page.NextPageToken = s.pageTokens().encode(next, ont.Version, hash)
			}
			return page, nil
		}
	}

	tok, err := decodeScatterToken(req.PageToken)
	if err != nil {
		return nil, err
	}
	if tok.Idx >= len(types) {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "pageToken no longer matches this interface's implementing types")
	}
	page := &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityScatter}
	idx, inner := tok.Idx, tok.Inner
	for idx < len(types) && len(page.Data) < size {
		innerReq := req
		innerReq.PageToken = inner
		innerReq.PageSize = size - len(page.Data)
		typePage, err := s.Search(ctx, c, types[idx], innerReq)
		if err != nil {
			return nil, err
		}
		page.Data = append(page.Data, typePage.Data...)
		if typePage.ScanLimited {
			page.ScanLimited = true
		}
		if typePage.NextPageToken != "" {
			page.NextPageToken = encodeScatterToken(idx, typePage.NextPageToken)
			return page, nil
		}
		idx++
		inner = ""
	}
	if idx < len(types) {
		page.NextPageToken = encodeScatterToken(idx, "")
	}
	return page, nil
}

// InterfaceAggregate aggregates across all object types implementing iface, supporting cross-type
// GroupBy and weighted averages via SQL UNION ALL when backed by a SetStore.
func (s *Service) InterfaceAggregate(ctx context.Context, c Caller, iface string, req AggregateRequest) (*AggregateResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	if req.IncludeFederated {
		return s.federatedInterfaceAggregate(ctx, c, ont, iface, req)
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	it, types, err := interfaceType(ont, iface)
	if err != nil {
		return nil, err
	}
	for _, tname := range types {
		if err := s.checkObjectTypePurpose(ont, c, ont.ObjectTypes[tname]); err != nil {
			return nil, err
		}
	}
	if err := checkInterfaceWhere(ont, it, req.Where, nil); err != nil {
		return nil, err
	}
	var extraFields []string
	for _, g := range objstore.GroupFields(req.GroupBy, req.GroupByBuckets) {
		if _, ok := it.Properties[g]; !ok {
			return nil, apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
				"%q is not a property of interface %q; interface aggregations can only group on the interface's own properties", g, it.APIName)
		}
		extraFields = append(extraFields, g)
	}
	for _, m := range req.Metrics {
		if m.Field != "" {
			if _, ok := it.Properties[m.Field]; !ok {
				return nil, apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
					"%q is not a property of interface %q", m.Field, it.APIName)
			}
			extraFields = append(extraFields, m.Field)
		}
	}
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, interfaceQueryFields(ont, types, req.Where, extraFields))
	if err != nil {
		return nil, err
	}

	if ss, ok := s.Store.(SetStore); ok {
		visMap, vis, err := s.resolveTypesVisMapForWhere(ctx, c, ont, types, req.Where, extraVis)
		if err != nil {
			return nil, err
		}
		rows, truncated, err := ss.InterfaceAggregate(ctx, ont, iface, objstore.InterfaceAggQuery{
			Types: types, Where: req.Where, GroupBy: req.GroupBy, GroupByBuckets: req.GroupByBuckets, Metrics: req.Metrics, Limit: req.Limit, Vis: visMap,
		})
		if err != nil {
			return nil, queryErr(err)
		}
		if rows == nil {
			rows = []objstore.AggRow{}
		}
		return &AggregateResult{Groups: rows, Truncated: truncated, OntologyVersion: ont.Version, Visibility: vis}, nil
	}

	// Fallback merger for non-SQL fakeStore unit tests (supports both ungrouped and groupBy).
	type groupBucket struct {
		group  map[string]any
		merged map[string]any
		counts map[string]float64
		sawAvg map[string]bool
	}
	var bucketOrder []string
	buckets := map[string]*groupBucket{}
	visibilities := map[string]bool{}
	truncated := false

	for _, typ := range types {
		res, err := s.Aggregate(ctx, c, typ, req)
		if err != nil {
			return nil, err
		}
		truncated = truncated || res.Truncated
		visibilities[res.Visibility] = true
		for _, gr := range res.Groups {
			keyBytes, _ := json.Marshal(gr.Group)
			k := string(keyBytes)
			b, exists := buckets[k]
			if !exists {
				b = &groupBucket{group: gr.Group, merged: map[string]any{}, counts: map[string]float64{}, sawAvg: map[string]bool{}}
				buckets[k] = b
				bucketOrder = append(bucketOrder, k)
			}
			for name, v := range gr.Metrics {
				f, _ := toFloat64(v)
				switch metricOf(req.Metrics, name) {
				case "count", "sum":
					b.merged[name] = addFloat(b.merged[name], f)
				case "min":
					b.merged[name] = minFloat(b.merged[name], f)
				case "max":
					b.merged[name] = maxFloat(b.merged[name], f)
				case "avg":
					b.sawAvg[name] = true
					b.merged[name] = addFloat(b.merged[name], f)
					b.counts[name]++
				default:
					b.merged[name] = v
				}
			}
		}
	}
	sort.Strings(bucketOrder)
	groups := make([]objstore.AggRow, 0, len(bucketOrder))
	for _, k := range bucketOrder {
		b := buckets[k]
		for name := range b.sawAvg {
			if n := b.counts[name]; n > 0 {
				b.merged[name] = b.merged[name].(float64) / n
			}
		}
		groups = append(groups, objstore.AggRow{Group: b.group, Metrics: b.merged})
	}
	if len(groups) == 0 && len(req.GroupBy) == 0 {
		groups = []objstore.AggRow{{Metrics: map[string]any{}}}
	}
	vis := VisibilityScatter
	if len(visibilities) == 1 {
		for v := range visibilities {
			vis = v
		}
	}
	return &AggregateResult{Groups: groups, Truncated: truncated, OntologyVersion: ont.Version, Visibility: vis}, nil
}

func metricOf(metrics []objstore.Metric, name string) string {
	for _, m := range metrics {
		if objstore.MetricName(m) == name {
			return m.Op
		}
	}
	return ""
}

// toFloat64 reads a merged metric value. Count/sum/min/max/avg come back from objstore.Store.
// Aggregate as float64 or int64 for most column types, but as a string for DECIMAL and DATE
// columns (Spec: valueExpr casts them to text to preserve precision) — those parse here too.
func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

func addFloat(cur any, f float64) float64 {
	c, _ := toFloat64(cur)
	return c + f
}

func minFloat(cur any, f float64) float64 {
	c, ok := toFloat64(cur)
	if !ok || f < c {
		return f
	}
	return c
}

func maxFloat(cur any, f float64) float64 {
	c, ok := toFloat64(cur)
	if !ok || f > c {
		return f
	}
	return c
}
