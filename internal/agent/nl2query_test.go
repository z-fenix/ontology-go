package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

type staticOntologySource struct{ ont *spec.CompiledOntology }

func (s staticOntologySource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type captureNL2Provider struct {
	lastSystem string
	reply      string
}

func (p *captureNL2Provider) Name() string         { return "openai" }
func (p *captureNL2Provider) DefaultModel() string { return "gpt-test" }
func (p *captureNL2Provider) IsCloud() bool        { return false }
func (p *captureNL2Provider) Stream(_ context.Context, req ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
	if len(req.SystemBlocks) > 0 {
		p.lastSystem = req.SystemBlocks[0].Text
	}
	return &ProviderResponse{
		Blocks: []ContentBlock{{Type: "text", Text: p.reply}},
	}, nil
}

func nl2TestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: mro
  displayName: Aviation MRO
  connectors:
    erp: { kind: postgres, dsnRef: env://ERP_DSN }
`)},
		"wo.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  displayName: Maintenance Work Order
  aliases: [工单, 维修单]
  aiHints: Tracks aircraft repair tasks and priorities.
  datasource: { connector: erp, table: work_orders }
  primaryKey: workOrderId
  titleProperty: summary
  authz:
    fgaType: work_order
  properties:
    workOrderId: { type: string, required: true }
    summary: { type: string, required: true }
    status:
      type: string
      aliases: [状态]
      constraints: { enum: [OPEN, IN_PROGRESS, CLOSED] }
    priority:
      type: string
      aliases: [优先级]
      constraints: { enum: [LOW, MEDIUM, HIGH, CRITICAL] }
    hoursEstimate:
      type: double
      aliases: [工时, 预计工时]
    estimatedCost:
      type: double
      sensitivity: CONFIDENTIAL
    secretMargin:
      type: double
      visibleToRelation: finance_viewer
`)},
		"classified.yaml": {Data: []byte(`
objectType:
  apiName: ClassifiedIntel
  displayName: Classified Intel
  markings: [COMPARTMENT:TOP_SECRET]
  datasource: { connector: erp, table: intel }
  primaryKey: id
  titleProperty: title
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	return ont
}

func TestNL2ObjectSetPermissionTrimmingAndGates(t *testing.T) {
	ont := nl2TestOntology(t)
	rt := NewRuntime(nil, staticOntologySource{ont: ont}, nil, RuntimeConfig{})
	staff := Caller{
		ID:        "bob",
		OrgID:     "default",
		Groups:    []string{"engineers"},
		Clearance: "INTERNAL",
		Markings:  nil,
	}

	// 1. Live mode without any configured LLM provider MUST fail closed with 503 LLM_PROVIDER_NOT_CONFIGURED.
	_, err := rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query: "open high priority work orders",
		Mode:  NL2QueryModeLive,
	})
	le, ok := err.(*LogicError)
	if !ok || le.Status != http.StatusServiceUnavailable || le.Code != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got %#v", err)
	}

	// 2. Live mode with valid provider trims hidden markings/CONFIDENTIAL/visibleToRelation out of prompt!
	prov := &captureNL2Provider{
		reply: `{"objectType":"WorkOrder","where":{"and":[{"eq":{"field":"status","value":"OPEN"}},{"gt":{"field":"hoursEstimate","value":10}}]},"explanation":"Open work orders over 10 hours"}`,
	}
	res, err := rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:                "open work orders over 10 hours",
		Mode:                 NL2QueryModeLive,
		Locale:               "en-US",
		LiveProviderOverride: prov,
	})
	if err != nil {
		t.Fatalf("live NL2ObjectSet valid failed: %v", err)
	}
	if strings.Contains(prov.lastSystem, "estimatedCost") ||
		strings.Contains(prov.lastSystem, "secretMargin") ||
		strings.Contains(prov.lastSystem, "ClassifiedIntel") {
		t.Fatalf("restricted metadata leaked into LLM prompt: %s", prov.lastSystem)
	}
	if res.ObjectType != "WorkOrder" || len(res.Chips) != 2 {
		t.Fatalf("unexpected live NL2QueryResult: %+v", res)
	}

	// 3. If LLM hallucinates a CONFIDENTIAL or visibleToRelation field -> strictly reject with 403 FIELD_NOT_PERMITTED!
	provLeak := &captureNL2Provider{
		reply: `{"objectType":"WorkOrder","where":{"gt":{"field":"estimatedCost","value":5000}},"explanation":"High cost"}`,
	}
	_, err = rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:                "high cost work orders",
		Mode:                 NL2QueryModeLive,
		LiveProviderOverride: provLeak,
	})
	le, ok = err.(*LogicError)
	if !ok || le.Status != http.StatusForbidden || le.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for estimatedCost, got %#v", err)
	}

	// 4. Deterministic mode translates Chinese aliases, enum, and numeric threshold cleanly.
	detRes, err := rt.NL2ObjectSet(context.Background(), staff, NL2QueryRequest{
		Query:  "查询状态 OPEN 且工时大于 12 的工单按优先级分组统计",
		Mode:   NL2QueryModeDeterministic,
		Locale: "zh-CN",
	})
	if err != nil {
		t.Fatalf("deterministic NL2ObjectSet failed: %v", err)
	}
	if detRes.ObjectType != "WorkOrder" || detRes.Where == nil || len(detRes.Chips) < 2 || detRes.Aggregate == nil {
		t.Fatalf("unexpected deterministic result: %+v", detRes)
	}

	// 5. HTTP endpoint wiring check via Handler.Routes().
	h := &Handler{Runtime: rt}
	body, _ := json.Marshal(map[string]any{
		"query": "status=OPEN and hoursEstimate > 5",
		"mode":  "deterministic",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/nl2query", bytes.NewReader(body))
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Groups", "engineers")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"WorkOrder"`) {
		t.Fatalf("HTTP /api/v1/agent/nl2query failed: %d %s", rec.Code, rec.Body.String())
	}
}
