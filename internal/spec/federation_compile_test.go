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

func TestCrossOntologyDerivedAndInterfaceLinksContracts(t *testing.T) {
	coreOnt, diags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: enterprise_core
  displayName: Enterprise Core
  cipherChannels:
    - apiName: pii
      displayName: PII
      defaultMaskPattern: last4
  exports:
    interfaceTypes: [CostBearing]
    objectTypes: [CostCenter, Region]
`,
		"interfaces.yaml": `interfaceTypes:
  - apiName: CostBearing
    properties:
      costCenterId: { type: string, required: true }
    links:
      - apiName: costCenter
        cardinality: ONE
        target: CostCenter
`,
		"objects.yaml": `objectTypes:
  - apiName: Region
    primaryKey: code
    titleProperty: name
    properties:
      code: { type: string, required: true }
      name: { type: string, required: true }
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    markings: ["COMPARTMENT:FINANCE"]
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      budgetLimit: { type: double }
      regionCode: { type: string }
      secretTaxId:
        type: string
        cipher: { channel: pii }
      embedding:
        type: vector(4)
        derivedFrom: name
      regionName:
        type: string
        derived:
          select: { link: region, property: name }
`,
		"links.yaml": `linkTypes:
  - apiName: costCenterRegion
    from: { objectType: CostCenter, apiName: region, cardinality: ONE }
    to: { objectType: Region, apiName: costCenters, cardinality: MANY }
    foreignKey: { on: CostCenter, property: regionCode }
`,
	}, CompileOptions{})
	if diags.HasErrors(false) {
		t.Fatalf("unexpected core compile errors: %s", diags)
	}
	coreOnt.Version = 4

	// 1. Valid cross-ontology derived.select + derived.aggregate + interface with link contract + reverse MANY to.apiName.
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
      costCenterId: { type: string, required: true }
      costCenterName:
        type: string
        derived:
          select: { link: costCenter, property: name }
      costCenterBudget:
        type: double
        derived:
          aggregate: { link: costCenter, op: sum, property: budgetLimit }
`,
		"links.yaml": `linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: warehouses, cardinality: MANY }
    foreignKey: { on: from, property: costCenterId }
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid federation 2.0 ontology, got errors: %s", diags)
	}

	// Verify CBAC marking propagation from upstream CostCenter onto derived properties.
	whOT := opsOnt.ObjectTypes["Warehouse"]
	if len(whOT.Properties["costCenterName"].Markings) != 1 || whOT.Properties["costCenterName"].Markings[0] != "COMPARTMENT:FINANCE" {
		t.Fatalf("expected costCenterName to inherit COMPARTMENT:FINANCE, got %v", whOT.Properties["costCenterName"].Markings)
	}
	crefs := opsOnt.CrossOntologyDerivedSources("Warehouse", "costCenterName")
	if len(crefs) != 1 || crefs[0].TargetOntology != "enterprise_core" || crefs[0].TargetType != "CostCenter" || crefs[0].TargetField != "name" || crefs[0].LocalFKField != "costCenterId" {
		t.Fatalf("unexpected CrossOntologyDerivedSources: %+v", crefs)
	}
	localRefs, _ := opsOnt.DerivedSources("Warehouse", "costCenterName")
	if len(localRefs) != 1 || localRefs[0].Type != "Warehouse" || localRefs[0].Field != "costCenterId" {
		t.Fatalf("expected local DerivedSources to record local FK costCenterId, got %+v", localRefs)
	}
	// Verify BuildLineage anchors federated upstream nodes without dangling edges.
	nodeIDs := map[string]bool{}
	for _, n := range opsOnt.Lineage.Nodes {
		nodeIDs[n.ID] = true
	}
	for _, e := range opsOnt.Lineage.Edges {
		if !nodeIDs[e.From] || !nodeIDs[e.To] {
			t.Fatalf("dangling lineage edge %+v", e)
		}
	}

	// 2. Exported interfaceType link referencing an UNEXPORTED ObjectType fails with FD003.
	_, unexpIfaceLinkDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: broken_core
  exports:
    interfaceTypes: [CostBearing]
`,
		"interfaces.yaml": `interfaceTypes:
  - apiName: CostBearing
    properties:
      id: { type: string, required: true }
    links:
      - apiName: costCenter
        cardinality: ONE
        target: CostCenter
`,
		"objects.yaml": `objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`,
	}, CompileOptions{})
	if !hasDiagCode(unexpIfaceLinkDiags, "FD003") {
		t.Fatalf("expected FD003 for exported interface linking to unexported objectType, got: %s", unexpIfaceLinkDiags)
	}

	// 3. Downstream implementing core.CostBearing without satisfying its link contract fails with IM002.
	_, badImplDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: bad_impl_ops
  imports:
    - alias: core
      ontology: enterprise_core
`,
		"objects.yaml": `objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: id
    implements: [core.CostBearing]
    properties:
      id: { type: string, required: true }
      costCenterId: { type: string, required: true }
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if !hasDiagCode(badImplDiags, "IM002") {
		t.Fatalf("expected IM002 for missing imported interface link, got: %s", badImplDiags)
	}

	// 4. Reverse to.apiName colliding with upstream property ("name") fails with FD002.
	_, revCollisionDiags := compileMapFS(t, map[string]string{
		"ontology.yaml": `ontology:
  apiName: rev_clash_ops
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
    to: { objectType: CostCenter, apiName: name, cardinality: MANY }
    foreignKey: { on: from, property: costCenterId }
`,
	}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
	if !hasDiagCode(revCollisionDiags, "FD002") {
		t.Fatalf("expected FD002 for reverse nav collision with upstream property, got: %s", revCollisionDiags)
	}

	// 5. Cross-ontology derived referencing upstream Cipher, derived, or >1 cross-ontology hops fails with FD003.
	for _, tc := range []struct {
		name      string
		propYAML  string
		wantError string
	}{
		{
			name: "upstream cipher property",
			propYAML: `      taxRef:
        type: string
        derived:
          select: { link: costCenter, property: secretTaxId }`,
			wantError: "FD003",
		},
		{
			name: "upstream derived property",
			propYAML: `      derivedChain:
        type: string
        derived:
          select: { link: costCenter, property: regionName }`,
			wantError: "FD003",
		},
		{
			name: "multi-hop past cross-ontology link",
			propYAML: `      farRegion:
        type: string
        derived:
          select: { link: costCenter.region, property: name }`,
			wantError: "FD003",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, d := compileMapFS(t, map[string]string{
				"ontology.yaml": `ontology:
  apiName: bad_derived_ops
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
` + tc.propYAML + "\n",
				"links.yaml": `linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: warehouses, cardinality: MANY }
    foreignKey: { on: from, property: costCenterId }
`,
			}, CompileOptions{Upstream: map[string]*CompiledOntology{"enterprise_core": coreOnt}})
			if !hasDiagCode(d, tc.wantError) {
				t.Fatalf("expected %s for %s, got: %s", tc.wantError, tc.name, d)
			}
		})
	}
}
