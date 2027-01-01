package fnhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const (
	ComputeStatusDeploying = "DEPLOYING"
	ComputeStatusRunning   = "RUNNING"
	ComputeStatusDegraded  = "DEGRADED"
	ComputeStatusStopped   = "STOPPED"
	ComputeStatusFailed    = "FAILED"

	ReplicaStatusStarting   = "STARTING"
	ReplicaStatusHealthy    = "HEALTHY"
	ReplicaStatusUnhealthy  = "UNHEALTHY"
	ReplicaStatusRestarting = "RESTARTING"
	ReplicaStatusStopped    = "STOPPED"

	AuditComputeUpsert      = "COMPUTE_MODULE_UPSERT"
	AuditComputeStart       = "COMPUTE_MODULE_START"
	AuditComputeStop        = "COMPUTE_MODULE_STOP"
	AuditComputeScale       = "COMPUTE_MODULE_SCALE"
	AuditComputeRestart     = "COMPUTE_MODULE_RESTART"
	AuditComputeTokenRotate = "COMPUTE_MODULE_TOKEN_ROTATE"
	AuditComputeSelfHeal    = "COMPUTE_MODULE_SELF_HEAL"
	AuditComputeRevoked     = "COMPUTE_MODULE_PRINCIPAL_REVOKED"
	AuditComputeDelete      = "COMPUTE_MODULE_DELETE"

	maxComputeReplicas          = 16
	replicaSelfHealThreshold    = 2
	defaultComputeModulePort    = 8080
	defaultComputeHealthPath    = "/healthz"
	defaultComputeCPUMillicores = 500
	defaultComputeMemoryMB      = 512
	defaultComputePIDsLimit     = 128
)

var validComputeModuleNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ComputeModule represents one managed persistent containerized or external workload (oms.compute_module).
type ComputeModule struct {
	ID                        string                 `json:"id"`
	OrgID                     string                 `json:"orgId"`
	Ontology                  string                 `json:"ontology"`
	ModuleName                string                 `json:"moduleName"`
	DisplayName               string                 `json:"displayName,omitempty"`
	Description               string                 `json:"description,omitempty"`
	Driver                    string                 `json:"driver"` // DOCKER | KUBERNETES | EXTERNAL
	ImageRef                  string                 `json:"imageRef,omitempty"`
	ExternalURL               string                 `json:"externalUrl,omitempty"`
	ContainerPort             int                    `json:"containerPort"`
	HealthPath                string                 `json:"healthPath"`
	DesiredReplicas           int                    `json:"desiredReplicas"`
	CPUMillicores             int                    `json:"cpuMillicores"`
	MemoryMB                  int                    `json:"memoryMb"`
	PIDsLimit                 int                    `json:"pidsLimit"`
	PrincipalID               string                 `json:"principalId"`
	EnvSecretRefs             map[string]string      `json:"envSecretRefs,omitempty"`
	Status                    string                 `json:"status"`
	StatusReason              string                 `json:"statusReason,omitempty"`
	TokenExpiresAt            *time.Time             `json:"tokenExpiresAt,omitempty"`
	TokenRotatedAt            *time.Time             `json:"tokenRotatedAt,omitempty"`
	AccumulatedComputeSeconds float64                `json:"accumulatedComputeSeconds"`
	LastAccountedAt           *time.Time             `json:"lastAccountedAt,omitempty"`
	CreatedBy                 string                 `json:"createdBy,omitempty"`
	UpdatedBy                 string                 `json:"updatedBy,omitempty"`
	CreatedAt                 time.Time              `json:"createdAt"`
	UpdatedAt                 time.Time              `json:"updatedAt"`
	Replicas                  []ComputeModuleReplica `json:"replicas"`
}

