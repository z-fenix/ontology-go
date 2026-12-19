package objstore

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func withIndexes(ont *spec.CompiledOntology, typ string, indexes ...[]spec.IndexField) {
	ont.ObjectTypes[typ].Indexes = nil
	for _, fields := range indexes {
		ont.ObjectTypes[typ].Indexes = append(ont.ObjectTypes[typ].Indexes, spec.ObjectIndex{Fields: fields})
	}
}

func TestDeclaredIndexDefinitions(t *testing.T) {
	ont := loadExample(t)
	withIndexes(ont, "WorkOrder", []spec.IndexField{{Field: "status"}, {Field: "priority", Direction: "desc"}})
	list, err := DeclaredIndexes(ont)
	if err != nil || len(list) != 1 {
		t.Fatalf("indexes = %+v, %v", list, err)
	}
	first := list[0]
	want := `CREATE INDEX CONCURRENTLY "` + first.Name + `" ON "obj"."mro__work_order" ("_org_id", "status" ASC NULLS LAST, "priority" DESC NULLS LAST, "_pk") INCLUDE ("_markings") WHERE NOT "_deleted"`
	if first.Create != want || !strings.HasPrefix(first.Name, "qx_mro__work_order_status_priority_") {
		t.Errorf("index %s = %s\nwant %s", first.Name, first.Create, want)
	}

	// Everybody reads a shared type without naming an organization.
	ont.ObjectTypes["WorkOrder"].TenantScope = spec.TenantScopeShared
	shared, _ := DeclaredIndexes(ont)
	if strings.Contains(shared[0].Create, "_org_id") || shared[0].Name == first.Name {
		t.Errorf("shared type: %+v", shared[0])
	}

	withIndexes(ont, "WorkOrder", []spec.IndexField{{Field: "workOrderId"}, {Field: "technicianId"}, {Field: "estimatedCost"}, {Field: "dueAt"}},
		[]spec.IndexField{{Field: "workOrderId"}, {Field: "technicianId"}, {Field: "estimatedCost"}, {Field: "dueAt", Direction: "desc"}})
	long, _ := DeclaredIndexes(ont)
	if long[0].Name == long[1].Name || len(long[0].Name) > maxIdentLen || len(long[1].Name) > maxIdentLen {
		t.Errorf("names = %q, %q", long[0].Name, long[1].Name)
	}
}
