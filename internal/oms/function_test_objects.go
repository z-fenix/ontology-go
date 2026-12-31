package oms

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

type mockLinkEdge struct {
	From     string
	To       string
	Props    map[string]any
	Markings []string
}

// mockObjects are the mockObjects and mockLinks of a contract test, security-trimmed under
// the test's asPrincipal (Markings, sensitivity clearance, RestrictedView, PBAC purpose,
// and cell-level maskingPolicy).
type mockObjects struct {
	ont    *spec.CompiledOntology
	actor  action.QueryActor
	byType map[string][]*objstore.Object // sorted by primary key
	links  map[string][]mockLinkEdge     // keyed by LinkType.APIName
}

// newMockObjects gives the values of rows the types that stored objects have. A property that a row leaves out is null.
func newMockObjects(ont *spec.CompiledOntology, rows map[string][]map[string]any) (*mockObjects, error) {
	return newMockObjectsWithPrincipal(ont, rows, nil, action.QueryActor{ID: functionTestCaller, Kind: "USER"})
}

func newMockObjectsWithPrincipal(
	ont *spec.CompiledOntology,
	rows map[string][]map[string]any,
	rawLinks map[string][]spec.FunctionTestMockLink,
	actor action.QueryActor,
) (*mockObjects, error) {
	m := &mockObjects{
		ont:    ont,
		actor:  actor,
		byType: map[string][]*objstore.Object{},
		links:  map[string][]mockLinkEdge{},
	}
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
			var rowMarkings []string
			for name, raw := range row {
				if name == "__markings" {
					rowMarkings = parseMockMarkings(raw)
					continue
				}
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
				Ref:      objstore.ObjectRef{Type: typ, PK: objstore.PKString(props[ot.PrimaryKey])},
				Version:  1,
				Markings: rowMarkings,
				Props:    props,
			})
		}
		slices.SortFunc(m.byType[typ], func(a, b *objstore.Object) int { return strings.Compare(a.Ref.PK, b.Ref.PK) })
	}

	// Normalize explicit mockLinks and coerce link property values against the link schema.
	for ltName, list := range rawLinks {
		lt := ont.LinkTypes[ltName]
		if lt == nil {
			return nil, fmt.Errorf("mockLinks: unknown link type %q", ltName)
		}
		var propDefs map[string]*spec.Property
		if lt.ViaObjectType != nil {
			if midOT := ont.ObjectTypes[lt.ViaObjectType.ObjectType]; midOT != nil {
				propDefs = midOT.Properties
			}
		} else {
			propDefs = lt.Properties
		}
		for i, edge := range list {
			eProps := make(map[string]any, len(propDefs))
			for pn := range propDefs {
				eProps[pn] = nil
			}
			for pn, raw := range edge.Properties {
				p := propDefs[pn]
				if p == nil {
					return nil, fmt.Errorf("mockLinks.%s[%d]: link type %s has no property %q", ltName, i, ltName, pn)
				}
				if raw == nil {
					continue
				}
				v, err := action.FunctionValue(ont, p.Type, p.Fields, yamlDate(p.Type.Base, raw))
				if err != nil {
					return nil, fmt.Errorf("mockLinks.%s[%d].%s: %w", ltName, i, pn, err)
				}
				if s, ok := v.(string); ok && p.Type.Base == spec.TTimestamp {
					if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
						v = t.UTC()
					}
				}
				eProps[pn] = v
			}
			m.links[ltName] = append(m.links[ltName], mockLinkEdge{
				From:     strings.TrimSpace(edge.From),
				To:       strings.TrimSpace(edge.To),
				Props:    eProps,
				Markings: append([]string(nil), edge.Markings...),
			})
		}
	}
	return m, nil
}

