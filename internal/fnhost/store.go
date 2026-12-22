package fnhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// DB abstracts pgxpool.Pool and pgx.Tx for transactional and non-transactional queries.
type DB interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store persists function packages, releases, and audit events under PostgreSQL tenant RLS.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore builds a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

func (s *Store) withTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) withReadTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	return fn(tx)
}

// NotifyRuntimeChanged emits PostgreSQL NOTIFY oms_runtime so data-plane registries hot-reload immediately.
func (s *Store) NotifyRuntimeChanged(ctx context.Context, ontology, runtimeName string) {
	if s == nil || s.pool == nil {
		return
	}
	_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, RuntimeChannel, ontology+":"+runtimeName)
}

const packageSelectCols = `
  id, org_id, ontology, runtime_name, driver, language, description,
  runtime_token_enc, runtime_token_nonce, runtime_token_hint,
  default_timeout_ms, default_max_concurrency, max_standby_releases,
  auto_rollback_enabled, auto_rollback_error_rate, auto_rollback_min_samples,
  active_release_id, canary_release_id, canary_weight, rollout_rules,
  created_by, updated_by, created_at, updated_at`

func scanPackage(row pgx.Row) (*Package, error) {
	var p Package
	var rulesRaw []byte
	err := row.Scan(
		&p.ID, &p.OrgID, &p.Ontology, &p.RuntimeName, &p.Driver, &p.Language, &p.Description,
		&p.tokenEnc, &p.tokenNonce, &p.RuntimeTokenHint,
		&p.DefaultTimeoutMs, &p.DefaultMaxConcurrency, &p.MaxStandbyReleases,
		&p.AutoRollbackEnabled, &p.AutoRollbackErrorRate, &p.AutoRollbackMinSamples,
		&p.ActiveReleaseID, &p.CanaryReleaseID, &p.CanaryWeight, &rulesRaw,
		&p.CreatedBy, &p.UpdatedBy, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rulesRaw, &p.RolloutRules)
	if p.RolloutRules == nil {
		p.RolloutRules = []RolloutRule{}
	}
	return &p, nil
}

const releaseSelectCols = `
  id, org_id, package_id, ontology, runtime_name, version, seq, driver,
  image_ref, image_digest, external_url, container_port, replicas,
  cpu_millicores, memory_mb, pids_limit, env_secret_refs,
  status, endpoints, container_ids, discovered_functions, missing_contract_refs,
  health_status, failure_reason, notes, created_by, created_at, activated_at, retired_at`

func scanRelease(row pgx.Row) (*Release, error) {
	var r Release
	var envRaw, epsRaw, cidsRaw, fnsRaw, missRaw []byte
	err := row.Scan(
		&r.ID, &r.OrgID, &r.PackageID, &r.Ontology, &r.RuntimeName, &r.Version, &r.Seq, &r.Driver,
		&r.ImageRef, &r.ImageDigest, &r.ExternalURL, &r.ContainerPort, &r.Replicas,
		&r.CPUMillicores, &r.MemoryMB, &r.PIDsLimit, &envRaw,
		&r.Status, &epsRaw, &cidsRaw, &fnsRaw, &missRaw,
		&r.HealthStatus, &r.FailureReason, &r.Notes, &r.CreatedBy, &r.CreatedAt, &r.ActivatedAt, &r.RetiredAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(envRaw, &r.EnvSecretRefs)
	_ = json.Unmarshal(epsRaw, &r.Endpoints)
	_ = json.Unmarshal(cidsRaw, &r.ContainerIDs)
	_ = json.Unmarshal(fnsRaw, &r.DiscoveredFunctions)
	_ = json.Unmarshal(missRaw, &r.MissingContractRefs)
	if r.EnvSecretRefs == nil {
		r.EnvSecretRefs = map[string]string{}
	}
	if r.Endpoints == nil {
		r.Endpoints = []string{}
	}
	if r.ContainerIDs == nil {
		r.ContainerIDs = []string{}
	}
	if r.DiscoveredFunctions == nil {
		r.DiscoveredFunctions = []DiscoveredFunction{}
	}
	if r.MissingContractRefs == nil {
		r.MissingContractRefs = []string{}
	}
	return &r, nil
}

// GetPackage fetches one function package by (ontology, runtimeName) within the caller's tenant.
func (s *Store) GetPackage(ctx context.Context, ontology, runtimeName string) (*Package, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *Package
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		p, err := scanPackage(tx.QueryRow(ctx, `
SELECT `+packageSelectCols+`
FROM oms.function_package
WHERE org_id = $1 AND ontology = $2 AND runtime_name = $3`, orgID, ontology, runtimeName))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPackageNotFound
		}
		if err != nil {
			return err
		}
		out = p
		return nil
	})
	return out, err
}

