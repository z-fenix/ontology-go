package agent

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// DevWorkspace enforces a strict Workspace Jail for CLI / Dev-mode file & command tools:
//   - All paths are resolved and verified via filepath.EvalSymlinks to remain inside Root.
//   - fs_edit enforces read-before-edit and produces a Unified Diff preview for human approval.
//   - bash_exec checks an explicit safe command allowlist; non-allowlisted commands require approval,
//     and destructive shell patterns are always flagged.
type DevWorkspace struct {
	Root string

	mu   sync.Mutex
	read map[string]bool // tracks files read per session ("sessionID|absPath")
}

// NewDevWorkspace creates a workspace jail rooted at root.
func NewDevWorkspace(root string) (*DevWorkspace, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(abs)
	if err != nil {
		realRoot = abs
	}
	return &DevWorkspace{Root: realRoot, read: map[string]bool{}}, nil
}

// ResolvePath verifies relPath stays strictly inside the workspace jail (preventing .. and symlink escape).
func (w *DevWorkspace) ResolvePath(relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", fmt.Errorf("path is required")
	}
	var candidate string
	if filepath.IsAbs(relPath) {
		candidate = filepath.Clean(relPath)
	} else {
		candidate = filepath.Clean(filepath.Join(w.Root, relPath))
	}
	// Resolve existing parent symlinks to prevent symlink breakout.
	checkPath := candidate
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		checkPath = resolved
	} else if parentResolved, perr := filepath.EvalSymlinks(filepath.Dir(candidate)); perr == nil {
		checkPath = filepath.Join(parentResolved, filepath.Base(candidate))
	}
	rel, err := filepath.Rel(w.Root, checkPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("WORKSPACE_JAIL_VIOLATION: path %q escapes workspace root %q", relPath, w.Root)
	}
	return checkPath, nil
}

// Read reads lines [startLine..endLine] (1-based) from a jailed file and records read-before-edit state.
func (w *DevWorkspace) Read(sessionID, relPath string, startLine, endLine int) (string, error) {
	abs, err := w.ResolvePath(relPath)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	w.read[sessionID+"|"+abs] = true
	w.mu.Unlock()

	lines := strings.Split(string(raw), "\n")
	if startLine <= 0 {
		startLine = 1
	}
	if endLine <= 0 || endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine > len(lines) {
		return fmt.Sprintf("File %s has %d lines (startLine %d out of range)", relPath, len(lines), startLine), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "File: %s (lines %d-%d of %d)\n", relPath, startLine, endLine, len(lines))
	for i := startLine; i <= endLine; i++ {
		fmt.Fprintf(&b, "%4d | %s\n", i, lines[i-1])
	}
	return b.String(), nil
}

// PreviewEdit validates read-before-edit and returns a Unified Diff without touching disk yet.
func (w *DevWorkspace) PreviewEdit(sessionID, relPath, oldStr, newStr string) (diffText string, absPath string, nextContent string, err error) {
	abs, err := w.ResolvePath(relPath)
	if err != nil {
		return "", "", "", err
	}
	w.mu.Lock()
	hasRead := w.read[sessionID+"|"+abs]
	w.mu.Unlock()
	if !hasRead {
		return "", "", "", fmt.Errorf("READ_BEFORE_EDIT_REQUIRED: must call fs_read on %q before editing", relPath)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return "", "", "", err
	}
	cur := string(raw)
	if oldStr == "" {
		return "", "", "", fmt.Errorf("old_string cannot be empty")
	}
	cnt := strings.Count(cur, oldStr)
	if cnt == 0 {
		return "", "", "", fmt.Errorf("old_string not found in %s", relPath)
	}
	if cnt > 1 {
		return "", "", "", fmt.Errorf("old_string matched %d times in %s; provide more surrounding context", cnt, relPath)
	}
	updated := strings.Replace(cur, oldStr, newStr, 1)
	return unifiedDiff(relPath, cur, updated), abs, updated, nil
}

// ApplyEdit writes validated updated content to disk.
func (w *DevWorkspace) ApplyEdit(sessionID, relPath, oldStr, newStr string) (string, error) {
	diff, abs, updated, err := w.PreviewEdit(sessionID, relPath, oldStr, newStr)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(abs, []byte(updated), 0o644); err != nil {
		return "", err
	}
	return diff, nil
}

// WriteFile writes a new or overwritten file inside the workspace jail.
func (w *DevWorkspace) WriteFile(relPath, content string) (string, error) {
	abs, err := w.ResolvePath(relPath)
	if err != nil {
		return "", err
	}
	prev := ""
	if b, err := os.ReadFile(abs); err == nil {
		prev = string(b)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		return "", err
	}
	return unifiedDiff(relPath, prev, content), nil
}

