package fnhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestImageAllowlistAndNonRootValidation(t *testing.T) {
	if err := CheckImageAllowed("registry.corp.local/fn/mro:v1", []string{"registry.corp.local/fn/"}); err != nil {
		t.Fatalf("allowed prefix failed: %v", err)
	}
	if err := CheckImageAllowed("docker.io/evil/img:latest", []string{"registry.corp.local/fn/"}); err == nil {
		t.Fatalf("expected disallowed image prefix to fail")
	}
	if err := validateNonRootUser("65532:65532"); err != nil {
		t.Fatalf("valid nonroot failed: %v", err)
	}
	for _, bad := range []string{"", "0", "0:0", "root", "root:root"} {
		if err := validateNonRootUser(bad); err == nil {
			t.Errorf("expected root user %q to be rejected", bad)
		}
	}
}

func TestTokenCipherDualKeyRotation(t *testing.T) {
	k1 := make([]byte, 32)
	k2 := make([]byte, 32)
	_, _ = rand.Read(k1)
	_, _ = rand.Read(k2)

	c1 := NewTokenCipher(k1)
	tok, hint, err := GenerateRuntimeToken()
	if err != nil || !strings.HasPrefix(tok, "fntok_") || !strings.HasPrefix(hint, "fntok_...") {
		t.Fatalf("GenerateRuntimeToken = %q %q %v", tok, hint, err)
	}
	enc, nonce, err := c1.Seal(tok)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	// Rotate primary to k2 while keeping k1 as previous key.
	c2 := NewTokenCipher(k2, k1)
	got, err := c2.Open(enc, nonce)
	if err != nil || got != tok {
		t.Fatalf("dual-key Open = %q, %v; want %q", got, err, tok)
	}
}

func TestValidateContractRefs(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ActionTypes: map[string]*spec.ActionType{
			"ground": {APIName: "ground", Function: &spec.ActionFunction{Runtime: "mro_fn", Ref: "mro.ground"}},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"score": {APIName: "score", Function: spec.ActionFunction{Runtime: "mro_fn", Ref: "mro.score"}},
			"llm":   {APIName: "llm", Kind: spec.FunctionKindLLM},
			"cel":   {APIName: "cel", Expression: "1 + 1"},
		},
	}
	missing := validateContractRefs(ont, "mro_fn", []DiscoveredFunction{{Ref: "mro.ground", Kind: "action"}})
	if len(missing) != 1 || missing[0] != "mro.score" {
		t.Fatalf("missing = %v, want [mro.score]", missing)
	}
	ok := validateContractRefs(ont, "mro_fn", []DiscoveredFunction{
		{Ref: "mro.ground", Kind: "action"},
		{Ref: "mro.score", Kind: "query"},
	})
	if len(ok) != 0 {
		t.Fatalf("expected clean contract, got missing=%v", ok)
	}
}

