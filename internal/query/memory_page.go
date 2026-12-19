package query

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/objstore"
)

// compareSortValues orders two sort values of objects held in memory. nil is NULL.
type compareSortValues func(a, b any, desc bool) int

// pageObjects returns the page of q out of objs, sorted by q.OrderBy and then the primary key, for sources that cannot
// sort and page themselves. The filter of q is not applied. The objects returned are copies that have positions.
func pageObjects(objs []*objstore.Object, q objstore.SearchQuery, compare compareSortValues) ([]*objstore.Object, bool, error) {
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return nil, false, err
	}
	desc := make([]bool, len(q.OrderBy))
	for i, o := range q.OrderBy {
		desc[i] = strings.EqualFold(o.Direction, "desc")
	}
	value := func(o *objstore.Object, i int) any { return nestedFieldVal(o.Props, q.OrderBy[i].Field) }
	sorted := slices.Clone(objs)
	slices.SortStableFunc(sorted, func(a, b *objstore.Object) int {
		for i := range q.OrderBy {
			if c := compare(value(a, i), value(b, i), desc[i]); c != 0 {
				return c
			}
		}
		return strings.Compare(a.Ref.PK, b.Ref.PK)
	})
	if q.After != nil {
		start, _ := slices.BinarySearchFunc(sorted, q.After, func(o *objstore.Object, after *objstore.Position) int {
			for i := range q.OrderBy {
				v := value(o, i)
				if c := compare(v, positionValue(after.Keys[i], v), desc[i]); c != 0 {
					return c
				}
			}
			if o.Ref.PK <= after.PK {
				return -1 // up to and including the object at the position
			}
			return 1
		})
		sorted = sorted[start:]
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	more := len(sorted) > limit
	if more {
		sorted = sorted[:limit]
	}
	out := make([]*objstore.Object, len(sorted))
	for n, o := range sorted {
		cp := *o
		cp.Position = &objstore.Position{Keys: make([]*string, len(q.OrderBy)), PK: o.Ref.PK}
		for i := range q.OrderBy {
			cp.Position.Keys[i] = positionText(value(o, i))
		}
		out[n] = &cp
	}
	return out, more, nil
}

func positionText(v any) *string {
	if v == nil {
		return nil
	}
	var s string
	if f, ok := asFloat(v); ok {
		s = strconv.FormatFloat(f, 'g', -1, 64)
	} else {
		s = fmt.Sprint(v) // how the values are compared, too
	}
	return &s
}

// positionValue reads a sort value in a position back, as a number if those it is compared with are numbers.
func positionValue(text *string, like any) any {
	if text == nil {
		return nil
	}
	if _, ok := asFloat(like); ok {
		if f, err := strconv.ParseFloat(*text, 64); err == nil {
			return f
		}
	}
	return *text
}