func parseMockMarkings(raw any) []string {
	switch mv := raw.(type) {
	case []string:
		out := make([]string, 0, len(mv))
		for _, s := range mv {
			if t := strings.ToUpper(strings.TrimSpace(s)); t != "" {
				out = append(out, t)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(mv))
		for _, item := range mv {
			if t := strings.ToUpper(strings.TrimSpace(fmt.Sprint(item))); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	return nil
}

func (m *mockObjects) actorContext() authz.ActorContext {
	return authz.ActorContext{
		ID:         m.actor.ID,
		OrgID:      m.actor.OrgID,
		Email:      m.actor.Email,
		Department: m.actor.Department,
		Groups:     m.actor.Groups,
		Roles:      m.actor.Roles,
		Attributes: m.actor.Attributes,
	}
}

func (m *mockObjects) effectiveClearance() spec.Sensitivity {
	return (authz.Clearances{}).LevelFor(m.actor.Groups, m.actor.Clearance)
}

func (m *mockObjects) activePurposes() []string {
	if len(m.actor.AuthorizedPurposes) > 0 {
		return authz.NormalizePurposes(m.actor.AuthorizedPurposes)
	}
	if strings.TrimSpace(m.actor.Purpose) != "" {
		return authz.NormalizePurposes([]string{m.actor.Purpose})
	}
	return nil
}

func (m *mockObjects) checkObjectTypePurpose(ot *spec.ObjectType) error {
	if ot == nil || (!ot.RequirePurpose && len(ot.AllowedPurposes) == 0) {
		return nil
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, m.activePurposes()); ok {
		return nil
	}
	return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
		"object type %q requires an authorized compliance purpose (%s)", ot.APIName, auth.HeaderPurpose)
}

func (m *mockObjects) rowVisible(ot *spec.ObjectType, o *objstore.Object) bool {
	if ot == nil || o == nil {
		return false
	}
	if !authz.ObjectTypePermittedByMarkings(ot, m.actor.Markings) || !authz.SatisfiesMarkings(m.actor.Markings, o.Markings) {
		return false
	}
	if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
		ok, _, _, err := authz.MatchRestrictedView(ot, m.actorContext(), o.Props)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

// trimObject applies sensitivity clearance, CBAC Markings, PBAC property purpose, and cell-level
// MaskingPolicy to o, returning a copy with redacted/masked properties and the sorted redacted field list.
func (m *mockObjects) trimObject(ot *spec.ObjectType, o *objstore.Object) (*objstore.Object, []string) {
	if ot == nil || o == nil {
		return o, nil
	}
	clearance := m.effectiveClearance()
	purposes := m.activePurposes()
	actorCtx := m.actorContext()

	props, redacted := authz.RedactWithMarkings(ot, o.Props, clearance, m.actor.Markings, nil)
	redSet := make(map[string]bool, len(redacted))
	for _, r := range redacted {
		redSet[r] = true
	}
	for name, p := range ot.Properties {
		if redSet[name] {
			continue
		}
		if !authz.PropertyPermittedByPurpose(p, purposes) {
			props[name] = nil
			redSet[name] = true
			redacted = append(redacted, name)
			continue
		}
		if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
			unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, actorCtx, o.Props)
			if err != nil || !unmasked {
				props[name] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), props[name])
				redSet[name] = true
				redacted = append(redacted, name)
			}
		}
	}
	sort.Strings(redacted)
	cp := *o
	cp.Props = props
	return &cp, redacted
}

