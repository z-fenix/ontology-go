package spec

import "testing"

func TestCompileCodeRulesUUIDAndI18n(t *testing.T) {
	ont, diags := compileMap(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: acme_ops
  displayName: Acme Operations
  description: Operations ontology
  i18n:
    zh-CN:
      displayName: 工业运维本体
      description: 企业级运维业务本体
    en-US:
      displayName: Acme Operations
      description: Enterprise operations ontology
`,
		"code-rules.yaml": `
codeRules:
  - apiName: ticketCode
    displayName: Ticket Number
    i18n:
      zh-CN:
        displayName: 服务工单编号
        description: 按月重置的服务工单流水号
      en-US:
        displayName: Service Ticket Code
        description: Monthly-reset sequential ticket number
    resetPolicy: MONTHLY
    timezone: Asia/Shanghai
    scopeFields: [region]
    segments:
      - kind: const
        value: "TK-"
      - kind: field
        field: region
        upper: true
        default: "HQ"
      - kind: const
        value: "-"
      - kind: date
        format: YYYYMM
      - kind: const
        value: "-"
      - kind: seq
        width: 4
`,
		"ticket.yaml": `
objectType:
  apiName: ServiceTicket
  displayName: Service Ticket
  i18n:
    zh-CN:
      displayName: 服务工单
      description: 支持 UUIDv7 技术主键与业务编码双轨制的工单实体
    en-US:
      displayName: Service Ticket
  primaryKey: id
  primaryKeyStrategy:
    strategy: uuidv7
  titleProperty: ticketNo
  properties:
    id:
      type: uuid
      required: true
      displayName: Technical ID
      i18n:
        zh-CN: { displayName: 技术主键 }
        en-US: { displayName: Technical ID }
    ticketNo:
      type: string
      required: true
      unique: true
      codeRule: ticketCode
      i18n:
        zh-CN: { displayName: 工单编号 }
        en-US: { displayName: Ticket Number }
    region:
      type: string
      required: true
    status:
      type: string
      required: true
      constraints:
        enum: [OPEN, CLOSED]
        enumLabels:
          OPEN:
            zh-CN: 处理中
            en-US: Open
          CLOSED:
            zh-CN: 已关闭
            en-US: Closed
`,
		"actions.yaml": `
actionType:
  apiName: createTicket
  displayName: Create Ticket
  i18n:
    zh-CN: { displayName: 新建服务工单 }
    en-US: { displayName: Create Service Ticket }
  parameters:
    region:
      type: string
      required: true
      i18n:
        zh-CN: { displayName: 所属区域 }
        en-US: { displayName: Region }
  rules:
    - createObject:
        objectType: ServiceTicket
        set:
          region: "{{region}}"
          status: OPEN
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	if ont.I18n["zh-CN"].DisplayName != "工业运维本体" {
		t.Fatalf("missing ontology zh-CN i18n: %+v", ont.I18n)
	}
	cr := ont.CodeRules["ticketCode"]
	if cr == nil || cr.ResetPolicy != "MONTHLY" || len(cr.Segments) != 6 {
		t.Fatalf("unexpected codeRule: %+v", cr)
	}
	ot := ont.ObjectTypes["ServiceTicket"]
	if ot == nil || ot.PrimaryKeyStrategy == nil || ot.PrimaryKeyStrategy.Strategy != PKUUIDv7 {
		t.Fatalf("unexpected objectType strategy: %+v", ot)
	}
	if ot.Properties["id"].Type.Base != TUUID {
		t.Fatalf("expected uuid PK, got %s", ot.Properties["id"].Type)
	}
	if ot.Properties["ticketNo"].CodeRule != "ticketCode" || !ot.Properties["ticketNo"].Unique {
		t.Fatalf("unexpected ticketNo prop: %+v", ot.Properties["ticketNo"])
	}
	if ot.Properties["status"].Constraints.EnumLabels["OPEN"]["zh-CN"] != "处理中" {
		t.Fatalf("unexpected enumLabels: %+v", ot.Properties["status"].Constraints.EnumLabels)
	}
	at := ont.ActionTypes["createTicket"]
	if at == nil || at.I18n["zh-CN"].DisplayName != "新建服务工单" {
		t.Fatalf("unexpected action i18n: %+v", at)
	}
}

func TestCompileCodeRuleAndPKStrategyDiagnostics(t *testing.T) {
	_, diags := compileMap(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: bad_ops
  displayName: Bad Ops
`,
		"bad.yaml": `
objectType:
  apiName: BadEntity
  displayName: Bad Entity
  primaryKey: id
  primaryKeyStrategy:
    strategy: codeRule
    codeRule: missingRule
  titleProperty: id
  properties:
    id:
      type: integer
      required: true
    code:
      type: long
      codeRule: alsoMissing
`,
	})
	hasCode := func(code string) bool {
		for _, d := range diags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	if !hasCode("CR002") {
		t.Fatalf("expected CR002 diagnostic, got: %v", diags)
	}
}
