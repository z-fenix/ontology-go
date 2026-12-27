package oms

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// StudioAuditEntry is one row in oms.studio_audit tracking Model Studio governance actions.
type StudioAuditEntry struct {
	ID        int64          `json:"id"`
	Ontology  string         `json:"ontology"`
	Branch    string         `json:"branch"`
	Action    string         `json:"action"` // BRANCH_CREATE | BRANCH_SAVE | BRANCH_EXPORT | BRANCH_MERGE | BRANCH_CLOSE
	Actor     string         `json:"actor"`
	Summary   string         `json:"summary"`
	Details   map[string]any `json:"details,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
}

// BranchFilesResponse returns the editable source files of one branch head.
type BranchFilesResponse struct {
	Ontology    string       `json:"ontology"`
	Branch      string       `json:"branch"`
	Status      string       `json:"status"`
	BaseVersion int64        `json:"baseVersion"`
	HeadVersion int64        `json:"headVersion"`
	Files       []SourceFile `json:"files"`
}

// BranchValidateResult previews compiler diagnostics, schema checks, changeset, and Blast Radius
// for candidate YAML files on a draft branch without persisting anything.
type BranchValidateResult struct {
	Valid       bool               `json:"valid"`
	Diagnostics spec.Diagnostics   `json:"diagnostics"`
	ChangeSet   spec.ChangeSet     `json:"changeset"`
	Impact      *spec.ImpactReport `json:"impact,omitempty"`
	Summary     map[string]int     `json:"summary,omitempty"`
}

// BranchExportResult holds a generated Git unified patch or tar.gz archive for a branch.
type BranchExportResult struct {
	Filename    string
	ContentType string
	Data        []byte
}

var (
	studioSchemaOnce sync.Once
	studioSchemaVal  *schemacheck.Validator
	studioSchemaErr  error
)

func getStudioSchemaValidator() (*schemacheck.Validator, error) {
	studioSchemaOnce.Do(func() {
		studioSchemaVal, studioSchemaErr = schemacheck.New()
	})
	return studioSchemaVal, studioSchemaErr
}

// InsertStudioAudit writes one governance audit row into oms.studio_audit under the tenant RLS context.
func (s *Store) InsertStudioAudit(ctx context.Context, entry StudioAuditEntry) error {
	if s == nil || s.db == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	details := entry.Details
	if details == nil {
		details = map[string]any{}
	}
	rawDetails, err := json.Marshal(details)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO oms.studio_audit (org_id, ontology, branch, action, actor, summary, details)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		orgID, entry.Ontology, entry.Branch, entry.Action, entry.Actor, entry.Summary, rawDetails); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ListStudioAudit returns recent Model Studio audit entries for an ontology in the current tenant.
func (s *Store) ListStudioAudit(ctx context.Context, ontology string, limit int) ([]StudioAuditEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT id, ontology, branch, action, actor, summary, details, created_at
FROM oms.studio_audit
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC, id DESC
LIMIT $3`, orgID, ontology, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StudioAuditEntry, 0)
	for rows.Next() {
		var e StudioAuditEntry
		var raw []byte
		if err := rows.Scan(&e.ID, &e.Ontology, &e.Branch, &e.Action, &e.Actor, &e.Summary, &raw, &e.CreatedAt); err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &e.Details)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) recordStudioAudit(ctx context.Context, ontology, branch, action, actor, summary string, details map[string]any) {
	if err := s.store.InsertStudioAudit(ctx, StudioAuditEntry{
		Ontology: ontology,
		Branch:   branch,
		Action:   action,
		Actor:    actor,
		Summary:  summary,
		Details:  details,
	}); err != nil {
		slog.Warn("studio audit write skipped", "ontology", ontology, "branch", branch, "action", action, "err", err)
	}
}

// GetBranchFiles returns the YAML source files stored at the branch's head version.
func (s *Service) GetBranchFiles(ctx context.Context, ontology, branch string) (*BranchFilesResponse, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, branch)
	}
	files, err := s.store.LoadFiles(ctx, ontology, branch, b.HeadVersion)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		files, err = s.store.LoadFiles(ctx, ontology, MainBranch, b.BaseVersion)
		if err != nil {
			return nil, err
		}
	}
	return &BranchFilesResponse{
		Ontology:    ontology,
		Branch:      b.Name,
		Status:      b.Status,
		BaseVersion: b.BaseVersion,
		HeadVersion: b.HeadVersion,
		Files:       files,
	}, nil
}

