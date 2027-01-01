package oms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	ProposalDraft            = "DRAFT"
	ProposalInReview         = "IN_REVIEW"
	ProposalChangesRequested = "CHANGES_REQUESTED"
	ProposalApproved         = "APPROVED"
	ProposalMerged           = "MERGED"
	ProposalClosed           = "CLOSED"

	ReviewApprove        = "APPROVE"
	ReviewRequestChanges = "REQUEST_CHANGES"
	ReviewComment        = "COMMENT"

	AnchorGeneral = "GENERAL"
	AnchorFile    = "FILE"
	AnchorAsset   = "ASSET"

	CommentOpen     = "OPEN"
	CommentResolved = "RESOLVED"

	CheckPass = "PASS"
	CheckWarn = "WARN"
	CheckFail = "FAIL"
)

// ChangeProposal represents one row in oms.change_proposal.
type ChangeProposal struct {
	ID                     string     `json:"id"`
	OrgID                  string     `json:"orgId,omitempty"`
	Ontology               string     `json:"ontology"`
	Number                 int64      `json:"number"`
	Title                  string     `json:"title"`
	Description            string     `json:"description,omitempty"`
	SourceBranch           string     `json:"sourceBranch"`
	TargetBranch           string     `json:"targetBranch"`
	SourceHeadVersion      int64      `json:"sourceHeadVersion"`
	BaseMainVersion        int64      `json:"baseMainVersion"`
	Status                 string     `json:"status"`
	PromoteIcebergBranches bool       `json:"promoteIcebergBranches"`
	LinkedIcebergDatasets  []string   `json:"linkedIcebergDatasets"`
	AuthorID               string     `json:"authorId"`
	MergedBy               string     `json:"mergedBy,omitempty"`
	MergedVersion          *int64     `json:"mergedVersion,omitempty"`
	MergedAt               *time.Time `json:"mergedAt,omitempty"`
	BreakingAcknowledged   bool       `json:"breakingAcknowledged,omitempty"`
	Justification          string     `json:"justification,omitempty"`
	CreatedAt              time.Time  `json:"createdAt"`
	UpdatedAt              time.Time  `json:"updatedAt"`
}

// ProposalReview represents one immutable vote in oms.proposal_review.
type ProposalReview struct {
	ID                string    `json:"id"`
	ProposalID        string    `json:"proposalId"`
	BranchHeadVersion int64     `json:"branchHeadVersion"`
	ReviewerID        string    `json:"reviewerId"`
	Decision          string    `json:"decision"` // APPROVE | REQUEST_CHANGES | COMMENT
	Body              string    `json:"body,omitempty"`
	Dismissed         bool      `json:"dismissed"`
	DismissedBy       string    `json:"dismissedBy,omitempty"`
	DismissedReason   string    `json:"dismissedReason,omitempty"`
	Stale             bool      `json:"stale"`
	CreatedAt         time.Time `json:"createdAt"`
}

// ProposalComment represents one discussion comment anchored globally, on a file/line, or on a semantic asset.
type ProposalComment struct {
	ID              string     `json:"id"`
	ProposalID      string     `json:"proposalId"`
	ParentCommentID string     `json:"parentCommentId,omitempty"`
	AnchorKind      string     `json:"anchorKind"` // GENERAL | FILE | ASSET
	FilePath        string     `json:"filePath,omitempty"`
	LineNumber      int        `json:"lineNumber,omitempty"`
	AssetRef        string     `json:"assetRef,omitempty"`
	AuthorID        string     `json:"authorId"`
	Body            string     `json:"body"`
	Status          string     `json:"status"` // OPEN | RESOLVED
	ResolvedBy      string     `json:"resolvedBy,omitempty"`
	ResolvedAt      *time.Time `json:"resolvedAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
}

// ProposalCheck reports one automated pre-merge gate evaluation.
type ProposalCheck struct {
	Name    string         `json:"name"`   // compile_diagnostics | merge_conflicts | blast_radius | sdk_consumer_compatibility | aip_eval_regression | approvals
	Status  string         `json:"status"` // PASS | WARN | FAIL
	Summary string         `json:"summary"`
	Details map[string]any `json:"details,omitempty"`
}

// ProposalDetail is the enriched view returned by GET /proposals/{id}.
type ProposalDetail struct {
	Proposal            ChangeProposal     `json:"proposal"`
	Protection          BranchProtection   `json:"protection"`
	Checks              []ProposalCheck    `json:"checks"`
	CanMerge            bool               `json:"canMerge"`
	BlockingReasons     []string           `json:"blockingReasons"`
	ChangeSet           spec.ChangeSet     `json:"changeset"`
	GlobalDiff          *GlobalBranchDiff  `json:"globalDiff,omitempty"`
	Impact              *spec.ImpactReport `json:"impact,omitempty"`
	Conflicts           []MergeConflict    `json:"conflicts,omitempty"`
	Diagnostics         spec.Diagnostics   `json:"diagnostics,omitempty"`
	Reviews             []ProposalReview   `json:"reviews"`
	Comments            []ProposalComment  `json:"comments"`
	ApprovalsCount      int                `json:"approvalsCount"`
	RequiredApprovals   int                `json:"requiredApprovals"`
	StaleApprovalsCount int                `json:"staleApprovalsCount"`
	HasBreakingChanges  bool               `json:"hasBreakingChanges"`
}

// ProposalFilter restricts ListProposals queries.
type ProposalFilter struct {
	Status string
	Branch string
	Author string
	Limit  int
}

// CreateProposalInput is the body for POST /proposals.
type CreateProposalInput struct {
	Title                  string   `json:"title"`
	Description            string   `json:"description,omitempty"`
	SourceBranch           string   `json:"sourceBranch"`
	SubmitImmediately      bool     `json:"submitImmediately,omitempty"`
	PromoteIcebergBranches bool     `json:"promoteIcebergBranches,omitempty"`
	LinkedIcebergDatasets  []string `json:"linkedIcebergDatasets,omitempty"`
}

// ReviewProposalInput is the body for POST /proposals/{id}/reviews.
type ReviewProposalInput struct {
	Decision string `json:"decision"` // APPROVE | REQUEST_CHANGES | COMMENT
	Body     string `json:"body,omitempty"`
}

// AddCommentInput is the body for POST /proposals/{id}/comments.
type AddCommentInput struct {
	ParentCommentID string `json:"parentCommentId,omitempty"`
	AnchorKind      string `json:"anchorKind,omitempty"` // GENERAL | FILE | ASSET
	FilePath        string `json:"filePath,omitempty"`
	LineNumber      int    `json:"lineNumber,omitempty"`
	AssetRef        string `json:"assetRef,omitempty"`
	Body            string `json:"body"`
}

// MergeProposalInput is the body for POST /proposals/{id}/merge.
type MergeProposalInput struct {
	AcknowledgeBreaking       bool     `json:"acknowledgeBreaking,omitempty"`
	Justification             string   `json:"justification,omitempty"`
	AllowConstraintTightening bool     `json:"allowConstraintTightening,omitempty"`
	ConfirmDropAllEdits       []string `json:"confirmDropAllEdits,omitempty"`
}

// ProposalMergeOutcome is returned by POST /proposals/{id}/merge.
type ProposalMergeOutcome struct {
	Proposal        ChangeProposal `json:"proposal"`
	Publish         *PublishResult `json:"publish"`
	CheckpointID    string         `json:"checkpointId,omitempty"`
	PartialWarnings []string       `json:"partialWarnings,omitempty"`
}

func isProposalActive(status string) bool {
	return status == ProposalDraft || status == ProposalInReview || status == ProposalChangesRequested || status == ProposalApproved
}

// SyncActiveProposalOnBranchAdvance keeps an active proposal's head pointer in sync when a branch receives
// new commits and invalidates APPROVED state when dismissStaleApprovals is enabled.
func (s *Store) SyncActiveProposalOnBranchAdvance(
	ctx context.Context,
	tx DB,
	ontology, branch string,
	newHead, newBase int64,
	dismissStale bool,
) error {
	orgID := tenant.OrgFrom(ctx)
	if newBase > 0 {
		if dismissStale {
			_, err := tx.Exec(ctx, `
UPDATE oms.change_proposal
SET source_head_version = $1,
    base_main_version = $2,
    status = CASE WHEN status = 'APPROVED' THEN 'IN_REVIEW' ELSE status END,
    updated_at = now()
WHERE org_id = $3 AND ontology = $4 AND source_branch = $5
  AND status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED')`,
				newHead, newBase, orgID, ontology, branch)
			return err
		}
		_, err := tx.Exec(ctx, `
UPDATE oms.change_proposal
SET source_head_version = $1, base_main_version = $2, updated_at = now()
WHERE org_id = $3 AND ontology = $4 AND source_branch = $5
  AND status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED')`,
			newHead, newBase, orgID, ontology, branch)
		return err
	}
	if dismissStale {
		_, err := tx.Exec(ctx, `
UPDATE oms.change_proposal
SET source_head_version = $1,
    status = CASE WHEN status = 'APPROVED' THEN 'IN_REVIEW' ELSE status END,
    updated_at = now()
WHERE org_id = $2 AND ontology = $3 AND source_branch = $4
  AND status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED')`,
			newHead, orgID, ontology, branch)
		return err
	}
	_, err := tx.Exec(ctx, `
UPDATE oms.change_proposal
SET source_head_version = $1, updated_at = now()
WHERE org_id = $2 AND ontology = $3 AND source_branch = $4
  AND status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED')`,
		newHead, orgID, ontology, branch)
	return err
}

