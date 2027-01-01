package fnhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	// DefaultK8sClusterDomain is appended when forming in-cluster Service DNS endpoints.
	DefaultK8sClusterDomain = "cluster.local"
	k8sHandlePrefix         = "k8s:"
	k8sResourceLabel        = "ontology.io/release-resource"
)

// CallbackComponents are the platform components that call functions (app.kubernetes.io/component in the Helm chart). A
// function reads objects and calls webhooks through the callback port of the component that called it.
var CallbackComponents = []string{"action-api", "query", "oms", "automate"}

// KubernetesConfig configures the optional Kubernetes function hosting driver (powered by official k8s.io/client-go).
type KubernetesConfig struct {
	// Enabled activates the Kubernetes driver when true.
	Enabled bool
	// Namespace is the target Kubernetes namespace for function Deployments/Services/Secrets/NetworkPolicies.
	Namespace string
	// PlatformNamespace is the namespace of the pods that call the functions and that these call back. Blank: Namespace.
	PlatformNamespace string
	// Kubeconfig is an optional kubeconfig file path. Blank uses in-cluster ServiceAccount config.
	Kubeconfig string
	// ServiceAccount is an optional Pod serviceAccountName for hosted function Pods.
	// AutomountServiceAccountToken is always forced false so functions never receive cluster API credentials.
	ServiceAccount string
	// ImagePullSecrets optionally lists Kubernetes imagePullSecret names for private registries.
	ImagePullSecrets []string
	// NetworkPolicy creates a per-release NetworkPolicy when true (default true): only the platform may call the function,
	// and the function reaches nothing but the callback ports of CallbackComponents.
	NetworkPolicy bool
	// ClusterDomain is the cluster DNS suffix (default "cluster.local").
	ClusterDomain string
	// AllowedImagePrefixes restricts permitted OCI image references when non-empty.
	AllowedImagePrefixes []string
	// DefaultUser enforces a non-root UID:GID security context (default "65532:65532").
	DefaultUser string
	// PullPolicy controls container image pull policy: "if-not-present" (default), "always", or "never".
	PullPolicy string
}

const defaultPodNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// podNamespaceFile holds the namespace of the pod that this process runs in.
var podNamespaceFile = defaultPodNamespaceFile

// KubernetesConfigFromEnv reads ONTO_FNHOST_K8S_* and shared ONTO_FNHOST_* environment variables.
func KubernetesConfigFromEnv() KubernetesConfig {
	enabled := strings.EqualFold(strings.TrimSpace(os.Getenv("ONTO_FNHOST_K8S_ENABLED")), "true")
	platformNS := ""
	if raw, err := os.ReadFile(podNamespaceFile); err == nil {
		platformNS = strings.TrimSpace(string(raw))
	}
	ns := strings.TrimSpace(os.Getenv("ONTO_FNHOST_K8S_NAMESPACE"))
	if ns == "" {
		ns = platformNS
	}
	if ns == "" {
		ns = "default"
	}
	netPol := true
	if raw := strings.TrimSpace(os.Getenv("ONTO_FNHOST_K8S_NETWORK_POLICY")); raw != "" {
		netPol = strings.EqualFold(raw, "true") || raw == "1"
	}
	domain := strings.TrimSpace(os.Getenv("ONTO_FNHOST_K8S_CLUSTER_DOMAIN"))
	if domain == "" {
		domain = DefaultK8sClusterDomain
	}
	user := strings.TrimSpace(os.Getenv("ONTO_FNHOST_DEFAULT_USER"))
	if user == "" {
		user = DefaultContainerUser
	}
	pullPolicy := strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_FNHOST_IMAGE_PULL_POLICY")))
	if pullPolicy == "" {
		pullPolicy = "if-not-present"
	}
	return KubernetesConfig{
		Enabled:              enabled,
		Namespace:            ns,
		PlatformNamespace:    platformNS,
		Kubeconfig:           strings.TrimSpace(os.Getenv("ONTO_FNHOST_K8S_KUBECONFIG")),
		ServiceAccount:       strings.TrimSpace(os.Getenv("ONTO_FNHOST_K8S_SERVICE_ACCOUNT")),
		ImagePullSecrets:     splitCSV(os.Getenv("ONTO_FNHOST_K8S_IMAGE_PULL_SECRETS")),
		NetworkPolicy:        netPol,
		ClusterDomain:        domain,
		AllowedImagePrefixes: splitCSV(os.Getenv("ONTO_FNHOST_ALLOWED_IMAGE_PREFIXES")),
		DefaultUser:          user,
		PullPolicy:           pullPolicy,
	}
}