func (m *mockObjects) checkFieldsPermitted(fields []objstore.QueryField) error {
	clearance := m.effectiveClearance()
	purposes := m.activePurposes()
	actorCtx := m.actorContext()
	for _, f := range fields {
		if strings.HasPrefix(f.Type, "link:") {
			lt := m.ont.LinkTypes[strings.TrimPrefix(f.Type, "link:")]
			if lt == nil {
				continue
			}
			p := lt.Properties[f.Field]
			if p == nil {
				continue
			}
			if !authz.PropertyPermittedByMarkings(p, m.actor.Markings) || authz.NeedsRedaction(p, clearance) || !authz.PropertyPermittedByPurpose(p, purposes) {
				return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"link property %s.%s cannot be filtered by principal %q", lt.APIName, f.Field, m.actor.ID)
			}
			if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
				if bypassed, _ := authz.HasMaskingBypassRole(p.MaskingPolicy, actorCtx); !bypassed {
					return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
						"masked link property %s.%s cannot be filtered without bypass role", lt.APIName, f.Field)
				}
			}
			continue
		}
		ot := m.ont.ObjectTypes[f.Type]
		if ot == nil {
			continue
		}
		p := ot.Properties[f.Field]
		if p == nil {
			continue
		}
		if !authz.PropertyPermittedByMarkings(p, m.actor.Markings) || authz.NeedsRedaction(p, clearance) || !authz.PropertyPermittedByPurpose(p, purposes) {
			return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"property %s.%s cannot be filtered, sorted, or aggregated by principal %q", f.Type, f.Field, m.actor.ID)
		}
		if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
			if bypassed, _ := authz.HasMaskingBypassRole(p.MaskingPolicy, actorCtx); !bypassed {
				return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"masked property %s.%s cannot be queried without bypass role", f.Type, f.Field)
			}
		}
	}
	return nil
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
	ot := m.ont.ObjectTypes[ref.Type]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no mock object %s", ref)
	}
	if err := m.checkObjectTypePurpose(ot); err != nil {
		return nil, err
	}
	for _, o := range m.byType[ref.Type] {
		if o.Ref.PK == ref.PK {
			if !m.rowVisible(ot, o) {
				return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no visible mock object %s", ref)
			}
			trimmed, _ := m.trimObject(ot, o)
			return trimmed, nil
		}
	}
	return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no mock object %s", ref)
}

func (m *mockObjects) getView(ref objstore.ObjectRef) (map[string]any, error) {
	ot := m.ont.ObjectTypes[ref.Type]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no mock object %s", ref)
	}
	if err := m.checkObjectTypePurpose(ot); err != nil {
		return nil, err
	}
	for _, o := range m.byType[ref.Type] {
		if o.Ref.PK == ref.PK {
			if !m.rowVisible(ot, o) {
				return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no visible mock object %s", ref)
			}
			return m.objectView(ot, o), nil
		}
	}
	return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "the test has no mock object %s", ref)
}

func (m *mockObjects) objectView(ot *spec.ObjectType, o *objstore.Object) map[string]any {
	trimmed, redacted := m.trimObject(ot, o)
	out := map[string]any{
		"type":       trimmed.Ref.Type,
		"pk":         trimmed.Ref.PK,
		"version":    trimmed.Version,
		"properties": trimmed.Props,
	}
	if len(trimmed.Markings) > 0 {
		out["markings"] = trimmed.Markings
	}
	if len(redacted) > 0 {
		out["__redacted"] = redacted
	}
	return out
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
	if err := m.checkObjectTypePurpose(ot); err != nil {
		return nil, err
	}
	extra := make([]string, 0, len(order))
	for _, by := range order {
		if ot.Properties[by.Field] == nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%s has no property %q", typ, by.Field)
		}
		extra = append(extra, by.Field)
	}
	fields, err := objstore.QueryFields(m.ont, typ, where, extra)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
	}
	if err := m.checkFieldsPermitted(fields); err != nil {
		return nil, err
	}
	found := []*objstore.Object{}
	for _, o := range m.byType[typ] {
		if !m.rowVisible(ot, o) {
			continue
		}
		ok, err := objstore.EvalWhere(ot, o.Props, where)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
		}
		if ok {
			trimmed, _ := m.trimObject(ot, o)
			found = append(found, trimmed)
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

// resolveMockLink finds the LinkType and direction for traversing nav starting from srcType,
// matching internal/objstore.resolveLink (From.APIName navigates From->To; To.APIName navigates To->From).
func (m *mockObjects) resolveMockLink(srcType, nav string) (*spec.LinkType, bool, string, error) {
	names := make([]string, 0, len(m.ont.LinkTypes))
	for name := range m.ont.LinkTypes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lt := m.ont.LinkTypes[name]
		if lt.From.ObjectType == srcType && (lt.From.APIName == nav || lt.APIName == nav) {
			return lt, true, lt.To.ObjectType, nil
		}
		if lt.To.ObjectType == srcType && lt.To.APIName == nav {
			return lt, false, lt.From.ObjectType, nil
		}
	}
	return nil, false, "", apperr.BadRequest("INVALID_QUERY", "object type %q has no link navigation %q", srcType, nav)
}

