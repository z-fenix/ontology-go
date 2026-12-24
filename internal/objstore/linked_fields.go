package objstore

import (
	"errors"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// ErrInvalidLinkedField is returned when a dotted <linkNav>.<prop> path in groupBy,
// orderBy, or metrics violates the 1-hop single-valued foreign-key constraint.
var ErrInvalidLinkedField = errors.New("invalid linked field")

// LinkedFieldSpec describes a validated 1-hop single-valued FK navigation + scalar target property.
type LinkedFieldSpec struct {
	RawField   string
	NavName    string
	Link       *spec.LinkType
	FromSide   bool
	TargetType string
	TargetProp *spec.Property
}

func isLinkedScalarBase(b spec.BaseType) bool {
	switch b {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal,
		spec.TBoolean, spec.TDate, spec.TTimestamp:
		return true
	default:
		return false
	}
}

// ResolveLinkedField parses a dotted field name as a 1-hop single-valued foreign-key
// linked property (<linkNav>.<scalarProp>) on rootType.
// Returns (nil, false, nil) when field is not a linked property (e.g. plain property or struct subfield).
// Returns ErrInvalidLinkedField when field attempts a >1-hop path, multi-valued (1:N / M:N) link,
// non-FK link, or references an unknown / non-scalar target property.
func ResolveLinkedField(ont *spec.CompiledOntology, rootType, field string) (*LinkedFieldSpec, bool, error) {
	head, tail, dotted := strings.Cut(field, ".")
	if !dotted {
		return nil, false, nil
	}
	ot := ont.ObjectTypes[rootType]
	if ot == nil {
		return nil, false, nil
	}
	// Existing struct properties take precedence over link navigations.
	if p, exists := ot.Properties[head]; exists && p != nil && p.Type.Base == spec.TStruct {
		return nil, false, nil
	}
	nav, ok := ont.Navigate(rootType, head)
	if !ok {
		return nil, false, nil
	}
	if strings.TrimSpace(tail) == "" {
		return nil, true, fmt.Errorf("%w: linked field %q must specify a target scalar property", ErrInvalidLinkedField, field)
	}
	if strings.Contains(tail, ".") {
		return nil, true, fmt.Errorf("%w: linked field %q exceeds maximum 1-hop depth", ErrInvalidLinkedField, field)
	}
	if nav.Many {
		return nil, true, fmt.Errorf("%w: linked field %q traverses multi-valued link %q; only 1-hop single-valued foreign-key links are allowed", ErrInvalidLinkedField, field, head)
	}
	if nav.Link == nil || nav.Link.ForeignKey == nil || nav.Link.IsVirtual() || nav.Link.ViaObjectType != nil {
		return nil, true, fmt.Errorf("%w: linked field %q requires a materialized single-valued foreign-key link", ErrInvalidLinkedField, field)
	}
	tgtOT := ont.ObjectTypes[nav.Target]
	if tgtOT == nil {
		return nil, true, fmt.Errorf("%w: linked target objectType %q not found", ErrInvalidLinkedField, nav.Target)
	}
	tgtProp := tgtOT.Properties[tail]
	if tgtProp == nil {
		return nil, true, fmt.Errorf("%w: unknown property %q on linked target %s", ErrInvalidLinkedField, tail, nav.Target)
	}
	if tgtProp.IsDerived() || !Stored(tgtProp) || !isLinkedScalarBase(tgtProp.Type.Base) {
		return nil, true, fmt.Errorf("%w: linked property %s.%s (%s) must be a stored scalar property", ErrInvalidLinkedField, nav.Target, tail, tgtProp.Type)
	}
	return &LinkedFieldSpec{
		RawField:   field,
		NavName:    head,
		Link:       nav.Link,
		FromSide:   nav.FromSide,
		TargetType: nav.Target,
		TargetProp: tgtProp,
	}, true, nil
}

// propOrLinkedExpr resolves either a root/struct/derived property on m OR a 1-hop single-valued FK
// linked scalar property (<linkNav>.<scalarProp>) via a security-trimmed LEFT JOIN.
func (b *builder) propOrLinkedExpr(m *tableMeta, alias, field string) (string, *spec.Property, error) {
	lf, isLinked, err := ResolveLinkedField(b.ont, m.ot.APIName, field)
	if err != nil {
		return "", nil, err
	}
	if !isLinked {
		return b.propExpr(m, alias, field)
	}
	b.fields = append(b.fields, QueryField{Type: lf.TargetType, Field: lf.TargetProp.APIName})

	tm, err := meta(b.ont, lf.TargetType)
	if err != nil {
		return "", nil, err
	}
	col, ok := tm.byProp[lf.TargetProp.APIName]
	if !ok {
		return "", nil, fmt.Errorf("%w: linked property %s.%s is not stored", ErrInvalidLinkedField, lf.TargetType, lf.TargetProp.APIName)
	}

	if b.linkedJoinAlias == nil {
		b.linkedJoinAlias = map[string]string{}
	}
	joinKey := alias + ":" + lf.NavName
	tAlias, exists := b.linkedJoinAlias[joinKey]
	if !exists {
		tRel, err := b.relationFrom(tm)
		if err != nil {
			return "", nil, err
		}
		tAlias = b.alias()
		rl := &resolvedLink{lt: lf.Link, fromSide: lf.FromSide, target: lf.TargetType}
		_, joinWhere, err := b.linkJoinCond(m, alias, rl, tm, tAlias)
		if err != nil {
			return "", nil, err
		}
		acc, err := b.accessCond(tm, tAlias)
		if err != nil {
			return "", nil, err
		}
		onCond := fmt.Sprintf("%s AND NOT %s", joinWhere, ident(tAlias, "_deleted"))
		if acc != "TRUE" {
			onCond += " AND (" + acc + ")"
		}
		b.linkedJoinAlias[joinKey] = tAlias
		b.linkedJoinClauses = append(b.linkedJoinClauses, fmt.Sprintf("LEFT JOIN %s %s ON %s", tRel, ident(tAlias), onCond))
	}
	return ident(tAlias, col.name), col.prop, nil
}

func (b *builder) linkedJoinsSQL() string {
	if len(b.linkedJoinClauses) == 0 {
		return ""
	}
	return " " + strings.Join(b.linkedJoinClauses, " ")
}
