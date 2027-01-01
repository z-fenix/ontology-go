package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/spec"
)

type branchProtectionPolicy struct {
	Ontology                string    `json:"ontology"`
	Mode                    string    `json:"mode"` // OPTIONAL | PROTECTED
	MinApprovals            int       `json:"minApprovals"`
	MinApprovalsForBreaking int       `json:"minApprovalsForBreaking"`
	RequireBreakingAck      bool      `json:"requireBreakingAck"`
	DisallowSelfApproval    bool      `json:"disallowSelfApproval"`
	DismissStaleApprovals   bool      `json:"dismissStaleApprovals"`
	ContributorGroups       []string  `json:"contributorGroups"`
	ReviewerGroups          []string  `json:"reviewerGroups"`
	MergerGroups            []string  `json:"mergerGroups"`
	BypassGroups            []string  `json:"bypassGroups"`
	UpdatedBy               string    `json:"updatedBy,omitempty"`
	UpdatedAt               time.Time `json:"updatedAt,omitempty"`
}

type assetBranchChange struct {
	AssetKind      string `json:"assetKind"`
	Name           string `json:"name"`
	DisplayName    string `json:"displayName,omitempty"`
	ChangeKind     string `json:"changeKind"`
	Summary        string `json:"summary,omitempty"`
	Conflict       bool   `json:"conflict,omitempty"`
	ConflictReason string `json:"conflictReason,omitempty"`
}

