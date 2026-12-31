package objstore

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// MaxObjectSetDepth bounds recursive ObjectSet AST nesting.
const MaxObjectSetDepth = 16

// SetTargetKind distinguishes concrete ObjectType sets from polymorphic InterfaceType sets.
type SetTargetKind string

const (
	SetTargetObject    SetTargetKind = "OBJECT_TYPE"
	SetTargetInterface SetTargetKind = "INTERFACE_TYPE"
)

// SetTarget describes the element type produced by an ObjectSetDef.
type SetTarget struct {
	Kind SetTargetKind `json:"kind"`
	Name string        `json:"name"`
}

// BaseObjectSet starts from all visible objects of one ObjectType or one InterfaceType.
// When Static is true (used by STATIC saved ObjectSets), only rows whose _pk is in StaticPKs are included.
type BaseObjectSet struct {
	ObjectType    string   `json:"objectType,omitempty"`
	InterfaceType string   `json:"interfaceType,omitempty"`
	Static        bool     `json:"static,omitempty"`
	StaticPKs     []string `json:"staticPks,omitempty"`
}

// RefObjectSet references a registered 24h-TTL ObjectSet handle.
type RefObjectSet struct {
	ObjectSetID string `json:"objectSetId"`
}

// FilterObjectSet narrows From by Where.
type FilterObjectSet struct {
	From  ObjectSetDef `json:"from"`
	Where *Where       `json:"where,omitempty"`
}

// SearchAroundObjectSet pivots from From along Link (1..3 hops on an ObjectType, or an interface link),
// with optional EdgeWhere filtering over joinTable or viaObjectType edge properties.
type SearchAroundObjectSet struct {
	From      ObjectSetDef `json:"from"`
	Link      string       `json:"link"`
	EdgeWhere *Where       `json:"edgeWhere,omitempty"`
}

// NarrowObjectSet narrows a polymorphic interface ObjectSet to one implementing ObjectType or sub-InterfaceType.
type NarrowObjectSet struct {
	From          ObjectSetDef `json:"from"`
	ObjectType    string       `json:"objectType,omitempty"`
	InterfaceType string       `json:"interfaceType,omitempty"`
}

// ResolveNarrowTarget normalizes a NarrowObjectSet target (supporting "@SubInterface" shorthand in ObjectType).
func ResolveNarrowTarget(n *NarrowObjectSet) (objType, ifaceType string, err error) {
	if n == nil {
		return "", "", fmt.Errorf("%w: narrowTo is required", ErrInvalidInterfaceNarrowing)
	}
	objType = strings.TrimSpace(n.ObjectType)
	ifaceType = strings.TrimSpace(n.InterfaceType)
	if strings.HasPrefix(objType, "@") {
		if ifaceType != "" {
			return "", "", fmt.Errorf("%w: narrowTo cannot set both objectType and interfaceType", ErrInvalidInterfaceNarrowing)
		}
		ifaceType = strings.TrimSpace(strings.TrimPrefix(objType, "@"))
		objType = ""
	}
	if strings.HasPrefix(ifaceType, "@") {
		ifaceType = strings.TrimSpace(strings.TrimPrefix(ifaceType, "@"))
	}
	if (objType != "") == (ifaceType != "") {
		return "", "", fmt.Errorf("%w: narrowTo must set exactly one of objectType or interfaceType", ErrInvalidInterfaceNarrowing)
	}
	return objType, ifaceType, nil
}

// SubtractObjectSet keeps objects in Left that are absent from Right.
type SubtractObjectSet struct {
	Left  ObjectSetDef `json:"left"`
	Right ObjectSetDef `json:"right"`
}

// ObjectSetDef is the recursive composable ObjectSet JSON AST.
// Exactly one operator must be set per node.
type ObjectSetDef struct {
	Base                *BaseObjectSet                `json:"base,omitempty"`
	Ref                 *RefObjectSet                 `json:"ref,omitempty"`
	Filter              *FilterObjectSet              `json:"filter,omitempty"`
	SearchAround        *SearchAroundObjectSet        `json:"searchAround,omitempty"`
	SpatialSearchAround *SpatialSearchAroundObjectSet `json:"spatialSearchAround,omitempty"`
	NarrowTo            *NarrowObjectSet              `json:"narrowTo,omitempty"`
	Union               []ObjectSetDef                `json:"union,omitempty"`
	Intersect           []ObjectSetDef                `json:"intersect,omitempty"`
	Subtract            *SubtractObjectSet            `json:"subtract,omitempty"`
}

func (d *ObjectSetDef) op() (string, error) {
	if d == nil {
		return "", fmt.Errorf("%w: objectSet is required", ErrInvalidQuery)
	}
	var ops []string
	add := func(set bool, name string) {
		if set {
			ops = append(ops, name)
		}
	}
	add(d.Base != nil, "base")
	add(d.Ref != nil, "ref")
	add(d.Filter != nil, "filter")
	add(d.SearchAround != nil, "searchAround")
	add(d.SpatialSearchAround != nil, "spatialSearchAround")
	add(d.NarrowTo != nil, "narrowTo")
	add(d.Union != nil, "union")
	add(d.Intersect != nil, "intersect")
	add(d.Subtract != nil, "subtract")
	if len(ops) != 1 {
		return "", fmt.Errorf("%w: each objectSet node needs exactly one operator, got %v", ErrInvalidQuery, ops)
	}
	return ops[0], nil
}