// traverseMockLink returns visible target objects reachable from srcObjs along nav, applying optional edgeWhere
// (including edge property Markings/sensitivity/masking protection).
func (m *mockObjects) traverseMockLink(srcType string, srcObjs []*objstore.Object, nav string, edgeWhere *objstore.Where) (string, []*objstore.Object, error) {
	lt, forward, targetType, err := m.resolveMockLink(srcType, nav)
	if err != nil {
		return "", nil, err
	}
	targetOT := m.ont.ObjectTypes[targetType]
	if targetOT == nil {
		return "", nil, apperr.NotFound("object type %q not found", targetType)
	}
	if err := m.checkObjectTypePurpose(targetOT); err != nil {
		return "", nil, err
	}

	// Build a synthetic ObjectType for evaluating edgeWhere over link properties.
	var edgeOT *spec.ObjectType
	if lt.ViaObjectType != nil {
		edgeOT = m.ont.ObjectTypes[lt.ViaObjectType.ObjectType]
	} else {
		edgeOT = &spec.ObjectType{APIName: "link:" + lt.APIName, Properties: lt.Properties}
	}
	if edgeWhere != nil && edgeOT == nil {
		return "", nil, apperr.BadRequest("INVALID_QUERY", "link %q has no edge properties for edgeWhere", lt.APIName)
	}

	srcPKs := make(map[string]bool, len(srcObjs))
	for _, o := range srcObjs {
		srcPKs[o.Ref.PK] = true
	}
	targetByPK := make(map[string]*objstore.Object, len(m.byType[targetType]))
	for _, o := range m.byType[targetType] {
		targetByPK[o.Ref.PK] = o
	}

	hitPKs := map[string]bool{}
	clearance := m.effectiveClearance()
	purposes := m.activePurposes()
	actorCtx := m.actorContext()

	evalEdge := func(edgeProps map[string]any, edgeMarkings []string) (bool, error) {
		if len(edgeMarkings) > 0 && !authz.SatisfiesMarkings(m.actor.Markings, edgeMarkings) {
			return false, nil
		}
		if edgeWhere == nil {
			return true, nil
		}
		// Ensure protected/masked edge properties cannot be inferred via side-channel edgeWhere.
		if edgeOT != nil {
			for pn, p := range edgeOT.Properties {
				if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
					unmasked, _, _, err := authz.MatchPropertyMasking(edgeOT, p, actorCtx, edgeProps)
					if err != nil || !unmasked {
						edgeProps = cloneMap(edgeProps)
						edgeProps[pn] = nil
					}
				}
				if !authz.PropertyPermittedByMarkings(p, m.actor.Markings) || authz.NeedsRedaction(p, clearance) || !authz.PropertyPermittedByPurpose(p, purposes) {
					edgeProps = cloneMap(edgeProps)
					edgeProps[pn] = nil
				}
			}
		}
		return objstore.EvalWhere(edgeOT, edgeProps, edgeWhere)
	}

	// 1. Explicit mockLinks edges.
	for _, edge := range m.links[lt.APIName] {
		fromPK, toPK := edge.From, edge.To
		if !forward {
			fromPK, toPK = edge.To, edge.From
		}
		if !srcPKs[fromPK] {
			continue
		}
		ok, eerr := evalEdge(edge.Props, edge.Markings)
		if eerr != nil {
			return "", nil, apperr.BadRequest("INVALID_QUERY", "%v", eerr)
		}
		if ok {
			hitPKs[toPK] = true
		}
	}

	// 2. Foreign-key edges inferred directly from mockObjects.
	if lt.ForeignKey != nil && edgeWhere == nil {
		fkProp := lt.ForeignKey.Property
		if lt.ForeignKey.On == srcType {
			for _, sObj := range srcObjs {
				if v := sObj.Props[fkProp]; v != nil {
					if pk := objstore.PKString(v); pk != "" {
						hitPKs[pk] = true
					}
				}
			}
		} else if lt.ForeignKey.On == targetType {
			for _, tObj := range m.byType[targetType] {
				if v := tObj.Props[fkProp]; v != nil {
					if pk := objstore.PKString(v); srcPKs[pk] {
						hitPKs[tObj.Ref.PK] = true
					}
				}
			}
		}
	}

	// 3. Objectified link (viaObjectType) edges inferred from mockObjects[midType].
	if lt.ViaObjectType != nil {
		midOT := m.ont.ObjectTypes[lt.ViaObjectType.ObjectType]
		if midOT != nil {
			for _, midObj := range m.byType[midOT.APIName] {
				if !m.rowVisible(midOT, midObj) {
					continue
				}
				fromPK := objstore.PKString(midObj.Props[lt.ViaObjectType.FromProperty])
				toPK := objstore.PKString(midObj.Props[lt.ViaObjectType.ToProperty])
				if !forward {
					fromPK, toPK = toPK, fromPK
				}
				if !srcPKs[fromPK] {
					continue
				}
				ok, eerr := evalEdge(midObj.Props, midObj.Markings)
				if eerr != nil {
					return "", nil, apperr.BadRequest("INVALID_QUERY", "%v", eerr)
				}
				if ok {
					hitPKs[toPK] = true
				}
			}
		}
	}

	out := make([]*objstore.Object, 0, len(hitPKs))
	for _, tObj := range m.byType[targetType] {
		if !hitPKs[tObj.Ref.PK] || !m.rowVisible(targetOT, tObj) {
			continue
		}
		trimmed, _ := m.trimObject(targetOT, tObj)
		out = append(out, trimmed)
	}
	return targetType, out, nil
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *mockObjects) evalObjectSet(def *objstore.ObjectSetDef, extraFields []string) (string, []*objstore.Object, error) {
	plan, err := objstore.InspectObjectSet(m.ont, def, extraFields)
	if err != nil {
		return "", nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
	}
	for _, tname := range plan.Types {
		if err := m.checkObjectTypePurpose(m.ont.ObjectTypes[tname]); err != nil {
			return "", nil, err
		}
	}
	if err := m.checkFieldsPermitted(plan.Fields); err != nil {
		return "", nil, err
	}
	return m.evalObjectSetNode(def)
}

