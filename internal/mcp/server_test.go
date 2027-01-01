package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"

	_ "github.com/acme/ontology/internal/expr"
)

func loadOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("example: %v", d.Codes())
	}
	ont.Version = 3
	return ont
}

type fixedOnt struct{ o *spec.CompiledOntology }

func (f fixedOnt) Active(context.Context) (*spec.CompiledOntology, error) { return f.o, nil }

type call struct {
	Method, Path, Actor, Idem, Scenario string
	Body                                map[string]any
}

// fakeBackend stands in for query-service and action-service.
type fakeBackend struct {
	mu        sync.Mutex
	calls     []call
	failValid bool
}

func (f *fakeBackend) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.calls = append(f.calls, call{r.Method, r.URL.Path, r.Header.Get("X-Actor"), r.Header.Get("Idempotency-Key"), r.Header.Get("X-Onto-Scenario"), body})
		failValid := f.failValid
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/validate") && failValid:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"errorCode":"SUBMISSION_CRITERIA_FAILED","message":"只有 OPEN 状态的工单可以指派"}`))
		case strings.HasSuffix(r.URL.Path, "/validate"):
			_, _ = w.Write([]byte(`{"status":"VALID"}`))
		case strings.HasSuffix(r.URL.Path, "/apply") && r.Header.Get("X-Onto-Scenario") != "":
			_, _ = w.Write([]byte(`{"status":"SCENARIO_RECORDED","scenarioId":"` + r.Header.Get("X-Onto-Scenario") + `","actionRid":"ri.action-run.scn-1"}`))
		case strings.HasSuffix(r.URL.Path, "/apply"):
			_, _ = w.Write([]byte(`{"status":"COMMITTED","actionRid":"ri.action-run.1"}`))
		case strings.HasSuffix(r.URL.Path, "/objects/context"):
			_, _ = w.Write([]byte(`{"nodes":[{"type":"WorkOrder","pk":"WO-1","rid":"ri.wo.WO-1","version":1,"hop":0,"properties":{"status":"OPEN"}}],"edges":[],"citations":[{"rid":"ri.wo.WO-1","type":"WorkOrder","pk":"WO-1","hop":0}],"markdown":"# Ontology Context\n## WorkOrder WO-1 [ri.wo.WO-1]","usedTokens":18,"maxTokens":4000,"truncated":false,"ontologyVersion":3}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/scenarios"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"scenarioId":"ri.scenario.1","ontology":"mro","baseOntologyVersion":3,"name":"Night Plan","status":"OPEN","createdBy":"alice"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/scenarios"):
			_, _ = w.Write([]byte(`{"data":[{"scenarioId":"ri.scenario.1","ontology":"mro","baseOntologyVersion":3,"name":"Night Plan","status":"OPEN","createdBy":"alice"}]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/scenarios/ri.scenario.1"):
			_, _ = w.Write([]byte(`{"scenarioId":"ri.scenario.1","name":"Night Plan","status":"OPEN","steps":[{"seq":1,"actionType":"assignWorkOrder","parameters":{"workOrder":"WO-1","technician":"T-1"}},{"seq":2,"actionType":"assignWorkOrder","parameters":{"workOrder":"WO-2","technician":"T-2"}}],"summary":{"created":[],"modified":[{"type":"WorkOrder","pk":"WO-1"},{"type":"WorkOrder","pk":"WO-2"}],"deleted":[],"links":[]},"pendingEffects":[{"name":"mroWriteback","method":"POST","url":"http://mro.internal/assign"}]}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/ri.scenario.1/propose"):
			_, _ = w.Write([]byte(`{"scenarioId":"ri.scenario.1","name":"Night Plan","status":"PENDING_APPROVAL"}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/ri.scenario.1/commit"):
			_, _ = w.Write([]byte(`{"scenario":{"scenarioId":"ri.scenario.1","status":"COMMITTED"},"commit":{"status":"COMMITTED","actionRid":"ri.action-run.commit-1"}}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/ri.scenario.1/upgrade"):
			_, _ = w.Write([]byte(`{"scenarioId":"ri.scenario.1","baseOntologyVersion":3,"status":"OPEN"}`))
		case strings.HasSuffix(r.URL.Path, "/scenarios/ri.scenario.1/discard"):
			_, _ = w.Write([]byte(`{"scenarioId":"ri.scenario.1","status":"DISCARDED"}`))
		case strings.Contains(r.URL.Path, "/objects/WorkOrder/WO-404"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errorCode":"OBJECT_NOT_FOUND","message":"object WorkOrder/WO-404 not found"}`))
		case strings.HasSuffix(r.URL.Path, "/objectSets"):
			_, _ = w.Write([]byte(`{"objectSetId":"os-123","resultKind":"objectType","objectType":"WorkOrder","expiresAt":"2026-11-26T07:00:00Z"}`))
		case strings.HasSuffix(r.URL.Path, "/objectSets/search"):
			_, _ = w.Write([]byte(`{"data":[{"type":"WorkOrder","pk":"WO-1","properties":{"status":"OPEN"}}],"ontologyVersion":3}`))
		case strings.HasSuffix(r.URL.Path, "/objectSets/aggregate"), strings.HasSuffix(r.URL.Path, "/interfaces/StatusTracked/aggregate"):
			_, _ = w.Write([]byte(`{"groups":[{"group":{"status":"OPEN"},"metrics":{"count":2}}],"truncated":false,"ontologyVersion":3}`))
		case strings.HasSuffix(r.URL.Path, "/functions/estimateFleetCost/execute"):
			_, _ = w.Write([]byte(`{"function":"estimateFleetCost","output":{"totalUsd":4200.5,"count":2},"ontologyVersion":3}`))
		default:
			_, _ = w.Write([]byte(`{"type":"WorkOrder","pk":"WO-1","properties":{"status":"OPEN","estimatedCost":null},"__redacted":["estimatedCost"]}`))
		}
	})
}

func (f *fakeBackend) applies() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if strings.HasSuffix(c.Path, "/apply") {
			out = append(out, c)
		}
	}
	return out
}

