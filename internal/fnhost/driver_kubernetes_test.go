package fnhost

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKubernetesDriverDeployHealthLogsStop(t *testing.T) {
	ctx := context.Background()
	cli := fake.NewClientset()

	drv, err := NewKubernetesDriverWithClient(KubernetesConfig{
		Enabled:              true,
		Namespace:            "ontology-fn",
		ServiceAccount:       "fn-runner",
		ImagePullSecrets:     []string{"ghcr-creds"},
		NetworkPolicy:        true,
		ClusterDomain:        "cluster.local",
		AllowedImagePrefixes: []string{"ghcr.io/z-fenix/"},
		DefaultUser:          "65532:65532",
		PullPolicy:           "always",
	}, cli)
	if err != nil {
		t.Fatalf("NewKubernetesDriverWithClient: %v", err)
	}
	if drv.Kind() != DriverKubernetes {
		t.Fatalf("Kind() = %q, want %q", drv.Kind(), DriverKubernetes)
	}

	// Disallowed image prefix must be rejected before creating any cluster resource.
	if _, err := drv.Deploy(ctx, DeploySpec{
		OrgID: "default", Ontology: "mro", RuntimeName: "mro_fn", ReleaseID: "rel_bad", Version: "v1",
		ImageRef: "docker.io/untrusted/fn:v1", ContainerPort: 9100,
	}); err == nil || !strings.Contains(err.Error(), "allowed prefix") {
		t.Fatalf("expected image allowlist error, got %v", err)
	}

	// Deploy valid immutable release.
	out, err := drv.Deploy(ctx, DeploySpec{
		OrgID:          "default",
		Ontology:       "mro",
		RuntimeName:    "mro_fn",
		ReleaseID:      "fnrel_001",
		Version:        "v1.2.0",
		ImageRef:       "ghcr.io/z-fenix/mro-fn:v1.2.0",
		ContainerPort:  9101,
		Replicas:       2,
		CPUMillicores:  500,
		MemoryMB:       256,
		MaxConcurrency: 16,
		BearerToken:    "tok_secret_123",
		Env:            map[string]string{"ERP_ENV": "prod"},
	})
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if len(out.ContainerIDs) != 1 || !strings.HasPrefix(out.ContainerIDs[0], "k8s:ontology-fn/") {
		t.Fatalf("unexpected containerIDs: %v", out.ContainerIDs)
	}
	ns, resName, ok := parseK8sHandle(out.ContainerIDs[0])
	if !ok || ns != "ontology-fn" {
		t.Fatalf("parseK8sHandle(%q) failed", out.ContainerIDs[0])
	}
	wantEndpoint := "http://" + resName + ".ontology-fn.svc.cluster.local:9101"
	if len(out.Endpoints) != 1 || out.Endpoints[0] != wantEndpoint {
		t.Fatalf("endpoints = %v, want [%s]", out.Endpoints, wantEndpoint)
	}

	// Verify Secret is immutable and carries bearer token + custom env.
	sec, err := cli.CoreV1().Secrets(ns).Get(ctx, resName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get secret: %v", err)
	}
	if sec.Immutable == nil || !*sec.Immutable {
		t.Fatalf("expected immutable Secret")
	}
	if sec.StringData["ONTO_FUNCTION_RUNTIME_TOKEN"] != "tok_secret_123" || sec.StringData["ERP_ENV"] != "prod" {
		t.Fatalf("unexpected secret StringData: %v", sec.StringData)
	}

	// Verify NetworkPolicy denies all egress but the callbacks (see TestHostedFunctionsReachOnlyTheCallbackPorts) and all
	// ingress but that of the platform.
	np, err := cli.NetworkingV1().NetworkPolicies(ns).Get(ctx, resName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get network policy: %v", err)
	}
	if len(np.Spec.PolicyTypes) != 2 || len(np.Spec.Egress) != 1 || len(np.Spec.Ingress) != 1 {
		t.Fatalf("unexpected NetworkPolicy spec: %+v", np.Spec)
	}

	// Verify Deployment hardening (non-root, readOnlyRootFilesystem, drop ALL, no SA token mount, imagePullSecret).
	dep, err := cli.AppsV1().Deployments(ns).Get(ctx, resName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 2 {
		t.Fatalf("replicas = %v, want 2", dep.Spec.Replicas)
	}
	podSpec := dep.Spec.Template.Spec
	if podSpec.AutomountServiceAccountToken == nil || *podSpec.AutomountServiceAccountToken {
		t.Fatalf("expected AutomountServiceAccountToken=false")
	}
	if len(podSpec.ImagePullSecrets) != 1 || podSpec.ImagePullSecrets[0].Name != "ghcr-creds" {
		t.Fatalf("unexpected imagePullSecrets: %+v", podSpec.ImagePullSecrets)
	}
	ctr := podSpec.Containers[0]
	if ctr.ImagePullPolicy != corev1.PullAlways {
		t.Fatalf("imagePullPolicy = %q, want Always", ctr.ImagePullPolicy)
	}
	if ctr.SecurityContext == nil || ctr.SecurityContext.ReadOnlyRootFilesystem == nil || !*ctr.SecurityContext.ReadOnlyRootFilesystem ||
		ctr.SecurityContext.AllowPrivilegeEscalation == nil || *ctr.SecurityContext.AllowPrivilegeEscalation ||
		ctr.SecurityContext.RunAsUser == nil || *ctr.SecurityContext.RunAsUser != 65532 {
		t.Fatalf("container SecurityContext not hardened: %+v", ctr.SecurityContext)
	}
	if ctr.SecurityContext.Capabilities == nil || len(ctr.SecurityContext.Capabilities.Drop) != 1 || ctr.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("expected Capabilities.Drop=[ALL], got %+v", ctr.SecurityContext.Capabilities)
	}

	// Verify Service exposes ClusterIP on port 9101.
	svc, err := cli.CoreV1().Services(ns).Get(ctx, resName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get service: %v", err)
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP || len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 9101 {
		t.Fatalf("unexpected Service spec: %+v", svc.Spec)
	}

	// InspectHealth transitions UNHEALTHY -> DEGRADED -> HEALTHY as ReadyReplicas advance.
	if h, err := drv.InspectHealth(ctx, out.ContainerIDs); err != nil || h != "UNHEALTHY" {
		t.Fatalf("initial InspectHealth = (%q, %v), want UNHEALTHY", h, err)
	}
	dep.Status.ReadyReplicas = 1
	if _, err := cli.AppsV1().Deployments(ns).UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update status: %v", err)
	}
	if h, err := drv.InspectHealth(ctx, out.ContainerIDs); err != nil || h != "DEGRADED" {
		t.Fatalf("partial InspectHealth = (%q, %v), want DEGRADED", h, err)
	}
	dep.Status.ReadyReplicas = 2
	if _, err := cli.AppsV1().Deployments(ns).UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update status: %v", err)
	}
	if h, err := drv.InspectHealth(ctx, out.ContainerIDs); err != nil || h != "HEALTHY" {
		t.Fatalf("ready InspectHealth = (%q, %v), want HEALTHY", h, err)
	}

	// Logs retrieves Pod log stream cleanly through fake clientset.
	_, err = cli.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName + "-pod-0",
			Namespace: ns,
			Labels:    map[string]string{k8sResourceLabel: resName},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "function", Image: "ghcr.io/z-fenix/mro-fn:v1.2.0"}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create pod: %v", err)
	}
	logs, err := drv.Logs(ctx, out.ContainerIDs, 50)
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if logs == "" {
		t.Fatalf("expected non-empty fake pod logs")
	}

	// Stop deletes Deployment, Service, NetworkPolicy, and Secret idempotently.
	if err := drv.Stop(ctx, out.ContainerIDs); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := cli.AppsV1().Deployments(ns).Get(ctx, resName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected deployment deleted, got %v", err)
	}
	if _, err := cli.CoreV1().Services(ns).Get(ctx, resName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected service deleted, got %v", err)
	}
	if _, err := cli.NetworkingV1().NetworkPolicies(ns).Get(ctx, resName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected network policy deleted, got %v", err)
	}
	if _, err := cli.CoreV1().Secrets(ns).Get(ctx, resName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected secret deleted, got %v", err)
	}
	// Second Stop call must remain idempotent.
	if err := drv.Stop(ctx, out.ContainerIDs); err != nil {
		t.Fatalf("second Stop should be idempotent, got %v", err)
	}
}

