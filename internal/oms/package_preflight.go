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
	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/pkgbundle"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// PackagePreflightRequest asks OMS to run a zero-side-effect cross-environment promotion check
// against targetOntology for an uploaded .ontopkg.tar.gz archive or a tenant registry release.
type PackagePreflightRequest struct {
	TargetOntology string            `json:"targetOntology,omitempty"`
	ArchiveBase64  string            `json:"archiveBase64,omitempty"`
	PackageName    string            `json:"packageName,omitempty"`
	PackageVersion string            `json:"packageVersion,omitempty"`
	Bindings       map[string]string `json:"bindings,omitempty"`
}

// PreflightConnectorRequirement lists one datasource connector declared by the candidate package.
type PreflightConnectorRequirement struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	DSNRef     string   `json:"dsnRef,omitempty"`
	BaseURL    string   `json:"baseUrl,omitempty"`
	SecretRefs []string `json:"secretRefs,omitempty"`
}

// PreflightWebhookRequirement lists one outbound webhook declared by the candidate package.
type PreflightWebhookRequirement struct {
	Name      string `json:"name"`
	Method    string `json:"method"`
	URL       string `json:"url"`
	AuthType  string `json:"authType,omitempty"`
	SecretRef string `json:"secretRef,omitempty"`
}

// PreflightSDKAppImpact reports compatibility drift on one registered OSDK application in the target environment.
type PreflightSDKAppImpact struct {
	AppID            string               `json:"appId"`
	APIName          string               `json:"apiName"`
	DisplayName      string               `json:"displayName"`
	LatestSDKVersion string               `json:"latestSdkVersion"`
	DriftCount       int                  `json:"driftCount"`
	Issues           []codegen.DriftIssue `json:"issues"`
}

// PreflightDiffSummary provides high-level semantic asset delta counts for cross-environment promotion review.
type PreflightDiffSummary struct {
	TotalChanges         int      `json:"totalChanges"`
	BreakingChanges      int      `json:"breakingChanges"`
	NonBreakingChanges   int      `json:"nonBreakingChanges"`
	AddedObjectTypes     []string `json:"addedObjectTypes"`
	RemovedObjectTypes   []string `json:"removedObjectTypes"`
	AddedLinkTypes       []string `json:"addedLinkTypes"`
	RemovedLinkTypes     []string `json:"removedLinkTypes"`
	AddedActionTypes     []string `json:"addedActionTypes"`
	RemovedActionTypes   []string `json:"removedActionTypes"`
	AddedFunctionTypes   []string `json:"addedFunctionTypes"`
	RemovedFunctionTypes []string `json:"removedFunctionTypes"`
	AddedSkillTypes      []string `json:"addedSkillTypes"`
	RemovedSkillTypes    []string `json:"removedSkillTypes"`
	AddedAgentTypes      []string `json:"addedAgentTypes"`
	RemovedAgentTypes    []string `json:"removedAgentTypes"`
}

// PackagePreflightResult reports signature policy verdict, missing dependencies, binding slots,
// asset ownership conflicts, required connectors/secrets/webhooks, OSDK & federation consumer
// compatibility, and breaking schema changes without writing to the database.
type PackagePreflightResult struct {
	TargetOntology             string                          `json:"targetOntology"`
	TargetExists               bool                            `json:"targetExists"`
	ExistingVersion            int64                           `json:"existingVersion,omitempty"`
	ChecksumVerified           bool                            `json:"checksumVerified"`
	Signature                  pkgbundle.SignatureVerification `json:"signature"`
	Manifest                   pkgbundle.PackageManifest       `json:"manifest"`
	Steps                      []pkgbundle.InstallPlanStep     `json:"steps"`
	MissingDependencies        []string                        `json:"missingDependencies"`
	DependencyError            string                          `json:"dependencyError,omitempty"`
	Bindings                   []pkgbundle.BindingSlot         `json:"bindings"`
	MissingRequiredBindings    []string                        `json:"missingRequiredBindings"`
	OwnershipConflicts         []pkgbundle.OwnershipConflict   `json:"ownershipConflicts"`
	RequiredConnectors         []PreflightConnectorRequirement `json:"requiredConnectors"`
	RequiredSecretRefs         []string                        `json:"requiredSecretRefs"`
	MissingSecrets             []string                        `json:"missingSecrets"`
	RequiredWebhooks           []PreflightWebhookRequirement   `json:"requiredWebhooks"`
	ImpactedSDKApps            []PreflightSDKAppImpact         `json:"impactedSdkApps"`
	ImpactedFederatedConsumers []CrossOntologyConsumerImpact   `json:"impactedFederatedConsumers"`
	SDKCompatible              bool                            `json:"sdkCompatible"`
	FederationCompatible       bool                            `json:"federationCompatible"`
	SemanticDiffSummary        PreflightDiffSummary            `json:"semanticDiffSummary"`
	ChangeSet                  *spec.ChangeSet                 `json:"changeset,omitempty"`
	BreakingChanges            []spec.Change                   `json:"breakingChanges"`
	CompileErrors              []string                        `json:"compileErrors"`
	PromotionWarnings          []string                        `json:"promotionWarnings"`
	PromotionBlockers          []string                        `json:"promotionBlockers"`
	ReadyToInstall             bool                            `json:"readyToInstall"`
}

