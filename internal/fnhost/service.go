package fnhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CompiledOntologyLoader resolves the compiled ontology for contract verification (main or branch).
type CompiledOntologyLoader func(ctx context.Context, ontology, branch string) (*spec.CompiledOntology, error)

// SecretResolver resolves vault:// secret references for container env injection or legacy tokens.
type SecretResolver func(ctx context.Context, ref string) (string, error)

// ComputeTokenIssuer mints a short-lived 15-minute RS256 JWT for a Compute Module's bound SERVICE principal.
// When IAM denies issuance due to revoked/inactive principal or removed ontology grant, revoked=true is returned.
type ComputeTokenIssuer func(ctx context.Context, ontology, principalID, moduleName string) (token string, expiresAt time.Time, revoked bool, err error)

// ComputeFinOpsChecker checks whether starting or scaling a Compute Module violates any HARD_CAP COMPUTE_SECONDS FinOps budget.
type ComputeFinOpsChecker func(ctx context.Context, ontology, moduleName string) error

// ComputePrincipalChecker optionally validates that principalID is an active SERVICE account granted to ontology.
type ComputePrincipalChecker func(ctx context.Context, ontology, principalID string) error

// Service coordinates function packages, container/external deployment, contract validation gates,
// canary rollouts, warm standby retention, instant/automatic rollback, persistent Compute Modules,
// and internal routing snapshots.
type Service struct {
	store                   *Store
	drivers                 map[string]HostDriver
	cipher                  *TokenCipher
	compiledLoader          CompiledOntologyLoader
	secretResolver          SecretResolver
	computeTokenIssuer      ComputeTokenIssuer
	computeFinOpsChecker    ComputeFinOpsChecker
	computePrincipalChecker ComputePrincipalChecker
	computeTokenRotateEvery time.Duration
	computeTokenRotateLead  time.Duration
	httpClient              *http.Client
	probeTimeout            time.Duration
	probeInterval           time.Duration
	allowedPrefixes         []string
	nowFn                   func() time.Time
}

// ServiceOptions configures a Service instance.
type ServiceOptions struct {
	Store                   *Store
	DockerDriver            HostDriver
	KubernetesDriver        HostDriver
	ExternalDriver          HostDriver
	Cipher                  *TokenCipher
	CompiledLoader          CompiledOntologyLoader
	SecretResolver          SecretResolver
	ComputeTokenIssuer      ComputeTokenIssuer
	ComputeFinOpsChecker    ComputeFinOpsChecker
	ComputePrincipalChecker ComputePrincipalChecker
	ComputeTokenRotateEvery time.Duration
	ComputeTokenRotateLead  time.Duration
	ProbeTimeout            time.Duration
	ProbeInterval           time.Duration
	AllowedPrefixes         []string
}

// NewService constructs the function hosting control-plane service.
func NewService(opts ServiceOptions) *Service {
	drivers := map[string]HostDriver{}
	if opts.ExternalDriver != nil {
		drivers[DriverExternal] = opts.ExternalDriver
	} else {
		drivers[DriverExternal] = NewExternalDriver()
	}
	if opts.DockerDriver != nil {
		drivers[DriverDocker] = opts.DockerDriver
	}
	if opts.KubernetesDriver != nil {
		drivers[DriverKubernetes] = opts.KubernetesDriver
	}
	probeTimeout := opts.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = 15 * time.Second
	}
	probeInterval := opts.ProbeInterval
	if probeInterval <= 0 {
		probeInterval = 250 * time.Millisecond
	}
	rotateEvery := opts.ComputeTokenRotateEvery
	if rotateEvery <= 0 {
		rotateEvery = 10 * time.Minute
	}
	rotateLead := opts.ComputeTokenRotateLead
	if rotateLead <= 0 {
		rotateLead = 5 * time.Minute
	}
	return &Service{
		store:                   opts.Store,
		drivers:                 drivers,
		cipher:                  opts.Cipher,
		compiledLoader:          opts.CompiledLoader,
		secretResolver:          opts.SecretResolver,
		computeTokenIssuer:      opts.ComputeTokenIssuer,
		computeFinOpsChecker:    opts.ComputeFinOpsChecker,
		computePrincipalChecker: opts.ComputePrincipalChecker,
		computeTokenRotateEvery: rotateEvery,
		computeTokenRotateLead:  rotateLead,
		httpClient:              &http.Client{Timeout: 5 * time.Second},
		probeTimeout:            probeTimeout,
		probeInterval:           probeInterval,
		allowedPrefixes:         opts.AllowedPrefixes,
		nowFn:                   func() time.Time { return time.Now().UTC() },
	}
}

// AvailableDrivers reports which hosting drivers are active on this OMS instance.
func (s *Service) AvailableDrivers() []string {
	out := make([]string, 0, len(s.drivers))
	for k := range s.drivers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Service) driverFor(kind string) (HostDriver, error) {
	d, ok := s.drivers[kind]
	if !ok || d == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "HOST_DRIVER_UNAVAILABLE",
			"function host driver %q is not enabled on this server (available: %v)", kind, s.AvailableDrivers())
	}
	return d, nil
}