// KubernetesDriver orchestrates immutable versioned function releases as hardened Kubernetes
// Deployments, ClusterIP Services, immutable Secrets, and callback-only NetworkPolicies via k8s.io/client-go.
type KubernetesDriver struct {
	cfg    KubernetesConfig
	client kubernetes.Interface
	uid    int64
	gid    int64
}

// NewKubernetesDriver connects to a Kubernetes cluster using cfg.Kubeconfig or in-cluster ServiceAccount credentials.
func NewKubernetesDriver(cfg KubernetesConfig) (*KubernetesDriver, error) {
	var (
		restCfg *rest.Config
		err     error
	)
	if cfg.Kubeconfig != "" {
		restCfg, err = clientcmd.BuildConfigFromFlags("", cfg.Kubeconfig)
	} else {
		restCfg, err = rest.InClusterConfig()
	}
	if err != nil {
		return nil, fmt.Errorf("init kubernetes rest config: %w", err)
	}
	cli, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("init kubernetes clientset: %w", err)
	}
	return NewKubernetesDriverWithClient(cfg, cli)
}

// NewKubernetesDriverWithClient constructs a KubernetesDriver with an injected kubernetes.Interface (ideal for unit tests).
func NewKubernetesDriverWithClient(cfg KubernetesConfig, cli kubernetes.Interface) (*KubernetesDriver, error) {
	if cli == nil {
		return nil, fmt.Errorf("kubernetes client is required")
	}
	if cfg.Namespace == "" {
		cfg.Namespace = "default"
	}
	if cfg.PlatformNamespace == "" {
		cfg.PlatformNamespace = cfg.Namespace
	}
	if cfg.ClusterDomain == "" {
		cfg.ClusterDomain = DefaultK8sClusterDomain
	}
	if cfg.DefaultUser == "" {
		cfg.DefaultUser = DefaultContainerUser
	}
	uid, gid, err := parseNonRootUIDGID(cfg.DefaultUser)
	if err != nil {
		return nil, err
	}
	if cfg.PullPolicy == "" {
		cfg.PullPolicy = "if-not-present"
	}
	return &KubernetesDriver{cfg: cfg, client: cli, uid: uid, gid: gid}, nil
}

// Kind returns DriverKubernetes.
func (d *KubernetesDriver) Kind() string { return DriverKubernetes }

