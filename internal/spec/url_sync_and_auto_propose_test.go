package spec

import (
	"testing"
	"testing/fstest"
)

func compileInlineSpec(t *testing.T, files map[string]string) (*CompiledOntology, []Diagnostic) {
	t.Helper()
	fs := fstest.MapFS{}
	for rel, content := range files {
		fs[rel] = &fstest.MapFile{Data: []byte(content)}
	}
	loaded, ldiags := LoadFS(fs, ".")
	if len(ldiags) > 0 {
		return nil, ldiags
	}
	ont, diags := Compile(loaded)
	return ont, diags
}

func hasErrDiag(diags []Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == SevError {
			return true
		}
	}
	return false
}

func TestWorkshopVariableURLSyncRuleVW019(t *testing.T) {
	base := map[string]string{
		"ontology.yaml": "ontology:\n  apiName: ops\n  displayName: Ops\n",
		"object-types/asset.yaml": `objectType:
  apiName: Asset
  displayName: Asset
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
`,
	}

	t.Run("valid scalar and selectedObject syncToUrl", func(t *testing.T) {
		files := map[string]string{}
		for k, v := range base {
			files[k] = v
		}
		files["views/app.yaml"] = `workshopApp:
  apiName: opsApp
  displayName: Ops App
  variables:
    - name: assets
      kind: objectSet
      objectType: Asset
    - name: selectedAsset
      kind: selectedObject
      objectType: Asset
      syncToUrl: true
      urlParam: asset_id
    - name: filterRegion
      kind: scalar
      syncToUrl: true
  widgets:
    - id: tbl
      kind: object_table
      inputVariable: assets
      outputVariable: selectedAsset
`
		ont, diags := compileInlineSpec(t, files)
		if hasErrDiag(diags) {
			t.Fatalf("unexpected errors: %+v", diags)
		}
		app := ont.WorkshopApps["opsApp"]
		if app == nil || len(app.Variables) != 3 {
			t.Fatalf("unexpected app: %+v", app)
		}
		if !app.Variables[1].SyncToURL || app.Variables[1].URLParam != "asset_id" {
			t.Fatalf("expected selectedAsset synced to asset_id, got %+v", app.Variables[1])
		}
		if !app.Variables[2].SyncToURL || app.Variables[2].URLParam != "filterRegion" {
			t.Fatalf("expected filterRegion default urlParam=filterRegion, got %+v", app.Variables[2])
		}
	})

	t.Run("rejects objectSet variable with syncToUrl", func(t *testing.T) {
		files := map[string]string{}
		for k, v := range base {
			files[k] = v
		}
		files["views/app.yaml"] = `workshopApp:
  apiName: badKind
  displayName: Bad Kind
  variables:
    - name: assets
      kind: objectSet
      objectType: Asset
      syncToUrl: true
  widgets:
    - id: tbl
      kind: object_table
      inputVariable: assets
`
		_, diags := compileInlineSpec(t, files)
		if !hasDiagCode(diags, "VW019") {
			t.Fatalf("expected VW019, got %+v", diags)
		}
	})

	t.Run("rejects reserved and duplicate urlParam", func(t *testing.T) {
		files := map[string]string{}
		for k, v := range base {
			files[k] = v
		}
		files["views/app.yaml"] = `workshopApp:
  apiName: badParams
  displayName: Bad Params
  variables:
    - name: assets
      kind: objectSet
      objectType: Asset
    - name: v1
      kind: scalar
      syncToUrl: true
      urlParam: ontology
    - name: v2
      kind: scalar
      syncToUrl: true
      urlParam: region
    - name: v3
      kind: scalar
      urlParam: Region
  widgets:
    - id: tbl
      kind: object_table
      inputVariable: assets
`
		_, diags := compileInlineSpec(t, files)
		vw19 := 0
		for _, d := range diags {
			if d.Code == "VW019" {
				vw19++
			}
		}
		if vw19 < 2 {
			t.Fatalf("expected at least 2 VW019 diagnostics (reserved + duplicate), got %+v", diags)
		}
	})
}

func TestEntityResolutionAutoProposeThresholdValidation(t *testing.T) {
	mk := func(erBlock string) map[string]string {
		return map[string]string{
			"ontology.yaml": "ontology:\n  apiName: mdm\n  displayName: MDM\n",
			"object-types/supplier.yaml": `objectType:
  apiName: Supplier
  displayName: Supplier
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
  entityResolution:
` + erBlock,
		}
	}

	t.Run("valid autoProposeThreshold >= threshold", func(t *testing.T) {
		ont, diags := compileInlineSpec(t, mk(`    enabled: true
    threshold: 0.7
    autoProposeThreshold: 0.92
    matchFields:
      - property: name
        weight: 1.0
        matcher: trigram
`))
		if hasErrDiag(diags) {
			t.Fatalf("unexpected errors: %+v", diags)
		}
		if got := ont.ObjectTypes["Supplier"].EntityResolution.AutoProposeThreshold; got != 0.92 {
			t.Fatalf("expected autoProposeThreshold=0.92, got %v", got)
		}
	})

	t.Run("rejects autoProposeThreshold below threshold", func(t *testing.T) {
		_, diags := compileInlineSpec(t, mk(`    enabled: true
    threshold: 0.8
    autoProposeThreshold: 0.65
    matchFields:
      - property: name
        weight: 1.0
        matcher: trigram
`))
		if !hasDiagCode(diags, "OT045") {
			t.Fatalf("expected OT045, got %+v", diags)
		}
	})
}