// ListPackages returns all function packages in the caller's tenant (optionally filtered by ontology).
func (s *Store) ListPackages(ctx context.Context, ontology string) ([]Package, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []Package
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		var (
			rows pgx.Rows
			err  error
		)
		if ontology != "" {
			rows, err = tx.Query(ctx, `
SELECT `+packageSelectCols+`
FROM oms.function_package
WHERE org_id = $1 AND ontology = $2
ORDER BY runtime_name ASC`, orgID, ontology)
		} else {
			rows, err = tx.Query(ctx, `
SELECT `+packageSelectCols+`
FROM oms.function_package
WHERE org_id = $1
ORDER BY ontology ASC, runtime_name ASC`, orgID)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		out = []Package{}
		for rows.Next() {
			p, err := scanPackage(rows)
			if err != nil {
				return err
			}
			out = append(out, *p)
		}
		return rows.Err()
	})
	return out, err
}

// UpsertPackage inserts or updates a function package metadata record.
func (s *Store) UpsertPackage(ctx context.Context, pkg Package) (*Package, error) {
	orgID := tenant.OrgFrom(ctx)
	if pkg.OrgID == "" {
		pkg.OrgID = orgID
	}
	if pkg.RolloutRules == nil {
		pkg.RolloutRules = []RolloutRule{}
	}
	rulesJSON, err := json.Marshal(pkg.RolloutRules)
	if err != nil {
		return nil, err
	}
	var out *Package
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		p, err := scanPackage(tx.QueryRow(ctx, `
INSERT INTO oms.function_package (
  id, org_id, ontology, runtime_name, driver, language, description,
  runtime_token_enc, runtime_token_nonce, runtime_token_hint,
  default_timeout_ms, default_max_concurrency, max_standby_releases,
  auto_rollback_enabled, auto_rollback_error_rate, auto_rollback_min_samples,
  active_release_id, canary_release_id, canary_weight, rollout_rules,
  created_by, updated_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20::jsonb,$21,$22,now(),now())
ON CONFLICT (org_id, ontology, runtime_name) DO UPDATE SET
  driver                    = EXCLUDED.driver,
  language                  = EXCLUDED.language,
  description               = EXCLUDED.description,
  runtime_token_enc         = COALESCE(EXCLUDED.runtime_token_enc, oms.function_package.runtime_token_enc),
  runtime_token_nonce       = COALESCE(EXCLUDED.runtime_token_nonce, oms.function_package.runtime_token_nonce),
  runtime_token_hint        = CASE WHEN EXCLUDED.runtime_token_hint <> '' THEN EXCLUDED.runtime_token_hint ELSE oms.function_package.runtime_token_hint END,
  default_timeout_ms        = EXCLUDED.default_timeout_ms,
  default_max_concurrency   = EXCLUDED.default_max_concurrency,
  max_standby_releases      = EXCLUDED.max_standby_releases,
  auto_rollback_enabled     = EXCLUDED.auto_rollback_enabled,
  auto_rollback_error_rate  = EXCLUDED.auto_rollback_error_rate,
  auto_rollback_min_samples = EXCLUDED.auto_rollback_min_samples,
  active_release_id         = EXCLUDED.active_release_id,
  canary_release_id         = EXCLUDED.canary_release_id,
  canary_weight             = EXCLUDED.canary_weight,
  rollout_rules             = EXCLUDED.rollout_rules,
  updated_by                = EXCLUDED.updated_by,
  updated_at                = now()
RETURNING `+packageSelectCols,
			pkg.ID, orgID, pkg.Ontology, pkg.RuntimeName, pkg.Driver, pkg.Language, pkg.Description,
			pkg.tokenEnc, pkg.tokenNonce, pkg.RuntimeTokenHint,
			pkg.DefaultTimeoutMs, pkg.DefaultMaxConcurrency, pkg.MaxStandbyReleases,
			pkg.AutoRollbackEnabled, pkg.AutoRollbackErrorRate, pkg.AutoRollbackMinSamples,
			pkg.ActiveReleaseID, pkg.CanaryReleaseID, pkg.CanaryWeight, string(rulesJSON),
			pkg.CreatedBy, pkg.UpdatedBy,
		))
		if err != nil {
			return err
		}
		out = p
		return nil
	})
	return out, err
}