func (m *mockObjects) evalObjectSetNode(def *objstore.ObjectSetDef) (string, []*objstore.Object, error) {
	switch {
	case def.Base != nil:
		if def.Base.ObjectType != "" {
			objs, err := m.search(def.Base.ObjectType, nil, nil)
			return def.Base.ObjectType, objs, err
		}
		return "", nil, apperr.BadRequest("INVALID_QUERY", "interface objectSet evaluation is not supported in mockObjects without narrowTo")

	case def.Filter != nil:
		typ, objs, err := m.evalObjectSetNode(&def.Filter.From)
		if err != nil {
			return "", nil, err
		}
		ot := m.ont.ObjectTypes[typ]
		var kept []*objstore.Object
		for _, o := range objs {
			// Evaluate against raw row props for accurate filtering (fields were already permission-checked).
			raw := m.findRaw(typ, o.Ref.PK)
			props := o.Props
			if raw != nil {
				props = raw.Props
			}
			ok, err := objstore.EvalWhere(ot, props, def.Filter.Where)
			if err != nil {
				return "", nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
			}
			if ok {
				kept = append(kept, o)
			}
		}
		return typ, kept, nil

	case def.SearchAround != nil:
		if head, tail, dotted := strings.Cut(def.SearchAround.Link, "."); dotted {
			step1 := objstore.ObjectSetDef{SearchAround: &objstore.SearchAroundObjectSet{From: def.SearchAround.From, Link: head}}
			step2 := objstore.ObjectSetDef{SearchAround: &objstore.SearchAroundObjectSet{From: step1, Link: tail, EdgeWhere: def.SearchAround.EdgeWhere}}
			return m.evalObjectSetNode(&step2)
		}
		srcType, srcObjs, err := m.evalObjectSetNode(&def.SearchAround.From)
		if err != nil {
			return "", nil, err
		}
		return m.traverseMockLink(srcType, srcObjs, def.SearchAround.Link, def.SearchAround.EdgeWhere)

	case def.Union != nil:
		var typ string
		seen := map[string]*objstore.Object{}
		for i := range def.Union {
			t, list, err := m.evalObjectSetNode(&def.Union[i])
			if err != nil {
				return "", nil, err
			}
			typ = t
			for _, o := range list {
				seen[o.Ref.PK] = o
			}
		}
		return typ, sortedObjMap(seen), nil

	case def.Intersect != nil:
		var typ string
		var common map[string]*objstore.Object
		for i := range def.Intersect {
			t, list, err := m.evalObjectSetNode(&def.Intersect[i])
			if err != nil {
				return "", nil, err
			}
			typ = t
			cur := map[string]*objstore.Object{}
			for _, o := range list {
				cur[o.Ref.PK] = o
			}
			if common == nil {
				common = cur
			} else {
				for pk := range common {
					if _, ok := cur[pk]; !ok {
						delete(common, pk)
					}
				}
			}
		}
		return typ, sortedObjMap(common), nil

	case def.Subtract != nil:
		typ, left, err := m.evalObjectSetNode(&def.Subtract.Left)
		if err != nil {
			return "", nil, err
		}
		_, right, err := m.evalObjectSetNode(&def.Subtract.Right)
		if err != nil {
			return "", nil, err
		}
		drop := map[string]bool{}
		for _, o := range right {
			drop[o.Ref.PK] = true
		}
		var kept []*objstore.Object
		for _, o := range left {
			if !drop[o.Ref.PK] {
				kept = append(kept, o)
			}
		}
		return typ, kept, nil
	}
	return "", nil, apperr.New(http.StatusUnprocessableEntity, "FUNCTION_TEST_READ_UNSUPPORTED", "unsupported objectSet operator in contract test")
}