// UpsertPackage creates or updates one logical function package and mints an encrypted per-package
// bearer token on initial creation when a master key is configured.
func (s *Service) UpsertPackage(ctx context.Context, ontology, runtimeName string, in UpdatePackageInput, actor string) (*Package, error) {
	if !spec.ValidRuntimeName(runtimeName) || runtimeName == "go" {
		return nil, apperr.BadRequest("INVALID_RUNTIME_NAME", "runtimeName %q is invalid (must match ^[a-z][a-z0-9_-]{0,63}$ and cannot be 'go')", runtimeName)
	}
	existing, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil && !errors.Is(err, ErrPackageNotFound) {
		return nil, err
	}

	var pkg Package
	if existing != nil {
		pkg = *existing
	} else {
		pkg = Package{
			ID:                     "fnpkg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14],
			OrgID:                  tenant.OrgFrom(ctx),
			Ontology:               ontology,
			RuntimeName:            runtimeName,
			Driver:                 DriverExternal,
			Language:               "go",
			DefaultTimeoutMs:       10000,
			DefaultMaxConcurrency:  16,
			MaxStandbyReleases:     2,
			AutoRollbackEnabled:    true,
			AutoRollbackErrorRate:  0.20,
			AutoRollbackMinSamples: 10,
			RolloutRules:           []RolloutRule{},
			CreatedBy:              actor,
		}
		if s.cipher != nil {
			tok, hint, terr := GenerateRuntimeToken()
			if terr != nil {
				return nil, terr
			}
			enc, nonce, serr := s.cipher.Seal(tok)
			if serr != nil {
				return nil, serr
			}
			pkg.tokenEnc = enc
			pkg.tokenNonce = nonce
			pkg.RuntimeTokenHint = hint
		}
	}

	if in.Driver != "" {
		drv := strings.ToUpper(strings.TrimSpace(in.Driver))
		if drv != DriverDocker && drv != DriverKubernetes && drv != DriverExternal {
			return nil, apperr.BadRequest("INVALID_DRIVER", "driver must be DOCKER, KUBERNETES, or EXTERNAL")
		}
		pkg.Driver = drv
	}
	if in.Language != "" {
		lang := strings.ToLower(strings.TrimSpace(in.Language))
		if lang != "go" && lang != "typescript" && lang != "python" && lang != "custom" {
			return nil, apperr.BadRequest("INVALID_LANGUAGE", "language must be go, typescript, python, or custom")
		}
		pkg.Language = lang
	}
	if in.Description != nil {
		pkg.Description = strings.TrimSpace(*in.Description)
	}
	if in.DefaultTimeoutMs != nil {
		if *in.DefaultTimeoutMs <= 0 || *in.DefaultTimeoutMs > 300000 {
			return nil, apperr.BadRequest("INVALID_TIMEOUT", "defaultTimeoutMs must be between 1 and 300000")
		}
		pkg.DefaultTimeoutMs = *in.DefaultTimeoutMs
	}
	if in.DefaultMaxConcurrency != nil {
		if *in.DefaultMaxConcurrency < 0 || *in.DefaultMaxConcurrency > 1000 {
			return nil, apperr.BadRequest("INVALID_CONCURRENCY", "defaultMaxConcurrency must be between 0 and 1000")
		}
		pkg.DefaultMaxConcurrency = *in.DefaultMaxConcurrency
	}
	if in.MaxStandbyReleases != nil {
		if *in.MaxStandbyReleases < 0 || *in.MaxStandbyReleases > 10 {
			return nil, apperr.BadRequest("INVALID_STANDBY_LIMIT", "maxStandbyReleases must be between 0 and 10")
		}
		pkg.MaxStandbyReleases = *in.MaxStandbyReleases
	}
	if in.AutoRollbackEnabled != nil {
		pkg.AutoRollbackEnabled = *in.AutoRollbackEnabled
	}
	if in.AutoRollbackErrorRate != nil {
		if *in.AutoRollbackErrorRate <= 0 || *in.AutoRollbackErrorRate > 1 {
			return nil, apperr.BadRequest("INVALID_ERROR_RATE", "autoRollbackErrorRate must be in (0, 1]")
		}
		pkg.AutoRollbackErrorRate = *in.AutoRollbackErrorRate
	}
	if in.AutoRollbackMinSamples != nil {
		if *in.AutoRollbackMinSamples < 1 || *in.AutoRollbackMinSamples > 10000 {
			return nil, apperr.BadRequest("INVALID_MIN_SAMPLES", "autoRollbackMinSamples must be between 1 and 10000")
		}
		pkg.AutoRollbackMinSamples = *in.AutoRollbackMinSamples
	}
	pkg.UpdatedBy = actor

	saved, err := s.store.UpsertPackage(ctx, pkg)
	if err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      AuditPackageUpsert,
		Actor:       actor,
		Summary:     fmt.Sprintf("Configured function package %s (%s / %s)", runtimeName, saved.Driver, saved.Language),
		Details: map[string]any{
			"driver":                saved.Driver,
			"language":              saved.Language,
			"maxStandbyReleases":    saved.MaxStandbyReleases,
			"autoRollbackEnabled":   saved.AutoRollbackEnabled,
			"autoRollbackErrorRate": saved.AutoRollbackErrorRate,
		},
	})
	s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
	return s.hydratePackage(ctx, saved)
}

// ListPackages returns all hosted function packages for ontology hydrated with active/canary releases.
func (s *Service) ListPackages(ctx context.Context, ontology string) ([]Package, error) {
	pkgs, err := s.store.ListPackages(ctx, ontology)
	if err != nil {
		return nil, err
	}
	out := make([]Package, 0, len(pkgs))
	for i := range pkgs {
		h, err := s.hydratePackage(ctx, &pkgs[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, nil
}

// GetPackage returns one hydrated function package.
func (s *Service) GetPackage(ctx context.Context, ontology, runtimeName string) (*Package, error) {
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	return s.hydratePackage(ctx, pkg)
}

func (s *Service) hydratePackage(ctx context.Context, pkg *Package) (*Package, error) {
	if pkg == nil {
		return nil, nil
	}
	rels, err := s.store.ListReleases(ctx, pkg.ID)
	if err != nil {
		return pkg, nil
	}
	pkg.ReleaseCount = len(rels)
	for i := range rels {
		r := rels[i]
		if r.ID == pkg.ActiveReleaseID {
			cp := r
			pkg.ActiveRelease = &cp
		}
		if r.ID == pkg.CanaryReleaseID {
			cp := r
			pkg.CanaryRelease = &cp
		}
	}
	return pkg, nil
}

// ListReleases returns immutable version history for a function package.
func (s *Service) ListReleases(ctx context.Context, ontology, runtimeName string) ([]Release, error) {
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	return s.store.ListReleases(ctx, pkg.ID)
}

// ListAudit returns hosting governance audit events.
func (s *Service) ListAudit(ctx context.Context, ontology, runtimeName string, limit int) ([]AuditEvent, error) {
	return s.store.ListAudit(ctx, ontology, runtimeName, limit)
}

// RotateToken mints a fresh per-package bearer token and notifies data-plane consumers.
func (s *Service) RotateToken(ctx context.Context, ontology, runtimeName, actor string) (*Package, error) {
	if s.cipher == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "SECRETS_MASTER_KEY_UNSET",
			"ONTO_SECRETS_MASTER_KEY is required to encrypt per-package runtime tokens")
	}
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	tok, hint, err := GenerateRuntimeToken()
	if err != nil {
		return nil, err
	}
	enc, nonce, err := s.cipher.Seal(tok)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.UpdatePackageToken(ctx, pkg.ID, enc, nonce, hint, actor)
	if err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      AuditTokenRotate,
		Actor:       actor,
		Summary:     fmt.Sprintf("Rotated runtime bearer token (%s)", hint),
	})
	s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
	return s.hydratePackage(ctx, updated)
}

