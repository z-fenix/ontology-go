package oms

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// mockObjects are the mockObjects of a contract test. They take the place of the stored objects: a test reads no
// others, whether its function gets them as parameters or asks for them during the call.
type mockObjects struct {
	ont    *spec.CompiledOntology
	byType map[string][]*objstore.Object // sorted by primary key
}

// newMockObjects gives the values of rows the types that stored objects have. A property that a row leaves out is null.
func newMockObjects(ont *spec.CompiledOntology, rows map[string][]map[string]any) (*mockObjects, error) {
	m := &mockObjects{ont: ont, byType: map[string][]*objstore.Object{}}
	for typ, list := range rows {
		ot := ont.ObjectTypes[typ]
		if ot == nil {
			return nil, fmt.Errorf("mockObjects: unknown object type %q", typ)
		}
		for i, row := range list {
			props := make(map[string]any, len(ot.Properties))
			for name, p := range ot.Properties {
				if p.Type.Base != spec.TVector {
					props[name] = nil
				}
			}
			for name, raw := range row {
				p := ot.Properties[name]
				if p == nil {
					return nil, fmt.Errorf("mockObjects.%s[%d]: %s has no property %q", typ, i, typ, name)
				}
				if raw == nil {
					continue
				}
				v, err := action.FunctionValue(ont, p.Type, p.Fields, yamlDate(p.Type.Base, raw))
				if err != nil {
					return nil, fmt.Errorf("mockObjects.%s[%d].%s: %w", typ, i, name, err)
				}
				if s, ok := v.(string); ok && p.Type.Base == spec.TTimestamp {
					if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
						v = t.UTC()
					}
				}
				props[name] = v
			}
			m.byType[typ] = append(m.byType[typ], &objstore.Object{
				Ref: objstore.ObjectRef{Type: typ, PK: objstore.PKString(props[ot.PrimaryKey])}, Version: 1, Props: props})
		}
		slices.SortFunc(m.byType[typ], func(a, b *objstore.Object) int { return strings.Compare(a.Ref.PK, b.Ref.PK) })
	}
	return m, nil
}

// yamlDate undoes what YAML makes of a date without quotes: a time, which the stored ontology has as text.
func yamlDate(base spec.BaseType, v any) any {
	t, isTime := v.(time.Time)
	if s, ok := v.(string); ok && base == spec.TDate {
		parsed, err := time.Parse(time.RFC3339, s)
		t, isTime = parsed, err == nil && parsed.Equal(parsed.Truncate(24*time.Hour))
	}
	switch {
	case isTime && base == spec.TDate:
		return t.Format(time.DateOnly)
	case isTime && base == spec.TTimestamp:
		return t.Format(time.RFC3339Nano)
	}
	return v
}

// Get implements action.FunctionObjects and action.Reader.
func (m *mockObjects) Get(_ context.Context, ref objstore.ObjectRef) (*objstore.Object, error) {
	for _, o := range m.byType[ref.Type] {
		if o.Ref.PK == ref.PK {
			return o, nil
		}
	}
	return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no mock object %s", ref)
}