// ValidateBranchFiles compiles and JSON-schema-checks candidate files against active main without persisting.
func (s *Service) ValidateBranchFiles(ctx context.Context, ontology, branch string, files []SourceFile) (*BranchValidateResult, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, branch)
	}
	fsys := fstest.MapFS{}
	for _, f := range files {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean == "" {
			continue
		}
		fsys[clean] = &fstest.MapFile{Data: []byte(f.Content)}
	}
	loaded, ldiags := spec.LoadFS(fsys, "")
	var all spec.Diagnostics
	all = append(all, ldiags...)
	if v, verr := getStudioSchemaValidator(); verr == nil && len(loaded) > 0 {
		all = append(all, v.Check(loaded)...)
	}
	compiled, cdiags := s.compileLoadedForOrg(ctx, loaded)
	all = append(all, cdiags...)
	if compiled != nil && ontology != "" && compiled.APIName != "" && compiled.APIName != ontology {
		all = append(all, spec.Diagnostic{
			Code:     "G001",
			Severity: spec.SevError,
			Path:     "ontology.apiName",
			Message:  fmt.Sprintf("compiled ontology apiName %q must match branch ontology %q", compiled.APIName, ontology),
		})
	}
	all.Sort()

	res := &BranchValidateResult{
		Valid:       !all.HasErrors(false),
		Diagnostics: all,
	}
	if compiled != nil && res.Valid {
		res.Summary = map[string]int{
			"objectTypes":   len(compiled.ObjectTypes),
			"linkTypes":     len(compiled.LinkTypes),
			"actionTypes":   len(compiled.ActionTypes),
			"functionTypes": len(compiled.FunctionTypes),
			"objectViews":   len(compiled.ObjectViews),
			"workshopApps":  len(compiled.WorkshopApps),
		}
		if mainOnt, merr := s.store.GetActiveCompiled(ctx, ontology); merr == nil && mainOnt != nil {
			res.ChangeSet = spec.Diff(mainOnt, compiled)
			impact := spec.AnalyzeImpact(mainOnt, compiled)
			res.Impact = &impact
		}
	}
	return res, nil
}

// ExportBranch generates either a git-apply unified diff patch against active main or a tar.gz bundle of the branch YAML files.
func (s *Service) ExportBranch(ctx context.Context, ontology, branch, format, actor string) (*BranchExportResult, error) {
	b, err := s.store.GetBranch(ctx, ontology, branch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, branch)
	}
	branchFiles, err := s.store.LoadFiles(ctx, ontology, branch, b.HeadVersion)
	if err != nil {
		return nil, err
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		format = "patch"
	}
	safeBranch := strings.NewReplacer("/", "-", " ", "-", "..", "-").Replace(branch)

	switch format {
	case "patch", "diff":
		var mainFiles []SourceFile
		if active, aerr := s.store.GetActiveCompiled(ctx, ontology); aerr == nil && active != nil {
			mainFiles, _ = s.store.LoadFiles(ctx, ontology, MainBranch, active.Version)
		}
		patch := UnifiedDiffFiles(mainFiles, branchFiles)
		s.recordStudioAudit(ctx, ontology, branch, "BRANCH_EXPORT", actor,
			fmt.Sprintf("Exported unified Git patch (%d bytes)", len(patch)),
			map[string]any{"format": "patch", "headVersion": b.HeadVersion, "bytes": len(patch)})
		return &BranchExportResult{
			Filename:    fmt.Sprintf("%s-%s.patch", ontology, safeBranch),
			ContentType: "text/x-diff; charset=utf-8",
			Data:        []byte(patch),
		}, nil
	case "tar.gz", "tgz", "archive":
		data, terr := BuildSourceTarGz(ontology, branchFiles)
		if terr != nil {
			return nil, terr
		}
		s.recordStudioAudit(ctx, ontology, branch, "BRANCH_EXPORT", actor,
			fmt.Sprintf("Exported YAML archive (%d files, %d bytes)", len(branchFiles), len(data)),
			map[string]any{"format": "tar.gz", "headVersion": b.HeadVersion, "files": len(branchFiles)})
		return &BranchExportResult{
			Filename:    fmt.Sprintf("%s-%s.tar.gz", ontology, safeBranch),
			ContentType: "application/gzip",
			Data:        data,
		}, nil
	default:
		return nil, apperr.BadRequest("INVALID_FORMAT", "export format must be 'patch' or 'tar.gz', got %q", format)
	}
}

