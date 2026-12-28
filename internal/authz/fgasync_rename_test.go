package authz

import (
	"context"
	"slices"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type memTupleStore struct {
	tuples []Tuple
	writes [][]Tuple
	dels   [][]Tuple
}

func (m *memTupleStore) StoreOf(string) string { return "store-1" }

func (m *memTupleStore) EachTuple(_ context.Context, _ string, fn func(Tuple)) error {
	for _, t := range append([]Tuple(nil), m.tuples...) {
		fn(t)
	}
	return nil
}

func (m *memTupleStore) WriteTuples(_ context.Context, writes, deletes []Tuple) error {
	if len(writes) > 0 {
		m.writes = append(m.writes, append([]Tuple(nil), writes...))
		for _, w := range writes {
			if !slices.Contains(m.tuples, w) {
				m.tuples = append(m.tuples, w)
			}
		}
	}
	if len(deletes) > 0 {
		m.dels = append(m.dels, append([]Tuple(nil), deletes...))
		m.tuples = slices.DeleteFunc(m.tuples, func(t Tuple) bool {
			return slices.Contains(deletes, t)
		})
	}
	return nil
}

func TestFGASyncMigrateRenamedObjectTypesDirectTuples(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "acme")
	store := &memTupleStore{
		tuples: []Tuple{
			{User: "user:alice", Relation: "viewer", Object: ObjectName(ctx, "work_order", "WO-1")},
			// Different org tuple must NOT be touched.
			{User: "user:bob", Relation: "viewer", Object: ObjectName(tenant.WithOrg(context.Background(), "other"), "work_order", "WO-1")},
		},
	}
	syncer := &FGASync{Writer: store}
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"MaintenanceOrder": {
				APIName:          "MaintenanceOrder",
				PreviousAPINames: []string{"WorkOrder"},
				Authz:            &spec.ObjectAuthz{FGAType: "maintenance_order"},
			},
		},
	}

	w, d, err := syncer.MigrateRenamedObjectTypes(ctx, ont)
	if err != nil {
		t.Fatalf("MigrateRenamedObjectTypes: %v", err)
	}
	if w != 1 || d != 1 {
		t.Fatalf("expected 1 write and 1 delete, got w=%d d=%d", w, d)
	}
	wantNew := Tuple{User: "user:alice", Relation: "viewer", Object: ObjectName(ctx, "maintenance_order", "WO-1")}
	if !slices.Contains(store.tuples, wantNew) {
		t.Fatalf("expected migrated tuple %+v in %+v", wantNew, store.tuples)
	}
	otherOrgTuple := Tuple{User: "user:bob", Relation: "viewer", Object: ObjectName(tenant.WithOrg(context.Background(), "other"), "work_order", "WO-1")}
	if !slices.Contains(store.tuples, otherOrgTuple) {
		t.Fatalf("other org tuple should stay untouched: %+v", store.tuples)
	}
}
