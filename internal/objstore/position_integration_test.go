//go:build integration

package objstore

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
)

// measurementOntology has a property of every type that a search can sort by, a derived one, and two types that share
// an interface.
func measurementOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: lab\n")},
		"interface.yaml": {Data: []byte(`interfaceType:
  apiName: Ranked
  displayName: Ranked
  properties:
    rank: { type: integer }
`)},
		"object-types/sample.yaml": {Data: []byte(`objectType:
  apiName: Sample
  primaryKey: sampleId
  titleProperty: sampleId
  implements: [Ranked]
  properties:
    sampleId: { type: string, required: true }
    rank: { type: integer }
    serial: { type: long }
    weight: { type: double }
    price: { type: "decimal(12,2)" }
    label: { type: string }
    token: { type: uuid }
    open: { type: boolean }
    day: { type: date }
    takenAt: { type: timestamp }
    spot:
      type: struct
      fields:
        row: { type: integer }
    total:
      type: "decimal(12,2)"
      derived: { expr: { op: mul, args: [{ property: price }, { literal: 1.005 }] } }
`)},
		"object-types/probe.yaml": {Data: []byte(`objectType:
  apiName: Probe
  primaryKey: probeId
  titleProperty: probeId
  implements: [Ranked]
  properties:
    probeId: { type: string, required: true }
    rank: { type: integer }
`)},
	}
	loaded, ld := spec.LoadFS(files, "lab")
	ont, cd := spec.Compile(loaded)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatal(d)
	}
	ont.Version = 1
	return ont
}

// measurements creates objects whose sort values repeat, are missing, and differ only in the last digit.
func measurements(t *testing.T) (context.Context, *pgxpool.Pool, *Store, *spec.CompiledOntology) {
	t.Helper()
	ctx, pool, _, s := setup(t)
	ont := measurementOntology(t)
	ddl, err := GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	var edits []Edit
	pick := func(i, every int, v any) any {
		if i%every == 0 {
			return nil
		}
		return v
	}
	for i := range 24 {
		edits = append(edits, Edit{Op: OpCreate, Ref: ObjectRef{Type: "Sample", PK: fmt.Sprintf("S-%02d", (i*7)%24)}, Changes: map[string]any{
			"rank":    pick(i, 5, i%3),
			"serial":  pick(i, 6, int64(9007199254740992)+int64(i%4)), // beyond what a float64 tells apart
			"weight":  pick(i, 7, 0.1*float64(i%5)+0.2),
			"price":   pick(i, 4, fmt.Sprintf("%d.%02d", i%3, i%2)),
			"label":   pick(i, 5, []string{"a", "B", "ä", "a b", "'; --"}[i%5]),
			"token":   pick(i, 3, fmt.Sprintf("00000000-0000-4000-8000-%012d", i%4)),
			"open":    pick(i, 4, i%2 == 0),
			"day":     pick(i, 5, fmt.Sprintf("2026-01-%02d", i%3+1)),
			"takenAt": pick(i, 6, fmt.Sprintf("2026-01-01T00:00:00.%06dZ", i%4)),
			"spot":    map[string]any{"row": i % 4},
		}})
		if i < 9 {
			edits = append(edits, Edit{Op: OpCreate, Ref: ObjectRef{Type: "Probe", PK: fmt.Sprintf("S-%02d", i)},
				Changes: map[string]any{"rank": pick(i, 4, i%3)}})
		}
	}
	if _, err := apply(ctx, pool, s, ont, edits...); err != nil {
		t.Fatal(err)
	}
	return ctx, pool, s, ont
}

func refsOf(objs []*Object) []string {
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.Ref.String()
	}
	return out
}