func (s *Store) GetProposal(ctx context.Context, ontology, proposalID string) (*ChangeProposal, error) {
	orgID := tenant.OrgFrom(ctx)
	var p ChangeProposal
	var linkedRaw []byte
	err := s.db.QueryRow(ctx, `
SELECT id, org_id, ontology, number, title, description, source_branch, target_branch,
       source_head_version, base_main_version, status, promote_iceberg_branches,
       linked_iceberg_datasets, author_id, merged_by, merged_version, merged_at,
       breaking_acknowledged, justification, created_at, updated_at
FROM oms.change_proposal
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, proposalID).Scan(
		&p.ID, &p.OrgID, &p.Ontology, &p.Number, &p.Title, &p.Description, &p.SourceBranch, &p.TargetBranch,
		&p.SourceHeadVersion, &p.BaseMainVersion, &p.Status, &p.PromoteIcebergBranches,
		&linkedRaw, &p.AuthorID, &p.MergedBy, &p.MergedVersion, &p.MergedAt,
		&p.BreakingAcknowledged, &p.Justification, &p.CreatedAt, &p.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(linkedRaw) > 0 {
		_ = json.Unmarshal(linkedRaw, &p.LinkedIcebergDatasets)
	}
	if p.LinkedIcebergDatasets == nil {
		p.LinkedIcebergDatasets = []string{}
	}
	return &p, nil
}

func (s *Store) ListProposals(ctx context.Context, ontology string, f ProposalFilter) ([]ChangeProposal, error) {
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(ctx, `
SELECT id, org_id, ontology, number, title, description, source_branch, target_branch,
       source_head_version, base_main_version, status, promote_iceberg_branches,
       linked_iceberg_datasets, author_id, merged_by, merged_version, merged_at,
       breaking_acknowledged, justification, created_at, updated_at
FROM oms.change_proposal
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR status = $3)
  AND ($4 = '' OR source_branch = $4)
  AND ($5 = '' OR author_id = $5)
ORDER BY number DESC
LIMIT $6`, orgID, ontology, strings.ToUpper(strings.TrimSpace(f.Status)), strings.TrimSpace(f.Branch), strings.TrimSpace(f.Author), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ChangeProposal, 0)
	for rows.Next() {
		var p ChangeProposal
		var linkedRaw []byte
		if err := rows.Scan(
			&p.ID, &p.OrgID, &p.Ontology, &p.Number, &p.Title, &p.Description, &p.SourceBranch, &p.TargetBranch,
			&p.SourceHeadVersion, &p.BaseMainVersion, &p.Status, &p.PromoteIcebergBranches,
			&linkedRaw, &p.AuthorID, &p.MergedBy, &p.MergedVersion, &p.MergedAt,
			&p.BreakingAcknowledged, &p.Justification, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if len(linkedRaw) > 0 {
			_ = json.Unmarshal(linkedRaw, &p.LinkedIcebergDatasets)
		}
		if p.LinkedIcebergDatasets == nil {
			p.LinkedIcebergDatasets = []string{}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ListProposalReviews(ctx context.Context, proposalID string, currentHead int64) ([]ProposalReview, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT id, proposal_id, branch_head_version, reviewer_id, decision, body,
       dismissed, dismissed_by, dismissed_reason, created_at
FROM oms.proposal_review
WHERE org_id = $1 AND proposal_id = $2
ORDER BY created_at ASC`, orgID, proposalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProposalReview, 0)
	for rows.Next() {
		var r ProposalReview
		if err := rows.Scan(&r.ID, &r.ProposalID, &r.BranchHeadVersion, &r.ReviewerID, &r.Decision, &r.Body,
			&r.Dismissed, &r.DismissedBy, &r.DismissedReason, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Stale = currentHead > 0 && r.BranchHeadVersion != currentHead
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListProposalComments(ctx context.Context, proposalID string) ([]ProposalComment, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT id, proposal_id, parent_comment_id, anchor_kind, file_path, line_number, asset_ref,
       author_id, body, status, resolved_by, resolved_at, created_at
FROM oms.proposal_comment
WHERE org_id = $1 AND proposal_id = $2
ORDER BY created_at ASC`, orgID, proposalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProposalComment, 0)
	for rows.Next() {
		var c ProposalComment
		if err := rows.Scan(&c.ID, &c.ProposalID, &c.ParentCommentID, &c.AnchorKind, &c.FilePath, &c.LineNumber,
			&c.AssetRef, &c.AuthorID, &c.Body, &c.Status, &c.ResolvedBy, &c.ResolvedAt, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateProposal opens a new change proposal against main for an active draft branch.
func (s *Service) CreateProposal(ctx context.Context, ontology string, in CreateProposalInput, actor string) (*ChangeProposal, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.SourceBranch = strings.TrimSpace(in.SourceBranch)
	if in.Title == "" {
		return nil, apperr.BadRequest("INVALID_PROPOSAL", "proposal title is required")
	}
	if in.SourceBranch == "" || in.SourceBranch == MainBranch {
		return nil, apperr.BadRequest("INVALID_PROPOSAL", "sourceBranch must be a non-main draft branch")
	}
	b, err := s.store.GetBranch(ctx, ontology, in.SourceBranch)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, apperr.NotFound("branch %q not found", in.SourceBranch)
	}
	if b.Status != "OPEN" {
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", b.Name, b.Status)
	}

	orgID := tenant.OrgFrom(ctx)
	status := ProposalDraft
	if in.SubmitImmediately {
		status = ProposalInReview
	}
	linked := in.LinkedIcebergDatasets
	if linked == nil {
		linked = []string{}
	}
	linkedJSON, _ := json.Marshal(linked)

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var existingID string
	err = tx.QueryRow(ctx, `
SELECT id FROM oms.change_proposal
WHERE org_id = $1 AND ontology = $2 AND source_branch = $3
  AND status IN ('DRAFT','IN_REVIEW','CHANGES_REQUESTED','APPROVED')
LIMIT 1`, orgID, ontology, in.SourceBranch).Scan(&existingID)
	if err == nil && existingID != "" {
		return nil, apperr.Conflict("PROPOSAL_ALREADY_EXISTS",
			"branch %q already has an open change proposal (%s)", in.SourceBranch, existingID).
			WithDetails(map[string]any{"proposalId": existingID})
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	var maxNum *int64
	if err := tx.QueryRow(ctx, `SELECT max(number) FROM oms.change_proposal WHERE org_id = $1 AND ontology = $2`,
		orgID, ontology).Scan(&maxNum); err != nil {
		return nil, err
	}
	nextNum := int64(1)
	if maxNum != nil {
		nextNum = *maxNum + 1
	}

	prop := &ChangeProposal{
		ID:                     "prop_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14],
		OrgID:                  orgID,
		Ontology:               ontology,
		Number:                 nextNum,
		Title:                  in.Title,
		Description:            strings.TrimSpace(in.Description),
		SourceBranch:           b.Name,
		TargetBranch:           MainBranch,
		SourceHeadVersion:      b.HeadVersion,
		BaseMainVersion:        b.BaseVersion,
		Status:                 status,
		PromoteIcebergBranches: in.PromoteIcebergBranches,
		LinkedIcebergDatasets:  linked,
		AuthorID:               actor,
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO oms.change_proposal (
  id, org_id, ontology, number, title, description, source_branch, target_branch,
  source_head_version, base_main_version, status, promote_iceberg_branches,
  linked_iceberg_datasets, author_id
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14)
RETURNING created_at, updated_at`,
		prop.ID, orgID, ontology, prop.Number, prop.Title, prop.Description, prop.SourceBranch, prop.TargetBranch,
		prop.SourceHeadVersion, prop.BaseMainVersion, prop.Status, prop.PromoteIcebergBranches,
		string(linkedJSON), prop.AuthorID,
	).Scan(&prop.CreatedAt, &prop.UpdatedAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.recordStudioAudit(ctx, ontology, b.Name, "PROPOSAL_CREATE", actor,
		fmt.Sprintf("Opened change proposal #%d: %s", prop.Number, prop.Title),
		map[string]any{"proposalId": prop.ID, "number": prop.Number, "status": prop.Status, "headVersion": b.HeadVersion})
	if in.SubmitImmediately {
		s.notifyProposalSubmitted(ctx, ontology, prop)
	}
	return prop, nil
}

// GetProposalDetail loads a proposal with live automated pre-merge checks, diff, impact, reviews, and comments.
func (s *Service) GetProposalDetail(ctx context.Context, ontology, proposalID string) (*ProposalDetail, error) {
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	prot, err := s.store.GetBranchProtection(ctx, ontology)
	if err != nil {
		return nil, err
	}
	b, err := s.store.GetBranch(ctx, ontology, prop.SourceBranch)
	if err != nil {
		return nil, err
	}
	currentHead := prop.SourceHeadVersion
	if b != nil && isProposalActive(prop.Status) {
		currentHead = b.HeadVersion
		prop.SourceHeadVersion = b.HeadVersion
		prop.BaseMainVersion = b.BaseVersion
	}

	reviews, err := s.store.ListProposalReviews(ctx, prop.ID, currentHead)
	if err != nil {
		return nil, err
	}
	comments, err := s.store.ListProposalComments(ctx, prop.ID)
	if err != nil {
		return nil, err
	}

	detail := &ProposalDetail{
		Proposal:        *prop,
		Protection:      *prot,
		Checks:          []ProposalCheck{},
		BlockingReasons: []string{},
		Reviews:         reviews,
		Comments:        comments,
	}

	// Compute live compilation, 3-way conflict, semantic diff, and Blast Radius when active (or last head for merged/closed).
	var branchOnt *spec.CompiledOntology
	var mainOnt *spec.CompiledOntology
	if mainActive, merr := s.store.GetActiveCompiled(ctx, ontology); merr == nil && mainActive != nil {
		mainOnt = mainActive
	}
	if b != nil {
		if bo, berr := s.branchCompiled(ctx, ontology, prop.SourceBranch, currentHead); berr == nil && bo != nil {
			branchOnt = bo
		}
	}

	// 1. Compile diagnostics check (YAML specs + branch pipeline DAG / deleteWhen AST validation)
	var compileDiags spec.Diagnostics
	if b != nil {
		if branchFiles, ferr := s.store.LoadFiles(ctx, ontology, prop.SourceBranch, currentHead); ferr == nil && len(branchFiles) > 0 {
			_, compileDiags = s.compileFilesForOrg(ctx, branchFiles)
		}
	}
	var pipeValidationErr error
	if b != nil {
		pipeValidationErr = s.validateBranchPipelines(ctx, ontology, prop.SourceBranch, branchOnt)
	}
	detail.Diagnostics = compileDiags
	if compileDiags.HasErrors(false) || pipeValidationErr != nil {
		errCnt, warnCnt := compileDiags.Count()
		summary := fmt.Sprintf("%d compiler error(s), %d warning(s)", errCnt, warnCnt)
		details := map[string]any{}
		if pipeValidationErr != nil {
			errCode := "INVALID_PIPELINE_DAG"
			var ae *apperr.Error
			if errors.As(pipeValidationErr, &ae) && ae.Code != "" {
				errCode = ae.Code
			}
			details["pipelineErrorCode"] = errCode
			details["pipelineError"] = pipeValidationErr.Error()
			if errCnt == 0 {
				summary = fmt.Sprintf("Branch pipeline validation failed (%s): %s", errCode, pipeValidationErr.Error())
			} else {
				summary = fmt.Sprintf("%d compiler error(s), %d warning(s); pipeline error (%s): %s", errCnt, warnCnt, errCode, pipeValidationErr.Error())
			}
		}
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "compile_diagnostics",
			Status:  CheckFail,
			Summary: summary,
			Details: details,
		})
		detail.BlockingReasons = append(detail.BlockingReasons, "compile_diagnostics_failed")
	} else {
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "compile_diagnostics",
			Status:  CheckPass,
			Summary: "YAML compilation and schema validation passed",
		})
	}

	// 2. Three-way merge conflict check against current main (YAML + cross-asset CoW overlays)
	var conflicts []MergeConflict
	var globalDiff *GlobalBranchDiff
	if b != nil && mainOnt != nil && isProposalActive(prop.Status) {
		baseFiles, _ := s.store.LoadFiles(ctx, ontology, MainBranch, b.BaseVersion)
		oursFiles, _ := s.store.LoadFiles(ctx, ontology, MainBranch, mainOnt.Version)
		theirFiles, _ := s.store.LoadFiles(ctx, ontology, prop.SourceBranch, currentHead)
		_, conflicts = threeWayMergeFiles(baseFiles, oursFiles, theirFiles)
		sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Path < conflicts[j].Path })
		if gd, gdErr := s.ComputeGlobalBranchDiff(ctx, ontology, prop.SourceBranch); gdErr == nil {
			globalDiff = gd
		}
	}
	detail.Conflicts = conflicts
	detail.GlobalDiff = globalDiff
	crossConflictCount := 0
	if globalDiff != nil {
		crossConflictCount = len(globalDiff.Conflicts)
	}
	if len(conflicts) > 0 || crossConflictCount > 0 {
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "merge_conflicts",
			Status:  CheckFail,
			Summary: fmt.Sprintf("%d file conflict(s) and %d cross-asset conflict(s) with main; reconcile before merge", len(conflicts), crossConflictCount),
			Details: map[string]any{"count": len(conflicts), "crossAssetCount": crossConflictCount},
		})
		detail.BlockingReasons = append(detail.BlockingReasons, "merge_conflicts_present")
	} else {
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "merge_conflicts",
			Status:  CheckPass,
			Summary: "Clean three-way merge with current main across YAML and branch assets",
		})
	}

	// 3. Semantic diff & Blast Radius check
	hasBreaking := false
	if mainOnt != nil && branchOnt != nil {
		cs := spec.Diff(mainOnt, branchOnt)
		detail.ChangeSet = cs
		imp := spec.AnalyzeImpact(mainOnt, branchOnt)
		detail.Impact = &imp
		hasBreaking = imp.RiskLevel == "CRITICAL" || imp.RiskLevel == "HIGH" || hasBreakingChange(cs)
	}
	if hasBreaking {
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "blast_radius",
			Status:  CheckWarn,
			Summary: "Breaking or high-risk schema changes detected; explicit breaking acknowledgement and justification required on merge",
			Details: map[string]any{"riskLevel": riskLevelOf(detail.Impact)},
		})
	} else {
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "blast_radius",
			Status:  CheckPass,
			Summary: "No breaking schema changes detected",
			Details: map[string]any{"riskLevel": riskLevelOf(detail.Impact)},
		})
	}

	// 4. OSDK consumer compatibility check across all registered tenant SDK applications
	sdkApps, _ := s.store.ListSDKApplications(ctx, ontology)
	sdkImpacts := evaluateSDKConsumerCompatibility(mainOnt, branchOnt, sdkApps)
	var renamedObjectTypes []map[string]string
	if mainOnt != nil && branchOnt != nil {
		for _, m := range branchOnt.Migrations {
			if m.Type == spec.MigRenameObjectType && m.From != "" && m.To != "" &&
				mainOnt.ObjectTypes[m.From] != nil && branchOnt.ObjectTypes[m.From] == nil && branchOnt.ObjectTypes[m.To] != nil {
				renamedObjectTypes = append(renamedObjectTypes, map[string]string{"from": m.From, "to": m.To})
			}
		}
	}
	if len(sdkImpacts) > 0 || len(renamedObjectTypes) > 0 {
		hasBreaking = true
		sdkStatus := CheckWarn
		if prot.RequireSDKCompat && len(sdkImpacts) > 0 {
			sdkStatus = CheckFail
		}
		summary := fmt.Sprintf("%d / %d registered OSDK application(s) impacted by breaking drift", len(sdkImpacts), len(sdkApps))
		if len(renamedObjectTypes) > 0 {
			summary = fmt.Sprintf("Breaking renameObjectType migration(s) detected (%d); %s", len(renamedObjectTypes), summary)
		}
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "sdk_consumer_compatibility",
			Status:  sdkStatus,
			Summary: summary,
			Details: map[string]any{
				"totalApps":          len(sdkApps),
				"impactedCount":      len(sdkImpacts),
				"impactedApps":       sdkImpacts,
				"renamedObjectTypes": renamedObjectTypes,
				"requireSdkCompat":   prot.RequireSDKCompat,
			},
		})
	} else {
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "sdk_consumer_compatibility",
			Status:  CheckPass,
			Summary: fmt.Sprintf("All %d registered OSDK application(s) remain compatible", len(sdkApps)),
			Details: map[string]any{
				"totalApps":          len(sdkApps),
				"impactedCount":      0,
				"impactedApps":       []SDKConsumerImpact{},
				"renamedObjectTypes": []map[string]string{},
				"requireSdkCompat":   prot.RequireSDKCompat,
			},
		})
	}
	detail.HasBreakingChanges = hasBreaking

	// 5. AIP EvalSuite regression gate (replay | live | off)
	evalCheck, evalBlockReason := s.evaluateAIPEvalRegressionGate(ctx, ontology, prop.SourceBranch, prot, mainOnt, branchOnt)
	detail.Checks = append(detail.Checks, evalCheck)
	if evalBlockReason != "" {
		detail.BlockingReasons = append(detail.BlockingReasons, evalBlockReason)
	}

	// 6. Cross-ontology downstream consumer compatibility gate (FD001/FD002)
	fedCheck, fedBlockReason := s.evaluateCrossOntologyConsumersGate(ctx, ontology, mainOnt, branchOnt)
	detail.Checks = append(detail.Checks, fedCheck)
	if fedBlockReason != "" {
		detail.BlockingReasons = append(detail.BlockingReasons, fedBlockReason)
	}

	// 7. Active runtime usage & sunset contract gate (active_usage_sunset)
	sunsetCheck := s.evaluateActiveUsageSunsetGate(ctx, ontology, prot, mainOnt, branchOnt, detail.ChangeSet)
	detail.Checks = append(detail.Checks, sunsetCheck)
	if sunsetCheck.Status == CheckWarn || sunsetCheck.Status == CheckFail {
		hasBreaking = true
		detail.HasBreakingChanges = true
	}

	// 8. Managed function declarative contract tests gate (function_contract_tests: OFF | WARN | BLOCK)
	fnTestCheck, fnTestBlockReason := s.evaluateFunctionContractTestsGate(ctx, ontology, prop.SourceBranch, prot, branchOnt)
	detail.Checks = append(detail.Checks, fnTestCheck)
	if fnTestBlockReason != "" {
		detail.BlockingReasons = append(detail.BlockingReasons, fnTestBlockReason)
	}

	// 9. Persisted tenant asset compatibility gate (persisted_asset_compatibility: OFF | WARN | BLOCK)
	assetCheck, assetBlockReason := s.evaluatePersistedAssetCompatibilityGate(ctx, ontology, prot, mainOnt, branchOnt)
	detail.Checks = append(detail.Checks, assetCheck)
	if assetBlockReason != "" {
		detail.BlockingReasons = append(detail.BlockingReasons, assetBlockReason)
	}

	// 10. Reviewer quorum & unresolved REQUEST_CHANGES check
	required := prot.MinApprovals
	if hasBreaking && prot.MinApprovalsForBreaking > required {
		required = prot.MinApprovalsForBreaking
	}
	if prot.Mode == ProtectionOptional && required == 0 {
		required = 0
	}
	detail.RequiredApprovals = required

	// Track each reviewer's latest non-dismissed vote (for current head if dismissStaleApprovals).
	latestDecision := map[string]string{}
	staleApprovers := map[string]bool{}
	for _, rv := range reviews {
		if rv.Dismissed || rv.Decision == ReviewComment {
			continue
		}
		if prot.DisallowSelfApproval && rv.ReviewerID == prop.AuthorID {
			continue
		}
		if prot.DismissStaleApprovals && rv.Stale {
			if rv.Decision == ReviewApprove {
				staleApprovers[rv.ReviewerID] = true
			}
			continue
		}
		latestDecision[rv.ReviewerID] = rv.Decision
	}
	approvals := 0
	changeReqCount := 0
	for _, dec := range latestDecision {
		switch dec {
		case ReviewApprove:
			approvals++
		case ReviewRequestChanges:
			changeReqCount++
		}
	}
	detail.ApprovalsCount = approvals
	detail.StaleApprovalsCount = len(staleApprovers)

	switch {
	case changeReqCount > 0:
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "approvals",
			Status:  CheckFail,
			Summary: fmt.Sprintf("%d unresolved change request(s) blocking merge", changeReqCount),
			Details: map[string]any{"approvals": approvals, "required": required, "changeRequests": changeReqCount, "stale": len(staleApprovers)},
		})
		detail.BlockingReasons = append(detail.BlockingReasons, "changes_requested")
	case approvals < required:
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "approvals",
			Status:  CheckFail,
			Summary: fmt.Sprintf("%d / %d required approval(s) collected", approvals, required),
			Details: map[string]any{"approvals": approvals, "required": required, "stale": len(staleApprovers)},
		})
		detail.BlockingReasons = append(detail.BlockingReasons, "approvals_required")
	default:
		detail.Checks = append(detail.Checks, ProposalCheck{
			Name:    "approvals",
			Status:  CheckPass,
			Summary: fmt.Sprintf("%d / %d required approval(s) satisfied", approvals, required),
			Details: map[string]any{"approvals": approvals, "required": required, "stale": len(staleApprovers)},
		})
	}

	if prop.Status == ProposalDraft {
		detail.BlockingReasons = append(detail.BlockingReasons, "proposal_in_draft")
	}
	if !isProposalActive(prop.Status) {
		detail.BlockingReasons = append(detail.BlockingReasons, "proposal_not_active")
	}
	if b == nil || b.Status != "OPEN" {
		detail.BlockingReasons = append(detail.BlockingReasons, "branch_not_open")
	}
	detail.CanMerge = len(detail.BlockingReasons) == 0
	return detail, nil
}