// ExpandObjectSet implements action.FunctionObjects.
func (m *mockObjects) ExpandObjectSet(_ context.Context, def *objstore.ObjectSetDef) (*objstore.ObjectSetDef, error) {
	raw, err := json.Marshal(def)
	if err != nil {
		return nil, err
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	if refersToSavedSet(tree) {
		return nil, apperr.BadRequest("INVALID_PARAMETER", "a contract test cannot use a saved object set; write out its definition")
	}
	return def, nil
}

func refersToSavedSet(node any) bool {
	switch x := node.(type) {
	case map[string]any:
		if ref, ok := x["ref"].(map[string]any); ok && ref["objectSetId"] != nil {
			return true
		}
		for _, v := range x {
			if refersToSavedSet(v) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(x, refersToSavedSet)
	}
	return false
}

// Find implements action.Reader.
func (m *mockObjects) Find(_ context.Context, typ string, f objstore.Filter, limit int) ([]*objstore.Object, bool, error) {
	var conds []objstore.Where
	value := func(field string, v any) any {
		if ot := m.ont.ObjectTypes[typ]; ot != nil && ot.Properties[field] != nil {
			return yamlDate(ot.Properties[field].Type.Base, v)
		}
		return v
	}
	for name, v := range f.Eq {
		conds = append(conds, objstore.Where{Eq: &objstore.Cmp{Field: name, Value: value(name, v)}})
	}
	for name, vs := range f.In {
		values := make([]any, len(vs))
		for i, v := range vs {
			values[i] = value(name, v)
		}
		conds = append(conds, objstore.Where{In: &objstore.InCmp{Field: name, Values: values}})
	}
	var where *objstore.Where
	if len(conds) > 0 {
		where = &objstore.Where{And: conds}
	}
	found, err := m.search(typ, where, nil)
	if err != nil || len(found) <= limit {
		return found, false, err
	}
	return found[:limit], true, nil
}

func (m *mockObjects) search(typ string, where *objstore.Where, order []objstore.OrderBy) ([]*objstore.Object, error) {
	ot := m.ont.ObjectTypes[typ]
	if ot == nil {
		return nil, apperr.NotFound("object type %q not found", typ)
	}
	found := []*objstore.Object{}
	for _, o := range m.byType[typ] {
		ok, err := objstore.EvalWhere(ot, o.Props, where)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
		}
		if ok {
			found = append(found, o)
		}
	}
	for _, by := range order {
		if ot.Properties[by.Field] == nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%s has no property %q", typ, by.Field)
		}
	}
	slices.SortStableFunc(found, func(a, b *objstore.Object) int {
		for _, by := range order {
			va, vb := a.Props[by.Field], b.Props[by.Field]
			c := 0
			switch {
			case va == nil || vb == nil: // null comes last in both directions
				if c = cmp.Compare(btoi(va == nil), btoi(vb == nil)); c != 0 {
					return c
				}
			case strings.EqualFold(by.Direction, "desc"):
				c = objstore.CompareValues(ot.Properties[by.Field].Type.Base, vb, va)
			default:
				c = objstore.CompareValues(ot.Properties[by.Field].Type.Base, va, vb)
			}
			if c != 0 {
				return c
			}
		}
		return 0
	})
	return found, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

type mockObjectsCtxKey struct{}

// mockObjectAPI answers the queries that a function sends to the object API during a contract test. It serves the
// objects of the test that the call belongs to, and refuses what it cannot answer from them the way query-service would.
func mockObjectAPI() http.Handler {
	r := chi.NewRouter()
	view := func(o *objstore.Object) map[string]any {
		return map[string]any{"type": o.Ref.Type, "pk": o.Ref.PK, "version": o.Version, "properties": o.Props}
	}
	r.Get("/api/v1/ontologies/{ont}/objects/{type}/{pk}", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		pk, err := url.PathUnescape(chi.URLParam(r, "pk"))
		if err != nil || mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("object not found"))
			return
		}
		o, err := mocks.Get(r.Context(), objstore.ObjectRef{Type: chi.URLParam(r, "type"), PK: pk})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, view(o))
	})
	r.Post("/api/v1/ontologies/{ont}/objects/{type}/search", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		if mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("no running contract test"))
			return
		}
		var req struct {
			Where     *objstore.Where    `json:"where"`
			OrderBy   []objstore.OrderBy `json:"orderBy"`
			PageSize  int                `json:"pageSize"`
			PageToken string             `json:"pageToken"`
		}
		if r.ContentLength != 0 {
			if err := httpx.DecodeJSON(r, &req); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
		}
		found, err := mocks.search(chi.URLParam(r, "type"), req.Where, req.OrderBy)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		from := 0
		if req.PageToken != "" {
			if from, err = strconv.Atoi(req.PageToken); err != nil || from < 0 || from > len(found) {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken"))
				return
			}
		}
		to := len(found)
		if req.PageSize > 0 {
			to = min(from+req.PageSize, to)
		}
		page := map[string]any{"ontologyVersion": mocks.ont.Version}
		data := make([]map[string]any, 0, to-from)
		for _, o := range found[from:to] {
			data = append(data, view(o))
		}
		page["data"] = data
		if to < len(found) {
			page["nextPageToken"] = strconv.Itoa(to)
		}
		httpx.WriteJSON(w, http.StatusOK, page)
	})
	unsupported := func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "FUNCTION_TEST_READ_UNSUPPORTED",
			"a contract test cannot answer %s %s: its mockObjects can only be read one by one or searched", r.Method, r.URL.Path))
	}
	r.NotFound(unsupported)
	r.MethodNotAllowed(unsupported)
	return r
}