// Deploy creates an immutable Secret, optional callback-only NetworkPolicy, hardened Deployment,
// and ClusterIP Service for one immutable function release version.
func (d *KubernetesDriver) Deploy(ctx context.Context, spec DeploySpec) (DeployOutcome, error) {
	if err := CheckImageAllowed(spec.ImageRef, d.cfg.AllowedImagePrefixes); err != nil {
		return DeployOutcome{}, err
	}
	port := spec.ContainerPort
	if port <= 0 || port > 65535 {
		port = 9100
	}
	replicas := int32(spec.Replicas)
	if replicas < 1 {
		replicas = 1
	}
	if replicas > 16 {
		replicas = 16
	}
	cpuMilli := spec.CPUMillicores
	if cpuMilli <= 0 {
		cpuMilli = 500
	}
	memMB := spec.MemoryMB
	if memMB <= 0 {
		memMB = 256
	}
	ns := d.cfg.Namespace
	resName := k8sReleaseResourceName(spec.OrgID, spec.Ontology, spec.RuntimeName, spec.Version, spec.ReleaseID)
	handle := k8sHandlePrefix + ns + "/" + resName

	labels := map[string]string{
		ManagedByLabel:              ManagedByValue,
		k8sResourceLabel:            resName,
		"ontology.io/org":           sanitizeK8sLabel(spec.OrgID),
		"ontology.io/ontology":      sanitizeK8sLabel(spec.Ontology),
		"ontology.io/runtime":       sanitizeK8sLabel(spec.RuntimeName),
		"ontology.io/version":       sanitizeK8sLabel(spec.Version),
		"ontology.io/release":       sanitizeK8sLabel(spec.ReleaseID),
		"app.kubernetes.io/part-of": "ontology-functions",
	}
	selectorLabels := map[string]string{
		ManagedByLabel:   ManagedByValue,
		k8sResourceLabel: resName,
	}

	cleanup := func() {
		_ = d.Stop(context.WithoutCancel(ctx), []string{handle})
	}

	// 1. Immutable Secret carrying bearer token and resolved vault:// env variables.
	env := map[string]string{}
	if spec.BearerToken != "" {
		env["ONTO_FUNCTION_RUNTIME_TOKEN"] = spec.BearerToken
	}
	for k, v := range spec.Env {
		env[k] = v
	}
	immutable := true
	secretObj := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName,
			Namespace: ns,
			Labels:    labels,
		},
		Immutable:  &immutable,
		Type:       corev1.SecretTypeOpaque,
		StringData: env,
	}
	if _, err := d.client.CoreV1().Secrets(ns).Create(ctx, secretObj, metav1.CreateOptions{}); err != nil {
		return DeployOutcome{}, fmt.Errorf("create function secret %s/%s: %w", ns, resName, err)
	}

	tokenSecretName := resName + "-token"
	if spec.IsComputeModule {
		tokSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      tokenSecretName,
				Namespace: ns,
				Labels:    labels,
			},
			Type: corev1.SecretTypeOpaque,
			StringData: map[string]string{
				"token": spec.TokenFileContent,
			},
		}
		if _, err := d.client.CoreV1().Secrets(ns).Create(ctx, tokSecret, metav1.CreateOptions{}); err != nil {
			cleanup()
			return DeployOutcome{}, fmt.Errorf("create compute token secret %s/%s: %w", ns, tokenSecretName, err)
		}
	}

	// 2. Optional NetworkPolicy: like the --internal network of DockerDriver, it leaves only the platform reachable.
	if d.cfg.NetworkPolicy {
		tcp := corev1.ProtocolTCP
		targetPort := intstr.FromInt(port)
		callbackPort := intstr.FromString("callbacks")
		// Without a namespace, a peer means pods in the namespace of the policy, which is that of the functions.
		platform := &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: d.cfg.PlatformNamespace}}
		netPol := &networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      resName,
				Namespace: ns,
				Labels:    labels,
			},
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{MatchLabels: selectorLabels},
				PolicyTypes: []networkingv1.PolicyType{
					networkingv1.PolicyTypeIngress,
					networkingv1.PolicyTypeEgress,
				},
				Ingress: []networkingv1.NetworkPolicyIngressRule{
					{
						From: []networkingv1.NetworkPolicyPeer{
							{
								NamespaceSelector: platform,
								PodSelector: &metav1.LabelSelector{
									MatchLabels: map[string]string{"app.kubernetes.io/name": "ontology"},
								},
							},
						},
						Ports: []networkingv1.NetworkPolicyPort{
							{Protocol: &tcp, Port: &targetPort},
						},
					},
				},
				// Everything else is denied, DNS too: the callback address is the IP of the calling pod.
				Egress: func() []networkingv1.NetworkPolicyEgressRule {
					ports := []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &callbackPort}}
					if spec.IsComputeModule {
						httpPort := intstr.FromString("http")
						ports = append(ports, networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &httpPort})
					}
					rules := []networkingv1.NetworkPolicyEgressRule{
						{
							To: []networkingv1.NetworkPolicyPeer{
								{
									NamespaceSelector: platform,
									PodSelector: &metav1.LabelSelector{
										MatchLabels: map[string]string{"app.kubernetes.io/name": "ontology"},
										MatchExpressions: []metav1.LabelSelectorRequirement{
											{Key: "app.kubernetes.io/component", Operator: metav1.LabelSelectorOpIn, Values: CallbackComponents},
										},
									},
								},
							},
							Ports: ports,
						},
					}
					if spec.IsComputeModule {
						udp := corev1.ProtocolUDP
						dnsPort := intstr.FromInt(53)
						rules = append(rules, networkingv1.NetworkPolicyEgressRule{
							To: []networkingv1.NetworkPolicyPeer{
								{
									NamespaceSelector: &metav1.LabelSelector{
										MatchLabels: map[string]string{corev1.LabelMetadataName: "kube-system"},
									},
								},
							},
							Ports: []networkingv1.NetworkPolicyPort{
								{Protocol: &udp, Port: &dnsPort},
								{Protocol: &tcp, Port: &dnsPort},
							},
						})
					}
					return rules
				}(),
			},
		}
		if _, err := d.client.NetworkingV1().NetworkPolicies(ns).Create(ctx, netPol, metav1.CreateOptions{}); err != nil {
			cleanup()
			return DeployOutcome{}, fmt.Errorf("create function network policy %s/%s: %w", ns, resName, err)
		}
	}

	// 3. Hardened non-root, read-only rootfs Deployment.
	runAsNonRoot := true
	allowPrivEsc := false
	readOnlyRootFS := true
	automountSA := false
	reqCPU := resource.NewMilliQuantity(max(int64(cpuMilli/4), 50), resource.DecimalSI)
	limCPU := resource.NewMilliQuantity(int64(cpuMilli), resource.DecimalSI)
	reqMem := resource.NewQuantity(max(int64(memMB/2), 32)*1024*1024, resource.BinarySI)
	limMem := resource.NewQuantity(int64(memMB)*1024*1024, resource.BinarySI)

	envVars := []corev1.EnvVar{
		{Name: "PORT", Value: strconv.Itoa(port)},
	}
	if spec.IsComputeModule {
		envVars = append(envVars,
			corev1.EnvVar{Name: "ONTO_COMPUTE_TOKEN_FILE", Value: ComputeTokenMountPath},
			corev1.EnvVar{Name: "ONTO_TOKEN_FILE", Value: ComputeTokenMountPath},
		)
	}
	if spec.MaxConcurrency > 0 {
		envVars = append(envVars, corev1.EnvVar{Name: "ONTO_FUNCTION_MAX_CONCURRENCY", Value: strconv.Itoa(spec.MaxConcurrency)})
	}
	var envFrom []corev1.EnvFromSource
	if len(env) > 0 {
		envFrom = append(envFrom, corev1.EnvFromSource{
			SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: resName},
			},
		})
	}
	var pullSecrets []corev1.LocalObjectReference
	for _, name := range d.cfg.ImagePullSecrets {
		if n := strings.TrimSpace(name); n != "" {
			pullSecrets = append(pullSecrets, corev1.LocalObjectReference{Name: n})
		}
	}

	healthPath := strings.TrimSpace(spec.HealthPath)
	if healthPath == "" {
		healthPath = "/healthz"
	}
	probe := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: healthPath,
				Port: intstr.FromInt(port),
			},
		},
		PeriodSeconds:    5,
		TimeoutSeconds:   3,
		FailureThreshold: 3,
	}

	volMounts := []corev1.VolumeMount{
		{Name: "tmp", MountPath: "/tmp"},
	}
	vols := []corev1.Volume{
		{
			Name: "tmp",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
	}
	if spec.IsComputeModule {
		tokenMode := int32(0o444)
		volMounts = append(volMounts, corev1.VolumeMount{
			Name:      "ontology-token",
			MountPath: ComputeTokenMountDir,
			ReadOnly:  true,
		})
		vols = append(vols, corev1.Volume{
			Name: "ontology-token",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName:  tokenSecretName,
					DefaultMode: &tokenMode,
				},
			},
		})
	}

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName,
			Namespace: ns,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: selectorLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName:           d.cfg.ServiceAccount,
					AutomountServiceAccountToken: &automountSA,
					ImagePullSecrets:             pullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						RunAsUser:    &d.uid,
						RunAsGroup:   &d.gid,
						FSGroup:      &d.gid,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{
						{
							Name:            "function",
							Image:           spec.ImageRef,
							ImagePullPolicy: k8sPullPolicy(d.cfg.PullPolicy),
							Ports: []corev1.ContainerPort{
								{Name: "http", ContainerPort: int32(port), Protocol: corev1.ProtocolTCP},
							},
							Env:     envVars,
							EnvFrom: envFrom,
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    *reqCPU,
									corev1.ResourceMemory: *reqMem,
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    *limCPU,
									corev1.ResourceMemory: *limMem,
								},
							},
							ReadinessProbe: probe,
							LivenessProbe: &corev1.Probe{
								ProbeHandler:        probe.ProbeHandler,
								InitialDelaySeconds: 5,
								PeriodSeconds:       15,
								TimeoutSeconds:      3,
								FailureThreshold:    3,
							},
							SecurityContext: &corev1.SecurityContext{
								RunAsNonRoot:             &runAsNonRoot,
								RunAsUser:                &d.uid,
								RunAsGroup:               &d.gid,
								AllowPrivilegeEscalation: &allowPrivEsc,
								ReadOnlyRootFilesystem:   &readOnlyRootFS,
								Capabilities: &corev1.Capabilities{
									Drop: []corev1.Capability{"ALL"},
								},
							},
							VolumeMounts: volMounts,
						},
					},
					Volumes: vols,
				},
			},
		},
	}
	if _, err := d.client.AppsV1().Deployments(ns).Create(ctx, dep, metav1.CreateOptions{}); err != nil {
		cleanup()
		return DeployOutcome{}, fmt.Errorf("create function deployment %s/%s: %w", ns, resName, err)
	}

	// 4. ClusterIP Service for stable internal routing.
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName,
			Namespace: ns,
			Labels:    labels,
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: selectorLabels,
			Ports: []corev1.ServicePort{
				{
					Name:       "http",
					Protocol:   corev1.ProtocolTCP,
					Port:       int32(port),
					TargetPort: intstr.FromInt(port),
				},
			},
		},
	}
	if _, err := d.client.CoreV1().Services(ns).Create(ctx, svc, metav1.CreateOptions{}); err != nil {
		cleanup()
		return DeployOutcome{}, fmt.Errorf("create function service %s/%s: %w", ns, resName, err)
	}

	endpoint := fmt.Sprintf("http://%s.%s.svc.%s:%d", resName, ns, d.cfg.ClusterDomain, port)
	digest := spec.ImageRef
	if pods, err := d.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s", k8sResourceLabel, resName),
	}); err == nil && len(pods.Items) > 0 {
		for _, cs := range pods.Items[0].Status.ContainerStatuses {
			if cs.ImageID != "" {
				digest = cs.ImageID
				break
			}
		}
	}

	return DeployOutcome{
		ImageDigest:  digest,
		Endpoints:    []string{endpoint},
		ContainerIDs: []string{handle},
	}, nil
}