// ComputeModuleReplica tracks one running container, pod, or external instance (oms.compute_module_replica).
type ComputeModuleReplica struct {
	ID              string     `json:"id"`
	OrgID           string     `json:"orgId"`
	ModuleID        string     `json:"moduleId"`
	Ontology        string     `json:"ontology"`
	ModuleName      string     `json:"moduleName"`
	ReplicaIndex    int        `json:"replicaIndex"`
	ContainerHandle string     `json:"containerHandle,omitempty"`
	Endpoint        string     `json:"endpoint,omitempty"`
	Status          string     `json:"status"`
	HealthFailures  int        `json:"healthFailures"`
	RestartCount    int        `json:"restartCount"`
	LastHealthAt    *time.Time `json:"lastHealthAt,omitempty"`
	LastError       string     `json:"lastError,omitempty"`
	StartedAt       time.Time  `json:"startedAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// UpsertComputeModuleInput creates or updates a managed persistent Compute Module definition.
type UpsertComputeModuleInput struct {
	DisplayName      string            `json:"displayName,omitempty"`
	Description      string            `json:"description,omitempty"`
	Driver           string            `json:"driver,omitempty"`
	ImageRef         string            `json:"imageRef,omitempty"`
	ExternalURL      string            `json:"externalUrl,omitempty"`
	ContainerPort    int               `json:"containerPort,omitempty"`
	HealthPath       string            `json:"healthPath,omitempty"`
	DesiredReplicas  *int              `json:"desiredReplicas,omitempty"`
	CPUMillicores    int               `json:"cpuMillicores,omitempty"`
	MemoryMB         int               `json:"memoryMb,omitempty"`
	PIDsLimit        int               `json:"pidsLimit,omitempty"`
	PrincipalID      string            `json:"principalId,omitempty"`
	EnvSecretRefs    map[string]string `json:"envSecretRefs,omitempty"`
	StartImmediately bool              `json:"startImmediately,omitempty"`
}

// ScaleComputeModuleInput adjusts the desired replica count of a Compute Module.
type ScaleComputeModuleInput struct {
	Replicas       int  `json:"replicas"`
	StartIfStopped bool `json:"startIfStopped,omitempty"`
}

const computeModuleSelectCols = `
  id, org_id, ontology, module_name, display_name, description, driver,
  image_ref, external_url, container_port, health_path, desired_replicas,
  cpu_millicores, memory_mb, pids_limit, principal_id, env_secret_refs,
  status, status_reason, token_expires_at, token_rotated_at,
  accumulated_compute_seconds, last_accounted_at,
  created_by, updated_by, created_at, updated_at`

func scanComputeModule(row pgx.Row) (*ComputeModule, error) {
	var m ComputeModule
	var envRaw []byte
	err := row.Scan(
		&m.ID, &m.OrgID, &m.Ontology, &m.ModuleName, &m.DisplayName, &m.Description, &m.Driver,
		&m.ImageRef, &m.ExternalURL, &m.ContainerPort, &m.HealthPath, &m.DesiredReplicas,
		&m.CPUMillicores, &m.MemoryMB, &m.PIDsLimit, &m.PrincipalID, &envRaw,
		&m.Status, &m.StatusReason, &m.TokenExpiresAt, &m.TokenRotatedAt,
		&m.AccumulatedComputeSeconds, &m.LastAccountedAt,
		&m.CreatedBy, &m.UpdatedBy, &m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if len(envRaw) > 0 {
		_ = json.Unmarshal(envRaw, &m.EnvSecretRefs)
	}
	if m.EnvSecretRefs == nil {
		m.EnvSecretRefs = map[string]string{}
	}
	m.Replicas = []ComputeModuleReplica{}
	return &m, nil
}

const computeReplicaSelectCols = `
  id, org_id, module_id, ontology, module_name, replica_index,
  container_handle, endpoint, status, health_failures, restart_count,
  last_health_at, last_error, started_at, updated_at`

func scanComputeReplica(row pgx.Row) (*ComputeModuleReplica, error) {
	var r ComputeModuleReplica
	err := row.Scan(
		&r.ID, &r.OrgID, &r.ModuleID, &r.Ontology, &r.ModuleName, &r.ReplicaIndex,
		&r.ContainerHandle, &r.Endpoint, &r.Status, &r.HealthFailures, &r.RestartCount,
		&r.LastHealthAt, &r.LastError, &r.StartedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ListComputeModules lists all Compute Modules and their replicas for one ontology.
func (s *Store) ListComputeModules(ctx context.Context, ontology string) ([]ComputeModule, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []ComputeModule
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+computeModuleSelectCols+`
FROM oms.compute_module
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY updated_at DESC, module_name ASC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		byID := map[string]int{}
		for rows.Next() {
			m, err := scanComputeModule(rows)
			if err != nil {
				return err
			}
			byID[m.ID] = len(out)
			out = append(out, *m)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}
		rRows, err := tx.Query(ctx, `SELECT `+computeReplicaSelectCols+`
FROM oms.compute_module_replica
WHERE org_id = $1 AND ($2 = '' OR ontology = $2)
ORDER BY module_id ASC, replica_index ASC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rRows.Close()
		for rRows.Next() {
			rep, err := scanComputeReplica(rRows)
			if err != nil {
				return err
			}
			if idx, ok := byID[rep.ModuleID]; ok {
				out[idx].Replicas = append(out[idx].Replicas, *rep)
			}
		}
		return rRows.Err()
	})
	if out == nil {
		out = []ComputeModule{}
	}
	return out, err
}

// GetComputeModule fetches one Compute Module along with its replicas.
func (s *Store) GetComputeModule(ctx context.Context, ontology, moduleName string) (*ComputeModule, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ComputeModule
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		m, err := scanComputeModule(tx.QueryRow(ctx, `SELECT `+computeModuleSelectCols+`
FROM oms.compute_module
WHERE org_id = $1 AND ontology = $2 AND module_name = $3`, orgID, ontology, moduleName))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrComputeModuleNotFound
		}
		if err != nil {
			return err
		}
		rRows, err := tx.Query(ctx, `SELECT `+computeReplicaSelectCols+`
FROM oms.compute_module_replica
WHERE org_id = $1 AND module_id = $2
ORDER BY replica_index ASC`, orgID, m.ID)
		if err != nil {
			return err
		}
		defer rRows.Close()
		for rRows.Next() {
			rep, err := scanComputeReplica(rRows)
			if err != nil {
				return err
			}
			m.Replicas = append(m.Replicas, *rep)
		}
		if err := rRows.Err(); err != nil {
			return err
		}
		out = m
		return nil
	})
	return out, err
}

// UpsertComputeModule persists a Compute Module record.
func (s *Store) UpsertComputeModule(ctx context.Context, m *ComputeModule) (*ComputeModule, error) {
	envRaw, _ := json.Marshal(m.EnvSecretRefs)
	if len(envRaw) == 0 || string(envRaw) == "null" {
		envRaw = []byte("{}")
	}
	var saved *ComputeModule
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO oms.compute_module (
  id, org_id, ontology, module_name, display_name, description, driver,
  image_ref, external_url, container_port, health_path, desired_replicas,
  cpu_millicores, memory_mb, pids_limit, principal_id, env_secret_refs,
  status, status_reason, token_expires_at, token_rotated_at,
  accumulated_compute_seconds, last_accounted_at, created_by, updated_by, updated_at
) VALUES (
  $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,now()
)
ON CONFLICT (org_id, ontology, module_name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  driver = EXCLUDED.driver,
  image_ref = EXCLUDED.image_ref,
  external_url = EXCLUDED.external_url,
  container_port = EXCLUDED.container_port,
  health_path = EXCLUDED.health_path,
  desired_replicas = EXCLUDED.desired_replicas,
  cpu_millicores = EXCLUDED.cpu_millicores,
  memory_mb = EXCLUDED.memory_mb,
  pids_limit = EXCLUDED.pids_limit,
  principal_id = EXCLUDED.principal_id,
  env_secret_refs = EXCLUDED.env_secret_refs,
  status = EXCLUDED.status,
  status_reason = EXCLUDED.status_reason,
  token_expires_at = EXCLUDED.token_expires_at,
  token_rotated_at = EXCLUDED.token_rotated_at,
  accumulated_compute_seconds = EXCLUDED.accumulated_compute_seconds,
  last_accounted_at = EXCLUDED.last_accounted_at,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING `+computeModuleSelectCols,
			m.ID, m.OrgID, m.Ontology, m.ModuleName, m.DisplayName, m.Description, m.Driver,
			m.ImageRef, m.ExternalURL, m.ContainerPort, m.HealthPath, m.DesiredReplicas,
			m.CPUMillicores, m.MemoryMB, m.PIDsLimit, m.PrincipalID, envRaw,
			m.Status, m.StatusReason, m.TokenExpiresAt, m.TokenRotatedAt,
			m.AccumulatedComputeSeconds, m.LastAccountedAt, m.CreatedBy, m.UpdatedBy)
		var err error
		saved, err = scanComputeModule(row)
		return err
	})
	return saved, err
}

