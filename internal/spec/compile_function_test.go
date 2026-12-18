package spec

import (
	"slices"
	"testing"
)

func TestFunctionTypesStructAndAttachmentVector(t *testing.T) {
	ont, diags := compileMap(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: mro
  connectors:
    kafka_cdc: { kind: kafka, dsnRef: env://KAFKA_BROKERS, topic: mro.cdc, group: onto-ix }
    mysql_erp: { kind: mysql, dsnRef: env://MYSQL_DSN }
    s3_lake: { kind: s3_parquet, bucket: mro-lake, prefix: snapshots/, region: ap-southeast-1 }
`,
		"shared.yaml": `
sharedProperties:
  - apiName: hangarInfo
    type: struct
    fields:
      airport: { type: string, required: true }
      bay: integer
`,
		"interfaces.yaml": `
interfaceType:
  apiName: LocatedAsset
  properties:
    hangarInfo: { sharedProperty: hangarInfo }
    coords: geopoint
`,
		"objects.yaml": `
objectType:
  apiName: ManualDoc
  implements: [LocatedAsset]
  primaryKey: docId
  titleProperty: title
  properties:
    docId: { type: string, required: true }
    title: { type: string, required: true }
    hangarInfo: { sharedProperty: hangarInfo }
    coords: geopoint
    pdfFile: attachment
    pdfEmbedding: { type: "vector(8)", derivedFrom: pdfFile }
    nestedMeta:
      type: struct
      fields:
        inspector: { type: string, required: true }
        zone:
          type: struct
          fields:
            floor: integer
`,
		"webhooks.yaml": `
webhooks:
  - name: weatherApi
    method: GET
    url: https://weather.internal/v1/forecast
    auth: { type: bearer, secretRef: env://WEATHER_TOKEN }
`,
		"functions.yaml": `
functionTypes:
  - apiName: estimateTurnaround
    displayName: Estimate Turnaround
    description: Predict turnaround delay using live weather and document set.
    webhooks: [weatherApi]
    ai:
      exposeToAgents: true
      agentHint: Call before scheduling maintenance.
    parameters:
      doc: { type: "objectRef<ManualDoc>", required: true }
      assets: { type: "objectSet<@LocatedAsset>", required: true }
      options:
        type: struct
        fields:
          includeWeather: boolean
    output:
      type: struct
      fields:
        delayMinutes: { type: integer, required: true }
        advisory: string
    function:
      runtime: typescript
      ref: estimateTurnaround
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}

	doc := ont.ObjectTypes["ManualDoc"]
	if doc == nil {
		t.Fatal("ManualDoc missing")
	}
	if sf, ok := LookupStructField(doc.Properties["hangarInfo"].Fields, []string{"airport"}); !ok || !sf.Required || sf.Type.Base != TString {
		t.Fatalf("inherited struct field airport = %+v, ok=%v", sf, ok)
	}
	if sf, ok := LookupStructField(doc.Properties["nestedMeta"].Fields, []string{"zone", "floor"}); !ok || sf.Type.Base != TInteger {
		t.Fatalf("nested struct field zone.floor = %+v, ok=%v", sf, ok)
	}
	if doc.Properties["pdfEmbedding"].DerivedFrom != "pdfFile" {
		t.Fatalf("attachment derivedFrom = %q", doc.Properties["pdfEmbedding"].DerivedFrom)
	}

	ft := ont.FunctionTypes["estimateTurnaround"]
	if ft == nil {
		t.Fatal("estimateTurnaround FunctionType missing")
	}
	if ft.Parameters["doc"].Type.Kind != FKindObjectRef || ft.Parameters["doc"].Type.ObjectType != "ManualDoc" {
		t.Errorf("doc param = %+v", ft.Parameters["doc"].Type)
	}
	if ft.Parameters["assets"].Type.Kind != FKindObjectSet || ft.Parameters["assets"].Type.Interface != "LocatedAsset" {
		t.Errorf("assets param = %+v", ft.Parameters["assets"].Type)
	}
	if ft.Output.Type.Value.Base != TStruct || ft.Output.Fields["delayMinutes"] == nil {
		t.Errorf("output = %+v", ft.Output)
	}
	if !slices.Equal(ft.AllowedWebhooks(), []string{"weatherApi"}) {
		t.Errorf("allowed webhooks = %v", ft.AllowedWebhooks())
	}
}

func TestFunctionTypesAndStructDiagnostics(t *testing.T) {
	base := `
ontology:
  apiName: mro
`
	obj := `
objectType:
  apiName: ManualDoc
  primaryKey: docId
  titleProperty: docId
  properties:
    docId: { type: string, required: true }
`
	cases := []struct {
		name string
		file string
		code string
	}{
		{
			name: "fields on non-struct property",
			code: "OT020",
			file: `
objectType:
  apiName: BadStruct
  primaryKey: docId
  titleProperty: docId
  properties:
    docId: { type: string, required: true }
    title:
      type: string
      fields:
        sub: string
`,
		},
		{
			name: "struct nesting deeper than 3",
			code: "OT020",
			file: `
objectType:
  apiName: DeepStruct
  primaryKey: docId
  titleProperty: docId
  properties:
    docId: { type: string, required: true }
    root:
      type: struct
      fields:
        lvlOne:
          type: struct
          fields:
            lvlTwo:
              type: struct
              fields:
                lvlThree:
                  type: struct
                  fields:
                    tooDeep: string
`,
		},
		{
			name: "function bad runtime",
			code: "FT001",
			file: `
functionType:
  apiName: calcRisk
  output: integer
  function: { runtime: "Bad Runtime!", ref: calc }
`,
		},
		{
			name: "function runtime nothing serves",
			code: "FT001",
			file: `
functionType:
  apiName: calcRisk
  output: integer
  function: { runtime: go, ref: calc }
`,
		},
		{
			name: "function unknown objectSet target",
			code: "FT002",
			file: `
functionType:
  apiName: calcRisk
  parameters:
    items: { type: "objectSet<GhostType>" }
  output: integer
  function: { runtime: ops_fn, ref: calc }
`,
		},
		{
			name: "function objectSet in output",
			code: "FT003",
			file: `
functionType:
  apiName: calcRisk
  output: "objectSet<ManualDoc>"
  function: { runtime: ops_fn, ref: calc }
`,
		},
		{
			name: "function undeclared webhook",
			code: "FT004",
			file: `
functionType:
  apiName: calcRisk
  webhooks: [missingHook]
  output: integer
  function: { runtime: ops_fn, ref: calc }
`,
		},
		{
			name: "agent function missing description warning",
			code: "FT005",
			file: `
functionType:
  apiName: calcRisk
  ai: { exposeToAgents: true }
  output: integer
  function: { runtime: ops_fn, ref: calc }
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileMap(t, map[string]string{
				"ontology.yaml": base,
				"base_obj.yaml": obj,
				"test.yaml":     tc.file,
			})
			if !slices.Contains(diags.Codes(), tc.code) {
				t.Fatalf("want diagnostic %s, got %v", tc.code, diags)
			}
		})
	}
}