// Stop idempotently deletes Deployment, Service, NetworkPolicy, and Secret for every Kubernetes release handle.
func (d *KubernetesDriver) Stop(ctx context.Context, containerIDs []string) error {
	var firstErr error
	propBg := metav1.DeletePropagationBackground
	delOpts := metav1.DeleteOptions{PropagationPolicy: &propBg}
	for _, id := range containerIDs {
		ns, name, ok := parseK8sHandle(id)
		if !ok {
			continue
		}
		for _, err := range []error{
			d.client.AppsV1().Deployments(ns).Delete(ctx, name, delOpts),
			d.client.CoreV1().Services(ns).Delete(ctx, name, delOpts),
			d.client.NetworkingV1().NetworkPolicies(ns).Delete(ctx, name, delOpts),
			d.client.CoreV1().Secrets(ns).Delete(ctx, name, delOpts),
			d.client.CoreV1().Secrets(ns).Delete(ctx, name+"-token", delOpts),
		} {
			if err != nil && !apierrors.IsNotFound(err) && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// UpdateTokenFile updates the mutable compute-module token Secret so kubelet projects the rotated
// short-lived JWT at /var/run/ontology/token without restarting running pods.
func (d *KubernetesDriver) UpdateTokenFile(ctx context.Context, containerIDs []string, token string) error {
	var firstErr error
	for _, id := range containerIDs {
		ns, name, ok := parseK8sHandle(id)
		if !ok {
			continue
		}
		secName := name + "-token"
		sec, err := d.client.CoreV1().Secrets(ns).Get(ctx, secName, metav1.GetOptions{})
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("get compute token secret %s/%s: %w", ns, secName, err)
			}
			continue
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data["token"] = []byte(token)
		if _, err := d.client.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{}); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("update compute token secret %s/%s: %w", ns, secName, err)
		}
	}
	return firstErr
}

