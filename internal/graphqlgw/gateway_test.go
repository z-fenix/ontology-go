package graphqlgw

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/acme/ontology/internal/auth"
	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/spec"
)

func loadOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("example: %v", d.Codes())
	}
	ont.Version = 5
	return ont
}

type fixedOnt struct{ o *spec.CompiledOntology }

func (f fixedOnt) Active(context.Context) (*spec.CompiledOntology, error) { return f.o, nil }

type call struct {
	op, typ, auth string
	body          map[string]any
	idem          string
}

type fakeBackend struct {
	mu    sync.Mutex
	calls []call
}

func (f *fakeBackend) record(c call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeBackend) last() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func workOrder(pk string) map[string]any {
	return map[string]any{"type": "WorkOrder", "pk": pk, "rid": "ri.wo." + pk, "version": float64(3),
		"properties": map[string]any{"status": "OPEN", "priority": float64(3), "estimatedCost": nil, "tailNumber": "B-1234"},
		"__redacted": []any{"estimatedCost"}}
}

func (f *fakeBackend) GetObject(_ context.Context, h http.Header, typ, pk string) (map[string]any, error) {
	f.record(call{op: "get", typ: typ, auth: h.Get("Authorization")})
	if typ == "WorkOrder" && pk == "WO-1" {
		return workOrder(pk), nil
	}
	return nil, &mcp.BackendError{Status: http.StatusNotFound, Code: "OBJECT_NOT_FOUND", Message: "not found"}
}

func (f *fakeBackend) Links(_ context.Context, h http.Header, typ, pk, link string, pageSize int) (map[string]any, error) {
	f.record(call{op: "links:" + link, typ: typ, auth: h.Get("Authorization"), body: map[string]any{"pageSize": pageSize}})
	switch link {
	case "aircraft":
		return map[string]any{"data": []any{map[string]any{"type": "Aircraft", "pk": "B-1234", "version": float64(1),
			"properties": map[string]any{"tailNumber": "B-1234", "status": "ACTIVE", "flightHours": 12.5}}}}, nil
	case "technician":
		return map[string]any{"data": []any{}}, nil
	}
	return map[string]any{"data": []any{workOrder("WO-2")}}, nil
}

func (f *fakeBackend) Search(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "search", typ: typ, auth: h.Get("Authorization"), body: body})
	return map[string]any{"data": []any{workOrder("WO-1")}, "nextPageToken": "t2", "ontologyVersion": float64(5), "visibility": "pushdown"}, nil
}

func (f *fakeBackend) Aggregate(_ context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	f.record(call{op: "aggregate", typ: typ, body: body})
	return map[string]any{"groups": []any{map[string]any{"group": map[string]any{"tailNumber": "B-1234"}, "metrics": map[string]any{"count": float64(2)}}},
		"truncated": false, "ontologyVersion": float64(5), "visibility": "none"}, nil
}

func (f *fakeBackend) Validate(_ context.Context, h http.Header, action string, params map[string]any) (map[string]any, error) {
	f.record(call{op: "validate:" + action, auth: h.Get("Authorization"), body: params})
	return map[string]any{"status": "VALID", "ontologyVersion": float64(5), "validation": map[string]any{"result": "VALID", "criteria": []any{}}}, nil
}

func (f *fakeBackend) Apply(_ context.Context, h http.Header, action string, params map[string]any, idem string) (map[string]any, error) {
	f.record(call{op: "apply:" + action, auth: h.Get("Authorization"), body: params, idem: idem})
	if params["workOrder"] == "WO-DONE" {
		return nil, &mcp.BackendError{Status: http.StatusUnprocessableEntity, Code: "SUBMISSION_CRITERIA_FAILED", Message: "只有 OPEN 状态的工单可以指派"}
	}
	return map[string]any{"actionRid": "ri.run.1", "status": "COMMITTED", "ontologyVersion": float64(5),
		"validation": map[string]any{"result": "VALID", "criteria": []any{map[string]any{"index": float64(0), "passed": true}}},
		"edits":      map[string]any{"modified": []any{map[string]any{"type": "WorkOrder", "pk": "WO-1"}}}}, nil
}

// authFunc accepts a request when the function returns nil.
type authFunc func(r *http.Request) error

func (f authFunc) Authenticate(r *http.Request) (auth.Principal, error) {
	if err := f(r); err != nil {
		return auth.Principal{}, err
	}
	return auth.Principal{ID: "alice", Kind: auth.KindUser}, nil
}

type gqlResp struct {
	Status int
	Data   map[string]any
	Errors []struct {
		Message    string         `json:"message"`
		Extensions map[string]any `json:"extensions"`
	}
}