// CheckOperators says whether d and every set nested in it has exactly one operator. It does not look up the types,
// links and references that the operators name.
func (d *ObjectSetDef) CheckOperators() error {
	return d.walk(func(*ObjectSetDef) {})
}

// Refs returns the IDs of the stored sets that d and the sets nested in it refer to.
func (d *ObjectSetDef) Refs() ([]string, error) {
	var ids []string
	err := d.walk(func(n *ObjectSetDef) {
		if n.Ref != nil {
			ids = append(ids, n.Ref.ObjectSetID)
		}
	})
	return ids, err
}

// walk calls visit for d and every set nested in it. It fails at a set that does not have exactly one operator.
func (d *ObjectSetDef) walk(visit func(*ObjectSetDef)) error {
	op, err := d.op()
	if err != nil {
		return err
	}
	visit(d)
	var nested []*ObjectSetDef
	switch op {
	case "filter":
		nested = append(nested, &d.Filter.From)
	case "searchAround":
		nested = append(nested, &d.SearchAround.From)
	case "spatialSearchAround":
		nested = append(nested, d.SpatialSearchAround.EffectiveSource())
	case "narrowTo":
		nested = append(nested, &d.NarrowTo.From)
	case "union":
		for i := range d.Union {
			nested = append(nested, &d.Union[i])
		}
	case "intersect":
		for i := range d.Intersect {
			nested = append(nested, &d.Intersect[i])
		}
	case "subtract":
		nested = append(nested, &d.Subtract.Left, &d.Subtract.Right)
	}
	for _, n := range nested {
		if err := n.walk(visit); err != nil {
			return err
		}
	}
	return nil
}

// ObjectSetPlan is the static analysis of an expanded ObjectSetDef: its output SetTarget, every
// ObjectType touched (for row-level visibility resolution), and every QueryField referenced.
type ObjectSetPlan struct {
	Target SetTarget
	Types  []string
	Fields []QueryField
}

func implementingTypesOf(ont *spec.CompiledOntology, iface string) []string {
	var out []string
	for name, ot := range ont.ObjectTypes {
		if ot.ImplementsInterface(iface) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// InspectObjectSet validates an expanded ObjectSetDef (no unexpanded Ref nodes) plus optional
// root fields (orderBy / groupBy / metrics) and returns its ObjectSetPlan.
func InspectObjectSet(ont *spec.CompiledOntology, def *ObjectSetDef, extraRootFields []string) (*ObjectSetPlan, error) {
	b := &builder{ont: ont}
	touched := map[string]bool{}
	noteType := noteWithDerivedSources(ont, touched)
	_, target, err := compileSetKeysSQL(b, def, 0, noteType)
	if err != nil {
		return nil, err
	}
	switch target.Kind {
	case SetTargetObject:
		m, err := meta(ont, target.Name)
		if err != nil {
			return nil, err
		}
		for _, f := range extraRootFields {
			if _, _, err := b.propOrLinkedExpr(m, "t0", f); err != nil {
				return nil, err
			}
		}
	case SetTargetInterface:
		it := ont.InterfaceTypes[target.Name]
		for _, f := range extraRootFields {
			if _, ok := it.Properties[f]; !ok {
				return nil, fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, f, target.Name)
			}
			for _, impl := range implementingTypesOf(ont, target.Name) {
				b.fields = append(b.fields, QueryField{Type: impl, Field: f})
			}
		}
	}
	for _, f := range b.fields {
		if !strings.HasPrefix(f.Type, "link:") {
			touched[f.Type] = true
		}
	}
	return &ObjectSetPlan{Target: target, Types: sortedKeys(touched), Fields: b.fields}, nil
}

// LinkedTypes lists the object types, other than the rows of typ themselves, that reading typ filtered by w
// takes data from: the types w's link filters reach and the sources of derived properties. A read on behalf of
// a caller needs the caller's visibility of every one of them in its VisMap.
func LinkedTypes(ont *spec.CompiledOntology, typ string, w *Where) []string {
	touched := map[string]bool{}
	noteDerivedSources(ont, typ, touched)
	collectWhereLinkTypes(ont, typ, w, noteWithDerivedSources(ont, touched))
	return sortedKeys(touched)
}

func noteWithDerivedSources(ont *spec.CompiledOntology, touched map[string]bool) func(string) {
	return func(t string) {
		if ont.ObjectTypes[t] != nil {
			touched[t] = true
			noteDerivedSources(ont, t, touched)
		}
	}
}

func noteDerivedSources(ont *spec.CompiledOntology, typ string, touched map[string]bool) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return
	}
	for _, pn := range ot.PropertyOrder {
		if ot.Properties[pn].IsDerived() {
			_, traversed := ont.DerivedSources(typ, pn)
			for _, t := range traversed {
				touched[t] = true
			}
		}
	}
}

