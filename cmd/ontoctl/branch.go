package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/spec"
)

// branchInfo mirrors oms.Branch.
type branchInfo struct {
	Ontology      string    `json:"ontology"`
	Name          string    `json:"name"`
	ParentBranch  string    `json:"parentBranch"`
	BaseVersion   int64     `json:"baseVersion"`
	HeadVersion   int64     `json:"headVersion"`
	Status        string    `json:"status"`
	MergedVersion *int64    `json:"mergedVersion,omitempty"`
	CreatedBy     string    `json:"createdBy"`
	CreatedAt     time.Time `json:"createdAt"`
}

// mergeConflict mirrors oms.MergeConflict.
type mergeConflict struct {
	Path   string  `json:"path"`
	Base   *string `json:"base,omitempty"`
	Ours   *string `json:"ours,omitempty"`
	Theirs *string `json:"theirs,omitempty"`
}

// mergeResponse mirrors oms.MergeResult.
type mergeResponse struct {
	Conflicts []mergeConflict  `json:"conflicts,omitempty"`
	Publish   *publishResponse `json:"publish,omitempty"`
}

// branchClient holds the flags every `ontoctl branch` subcommand shares.
type branchClient struct {
	omsURL   string
	ontology string
	actor    string
	format   string
	timeout  time.Duration
}

