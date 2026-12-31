package oms

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	PackageStatusActive      = "ACTIVE"
	PackageStatusSuperseded  = "SUPERSEDED"
	PackageStatusRolledBack  = "ROLLED_BACK"
	PackageStatusUninstalled = "UNINSTALLED"
)

// PackageReleaseRecord is one immutable tenant package release stored in oms.package_release.
type PackageReleaseRecord struct {
	ID              string                        `json:"id"`
	OrgID           string                        `json:"orgId"`
	PackageName     string                        `json:"packageName"`
	PackageVersion  string                        `json:"packageVersion"`
	SourceOntology  string                        `json:"sourceOntology"`
	FormatVersion   string                        `json:"formatVersion"`
	Description     string                        `json:"description,omitempty"`
	ChecksumSHA256  string                        `json:"checksumSha256"`
	ArchiveSize     int                           `json:"archiveSize"`
	Manifest        pkgbundle.PackageManifest     `json:"manifest"`
	Dependencies    []pkgbundle.PackageDependency `json:"dependencies"`
	OwnedAssets     pkgbundle.AssetOwnership      `json:"ownedAssets"`
	Yanked          bool                          `json:"yanked"`
	PublishedBy     string                        `json:"publishedBy"`
	PublishedAt     time.Time                     `json:"publishedAt"`
	SignatureAlg    string                        `json:"signatureAlg,omitempty"`
	SignerKeyID     string                        `json:"signerKeyId,omitempty"`
	SignatureStatus string                        `json:"signatureStatus"`
	ArchiveBytes    []byte                        `json:"-"`
}

// PackagePlanRequest asks OMS to compute a deterministic topological install/upgrade plan and ownership check.
type PackagePlanRequest struct {
	ArchiveBase64  string `json:"archiveBase64,omitempty"`
	PackageName    string `json:"packageName,omitempty"`
	PackageVersion string `json:"packageVersion,omitempty"`
	TargetOntology string `json:"targetOntology,omitempty"`
}

// PackagePlanResult returns the resolved dependency execution plan and any cross-package asset collisions.
type PackagePlanResult struct {
	PackageName        string                           `json:"packageName"`
	PackageVersion     string                           `json:"packageVersion"`
	TargetOntology     string                           `json:"targetOntology"`
	Steps              []pkgbundle.InstallPlanStep      `json:"steps"`
	OwnershipConflicts []pkgbundle.OwnershipConflict    `json:"ownershipConflicts"`
	Bindings           []pkgbundle.BindingSlot          `json:"bindings"`
	Manifest           pkgbundle.PackageManifest        `json:"manifest"`
	Signature          *pkgbundle.SignatureVerification `json:"signature,omitempty"`
}

// UpgradePackageInput upgrades an already-installed package to a newer release from the tenant registry.
type UpgradePackageInput struct {
	PackageName         string            `json:"packageName"`
	TargetOntology      string            `json:"targetOntology"`
	TargetVersion       string            `json:"targetVersion,omitempty"`
	Bindings            map[string]string `json:"bindings,omitempty"`
	InstallDependencies bool              `json:"installDependencies,omitempty"`
	ResolveDependencies bool              `json:"resolveDependencies,omitempty"`
	AllowTighten        bool              `json:"allowConstraintTightening,omitempty"`
}

// RollbackPackageInput rolls an installed package back to a prior release from the tenant registry.
type RollbackPackageInput struct {
	PackageName    string            `json:"packageName"`
	TargetOntology string            `json:"targetOntology"`
	TargetVersion  string            `json:"targetVersion,omitempty"`
	Bindings       map[string]string `json:"bindings,omitempty"`
	AllowTighten   bool              `json:"allowConstraintTightening,omitempty"`
}

// UninstallPackageInput removes an installed package (subject to PACKAGE_IN_USE protection).
type UninstallPackageInput struct {
	PackageName    string `json:"packageName"`
	TargetOntology string `json:"targetOntology"`
	AllowBreaking  bool   `json:"allowBreaking,omitempty"`
}

// PackageLifecycleResult reports the outcome of an upgrade, rollback, or uninstall operation.
type PackageLifecycleResult struct {
	Action          string                 `json:"action"` // UPGRADE | ROLLBACK | UNINSTALL
	PackageName     string                 `json:"packageName"`
	FromVersion     string                 `json:"fromVersion"`
	ToVersion       string                 `json:"toVersion,omitempty"`
	TargetOntology  string                 `json:"targetOntology"`
	Install         *PackageInstallRecord  `json:"install,omitempty"`
	InstalledSteps  []PackageInstallRecord `json:"installedSteps,omitempty"`
	Publish         *PublishResult         `json:"publish,omitempty"`
	RemainingActive int                    `json:"remainingActive"`
}

func newPackageReleaseID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "pkgrel_" + hex.EncodeToString(b[:])
}

func mapDependencyError(err error) error {
	var derr *pkgbundle.DependencyError
	if errors.As(err, &derr) {
		ae := apperr.Conflict(derr.Code, "%s", derr.Message)
		if len(derr.Details) > 0 {
			ae = ae.WithDetails(derr.Details)
		}
		return ae
	}
	return err
}

// --- Store layer (strict PG 19 tenant RLS via tenant.ApplyTx) ---

