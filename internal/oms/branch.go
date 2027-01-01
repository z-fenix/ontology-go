// Package oms: branch.go adds named branches (Spec 7.2): a second, independent version sequence
// per ontology that never touches obj.* DDL or activation. A branch is published with
// PublishBranch (compile, validate, store the files and compiled blob — no migrations run, no
// DDL, no activation) and later folded back with MergeBranch, which three-way-merges its files
// against main's current files and, if that produces no conflicts, runs the merged files through
// the ordinary Publish — so a successful merge is an ordinary main publish in every way that
// matters: migrations, DDL and activation all apply exactly as they would for a direct publish.
//
// Branching only works for versions published after this feature shipped: CreateBranch needs the
// forked-from version's raw source files, which InsertVersion only started saving once this file
// was added (see service.go's call to SaveFiles).
package oms

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrNoBranchFiles means the version a branch would fork from has no stored source files.
var ErrNoBranchFiles = errors.New("no stored source files for this version; branching needs a version published after branching was added")

// Branch is one row of oms.branch.
type Branch struct {
	Ontology      string    `json:"ontology"`
	Name          string    `json:"name"`
	ParentBranch  string    `json:"parentBranch"`
	BaseVersion   int64     `json:"baseVersion"`
	HeadVersion   int64     `json:"headVersion"`
	Status        string    `json:"status"` // OPEN | MERGED | CLOSED
	MergedVersion *int64    `json:"mergedVersion,omitempty"`
	CreatedBy     string    `json:"createdBy"`
	CreatedAt     time.Time `json:"createdAt"`
}

// SaveFiles persists one version's raw source files (additive: called by Publish and
// PublishBranch after InsertVersion, in the same transaction).
func (s *Store) SaveFiles(ctx context.Context, tx DB, ontology, branch string, version int64, files []SourceFile) error {
	orgID := tenant.OrgFrom(ctx)
	for _, f := range files {
		if _, err := tx.Exec(ctx, `
INSERT INTO oms.ontology_version_file (org_id, ontology, branch, version, path, content) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (org_id, ontology, branch, version, path) DO UPDATE SET content = EXCLUDED.content`,
			orgID, ontology, branch, version, f.Path, f.Content); err != nil {
			return err
		}
	}
	return nil
}