func emptyPreflightDiffSummary() PreflightDiffSummary {
	return PreflightDiffSummary{
		AddedObjectTypes:     []string{},
		RemovedObjectTypes:   []string{},
		AddedLinkTypes:       []string{},
		RemovedLinkTypes:     []string{},
		AddedActionTypes:     []string{},
		RemovedActionTypes:   []string{},
		AddedFunctionTypes:   []string{},
		RemovedFunctionTypes: []string{},
		AddedSkillTypes:      []string{},
		RemovedSkillTypes:    []string{},
		AddedAgentTypes:      []string{},
		RemovedAgentTypes:    []string{},
	}
}

// PreflightPackage runs a read-only cross-environment promotion preflight check for targetOntology.
func (s *Service) PreflightPackage(ctx context.Context, targetOntology string, archiveBytes []byte, req PackagePreflightRequest) (*PackagePreflightResult, error) {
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

	target := strings.TrimSpace(targetOntology)
	if target == "" {
		target = strings.TrimSpace(req.TargetOntology)
	}
	if target == "" {
		target = strings.TrimSpace(parsed.Manifest.SourceOntology)
	}
	if target == "" {
		return nil, apperr.BadRequest("INVALID_TARGET_ONTOLOGY", "target ontology is required")
	}

	sigVer, _ := pkgbundle.VerifyPackageSignature(parsed, s.PackageVerifyPolicy())
	bindings := parsed.Manifest.Bindings
	if bindings == nil {
		bindings = []pkgbundle.BindingSlot{}
	}

	out := &PackagePreflightResult{
		TargetOntology:             target,
		ChecksumVerified:           true,
		Signature:                  sigVer,
		Manifest:                   parsed.Manifest,
		Steps:                      []pkgbundle.InstallPlanStep{},
		MissingDependencies:        []string{},
		Bindings:                   bindings,
		MissingRequiredBindings:    []string{},
		OwnershipConflicts:         []pkgbundle.OwnershipConflict{},
		RequiredConnectors:         []PreflightConnectorRequirement{},
		RequiredSecretRefs:         []string{},
		MissingSecrets:             []string{},
		RequiredWebhooks:           []PreflightWebhookRequirement{},
		ImpactedSDKApps:            []PreflightSDKAppImpact{},
		ImpactedFederatedConsumers: []CrossOntologyConsumerImpact{},
		SDKCompatible:              true,
		FederationCompatible:       true,
		SemanticDiffSummary:        emptyPreflightDiffSummary(),
		BreakingChanges:            []spec.Change{},
		CompileErrors:              []string{},
		PromotionWarnings:          []string{},
		PromotionBlockers:          []string{},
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

	// 3. Zero-side-effect candidate compilation, environment slot inspection, semantic diff,
	// and downstream OSDK + federated consumer compatibility verification.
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
				if candidate != nil && !diags.HasErrors(false) {
					connectors, webhooks, secretRefs := extractPreflightEnvironmentSlots(candidate)
					out.RequiredConnectors = connectors
					out.RequiredWebhooks = webhooks
					out.RequiredSecretRefs = secretRefs
					out.MissingSecrets = s.findMissingVaultSecretsReadOnly(ctx, secretRefs)

					out.SemanticDiffSummary = computePreflightDiffSummary(existing, candidate)
					if existing != nil {
						cs := spec.Diff(existing, candidate)
						out.ChangeSet = &cs
						out.SemanticDiffSummary.TotalChanges = len(cs.Changes)
						for _, ch := range cs.Changes {
							if ch.Breaking {
								out.BreakingChanges = append(out.BreakingChanges, ch)
								out.SemanticDiffSummary.BreakingChanges++
							} else {
								out.SemanticDiffSummary.NonBreakingChanges++
							}
						}
					}

					// Evaluate compatibility against registered OSDK apps in targetOntology.
					if apps, aerr := s.store.ListSDKApplications(ctx, target); aerr == nil && len(apps) > 0 {
						for _, app := range apps {
							specSub := app.toSubsetSpec("")
							_, rep, serr := codegen.Subset(candidate, &specSub)
							if serr == nil && len(rep.Drift) > 0 {
								out.ImpactedSDKApps = append(out.ImpactedSDKApps, PreflightSDKAppImpact{
									AppID:            app.ID,
									APIName:          app.APIName,
									DisplayName:      app.DisplayName,
									LatestSDKVersion: app.LatestSDKVersion,
									DriftCount:       len(rep.Drift),
									Issues:           rep.Drift,
								})
							}
						}
					}
					out.SDKCompatible = len(out.ImpactedSDKApps) == 0

					// Evaluate compatibility against downstream federated ontology consumers.
					if _, downstream, derr := s.store.ListOntologyDependencies(ctx, target); derr == nil && len(downstream) > 0 {
						impacts := evaluateCrossOntologyImpacts(existing, candidate, downstream)
						if len(impacts) > 0 {
							out.ImpactedFederatedConsumers = impacts
						}
					}
					out.FederationCompatible = len(out.ImpactedFederatedConsumers) == 0
				}
			}
		}
	}

	if !out.Signature.Allowed {
		out.PromotionBlockers = append(out.PromotionBlockers, fmt.Sprintf("package signature policy rejected (%s)", out.Signature.Status))
	}
	if out.DependencyError != "" {
		out.PromotionBlockers = append(out.PromotionBlockers, out.DependencyError)
	}
	if len(out.MissingRequiredBindings) > 0 {
		out.PromotionBlockers = append(out.PromotionBlockers, fmt.Sprintf("missing required bindings: %s", strings.Join(out.MissingRequiredBindings, ", ")))
	}
	if len(out.OwnershipConflicts) > 0 {
		out.PromotionBlockers = append(out.PromotionBlockers, fmt.Sprintf("%d asset ownership conflict(s)", len(out.OwnershipConflicts)))
	}
	if len(out.CompileErrors) > 0 {
		out.PromotionBlockers = append(out.PromotionBlockers, fmt.Sprintf("%d compile/validation error(s)", len(out.CompileErrors)))
	}
	if len(out.MissingSecrets) > 0 {
		out.PromotionBlockers = append(out.PromotionBlockers, fmt.Sprintf("missing vault secret(s) in target environment: %s", strings.Join(out.MissingSecrets, ", ")))
	}
	if len(out.ImpactedFederatedConsumers) > 0 {
		out.PromotionBlockers = append(out.PromotionBlockers, fmt.Sprintf("%d downstream federated ontology consumer(s) broken", len(out.ImpactedFederatedConsumers)))
	}
	if len(out.BreakingChanges) > 0 {
		out.PromotionWarnings = append(out.PromotionWarnings, fmt.Sprintf("%d breaking schema change(s) detected against active version v%d", len(out.BreakingChanges), out.ExistingVersion))
	}
	if len(out.ImpactedSDKApps) > 0 {
		out.PromotionWarnings = append(out.PromotionWarnings, fmt.Sprintf("%d registered OSDK application(s) experience contract drift", len(out.ImpactedSDKApps)))
	}
	if len(out.MissingDependencies) > 0 {
		out.PromotionWarnings = append(out.PromotionWarnings, fmt.Sprintf("%d dependency package(s) must be installed/upgraded", len(out.MissingDependencies)))
	}

	out.ReadyToInstall = len(out.PromotionBlockers) == 0
	return out, nil
}