// DeployRelease deploys a new immutable version of runtimeName via DOCKER, KUBERNETES, or EXTERNAL driver,
// runs mandatory /healthz and /functions contract checks, and optionally promotes it immediately.
func (s *Service) DeployRelease(ctx context.Context, ontology, runtimeName string, in CreateReleaseInput, actor string) (*Release, error) {
	if !spec.ValidRuntimeName(runtimeName) || runtimeName == "go" {
		return nil, apperr.BadRequest("INVALID_RUNTIME_NAME", "runtimeName %q is invalid", runtimeName)
	}
	// Ensure package exists (auto-create on first deploy with requested driver/language).
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if errors.Is(err, ErrPackageNotFound) {
		drv := strings.ToUpper(strings.TrimSpace(in.Driver))
		if drv == "" {
			if strings.TrimSpace(in.ImageRef) != "" {
				if _, hasDocker := s.drivers[DriverDocker]; hasDocker {
					drv = DriverDocker
				} else if _, hasK8s := s.drivers[DriverKubernetes]; hasK8s {
					drv = DriverKubernetes
				} else {
					drv = DriverDocker
				}
			} else {
				drv = DriverExternal
			}
		}
		pkg, err = s.UpsertPackage(ctx, ontology, runtimeName, UpdatePackageInput{
			Driver:   drv,
			Language: in.Language,
		}, actor)
	}
	if err != nil {
		return nil, err
	}

	drvKind := strings.ToUpper(strings.TrimSpace(in.Driver))
	if drvKind == "" {
		drvKind = pkg.Driver
	}
	drv, err := s.driverFor(drvKind)
	if err != nil {
		return nil, err
	}

	if drvKind == DriverDocker || drvKind == DriverKubernetes {
		if err := CheckImageAllowed(in.ImageRef, s.allowedPrefixes); err != nil {
			return nil, apperr.BadRequest("IMAGE_NOT_ALLOWED", "%v", err)
		}
	} else if strings.TrimSpace(in.ExternalURL) == "" {
		return nil, apperr.BadRequest("EXTERNAL_URL_REQUIRED", "externalUrl is required when driver is EXTERNAL")
	}

	seq, err := s.store.NextReleaseSeq(ctx, pkg.ID)
	if err != nil {
		return nil, err
	}
	version := strings.TrimSpace(in.Version)
	if version == "" {
		version = fmt.Sprintf("v%d", seq)
	}
	if !validVersionRe.MatchString(version) {
		return nil, apperr.BadRequest("INVALID_VERSION", "version %q must match %s", version, validVersionRe.String())
	}

	containerPort := in.ContainerPort
	if containerPort <= 0 {
		containerPort = 9100
	}
	replicas := in.Replicas
	if replicas <= 0 {
		replicas = 1
	}
	cpuMillicores := in.CPUMillicores
	if cpuMillicores <= 0 {
		cpuMillicores = 500
	}
	memoryMB := in.MemoryMB
	if memoryMB <= 0 {
		memoryMB = 256
	}
	pidsLimit := in.PIDsLimit
	if pidsLimit <= 0 {
		pidsLimit = 128
	}

	resolvedEnv := map[string]string{}
	envRefs := map[string]string{}
	for k, v := range in.EnvSecretRefs {
		k = strings.TrimSpace(k)
		if !validEnvKeyRe.MatchString(k) {
			return nil, apperr.BadRequest("INVALID_ENV_KEY", "environment variable %q must match %s", k, validEnvKeyRe.String())
		}
		envRefs[k] = v
		if strings.HasPrefix(v, "vault://") {
			if s.secretResolver == nil {
				return nil, apperr.New(http.StatusServiceUnavailable, "SECRETS_UNAVAILABLE", "vault secret resolver is not configured for %s", k)
			}
			val, serr := s.secretResolver(ctx, v)
			if serr != nil {
				return nil, apperr.BadRequest("SECRET_RESOLVE_FAILED", "resolve env secret %s (%s): %v", k, v, serr)
			}
			resolvedEnv[k] = val
		} else {
			resolvedEnv[k] = v
		}
	}

	bearerToken := ""
	if s.cipher != nil && len(pkg.tokenEnc) > 0 {
		if t, terr := s.cipher.Open(pkg.tokenEnc, pkg.tokenNonce); terr == nil {
			bearerToken = t
		}
	}

	rel := Release{
		ID:                  "fnrel_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14],
		OrgID:               tenant.OrgFrom(ctx),
		PackageID:           pkg.ID,
		Ontology:            ontology,
		RuntimeName:         runtimeName,
		Version:             version,
		Seq:                 seq,
		Driver:              drvKind,
		ImageRef:            strings.TrimSpace(in.ImageRef),
		ExternalURL:         strings.TrimRight(strings.TrimSpace(in.ExternalURL), "/"),
		ContainerPort:       containerPort,
		Replicas:            replicas,
		CPUMillicores:       cpuMillicores,
		MemoryMB:            memoryMB,
		PIDsLimit:           pidsLimit,
		EnvSecretRefs:       envRefs,
		Status:              StatusDeploying,
		Endpoints:           []string{},
		ContainerIDs:        []string{},
		DiscoveredFunctions: []DiscoveredFunction{},
		MissingContractRefs: []string{},
		HealthStatus:        "STARTING",
		Notes:               strings.TrimSpace(in.Notes),
		CreatedBy:           actor,
	}

	inserted, err := s.store.InsertRelease(ctx, rel)
	if err != nil {
		return nil, apperr.Conflict("RELEASE_VERSION_CONFLICT", "failed to create release %s for %s: %v", version, runtimeName, err)
	}
	rel = *inserted

	failRelease := func(code string, status int, reason string, missing []string, containerIDs []string) (*Release, error) {
		if len(containerIDs) > 0 {
			_ = drv.Stop(context.Background(), containerIDs)
		}
		rel.Status = StatusFailed
		rel.HealthStatus = "UNHEALTHY"
		rel.FailureReason = reason
		rel.MissingContractRefs = missing
		rel.ContainerIDs = []string{}
		rel.Endpoints = []string{}
		_, _ = s.store.UpdateRelease(ctx, rel)
		_ = s.store.InsertAudit(ctx, AuditEvent{
			Ontology:    ontology,
			RuntimeName: runtimeName,
			Action:      AuditReleaseFailed,
			Actor:       actor,
			ToVersion:   rel.Version,
			Summary:     fmt.Sprintf("Release %s failed pre-flight gate: %s", rel.Version, reason),
			Details:     map[string]any{"code": code, "missingRefs": missing},
		})
		return &rel, apperr.New(status, code, "%s", reason).WithDetails(map[string]any{
			"releaseId":   rel.ID,
			"version":     rel.Version,
			"missingRefs": missing,
		})
	}

	// 1. Provision containers (or validate external endpoint) via HostDriver.
	outcome, err := drv.Deploy(ctx, DeploySpec{
		OrgID:          rel.OrgID,
		Ontology:       ontology,
		RuntimeName:    runtimeName,
		ReleaseID:      rel.ID,
		Version:        rel.Version,
		ImageRef:       rel.ImageRef,
		ExternalURL:    rel.ExternalURL,
		ContainerPort:  rel.ContainerPort,
		Replicas:       rel.Replicas,
		CPUMillicores:  rel.CPUMillicores,
		MemoryMB:       rel.MemoryMB,
		PIDsLimit:      rel.PIDsLimit,
		MaxConcurrency: pkg.DefaultMaxConcurrency,
		BearerToken:    bearerToken,
		Env:            resolvedEnv,
	})
	if err != nil {
		return failRelease("RELEASE_DEPLOY_FAILED", http.StatusBadGateway, fmt.Sprintf("driver deploy failed: %v", err), nil, nil)
	}
	rel.ImageDigest = outcome.ImageDigest
	rel.Endpoints = outcome.Endpoints
	rel.ContainerIDs = outcome.ContainerIDs

	// 2. Mandatory /healthz readiness probe across all spawned endpoints.
	if err := s.waitForAllHealthy(ctx, rel.Endpoints); err != nil {
		return failRelease("RELEASE_HEALTH_FAILED", http.StatusBadGateway, fmt.Sprintf("readiness probe failed: %v", err), nil, rel.ContainerIDs)
	}

	// 3. Mandatory GET /functions manifest discovery + ontology contract validation gate.
	// Note: for EXTERNAL driver (which may not have OMS's auto-generated token), try with bearerToken first, then unauthenticated fallback if 401.
	discovered, err := s.fetchManifest(ctx, rel.Endpoints[0], bearerToken, drvKind == DriverExternal)
	if err != nil {
		return failRelease("RELEASE_MANIFEST_FAILED", http.StatusBadGateway, fmt.Sprintf("manifest probe GET /functions failed: %v", err), nil, rel.ContainerIDs)
	}
	rel.DiscoveredFunctions = discovered

	if !in.SkipContractCheck && s.compiledLoader != nil {
		branch := strings.TrimSpace(in.BranchForContractRef)
		if branch == "" {
			branch = tenant.DefaultBranch
		}
		if ont, oerr := s.compiledLoader(ctx, ontology, branch); oerr == nil && ont != nil {
			missing := validateContractRefs(ont, runtimeName, discovered)
			if len(missing) > 0 {
				return failRelease("FUNCTION_CONTRACT_MISMATCH", http.StatusUnprocessableEntity, formatMissingRefsErr(missing), missing, rel.ContainerIDs)
			}
		}
	}

	rel.Status = StatusReady
	rel.HealthStatus = "HEALTHY"
	updated, err := s.store.UpdateRelease(ctx, rel)
	if err != nil {
		return nil, err
	}
	rel = *updated

	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      AuditReleaseDeploy,
		Actor:       actor,
		ToVersion:   rel.Version,
		Summary:     fmt.Sprintf("Deployed release %s (%s, %d function(s) discovered)", rel.Version, rel.Driver, len(rel.DiscoveredFunctions)),
		Details: map[string]any{
			"driver":      rel.Driver,
			"imageRef":    rel.ImageRef,
			"imageDigest": rel.ImageDigest,
			"endpoints":   rel.Endpoints,
			"replicas":    rel.Replicas,
		},
	})

	// Automatically promote when explicitly requested or when this is the package's first active release.
	if in.PromoteImmediately || pkg.ActiveReleaseID == "" {
		promoted, perr := s.PromoteRelease(ctx, ontology, runtimeName, rel.Version, actor)
		if perr != nil {
			return nil, perr
		}
		return promoted, nil
	}
	s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
	return &rel, nil
}

