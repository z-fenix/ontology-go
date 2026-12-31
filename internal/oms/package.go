package oms

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// PackageInstallRecord is one row of oms.package_install.
type PackageInstallRecord struct {
	ID                   string                      `json:"id"`
	OrgID                string                      `json:"orgId"`
	PackageName          string                      `json:"packageName"`
	PackageVersion       string                      `json:"packageVersion"`
	SourceOntology       string                      `json:"sourceOntology"`
	TargetOntology       string                      `json:"targetOntology"`
	InstalledVersion     int64                       `json:"installedVersion"`
	ChecksumSHA256       string                      `json:"checksumSha256"`
	Manifest             pkgbundle.PackageManifest   `json:"manifest"`
	Bindings             map[string]string           `json:"bindings,omitempty"`
	InstalledBy          string                      `json:"installedBy"`
	InstalledAt          time.Time                   `json:"installedAt"`
	Status               string                      `json:"status"`
	PreviousInstallID    string                      `json:"previousInstallId,omitempty"`
	ResolvedDependencies []pkgbundle.InstallPlanStep `json:"resolvedDependencies,omitempty"`
	OwnedAssets          pkgbundle.AssetOwnership    `json:"ownedAssets"`
	SignatureAlg         string                      `json:"signatureAlg,omitempty"`
	SignerKeyID          string                      `json:"signerKeyId,omitempty"`
	SignatureStatus      string                      `json:"signatureStatus"`
}

// ExportPackageInput specifies which active ontology to bundle into an .ontopkg.tar.gz archive.
type ExportPackageInput struct {
	Ontology           string                        `json:"ontology"`
	PackageName        string                        `json:"packageName,omitempty"`
	PackageVersion     string                        `json:"packageVersion,omitempty"`
	Description        string                        `json:"description,omitempty"`
	MinPlatformVersion string                        `json:"minPlatformVersion,omitempty"`
	Dependencies       []pkgbundle.PackageDependency `json:"dependencies,omitempty"`
}

// InspectPackageResult previews a verified .ontopkg.tar.gz archive against the target tenant/ontology.
type InspectPackageResult struct {
	ChecksumVerified   bool                             `json:"checksumVerified"`
	Signature          *pkgbundle.SignatureVerification `json:"signature,omitempty"`
	Manifest           pkgbundle.PackageManifest        `json:"manifest"`
	TargetOntology     string                           `json:"targetOntology"`
	TargetExists       bool                             `json:"targetExists"`
	ExistingVersion    int64                            `json:"existingVersion,omitempty"`
	ChangeSet          *spec.ChangeSet                  `json:"changeset,omitempty"`
	Bindings           []pkgbundle.BindingSlot          `json:"bindings"`
	FilePaths          []string                         `json:"filePaths"`
	DependencyPlan     []pkgbundle.InstallPlanStep      `json:"dependencyPlan,omitempty"`
	DependencyError    string                           `json:"dependencyError,omitempty"`
	OwnershipConflicts []pkgbundle.OwnershipConflict    `json:"ownershipConflicts,omitempty"`
}

// InstallPackageInput installs a verified .ontopkg.tar.gz archive (or a release from the tenant registry) with target bindings.
type InstallPackageInput struct {
	ArchiveBase64       string            `json:"archiveBase64,omitempty"`
	PackageName         string            `json:"packageName,omitempty"`
	PackageVersion      string            `json:"packageVersion,omitempty"`
	TargetOntology      string            `json:"targetOntology,omitempty"`
	Bindings            map[string]string `json:"bindings,omitempty"`
	InstallDependencies bool              `json:"installDependencies,omitempty"`
	ResolveDependencies bool              `json:"resolveDependencies,omitempty"`
	DryRun              bool              `json:"dryRun,omitempty"`
	AllowTighten        bool              `json:"allowConstraintTightening,omitempty"`
}