// compileSetKeysSQL compiles def into a parenthesized SQL subquery returning DISTINCT ("_type", "_pk").
func compileSetKeysSQL(b *builder, def *ObjectSetDef, depth int, noteType func(string)) (string, SetTarget, error) {
	if depth > MaxObjectSetDepth {
		return "", SetTarget{}, fmt.Errorf("%w: objectSet exceeds maximum nesting depth %d", ErrInvalidQuery, MaxObjectSetDepth)
	}
	op, err := def.op()
	if err != nil {
		return "", SetTarget{}, err
	}
	if noteType == nil {
		noteType = func(string) {}
	}

	switch op {
	case "ref":
		return "", SetTarget{}, fmt.Errorf("%w: unexpanded objectSetId reference %q", ErrInvalidQuery, def.Ref.ObjectSetID)

	case "base":
		hasObj := def.Base.ObjectType != ""
		hasIf := def.Base.InterfaceType != ""
		if hasObj == hasIf {
			return "", SetTarget{}, fmt.Errorf("%w: base must set either objectType or interfaceType", ErrInvalidQuery)
		}
		if hasObj {
			m, err := meta(b.ont, def.Base.ObjectType)
			if err != nil {
				return "", SetTarget{}, err
			}
			noteType(m.ot.APIName)
			rel, err := b.relationFrom(m)
			if err != nil {
				return "", SetTarget{}, err
			}
			a := b.alias()
			acc, err := b.accessCond(m, a)
			if err != nil {
				return "", SetTarget{}, err
			}
			typArg := b.raw(m.ot.APIName, "::text")
			extraCond := ""
			if def.Base.Static {
				if len(def.Base.StaticPKs) == 0 {
					extraCond = " AND FALSE"
				} else {
					extraCond = fmt.Sprintf(" AND %s = ANY(%s)", ident(a, "_pk"), b.raw(def.Base.StaticPKs, "::text[]"))
				}
			}
			sql := fmt.Sprintf(`(SELECT %s AS "_type", %s AS "_pk" FROM %s %s WHERE NOT %s AND (%s)%s)`,
				typArg, ident(a, "_pk"), rel, ident(a), ident(a, "_deleted"), acc, extraCond)
			return sql, SetTarget{Kind: SetTargetObject, Name: m.ot.APIName}, nil
		}

		it := b.ont.InterfaceTypes[def.Base.InterfaceType]
		if it == nil {
			return "", SetTarget{}, fmt.Errorf("%w: interface type %q", ErrUnknownType, def.Base.InterfaceType)
		}
		impls := implementingTypesOf(b.ont, it.APIName)
		if len(impls) == 0 {
			return "", SetTarget{}, fmt.Errorf("%w: interface %q has no implementing object type", ErrInvalidQuery, it.APIName)
		}
		var branches []string
		for _, impl := range impls {
			noteType(impl)
			m, err := meta(b.ont, impl)
			if err != nil {
				return "", SetTarget{}, err
			}
			rel, err := b.relationFrom(m)
			if err != nil {
				return "", SetTarget{}, err
			}
			a := b.alias()
			acc, err := b.accessCond(m, a)
			if err != nil {
				return "", SetTarget{}, err
			}
			typArg := b.raw(impl, "::text")
			branches = append(branches, fmt.Sprintf(`SELECT %s AS "_type", %s AS "_pk" FROM %s %s WHERE NOT %s AND (%s)`,
				typArg, ident(a, "_pk"), rel, ident(a), ident(a, "_deleted"), acc))
		}
		return "(" + strings.Join(branches, " UNION ALL ") + ")", SetTarget{Kind: SetTargetInterface, Name: it.APIName}, nil

	case "filter":
		fromSQL, target, err := compileSetKeysSQL(b, &def.Filter.From, depth+1, noteType)
		if err != nil {
			return "", SetTarget{}, err
		}
		if def.Filter.Where == nil {
			return fromSQL, target, nil
		}
		switch target.Kind {
		case SetTargetObject:
			m, err := meta(b.ont, target.Name)
			if err != nil {
				return "", SetTarget{}, err
			}
			rel, err := b.relationFrom(m)
			if err != nil {
				return "", SetTarget{}, err
			}
			sAlias, tAlias := b.alias(), b.alias()
			wc, err := b.cond(m, tAlias, def.Filter.Where, 0)
			if err != nil {
				return "", SetTarget{}, err
			}
			// Record any linked types traversed inside Where.Link.
			collectWhereLinkTypes(b.ont, target.Name, def.Filter.Where, noteType)
			sql := fmt.Sprintf(`(SELECT %s."_type", %s."_pk" FROM %s %s JOIN %s %s ON %s = %s."_pk" WHERE NOT %s AND (%s))`,
				ident(sAlias), ident(sAlias), fromSQL, ident(sAlias), rel, ident(tAlias),
				ident(tAlias, "_pk"), ident(sAlias), ident(tAlias, "_deleted"), wc)
			return sql, target, nil

		case SetTargetInterface:
			it := b.ont.InterfaceTypes[target.Name]
			if err := validateInterfaceWhere(b.ont, it, def.Filter.Where); err != nil {
				return "", SetTarget{}, err
			}
			impls := implementingTypesOf(b.ont, target.Name)
			for _, impl := range impls {
				collectWhereLinkTypes(b.ont, impl, def.Filter.Where, noteType)
			}
			unionFiltered, err := buildInterfaceUnionSQL(b, it, impls, def.Filter.Where)
			if err != nil {
				return "", SetTarget{}, err
			}
			sAlias, uAlias := b.alias(), b.alias()
			sql := fmt.Sprintf(`(SELECT %s."_type", %s."_pk" FROM %s %s JOIN %s %s ON %s."_type" = %s."_type" AND %s."_pk" = %s."_pk")`,
				ident(sAlias), ident(sAlias), fromSQL, ident(sAlias), unionFiltered, ident(uAlias),
				ident(uAlias), ident(sAlias), ident(uAlias), ident(sAlias))
			return sql, target, nil
		}

	case "narrowTo":
		fromSQL, srcTarget, err := compileSetKeysSQL(b, &def.NarrowTo.From, depth+1, noteType)
		if err != nil {
			return "", SetTarget{}, err
		}
		if srcTarget.Kind != SetTargetInterface {
			return "", SetTarget{}, fmt.Errorf("%w: narrowTo requires an interface source objectSet, got %s(%s)",
				ErrInvalidInterfaceNarrowing, srcTarget.Kind, srcTarget.Name)
		}
		targetObj, targetIf, err := ResolveNarrowTarget(def.NarrowTo)
		if err != nil {
			return "", SetTarget{}, err
		}
		sAlias := b.alias()
		if targetObj != "" {
			ot := b.ont.ObjectTypes[targetObj]
			if ot == nil || !ot.ImplementsInterface(srcTarget.Name) {
				return "", SetTarget{}, fmt.Errorf("%w: objectType %q does not implement interface %q",
					ErrInvalidInterfaceNarrowing, targetObj, srcTarget.Name)
			}
			noteType(ot.APIName)
			sql := fmt.Sprintf(`(SELECT %s."_type", %s."_pk" FROM %s %s WHERE %s."_type" = %s)`,
				ident(sAlias), ident(sAlias), fromSQL, ident(sAlias), ident(sAlias), b.raw(ot.APIName, "::text"))
			return sql, SetTarget{Kind: SetTargetObject, Name: ot.APIName}, nil
		}
		subIt := b.ont.InterfaceTypes[targetIf]
		if subIt == nil || (targetIf != srcTarget.Name && !subIt.ExtendsInterface(srcTarget.Name)) {
			return "", SetTarget{}, fmt.Errorf("%w: interfaceType %q does not extend interface %q",
				ErrInvalidInterfaceNarrowing, targetIf, srcTarget.Name)
		}
		impls := implementingTypesOf(b.ont, subIt.APIName)
		if len(impls) == 0 {
			return "", SetTarget{}, fmt.Errorf("%w: interface %q has no implementing object type", ErrInvalidQuery, subIt.APIName)
		}
		for _, impl := range impls {
			noteType(impl)
		}
		sql := fmt.Sprintf(`(SELECT %s."_type", %s."_pk" FROM %s %s WHERE %s."_type" = ANY(%s))`,
			ident(sAlias), ident(sAlias), fromSQL, ident(sAlias), ident(sAlias), b.raw(impls, "::text[]"))
		return sql, SetTarget{Kind: SetTargetInterface, Name: subIt.APIName}, nil

	case "searchAround":
		// Support dotted multi-hop searchAround links by desugaring "a.b" into searchAround(searchAround(from, "a"), "b").
		if head, tail, dotted := strings.Cut(def.SearchAround.Link, "."); dotted {
			if def.SearchAround.EdgeWhere != nil {
				return "", SetTarget{}, fmt.Errorf("%w: edgeWhere cannot be combined with multi-hop dotted link %q; use nested searchAround nodes to filter intermediate edges", ErrInvalidQuery, def.SearchAround.Link)
			}
			step1 := ObjectSetDef{SearchAround: &SearchAroundObjectSet{From: def.SearchAround.From, Link: head}}
			step2 := ObjectSetDef{SearchAround: &SearchAroundObjectSet{From: step1, Link: tail}}
			return compileSetKeysSQL(b, &step2, depth+1, noteType)
		}
		fromSQL, srcTarget, err := compileSetKeysSQL(b, &def.SearchAround.From, depth+1, noteType)
		if err != nil {
			return "", SetTarget{}, err
		}
		switch srcTarget.Kind {
		case SetTargetObject:
			return compileObjectSearchAround(b, fromSQL, srcTarget.Name, def.SearchAround.Link, def.SearchAround.EdgeWhere, noteType)
		case SetTargetInterface:
			return compileInterfaceSearchAround(b, fromSQL, srcTarget.Name, def.SearchAround.Link, def.SearchAround.EdgeWhere, noteType)
		}

	case "spatialSearchAround":
		return compileSpatialSearchAround(b, def.SpatialSearchAround, depth, noteType)

	case "union", "intersect":
		list := def.Union
		sqlOp := " UNION "
		if op == "intersect" {
			list = def.Intersect
			sqlOp = " INTERSECT "
		}
		if len(list) < 2 || len(list) > 16 {
			return "", SetTarget{}, fmt.Errorf("%w: %s requires 2..16 objectSets, got %d", ErrInvalidQuery, op, len(list))
		}
		var parts []string
		var common SetTarget
		for i := range list {
			s, t, err := compileSetKeysSQL(b, &list[i], depth+1, noteType)
			if err != nil {
				return "", SetTarget{}, err
			}
			if i == 0 {
				common = t
			} else if t != common {
				return "", SetTarget{}, fmt.Errorf("%w: %s cannot combine %s(%s) with %s(%s)",
					ErrInvalidQuery, op, common.Kind, common.Name, t.Kind, t.Name)
			}
			parts = append(parts, "SELECT * FROM "+s+" "+ident(b.alias()))
		}
		return "(" + strings.Join(parts, sqlOp) + ")", common, nil

	case "subtract":
		leftSQL, leftT, err := compileSetKeysSQL(b, &def.Subtract.Left, depth+1, noteType)
		if err != nil {
			return "", SetTarget{}, err
		}
		rightSQL, rightT, err := compileSetKeysSQL(b, &def.Subtract.Right, depth+1, noteType)
		if err != nil {
			return "", SetTarget{}, err
		}
		if leftT != rightT {
			return "", SetTarget{}, fmt.Errorf("%w: subtract cannot combine %s(%s) with %s(%s)",
				ErrInvalidQuery, leftT.Kind, leftT.Name, rightT.Kind, rightT.Name)
		}
		return fmt.Sprintf("(SELECT * FROM %s %s EXCEPT SELECT * FROM %s %s)",
			leftSQL, ident(b.alias()), rightSQL, ident(b.alias())), leftT, nil
	}
	return "", SetTarget{}, fmt.Errorf("%w: unknown objectSet operator %q", ErrInvalidQuery, op)
}

