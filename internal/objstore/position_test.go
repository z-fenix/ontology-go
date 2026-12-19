package objstore

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func text(s string) *string { return &s }

func TestRangesCoverWhatFollowsAPosition(t *testing.T) {
	first := func(i ...int) func(int) bool {
		return func(n int) bool {
			for _, x := range i {
				if x == n {
					return true
				}
			}
			return false
		}
	}
	for name, c := range map[string]struct {
		after      *Position
		spansTypes bool
		nullsFirst func(int) bool
		want       []KeyRange
	}{
		"start":       {nil, true, nil, []KeyRange{{0, NextAny}}},
		"key only":    {&Position{PK: "a"}, false, nil, []KeyRange{{0, NextPK}}},
		"nulls last":  {&Position{Keys: []*string{text("1")}}, false, nil, []KeyRange{{1, NextPK}, {0, NextAfter}, {0, NextNull}}},
		"at a null":   {&Position{Keys: []*string{nil}}, false, nil, []KeyRange{{1, NextPK}}},
		"nulls first": {&Position{Keys: []*string{text("1")}}, false, first(0), []KeyRange{{1, NextPK}, {0, NextAfter}}},
		"null first":  {&Position{Keys: []*string{nil}}, false, first(0), []KeyRange{{1, NextPK}, {0, NextNotNull}}},
		"two keys": {&Position{Keys: []*string{text("1"), nil}}, true, nil,
			[]KeyRange{{2, NextPK}, {2, NextType}, {0, NextAfter}, {0, NextNull}}},
	} {
		if got := c.after.Ranges(c.spansTypes, c.nullsFirst); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: ranges = %v, want %v", name, got, c.want)
		}
	}
}

func TestPositionOfAnotherOrderIsRejected(t *testing.T) {
	q := SearchQuery{OrderBy: []OrderBy{{Field: "priority"}}, After: &Position{PK: "WO-1"}}
	if _, _, _, _, err := CompileSearchSQL(compileDerivedSQLTestOntology(t), "WorkOrder", q); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("err = %v, want ErrInvalidQuery", err)
	}
}

func TestSearchesNeverCountRowsToSkip(t *testing.T) {
	ont := compileDerivedSQLTestOntology(t)
	sql, args, _, _, err := CompileSearchSQL(ont, "WorkOrder", SearchQuery{Limit: 10, OrderBy: []OrderBy{{Field: "priority", Direction: "desc"}},
		After: &Position{Keys: []*string{text("3")}, PK: "WO-7"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sql, "OFFSET") || !strings.Contains(sql, `"t0"."priority" = $3::text::INTEGER AND "t0"."_pk" > $4::text`) ||
		!reflect.DeepEqual(args[2:], []any{"3", "WO-7"}) {
		t.Fatalf("sql = %s\nargs = %v", sql, args)
	}
}