// ReplaceComputeModuleReplicas replaces the replica rows for one Compute Module atomically.
func (s *Store) ReplaceComputeModuleReplicas(ctx context.Context, moduleID string, replicas []ComputeModuleReplica) error {
	orgID := tenant.OrgFrom(ctx)
	return s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM oms.compute_module_replica WHERE org_id = $1 AND module_id = $2`, orgID, moduleID); err != nil {
			return err
		}
		for _, rep := range replicas {
			if _, err := tx.Exec(ctx, `
INSERT INTO oms.compute_module_replica (
  id, org_id, module_id, ontology, module_name, replica_index,
  container_handle, endpoint, status, health_failures, restart_count,
  last_health_at, last_error, started_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,now())`,
				rep.ID, orgID, moduleID, rep.Ontology, rep.ModuleName, rep.ReplicaIndex,
				rep.ContainerHandle, rep.Endpoint, rep.Status, rep.HealthFailures, rep.RestartCount,
				rep.LastHealthAt, rep.LastError, rep.StartedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateComputeModuleReplica updates health, handle, endpoint, and restart count for a single replica row.
func (s *Store) UpdateComputeModuleReplica(ctx context.Context, rep *ComputeModuleReplica) error {
	orgID := tenant.OrgFrom(ctx)
	return s.withTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE oms.compute_module_replica
SET container_handle = $3,
    endpoint = $4,
    status = $5,
    health_failures = $6,
    restart_count = $7,
    last_health_at = $8,
    last_error = $9,
    started_at = $10,
    updated_at = now()
WHERE org_id = $1 AND id = $2`,
			orgID, rep.ID, rep.ContainerHandle, rep.Endpoint, rep.Status,
			rep.HealthFailures, rep.RestartCount, rep.LastHealthAt, rep.LastError, rep.StartedAt)
		return err
	})
}