// A function reads objects by calling back the service that runs it. It gets the IP of that pod, so it needs no DNS.
// Functions may have a namespace of their own, and a peer without a namespace means the one of the policy.
func TestHostedFunctionsReachOnlyTheCallbackPorts(t *testing.T) {
	for platform, want := range map[string]string{"ontology": "ontology", "": "ontology-fn"} {
		testHostedFunctionPeers(t, platform, want)
	}
}

func testHostedFunctionPeers(t *testing.T, platformNamespace, wantNamespace string) {
	t.Helper()
	ctx := context.Background()
	cli := fake.NewClientset()
	drv, err := NewKubernetesDriverWithClient(KubernetesConfig{Namespace: "ontology-fn", PlatformNamespace: platformNamespace, NetworkPolicy: true}, cli)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drv.Deploy(ctx, DeploySpec{OrgID: "default", Ontology: "mro", RuntimeName: "mro_fn", ReleaseID: "rel_1", Version: "v1", ImageRef: "mro-fn:v1"}); err != nil {
		t.Fatal(err)
	}
	policies, err := cli.NetworkingV1().NetworkPolicies("ontology-fn").List(ctx, metav1.ListOptions{})
	if err != nil || len(policies.Items) != 1 {
		t.Fatalf("network policies = %+v, %v; want one", policies, err)
	}
	tcp, callbacks := corev1.ProtocolTCP, intstr.FromString("callbacks")
	namespace := &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": wantNamespace}}
	want := []networkingv1.NetworkPolicyEgressRule{{
		To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: namespace, PodSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{"app.kubernetes.io/name": "ontology"},
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: "app.kubernetes.io/component", Operator: metav1.LabelSelectorOpIn, Values: []string{"action-api", "query", "oms", "automate"},
			}},
		}}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &callbacks}},
	}}
	if got := policies.Items[0].Spec.Egress; !reflect.DeepEqual(got, want) {
		t.Errorf("platform in %q: egress = %+v, want %+v", platformNamespace, got, want)
	}
	from := []networkingv1.NetworkPolicyPeer{{NamespaceSelector: namespace, PodSelector: &metav1.LabelSelector{
		MatchLabels: map[string]string{"app.kubernetes.io/name": "ontology"},
	}}}
	if got := policies.Items[0].Spec.Ingress; len(got) != 1 || !reflect.DeepEqual(got[0].From, from) {
		t.Errorf("platform in %q: ingress = %+v, want it from %+v", platformNamespace, got, from)
	}
}

