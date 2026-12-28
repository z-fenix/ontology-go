package spec

import (
	"slices"
	"testing"
	"testing/fstest"
)

func compileRenameMapFS(t *testing.T, files map[string]string) (*CompiledOntology, Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{}
	for k, v := range files {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	loaded, ldiags := LoadFS(fsys, "")
	ont, cdiags := Compile(loaded)
	all := append(ldiags, cdiags...)
	all.Sort()
	return ont, all
}

func TestRenameObjectTypeCompileDiffAndPlan(t *testing.T) {
	baseOnt := `ontology:
  apiName: fleet
  displayName: Fleet Ops
`
	v1Files := map[string]string{
		"ontology.yaml": baseOnt,
		"objects.yaml": `objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, constraints: { enum: [OPEN, DONE] } }
`,
	}
	v1, d1 := compileRenameMapFS(t, v1Files)
	if d1.HasErrors(false) {
		t.Fatalf("v1 unexpected errors: %v", d1)
	}
	v1.Version = 1

	// 1. Standard form: { type: renameObjectType, from: WorkOrder, to: MaintenanceOrder }
	v2Standard, d2 := compileRenameMapFS(t, map[string]string{
		"ontology.yaml": baseOnt,
		"objects.yaml": `objectTypes:
  - apiName: MaintenanceOrder
    displayName: Maintenance Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, constraints: { enum: [OPEN, DONE] } }
      priority: { type: integer }
`,
		"migrations.yaml": `migrations:
  - type: renameObjectType
    from: WorkOrder
    to: MaintenanceOrder
`,
	})
	if d2.HasErrors(false) {
		t.Fatalf("v2 standard rename unexpected errors: %v", d2)
	}
	if !slices.Contains(v2Standard.ObjectTypes["MaintenanceOrder"].AllAPINames(), "WorkOrder") {
		t.Fatalf("expected PreviousAPINames to include WorkOrder, got %v", v2Standard.ObjectTypes["MaintenanceOrder"].AllAPINames())
	}

	// Diff & MigrationCoverage
	cs := Diff(v1, v2Standard)
	hasRename := false
	for _, ch := range cs.Changes {
		if ch.Kind == DropObjectTypeC || ch.Kind == AddObjectType {
			t.Fatalf("paired renameObjectType should not emit drop/add object type, got %+v", cs.Changes)
		}
		if ch.Kind == RenameObjectType && ch.Breaking && ch.Path == "objectTypes.MaintenanceOrder" {
			hasRename = true
		}
	}
	if !hasRename {
		t.Fatalf("expected breaking RenameObjectType change, got %+v", cs.Changes)
	}
	if missing := MigrationCoverage(cs, v2Standard.Migrations); len(missing) != 0 {
		t.Fatalf("expected renameObjectType to cover breaking rename, missing: %+v", missing)
	}

	// PlanMigrations
	plan := PlanMigrations(v1, v2Standard)
	if plan.Diagnostics.HasErrors(false) || len(plan.Apply) != 1 || plan.Apply[0].Type != MigRenameObjectType {
		t.Fatalf("expected 1 applied renameObjectType, got plan=%+v", plan)
	}

	// Idempotent re-publish after rename already active yields MG002 warning
	v2Active := *v2Standard
	v2Active.Version = 2
	planAgain := PlanMigrations(&v2Active, v2Standard)
	if planAgain.Diagnostics.HasErrors(false) || len(planAgain.Skipped) != 1 {
		t.Fatalf("expected already-applied renameObjectType to skip with MG002, got %+v", planAgain)
	}
	if !slices.Contains(planAgain.Diagnostics.Codes(), "MG002") {
		t.Fatalf("expected MG002 warning, got %v", planAgain.Diagnostics.Codes())
	}

	// 2. Shorthand form: { renameObjectType: { from: WorkOrder, to: MaintenanceOrder } }
	v2Short, dShort := compileRenameMapFS(t, map[string]string{
		"ontology.yaml": baseOnt,
		"objects.yaml": `objectTypes:
  - apiName: MaintenanceOrder
    displayName: Maintenance Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, constraints: { enum: [OPEN, DONE] } }
`,
		"migrations.yaml": `migrations:
  - renameObjectType:
      from: WorkOrder
      to: MaintenanceOrder
`,
	})
	if dShort.HasErrors(false) || len(v2Short.Migrations) != 1 || v2Short.Migrations[0].Type != MigRenameObjectType {
		t.Fatalf("shorthand renameObjectType failed: diags=%v migs=%+v", dShort, v2Short.Migrations)
	}

	// 3. MG005 negative cases: primary key changed across rename, chained/cyclic rename, virtual target
	v2BadPK, _ := compileRenameMapFS(t, map[string]string{
		"ontology.yaml": baseOnt,
		"objects.yaml": `objectTypes:
  - apiName: MaintenanceOrder
    displayName: Maintenance Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
`,
		"migrations.yaml": `migrations:
  - type: renameObjectType
    from: WorkOrder
    to: MaintenanceOrder
`,
	})
	pkPlan := PlanMigrations(v1, v2BadPK)
	if !slices.Contains(pkPlan.Diagnostics.Codes(), "MG005") {
		t.Fatalf("expected MG005 when primaryKey changes across renameObjectType, got %v", pkPlan.Diagnostics)
	}

	_, dCycle := compileRenameMapFS(t, map[string]string{
		"ontology.yaml": baseOnt,
		"objects.yaml": `objectTypes:
  - apiName: TypeB
    displayName: Type B
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
  - apiName: TypeC
    displayName: Type C
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`,
		"migrations.yaml": `migrations:
  - type: renameObjectType
    from: TypeA
    to: TypeB
  - type: renameObjectType
    from: TypeB
    to: TypeC
`,
	})
	if !slices.Contains(dCycle.Codes(), "MG005") {
		t.Fatalf("expected MG005 on chained/cyclic renameObjectType, got %v", dCycle)
	}
}
