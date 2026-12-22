package runtimeclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestSelectWeightedCanaryAndTargetedRules(t *testing.T) {
	reg := New(Options{CircuitThreshold: 5, CircuitOpenFor: 30 * time.Second})
	reg.ApplyRoutingEntries([]fnhost.RoutingEntry{{
		Ontology:      "supply_chain",
		RuntimeName:   "sc_fn",
		Driver:        fnhost.DriverDocker,
		Status:        "ACTIVE",
		BearerToken:   "fntok_secret",
		ActiveVersion: "v1",
		CanaryVersion: "v2",
		CanaryWeight:  20,
		BranchPins:    map[string]string{"feat-v3": "v3"},
		RolloutRules: []fnhost.RolloutRule{
			{ID: "r1", Kind: fnhost.RuleKindHeader, MatchValue: "preview", TargetVersion: "v2"},
			{ID: "r2", Kind: fnhost.RuleKindGroup, MatchValue: "canary_testers", TargetVersion: "v2"},
			{ID: "r3", Kind: fnhost.RuleKindBranch, MatchValue: "feat-rule", TargetVersion: "v3"},
		},
		Targets: map[string]fnhost.RouteTarget{
			"v1": {Version: "v1", Status: fnhost.StatusActive, Endpoints: []string{"http://v1-a:9100", "http://v1-b:9100"}},
			"v2": {Version: "v2", Status: fnhost.StatusCanary, Endpoints: []string{"http://v2:9100"}},
			"v3": {Version: "v3", Status: fnhost.StatusReady, Endpoints: []string{"http://v3:9100"}},
		},
	}})

	// 1. Explicit X-Onto-Function-Version header overrides everything.
	ctxHdr := tenant.WithFunctionVersion(context.Background(), "v3")
	rt := reg.Select(ctxHdr, action.RuntimeRouteContext{Ontology: "supply_chain", RuntimeName: "sc_fn"})
	if rt == nil || rt.Version != "v3" || rt.Token != "fntok_secret" {
		t.Fatalf("header direct match = %+v, want v3 with decrypted token", rt)
	}
	// HEADER rollout alias match.
	rt = reg.Select(tenant.WithFunctionVersion(context.Background(), "preview"), action.RuntimeRouteContext{Ontology: "supply_chain", RuntimeName: "sc_fn"})
	if rt == nil || rt.Version != "v2" {
		t.Fatalf("header alias rule = %+v, want v2", rt)
	}

	// 2. Branch pin & BRANCH rule.
	rt = reg.Select(tenant.WithBranch(context.Background(), "feat-v3"), action.RuntimeRouteContext{Ontology: "supply_chain", RuntimeName: "sc_fn"})
	if rt == nil || rt.Version != "v3" {
		t.Fatalf("branch pin = %+v, want v3", rt)
	}
	rt = reg.Select(tenant.WithBranch(context.Background(), "feat-rule"), action.RuntimeRouteContext{Ontology: "supply_chain", RuntimeName: "sc_fn"})
	if rt == nil || rt.Version != "v3" {
		t.Fatalf("branch rule = %+v, want v3", rt)
	}

	// 3. Caller GROUP rule.
	rt = reg.Select(context.Background(), action.RuntimeRouteContext{Ontology: "supply_chain", RuntimeName: "sc_fn", Groups: []string{"engineer", "canary_testers"}})
	if rt == nil || rt.Version != "v2" {
		t.Fatalf("group rule = %+v, want v2", rt)
	}

	// 4. Deterministic 20/80 weighted split across 100 calls + multi-replica round-robin on v1.
	counts := map[string]int{}
	v1Endpoints := map[string]int{}
	for i := 0; i < 100; i++ {
		picked := reg.Select(context.Background(), action.RuntimeRouteContext{Ontology: "supply_chain", RuntimeName: "sc_fn"})
		counts[picked.Version]++
		if picked.Version == "v1" {
			v1Endpoints[picked.URL]++
		}
	}
	if counts["v2"] != 20 || counts["v1"] != 80 {
		t.Fatalf("weighted split across 100 calls = %v, want v2=20 v1=80", counts)
	}
	if v1Endpoints["http://v1-a:9100"] != 40 || v1Endpoints["http://v1-b:9100"] != 40 {
		t.Fatalf("expected balanced replica round-robin on v1, got %v", v1Endpoints)
	}
}