func compileObjectSearchAround(b *builder, fromSQL, srcType, nav string, edgeWhere *Where, noteType func(string)) (string, SetTarget, error) {
	rl, err := resolveLink(b.ont, srcType, nav)
	if err != nil {
		return "", SetTarget{}, fmt.Errorf("%w: %v", ErrInvalidQuery, err)
	}
	noteType(srcType)
	noteType(rl.target)
	if rl.lt != nil && rl.lt.ViaObjectType != nil {
		noteType(rl.lt.ViaObjectType.ObjectType)
	}
	srcMeta, err := meta(b.ont, srcType)
	if err != nil {
		return "", SetTarget{}, err
	}
	tgtMeta, err := meta(b.ont, rl.target)
	if err != nil {
		return "", SetTarget{}, err
	}
	srcRel, err := b.relationFrom(srcMeta)
	if err != nil {
		return "", SetTarget{}, err
	}
	tgtRel, err := b.relationFrom(tgtMeta)
	if err != nil {
		return "", SetTarget{}, err
	}
	setAlias, srcAlias, tgtAlias := b.alias(), b.alias(), b.alias()
	extraFrom, joinWhere, _, _, err := b.linkJoinCondWithEdge(srcMeta, srcAlias, rl, tgtMeta, tgtAlias, edgeWhere)
	if err != nil {
		return "", SetTarget{}, err
	}
	acc, err := b.accessCond(tgtMeta, tgtAlias)
	if err != nil {
		return "", SetTarget{}, err
	}
	fromParts := []string{
		fmt.Sprintf("%s %s", fromSQL, ident(setAlias)),
		fmt.Sprintf("%s %s", srcRel, ident(srcAlias)),
		fmt.Sprintf("%s %s", tgtRel, ident(tgtAlias)),
	}
	if extraFrom != "" {
		fromParts = append(fromParts, extraFrom)
	}
	typArg := b.raw(rl.target, "::text")
	sql := fmt.Sprintf(`(SELECT DISTINCT %s AS "_type", %s AS "_pk" FROM %s WHERE %s."_type" = %s AND %s = %s."_pk" AND NOT %s AND NOT %s AND (%s) AND (%s))`,
		typArg, ident(tgtAlias, "_pk"), strings.Join(fromParts, ", "),
		ident(setAlias), b.raw(srcType, "::text"), ident(srcAlias, "_pk"), ident(setAlias),
		ident(srcAlias, "_deleted"), ident(tgtAlias, "_deleted"), joinWhere, acc)
	return sql, SetTarget{Kind: SetTargetObject, Name: rl.target}, nil
}

