package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func loadFilesYAML(t *testing.T, files map[string]string) []*spec.File {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	loaded, diags := spec.LoadFS(fsys, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	return loaded
}

func TestCompileAILogicVirtualTablesAndTimeSeries(t *testing.T) {
	files := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: fleet_ai
  displayName: Fleet AI
  connectors:
    erp_pg:
      kind: postgres
      dsnRef: env://ERP_DSN
    carrier_rest:
      kind: rest
      baseUrl: http://carrier-api.local
    telemetry_http:
      kind: timeseries_http
      baseUrl: http://telemetry.local
`,
		"object-types/aircraft.yaml": `
objectType:
  apiName: Aircraft
  displayName: Aircraft
  primaryKey: tailNumber
  titleProperty: tailNumber
  properties:
    tailNumber: { type: string, required: true }
    status: string
    engineEgt:
      type: timeseries
      displayName: Engine EGT
      timeseries:
        connector: telemetry_http
        endpoint: /points
        defaultUnit: degC
        defaultInterval: 5m
  datasource:
    connector: erp_pg
    table: public.aircraft
`,
		"object-types/carrier-rate.yaml": `
objectType:
  apiName: CarrierRate
  displayName: Carrier Rate
  primaryKey: rateId
  titleProperty: carrierName
  properties:
    rateId: { type: string, required: true }
    carrierName: string
    unitRateUsd: "decimal(12,2)"
  datasource:
    connector: carrier_rest
    mode: VIRTUAL
    table: /rates
    itemsPath: items
`,
		"function-types/triage.yaml": `
functionType:
  apiName: triageAircraft
  kind: llm
  displayName: Triage Aircraft Health
  description: Read-only AI triage for aircraft telemetry and status.
  parameters:
    aircraft:
      type: objectRef<Aircraft>
      required: true
  output:
    type: struct
    fields:
      riskLevel: { type: string, required: true }
      summary: { type: string, required: true }
      confidence: { type: double, required: true }
  llm:
    model:
      provider: openai
      name: gpt-4o-mini
      temperature: 0.1
      maxTokens: 512
    promptVersion: v1
    prompt:
      system: You are an aviation reliability analyst.
      template: "Analyze aircraft {{aircraft.tailNumber}} with status {{aircraft.status}}."
      contextMaxHops: 1
      contextMaxTokens: 2048
    allowedTools:
      - objects_get
      - objects_links
      - timeseries_points
    maxRetries: 2
  ai:
    exposeToAgents: true
`,
	}

	loaded := loadFilesYAML(t, files)
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := v.Check(loaded); sdiags.HasErrors(false) {
		t.Fatalf("schema check failed: %v", sdiags)
	}

	ont, diags := spec.Compile(loaded)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}

	fn := ont.FunctionTypes["triageAircraft"]
	if fn == nil || !fn.IsLLM() || fn.LLM == nil {
		t.Fatalf("expected triageAircraft LLM function, got %#v", fn)
	}
	if fn.LLM.PromptVersion != "v1" || len(fn.LLM.AllowedTools) != 3 {
		t.Fatalf("unexpected llm spec: %#v", fn.LLM)
	}

	ac := ont.ObjectTypes["Aircraft"]
	if ac == nil || ac.Properties["engineEgt"].Type.Base != spec.TTimeSeries {
		t.Fatalf("expected Aircraft.engineEgt timeseries property, got %#v", ac)
	}
	if !ac.HasMaterializedTable() {
		t.Fatalf("Aircraft should be materialized")
	}

	cr := ont.ObjectTypes["CarrierRate"]
	if cr == nil || !cr.IsVirtualTable() || cr.HasMaterializedTable() {
		t.Fatalf("CarrierRate should be virtual table, got %#v", cr)
	}

	stmts, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	joined := ""
	for _, st := range stmts {
		joined += st + "\n"
	}
	if !containsSub(joined, `"engine_egt" JSONB`) {
		t.Fatalf("expected engine_egt JSONB column in DDL:\n%s", joined)
	}
	if containsSub(joined, `carrier_rate`) {
		t.Fatalf("virtual table CarrierRate must not generate physical obj.* DDL:\n%s", joined)
	}
}

func TestCompileAILogicRejectsWriteToolsAndInvalidVirtualConnector(t *testing.T) {
	files := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: bad_ai
  displayName: Bad AI
  connectors:
    events_kafka:
      kind: kafka
      topic: events
`,
		"object-types/event.yaml": `
objectType:
  apiName: Event
  displayName: Event
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    badTs:
      type: string
      timeseries:
        connector: missing_conn
  datasource:
    connector: events_kafka
    mode: VIRTUAL
    table: events
`,
		"function-types/mutating.yaml": `
functionType:
  apiName: badLogic
  kind: llm
  output: string
  llm:
    prompt:
      template: "Modify objects"
    allowedTools:
      - objects_get
      - action_apply
`,
	}

	_, diags := spec.Compile(loadFilesYAML(t, files))
	wantCodes := map[string]bool{"FT007": false, "OT028": false, "OT029": false}
	for _, d := range diags {
		if _, ok := wantCodes[d.Code]; ok {
			wantCodes[d.Code] = true
		}
	}
	for code, seen := range wantCodes {
		if !seen {
			t.Errorf("expected diagnostic %s, got: %v", code, diags)
		}
	}
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
