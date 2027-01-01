package mcp

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestMCPComplexActionParamsAndFederatedKineticTools(t *testing.T) {
	compile := func(files map[string]string, up map[string]*spec.CompiledOntology) *spec.CompiledOntology {
		fsys := fstest.MapFS{}
		for k, v := range files {
			fsys[k] = &fstest.MapFile{Data: []byte(v)}
		}
		loaded, ld := spec.LoadFS(fsys, ".")
		ont, cd := spec.CompileWithOptions(loaded, spec.CompileOptions{Upstream: up})
		all := append(ld, cd...)
		if all.HasErrors(false) {
			t.Fatalf("compile failed: %s", all)
		}
		ont.Version = 1
		return ont
	}

	provider := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    actionTypes: [escalateOrder]
    functionTypes: [calcRisk]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      priority: string
      amount: double
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    description: Escalate ERP order
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
    ai: { exposeToAgents: true, requireHumanConfirmation: false }
`,
		"functions.yaml": `functionTypes:
  - apiName: calcRisk
    description: Compute order risk
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: double }
    expression: "order.amount * 0.1"
    ai: { exposeToAgents: true }
`,
	}, nil)

	consumer := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_ops
  imports:
    - alias: core
      ontology: core_erp
      minVersion: 1
`,
		"objects.yaml": `objectTypes:
  - apiName: Site
    primaryKey: siteId
    titleProperty: name
    properties:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: geopoint
      boundary: geoshape
      address:
        type: struct
        fields:
          city: { type: string, required: true }
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
`,
		"actions.yaml": `actionTypes:
  - apiName: registerSite
    description: Register field site
    parameters:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: { type: geopoint, required: true }
      boundary: { type: geoshape }
      address:
        type: struct
        required: true
        fields:
          city: { type: string, required: true }
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
    rules:
      - createObject:
          objectType: Site
          set:
            siteId: "{{siteId}}"
            name: "{{name}}"
            coords: "{{coords}}"
            boundary: "{{boundary}}"
            address: "{{address}}"
            checkpoints: "{{checkpoints}}"
    ai: { exposeToAgents: true, requireHumanConfirmation: false }
`,
	}, map[string]*spec.CompiledOntology{"core_erp": provider})

	fb := &fakeBackend{}
	backendSrv := httptest.NewServer(fb.handler())
	defer backendSrv.Close()

	s := &Server{
		Ontologies:     fixedOnt{consumer},
		Backend:        &Backend{QueryURL: backendSrv.URL, ActionURL: backendSrv.URL, Ontology: "field_ops"},
		Auth:           auth.HeaderAuthenticator{},
		AllowedOrigins: []string{"https://app.example.com"},
		ConfirmSecret:  []byte("0123456789abcdef0123456789abcdef"),
		Now:            func() time.Time { return time.Date(2026, 11, 25, 7, 0, 0, 0, time.UTC) },
	}
	h := &harness{
		t:       t,
		srv:     httptest.NewServer(s.Routes()),
		backend: fb,
		now:     time.Date(2026, 11, 25, 7, 0, 0, 0, time.UTC),
	}
	defer h.srv.Close()

	// 1. Verify tools/list exposes encoded federated action/function tools and full nested struct/spatial schemas.
	listResp := h.send("tools/list", nil, nil)
	if listResp.Status != 200 || listResp.Error != nil {
		t.Fatalf("tools/list failed: status=%d err=%+v", listResp.Status, listResp.Error)
	}
	rawTools, _ := listResp.Result["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, rt := range rawTools {
		tm, _ := rt.(map[string]any)
		if n, ok := tm["name"].(string); ok {
			byName[n] = tm
		}
	}

	if byName["action_core__escalateOrder"] == nil {
		t.Fatalf("expected action_core__escalateOrder tool in MCP list; got keys=%v", mapKeys(byName))
	}
	if byName["function_core__calcRisk"] == nil {
		t.Fatalf("expected function_core__calcRisk tool in MCP list; got keys=%v", mapKeys(byName))
	}
	regTool := byName["action_registerSite"]
	if regTool == nil {
		t.Fatalf("expected action_registerSite tool in MCP list")
	}
	regSchema, _ := regTool["inputSchema"].(map[string]any)
	props, _ := regSchema["properties"].(map[string]any)
	coordsProp, _ := props["coords"].(map[string]any)
	coordsProps, _ := coordsProp["properties"].(map[string]any)
	if coordsProps["lat"] == nil || coordsProps["lon"] == nil {
		t.Fatalf("expected geopoint lat/lon schema on coords: %+v", coordsProp)
	}
	addrProp, _ := props["address"].(map[string]any)
	addrProps, _ := addrProp["properties"].(map[string]any)
	if addrProps["city"] == nil {
		t.Fatalf("expected nested struct field city on address: %+v", addrProp)
	}
	cpProp, _ := props["checkpoints"].(map[string]any)
	cpItems, _ := cpProp["items"].(map[string]any)
	cpItemProps, _ := cpItems["properties"].(map[string]any)
	if cpItemProps["label"] == nil || cpItemProps["point"] == nil {
		t.Fatalf("expected array<struct> item schema on checkpoints: %+v", cpProp)
	}

	// 2. Call federated action via MCP and confirm routing to /actions/core.escalateOrder/apply.
	actOut := h.tool("action_core__escalateOrder", map[string]any{"order": "ORD-1", "priority": "P0"}, nil)
	if actOut.Status != 200 || actOut.Error != nil {
		t.Fatalf("federated action call failed: %+v", actOut)
	}
	foundActionRoute := false
	for _, c := range fb.calls {
		if strings.Contains(c.Path, "/actions/core.escalateOrder/apply") {
			foundActionRoute = true
			break
		}
	}
	if !foundActionRoute {
		t.Fatalf("expected federated MCP tool call to route to /actions/core.escalateOrder/apply; calls=%+v", fb.calls)
	}

	// 3. Call federated function via MCP and confirm routing to /functions/core.calcRisk/execute.
	fnOut := h.tool("function_core__calcRisk", map[string]any{"order": "ORD-1"}, nil)
	if fnOut.Status != 200 || fnOut.Error != nil {
		t.Fatalf("federated function call failed: %+v", fnOut)
	}
	foundFnRoute := false
	for _, c := range fb.calls {
		if strings.Contains(c.Path, "/functions/core.calcRisk/execute") {
			foundFnRoute = true
			break
		}
	}
	if !foundFnRoute {
		t.Fatalf("expected federated MCP tool call to route to /functions/core.calcRisk/execute; calls=%+v", fb.calls)
	}
}

func mapKeys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