func compileInterfaceSearchAround(b *builder, fromSQL, ifaceName, linkName string, edgeWhere *Where, noteType func(string)) (string, SetTarget, error) {
	it := b.ont.InterfaceTypes[ifaceName]
	if it == nil {
		return "", SetTarget{}, fmt.Errorf("%w: interface type %q", ErrUnknownType, ifaceName)
	}
	var found *spec.InterfaceLink
	for i := range it.Links {
		if it.Links[i].APIName == linkName {
			found = &it.Links[i]
			break
		}
	}
	if found == nil {
		return "", SetTarget{}, fmt.Errorf("%w: interface %q declares no link %q", ErrInvalidQuery, ifaceName, linkName)
	}
	impls := implementingTypesOf(b.ont, ifaceName)
	if len(impls) == 0 {
		return "", SetTarget{}, fmt.Errorf("%w: interface %q has no implementing object type", ErrInvalidQuery, ifaceName)
	}
	var branches []string
	for _, impl := range impls {
		brSQL, _, err := compileObjectSearchAround(b, fromSQL, impl, linkName, edgeWhere, noteType)
		if err != nil {
			return "", SetTarget{}, err
		}
		branches = append(branches, "SELECT * FROM "+brSQL+" "+ident(b.alias()))
	}
	target := SetTarget{Kind: SetTargetObject, Name: found.Target}
	if strings.HasPrefix(found.Target, "@") {
		target = SetTarget{Kind: SetTargetInterface, Name: strings.TrimPrefix(found.Target, "@")}
	}
	return "(" + strings.Join(branches, " UNION ") + ")", target, nil
}

func validateInterfaceWhere(ont *spec.CompiledOntology, it *spec.InterfaceType, w *Where) error {
	return validateInterfaceWhereDepth(ont, it, w, 0)
}

