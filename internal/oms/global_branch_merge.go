package oms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// AssetBranchChange describes one branch-scoped change to a non-YAML ontology asset
// (pipeline definition, function runtime, or business code rule).
type AssetBranchChange struct {
	AssetKind      string `json:"assetKind"` // PIPELINE | FUNCTION_RUNTIME | CODE_RULE
	Name           string `json:"name"`
	DisplayName    string `json:"displayName,omitempty"`
	ChangeKind     string `json:"changeKind"` // ADDED | MODIFIED | DELETED
	Summary        string `json:"summary,omitempty"`
	Conflict       bool   `json:"conflict,omitempty"`
	ConflictReason string `json:"conflictReason,omitempty"`
}

// CrossAssetConflict records a three-way conflict detected on a non-YAML branch asset.
type CrossAssetConflict struct {
	AssetKind string `json:"assetKind"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
	BaseHash  string `json:"baseHash,omitempty"`
	MainHash  string `json:"mainHash,omitempty"`
}

// GlobalBranchDiff aggregates YAML semantic changes with copy-on-write branch overlays across
// pipelines, function runtimes, business code rules, and linked Iceberg dataset branches.
type GlobalBranchDiff struct {
	Ontology              string               `json:"ontology"`
	Branch                string               `json:"branch"`
	BaseVersion           int64                `json:"baseVersion"`
	HeadVersion           int64                `json:"headVersion"`
	MainVersion           int64                `json:"mainVersion"`
	ChangeSet             spec.ChangeSet       `json:"changeset"`
	Pipelines             []AssetBranchChange  `json:"pipelines"`
	Runtimes              []AssetBranchChange  `json:"runtimes"`
	CodeRules             []AssetBranchChange  `json:"codeRules"`
	LinkedIcebergDatasets []string             `json:"linkedIcebergDatasets"`
	Conflicts             []CrossAssetConflict `json:"conflicts,omitempty"`
}

// requestBranch resolves the requested ontology branch from ?branch= or X-Onto-Branch header,
// defaulting to "main".
func requestBranch(r *http.Request) string {
	if b := strings.TrimSpace(r.URL.Query().Get("branch")); b != "" {
		return tenant.NormalizeBranch(b)
	}
	if b := strings.TrimSpace(r.Header.Get(tenant.BranchHeader)); b != "" {
		return tenant.NormalizeBranch(b)
	}
	return MainBranch
}

// requireOpenBranch validates that a non-main branch exists and is OPEN before accepting branch writes.
func (h *Handler) requireOpenBranch(w http.ResponseWriter, r *http.Request, ontology, branch string) bool {
	if branch == "" || branch == MainBranch {
		return true
	}
	if h.store == nil || h.store.db == nil {
		return true
	}
	b, err := h.store.GetBranch(r.Context(), ontology, branch)
	if err != nil {
		httpx.WriteError(w, r, err)
		return false
	}
	if b == nil {
		httpx.WriteError(w, r, apperr.NotFound("branch %q not found", branch))
		return false
	}
	if b.Status != "OPEN" {
		httpx.WriteError(w, r, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", branch, b.Status))
		return false
	}
	return true
}

// GetBranchCompiled returns the compiled ontology for branch (main active version or branch head).
func (s *Service) GetBranchCompiled(ctx context.Context, ontology, branch string) (*spec.CompiledOntology, error) {
	branch = tenant.NormalizeBranch(branch)
	if branch == MainBranch {
		return s.store.GetActiveCompiled(ctx, ontology)
	}
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, apperr.NotFound("branch %q not found", branch)
	}
	return s.branchCompiled(ctx, ontology, branch, b.HeadVersion)
}

func (h *Handler) loadCompiledForBranch(ctx context.Context, ontology, branch string) (*spec.CompiledOntology, error) {
	branch = tenant.NormalizeBranch(branch)
	if branch == MainBranch {
		c, err := h.store.GetActiveCompiled(ctx, ontology)
		if errors.Is(err, ErrNoActive) {
			return nil, apperr.NotFound("ontology %q has no active version", ontology)
		}
		return c, err
	}
	if h.svc == nil {
		return nil, apperr.NotFound("branch %q not found", branch)
	}
	return h.svc.GetBranchCompiled(ctx, ontology, branch)
}

// ComputeGlobalBranchDiff inspects YAML diff plus CoW branch overlays on pipelines, function runtimes,
// and business code rules, detecting three-way conflicts via each overlay's captured base_hash.
func (s *Service) ComputeGlobalBranchDiff(ctx context.Context, ontology, branch string) (*GlobalBranchDiff, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, branch)
	}
	mainOnt, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, err
	}
	branchOnt, err := s.branchCompiled(ctx, ontology, branch, b.HeadVersion)
	if err != nil {
		return nil, err
	}

	diff := &GlobalBranchDiff{
		Ontology:              ontology,
		Branch:                branch,
		BaseVersion:           b.BaseVersion,
		HeadVersion:           b.HeadVersion,
		MainVersion:           mainOnt.Version,
		ChangeSet:             spec.Diff(mainOnt, branchOnt),
		Pipelines:             []AssetBranchChange{},
		Runtimes:              []AssetBranchChange{},
		CodeRules:             []AssetBranchChange{},
		LinkedIcebergDatasets: []string{},
		Conflicts:             []CrossAssetConflict{},
	}

	orgID := tenant.OrgFrom(ctx)
	dsSet := map[string]bool{}

	// 1. Pipeline definitions branch overlay diff
	branchPipes, err := s.loadRawBranchPipelines(ctx, orgID, ontology, branch)
	if err != nil {
		return nil, err
	}
	mainPipes, err := s.loadRawBranchPipelines(ctx, orgID, ontology, MainBranch)
	if err != nil {
		return nil, err
	}
	mainPipeByAPI := map[string]pipeline.PipelineDefinition{}
	for _, mp := range mainPipes {
		if !mp.DeletedInBranch {
			mainPipeByAPI[mp.APIName] = mp
		}
	}
	for _, bp := range branchPipes {
		for _, n := range bp.Nodes {
			if n.Kind == pipeline.NodeOutput && strings.TrimSpace(n.Config.DatasetName) != "" {
				dsSet[strings.TrimSpace(n.Config.DatasetName)] = true
			}
		}
		mainMatch, existsOnMain := mainPipeByAPI[bp.APIName]
		ch := AssetBranchChange{
			AssetKind:   "PIPELINE",
			Name:        bp.APIName,
			DisplayName: bp.DisplayName,
		}
		switch {
		case bp.DeletedInBranch:
			ch.ChangeKind = "DELETED"
			ch.Summary = "Deletes pipeline on merge"
			if existsOnMain && bp.BaseHash != "" && mainMatch.ContentHash() != bp.BaseHash {
				ch.Conflict = true
				ch.ConflictReason = "pipeline was modified on main after branch deletion"
			}
		case !existsOnMain:
			ch.ChangeKind = "ADDED"
			ch.Summary = fmt.Sprintf("%d nodes → %s", len(bp.Nodes), bp.TargetObjectType)
			if bp.BaseHash != "" {
				ch.Conflict = true
				ch.ConflictReason = "pipeline was deleted on main after branch modification"
			}
		default:
			ch.ChangeKind = "MODIFIED"
			ch.Summary = fmt.Sprintf("%d nodes (status=%s)", len(bp.Nodes), bp.Status)
			curMainHash := mainMatch.ContentHash()
			if bp.BaseHash == "" && curMainHash != bp.ContentHash() {
				ch.Conflict = true
				ch.ConflictReason = "pipeline was concurrently created on main and branch"
			} else if bp.BaseHash != "" && curMainHash != bp.BaseHash && curMainHash != bp.ContentHash() {
				ch.Conflict = true
				ch.ConflictReason = "pipeline changed on both main and branch"
			}
		}
		if ch.Conflict {
			mainHash := ""
			if existsOnMain {
				mainHash = mainMatch.ContentHash()
			}
			diff.Conflicts = append(diff.Conflicts, CrossAssetConflict{
				AssetKind: "PIPELINE",
				Name:      bp.APIName,
				Reason:    ch.ConflictReason,
				BaseHash:  bp.BaseHash,
				MainHash:  mainHash,
			})
		}
		diff.Pipelines = append(diff.Pipelines, ch)
	}

	// 2. Function runtimes branch overlay diff
	branchRts, err := s.loadRawBranchRuntimes(ctx, orgID, ontology, branch)
	if err != nil {
		return nil, err
	}
	mainRts, err := s.loadRawBranchRuntimes(ctx, orgID, ontology, MainBranch)
	if err != nil {
		return nil, err
	}
	mainRtByName := map[string]FunctionRuntimeRecord{}
	for _, mr := range mainRts {
		if !mr.DeletedInBranch {
			mainRtByName[mr.RuntimeName] = mr
		}
	}
	for _, br := range branchRts {
		mainMatch, existsOnMain := mainRtByName[br.RuntimeName]
		ch := AssetBranchChange{
			AssetKind:   "FUNCTION_RUNTIME",
			Name:        br.RuntimeName,
			DisplayName: br.RuntimeName,
		}
		switch {
		case br.DeletedInBranch:
			ch.ChangeKind = "DELETED"
			ch.Summary = "Deletes runtime registration on merge"
			if existsOnMain && br.BaseHash != "" && mainMatch.ContentHash() != br.BaseHash {
				ch.Conflict = true
				ch.ConflictReason = "runtime changed on main after branch deletion"
			}
		case !existsOnMain:
			ch.ChangeKind = "ADDED"
			if br.TargetReleaseVersion != "" {
				ch.Summary = fmt.Sprintf("pin release %s (%s)", br.TargetReleaseVersion, br.BaseURL)
			} else {
				ch.Summary = br.BaseURL
			}
		default:
			ch.ChangeKind = "MODIFIED"
			if br.TargetReleaseVersion != "" {
				ch.Summary = fmt.Sprintf("pin release %s → %s", mainMatch.TargetReleaseVersion, br.TargetReleaseVersion)
			} else {
				ch.Summary = fmt.Sprintf("%s → %s", mainMatch.BaseURL, br.BaseURL)
			}
			curMainHash := mainMatch.ContentHash()
			if br.BaseHash != "" && curMainHash != br.BaseHash && curMainHash != br.ContentHash() {
				ch.Conflict = true
				ch.ConflictReason = "runtime changed on both main and branch"
			}
		}
		if ch.Conflict {
			mainHash := ""
			if existsOnMain {
				mainHash = mainMatch.ContentHash()
			}
			diff.Conflicts = append(diff.Conflicts, CrossAssetConflict{
				AssetKind: "FUNCTION_RUNTIME",
				Name:      br.RuntimeName,
				Reason:    ch.ConflictReason,
				BaseHash:  br.BaseHash,
				MainHash:  mainHash,
			})
		}
		diff.Runtimes = append(diff.Runtimes, ch)
	}

	// 3. Code rules branch overlay diff
	branchRules, err := s.loadRawBranchCodeRules(ctx, orgID, ontology, branch)
	if err != nil {
		return nil, err
	}
	mainRules, err := s.loadRawBranchCodeRules(ctx, orgID, ontology, MainBranch)
	if err != nil {
		return nil, err
	}
	mainRuleByName := map[string]idgen.Rule{}
	for _, mr := range mainRules {
		if !mr.DeletedInBranch {
			mainRuleByName[mr.APIName] = mr
		}
	}
	for _, br := range branchRules {
		mainMatch, existsOnMain := mainRuleByName[br.APIName]
		ch := AssetBranchChange{
			AssetKind:   "CODE_RULE",
			Name:        br.APIName,
			DisplayName: br.DisplayName,
		}
		switch {
		case br.DeletedInBranch:
			ch.ChangeKind = "DELETED"
			ch.Summary = "Deletes business code rule on merge"
			if existsOnMain && br.BaseHash != "" && mainMatch.ContentHash() != br.BaseHash {
				ch.Conflict = true
				ch.ConflictReason = "code rule changed on main after branch deletion"
			}
		case !existsOnMain:
			ch.ChangeKind = "ADDED"
			ch.Summary = fmt.Sprintf("%d segments (%s)", len(br.Segments), br.ResetPolicy)
		default:
			ch.ChangeKind = "MODIFIED"
			ch.Summary = fmt.Sprintf("%d segments (%s)", len(br.Segments), br.ResetPolicy)
			curMainHash := mainMatch.ContentHash()
			if br.BaseHash != "" && curMainHash != br.BaseHash && curMainHash != br.ContentHash() {
				ch.Conflict = true
				ch.ConflictReason = "code rule changed on both main and branch"
			}
		}
		if ch.Conflict {
			mainHash := ""
			if existsOnMain {
				mainHash = mainMatch.ContentHash()
			}
			diff.Conflicts = append(diff.Conflicts, CrossAssetConflict{
				AssetKind: "CODE_RULE",
				Name:      br.APIName,
				Reason:    ch.ConflictReason,
				BaseHash:  br.BaseHash,
				MainHash:  mainHash,
			})
		}
		diff.CodeRules = append(diff.CodeRules, ch)
	}

	for ds := range dsSet {
		diff.LinkedIcebergDatasets = append(diff.LinkedIcebergDatasets, ds)
	}
	sort.Strings(diff.LinkedIcebergDatasets)
	return diff, nil
}

// validateBranchPipelines statically validates deleteWhen AST predicates on all non-deleted pipeline
// branch overlays prior to branch merge or proposal approval.
func (s *Service) validateBranchPipelines(ctx context.Context, ontology, branch string, _ *spec.CompiledOntology) error {
	if s == nil || s.store == nil || s.store.db == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	branchPipes, err := s.loadRawBranchPipelines(ctx, orgID, ontology, branch)
	if err != nil {
		return err
	}
	for i := range branchPipes {
		bp := branchPipes[i]
		if bp.DeletedInBranch {
			continue
		}
		if err := validatePipelineDeleteWhen(bp); err != nil {
			return err
		}
	}
	return nil
}

func validatePipelineDeleteWhen(bp pipeline.PipelineDefinition) error {
	for _, n := range bp.Nodes {
		if n.Kind != pipeline.NodeOutput && strings.TrimSpace(n.Config.DeleteWhen) == "" {
			continue
		}
		if err := pipeline.ValidateDeleteWhen(n.Config.DeleteWhen); err != nil {
			return apperr.BadRequest("INVALID_DELETE_WHEN", "pipeline %q node %q: %s", bp.APIName, n.ID, err.Error())
		}
	}
	return nil
}

// mergeCrossAssetOverlaysTx atomically applies branch overlays for pipelines, function runtimes,
// and business code rules into branch='main' inside the active PostgreSQL transaction.
func (s *Service) mergeCrossAssetOverlaysTx(ctx context.Context, tx pgx.Tx, ontology, branch, actor string) ([]string, error) {
	orgID := tenant.OrgFrom(ctx)
	var notifiedRuntimes []string

	// 1. Merge pipeline.definition branch overlays into main.
	branchPipes, err := s.loadRawBranchPipelinesTx(ctx, tx, orgID, ontology, branch)
	if err != nil {
		return nil, fmt.Errorf("load branch pipelines: %w", err)
	}
	for _, bp := range branchPipes {
		if bp.DeletedInBranch {
			if _, err := tx.Exec(ctx, `
DELETE FROM pipeline.definition WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND api_name = $3`,
				orgID, ontology, bp.APIName); err != nil {
				return nil, fmt.Errorf("delete main pipeline %q: %w", bp.APIName, err)
			}
			continue
		}
		if verr := validatePipelineDeleteWhen(bp); verr != nil {
			return nil, verr
		}
		nodesRaw, _ := json.Marshal(bp.Nodes)
		edgesRaw, _ := json.Marshal(bp.Edges)
		cursorsRaw, _ := json.Marshal(bp.SnapshotCursors)
		depsRaw, _ := json.Marshal(bp.DependsOnDatasets)
		triggersRaw, _ := json.Marshal(bp.Triggers)
		merged := bp // on main
		merged.Branch = MainBranch
		if err := tx.QueryRow(ctx, `
INSERT INTO pipeline.definition
  (id, org_id, ontology, branch, api_name, display_name, description, target_object_type,
   nodes, edges, schedule_cron, watermark_column, watermark_value, watermark_lookback, snapshot_cursors,
   depends_on_datasets, triggers_json, cascade_enabled, cooldown_seconds, status, deleted_in_branch, base_hash, created_by, updated_at)
VALUES ($1,$2,$3,'main',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,false,'',$20,now())
ON CONFLICT (org_id, ontology, branch, api_name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  target_object_type = EXCLUDED.target_object_type,
  nodes = EXCLUDED.nodes,
  edges = EXCLUDED.edges,
  schedule_cron = EXCLUDED.schedule_cron,
  watermark_column = EXCLUDED.watermark_column,
  watermark_lookback = EXCLUDED.watermark_lookback,
  depends_on_datasets = EXCLUDED.depends_on_datasets,
  triggers_json = EXCLUDED.triggers_json,
  cascade_enabled = EXCLUDED.cascade_enabled,
  cooldown_seconds = EXCLUDED.cooldown_seconds,
  status = EXCLUDED.status,
  deleted_in_branch = false,
  updated_at = now()
RETURNING id`,
			"pipe_"+uuid.NewString()[:16], orgID, ontology, bp.APIName, bp.DisplayName, bp.Description, bp.TargetObjectType,
			nodesRaw, edgesRaw, bp.ScheduleCron, bp.WatermarkColumn, bp.WatermarkValue, bp.WatermarkLookback, cursorsRaw,
			depsRaw, triggersRaw, bp.EffectiveCascadeEnabled(), bp.CooldownSeconds, bp.Status, actor).Scan(&merged.ID); err != nil {
			return nil, fmt.Errorf("merge pipeline %q: %w", bp.APIName, err)
		}
		if err := pipeline.SyncTriggerSubscriptions(ctx, tx, merged); err != nil {
			return nil, err
		}
	}

	// 2. Merge oms.function_runtime branch overlays into main.
	branchRts, err := s.loadRawBranchRuntimesTx(ctx, tx, orgID, ontology, branch)
	if err != nil {
		return nil, fmt.Errorf("load branch runtimes: %w", err)
	}
	for _, br := range branchRts {
		if br.DeletedInBranch {
			if _, err := tx.Exec(ctx, `
DELETE FROM oms.function_runtime WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND runtime_name = $3`,
				orgID, ontology, br.RuntimeName); err != nil {
				return nil, fmt.Errorf("delete main runtime %q: %w", br.RuntimeName, err)
			}
			// If the branch runtime overlay pins a hosted function release version, atomically promote it to ACTIVE.
			if br.TargetReleaseVersion != "" {
				var pkgID, prevActiveID, targetRelID string
				if err := tx.QueryRow(ctx, `
SELECT p.id, p.active_release_id, r.id
FROM oms.function_package p
JOIN oms.function_release r ON r.package_id = p.id AND r.org_id = p.org_id
WHERE p.org_id = $1 AND p.ontology = $2 AND p.runtime_name = $3
  AND r.version = $4 AND r.status IN ('READY', 'CANARY', 'STANDBY', 'ACTIVE')`,
					orgID, ontology, br.RuntimeName, br.TargetReleaseVersion).Scan(&pkgID, &prevActiveID, &targetRelID); err == nil && targetRelID != "" {
					if prevActiveID != "" && prevActiveID != targetRelID {
						_, _ = tx.Exec(ctx, `UPDATE oms.function_release SET status = 'STANDBY' WHERE org_id = $1 AND id = $2`, orgID, prevActiveID)
					}
					_, _ = tx.Exec(ctx, `UPDATE oms.function_release SET status = 'ACTIVE', activated_at = now() WHERE org_id = $1 AND id = $2`, orgID, targetRelID)
					_, _ = tx.Exec(ctx, `UPDATE oms.function_package SET active_release_id = $1, canary_release_id = '', canary_weight = 0, updated_by = $2, updated_at = now() WHERE org_id = $3 AND id = $4`,
						targetRelID, actor, orgID, pkgID)
				}
			}
			notifiedRuntimes = append(notifiedRuntimes, br.RuntimeName)
			continue
		}
		fnsRaw, _ := json.Marshal(br.DiscoveredFunctions)
		if _, err := tx.Exec(ctx, `
INSERT INTO oms.function_runtime (
  org_id, ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
  status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
  target_release_version, updated_by, updated_at
) VALUES ($1,$2,'main',$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,false,'',$12,$13,now())
ON CONFLICT (org_id, ontology, branch, runtime_name) DO UPDATE SET
  base_url = EXCLUDED.base_url,
  auth_token_ref = EXCLUDED.auth_token_ref,
  timeout_ms = EXCLUDED.timeout_ms,
  max_concurrency = EXCLUDED.max_concurrency,
  status = EXCLUDED.status,
  discovered_functions = EXCLUDED.discovered_functions,
  health_status = EXCLUDED.health_status,
  last_checked_at = EXCLUDED.last_checked_at,
  deleted_in_branch = false,
  target_release_version = EXCLUDED.target_release_version,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()`,
			orgID, ontology, br.RuntimeName, br.BaseURL, br.AuthTokenRef, br.TimeoutMs, br.MaxConcurrency,
			br.Status, string(fnsRaw), br.HealthStatus, br.LastCheckedAt, br.TargetReleaseVersion, actor); err != nil {
			return nil, fmt.Errorf("merge runtime %q: %w", br.RuntimeName, err)
		}
		// If the branch runtime overlay pins a hosted function release version, atomically promote it to ACTIVE.
		if br.TargetReleaseVersion != "" {
			var pkgID, prevActiveID, targetRelID string
			if err := tx.QueryRow(ctx, `
SELECT p.id, p.active_release_id, r.id
FROM oms.function_package p
JOIN oms.function_release r ON r.package_id = p.id AND r.org_id = p.org_id
WHERE p.org_id = $1 AND p.ontology = $2 AND p.runtime_name = $3
  AND r.version = $4 AND r.status IN ('READY', 'CANARY', 'STANDBY', 'ACTIVE')`,
				orgID, ontology, br.RuntimeName, br.TargetReleaseVersion).Scan(&pkgID, &prevActiveID, &targetRelID); err == nil && targetRelID != "" {
				if prevActiveID != "" && prevActiveID != targetRelID {
					_, _ = tx.Exec(ctx, `UPDATE oms.function_release SET status = 'STANDBY' WHERE org_id = $1 AND id = $2`, orgID, prevActiveID)
				}
				_, _ = tx.Exec(ctx, `UPDATE oms.function_release SET status = 'ACTIVE', activated_at = now() WHERE org_id = $1 AND id = $2`, orgID, targetRelID)
				_, _ = tx.Exec(ctx, `UPDATE oms.function_package SET active_release_id = $1, canary_release_id = '', canary_weight = 0, updated_by = $2, updated_at = now() WHERE org_id = $3 AND id = $4`,
					targetRelID, actor, orgID, pkgID)
			}
		}
		notifiedRuntimes = append(notifiedRuntimes, br.RuntimeName)
	}

	// 3. Merge oms.code_rule branch overlays into main.
	branchRules, err := s.loadRawBranchCodeRulesTx(ctx, tx, orgID, ontology, branch)
	if err != nil {
		return nil, fmt.Errorf("load branch code rules: %w", err)
	}
	for _, br := range branchRules {
		if br.DeletedInBranch {
			if _, err := tx.Exec(ctx, `
DELETE FROM oms.code_rule WHERE org_id = $1 AND ontology = $2 AND branch = 'main' AND api_name = $3`,
				orgID, ontology, br.APIName); err != nil {
				return nil, fmt.Errorf("delete main code rule %q: %w", br.APIName, err)
			}
			continue
		}
		i18nJSON, _ := json.Marshal(br.I18n)
		scopeJSON, _ := json.Marshal(br.ScopeFields)
		segJSON, _ := json.Marshal(br.Segments)
		if _, err := tx.Exec(ctx, `
INSERT INTO oms.code_rule (
  org_id, ontology, branch, api_name, display_name, description, i18n, reset_policy,
  timezone, scope_fields, segments, enabled, source, deleted_in_branch, base_hash, updated_by, updated_at
) VALUES ($1,$2,'main',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,false,'',$13,now())
ON CONFLICT (org_id, ontology, branch, api_name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  i18n = EXCLUDED.i18n,
  reset_policy = EXCLUDED.reset_policy,
  timezone = EXCLUDED.timezone,
  scope_fields = EXCLUDED.scope_fields,
  segments = EXCLUDED.segments,
  enabled = EXCLUDED.enabled,
  source = EXCLUDED.source,
  deleted_in_branch = false,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()`,
			orgID, ontology, br.APIName, br.DisplayName, br.Description, i18nJSON, string(br.ResetPolicy),
			br.Timezone, scopeJSON, segJSON, br.Enabled, br.Source, actor); err != nil {
			return nil, fmt.Errorf("merge code rule %q: %w", br.APIName, err)
		}
	}

	// 4. Transition open scenarios bound to this branch to BRANCH_MERGED so users
	// must explicitly upgrade them onto main (or discard them) before committing.
	if _, err := tx.Exec(ctx, `
UPDATE edits.scenario
SET status = 'BRANCH_MERGED', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND branch_name = $3 AND status IN ('OPEN', 'PENDING_APPROVAL')`,
		orgID, ontology, branch); err != nil {
		return nil, fmt.Errorf("mark branch scenarios merged: %w", err)
	}

	return notifiedRuntimes, nil
}

// PromoteProposalIceberg fast-forward merges linked Iceberg dataset branches into each dataset's default branch.
// Any failures are returned as explicit warnings so callers can retry safely without silent data loss.
func (s *Service) PromoteProposalIceberg(ctx context.Context, ontology, proposalID, actor string) ([]string, []string, error) {
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, nil, err
	}
	if prop == nil {
		return nil, nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	if prop.Status != ProposalMerged {
		return nil, nil, apperr.Conflict("PROPOSAL_NOT_MERGED", "proposal #%d must be MERGED before promoting Iceberg branches", prop.Number)
	}
	promoted, warnings := s.promoteIcebergDatasetsForBranch(ctx, ontology, prop.SourceBranch, prop.LinkedIcebergDatasets)
	if len(promoted) > 0 {
		s.recordStudioAudit(ctx, ontology, prop.SourceBranch, "PROPOSAL_MERGE", actor,
			fmt.Sprintf("Promoted %d Iceberg dataset branch(es) for proposal #%d", len(promoted), prop.Number),
			map[string]any{"proposalId": prop.ID, "promoted": promoted, "warnings": warnings})
	}
	return promoted, warnings, nil
}

func (s *Service) promoteIcebergDatasetsForBranch(ctx context.Context, ontology, branch string, datasets []string) ([]string, []string) {
	if len(datasets) == 0 {
		return nil, nil
	}
	if s.pipelines == nil || s.pipelines.Runner == nil || s.pipelines.Datasets == nil {
		return nil, []string{"pipeline-runner or dataset store not configured; Iceberg branch promotion skipped"}
	}
	promoted := []string{}
	warnings := []string{}
	for _, name := range datasets {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		rec, err := s.pipelines.Datasets.GetDataset(ctx, ontology, name)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("dataset %q lookup failed: %v", name, err))
			continue
		}
		targetBranch := rec.DefaultBranch
		if targetBranch == "" {
			targetBranch = MainBranch
		}
		res, err := s.pipelines.Runner.MergeBranch(ctx, pipeline.RunnerDatasetRequest{
			OrgID:        rec.OrgID,
			Ontology:     rec.Ontology,
			Namespace:    rec.CatalogNamespace,
			Dataset:      rec.TableName,
			FromBranch:   branch,
			TargetBranch: targetBranch,
		})
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("dataset %q fast-forward %s -> %s failed: %v", name, branch, targetBranch, err))
			continue
		}
		if res != nil && res.SnapshotID > 0 && targetBranch == rec.DefaultBranch {
			_ = s.pipelines.Datasets.UpdateDatasetSnapshot(ctx, ontology, rec.Name, int64(res.SnapshotID), "")
			pipeline.NoteBranchSnapshot(ctx, s.pipelines.Datasets, ontology, rec.Name, targetBranch, int64(res.SnapshotID))
		}
		promoted = append(promoted, name)
	}
	return promoted, warnings
}

// --- Raw overlay query helpers (supporting both store.db and active tx) ---

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (s *Service) loadRawBranchPipelines(ctx context.Context, orgID, ontology, branch string) ([]pipeline.PipelineDefinition, error) {
	return s.loadRawBranchPipelinesQ(ctx, s.store.db, orgID, ontology, branch)
}

func (s *Service) loadRawBranchPipelinesTx(ctx context.Context, tx pgx.Tx, orgID, ontology, branch string) ([]pipeline.PipelineDefinition, error) {
	return s.loadRawBranchPipelinesQ(ctx, tx, orgID, ontology, branch)
}

func (s *Service) loadRawBranchPipelinesQ(ctx context.Context, q queryer, orgID, ontology, branch string) ([]pipeline.PipelineDefinition, error) {
	rows, err := q.Query(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, target_object_type,
       nodes, edges, schedule_cron, watermark_column, watermark_value, watermark_lookback, snapshot_cursors,
       depends_on_datasets, triggers_json, cascade_enabled, cooldown_seconds, status,
       branch, deleted_in_branch, base_hash, created_by, created_at, updated_at
FROM pipeline.definition
WHERE org_id = $1 AND ontology = $2 AND branch = $3
ORDER BY api_name`, orgID, ontology, branch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []pipeline.PipelineDefinition{}
	for rows.Next() {
		var d pipeline.PipelineDefinition
		var nodesRaw, edgesRaw, cursorsRaw, depsRaw, triggersRaw []byte
		if err := rows.Scan(
			&d.ID, &d.OrgID, &d.Ontology, &d.APIName, &d.DisplayName, &d.Description, &d.TargetObjectType,
			&nodesRaw, &edgesRaw, &d.ScheduleCron, &d.WatermarkColumn, &d.WatermarkValue, &d.WatermarkLookback, &cursorsRaw,
			&depsRaw, &triggersRaw, &d.CascadeEnabled, &d.CooldownSeconds, &d.Status,
			&d.Branch, &d.DeletedInBranch, &d.BaseHash, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(nodesRaw, &d.Nodes)
		_ = json.Unmarshal(edgesRaw, &d.Edges)
		_ = json.Unmarshal(cursorsRaw, &d.SnapshotCursors)
		_ = json.Unmarshal(depsRaw, &d.DependsOnDatasets)
		if len(triggersRaw) > 0 {
			_ = json.Unmarshal(triggersRaw, &d.Triggers)
		}
		if d.Nodes == nil {
			d.Nodes = []pipeline.PipelineNode{}
		}
		if d.Edges == nil {
			d.Edges = []pipeline.PipelineEdge{}
		}
		if d.SnapshotCursors == nil {
			d.SnapshotCursors = map[string]int64{}
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Service) loadRawBranchRuntimes(ctx context.Context, orgID, ontology, branch string) ([]FunctionRuntimeRecord, error) {
	return s.loadRawBranchRuntimesQ(ctx, s.store.db, orgID, ontology, branch)
}

func (s *Service) loadRawBranchRuntimesTx(ctx context.Context, tx pgx.Tx, orgID, ontology, branch string) ([]FunctionRuntimeRecord, error) {
	return s.loadRawBranchRuntimesQ(ctx, tx, orgID, ontology, branch)
}

func (s *Service) loadRawBranchRuntimesQ(ctx context.Context, q queryer, orgID, ontology, branch string) ([]FunctionRuntimeRecord, error) {
	rows, err := q.Query(ctx, `
SELECT ontology, branch, runtime_name, base_url, auth_token_ref, timeout_ms, max_concurrency,
       status, discovered_functions, health_status, last_checked_at, deleted_in_branch, base_hash,
       target_release_version, updated_by, updated_at
FROM oms.function_runtime
WHERE org_id = $1 AND ontology = $2 AND branch = $3
ORDER BY runtime_name`, orgID, ontology, branch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FunctionRuntimeRecord{}
	for rows.Next() {
		var r FunctionRuntimeRecord
		var rawFns []byte
		if err := rows.Scan(
			&r.Ontology, &r.Branch, &r.RuntimeName, &r.BaseURL, &r.AuthTokenRef, &r.TimeoutMs, &r.MaxConcurrency,
			&r.Status, &rawFns, &r.HealthStatus, &r.LastCheckedAt, &r.DeletedInBranch, &r.BaseHash,
			&r.TargetReleaseVersion, &r.UpdatedBy, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(rawFns, &r.DiscoveredFunctions)
		if r.DiscoveredFunctions == nil {
			r.DiscoveredFunctions = []DiscoveredFunction{}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) loadRawBranchCodeRules(ctx context.Context, orgID, ontology, branch string) ([]idgen.Rule, error) {
	return s.loadRawBranchCodeRulesQ(ctx, s.store.db, orgID, ontology, branch)
}

func (s *Service) loadRawBranchCodeRulesTx(ctx context.Context, tx pgx.Tx, orgID, ontology, branch string) ([]idgen.Rule, error) {
	return s.loadRawBranchCodeRulesQ(ctx, tx, orgID, ontology, branch)
}

func (s *Service) loadRawBranchCodeRulesQ(ctx context.Context, q queryer, orgID, ontology, branch string) ([]idgen.Rule, error) {
	rows, err := q.Query(ctx, `
SELECT ontology, branch, api_name, display_name, description, i18n, reset_policy, timezone,
       scope_fields, segments, enabled, source, deleted_in_branch, base_hash, updated_by, updated_at
FROM oms.code_rule
WHERE org_id = $1 AND ontology = $2 AND branch = $3
ORDER BY api_name`, orgID, ontology, branch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []idgen.Rule{}
	for rows.Next() {
		var r idgen.Rule
		var i18nRaw, scopeRaw, segRaw []byte
		var policy string
		if err := rows.Scan(
			&r.Ontology, &r.Branch, &r.APIName, &r.DisplayName, &r.Description, &i18nRaw, &policy, &r.Timezone,
			&scopeRaw, &segRaw, &r.Enabled, &r.Source, &r.DeletedInBranch, &r.BaseHash, &r.UpdatedBy, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		r.ResetPolicy = idgen.ResetPolicy(policy)
		_ = json.Unmarshal(i18nRaw, &r.I18n)
		_ = json.Unmarshal(scopeRaw, &r.ScopeFields)
		_ = json.Unmarshal(segRaw, &r.Segments)
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- HTTP Handlers ---

func (h *Handler) globalDiffBranch(w http.ResponseWriter, r *http.Request) {
	diff, err := h.svc.ComputeGlobalBranchDiff(r.Context(), chi.URLParam(r, "ont"), branchParam(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, diff)
}

func (h *Handler) promoteProposalIceberg(w http.ResponseWriter, r *http.Request) {
	promoted, warnings, err := h.svc.PromoteProposalIceberg(
		r.Context(),
		chi.URLParam(r, "ont"),
		chi.URLParam(r, "proposalId"),
		principalFrom(r).ID,
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"promoted":        promoted,
		"partialWarnings": warnings,
	})
}