// Logs retrieves recent stdout/stderr logs from Pods belonging to the hosted Kubernetes release.
func (d *KubernetesDriver) Logs(ctx context.Context, containerIDs []string, tail int) (string, error) {
	if len(containerIDs) == 0 {
		return "", nil
	}
	if tail <= 0 {
		tail = 200
	}
	if tail > 2000 {
		tail = 2000
	}
	tailLines := int64(tail)
	var sb strings.Builder
	for _, id := range containerIDs {
		ns, name, ok := parseK8sHandle(id)
		if !ok {
			continue
		}
		pods, err := d.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
			LabelSelector: fmt.Sprintf("%s=%s", k8sResourceLabel, name),
		})
		if err != nil {
			return "", fmt.Errorf("list pods for %s/%s: %w", ns, name, err)
		}
		sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
		for _, pod := range pods.Items {
			req := d.client.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{
				Container: "function",
				TailLines: &tailLines,
			})
			rc, err := req.Stream(ctx)
			if err != nil {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				fmt.Fprintf(&sb, "--- pod %s (log error: %v) ---\n", pod.Name, err)
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(rc, MaxLogBytes))
			_ = rc.Close()
			if len(pods.Items) > 1 {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				fmt.Fprintf(&sb, "--- pod %s ---\n", pod.Name)
			}
			sb.Write(body)
			if sb.Len() >= MaxLogBytes {
				break
			}
		}
	}
	return sb.String(), nil
}

