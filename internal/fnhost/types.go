// Package fnhost manages containerized function hosting (Docker / Rootless Podman, optional
// Kubernetes, and External drivers), immutable versioned releases, contract validation gates,
// canary traffic routing, warm standby retention, and automatic or instant rollback.
package fnhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/acme/ontology/internal/secrets"
)

const (
	DriverDocker     = "DOCKER"
	DriverKubernetes = "KUBERNETES"
	DriverExternal   = "EXTERNAL"

	StatusDeploying = "DEPLOYING"
	StatusReady     = "READY"
	StatusCanary    = "CANARY"
	StatusActive    = "ACTIVE"
	StatusStandby   = "STANDBY"
	StatusRetired   = "RETIRED"
	StatusFailed    = "FAILED"

	RuleKindHeader = "HEADER"
	RuleKindGroup  = "GROUP"
	RuleKindBranch = "BRANCH"

	AuditPackageUpsert   = "PACKAGE_UPSERT"
	AuditReleaseDeploy   = "RELEASE_DEPLOY"
	AuditReleaseFailed   = "RELEASE_FAILED"
	AuditReleasePromote  = "RELEASE_PROMOTE"
	AuditRolloutUpdate   = "ROLLOUT_UPDATE"
	AuditReleaseRollback = "RELEASE_ROLLBACK"
	AuditAutoRollback    = "AUTO_ROLLBACK"
	AuditReleaseRetire   = "RELEASE_RETIRE"
	AuditTokenRotate     = "TOKEN_ROTATE"

	// RuntimeChannel matches oms.RuntimeChannel so data-plane registries hot-reload on every change.
	RuntimeChannel = "oms_runtime"

	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedByValue = "ontology-fnhost"

	// ComputeTokenMountDir is the read-only directory where managed Compute Modules receive their auto-rotated 15m JWT.
	ComputeTokenMountDir  = "/var/run/ontology"
	ComputeTokenMountPath = "/var/run/ontology/token"
)

var (
	validVersionRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	validEnvKeyRe  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

	ErrPackageNotFound       = errors.New("function package not found")
	ErrReleaseNotFound       = errors.New("function release not found")
	ErrComputeModuleNotFound = errors.New("compute module not found")
	ErrNoLogsForDriver       = errors.New("container logs are only available for DOCKER- or KUBERNETES-hosted releases")
)

// DiscoveredFunction describes one function advertised by a runtime's GET /functions manifest.
type DiscoveredFunction struct {
	Ref         string `json:"ref"`
	Kind        string `json:"kind"` // action | query
	Description string `json:"description,omitempty"`
}

// RolloutRule directs matching invocations to a specific hosted release version before weighted splits.
type RolloutRule struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"` // HEADER | GROUP | BRANCH
	MatchValue    string `json:"matchValue"`
	TargetVersion string `json:"targetVersion"`
	Description   string `json:"description,omitempty"`
}

// Package is a persisted logical function runtime managed by OMS (oms.function_package).
type Package struct {
	ID                     string        `json:"id"`
	OrgID                  string        `json:"orgId"`
	Ontology               string        `json:"ontology"`
	RuntimeName            string        `json:"runtimeName"`
	Driver                 string        `json:"driver"`   // DOCKER | EXTERNAL
	Language               string        `json:"language"` // go | typescript | python | custom
	Description            string        `json:"description,omitempty"`
	RuntimeTokenHint       string        `json:"runtimeTokenHint,omitempty"`
	DefaultTimeoutMs       int           `json:"defaultTimeoutMs"`
	DefaultMaxConcurrency  int           `json:"defaultMaxConcurrency"`
	MaxStandbyReleases     int           `json:"maxStandbyReleases"`
	AutoRollbackEnabled    bool          `json:"autoRollbackEnabled"`
	AutoRollbackErrorRate  float64       `json:"autoRollbackErrorRate"`
	AutoRollbackMinSamples int           `json:"autoRollbackMinSamples"`
	ActiveReleaseID        string        `json:"activeReleaseId,omitempty"`
	CanaryReleaseID        string        `json:"canaryReleaseId,omitempty"`
	CanaryWeight           int           `json:"canaryWeight"`
	RolloutRules           []RolloutRule `json:"rolloutRules"`
	CreatedBy              string        `json:"createdBy,omitempty"`
	UpdatedBy              string        `json:"updatedBy,omitempty"`
	CreatedAt              time.Time     `json:"createdAt"`
	UpdatedAt              time.Time     `json:"updatedAt"`

	// Hydrated summaries attached on API read responses (never persisted as columns).
	ActiveRelease *Release `json:"activeRelease,omitempty"`
	CanaryRelease *Release `json:"canaryRelease,omitempty"`
	ReleaseCount  int      `json:"releaseCount,omitempty"`

	// Encrypted token columns kept unexported from public JSON serialization.
	tokenEnc   []byte
	tokenNonce []byte
}

