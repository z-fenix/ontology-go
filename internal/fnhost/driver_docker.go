package fnhost

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/docker/go-connections/nat"
)

const (
	// DefaultDockerNetwork is the dedicated isolated (--internal) bridge network attached to hosted functions.
	DefaultDockerNetwork = "ontology-fn-internal"
	// DefaultContainerUser runs function containers as non-root distroless/nobody UID:GID.
	DefaultContainerUser = "65532:65532"
	// MaxLogBytes caps container stdout/stderr log reads returned over HTTP.
	MaxLogBytes = 512 * 1024
)

var nonContainerCharRe = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// DockerConfig configures the lightweight Docker / Rootless Podman container host driver.
type DockerConfig struct {
	// Host is a Docker or Podman daemon endpoint (e.g. "tcp://docker-socket-proxy:2375",
	// "unix:///var/run/docker.sock", "unix:///run/podman/podman.sock"). Blank uses DOCKER_HOST / default socket.
	Host string
	// Network is the Docker bridge network attached to hosted containers (default: ontology-fn-internal).
	Network string
	// InternalNetwork creates Network with Internal=true (no outbound internet routing) when auto-creating it.
	InternalNetwork bool
	// AllowedImagePrefixes restricts permitted OCI image references when non-empty.
	AllowedImagePrefixes []string
	// DefaultUser enforces a non-root UID:GID when containers are created (default: 65532:65532).
	DefaultUser string
	// PublishLoopback binds containerPort to 127.0.0.1:0 instead of resolving container DNS on Network.
	// Leave false inside Docker Compose (air-gapped --internal bridge); set true for host-native processes/tests.
	PublishLoopback bool
	// PullPolicy controls image pulling: "if-not-present" (default), "always", or "never".
	PullPolicy string
}

// DockerConfigFromEnv reads ONTO_FNHOST_DOCKER_* environment variables.
func DockerConfigFromEnv() DockerConfig {
	prefixes := splitCSV(os.Getenv("ONTO_FNHOST_ALLOWED_IMAGE_PREFIXES"))
	netName := strings.TrimSpace(os.Getenv("ONTO_FNHOST_DOCKER_NETWORK"))
	if netName == "" {
		netName = DefaultDockerNetwork
	}
	user := strings.TrimSpace(os.Getenv("ONTO_FNHOST_DEFAULT_USER"))
	if user == "" {
		user = DefaultContainerUser
	}
	internal := true
	if raw := strings.TrimSpace(os.Getenv("ONTO_FNHOST_DOCKER_INTERNAL_NETWORK")); raw != "" {
		internal = strings.EqualFold(raw, "true") || raw == "1"
	}
	publishLoopback := strings.EqualFold(strings.TrimSpace(os.Getenv("ONTO_FNHOST_DOCKER_PUBLISH_LOOPBACK")), "true")
	pullPolicy := strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_FNHOST_IMAGE_PULL_POLICY")))
	if pullPolicy == "" {
		pullPolicy = "if-not-present"
	}
	return DockerConfig{
		Host:                 strings.TrimSpace(os.Getenv("ONTO_FNHOST_DOCKER_HOST")),
		Network:              netName,
		InternalNetwork:      internal,
		AllowedImagePrefixes: prefixes,
		DefaultUser:          user,
		PublishLoopback:      publishLoopback,
		PullPolicy:           pullPolicy,
	}
}

// DockerDriver orchestrates versioned isolated function containers directly via Docker Engine API
// (fully compatible with Rootless Podman's Docker-compatible socket). Zero Kubernetes dependency.
type DockerDriver struct {
	cfg DockerConfig
	cli *client.Client
}

// NewDockerDriver creates a DockerDriver connected to cfg.Host (or default Docker/Podman socket).
func NewDockerDriver(cfg DockerConfig) (*DockerDriver, error) {
	if cfg.Network == "" {
		cfg.Network = DefaultDockerNetwork
	}
	if cfg.DefaultUser == "" {
		cfg.DefaultUser = DefaultContainerUser
	}
	if err := validateNonRootUser(cfg.DefaultUser); err != nil {
		return nil, err
	}
	if cfg.PullPolicy == "" {
		cfg.PullPolicy = "if-not-present"
	}
	opts := []client.Opt{client.FromEnv, client.WithAPIVersionNegotiation()}
	if cfg.Host != "" {
		opts = append(opts, client.WithHost(cfg.Host))
	}
	cli, err := client.NewClientWithOpts(opts...)
	if err != nil {
		return nil, fmt.Errorf("init docker engine client: %w", err)
	}
	return &DockerDriver{cfg: cfg, cli: cli}, nil
}