func (s *Store) InsertPackageRelease(ctx context.Context, rec PackageReleaseRecord, archiveBytes []byte) (*PackageReleaseRecord, error) {
	if len(archiveBytes) == 0 {
		return nil, apperr.BadRequest("EMPTY_ARCHIVE", "package archive bytes are required")
	}
	if len(archiveBytes) > pkgbundle.MaxArchiveBytes {
		return nil, apperr.BadRequest("ARCHIVE_TOO_LARGE", "package archive exceeds maximum size of %d bytes", pkgbundle.MaxArchiveBytes)
	}
	orgID := tenant.OrgFrom(ctx)
	if rec.ID == "" {
		rec.ID = newPackageReleaseID()
	}
	rec.OrgID = orgID
	rec.ArchiveSize = len(archiveBytes)
	if rec.Dependencies == nil {
		rec.Dependencies = []pkgbundle.PackageDependency{}
	}
	if rec.SignatureStatus == "" {
		rec.SignatureStatus = pkgbundle.SigStatusUnsigned
	}
	rawManifest, err := json.Marshal(rec.Manifest)
	if err != nil {
		return nil, err
	}
	rawDeps, err := json.Marshal(rec.Dependencies)
	if err != nil {
		return nil, err
	}
	rawOwned, err := json.Marshal(rec.OwnedAssets)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `
INSERT INTO oms.package_release
  (id, org_id, package_name, package_version, source_ontology, format_version, description,
   checksum_sha256, archive_bytes, manifest, dependencies, owned_assets, yanked, published_by,
   signature_alg, signer_key_id, signature_status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
RETURNING published_at`,
		rec.ID, orgID, rec.PackageName, rec.PackageVersion, rec.SourceOntology, rec.FormatVersion,
		rec.Description, rec.ChecksumSHA256, archiveBytes, rawManifest, rawDeps, rawOwned, rec.Yanked, rec.PublishedBy,
		rec.SignatureAlg, rec.SignerKeyID, rec.SignatureStatus,
	).Scan(&rec.PublishedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, apperr.Conflict("RELEASE_ALREADY_EXISTS", "package release %s@%s already exists in this tenant", rec.PackageName, rec.PackageVersion)
		}
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) ListPackageReleases(ctx context.Context, packageName string, includeYanked bool) ([]PackageReleaseRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var (
		query string
		args  []any
	)
	base := `
SELECT id, org_id, package_name, package_version, source_ontology, format_version, description,
       checksum_sha256, octet_length(archive_bytes), manifest, dependencies, owned_assets, yanked, published_by, published_at,
       signature_alg, signer_key_id, signature_status
FROM oms.package_release
WHERE org_id = $1`
	args = []any{orgID}
	if strings.TrimSpace(packageName) != "" {
		base += fmt.Sprintf(" AND package_name = $%d", len(args)+1)
		args = append(args, strings.TrimSpace(packageName))
	}
	if !includeYanked {
		base += " AND NOT yanked"
	}
	query = base + " ORDER BY package_name ASC, published_at DESC"
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PackageReleaseRecord, 0)
	for rows.Next() {
		var rec PackageReleaseRecord
		var rawManifest, rawDeps, rawOwned []byte
		if err := rows.Scan(
			&rec.ID, &rec.OrgID, &rec.PackageName, &rec.PackageVersion, &rec.SourceOntology, &rec.FormatVersion,
			&rec.Description, &rec.ChecksumSHA256, &rec.ArchiveSize, &rawManifest, &rawDeps, &rawOwned,
			&rec.Yanked, &rec.PublishedBy, &rec.PublishedAt,
			&rec.SignatureAlg, &rec.SignerKeyID, &rec.SignatureStatus,
		); err != nil {
			return nil, err
		}
		if len(rawManifest) > 0 {
			_ = json.Unmarshal(rawManifest, &rec.Manifest)
		}
		if len(rawDeps) > 0 {
			_ = json.Unmarshal(rawDeps, &rec.Dependencies)
		}
		if rec.Dependencies == nil {
			rec.Dependencies = []pkgbundle.PackageDependency{}
		}
		if len(rawOwned) > 0 {
			_ = json.Unmarshal(rawOwned, &rec.OwnedAssets)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

func (s *Store) GetPackageRelease(ctx context.Context, packageName, version string, withArchive bool) (*PackageReleaseRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var rec PackageReleaseRecord
	var rawManifest, rawDeps, rawOwned []byte
	if withArchive {
		err = tx.QueryRow(ctx, `
SELECT id, org_id, package_name, package_version, source_ontology, format_version, description,
       checksum_sha256, octet_length(archive_bytes), archive_bytes, manifest, dependencies, owned_assets, yanked, published_by, published_at,
       signature_alg, signer_key_id, signature_status
FROM oms.package_release
WHERE org_id = $1 AND package_name = $2 AND package_version = $3`, orgID, packageName, version).Scan(
			&rec.ID, &rec.OrgID, &rec.PackageName, &rec.PackageVersion, &rec.SourceOntology, &rec.FormatVersion,
			&rec.Description, &rec.ChecksumSHA256, &rec.ArchiveSize, &rec.ArchiveBytes, &rawManifest, &rawDeps, &rawOwned,
			&rec.Yanked, &rec.PublishedBy, &rec.PublishedAt,
			&rec.SignatureAlg, &rec.SignerKeyID, &rec.SignatureStatus,
		)
	} else {
		err = tx.QueryRow(ctx, `
SELECT id, org_id, package_name, package_version, source_ontology, format_version, description,
       checksum_sha256, octet_length(archive_bytes), manifest, dependencies, owned_assets, yanked, published_by, published_at,
       signature_alg, signer_key_id, signature_status
FROM oms.package_release
WHERE org_id = $1 AND package_name = $2 AND package_version = $3`, orgID, packageName, version).Scan(
			&rec.ID, &rec.OrgID, &rec.PackageName, &rec.PackageVersion, &rec.SourceOntology, &rec.FormatVersion,
			&rec.Description, &rec.ChecksumSHA256, &rec.ArchiveSize, &rawManifest, &rawDeps, &rawOwned,
			&rec.Yanked, &rec.PublishedBy, &rec.PublishedAt,
			&rec.SignatureAlg, &rec.SignerKeyID, &rec.SignatureStatus,
		)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "PACKAGE_RELEASE_NOT_FOUND", "package release %s@%s not found", packageName, version)
	}
	if err != nil {
		return nil, err
	}
	if len(rawManifest) > 0 {
		_ = json.Unmarshal(rawManifest, &rec.Manifest)
	}
	if len(rawDeps) > 0 {
		_ = json.Unmarshal(rawDeps, &rec.Dependencies)
	}
	if rec.Dependencies == nil {
		rec.Dependencies = []pkgbundle.PackageDependency{}
	}
	if len(rawOwned) > 0 {
		_ = json.Unmarshal(rawOwned, &rec.OwnedAssets)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) SetPackageReleaseYanked(ctx context.Context, packageName, version string, yanked bool) (*PackageReleaseRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `
UPDATE oms.package_release SET yanked = $4
WHERE org_id = $1 AND package_name = $2 AND package_version = $3`, orgID, packageName, version, yanked)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, apperr.New(http.StatusNotFound, "PACKAGE_RELEASE_NOT_FOUND", "package release %s@%s not found", packageName, version)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetPackageRelease(ctx, packageName, version, false)
}

func (s *Store) ListActivePackageInstalls(ctx context.Context, targetOntology string) ([]PackageInstallRecord, error) {
	all, err := s.ListPackageInstalls(ctx, targetOntology)
	if err != nil {
		return nil, err
	}
	active := make([]PackageInstallRecord, 0, len(all))
	for _, rec := range all {
		if rec.Status == "" || rec.Status == PackageStatusActive {
			active = append(active, rec)
		}
	}
	return active, nil
}

func (s *Store) GetPackageInstallByID(ctx context.Context, id string) (*PackageInstallRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var rec PackageInstallRecord
	var rawManifest, rawBindings, rawDeps, rawOwned []byte
	err = tx.QueryRow(ctx, `
SELECT id, org_id, package_name, package_version, source_ontology, target_ontology, installed_version,
       checksum_sha256, manifest, bindings, installed_by, installed_at,
       status, previous_install_id, resolved_dependencies, owned_assets,
       signature_alg, signer_key_id, signature_status
FROM oms.package_install
WHERE org_id = $1 AND id = $2`, orgID, id).Scan(
		&rec.ID, &rec.OrgID, &rec.PackageName, &rec.PackageVersion, &rec.SourceOntology,
		&rec.TargetOntology, &rec.InstalledVersion, &rec.ChecksumSHA256,
		&rawManifest, &rawBindings, &rec.InstalledBy, &rec.InstalledAt,
		&rec.Status, &rec.PreviousInstallID, &rawDeps, &rawOwned,
		&rec.SignatureAlg, &rec.SignerKeyID, &rec.SignatureStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("package install %q not found", id)
	}
	if err != nil {
		return nil, err
	}
	unmarshalInstallJSON(&rec, rawManifest, rawBindings, rawDeps, rawOwned)
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (s *Store) UpdatePackageInstallStatus(ctx context.Context, id, status string) error {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	var targetOnt, pkgName, pkgVer string
	var rawOwned []byte
	err = tx.QueryRow(ctx, `
UPDATE oms.package_install SET status = $3
WHERE org_id = $1 AND id = $2
RETURNING target_ontology, package_name, package_version, owned_assets`, orgID, id, status).
		Scan(&targetOnt, &pkgName, &pkgVer, &rawOwned)
	if err != nil {
		return err
	}
	if status != PackageStatusActive {
		if _, err := tx.Exec(ctx, `
DELETE FROM oms.package_asset_lock
WHERE org_id = $1 AND install_id = $2`, orgID, id); err != nil {
			return err
		}
	} else if len(rawOwned) > 0 {
		var owned pkgbundle.AssetOwnership
		if json.Unmarshal(rawOwned, &owned) == nil {
			if _, err := tx.Exec(ctx, `
DELETE FROM oms.package_asset_lock
WHERE org_id = $1 AND target_ontology = $2 AND package_name = $3`, orgID, targetOnt, pkgName); err != nil {
				return err
			}
			for _, entry := range owned.Entries() {
				if _, err := tx.Exec(ctx, `
INSERT INTO oms.package_asset_lock
  (org_id, target_ontology, asset_kind, asset_name, package_name, package_version, install_id)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (org_id, target_ontology, asset_kind, asset_name) DO UPDATE
  SET package_name = EXCLUDED.package_name, package_version = EXCLUDED.package_version, install_id = EXCLUDED.install_id, locked_at = now()`,
					orgID, targetOnt, entry.AssetKind, entry.AssetName, pkgName, pkgVer, id); err != nil {
					return err
				}
			}
		}
	}
	return tx.Commit(ctx)
}

func unmarshalInstallJSON(rec *PackageInstallRecord, rawManifest, rawBindings, rawDeps, rawOwned []byte) {
	if len(rawManifest) > 0 {
		_ = json.Unmarshal(rawManifest, &rec.Manifest)
	}
	if len(rawBindings) > 0 {
		_ = json.Unmarshal(rawBindings, &rec.Bindings)
	}
	if len(rawDeps) > 0 {
		_ = json.Unmarshal(rawDeps, &rec.ResolvedDependencies)
	}
	if len(rawOwned) > 0 {
		_ = json.Unmarshal(rawOwned, &rec.OwnedAssets)
	}
	if rec.Status == "" {
		rec.Status = PackageStatusActive
	}
	if rec.SignatureStatus == "" {
		rec.SignatureStatus = pkgbundle.SigStatusUnsigned
	}
}

func (s *Service) enforcePackageSignature(parsed *pkgbundle.ParsedPackage) (pkgbundle.SignatureVerification, error) {
	ver, err := pkgbundle.VerifyPackageSignature(parsed, s.PackageVerifyPolicy())
	if err != nil {
		return ver, apperr.New(http.StatusForbidden, "PACKAGE_SIGNATURE_INVALID", "%s", err.Error()).
			WithDetails(map[string]any{"signature": ver})
	}
	return ver, nil
}

// --- Service layer ---

func toInstalledSummaries(records []PackageInstallRecord) []pkgbundle.InstalledSummary {
	out := make([]pkgbundle.InstalledSummary, 0, len(records))
	for _, r := range records {
		owned := r.OwnedAssets
		if owned.IsEmpty() && !r.Manifest.OwnedAssets.IsEmpty() {
			owned = r.Manifest.OwnedAssets
		}
		out = append(out, pkgbundle.InstalledSummary{
			InstallID:      r.ID,
			PackageName:    r.PackageName,
			PackageVersion: r.PackageVersion,
			TargetOntology: r.TargetOntology,
			Dependencies:   r.Manifest.Dependencies,
			OwnedAssets:    owned,
		})
	}
	return out
}

func toReleaseSummaries(records []PackageReleaseRecord) []pkgbundle.ReleaseSummary {
	out := make([]pkgbundle.ReleaseSummary, 0, len(records))
	for _, r := range records {
		out = append(out, pkgbundle.ReleaseSummary{
			Name:         r.PackageName,
			Version:      r.PackageVersion,
			Checksum:     r.ChecksumSHA256,
			Dependencies: r.Dependencies,
			OwnedAssets:  r.OwnedAssets,
			Yanked:       r.Yanked,
		})
	}
	return out
}

func resolvedOwnership(parsed *pkgbundle.ParsedPackage) pkgbundle.AssetOwnership {
	own := parsed.Manifest.OwnedAssets
	if own.IsEmpty() {
		own = pkgbundle.ExtractOwnershipFromFiles(parsed.Files)
	} else if len(own.Files) == 0 {
		fromFiles := pkgbundle.ExtractOwnershipFromFiles(parsed.Files)
		own.Files = fromFiles.Files
	}
	return own
}

// PublishPackageRelease verifies an .ontopkg.tar.gz bundle and persists it immutably into oms.package_release.
func (s *Service) PublishPackageRelease(ctx context.Context, archiveBytes []byte, actor string) (*PackageReleaseRecord, error) {
	if len(archiveBytes) > pkgbundle.MaxArchiveBytes {
		return nil, apperr.BadRequest("ARCHIVE_TOO_LARGE", "package archive exceeds 32 MiB limit")
	}
	parsed, err := pkgbundle.ReadAndVerifyArchive(archiveBytes)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
	}
	sigVer, err := s.enforcePackageSignature(parsed)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(parsed.Manifest.Name) == "" {
		return nil, apperr.BadRequest("INVALID_PACKAGE", "manifest.name is required")
	}
	if _, err := pkgbundle.ParseSemVer(parsed.Manifest.Version); err != nil {
		return nil, apperr.BadRequest("INVALID_VERSION", "manifest.version %q is not valid SemVer: %v", parsed.Manifest.Version, err)
	}
	for _, d := range parsed.Manifest.Dependencies {
		if strings.TrimSpace(d.Name) == "" {
			return nil, apperr.BadRequest("INVALID_DEPENDENCY", "dependency name is required")
		}
		if _, err := pkgbundle.ParseVersionRange(d.VersionRange); err != nil {
			return nil, apperr.BadRequest("INVALID_VERSION_RANGE", "dependency %q has invalid range %q: %v", d.Name, d.VersionRange, err)
		}
	}
	owned := resolvedOwnership(parsed)
	parsed.Manifest.OwnedAssets = owned
	deps := parsed.Manifest.Dependencies
	if deps == nil {
		deps = []pkgbundle.PackageDependency{}
	}
	return s.store.InsertPackageRelease(ctx, PackageReleaseRecord{
		PackageName:     parsed.Manifest.Name,
		PackageVersion:  parsed.Manifest.Version,
		SourceOntology:  parsed.Manifest.SourceOntology,
		FormatVersion:   parsed.Manifest.FormatVersion,
		Description:     parsed.Manifest.Description,
		ChecksumSHA256:  parsed.Manifest.ChecksumSHA256,
		Manifest:        parsed.Manifest,
		Dependencies:    deps,
		OwnedAssets:     owned,
		Yanked:          false,
		PublishedBy:     actor,
		SignatureAlg:    sigVer.Algorithm,
		SignerKeyID:     sigVer.KeyID,
		SignatureStatus: sigVer.Status,
	}, archiveBytes)
}

// PlanPackageInstall resolves the full dependency plan and ownership checks for either an uploaded archive or a registry release.
func (s *Service) PlanPackageInstall(ctx context.Context, archiveBytes []byte, req PackagePlanRequest) (*PackagePlanResult, *pkgbundle.ParsedPackage, error) {
	var parsed *pkgbundle.ParsedPackage
	var err error
	if len(archiveBytes) > 0 {
		parsed, err = pkgbundle.ReadAndVerifyArchive(archiveBytes)
		if err != nil {
			return nil, nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
		}
	} else {
		pkgName := strings.TrimSpace(req.PackageName)
		pkgVer := strings.TrimSpace(req.PackageVersion)
		if pkgName == "" {
			return nil, nil, apperr.BadRequest("INVALID_PLAN_REQUEST", "either archiveBase64 or packageName is required")
		}
		if pkgVer == "" {
			latest, lerr := s.findLatestNonYankedRelease(ctx, pkgName)
			if lerr != nil {
				return nil, nil, lerr
			}
			pkgVer = latest.PackageVersion
		}
		rel, rerr := s.store.GetPackageRelease(ctx, pkgName, pkgVer, true)
		if rerr != nil {
			return nil, nil, rerr
		}
		parsed, err = pkgbundle.ReadAndVerifyArchive(rel.ArchiveBytes)
		if err != nil {
			return nil, nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
		}
	}
	target := strings.TrimSpace(req.TargetOntology)
	if target == "" {
		target = parsed.Manifest.SourceOntology
	}
	if target == "" {
		return nil, nil, apperr.BadRequest("INVALID_TARGET_ONTOLOGY", "targetOntology is required")
	}

	activeInTarget, err := s.store.ListActivePackageInstalls(ctx, target)
	if err != nil {
		return nil, nil, err
	}
	releases, err := s.store.ListPackageReleases(ctx, "", false)
	if err != nil {
		return nil, nil, err
	}
	activeSummaries := toInstalledSummaries(activeInTarget)
	regSummaries := toReleaseSummaries(releases)

	steps, err := pkgbundle.ResolveInstallPlan(parsed.Manifest, activeSummaries, regSummaries)
	if err != nil {
		return nil, nil, mapDependencyError(err)
	}
	if len(archiveBytes) == 0 && len(steps) > 0 {
		for i := range steps {
			if steps[i].PackageName == parsed.Manifest.Name && steps[i].Source == "ARCHIVE" {
				steps[i].Source = "REGISTRY"
			}
		}
	}

	// Check asset ownership conflicts for every non-satisfied step against already-installed packages in targetOntology.
	conflicts := make([]pkgbundle.OwnershipConflict, 0)
	relByKey := map[string]PackageReleaseRecord{}
	for _, r := range releases {
		relByKey[r.PackageName+"@"+r.PackageVersion] = r
	}
	simulated := append([]pkgbundle.InstalledSummary(nil), activeSummaries...)
	for _, step := range steps {
		if step.Action == "SATISFIED" {
			continue
		}
		var stepOwned pkgbundle.AssetOwnership
		if step.PackageName == parsed.Manifest.Name && step.Version == parsed.Manifest.Version {
			stepOwned = resolvedOwnership(parsed)
		} else if rel, ok := relByKey[step.PackageName+"@"+step.Version]; ok {
			stepOwned = rel.OwnedAssets
		}
		conflicts = append(conflicts, pkgbundle.CheckOwnershipConflicts(step.PackageName, stepOwned, simulated)...)
		// Record into simulated state so cross-step collisions in the same plan are also caught.
		updated := false
		for i := range simulated {
			if simulated[i].PackageName == step.PackageName {
				simulated[i].PackageVersion = step.Version
				simulated[i].OwnedAssets = stepOwned
				updated = true
				break
			}
		}
		if !updated {
			simulated = append(simulated, pkgbundle.InstalledSummary{
				PackageName:    step.PackageName,
				PackageVersion: step.Version,
				TargetOntology: target,
				OwnedAssets:    stepOwned,
			})
		}
	}

	bindings := parsed.Manifest.Bindings
	if bindings == nil {
		bindings = []pkgbundle.BindingSlot{}
	}
	sigVer, _ := pkgbundle.VerifyPackageSignature(parsed, s.PackageVerifyPolicy())
	return &PackagePlanResult{
		PackageName:        parsed.Manifest.Name,
		PackageVersion:     parsed.Manifest.Version,
		TargetOntology:     target,
		Steps:              steps,
		OwnershipConflicts: conflicts,
		Bindings:           bindings,
		Manifest:           parsed.Manifest,
		Signature:          &sigVer,
	}, parsed, nil
}

func (s *Service) findLatestNonYankedRelease(ctx context.Context, pkgName string) (*PackageReleaseRecord, error) {
	rels, err := s.store.ListPackageReleases(ctx, pkgName, false)
	if err != nil {
		return nil, err
	}
	if len(rels) == 0 {
		return nil, apperr.New(http.StatusNotFound, "PACKAGE_RELEASE_NOT_FOUND", "no non-yanked release found for package %q", pkgName)
	}
	sort.Slice(rels, func(i, j int) bool {
		vi, ei := pkgbundle.ParseSemVer(rels[i].PackageVersion)
		vj, ej := pkgbundle.ParseSemVer(rels[j].PackageVersion)
		if ei != nil || ej != nil {
			return rels[i].PublishedAt.After(rels[j].PublishedAt)
		}
		return vi.Compare(vj) > 0
	})
	return &rels[0], nil
}

// applySingleParsedPackage merges (when composing multiple packages in one targetOntology) or publishes
// one verified package into targetOntology, updates prior ACTIVE install status, and inserts the new ACTIVE install row.
func (s *Service) applySingleParsedPackage(
	ctx context.Context,
	parsed *pkgbundle.ParsedPackage,
	target string,
	bindings map[string]string,
	dryRun bool,
	allowTighten bool,
	priorStatusOnReplace string,
	resolvedDeps []pkgbundle.InstallPlanStep,
	actor string,
) (*PackageInstallRecord, *PublishResult, []string, error) {
	sigVer, serr := s.enforcePackageSignature(parsed)
	if serr != nil {
		return nil, nil, nil, serr
	}
	activeInTarget, err := s.store.ListActivePackageInstalls(ctx, target)
	if err != nil {
		return nil, nil, nil, err
	}
	incomingOwned := resolvedOwnership(parsed)
	conflicts := pkgbundle.CheckOwnershipConflicts(parsed.Manifest.Name, incomingOwned, toInstalledSummaries(activeInTarget))
	if len(conflicts) > 0 {
		parts := make([]string, 0, len(conflicts))
		for _, c := range conflicts {
			parts = append(parts, fmt.Sprintf("%s %q already owned by %s", c.AssetKind, c.AssetName, c.OwnerPackage))
		}
		return nil, nil, nil, apperr.Conflict(pkgbundle.CodePackageAssetConflict,
			"package %s@%s conflicts with installed assets in %q: %s",
			parsed.Manifest.Name, parsed.Manifest.Version, target, strings.Join(parts, "; ")).
			WithDetails(map[string]any{"conflicts": conflicts})
	}

	rendered, err := pkgbundle.RenderBindings(parsed, target, bindings)
	if err != nil {
		return nil, nil, nil, apperr.BadRequest("MISSING_BINDINGS", "%v", err)
	}

	var prevSame *PackageInstallRecord
	hasOtherActive := false
	otherOwnedFiles := map[string]bool{}
	for i := range activeInTarget {
		rec := &activeInTarget[i]
		if rec.PackageName == parsed.Manifest.Name {
			if prevSame == nil {
				prevSame = rec
			}
		} else {
			hasOtherActive = true
			for _, fp := range rec.OwnedAssets.Files {
				otherOwnedFiles[fp] = true
			}
		}
	}

	var srcFiles []SourceFile
	storedFiles := make([]string, 0, len(rendered))

	if !hasOtherActive {
		// Single-package target: publish rendered files directly (100% backwards-compatible layout).
		srcFiles = make([]SourceFile, 0, len(rendered))
		for _, rf := range rendered {
			srcFiles = append(srcFiles, SourceFile{Path: rf.Path, Content: rf.Content})
			if !pkgbundle.IsOntologyRootContent(rf.Content) {
				storedFiles = append(storedFiles, rf.Path)
			}
		}
	} else {
		// Multi-package composition into the same targetOntology:
		// Keep existing root ontology.yaml and all files belonging to other ACTIVE packages,
		// replace only this package's previously owned files, and namespace colliding paths cleanly.
		activeCompiled, aerr := s.store.GetActiveCompiled(ctx, target)
		if aerr != nil {
			return nil, nil, nil, aerr
		}
		existingFiles, ferr := s.store.LoadFiles(ctx, target, MainBranch, activeCompiled.Version)
		if ferr != nil {
			return nil, nil, nil, ferr
		}
		prevOwned := map[string]bool{}
		if prevSame != nil {
			for _, fp := range prevSame.OwnedAssets.Files {
				prevOwned[fp] = true
			}
		}
		merged := map[string]string{}
		hasRoot := false
		for _, ef := range existingFiles {
			if prevOwned[ef.Path] {
				continue
			}
			merged[ef.Path] = ef.Content
			if pkgbundle.IsOntologyRootContent(ef.Content) {
				hasRoot = true
			}
		}
		safePkg := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(parsed.Manifest.Name)
		for _, rf := range rendered {
			if pkgbundle.IsOntologyRootContent(rf.Content) {
				if !hasRoot {
					merged[rf.Path] = rf.Content
					hasRoot = true
				}
				continue
			}
			dstPath := rf.Path
			if _, exists := merged[dstPath]; exists || otherOwnedFiles[dstPath] {
				dstPath = "packages/" + safePkg + "/" + rf.Path
			}
			merged[dstPath] = rf.Content
			storedFiles = append(storedFiles, dstPath)
		}
		paths := make([]string, 0, len(merged))
		for p := range merged {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		srcFiles = make([]SourceFile, 0, len(paths))
		for _, p := range paths {
			srcFiles = append(srcFiles, SourceFile{Path: p, Content: merged[p]})
		}
	}
	sort.Strings(storedFiles)
	incomingOwned.Files = storedFiles

	pubRes, err := s.Publish(ctx, PublishInput{
		Ontology:     target,
		GitCommit:    fmt.Sprintf("pkg:%s@%s", parsed.Manifest.Name, parsed.Manifest.Version),
		Files:        srcFiles,
		DryRun:       dryRun,
		Actor:        actor,
		AllowTighten: allowTighten,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if dryRun {
		return nil, pubRes, nil, nil
	}
	// If Publish reused a previously SUPERSEDED version (e.g. rolling back to an earlier package composition),
	// explicitly reactivate it through ActivateVersion so rollback safety checks run and HEAD switches cleanly.
	if pubRes.Reused && pubRes.Status != StatusActive {
		if err := s.ActivateVersion(ctx, target, pubRes.Version); err != nil {
			return nil, nil, nil, err
		}
		pubRes.Status = StatusActive
	}

	var runtimes []string
	for _, rt := range parsed.Manifest.Runtimes {
		endpoint := strings.TrimSpace(rt.Endpoint)
		if override, ok := bindings["runtime."+rt.Name+".endpoint"]; ok && strings.TrimSpace(override) != "" {
			endpoint = strings.TrimSpace(override)
		}
		if endpoint != "" {
			if _, rerr := s.store.UpsertRuntime(ctx, FunctionRuntimeRecord{
				Ontology:    target,
				RuntimeName: rt.Name,
				BaseURL:     endpoint,
				Status:      "ACTIVE",
				UpdatedBy:   actor,
			}); rerr == nil {
				runtimes = append(runtimes, rt.Name)
			}
		}
	}

	prevID := ""
	if prevSame != nil {
		prevID = prevSame.ID
		nextPrevStatus := priorStatusOnReplace
		if nextPrevStatus == "" {
			nextPrevStatus = PackageStatusSuperseded
		}
		if err := s.store.UpdatePackageInstallStatus(ctx, prevSame.ID, nextPrevStatus); err != nil {
			return nil, nil, nil, err
		}
	}

	rec, err := s.store.InsertPackageInstall(ctx, PackageInstallRecord{
		PackageName:          parsed.Manifest.Name,
		PackageVersion:       parsed.Manifest.Version,
		SourceOntology:       parsed.Manifest.SourceOntology,
		TargetOntology:       target,
		InstalledVersion:     pubRes.Version,
		ChecksumSHA256:       parsed.Manifest.ChecksumSHA256,
		Manifest:             parsed.Manifest,
		Bindings:             bindings,
		InstalledBy:          actor,
		Status:               PackageStatusActive,
		PreviousInstallID:    prevID,
		ResolvedDependencies: resolvedDeps,
		OwnedAssets:          incomingOwned,
		SignatureAlg:         sigVer.Algorithm,
		SignerKeyID:          sigVer.KeyID,
		SignatureStatus:      sigVer.Status,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return rec, pubRes, runtimes, nil
}

// UpgradePackage upgrades an installed package in targetOntology to a newer SemVer release in oms.package_release.
func (s *Service) UpgradePackage(ctx context.Context, in UpgradePackageInput, actor string) (*PackageLifecycleResult, error) {
	pkgName := strings.TrimSpace(in.PackageName)
	target := strings.TrimSpace(in.TargetOntology)
	if pkgName == "" || target == "" {
		return nil, apperr.BadRequest("INVALID_UPGRADE_INPUT", "packageName and targetOntology are required")
	}
	activeInTarget, err := s.store.ListActivePackageInstalls(ctx, target)
	if err != nil {
		return nil, err
	}
	var current *PackageInstallRecord
	for i := range activeInTarget {
		if activeInTarget[i].PackageName == pkgName {
			current = &activeInTarget[i]
			break
		}
	}
	if current == nil {
		return nil, apperr.NotFound("package %q is not actively installed in ontology %q", pkgName, target)
	}
	targetVer := strings.TrimSpace(in.TargetVersion)
	if targetVer == "" {
		latest, err := s.findLatestNonYankedRelease(ctx, pkgName)
		if err != nil {
			return nil, err
		}
		targetVer = latest.PackageVersion
	}
	if derr := pkgbundle.CheckDependentsBeforeChange(pkgName, targetVer, toInstalledSummaries(activeInTarget)); derr != nil {
		return nil, mapDependencyError(derr)
	}
	installRes, err := s.InstallPackage(ctx, nil, InstallPackageInput{
		PackageName:         pkgName,
		PackageVersion:      targetVer,
		TargetOntology:      target,
		Bindings:            in.Bindings,
		InstallDependencies: in.InstallDependencies || in.ResolveDependencies,
		ResolveDependencies: in.ResolveDependencies,
		AllowTighten:        in.AllowTighten,
	}, actor)
	if err != nil {
		return nil, err
	}
	rem, _ := s.store.ListActivePackageInstalls(ctx, target)
	return &PackageLifecycleResult{
		Action:          "UPGRADE",
		PackageName:     pkgName,
		FromVersion:     current.PackageVersion,
		ToVersion:       targetVer,
		TargetOntology:  target,
		Install:         installRes.Install,
		InstalledSteps:  installRes.InstalledSteps,
		Publish:         installRes.Publish,
		RemainingActive: len(rem),
	}, nil
}

// RollbackPackage restores a previously installed release of packageName from oms.package_release,
// blocking with 409 PACKAGE_IN_USE if any other active package's SemVer dependency would break.
func (s *Service) RollbackPackage(ctx context.Context, in RollbackPackageInput, actor string) (*PackageLifecycleResult, error) {
	pkgName := strings.TrimSpace(in.PackageName)
	target := strings.TrimSpace(in.TargetOntology)
	if pkgName == "" || target == "" {
		return nil, apperr.BadRequest("INVALID_ROLLBACK_INPUT", "packageName and targetOntology are required")
	}
	activeInTarget, err := s.store.ListActivePackageInstalls(ctx, target)
	if err != nil {
		return nil, err
	}
	var current *PackageInstallRecord
	for i := range activeInTarget {
		if activeInTarget[i].PackageName == pkgName {
			current = &activeInTarget[i]
			break
		}
	}
	if current == nil {
		return nil, apperr.NotFound("package %q is not actively installed in ontology %q", pkgName, target)
	}
	targetVer := strings.TrimSpace(in.TargetVersion)
	if targetVer == "" {
		if current.PreviousInstallID == "" {
			return nil, apperr.Conflict("NO_PREVIOUS_INSTALL", "package %q has no previous installed version to roll back to", pkgName)
		}
		prevRec, err := s.store.GetPackageInstallByID(ctx, current.PreviousInstallID)
		if err != nil {
			return nil, err
		}
		targetVer = prevRec.PackageVersion
	}
	if derr := pkgbundle.CheckDependentsBeforeChange(pkgName, targetVer, toInstalledSummaries(activeInTarget)); derr != nil {
		return nil, mapDependencyError(derr)
	}
	rel, err := s.store.GetPackageRelease(ctx, pkgName, targetVer, true)
	if err != nil {
		return nil, err
	}
	parsed, err := pkgbundle.ReadAndVerifyArchive(rel.ArchiveBytes)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
	}
	bindings := in.Bindings
	if len(bindings) == 0 {
		bindings = current.Bindings
	}
	rec, pubRes, _, err := s.applySingleParsedPackage(ctx, parsed, target, bindings, false, in.AllowTighten, PackageStatusRolledBack, nil, actor)
	if err != nil {
		return nil, err
	}
	rem, _ := s.store.ListActivePackageInstalls(ctx, target)
	return &PackageLifecycleResult{
		Action:          "ROLLBACK",
		PackageName:     pkgName,
		FromVersion:     current.PackageVersion,
		ToVersion:       targetVer,
		TargetOntology:  target,
		Install:         rec,
		Publish:         pubRes,
		RemainingActive: len(rem),
	}, nil
}

// UninstallPackage removes an installed package after checking that no other ACTIVE package depends on it.
func (s *Service) UninstallPackage(ctx context.Context, in UninstallPackageInput, actor string) (*PackageLifecycleResult, error) {
	pkgName := strings.TrimSpace(in.PackageName)
	target := strings.TrimSpace(in.TargetOntology)
	if pkgName == "" || target == "" {
		return nil, apperr.BadRequest("INVALID_UNINSTALL_INPUT", "packageName and targetOntology are required")
	}
	activeInTarget, err := s.store.ListActivePackageInstalls(ctx, target)
	if err != nil {
		return nil, err
	}
	var current *PackageInstallRecord
	for i := range activeInTarget {
		if activeInTarget[i].PackageName == pkgName {
			current = &activeInTarget[i]
			break
		}
	}
	if current == nil {
		return nil, apperr.NotFound("package %q is not actively installed in ontology %q", pkgName, target)
	}
	if derr := pkgbundle.CheckDependentsBeforeChange(pkgName, "", toInstalledSummaries(activeInTarget)); derr != nil {
		return nil, mapDependencyError(derr)
	}

	var pubRes *PublishResult
	if len(activeInTarget) > 1 && len(current.OwnedAssets.Files) > 0 {
		// Multi-package ontology: republish remaining active packages' files cleanly.
		if activeCompiled, aerr := s.store.GetActiveCompiled(ctx, target); aerr == nil && activeCompiled != nil {
			if existingFiles, ferr := s.store.LoadFiles(ctx, target, MainBranch, activeCompiled.Version); ferr == nil {
				drop := map[string]bool{}
				for _, fp := range current.OwnedAssets.Files {
					drop[fp] = true
				}
				keep := make([]SourceFile, 0, len(existingFiles))
				for _, ef := range existingFiles {
					if !drop[ef.Path] {
						keep = append(keep, ef)
					}
				}
				if len(keep) > 0 {
					pubRes, err = s.Publish(ctx, PublishInput{
						Ontology:                 target,
						GitCommit:                fmt.Sprintf("pkg:uninstall:%s@%s", current.PackageName, current.PackageVersion),
						Files:                    keep,
						Actor:                    actor,
						AllowPackageAssetRemoval: in.AllowBreaking,
					})
					if err != nil {
						return nil, err
					}
					if pubRes.Reused && pubRes.Status != StatusActive {
						if err := s.ActivateVersion(ctx, target, pubRes.Version); err != nil {
							return nil, err
						}
						pubRes.Status = StatusActive
					}
				}
			}
		}
	}
	if err := s.store.UpdatePackageInstallStatus(ctx, current.ID, PackageStatusUninstalled); err != nil {
		return nil, err
	}
	current.Status = PackageStatusUninstalled
	return &PackageLifecycleResult{
		Action:          "UNINSTALL",
		PackageName:     pkgName,
		FromVersion:     current.PackageVersion,
		TargetOntology:  target,
		Install:         current,
		Publish:         pubRes,
		RemainingActive: len(activeInTarget) - 1,
	}, nil
}

// --- HTTP Handlers ---

func (h *Handler) listPackageReleases(w http.ResponseWriter, r *http.Request) {
	pkgName := r.URL.Query().Get("packageName")
	includeYanked := strings.EqualFold(r.URL.Query().Get("includeYanked"), "true")
	items, err := h.store.ListPackageReleases(r.Context(), pkgName, includeYanked)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"releases": items})
}

func (h *Handler) publishPackageRelease(w http.ResponseWriter, r *http.Request) {
	archiveBytes, _, err := readPackagePayload(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.svc.PublishPackageRelease(r.Context(), archiveBytes, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) downloadPackageRelease(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	version := chi.URLParam(r, "version")
	rec, err := h.store.GetPackageRelease(r.Context(), name, version, true)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	safeName := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(rec.PackageName)
	safeVer := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(rec.PackageVersion)
	filename := fmt.Sprintf("%s-%s.ontopkg.tar.gz", safeName, safeVer)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("X-Package-Checksum", rec.ChecksumSHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rec.ArchiveBytes)
}

func (h *Handler) yankPackageRelease(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	version := chi.URLParam(r, "version")
	yanked := true
	if r.ContentLength != 0 {
		var body struct {
			Yanked *bool `json:"yanked"`
		}
		if err := httpx.DecodeJSON(r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if body.Yanked != nil {
			yanked = *body.Yanked
		}
	}
	rec, err := h.store.SetPackageReleaseYanked(r.Context(), name, version, yanked)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) planPackageInstall(w http.ResponseWriter, r *http.Request) {
	var (
		req          PackagePlanRequest
		archiveBytes []byte
		err          error
	)
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		archiveBytes, req.TargetOntology, err = readPackagePayload(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	} else {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if strings.TrimSpace(req.ArchiveBase64) != "" {
			archiveBytes, err = decodeArchiveBase64(req.ArchiveBase64)
			if err != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_ARCHIVE", "%v", err))
				return
			}
		}
	}
	if req.TargetOntology != "" && !principalFrom(r).MayUseOntology(req.TargetOntology) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(req.TargetOntology))
		return
	}
	plan, _, err := h.svc.PlanPackageInstall(r.Context(), archiveBytes, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
}

func (h *Handler) upgradePackage(w http.ResponseWriter, r *http.Request) {
	var in UpgradePackageInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !principalFrom(r).MayUseOntology(in.TargetOntology) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(in.TargetOntology))
		return
	}
	res, err := h.svc.UpgradePackage(r.Context(), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) rollbackPackage(w http.ResponseWriter, r *http.Request) {
	var in RollbackPackageInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !principalFrom(r).MayUseOntology(in.TargetOntology) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(in.TargetOntology))
		return
	}
	res, err := h.svc.RollbackPackage(r.Context(), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) uninstallPackage(w http.ResponseWriter, r *http.Request) {
	var in UninstallPackageInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !principalFrom(r).MayUseOntology(in.TargetOntology) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(in.TargetOntology))
		return
	}
	res, err := h.svc.UninstallPackage(r.Context(), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
