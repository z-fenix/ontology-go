package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func compileAndSchemaCheckFiles(t *testing.T, files []SourceFile) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{}
	for _, f := range files {
		fsys[f.Path] = &fstest.MapFile{Data: []byte(f.Content)}
	}
	loaded, ldiags := spec.LoadFS(fsys, "")
	if ldiags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %s", ldiags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := v.Check(loaded); sdiags.HasErrors(false) {
		t.Fatalf("JSON schema validation errors: %s", sdiags)
	}
	compiled, cdiags := spec.Compile(loaded)
	if cdiags.HasErrors(false) {
		t.Fatalf("spec.Compile errors: %s", cdiags)
	}
	return compiled
}

func TestHyperAutoASTLosslessMergePreservesGovernanceAndActions(t *testing.T) {
	baseFiles := []SourceFile{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: erp_auto
  displayName: ERP Auto
  connectors:
    erp_pg:
      kind: postgres
  cipherChannels:
    - apiName: piiChannel
      defaultMaskPattern: last4
`,
		},
		{
			Path: "object-types/sales-order.yaml",
			Content: `# Hand-authored SalesOrder governance
objectType:
  apiName: SalesOrder
  displayName: 销售订单
  description: 核心业务订单主数据
  i18n:
    zh-CN: { displayName: 销售订单 }
    en-US: { displayName: Sales Order }
  primaryKey: orderId
  titleProperty: orderCode
  stateMachine:
    property: status
    initial: DRAFT
    transitions:
      - from: DRAFT
        to: CONFIRMED
  restrictedView:
    rules:
      - expr: 'orderCode != ""'
  properties:
    orderId:
      type: long
      required: true
    orderCode:
      type: string
    status:
      type: string
      constraints:
        enum: [DRAFT, CONFIRMED]
    customerTaxId:
      type: string
      cipher:
        channel: piiChannel
        maskPattern: last4
    itemSummary:
      type: string
      derived:
        expr:
          op: concat
          args:
            - property: orderCode
            - literal: " (ERP)"
  datasource:
    connector: erp_pg
    table: erp.sales_orders
    columnMapping:
      orderId: order_id
      orderCode: order_code
      customerTaxId: customer_tax_id
`,
		},
		{
			Path: "action-types/confirm-order.yaml",
			Content: `actionType:
  apiName: confirmSalesOrder
  displayName: Confirm Order
  parameters:
    order: { type: objectRef<SalesOrder>, required: true }
  rules:
    - modifyObject:
        object: "{{order}}"
        set:
          status: '"CONFIRMED"'
`,
		},
	}

	baseCompiled := compileAndSchemaCheckFiles(t, baseFiles)

	// Discovery finds:
	// 1. Existing table erp.sales_orders with a new column "priority_level" and FK to erp.customers
	// 2. New table erp.customers with single PK customer_id
	rep := indexer.FinalizeDiscoveryReport("erp_pg", "postgres", []indexer.DiscoveredTable{
		{
			Table:             "erp.customers",
			Schema:            "erp",
			Name:              "customers",
			Comment:           "Master customer registry",
			PrimaryKeyColumns: []string{"customer_id"},
			Columns: []indexer.DiscoveredColumn{
				{Name: "customer_id", SourceType: "uuid", Nullable: false},
				{Name: "customer_name", SourceType: "varchar", Nullable: false},
				{Name: "updated_at", SourceType: "timestamptz", Nullable: false},
			},
		},
		{
			Table:             "erp.sales_orders",
			Schema:            "erp",
			Name:              "sales_orders",
			PrimaryKeyColumns: []string{"order_id"},
			Columns: []indexer.DiscoveredColumn{
				{Name: "order_id", SourceType: "bigint", Nullable: false},
				{Name: "order_code", SourceType: "varchar", Nullable: false},
				{Name: "status", SourceType: "varchar", Nullable: false},
				{Name: "customer_tax_id", SourceType: "varchar", Nullable: true},
				{Name: "customer_id", SourceType: "uuid", Nullable: true},
				{Name: "priority_level", SourceType: "integer", Nullable: true},
			},
			ForeignKeys: []indexer.DiscoveredForeignKey{
				{ConstraintName: "fk_order_customer", Column: "customer_id", ReferencedSchema: "erp", ReferencedTable: "erp.customers", ReferencedColumn: "customer_id"},
			},
		},
	}, 200, false)

	plans := []hyperAutoTablePlan{
		{
			Table:        rep.Tables[0],
			TargetOT:     "Customer",
			PKColumn:     "customer_id",
			PKProperty:   "customerId",
			TitleProp:    "customerName",
			TimestampCol: "updated_at",
		},
		{
			Table:      rep.Tables[1],
			ExistingOT: "SalesOrder",
			TargetOT:   "SalesOrder",
		},
	}

	res, err := mergeHyperAutoAST(baseFiles, baseCompiled, "erp_pg", plans, true)
	if err != nil {
		t.Fatalf("mergeHyperAutoAST failed: %v", err)
	}
	if len(res.AddedObjectTypes) != 1 || res.AddedObjectTypes[0] != "Customer" {
		t.Fatalf("expected AddedObjectTypes=[Customer], got %v", res.AddedObjectTypes)
	}
	if len(res.UpdatedObjectTypes) != 1 || res.UpdatedObjectTypes[0] != "SalesOrder" {
		t.Fatalf("expected UpdatedObjectTypes=[SalesOrder], got %v", res.UpdatedObjectTypes)
	}
	if len(res.AddedProperties) != 2 {
		t.Fatalf("expected 2 added properties (customerId, priorityLevel), got %+v", res.AddedProperties)
	}
	if len(res.AddedLinkTypes) != 1 {
		t.Fatalf("expected 1 added FK link, got %v", res.AddedLinkTypes)
	}

	// Must pass full JSON Schema (SCH001) + spec.Compile zero errors!
	mergedCompiled := compileAndSchemaCheckFiles(t, res.Files)

	// Verify 100% preservation of hand-authored SalesOrder governance, cipher, derived, i18n, and ActionType.
	so := mergedCompiled.ObjectTypes["SalesOrder"]
	if so == nil {
		t.Fatalf("SalesOrder missing after merge")
	}
	if so.DisplayName != "销售订单" {
		t.Fatalf("hand-authored displayName lost: got %q", so.DisplayName)
	}
	if so.StateMachine == nil || so.StateMachine.Initial != "DRAFT" {
		t.Fatalf("hand-authored stateMachine lost: %+v", so.StateMachine)
	}
	if so.RestrictedView == nil {
		t.Fatalf("hand-authored restrictedView lost")
	}
	if so.Properties["customerTaxId"] == nil || so.Properties["customerTaxId"].Cipher == nil || so.Properties["customerTaxId"].Cipher.Channel != "piiChannel" {
		t.Fatalf("hand-authored cipher config lost: %+v", so.Properties["customerTaxId"])
	}
	if so.Properties["itemSummary"] == nil || !so.Properties["itemSummary"].IsDerived() {
		t.Fatalf("hand-authored derived property lost")
	}
	if so.Properties["priorityLevel"] == nil || so.Properties["priorityLevel"].Type.Base != spec.TInteger {
		t.Fatalf("new integer property priorityLevel not added: %+v", so.Properties["priorityLevel"])
	}
	if so.Datasource.ColumnMapping["priorityLevel"] != "priority_level" {
		t.Fatalf("expected columnMapping priorityLevel -> priority_level, got %+v", so.Datasource.ColumnMapping)
	}
	if mergedCompiled.ActionTypes["confirmSalesOrder"] == nil {
		t.Fatalf("hand-authored ActionType lost")
	}

	// Verify untouched files remained byte-for-byte identical.
	for _, f := range res.Files {
		if f.Path == "action-types/confirm-order.yaml" && f.Content != baseFiles[2].Content {
			t.Fatalf("untouched action file was unexpectedly modified")
		}
		if f.Path == "object-types/sales-order.yaml" && !strings.Contains(f.Content, "# Hand-authored SalesOrder governance") {
			t.Fatalf("YAML comment in edited AST file was lost")
		}
	}

	// Verify generated FK LinkType compiles and points from SalesOrder.customerId -> Customer.customerId.
	lt := mergedCompiled.LinkTypes[res.AddedLinkTypes[0]]
	if lt == nil || lt.ForeignKey == nil || lt.ForeignKey.On != "SalesOrder" || lt.ForeignKey.Property != "customerId" || lt.To.ObjectType != "Customer" {
		t.Fatalf("unexpected generated LinkType: %+v", lt)
	}
}

type stubLabelPolisher struct {
	patches []CopilotFilePatch
}

func (s stubLabelPolisher) Generate(_ context.Context, _ CopilotGeneratorRequest) (*CopilotGeneratorResponse, error) {
	return &CopilotGeneratorResponse{
		ProviderMode: "replay",
		Provider:     "stub",
		Model:        "stub-1",
		Files:        s.patches,
	}, nil
}

func TestHyperAutoPolishLabelsStrictlyIgnoresStructuralEdits(t *testing.T) {
	svc := NewService(nil)
	// Malicious/hallucinated LLM attempts to change primaryKey, columnMapping, and property type alongside labels.
	svc.SetCopilotGenerator(stubLabelPolisher{
		patches: []CopilotFilePatch{
			{
				Path: "object-types/customer.yaml",
				Content: `objectType:
  apiName: Customer
  displayName: 客户档案
  description: ERP 客户主数据
  i18n:
    zh-CN: { displayName: 客户档案, description: ERP 客户主数据 }
    en-US: { displayName: Customer Master, description: ERP Customer Master }
  primaryKey: hackedKey
  properties:
    customerId:
      type: integer
      displayName: 客户唯一标识
      i18n:
        zh-CN: { displayName: 客户唯一标识 }
        en-US: { displayName: Customer ID }
  datasource:
    connector: hacked_conn
    table: hacked.table
`,
			},
		},
	})

	baseCustomer := `objectType:
  apiName: Customer
  displayName: Customer
  primaryKey: customerId
  titleProperty: customerId
  properties:
    customerId:
      type: uuid
      required: true
      displayName: Customer Id
  datasource:
    connector: erp_pg
    table: erp.customers
    columnMapping:
      customerId: customer_id
`
	mergeRes := &hyperAutoMergeResult{
		Files:            []SourceFile{{Path: "object-types/customer.yaml", Content: baseCustomer}},
		AddedObjectTypes: []string{"Customer"},
	}

	out, err := svc.polishHyperAutoLabelsOnly(context.Background(), "erp", "feat/hyper", "replay", CopilotGeneratorRequest{}, mergeRes)
	if err != nil {
		t.Fatalf("polishHyperAutoLabelsOnly: %v", err)
	}
	got := out[0].Content
	if !strings.Contains(got, "客户档案") || !strings.Contains(got, "Customer Master") || !strings.Contains(got, "客户唯一标识") {
		t.Fatalf("expected bilingual polished labels to be applied, got:\n%s", got)
	}
	if strings.Contains(got, "hackedKey") || strings.Contains(got, "hacked_conn") || strings.Contains(got, "type: integer") {
		t.Fatalf("label polisher must NEVER modify structural fields, got:\n%s", got)
	}
	if !strings.Contains(got, "primaryKey: customerId") || !strings.Contains(got, "type: uuid") || !strings.Contains(got, "customerId: customer_id") {
		t.Fatalf("original structural fields were damaged:\n%s", got)
	}
}

func TestHyperAutoHTTPHandlerForbidsMainBranchAndRoutesSlashBranch(t *testing.T) {
	svc := NewService(nil)
	h := NewHandler(svc, nil, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	routes := h.Routes()

	// 1. main branch must immediately return 403 HYPERAUTO_MAIN_FORBIDDEN.
	body, _ := json.Marshal(HyperAutoBootstrapRequest{Connector: "erp_pg"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/demo/branches/main/hyperauto/bootstrap", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for main branch, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "HYPERAUTO_MAIN_FORBIDDEN") {
		t.Fatalf("expected HYPERAUTO_MAIN_FORBIDDEN errorCode, got %s", rec.Body.String())
	}

	// 2. Verify branchSlashMiddleware recognizes /branches/feat/erp-auto/hyperauto/bootstrap cleanly.
	var capturedBranch string
	wrapped := branchSlashMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedBranch = branchParam(r)
		w.WriteHeader(http.StatusOK)
	}))
	sreq := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/demo/branches/feat/erp-auto/hyperauto/bootstrap", nil)
	srec := httptest.NewRecorder()
	wrapped.ServeHTTP(srec, sreq)
	if capturedBranch != "feat/erp-auto" {
		t.Fatalf("expected branchSlashMiddleware to extract 'feat/erp-auto', got %q", capturedBranch)
	}
}
