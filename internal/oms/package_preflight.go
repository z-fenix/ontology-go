package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// PackagePreflightRequest asks OMS to run a zero-side-effect cross-environment promotion check
// against targetOntology for an uploaded .ontopkg.tar.gz archive or a tenant registry release.
type PackagePreflightRequest struct {
	ArchiveBase64  string            `json:"archiveBase64,omitempty"`
	PackageName    string            `json:"packageName,omitempty"`
	PackageVersion string            `json:"packageVersion,omitempty"`
	Bindings       map[string]string `json:"bindings,omitempty"`
}

// PackagePreflightResult reports signature policy verdict, missing dependencies, binding slots,
// asset ownership conflicts, and breaking schema changes without writing to the database.
type PackagePreflightResult struct {
	TargetOntology          string                          `json:"targetOntology"`
	TargetExists            bool                            `json:"targetExists"`
	ExistingVersion         int64                           `json:"existingVersion,omitempty"`
	ChecksumVerified        bool                            `json:"checksumVerified"`
	Signature               pkgbundle.SignatureVerification `json:"signature"`
	Manifest                pkgbundle.PackageManifest       `json:"manifest"`
	Steps                   []pkgbundle.InstallPlanStep     `json:"steps"`
	MissingDependencies     []string                        `json:"missingDependencies"`
	DependencyError         string                          `json:"dependencyError,omitempty"`
	Bindings                []pkgbundle.BindingSlot         `json:"bindings"`
	MissingRequiredBindings []string                        `json:"missingRequiredBindings"`
	OwnershipConflicts      []pkgbundle.OwnershipConflict   `json:"ownershipConflicts"`
	ChangeSet               *spec.ChangeSet                 `json:"changeset,omitempty"`
	BreakingChanges         []spec.Change                   `json:"breakingChanges"`
	CompileErrors           []string                        `json:"compileErrors"`
	ReadyToInstall          bool                            `json:"readyToInstall"`
}