// UpdateRollout updates canary traffic weight (0-100%) and targeted routing rules (HEADER/GROUP/BRANCH).
func (s *Service) UpdateRollout(ctx context.Context, ontology, runtimeName string, in RolloutUpdateInput, actor string) (*Package, error) {
	if in.CanaryWeight < 0 || in.CanaryWeight > 100 {
		return nil, apperr.BadRequest("INVALID_CANARY_WEIGHT", "canaryWeight must be between 0 and 100")
	}
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	rels, err := s.store.ListReleases(ctx, pkg.ID)
	if err != nil {
		return nil, err
	}
	byVersion := map[string]Release{}
	byID := map[string]Release{}
	for _, r := range rels {
		byVersion[r.Version] = r
		byID[r.ID] = r
	}

	nextCanaryID := ""
	nextWeight := in.CanaryWeight
	if strings.TrimSpace(in.CanaryVersion) != "" {
		cand, ok := byVersion[strings.TrimSpace(in.CanaryVersion)]
		if !ok {
			return nil, apperr.NotFound("release version %q not found for %s", in.CanaryVersion, runtimeName)
		}
		if cand.ID == pkg.ActiveReleaseID {
			return nil, apperr.BadRequest("CANARY_SAME_AS_ACTIVE", "canary version %q is already the active stable release", cand.Version)
		}
		if cand.Status != StatusReady && cand.Status != StatusCanary && cand.Status != StatusStandby {
			return nil, apperr.Conflict("RELEASE_NOT_ROUTABLE", "release %q is %s and cannot receive canary traffic", cand.Version, cand.Status)
		}
		nextCanaryID = cand.ID
	} else {
		nextWeight = 0
	}

	// Validate targeted routing rules.
	cleanRules := make([]RolloutRule, 0, len(in.RolloutRules))
	for idx, rule := range in.RolloutRules {
		kind := strings.ToUpper(strings.TrimSpace(rule.Kind))
		if kind != RuleKindHeader && kind != RuleKindGroup && kind != RuleKindBranch {
			return nil, apperr.BadRequest("INVALID_ROLLOUT_RULE", "rule #%d kind must be HEADER, GROUP, or BRANCH", idx+1)
		}
		mv := strings.TrimSpace(rule.MatchValue)
		tv := strings.TrimSpace(rule.TargetVersion)
		if mv == "" || tv == "" {
			return nil, apperr.BadRequest("INVALID_ROLLOUT_RULE", "rule #%d matchValue and targetVersion are required", idx+1)
		}
		targetRel, ok := byVersion[tv]
		if !ok || (targetRel.Status != StatusActive && targetRel.Status != StatusCanary && targetRel.Status != StatusReady && targetRel.Status != StatusStandby) {
			return nil, apperr.BadRequest("INVALID_ROLLOUT_TARGET", "rule #%d target version %q is not routable", idx+1, tv)
		}
		rid := strings.TrimSpace(rule.ID)
		if rid == "" {
			rid = fmt.Sprintf("rule_%d", idx+1)
		}
		cleanRules = append(cleanRules, RolloutRule{
			ID:            rid,
			Kind:          kind,
			MatchValue:    mv,
			TargetVersion: tv,
			Description:   strings.TrimSpace(rule.Description),
		})
	}

	// Transition old canary back to READY/STANDBY if replaced or cleared.
	if pkg.CanaryReleaseID != "" && pkg.CanaryReleaseID != nextCanaryID {
		if oldCanary, ok := byID[pkg.CanaryReleaseID]; ok && oldCanary.Status == StatusCanary {
			nextSt := StatusReady
			if oldCanary.ActivatedAt != nil {
				nextSt = StatusStandby
			}
			_ = s.store.SetReleaseStatus(ctx, oldCanary.ID, nextSt, nil, nil)
		}
	}
	if nextCanaryID != "" {
		_ = s.store.SetReleaseStatus(ctx, nextCanaryID, StatusCanary, nil, nil)
	}

	updated, err := s.store.UpdatePackageRouting(ctx, pkg.ID, pkg.ActiveReleaseID, nextCanaryID, nextWeight, cleanRules, actor)
	if err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      AuditRolloutUpdate,
		Actor:       actor,
		ToVersion:   strings.TrimSpace(in.CanaryVersion),
		Summary:     fmt.Sprintf("Updated rollout: canary=%q weight=%d%% rules=%d", in.CanaryVersion, nextWeight, len(cleanRules)),
		Details: map[string]any{
			"canaryVersion": strings.TrimSpace(in.CanaryVersion),
			"canaryWeight":  nextWeight,
			"ruleCount":     len(cleanRules),
		},
	})
	s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
	return s.hydratePackage(ctx, updated)
}