func newSDKRuntimeServer(t *testing.T, version string, includeScore bool) *httptest.Server {
	t.Helper()
	s := functionsdk.NewServer(functionsdk.Options{})
	s.RegisterAction("mro.ground", "ground aircraft "+version, func(_ context.Context, _ *functionsdk.Request) ([]functionsdk.Edit, error) {
		return []functionsdk.Edit{}, nil
	})
	if includeScore {
		s.RegisterQuery("mro.score", "score readiness "+version, func(_ context.Context, _ *functionsdk.Request) (any, error) {
			return map[string]any{"version": version}, nil
		})
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv
}

// TestFunctionHostingLifecycleIntegration exercises the complete Postgres RLS lifecycle:
// release deploy, contract mismatch rejection, canary rollout with rules, auto-rollback,
// promotion, standby retention GC, instant rollback, token rotation, and routing snapshots.
func TestFunctionHostingLifecycleIntegration(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DB_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DB_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer pool.Close()

	// Clean any prior run artifacts in test DB.
	_, _ = pool.Exec(ctx, `DELETE FROM oms.function_package WHERE org_id = 'default' AND ontology = 'fnhost_test'`)
	_, _ = pool.Exec(ctx, `DELETE FROM oms.function_host_audit WHERE org_id = 'default' AND ontology = 'fnhost_test'`)
	_, _ = pool.Exec(ctx, `DELETE FROM oms.function_runtime WHERE org_id = 'default' AND ontology = 'fnhost_test'`)

	fake := NewFakeDriver(DriverDocker)
	v1Srv := newSDKRuntimeServer(t, "v1", true)
	v2BadSrv := newSDKRuntimeServer(t, "v2-bad", false) // missing mro.score -> must fail contract gate
	v2Srv := newSDKRuntimeServer(t, "v2", true)
	v3Srv := newSDKRuntimeServer(t, "v3", true)
	v4Srv := newSDKRuntimeServer(t, "v4", true)

	fake.EndpointsByImage["registry.local/mro-fn:v1"] = []string{v1Srv.URL}
	fake.EndpointsByImage["registry.local/mro-fn:v2-bad"] = []string{v2BadSrv.URL}
	fake.EndpointsByImage["registry.local/mro-fn:v2"] = []string{v2Srv.URL}
	fake.EndpointsByImage["registry.local/mro-fn:v3"] = []string{v3Srv.URL}
	fake.EndpointsByImage["registry.local/mro-fn:v4"] = []string{v4Srv.URL}

	ont := &spec.CompiledOntology{
		APIName: "fnhost_test",
		ActionTypes: map[string]*spec.ActionType{
			"ground": {APIName: "ground", Function: &spec.ActionFunction{Runtime: "mro_fn", Ref: "mro.ground"}},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"score": {APIName: "score", Function: spec.ActionFunction{Runtime: "mro_fn", Ref: "mro.score"}},
		},
	}

	masterKey := make([]byte, 32)
	_, _ = rand.Read(masterKey)

	svc := NewService(ServiceOptions{
		Store:           NewStore(pool),
		DockerDriver:    fake,
		ExternalDriver:  NewExternalDriver(),
		Cipher:          NewTokenCipher(masterKey),
		CompiledLoader:  func(context.Context, string, string) (*spec.CompiledOntology, error) { return ont, nil },
		ProbeTimeout:    5 * time.Second,
		ProbeInterval:   50 * time.Millisecond,
		AllowedPrefixes: []string{"registry.local/"},
	})

	maxStandby := 1
	pkg, err := svc.UpsertPackage(ctx, "fnhost_test", "mro_fn", UpdatePackageInput{
		Driver:             DriverDocker,
		Language:           "go",
		MaxStandbyReleases: &maxStandby,
	}, "alice")
	if err != nil {
		t.Fatalf("UpsertPackage: %v", err)
	}
	if pkg.RuntimeTokenHint == "" {
		t.Fatalf("expected encrypted runtime token hint on new package")
	}

	// 1. Disallowed image prefix rejected before container spawn.
	if _, err := svc.DeployRelease(ctx, "fnhost_test", "mro_fn", CreateReleaseInput{
		Version:  "v0",
		ImageRef: "docker.io/untrusted/img:latest",
	}, "alice"); apperr.As(err).Code != "IMAGE_NOT_ALLOWED" {
		t.Fatalf("expected IMAGE_NOT_ALLOWED, got %v", err)
	}

	// 2. First healthy release v1 auto-promotes to ACTIVE.
	r1, err := svc.DeployRelease(ctx, "fnhost_test", "mro_fn", CreateReleaseInput{
		Version:  "v1",
		ImageRef: "registry.local/mro-fn:v1",
		Replicas: 2,
	}, "alice")
	if err != nil || r1.Status != StatusActive || len(r1.Endpoints) != 2 {
		t.Fatalf("DeployRelease v1 = %+v, %v", r1, err)
	}

	// 3. Release missing declared contract ref fails gate and stops spawned containers.
	stoppedBefore := len(fake.StoppedIDs)
	_, err = svc.DeployRelease(ctx, "fnhost_test", "mro_fn", CreateReleaseInput{
		Version:  "v2-bad",
		ImageRef: "registry.local/mro-fn:v2-bad",
	}, "alice")
	if apperr.As(err).Code != "FUNCTION_CONTRACT_MISMATCH" {
		t.Fatalf("expected FUNCTION_CONTRACT_MISMATCH, got %v", err)
	}
	if len(fake.StoppedIDs) <= stoppedBefore {
		t.Fatalf("expected failed release containers to be stopped and cleaned up")
	}

	// 4. Deploy healthy v2 (stays READY because v1 is ACTIVE), then start 25% canary + GROUP/BRANCH rules.
	r2, err := svc.DeployRelease(ctx, "fnhost_test", "mro_fn", CreateReleaseInput{
		Version:  "v2",
		ImageRef: "registry.local/mro-fn:v2",
	}, "alice")
	if err != nil || r2.Status != StatusReady {
		t.Fatalf("DeployRelease v2 = %+v, %v", r2, err)
	}
	pkg, err = svc.UpdateRollout(ctx, "fnhost_test", "mro_fn", RolloutUpdateInput{
		CanaryVersion: "v2",
		CanaryWeight:  25,
		RolloutRules: []RolloutRule{
			{Kind: RuleKindGroup, MatchValue: "canary_testers", TargetVersion: "v2"},
			{Kind: RuleKindBranch, MatchValue: "feat-fn-v2", TargetVersion: "v2"},
		},
	}, "alice")
	if err != nil || pkg.CanaryWeight != 25 || pkg.CanaryRelease == nil || pkg.CanaryRelease.Version != "v2" {
		t.Fatalf("UpdateRollout = %+v, %v", pkg, err)
	}

	// 5. Internal routing snapshot includes decrypted bearer token, active v1, canary v2, and rules.
	entries, err := svc.BuildRoutingSnapshot(ctx)
	if err != nil {
		t.Fatalf("BuildRoutingSnapshot: %v", err)
	}
	var found *RoutingEntry
	for i := range entries {
		if entries[i].Ontology == "fnhost_test" && entries[i].RuntimeName == "mro_fn" {
			found = &entries[i]
		}
	}
	if found == nil || found.ActiveVersion != "v1" || found.CanaryVersion != "v2" || found.CanaryWeight != 25 || !strings.HasPrefix(found.BearerToken, "fntok_") {
		t.Fatalf("unexpected routing entry: %+v", found)
	}

	// 6. Auto-rollback clears failing canary immediately and preserves v1 ACTIVE.
	pkg, err = svc.HandleAutoRollback(ctx, AutoRollbackInput{
		OrgID:         "default",
		Ontology:      "fnhost_test",
		RuntimeName:   "mro_fn",
		CanaryVersion: "v2",
		ErrorRate:     0.35,
		SampleCount:   20,
	})
	if err != nil || pkg.CanaryReleaseID != "" || pkg.CanaryWeight != 0 {
		t.Fatalf("HandleAutoRollback = %+v, %v", pkg, err)
	}

	// 7. Promote v2 -> ACTIVE (v1 becomes STANDBY), then promote v3 -> ACTIVE (v2 STANDBY, v1 auto-retired due to maxStandby=1!).
	if _, err := svc.PromoteRelease(ctx, "fnhost_test", "mro_fn", "v2", "alice"); err != nil {
		t.Fatalf("Promote v2: %v", err)
	}
	if _, err := svc.DeployRelease(ctx, "fnhost_test", "mro_fn", CreateReleaseInput{
		Version: "v3", ImageRef: "registry.local/mro-fn:v3", PromoteImmediately: true,
	}, "alice"); err != nil {
		t.Fatalf("Deploy & promote v3: %v", err)
	}
	rels, err := svc.ListReleases(ctx, "fnhost_test", "mro_fn")
	if err != nil {
		t.Fatalf("ListReleases: %v", err)
	}
	statusByVer := map[string]string{}
	for _, r := range rels {
		statusByVer[r.Version] = r.Status
	}
	if statusByVer["v3"] != StatusActive || statusByVer["v2"] != StatusStandby || statusByVer["v1"] != StatusRetired {
		t.Fatalf("standby retention statuses = %v, want v3=ACTIVE v2=STANDBY v1=RETIRED", statusByVer)
	}

	// 8. Instant rollback from v3 back to warm STANDBY v2.
	pkg, err = svc.Rollback(ctx, "fnhost_test", "mro_fn", RollbackInput{Reason: "latency spike"}, "alice", false)
	if err != nil || pkg.ActiveRelease == nil || pkg.ActiveRelease.Version != "v2" {
		t.Fatalf("Rollback to v2 = %+v, %v", pkg, err)
	}

	// 9. Cannot retire ACTIVE release v2 (409 RELEASE_IN_USE).
	if _, err := svc.RetireRelease(ctx, "fnhost_test", "mro_fn", "v2", "alice"); apperr.As(err).Code != "RELEASE_IN_USE" {
		t.Fatalf("expected RELEASE_IN_USE, got %v", err)
	}

	// 10. Logs and token rotation.
	logs, err := svc.GetReleaseLogs(ctx, "fnhost_test", "mro_fn", "v2", 50)
	if err != nil || !strings.Contains(logs, "started") {
		t.Fatalf("GetReleaseLogs = %q, %v", logs, err)
	}
	oldHint := pkg.RuntimeTokenHint
	pkg, err = svc.RotateToken(ctx, "fnhost_test", "mro_fn", "alice")
	if err != nil || pkg.RuntimeTokenHint == "" || pkg.RuntimeTokenHint == oldHint {
		t.Fatalf("RotateToken hint = %q (was %q), err=%v", pkg.RuntimeTokenHint, oldHint, err)
	}

	// 11. Deploy v4 for audit completeness and verify audit events recorded.
	_, _ = svc.DeployRelease(ctx, "fnhost_test", "mro_fn", CreateReleaseInput{Version: "v4", ImageRef: "registry.local/mro-fn:v4"}, "alice")
	audits, err := svc.ListAudit(ctx, "fnhost_test", "mro_fn", 50)
	if err != nil || len(audits) < 6 {
		t.Fatalf("expected >=6 audit events, got %d (%v)", len(audits), err)
	}
}

// TestDockerDriverRealIsolatedContainer verifies DockerDriver against a real local Docker/Podman
// daemon when ONTO_TEST_DOCKER_IMAGE is set (e.g. ontology-runtime-go:test built from runtimes/go/Dockerfile).
func TestDockerDriverRealIsolatedContainer(t *testing.T) {
	img := strings.TrimSpace(os.Getenv("ONTO_TEST_DOCKER_IMAGE"))
	if img == "" {
		t.Skip("ONTO_TEST_DOCKER_IMAGE not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	drv, err := NewDockerDriver(DockerConfig{
		PublishLoopback: true,
		PullPolicy:      "never",
		DefaultUser:     DefaultContainerUser,
	})
	if err != nil {
		t.Fatalf("NewDockerDriver: %v", err)
	}
	defer drv.Close()
	if err := drv.Ping(ctx); err != nil {
		t.Fatalf("docker daemon ping failed: %v", err)
	}

	tok, _, err := GenerateRuntimeToken()
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := drv.Deploy(ctx, DeploySpec{
		OrgID:          "default",
		Ontology:       "docker_test",
		RuntimeName:    "go_ref",
		ReleaseID:      "fnrel_dockertest",
		Version:        "v1",
		ImageRef:       img,
		ContainerPort:  9100,
		Replicas:       1,
		CPUMillicores:  250,
		MemoryMB:       128,
		PIDsLimit:      64,
		MaxConcurrency: 8,
		BearerToken:    tok,
	})
	if err != nil {
		t.Fatalf("Deploy real container: %v", err)
	}
	defer func() {
		if err := drv.Stop(context.Background(), outcome.ContainerIDs); err != nil {
			t.Errorf("cleanup Stop failed: %v", err)
		}
	}()

	if len(outcome.ContainerIDs) != 1 || len(outcome.Endpoints) != 1 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}

	// Verify hardened container security spec via Docker inspect.
	insp, err := drv.cli.ContainerInspect(ctx, outcome.ContainerIDs[0])
	if err != nil {
		t.Fatalf("ContainerInspect: %v", err)
	}
	if !insp.HostConfig.ReadonlyRootfs {
		t.Errorf("expected ReadonlyRootfs=true")
	}
	if insp.Config.User != DefaultContainerUser {
		t.Errorf("expected non-root User=%s, got %q", DefaultContainerUser, insp.Config.User)
	}
	if len(insp.HostConfig.CapDrop) == 0 || insp.HostConfig.CapDrop[0] != "ALL" {
		t.Errorf("expected CapDrop=[ALL], got %v", insp.HostConfig.CapDrop)
	}

	// Wait for /healthz on loopback endpoint.
	httpCli := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if err := probeEndpointHealth(ctx, httpCli, outcome.Endpoints[0]); err == nil {
			break
		} else if time.Now().After(deadline) {
			logs, _ := drv.Logs(ctx, outcome.ContainerIDs, 50)
			t.Fatalf("container healthz never became ready: %v\nlogs:\n%s", err, logs)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Verify GET /functions returns manifest and POST /functions/echoSummary requires the injected bearer token.
	manResp, err := httpCli.Get(outcome.Endpoints[0] + "/functions")
	if err != nil {
		t.Fatalf("GET /functions: %v", err)
	}
	manResp.Body.Close()
	if manResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on GET /functions, got %d", manResp.StatusCode)
	}

	unauthReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, outcome.Endpoints[0]+"/functions/echoSummary", bytes.NewReader([]byte(`{}`)))
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthResp, err := httpCli.Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth POST /functions/echoSummary: %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token on POST /functions/echoSummary, got %d", unauthResp.StatusCode)
	}

	// Invoke POST /functions/echoSummary with the injected token.
	bodyBytes, _ := json.Marshal(map[string]any{
		"ref":      "echoSummary",
		"kind":     "query",
		"ontology": "docker_test",
		"actor":    map[string]any{"id": "alice", "kind": "USER"},
		"params":   map[string]any{"hello": "container"},
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, outcome.Endpoints[0]+"/functions/echoSummary", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpCli.Do(req)
	if err != nil {
		t.Fatalf("POST /functions/echoSummary: %v", err)
	}
	defer resp.Body.Close()
	var res struct {
		Output map[string]any `json:"output"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.StatusCode != http.StatusOK || res.Output["runtime"] != "go" || res.Output["version"] != "v1" {
		t.Fatalf("unexpected container response (%d): %+v", resp.StatusCode, res)
	}

	// Verify container log streaming works cleanly.
	logs, err := drv.Logs(ctx, outcome.ContainerIDs, 50)
	if err != nil || !strings.Contains(logs, "go function runtime listening") {
		t.Fatalf("expected listening log line, got err=%v logs=%q", err, logs)
	}
}