// Close releases idle HTTP connections to the Docker / Podman daemon.
func (d *DockerDriver) Close() error {
	if d == nil || d.cli == nil {
		return nil
	}
	return d.cli.Close()
}

// Kind returns DriverDocker.
func (d *DockerDriver) Kind() string { return DriverDocker }

// Ping verifies connectivity to the Docker or Podman daemon.
func (d *DockerDriver) Ping(ctx context.Context) error {
	_, err := d.cli.Ping(ctx)
	return err
}

// CheckImageAllowed validates imageRef against AllowedImagePrefixes when configured.
func CheckImageAllowed(imageRef string, allowedPrefixes []string) error {
	ref := strings.TrimSpace(imageRef)
	if ref == "" {
		return fmt.Errorf("imageRef is required for DOCKER driver")
	}
	if strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("imageRef %q contains whitespace", ref)
	}
	if len(allowedPrefixes) == 0 {
		return nil
	}
	for _, p := range allowedPrefixes {
		p = strings.TrimSpace(p)
		if p != "" && strings.HasPrefix(ref, p) {
			return nil
		}
	}
	return fmt.Errorf("image %q does not match any allowed prefix in %v", ref, allowedPrefixes)
}

func validateNonRootUser(user string) error {
	u := strings.TrimSpace(user)
	if u == "" {
		return fmt.Errorf("container user must be a non-root UID:GID")
	}
	uid := u
	if left, _, ok := strings.Cut(u, ":"); ok {
		uid = strings.TrimSpace(left)
	}
	if uid == "0" || strings.EqualFold(uid, "root") {
		return fmt.Errorf("running function containers as root (%q) is forbidden", user)
	}
	return nil
}

