package objstore

import (
	"reflect"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

func TestPlanMerge(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	editedAt := func(ts time.Time, props ...string) map[string]time.Time {
		m := map[string]time.Time{}
		for _, p := range props {
			m[p] = ts
		}
		return m
	}
	row := func(ts time.Time) SourceRow {
		return SourceRow{PK: "A", TS: ts, Props: map[string]any{"status": "ACTIVE", "model": "A320"}}
	}
	cases := []struct {
		name      string
		strategy  spec.ConflictStrategy
		row       SourceRow
		cur       *currentState
		wantWrite []string
		wantClear []string
		wantSkip  bool
	}{
		{"new object", spec.ApplyUserEdits, row(t0), nil, []string{"model", "status"}, nil, false},
		{"edits win", spec.ApplyUserEdits, row(t0.Add(time.Hour)),
			&currentState{edited: editedAt(t0, "status"), editTS: &t0}, []string{"model"}, nil, false},
		{"older source keeps edit", spec.MostRecentValue, row(t0.Add(-time.Hour)),
			&currentState{edited: editedAt(t0, "status"), editTS: &t0}, []string{"model"}, nil, false},
		{"newer source wins", spec.MostRecentValue, row(t0.Add(time.Hour)),
			&currentState{edited: editedAt(t0, "status"), editTS: &t0}, []string{"model", "status"}, []string{"status"}, false},
		{"per-property timestamps: older prop overwritten, newer prop kept", spec.MostRecentValue, row(t0.Add(15 * time.Minute)),
			&currentState{
				edited: map[string]time.Time{
					"status": t0,                       // edited before row.TS -> source wins
					"model":  t0.Add(30 * time.Minute), // edited after row.TS -> user edit kept
				},
			}, []string{"status"}, []string{"status"}, false},
		{"user delete sticks", spec.MostRecentValue, row(t0.Add(time.Hour)),
			&currentState{edited: editedAt(t0, UserDeletedMarker), editTS: &t0, deleted: true}, nil, nil, true},
		{"source delete is undone", spec.ApplyUserEdits, row(t0),
			&currentState{edited: map[string]time.Time{}, deleted: true}, []string{"model", "status"}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := planMerge(c.strategy, c.row, c.cur)
			if p.skip != c.wantSkip {
				t.Fatalf("skip = %v", p.skip)
			}
			if c.wantSkip {
				return
			}
			if got := propNames(p.write); !reflect.DeepEqual(got, c.wantWrite) {
				t.Errorf("write = %v, want %v", got, c.wantWrite)
			}
			if !reflect.DeepEqual(p.clear, c.wantClear) {
				t.Errorf("clear = %v, want %v", p.clear, c.wantClear)
			}
		})
	}
}

func TestDecodeEditedPropsAndChangedFields(t *testing.T) {
	keys, at := decodeEditedProps(`{"priority":"2026-12-16T03:00:00Z","status":"2026-12-16T04:00:00Z"}`)
	if !reflect.DeepEqual(keys, []string{"priority", "status"}) {
		t.Fatalf("keys = %v", keys)
	}
	if at["priority"].IsZero() || !at["status"].After(at["priority"]) {
		t.Fatalf("timestamps = %v", at)
	}

	cf := ChangedFields(
		map[string]any{"status": "OPEN", "priority": int64(2)},
		map[string]any{"status": "OPEN", "priority": 5, "summary": "new"},
	)
	if !reflect.DeepEqual(cf, []string{"priority", "summary"}) {
		t.Fatalf("ChangedFields = %v", cf)
	}
}