// UpdatePackageToken replaces the encrypted bearer token for a package.
func (s *Store) UpdatePackageToken(ctx context.Context, pkgID string, enc, nonce []byte, hint, actor string) (*Package, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *Package
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		p, err := scanPackage(tx.QueryRow(ctx, `
UPDATE oms.function_package
SET runtime_token_enc = $1, runtime_token_nonce = $2, runtime_token_hint = $3, updated_by = $4, updated_at = now()
WHERE org_id = $5 AND id = $6
RETURNING `+packageSelectCols, enc, nonce, hint, actor, orgID, pkgID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPackageNotFound
		}
		if err != nil {
			return err
		}
		out = p
		return nil
	})
	return out, err
}

// UpdatePackageRouting atomically updates active/canary release IDs, weight, and targeted rules.
func (s *Store) UpdatePackageRouting(ctx context.Context, pkgID, activeID, canaryID string, canaryWeight int, rules []RolloutRule, actor string) (*Package, error) {
	orgID := tenant.OrgFrom(ctx)
	if rules == nil {
		rules = []RolloutRule{}
	}
	rulesJSON, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}
	var out *Package
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		p, err := scanPackage(tx.QueryRow(ctx, `
UPDATE oms.function_package
SET active_release_id = $1, canary_release_id = $2, canary_weight = $3,
    rollout_rules = $4::jsonb, updated_by = $5, updated_at = now()
WHERE org_id = $6 AND id = $7
RETURNING `+packageSelectCols, activeID, canaryID, canaryWeight, string(rulesJSON), actor, orgID, pkgID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPackageNotFound
		}
		if err != nil {
			return err
		}
		out = p
		return nil
	})
	return out, err
}

// NextReleaseSeq returns the next monotonic release sequence number for pkgID.
func (s *Store) NextReleaseSeq(ctx context.Context, pkgID string) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var next int64
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT COALESCE(MAX(seq), 0) + 1 FROM oms.function_release WHERE org_id = $1 AND package_id = $2`,
			orgID, pkgID).Scan(&next)
	})
	return next, err
}

// InsertRelease records a new release row (typically DEPLOYING).
func (s *Store) InsertRelease(ctx context.Context, rel Release) (*Release, error) {
	orgID := tenant.OrgFrom(ctx)
	envJSON, _ := json.Marshal(rel.EnvSecretRefs)
	epsJSON, _ := json.Marshal(rel.Endpoints)
	cidsJSON, _ := json.Marshal(rel.ContainerIDs)
	fnsJSON, _ := json.Marshal(rel.DiscoveredFunctions)
	missJSON, _ := json.Marshal(rel.MissingContractRefs)
	var out *Release
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		r, err := scanRelease(tx.QueryRow(ctx, `
INSERT INTO oms.function_release (
  id, org_id, package_id, ontology, runtime_name, version, seq, driver,
  image_ref, image_digest, external_url, container_port, replicas,
  cpu_millicores, memory_mb, pids_limit, env_secret_refs,
  status, endpoints, container_ids, discovered_functions, missing_contract_refs,
  health_status, failure_reason, notes, created_by
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17::jsonb,$18,$19::jsonb,$20::jsonb,$21::jsonb,$22::jsonb,$23,$24,$25,$26)
RETURNING `+releaseSelectCols,
			rel.ID, orgID, rel.PackageID, rel.Ontology, rel.RuntimeName, rel.Version, rel.Seq, rel.Driver,
			rel.ImageRef, rel.ImageDigest, rel.ExternalURL, rel.ContainerPort, rel.Replicas,
			rel.CPUMillicores, rel.MemoryMB, rel.PIDsLimit, string(envJSON),
			rel.Status, string(epsJSON), string(cidsJSON), string(fnsJSON), string(missJSON),
			rel.HealthStatus, rel.FailureReason, rel.Notes, rel.CreatedBy,
		))
		if err != nil {
			return err
		}
		out = r
		return nil
	})
	return out, err
}

// UpdateRelease persists runtime probe results, container IDs, contract status, or lifecycle state transitions.
func (s *Store) UpdateRelease(ctx context.Context, rel Release) (*Release, error) {
	orgID := tenant.OrgFrom(ctx)
	epsJSON, _ := json.Marshal(rel.Endpoints)
	cidsJSON, _ := json.Marshal(rel.ContainerIDs)
	fnsJSON, _ := json.Marshal(rel.DiscoveredFunctions)
	missJSON, _ := json.Marshal(rel.MissingContractRefs)
	var out *Release
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		r, err := scanRelease(tx.QueryRow(ctx, `
UPDATE oms.function_release
SET image_digest = $1, status = $2, endpoints = $3::jsonb, container_ids = $4::jsonb,
    discovered_functions = $5::jsonb, missing_contract_refs = $6::jsonb,
    health_status = $7, failure_reason = $8, activated_at = $9, retired_at = $10