// Deploy pulls/verifies the OCI image, ensures the isolated bridge network exists, and starts
// spec.Replicas hardened non-root read-only containers returning their internal HTTP endpoints.
func (d *DockerDriver) Deploy(ctx context.Context, spec DeploySpec) (DeployOutcome, error) {
	if err := CheckImageAllowed(spec.ImageRef, d.cfg.AllowedImagePrefixes); err != nil {
		return DeployOutcome{}, err
	}
	if err := validateNonRootUser(d.cfg.DefaultUser); err != nil {
		return DeployOutcome{}, err
	}
	replicas := spec.Replicas
	if replicas < 1 {
		replicas = 1
	}
	port := spec.ContainerPort
	if port <= 0 {
		port = 9100
	}
	cpuMillicores := spec.CPUMillicores
	if cpuMillicores <= 0 {
		cpuMillicores = 500
	}
	memoryMB := spec.MemoryMB
	if memoryMB <= 0 {
		memoryMB = 256
	}
	pidsLimit := int64(spec.PIDsLimit)
	if pidsLimit <= 0 {
		pidsLimit = 128
	}

	digest, err := d.ensureImage(ctx, spec.ImageRef)
	if err != nil {
		return DeployOutcome{}, err
	}
	if !d.cfg.PublishLoopback {
		if err := d.ensureNetwork(ctx); err != nil {
			return DeployOutcome{}, err
		}
	}

	envList := buildContainerEnv(spec, port)
	containerPortProto := nat.Port(fmt.Sprintf("%d/tcp", port))

	var (
		createdIDs []string
		endpoints  []string
	)
	cleanupOnErr := func() {
		if len(createdIDs) > 0 {
			_ = d.Stop(context.Background(), createdIDs)
		}
	}

	for i := 0; i < replicas; i++ {
		prefix := "ont-fn"
		if spec.IsComputeModule {
			prefix = "ont-cm"
		}
		cname := sanitizeContainerName(fmt.Sprintf("%s-%s-%s-%s-%s-r%d",
			prefix, spec.OrgID, spec.Ontology, spec.RuntimeName, spec.Version, i+1))
		// Remove any stale container carrying the same deterministic name before creating.
		_ = d.cli.ContainerRemove(ctx, cname, container.RemoveOptions{Force: true})

		cfg := &container.Config{
			Image: spec.ImageRef,
			User:  d.cfg.DefaultUser,
			Env:   envList,
			ExposedPorts: nat.PortSet{
				containerPortProto: struct{}{},
			},
			Labels: map[string]string{
				ManagedByLabel:                ManagedByValue,
				"ontology.acme.io/org":        spec.OrgID,
				"ontology.acme.io/ontology":   spec.Ontology,
				"ontology.acme.io/runtime":    spec.RuntimeName,
				"ontology.acme.io/version":    spec.Version,
				"ontology.acme.io/release-id": spec.ReleaseID,
				"ontology.acme.io/replica":    strconv.Itoa(i + 1),
			},
		}

		tmpfs := map[string]string{
			"/tmp": "rw,noexec,nosuid,size=64m",
		}
		if spec.IsComputeModule || spec.TokenFileContent != "" {
			tmpfs[ComputeTokenMountDir] = "rw,noexec,nosuid,size=1m"
		}
		hostCfg := &container.HostConfig{
			ReadonlyRootfs: true,
			CapDrop:        []string{"ALL"},
			SecurityOpt:    []string{"no-new-privileges:true"},
			Tmpfs:          tmpfs,
			RestartPolicy:  container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
			Resources: container.Resources{
				NanoCPUs:  int64(cpuMillicores) * 1_000_000,
				Memory:    int64(memoryMB) * 1024 * 1024,
				PidsLimit: &pidsLimit,
			},
		}

		var netCfg *network.NetworkingConfig
		if d.cfg.PublishLoopback {
			hostCfg.PortBindings = nat.PortMap{
				containerPortProto: []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: "0"}},
			}
		} else {
			netCfg = &network.NetworkingConfig{
				EndpointsConfig: map[string]*network.EndpointSettings{
					d.cfg.Network: {
						Aliases: []string{cname},
					},
				},
			}
		}

		created, err := d.cli.ContainerCreate(ctx, cfg, hostCfg, netCfg, nil, cname)
		if err != nil {
			cleanupOnErr()
			return DeployOutcome{}, fmt.Errorf("create container %s: %w", cname, err)
		}
		createdIDs = append(createdIDs, created.ID)

		if err := d.cli.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
			cleanupOnErr()
			return DeployOutcome{}, fmt.Errorf("start container %s: %w", cname, err)
		}

		if spec.TokenFileContent != "" {
			if err := d.writeTokenFile(ctx, created.ID, spec.TokenFileContent); err != nil {
				cleanupOnErr()
				return DeployOutcome{}, fmt.Errorf("write compute token file to %s: %w", cname, err)
			}
		}

		if d.cfg.PublishLoopback {
			ep, err := d.resolveLoopbackEndpoint(ctx, created.ID, containerPortProto)
			if err != nil {
				cleanupOnErr()
				return DeployOutcome{}, err
			}
			endpoints = append(endpoints, ep)
		} else {
			endpoints = append(endpoints, fmt.Sprintf("http://%s:%d", cname, port))
		}
	}

	return DeployOutcome{
		ImageDigest:  digest,
		Endpoints:    endpoints,
		ContainerIDs: createdIDs,
	}, nil
}

func (d *DockerDriver) resolveLoopbackEndpoint(ctx context.Context, containerID string, port nat.Port) (string, error) {
	insp, err := d.cli.ContainerInspect(ctx, containerID)
	if err != nil {
		return "", fmt.Errorf("inspect container %s port bindings: %w", containerID, err)
	}
	if insp.NetworkSettings != nil {
		if bindings := insp.NetworkSettings.Ports[port]; len(bindings) > 0 && bindings[0].HostPort != "" {
			hostIP := bindings[0].HostIP
			if hostIP == "" || hostIP == "0.0.0.0" {
				hostIP = "127.0.0.1"
			}
			return fmt.Sprintf("http://%s:%s", hostIP, bindings[0].HostPort), nil
		}
	}
	return "", fmt.Errorf("container %s did not bind loopback port for %s", containerID, port)
}