// PromoteRelease switches 100% traffic to targetVersion, demotes the previous ACTIVE release to
// STANDBY, and enforces the package's maxStandbyReleases warm-standby GC retention limit.
func (s *Service) PromoteRelease(ctx context.Context, ontology, runtimeName, targetVersion, actor string) (*Release, error) {
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	target, err := s.store.GetReleaseByVersion(ctx, pkg.ID, strings.TrimSpace(targetVersion))
	if err != nil {
		if errors.Is(err, ErrReleaseNotFound) {
			return nil, apperr.NotFound("release version %q not found for %s", targetVersion, runtimeName)
		}
		return nil, err
	}
	if target.Status != StatusReady && target.Status != StatusCanary && target.Status != StatusStandby && target.Status != StatusActive {
		return nil, apperr.Conflict("RELEASE_NOT_PROMOTABLE", "release %q is %s and cannot be promoted", target.Version, target.Status)
	}

	prevVersion := ""
	if pkg.ActiveReleaseID != "" && pkg.ActiveReleaseID != target.ID {
		if prev, perr := s.store.GetReleaseByID(ctx, pkg.ActiveReleaseID); perr == nil && prev != nil {
			prevVersion = prev.Version
			_ = s.store.SetReleaseStatus(ctx, prev.ID, StatusStandby, nil, nil)
		}
	}
	if pkg.CanaryReleaseID != "" && pkg.CanaryReleaseID != target.ID && pkg.CanaryReleaseID != pkg.ActiveReleaseID {
		if oldC, cerr := s.store.GetReleaseByID(ctx, pkg.CanaryReleaseID); cerr == nil && oldC != nil && oldC.Status == StatusCanary {
			st := StatusReady
			if oldC.ActivatedAt != nil {
				st = StatusStandby
			}
			_ = s.store.SetReleaseStatus(ctx, oldC.ID, st, nil, nil)
		}
	}

	now := time.Now().UTC()
	if err := s.store.SetReleaseStatus(ctx, target.ID, StatusActive, &now, nil); err != nil {
		return nil, err
	}
	target.Status = StatusActive
	target.ActivatedAt = &now

	// Retain rules whose targets remain valid; clear canary pointer & weight.
	if _, err := s.store.UpdatePackageRouting(ctx, pkg.ID, target.ID, "", 0, pkg.RolloutRules, actor); err != nil {
		return nil, err
	}
	_ = s.store.SyncLegacyRuntimeRow(ctx, pkg, target, actor)
	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      AuditReleasePromote,
		Actor:       actor,
		FromVersion: prevVersion,
		ToVersion:   target.Version,
		Summary:     fmt.Sprintf("Promoted %s to ACTIVE (100%% traffic)", target.Version),
	})

	// Enforce warm standby retention window (stop & retire oldest STANDBY containers beyond maxStandbyReleases).
	s.enforceStandbyRetention(ctx, pkg, target.ID, actor)
	s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
	return target, nil
}