func (c *branchClient) flags(cmd *cobra.Command, withOntology bool) {
	cmd.Flags().StringVar(&c.omsURL, "oms", "", "OMS base URL (default $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&c.actor, "actor", "", "identity for a development OMS (X-Actor; default $ONTO_ACTOR)")
	cmd.Flags().StringVar(&c.format, "format", "text", "output format: text|json")
	cmd.Flags().DurationVar(&c.timeout, "timeout", 2*time.Minute, "request timeout (a merge publishes to main and applies DDL)")
	if withOntology {
		cmd.Flags().StringVar(&c.ontology, "ontology", "", "ontology apiName (default $ONTO_ONTOLOGY, then mro)")
	}
}

func (c *branchClient) resolve() error {
	if c.omsURL == "" {
		c.omsURL = os.Getenv("ONTO_OMS_URL")
	}
	if c.omsURL == "" {
		return fmt.Errorf("--oms (or ONTO_OMS_URL) is required")
	}
	if c.ontology == "" {
		c.ontology = envOr("ONTO_ONTOLOGY", "mro")
	}
	if c.format != "text" && c.format != "json" {
		return fmt.Errorf("unsupported format %q (want text|json)", c.format)
	}
	return nil
}

func (c *branchClient) ontologyURL(parts ...string) string {
	u := fmt.Sprintf("%s/api/v1/ontologies/%s", strings.TrimRight(c.omsURL, "/"), url.PathEscape(c.ontology))
	for _, p := range parts {
		u += "/" + url.PathEscape(p)
	}
	return u
}

func (c *branchClient) url(parts ...string) string {
	all := append([]string{"branches"}, parts...)
	return c.ontologyURL(all...)
}

// do sends one request (body is JSON-encoded when non-nil) and returns the status and body.
func (c *branchClient) do(ctx context.Context, method, u string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := authorize(req, c.actor); err != nil {
		return 0, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("OMS request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, err
}

// rejected prints an OMS error response and returns errFailed, or a plain error when the body is
// not an OMS error.
func rejected(w io.Writer, what string, status int, raw []byte, format string) error {
	var oe omsError
	if json.Unmarshal(raw, &oe) != nil || oe.ErrorCode == "" {
		return fmt.Errorf("OMS returned HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(oe)
		return errFailed
	}
	fmt.Fprintf(w, "%s rejected: %s: %s\n", what, oe.ErrorCode, oe.Message)
	if items, ok := oe.Details["diagnostics"].([]any); ok {
		for _, it := range items {
			m, _ := it.(map[string]any)
			fmt.Fprintf(w, "  %v %v: %v\n", m["code"], m["path"], m["message"])
		}
	}
	return errFailed
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printBranch(w io.Writer, b branchInfo) {
	fmt.Fprintf(w, "branch %s (%s) of %s\n", b.Name, b.Status, b.Ontology)
	fmt.Fprintf(w, "  forked from %s version %d; head version %d\n", b.ParentBranch, b.BaseVersion, b.HeadVersion)
	if b.MergedVersion != nil {
		fmt.Fprintf(w, "  merged as main version %d\n", *b.MergedVersion)
	}
	fmt.Fprintf(w, "  created by %s at %s\n", b.CreatedBy, b.CreatedAt.Format(time.RFC3339))
}

func newBranchCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "branch",
		Short: "Work with ontology branches on OMS (create, list, show, publish, merge, delete)",
		Long: "Branches are drafts on OMS: publishing to a branch compiles and validates the files but never\n" +
			"applies DDL or activates anything. `branch merge` three-way-merges the branch into main and\n" +
			"publishes the result through the ordinary pipeline (migrations, DDL, activation); on conflicts\n" +
			"it prints the conflicting files and exits 1. Authentication is the same as `ontoctl publish`.",
	}
	cmd.AddCommand(
		newBranchCreateCmd(stdout, stderr),
		newBranchListCmd(stdout, stderr),
		newBranchShowCmd(stdout, stderr),
		newBranchPublishCmd(stdout, stderr),
		newBranchSyncCmd(stdout, stderr),
		newBranchGlobalDiffCmd(stdout, stderr),
		newBranchProtectionCmd(stdout, stderr),
		newBranchCopilotCmd(stdout, stderr),
		newBranchMergeCmd(stdout, stderr),
		newBranchDeleteCmd(stdout, stderr),
	)
	return cmd
}

func newBranchCreateCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Fork a branch from main's active version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.url(), map[string]string{"name": args[0]})
			if err != nil {
				return err
			}
			if status != http.StatusCreated && status != http.StatusOK {
				return rejected(stderr, "create", status, raw, c.format)
			}
			var b branchInfo
			if err := json.Unmarshal(raw, &b); err != nil {
				return fmt.Errorf("decode OMS response: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, b)
			}
			fmt.Fprintf(stdout, "created branch %s from %s version %d\n", b.Name, b.ParentBranch, b.BaseVersion)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newBranchListCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List branches, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.url(), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "list", status, raw, c.format)
			}
			var out struct {
				Branches []branchInfo `json:"branches"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return fmt.Errorf("decode OMS response: %w", err)
			}
			if c.format == "json" {
				if out.Branches == nil {
					out.Branches = []branchInfo{}
				}
				return writeJSON(stdout, out)
			}
			if len(out.Branches) == 0 {
				fmt.Fprintf(stdout, "%s has no branches\n", c.ontology)
				return nil
			}
			tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tSTATUS\tBASE\tHEAD\tCREATED BY\tCREATED")
			for _, b := range out.Branches {
				fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n", b.Name, b.Status, b.BaseVersion, b.HeadVersion, b.CreatedBy,
					b.CreatedAt.Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newBranchShowCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Show a branch and its changes against main's current active version",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.url(args[0]), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "show", status, raw, c.format)
			}
			var b branchInfo
			if err := json.Unmarshal(raw, &b); err != nil {
				return fmt.Errorf("decode OMS response: %w", err)
			}
			status, raw, err = c.do(cmd.Context(), http.MethodGet, c.url(args[0], "diff"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "diff", status, raw, c.format)
			}
			var cs spec.ChangeSet
			if err := json.Unmarshal(raw, &cs); err != nil {
				return fmt.Errorf("decode OMS diff: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, struct {
					Branch    branchInfo     `json:"branch"`
					ChangeSet spec.ChangeSet `json:"changeset"`
				}{b, cs})
			}
			printBranch(stdout, b)
			if len(cs.Changes) == 0 {
				fmt.Fprintln(stdout, "no changes against main's active version")
				return nil
			}
			fmt.Fprintf(stdout, "%d change(s) against main's active version:\n", len(cs.Changes))
			for _, ch := range cs.Changes {
				tag := " "
				if ch.Breaking {
					tag = "!"
				}
				fmt.Fprintf(stdout, "  [%s] %s %s\n", tag, ch.Kind, ch.Path)
			}
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}

func newBranchPublishCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var gitCommit string
	var skipLocal bool
	cmd := &cobra.Command{
		Use:   "publish <name> [dir]",
		Short: "Validate locally, then store dir's sources as the branch's new head (no DDL, no activation)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := dirArg(args[1:])
			ont, diags := compileDir(dir)
			if !skipLocal && diags.HasErrors(false) {
				if err := printDiagnostics(stderr, diags, "text"); err != nil {
					return err
				}
				return errFailed
			}
			if c.ontology == "" && ont != nil {
				c.ontology = ont.APIName
			}
			if err := c.resolve(); err != nil {
				return err
			}
			files, err := readSources(dir)
			if err != nil {
				return err
			}
			if len(files) == 0 {
				return fmt.Errorf("no YAML files found in %s", dir)
			}
			if gitCommit == "" {
				gitCommit = os.Getenv("GITHUB_SHA")
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.url(args[0], "versions"),
				publishRequest{GitCommit: gitCommit, Files: files})
			if err != nil {
				return err
			}
			if status != http.StatusCreated && status != http.StatusOK {
				return rejected(stderr, "publish", status, raw, c.format)
			}
			var pr publishResponse
			if err := json.Unmarshal(raw, &pr); err != nil {
				return fmt.Errorf("decode OMS response: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, pr)
			}
			fmt.Fprintf(stdout, "published branch %s version %d (%s)\n", args[0], pr.Version, pr.Status)
			for _, ch := range pr.ChangeSet.Changes {
				tag := " "
				if ch.Breaking {
					tag = "!"
				}
				fmt.Fprintf(stdout, "  [%s] %s %s\n", tag, ch.Kind, ch.Path)
			}
			for _, d := range pr.Diagnostics {
				fmt.Fprintf(stdout, "  %s %s %s: %s\n", d.Severity, d.Code, d.Path, d.Message)
			}
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().StringVar(&gitCommit, "git-commit", "", "commit SHA recorded with the version (default $GITHUB_SHA)")
	cmd.Flags().BoolVar(&skipLocal, "skip-local-validation", false, "send even if local validation fails (server still validates)")
	return cmd
}

func newBranchMergeCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "merge <name>",
		Short: "Merge a branch into main and publish the result (exit 1 on conflicts)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.url(args[0], "merge"), nil)
			if err != nil {
				return err
			}
			var mr mergeResponse
			decoded := json.Unmarshal(raw, &mr) == nil
			switch {
			case status == http.StatusOK && decoded && mr.Publish != nil:
				if c.format == "json" {
					return writeJSON(stdout, mr)
				}
				fmt.Fprintf(stdout, "merged branch %s: ", args[0])
				return printPublishResult(stdout, c.ontology, *mr.Publish, "text")
			case decoded && len(mr.Conflicts) > 0:
				if c.format == "json" {
					_ = writeJSON(stdout, mr)
					return errFailed
				}
				fmt.Fprintf(stderr, "merge of %s stopped: %d file(s) changed on both main and the branch since it was created\n",
					args[0], len(mr.Conflicts))
				for _, cf := range mr.Conflicts {
					fmt.Fprintf(stderr, "  CONFLICT %s (%s)\n", cf.Path, conflictKind(cf))
				}
				fmt.Fprintln(stderr, "nothing was published; resolve the files, `ontoctl branch publish` again, then merge")
				return errFailed
			default:
				return rejected(stderr, "merge", status, raw, c.format)
			}
		},
	}
	c.flags(cmd, true)
	return cmd
}

// conflictKind describes a conflict from which sides still have the file.
func conflictKind(cf mergeConflict) string {
	switch {
	case cf.Base == nil:
		return "added on both sides"
	case cf.Ours == nil:
		return "deleted on main, changed on the branch"
	case cf.Theirs == nil:
		return "changed on main, deleted on the branch"
	}
	return "changed on both sides"
}

func newBranchDeleteCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Close (abandon) an open branch; its history is kept on OMS",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := c.resolve(); err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodDelete, c.url(args[0]), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "delete", status, raw, c.format)
			}
			var b branchInfo
			if err := json.Unmarshal(raw, &b); err != nil {
				return fmt.Errorf("decode OMS response: %w", err)
			}
			if c.format == "json" {
				return writeJSON(stdout, b)
			}
			fmt.Fprintf(stdout, "closed branch %s (%s)\n", b.Name, b.Status)
			return nil
		},
	}
	c.flags(cmd, true)
	return cmd
}