func hasBreakingChange(cs spec.ChangeSet) bool {
	for _, c := range cs.Changes {
		if c.Breaking {
			return true
		}
	}
	return false
}

func riskLevelOf(imp *spec.ImpactReport) string {
	if imp == nil || imp.RiskLevel == "" {
		return "LOW"
	}
	return imp.RiskLevel
}

// SubmitProposal transitions a DRAFT or CHANGES_REQUESTED proposal into IN_REVIEW.
func (s *Service) SubmitProposal(ctx context.Context, ontology, proposalID, actor string) (*ProposalDetail, error) {
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	if !isProposalActive(prop.Status) {
		return nil, apperr.Conflict("PROPOSAL_NOT_OPEN", "proposal #%d is %s", prop.Number, prop.Status)
	}
	b, err := s.store.GetBranch(ctx, ontology, prop.SourceBranch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, prop.SourceBranch)
	}
	if b.Status != "OPEN" {
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", b.Name, b.Status)
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE oms.change_proposal
SET status = 'IN_REVIEW', source_head_version = $1, base_main_version = $2, updated_at = now()
WHERE org_id = $3 AND ontology = $4 AND id = $5`,
		b.HeadVersion, b.BaseVersion, orgID, ontology, prop.ID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.recordStudioAudit(ctx, ontology, prop.SourceBranch, "PROPOSAL_SUBMIT", actor,
		fmt.Sprintf("Submitted proposal #%d for review at branch v%d", prop.Number, b.HeadVersion),
		map[string]any{"proposalId": prop.ID, "number": prop.Number, "headVersion": b.HeadVersion})
	prop.SourceHeadVersion = b.HeadVersion
	s.notifyProposalSubmitted(ctx, ontology, prop)
	return s.GetProposalDetail(ctx, ontology, prop.ID)
}

// ReviewProposal records a reviewer's vote (APPROVE / REQUEST_CHANGES / COMMENT) and refreshes status.
func (s *Service) ReviewProposal(ctx context.Context, ontology, proposalID string, in ReviewProposalInput, actor string) (*ProposalDetail, error) {
	dec := strings.ToUpper(strings.TrimSpace(in.Decision))
	if dec != ReviewApprove && dec != ReviewRequestChanges && dec != ReviewComment {
		return nil, apperr.BadRequest("INVALID_DECISION", "decision must be APPROVE, REQUEST_CHANGES, or COMMENT")
	}
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	if !isProposalActive(prop.Status) {
		return nil, apperr.Conflict("PROPOSAL_NOT_OPEN", "proposal #%d is %s", prop.Number, prop.Status)
	}
	prot, err := s.store.GetBranchProtection(ctx, ontology)
	if err != nil {
		return nil, err
	}
	if dec != ReviewComment && prot.DisallowSelfApproval && actor == prop.AuthorID {
		return nil, apperr.New(http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN",
			"proposal author %q cannot approve or request changes on their own proposal", actor)
	}
	if dec == ReviewRequestChanges && strings.TrimSpace(in.Body) == "" {
		return nil, apperr.BadRequest("REVIEW_COMMENT_REQUIRED", "REQUEST_CHANGES requires a non-empty review comment")
	}
	b, err := s.store.GetBranch(ctx, ontology, prop.SourceBranch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, prop.SourceBranch)
	}
	orgID := tenant.OrgFrom(ctx)
	revID := "prev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14]

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO oms.proposal_review (id, org_id, proposal_id, branch_head_version, reviewer_id, decision, body)
VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		revID, orgID, prop.ID, b.HeadVersion, actor, dec, strings.TrimSpace(in.Body)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	detail, err := s.GetProposalDetail(ctx, ontology, prop.ID)
	if err != nil {
		return nil, err
	}
	nextStatus := deriveProposalStatus(prop.Status, detail)
	if nextStatus != prop.Status {
		_ = s.updateProposalStatus(ctx, ontology, prop.ID, nextStatus)
		detail.Proposal.Status = nextStatus
		detail, err = s.GetProposalDetail(ctx, ontology, prop.ID)
		if err != nil {
			return nil, err
		}
	}
	s.recordStudioAudit(ctx, ontology, prop.SourceBranch, "PROPOSAL_REVIEW", actor,
		fmt.Sprintf("Reviewed proposal #%d with %s", prop.Number, dec),
		map[string]any{"proposalId": prop.ID, "reviewId": revID, "decision": dec, "headVersion": b.HeadVersion, "status": detail.Proposal.Status})
	s.notifyProposalReviewed(ctx, ontology, prop, revID, dec, actor)
	return detail, nil
}

// DismissProposalReview dismisses a prior review with a mandatory audit reason and recomputes status.
func (s *Service) DismissProposalReview(ctx context.Context, ontology, proposalID, reviewID, reason, actor string) (*ProposalDetail, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, apperr.BadRequest("DISMISS_REASON_REQUIRED", "dismissing a review requires a non-empty reason")
	}
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	if !isProposalActive(prop.Status) {
		return nil, apperr.Conflict("PROPOSAL_NOT_OPEN", "proposal #%d is %s", prop.Number, prop.Status)
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, `
UPDATE oms.proposal_review
SET dismissed = true, dismissed_by = $1, dismissed_reason = $2
WHERE org_id = $3 AND proposal_id = $4 AND id = $5 AND dismissed = false`,
		actor, reason, orgID, prop.ID, reviewID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, apperr.NotFound("active review %q not found on proposal %q", reviewID, proposalID)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	detail, err := s.GetProposalDetail(ctx, ontology, prop.ID)
	if err != nil {
		return nil, err
	}
	nextStatus := deriveProposalStatus(prop.Status, detail)
	if nextStatus != prop.Status {
		_ = s.updateProposalStatus(ctx, ontology, prop.ID, nextStatus)
		detail, err = s.GetProposalDetail(ctx, ontology, prop.ID)
		if err != nil {
			return nil, err
		}
	}
	s.recordStudioAudit(ctx, ontology, prop.SourceBranch, "PROPOSAL_REVIEW_DISMISS", actor,
		fmt.Sprintf("Dismissed review %s on proposal #%d", reviewID, prop.Number),
		map[string]any{"proposalId": prop.ID, "reviewId": reviewID, "reason": reason})
	return detail, nil
}

func deriveProposalStatus(current string, detail *ProposalDetail) string {
	if !isProposalActive(current) {
		return current
	}
	for _, r := range detail.BlockingReasons {
		if r == "changes_requested" {
			return ProposalChangesRequested
		}
	}
	if detail.ApprovalsCount >= detail.RequiredApprovals && current != ProposalDraft {
		return ProposalApproved
	}
	if current == ProposalDraft {
		return ProposalDraft
	}
	return ProposalInReview
}

func (s *Service) updateProposalStatus(ctx context.Context, ontology, proposalID, status string) error {
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE oms.change_proposal SET status = $1, updated_at = now()
WHERE org_id = $2 AND ontology = $3 AND id = $4`, status, orgID, ontology, proposalID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AddProposalComment appends a global, file/line, or semantic-asset anchored comment thread entry.
func (s *Service) AddProposalComment(ctx context.Context, ontology, proposalID string, in AddCommentInput, actor string) (*ProposalComment, error) {
	in.Body = strings.TrimSpace(in.Body)
	if in.Body == "" {
		return nil, apperr.BadRequest("INVALID_COMMENT", "comment body is required")
	}
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	kind := strings.ToUpper(strings.TrimSpace(in.AnchorKind))
	if kind == "" {
		switch {
		case strings.TrimSpace(in.FilePath) != "":
			kind = AnchorFile
		case strings.TrimSpace(in.AssetRef) != "":
			kind = AnchorAsset
		default:
			kind = AnchorGeneral
		}
	}
	if kind != AnchorGeneral && kind != AnchorFile && kind != AnchorAsset {
		return nil, apperr.BadRequest("INVALID_ANCHOR_KIND", "anchorKind must be GENERAL, FILE, or ASSET")
	}
	orgID := tenant.OrgFrom(ctx)
	c := &ProposalComment{
		ID:              "pcmt_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14],
		ProposalID:      prop.ID,
		ParentCommentID: strings.TrimSpace(in.ParentCommentID),
		AnchorKind:      kind,
		FilePath:        strings.TrimSpace(in.FilePath),
		LineNumber:      in.LineNumber,
		AssetRef:        strings.TrimSpace(in.AssetRef),
		AuthorID:        actor,
		Body:            in.Body,
		Status:          CommentOpen,
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO oms.proposal_comment (
  id, org_id, proposal_id, parent_comment_id, anchor_kind, file_path, line_number, asset_ref, author_id, body, status
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'OPEN')
RETURNING created_at`,
		c.ID, orgID, c.ProposalID, c.ParentCommentID, c.AnchorKind, c.FilePath, c.LineNumber, c.AssetRef, c.AuthorID, c.Body,
	).Scan(&c.CreatedAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// ResolveProposalComment marks an open proposal discussion thread resolved.
func (s *Service) ResolveProposalComment(ctx context.Context, ontology, proposalID, commentID, actor string) (*ProposalComment, error) {
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var c ProposalComment
	err = tx.QueryRow(ctx, `
UPDATE oms.proposal_comment
SET status = 'RESOLVED', resolved_by = $1, resolved_at = now()
WHERE org_id = $2 AND proposal_id = $3 AND id = $4
RETURNING id, proposal_id, parent_comment_id, anchor_kind, file_path, line_number, asset_ref,
          author_id, body, status, resolved_by, resolved_at, created_at`,
		actor, orgID, prop.ID, commentID,
	).Scan(&c.ID, &c.ProposalID, &c.ParentCommentID, &c.AnchorKind, &c.FilePath, &c.LineNumber,
		&c.AssetRef, &c.AuthorID, &c.Body, &c.Status, &c.ResolvedBy, &c.ResolvedAt, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("comment %q not found on proposal %q", commentID, proposalID)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &c, nil
}

// CloseProposal closes an unmerged change proposal without touching main.
func (s *Service) CloseProposal(ctx context.Context, ontology, proposalID, actor string) (*ChangeProposal, error) {
	prop, err := s.store.GetProposal(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	if prop == nil {
		return nil, apperr.NotFound("change proposal %q not found", proposalID)
	}
	if !isProposalActive(prop.Status) {
		return nil, apperr.Conflict("PROPOSAL_NOT_OPEN", "proposal #%d is %s", prop.Number, prop.Status)
	}
	if err := s.updateProposalStatus(ctx, ontology, prop.ID, ProposalClosed); err != nil {
		return nil, err
	}
	prop.Status = ProposalClosed
	s.recordStudioAudit(ctx, ontology, prop.SourceBranch, "PROPOSAL_CLOSE", actor,
		fmt.Sprintf("Closed change proposal #%d without merging", prop.Number),
		map[string]any{"proposalId": prop.ID, "number": prop.Number})
	return prop, nil
}

// MergeProposal validates all automated pre-merge gates, enforces breaking-change justification,
// publishes the merged ontology into main, marks branch/proposal/scenarios updated, and writes
// a tamper-evident checkpoint hash chain entry for high-risk or justified merges.
func (s *Service) MergeProposal(
	ctx context.Context,
	ontology, proposalID string,
	in MergeProposalInput,
	principal auth.Principal,
) (*ProposalMergeOutcome, error) {
	detail, err := s.GetProposalDetail(ctx, ontology, proposalID)
	if err != nil {
		return nil, err
	}
	prop := detail.Proposal
	if !isProposalActive(prop.Status) {
		return nil, apperr.Conflict("PROPOSAL_NOT_OPEN", "proposal #%d is %s", prop.Number, prop.Status)
	}
	if prop.Status == ProposalDraft {
		return nil, apperr.Conflict("PROPOSAL_IN_DRAFT", "submit proposal #%d for review before merging", prop.Number)
	}
	if detail.Diagnostics.HasErrors(false) {
		return nil, apperr.BadRequest("VALIDATION_FAILED", "proposal branch has compiler errors").
			WithDetails(map[string]any{"diagnostics": detail.Diagnostics})
	}
	if len(detail.Conflicts) > 0 || (detail.GlobalDiff != nil && len(detail.GlobalDiff.Conflicts) > 0) {
		var crossConflicts []CrossAssetConflict
		if detail.GlobalDiff != nil {
			crossConflicts = detail.GlobalDiff.Conflicts
		}
		return nil, apperr.Conflict("MERGE_CONFLICT", "proposal has %d file and %d cross-asset conflict(s) with main",
			len(detail.Conflicts), len(crossConflicts)).
			WithDetails(map[string]any{"conflicts": detail.Conflicts, "crossAssetConflicts": crossConflicts})
	}
	for _, r := range detail.BlockingReasons {
		switch r {
		case "aip_eval_provider_not_configured":
			return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED",
				"proposal #%d cannot merge: branch protection requires live AIP evaluation gate, but no live LLM provider is configured", prop.Number)
		case "aip_eval_unavailable":
			return nil, apperr.New(http.StatusServiceUnavailable, "AGENT_EVAL_UNAVAILABLE",
				"proposal #%d cannot merge: AIP evaluation service is unavailable", prop.Number)
		case "aip_eval_regression_failed":
			return nil, apperr.Conflict("AIP_EVAL_REGRESSION_FAILED",
				"proposal #%d failed AIP evaluation regression gate", prop.Number)
		case "cross_ontology_consumers_broken":
			return nil, apperr.Conflict("CROSS_ONTOLOGY_CONSUMERS_BROKEN",
				"proposal #%d breaks exported contracts referenced by downstream ontologies", prop.Number)
		case "changes_requested":
			return nil, apperr.Conflict("CHANGES_REQUESTED", "unresolved change requests block merge of proposal #%d", prop.Number)
		case "approvals_required":
			return nil, apperr.Conflict("APPROVALS_REQUIRED",
				"proposal #%d needs %d non-stale approval(s), currently has %d",
				prop.Number, detail.RequiredApprovals, detail.ApprovalsCount).
				WithDetails(map[string]any{
					"approvalsCount":    detail.ApprovalsCount,
					"requiredApprovals": detail.RequiredApprovals,
					"staleApprovals":    detail.StaleApprovalsCount,
				})
		case "branch_not_open":
			return nil, apperr.Conflict("BRANCH_NOT_OPEN", "source branch %q is not OPEN", prop.SourceBranch)
		}
	}

	hasRenameObjectType := false
	for _, ch := range detail.ChangeSet.Changes {
		if ch.Kind == spec.RenameObjectType {
			hasRenameObjectType = true
			break
		}
	}
	justification := strings.TrimSpace(in.Justification)
	if (detail.HasBreakingChanges && (detail.Protection.RequireBreakingAck || detail.Protection.RequireSDKCompat || detail.Protection.RequireCleanSunset)) || hasRenameObjectType {
		if !in.AcknowledgeBreaking || len(justification) < 8 {
			ackDetails := map[string]any{
				"riskLevel":           riskLevelOf(detail.Impact),
				"hasBreakingChanges":  true,
				"hasRenameObjectType": hasRenameObjectType,
				"minJustification":    8,
			}
			for _, ck := range detail.Checks {
				if ck.Name == "sdk_consumer_compatibility" && ck.Details != nil {
					if impacted, ok := ck.Details["impactedApps"]; ok {
						ackDetails["impactedSdkApps"] = impacted
					}
					if renames, ok := ck.Details["renamedObjectTypes"]; ok {
						ackDetails["renamedObjectTypes"] = renames
					}
				}
				if ck.Name == "active_usage_sunset" && ck.Details != nil {
					if violations, ok := ck.Details["violations"]; ok {
						ackDetails["activeUsageSunsetViolations"] = violations
					}
				}
			}
			return nil, apperr.New(http.StatusPreconditionRequired, "BREAKING_CHANGE_ACK_REQUIRED",
				"proposal #%d introduces breaking or high-risk changes; acknowledgeBreaking=true and justification (min 8 chars) are required",
				prop.Number).WithDetails(ackDetails)
		}
	}

	b, err := s.store.GetBranch(ctx, ontology, prop.SourceBranch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, prop.SourceBranch)
	}
	mainActive, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, err
	}
	baseFiles, err := s.store.LoadFiles(ctx, ontology, MainBranch, b.BaseVersion)
	if err != nil {
		return nil, err
	}
	oursFiles, err := s.store.LoadFiles(ctx, ontology, MainBranch, mainActive.Version)
	if err != nil {
		return nil, err
	}
	theirFiles, err := s.store.LoadFiles(ctx, ontology, b.Name, b.HeadVersion)
	if err != nil {
		return nil, err
	}
	mergedFiles, conflicts := threeWayMergeFiles(baseFiles, oursFiles, theirFiles)
	if len(conflicts) > 0 {
		return nil, apperr.Conflict("MERGE_CONFLICT", "proposal has %d conflicting file(s) with main", len(conflicts)).
			WithDetails(map[string]any{"conflicts": conflicts})
	}

	pubRes, err := s.Publish(ctx, PublishInput{
		Ontology:            ontology,
		Files:               mergedFiles,
		Actor:               principal.ID,
		GitCommit:           fmt.Sprintf("proposal:#%d:%s", prop.Number, prop.SourceBranch),
		AllowTighten:        in.AllowConstraintTightening,
		ConfirmDropAllEdits: in.ConfirmDropAllEdits,
	})
	if err != nil {
		return nil, err
	}

	orgID := tenant.OrgFrom(ctx)
	var checkpointID string
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if err := s.store.MarkBranchMerged(ctx, tx, ontology, b.Name, pubRes.Version); err != nil {
		return nil, err
	}
	notifiedRuntimes, err := s.mergeCrossAssetOverlaysTx(ctx, tx, ontology, b.Name, principal.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `
UPDATE oms.change_proposal
SET status = 'MERGED',
    source_head_version = $1,
    merged_by = $2,
    merged_version = $3,
    merged_at = $4,
    breaking_acknowledged = $5,
    justification = $6,
    updated_at = now()
WHERE org_id = $7 AND ontology = $8 AND id = $9`,
		b.HeadVersion, principal.ID, pubRes.Version, now,
		in.AcknowledgeBreaking, justification, orgID, ontology, prop.ID); err != nil {
		return nil, err
	}
	// Mark any open branch-scoped Scenarios as BRANCH_MERGED so they require explicit upgrade before commit.
	_, _ = tx.Exec(ctx, `
UPDATE edits.scenario
SET status = 'BRANCH_MERGED', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND branch_name = $3 AND status IN ('OPEN','PENDING_APPROVAL')`,
		orgID, ontology, b.Name)

	// Record tamper-evident checkpoint hash chain entry for breaking or justified merges.
	if detail.HasBreakingChanges || justification != "" {
		ckJust := justification
		if ckJust == "" {
			ckJust = fmt.Sprintf("Merged ontology proposal #%d (%s)", prop.Number, prop.Title)
		}
		approverIDs := make([]string, 0, detail.ApprovalsCount)
		for _, rv := range detail.Reviews {
			if !rv.Dismissed && !rv.Stale && rv.Decision == ReviewApprove {
				approverIDs = append(approverIDs, rv.ReviewerID)
			}
		}
		cid, cerr := audit.AppendCheckpointEventTx(ctx, tx, audit.CheckpointEventInput{
			OrgID:         orgID,
			ScopeKind:     "ONTOLOGY_PROPOSAL_MERGE",
			Actor:         principal.ID,
			ActorRoles:    principal.Groups,
			ResourceType:  "ontology_proposal",
			ResourceID:    prop.ID,
			ActionName:    "MERGE_PROPOSAL",
			Justification: ckJust,
			Outcome:       "ALLOWED",
			Metadata: map[string]any{
				"ontology":           ontology,
				"proposalNumber":     prop.Number,
				"sourceBranch":       prop.SourceBranch,
				"mergedVersion":      pubRes.Version,
				"hasBreakingChanges": detail.HasBreakingChanges,
				"riskLevel":          riskLevelOf(detail.Impact),
				"approvers":          approverIDs,
			},
		})
		if cerr != nil {
			return nil, fmt.Errorf("record merge checkpoint event: %w", cerr)
		}
		checkpointID = cid
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	for _, rtName := range notifiedRuntimes {
		_, _ = s.store.db.Exec(ctx, `SELECT pg_notify($1, $2)`, RuntimeChannel, ontology+":"+rtName)
	}

	var partialWarnings []string
	if prop.PromoteIcebergBranches {
		dsNames := append([]string(nil), prop.LinkedIcebergDatasets...)
		if detail.GlobalDiff != nil {
			seen := map[string]bool{}
			for _, d := range dsNames {
				seen[d] = true
			}
			for _, d := range detail.GlobalDiff.LinkedIcebergDatasets {
				if !seen[d] {
					seen[d] = true
					dsNames = append(dsNames, d)
				}
			}
		}
		_, partialWarnings = s.promoteIcebergDatasetsForBranch(ctx, ontology, prop.SourceBranch, dsNames)
	}

	prop.Status = ProposalMerged
	prop.MergedBy = principal.ID
	prop.MergedVersion = &pubRes.Version
	prop.MergedAt = &now
	prop.BreakingAcknowledged = in.AcknowledgeBreaking
	prop.Justification = justification

	s.recordStudioAudit(ctx, ontology, prop.SourceBranch, "PROPOSAL_MERGE", principal.ID,
		fmt.Sprintf("Merged proposal #%d into main v%d", prop.Number, pubRes.Version),
		map[string]any{
			"proposalId":         prop.ID,
			"number":             prop.Number,
			"mergedVersion":      pubRes.Version,
			"hasBreakingChanges": detail.HasBreakingChanges,
			"checkpointId":       checkpointID,
			"partialWarnings":    partialWarnings,
		})
	s.notifyProposalMerged(ctx, ontology, &prop, pubRes.Version, principal.ID)

	return &ProposalMergeOutcome{
		Proposal:        prop,
		Publish:         pubRes,
		CheckpointID:    checkpointID,
		PartialWarnings: partialWarnings,
	}, nil
}

func (s *Service) notifyProposalSubmitted(ctx context.Context, ontology string, prop *ChangeProposal) {
	if s.notifySvc == nil || prop == nil {
		return
	}
	groups := []string{"approvers", "sys_admin", "platform_admin"}
	if prot, err := s.store.GetBranchProtection(ctx, ontology); err == nil && prot != nil && len(prot.ReviewerGroups) > 0 {
		groups = prot.ReviewerGroups
	}
	if _, err := s.notifySvc.Emit(ctx, notify.Event{
		Ontology:        ontology,
		Category:        notify.CategoryProposalReview,
		Severity:        notify.SeverityWarning,
		Title:           fmt.Sprintf("变更提案 #%d 待评审：%s", prop.Number, prop.Title),
		Body:            fmt.Sprintf("%s 提交了分支 %s -> %s 的本体变更提案，请完成评审。", prop.AuthorID, prop.SourceBranch, prop.TargetBranch),
		DeepLink:        fmt.Sprintf("?page=ontology&ontology=%s&tab=proposals&proposal=%s", ontology, prop.ID),
		ResourceKind:    "ChangeProposal",
		ResourceID:      prop.ID,
		RequesterID:     prop.AuthorID,
		ExcludeActorID:  prop.AuthorID,
		RecipientGroups: groups,
		SummaryFields: map[string]string{
			"proposal":     fmt.Sprintf("#%d", prop.Number),
			"sourceBranch": prop.SourceBranch,
			"targetBranch": prop.TargetBranch,
		},
		DedupeKey: fmt.Sprintf("proposal-submit:%s:v%d", prop.ID, prop.SourceHeadVersion),
	}); err != nil {
		slog.WarnContext(ctx, "emit proposal submit notification failed", "proposalId", prop.ID, "err", err)
	}
}

func (s *Service) notifyProposalReviewed(ctx context.Context, ontology string, prop *ChangeProposal, reviewID, decision, reviewer string) {
	if s.notifySvc == nil || prop == nil || prop.AuthorID == "" {
		return
	}
	sev := notify.SeverityInfo
	if decision == ReviewRequestChanges {
		sev = notify.SeverityWarning
	}
	if _, err := s.notifySvc.Emit(ctx, notify.Event{
		Ontology:       ontology,
		Category:       notify.CategoryProposalReview,
		Severity:       sev,
		Title:          fmt.Sprintf("变更提案 #%d 评审更新（%s）：%s", prop.Number, decision, prop.Title),
		Body:           fmt.Sprintf("评审人 %s 对提案 #%d 提交了 %s 意见。", reviewer, prop.Number, decision),
		DeepLink:       fmt.Sprintf("?page=ontology&ontology=%s&tab=proposals&proposal=%s", ontology, prop.ID),
		ResourceKind:   "ChangeProposal",
		ResourceID:     prop.ID,
		RequesterID:    reviewer,
		ExcludeActorID: reviewer,
		RecipientUsers: []string{prop.AuthorID},
		SummaryFields: map[string]string{
			"proposal": fmt.Sprintf("#%d", prop.Number),
			"decision": decision,
			"reviewer": reviewer,
		},
		DedupeKey: fmt.Sprintf("proposal-review:%s:%s", prop.ID, reviewID),
	}); err != nil {
		slog.WarnContext(ctx, "emit proposal review notification failed", "proposalId", prop.ID, "err", err)
	}
}

func (s *Service) notifyProposalMerged(ctx context.Context, ontology string, prop *ChangeProposal, mergedVersion int64, mergedBy string) {
	if s.notifySvc == nil || prop == nil || prop.AuthorID == "" {
		return
	}
	if _, err := s.notifySvc.Emit(ctx, notify.Event{
		Ontology:       ontology,
		Category:       notify.CategoryProposalReview,
		Severity:       notify.SeverityInfo,
		Title:          fmt.Sprintf("变更提案 #%d 已合并发布 v%d：%s", prop.Number, mergedVersion, prop.Title),
		Body:           fmt.Sprintf("%s 已将分支 %s 合并至主干 v%d。", mergedBy, prop.SourceBranch, mergedVersion),
		DeepLink:       fmt.Sprintf("?page=ontology&ontology=%s&tab=proposals&proposal=%s", ontology, prop.ID),
		ResourceKind:   "ChangeProposal",
		ResourceID:     prop.ID,
		RequesterID:    mergedBy,
		ExcludeActorID: mergedBy,
		RecipientUsers: []string{prop.AuthorID},
		SummaryFields: map[string]string{
			"proposal":      fmt.Sprintf("#%d", prop.Number),
			"mergedVersion": fmt.Sprintf("v%d", mergedVersion),
			"mergedBy":      mergedBy,
		},
		DedupeKey: fmt.Sprintf("proposal-merge:%s:v%d", prop.ID, mergedVersion),
	}); err != nil {
		slog.WarnContext(ctx, "emit proposal merge notification failed", "proposalId", prop.ID, "err", err)
	}
}

// --- HTTP Handlers ---

func (h *Handler) listProposals(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	items, err := h.store.ListProposals(r.Context(), chi.URLParam(r, "ont"), ProposalFilter{
		Status: r.URL.Query().Get("status"),
		Branch: r.URL.Query().Get("branch"),
		Author: r.URL.Query().Get("author"),
		Limit:  limit,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"proposals": items})
}

func (h *Handler) createProposal(w http.ResponseWriter, r *http.Request) {
	var in CreateProposalInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, err := h.svc.CreateProposal(r.Context(), chi.URLParam(r, "ont"), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, p)
}

func (h *Handler) getProposal(w http.ResponseWriter, r *http.Request) {
	detail, err := h.svc.GetProposalDetail(withEvalGateAuth(r.Context(), r), chi.URLParam(r, "ont"), chi.URLParam(r, "proposalId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) submitProposal(w http.ResponseWriter, r *http.Request) {
	detail, err := h.svc.SubmitProposal(withEvalGateAuth(r.Context(), r), chi.URLParam(r, "ont"), chi.URLParam(r, "proposalId"), principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) reviewProposal(w http.ResponseWriter, r *http.Request) {
	var in ReviewProposalInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	detail, err := h.svc.ReviewProposal(withEvalGateAuth(r.Context(), r), chi.URLParam(r, "ont"), chi.URLParam(r, "proposalId"), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) dismissProposalReview(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	detail, err := h.svc.DismissProposalReview(
		withEvalGateAuth(r.Context(), r),
		chi.URLParam(r, "ont"),
		chi.URLParam(r, "proposalId"),
		chi.URLParam(r, "reviewId"),
		in.Reason,
		principalFrom(r).ID,
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (h *Handler) addProposalComment(w http.ResponseWriter, r *http.Request) {
	var in AddCommentInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	c, err := h.svc.AddProposalComment(r.Context(), chi.URLParam(r, "ont"), chi.URLParam(r, "proposalId"), in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, c)
}

func (h *Handler) resolveProposalComment(w http.ResponseWriter, r *http.Request) {
	c, err := h.svc.ResolveProposalComment(
		r.Context(),
		chi.URLParam(r, "ont"),
		chi.URLParam(r, "proposalId"),
		chi.URLParam(r, "commentId"),
		principalFrom(r).ID,
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, c)
}

func (h *Handler) mergeProposal(w http.ResponseWriter, r *http.Request) {
	var in MergeProposalInput
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	if strings.TrimSpace(in.Justification) == "" {
		in.Justification = strings.TrimSpace(r.Header.Get(audit.HeaderJustification))
	}
	res, err := h.svc.MergeProposal(withEvalGateAuth(r.Context(), r), chi.URLParam(r, "ont"), chi.URLParam(r, "proposalId"), in, principalFrom(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) closeProposal(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.CloseProposal(r.Context(), chi.URLParam(r, "ont"), chi.URLParam(r, "proposalId"), principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}