// DeleteComputeModule removes a Compute Module and cascades to its replicas.
func (s *Store) DeleteComputeModule(ctx context.Context, ontology, moduleName string) error {
	orgID := tenant.OrgFrom(ctx)
	return s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM oms.compute_module WHERE org_id = $1 AND ontology = $2 AND module_name = $3`, orgID, ontology, moduleName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrComputeModuleNotFound
		}
		return nil
	})
}

// ListActiveComputeModules lists RUNNING/DEGRADED Compute Modules for the org in ctx.
func (s *Store) ListActiveComputeModules(ctx context.Context) ([]ComputeModule, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []ComputeModule
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+computeModuleSelectCols+`
FROM oms.compute_module
WHERE org_id = $1 AND status IN ('RUNNING', 'DEGRADED')
ORDER BY token_expires_at ASC NULLS FIRST`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		byID := map[string]int{}
		for rows.Next() {
			m, err := scanComputeModule(rows)
			if err != nil {
				return err
			}
			byID[m.ID] = len(out)
			out = append(out, *m)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}
		rRows, err := tx.Query(ctx, `SELECT `+computeReplicaSelectCols+`
FROM oms.compute_module_replica
WHERE org_id = $1
ORDER BY module_id ASC, replica_index ASC`, orgID)
		if err != nil {
			return err
		}
		defer rRows.Close()
		for rRows.Next() {
			rep, err := scanComputeReplica(rRows)
			if err != nil {
				return err
			}
			if idx, ok := byID[rep.ModuleID]; ok {
				out[idx].Replicas = append(out[idx].Replicas, *rep)
			}
		}
		return rRows.Err()
	})
	return out, err
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// ListComputeModules returns all managed Compute Modules for an ontology.
func (s *Service) ListComputeModules(ctx context.Context, ontology string) ([]ComputeModule, error) {
	return s.store.ListComputeModules(ctx, ontology)
}

// GetComputeModule returns one Compute Module with its replicas.
func (s *Service) GetComputeModule(ctx context.Context, ontology, moduleName string) (*ComputeModule, error) {
	mod, err := s.store.GetComputeModule(ctx, ontology, moduleName)
	if errors.Is(err, ErrComputeModuleNotFound) {
		return nil, apperr.New(http.StatusNotFound, "COMPUTE_MODULE_NOT_FOUND", "compute module %q not found in ontology %q", moduleName, ontology)
	}
	return mod, err
}

// UpsertComputeModule creates or updates a Compute Module specification and optionally starts it immediately.
func (s *Service) UpsertComputeModule(ctx context.Context, ontology, moduleName string, in UpsertComputeModuleInput, actor string) (*ComputeModule, error) {
	moduleName = strings.TrimSpace(moduleName)
	if !validComputeModuleNameRe.MatchString(moduleName) {
		return nil, apperr.BadRequest("INVALID_MODULE_NAME", "moduleName %q must match ^[a-z][a-z0-9_-]{0,63}$", moduleName)
	}
	existing, err := s.store.GetComputeModule(ctx, ontology, moduleName)
	if err != nil && !errors.Is(err, ErrComputeModuleNotFound) {
		return nil, err
	}

	var mod ComputeModule
	if existing != nil {
		mod = *existing
	} else {
		mod = ComputeModule{
			ID:              "cmod_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14],
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        ontology,
			ModuleName:      moduleName,
			DisplayName:     moduleName,
			Driver:          DriverDocker,
			ContainerPort:   defaultComputeModulePort,
			HealthPath:      defaultComputeHealthPath,
			DesiredReplicas: 1,
			CPUMillicores:   defaultComputeCPUMillicores,
			MemoryMB:        defaultComputeMemoryMB,
			PIDsLimit:       defaultComputePIDsLimit,
			EnvSecretRefs:   map[string]string{},
			Status:          ComputeStatusStopped,
			CreatedBy:       actor,
		}
	}

	if in.DisplayName != "" {
		mod.DisplayName = strings.TrimSpace(in.DisplayName)
	}
	if in.Description != "" {
		mod.Description = strings.TrimSpace(in.Description)
	}
	if in.Driver != "" {
		drv := strings.ToUpper(strings.TrimSpace(in.Driver))
		if drv != DriverDocker && drv != DriverKubernetes && drv != DriverExternal {
			return nil, apperr.BadRequest("INVALID_DRIVER", "driver must be DOCKER, KUBERNETES, or EXTERNAL")
		}
		mod.Driver = drv
	}
	if in.ImageRef != "" {
		mod.ImageRef = strings.TrimSpace(in.ImageRef)
	}
	if in.ExternalURL != "" {
		mod.ExternalURL = strings.TrimRight(strings.TrimSpace(in.ExternalURL), "/")
	}
	if in.ContainerPort > 0 {
		if in.ContainerPort < 1 || in.ContainerPort > 65535 {
			return nil, apperr.BadRequest("INVALID_PORT", "containerPort must be between 1 and 65535")
		}
		mod.ContainerPort = in.ContainerPort
	}
	if in.HealthPath != "" {
		hp := strings.TrimSpace(in.HealthPath)
		if !strings.HasPrefix(hp, "/") {
			hp = "/" + hp
		}
		mod.HealthPath = hp
	}
	if in.DesiredReplicas != nil {
		if *in.DesiredReplicas < 0 || *in.DesiredReplicas > maxComputeReplicas {
			return nil, apperr.BadRequest("INVALID_REPLICAS", "desiredReplicas must be between 0 and %d", maxComputeReplicas)
		}
		mod.DesiredReplicas = *in.DesiredReplicas
	}
	if in.CPUMillicores > 0 {
		if in.CPUMillicores < 50 || in.CPUMillicores > 64000 {
			return nil, apperr.BadRequest("INVALID_CPU", "cpuMillicores must be between 50 and 64000")
		}
		mod.CPUMillicores = in.CPUMillicores
	}
	if in.MemoryMB > 0 {
		if in.MemoryMB < 64 || in.MemoryMB > 262144 {
			return nil, apperr.BadRequest("INVALID_MEMORY", "memoryMb must be between 64 and 262144")
		}
		mod.MemoryMB = in.MemoryMB
	}
	if in.PIDsLimit > 0 {
		if in.PIDsLimit < 16 || in.PIDsLimit > 8192 {
			return nil, apperr.BadRequest("INVALID_PIDS", "pidsLimit must be between 16 and 8192")
		}
		mod.PIDsLimit = in.PIDsLimit
	}
	if in.PrincipalID != "" {
		mod.PrincipalID = strings.TrimSpace(in.PrincipalID)
	}
	if in.EnvSecretRefs != nil {
		cleaned := map[string]string{}
		for k, v := range in.EnvSecretRefs {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if !validEnvKeyRe.MatchString(k) {
				return nil, apperr.BadRequest("INVALID_ENV_KEY", "envSecretRefs key %q must match ^[A-Z_][A-Z0-9_]{0,63}$", k)
			}
			if !strings.HasPrefix(v, "vault://") {
				return nil, apperr.BadRequest("INVALID_SECRET_REF", "envSecretRefs[%q] must use a vault:// reference", k)
			}
			cleaned[k] = v
		}
		mod.EnvSecretRefs = cleaned
	}

	if mod.PrincipalID == "" {
		return nil, apperr.BadRequest("PRINCIPAL_REQUIRED", "principalId (an active SERVICE principal granted to the ontology) is required")
	}
	if mod.Driver == DriverExternal {
		u, uerr := url.Parse(mod.ExternalURL)
		if uerr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, apperr.BadRequest("INVALID_EXTERNAL_URL", "externalUrl must be a valid http(s) URL for EXTERNAL driver")
		}
	} else {
		if err := CheckImageAllowed(mod.ImageRef, s.allowedPrefixes); err != nil {
			return nil, apperr.BadRequest("INVALID_IMAGE_REF", "%v", err)
		}
	}
	if s.computePrincipalChecker != nil {
		if err := s.computePrincipalChecker(ctx, ontology, mod.PrincipalID); err != nil {
			return nil, err
		}
	}
	mod.UpdatedBy = actor

	saved, err := s.store.UpsertComputeModule(ctx, &mod)
	if err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		OrgID:       saved.OrgID,
		Ontology:    ontology,
		RuntimeName: "compute:" + moduleName,
		Action:      AuditComputeUpsert,
		Actor:       actor,
		Summary:     fmt.Sprintf("Saved compute module %s (driver=%s, replicas=%d, principal=%s)", moduleName, saved.Driver, saved.DesiredReplicas, saved.PrincipalID),
		Details: map[string]any{
			"driver":          saved.Driver,
			"desiredReplicas": saved.DesiredReplicas,
			"principalId":     saved.PrincipalID,
		},
	})
	if in.StartImmediately && saved.DesiredReplicas > 0 {
		return s.StartComputeModule(ctx, ontology, moduleName, actor)
	}
	return s.GetComputeModule(ctx, ontology, moduleName)
}

func (s *Service) resolveComputeEnv(ctx context.Context, mod *ComputeModule) (map[string]string, error) {
	env := map[string]string{
		"ONTO_ONTOLOGY":           mod.Ontology,
		"ONTO_COMPUTE_MODULE":     mod.ModuleName,
		"ONTO_COMPUTE_TOKEN_FILE": ComputeTokenMountPath,
		"ONTO_TOKEN_FILE":         ComputeTokenMountPath,
	}
	for _, k := range []string{"ONTO_OMS_URL", "ONTO_QUERY_URL", "ONTO_ACTION_URL"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			env[k] = v
		}
	}
	for k, ref := range mod.EnvSecretRefs {
		if s.secretResolver == nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "SECRETS_UNAVAILABLE", "cannot resolve %s without secret provider", ref)
		}
		val, err := s.secretResolver(ctx, ref)
		if err != nil {
			return nil, apperr.BadRequest("SECRET_RESOLUTION_FAILED", "resolve env %s (%s): %v", k, ref, err)
		}
		env[k] = val
	}
	return env, nil
}

func (s *Service) issueComputeToken(ctx context.Context, mod *ComputeModule) (string, time.Time, bool, error) {
	if s.computeTokenIssuer == nil {
		return "", time.Time{}, false, apperr.New(http.StatusServiceUnavailable, "COMPUTE_TOKEN_ISSUER_UNAVAILABLE",
			"IAM compute module token issuer is not configured on this OMS instance")
	}
	return s.computeTokenIssuer(ctx, mod.Ontology, mod.PrincipalID, mod.ModuleName)
}

func computeElapsedSeconds(mod *ComputeModule, now time.Time) float64 {
	if mod.LastAccountedAt == nil || (mod.Status != ComputeStatusRunning && mod.Status != ComputeStatusDegraded) {
		return 0
	}
	dt := now.Sub(*mod.LastAccountedAt).Seconds()
	if dt <= 0 {
		return 0
	}
	activeCount := 0
	for _, rep := range mod.Replicas {
		if rep.Status != ReplicaStatusStopped {
			activeCount++
		}
	}
	if activeCount == 0 {
		activeCount = max(mod.DesiredReplicas, 1)
	}
	return math.Round(dt*float64(activeCount)*1000) / 1000
}

func replicaHandles(reps []ComputeModuleReplica) []string {
	out := make([]string, 0, len(reps))
	seen := map[string]struct{}{}
	for _, rep := range reps {
		h := strings.TrimSpace(rep.ContainerHandle)
		if h == "" {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	return out
}

// StartComputeModule mints a 15-minute RS256 JWT, enforces FinOps HARD_CAP, launches replicas, and records initial health.
func (s *Service) StartComputeModule(ctx context.Context, ontology, moduleName, actor string) (*ComputeModule, error) {
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return nil, err
	}
	if mod.DesiredReplicas <= 0 {
		return nil, apperr.BadRequest("ZERO_DESIRED_REPLICAS", "desiredReplicas is 0; scale to >= 1 before starting")
	}
	if s.computeFinOpsChecker != nil {
		if err := s.computeFinOpsChecker(ctx, ontology, moduleName); err != nil {
			return nil, err
		}
	}
	drv, err := s.driverFor(mod.Driver)
	if err != nil {
		return nil, err
	}

	// Mint initial 15-minute JWT for the bound SERVICE principal.
	now := s.now()
	tok, exp, revoked, err := s.issueComputeToken(ctx, mod)
	if err != nil {
		if revoked {
			mod.Status = ComputeStatusFailed
			mod.StatusReason = "PRINCIPAL_REVOKED"
			mod.TokenExpiresAt = nil
			mod.LastAccountedAt = nil
			mod.UpdatedBy = actor
			_, _ = s.store.UpsertComputeModule(ctx, mod)
			return nil, apperr.New(http.StatusForbidden, "COMPUTE_PRINCIPAL_REVOKED", "service principal %q is inactive or ungranted: %v", mod.PrincipalID, err)
		}
		return nil, err
	}

	env, err := s.resolveComputeEnv(ctx, mod)
	if err != nil {
		return nil, err
	}

	// Stop any pre-existing containers cleanly before launching fresh replicas.
	if oldHandles := replicaHandles(mod.Replicas); len(oldHandles) > 0 {
		mod.AccumulatedComputeSeconds += computeElapsedSeconds(mod, now)
		_ = drv.Stop(ctx, oldHandles)
	}

	deployID := "cmdep_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	outcome, err := drv.Deploy(ctx, DeploySpec{
		OrgID:            mod.OrgID,
		Ontology:         mod.Ontology,
		RuntimeName:      mod.ModuleName,
		ReleaseID:        deployID,
		Version:          "live",
		ImageRef:         mod.ImageRef,
		ExternalURL:      mod.ExternalURL,
		ContainerPort:    mod.ContainerPort,
		Replicas:         mod.DesiredReplicas,
		CPUMillicores:    mod.CPUMillicores,
		MemoryMB:         mod.MemoryMB,
		PIDsLimit:        mod.PIDsLimit,
		Env:              env,
		IsComputeModule:  true,
		TokenFileContent: tok,
		HealthPath:       mod.HealthPath,
	})
	if err != nil {
		mod.Status = ComputeStatusFailed
		mod.StatusReason = fmt.Sprintf("deploy failed: %v", err)
		mod.LastAccountedAt = nil
		mod.UpdatedBy = actor
		_, _ = s.store.UpsertComputeModule(ctx, mod)
		return nil, apperr.New(http.StatusBadGateway, "COMPUTE_DEPLOY_FAILED", "deploy compute module %q: %v", moduleName, err)
	}

	// Build replica tracking rows and execute an immediate health check per replica.
	replicaCount := max(len(outcome.Endpoints), len(outcome.ContainerIDs))
	if replicaCount == 0 {
		replicaCount = mod.DesiredReplicas
	}
	replicas := make([]ComputeModuleReplica, 0, replicaCount)
	healthyCount := 0
	for i := 0; i < replicaCount; i++ {
		handle := ""
		if i < len(outcome.ContainerIDs) {
			handle = outcome.ContainerIDs[i]
		} else if len(outcome.ContainerIDs) == 1 {
			handle = outcome.ContainerIDs[0]
		}
		ep := ""
		if i < len(outcome.Endpoints) {
			ep = outcome.Endpoints[i]
		} else if len(outcome.Endpoints) > 0 {
			ep = outcome.Endpoints[0]
		}
		rep := ComputeModuleReplica{
			ID:              "cmrep_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14],
			OrgID:           mod.OrgID,
			ModuleID:        mod.ID,
			Ontology:        mod.Ontology,
			ModuleName:      mod.ModuleName,
			ReplicaIndex:    i,
			ContainerHandle: handle,
			Endpoint:        ep,
			Status:          ReplicaStatusStarting,
			StartedAt:       now,
		}
		if ep != "" {
			if perr := probeEndpointPath(ctx, s.httpClient, ep, mod.HealthPath); perr == nil {
				rep.Status = ReplicaStatusHealthy
				rep.LastHealthAt = &now
				healthyCount++
			} else {
				rep.Status = ReplicaStatusUnhealthy
				rep.HealthFailures = 1
				rep.LastHealthAt = &now
				rep.LastError = perr.Error()
			}
		} else {
			rep.Status = ReplicaStatusHealthy
			rep.LastHealthAt = &now
			healthyCount++
		}
		replicas = append(replicas, rep)
	}

	if err := s.store.ReplaceComputeModuleReplicas(ctx, mod.ID, replicas); err != nil {
		return nil, err
	}

	mod.Status = ComputeStatusRunning
	mod.StatusReason = ""
	if healthyCount == 0 {
		mod.Status = ComputeStatusDegraded
		mod.StatusReason = "replicas failed initial health probe"
	} else if healthyCount < len(replicas) {
		mod.Status = ComputeStatusDegraded
		mod.StatusReason = fmt.Sprintf("%d/%d replicas healthy", healthyCount, len(replicas))
	}
	mod.TokenExpiresAt = &exp
	mod.TokenRotatedAt = &now
	mod.LastAccountedAt = &now
	mod.UpdatedBy = actor

	if _, err := s.store.UpsertComputeModule(ctx, mod); err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		OrgID:       mod.OrgID,
		Ontology:    ontology,
		RuntimeName: "compute:" + moduleName,
		Action:      AuditComputeStart,
		Actor:       actor,
		Summary:     fmt.Sprintf("Started compute module %s (%d/%d replicas healthy, token expires %s)", moduleName, healthyCount, len(replicas), exp.Format(time.RFC3339)),
		Details: map[string]any{
			"status":         mod.Status,
			"healthyCount":   healthyCount,
			"replicaCount":   len(replicas),
			"tokenExpiresAt": exp.Format(time.RFC3339),
		},
	})
	return s.GetComputeModule(ctx, ontology, moduleName)
}

// StopComputeModule stops all running replicas, accounts compute seconds, and transitions the module to STOPPED.
func (s *Service) StopComputeModule(ctx context.Context, ontology, moduleName, actor string) (*ComputeModule, error) {
	return s.stopComputeModuleWithReason(ctx, ontology, moduleName, actor, ComputeStatusStopped, "", AuditComputeStop)
}

func (s *Service) stopComputeModuleWithReason(ctx context.Context, ontology, moduleName, actor, targetStatus, reason, auditAction string) (*ComputeModule, error) {
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return nil, err
	}
	now := s.now()
	mod.AccumulatedComputeSeconds += computeElapsedSeconds(mod, now)

	if handles := replicaHandles(mod.Replicas); len(handles) > 0 {
		if drv, derr := s.driverFor(mod.Driver); derr == nil {
			_ = drv.Stop(ctx, handles)
		}
	}
	for i := range mod.Replicas {
		mod.Replicas[i].Status = ReplicaStatusStopped
		mod.Replicas[i].ContainerHandle = ""
		_ = s.store.UpdateComputeModuleReplica(ctx, &mod.Replicas[i])
	}

	mod.Status = targetStatus
	mod.StatusReason = reason
	if targetStatus == ComputeStatusFailed {
		mod.TokenExpiresAt = nil
	}
	mod.LastAccountedAt = nil
	mod.UpdatedBy = actor
	if _, err := s.store.UpsertComputeModule(ctx, mod); err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		OrgID:       mod.OrgID,
		Ontology:    ontology,
		RuntimeName: "compute:" + moduleName,
		Action:      auditAction,
		Actor:       actor,
		Summary:     fmt.Sprintf("Transitioned compute module %s to %s (%s)", moduleName, targetStatus, reason),
		Details: map[string]any{
			"status":                    targetStatus,
			"reason":                    reason,
			"accumulatedComputeSeconds": mod.AccumulatedComputeSeconds,
		},
	})
	return s.GetComputeModule(ctx, ontology, moduleName)
}

// ScaleComputeModule adjusts desiredReplicas (0..16). Scaling to 0 stops running replicas; scaling a running module applies the new count.
func (s *Service) ScaleComputeModule(ctx context.Context, ontology, moduleName string, in ScaleComputeModuleInput, actor string) (*ComputeModule, error) {
	if in.Replicas < 0 || in.Replicas > maxComputeReplicas {
		return nil, apperr.BadRequest("INVALID_REPLICAS", "replicas must be between 0 and %d", maxComputeReplicas)
	}
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return nil, err
	}
	wasActive := mod.Status == ComputeStatusRunning || mod.Status == ComputeStatusDegraded
	mod.DesiredReplicas = in.Replicas
	mod.UpdatedBy = actor
	if _, err := s.store.UpsertComputeModule(ctx, mod); err != nil {
		return nil, err
	}
	if in.Replicas == 0 {
		return s.stopComputeModuleWithReason(ctx, ontology, moduleName, actor, ComputeStatusStopped, "scaled to 0", AuditComputeScale)
	}
	if wasActive || in.StartIfStopped {
		return s.StartComputeModule(ctx, ontology, moduleName, actor)
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		OrgID:       mod.OrgID,
		Ontology:    ontology,
		RuntimeName: "compute:" + moduleName,
		Action:      AuditComputeScale,
		Actor:       actor,
		Summary:     fmt.Sprintf("Updated desired replicas of stopped compute module %s to %d", moduleName, in.Replicas),
	})
	return s.GetComputeModule(ctx, ontology, moduleName)
}

// RestartComputeModule stops and cleanly restarts a Compute Module with a freshly minted 15-minute JWT.
func (s *Service) RestartComputeModule(ctx context.Context, ontology, moduleName, actor string) (*ComputeModule, error) {
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return nil, err
	}
	if mod.DesiredReplicas == 0 {
		mod.DesiredReplicas = 1
		mod.UpdatedBy = actor
		if _, err := s.store.UpsertComputeModule(ctx, mod); err != nil {
			return nil, err
		}
	}
	if _, err := s.StopComputeModule(ctx, ontology, moduleName, actor); err != nil {
		return nil, err
	}
	return s.StartComputeModule(ctx, ontology, moduleName, actor)
}

// RotateComputeModuleToken mints a fresh 15-minute RS256 JWT and hot-pushes it to the mounted read-only token file of running replicas.
// If the bound SERVICE principal has been deactivated or its ontology grant revoked, running replicas are stopped immediately and marked FAILED (PRINCIPAL_REVOKED).
func (s *Service) RotateComputeModuleToken(ctx context.Context, ontology, moduleName, actor string) (*ComputeModule, error) {
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return nil, err
	}
	now := s.now()
	tok, exp, revoked, err := s.issueComputeToken(ctx, mod)
	if err != nil {
		if revoked {
			_, _ = s.stopComputeModuleWithReason(ctx, ontology, moduleName, actor, ComputeStatusFailed, "PRINCIPAL_REVOKED", AuditComputeRevoked)
			return nil, apperr.New(http.StatusForbidden, "COMPUTE_PRINCIPAL_REVOKED",
				"service principal %q revoked or ungranted; compute module %q has been stopped", mod.PrincipalID, moduleName)
		}
		return nil, err
	}

	if handles := replicaHandles(mod.Replicas); len(handles) > 0 {
		if drv, derr := s.driverFor(mod.Driver); derr == nil {
			if updater, ok := drv.(TokenFileUpdater); ok {
				if uerr := updater.UpdateTokenFile(ctx, handles, tok); uerr != nil {
					return nil, apperr.New(http.StatusBadGateway, "TOKEN_ROTATION_PUSH_FAILED", "push rotated token to %q: %v", moduleName, uerr)
				}
			}
		}
	}

	mod.AccumulatedComputeSeconds += computeElapsedSeconds(mod, now)
	if mod.Status == ComputeStatusRunning || mod.Status == ComputeStatusDegraded {
		mod.LastAccountedAt = &now
	}
	mod.TokenExpiresAt = &exp
	mod.TokenRotatedAt = &now
	mod.UpdatedBy = actor
	if _, err := s.store.UpsertComputeModule(ctx, mod); err != nil {
		return nil, err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		OrgID:       mod.OrgID,
		Ontology:    ontology,
		RuntimeName: "compute:" + moduleName,
		Action:      AuditComputeTokenRotate,
		Actor:       actor,
		Summary:     fmt.Sprintf("Hot-rotated 15m JWT for compute module %s (expires %s)", moduleName, exp.Format(time.RFC3339)),
		Details: map[string]any{
			"tokenExpiresAt": exp.Format(time.RFC3339),
		},
	})
	return s.GetComputeModule(ctx, ontology, moduleName)
}

// DeleteComputeModule stops any running containers and deletes the Compute Module specification.
func (s *Service) DeleteComputeModule(ctx context.Context, ontology, moduleName, actor string) error {
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return err
	}
	if handles := replicaHandles(mod.Replicas); len(handles) > 0 {
		if drv, derr := s.driverFor(mod.Driver); derr == nil {
			_ = drv.Stop(ctx, handles)
		}
	}
	if err := s.store.DeleteComputeModule(ctx, ontology, moduleName); err != nil {
		return err
	}
	_ = s.store.InsertAudit(ctx, AuditEvent{
		OrgID:       mod.OrgID,
		Ontology:    ontology,
		RuntimeName: "compute:" + moduleName,
		Action:      AuditComputeDelete,
		Actor:       actor,
		Summary:     fmt.Sprintf("Deleted compute module %s", moduleName),
	})
	return nil
}

// GetComputeModuleLogs returns recent stdout/stderr logs for a Compute Module's replicas.
func (s *Service) GetComputeModuleLogs(ctx context.Context, ontology, moduleName string, tail int) (string, error) {
	mod, err := s.GetComputeModule(ctx, ontology, moduleName)
	if err != nil {
		return "", err
	}
	drv, err := s.driverFor(mod.Driver)
	if err != nil {
		return "", err
	}
	handles := replicaHandles(mod.Replicas)
	if len(handles) == 0 && mod.Driver != DriverExternal {
		return "", nil
	}
	logs, err := drv.Logs(ctx, handles, tail)
	if errors.Is(err, ErrNoLogsForDriver) {
		return "", apperr.BadRequest("LOGS_UNSUPPORTED_FOR_DRIVER", "%v", err)
	}
	return logs, err
}

// RunComputeModuleReconciler runs the periodic compute-module reconciler loop until ctx is cancelled.
func (s *Service) RunComputeModuleReconciler(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if err := s.ReconcileComputeModulesOnce(rctx); err != nil {
				slog.Warn("compute module reconciler sweep failed", "err", err)
			}
			cancel()
		}
	}
}

// ReconcileComputeModulesOnce performs one full reconciliation pass across all organizations:
// 1) accrues compute seconds for FinOps accounting,
// 2) enforces HARD_CAP COMPUTE_SECONDS FinOps budgets,
// 3) hot-rotates 15m JWTs every 10 minutes (stopping immediately on principal revocation),
// 4) probes replica /healthz endpoints and self-heals replicas failing >= 2 consecutive checks.
func (s *Service) ReconcileComputeModulesOnce(ctx context.Context) error {
	if s == nil || s.store == nil || s.store.pool == nil {
		return nil
	}
	orgs, err := tenant.Organizations(ctx, s.store.pool)
	if err != nil {
		return err
	}
	var firstErr error
	for _, orgID := range orgs {
		orgCtx := tenant.WithOrg(ctx, orgID)
		if err := s.ReconcileOrgComputeModulesOnce(orgCtx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ReconcileOrgComputeModulesOnce runs one reconciliation sweep for the single organization bound to ctx.
func (s *Service) ReconcileOrgComputeModulesOnce(ctx context.Context) error {
	mods, err := s.store.ListActiveComputeModules(ctx)
	if err != nil {
		return err
	}
	for i := range mods {
		if rerr := s.reconcileOneComputeModule(ctx, &mods[i]); rerr != nil {
			slog.Warn("reconcile compute module failed", "org", mods[i].OrgID, "ontology", mods[i].Ontology, "module", mods[i].ModuleName, "err", rerr)
		}
	}
	return nil
}

func (s *Service) reconcileOneComputeModule(ctx context.Context, mod *ComputeModule) error {
	now := s.now()
	// 1. Accrue compute seconds.
	if delta := computeElapsedSeconds(mod, now); delta > 0 {
		mod.AccumulatedComputeSeconds += delta
		mod.LastAccountedAt = &now
		if _, err := s.store.UpsertComputeModule(ctx, mod); err != nil {
			return err
		}
	}

	// 2. Enforce HARD_CAP FinOps COMPUTE_SECONDS budget.
	if s.computeFinOpsChecker != nil {
		if err := s.computeFinOpsChecker(ctx, mod.Ontology, mod.ModuleName); err != nil {
			_, _ = s.stopComputeModuleWithReason(ctx, mod.Ontology, mod.ModuleName, "system:finops", ComputeStatusStopped, "FINOPS_BUDGET_EXCEEDED", AuditComputeStop)
			return nil
		}
	}

	// 3. Hot-rotate 15m JWT when rotated >= 10m ago or within 5m of expiry.
	needsRotate := mod.TokenExpiresAt == nil ||
		mod.TokenExpiresAt.Sub(now) <= s.computeTokenRotateLead ||
		(mod.TokenRotatedAt != nil && now.Sub(*mod.TokenRotatedAt) >= s.computeTokenRotateEvery)
	if needsRotate && s.computeTokenIssuer != nil {
		updated, err := s.RotateComputeModuleToken(ctx, mod.Ontology, mod.ModuleName, "system:reconciler")
		if err != nil {
			// Revoked principal already stopped and marked FAILED inside RotateComputeModuleToken.
			return nil
		}
		mod = updated
	}

	// 4. Probe replica /healthz and self-heal after >= 2 consecutive failures.
	if len(mod.Replicas) == 0 {
		return nil
	}
	drv, derr := s.driverFor(mod.Driver)
	healthyCount := 0
	for i := range mod.Replicas {
		rep := &mod.Replicas[i]
		if rep.Status == ReplicaStatusStopped {
			continue
		}
		if rep.Endpoint == "" {
			healthyCount++
			continue
		}
		perr := probeEndpointPath(ctx, s.httpClient, rep.Endpoint, mod.HealthPath)
		rep.LastHealthAt = &now
		if perr == nil {
			rep.Status = ReplicaStatusHealthy
			rep.HealthFailures = 0
			rep.LastError = ""
			healthyCount++
			_ = s.store.UpdateComputeModuleReplica(ctx, rep)
			continue
		}

		rep.HealthFailures++
		rep.Status = ReplicaStatusUnhealthy
		rep.LastError = perr.Error()
		_ = s.store.UpdateComputeModuleReplica(ctx, rep)

		// Self-heal containerized replicas after >= 2 consecutive health check failures.
		if rep.HealthFailures >= replicaSelfHealThreshold && derr == nil && mod.Driver != DriverExternal {
			if tok, exp, revoked, terr := s.issueComputeToken(ctx, mod); terr == nil {
				if rep.ContainerHandle != "" {
					_ = drv.Stop(ctx, []string{rep.ContainerHandle})
				}
				env, eerr := s.resolveComputeEnv(ctx, mod)
				if eerr == nil {
					healID := "cmheal_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
					outcome, rerr := drv.Deploy(ctx, DeploySpec{
						OrgID:            mod.OrgID,
						Ontology:         mod.Ontology,
						RuntimeName:      mod.ModuleName,
						ReleaseID:        healID,
						Version:          fmt.Sprintf("heal-r%d-%d", rep.ReplicaIndex, rep.RestartCount+1),
						ImageRef:         mod.ImageRef,
						ContainerPort:    mod.ContainerPort,
						Replicas:         1,
						CPUMillicores:    mod.CPUMillicores,
						MemoryMB:         mod.MemoryMB,
						PIDsLimit:        mod.PIDsLimit,
						Env:              env,
						IsComputeModule:  true,
						TokenFileContent: tok,
						HealthPath:       mod.HealthPath,
					})
					if rerr == nil && len(outcome.ContainerIDs) > 0 {
						rep.ContainerHandle = outcome.ContainerIDs[0]
						if len(outcome.Endpoints) > 0 {
							rep.Endpoint = outcome.Endpoints[0]
						}
						rep.RestartCount++
						rep.StartedAt = now
						if probeEndpointPath(ctx, s.httpClient, rep.Endpoint, mod.HealthPath) == nil {
							rep.Status = ReplicaStatusHealthy
							rep.HealthFailures = 0
							rep.LastError = ""
							healthyCount++
						} else {
							rep.Status = ReplicaStatusRestarting
						}
						_ = s.store.UpdateComputeModuleReplica(ctx, rep)
						mod.TokenExpiresAt = &exp
						mod.TokenRotatedAt = &now
						_ = s.store.InsertAudit(ctx, AuditEvent{
							OrgID:       mod.OrgID,
							Ontology:    mod.Ontology,
							RuntimeName: "compute:" + mod.ModuleName,
							Action:      AuditComputeSelfHeal,
							Actor:       "system:reconciler",
							Summary:     fmt.Sprintf("Self-healed unhealthy replica #%d of compute module %s (restarts=%d)", rep.ReplicaIndex, mod.ModuleName, rep.RestartCount),
						})
					}
				}
			} else if revoked {
				_, _ = s.stopComputeModuleWithReason(ctx, mod.Ontology, mod.ModuleName, "system:reconciler", ComputeStatusFailed, "PRINCIPAL_REVOKED", AuditComputeRevoked)
				return nil
			}
		}
	}

	nextStatus := ComputeStatusRunning
	nextReason := ""
	if healthyCount == 0 {
		nextStatus = ComputeStatusDegraded
		nextReason = fmt.Sprintf("0/%d replicas healthy", len(mod.Replicas))
	} else if healthyCount < len(mod.Replicas) {
		nextStatus = ComputeStatusDegraded
		nextReason = fmt.Sprintf("%d/%d replicas healthy", healthyCount, len(mod.Replicas))
	}
	if mod.Status != nextStatus || mod.StatusReason != nextReason {
		mod.Status = nextStatus
		mod.StatusReason = nextReason
		_, _ = s.store.UpsertComputeModule(ctx, mod)
	}
	return nil
}