// LoadFiles returns one version's stored source files.
func (s *Store) LoadFiles(ctx context.Context, ontology, branch string, version int64) ([]SourceFile, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `SELECT path, content FROM oms.ontology_version_file
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND version = $4 ORDER BY path`, orgID, ontology, branch, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceFile
	for rows.Next() {
		var f SourceFile
		if err := rows.Scan(&f.Path, &f.Content); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// InsertBranch records a new branch row.
func (s *Store) InsertBranch(ctx context.Context, tx DB, b *Branch) error {
	orgID := tenant.OrgFrom(ctx)
	return tx.QueryRow(ctx, `
INSERT INTO oms.branch (org_id, ontology, name, parent_branch, base_version, head_version, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7)
RETURNING status, created_at`, orgID, b.Ontology, b.Name, b.ParentBranch, b.BaseVersion, b.HeadVersion, b.CreatedBy).
		Scan(&b.Status, &b.CreatedAt)
}

// GetBranch returns one branch, or nil if it does not exist.
func (s *Store) GetBranch(ctx context.Context, ontology, name string) (*Branch, error) {
	orgID := tenant.OrgFrom(ctx)
	var b Branch
	b.Ontology, b.Name = ontology, name
	err := s.db.QueryRow(ctx, `
SELECT parent_branch, base_version, head_version, status, merged_version, created_by, created_at
FROM oms.branch WHERE org_id = $1 AND ontology = $2 AND name = $3`, orgID, ontology, name).
		Scan(&b.ParentBranch, &b.BaseVersion, &b.HeadVersion, &b.Status, &b.MergedVersion, &b.CreatedBy, &b.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &b, err
}

// ListBranches returns every branch of an ontology, newest first.
func (s *Store) ListBranches(ctx context.Context, ontology string) ([]Branch, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT name, parent_branch, base_version, head_version, status, merged_version, created_by, created_at
FROM oms.branch WHERE org_id = $1 AND ontology = $2 ORDER BY created_at DESC`, orgID, ontology)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Branch
	for rows.Next() {
		b := Branch{Ontology: ontology}
		if err := rows.Scan(&b.Name, &b.ParentBranch, &b.BaseVersion, &b.HeadVersion, &b.Status, &b.MergedVersion, &b.CreatedBy, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// CloseBranch marks an OPEN branch CLOSED and reports whether it did (false: the branch does not
// exist or is not OPEN). Its versions and files stay, for audit; a closed branch accepts no
// further publishes or merges, exactly like a MERGED one.
func (s *Store) CloseBranch(ctx context.Context, ontology, name string) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	tag, err := s.db.Exec(ctx, `UPDATE oms.branch SET status = 'CLOSED', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND name = $3 AND status = 'OPEN'`, orgID, ontology, name)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// NextBranchVersion returns max(version)+1 for one branch (1 when the branch has none yet, which
// never happens for a branch created through CreateBranch, since that inserts version 1 itself).
func (s *Store) NextBranchVersion(ctx context.Context, tx DB, ontology, branch string) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var max *int64
	if err := tx.QueryRow(ctx, `SELECT max(version) FROM oms.ontology_version WHERE org_id = $1 AND ontology = $2 AND branch = $3`,
		orgID, ontology, branch).Scan(&max); err != nil {
		return 0, err
	}
	if max == nil {
		return 1, nil
	}
	return *max + 1, nil
}

// InsertBranchVersion stores a branch's new head: the previous head (if any) becomes SUPERSEDED.
func (s *Store) InsertBranchVersion(ctx context.Context, tx DB, v *Version) error {
	orgID := tenant.OrgFrom(ctx)
	if _, err := tx.Exec(ctx, `UPDATE oms.ontology_version SET status = $1 WHERE org_id = $2 AND ontology = $3 AND branch = $4 AND status = $5`,
		StatusSuperseded, orgID, v.Ontology, v.Branch, StatusActive); err != nil {
		return err
	}
	compiled, err := json.Marshal(v.Compiled)
	if err != nil {
		return err
	}
	changeset, err := json.Marshal(v.ChangeSet)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO oms.ontology_version (org_id, ontology, branch, version, git_commit, checksum, compiled, changeset, status, published_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		orgID, v.Ontology, v.Branch, v.Version, v.GitCommit, v.Checksum, compiled, changeset, StatusActive, v.PublishedBy)
	return err
}

// UpdateBranchHead and MarkBranchMerged update oms.branch after InsertBranchVersion / a merge.
func (s *Store) UpdateBranchHead(ctx context.Context, tx DB, ontology, branch string, head int64) error {
	orgID := tenant.OrgFrom(ctx)
	_, err := tx.Exec(ctx, `UPDATE oms.branch SET head_version = $1, updated_at = now() WHERE org_id = $2 AND ontology = $3 AND name = $4`,
		head, orgID, ontology, branch)
	return err
}

func (s *Store) MarkBranchMerged(ctx context.Context, tx DB, ontology, branch string, mergedVersion int64) error {
	orgID := tenant.OrgFrom(ctx)
	_, err := tx.Exec(ctx, `UPDATE oms.branch SET status = 'MERGED', merged_version = $1, updated_at = now()
WHERE org_id = $2 AND ontology = $3 AND name = $4`, mergedVersion, orgID, ontology, branch)
	return err
}

// CreateBranch forks name from main's current active version.
func (s *Service) CreateBranch(ctx context.Context, ontology, name, actor string) (*Branch, error) {
	if name == "" || name == MainBranch {
		return nil, apperr.BadRequest("INVALID_BRANCH_NAME", "branch name must be non-empty and not %q", MainBranch)
	}
	if existing, err := s.store.GetBranch(ctx, ontology, name); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, apperr.Conflict("BRANCH_EXISTS", "branch %q already exists", name)
	}
	active, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, err
	}
	baseVersion := active.Version
	files, err := s.store.LoadFiles(ctx, ontology, MainBranch, baseVersion)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, apperr.New(http.StatusConflict, "NO_BRANCH_SOURCE", "%v", ErrNoBranchFiles)
	}

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	b := &Branch{Ontology: ontology, Name: name, ParentBranch: MainBranch, BaseVersion: baseVersion, HeadVersion: 1, CreatedBy: actor}
	if err := s.store.InsertBranch(ctx, tx, b); err != nil {
		return nil, err
	}
	if err := s.store.InsertBranchVersion(ctx, tx, &Version{Ontology: ontology, Branch: name, Version: 1,
		GitCommit: active.GitCommit, Checksum: active.Checksum, Compiled: active, PublishedBy: actor}); err != nil {
		return nil, err
	}
	if err := s.store.SaveFiles(ctx, tx, ontology, name, 1, files); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.recordStudioAudit(ctx, ontology, name, "BRANCH_CREATE", actor,
		"Created draft branch from main v"+strconv.FormatInt(baseVersion, 10),
		map[string]any{"baseVersion": baseVersion, "fileCount": len(files)})
	return b, nil
}

// PublishBranch validates files and stores them as the branch's new head. It never runs
// migrations, applies DDL, or activates anything: a branch is a draft until MergeBranch succeeds.
func (s *Service) PublishBranch(ctx context.Context, ontology, branch string, files []SourceFile, actor string) (*PublishResult, error) {
	return s.PublishBranchWithExpectedHead(ctx, ontology, branch, files, actor, nil)
}

// PublishBranchWithExpectedHead is like PublishBranch, with an optional optimistic concurrency check
// on the branch's current head_version (returning HTTP 409 BRANCH_HEAD_CONFLICT if stale).
func (s *Service) PublishBranchWithExpectedHead(ctx context.Context, ontology, branch string, files []SourceFile, actor string, expectedHeadVersion *int64) (*PublishResult, error) {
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
	if expectedHeadVersion != nil && b.HeadVersion != *expectedHeadVersion {
		return nil, apperr.Conflict("BRANCH_HEAD_CONFLICT",
			"branch %q head version is v%d, expected v%d; run `ontoctl branch pull %s` to sync remote changes before publishing",
			branch, b.HeadVersion, *expectedHeadVersion, branch).WithDetails(map[string]any{
			"branch":              branch,
			"currentHeadVersion":  b.HeadVersion,
			"expectedHeadVersion": *expectedHeadVersion,
		})
	}
	ont, diags := s.compileFilesForOrg(ctx, files)
	if diags.HasErrors(false) {
		return &PublishResult{Status: StatusFailed, Diagnostics: diags},
			apperr.BadRequest("VALIDATION_FAILED", "ontology failed validation").WithDetails(map[string]any{"diagnostics": diags})
	}
	if ontology != "" && ont.APIName != ontology {
		return nil, apperr.BadRequest("ONTOLOGY_MISMATCH", "request ontology %q does not match compiled apiName %q", ontology, ont.APIName)
	}
	if err := s.checkServiceAccounts(ctx, ont); err != nil {
		return &PublishResult{Status: StatusFailed}, err
	}
	headCompiled, err := s.branchCompiled(ctx, ontology, branch, b.HeadVersion)
	if err != nil {
		return nil, err
	}
	if plan := spec.PlanMigrations(headCompiled, ont); !plan.Diagnostics.HasErrors(false) {
		inheritObjectTypeStorage(headCompiled, ont, plan.Apply)
	} else {
		inheritObjectTypeStorage(headCompiled, ont, nil)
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
	orgID := tenant.OrgFrom(ctx)
	var lockedHead int64
	var lockedStatus string
	if err := tx.QueryRow(ctx, `
SELECT head_version, status FROM oms.branch
WHERE org_id = $1 AND ontology = $2 AND name = $3
FOR UPDATE`, orgID, ontology, branch).Scan(&lockedHead, &lockedStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.NotFound("branch %q not found", branch)
		}
		return nil, err
	}
	if lockedStatus != "OPEN" {
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", branch, lockedStatus)
	}
	if expectedHeadVersion != nil && lockedHead != *expectedHeadVersion {
		return nil, apperr.Conflict("BRANCH_HEAD_CONFLICT",
			"branch %q head version is v%d, expected v%d; run `ontoctl branch pull %s` to sync remote changes before publishing",
			branch, lockedHead, *expectedHeadVersion, branch).WithDetails(map[string]any{
			"branch":              branch,
			"currentHeadVersion":  lockedHead,
			"expectedHeadVersion": *expectedHeadVersion,
		})
	}
	version, err := s.store.NextBranchVersion(ctx, tx, ontology, branch)
	if err != nil {
		return nil, err
	}
	ont.Version = version
	if err := s.store.InsertBranchVersion(ctx, tx, &Version{Ontology: ontology, Branch: branch, Version: version,
		Checksum: ont.Checksum, Compiled: ont, ChangeSet: cs, PublishedBy: actor}); err != nil {
		return nil, err
	}
	if err := s.store.SaveFiles(ctx, tx, ontology, branch, version, files); err != nil {
		return nil, err
	}
	if err := s.store.UpdateBranchHead(ctx, tx, ontology, branch, version); err != nil {
		return nil, err
	}
	dismissStale := prot == nil || prot.DismissStaleApprovals
	if err := s.store.SyncActiveProposalOnBranchAdvance(ctx, tx, ontology, branch, version, 0, dismissStale); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.recordStudioAudit(ctx, ontology, branch, "BRANCH_SAVE", actor,
		"Saved draft version v"+strconv.FormatInt(version, 10),
		map[string]any{"headVersion": version, "fileCount": len(files), "changes": len(cs.Changes)})
	return &PublishResult{Version: version, Status: StatusActive, ChangeSet: cs, Diagnostics: diags}, nil
}

func (s *Service) branchCompiled(ctx context.Context, ontology, branch string, version int64) (*spec.CompiledOntology, error) {
	orgID := tenant.OrgFrom(ctx)
	var raw []byte
	err := s.store.db.QueryRow(ctx, `SELECT compiled FROM oms.ontology_version WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND version = $4`,
		orgID, ontology, branch, version).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return decodeCompiled(raw)
}

// DiffBranch previews what merging branch into main would change, against main's CURRENT active
// version (which may have moved on since the branch was created or last published).
func (s *Service) DiffBranch(ctx context.Context, ontology, branch string) (spec.ChangeSet, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil || b == nil {
		return spec.ChangeSet{}, errOrNotFound(err, branch)
	}
	mainOnt, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return spec.ChangeSet{}, err
	}
	branchOnt, err := s.branchCompiled(ctx, ontology, branch, b.HeadVersion)
	if err != nil {
		return spec.ChangeSet{}, err
	}
	return spec.Diff(mainOnt, branchOnt), nil
}

// GetBranch returns one branch (404 when it does not exist).
func (s *Service) GetBranch(ctx context.Context, ontology, name string) (*Branch, error) {
	b, err := s.store.GetBranch(ctx, ontology, name)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, name)
	}
	return b, nil
}

// CloseBranch abandons an OPEN branch (409 BRANCH_NOT_OPEN when it is MERGED or already CLOSED).
func (s *Service) CloseBranch(ctx context.Context, ontology, name string) (*Branch, error) {
	return s.CloseBranchBy(ctx, ontology, name, "")
}

// CloseBranchBy abandons an OPEN branch and records the acting user in the studio audit log.
func (s *Service) CloseBranchBy(ctx context.Context, ontology, name, actor string) (*Branch, error) {
	b, err := s.store.GetBranch(ctx, ontology, name)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, name)
	}
	closed, err := s.store.CloseBranch(ctx, ontology, name)
	if err != nil {
		return nil, err
	}
	if !closed {
		// Either it was not OPEN to begin with, or a concurrent merge or close won.
		cur, err := s.store.GetBranch(ctx, ontology, name)
		if err != nil || cur == nil {
			return nil, errOrNotFound(err, name)
		}
		return nil, apperr.Conflict("BRANCH_NOT_OPEN", "branch %q is %s, not OPEN", name, cur.Status)
	}
	b.Status = "CLOSED"
	s.recordStudioAudit(ctx, ontology, name, "BRANCH_CLOSE", actor,
		"Closed branch without merging",
		map[string]any{"headVersion": b.HeadVersion})
	return b, nil
}

func errOrNotFound(err error, branch string) error {
	if err != nil {
		return err
	}
	return apperr.NotFound("branch %q not found", branch)
}

// MergeConflict is one file both main and the branch changed differently since the branch's base.
type MergeConflict struct {
	Path  string  `json:"path"`
	Base  *string `json:"base,omitempty"`
	Ours  *string `json:"ours,omitempty"`
	Their *string `json:"theirs,omitempty"`
}

// MergeResult is MergeBranch's outcome: either Conflicts is non-empty (nothing was published,
// branch stays OPEN) or Publish is set (the merge ran an ordinary main Publish).
type MergeResult struct {
	Conflicts []MergeConflict `json:"conflicts,omitempty"`
	Publish   *PublishResult  `json:"publish,omitempty"`
}

// MergeBranch three-way-merges branch's files (base: the branch's fork point on main; theirs: the
// branch's head; ours: main's current files) and, if nothing conflicts, publishes the merged file
// set to main through the ordinary Publish.
func (s *Service) MergeBranch(ctx context.Context, ontology, branch, actor string) (*MergeResult, error) {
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
		return &MergeResult{Conflicts: conflicts}, nil
	}
	if branchOnt, berr := s.branchCompiled(ctx, ontology, branch, b.HeadVersion); berr == nil {
		if verr := s.validateBranchPipelines(ctx, ontology, branch, branchOnt); verr != nil {
			return nil, verr
		}
	}
	res, err := s.Publish(ctx, PublishInput{Ontology: ontology, Files: merged, Actor: actor, GitCommit: "merge:" + branch})
	if err != nil {
		return nil, err
	}
	if res.Status == StatusActive || res.Reused {
		tx, err := s.store.db.Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return nil, err
		}
		if err := s.store.MarkBranchMerged(ctx, tx, ontology, branch, res.Version); err != nil {
			return nil, err
		}
		notifiedRuntimes, err := s.mergeCrossAssetOverlaysTx(ctx, tx, ontology, branch, actor)
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
		for _, rtName := range notifiedRuntimes {
			_, _ = s.store.db.Exec(ctx, `SELECT pg_notify($1, $2)`, RuntimeChannel, ontology+":"+rtName)
		}
		s.recordStudioAudit(ctx, ontology, branch, "BRANCH_MERGE", actor,
			"Merged branch into main v"+strconv.FormatInt(res.Version, 10),
			map[string]any{"mergedVersion": res.Version, "changes": len(res.ChangeSet.Changes)})
	}
	return &MergeResult{Publish: res}, nil
}

// threeWayMergeFiles compares base, ours and theirs path by path (a path missing from a set means
// it does not exist there, i.e. the file was deleted or never existed). The result keeps ours
// unless only theirs changed; a path both sides changed, differently from base and from each
// other, is a conflict and the whole merge is rejected (callers see Conflicts, not a partial
// Publish).
func threeWayMergeFiles(base, ours, theirs []SourceFile) ([]SourceFile, []MergeConflict) {
	toMap := func(fs []SourceFile) map[string]string {
		m := make(map[string]string, len(fs))
		for _, f := range fs {
			m[f.Path] = f.Content
		}
		return m
	}
	b, o, t := toMap(base), toMap(ours), toMap(theirs)
	paths := map[string]bool{}
	for p := range b {
		paths[p] = true
	}
	for p := range o {
		paths[p] = true
	}
	for p := range t {
		paths[p] = true
	}
	var merged []SourceFile
	var conflicts []MergeConflict
	for path := range paths {
		bv, bok := b[path]
		ov, ook := o[path]
		tv, tok := t[path]
		switch {
		case ook == tok && ov == tv: // identical on both sides (including "both deleted")
			if ook {
				merged = append(merged, SourceFile{Path: path, Content: ov})
			}
		case bok == ook && bv == ov: // ours unchanged from base: take theirs
			if tok {
				merged = append(merged, SourceFile{Path: path, Content: tv})
			}
		case bok == tok && bv == tv: // theirs unchanged from base: keep ours
			if ook {
				merged = append(merged, SourceFile{Path: path, Content: ov})
			}
		default: // both sides changed the same file, differently
			conflicts = append(conflicts, MergeConflict{Path: path, Base: strPtr(bok, bv), Ours: strPtr(ook, ov), Their: strPtr(tok, tv)})
		}
	}
	return merged, conflicts
}

func strPtr(ok bool, s string) *string {
	if !ok {
		return nil
	}
	return &s
}