WHERE org_id = $11 AND id = $12
RETURNING `+releaseSelectCols,
			rel.ImageDigest, rel.Status, string(epsJSON), string(cidsJSON),
			string(fnsJSON), string(missJSON),
			rel.HealthStatus, rel.FailureReason, rel.ActivatedAt, rel.RetiredAt,
			orgID, rel.ID,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReleaseNotFound
		}
		if err != nil {
			return err
		}
		out = r
		return nil
	})
	return out, err
}

// SetReleaseStatus transitions one release's status and optional timestamps.
func (s *Store) SetReleaseStatus(ctx context.Context, releaseID, status string, activatedAt, retiredAt *time.Time) error {
	orgID := tenant.OrgFrom(ctx)
	return s.withTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE oms.function_release
SET status = $1,
    activated_at = COALESCE($2, activated_at),
    retired_at = COALESCE($3, retired_at)
WHERE org_id = $4 AND id = $5`, status, activatedAt, retiredAt, orgID, releaseID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrReleaseNotFound
		}
		return nil
	})
}

// GetReleaseByID loads a single release by ID.
func (s *Store) GetReleaseByID(ctx context.Context, releaseID string) (*Release, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *Release
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		r, err := scanRelease(tx.QueryRow(ctx, `
SELECT `+releaseSelectCols+` FROM oms.function_release WHERE org_id = $1 AND id = $2`, orgID, releaseID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReleaseNotFound
		}
		if err != nil {
			return err
		}
		out = r
		return nil
	})
	return out, err
}

// GetReleaseByVersion loads a single release by (packageID, version).
func (s *Store) GetReleaseByVersion(ctx context.Context, pkgID, version string) (*Release, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *Release
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		r, err := scanRelease(tx.QueryRow(ctx, `
SELECT `+releaseSelectCols+` FROM oms.function_release WHERE org_id = $1 AND package_id = $2 AND version = $3`, orgID, pkgID, version))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReleaseNotFound
		}
		if err != nil {
			return err
		}
		out = r
		return nil
	})
	return out, err
}

// ListReleases returns all releases of pkgID ordered newest first.
func (s *Store) ListReleases(ctx context.Context, pkgID string) ([]Release, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []Release
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+releaseSelectCols+`
FROM oms.function_release
WHERE org_id = $1 AND package_id = $2
ORDER BY seq DESC`, orgID, pkgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		out = []Release{}
		for rows.Next() {
			r, err := scanRelease(rows)
			if err != nil {
				return err
			}
			out = append(out, *r)
		}
		return rows.Err()
	})
	return out, err
}

// InsertAudit records one immutable governance event in oms.function_host_audit.
func (s *Store) InsertAudit(ctx context.Context, ev AuditEvent) error {
	orgID := tenant.OrgFrom(ctx)
	details := ev.Details
	if details == nil {
		details = map[string]any{}
	}
	rawDetails, _ := json.Marshal(details)
	return s.withTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO oms.function_host_audit (org_id, ontology, runtime_name, action, actor, from_version, to_version, summary, details)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb)`,
			orgID, ev.Ontology, ev.RuntimeName, ev.Action, ev.Actor, ev.FromVersion, ev.ToVersion, ev.Summary, string(rawDetails))
		return err
	})
}

// ListAudit returns recent hosting governance events for (ontology, runtimeName).
func (s *Store) ListAudit(ctx context.Context, ontology, runtimeName string, limit int) ([]AuditEvent, error) {
	orgID := tenant.OrgFrom(ctx)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []AuditEvent
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		var (
			rows pgx.Rows
			err  error
		)
		if runtimeName != "" {
			rows, err = tx.Query(ctx, `
SELECT id, org_id, ontology, runtime_name, action, actor, from_version, to_version, summary, details, created_at
FROM oms.function_host_audit
WHERE org_id = $1 AND ontology = $2 AND runtime_name = $3
ORDER BY created_at DESC, id DESC
LIMIT $4`, orgID, ontology, runtimeName, limit)
		} else {
			rows, err = tx.Query(ctx, `