func (m *mockObjects) findRaw(typ, pk string) *objstore.Object {
	for _, o := range m.byType[typ] {
		if o.Ref.PK == pk {
			return o
		}
	}
	return nil
}

func sortedObjMap(in map[string]*objstore.Object) []*objstore.Object {
	out := make([]*objstore.Object, 0, len(in))
	for _, o := range in {
		out = append(out, o)
	}
	slices.SortFunc(out, func(a, b *objstore.Object) int { return strings.Compare(a.Ref.PK, b.Ref.PK) })
	return out
}

// SearchCallback implements action.ExtendedReader for contract tests.
func (m *mockObjects) SearchCallback(_ context.Context, req action.CallbackSearchRequest) (*action.CallbackSearchResponse, error) {
	found, err := m.search(req.Type, req.Where, req.OrderBy)
	if err != nil {
		return nil, err
	}
	return paginateMockWireObjects(found, req.PageSize, req.PageToken)
}

// SearchAroundCallback implements action.ExtendedReader for contract tests.
func (m *mockObjects) SearchAroundCallback(_ context.Context, req action.CallbackSearchAroundRequest) (*action.CallbackSearchResponse, error) {
	setDef, _, err := action.BuildSearchAroundObjectSet(m.ont, req)
	if err != nil {
		return nil, err
	}
	extra := make([]string, 0, len(req.OrderBy))
	for _, ob := range req.OrderBy {
		extra = append(extra, ob.Field)
	}
	targetType, objs, err := m.evalObjectSet(setDef, extra)
	if err != nil {
		return nil, err
	}
	action.SortObjectsByOrder(m.ont.ObjectTypes[targetType], objs, req.OrderBy)
	return paginateMockWireObjects(objs, req.PageSize, req.PageToken)
}