// Glob lists relative paths matching pattern inside the workspace jail (skipping .git and node_modules).
func (w *DevWorkspace) Glob(pattern string, maxResults int) ([]string, error) {
	if maxResults <= 0 {
		maxResults = 100
	}
	var out []string
	err := filepath.WalkDir(w.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			n := d.Name()
			if n == ".git" || n == "node_modules" || n == "bin" || n == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(w.Root, path)
		ok, _ := filepath.Match(pattern, filepath.Base(rel))
		if !ok {
			ok, _ = filepath.Match(pattern, rel)
		}
		if !ok && strings.Contains(pattern, "**") {
			sub := strings.ReplaceAll(pattern, "**/", "")
			ok, _ = filepath.Match(sub, filepath.Base(rel))
		}
		if ok {
			out = append(out, filepath.ToSlash(rel))
			if len(out) >= maxResults {
				return filepath.SkipAll
			}
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Grep searches UTF-8 text files inside the workspace jail matching regex pattern.
func (w *DevWorkspace) Grep(pattern, subDir string, maxHits int) ([]string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid regex: %w", err)
	}
	if maxHits <= 0 {
		maxHits = 80
	}
	base := w.Root
	if strings.TrimSpace(subDir) != "" {
		base, err = w.ResolvePath(subDir)
		if err != nil {
			return nil, err
		}
	}
	var hits []string
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			n := d.Name()
			if n == ".git" || n == "node_modules" || n == "bin" || n == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() > 512*1024 {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil || bytes.IndexByte(raw, 0) >= 0 {
			return nil
		}
		rel, _ := filepath.Rel(w.Root, path)
		for idx, line := range strings.Split(string(raw), "\n") {
			if re.MatchString(line) {
				hits = append(hits, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), idx+1, strings.TrimSpace(line)))
				if len(hits) >= maxHits {
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	return hits, err
}

var safeBashPrefixes = []string{
	"git status", "git diff", "git log", "git branch",
	"go test", "go vet", "go version", "go list",
	"./bin/ontoctl validate", "./bin/ontoctl diff", "./bin/ontoctl ddl", "./bin/ontoctl runtime list",
	"ls", "pwd", "cat ", "head ", "tail ", "wc ",
}

var dangerousBashTokens = []string{
	"rm -rf", "sudo ", "mkfs", "dd if=", "> /dev/", "chmod -R 777",
	"git push --force", "git reset --hard", "drop database", "drop schema", "curl ", "| sh", "| bash",
}

// IsSafeBashCommand reports whether cmd is read-only / explicitly allowlisted for auto_safe mode.
func IsSafeBashCommand(cmd string) bool {
	c := strings.TrimSpace(cmd)
	low := strings.ToLower(c)
	if c == "" || strings.ContainsAny(c, ";|&`$\n") {
		return false
	}
	for _, bad := range dangerousBashTokens {
		if strings.Contains(low, bad) {
			return false
		}
	}
	for _, pfx := range safeBashPrefixes {
		if strings.HasPrefix(c, pfx) {
			return true
		}
	}
	return false
}

// ExecBash executes a shell command inside WorkspaceRoot with a strict timeout.
func (w *DevWorkspace) ExecBash(ctx context.Context, cmdStr string, timeout time.Duration) (string, int, error) {
	if timeout <= 0 || timeout > 2*time.Minute {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "sh", "-c", cmdStr)
	cmd.Dir = w.Root
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			return buf.String(), -1, err
		}
	}
	return buf.String(), exitCode, nil
}

func unifiedDiff(path, before, after string) string {
	bLines := strings.Split(before, "\n")
	aLines := strings.Split(after, "\n")
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", path, path)
	// Find changed span for crisp readable diff hunk.
	start := 0
	for start < len(bLines) && start < len(aLines) && bLines[start] == aLines[start] {
		start++
	}
	bEnd, aEnd := len(bLines)-1, len(aLines)-1
	for bEnd >= start && aEnd >= start && bLines[bEnd] == aLines[aEnd] {
		bEnd--
		aEnd--
	}
	ctxStart := max(0, start-2)
	bCtxEnd := min(len(bLines)-1, bEnd+2)
	aCtxEnd := min(len(aLines)-1, aEnd+2)
	fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", ctxStart+1, max(0, bCtxEnd-ctxStart+1), ctxStart+1, max(0, aCtxEnd-ctxStart+1))
	for i := ctxStart; i < start && i < len(bLines); i++ {
		fmt.Fprintf(&out, " %s\n", bLines[i])
	}
	for i := start; i <= bEnd && i < len(bLines); i++ {
		fmt.Fprintf(&out, "-%s\n", bLines[i])
	}
	for i := start; i <= aEnd && i < len(aLines); i++ {
		fmt.Fprintf(&out, "+%s\n", aLines[i])
	}
	for i := bEnd + 1; i <= bCtxEnd && i < len(bLines); i++ {
		fmt.Fprintf(&out, " %s\n", bLines[i])
	}
	return out.String()
}