func extractPreflightEnvironmentSlots(compiled *spec.CompiledOntology) ([]PreflightConnectorRequirement, []PreflightWebhookRequirement, []string) {
	connectors := []PreflightConnectorRequirement{}
	webhooks := []PreflightWebhookRequirement{}
	secretSet := map[string]bool{}
	addSecret := func(ref string) {
		ref = strings.TrimSpace(ref)
		if strings.HasPrefix(ref, "vault://") || strings.HasPrefix(ref, "env://") {
			secretSet[ref] = true
		}
	}
	if compiled == nil {
		return connectors, webhooks, []string{}
	}

	connNames := make([]string, 0, len(compiled.Connectors))
	for name := range compiled.Connectors {
		connNames = append(connNames, name)
	}
	sort.Strings(connNames)
	for _, name := range connNames {
		c := compiled.Connectors[name]
		localSecrets := map[string]bool{}
		collect := func(r string) {
			r = strings.TrimSpace(r)
			if strings.HasPrefix(r, "vault://") || strings.HasPrefix(r, "env://") {
				localSecrets[r] = true
				secretSet[r] = true
			}
		}
		collect(c.DSNRef)
		collect(c.AuthSecretRef)
		collect(c.HMACSecretRef)
		if c.OAuth2 != nil {
			collect(c.OAuth2.ClientSecretRef)
		}
		req := PreflightConnectorRequirement{
			Name:       name,
			Kind:       c.Kind,
			DSNRef:     c.DSNRef,
			BaseURL:    c.BaseURL,
			SecretRefs: sortedSetKeys(localSecrets),
		}
		connectors = append(connectors, req)
	}

	whNames := make([]string, 0, len(compiled.Webhooks))
	for name := range compiled.Webhooks {
		whNames = append(whNames, name)
	}
	sort.Strings(whNames)
	for _, name := range whNames {
		wh := compiled.Webhooks[name]
		if wh == nil {
			continue
		}
		addSecret(wh.Auth.SecretRef)
		webhooks = append(webhooks, PreflightWebhookRequirement{
			Name:      name,
			Method:    wh.Method,
			URL:       wh.URL,
			AuthType:  wh.Auth.Type,
			SecretRef: wh.Auth.SecretRef,
		})
	}

	for _, ws := range compiled.WritebackSinks {
		if ws != nil {
			addSecret(ws.HMACSecretRef)
		}
	}

	secretRefs := sortedSetKeys(secretSet)
	if secretRefs == nil {
		secretRefs = []string{}
	}
	return connectors, webhooks, secretRefs
}