// PreflightPackage runs a read-only cross-environment promotion preflight check for targetOntology.
func (s *Service) PreflightPackage(ctx context.Context, targetOntology string, archiveBytes []byte, req PackagePreflightRequest) (*PackagePreflightResult, error) {
	target := strings.TrimSpace(targetOntology)
	if target == "" {
		return nil, apperr.BadRequest("INVALID_TARGET_ONTOLOGY", "target ontology is required")
	}

	var (
		parsed *pkgbundle.ParsedPackage
		err    error
	)
	if len(archiveBytes) > 0 {
		parsed, err = pkgbundle.ReadAndVerifyArchive(archiveBytes)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
		}
	} else {
		pkgName := strings.TrimSpace(req.PackageName)
		pkgVer := strings.TrimSpace(req.PackageVersion)
		if pkgName == "" {
			return nil, apperr.BadRequest("INVALID_PREFLIGHT_REQUEST", "either archiveBase64/file or packageName is required")
		}
		if pkgVer == "" {
			latest, lerr := s.findLatestNonYankedRelease(ctx, pkgName)
			if lerr != nil {
				return nil, lerr
			}
			pkgVer = latest.PackageVersion
		}
		rel, rerr := s.store.GetPackageRelease(ctx, pkgName, pkgVer, true)
		if rerr != nil {
			return nil, rerr
		}
		parsed, err = pkgbundle.ReadAndVerifyArchive(rel.ArchiveBytes)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_PACKAGE", "%v", err)
		}
	}

	sigVer, _ := pkgbundle.VerifyPackageSignature(parsed, s.PackageVerifyPolicy())
	bindings := parsed.Manifest.Bindings
	if bindings == nil {
		bindings = []pkgbundle.BindingSlot{}
	}

	out := &PackagePreflightResult{
		TargetOntology:          target,
		ChecksumVerified:        true,
		Signature:               sigVer,
		Manifest:                parsed.Manifest,
		Steps:                   []pkgbundle.InstallPlanStep{},
		MissingDependencies:     []string{},
		Bindings:                bindings,
		MissingRequiredBindings: []string{},
		OwnershipConflicts:      []pkgbundle.OwnershipConflict{},
		BreakingChanges:         []spec.Change{},
		CompileErrors:           []string{},
	}

	// 1. Check required binding slots against provided bindings & defaults.
	for _, slot := range bindings {
		if !slot.Required {
			continue
		}
		val := strings.TrimSpace(req.Bindings[slot.Key])
		if val == "" {
			val = strings.TrimSpace(slot.DefaultValue)
		}
		if val == "" {
			out.MissingRequiredBindings = append(out.MissingRequiredBindings, slot.Key)
		}
	}

	// 2. Compute dependency resolution plan & cross-package ownership conflicts (read-only).
	plan, _, planErr := s.PlanPackageInstall(ctx, archiveBytes, PackagePlanRequest{
		PackageName:    parsed.Manifest.Name,
		PackageVersion: parsed.Manifest.Version,
		TargetOntology: target,
	})
	if planErr != nil {
		out.DependencyError = planErr.Error()
	} else if plan != nil {
		out.Steps = plan.Steps
		if plan.OwnershipConflicts != nil {
			out.OwnershipConflicts = plan.OwnershipConflicts
		}
		for _, st := range plan.Steps {
			if st.PackageName == parsed.Manifest.Name {
				continue
			}
			if st.Action == "INSTALL" || st.Action == "UPGRADE" {
				out.MissingDependencies = append(out.MissingDependencies, fmt.Sprintf("%s@%s (%s)", st.PackageName, st.Version, st.Action))
			}
		}
	}

	// 3. Zero-side-effect candidate compilation & breaking Schema Diff against active targetOntology.
	existing, eerr := s.store.GetActiveCompiled(ctx, target)
	if eerr == nil && existing != nil {
		out.TargetExists = true
		out.ExistingVersion = existing.Version
	}

	if len(out.MissingRequiredBindings) == 0 {
		rendered, rerr := pkgbundle.RenderBindings(parsed, target, req.Bindings)
		if rerr != nil {
			out.CompileErrors = append(out.CompileErrors, rerr.Error())
		} else {
			srcFiles, merr := s.composeCandidateFilesReadOnly(ctx, target, parsed.Manifest.Name, rendered, existing)
			if merr != nil {
				out.CompileErrors = append(out.CompileErrors, merr.Error())
			} else {
				candidate, diags := s.compileFilesForOrg(ctx, srcFiles)
				for _, d := range diags {
					if d.Severity == spec.SevError {
						out.CompileErrors = append(out.CompileErrors, fmt.Sprintf("%s: %s", d.Code, d.Message))
					}
				}
				if candidate != nil && !diags.HasErrors(false) && existing != nil {
					cs := spec.Diff(existing, candidate)
					out.ChangeSet = &cs
					for _, ch := range cs.Changes {
						if ch.Breaking {
							out.BreakingChanges = append(out.BreakingChanges, ch)
						}
					}
				}
			}
		}
	}

	out.ReadyToInstall = out.Signature.Allowed &&
		out.DependencyError == "" &&
		len(out.MissingRequiredBindings) == 0 &&
		len(out.OwnershipConflicts) == 0 &&
		len(out.CompileErrors) == 0

	return out, nil
}

func (s *Service) composeCandidateFilesReadOnly(
	ctx context.Context,
	target, pkgName string,
	rendered []pkgbundle.FileEntry,
	existing *spec.CompiledOntology,
) ([]SourceFile, error) {
	activeInTarget, err := s.store.ListActivePackageInstalls(ctx, target)
	if err != nil {
		return nil, err
	}
	var prevSame *PackageInstallRecord
	hasOtherActive := false
	otherOwnedFiles := map[string]bool{}
	for i := range activeInTarget {
		rec := &activeInTarget[i]
		if rec.PackageName == pkgName {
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
	if !hasOtherActive || existing == nil {
		src := make([]SourceFile, 0, len(rendered))
		for _, rf := range rendered {
			src = append(src, SourceFile{Path: rf.Path, Content: rf.Content})
		}
		return src, nil
	}
	existingFiles, err := s.store.LoadFiles(ctx, target, MainBranch, existing.Version)
	if err != nil {
		return nil, err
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
	safePkg := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(pkgName)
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
	}
	paths := make([]string, 0, len(merged))
	for p := range merged {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	src := make([]SourceFile, 0, len(paths))
	for _, p := range paths {
		src = append(src, SourceFile{Path: p, Content: merged[p]})
	}
	return src, nil
}

func (h *Handler) preflightPackage(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	if p := principalFrom(r); !p.MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	var (
		req          PackagePreflightRequest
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
		if rawB := strings.TrimSpace(r.FormValue("bindings")); rawB != "" {
			if jerr := json.Unmarshal([]byte(rawB), &req.Bindings); jerr != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_BINDINGS", "bindings must be valid JSON object: %v", jerr))
				return
			}
		}
	} else {
		if derr := httpx.DecodeJSON(r, &req); derr != nil {
			httpx.WriteError(w, r, derr)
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
	res, err := h.svc.PreflightPackage(r.Context(), ont, archiveBytes, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
