package spec

import (
	"testing"
	"testing/fstest"
)

func compileMapFS(t *testing.T, m map[string]string, opts CompileOptions) (*CompiledOntology, Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{}
	for k, v := range m {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	files, diags := LoadFS(fsys, "")
	if diags.HasErrors(false) {
		return nil, diags
	}
	ont, cdiags := CompileWithOptions(files, opts)
	all := append(diags, cdiags...)
	all.Sort()
	return ont, all
}

func TestCrossOntologyFederationCompileContracts(t *testing.T) {
	coreOnt, diags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: enterprise_core
  displayName: Enterprise Core
  exports:
    valueTypes: [CostCenterCode]
    sharedProperties: [orgUnitCode]
    interfaceTypes: [CostBearing]
    objectTypes: [CostCenter]
`,
		"value-types.yaml": `valueTypes:
  - apiName: CostCenterCode
    baseType: string
    constraints:
      regex: "^CC-[0-9]{4}$"
`,
		"shared-properties.yaml": `sharedProperties:
  - apiName: orgUnitCode
    type: string
    sensitivity: INTERNAL
`,
		"interfaces.yaml": `interfaceTypes:
  - apiName: CostBearing
    properties:
      costCenterId: { type: string, required: true }
`,
		"objects.yaml": `objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
  - apiName: InternalSecret
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`,
	}, CompileOptions{})
	if diags.HasErrors(false) {
		t.Fatalf("unexpected core compile errors: %s", diags)
	}
	coreOnt.Version = 3

	// 1. Valid downstream consumer reusing exported VT, SP, Interface, and cross-ontology FK LinkType.
	opsOnt, diags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: supply_ops
  displayName: Supply Ops
  imports:
    - alias: core
      ontology: enterprise_core
      minVersion: 2
`,
		"objects.yaml": `objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: name
    implements: [core.CostBearing]
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      costCenterId:
        type: string
        required: true
        valueType: core.CostCenterCode
      unitCode:
        sharedProperty: core.orgUnitCode
`,
		"links.yaml": `linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from:
      objectType: Warehouse
      apiName: costCenter
      cardinality: ONE
    to:
      objectType: CostCenter
    foreignKey:
      on: from
      property: costCenterId
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid federated ontology, got errors: %s", diags)
	}
	lt := opsOnt.LinkTypes["warehouseCostCenter"]
	if lt == nil || lt.TargetOntology != "enterprise_core" || !lt.IsCrossOntology() {
		t.Fatalf("expected canonical targetOntology=enterprise_core, got %+v", lt)
	}
	if lt.ForeignKey.On != "Warehouse" {
		t.Fatalf("expected foreignKey.on normalized to Warehouse, got %q", lt.ForeignKey.On)
	}
	if opsOnt.ImportedObjectTypes["enterprise_core.CostCenter"] == nil {
		t.Fatalf("expected ImportedObjectTypes snapshot for enterprise_core.CostCenter")
	}
	nav, ok := opsOnt.Navigate("Warehouse", "costCenter")
	if !ok || nav.Target != "CostCenter" || nav.TargetOntology != "enterprise_core" || nav.Many {
		t.Fatalf("unexpected Navigate result: %+v ok=%v", nav, ok)
	}

	// 2. Unexported upstream objectType rejected with FD001.
	_, unexpDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: supply_ops
  imports:
    - alias: core
      ontology: enterprise_core
`,
		"objects.yaml": `objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      secretId: { type: string }
`,
		"links.yaml": `linkTypes:
  - apiName: badSecretLink
    targetOntology: enterprise_core
    from: { objectType: Warehouse, apiName: secret, cardinality: ONE }
    to: { objectType: InternalSecret }
    foreignKey: { on: Warehouse, property: secretId }
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if !hasDiagCode(unexpDiags, "FD001") {
		t.Fatalf("expected FD001 for unexported upstream ObjectType, got: %s", unexpDiags)
	}

	// 3. Cross-ontology joinTable rejected with FD002.
	_, jtDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: supply_ops
  connectors:
    db: { kind: postgres }
  imports:
    - alias: core
      ontology: enterprise_core
`,
		"objects.yaml": `objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`,
		"links.yaml": `linkTypes:
  - apiName: badM2MLink
    targetOntology: enterprise_core
    from: { objectType: Warehouse, apiName: costCenters, cardinality: MANY }
    to: { objectType: CostCenter, apiName: warehouses, cardinality: MANY }
    joinTable: { connector: db, table: wh_cc, fromColumn: wh_id, toColumn: cc_id }
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if !hasDiagCode(jtDiags, "FD002") {
		t.Fatalf("expected FD002 for cross-ontology joinTable, got: %s", jtDiags)
	}

	// 4. Transitive import cycle A -> B -> A rejected with FD001.
	ontB := &CompiledOntology{
		APIName: "ont_b",
		Version: 1,
		Imports: []OntologyImport{{Alias: "a", Ontology: "ont_a", MinVersion: 1}},
	}
	_, cycDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: ont_a
  imports:
    - alias: b
      ontology: ont_b
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"ont_b": ontB}})
	if !hasDiagCode(cycDiags, "FD001") {
		t.Fatalf("expected FD001 for import cycle, got: %s", cycDiags)
	}

	// 5. Action attempting to addLink on a cross-ontology link rejected with FD002.
	_, actDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: supply_ops
  imports:
    - alias: core
      ontology: enterprise_core
`,
		"objects.yaml": `objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      costCenterId: { type: string }
`,
		"links.yaml": `linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter }
    foreignKey: { on: Warehouse, property: costCenterId }
`,
		"actions.yaml": `actionTypes:
  - apiName: linkWarehouse
    parameters:
      wh: { type: objectRef<Warehouse>, required: true }
      ccId: { type: string, required: true }
    rules:
      - addLink:
          linkType: warehouseCostCenter
          from: wh
          to: ccId
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if !hasDiagCode(actDiags, "FD002") {
		t.Fatalf("expected FD002 for action mutating cross-ontology link, got: %s", actDiags)
	}
}

func hasDiagCode(diags Diagnostics, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}