// Rollback performs an instant zero-downtime traffic cutover:
// - If a canary is active and targetVersion is empty, clears canary (0%) immediately to protect stable traffic.
// - Otherwise switches ACTIVE back to targetVersion (or most recent STANDBY release) at 100% traffic.
func (s *Service) Rollback(ctx context.Context, ontology, runtimeName string, in RollbackInput, actor string, auto bool) (*Package, error) {
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	rels, err := s.store.ListReleases(ctx, pkg.ID)
	if err != nil {
		return nil, err
	}
	byID := map[string]Release{}
	byVersion := map[string]Release{}
	for _, r := range rels {
		byID[r.ID] = r
		byVersion[r.Version] = r
	}

	action := AuditReleaseRollback
	if auto {
		action = AuditAutoRollback
	}

	// Case 1: active canary present and caller did not request rolling back the stable release itself.
	if pkg.CanaryReleaseID != "" && strings.TrimSpace(in.TargetVersion) == "" {
		canary := byID[pkg.CanaryReleaseID]
		active := byID[pkg.ActiveReleaseID]
		if canary.ID != "" {
			nextSt := StatusReady
			if canary.ActivatedAt != nil {
				nextSt = StatusStandby
			}
			_ = s.store.SetReleaseStatus(ctx, canary.ID, nextSt, nil, nil)
		}
		// Remove any targeted rules pointing to the rolled-back canary version.
		filteredRules := make([]RolloutRule, 0, len(pkg.RolloutRules))
		for _, rule := range pkg.RolloutRules {
			if rule.TargetVersion != canary.Version {
				filteredRules = append(filteredRules, rule)
			}
		}
		updated, err := s.store.UpdatePackageRouting(ctx, pkg.ID, pkg.ActiveReleaseID, "", 0, filteredRules, actor)
		if err != nil {
			return nil, err
		}
		reason := strings.TrimSpace(in.Reason)
		if reason == "" {
			reason = "canary aborted; 100% traffic restored to stable active release"
		}
		_ = s.store.InsertAudit(ctx, AuditEvent{
			Ontology:    ontology,
			RuntimeName: runtimeName,
			Action:      action,
			Actor:       actor,
			FromVersion: canary.Version,
			ToVersion:   active.Version,
			Summary:     fmt.Sprintf("Rolled back canary %s -> %s (%s)", canary.Version, active.Version, reason),
			Details:     map[string]any{"auto": auto, "reason": reason},
		})
		s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
		return s.hydratePackage(ctx, updated)
	}

	// Case 2: instant rollback of ACTIVE to a STANDBY release (explicit targetVersion or most recent STANDBY).
	var target *Release
	if tv := strings.TrimSpace(in.TargetVersion); tv != "" {
		r, ok := byVersion[tv]
		if !ok {
			return nil, apperr.NotFound("rollback target release %q not found", tv)
		}
		if r.Status != StatusStandby && r.Status != StatusReady && r.Status != StatusCanary {
			return nil, apperr.Conflict("ROLLBACK_TARGET_UNAVAILABLE", "release %q is %s and cannot be rolled back to", r.Version, r.Status)
		}
		target = &r
	} else {
		for i := range rels {
			if rels[i].Status == StatusStandby && rels[i].ID != pkg.ActiveReleaseID {
				cp := rels[i]
				target = &cp
				break
			}
		}
	}
	if target == nil {
		return nil, apperr.Conflict("NO_STANDBY_RELEASE", "no warm standby release available to roll back to for %s", runtimeName)
	}

	prevActive := byID[pkg.ActiveReleaseID]
	if prevActive.ID != "" && prevActive.ID != target.ID {
		_ = s.store.SetReleaseStatus(ctx, prevActive.ID, StatusStandby, nil, nil)
	}
	if pkg.CanaryReleaseID != "" && pkg.CanaryReleaseID != target.ID {
		if oldC, ok := byID[pkg.CanaryReleaseID]; ok && oldC.Status == StatusCanary {
			_ = s.store.SetReleaseStatus(ctx, oldC.ID, StatusReady, nil, nil)
		}
	}

	now := time.Now().UTC()
	if err := s.store.SetReleaseStatus(ctx, target.ID, StatusActive, &now, nil); err != nil {
		return nil, err
	}
	target.Status = StatusActive
	target.ActivatedAt = &now

	updated, err := s.store.UpdatePackageRouting(ctx, pkg.ID, target.ID, "", 0, pkg.RolloutRules, actor)
	if err != nil {
		return nil, err
	}
	_ = s.store.SyncLegacyRuntimeRow(ctx, updated, target, actor)
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = "instant traffic cutover to warm standby release"
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      action,
		Actor:       actor,
		FromVersion: prevActive.Version,
		ToVersion:   target.Version,
		Summary:     fmt.Sprintf("Rolled back %s -> %s (%s)", prevActive.Version, target.Version, reason),
		Details:     map[string]any{"auto": auto, "reason": reason},
	})
	s.store.NotifyRuntimeChanged(ctx, ontology, runtimeName)
	return s.hydratePackage(ctx, updated)
}

