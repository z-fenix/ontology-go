//go:build integration

package action

import (
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// newStatusMergeFixture has two duplicates in the state OPEN, of a type with a state machine.
func newStatusMergeFixture(t *testing.T) *mergeFixture {
	f := newMergeFixture(t)
	f.ont.ObjectTypes["Material"].StateMachine = &spec.StateMachineSpec{Property: "status", Initial: "OPEN", TerminalStates: []string{"CLOSED"},
		Transitions: []spec.StateTransition{
			{From: spec.StateFromList{"OPEN"}, To: "REVIEW"},
			{From: spec.StateFromList{"REVIEW"}, To: "CLOSED"},
			{From: spec.StateFromList{"OPEN"}, To: "BLOCKED", AllowedActions: []string{"blockMaterial"}},
		}}
	return f
}

func (f *mergeFixture) setTarget(changes map[string]any) {
	f.t.Helper()
	f.edit(objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Material", PK: "M-1"}, Changes: changes})
}

func TestIntegrationMergeFollowsTheStateMachine(t *testing.T) {
	for _, c := range []struct {
		name, current string
		resolutions   map[string]any
		allowed       bool
	}{
		{"a declared transition", "OPEN", map[string]any{"status": "REVIEW"}, true},
		{"a skipped state", "OPEN", map[string]any{"status": "CLOSED"}, false},
		{"a transition that is reserved for an action", "OPEN", map[string]any{"status": "BLOCKED"}, false},
		{"an unknown state", "OPEN", map[string]any{"status": "LOST"}, false},
		{"no state", "OPEN", map[string]any{"status": nil}, false},
		{"out of a terminal state", "CLOSED", map[string]any{"status": "OPEN"}, false},
		{"the same terminal state", "CLOSED", map[string]any{"status": "CLOSED"}, true},
		{"other fields in a terminal state", "CLOSED", map[string]any{"leadDays": 12}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newStatusMergeFixture(t)
			f.setTarget(map[string]any{"status": c.current})
			status, code, raw := f.merge(c.resolutions, "alice")
			if c.allowed {
				if status != http.StatusOK || f.exists() {
					t.Errorf("merge = %d %s, want 200", status, raw)
				}
				return
			}
			if status != http.StatusConflict || code != "INVALID_STATE_TRANSITION" {
				t.Errorf("merge = %d %s, want 409 INVALID_STATE_TRANSITION", status, raw)
			}
			if got := f.target().Props["status"]; got != c.current || !f.exists() {
				t.Errorf("the refused merge was done, the state is %v", got)
			}
		})
	}
}

// Unmerging takes back what the merge did; it is not a transition of its own.
func TestIntegrationUnmergeRestoresTheState(t *testing.T) {
	f := newStatusMergeFixture(t)
	id := f.merged(map[string]any{"status": "REVIEW"})
	if status, _, raw := f.unmerge(id, false, "alice"); status != http.StatusOK || !f.exists() {
		t.Fatalf("unmerge = %d %s", status, raw)
	}
	if got := f.target().Props["status"]; got != "OPEN" {
		t.Errorf("the state is %v, want OPEN as before the merge", got)
	}
}

// What was checked must still be true when the objects are changed.
func TestIntegrationMergeRefusesObjectsThatChangedDuringTheChecks(t *testing.T) {
	refused := func(t *testing.T, f *mergeFixture, resolutions map[string]any) {
		t.Helper()
		if status, code, raw := f.merge(resolutions, "alice"); status != http.StatusConflict || code != "STALE_OBJECT" || !f.exists() {
			t.Errorf("merge = %d %s, want 409 STALE_OBJECT", status, raw)
		}
	}
	t.Run("state of the kept object", func(t *testing.T) {
		f := newStatusMergeFixture(t)
		f.access.during = func() { f.setTarget(map[string]any{"status": "CLOSED"}) }
		refused(t, f, map[string]any{"status": "REVIEW"})
		if got := f.target().Props["status"]; got != "CLOSED" {
			t.Errorf("the state is %v, want CLOSED", got)
		}
	})
	t.Run("write policy of the merged object", func(t *testing.T) {
		f := newMergeFixture(t)
		f.ont.ObjectTypes["Material"].WritePolicy = &spec.WritePolicy{Rules: []spec.WritePolicyRule{{Operations: []string{"DELETE"}, Expr: "leadDays < 50"}}}
		f.access.during = func() {
			f.edit(objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Material", PK: "M-2"}, Changes: map[string]any{"leadDays": 99}})
		}
		refused(t, f, nil)
	})
}