type harness struct {
	t       *testing.T
	srv     *httptest.Server
	backend *fakeBackend
	now     time.Time
	id      int
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, backend: &fakeBackend{}, now: time.Date(2026, 11, 25, 7, 0, 0, 0, time.UTC)}
	be := httptest.NewServer(h.backend.handler())
	t.Cleanup(be.Close)
	s := &Server{
		Ontologies:     fixedOnt{loadOntology(t)},
		Backend:        &Backend{QueryURL: be.URL, ActionURL: be.URL, Ontology: "mro"},
		Auth:           auth.HeaderAuthenticator{},
		AllowedOrigins: []string{"https://app.example.com"},
		ConfirmSecret:  []byte("0123456789abcdef0123456789abcdef"),
		Now:            func() time.Time { return h.now },
	}
	h.srv = httptest.NewServer(s.Routes())
	t.Cleanup(h.srv.Close)
	return h
}

type rpcOut struct {
	Status int
	Result map[string]any
	Error  *rpcError
}

// send posts a JSON-RPC request with correct headers unless overridden in hdr ("" deletes).
func (h *harness) send(method string, params map[string]any, hdr map[string]string) rpcOut {
	h.t.Helper()
	h.id++
	if params == nil {
		params = map[string]any{}
	}
	if _, ok := params["_meta"]; !ok {
		params["_meta"] = map[string]any{MetaProtocolVersion: ProtocolVersion, MetaClientInfo: map[string]any{"name": "test", "version": "1"},
			MetaClientCapabilities: map[string]any{"elicitation": map[string]any{}}}
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": h.id, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/mcp", bytes.NewReader(body))
	headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": method, "X-Actor": "alice"}
	if n, ok := params["name"].(string); ok {
		headers["Mcp-Name"] = n
	}
	for k, v := range hdr {
		headers[k] = v
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Result map[string]any `json:"result"`
		Error  *rpcError      `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return rpcOut{Status: resp.StatusCode, Result: out.Result, Error: out.Error}
}

func (h *harness) tool(name string, args map[string]any, extra map[string]any) rpcOut {
	p := map[string]any{"name": name, "arguments": args}
	for k, v := range extra {
		p[k] = v
	}
	return h.send("tools/call", p, nil)
}

func TestDiscover(t *testing.T) {
	h := newHarness(t)
	out := h.send("server/discover", nil, map[string]string{"X-Actor": ""}) // no auth needed
	if out.Status != 200 || out.Error != nil {
		t.Fatalf("discover = %+v", out)
	}
	v := out.Result["supportedVersions"].([]any)
	if len(v) != len(SupportedProtocolVersions) || v[0] != ProtocolVersion {
		t.Errorf("supportedVersions = %v", v)
	}
	caps := out.Result["capabilities"].(map[string]any)
	if caps["prompts"] == nil {
		t.Error("prompts capability missing")
	}
	if out.Result["_meta"].(map[string]any)[MetaServerInfo] == nil {
		t.Error("serverInfo missing")
	}
}

func TestTransportValidation(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name   string
		method string
		params map[string]any
		hdr    map[string]string
		status int
		code   int
	}{
		{"missing version header", "tools/list", nil, map[string]string{"MCP-Protocol-Version": ""}, 400, CodeHeaderMismatch},
		{"header/body mismatch", "tools/list", map[string]any{"_meta": map[string]any{MetaProtocolVersion: "2025-11-25"}}, nil, 400, CodeHeaderMismatch},
		{"unsupported version", "tools/list", map[string]any{"_meta": map[string]any{MetaProtocolVersion: "2023-01-01"}},
			map[string]string{"MCP-Protocol-Version": "2023-01-01"}, 400, CodeUnsupportedProtocolVersion},
		{"method header mismatch", "tools/list", nil, map[string]string{"Mcp-Method": "tools/call"}, 400, CodeHeaderMismatch},
		{"name header mismatch", "tools/call", map[string]any{"name": ToolDescribe}, map[string]string{"Mcp-Name": "objects_get"}, 400, CodeHeaderMismatch},
		{"unknown method", "unknown/method", nil, nil, 404, CodeMethodNotFound},
		{"not authenticated", "tools/list", nil, map[string]string{"X-Actor": ""}, 401, CodeInvalidRequest},
		{"bad origin", "tools/list", nil, map[string]string{"Origin": "https://evil.example"}, 403, CodeInvalidRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := h.send(c.method, c.params, c.hdr)
			if out.Status != c.status || out.Error == nil || out.Error.Code != c.code {
				t.Fatalf("got %d %+v, want %d code %d", out.Status, out.Error, c.status, c.code)
			}
		})
	}
	if out := h.send("tools/list", nil, map[string]string{"Origin": "https://app.example.com"}); out.Status != 200 {
		t.Errorf("allowed origin: %d", out.Status)
	}
	enc := "=?base64?" + base64.StdEncoding.EncodeToString([]byte(ToolDescribe)) + "?="
	if out := h.send("tools/call", map[string]any{"name": ToolDescribe}, map[string]string{"Mcp-Name": enc}); out.Status != 200 || out.Error != nil {
		t.Errorf("base64 Mcp-Name: %+v", out)
	}
	resp, _ := http.Get(h.srv.URL + "/mcp")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /mcp = %d, want 405", resp.StatusCode)
	}
}

func TestToolsListIsGeneratedAndDeterministic(t *testing.T) {
	h := newHarness(t)
	out := h.send("tools/list", nil, nil)
	tools := out.Result["tools"].([]any)
	var names []string
	for _, x := range tools {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	want := "ontology_describe,objects_get,get_object_provenance,multi_hybrid_search,objects_links,objects_search,objects_aggregate,objects_context,object_sets_create,object_sets_search,object_sets_aggregate,timeseries_formula,batch_timeseries_points,suggest_objects,timeseries_rollup,timeseries_correlate,timeseries_events_overlay,process_flow_analyze,graph_analytics,graph_motifs,media_reference_meta,workshop_saved_views_list,scheduled_actions_list,scheduled_actions_cancel,entity_duplicates_scan,entity_duplicate_candidates,entity_duplicate_dismiss,entity_merge_preview,interfaces_search,interfaces_aggregate,function_triageWorkOrderLogic,scenario_create,scenario_list,scenario_apply_action,scenario_diff,scenario_propose,scenario_upgrade,scenario_discard,scenario_compose,scenario_sweep,scenario_sweep_materialize,action_validate,action_assignWorkOrder,action_rescheduleWorkOrder"
	if strings.Join(names, ",") != want {
		t.Fatalf("tools = %v (groundAircraft is not exposed to agents)", names)
	}
	assign := tools[slices.Index(names, "action_assignWorkOrder")].(map[string]any)
	schema := assign["inputSchema"].(map[string]any)
	req := schema["required"].([]any)
	if len(req) != 2 || schema["additionalProperties"] != false {
		t.Errorf("assign schema = %v", schema)
	}
	if !strings.Contains(assign["description"].(string), "human must confirm") {
		t.Errorf("description should mention confirmation: %s", assign["description"])
	}
	if ann := assign["annotations"].(map[string]any); ann["readOnlyHint"] != false {
		t.Errorf("annotations = %v", ann)
	}
	again := h.send("tools/list", nil, nil)
	a, _ := json.Marshal(out.Result["tools"])
	b, _ := json.Marshal(again.Result["tools"])
	if string(a) != string(b) {
		t.Error("tools/list must be deterministic")
	}
}

func TestReadTools(t *testing.T) {
	h := newHarness(t)
	out := h.tool(ToolDescribe, map[string]any{"objectType": "WorkOrder"}, nil)
	sc := out.Result["structuredContent"].(map[string]any)
	if len(sc["objectTypes"].([]any)) != 1 || out.Result["isError"] != false {
		t.Fatalf("describe = %+v", out.Result)
	}
	text := out.Result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "→ aircraft: Aircraft (one)") || !strings.Contains(text, "[OPEN IN_PROGRESS DONE CANCELLED]") {
		t.Errorf("describe text:\n%s", text)
	}

	out = h.tool(ToolGet, map[string]any{"objectType": "WorkOrder", "pk": "WO-1"}, nil)
	if out.Result["isError"] != false || out.Result["structuredContent"].(map[string]any)["__redacted"] == nil {
		t.Errorf("get = %+v", out.Result)
	}
	out = h.tool(ToolGet, map[string]any{"objectType": "WorkOrder", "pk": "WO-404"}, nil)
	if out.Result["isError"] != true || !strings.Contains(out.Result["content"].([]any)[0].(map[string]any)["text"].(string), "OBJECT_NOT_FOUND") {
		t.Errorf("missing object must be a tool error: %+v", out.Result)
	}
	if out := h.tool(ToolGet, map[string]any{"objectType": "Nope", "pk": "x"}, nil); out.Error == nil || out.Error.Code != CodeInvalidParams {
		t.Errorf("unknown type: %+v", out)
	}

	h.tool(ToolSearch, map[string]any{"objectType": "WorkOrder", "pageSize": 500,
		"where": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}}}, nil)
	last := h.backend.calls[len(h.backend.calls)-1]
	if !strings.HasSuffix(last.Path, "/objects/WorkOrder/search") || last.Actor != "alice" {
		t.Errorf("search call = %+v", last)
	}
	if last.Body["pageSize"] != float64(100) || last.Body["objectType"] != nil || last.Body["where"] == nil {
		t.Errorf("search body = %v (pageSize capped, objectType stripped)", last.Body)
	}

	// interfaces_aggregate & object_sets_* tools
	ifAgg := h.tool(ToolInterfaceAggregate, map[string]any{"interfaceType": "StatusTracked",
		"groupBy": []any{"status"}, "metrics": []any{map[string]any{"op": "count"}}}, nil)
	if ifAgg.Result["isError"] != false {
		t.Fatalf("interfaces_aggregate = %+v", ifAgg)
	}
	last = h.backend.calls[len(h.backend.calls)-1]
	if !strings.HasSuffix(last.Path, "/interfaces/StatusTracked/aggregate") || last.Body["interfaceType"] != nil || last.Body["groupBy"] == nil {
		t.Errorf("interface aggregate call = %+v", last)
	}

	osAst := map[string]any{"searchAround": map[string]any{
		"from": map[string]any{"base": map[string]any{"objectType": "Aircraft"}},
		"link": "workOrders",
	}}
	osCreate := h.tool(ToolObjectSetCreate, map[string]any{"objectSet": osAst}, nil)
	if osCreate.Result["isError"] != false || osCreate.Result["structuredContent"].(map[string]any)["objectSetId"] != "os-123" {
		t.Fatalf("object_sets_create = %+v", osCreate)
	}
	osSearch := h.tool(ToolObjectSetSearch, map[string]any{
		"objectSet": map[string]any{"ref": map[string]any{"objectSetId": "os-123"}},
		"pageSize":  250,
	}, nil)
	if osSearch.Result["isError"] != false {
		t.Fatalf("object_sets_search = %+v", osSearch)
	}
	last = h.backend.calls[len(h.backend.calls)-1]
	if !strings.HasSuffix(last.Path, "/objectSets/search") || last.Body["pageSize"] != float64(100) {
		t.Errorf("object_sets_search call = %+v", last)
	}
	osAgg := h.tool(ToolObjectSetAggregate, map[string]any{
		"objectSet": osAst,
		"groupBy":   []any{"status"},
		"metrics":   []any{map[string]any{"op": "count"}},
	}, nil)
	if osAgg.Result["isError"] != false {
		t.Fatalf("object_sets_aggregate = %+v", osAgg)
	}
	last = h.backend.calls[len(h.backend.calls)-1]
	if !strings.HasSuffix(last.Path, "/objectSets/aggregate") || last.Body["groupBy"] == nil {
		t.Errorf("object_sets_aggregate call = %+v", last)
	}
}

func elicitationState(t *testing.T, out rpcOut) string {
	t.Helper()
	if out.Result["resultType"] != "input_required" {
		t.Fatalf("expected input_required, got %+v", out)
	}
	req := out.Result["inputRequests"].(map[string]any)[confirmKey].(map[string]any)
	if req["method"] != "elicitation/create" || !strings.Contains(req["params"].(map[string]any)["message"].(string), "workOrder = WO-1") {
		t.Fatalf("elicitation = %v", req)
	}
	return out.Result["requestState"].(string)
}

func accept(confirm bool) map[string]any {
	action := "accept"
	if !confirm {
		action = "decline"
	}
	return map[string]any{confirmKey: map[string]any{"action": action, "content": map[string]any{"confirm": confirm}}}
}

func TestActionRequiresHumanConfirmation(t *testing.T) {
	h := newHarness(t)
	args := map[string]any{"workOrder": "WO-1", "technician": "T-1", "note": "night shift"}
	first := h.tool("action_assignWorkOrder", args, nil)
	state := elicitationState(t, first)
	if len(h.backend.applies()) != 0 {
		t.Fatal("nothing may run before confirmation")
	}

	// Tampered arguments, wrong caller, or an expired state are refused.
	changed := map[string]any{"workOrder": "WO-2", "technician": "T-1", "note": "night shift"}
	if out := h.tool("action_assignWorkOrder", changed, map[string]any{"requestState": state, "inputResponses": accept(true)}); out.Result["isError"] != true {
		t.Errorf("changed arguments must be refused: %+v", out.Result)
	}
	if out := h.send("tools/call", map[string]any{"name": "action_assignWorkOrder", "arguments": args, "requestState": state,
		"inputResponses": accept(true)}, map[string]string{"X-Actor": "mallory"}); out.Result["isError"] != true {
		t.Errorf("another caller must be refused: %+v", out.Result)
	}

	// Declined: nothing runs.
	if out := h.tool("action_assignWorkOrder", args, map[string]any{"requestState": state, "inputResponses": accept(false)}); out.Result["isError"] != false ||
		out.Result["structuredContent"].(map[string]any)["status"] != "DECLINED" {
		t.Errorf("decline = %+v", out.Result)
	}
	if len(h.backend.applies()) != 0 {
		t.Fatal("a declined action must not run")
	}

	// Accepted: runs once, with an idempotency key derived from the confirmation.
	ok := h.tool("action_assignWorkOrder", args, map[string]any{"requestState": state, "inputResponses": accept(true)})
	if ok.Result["isError"] != false {
		t.Fatalf("accept = %+v", ok.Result)
	}
	h.tool("action_assignWorkOrder", args, map[string]any{"requestState": state, "inputResponses": accept(true)}) // client retry
	applies := h.backend.applies()
	if len(applies) != 2 || applies[0].Idem == "" || applies[0].Idem != applies[1].Idem || applies[0].Actor != "alice" {
		t.Fatalf("applies = %+v (a retry must reuse the idempotency key)", applies)
	}
	if params := applies[0].Body["parameters"].(map[string]any); params["workOrder"] != "WO-1" {
		t.Errorf("apply params = %v", params)
	}

	h.now = h.now.Add(ConfirmTTL + time.Minute)
	if out := h.tool("action_assignWorkOrder", args, map[string]any{"requestState": state, "inputResponses": accept(true)}); out.Result["isError"] != true {
		t.Errorf("an expired confirmation must be refused: %+v", out.Result)
	}
}

func TestConfirmationNotRequestedWhenValidationFails(t *testing.T) {
	h := newHarness(t)
	h.backend.failValid = true
	out := h.tool("action_assignWorkOrder", map[string]any{"workOrder": "WO-9", "technician": "T-1"}, nil)
	if out.Result["resultType"] != "complete" || out.Result["isError"] != true ||
		!strings.Contains(out.Result["content"].([]any)[0].(map[string]any)["text"].(string), "SUBMISSION_CRITERIA_FAILED") {
		t.Fatalf("result = %+v", out.Result)
	}
}

func TestUnexposedActionIsUnknown(t *testing.T) {
	h := newHarness(t)
	if out := h.tool("action_groundAircraft", map[string]any{"aircraft": "B-1", "reason": "x"}, nil); out.Error == nil || out.Error.Code != CodeInvalidParams {
		t.Fatalf("groundAircraft is not exposed: %+v", out)
	}
	if out := h.tool(ToolValidate, map[string]any{"action": "groundAircraft", "parameters": map[string]any{}}, nil); out.Error == nil {
		t.Fatal("validate must not reach unexposed actions")
	}
}

func TestConfirmationNeedsElicitationCapability(t *testing.T) {
	h := newHarness(t)
	params := map[string]any{"name": "action_assignWorkOrder", "arguments": map[string]any{"workOrder": "WO-1", "technician": "T-1"},
		"_meta": map[string]any{MetaProtocolVersion: ProtocolVersion, MetaClientCapabilities: map[string]any{}}}
	out := h.send("tools/call", params, nil)
	if out.Error == nil || out.Error.Code != CodeMissingClientCapability {
		t.Fatalf("expected MissingRequiredClientCapability, got %+v", out)
	}
	if len(h.backend.applies()) != 0 {
		t.Fatal("nothing may run")
	}
}

func TestFunctionTypeToolsAndScenarioHeaderForwarding(t *testing.T) {
	ont := loadOntology(t)
	ont.ObjectTypes["Aircraft"].Properties["hangarSpec"] = &spec.Property{
		APIName:     "hangarSpec",
		Type:        spec.TypeRef{Base: spec.TStruct},
		Sensitivity: spec.SensInternal,
		FieldOrder:  []string{"bay", "maxSpanM"},
		Fields: map[string]*spec.StructField{
			"bay":      {APIName: "bay", Type: spec.TypeRef{Base: spec.TString}, Required: true},
			"maxSpanM": {APIName: "maxSpanM", Type: spec.TypeRef{Base: spec.TDouble}},
		},
	}
	ont.ObjectTypes["Aircraft"].PropertyOrder = append(ont.ObjectTypes["Aircraft"].PropertyOrder, "hangarSpec")
	ont.FunctionTypes = map[string]*spec.FunctionType{
		"estimateFleetCost": {
			APIName:     "estimateFleetCost",
			DisplayName: "Estimate Fleet Cost",
			Description: "Compute estimated cost across a work order set.",
			ParamOrder:  []string{"orders", "center", "markup"},
			Parameters: map[string]*spec.FunctionParam{
				"orders": {APIName: "orders", Type: spec.FunctionDataType{Kind: spec.FKindObjectSet, ObjectType: "WorkOrder"}, Required: true},
				"center": {APIName: "center", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TGeoPoint}}},
				"markup": {APIName: "markup", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TDouble}}},
			},
			Output: spec.FunctionOutput{
				Type:       spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
				FieldOrder: []string{"totalUsd", "count"},
				Fields: map[string]*spec.StructField{
					"totalUsd": {APIName: "totalUsd", Type: spec.TypeRef{Base: spec.TDouble}, Required: true},
					"count":    {APIName: "count", Type: spec.TypeRef{Base: spec.TInteger}, Required: true},
				},
			},
			AI: spec.FunctionAI{ExposeToAgents: true, AgentHint: "Pass an open WorkOrder objectSet."},
		},
		"internalOnlyFn": {
			APIName: "internalOnlyFn",
			Output:  spec.FunctionOutput{Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TBoolean}}},
			AI:      spec.FunctionAI{ExposeToAgents: false},
		},
	}

	be := &fakeBackend{}
	beSrv := httptest.NewServer(be.handler())
	t.Cleanup(beSrv.Close)
	s := &Server{
		Ontologies:    fixedOnt{ont},
		Backend:       &Backend{QueryURL: beSrv.URL, ActionURL: beSrv.URL, Ontology: "mro"},
		Auth:          auth.HeaderAuthenticator{},
		ConfirmSecret: []byte("0123456789abcdef0123456789abcdef"),
	}
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	h := &harness{t: t, srv: srv, backend: be, now: time.Now()}

	// tools/list exposes function_estimateFleetCost (readOnlyHint=true) and hides internalOnlyFn.
	listOut := h.send("tools/list", nil, nil)
	var foundFn bool
	for _, x := range listOut.Result["tools"].([]any) {
		tm := x.(map[string]any)
		name := tm["name"].(string)
		if name == "function_internalOnlyFn" {
			t.Fatalf("unexposed function must not be listed")
		}
		if name == "function_estimateFleetCost" {
			foundFn = true
			if tm["annotations"].(map[string]any)["readOnlyHint"] != true {
				t.Errorf("function tool must be read-only: %v", tm["annotations"])
			}
		}
	}
	if !foundFn {
		t.Fatalf("function_estimateFleetCost missing from tools/list")
	}

	// ontology_describe includes functions and struct subfields.
	descOut := h.tool(ToolDescribe, map[string]any{}, nil)
	sc := descOut.Result["structuredContent"].(map[string]any)
	if fns, _ := sc["functions"].([]any); len(fns) != 1 {
		t.Fatalf("describe functions = %v", sc["functions"])
	}

	// Calling function_estimateFleetCost with X-Onto-Scenario forwards the header to query-service.
	callArgs := map[string]any{
		"orders": map[string]any{"base": map[string]any{"objectType": "WorkOrder"}},
		"center": map[string]any{"lat": 31.14, "lon": 121.8},
		"markup": 1.15,
	}
	fnOut := h.send("tools/call", map[string]any{"name": "function_estimateFleetCost", "arguments": callArgs},
		map[string]string{"X-Onto-Scenario": "scn-77"})
	if fnOut.Status != 200 || fnOut.Error != nil || fnOut.Result["isError"] != false {
		t.Fatalf("function call = %+v", fnOut)
	}
	last := be.calls[len(be.calls)-1]
	if last.Path != "/api/v1/ontologies/mro/functions/estimateFleetCost/execute" || last.Scenario != "scn-77" {
		t.Fatalf("backend call = %+v", last)
	}
	if params, _ := last.Body["parameters"].(map[string]any); params["markup"] != 1.15 {
		t.Errorf("function body = %v", last.Body)
	}

	// Calling an unexposed FunctionType returns CodeInvalidParams.
	badOut := h.tool("function_internalOnlyFn", map[string]any{}, nil)
	if badOut.Error == nil || badOut.Error.Code != CodeInvalidParams {
		t.Fatalf("unexposed function call must fail: %+v", badOut)
	}
}

func TestDualTrackScenarioProposalAndObjectsContext(t *testing.T) {
	h := newHarness(t)

	// 1. objects_context returns Markdown with RID citations plus structured subgraph.
	ctxOut := h.tool(ToolContext, map[string]any{
		"seeds":     []any{map[string]any{"type": "WorkOrder", "pk": "WO-1"}},
		"maxHops":   1,
		"maxTokens": 1000,
	}, nil)
	if ctxOut.Error != nil || ctxOut.Result["isError"] != false {
		t.Fatalf("objects_context = %+v", ctxOut)
	}
	md := ctxOut.Result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(md, "ri.wo.WO-1") {
		t.Errorf("objects_context markdown missing RID citation: %s", md)
	}

	// 2. Multi-step Scenario planning:
	//    scenario_create -> 2x scenario_apply_action (even on assignWorkOrder which has requireHumanConfirmation=true,
	//    it runs immediately in the CoW sandbox without prompting per step!) -> scenario_diff -> scenario_propose.
	created := h.tool(ToolScenarioCreate, map[string]any{"name": "Night Plan", "description": "Reassign open orders"}, nil)
	if created.Error != nil || created.Result["isError"] != false {
		t.Fatalf("scenario_create = %+v", created)
	}
	scnID := created.Result["structuredContent"].(map[string]any)["scenarioId"].(string)

	step1 := h.tool(ToolScenarioApplyAction, map[string]any{
		"scenarioId": scnID,
		"action":     "assignWorkOrder",
		"parameters": map[string]any{"workOrder": "WO-1", "technician": "T-1"},
	}, nil)
	if step1.Error != nil || step1.Result["resultType"] != "complete" || step1.Result["isError"] != false {
		t.Fatalf("scenario_apply_action step 1 must succeed without per-step elicitation: %+v", step1)
	}
	step2 := h.tool(ToolScenarioApplyAction, map[string]any{
		"scenarioId": scnID,
		"action":     "assignWorkOrder",
		"parameters": map[string]any{"workOrder": "WO-2", "technician": "T-2"},
	}, nil)
	if step2.Error != nil || step2.Result["resultType"] != "complete" {
		t.Fatalf("scenario_apply_action step 2 = %+v", step2)
	}
	// Unexposed actions cannot be simulated via scenario_apply_action either.
	badStep := h.tool(ToolScenarioApplyAction, map[string]any{
		"scenarioId": scnID,
		"action":     "groundAircraft",
		"parameters": map[string]any{"aircraft": "B-1", "reason": "x"},
	}, nil)
	if badStep.Error == nil || badStep.Error.Code != CodeInvalidParams {
		t.Fatalf("unexposed action must be rejected in scenario_apply_action: %+v", badStep)
	}

	diffOut := h.tool(ToolScenarioDiff, map[string]any{"scenarioId": scnID}, nil)
	diffText := diffOut.Result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(diffText, "Simulated steps (2)") || !strings.Contains(diffText, "mroWriteback") {
		t.Errorf("scenario_diff text:\n%s", diffText)
	}

	// Async proposal (commitNow=false): transitions to PENDING_APPROVAL immediately for web/console review.
	asyncProp := h.tool(ToolScenarioPropose, map[string]any{"scenarioId": scnID}, nil)
	if asyncProp.Error != nil || asyncProp.Result["structuredContent"].(map[string]any)["status"] != "PENDING_APPROVAL" {
		t.Fatalf("async scenario_propose = %+v", asyncProp)
	}

	// Aggregated synchronous confirmation (commitNow=true): prompts once with full 2-step diff, then commits on accept.
	propArgs := map[string]any{"scenarioId": scnID, "commitNow": true}
	promptOut := h.tool(ToolScenarioPropose, propArgs, nil)
	if promptOut.Result["resultType"] != "input_required" {
		t.Fatalf("expected input_required for commitNow=true, got %+v", promptOut)
	}
	reqMsg := promptOut.Result["inputRequests"].(map[string]any)[confirmKey].(map[string]any)["params"].(map[string]any)["message"].(string)
	if !strings.Contains(reqMsg, "Simulated steps (2)") || !strings.Contains(reqMsg, "modified=2") {
		t.Errorf("aggregated elicitation message missing summary:\n%s", reqMsg)
	}
	state := promptOut.Result["requestState"].(string)

	// Declining leaves scenario uncommitted.
	declined := h.tool(ToolScenarioPropose, propArgs, map[string]any{"requestState": state, "inputResponses": accept(false)})
	if declined.Result["structuredContent"].(map[string]any)["status"] != "DECLINED" {
		t.Fatalf("declined = %+v", declined)
	}

	// Accepting commits the scenario atomically.
	committed := h.tool(ToolScenarioPropose, propArgs, map[string]any{"requestState": state, "inputResponses": accept(true)})
	if committed.Error != nil || committed.Result["isError"] != false {
		t.Fatalf("committed = %+v", committed)
	}
	lastCall := h.backend.calls[len(h.backend.calls)-1]
	if !strings.HasSuffix(lastCall.Path, "/scenarios/ri.scenario.1/commit") {
		t.Errorf("expected commit call, got %+v", lastCall)
	}

	// Explicit ontology version adaptation (scenario_upgrade) MUST elicit human confirmation first.
	upArgs := map[string]any{"scenarioId": scnID}
	upPrompt := h.tool(ToolScenarioUpgrade, upArgs, nil)
	if upPrompt.Result["resultType"] != "input_required" {
		t.Fatalf("expected input_required for scenario_upgrade, got %+v", upPrompt)
	}
	upState := upPrompt.Result["requestState"].(string)
	upAccepted := h.tool(ToolScenarioUpgrade, upArgs, map[string]any{"requestState": upState, "inputResponses": accept(true)})
	if upAccepted.Error != nil || upAccepted.Result["isError"] != false {
		t.Fatalf("scenario_upgrade accepted = %+v", upAccepted)
	}
	if !strings.HasSuffix(h.backend.calls[len(h.backend.calls)-1].Path, "/scenarios/ri.scenario.1/upgrade") {
		t.Errorf("expected upgrade call, got %+v", h.backend.calls[len(h.backend.calls)-1])
	}
}