// InstallPackageResult reports the installed package record and underlying OMS publish outcome.
type InstallPackageResult struct {
	Install        *PackageInstallRecord       `json:"install,omitempty"`
	InstalledSteps []PackageInstallRecord      `json:"installedSteps,omitempty"`
	Plan           []pkgbundle.InstallPlanStep `json:"plan,omitempty"`
	Publish        *PublishResult              `json:"publish"`
	Manifest       pkgbundle.PackageManifest   `json:"manifest"`
	Runtimes       []string                    `json:"runtimes,omitempty"`
}

// InsertPackageInstall persists one package installation record under tenant RLS.
func (s *Store) InsertPackageInstall(ctx context.Context, rec PackageInstallRecord) (*PackageInstallRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	if rec.ID == "" {
		rec.ID = newPackageInstallID()
	}
	rec.OrgID = orgID
	if rec.Status == "" {
		rec.Status = PackageStatusActive
	}
	if rec.SignatureStatus == "" {
		rec.SignatureStatus = pkgbundle.SigStatusUnsigned
	}
	if rec.Bindings == nil {
		rec.Bindings = map[string]string{}
	}
	if rec.ResolvedDependencies == nil {
		rec.ResolvedDependencies = []pkgbundle.InstallPlanStep{}
	}
	rawManifest, err := json.Marshal(rec.Manifest)
	if err != nil {
		return nil, err
	}
	rawBindings, err := json.Marshal(rec.Bindings)
	if err != nil {
		return nil, err
	}
	rawDeps, err := json.Marshal(rec.ResolvedDependencies)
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
	if err := tx.QueryRow(ctx, `
INSERT INTO oms.package_install
  (id, org_id, package_name, package_version, source_ontology, target_ontology, installed_version,
   checksum_sha256, manifest, bindings, installed_by, status, previous_install_id, resolved_dependencies, owned_assets,
   signature_alg, signer_key_id, signature_status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
RETURNING installed_at`,
		rec.ID, orgID, rec.PackageName, rec.PackageVersion, rec.SourceOntology, rec.TargetOntology,
		rec.InstalledVersion, rec.ChecksumSHA256, rawManifest, rawBindings, rec.InstalledBy,
		rec.Status, rec.PreviousInstallID, rawDeps, rawOwned,
		rec.SignatureAlg, rec.SignerKeyID, rec.SignatureStatus,
	).Scan(&rec.InstalledAt); err != nil {
		return nil, err
	}
	if rec.Status == PackageStatusActive {
		// Atomically replace this package's asset ownership locks; PG unique PK blocks concurrent cross-package overwrites.
		if _, err := tx.Exec(ctx, `
DELETE FROM oms.package_asset_lock
WHERE org_id = $1 AND target_ontology = $2 AND package_name = $3`,
			orgID, rec.TargetOntology, rec.PackageName); err != nil {
			return nil, err
		}
		for _, entry := range rec.OwnedAssets.Entries() {
			if _, err := tx.Exec(ctx, `
INSERT INTO oms.package_asset_lock
  (org_id, target_ontology, asset_kind, asset_name, package_name, package_version, install_id)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				orgID, rec.TargetOntology, entry.AssetKind, entry.AssetName,
				rec.PackageName, rec.PackageVersion, rec.ID); err != nil {
				if isUniqueViolation(err) {
					return nil, apperr.Conflict(pkgbundle.CodePackageAssetConflict,
						"asset %s %q in ontology %q is already locked by another active package",
						entry.AssetKind, entry.AssetName, rec.TargetOntology).
						WithDetails(map[string]any{"assetKind": entry.AssetKind, "assetName": entry.AssetName, "targetOntology": rec.TargetOntology})
				}
				return nil, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListPackageInstalls lists installed ontology packages for the active tenant org, newest first.
func (s *Store) ListPackageInstalls(ctx context.Context, targetOntology string) ([]PackageInstallRecord, error) {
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
	if strings.TrimSpace(targetOntology) != "" {
		query = `
SELECT id, org_id, package_name, package_version, source_ontology, target_ontology, installed_version,
       checksum_sha256, manifest, bindings, installed_by, installed_at,
       status, previous_install_id, resolved_dependencies, owned_assets,
       signature_alg, signer_key_id, signature_status
FROM oms.package_install
WHERE org_id = $1 AND target_ontology = $2
ORDER BY installed_at DESC`
		args = []any{orgID, targetOntology}
	} else {
		query = `
SELECT id, org_id, package_name, package_version, source_ontology, target_ontology, installed_version,
       checksum_sha256, manifest, bindings, installed_by, installed_at,
       status, previous_install_id, resolved_dependencies, owned_assets,
       signature_alg, signer_key_id, signature_status
FROM oms.package_install
WHERE org_id = $1
ORDER BY installed_at DESC`
		args = []any{orgID}
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PackageInstallRecord, 0)
	for rows.Next() {
		var rec PackageInstallRecord
		var rawManifest, rawBindings, rawDeps, rawOwned []byte
		if err := rows.Scan(
			&rec.ID, &rec.OrgID, &rec.PackageName, &rec.PackageVersion, &rec.SourceOntology,
			&rec.TargetOntology, &rec.InstalledVersion, &rec.ChecksumSHA256,
			&rawManifest, &rawBindings, &rec.InstalledBy, &rec.InstalledAt,
			&rec.Status, &rec.PreviousInstallID, &rawDeps, &rawOwned,
			&rec.SignatureAlg, &rec.SignerKeyID, &rec.SignatureStatus,
		); err != nil {
			return nil, err
		}
		unmarshalInstallJSON(&rec, rawManifest, rawBindings, rawDeps, rawOwned)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}

// ExportPackage bundles an active ontology's stored source files and runtime slots into a .ontopkg.tar.gz archive.
func (s *Service) ExportPackage(ctx context.Context, in ExportPackageInput, actor string) ([]byte, *pkgbundle.PackageManifest, error) {
	ontName := strings.TrimSpace(in.Ontology)
	if ontName == "" {
		return nil, nil, apperr.BadRequest("INVALID_ONTOLOGY", "ontology is required")
	}
	active, err := s.store.GetActiveCompiled(ctx, ontName)
	if err != nil {
		return nil, nil, err
	}
	files, err := s.store.LoadFiles(ctx, ontName, MainBranch, active.Version)
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, apperr.New(http.StatusConflict, "NO_PACKAGE_SOURCE",
			"active version v%d of %q has no stored source files to export", active.Version, ontName)
	}
	entries := make([]pkgbundle.FileEntry, 0, len(files))
	for _, f := range files {
		entries = append(entries, pkgbundle.FileEntry{Path: f.Path, Content: f.Content})
	}
	var rtSlots []pkgbundle.RuntimeSlot
	if rts, rerr := s.store.ListRuntimes(ctx, ontName); rerr == nil {
		for _, rt := range rts {
			rtSlots = append(rtSlots, pkgbundle.RuntimeSlot{
				Name:     rt.RuntimeName,
				Endpoint: rt.BaseURL,
			})
		}
	}
	archive, manifest, err := pkgbundle.BuildArchive(pkgbundle.BuildOptions{
		Name:               in.PackageName,
		Version:            in.PackageVersion,
		Description:        in.Description,
		MinPlatformVersion: in.MinPlatformVersion,
		Dependencies:       in.Dependencies,
		CreatedBy:          actor,
		Compiled:           active,
		Runtimes:           rtSlots,
	}, entries)
	if err != nil {
		return nil, nil, apperr.BadRequest("PACKAGE_BUILD_FAILED", "%v", err)
	}
	return archive, manifest, nil
}

// InspectPackage verifies an archive's SHA-256 digests and previews target conflicts/bindings.
func (s *Service) InspectPackage(ctx context.Context, archiveBytes []byte, targetOntology string) (*InspectPackageResult, error) {
	parsed, err := pkgbundle.ReadAndVerifyArchive(archiveBytes)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
	}
	target := strings.TrimSpace(targetOntology)
	if target == "" {
		target = parsed.Manifest.SourceOntology
	}
	sigVer, _ := pkgbundle.VerifyPackageSignature(parsed, s.PackageVerifyPolicy())
	res := &InspectPackageResult{
		ChecksumVerified: true,
		Signature:        &sigVer,
		Manifest:         parsed.Manifest,
		TargetOntology:   target,
		Bindings:         parsed.Manifest.Bindings,
		FilePaths:        make([]string, 0, len(parsed.Files)),
	}
	if res.Bindings == nil {
		res.Bindings = []pkgbundle.BindingSlot{}
	}
	for _, f := range parsed.Files {
		res.FilePaths = append(res.FilePaths, f.Path)
	}

	if target != "" {
		if existing, eerr := s.store.GetActiveCompiled(ctx, target); eerr == nil && existing != nil {
			res.TargetExists = true
			res.ExistingVersion = existing.Version
			// Best-effort changeset preview using default bindings when all required slots have defaults.
			if rendered, rerr := pkgbundle.RenderBindings(parsed, target, nil); rerr == nil {
				src := make([]SourceFile, 0, len(rendered))
				for _, rf := range rendered {
					src = append(src, SourceFile{Path: rf.Path, Content: rf.Content})
				}
				if candidate, diags := s.compileFilesForOrg(ctx, src); candidate != nil && !diags.HasErrors(false) {
					cs := spec.Diff(existing, candidate)
					res.ChangeSet = &cs
				}
			}
		}
		if plan, _, perr := s.PlanPackageInstall(ctx, archiveBytes, PackagePlanRequest{TargetOntology: target}); perr == nil && plan != nil {
			res.DependencyPlan = plan.Steps
			res.OwnershipConflicts = plan.OwnershipConflicts
		} else if perr != nil {
			res.DependencyError = perr.Error()
		}
	}
	return res, nil
}

// InstallPackage verifies an .ontopkg.tar.gz bundle (or fetches a release from oms.package_release),
// resolves its SemVer dependency plan & asset ownership, applies bindings, publishes to targetOntology, and records installation.
func (s *Service) InstallPackage(ctx context.Context, archiveBytes []byte, in InstallPackageInput, actor string) (*InstallPackageResult, error) {
	plan, rootParsed, err := s.PlanPackageInstall(ctx, archiveBytes, PackagePlanRequest{
		PackageName:    in.PackageName,
		PackageVersion: in.PackageVersion,
		TargetOntology: in.TargetOntology,
	})
	if err != nil {
		return nil, err
	}
	if len(plan.OwnershipConflicts) > 0 {
		parts := make([]string, 0, len(plan.OwnershipConflicts))
		for _, c := range plan.OwnershipConflicts {
			parts = append(parts, fmt.Sprintf("%s %q already owned by %s", c.AssetKind, c.AssetName, c.OwnerPackage))
		}
		return nil, apperr.Conflict(pkgbundle.CodePackageAssetConflict,
			"cannot install %s@%s into %q: %s", plan.PackageName, plan.PackageVersion, plan.TargetOntology, strings.Join(parts, "; ")).
			WithDetails(map[string]any{"conflicts": plan.OwnershipConflicts})
	}

	resolveDeps := in.InstallDependencies || in.ResolveDependencies
	// Verify whether cascading dependency installation is needed and permitted.
	var pendingDeps []string
	for _, st := range plan.Steps {
		if st.PackageName == rootParsed.Manifest.Name {
			continue
		}
		if st.Action == "INSTALL" || st.Action == "UPGRADE" {
			pendingDeps = append(pendingDeps, fmt.Sprintf("%s@%s", st.PackageName, st.Version))
		}
	}
	if len(pendingDeps) > 0 && !resolveDeps {
		return nil, apperr.Conflict(pkgbundle.CodeMissingDependency,
			"package %s@%s requires installing dependencies first (%s); pass resolveDependencies=true (or installDependencies=true) to install them in topological order",
			plan.PackageName, plan.PackageVersion, strings.Join(pendingDeps, ", ")).
			WithDetails(map[string]any{"pendingDependencies": pendingDeps, "steps": plan.Steps})
	}

	// Snapshot active state before multi-step install so any midway failure rolls back atomically.
	var prevOntologyVer int64
	if !in.DryRun {
		if curOnt, cerr := s.store.GetActiveCompiled(ctx, plan.TargetOntology); cerr == nil && curOnt != nil {
			prevOntologyVer = curOnt.Version
		}
	}

	out := &InstallPackageResult{
		Plan:     plan.Steps,
		Manifest: rootParsed.Manifest,
	}

	rollbackSteps := func(applied []PackageInstallRecord) {
		for i := len(applied) - 1; i >= 0; i-- {
			rec := applied[i]
			_ = s.store.UpdatePackageInstallStatus(ctx, rec.ID, PackageStatusRolledBack)
			if rec.PreviousInstallID != "" {
				_ = s.store.UpdatePackageInstallStatus(ctx, rec.PreviousInstallID, PackageStatusActive)
			}
		}
		if prevOntologyVer > 0 {
			_ = s.ActivateVersion(ctx, plan.TargetOntology, prevOntologyVer)
		}
	}

	for _, st := range plan.Steps {
		if st.Action == "SATISFIED" {
			continue
		}
		var stepParsed *pkgbundle.ParsedPackage
		if st.PackageName == rootParsed.Manifest.Name && st.Version == rootParsed.Manifest.Version {
			stepParsed = rootParsed
		} else {
			rel, rerr := s.store.GetPackageRelease(ctx, st.PackageName, st.Version, true)
			if rerr != nil {
				if !in.DryRun && len(out.InstalledSteps) > 0 {
					rollbackSteps(out.InstalledSteps)
				}
				return nil, rerr
			}
			stepParsed, err = pkgbundle.ReadAndVerifyArchive(rel.ArchiveBytes)
			if err != nil {
				if !in.DryRun && len(out.InstalledSteps) > 0 {
					rollbackSteps(out.InstalledSteps)
				}
				return nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
			}
		}

		var stepPlan []pkgbundle.InstallPlanStep
		if st.PackageName == rootParsed.Manifest.Name {
			stepPlan = plan.Steps
		}
		rec, pubRes, runtimes, aerr := s.applySingleParsedPackage(
			ctx, stepParsed, plan.TargetOntology, in.Bindings, in.DryRun, in.AllowTighten, PackageStatusSuperseded, stepPlan, actor,
		)
		if aerr != nil {
			if !in.DryRun && len(out.InstalledSteps) > 0 {
				rollbackSteps(out.InstalledSteps)
			}
			return nil, aerr
		}
		out.Publish = pubRes
		out.Runtimes = append(out.Runtimes, runtimes...)
		if rec != nil {
			out.InstalledSteps = append(out.InstalledSteps, *rec)
			if st.PackageName == rootParsed.Manifest.Name {
				out.Install = rec
			}
		}
	}
	return out, nil
}

func newPackageInstallID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "pkg_" + hex.EncodeToString(b[:])
}

// --- HTTP Handlers ---

func (h *Handler) listPackages(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListPackageInstalls(r.Context(), r.URL.Query().Get("targetOntology"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"packages": items})
}

func (h *Handler) exportPackage(w http.ResponseWriter, r *http.Request) {
	var in ExportPackageInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p := principalFrom(r); !p.MayUseOntology(in.Ontology) { // a limited token has to name the ontology
		httpx.WriteError(w, r, auth.OntologyNotAllowed(in.Ontology))
		return
	}
	data, manifest, err := h.svc.ExportPackage(r.Context(), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	safeName := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(manifest.Name)
	safeVer := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(manifest.Version)
	filename := fmt.Sprintf("%s-%s.ontopkg.tar.gz", safeName, safeVer)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("X-Package-Checksum", manifest.ChecksumSHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (h *Handler) inspectPackage(w http.ResponseWriter, r *http.Request) {
	archiveBytes, targetOnt, err := readPackagePayload(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if q := r.URL.Query().Get("targetOntology"); q != "" {
		targetOnt = q
	}
	if p := principalFrom(r); !p.MayUseOntology(targetOnt) { // a limited token has to name the ontology
		httpx.WriteError(w, r, auth.OntologyNotAllowed(targetOnt))
		return
	}
	res, err := h.svc.InspectPackage(r.Context(), archiveBytes, targetOnt)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) installPackage(w http.ResponseWriter, r *http.Request) {
	var (
		in           InstallPackageInput
		archiveBytes []byte
		err          error
	)
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if merr := r.ParseMultipartForm(pkgbundle.MaxArchiveBytes); merr != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_MULTIPART", "%v", merr))
			return
		}
		file, _, ferr := r.FormFile("file")
		if ferr != nil {
			httpx.WriteError(w, r, apperr.BadRequest("MISSING_FILE", "multipart field 'file' is required"))
			return
		}
		defer file.Close()
		archiveBytes, err = io.ReadAll(io.LimitReader(file, pkgbundle.MaxArchiveBytes+1))
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		in.TargetOntology = r.FormValue("targetOntology")
		in.DryRun = strings.EqualFold(r.FormValue("dryRun"), "true")
		in.InstallDependencies = strings.EqualFold(r.FormValue("installDependencies"), "true")
		if rawB := strings.TrimSpace(r.FormValue("bindings")); rawB != "" {
			if jerr := json.Unmarshal([]byte(rawB), &in.Bindings); jerr != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_BINDINGS", "bindings must be valid JSON object: %v", jerr))
				return
			}
		}
	} else {
		if derr := httpx.DecodeJSON(r, &in); derr != nil {
			httpx.WriteError(w, r, derr)
			return
		}
		if strings.TrimSpace(in.ArchiveBase64) != "" {
			archiveBytes, err = decodeArchiveBase64(in.ArchiveBase64)
			if err != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_ARCHIVE", "%v", err))
				return
			}
		} else if strings.TrimSpace(in.PackageName) == "" {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_ARCHIVE", "either archiveBase64 or packageName is required"))
			return
		}
	}
	if p := principalFrom(r); !p.MayUseOntology(in.TargetOntology) { // a limited token has to name the ontology
		httpx.WriteError(w, r, auth.OntologyNotAllowed(in.TargetOntology))
		return
	}
	res, err := h.svc.InstallPackage(r.Context(), archiveBytes, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
}

func readPackagePayload(r *http.Request) ([]byte, string, error) {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	switch {
	case strings.HasPrefix(ct, "multipart/form-data"):
		if err := r.ParseMultipartForm(pkgbundle.MaxArchiveBytes); err != nil {
			return nil, "", apperr.BadRequest("INVALID_MULTIPART", "%v", err)
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			return nil, "", apperr.BadRequest("MISSING_FILE", "multipart field 'file' is required")
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, pkgbundle.MaxArchiveBytes+1))
		if err != nil {
			return nil, "", err
		}
		return raw, r.FormValue("targetOntology"), nil
	case strings.HasPrefix(ct, "application/json"):
		var body struct {
			ArchiveBase64  string `json:"archiveBase64"`
			TargetOntology string `json:"targetOntology"`
		}
		if err := httpx.DecodeJSON(r, &body); err != nil {
			return nil, "", err
		}
		raw, err := decodeArchiveBase64(body.ArchiveBase64)
		if err != nil {
			return nil, "", apperr.BadRequest("INVALID_ARCHIVE", "%v", err)
		}
		return raw, body.TargetOntology, nil
	default:
		raw, err := io.ReadAll(io.LimitReader(r.Body, pkgbundle.MaxArchiveBytes+1))
		if err != nil {
			return nil, "", err
		}
		if len(raw) == 0 {
			return nil, "", apperr.BadRequest("EMPTY_BODY", "package archive bytes are required")
		}
		return raw, "", nil
	}
}

func decodeArchiveBase64(b64 string) ([]byte, error) {
	b64 = strings.TrimSpace(b64)
	if b64 == "" {
		return nil, errors.New("archiveBase64 is required")
	}
	if idx := strings.Index(b64, ","); idx != -1 && strings.HasPrefix(b64[:idx], "data:") {
		b64 = b64[idx+1:]
	}
	return base64.StdEncoding.DecodeString(b64)
}