type crossAssetConflict struct {
	AssetKind string `json:"assetKind"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
}

type globalBranchDiffResp struct {
	Ontology              string               `json:"ontology"`
	Branch                string               `json:"branch"`
	BaseVersion           int64                `json:"baseVersion"`
	HeadVersion           int64                `json:"headVersion"`
	MainVersion           int64                `json:"mainVersion"`
	ChangeSet             spec.ChangeSet       `json:"changeset"`
	Pipelines             []assetBranchChange  `json:"pipelines"`
	Runtimes              []assetBranchChange  `json:"runtimes"`
	CodeRules             []assetBranchChange  `json:"codeRules"`
	LinkedIcebergDatasets []string             `json:"linkedIcebergDatasets"`
	Conflicts             []crossAssetConflict `json:"conflicts,omitempty"`
}

type proposalSummary struct {
	ID                     string     `json:"id"`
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
	LinkedIcebergDatasets  []string   `json:"linkedIcebergDatasets,omitempty"`
	AuthorID               string     `json:"authorId"`
	MergedBy               string     `json:"mergedBy,omitempty"`
	MergedVersion          *int64     `json:"mergedVersion,omitempty"`
	BreakingAcknowledged   bool       `json:"breakingAcknowledged,omitempty"`
	Justification          string     `json:"justification,omitempty"`
	CreatedAt              time.Time  `json:"createdAt"`
	UpdatedAt              time.Time  `json:"updatedAt"`
	MergedAt               *time.Time `json:"mergedAt,omitempty"`
}

type proposalCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
}

type proposalReview struct {
	ID                string    `json:"id"`
	ProposalID        string    `json:"proposalId"`
	BranchHeadVersion int64     `json:"branchHeadVersion"`
	ReviewerID        string    `json:"reviewerId"`
	Decision          string    `json:"decision"`
	Body              string    `json:"body,omitempty"`
	Stale             bool      `json:"stale"`
	Dismissed         bool      `json:"dismissed"`
	CreatedAt         time.Time `json:"createdAt"`
}

type proposalComment struct {
	ID         string    `json:"id"`
	ProposalID string    `json:"proposalId"`
	AuthorID   string    `json:"authorId"`
	AnchorKind string    `json:"anchorKind"`
	FilePath   string    `json:"filePath,omitempty"`
	LineNumber int       `json:"lineNumber,omitempty"`
	AssetRef   string    `json:"assetRef,omitempty"`
	Body       string    `json:"body"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"createdAt"`
}

type proposalDetailResp struct {
	Proposal          proposalSummary       `json:"proposal"`
	Reviews           []proposalReview      `json:"reviews"`
	Comments          []proposalComment     `json:"comments"`
	Checks            []proposalCheck       `json:"checks"`
	CanMerge          bool                  `json:"canMerge"`
	BlockingReasons   []string              `json:"blockingReasons,omitempty"`
	GlobalDiff        *globalBranchDiffResp `json:"globalDiff,omitempty"`
	ApprovalsCount    int                   `json:"approvalsCount"`
	RequiredApprovals int                   `json:"requiredApprovals"`
}

type proposalMergeResp struct {
	Proposal        proposalSummary  `json:"proposal"`
	Publish         *publishResponse `json:"publish,omitempty"`
	CheckpointID    string           `json:"checkpointId,omitempty"`
	PartialWarnings []string         `json:"partialWarnings,omitempty"`
}

// ---------- Additional `ontoctl branch` subcommands ----------

func newBranchSyncCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "sync <name>",
		Short: "Synchronize main's latest active version into an open branch",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.url(args[0], "sync-main"), nil)
			if err != nil {
				return err
			}
			var res struct {
				Ontology        string          `json:"ontology"`
				Branch          string          `json:"branch"`
				MainVersion     int64           `json:"mainVersion"`
				BaseVersion     int64           `json:"baseVersion"`
				HeadVersion     int64           `json:"headVersion"`
				AlreadyUpToDate bool            `json:"alreadyUpToDate,omitempty"`
				Conflicts       []mergeConflict `json:"conflicts,omitempty"`
			}
			decoded := json.Unmarshal(raw, &res) == nil
			if status == http.StatusConflict && decoded && len(res.Conflicts) > 0 {
				if c.format == "json" {
					_ = writeJSON(stdout, res)
					return errFailed
				}
				fmt.Fprintf(stderr, "sync-main stopped with %d conflict(s):\n", len(res.Conflicts))
				for _, cf := range res.Conflicts {
					fmt.Fprintf(stderr, "  CONFLICT %s (%s)\n", cf.Path, conflictKind(cf))
				}
				return errFailed
			}
			if status != http.StatusOK {
				return rejected(stderr, "sync", status, raw, c.format)
			}
			if c.format == "json" {
				return writeJSON(stdout, res)
			}
			if res.AlreadyUpToDate {
				fmt.Fprintf(stdout, "branch %s is already up to date with main v%d (head v%d)\n", args[0], res.MainVersion, res.HeadVersion)
				return nil
			}
			fmt.Fprintf(stdout, "synced branch %s with main v%d (base v%d, head v%d)\n", args[0], res.MainVersion, res.BaseVersion, res.HeadVersion)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newBranchGlobalDiffCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "global-diff <name>",
		Short: "Show unified diff across schema, pipelines, runtimes, code rules, and Iceberg datasets",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.url(args[0], "global-diff"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "global-diff", status, raw, c.format)
			}
			var diff globalBranchDiffResp
			if err := json.Unmarshal(raw, &diff); err != nil {
				return fmt.Errorf("decode OMS global-diff: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, diff)
			}
			printGlobalDiff(stdout, diff)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func printGlobalDiff(w io.Writer, d globalBranchDiffResp) {
	fmt.Fprintf(w, "global diff for branch %s (head v%d vs main v%d)\n", d.Branch, d.HeadVersion, d.MainVersion)
	fmt.Fprintf(w, "  schema changes: %d\n", len(d.ChangeSet.Changes))
	for _, ch := range d.ChangeSet.Changes {
		tag := " "
		if ch.Breaking {
			tag = "!"
		}
		fmt.Fprintf(w, "    [%s] %s %s\n", tag, ch.Kind, ch.Path)
	}
	printAssetChanges := func(label string, items []assetBranchChange) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(w, "  %s: %d\n", label, len(items))
		for _, it := range items {
			flag := ""
			if it.Conflict {
				flag = " [CONFLICT]"
			}
			fmt.Fprintf(w, "    %-8s %s%s\n", it.ChangeKind, it.Name, flag)
		}
	}
	printAssetChanges("pipelines", d.Pipelines)
	printAssetChanges("runtimes", d.Runtimes)
	printAssetChanges("code rules", d.CodeRules)
	if len(d.LinkedIcebergDatasets) > 0 {
		fmt.Fprintf(w, "  linked iceberg datasets: %s\n", strings.Join(d.LinkedIcebergDatasets, ", "))
	}
	if len(d.Conflicts) > 0 {
		fmt.Fprintf(w, "  cross-asset conflicts: %d\n", len(d.Conflicts))
		for _, cf := range d.Conflicts {
			fmt.Fprintf(w, "    CONFLICT %s/%s: %s\n", cf.AssetKind, cf.Name, cf.Reason)
		}
	}
}

func newBranchProtectionCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "protection",
		Short: "Inspect or configure main branch protection policy",
	}
	cmd.AddCommand(
		newBranchProtectionGetCmd(stdout, stderr),
		newBranchProtectionSetCmd(stdout, stderr),
	)
	return cmd
}

func newBranchProtectionGetCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "get",
		Short: "Get main branch protection settings for an ontology",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.ontologyURL("branch-protection"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "protection get", status, raw, c.format)
			}
			var pol branchProtectionPolicy
			if err := json.Unmarshal(raw, &pol); err != nil {
				return fmt.Errorf("decode protection policy: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, pol)
			}
			printProtection(stdout, pol)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newBranchProtectionSetCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var mode string
	var minApprovals, minApprovalsBreaking int
	var requireBreakingAck, disallowSelfApproval, dismissStaleApprovals bool
	var contributorGroups, reviewerGroups, mergerGroups, bypassGroups []string
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Update main branch protection settings for an ontology",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			mode = strings.ToUpper(strings.TrimSpace(mode))
			if mode != "OPTIONAL" && mode != "PROTECTED" {
				return fmt.Errorf("--mode must be OPTIONAL or PROTECTED")
			}
			body := map[string]any{
				"mode":                    mode,
				"minApprovals":            minApprovals,
				"minApprovalsForBreaking": minApprovalsBreaking,
				"requireBreakingAck":      requireBreakingAck,
				"disallowSelfApproval":    disallowSelfApproval,
				"dismissStaleApprovals":   dismissStaleApprovals,
				"contributorGroups":       nonNilSlice(contributorGroups),
				"reviewerGroups":          nonNilSlice(reviewerGroups),
				"mergerGroups":            nonNilSlice(mergerGroups),
				"bypassGroups":            nonNilSlice(bypassGroups),
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPut, c.ontologyURL("branch-protection"), body)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "protection set", status, raw, c.format)
			}
			var pol branchProtectionPolicy
			if err := json.Unmarshal(raw, &pol); err != nil {
				return fmt.Errorf("decode protection policy: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, pol)
			}
			printProtection(stdout, pol)
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&mode, "mode", "PROTECTED", "protection mode: OPTIONAL|PROTECTED")
	cmd.Flags().IntVar(&minApprovals, "min-approvals", 1, "minimum independent approvals required before merge")
	cmd.Flags().IntVar(&minApprovalsBreaking, "min-approvals-breaking", 2, "minimum approvals required for breaking changes")
	cmd.Flags().BoolVar(&requireBreakingAck, "require-breaking-ack", true, "require explicit breaking-change acknowledgement with justification")
	cmd.Flags().BoolVar(&disallowSelfApproval, "disallow-self-approval", true, "prevent proposal author from approving their own proposal")
	cmd.Flags().BoolVar(&dismissStaleApprovals, "dismiss-stale-approvals", true, "invalidate prior approvals when new branch commits are pushed")
	cmd.Flags().StringSliceVar(&contributorGroups, "contributor-groups", nil, "groups permitted to create/edit branches and open proposals")
	cmd.Flags().StringSliceVar(&reviewerGroups, "reviewer-groups", nil, "groups permitted to submit reviews")
	cmd.Flags().StringSliceVar(&mergerGroups, "merger-groups", nil, "groups permitted to execute merges into main")
	cmd.Flags().StringSliceVar(&bypassGroups, "bypass-groups", nil, "groups permitted to bypass branch protection")
	return cmd
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func printProtection(w io.Writer, p branchProtectionPolicy) {
	fmt.Fprintf(w, "branch protection for %s: mode=%s\n", p.Ontology, p.Mode)
	fmt.Fprintf(w, "  minApprovals=%d minApprovalsForBreaking=%d requireBreakingAck=%t disallowSelfApproval=%t dismissStaleApprovals=%t\n",
		p.MinApprovals, p.MinApprovalsForBreaking, p.RequireBreakingAck, p.DisallowSelfApproval, p.DismissStaleApprovals)
}

// ---------- `ontoctl proposal` command group ----------

func newProposalCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "proposal",
		Short: "Manage ontology change proposals (create, list, show, submit, review, comment, merge, close)",
		Long: "Ontology Change Proposals govern submitting, reviewing, commenting on, and merging\n" +
			"ontology branches (including pipelines, function runtimes, code rules, and Iceberg datasets) into main.",
	}
	cmd.AddCommand(
		newProposalCreateCmd(stdout, stderr),
		newProposalListCmd(stdout, stderr),
		newProposalShowCmd(stdout, stderr),
		newProposalSubmitCmd(stdout, stderr),
		newProposalReviewCmd(stdout, stderr),
		newProposalCommentCmd(stdout, stderr),
		newProposalMergeCmd(stdout, stderr),
		newProposalPromoteIcebergCmd(stdout, stderr),
		newProposalCloseCmd(stdout, stderr),
		newProposalPreviewMigrationsCmd(stdout, stderr),
	)
	return cmd
}

func newProposalCreateCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var title, description string
	var submitNow, promoteIceberg bool
	var linkedDatasets []string
	cmd := &cobra.Command{
		Use:   "create <branch>",
		Short: "Create a change proposal for an open branch",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			if strings.TrimSpace(title) == "" {
				return fmt.Errorf("--title is required")
			}
			body := map[string]any{
				"sourceBranch":           args[0],
				"title":                  title,
				"description":            description,
				"submitImmediately":      submitNow,
				"promoteIcebergBranches": promoteIceberg,
			}
			if len(linkedDatasets) > 0 {
				body["linkedIcebergDatasets"] = linkedDatasets
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals"), body)
			if err != nil {
				return err
			}
			if status != http.StatusCreated && status != http.StatusOK {
				return rejected(stderr, "proposal create", status, raw, c.format)
			}
			var p proposalSummary
			if err := json.Unmarshal(raw, &p); err != nil {
				return fmt.Errorf("decode proposal: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, p)
			}
			fmt.Fprintf(stdout, "created proposal #%d %s (%s) for branch %s: %s\n", p.Number, p.ID, p.Status, p.SourceBranch, p.Title)
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&title, "title", "", "proposal title (required)")
	cmd.Flags().StringVar(&description, "description", "", "proposal description")
	cmd.Flags().BoolVar(&submitNow, "submit", true, "submit immediately to IN_REVIEW (false creates DRAFT)")
	cmd.Flags().BoolVar(&promoteIceberg, "promote-iceberg", false, "fast-forward linked Iceberg dataset branches on merge")
	cmd.Flags().StringSliceVar(&linkedDatasets, "iceberg-dataset", nil, "linked Iceberg dataset names to promote on merge")
	return cmd
}

func newProposalListCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var statusFilter, branchFilter string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List ontology change proposals",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			u := c.ontologyURL("proposals")
			q := url.Values{}
			if statusFilter != "" {
				q.Set("status", statusFilter)
			}
			if branchFilter != "" {
				q.Set("branch", branchFilter)
			}
			if enc := q.Encode(); enc != "" {
				u += "?" + enc
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, u, nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal list", status, raw, c.format)
			}
			var out struct {
				Proposals []proposalSummary `json:"proposals"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return fmt.Errorf("decode proposals: %w", err)
			}
			if c.format == "json" {
				if out.Proposals == nil {
					out.Proposals = []proposalSummary{}
				}
				return writeJSON(stdout, out)
			}
			if len(out.Proposals) == 0 {
				fmt.Fprintf(stdout, "%s has no proposals\n", c.ontology)
				return nil
			}
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\t#\tSTATUS\tBRANCH\tAUTHOR\tTITLE")
			for _, p := range out.Proposals {
				fmt.Fprintf(tw, "%s\t#%d\t%s\t%s\t%s\t%s\n", p.ID, p.Number, p.Status, p.SourceBranch, p.AuthorID, p.Title)
			}
			return tw.Flush()
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&statusFilter, "status", "", "filter by status: DRAFT|IN_REVIEW|CHANGES_REQUESTED|APPROVED|MERGED|CLOSED")
	cmd.Flags().StringVar(&branchFilter, "branch", "", "filter by source branch name")
	return cmd
}

func newProposalShowCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "show <proposalId>",
		Short: "Show proposal details, pre-merge checks, reviews, comments, and global diff",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.ontologyURL("proposals", args[0]), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal show", status, raw, c.format)
			}
			var d proposalDetailResp
			if err := json.Unmarshal(raw, &d); err != nil {
				return fmt.Errorf("decode proposal detail: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, d)
			}
			fmt.Fprintf(stdout, "proposal #%d %s (%s) — %s\n", d.Proposal.Number, d.Proposal.ID, d.Proposal.Status, d.Proposal.Title)
			fmt.Fprintf(stdout, "  branch: %s (head v%d) -> %s (base v%d) by %s\n",
				d.Proposal.SourceBranch, d.Proposal.SourceHeadVersion, d.Proposal.TargetBranch, d.Proposal.BaseMainVersion, d.Proposal.AuthorID)
			fmt.Fprintf(stdout, "  approvals: %d/%d  canMerge: %t\n", d.ApprovalsCount, d.RequiredApprovals, d.CanMerge)
			if len(d.Checks) > 0 {
				fmt.Fprintln(stdout, "  checks:")
				for _, ck := range d.Checks {
					fmt.Fprintf(stdout, "    [%s] %s: %s\n", ck.Status, ck.Name, ck.Summary)
				}
			}
			if len(d.Reviews) > 0 {
				fmt.Fprintln(stdout, "  reviews:")
				for _, rv := range d.Reviews {
					staleTag := ""
					if rv.Stale {
						staleTag = " (stale)"
					}
					fmt.Fprintf(stdout, "    %s by %s at v%d%s\n", rv.Decision, rv.ReviewerID, rv.BranchHeadVersion, staleTag)
				}
			}
			if len(d.Comments) > 0 {
				fmt.Fprintf(stdout, "  comments: %d\n", len(d.Comments))
			}
			if d.GlobalDiff != nil {
				printGlobalDiff(stdout, *d.GlobalDiff)
			}
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newProposalSubmitCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "submit <proposalId>",
		Short: "Submit a DRAFT proposal to IN_REVIEW for review",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals", args[0], "submit"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal submit", status, raw, c.format)
			}
			var p proposalSummary
			if err := json.Unmarshal(raw, &p); err != nil {
				return fmt.Errorf("decode proposal: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, p)
			}
			fmt.Fprintf(stdout, "submitted proposal %s (%s)\n", p.ID, p.Status)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newProposalReviewCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var decision, body string
	cmd := &cobra.Command{
		Use:   "review <proposalId>",
		Short: "Record a review decision (APPROVE, REQUEST_CHANGES, or COMMENT)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			decision = strings.ToUpper(strings.TrimSpace(decision))
			if decision == "" {
				return fmt.Errorf("--decision is required (APPROVE|REQUEST_CHANGES|COMMENT)")
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals", args[0], "reviews"), map[string]any{
				"decision": decision,
				"body":     body,
			})
			if err != nil {
				return err
			}
			if status != http.StatusCreated && status != http.StatusOK {
				return rejected(stderr, "proposal review", status, raw, c.format)
			}
			var rv proposalReview
			if err := json.Unmarshal(raw, &rv); err != nil {
				return fmt.Errorf("decode review: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, rv)
			}
			fmt.Fprintf(stdout, "recorded %s review %s on %s (at branch v%d)\n", rv.Decision, rv.ID, args[0], rv.BranchHeadVersion)
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&decision, "decision", "", "review decision: APPROVE|REQUEST_CHANGES|COMMENT")
	cmd.Flags().StringVar(&body, "body", "", "optional review comment")
	return cmd
}

func newProposalCommentCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var body, filePath, anchorKind, assetRef, parentID string
	var lineNumber int
	cmd := &cobra.Command{
		Use:   "comment <proposalId>",
		Short: "Add a general, file-line, or asset-scoped comment to a proposal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			if strings.TrimSpace(body) == "" {
				return fmt.Errorf("--body is required")
			}
			req := map[string]any{
				"body": body,
			}
			if parentID != "" {
				req["parentCommentId"] = parentID
			}
			if anchorKind != "" {
				req["anchorKind"] = strings.ToUpper(strings.TrimSpace(anchorKind))
			} else if filePath != "" {
				req["anchorKind"] = "FILE"
			} else if assetRef != "" {
				req["anchorKind"] = "ASSET"
			}
			if filePath != "" {
				req["filePath"] = filePath
			}
			if lineNumber > 0 {
				req["lineNumber"] = lineNumber
			}
			if assetRef != "" {
				req["assetRef"] = assetRef
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals", args[0], "comments"), req)
			if err != nil {
				return err
			}
			if status != http.StatusCreated && status != http.StatusOK {
				return rejected(stderr, "proposal comment", status, raw, c.format)
			}
			var cm proposalComment
			if err := json.Unmarshal(raw, &cm); err != nil {
				return fmt.Errorf("decode comment: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, cm)
			}
			fmt.Fprintf(stdout, "added comment %s on %s\n", cm.ID, args[0])
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&body, "body", "", "comment body (required)")
	cmd.Flags().StringVar(&parentID, "parent", "", "optional parent comment ID for threaded replies")
	cmd.Flags().StringVar(&anchorKind, "anchor", "", "anchor kind: GENERAL|FILE|ASSET")
	cmd.Flags().StringVar(&filePath, "file-path", "", "optional YAML file path anchor")
	cmd.Flags().IntVar(&lineNumber, "line", 0, "optional line number in file")
	cmd.Flags().StringVar(&assetRef, "asset-ref", "", "optional asset reference (e.g. pipeline:ingest_wo)")
	return cmd
}

func newProposalMergeCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var ackBreaking, allowTightening bool
	var justification string
	cmd := &cobra.Command{
		Use:   "merge <proposalId>",
		Short: "Merge an approved change proposal atomically into main",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			body := map[string]any{
				"acknowledgeBreaking":       ackBreaking,
				"justification":             justification,
				"allowConstraintTightening": allowTightening,
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals", args[0], "merge"), body)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal merge", status, raw, c.format)
			}
			var res proposalMergeResp
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("decode merge result: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, res)
			}
			if res.Publish != nil {
				fmt.Fprintf(stdout, "merged proposal %s -> main version %d (%s)\n", res.Proposal.ID, res.Publish.Version, res.Publish.Status)
			} else {
				fmt.Fprintf(stdout, "merged proposal %s (%s)\n", res.Proposal.ID, res.Proposal.Status)
			}
			if res.CheckpointID != "" {
				fmt.Fprintf(stdout, "  checkpoint: %s\n", res.CheckpointID)
			}
			for _, w := range res.PartialWarnings {
				fmt.Fprintf(stderr, "  warning: %s\n", w)
			}
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().BoolVar(&ackBreaking, "ack-breaking", false, "explicitly acknowledge breaking/high-risk changes")
	cmd.Flags().StringVar(&justification, "justification", "", "audit justification for breaking changes")
	cmd.Flags().BoolVar(&allowTightening, "allow-constraint-tightening", false, "allow tightened constraints without migration")
	return cmd
}

func newProposalPromoteIcebergCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "promote-iceberg <proposalId>",
		Short: "Promote (or retry promotion of) linked Iceberg dataset branches for a merged proposal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals", args[0], "promote-iceberg"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal promote-iceberg", status, raw, c.format)
			}
			var res struct {
				Promoted        []string `json:"promoted"`
				PartialWarnings []string `json:"partialWarnings,omitempty"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("decode promote-iceberg result: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, res)
			}
			fmt.Fprintf(stdout, "promoted %d iceberg dataset(s) for proposal %s\n", len(res.Promoted), args[0])
			for _, ds := range res.Promoted {
				fmt.Fprintf(stdout, "  promoted: %s\n", ds)
			}
			for _, w := range res.PartialWarnings {
				fmt.Fprintf(stderr, "  warning: %s\n", w)
			}
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newProposalCloseCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "close <proposalId>",
		Short: "Close an unmerged change proposal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("proposals", args[0], "close"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal close", status, raw, c.format)
			}
			var p proposalSummary
			if err := json.Unmarshal(raw, &p); err != nil {
				return fmt.Errorf("decode proposal: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, p)
			}
			fmt.Fprintf(stdout, "closed proposal %s (%s)\n", p.ID, p.Status)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newProposalPreviewMigrationsCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var branchName, proposalID string
	var sampleLimit int
	cmd := &cobra.Command{
		Use:   "preview-migrations",
		Short: "Preview declared ontology migrations against up to 50 caller-visible live rows inside a rolled-back savepoint",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			if strings.TrimSpace(branchName) == "" && strings.TrimSpace(proposalID) == "" {
				return fmt.Errorf("--branch or --proposal-id is required")
			}
			body := map[string]any{"sampleLimit": sampleLimit}
			if strings.TrimSpace(branchName) != "" {
				body["branch"] = strings.TrimSpace(branchName)
			}
			if strings.TrimSpace(proposalID) != "" {
				body["proposalId"] = strings.TrimSpace(proposalID)
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.ontologyURL("migrations", "preview"), body)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "proposal preview-migrations", status, raw, c.format)
			}
			if c.format == "json" {
				var anyJSON any
				if err := json.Unmarshal(raw, &anyJSON); err == nil {
					return writeJSON(stdout, anyJSON)
				}
			}
			var res struct {
				Ontology    string `json:"ontology"`
				Branch      string `json:"branch"`
				BaseVersion int64  `json:"baseVersion"`
				Steps       []struct {
					Key         string `json:"key"`
					Type        string `json:"type"`
					ObjectType  string `json:"objectType"`
					Property    string `json:"property"`
					SampledRows int    `json:"sampledRows"`
					ChangedRows int    `json:"changedRows"`
					ErrorRows   int    `json:"errorRows"`
					Skipped     bool   `json:"skipped"`
					SkipReason  string `json:"skipReason"`
				} `json:"steps"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("decode preview result: %w", err)
			}
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "KEY\tTYPE\tOBJECT\tSAMPLED\tCHANGED\tERRORS\tNOTES")
			for _, st := range res.Steps {
				notes := st.SkipReason
				if notes == "" && st.Property != "" {
					notes = st.Property
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%s\n",
					st.Key, st.Type, st.ObjectType, st.SampledRows, st.ChangedRows, st.ErrorRows, notes)
			}
			return tw.Flush()
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&branchName, "branch", "", "draft branch name to preview migrations from")
	cmd.Flags().StringVar(&proposalID, "proposal-id", "", "change proposal ID to preview migrations from")
	cmd.Flags().IntVar(&sampleLimit, "limit", 20, "max caller-visible sample rows per object type (1..50)")
	return cmd
}