// HandleAutoRollback processes a data-plane auto-rollback notification when a canary breaches
// configured error-rate or circuit-breaker limits.
func (s *Service) HandleAutoRollback(ctx context.Context, in AutoRollbackInput) (*Package, error) {
	if in.OrgID != "" {
		ctx = tenant.WithOrg(ctx, in.OrgID)
	}
	pkg, err := s.store.GetPackage(ctx, in.Ontology, in.RuntimeName)
	if err != nil {
		return nil, err
	}
	if !pkg.AutoRollbackEnabled || pkg.CanaryReleaseID == "" {
		return s.hydratePackage(ctx, pkg)
	}
	canary, err := s.store.GetReleaseByID(ctx, pkg.CanaryReleaseID)
	if err != nil || canary == nil {
		return s.hydratePackage(ctx, pkg)
	}
	if in.CanaryVersion != "" && canary.Version != in.CanaryVersion {
		// Stale report from a previously cleared canary; ignore safely.
		return s.hydratePackage(ctx, pkg)
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = fmt.Sprintf("error rate %.1f%% across %d samples exceeded threshold %.1f%%",
			in.ErrorRate*100, in.SampleCount, pkg.AutoRollbackErrorRate*100)
	}
	return s.Rollback(ctx, in.Ontology, in.RuntimeName, RollbackInput{Reason: reason}, "auto-rollback-guard", true)
}

// RetireRelease stops and removes containers for a non-active, non-canary release.
func (s *Service) RetireRelease(ctx context.Context, ontology, runtimeName, version, actor string) (*Release, error) {
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return nil, apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return nil, err
	}
	rel, err := s.store.GetReleaseByVersion(ctx, pkg.ID, strings.TrimSpace(version))
	if err != nil {
		if errors.Is(err, ErrReleaseNotFound) {
			return nil, apperr.NotFound("release %q not found", version)
		}
		return nil, err
	}
	if rel.ID == pkg.ActiveReleaseID || rel.ID == pkg.CanaryReleaseID {
		return nil, apperr.Conflict("RELEASE_IN_USE", "release %q is currently serving traffic (%s) and cannot be retired", rel.Version, rel.Status)
	}
	if drv, derr := s.driverFor(rel.Driver); derr == nil && len(rel.ContainerIDs) > 0 {
		_ = drv.Stop(ctx, rel.ContainerIDs)
	}
	now := time.Now().UTC()
	rel.Status = StatusRetired
	rel.RetiredAt = &now
	rel.HealthStatus = "STOPPED"
	rel.ContainerIDs = []string{}
	rel.Endpoints = []string{}
	updated, err := s.store.UpdateRelease(ctx, *rel)
	if err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		Ontology:    ontology,
		RuntimeName: runtimeName,
		Action:      AuditReleaseRetire,
		Actor:       actor,
		FromVersion: rel.Version,
		Summary:     fmt.Sprintf("Retired release %s and reclaimed container resources", rel.Version),
	})
	return updated, nil
}

// GetReleaseLogs fetches recent container stdout/stderr logs for a DOCKER- or KUBERNETES-hosted release.
func (s *Service) GetReleaseLogs(ctx context.Context, ontology, runtimeName, version string, tail int) (string, error) {
	pkg, err := s.store.GetPackage(ctx, ontology, runtimeName)
	if err != nil {
		if errors.Is(err, ErrPackageNotFound) {
			return "", apperr.NotFound("function package %q not found on %q", runtimeName, ontology)
		}
		return "", err
	}
	rel, err := s.store.GetReleaseByVersion(ctx, pkg.ID, strings.TrimSpace(version))
	if err != nil {
		if errors.Is(err, ErrReleaseNotFound) {
			return "", apperr.NotFound("release %q not found", version)
		}
		return "", err
	}
	drv, err := s.driverFor(rel.Driver)
	if err != nil {
		return "", err
	}
	logs, err := drv.Logs(ctx, rel.ContainerIDs, tail)
	if errors.Is(err, ErrNoLogsForDriver) {
		return "", apperr.BadRequest("EXTERNAL_DRIVER_NO_LOGS", "%v", err)
	}
	return logs, err
}

