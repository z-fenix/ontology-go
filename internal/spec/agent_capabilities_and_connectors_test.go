package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestAgentKnowledgeSourcesDelegationDAGAndFallbacks(t *testing.T) {
	validFS := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`
ontology:
  apiName: aip_orch
  displayName: AIP Orchestration Demo
  connectors:
    ch_analytics:
      kind: clickhouse
      database: telemetry
      dsnRef: env://ONTO_SOURCE_CH_DSN
    erp_mssql:
      kind: mssql
      dsnRef: vault://erp/mssql
    lake_out:
      kind: s3_parquet
      bucket: analytics-bucket
      prefix: writeback/work-orders
      dsnRef: vault://lake/s3
    partner_api:
      kind: rest
      baseUrl: https://partner.example.com/api
      oauth2:
        tokenUrl: https://partner.example.com/oauth/token
        clientId: onto-client
        clientSecretRef: vault://partner/oauth-secret
        scope: orders:write orders:read
      pagination:
        mode: cursor
        cursorParam: cursor
        cursorPath: meta.nextCursor
        pageSizeParam: limit
        pageSize: 100
        maxPages: 50
`)},
		"object-types/work-order.yaml": &fstest.MapFile{Data: []byte(`
objectType:
  apiName: WorkOrder
  displayName: Work Order
  primaryKey: id
  titleProperty: id
  datasource:
    connector: ch_analytics
    table: work_orders
  properties:
    id:
      type: string
      required: true
    status:
      type: string
    customerPhone:
      type: string
      sensitivity: CONFIDENTIAL
`)},
		"writeback-sinks.yaml": &fstest.MapFile{Data: []byte(`
writebackSinks:
  - apiName: syncToErpMssql
    objectType: WorkOrder
    connector: erp_mssql
    targetTable: dbo.work_orders
    operations: [CREATE, MODIFY, DELETE]
  - apiName: exportToParquet
    objectType: WorkOrder
    connector: lake_out
    prefix: writeback/work_orders
    operations: [CREATE, MODIFY]
  - apiName: pushToPartnerRest
    objectType: WorkOrder
    connector: partner_api
    endpoint: /v1/work-orders/sync
    method: POST
    operations: [CREATE, MODIFY]
`)},
		"agent-types.yaml": &fstest.MapFile{Data: []byte(`
agentTypes:
  - apiName: opsCoordinator
    displayName: Ops Coordinator
    systemPrompt: Coordinate triage and delegate audits.
    permissionMode: default
    model:
      provider: anthropic
      name: claude-sonnet-5-5
      fallbacks:
        - provider: openai
          name: gpt-4o-mini
    capabilities:
      objectTypes: [WorkOrder]
      knowledgeSources:
        - mediaSet: sop_manuals
          topK: 6
          minScore: 0.35
          mode: hybrid
      subAgents:
        - complianceAuditor
      allowReadTools: true
  - apiName: complianceAuditor
    displayName: Compliance Auditor
    systemPrompt: Read-only compliance verification.
    permissionMode: plan
    capabilities:
      objectTypes: [WorkOrder]
      knowledgeSources:
        - mediaSet: sop_manuals
          topK: 4
      allowReadTools: true
`)},
	}

	files, loadDiags := spec.LoadFS(validFS, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", loadDiags)
	}
	sc, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if diags := sc.Check(files); diags.HasErrors(false) {
		t.Fatalf("unexpected schema errors: %v", diags)
	}
	compiled, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	ag := compiled.AgentTypes["opsCoordinator"]
	if ag == nil || len(ag.Capabilities.KnowledgeSources) != 1 || ag.Capabilities.KnowledgeSources[0].MediaSet != "sop_manuals" {
		t.Fatalf("expected knowledgeSources parsed, got %+v", ag)
	}
	if len(ag.Capabilities.SubAgents) != 1 || ag.Capabilities.SubAgents[0] != "complianceAuditor" {
		t.Fatalf("expected subAgents parsed, got %+v", ag.Capabilities.SubAgents)
	}
	if ag.Model == nil || len(ag.Model.Fallbacks) != 1 || ag.Model.Fallbacks[0].Provider != "openai" {
		t.Fatalf("expected model fallbacks parsed, got %+v", ag.Model)
	}
	if len(compiled.WritebackSinks) != 3 {
		t.Fatalf("expected 3 writeback sinks (mssql, s3_parquet, rest), got %d", len(compiled.WritebackSinks))
	}
	if compiled.Connectors["partner_api"].OAuth2 == nil || compiled.Connectors["partner_api"].Pagination == nil {
		t.Fatalf("expected partner_api oauth2 and pagination parsed")
	}
}

func TestAgentDelegationCycleAndInvalidKnowledgeSourcesRejectedAG005(t *testing.T) {
	badFS := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`
ontology:
  apiName: cycle_demo
`)},
		"agent-types.yaml": &fstest.MapFile{Data: []byte(`
agentTypes:
  - apiName: agentA
    systemPrompt: A
    model:
      provider: openai
      name: gpt-4o-mini
      fallbacks:
        - provider: replay
          name: mock
    capabilities:
      knowledgeSources:
        - mediaSet: ""
          topK: 30
          minScore: 1.5
      subAgents:
        - agentB
        - unknownChild
  - apiName: agentB
    systemPrompt: B
    capabilities:
      subAgents:
        - agentA
`)},
	}

	files, loadDiags := spec.LoadFS(badFS, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", loadDiags)
	}
	_, diags := spec.Compile(files)
	ag005Count := 0
	for _, d := range diags {
		if d.Code == "AG005" && d.Severity == spec.SevError {
			ag005Count++
		}
	}
	if ag005Count < 4 {
		t.Fatalf("expected >=4 AG005 errors (cycle, unknownChild, invalid knowledgeSource, replay fallback), got %d: %v", ag005Count, diags)
	}
}