func TestIntegrationPagesMatchTheWholeResult(t *testing.T) {
	ctx, _, s, ont := measurements(t)
	orders := [][]OrderBy{nil}
	for _, f := range []string{"rank", "serial", "weight", "price", "label", "token", "open", "day", "takenAt", "spot.row", "total"} {
		orders = append(orders, []OrderBy{{Field: f}}, []OrderBy{{Field: f, Direction: "desc"}},
			[]OrderBy{{Field: "rank", Direction: "desc"}, {Field: f}}, []OrderBy{{Field: f}, {Field: "open", Direction: "desc"}, {Field: "price"}})
	}
	interfaceOrders := [][]OrderBy{nil, {{Field: "rank"}}, {{Field: "rank", Direction: "desc"}}}

	type reader func(after *Position, limit int) ([]*Object, *Position, error)
	compare := func(name string, read reader) {
		t.Helper()
		all, next, err := read(nil, 100)
		if err != nil || next != nil || len(all) == 0 {
			t.Fatalf("%s: whole result: %d objects, next %v, %v", name, len(all), next, err)
		}
		want := strings.Join(refsOf(all), " ")
		for _, size := range []int{1, 2, 5, len(all)} {
			var got []string
			var after *Position
			for range len(all) + 1 {
				objs, next, err := read(after, size)
				if err != nil {
					t.Fatalf("%s: page of %d after %+v: %v", name, size, after, err)
				}
				if next != nil && len(objs) != size {
					t.Errorf("%s: a page of %d has %d objects and is not the last", name, size, len(objs))
				}
				got = append(got, refsOf(objs)...)
				if after = next; after == nil {
					break
				}
			}
			if g := strings.Join(got, " "); g != want {
				t.Errorf("%s: pages of %d\n got %s\nwant %s", name, size, g, want)
			}
		}
	}
	for _, ob := range orders {
		compare(fmt.Sprintf("search by %v", ob), func(after *Position, limit int) ([]*Object, *Position, error) {
			objs, more, err := s.Search(ctx, ont, "Sample", SearchQuery{OrderBy: ob, After: after, Limit: limit})
			if err != nil || !more {
				return objs, nil, err
			}
			return objs, objs[len(objs)-1].Position, nil
		})
		compare(fmt.Sprintf("object set by %v", ob), func(after *Position, limit int) ([]*Object, *Position, error) {
			return s.ObjectSetSearch(ctx, ont, ObjectSetSearchQuery{Set: &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "Sample"}}, OrderBy: ob, After: after, Limit: limit})
		})
	}
	for _, ob := range interfaceOrders {
		compare(fmt.Sprintf("interface by %v", ob), func(after *Position, limit int) ([]*Object, *Position, error) {
			return s.InterfaceSearch(ctx, ont, "Ranked", InterfaceSearchQuery{Types: []string{"Probe", "Sample"}, OrderBy: ob, After: after, Limit: limit})
		})
		compare(fmt.Sprintf("interface set by %v", ob), func(after *Position, limit int) ([]*Object, *Position, error) {
			return s.ObjectSetSearch(ctx, ont, ObjectSetSearchQuery{Set: &ObjectSetDef{Base: &BaseObjectSet{InterfaceType: "Ranked"}}, OrderBy: ob, After: after, Limit: limit})
		})
	}
}

// The ranges of one page are read as of one moment: an object that changes in between is neither on the page twice nor
// missing from it.
func TestIntegrationRangesOfAPageSeeOneState(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	if _, err := pool.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "work_order_id", "status", "priority")
SELECT 'W' || i, 'r' || i, 'W' || i, 'OPEN', (i + 1) / 2 FROM generate_series(1, 4) i`); err != nil {
		t.Fatal(err)
	}
	first := "1"
	after := &Position{Keys: []*string{&first}, PK: "W1"}
	q := SearchQuery{OrderBy: []OrderBy{{Field: "priority"}}, After: after}
	read := 0
	refs, _, err := s.searchRefs(ctx, ont, nil, after.Ranges(false, nil), 10, 0, func(_ VisMap, r KeyRange, rows int) (string, []any, error) {
		if read++; read == 2 { // W2 was read; W3 comes next
			if _, err := pool.Exec(ctx, `UPDATE obj.mro__work_order SET "priority" = 5 - "priority"`); err != nil {
				t.Fatal(err)
			}
		}
		sql, args, _, err := compileSearchSQL(ctx, ont, "WorkOrder", q, r, rows, nil)
		return `SELECT 'WorkOrder', "_pk" FROM (` + sql + `) o`, args, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, r.PK)
	}
	if g := strings.Join(got, " "); g != "W2 W3 W4" {
		t.Errorf("page = %s, want W2 W3 W4", g)
	}
}
