package fnhost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func TestKubernetesDriverComputeModuleTokenVolumeAndRotation(t *testing.T) {
	ctx := context.Background()
	cli := fake.NewClientset()

	drv, err := NewKubernetesDriverWithClient(KubernetesConfig{
		Enabled:       true,
		Namespace:     "ontology-cm",
		NetworkPolicy: true,
		ClusterDomain: "cluster.local",
		DefaultUser:   "65532:65532",
	}, cli)
	if err != nil {
		t.Fatalf("NewKubernetesDriverWithClient: %v", err)
	}

	out, err := drv.Deploy(ctx, DeploySpec{
		OrgID:            "default",
		Ontology:         "mro",
		RuntimeName:      "route-solver",
		ReleaseID:        "cmdep_01",
		Version:          "live",
		ImageRef:         "ghcr.io/z-fenix/route-solver:v1",
		ContainerPort:    8080,
		Replicas:         2,
		CPUMillicores:    1000,
		MemoryMB:         1024,
		IsComputeModule:  true,
		TokenFileContent: "jwt-initial-token",
		HealthPath:       "/readyz",
	})
	if err != nil {
		t.Fatalf("Deploy compute module: %v", err)
	}
	ns, resName, ok := parseK8sHandle(out.ContainerIDs[0])
	if !ok || ns != "ontology-cm" {
		t.Fatalf("unexpected handle: %v", out.ContainerIDs)
	}

	// Token secret must be mutable and hold initial token.
	tokSec, err := cli.CoreV1().Secrets(ns).Get(ctx, resName+"-token", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get token secret: %v", err)
	}
	if tokSec.Immutable != nil && *tokSec.Immutable {
		t.Fatalf("compute module token secret must be mutable for hot rotation")
	}
	if tokSec.StringData["token"] != "jwt-initial-token" {
		t.Fatalf("initial token = %q, want jwt-initial-token", tokSec.StringData["token"])
	}

	// Deployment must mount /var/run/ontology read-only and expose ONTO_COMPUTE_TOKEN_FILE.
	dep, err := cli.AppsV1().Deployments(ns).Get(ctx, resName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	ctr := dep.Spec.Template.Spec.Containers[0]
	foundMount := false
	for _, vm := range ctr.VolumeMounts {
		if vm.MountPath == ComputeTokenMountDir && vm.ReadOnly {
			foundMount = true
		}
	}
	if !foundMount {
		t.Fatalf("expected read-only mount at %s, got %+v", ComputeTokenMountDir, ctr.VolumeMounts)
	}
	if ctr.ReadinessProbe.HTTPGet.Path != "/readyz" {
		t.Fatalf("readiness probe path = %q, want /readyz", ctr.ReadinessProbe.HTTPGet.Path)
	}

	// Hot-rotate token via UpdateTokenFile.
	if err := drv.UpdateTokenFile(ctx, out.ContainerIDs, "jwt-rotated-token-2"); err != nil {
		t.Fatalf("UpdateTokenFile: %v", err)
	}
	tokSec, err = cli.CoreV1().Secrets(ns).Get(ctx, resName+"-token", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get rotated token secret: %v", err)
	}
	if string(tokSec.Data["token"]) != "jwt-rotated-token-2" {
		t.Fatalf("rotated token = %q, want jwt-rotated-token-2", string(tokSec.Data["token"]))
	}

	// Stop cleans up both main and token secrets.
	if err := drv.Stop(ctx, out.ContainerIDs); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := cli.CoreV1().Secrets(ns).Get(ctx, resName+"-token", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected token secret deleted after Stop, got %v", err)
	}
}

func TestComputeModuleLifecycleRotationSelfHealAndRevocationIntegration(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "default")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	defer pool.Close()

	const ont = "cm_lifecycle_test"
	_, _ = pool.Exec(ctx, `DELETE FROM oms.compute_module WHERE org_id = 'default' AND ontology = $1`, ont)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM oms.compute_module WHERE org_id = 'default' AND ontology = $1`, ont)
	})

	var healthy atomic.Bool
	healthy.Store(true)
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" && healthy.Load() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer healthSrv.Close()

	fakeDrv := NewFakeDriver(DriverDocker)
	fakeDrv.EndpointsByImage["registry.local/solver:v1"] = []string{healthSrv.URL}

	var tokenSeq atomic.Int32
	var revoked atomic.Bool
	var finOpsBlocked atomic.Bool
	now := time.Now().UTC()

	svc := NewService(ServiceOptions{
		Store:        NewStore(pool),
		DockerDriver: fakeDrv,
		ComputeTokenIssuer: func(_ context.Context, ontology, principalID, moduleName string) (string, time.Time, bool, error) {
			if revoked.Load() {
				return "", time.Time{}, true, apperr.New(http.StatusForbidden, "PRINCIPAL_INACTIVE", "revoked")
			}
			seq := tokenSeq.Add(1)
			return "jwt-short-lived-" + string(rune('0'+seq)), now.Add(15 * time.Minute), false, nil
		},
		ComputeFinOpsChecker: func(_ context.Context, ontology, moduleName string) error {
			if finOpsBlocked.Load() {
				return apperr.New(http.StatusTooManyRequests, "FINOPS_BUDGET_EXCEEDED", "compute seconds hard cap reached")
			}
			return nil
		},
	})
	svc.nowFn = func() time.Time { return now }

	// 1. Upsert + immediate start with 2 replicas.
	replicas := 2
	mod, err := svc.UpsertComputeModule(ctx, ont, "fleet-optimizer", UpsertComputeModuleInput{
		DisplayName:      "Fleet Optimizer",
		Driver:           DriverDocker,
		ImageRef:         "registry.local/solver:v1",
		ContainerPort:    8080,
		DesiredReplicas:  &replicas,
		PrincipalID:      "svc_solver",
		StartImmediately: true,
	}, "alice")
	if err != nil {
		t.Fatalf("UpsertComputeModule: %v", err)
	}
	if mod.Status != ComputeStatusRunning || len(mod.Replicas) != 2 {
		t.Fatalf("expected RUNNING with 2 replicas, got status=%s replicas=%d", mod.Status, len(mod.Replicas))
	}
	if mod.TokenExpiresAt == nil || mod.TokenRotatedAt == nil {
		t.Fatalf("expected token expiry and rotation timestamps populated")
	}

	// 2. Advance clock by 11 minutes -> reconciler accrues compute seconds & hot-rotates 15m JWT.
	now = now.Add(11 * time.Minute)
	if err := svc.ReconcileOrgComputeModulesOnce(ctx); err != nil {
		t.Fatalf("ReconcileOrgComputeModulesOnce (rotation): %v", err)
	}
	mod, err = svc.GetComputeModule(ctx, ont, "fleet-optimizer")
	if err != nil {
		t.Fatalf("GetComputeModule: %v", err)
	}
	if mod.AccumulatedComputeSeconds < 1200 {
		t.Fatalf("expected >=1200 compute seconds (2 replicas x 11m), got %.2f", mod.AccumulatedComputeSeconds)
	}
	if tokenSeq.Load() < 2 {
		t.Fatalf("expected token hot-rotation after 11m, tokenSeq=%d", tokenSeq.Load())
	}
	for _, rep := range mod.Replicas {
		if len(fakeDrv.RotatedTokens[rep.ContainerHandle]) < 2 {
			t.Fatalf("expected >=2 tokens pushed to container %s, got %v", rep.ContainerHandle, fakeDrv.RotatedTokens[rep.ContainerHandle])
		}
	}

	// 3. Simulate 2 consecutive /healthz failures -> replica self-heals on 2nd failure.
	healthy.Store(false)
	now = now.Add(30 * time.Second)
	if err := svc.ReconcileOrgComputeModulesOnce(ctx); err != nil {
		t.Fatalf("reconcile fail #1: %v", err)
	}
	mod, _ = svc.GetComputeModule(ctx, ont, "fleet-optimizer")
	if mod.Replicas[0].HealthFailures != 1 {
		t.Fatalf("healthFailures after 1st failure = %d, want 1", mod.Replicas[0].HealthFailures)
	}
	// Restore health right before 2nd probe fails -> Wait: make 2nd probe fail first; replacement starts.
	oldHandle := mod.Replicas[0].ContainerHandle
	now = now.Add(30 * time.Second)
	if err := svc.ReconcileOrgComputeModulesOnce(ctx); err != nil {
		t.Fatalf("reconcile fail #2 (self-heal): %v", err)
	}
	mod, _ = svc.GetComputeModule(ctx, ont, "fleet-optimizer")
	if mod.Replicas[0].RestartCount < 1 || mod.Replicas[0].ContainerHandle == oldHandle {
		t.Fatalf("expected replica self-heal replacement, got handle=%s restarts=%d", mod.Replicas[0].ContainerHandle, mod.Replicas[0].RestartCount)
	}
	healthy.Store(true)

	// 4. Revoke SERVICE principal -> rotation immediately stops containers and marks FAILED (PRINCIPAL_REVOKED).
	revoked.Store(true)
	if _, err := svc.RotateComputeModuleToken(ctx, ont, "fleet-optimizer", "alice"); err == nil {
		t.Fatalf("expected error on revoked principal rotation")
	}
	mod, _ = svc.GetComputeModule(ctx, ont, "fleet-optimizer")
	if mod.Status != ComputeStatusFailed || mod.StatusReason != "PRINCIPAL_REVOKED" {
		t.Fatalf("expected FAILED / PRINCIPAL_REVOKED, got %s / %s", mod.Status, mod.StatusReason)
	}

	// 5. Restore principal, trigger FinOps HARD_CAP -> StartComputeModule must fail with 429.
	revoked.Store(false)
	finOpsBlocked.Store(true)
	if _, err := svc.StartComputeModule(ctx, ont, "fleet-optimizer", "alice"); err == nil {
		t.Fatalf("expected 429 FINOPS_BUDGET_EXCEEDED")
	} else {
		appErr := apperr.As(err)
		if appErr == nil || appErr.HTTPStatus != http.StatusTooManyRequests {
			t.Fatalf("expected HTTP 429, got %v", err)
		}
	}
}