// InspectHealth checks Deployment ready vs desired replicas for Kubernetes-hosted releases.
func (d *KubernetesDriver) InspectHealth(ctx context.Context, containerIDs []string) (string, error) {
	if len(containerIDs) == 0 {
		return "STOPPED", nil
	}
	var desired, ready int32
	found := 0
	for _, id := range containerIDs {
		ns, name, ok := parseK8sHandle(id)
		if !ok {
			continue
		}
		dep, err := d.client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return "UNKNOWN", err
		}
		found++
		var want int32 = 1
		if dep.Spec.Replicas != nil {
			want = *dep.Spec.Replicas
		}
		desired += want
		ready += dep.Status.ReadyReplicas
	}
	if found == 0 {
		return "UNHEALTHY", nil
	}
	if ready >= desired && desired > 0 {
		return "HEALTHY", nil
	}
	if ready > 0 {
		return "DEGRADED", nil
	}
	return "UNHEALTHY", nil
}

func parseNonRootUIDGID(user string) (int64, int64, error) {
	if err := validateNonRootUser(user); err != nil {
		return 0, 0, err
	}
	parts := strings.Split(strings.TrimSpace(user), ":")
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || uid <= 0 {
		return 0, 0, fmt.Errorf("kubernetes container user must use numeric non-root UID:GID, got %q", user)
	}
	gid := uid
	if len(parts) > 1 {
		g, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || g <= 0 {
			return 0, 0, fmt.Errorf("kubernetes container group must be a numeric non-root GID, got %q", user)
		}
		gid = g
	}
	return uid, gid, nil
}

func k8sPullPolicy(raw string) corev1.PullPolicy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "always":
		return corev1.PullAlways
	case "never":
		return corev1.PullNever
	default:
		return corev1.PullIfNotPresent
	}
}

func k8sReleaseResourceName(org, ont, runtime, version, releaseID string) string {
	h := sha256.Sum256([]byte(org + "|" + ont + "|" + runtime + "|" + version + "|" + releaseID))
	suffix := hex.EncodeToString(h[:4])
	base := strings.ToLower(fmt.Sprintf("ontofn-%s-%s-%s", sanitizeK8sDNS(ont), sanitizeK8sDNS(runtime), sanitizeK8sDNS(version)))
	if len(base) > 54 {
		base = strings.TrimRight(base[:54], "-")
	}
	return base + "-" + suffix
}

func sanitizeK8sDNS(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var sb strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevDash = false
		} else if !prevDash && sb.Len() > 0 {
			sb.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(sb.String(), "-")
	if out == "" {
		return "x"
	}
	return out
}

func sanitizeK8sLabel(s string) string {
	out := sanitizeK8sDNS(s)
	if len(out) > 63 {
		out = strings.TrimRight(out[:63], "-")
	}
	return out
}

func parseK8sHandle(id string) (namespace, name string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(id), k8sHandlePrefix)
	if !found {
		return "", "", false
	}
	ns, n, sep := strings.Cut(rest, "/")
	if !sep || ns == "" || n == "" {
		return "", "", false
	}
	return ns, n, true
}
