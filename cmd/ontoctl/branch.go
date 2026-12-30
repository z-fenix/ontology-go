package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/spec"
)

const branchLockFilename = ".onto-branch-lock.json"

type branchLock struct {
	Ontology    string            `json:"ontology"`
	Branch      string            `json:"branch"`
	BaseVersion int64             `json:"baseVersion"`
	HeadVersion int64             `json:"headVersion"`
	PulledAt    time.Time         `json:"pulledAt"`
	FileHashes  map[string]string `json:"fileHashes"`
}

type branchFilesPayload struct {
	Ontology    string       `json:"ontology"`
	Branch      string       `json:"branch"`
	Status      string       `json:"status"`
	BaseVersion int64        `json:"baseVersion"`
	HeadVersion int64        `json:"headVersion"`
	Files       []sourceFile `json:"files"`
}

func sha256HexString(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func readBranchLock(dir string) (*branchLock, error) {
	raw, err := os.ReadFile(filepath.Join(dir, branchLockFilename))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var lock branchLock
	if err := json.Unmarshal(raw, &lock); err != nil {
		return nil, fmt.Errorf("parse %s: %w", branchLockFilename, err)
	}
	if lock.FileHashes == nil {
		lock.FileHashes = map[string]string{}
	}
	return &lock, nil
}

func writeBranchLock(dir string, lock branchLock) error {
	if lock.FileHashes == nil {
		lock.FileHashes = map[string]string{}
	}
	raw, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, branchLockFilename), append(raw, '\n'), 0o644)
}

func sanitizeRelativeSourcePath(raw string) (string, error) {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	if clean == "." || clean == "" || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", fmt.Errorf("unsafe remote file path %q", raw)
	}
	return clean, nil
}

func detectLocalDirtyFiles(dir string, lock *branchLock) ([]string, error) {
	if lock == nil {
		return nil, nil
	}
	localFiles, err := readSources(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	localMap := make(map[string]string, len(localFiles))
	for _, f := range localFiles {
		localMap[f.Path] = sha256HexString(f.Content)
	}
	dirty := []string{}
	for p, lockHash := range lock.FileHashes {
		if localHash, ok := localMap[p]; !ok || localHash != lockHash {
			dirty = append(dirty, p)
		}
	}
	for p := range localMap {
		if _, tracked := lock.FileHashes[p]; !tracked {
			dirty = append(dirty, p)
		}
	}
	sort.Strings(dirty)
	return dirty, nil
}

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
		newBranchPullCmd(stdout, stderr),
		newBranchDiffCmd(stdout, stderr),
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

func newBranchPullCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	var force bool
	cmd := &cobra.Command{
		Use:   "pull <name> [dir]",
		Short: "Pull a remote draft branch's YAML files into a local Git directory and write .onto-branch-lock.json",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			branch := args[0]
			dir := dirArg(args[1:])
			if c.ontology == "" {
				if lock, lerr := readBranchLock(dir); lerr == nil && lock != nil && lock.Ontology != "" {
					c.ontology = lock.Ontology
				} else if ont, _ := compileDir(dir); ont != nil && ont.APIName != "" {
					c.ontology = ont.APIName
				}
			}
			if err := c.resolve(); err != nil {
				return err
			}

			existingLock, err := readBranchLock(dir)
			if err != nil {
				return err
			}
			if !force && existingLock != nil {
				dirty, derr := detectLocalDirtyFiles(dir, existingLock)
				if derr != nil {
					return derr
				}
				if len(dirty) > 0 {
					fmt.Fprintf(stderr, "pull refused: %d local file(s) modified since last pull (%s); commit/stash, run `ontoctl branch diff %s %s`, or pass --force\n",
						len(dirty), strings.Join(dirty, ", "), branch, dir)
					return errFailed
				}
			}

			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.url(branch, "files"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "pull", status, raw, c.format)
			}
			var payload branchFilesPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				return fmt.Errorf("decode OMS branch files: %w", err)
			}

			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			newHashes := make(map[string]string, len(payload.Files))
			written := []string{}
			for _, sf := range payload.Files {
				rel, serr := sanitizeRelativeSourcePath(sf.Path)
				if serr != nil {
					return serr
				}
				targetPath := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(targetPath, []byte(sf.Content), 0o644); err != nil {
					return err
				}
				newHashes[rel] = sha256HexString(sf.Content)
				written = append(written, rel)
			}
			sort.Strings(written)

			removed := []string{}
			if existingLock != nil {
				for oldPath := range existingLock.FileHashes {
					if _, stillExists := newHashes[oldPath]; !stillExists {
						if rel, serr := sanitizeRelativeSourcePath(oldPath); serr == nil {
							_ = os.Remove(filepath.Join(dir, filepath.FromSlash(rel)))
							removed = append(removed, rel)
						}
					}
				}
				sort.Strings(removed)
			}

			lock := branchLock{
				Ontology:    payload.Ontology,
				Branch:      payload.Branch,
				BaseVersion: payload.BaseVersion,
				HeadVersion: payload.HeadVersion,
				PulledAt:    time.Now().UTC(),
				FileHashes:  newHashes,
			}
			if lock.Ontology == "" {
				lock.Ontology = c.ontology
			}
			if lock.Branch == "" {
				lock.Branch = branch
			}
			if err := writeBranchLock(dir, lock); err != nil {
				return err
			}

			if c.format == "json" {
				return writeJSON(stdout, map[string]any{
					"ontology":    lock.Ontology,
					"branch":      lock.Branch,
					"baseVersion": lock.BaseVersion,
					"headVersion": lock.HeadVersion,
					"dir":         dir,
					"lockFile":    filepath.Join(dir, branchLockFilename),
					"files":       written,
					"removed":     removed,
				})
			}
			fmt.Fprintf(stdout, "pulled branch %s (head v%d, base main v%d) -> %s (%d file(s), %d removed; lock updated)\n",
				lock.Branch, lock.HeadVersion, lock.BaseVersion, dir, len(written), len(removed))
			return nil
		},
	}
	c.flags(cmd, true)
	cmd.Flags().BoolVar(&force, "force", false, "overwrite local uncommitted YAML changes")
	return cmd
}