func (d *DockerDriver) ensureImage(ctx context.Context, imageRef string) (string, error) {
	needPull := d.cfg.PullPolicy == "always"
	if !needPull {
		if insp, err := d.cli.ImageInspect(ctx, imageRef); err == nil {
			return extractDigest(insp), nil
		} else if d.cfg.PullPolicy == "never" {
			return "", fmt.Errorf("image %q not present locally (pull policy=never): %w", imageRef, err)
		} else {
			needPull = true
		}
	}
	if needPull {
		rc, err := d.cli.ImagePull(ctx, imageRef, image.PullOptions{})
		if err != nil {
			return "", fmt.Errorf("pull image %q: %w", imageRef, err)
		}
		_, _ = io.Copy(io.Discard, rc)
		_ = rc.Close()
	}
	insp, err := d.cli.ImageInspect(ctx, imageRef)
	if err != nil {
		return "", fmt.Errorf("inspect pulled image %q: %w", imageRef, err)
	}
	return extractDigest(insp), nil
}

func extractDigest(insp image.InspectResponse) string {
	if len(insp.RepoDigests) > 0 && insp.RepoDigests[0] != "" {
		return insp.RepoDigests[0]
	}
	return insp.ID
}

func (d *DockerDriver) ensureNetwork(ctx context.Context) error {
	if _, err := d.cli.NetworkInspect(ctx, d.cfg.Network, network.InspectOptions{}); err == nil {
		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect docker network %q: %w", d.cfg.Network, err)
	}
	_, err := d.cli.NetworkCreate(ctx, d.cfg.Network, network.CreateOptions{
		Driver:   "bridge",
		Internal: d.cfg.InternalNetwork,
		Labels: map[string]string{
			ManagedByLabel: ManagedByValue,
		},
	})
	if err != nil && !cerrdefs.IsConflict(err) {
		return fmt.Errorf("create isolated docker network %q: %w", d.cfg.Network, err)
	}
	return nil
}

// Stop gracefully stops and removes every managed container in containerIDs.
func (d *DockerDriver) Stop(ctx context.Context, containerIDs []string) error {
	timeoutSec := 5
	var errs []string
	for _, cid := range containerIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		if err := d.cli.ContainerStop(ctx, cid, container.StopOptions{Timeout: &timeoutSec}); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Sprintf("stop %s: %v", cid, err))
		}
		if err := d.cli.ContainerRemove(ctx, cid, container.RemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Sprintf("remove %s: %v", cid, err))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Logs streams the last `tail` lines of stdout and stderr from the release's containers.
func (d *DockerDriver) Logs(ctx context.Context, containerIDs []string, tail int) (string, error) {
	if len(containerIDs) == 0 {
		return "", nil
	}
	if tail <= 0 {
		tail = 200
	}
	if tail > 2000 {
		tail = 2000
	}
	var out bytes.Buffer
	for idx, cid := range containerIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		if len(containerIDs) > 1 {
			fmt.Fprintf(&out, "=== replica %d (%s) ===\n", idx+1, shortCID(cid))
		}
		rc, err := d.cli.ContainerLogs(ctx, cid, container.LogsOptions{
			ShowStdout: true,
			ShowStderr: true,
			Timestamps: true,
			Tail:       strconv.Itoa(tail),
		})
		if err != nil {
			if cerrdefs.IsNotFound(err) {
				fmt.Fprintf(&out, "(container %s no longer exists)\n", shortCID(cid))
				continue
			}
			return "", fmt.Errorf("read logs for %s: %w", shortCID(cid), err)
		}
		var stdoutBuf, stderrBuf bytes.Buffer
		limited := io.LimitReader(rc, MaxLogBytes)
		if _, err := stdcopy.StdCopy(&stdoutBuf, &stderrBuf, limited); err != nil && !errors.Is(err, io.EOF) {
			// Fallback if container ran with TTY enabled (raw stream without 8-byte docker headers).
			_ = rc.Close()
			rc2, err2 := d.cli.ContainerLogs(ctx, cid, container.LogsOptions{
				ShowStdout: true, ShowStderr: true, Timestamps: true, Tail: strconv.Itoa(tail),
			})
			if err2 == nil {
				raw, _ := io.ReadAll(io.LimitReader(rc2, MaxLogBytes))
				_ = rc2.Close()
				out.Write(raw)
				continue
			}
			return "", fmt.Errorf("demux logs for %s: %w", shortCID(cid), err)
		}
		_ = rc.Close()
		out.Write(stdoutBuf.Bytes())
		if stderrBuf.Len() > 0 {
			out.Write(stderrBuf.Bytes())
		}
		if out.Len() >= MaxLogBytes {
			break
		}
	}
	return out.String(), nil
}