// OMS runs in the namespace of the platform, which Kubernetes tells every pod.
func TestThePlatformIsInTheNamespaceOfOMS(t *testing.T) {
	podNamespaceFile = filepath.Join(t.TempDir(), "namespace")
	t.Cleanup(func() { podNamespaceFile = defaultPodNamespaceFile })
	if err := os.WriteFile(podNamespaceFile, []byte("ontology\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for given, want := range map[string]string{"ontology-fn": "ontology-fn", "": "ontology"} {
		t.Setenv("ONTO_FNHOST_K8S_NAMESPACE", given)
		if cfg := KubernetesConfigFromEnv(); cfg.Namespace != want || cfg.PlatformNamespace != "ontology" {
			t.Errorf("with ONTO_FNHOST_K8S_NAMESPACE=%q functions are in %q and the platform is in %q", given, cfg.Namespace, cfg.PlatformNamespace)
		}
	}
}

func TestKubernetesDriverRejectsRootUser(t *testing.T) {
	cli := fake.NewClientset()
	for _, bad := range []string{"0:0", "root", "1000:0", "abc:1000"} {
		if _, err := NewKubernetesDriverWithClient(KubernetesConfig{DefaultUser: bad}, cli); err == nil {
			t.Errorf("expected error for non-numeric or root user %q", bad)
		}
	}
}