type localBranchFileDiff struct {
	Path         string `json:"path"`
	Status       string `json:"status"` // ADDED | MODIFIED | DELETED
	LocalLines   int    `json:"localLines"`
	RemoteLines  int    `json:"remoteLines"`
	AddedLines   int    `json:"addedLines"`
	RemovedLines int    `json:"removedLines"`
}

func countLineDelta(remoteText, localText string) (added, removed, remoteLines, localLines int) {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	rLines := split(remoteText)
	lLines := split(localText)
	remoteLines = len(rLines)
	localLines = len(lLines)
	rCounts := map[string]int{}
	for _, l := range rLines {
		rCounts[l]++
	}
	lCounts := map[string]int{}
	for _, l := range lLines {
		lCounts[l]++
	}
	for line, lc := range lCounts {
		if rc := rCounts[line]; lc > rc {
			added += lc - rc
		}
	}
	for line, rc := range rCounts {
		if lc := lCounts[line]; rc > lc {
			removed += rc - lc
		}
	}
	return added, removed, remoteLines, localLines
}

func newBranchDiffCmd(stdout, stderr io.Writer) *cobra.Command {
	c := &branchClient{}
	cmd := &cobra.Command{
		Use:   "diff <name> [dir]",
		Short: "Diff local YAML workspace and .onto-branch-lock.json against a remote draft branch on OMS",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			branch := args[0]
			dir := dirArg(args[1:])
			lock, err := readBranchLock(dir)
			if err != nil {
				return err
			}
			if c.ontology == "" {
				if lock != nil && lock.Ontology != "" {
					c.ontology = lock.Ontology
				} else if ont, _ := compileDir(dir); ont != nil && ont.APIName != "" {
					c.ontology = ont.APIName
				}
			}
			if err := c.resolve(); err != nil {
				return err
			}

			localFiles, err := readSources(dir)
			if err != nil {
				return err
			}
			status, raw, err := c.do(cmd.Context(), http.MethodGet, c.url(branch, "files"), nil)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return rejected(stderr, "diff", status, raw, c.format)
			}
			var remote branchFilesPayload
			if err := json.Unmarshal(raw, &remote); err != nil {
				return fmt.Errorf("decode OMS branch files: %w", err)
			}

			localMap := make(map[string]string, len(localFiles))
			for _, f := range localFiles {
				localMap[f.Path] = f.Content
			}
			remoteMap := make(map[string]string, len(remote.Files))
			for _, f := range remote.Files {
				if rel, serr := sanitizeRelativeSourcePath(f.Path); serr == nil {
					remoteMap[rel] = f.Content
				}
			}
			pathSet := map[string]bool{}
			for p := range localMap {
				pathSet[p] = true
			}
			for p := range remoteMap {
				pathSet[p] = true
			}
			allPaths := make([]string, 0, len(pathSet))
			for p := range pathSet {
				allPaths = append(allPaths, p)
			}
			sort.Strings(allPaths)

			diffs := []localBranchFileDiff{}
			for _, p := range allPaths {
				lv, lok := localMap[p]
				rv, rok := remoteMap[p]
				switch {
				case lok && !rok:
					add, rem, rCnt, lCnt := countLineDelta("", lv)
					diffs = append(diffs, localBranchFileDiff{Path: p, Status: "ADDED", LocalLines: lCnt, RemoteLines: rCnt, AddedLines: add, RemovedLines: rem})
				case !lok && rok:
					add, rem, rCnt, lCnt := countLineDelta(rv, "")
					diffs = append(diffs, localBranchFileDiff{Path: p, Status: "DELETED", LocalLines: lCnt, RemoteLines: rCnt, AddedLines: add, RemovedLines: rem})
				case lv != rv:
					add, rem, rCnt, lCnt := countLineDelta(rv, lv)
					diffs = append(diffs, localBranchFileDiff{Path: p, Status: "MODIFIED", LocalLines: lCnt, RemoteLines: rCnt, AddedLines: add, RemovedLines: rem})
				}
			}

			var lockHead int64
			remoteAhead := false
			if lock != nil && lock.Branch == branch {
				lockHead = lock.HeadVersion
				remoteAhead = remote.HeadVersion > lock.HeadVersion
			}

			if c.format == "json" {
				return writeJSON(stdout, map[string]any{
					"ontology":          c.ontology,
					"branch":            branch,
					"remoteHeadVersion": remote.HeadVersion,
					"lockHeadVersion":   lockHead,
					"remoteAhead":       remoteAhead,
					"hasDiff":           len(diffs) > 0,
					"files":             diffs,
				})
			}

			fmt.Fprintf(stdout, "branch %s (remote head v%d", branch, remote.HeadVersion)
			if lockHead > 0 {
				fmt.Fprintf(stdout, ", local lock v%d", lockHead)
				if remoteAhead {
					fmt.Fprint(stdout, " — REMOTE AHEAD: run `ontoctl branch pull` before publishing")
				}
			}
			fmt.Fprintln(stdout, ")")
			if len(diffs) == 0 {
				fmt.Fprintln(stdout, "local workspace matches remote branch head")
				return nil
			}
			for _, d := range diffs {
				fmt.Fprintf(stdout, "  %-8s %s (+%d/-%d lines)\n", d.Status, d.Path, d.AddedLines, d.RemovedLines)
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
	var expectedHead int64
	var ignoreLock bool
	cmd := &cobra.Command{
		Use:   "publish <name> [dir]",
		Short: "Validate locally, then store dir's sources as the branch's new head (no DDL, no activation)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			branch := args[0]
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

			var expPtr *int64
			lock, _ := readBranchLock(dir)
			if expectedHead > 0 {
				v := expectedHead
				expPtr = &v
			} else if !ignoreLock && lock != nil && lock.Branch == branch && (lock.Ontology == "" || lock.Ontology == c.ontology) && lock.HeadVersion > 0 {
				v := lock.HeadVersion
				expPtr = &v
			}

			status, raw, err := c.do(cmd.Context(), http.MethodPost, c.url(branch, "versions"),
				publishRequest{GitCommit: gitCommit, Files: files, ExpectedHeadVersion: expPtr})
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
			// Keep .onto-branch-lock.json in sync when publishing from a pulled workspace.
			if lock != nil && lock.Branch == branch {
				hashes := make(map[string]string, len(files))
				for _, sf := range files {
					hashes[sf.Path] = sha256HexString(sf.Content)
				}
				lock.HeadVersion = pr.Version
				lock.PulledAt = time.Now().UTC()
				lock.FileHashes = hashes
				_ = writeBranchLock(dir, *lock)
			}
			if c.format == "json" {
				return writeJSON(stdout, pr)
			}
			fmt.Fprintf(stdout, "published branch %s version %d (%s)\n", branch, pr.Version, pr.Status)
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
	cmd.Flags().Int64Var(&expectedHead, "expected-head-version", 0, "optimistic concurrency guard (overrides .onto-branch-lock.json headVersion)")
	cmd.Flags().BoolVar(&ignoreLock, "ignore-lock", false, "ignore local .onto-branch-lock.json headVersion guard")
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