// InspectHealth checks whether all containers in containerIDs are currently running.
func (d *DockerDriver) InspectHealth(ctx context.Context, containerIDs []string) (string, error) {
	if len(containerIDs) == 0 {
		return "STOPPED", nil
	}
	running := 0
	for _, cid := range containerIDs {
		insp, err := d.cli.ContainerInspect(ctx, cid)
		if err != nil {
			if cerrdefs.IsNotFound(err) {
				continue
			}
			return "UNKNOWN", err
		}
		if insp.State != nil && insp.State.Running {
			running++
		}
	}
	switch {
	case running == len(containerIDs):
		return "HEALTHY", nil
	case running > 0:
		return "DEGRADED", nil
	default:
		return "STOPPED", nil
	}
}

func buildContainerEnv(spec DeploySpec, port int) []string {
	env := map[string]string{
		"PORT":               strconv.Itoa(port),
		"ONTO_SERVER_ADDR":   fmt.Sprintf(":%d", port),
		"ONTO_FUNCTION_ADDR": fmt.Sprintf(":%d", port),
		"ONTO_RUNTIME_ADDR":  fmt.Sprintf(":%d", port),
		"ONTO_ONTOLOGY":      spec.Ontology,
		"ONTO_RUNTIME_NAME":  spec.RuntimeName,
		"ONTO_RUNTIME_VER":   spec.Version,
	}
	if spec.BearerToken != "" {
		env["ONTO_FUNCTION_RUNTIME_TOKEN"] = spec.BearerToken
	}
	if spec.IsComputeModule || spec.TokenFileContent != "" {
		env["ONTO_COMPUTE_TOKEN_FILE"] = ComputeTokenMountPath
		env["ONTO_TOKEN_FILE"] = ComputeTokenMountPath
	}
	if spec.MaxConcurrency > 0 {
		env["ONTO_RUNTIME_MAX_CONCURRENCY"] = strconv.Itoa(spec.MaxConcurrency)
	}
	for k, v := range spec.Env {
		if validEnvKeyRe.MatchString(k) {
			env[k] = v
		}
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func sanitizeContainerName(raw string) string {
	s := nonContainerCharRe.ReplaceAllString(strings.ToLower(raw), "-")
	s = strings.Trim(s, "-.")
	if len(s) > 62 {
		s = strings.TrimRight(s[:62], "-.")
	}
	if s == "" {
		return "ont-fn-container"
	}
	return s
}

func shortCID(cid string) string {
	if len(cid) > 12 {
		return cid[:12]
	}
	return cid
}

func splitCSV(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// UpdateTokenFile atomically refreshes /var/run/ontology/token inside each running container.
func (d *DockerDriver) UpdateTokenFile(ctx context.Context, containerIDs []string, token string) error {
	var errs []string
	for _, cid := range containerIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		if err := d.writeTokenFile(ctx, cid, token); err != nil {
			errs = append(errs, fmt.Sprintf("update token %s: %v", shortCID(cid), err))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (d *DockerDriver) writeTokenFile(ctx context.Context, containerID, token string) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := []byte(token)
	if err := tw.WriteHeader(&tar.Header{
		Name: "token",
		Mode: 0o444,
		Size: int64(len(data)),
	}); err != nil {
		return err
	}
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return d.cli.CopyToContainer(ctx, containerID, ComputeTokenMountDir, bytes.NewReader(buf.Bytes()), container.CopyToContainerOptions{
		AllowOverwriteDirWithFile: true,
	})
}

// probeEndpointHealth performs an HTTP GET <endpoint>/healthz check.
func probeEndpointHealth(ctx context.Context, client *http.Client, endpoint string) error {
	return probeEndpointPath(ctx, client, endpoint, "/healthz")
}

// probeEndpointPath performs an HTTP GET <endpoint><path> health check.
func probeEndpointPath(ctx context.Context, client *http.Client, endpoint, path string) error {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "/healthz"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+p, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("health probe %s HTTP %d", p, resp.StatusCode)
	}
	return nil
}
