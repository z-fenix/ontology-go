//go:build integration

package oms

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

const testedRuntimeYAML = `functionTypes:
  - apiName: fleetHours
    parameters: { pump: { type: "objectRef<Pump>", required: true } }
    output:
      type: struct
      fields:
        caller: { type: string, required: true }
        own: { type: integer, required: true }
        found: { type: integer, required: true }
        searched: { type: integer, required: true }
        next: { type: string }
        rate: { type: "decimal(10,2)", required: true }
    function: { runtime: typescript, ref: fleetHours }
  - apiName: scrap
    parameters: { pump: { type: "objectRef<Pump>", required: true } }
    output: integer
    function: { runtime: typescript, ref: scrap }
  - apiName: countPumps
    output: integer
    function: { runtime: typescript, ref: countPumps }
  - apiName: orderPart
    webhooks: [supplier]
    output: integer
    function: { runtime: typescript, ref: orderPart }
`

const testedPumps = `mockObjects: { Pump: [ { id: P-1, hours: 7, rate: 9.5, note: south }, { id: P-2, hours: 5, note: south }, { id: P-3, hours: 90, note: north } ] }`

const testedRuntimeTestsYAML = `functionTests:
  - apiName: fleetHours
    functionType: fleetHours
    inputs: { pump: P-1 }
    ` + testedPumps + `
    expect: { output: { caller: USER function-contract-test, own: 7, found: 12, searched: 102, next: P-3, rate: 9.50 } }
  - { apiName: scrapYoung, functionType: scrap, inputs: { pump: P-1 }, ` + testedPumps + `, expect: { errorCode: PUMP_TOO_YOUNG } }
`

// testedRuntime is a function runtime that wants a token, as the runtimes of a deployment do.
func testedRuntime(t *testing.T, token string) (url string, calls *atomic.Int64) {
	t.Helper()
	calls = &atomic.Int64{}
	rt := functionsdk.NewServer(functionsdk.Options{Token: token})
	hours := func(o *functionsdk.Object) int64 { n, _ := o.Props["hours"].(json.Number).Int64(); return n }
	rt.RegisterQuery("fleetHours", "", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		own := req.Objects["pump"]
		same, err := req.Reader.Find(ctx, "Pump", map[string]any{"note": own.Props["note"]}, 0)
		if err != nil {
			return nil, err
		}
		all, err := req.OSDK.Search(ctx, "Pump", map[string]any{"orderBy": []any{map[string]any{"field": "hours", "direction": "desc"}}})
		if err != nil {
			return nil, err
		}
		if next, err := req.OSDK.Get(ctx, "Pump", all[0].PK); err != nil || hours(next) != hours(all[0]) {
			return nil, functionsdk.Reject("OTHER_OBJECT", "%v %v", next, err)
		}
		again, err := req.Reader.Get(ctx, "Pump", own.PK)
		if err != nil {
			return nil, err
		}
		if missing, err := req.Reader.Get(ctx, "Pump", "P-9"); err != nil || missing != nil {
			return nil, functionsdk.Reject("UNEXPECTED_OBJECT", "%v %v", missing, err)
		}
		found, searched := int64(0), int64(0)
		for _, o := range same {
			found += hours(o)
		}
		for _, o := range all {
			searched += hours(o)
		}
		return map[string]any{"caller": req.Actor.Kind + " " + req.Actor.ID, "own": hours(again), "found": found, "searched": searched,
			"next": all[0].PK, "rate": own.Props["rate"]}, nil
	})
	rt.RegisterQuery("scrap", "", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		if hours(req.Objects["pump"]) < 80 {
			return nil, functionsdk.Reject("PUMP_TOO_YOUNG", "it has only %v hours", req.Objects["pump"].Props["hours"])
		}
		return 1, nil
	})
	rt.RegisterQuery("countPumps", "", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		groups, err := req.OSDK.Aggregate(ctx, "Pump", map[string]any{"metrics": []any{map[string]any{"name": "n", "op": "count"}}})
		if err != nil || len(groups) == 0 {
			return 0, err
		}
		return functionsdk.Int64Val(groups[0].Metrics, "n"), nil
	})
	rt.RegisterQuery("orderPart", "", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		_, err := req.Reader.CallWebhook(ctx, "supplier", map[string]any{})
		return 1, err
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rt.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, calls
}

// testRuntimes sets svc up to call runtimes, with a callback server of its own as OMS has one.
func testRuntimes(t *testing.T, svc *Service, store *Store) *FunctionTestRuntimes {
	t.Helper()
	f := &FunctionTestRuntimes{Store: store, Token: "common-token"}
	svc.SetFunctionTestRuntimes(f)
	mux := http.NewServeMux()
	mux.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", f.CallbackHandler()))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f.CallbackURL = srv.URL
	return f
}