func validateInterfaceWhereDepth(ont *spec.CompiledOntology, it *spec.InterfaceType, w *Where, depth int) error {
	if w == nil {
		return nil
	}
	for i := range w.And {
		if err := validateInterfaceWhereDepth(ont, it, &w.And[i], depth); err != nil {
			return err
		}
	}
	for i := range w.Or {
		if err := validateInterfaceWhereDepth(ont, it, &w.Or[i], depth); err != nil {
			return err
		}
	}
	if err := validateInterfaceWhereDepth(ont, it, w.Not, depth); err != nil {
		return err
	}
	if w.Link != nil {
		hops := strings.Split(strings.TrimSpace(w.Link.Path), ".")
		if len(hops) == 0 || hops[0] == "" {
			return fmt.Errorf("%w: link path is required", ErrInvalidQuery)
		}
		if depth+len(hops) > MaxLinkDepth {
			return fmt.Errorf("%w: link filter exceeds maximum depth %d", ErrInvalidQuery, MaxLinkDepth)
		}
		curKind := SetTargetInterface
		curName := it.APIName
		for _, rawHop := range hops {
			hop := strings.TrimSpace(rawHop)
			if hop == "" {
				return fmt.Errorf("%w: empty link path segment in %q", ErrInvalidQuery, w.Link.Path)
			}
			if curKind == SetTargetInterface {
				curIt := ont.InterfaceTypes[curName]
				if curIt == nil {
					return fmt.Errorf("%w: interface %q not found", ErrInvalidQuery, curName)
				}
				var found *spec.InterfaceLink
				for i := range curIt.Links {
					if curIt.Links[i].APIName == hop {
						found = &curIt.Links[i]
						break
					}
				}
				if found == nil {
					return fmt.Errorf("%w: interface %q declares no link %q", ErrInvalidQuery, curName, hop)
				}
				if strings.HasPrefix(found.Target, "@") {
					curKind = SetTargetInterface
					curName = strings.TrimPrefix(found.Target, "@")
				} else {
					curKind = SetTargetObject
					curName = found.Target
				}
			} else {
				nav, ok := ont.Navigate(curName, hop)
				if !ok {
					return fmt.Errorf("%w: objectType %q has no link %q", ErrInvalidQuery, curName, hop)
				}
				curKind = SetTargetObject
				curName = nav.Target
			}
		}
		if w.Link.Where != nil && curKind == SetTargetInterface {
			targetIt := ont.InterfaceTypes[curName]
			if targetIt == nil {
				return fmt.Errorf("%w: interface %q not found", ErrInvalidQuery, curName)
			}
			if err := validateInterfaceWhereDepth(ont, targetIt, w.Link.Where, depth+len(hops)); err != nil {
				return err
			}
		}
		return nil
	}
	check := func(field string) error {
		root := field
		if head, _, dotted := strings.Cut(field, "."); dotted {
			root = head
		}
		if _, ok := it.Properties[root]; !ok {
			return fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, root, it.APIName)
		}
		return nil
	}
	for _, c := range []*Cmp{w.Eq, w.Gt, w.Gte, w.Lt, w.Lte, w.Contains, w.StartsWith} {
		if c != nil {
			if err := check(c.Field); err != nil {
				return err
			}
		}
	}
	if w.In != nil {
		if err := check(w.In.Field); err != nil {
			return err
		}
	}
	if w.IsNull != nil {
		if err := check(w.IsNull.Field); err != nil {
			return err
		}
	}
	if w.WithinDistance != nil {
		if err := check(w.WithinDistance.Field); err != nil {
			return err
		}
	}
	if w.WithinBoundingBox != nil {
		if err := check(w.WithinBoundingBox.Field); err != nil {
			return err
		}
	}
	if w.WithinPolygon != nil {
		if err := check(w.WithinPolygon.Field); err != nil {
			return err
		}
	}
	if w.Intersects != nil {
		if err := check(w.Intersects.Field); err != nil {
			return err
		}
	}
	if w.GeoContains != nil {
		if err := check(w.GeoContains.Field); err != nil {
			return err
		}
	}
	return nil
}

func collectWhereLinkTypes(ont *spec.CompiledOntology, srcType string, w *Where, noteType func(string)) {
	if w == nil {
		return
	}
	for i := range w.And {
		collectWhereLinkTypes(ont, srcType, &w.And[i], noteType)
	}
	for i := range w.Or {
		collectWhereLinkTypes(ont, srcType, &w.Or[i], noteType)
	}
	collectWhereLinkTypes(ont, srcType, w.Not, noteType)
	if w.Link != nil {
		cur := srcType
		for _, hop := range strings.Split(w.Link.Path, ".") {
			nav, ok := ont.Navigate(cur, hop)
			if !ok {
				return
			}
			if nav.Link != nil && nav.Link.ViaObjectType != nil {
				noteType(nav.Link.ViaObjectType.ObjectType)
			}
			noteType(nav.Target)
			cur = nav.Target
		}
		collectWhereLinkTypes(ont, cur, w.Link.Where, noteType)
	}
}

// ObjectSetSearchQuery executes a paged search over an expanded ObjectSetDef.
type ObjectSetSearchQuery struct {
	Set     *ObjectSetDef
	OrderBy []OrderBy
	After   *Position // nil starts at the beginning
	Limit   int
	Vis     VisMap
}

// ObjectSetAggQuery executes an aggregation over an expanded ObjectSetDef.
type ObjectSetAggQuery struct {
	Set            *ObjectSetDef
	GroupBy        []string
	GroupByBuckets []GroupBucket
	Metrics        []Metric
	Limit          int
	Vis            VisMap
}

// CompileObjectSetSearchSQL builds the parameterized SQL returning (_type, _pk) in requested order.
func CompileObjectSetSearchSQL(ont *spec.CompiledOntology, q ObjectSetSearchQuery) (string, []any, SetTarget, int, error) {
	return CompileObjectSetSearchSQLWithOverlay(ont, q, nil)
}