SELECT id, org_id, ontology, runtime_name, action, actor, from_version, to_version, summary, details, created_at
FROM oms.function_host_audit
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC, id DESC
LIMIT $3`, orgID, ontology, limit)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		out = []AuditEvent{}
		for rows.Next() {
			var ev AuditEvent
			var raw []byte
			if err := rows.Scan(
				&ev.ID, &ev.OrgID, &ev.Ontology, &ev.RuntimeName, &ev.Action, &ev.Actor,
				&ev.FromVersion, &ev.ToVersion, &ev.Summary, &raw, &ev.CreatedAt,
			); err != nil {
				return err
			}
			_ = json.Unmarshal(raw, &ev.Details)
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}

// SyncLegacyRuntimeRow keeps oms.function_runtime on main synchronized with the active hosted release
// so existing list/probe/branch-overlay consumers work seamlessly.
func (s *Store) SyncLegacyRuntimeRow(ctx context.Context, pkg *Package, active *Release, actor string) error {
	if pkg == nil || active == nil || len(active.Endpoints) == 0 {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	fnsJSON, _ := json.Marshal(active.DiscoveredFunctions)
	now := time.Now().UTC()
	return s.withTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO oms.function_runtime (
  org_id, ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
  status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
  target_release_version, updated_by, updated_at
) VALUES ($1,$2,'main',$3,$4,'',$5,$6,'ACTIVE',$7::jsonb,$8,$9,false,'',$10,$11,now())
ON CONFLICT (org_id, ontology, branch, runtime_name) DO UPDATE SET
  base_url               = EXCLUDED.base_url,
  timeout_ms             = EXCLUDED.timeout_ms,
  max_concurrency        = EXCLUDED.max_concurrency,
  status                 = 'ACTIVE',
  discovered_functions   = EXCLUDED.discovered_functions,
  health_status          = EXCLUDED.health_status,
  last_checked_at        = EXCLUDED.last_checked_at,
  deleted_in_branch      = false,
  target_release_version = EXCLUDED.target_release_version,
  updated_by             = EXCLUDED.updated_by,
  updated_at             = now()`,
			orgID, pkg.Ontology, pkg.RuntimeName, active.Endpoints[0],
			pkg.DefaultTimeoutMs, pkg.DefaultMaxConcurrency, string(fnsJSON),
			active.HealthStatus, now, active.Version, actor)
		return err
	})
}

// BranchRuntimePin represents a draft-branch CoW overlay pinning a runtime to a candidate version.
type BranchRuntimePin struct {
	Ontology      string
	RuntimeName   string
	Branch        string
	TargetVersion string
}

// ListBranchPins returns non-main draft branch overlays that explicitly pin target_release_version.
func (s *Store) ListBranchPins(ctx context.Context) ([]BranchRuntimePin, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []BranchRuntimePin
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT ontology, runtime_name, branch, target_release_version
FROM oms.function_runtime
WHERE org_id = $1 AND branch <> 'main' AND deleted_in_branch = false AND target_release_version <> ''`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p BranchRuntimePin
			if err := rows.Scan(&p.Ontology, &p.RuntimeName, &p.Branch, &p.TargetVersion); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// LegacyRuntimeRow captures one active main row in oms.function_runtime for backward-compatible routing fallback.
type LegacyRuntimeRow struct {
	OrgID          string
	Ontology       string
	RuntimeName    string
	BaseURL        string
	AuthTokenRef   string
	TimeoutMs      int
	MaxConcurrency int
	Status         string
}

// ListLegacyMainRuntimes returns active main rows from oms.function_runtime in the caller's tenant.
func (s *Store) ListLegacyMainRuntimes(ctx context.Context) ([]LegacyRuntimeRow, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []LegacyRuntimeRow
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT org_id, ontology, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency, status
FROM oms.function_runtime
WHERE org_id = $1 AND branch = 'main' AND deleted_in_branch = false AND status = 'ACTIVE'`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r LegacyRuntimeRow
			if err := rows.Scan(&r.OrgID, &r.Ontology, &r.RuntimeName, &r.BaseURL, &r.AuthTokenRef, &r.TimeoutMs, &r.MaxConcurrency, &r.Status); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// ListTenantOrgs returns distinct org IDs present in function_package or function_runtime for global routing snapshots.
// When strict tenant RLS restricts queries to a single org, callers pass the active tenant context directly.
func (s *Store) ListKnownOrgs(ctx context.Context) []string {
	orgID := tenant.OrgFrom(ctx)
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return []string{orgID}
}

func formatMissingRefsErr(missing []string) string {
	return fmt.Sprintf("runtime manifest is missing required ontology function refs: %v", missing)
}