func newGateway(t *testing.T, lim Limits) (*Gateway, *fakeBackend, string) {
	t.Helper()
	be := &fakeBackend{}
	g := &Gateway{Ontologies: fixedOnt{loadOntology(t)}, Backend: be, Limits: lim}
	srv := httptest.NewServer(g.Routes())
	t.Cleanup(srv.Close)
	return g, be, srv.URL
}

func do(t *testing.T, base, query string, vars map[string]any) gqlResp {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	req, _ := http.NewRequest(http.MethodPost, base+"/graphql", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer user-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out gqlResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	out.Status = resp.StatusCode
	return out
}

func TestQueryObjectAndLinks(t *testing.T) {
	_, be, url := newGateway(t, Limits{})
	out := do(t, url, `{ workOrder(pk: "WO-1") { pk version status priority estimatedCost redacted
		aircraft { pk tailNumber status flightHours } technician { pk } } }`, nil)
	if out.Status != 200 || len(out.Errors) > 0 {
		t.Fatalf("%d %+v", out.Status, out.Errors)
	}
	wo := out.Data["workOrder"].(map[string]any)
	if wo["pk"] != "WO-1" || wo["status"] != "OPEN" || wo["priority"] != float64(3) || wo["estimatedCost"] != nil || wo["version"] != float64(3) {
		t.Errorf("workOrder = %v", wo)
	}
	if r := wo["redacted"].([]any); len(r) != 1 || r[0] != "estimatedCost" {
		t.Errorf("redacted = %v", r)
	}
	if a := wo["aircraft"].(map[string]any); a["tailNumber"] != "B-1234" || a["status"] != "ACTIVE" || a["flightHours"] != 12.5 {
		t.Errorf("aircraft = %v", a)
	}
	if wo["technician"] != nil {
		t.Errorf("no visible technician must be null: %v", wo["technician"])
	}
	if be.calls[0].auth != "Bearer user-token" {
		t.Errorf("credentials not forwarded: %+v", be.calls[0])
	}
	missing := do(t, url, `{ workOrder(pk: "WO-404") { pk } }`, nil)
	if len(missing.Errors) > 0 || missing.Data["workOrder"] != nil {
		t.Errorf("a missing or hidden object is null without an error: %+v", missing)
	}
}

func TestSearchAndAggregate(t *testing.T) {
	_, be, url := newGateway(t, Limits{})
	out := do(t, url, `query($w: JSON) { workOrderSearch(where: $w, orderBy: [{field: priority, direction: DESC}], pageSize: 5) {
		data { pk } nextPageToken visibility } }`, map[string]any{"w": map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}}})
	if len(out.Errors) > 0 {
		t.Fatalf("%+v", out.Errors)
	}
	page := out.Data["workOrderSearch"].(map[string]any)
	if page["nextPageToken"] != "t2" || page["visibility"] != "pushdown" || len(page["data"].([]any)) != 1 {
		t.Errorf("page = %v", page)
	}
	body := be.last().body
	raw, _ := json.Marshal(body)
	if !strings.Contains(string(raw), `"orderBy":[{"direction":"desc","field":"priority"}]`) || body["pageSize"] != 5 ||
		!strings.Contains(string(raw), `"where":{"eq":{"field":"status","value":"OPEN"}}`) {
		t.Errorf("search body = %s", raw)
	}
	agg := do(t, url, `{ workOrderAggregate(groupBy: [tailNumber], metrics: [{op: COUNT}]) { groups { group metrics } truncated visibility } }`, nil)
	if len(agg.Errors) > 0 {
		t.Fatalf("%+v", agg.Errors)
	}
	raw, _ = json.Marshal(be.last().body)
	if !strings.Contains(string(raw), `"groupBy":["tailNumber"]`) || !strings.Contains(string(raw), `"op":"count"`) {
		t.Errorf("aggregate body = %s", raw)
	}
}

func TestMutations(t *testing.T) {
	_, be, url := newGateway(t, Limits{})
	out := do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-1", technician: "T-1"}, idempotencyKey: "k1") {
		actionRid status validation { result criteria { index passed } } edits } }`, nil)
	if len(out.Errors) > 0 {
		t.Fatalf("%+v", out.Errors)
	}
	res := out.Data["assignWorkOrder"].(map[string]any)
	if res["status"] != "COMMITTED" || res["actionRid"] != "ri.run.1" {
		t.Errorf("result = %v", res)
	}
	c := be.last()
	if c.op != "apply:assignWorkOrder" || c.idem != "k1" || c.body["workOrder"] != "WO-1" || c.body["technician"] != "T-1" || c.auth != "Bearer user-token" {
		t.Errorf("apply call = %+v", c)
	}
	do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-1", technician: "T-1"}, validateOnly: true) { status } }`, nil)
	if be.last().op != "validate:assignWorkOrder" {
		t.Errorf("validateOnly must call validate: %+v", be.last())
	}
	bad := do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-DONE", technician: "T-1"}) { status } }`, nil)
	if len(bad.Errors) != 1 || bad.Errors[0].Extensions["code"] != "SUBMISSION_CRITERIA_FAILED" || bad.Errors[0].Extensions["status"] != float64(422) {
		t.Errorf("backend errors keep their code: %+v", bad.Errors)
	}
	missing := do(t, url, `mutation { assignWorkOrder(parameters: {workOrder: "WO-1"}) { status } }`, nil)
	if len(missing.Errors) == 0 {
		t.Error("a missing required parameter must fail validation")
	}
}

