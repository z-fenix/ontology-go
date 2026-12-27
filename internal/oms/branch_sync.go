package oms

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// BranchSyncResult reports the outcome of syncing main into a draft branch or resolving conflicts.
type BranchSyncResult struct {
	Ontology        string           `json:"ontology"`
	Branch          string           `json:"branch"`
	MainVersion     int64            `json:"mainVersion"`
	BaseVersion     int64            `json:"baseVersion"`
	HeadVersion     int64            `json:"headVersion"`
	AlreadyUpToDate bool             `json:"alreadyUpToDate,omitempty"`
	Conflicts       []MergeConflict  `json:"conflicts,omitempty"`
	ChangeSet       spec.ChangeSet   `json:"changeset,omitempty"`
	Diagnostics     spec.Diagnostics `json:"diagnostics,omitempty"`
}

// ResolveConflictsInput submits resolved branch YAML files pinned to the main version reconciled against.
type ResolveConflictsInput struct {
	ExpectedMainVersion int64        `json:"expectedMainVersion"`
	Files               []SourceFile `json:"files"`
}

// SyncBranchFromMain three-way-merges main's latest active files into a draft branch.
// When clean, it commits a new branch head version and advances base_version to main's active version.
// When conflicting, it returns Conflicts (HTTP 409) without modifying branch state.
func (s *Service) SyncBranchFromMain(ctx context.Context, ontology, branch, actor string) (*BranchSyncResult, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, apperr.NotFound("branch %q not found", branch)
	}
	if b.Status != "OPEN" {
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", branch, b.Status)
	}
	mainActive, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, err
	}
	if b.BaseVersion >= mainActive.Version {
		return &BranchSyncResult{
			Ontology:        ontology,
			Branch:          branch,
			MainVersion:     mainActive.Version,
			BaseVersion:     b.BaseVersion,
			HeadVersion:     b.HeadVersion,
			AlreadyUpToDate: true,
		}, nil
	}
	baseFiles, err := s.store.LoadFiles(ctx, ontology, MainBranch, b.BaseVersion)
	if err != nil {
		return nil, err
	}
	oursFiles, err := s.store.LoadFiles(ctx, ontology, MainBranch, mainActive.Version)
	if err != nil {
		return nil, err
	}
	theirFiles, err := s.store.LoadFiles(ctx, ontology, branch, b.HeadVersion)
	if err != nil {
		return nil, err
	}
	merged, conflicts := threeWayMergeFiles(baseFiles, oursFiles, theirFiles)
	if len(conflicts) > 0 {
		return &BranchSyncResult{
			Ontology:    ontology,
			Branch:      branch,
			MainVersion: mainActive.Version,
			BaseVersion: b.BaseVersion,
			HeadVersion: b.HeadVersion,
			Conflicts:   conflicts,
		}, nil
	}
	return s.commitSyncedBranchFiles(ctx, ontology, b, mainActive.Version, merged, actor, "BRANCH_SYNC",
		"Synced branch with main v"+strconv.FormatInt(mainActive.Version, 10))
}

// ResolveBranchConflicts validates and commits user-resolved files onto a draft branch,
// advancing its base_version to main's active version under optimistic version locking.
func (s *Service) ResolveBranchConflicts(ctx context.Context, ontology, branch string, in ResolveConflictsInput, actor string) (*BranchSyncResult, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, apperr.NotFound("branch %q not found", branch)
	}
	if b.Status != "OPEN" {
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", branch, b.Status)
	}
	if len(in.Files) == 0 {
		return nil, apperr.BadRequest("INVALID_FILES", "resolved files must be non-empty")
	}
	mainActive, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, err
	}
	if in.ExpectedMainVersion > 0 && in.ExpectedMainVersion != mainActive.Version {
		return nil, apperr.Conflict("MAIN_VERSION_CHANGED",
			"main advanced from v%d to v%d while resolving conflicts; re-sync required",
			in.ExpectedMainVersion, mainActive.Version).WithDetails(map[string]any{
			"expectedMainVersion": in.ExpectedMainVersion,
			"currentMainVersion":  mainActive.Version,
		})
	}
	return s.commitSyncedBranchFiles(ctx, ontology, b, mainActive.Version, in.Files, actor, "BRANCH_CONFLICT_RESOLVED",
		"Resolved merge conflicts against main v"+strconv.FormatInt(mainActive.Version, 10))
}