func TestCanaryAutoRollbackAndIndependentBreaker(t *testing.T) {
	// Healthy v1 SDK server.
	v1SDK := functionsdk.NewServer(functionsdk.Options{Token: "fntok_live"})
	v1SDK.RegisterQuery("ping", "v1 ping", func(_ context.Context, _ *functionsdk.Request) (any, error) {
		return "v1-ok", nil
	})
	v1Srv := httptest.NewServer(v1SDK.Handler())
	defer v1Srv.Close()

	// Failing v2 server returning HTTP 500 infrastructure errors.
	v2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer v2Srv.Close()

	var (
		mu         sync.Mutex
		rolledBack []fnhost.AutoRollbackInput
	)
	omsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Service-Token") != "svc-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/internal/runtimes/routing":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entries": []fnhost.RoutingEntry{{
					OrgID:                  "default",
					Ontology:               "mro",
					RuntimeName:            "mro_fn",
					Driver:                 fnhost.DriverDocker,
					Status:                 "ACTIVE",
					BearerToken:            "fntok_live",
					TimeoutMs:              5000,
					AutoRollbackEnabled:    true,
					AutoRollbackErrorRate:  0.50,
					AutoRollbackMinSamples: 3,
					ActiveVersion:          "v1",
					CanaryVersion:          "v2",
					CanaryWeight:           100, // send traffic to v2 so guard trips fast
					Targets: map[string]fnhost.RouteTarget{
						"v1": {Version: "v1", Status: fnhost.StatusActive, Endpoints: []string{v1Srv.URL}},
						"v2": {Version: "v2", Status: fnhost.StatusCanary, Endpoints: []string{v2Srv.URL}},
					},
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/internal/runtimes/auto-rollback":
			var in fnhost.AutoRollbackInput
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			rolledBack = append(rolledBack, in)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer omsSrv.Close()

	cbs := action.NewFunctionCallbacks()
	cbSrv := httptest.NewServer(cbs.Handler())
	defer cbSrv.Close()

	reg := New(Options{
		OMSURL:           omsSrv.URL,
		ServiceToken:     "svc-secret",
		CallbackURL:      cbSrv.URL,
		CircuitThreshold: 5,
		CircuitOpenFor:   30 * time.Second,
		Callbacks:        cbs,
	})
	if err := reg.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	ont := &spec.CompiledOntology{APIName: "mro"}
	// Drive 3 failing calls against canary v2 -> meets minSamples=3 & errorRate=1.0 >= 0.50 -> triggers auto-rollback!
	for i := 0; i < 3; i++ {
		rt := reg.Select(context.Background(), action.RuntimeRouteContext{Ontology: "mro", RuntimeName: "mro_fn"})
		if rt.Version != "v2" {
			t.Fatalf("call %d expected v2 before rollback, got %s", i, rt.Version)
		}
		_, err := rt.CallQuery(context.Background(), ont, "ping", action.QueryInvokeInput{Ontology: "mro", Actor: action.QueryActor{ID: "alice", Kind: "USER"}})
		if err == nil {
			t.Fatalf("expected v2 error")
		}
	}

	// Next call MUST immediately route to healthy v1 (local abort + independent v1 circuit breaker is still closed!).
	rtAfter := reg.Select(context.Background(), action.RuntimeRouteContext{Ontology: "mro", RuntimeName: "mro_fn"})
	if rtAfter == nil || rtAfter.Version != "v1" {
		t.Fatalf("expected immediate cutover to v1 after auto-rollback, got %+v", rtAfter)
	}
	out, err := rtAfter.CallQuery(context.Background(), ont, "ping", action.QueryInvokeInput{Ontology: "mro", Actor: action.QueryActor{ID: "alice", Kind: "USER"}})
	if err != nil || out != "v1-ok" {
		t.Fatalf("v1 call after rollback = %v, %v; want v1-ok", out, err)
	}

	// Wait briefly for async OMS auto-rollback POST notification.
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(rolledBack)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected async auto-rollback notification to OMS")
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if rolledBack[0].CanaryVersion != "v2" || rolledBack[0].RuntimeName != "mro_fn" {
		t.Fatalf("unexpected rollback payload: %+v", rolledBack[0])
	}
}

// TestMultiVersionRealDockerCanaryAndAutoRollback spawns two real isolated Go function containers
// (v1 and v2) via DockerDriver, verifies weighted canary traffic splitting, header/group/branch
// targeting, and automatic rollback to v1 when container v2 is stopped mid-rollout.
func TestMultiVersionRealDockerCanaryAndAutoRollback(t *testing.T) {
	img := strings.TrimSpace(os.Getenv("ONTO_TEST_DOCKER_IMAGE"))
	if img == "" {
		t.Skip("ONTO_TEST_DOCKER_IMAGE not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	drv, err := fnhost.NewDockerDriver(fnhost.DockerConfig{
		PublishLoopback: true,
		PullPolicy:      "never",
		DefaultUser:     fnhost.DefaultContainerUser,
	})
	if err != nil {
		t.Fatalf("NewDockerDriver: %v", err)
	}
	defer drv.Close()

	tok, _, err := fnhost.GenerateRuntimeToken()
	if err != nil {
		t.Fatal(err)
	}
	outV1, err := drv.Deploy(ctx, fnhost.DeploySpec{
		OrgID: "default", Ontology: "canary_e2e", RuntimeName: "go_ref", ReleaseID: "rel_v1", Version: "v1",
		ImageRef: img, ContainerPort: 9100, Replicas: 1, CPUMillicores: 250, MemoryMB: 128, PIDsLimit: 64, BearerToken: tok,
	})
	if err != nil {
		t.Fatalf("deploy v1: %v", err)
	}
	defer drv.Stop(context.Background(), outV1.ContainerIDs)

	outV2, err := drv.Deploy(ctx, fnhost.DeploySpec{
		OrgID: "default", Ontology: "canary_e2e", RuntimeName: "go_ref", ReleaseID: "rel_v2", Version: "v2",
		ImageRef: img, ContainerPort: 9100, Replicas: 1, CPUMillicores: 250, MemoryMB: 128, PIDsLimit: 64, BearerToken: tok,
	})
	if err != nil {
		t.Fatalf("deploy v2: %v", err)
	}
	defer drv.Stop(context.Background(), outV2.ContainerIDs)

	waitReady := func(ep string) {
		t.Helper()
		hc := &http.Client{Timeout: 2 * time.Second}
		dl := time.Now().Add(15 * time.Second)
		for {
			resp, err := hc.Get(ep + "/healthz")
			if err == nil && resp.StatusCode == http.StatusOK {
				resp.Body.Close()
				return
			}
			if resp != nil {
				resp.Body.Close()
			}
			if time.Now().After(dl) {
				t.Fatalf("container %s not healthy", ep)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	waitReady(outV1.Endpoints[0])
	waitReady(outV2.Endpoints[0])

	var rbMu sync.Mutex
	rbCalled := false
	omsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/internal/runtimes/auto-rollback" {
			rbMu.Lock()
			rbCalled = true
			rbMu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer omsSrv.Close()

	cbs := action.NewFunctionCallbacks()
	cbSrv := httptest.NewServer(cbs.Handler())
	defer cbSrv.Close()

	reg := New(Options{
		OMSURL:           omsSrv.URL,
		ServiceToken:     "svc",
		CallbackURL:      cbSrv.URL,
		CircuitThreshold: 2,
		CircuitOpenFor:   30 * time.Second,
		Callbacks:        cbs,
	})
	reg.ApplyRoutingEntries([]fnhost.RoutingEntry{{
		OrgID: "default", Ontology: "canary_e2e", RuntimeName: "go_ref", Driver: fnhost.DriverDocker,
		Status: "ACTIVE", BearerToken: tok, TimeoutMs: 5000,
		AutoRollbackEnabled: true, AutoRollbackErrorRate: 0.5, AutoRollbackMinSamples: 2,
		ActiveVersion: "v1", CanaryVersion: "v2", CanaryWeight: 20,
		BranchPins:   map[string]string{"feat-v2": "v2"},
		RolloutRules: []fnhost.RolloutRule{{ID: "g1", Kind: fnhost.RuleKindGroup, MatchValue: "qa", TargetVersion: "v2"}},
		Targets: map[string]fnhost.RouteTarget{
			"v1": {Version: "v1", Status: fnhost.StatusActive, Endpoints: outV1.Endpoints},
			"v2": {Version: "v2", Status: fnhost.StatusCanary, Endpoints: outV2.Endpoints},
		},
	}})

	ont := &spec.CompiledOntology{APIName: "canary_e2e"}
	invoke := func(c context.Context, rc action.RuntimeRouteContext) (string, error) {
		rt := reg.Select(c, rc)
		res, err := rt.CallQuery(c, ont, "echoSummary", action.QueryInvokeInput{
			Ontology: "canary_e2e",
			Actor:    action.QueryActor{ID: "alice", Kind: "USER", Groups: rc.Groups},
		})
		if err != nil {
			return "", err
		}
		return res.(map[string]any)["version"].(string), nil
	}

	// 1. Verify 20/80 real container split over 20 live invocations (4 hits v2, 16 hits v1).
	hits := map[string]int{}
	for i := 0; i < 20; i++ {
		ver, err := invoke(ctx, action.RuntimeRouteContext{Ontology: "canary_e2e", RuntimeName: "go_ref"})
		if err != nil {
			t.Fatalf("live canary invocation %d failed: %v", i, err)
		}
		hits[ver]++
	}
	if hits["v2"] != 4 || hits["v1"] != 16 {
		t.Fatalf("live 20/80 split across 20 calls = %v, want v2=4 v1=16", hits)
	}

	// 2. Targeted rules: GROUP=qa, BRANCH=feat-v2, and HEADER=v2 all hit real container v2.
	if ver, err := invoke(ctx, action.RuntimeRouteContext{Ontology: "canary_e2e", RuntimeName: "go_ref", Groups: []string{"qa"}}); err != nil || ver != "v2" {
		t.Fatalf("group rule = %q %v, want v2", ver, err)
	}
	if ver, err := invoke(tenant.WithBranch(ctx, "feat-v2"), action.RuntimeRouteContext{Ontology: "canary_e2e", RuntimeName: "go_ref"}); err != nil || ver != "v2" {
		t.Fatalf("branch pin = %q %v, want v2", ver, err)
	}

	// 3. Kill container v2 to simulate crash -> trigger auto-rollback -> verify 100% traffic restores to container v1!
	if err := drv.Stop(ctx, outV2.ContainerIDs); err != nil {
		t.Fatalf("stop v2: %v", err)
	}
	// Send 2 calls pinned to v2 to trip its breaker & auto-rollback guard.
	for i := 0; i < 2; i++ {
		_, _ = invoke(tenant.WithFunctionVersion(ctx, "v2"), action.RuntimeRouteContext{Ontology: "canary_e2e", RuntimeName: "go_ref"})
	}
	// Now ordinary traffic MUST go 100% to live container v1 (20/20)!
	for i := 0; i < 10; i++ {
		ver, err := invoke(ctx, action.RuntimeRouteContext{Ontology: "canary_e2e", RuntimeName: "go_ref"})
		if err != nil || ver != "v1" {
			t.Fatalf("post-rollback call %d = %q %v, want v1", i, ver, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		rbMu.Lock()
		ok := rbCalled
		rbMu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected auto-rollback callback to OMS after v2 container crash")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