// Release is one immutable versioned container or external deployment (oms.function_release).
type Release struct {
	ID                  string               `json:"id"`
	OrgID               string               `json:"orgId"`
	PackageID           string               `json:"packageId"`
	Ontology            string               `json:"ontology"`
	RuntimeName         string               `json:"runtimeName"`
	Version             string               `json:"version"`
	Seq                 int64                `json:"seq"`
	Driver              string               `json:"driver"` // DOCKER | EXTERNAL
	ImageRef            string               `json:"imageRef,omitempty"`
	ImageDigest         string               `json:"imageDigest,omitempty"`
	ExternalURL         string               `json:"externalUrl,omitempty"`
	ContainerPort       int                  `json:"containerPort"`
	Replicas            int                  `json:"replicas"`
	CPUMillicores       int                  `json:"cpuMillicores"`
	MemoryMB            int                  `json:"memoryMb"`
	PIDsLimit           int                  `json:"pidsLimit"`
	EnvSecretRefs       map[string]string    `json:"envSecretRefs,omitempty"`
	Status              string               `json:"status"`
	Endpoints           []string             `json:"endpoints"`
	ContainerIDs        []string             `json:"containerIds"`
	DiscoveredFunctions []DiscoveredFunction `json:"discoveredFunctions"`
	MissingContractRefs []string             `json:"missingContractRefs"`
	HealthStatus        string               `json:"healthStatus"`
	FailureReason       string               `json:"failureReason,omitempty"`
	Notes               string               `json:"notes,omitempty"`
	CreatedBy           string               `json:"createdBy,omitempty"`
	CreatedAt           time.Time            `json:"createdAt"`
	ActivatedAt         *time.Time           `json:"activatedAt,omitempty"`
	RetiredAt           *time.Time           `json:"retiredAt,omitempty"`
}

// AuditEvent records one immutable hosting governance event in oms.function_host_audit.
type AuditEvent struct {
	ID          int64          `json:"id"`
	OrgID       string         `json:"orgId"`
	Ontology    string         `json:"ontology"`
	RuntimeName string         `json:"runtimeName"`
	Action      string         `json:"action"`
	Actor       string         `json:"actor"`
	FromVersion string         `json:"fromVersion,omitempty"`
	ToVersion   string         `json:"toVersion,omitempty"`
	Summary     string         `json:"summary"`
	Details     map[string]any `json:"details,omitempty"`
	CreatedAt   time.Time      `json:"createdAt"`
}

// RouteTarget is one versioned runtime backend pushed to data-plane callers.
type RouteTarget struct {
	ReleaseID   string   `json:"releaseId"`
	Version     string   `json:"version"`
	Status      string   `json:"status"`
	Driver      string   `json:"driver"`
	Endpoints   []string `json:"endpoints"`
	ImageDigest string   `json:"imageDigest,omitempty"`
}

