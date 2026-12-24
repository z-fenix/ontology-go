package objstore

import (
	"fmt"
	"slices"
	"testing"
)

func TestDistinctChunks(t *testing.T) {
	for _, c := range []struct {
		name string
		keys []string
		want string
	}{
		{"no rows", nil, "[]"},
		{"a full chunk", []string{"a", "b", "c"}, "[[a b c]]"},
		{"more than a chunk", []string{"a", "b", "c", "d"}, "[[a b c] [d]]"},
		{"a repeated object starts a chunk", []string{"a", "b", "a", "c", "b", "b"}, "[[a b] [a c b] [b]]"},
		{"rows without a key do not", []string{"", "", "a"}, "[[  a]]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var rows []SourceRow
			for _, k := range c.keys {
				rows = append(rows, SourceRow{PK: k})
			}
			got := [][]string{}
			for part := range distinctChunks(rows, 3) {
				var keys []string
				for _, r := range part {
					keys = append(keys, r.PK)
				}
				got = append(got, keys)
			}
			if fmt.Sprint(got) != c.want {
				t.Errorf("chunks = %v, want %s", got, c.want)
			}
			if !slices.Equal(slices.Concat(got...), c.keys) {
				t.Errorf("chunks %v do not hold every row once, in order", got)
			}
		})
	}
}