// CompileObjectSetSearchSQLWithOverlay builds the ObjectSet search SQL with an optional ScenarioOverlay.
func CompileObjectSetSearchSQLWithOverlay(ont *spec.CompiledOntology, q ObjectSetSearchQuery, ov *ScenarioOverlay) (string, []any, SetTarget, int, error) {
	limit := searchLimit(q.Limit)
	sql, args, target, err := compileObjectSetSearchSQL(context.Background(), ont, q, q.After.Ranges(true, nil)[0], limit+1, ov, nil)
	return sql, args, target, limit, err
}

func compileObjectSetSearchSQL(ctx context.Context, ont *spec.CompiledOntology, q ObjectSetSearchQuery, r KeyRange, rows int, ov *ScenarioOverlay, spatialOverrides map[*SpatialSearchAroundObjectSet][]string) (string, []any, SetTarget, error) {
	fail := func(err error) (string, []any, SetTarget, error) { return "", nil, SetTarget{}, err }
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return fail(err)
	}
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	b.spatialOverrides = spatialOverrides
	keysSQL, target, err := compileSetKeysSQL(b, q.Set, 0, nil)
	if err != nil {
		return fail(err)
	}
	switch target.Kind {
	case SetTargetObject:
		m, err := meta(ont, target.Name)
		if err != nil {
			return fail(err)
		}
		rel, err := b.relationFrom(m)
		if err != nil {
			return fail(err)
		}
		keys, err := b.sortKeys(m, "t0", q.OrderBy)
		if err != nil {
			return fail(err)
		}
		typ, pk := ident("s", "_type"), ident("t0", "_pk")
		sql := fmt.Sprintf(`SELECT %s, %s%s FROM %s %s JOIN %s %s ON %s = %s%s WHERE NOT %s AND %s ORDER BY %s LIMIT %d`,
			typ, pk, keyTexts(keys), keysSQL, ident("s"), rel, ident("t0"), pk, ident("s", "_pk"), b.linkedJoinsSQL(),
			ident("t0", "_deleted"), b.rangeCond(keys, "", pk, q.After, r), orderSQL(keys, "", pk), rows)
		return sql, b.args, target, nil

	case SetTargetInterface:
		it := ont.InterfaceTypes[target.Name]
		impls := implementingTypesOf(ont, target.Name)
		unionSQL, err := buildInterfaceUnionSQL(b, it, impls, nil)
		if err != nil {
			return fail(err)
		}
		keys, err := interfaceSortKeys(it, "u", q.OrderBy)
		if err != nil {
			return fail(err)
		}
		typ, pk := ident("u", "_type"), ident("u", "_pk")
		sql := fmt.Sprintf(`SELECT %s, %s%s FROM %s %s JOIN %s %s ON %s = %s AND %s = %s WHERE %s ORDER BY %s LIMIT %d`,
			typ, pk, keyTexts(keys), keysSQL, ident("s"), unionSQL, ident("u"), typ, ident("s", "_type"), pk, ident("s", "_pk"),
			b.rangeCond(keys, typ, pk, q.After, r), orderSQL(keys, typ, pk), rows)
		return sql, b.args, target, nil
	}
	return fail(fmt.Errorf("%w: unsupported set target %v", ErrInvalidQuery, target))
}