// RoutingEntry is the complete per-runtime multi-version routing table served over the internal
// service-authenticated endpoint to action-service, query-service, automate-service, and pipeline-runner.
type RoutingEntry struct {
	OrgID                  string                 `json:"orgId"`
	Ontology               string                 `json:"ontology"`
	RuntimeName            string                 `json:"runtimeName"`
	Driver                 string                 `json:"driver"`
	Status                 string                 `json:"status"` // ACTIVE | DISABLED
	BearerToken            string                 `json:"bearerToken,omitempty"`
	TimeoutMs              int                    `json:"timeoutMs"`
	MaxConcurrency         int                    `json:"maxConcurrency"`
	AutoRollbackEnabled    bool                   `json:"autoRollbackEnabled"`
	AutoRollbackErrorRate  float64                `json:"autoRollbackErrorRate"`
	AutoRollbackMinSamples int                    `json:"autoRollbackMinSamples"`
	ActiveVersion          string                 `json:"activeVersion,omitempty"`
	CanaryVersion          string                 `json:"canaryVersion,omitempty"`
	CanaryWeight           int                    `json:"canaryWeight"`
	RolloutRules           []RolloutRule          `json:"rolloutRules,omitempty"`
	BranchPins             map[string]string      `json:"branchPins,omitempty"` // branch -> targetVersion
	Targets                map[string]RouteTarget `json:"targets"`              // version -> RouteTarget
}

// DeploySpec carries the validated immutable container/external parameters passed to a HostDriver.
type DeploySpec struct {
	OrgID            string
	Ontology         string
	RuntimeName      string
	ReleaseID        string
	Version          string
	ImageRef         string
	ExternalURL      string
	ContainerPort    int
	Replicas         int
	CPUMillicores    int
	MemoryMB         int
	PIDsLimit        int
	MaxConcurrency   int
	BearerToken      string
	Env              map[string]string
	IsComputeModule  bool
	TokenFileContent string
	HealthPath       string
}

// TokenFileUpdater is optionally implemented by HostDrivers capable of hot-rotating
// the mounted short-lived JWT file inside running containers/pods without restarts.
type TokenFileUpdater interface {
	UpdateTokenFile(ctx context.Context, containerIDs []string, token string) error
}

// DeployOutcome reports the live endpoints, container IDs, and resolved image digest created by a driver.
type DeployOutcome struct {
	ImageDigest  string
	Endpoints    []string
	ContainerIDs []string
}

// HostDriver abstracts container lifecycle operations across Docker/Podman, External, and Fake implementations.
type HostDriver interface {
	Kind() string
	Deploy(ctx context.Context, spec DeploySpec) (DeployOutcome, error)
	Stop(ctx context.Context, containerIDs []string) error
	Logs(ctx context.Context, containerIDs []string, tail int) (string, error)
	InspectHealth(ctx context.Context, containerIDs []string) (string, error)
}

// UpdatePackageInput configures per-package hosting settings.
type UpdatePackageInput struct {
	Driver                 string   `json:"driver,omitempty"`
	Language               string   `json:"language,omitempty"`
	Description            *string  `json:"description,omitempty"`
	DefaultTimeoutMs       *int     `json:"defaultTimeoutMs,omitempty"`
	DefaultMaxConcurrency  *int     `json:"defaultMaxConcurrency,omitempty"`
	MaxStandbyReleases     *int     `json:"maxStandbyReleases,omitempty"`
	AutoRollbackEnabled    *bool    `json:"autoRollbackEnabled,omitempty"`
	AutoRollbackErrorRate  *float64 `json:"autoRollbackErrorRate,omitempty"`
	AutoRollbackMinSamples *int     `json:"autoRollbackMinSamples,omitempty"`
}

// CreateReleaseInput requests deploying a new immutable version of a function package.
type CreateReleaseInput struct {
	Version              string            `json:"version,omitempty"`
	Driver               string            `json:"driver,omitempty"`
	Language             string            `json:"language,omitempty"`
	ImageRef             string            `json:"imageRef,omitempty"`
	ExternalURL          string            `json:"externalUrl,omitempty"`
	ContainerPort        int               `json:"containerPort,omitempty"`
	Replicas             int               `json:"replicas,omitempty"`
	CPUMillicores        int               `json:"cpuMillicores,omitempty"`
	MemoryMB             int               `json:"memoryMb,omitempty"`
	PIDsLimit            int               `json:"pidsLimit,omitempty"`
	EnvSecretRefs        map[string]string `json:"envSecretRefs,omitempty"`
	Notes                string            `json:"notes,omitempty"`
	PromoteImmediately   bool              `json:"promoteImmediately,omitempty"`
	SkipContractCheck    bool              `json:"skipContractCheck,omitempty"`
	BranchForContractRef string            `json:"branch,omitempty"`
}