// BuildSourceTarGz packs SourceFiles deterministically into a gzip-compressed tar archive under rootDir.
func BuildSourceTarGz(rootDir string, files []SourceFile) ([]byte, error) {
	sorted := append([]SourceFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	now := time.Now().UTC()

	for _, f := range sorted {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean == "" || strings.HasPrefix(clean, "..") {
			continue
		}
		name := clean
		if rootDir != "" {
			name = path.Join(rootDir, clean)
		}
		body := []byte(f.Content)
		hdr := &tar.Header{
			Name:    name,
			Mode:    0o644,
			Size:    int64(len(body)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(body); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// UnifiedDiffFiles builds a deterministic git-apply compatible unified diff from baseFiles to headFiles.
func UnifiedDiffFiles(baseFiles, headFiles []SourceFile) string {
	baseMap := make(map[string]string, len(baseFiles))
	headMap := make(map[string]string, len(headFiles))
	pathSet := map[string]bool{}
	for _, f := range baseFiles {
		baseMap[f.Path] = f.Content
		pathSet[f.Path] = true
	}
	for _, f := range headFiles {
		headMap[f.Path] = f.Content
		pathSet[f.Path] = true
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var out strings.Builder
	for _, p := range paths {
		oldContent, hasOld := baseMap[p]
		newContent, hasNew := headMap[p]
		if hasOld && hasNew && oldContent == newContent {
			continue
		}
		oldLines := splitDiffLines(oldContent)
		newLines := splitDiffLines(newContent)

		fmt.Fprintf(&out, "diff --git a/%s b/%s\n", p, p)
		switch {
		case !hasOld:
			fmt.Fprintf(&out, "new file mode 100644\n--- /dev/null\n+++ b/%s\n", p)
			fmt.Fprintf(&out, "@@ -0,0 +1,%d @@\n", len(newLines))
			for _, l := range newLines {
				out.WriteString("+" + l + "\n")
			}
		case !hasNew:
			fmt.Fprintf(&out, "deleted file mode 100644\n--- a/%s\n+++ /dev/null\n", p)
			fmt.Fprintf(&out, "@@ -1,%d +0,0 @@\n", len(oldLines))
			for _, l := range oldLines {
				out.WriteString("-" + l + "\n")
			}
		default:
			fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", p, p)
			out.WriteString(unifiedLineDiff(oldLines, newLines))
		}
	}
	return out.String()
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// unifiedLineDiff renders a single unified hunk using LCS alignment for readable git-apply patches.
func unifiedLineDiff(a, b []string) string {
	n, m := len(a), len(b)
	// Fallback to whole-file replacement for unusually large YAML files to keep O(n*m) memory bounded.
	if n*m > 250000 {
		var sb strings.Builder
		fmt.Fprintf(&sb, "@@ -1,%d +1,%d @@\n", n, m)
		for _, l := range a {
			sb.WriteString("-" + l + "\n")
		}
		for _, l := range b {
			sb.WriteString("+" + l + "\n")
		}
		return sb.String()
	}
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var lines []string
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			lines = append(lines, " "+a[i])
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			lines = append(lines, "-"+a[i])
			i++
		default:
			lines = append(lines, "+"+b[j])
			j++
		}
	}
	for ; i < n; i++ {
		lines = append(lines, "-"+a[i])
	}
	for ; j < m; j++ {
		lines = append(lines, "+"+b[j])
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "@@ -1,%d +1,%d @@\n", n, m)
	for _, l := range lines {
		sb.WriteString(l + "\n")
	}
	return sb.String()
}

// --- HTTP Handlers ---

func (h *Handler) getBranchFiles(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.GetBranchFiles(r.Context(), chi.URLParam(r, "ont"), branchParam(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) validateBranch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Files []SourceFile `json:"files"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.svc.ValidateBranchFiles(r.Context(), chi.URLParam(r, "ont"), branchParam(r), in.Files)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) exportBranch(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	res, err := h.svc.ExportBranch(r.Context(), chi.URLParam(r, "ont"), branchParam(r), format, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", res.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", res.Filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Data)
}

func (h *Handler) listStudioAudit(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	entries, err := h.store.ListStudioAudit(r.Context(), chi.URLParam(r, "ont"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
}
