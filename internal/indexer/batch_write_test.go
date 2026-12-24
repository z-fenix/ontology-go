package indexer

import (
	"fmt"
	"slices"
	"testing"

	"github.com/acme/ontology/internal/objstore"
)

func TestWritersFollowTheBacklog(t *testing.T) {
	for _, c := range []struct {
		name              string
		concurrency, most int
		rows, fullBatches int
		want              int
	}{
		{"default", 0, 0, 1000, 0, 4},
		{"default, before it counts as a backlog", 0, 0, 1000, backlogBatches - 1, 4},
		{"default during a backlog", 0, 0, 1000, backlogBatches, 8},
		{"a few rows stay in one transaction", 0, 0, 2*minRowsPerWriter - 1, 0, 1},
		{"some more rows", 0, 0, 250, 0, 2},
		{"the last batch of a backlog", 0, 0, 30, 50, 1},
		{"no rows", 0, 0, 0, 0, 1},
		{"a single transaction stays single during a backlog", 1, 0, 5000, 50, 1},
		{"unless a maximum says otherwise", 1, 3, 5000, 50, 3},
		{"own settings", 2, 6, 5000, 0, 2},
		{"own settings during a backlog", 2, 6, 5000, 50, 6},
		{"a maximum below the normal number does not slow a backlog down", 6, 2, 5000, 50, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			ix := &Indexer{WriteConcurrency: c.concurrency, MaxWriteConcurrency: c.most}
			if got := ix.writers(c.rows, c.fullBatches); got != c.want {
				t.Errorf("writers = %d, want %d", got, c.want)
			}
		})
	}
}

func TestSplitByObjectKeepsTheRowsOfAnObjectTogether(t *testing.T) {
	var rows []objstore.SourceRow
	for i := range 1000 {
		rows = append(rows, objstore.SourceRow{PK: fmt.Sprintf("WO-%d", i*7%300), Props: map[string]any{"n": i}})
	}
	for _, n := range []int{1, 4, 8, 2000} {
		parts, partOf, last, total := splitByObject(rows, n), map[string]int{}, map[string]int{}, 0
		if len(parts) > n || slices.ContainsFunc(parts, func(p []objstore.SourceRow) bool { return len(p) == 0 }) {
			t.Errorf("%d parts for %d, or an empty one", len(parts), n)
		}
		for i, part := range parts {
			total += len(part)
			for _, r := range part {
				if at, seen := partOf[r.PK]; seen && at != i {
					t.Fatalf("%s is in parts %d and %d", r.PK, at, i)
				}
				if at, seen := last[r.PK]; seen && r.Props["n"].(int) < at {
					t.Fatalf("the rows of %s changed their order", r.PK)
				}
				partOf[r.PK], last[r.PK] = i, r.Props["n"].(int)
			}
		}
		if total != len(rows) {
			t.Errorf("%d parts hold %d rows, want %d", len(parts), total, len(rows))
		}
	}
}