// AggregateCallback implements action.ExtendedReader for contract tests.
func (m *mockObjects) AggregateCallback(_ context.Context, req action.CallbackAggregateRequest) (*action.CallbackAggregateResponse, error) {
	extra := append([]string(nil), req.GroupBy...)
	for _, mt := range req.Metrics {
		if mt.Field != "" {
			extra = append(extra, mt.Field)
		}
	}
	var typ string
	var objs []*objstore.Object
	var err error
	if req.ObjectSet != nil {
		os := *req.ObjectSet
		if req.Where != nil {
			os = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: os, Where: req.Where}}
		}
		typ, objs, err = m.evalObjectSet(&os, extra)
		if err != nil {
			return nil, err
		}
	} else {
		typ = req.Type
		ot := m.ont.ObjectTypes[typ]
		if ot == nil {
			return nil, apperr.NotFound("object type %q not found", typ)
		}
		if err := m.checkObjectTypePurpose(ot); err != nil {
			return nil, err
		}
		fields, ferr := objstore.QueryFields(m.ont, typ, req.Where, extra)
		if ferr != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", ferr)
		}
		if err := m.checkFieldsPermitted(fields); err != nil {
			return nil, err
		}
		objs, err = m.search(typ, req.Where, nil)
		if err != nil {
			return nil, err
		}
	}
	groups, trunc, err := action.ComputeInMemoryAggregate(m.ont.ObjectTypes[typ], objs, req.GroupBy, req.Metrics, req.Limit)
	if err != nil {
		return nil, err
	}
	return &action.CallbackAggregateResponse{Groups: groups, Truncated: trunc}, nil
}