// BuildRoutingSnapshot produces the complete internal routing table across hosted function packages
// and legacy oms.function_runtime rows (with decrypted per-package bearer tokens).
func (s *Service) BuildRoutingSnapshot(ctx context.Context) ([]RoutingEntry, error) {
	pkgs, err := s.store.ListPackages(ctx, "")
	if err != nil {
		return nil, err
	}
	pins, _ := s.store.ListBranchPins(ctx)
	pinMap := map[string]map[string]string{} // "ont\x00rt" -> branch -> version
	for _, p := range pins {
		k := p.Ontology + "\x00" + p.RuntimeName
		if pinMap[k] == nil {
			pinMap[k] = map[string]string{}
		}
		pinMap[k][p.Branch] = p.TargetVersion
	}

	seen := map[string]bool{}
	out := make([]RoutingEntry, 0, len(pkgs))

	for _, pkg := range pkgs {
		rels, rerr := s.store.ListReleases(ctx, pkg.ID)
		if rerr != nil {
			continue
		}
		entry := RoutingEntry{
			OrgID:                  pkg.OrgID,
			Ontology:               pkg.Ontology,
			RuntimeName:            pkg.RuntimeName,
			Driver:                 pkg.Driver,
			Status:                 "ACTIVE",
			TimeoutMs:              pkg.DefaultTimeoutMs,
			MaxConcurrency:         pkg.DefaultMaxConcurrency,
			AutoRollbackEnabled:    pkg.AutoRollbackEnabled,
			AutoRollbackErrorRate:  pkg.AutoRollbackErrorRate,
			AutoRollbackMinSamples: pkg.AutoRollbackMinSamples,
			CanaryWeight:           pkg.CanaryWeight,
			RolloutRules:           pkg.RolloutRules,
			BranchPins:             pinMap[pkg.Ontology+"\x00"+pkg.RuntimeName],
			Targets:                map[string]RouteTarget{},
		}
		if s.cipher != nil && len(pkg.tokenEnc) > 0 {
			if tok, terr := s.cipher.Open(pkg.tokenEnc, pkg.tokenNonce); terr == nil {
				entry.BearerToken = tok
			}
		}
		for _, r := range rels {
			if len(r.Endpoints) == 0 {
				continue
			}
			if r.Status == StatusRetired || r.Status == StatusFailed || r.Status == StatusDeploying {
				continue
			}
			entry.Targets[r.Version] = RouteTarget{
				ReleaseID:   r.ID,
				Version:     r.Version,
				Status:      r.Status,
				Driver:      r.Driver,
				Endpoints:   r.Endpoints,
				ImageDigest: r.ImageDigest,
			}
			if r.ID == pkg.ActiveReleaseID {
				entry.ActiveVersion = r.Version
			}
			if r.ID == pkg.CanaryReleaseID {
				entry.CanaryVersion = r.Version
			}
		}
		if len(entry.Targets) == 0 {
			continue
		}
		seen[pkg.Ontology+"\x00"+pkg.RuntimeName] = true
		out = append(out, entry)
	}

	// Backward compatibility: include any active legacy oms.function_runtime rows not yet migrated to function_package.
	legacyRows, err := s.store.ListLegacyMainRuntimes(ctx)
	if err == nil {
		for _, lr := range legacyRows {
			key := lr.Ontology + "\x00" + lr.RuntimeName
			if seen[key] || strings.TrimSpace(lr.BaseURL) == "" {
				continue
			}
			tok := ""
			if lr.AuthTokenRef != "" && s.secretResolver != nil {
				if resolved, serr := s.secretResolver(ctx, lr.AuthTokenRef); serr == nil {
					tok = resolved
				}
			}
			out = append(out, RoutingEntry{
				OrgID:          lr.OrgID,
				Ontology:       lr.Ontology,
				RuntimeName:    lr.RuntimeName,
				Driver:         DriverExternal,
				Status:         "ACTIVE",
				BearerToken:    tok,
				TimeoutMs:      lr.TimeoutMs,
				MaxConcurrency: lr.MaxConcurrency,
				ActiveVersion:  "v1",
				Targets: map[string]RouteTarget{
					"v1": {
						Version:   "v1",
						Status:    StatusActive,
						Driver:    DriverExternal,
						Endpoints: []string{lr.BaseURL},
					},
				},
			})
		}
	}
	return out, nil
}

func (s *Service) enforceStandbyRetention(ctx context.Context, pkg *Package, keepActiveID, actor string) {
	if pkg == nil {
		return
	}
	rels, err := s.store.ListReleases(ctx, pkg.ID)
	if err != nil {
		return
	}
	pinnedVersions := map[string]bool{}
	for _, rule := range pkg.RolloutRules {
		pinnedVersions[rule.TargetVersion] = true
	}
	standbyKept := 0
	for _, r := range rels {
		if r.ID == keepActiveID || r.ID == pkg.CanaryReleaseID || r.Status != StatusStandby {
			continue
		}
		if pinnedVersions[r.Version] {
			continue
		}
		standbyKept++
		if standbyKept > pkg.MaxStandbyReleases {
			_, _ = s.RetireRelease(ctx, pkg.Ontology, pkg.RuntimeName, r.Version, actor)
		}
	}
}

func (s *Service) waitForAllHealthy(ctx context.Context, endpoints []string) error {
	if len(endpoints) == 0 {
		return fmt.Errorf("no endpoints produced by driver")
	}
	deadline := time.Now().Add(s.probeTimeout)
	for {
		var lastErr error
		allOK := true
		for _, ep := range endpoints {
			if err := probeEndpointHealth(ctx, s.httpClient, ep); err != nil {
				allOK = false
				lastErr = fmt.Errorf("%s: %w", ep, err)
				break
			}
		}
		if allOK {
			return nil
		}
		if time.Now().After(deadline) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.probeInterval):
		}
	}
}

func (s *Service) fetchManifest(ctx context.Context, endpoint, bearerToken string, allowUnauthFallback bool) ([]DiscoveredFunction, error) {
	doFetch := func(tok string) (int, []DiscoveredFunction, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpoint, "/")+"/functions", nil)
		if err != nil {
			return 0, nil, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := s.httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var parsed struct {
			Functions []DiscoveredFunction `json:"functions"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return resp.StatusCode, nil, fmt.Errorf("invalid manifest JSON: %w", err)
		}
		if parsed.Functions == nil {
			parsed.Functions = []DiscoveredFunction{}
		}
		return resp.StatusCode, parsed.Functions, nil
	}
	code, fns, err := doFetch(bearerToken)
	if err != nil && code == http.StatusUnauthorized && allowUnauthFallback && bearerToken != "" {
		_, fns2, err2 := doFetch("")
		if err2 == nil {
			return fns2, nil
		}
	}
	return fns, err
}

// validateContractRefs verifies every ActionType and FunctionType bound to runtimeName in ont is
// advertised by the release's GET /functions manifest.
func validateContractRefs(ont *spec.CompiledOntology, runtimeName string, discovered []DiscoveredFunction) []string {
	if ont == nil {
		return nil
	}
	have := map[string]bool{}
	for _, fn := range discovered {
		have[fn.Ref] = true
	}
	missingSet := map[string]bool{}
	for _, at := range ont.ActionTypes {
		if at != nil && at.Function != nil && at.Function.Runtime == runtimeName {
			if !have[at.Function.Ref] {
				missingSet[at.Function.Ref] = true
			}
		}
	}
	for _, ft := range ont.FunctionTypes {
		if ft != nil && !ft.IsLLM() && ft.Expression == "" && ft.Function.Runtime == runtimeName {
			if !have[ft.Function.Ref] {
				missingSet[ft.Function.Ref] = true
			}
		}
	}
	if len(missingSet) == 0 {
		return nil
	}
	out := make([]string, 0, len(missingSet))
	for ref := range missingSet {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}