func TestContractTestsCallFunctionRuntimes(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE oms.function_runtime, oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment CASCADE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `TRUNCATE oms.function_runtime CASCADE`) })
	var ordered atomic.Int64
	supplier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { ordered.Add(1); _, _ = w.Write([]byte(`{}`)) }))
	t.Cleanup(supplier.Close)
	files := func(functions, tests string) []SourceFile {
		return []SourceFile{{Path: "ontology.yaml", Content: ontologyYAML}, {Path: "types.yaml", Content: testedTypesYAML},
			{Path: "webhooks.yaml", Content: "webhooks:\n  - { name: supplier, method: POST, url: \"" + supplier.URL + "\" }\n"},
			{Path: "functions.yaml", Content: functions}, {Path: "tests.yaml", Content: tests}}
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Actor: "alice", Files: files(testedRuntimeYAML, testedRuntimeTestsYAML)}); err != nil {
		t.Fatalf("%v %v", err, apperr.As(err).Details)
	}
	url, calls := testedRuntime(t, "common-token")
	if _, err := store.UpsertRuntime(ctx, FunctionRuntimeRecord{Ontology: "mro", RuntimeName: "typescript", BaseURL: url}); err != nil {
		t.Fatal(err)
	}
	testRuntimes(t, svc, store)
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes()

	run := func(t *testing.T, branch string) map[string]FunctionTestCaseResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/functions/tests/run", strings.NewReader(`{"branch":"`+branch+`"}`))
		for name, v := range map[string]string{"X-Actor": "alice", "X-Actor-Groups": "onto-owners", "Content-Type": "application/json"} {
			req.Header.Set(name, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var res FunctionTestSuiteResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
		}
		return byTestName(&res)
	}
	t.Run("results", func(t *testing.T) {
		results := run(t, MainBranch)
		if len(results) != 2 || calls.Load() != 2 {
			t.Errorf("%d results from %d calls", len(results), calls.Load())
		}
		for name, r := range results {
			if !r.Passed {
				t.Errorf("%s: %s", name, r.FailureReason)
			}
		}
	})
	if _, err := svc.UpdateBranchProtection(ctx, "mro", BranchProtection{Mode: ProtectionProtected, FunctionTestGateMode: FunctionTestGateBlock}, "alice"); err != nil {
		t.Fatal(err)
	}
	proposal := func(t *testing.T, branch, tests string) *ProposalDetail {
		t.Helper()
		if _, err := svc.CreateBranch(ctx, "mro", branch, "alice"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.PublishBranch(ctx, "mro", branch, files(testedRuntimeYAML+"  - { apiName: extra, output: integer, expression: \"1\" }\n", tests), "alice"); err != nil {
			t.Fatalf("%v %v", err, apperr.As(err).Details)
		}
		p, err := svc.CreateProposal(ctx, "mro", CreateProposalInput{Title: branch, SourceBranch: branch, SubmitImmediately: true}, "alice")
		if err != nil {
			t.Fatal(err)
		}
		d, err := svc.GetProposalDetail(ctx, "mro", p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	t.Run("gate", func(t *testing.T) {
		if d := proposal(t, "feat/tested", testedRuntimeTestsYAML); !d.CanMerge {
			t.Errorf("%+v %v", d.Checks, d.BlockingReasons)
		}
	})
	t.Run("no side effects", func(t *testing.T) {
		if d := proposal(t, "feat/effects", `functionTests:
  - { apiName: orderPart, functionType: orderPart, expect: { output: 1 } }
  - { apiName: countPumps, functionType: countPumps, mockObjects: { Pump: [{ id: P-1, hours: 1 }, { id: P-2, hours: 2 }] }, expect: { output: 2 } }
`); d.CanMerge {
			t.Error("failing tests do not block the proposal")
		}
		results := run(t, "feat/effects")
		if r := results["orderPart"]; r.Passed || !strings.Contains(r.FailureReason, "WEBHOOK_UNAVAILABLE") {
			t.Errorf("orderPart: %+v, want a failure with WEBHOOK_UNAVAILABLE", r)
		}
		if r := results["countPumps"]; !r.Passed {
			t.Errorf("countPumps should now evaluate /aggregate over mockObjects: %+v", r)
		}
		if n := ordered.Load(); n != 0 {
			t.Errorf("the tests called the webhook %d times", n)
		}
	})
}

func TestContractTestsUseTheRuntimeOfTheirBranch(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE oms.function_runtime CASCADE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `TRUNCATE oms.function_runtime CASCADE`) })
	ctx = tenant.WithOrg(ctx, tenant.DefaultOrgID)
	files := []SourceFile{{Path: "ontology.yaml", Content: ontologyYAML}, {Path: "types.yaml", Content: testedTypesYAML}}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Actor: "alice", Files: files}); err != nil {
		t.Fatalf("%v %v", err, apperr.As(err).Details)
	}
	for _, branch := range []string{"feat/own", "feat/off", "feat/removed", "feat/pinned", "feat/gone", "feat/plain", "feat/ruled"} {
		if _, err := svc.CreateBranch(ctx, "mro", branch, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	for _, rec := range []FunctionRuntimeRecord{
		{Branch: MainBranch, RuntimeName: "registered", BaseURL: "http://main/", AuthTokenRef: "vault://main", TimeoutMs: 3000},
		{Branch: "feat/own", RuntimeName: "registered", BaseURL: "http://own"},
		{Branch: "feat/off", RuntimeName: "registered", BaseURL: "http://off", Status: "DISABLED"},
		{Branch: "feat/own", RuntimeName: "hosted", BaseURL: "http://own-hosted"},
	} {
		rec.Ontology = "mro"
		if _, err := store.UpsertRuntime(tenant.WithBranch(ctx, rec.Branch), rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteRuntime(tenant.WithBranch(ctx, "feat/removed"), "mro", "registered"); err != nil {
		t.Fatal(err)
	}
	target := func(url string) fnhost.RouteTarget { return fnhost.RouteTarget{Endpoints: []string{url}} }
	f := &FunctionTestRuntimes{Store: store, Token: "common", Static: map[string]string{"mro:static": "http://mro-static", "static": "http://any-static", "other": "http://other"},
		Secret: func(_ context.Context, ref string) (string, error) { return "secret of " + ref, nil },
		Releases: func(context.Context) ([]fnhost.RoutingEntry, error) {
			return []fnhost.RoutingEntry{
				{Ontology: "elsewhere", RuntimeName: "hosted", Status: "ACTIVE", ActiveVersion: "v1", Targets: map[string]fnhost.RouteTarget{"v1": target("http://elsewhere")}},
				{Ontology: "mro", RuntimeName: "hosted", Status: "ACTIVE", BearerToken: "own", ActiveVersion: "v2", CanaryVersion: "v3", CanaryWeight: 100,
					BranchPins:   map[string]string{"feat/pinned": "v1", "feat/gone": "v0"},
					RolloutRules: []fnhost.RolloutRule{{Kind: fnhost.RuleKindBranch, MatchValue: "feat/ruled", TargetVersion: "v3"}},
					Targets:      map[string]fnhost.RouteTarget{"v1": target("http://v1"), "v2": target("http://v2"), "v3": target("http://v3")}},
			}, nil
		}}
	svc.SetFunctionTestRuntimes(f)
	for _, c := range []struct{ branch, runtime, url, token, failure string }{
		{MainBranch, "registered", "http://main", "secret of vault://main", ""},
		{"feat/plain", "registered", "http://main", "secret of vault://main", ""},
		{"feat/own", "registered", "http://own", "common", ""},
		{"feat/off", "registered", "", "", "disabled"},
		{"feat/removed", "registered", "", "", "removes"},
		{MainBranch, "hosted", "http://v2", "own", ""},
		{"feat/plain", "hosted", "http://v2", "own", ""},
		{"feat/own", "hosted", "http://own-hosted", "common", ""},
		{"feat/pinned", "hosted", "http://v1", "own", ""},
		{"feat/ruled", "hosted", "http://v3", "own", ""},
		{"feat/gone", "hosted", "", "", `"v0"`},
		{MainBranch, "static", "http://mro-static", "common", ""},
		{"feat/plain", "other", "http://other", "common", ""},
		{MainBranch, "unknown", "", "", "no active function runtime"},
	} {
		rt, err := f.runtime(ctx, "mro", c.branch, c.runtime)
		if c.failure != "" {
			if err == nil || !strings.Contains(err.Error(), c.failure) {
				t.Errorf("%s on %s: %+v %v, want an error with %s", c.runtime, c.branch, rt, err, c.failure)
			}
			continue
		}
		if err != nil || rt.URL != c.url || rt.Token != c.token {
			t.Errorf("%s on %s: %+v %v, want %s with token %q", c.runtime, c.branch, rt, err, c.url, c.token)
		}
	}
}