func paginateMockWireObjects(found []*objstore.Object, pageSize int, pageToken string) (*action.CallbackSearchResponse, error) {
	from := 0
	if pageToken != "" {
		v, err := strconv.Atoi(pageToken)
		if err != nil || v < 0 || v > len(found) {
			return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken")
		}
		from = v
	}
	to := len(found)
	if pageSize > 0 && from+pageSize < to {
		to = from + pageSize
	}
	data := make([]*action.WireObject, 0, to-from)
	for _, o := range found[from:to] {
		data = append(data, &action.WireObject{
			Type:     o.Ref.Type,
			PK:       o.Ref.PK,
			Version:  o.Version,
			Markings: o.Markings,
			Props:    o.Props,
		})
	}
	next := ""
	if to < len(found) {
		next = strconv.Itoa(to)
	}
	return &action.CallbackSearchResponse{Data: data, NextPageToken: next}, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

type mockObjectsCtxKey struct{}

// mockObjectAPI answers the queries that a function sends to the object API during a contract test,
// serving single-object GET, link traversal, search, aggregate, and ObjectSet search/aggregate
// strictly from mockObjects + mockLinks trimmed under asPrincipal.
func mockObjectAPI() http.Handler {
	r := chi.NewRouter()
	pageResponse := func(w http.ResponseWriter, r *http.Request, mocks *mockObjects, typ string, found []*objstore.Object, pageSize int, pageToken string) {
		from := 0
		if pageToken != "" {
			v, err := strconv.Atoi(pageToken)
			if err != nil || v < 0 || v > len(found) {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken"))
				return
			}
			from = v
		}
		to := len(found)
		if pageSize > 0 {
			to = min(from+pageSize, to)
		}
		ot := mocks.ont.ObjectTypes[typ]
		page := map[string]any{"ontologyVersion": mocks.ont.Version}
		data := make([]map[string]any, 0, to-from)
		for _, o := range found[from:to] {
			if raw := mocks.findRaw(typ, o.Ref.PK); raw != nil && ot != nil {
				data = append(data, mocks.objectView(ot, raw))
			} else {
				data = append(data, map[string]any{"type": o.Ref.Type, "pk": o.Ref.PK, "version": o.Version, "properties": o.Props})
			}
		}
		page["data"] = data
		if to < len(found) {
			page["nextPageToken"] = strconv.Itoa(to)
		}
		httpx.WriteJSON(w, http.StatusOK, page)
	}

	r.Get("/api/v1/ontologies/{ont}/objects/{type}/{pk}", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		pk, err := url.PathUnescape(chi.URLParam(r, "pk"))
		if err != nil || mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("object not found"))
			return
		}
		v, err := mocks.getView(objstore.ObjectRef{Type: chi.URLParam(r, "type"), PK: pk})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, v)
	})

	r.Get("/api/v1/ontologies/{ont}/objects/{type}/{pk}/links/{link}", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		pk, err := url.PathUnescape(chi.URLParam(r, "pk"))
		if err != nil || mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("no running contract test"))
			return
		}
		srcType := chi.URLParam(r, "type")
		srcObj, err := mocks.Get(r.Context(), objstore.ObjectRef{Type: srcType, PK: pk})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		targetType, found, err := mocks.traverseMockLink(srcType, []*objstore.Object{srcObj}, chi.URLParam(r, "link"), nil)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		pageSize, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
		pageResponse(w, r, mocks, targetType, found, pageSize, r.URL.Query().Get("pageToken"))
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
		typ := chi.URLParam(r, "type")
		found, err := mocks.search(typ, req.Where, req.OrderBy)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		pageResponse(w, r, mocks, typ, found, req.PageSize, req.PageToken)
	})

	r.Post("/api/v1/ontologies/{ont}/objects/{type}/aggregate", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		if mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("no running contract test"))
			return
		}
		var req struct {
			Where   *objstore.Where   `json:"where"`
			GroupBy []string          `json:"groupBy"`
			Metrics []objstore.Metric `json:"metrics"`
			Limit   int               `json:"limit"`
		}
		if r.ContentLength != 0 {
			if err := httpx.DecodeJSON(r, &req); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
		}
		out, err := mocks.AggregateCallback(r.Context(), action.CallbackAggregateRequest{
			Type:    chi.URLParam(r, "type"),
			Where:   req.Where,
			GroupBy: req.GroupBy,
			Metrics: req.Metrics,
			Limit:   req.Limit,
		})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ontologyVersion": mocks.ont.Version,
			"groups":          out.Groups,
			"truncated":       out.Truncated,
		})
	})

	r.Post("/api/v1/ontologies/{ont}/objectSets/search", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		if mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("no running contract test"))
			return
		}
		var req struct {
			ObjectSet objstore.ObjectSetDef `json:"objectSet"`
			OrderBy   []objstore.OrderBy    `json:"orderBy"`
			PageSize  int                   `json:"pageSize"`
			PageToken string                `json:"pageToken"`
		}
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		extra := make([]string, 0, len(req.OrderBy))
		for _, ob := range req.OrderBy {
			extra = append(extra, ob.Field)
		}
		typ, found, err := mocks.evalObjectSet(&req.ObjectSet, extra)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		action.SortObjectsByOrder(mocks.ont.ObjectTypes[typ], found, req.OrderBy)
		pageResponse(w, r, mocks, typ, found, req.PageSize, req.PageToken)
	})

	r.Post("/api/v1/ontologies/{ont}/objectSets/aggregate", func(w http.ResponseWriter, r *http.Request) {
		mocks, _ := r.Context().Value(mockObjectsCtxKey{}).(*mockObjects)
		if mocks == nil {
			httpx.WriteError(w, r, apperr.NotFound("no running contract test"))
			return
		}
		var req struct {
			ObjectSet objstore.ObjectSetDef `json:"objectSet"`
			GroupBy   []string              `json:"groupBy"`
			Metrics   []objstore.Metric     `json:"metrics"`
			Limit     int                   `json:"limit"`
		}
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := mocks.AggregateCallback(r.Context(), action.CallbackAggregateRequest{
			ObjectSet: &req.ObjectSet,
			GroupBy:   req.GroupBy,
			Metrics:   req.Metrics,
			Limit:     req.Limit,
		})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ontologyVersion": mocks.ont.Version,
			"groups":          out.Groups,
			"truncated":       out.Truncated,
		})
	})

	unsupported := func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "FUNCTION_TEST_READ_UNSUPPORTED",
			"a contract test cannot answer %s %s", r.Method, r.URL.Path))
	}
	r.NotFound(unsupported)
	r.MethodNotAllowed(unsupported)
	return r
}
