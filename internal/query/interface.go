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
	"sort"
	"strconv"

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
// properties: the interface is the query's whole surface, since a field only one implementing
// type has would behave inconsistently (match on that type, error on every other).
func checkInterfaceWhere(it *spec.InterfaceType, w *objstore.Where, orderBy []objstore.OrderBy) error {
	allowed := func(field string) error {
		if _, ok := it.Properties[field]; !ok {
			return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED",
				"%q is not a property of interface %q; interface queries can only filter and sort on the interface's own properties", field, it.APIName)
		}
		return nil
	}
	var walk func(w *objstore.Where) error
	walk = func(w *objstore.Where) error {
		if w == nil {
			return nil
		}
		for _, sub := range w.And {
			if err := walk(&sub); err != nil {
				return err
			}
		}
		for _, sub := range w.Or {
			if err := walk(&sub); err != nil {
				return err
			}
		}
		if err := walk(w.Not); err != nil {
			return err
		}
		if w.Link != nil {
			return apperr.New(http.StatusBadRequest, "FIELD_NOT_PERMITTED", "interface queries cannot traverse links")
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
		return nil
	}
	if err := walk(w); err != nil {
		return err
	}
	for _, ob := range orderBy {
		if err := allowed(ob.Field); err != nil {
			return err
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

// InterfaceSearch returns one page of objects of any type implementing iface, scanning the
// implementing types in a fixed order and moving to the next one each time the current type's
// own Search reports no further page.
func (s *Service) InterfaceSearch(ctx context.Context, c Caller, iface string, req SearchRequest) (*Page, error) {
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	it, types, err := interfaceType(ont, iface)
	if err != nil {
		return nil, err
	}
	if err := checkInterfaceWhere(it, req.Where, req.OrderBy); err != nil {
		return nil, err
	}
	tok, err := decodeScatterToken(req.PageToken)
	if err != nil {
		return nil, err
	}
	if tok.Idx >= len(types) {
		return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "pageToken no longer matches this interface's implementing types")
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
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

// InterfaceAggregate merges per-implementing-type Aggregate results. GroupBy is not supported
// across an interface (each implementing type would need its own group set); use InterfaceSearch
// with a Where clause and count the page instead, or aggregate one concrete type at a time.
func (s *Service) InterfaceAggregate(ctx context.Context, c Caller, iface string, req AggregateRequest) (*AggregateResult, error) {
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	it, types, err := interfaceType(ont, iface)
	if err != nil {
		return nil, err
	}
	if len(req.GroupBy) > 0 {
		return nil, apperr.New(http.StatusBadRequest, "INTERFACE_GROUP_BY_UNSUPPORTED",
			"interface aggregation does not support groupBy; aggregate one object type at a time instead")
	}
	if err := checkInterfaceWhere(it, req.Where, nil); err != nil {
		return nil, err
	}
	merged := map[string]any{}
	counts := map[string]float64{} // metric name -> total count, for a weighted avg
	sawAvg := map[string]bool{}
	visibilities := map[string]bool{}
	truncated := false
	for _, typ := range types {
		res, err := s.Aggregate(ctx, c, typ, req)
		if err != nil {
			return nil, err
		}
		truncated = truncated || res.Truncated
		visibilities[res.Visibility] = true
		if len(res.Groups) == 0 {
			continue
		}
		for name, v := range res.Groups[0].Metrics {
			f, _ := toFloat64(v)
			mt := metricOf(req.Metrics, name)
			switch mt {
			case "count", "sum":
				merged[name] = addFloat(merged[name], f)
			case "min":
				merged[name] = minFloat(merged[name], f)
			case "max":
				merged[name] = maxFloat(merged[name], f)
			case "avg":
				sawAvg[name] = true
				merged[name] = addFloat(merged[name], f) // finished below: arithmetic mean across types
				counts[name]++
			default:
				merged[name] = v
			}
		}
	}
	for name := range sawAvg {
		if n := counts[name]; n > 0 {
			merged[name] = merged[name].(float64) / n
		}
	}
	vis := VisibilityScatter
	if len(visibilities) == 1 {
		for v := range visibilities {
			vis = v
		}
	}
	return &AggregateResult{Groups: []objstore.AggRow{{Metrics: merged}}, Truncated: truncated,
		OntologyVersion: ont.Version, Visibility: vis}, nil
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