func TestLimits(t *testing.T) {
	_, _, url := newGateway(t, Limits{MaxDepth: 4, MaxComplexity: 500})
	deep := do(t, url, `{ workOrder(pk: "WO-1") { technician { workOrders { technician { workOrders { pk } } } } } }`, nil)
	if deep.Status != 400 || deep.Errors[0].Extensions["code"] != "QUERY_TOO_DEEP" {
		t.Errorf("deep: %d %+v", deep.Status, deep.Errors)
	}
	costly := do(t, url, `{ workOrderSearch(pageSize: 1000) { data { pk status } } }`, nil)
	if costly.Status != 400 || costly.Errors[0].Extensions["code"] != "QUERY_TOO_COMPLEX" {
		t.Errorf("costly: %d %+v", costly.Status, costly.Errors)
	}
	viaFragment := do(t, url, `query { workOrderSearch(pageSize: 1000) { ...F } } fragment F on WorkOrderPage { data { pk status } }`, nil)
	if viaFragment.Status != 400 {
		t.Errorf("fragments must count: %d", viaFragment.Status)
	}
	// Introspection is exempt from the depth limit.
	intro := do(t, url, `{ __schema { types { name fields { name type { name ofType { name ofType { name } } } } } } }`, nil)
	if intro.Status != 200 || len(intro.Errors) > 0 {
		t.Errorf("introspection: %d %+v", intro.Status, intro.Errors)
	}
}

func TestTransport(t *testing.T) {
	g, _, base := newGateway(t, Limits{})
	resp, _ := http.Get(base + "/graphql?query=" + url.QueryEscape(`mutation { assignWorkOrder(parameters: {workOrder: "WO-1", technician: "T-1"}) { status } }`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("mutation over GET: %d", resp.StatusCode)
	}
	resp, _ = http.Get(base + "/graphql?query=" + url.QueryEscape(`{ ontology { apiName version } }`))
	var out gqlResp
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != 200 || out.Data["ontology"].(map[string]any)["apiName"] != "mro" {
		t.Errorf("query over GET: %d %+v", resp.StatusCode, out)
	}
	resp, _ = http.Post(base+"/graphql", "application/x-www-form-urlencoded", strings.NewReader("query={ontology{apiName}}"))
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d", resp.StatusCode)
	}

	ont := loadOntology(t)
	a, _ := g.schemaFor(ont)
	b, _ := g.schemaFor(ont)
	if a != b {
		t.Error("the schema must be cached per ontology version")
	}
}

func TestAuthenticationRequired(t *testing.T) {
	g := &Gateway{Ontologies: fixedOnt{loadOntology(t)}, Backend: &fakeBackend{}, Auth: authFunc(func(r *http.Request) error {
		if r.Header.Get("Authorization") == "" {
			return errors.New("missing token")
		}
		return nil
	})}
	srv := httptest.NewServer(g.Routes())
	defer srv.Close()
	resp, _ := http.Post(srv.URL+"/graphql", "application/json", strings.NewReader(`{"query":"{ ontology { apiName } }"}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("unauthenticated: %d", resp.StatusCode)
	}
	if out := do(t, srv.URL, `{ ontology { apiName } }`, nil); out.Status != 200 {
		t.Errorf("authenticated: %d", out.Status)
	}
}

func TestSchemaForExample(t *testing.T) {
	b, err := buildSchema(loadOntology(t), &fakeBackend{}, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"workOrderSearch", "workOrders", "parts"} {
		if !b.listFields[f] {
			t.Errorf("%s must count as a list field", f)
		}
	}
	if b.listFields["technician"] {
		t.Error("a to-one link is not a list field")
	}
	if b.schema.QueryType().Fields()["workOrder"] == nil || b.schema.MutationType().Fields()["groundAircraft"] == nil {
		t.Error("query and mutation fields missing")
	}
	if b.schema.Type("WorkOrderStatus") == nil {
		t.Error("value-type enums become GraphQL enums")
	}
}
