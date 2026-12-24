package objstore

import (
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// Position is where an object stands in the order of a search: the values the objects are sorted by, and its key. A
// search that continues after a position neither repeats nor skips an object when others are added or removed in
// between, and costs the same however far it has got.
type Position struct {
	// Keys are the sort values as text, one for each OrderBy; nil is NULL.
	Keys []*string `json:"k,omitempty"`
	// Type is the object type, in orders that span several.
	Type string `json:"t,omitempty"`
	PK   string `json:"p"`
}

// KeyRange is a part of the objects after a position. The first Same sort values equal those of the position, and
// Next says what holds for the one that follows them. A sorted index holds each range in one piece.
type KeyRange struct {
	Same int
	Next NextKey
}

// NextKey is the condition that ends a KeyRange.
type NextKey int

const (
	// NextAny is the range of a search that starts at the beginning: every object.
	NextAny NextKey = iota
	// NextPK: all sort values (and the type) are equal, and the primary key comes after.
	NextPK
	// NextType: all sort values are equal, and the type comes after.
	NextType
	// NextAfter: the sort value comes after that of the position, and is not NULL.
	NextAfter
	// NextNull: the sort value is NULL, where NULLs come last.
	NextNull
	// NextNotNull: the sort value is not NULL, where NULLs come first.
	NextNotNull
)

// Ranges splits the objects after p into ranges, in the order of the search. nullsFirst tells where the i-th sort
// value has its NULLs; nil means that they are always last.
func (p *Position) Ranges(spansTypes bool, nullsFirst func(i int) bool) []KeyRange {
	if p == nil {
		return []KeyRange{{Next: NextAny}}
	}
	n := len(p.Keys)
	out := []KeyRange{{Same: n, Next: NextPK}}
	if spansTypes {
		out = append(out, KeyRange{Same: n, Next: NextType})
	}
	for i := n - 1; i >= 0; i-- {
		first := nullsFirst != nil && nullsFirst(i)
		switch {
		case p.Keys[i] != nil && first:
			out = append(out, KeyRange{i, NextAfter})
		case p.Keys[i] != nil:
			out = append(out, KeyRange{i, NextAfter}, KeyRange{i, NextNull})
		case first:
			out = append(out, KeyRange{i, NextNotNull})
		}
	}
	return out
}

// Check reports a position that does not belong to a search with the given number of sort values.
func (p *Position) Check(sortValues int) error {
	if p != nil && len(p.Keys) != sortValues {
		return fmt.Errorf("%w: the position has %d sort values, the search %d", ErrInvalidQuery, len(p.Keys), sortValues)
	}
	return nil
}

// sortKey is one value that a search sorts by.
type sortKey struct {
	expr string
	cast string // the type that reads the text of a value back
	desc bool
}

func (k sortKey) orderSQL() string {
	if k.desc {
		return k.expr + " DESC NULLS LAST"
	}
	return k.expr + " ASC NULLS LAST"
}

// sortDirection parses the direction of an OrderBy.
func sortDirection(o OrderBy) (desc bool, err error) {
	switch strings.ToUpper(o.Direction) {
	case "", "ASC":
		return false, nil
	case "DESC":
		return true, nil
	}
	return false, fmt.Errorf("%w: direction must be asc or desc", ErrInvalidQuery)
}

// newSortKey sorts by expr, which has the type of p. computed says that expr is not a column of that very type.
func newSortKey(p *spec.Property, o OrderBy, expr string, computed bool) (sortKey, error) {
	if !p.Type.Base.Sortable() {
		return sortKey{}, fmt.Errorf("%w: cannot sort by %s (%s)", ErrInvalidQuery, o.Field, p.Type)
	}
	desc, err := sortDirection(o)
	if err != nil {
		return sortKey{}, err
	}
	cast := "numeric" // without a scale, which would round
	if p.Type.Base != spec.TDecimal {
		if cast, err = PGType(p.Type); err != nil {
			return sortKey{}, err
		}
	}
	if computed {
		if p.Type.Base == spec.TInteger {
			cast = "BIGINT" // a count or sum may not fit
		}
		expr = "(" + expr + ")::" + cast
	}
	return sortKey{expr: expr, cast: cast, desc: desc}, nil
}

// sortKeys resolves what a search of m is sorted by.
func (b *builder) sortKeys(m *tableMeta, alias string, ob []OrderBy) ([]sortKey, error) {
	keys := make([]sortKey, 0, len(ob))
	for _, o := range ob {
		expr, prop, err := b.propOrLinkedExpr(m, alias, o.Field)
		if err != nil {
			return nil, err
		}
		_, stored := m.byProp[o.Field]
		k, err := newSortKey(prop, o, expr, !stored)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// interfaceSortKeys resolves what a search of an interface is sorted by, over the columns of its union.
func interfaceSortKeys(it *spec.InterfaceType, alias string, ob []OrderBy) ([]sortKey, error) {
	keys := make([]sortKey, 0, len(ob))
	for _, o := range ob {
		p, ok := it.Properties[o.Field]
		if !ok {
			return nil, fmt.Errorf("%w: %q is not a property of interface %q", ErrInvalidQuery, o.Field, it.APIName)
		}
		k, err := newSortKey(p, o, ident(alias, ColumnName(p)), false)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// orderSQL is the complete order of a search: the sort values, then the key, so that no two objects tie. typeExpr is
// empty unless the search spans types.
func orderSQL(keys []sortKey, typeExpr, pkExpr string) string {
	parts := make([]string, 0, len(keys)+2)
	for _, k := range keys {
		parts = append(parts, k.orderSQL())
	}
	if typeExpr != "" {
		parts = append(parts, typeExpr+" ASC")
	}
	return strings.Join(append(parts, pkExpr+" ASC"), ", ")
}

// keyTexts selects the sort values as text, for the positions of the rows. It starts with a comma unless it is empty.
func keyTexts(keys []sortKey) string {
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(", (" + k.expr + ")::text")
	}
	return sb.String()
}

// rangeCond is the condition of the rows in one range after p.
func (b *builder) rangeCond(keys []sortKey, typeExpr, pkExpr string, p *Position, r KeyRange) string {
	if r.Next == NextAny {
		return "TRUE"
	}
	value := func(i int) string { return b.raw(*p.Keys[i], "::text::"+keys[i].cast) }
	var conds []string
	for i := 0; i < r.Same; i++ {
		if p.Keys[i] == nil {
			conds = append(conds, keys[i].expr+" IS NULL")
		} else {
			conds = append(conds, keys[i].expr+" = "+value(i))
		}
	}
	switch r.Next {
	case NextPK:
		if typeExpr != "" {
			conds = append(conds, typeExpr+" = "+b.raw(p.Type, "::text"))
		}
		conds = append(conds, pkExpr+" > "+b.raw(p.PK, "::text"))
	case NextType:
		conds = append(conds, typeExpr+" > "+b.raw(p.Type, "::text"))
	case NextNull:
		conds = append(conds, keys[r.Same].expr+" IS NULL")
	case NextNotNull:
		conds = append(conds, keys[r.Same].expr+" IS NOT NULL")
	case NextAfter:
		op := " > "
		if keys[r.Same].desc {
			op = " < "
		}
		conds = append(conds, keys[r.Same].expr+op+value(r.Same))
	}
	return strings.Join(conds, " AND ")
}

// searchLimit is the number of objects that a search with the given limit returns at most.
func searchLimit(limit int) int {
	if limit <= 0 {
		return defaultPageSize
	}
	return min(limit, MaxSearchLimit)
}