func (s *Service) findMissingVaultSecretsReadOnly(ctx context.Context, secretRefs []string) []string {
	if s == nil || s.store == nil || s.store.db == nil {
		return []string{}
	}
	vaultNames := []string{}
	refByName := map[string]string{}
	for _, ref := range secretRefs {
		if strings.HasPrefix(ref, "vault://") {
			name := strings.TrimSpace(strings.TrimPrefix(ref, "vault://"))
			if name != "" {
				vaultNames = append(vaultNames, name)
				refByName[name] = ref
			}
		}
	}
	if len(vaultNames) == 0 {
		return []string{}
	}
	sort.Strings(vaultNames)

	orgID := tenant.OrgFrom(ctx)
	present := map[string]bool{}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return []string{}
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return []string{}
	}
	rows, err := tx.Query(ctx, `
SELECT name FROM oms.tenant_secret
WHERE org_id = $1 AND name = ANY($2)`, orgID, vaultNames)
	if err != nil {
		return []string{}
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if serr := rows.Scan(&name); serr == nil {
			present[name] = true
		}
	}
	_ = tx.Commit(ctx)

	missing := []string{}
	for _, name := range vaultNames {
		if !present[name] {
			missing = append(missing, refByName[name])
		}
	}
	return missing
}

func diffMapKeys[V any](oldMap, newMap map[string]V) (added, removed []string) {
	added = []string{}
	removed = []string{}
	for k := range newMap {
		if _, ok := oldMap[k]; !ok {
			added = append(added, k)
		}
	}
	for k := range oldMap {
		if _, ok := newMap[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func computePreflightDiffSummary(existing, candidate *spec.CompiledOntology) PreflightDiffSummary {
	out := emptyPreflightDiffSummary()
	if candidate == nil {
		return out
	}
	var (
		oldOT map[string]*spec.ObjectType
		oldLT map[string]*spec.LinkType
		oldAT map[string]*spec.ActionType
		oldFT map[string]*spec.FunctionType
		oldSK map[string]*spec.SkillType
		oldAG map[string]*spec.AgentType
	)
	if existing != nil {
		oldOT = existing.ObjectTypes
		oldLT = existing.LinkTypes
		oldAT = existing.ActionTypes
		oldFT = existing.FunctionTypes
		oldSK = existing.SkillTypes
		oldAG = existing.AgentTypes
	}
	out.AddedObjectTypes, out.RemovedObjectTypes = diffMapKeys(oldOT, candidate.ObjectTypes)
	out.AddedLinkTypes, out.RemovedLinkTypes = diffMapKeys(oldLT, candidate.LinkTypes)
	out.AddedActionTypes, out.RemovedActionTypes = diffMapKeys(oldAT, candidate.ActionTypes)
	out.AddedFunctionTypes, out.RemovedFunctionTypes = diffMapKeys(oldFT, candidate.FunctionTypes)
	out.AddedSkillTypes, out.RemovedSkillTypes = diffMapKeys(oldSK, candidate.SkillTypes)
	out.AddedAgentTypes, out.RemovedAgentTypes = diffMapKeys(oldAG, candidate.AgentTypes)
	return out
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

func decodePreflightRequest(r *http.Request) (PackagePreflightRequest, []byte, error) {
	var (
		req          PackagePreflightRequest
		archiveBytes []byte
		err          error
	)
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if merr := r.ParseMultipartForm(pkgbundle.MaxArchiveBytes); merr != nil {
			return req, nil, apperr.BadRequest("INVALID_MULTIPART", "%v", merr)
		}
		file, _, ferr := r.FormFile("file")
		if ferr != nil {
			return req, nil, apperr.BadRequest("MISSING_FILE", "multipart field 'file' is required")
		}
		defer file.Close()
		archiveBytes, err = io.ReadAll(io.LimitReader(file, pkgbundle.MaxArchiveBytes+1))
		if err != nil {
			return req, nil, err
		}
		req.TargetOntology = strings.TrimSpace(r.FormValue("targetOntology"))
		if rawB := strings.TrimSpace(r.FormValue("bindings")); rawB != "" {
			if jerr := json.Unmarshal([]byte(rawB), &req.Bindings); jerr != nil {
				return req, nil, apperr.BadRequest("INVALID_BINDINGS", "bindings must be valid JSON object: %v", jerr)
			}
		}
		return req, archiveBytes, nil
	}
	if derr := httpx.DecodeJSON(r, &req); derr != nil {
		return req, nil, derr
	}
	if strings.TrimSpace(req.ArchiveBase64) != "" {
		archiveBytes, err = decodeArchiveBase64(req.ArchiveBase64)
		if err != nil {
			return req, nil, apperr.BadRequest("INVALID_ARCHIVE", "%v", err)
		}
	}
	return req, archiveBytes, nil
}

func (h *Handler) preflightPackage(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	if p := principalFrom(r); !p.MayUseOntology(ont) {
		httpx.WriteError(w, r, auth.OntologyNotAllowed(ont))
		return
	}
	req, archiveBytes, err := decodePreflightRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.svc.PreflightPackage(r.Context(), ont, archiveBytes, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) preflightPackageDiff(w http.ResponseWriter, r *http.Request) {
	req, archiveBytes, err := decodePreflightRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	target := strings.TrimSpace(req.TargetOntology)
	if target != "" {
		if p := principalFrom(r); !p.MayUseOntology(target) {
			httpx.WriteError(w, r, auth.OntologyNotAllowed(target))
			return
		}
	}
	res, err := h.svc.PreflightPackage(r.Context(), target, archiveBytes, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if target == "" && res.TargetOntology != "" {
		if p := principalFrom(r); !p.MayUseOntology(res.TargetOntology) {
			httpx.WriteError(w, r, auth.OntologyNotAllowed(res.TargetOntology))
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