func (s *Service) commitSyncedBranchFiles(
	ctx context.Context,
	ontology string,
	b *Branch,
	mainVer int64,
	files []SourceFile,
	actor, auditAction, auditSummary string,
) (*BranchSyncResult, error) {
	ont, diags := s.compileFilesForOrg(ctx, files)
	if diags.HasErrors(false) {
		return &BranchSyncResult{
			Ontology:    ontology,
			Branch:      b.Name,
			MainVersion: mainVer,
			BaseVersion: b.BaseVersion,
			HeadVersion: b.HeadVersion,
			Diagnostics: diags,
		}, apperr.BadRequest("VALIDATION_FAILED", "reconciled branch failed validation").
			WithDetails(map[string]any{"diagnostics": diags})
	}
	if ontology != "" && ont.APIName != ontology {
		return nil, apperr.BadRequest("ONTOLOGY_MISMATCH",
			"request ontology %q does not match compiled apiName %q", ontology, ont.APIName)
	}
	headCompiled, err := s.branchCompiled(ctx, ontology, b.Name, b.HeadVersion)
	if err != nil {
		return nil, err
	}
	cs := spec.Diff(headCompiled, ont)
	prot, _ := s.store.GetBranchProtection(ctx, ontology)

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	version, err := s.store.NextBranchVersion(ctx, tx, ontology, b.Name)
	if err != nil {
		return nil, err
	}
	ont.Version = version
	if err := s.store.InsertBranchVersion(ctx, tx, &Version{
		Ontology:    ontology,
		Branch:      b.Name,
		Version:     version,
		Checksum:    ont.Checksum,
		Compiled:    ont,
		ChangeSet:   cs,
		PublishedBy: actor,
	}); err != nil {
		return nil, err
	}
	if err := s.store.SaveFiles(ctx, tx, ontology, b.Name, version, files); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	if _, err := tx.Exec(ctx, `
UPDATE oms.branch
SET base_version = $1, head_version = $2, updated_at = now()
WHERE org_id = $3 AND ontology = $4 AND name = $5`,
		mainVer, version, orgID, ontology, b.Name); err != nil {
		return nil, err
	}
	dismissStale := prot == nil || prot.DismissStaleApprovals
	if err := s.store.SyncActiveProposalOnBranchAdvance(ctx, tx, ontology, b.Name, version, mainVer, dismissStale); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.recordStudioAudit(ctx, ontology, b.Name, auditAction, actor, auditSummary, map[string]any{
		"mainVersion": mainVer,
		"headVersion": version,
		"fileCount":   len(files),
		"changes":     len(cs.Changes),
	})
	return &BranchSyncResult{
		Ontology:    ontology,
		Branch:      b.Name,
		MainVersion: mainVer,
		BaseVersion: mainVer,
		HeadVersion: version,
		ChangeSet:   cs,
		Diagnostics: diags,
	}, nil
}

// --- HTTP Handlers ---

func (h *Handler) syncBranchFromMain(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.SyncBranchFromMain(r.Context(), chi.URLParam(r, "ont"), branchParam(r), principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	status := http.StatusOK
	if len(res.Conflicts) > 0 {
		status = http.StatusConflict
	}
	httpx.WriteJSON(w, status, res)
}

func (h *Handler) resolveBranchConflicts(w http.ResponseWriter, r *http.Request) {
	var in ResolveConflictsInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.svc.ResolveBranchConflicts(r.Context(), chi.URLParam(r, "ont"), branchParam(r), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