// ObjectSetSearch executes q and hydrates matching objects in exact sorted order. next is the position that the
// following page continues after, nil when there is none.
func (s *Store) ObjectSetSearch(ctx context.Context, ont *spec.CompiledOntology, q ObjectSetSearchQuery) (objs []*Object, next *Position, err error) {
	plan, err := InspectObjectSet(ont, q.Set, nil)
	if err != nil {
		return nil, nil, err
	}
	spansTypes := plan.Target.Kind == SetTargetInterface
	ov := ScenarioOverlayFromContext(ctx)
	var spatialOverrides map[*SpatialSearchAroundObjectSet][]string
	var spatialNodes []*SpatialSearchAroundObjectSet
	collectSpatialSearchArounds(q.Set, &spatialNodes)
	if len(spatialNodes) > 0 {
		err = s.withQueryDB(ctx, func(db DB) error {
			resolvedVis, verr := visByKeys(ctx, db, ont, q.Vis)
			if verr != nil {
				return verr
			}
			var serr error
			spatialOverrides, serr = s.prepareSpatialJoins(ctx, db, ont, q.Set, resolvedVis, ov)
			return serr
		})
		if err != nil {
			return nil, nil, fmt.Errorf("objectSet search: %w", err)
		}
	}
	refs, next, err := s.searchRefs(ctx, ont, q.Vis, q.After.Ranges(spansTypes, nil), q.Limit, len(q.OrderBy), func(vis VisMap, r KeyRange, rows int) (string, []any, error) {
		q.Vis = vis
		sql, args, _, err := compileObjectSetSearchSQL(ctx, ont, q, r, rows, ov, spatialOverrides)
		return sql, args, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("objectSet search: %w", err)
	}
	objs, err = s.hydrate(ctx, ont, refs, q.Vis)
	return objs, next, err
}

// CompileObjectSetAggregateSQL builds the parameterized SQL statement for ObjectSetAggQuery.
func CompileObjectSetAggregateSQL(ont *spec.CompiledOntology, q ObjectSetAggQuery) (string, []any, []groupCol, []metricCol, int, error) {
	return CompileObjectSetAggregateSQLWithOverlay(ont, q, nil)
}

// CompileObjectSetAggregateSQLWithOverlay builds the ObjectSet aggregate SQL with an optional ScenarioOverlay.
func CompileObjectSetAggregateSQLWithOverlay(ont *spec.CompiledOntology, q ObjectSetAggQuery, ov *ScenarioOverlay) (string, []any, []groupCol, []metricCol, int, error) {
	return compileObjectSetAggregateSQL(context.Background(), ont, q, ov)
}

func compileObjectSetAggregateSQL(ctx context.Context, ont *spec.CompiledOntology, q ObjectSetAggQuery, ov *ScenarioOverlay) (string, []any, []groupCol, []metricCol, int, error) {
	return compileObjectSetAggregateSQLWithOverrides(ctx, ont, q, ov, nil)
}

func compileObjectSetAggregateSQLWithOverrides(ctx context.Context, ont *spec.CompiledOntology, q ObjectSetAggQuery, ov *ScenarioOverlay, spatialOverrides map[*SpatialSearchAroundObjectSet][]string) (string, []any, []groupCol, []metricCol, int, error) {
	limit := q.Limit
	if limit <= 0 {
		if hasGeohashBucket(q.GroupByBuckets) {
			limit = MaxGeohashBuckets
		} else {
			limit = DefaultAggLimit
		}
	}
	if limit > MaxAggLimit {
		limit = MaxAggLimit
	}
	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ov
	b.spatialOverrides = spatialOverrides
	keysSQL, target, err := compileSetKeysSQL(b, q.Set, 0, nil)
	if err != nil {
		return "", nil, nil, nil, 0, err
	}
	switch target.Kind {
	case SetTargetObject:
		m, err := meta(ont, target.Name)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		rel, err := b.relationFrom(m)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		sel, groups, metrics, err := buildMetricSelect(b, func(field string) (string, *spec.Property, error) {
			return b.propOrLinkedExpr(m, "t0", field)
		}, q.GroupBy, q.GroupByBuckets, q.Metrics)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		whereConds := []string{"NOT " + ident("t0", "_deleted")}
		whereConds = append(whereConds, geohashNonNullConds(groups)...)
		clause := ""
		if len(groups) > 0 {
			pos := make([]string, len(groups))
			for i := range groups {
				pos[i] = fmt.Sprint(i + 1)
			}
			clause = " GROUP BY " + strings.Join(pos, ", ") + " ORDER BY " + strings.Join(pos, ", ")
		}
		sql := fmt.Sprintf(`SELECT %s FROM %s %s JOIN %s %s ON %s = %s."_pk"%s%s WHERE %s%s LIMIT %d`,
			strings.Join(sel, ", "), keysSQL, ident("s"), rel, ident("t0"),
			ident("t0", "_pk"), ident("s"), b.linkedJoinsSQL(), b.lateralJoinsSQL(), strings.Join(whereConds, " AND "), clause, limit+1)
		return sql, b.args, groups, metrics, limit, nil

	case SetTargetInterface:
		it := ont.InterfaceTypes[target.Name]
		impls := implementingTypesOf(ont, target.Name)
		unionSQL, err := buildInterfaceUnionSQL(b, it, impls, nil)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		sel, groups, metrics, err := buildMetricSelect(b, func(field string) (string, *spec.Property, error) {
			ip, ok := it.Properties[field]
			if !ok {
				return "", nil, fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, field, target.Name)
			}
			return ident("u", ColumnName(ip)), ip, nil
		}, q.GroupBy, q.GroupByBuckets, q.Metrics)
		if err != nil {
			return "", nil, nil, nil, 0, err
		}
		whereClause := ""
		if nn := geohashNonNullConds(groups); len(nn) > 0 {
			whereClause = " WHERE " + strings.Join(nn, " AND ")
		}
		clause := ""
		if len(groups) > 0 {
			pos := make([]string, len(groups))
			for i := range groups {
				pos[i] = fmt.Sprint(i + 1)
			}
			clause = " GROUP BY " + strings.Join(pos, ", ") + " ORDER BY " + strings.Join(pos, ", ")
		}
		sql := fmt.Sprintf(`SELECT %s FROM %s %s JOIN %s %s ON %s."_type" = %s."_type" AND %s."_pk" = %s."_pk"%s%s%s LIMIT %d`,
			strings.Join(sel, ", "), keysSQL, ident("s"), unionSQL, ident("u"),
			ident("u"), ident("s"), ident("u"), ident("s"), b.lateralJoinsSQL(), whereClause, clause, limit+1)
		return sql, b.args, groups, metrics, limit, nil
	}
	return "", nil, nil, nil, 0, fmt.Errorf("%w: unsupported set target %v", ErrInvalidQuery, target)
}

// ObjectSetAggregate executes an aggregation over q.
func (s *Store) ObjectSetAggregate(ctx context.Context, ont *spec.CompiledOntology, q ObjectSetAggQuery) ([]AggRow, bool, error) {
	res, more, err := s.aggregate(ctx, func(db DB) (_ string, _ []any, _ []groupCol, _ []metricCol, _ int, err error) {
		if q.Vis, err = visByKeys(ctx, db, ont, q.Vis); err != nil {
			return
		}
		ov := ScenarioOverlayFromContext(ctx)
		overrides, serr := s.prepareSpatialJoins(ctx, db, ont, q.Set, q.Vis, ov)
		if serr != nil {
			return "", nil, nil, nil, 0, serr
		}
		return compileObjectSetAggregateSQLWithOverrides(ctx, ont, q, ov, overrides)
	})
	if err != nil {
		return nil, false, fmt.Errorf("objectSet aggregate: %w", err)
	}
	return res, more, nil
}