// RolloutUpdateInput adjusts canary traffic weighting and targeted routing rules.
type RolloutUpdateInput struct {
	CanaryVersion string        `json:"canaryVersion"`
	CanaryWeight  int           `json:"canaryWeight"`
	RolloutRules  []RolloutRule `json:"rolloutRules"`
}

// PromoteInput promotes a READY or CANARY release to ACTIVE (100% traffic).
type PromoteInput struct {
	Version string `json:"version"`
}

// RollbackInput switches traffic back to a standby release (or clears a failing canary).
type RollbackInput struct {
	TargetVersion string `json:"targetVersion,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// AutoRollbackInput is sent by data-plane services when a canary exceeds error-rate or breaker limits.
type AutoRollbackInput struct {
	OrgID         string  `json:"orgId,omitempty"`
	Ontology      string  `json:"ontology"`
	RuntimeName   string  `json:"runtimeName"`
	CanaryVersion string  `json:"canaryVersion"`
	ErrorRate     float64 `json:"errorRate"`
	SampleCount   int     `json:"sampleCount"`
	Reason        string  `json:"reason"`
}

// TokenCipher seals and opens per-package runtime bearer tokens with AES-256-GCM and dual-key rotation.
type TokenCipher struct {
	primary  []byte
	previous [][]byte
}

// TokenCipherFromEnv loads ONTO_SECRETS_MASTER_KEY (and optional ONTO_SECRETS_MASTER_KEY_PREVIOUS).
// When unset, Seal/Open gracefully fall back to a process-scoped ephemeral key only if allowed, or error.
func TokenCipherFromEnv() (*TokenCipher, error) {
	raw := strings.TrimSpace(os.Getenv(secrets.EnvMasterKey))
	if raw == "" {
		return nil, nil
	}
	primary, err := secrets.ParseMasterKey(raw)
	if err != nil {
		return nil, err
	}
	prev, err := secrets.ParsePreviousMasterKeys(os.Getenv(secrets.EnvMasterKeyPrevious))
	if err != nil {
		return nil, err
	}
	return &TokenCipher{primary: primary, previous: prev}, nil
}

// NewTokenCipher constructs a TokenCipher with explicit 32-byte key material (primarily for tests).
func NewTokenCipher(primary []byte, previous ...[]byte) *TokenCipher {
	return &TokenCipher{primary: primary, previous: previous}
}

// Seal encrypts plaintext bearer token bytes with the active master key.
func (c *TokenCipher) Seal(plaintext string) (ciphertext, nonce []byte, err error) {
	if c == nil || len(c.primary) == 0 {
		return nil, nil, secrets.ErrMasterKeyNotConfigured
	}
	return secrets.Encrypt(c.primary, []byte(plaintext))
}

// Open decrypts a sealed bearer token using the active key or any retired rotation key.
func (c *TokenCipher) Open(ciphertext, nonce []byte) (string, error) {
	if len(ciphertext) == 0 || len(nonce) == 0 {
		return "", nil
	}
	if c == nil || len(c.primary) == 0 {
		return "", secrets.ErrMasterKeyNotConfigured
	}
	if pt, err := secrets.Decrypt(c.primary, ciphertext, nonce); err == nil {
		return string(pt), nil
	}
	for _, k := range c.previous {
		if pt, err := secrets.Decrypt(k, ciphertext, nonce); err == nil {
			return string(pt), nil
		}
	}
	return "", fmt.Errorf("failed to decrypt runtime bearer token with active or previous master keys")
}

// GenerateRuntimeToken mints a cryptographically random per-package bearer token and safe hint.
func GenerateRuntimeToken() (token, hint string, err error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	tok := "fntok_" + hex.EncodeToString(buf)
	return tok, "fntok_..." + tok[len(tok)-6:], nil
}
