package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// ChunkSnapshot stores one traceable chunk inside an immutable media.document_version snapshot.
type ChunkSnapshot struct {
	ChunkIndex    int    `json:"chunkIndex"`
	PageNumber    int    `json:"pageNumber,omitempty"`
	SourceLocator string `json:"sourceLocator"`
	Content       string `json:"content"`
}

// DocumentVersion captures an immutable revision of a logical Media Set document.
type DocumentVersion struct {
	ID            string          `json:"id"`
	OrgID         string          `json:"orgId"`
	MediaSetID    string          `json:"mediaSetId"`
	DocumentID    string          `json:"documentId"`
	Ontology      string          `json:"ontology"`
	LogicalDocKey string          `json:"logicalDocKey"`
	VersionNum    int             `json:"versionNum"`
	Filename      string          `json:"filename"`
	ContentType   string          `json:"contentType"`
	FileExt       string          `json:"fileExt"`
	ByteSize      int64           `json:"byteSize"`
	SHA256        string          `json:"sha256"`
	PageCount     int             `json:"pageCount"`
	ChunkCount    int             `json:"chunkCount"`
	TextSnapshot  string          `json:"textSnapshot,omitempty"`
	Chunks        []ChunkSnapshot `json:"chunks,omitempty"`
	ChangeSummary string          `json:"changeSummary,omitempty"`
	UploadedBy    string          `json:"uploadedBy,omitempty"`
	CreatedAt     time.Time       `json:"createdAt"`
}

// DiffLine is one line-level diff operation between two document versions.
type DiffLine struct {
	Op      string `json:"op"` // EQUAL | ADDED | REMOVED
	OldLine int    `json:"oldLine,omitempty"`
	NewLine int    `json:"newLine,omitempty"`
	Text    string `json:"text"`
}

// ChunkDiff captures section/page-level change details between two versions.
type ChunkDiff struct {
	Status        string `json:"status"` // UNCHANGED | ADDED | REMOVED | MODIFIED
	SourceLocator string `json:"sourceLocator"`
	PageNumber    int    `json:"pageNumber,omitempty"`
	BeforeContent string `json:"beforeContent,omitempty"`
	AfterContent  string `json:"afterContent,omitempty"`
}

// DiffStats aggregates line-level and section/chunk-level change counts.
type DiffStats struct {
	AddedLines      int `json:"addedLines"`
	RemovedLines    int `json:"removedLines"`
	UnchangedLines  int `json:"unchangedLines"`
	AddedChunks     int `json:"addedChunks"`
	RemovedChunks   int `json:"removedChunks"`
	ModifiedChunks  int `json:"modifiedChunks"`
	UnchangedChunks int `json:"unchangedChunks"`
}

// DocumentDiffResult is returned by GET .../documents/{docId}/diff?from=v1&to=v2.
type DocumentDiffResult struct {
	DocumentID    string          `json:"documentId"`
	LogicalDocKey string          `json:"logicalDocKey"`
	FromVersion   DocumentVersion `json:"fromVersion"`
	ToVersion     DocumentVersion `json:"toVersion"`
	Identical     bool            `json:"identical"`
	Stats         DiffStats       `json:"stats"`
	Lines         []DiffLine      `json:"lines"`
	Chunks        []ChunkDiff     `json:"chunks"`
}

// DocumentContent carries raw bytes for authorized preview streaming and Multimodal Vision LLM input.
type DocumentContent struct {
	DocumentID  string
	Filename    string
	ContentType string
	FileExt     string
	Data        []byte
}

// ComputeDocumentDiff calculates deterministic line-level (LCS) and section/page-level diffs
// between two immutable document version snapshots.
func ComputeDocumentDiff(fromVer, toVer *DocumentVersion) *DocumentDiffResult {
	res := &DocumentDiffResult{
		DocumentID:    toVer.DocumentID,
		LogicalDocKey: toVer.LogicalDocKey,
		FromVersion:   stripHeavyVersionBodies(*fromVer),
		ToVersion:     stripHeavyVersionBodies(*toVer),
		Identical:     fromVer.SHA256 != "" && fromVer.SHA256 == toVer.SHA256 && fromVer.TextSnapshot == toVer.TextSnapshot,
		Lines:         []DiffLine{},
		Chunks:        []ChunkDiff{},
	}

	oldLines := splitLinesForDiff(fromVer.TextSnapshot)
	newLines := splitLinesForDiff(toVer.TextSnapshot)
	diffLines := computeLineDiff(oldLines, newLines)
	res.Lines = diffLines
	for _, dl := range diffLines {
		switch dl.Op {
		case "ADDED":
			res.Stats.AddedLines++
		case "REMOVED":
			res.Stats.RemovedLines++
		default:
			res.Stats.UnchangedLines++
		}
	}

	chunkDiffs := computeChunkDiff(fromVer.Chunks, toVer.Chunks)
	res.Chunks = chunkDiffs
	for _, cd := range chunkDiffs {
		switch cd.Status {
		case "ADDED":
			res.Stats.AddedChunks++
		case "REMOVED":
			res.Stats.RemovedChunks++
		case "MODIFIED":
			res.Stats.ModifiedChunks++
		default:
			res.Stats.UnchangedChunks++
		}
	}
	if res.Stats.AddedLines == 0 && res.Stats.RemovedLines == 0 && res.Stats.AddedChunks == 0 && res.Stats.RemovedChunks == 0 && res.Stats.ModifiedChunks == 0 {
		res.Identical = true
	}
	return res
}

func stripHeavyVersionBodies(v DocumentVersion) DocumentVersion {
	v.TextSnapshot = ""
	v.Chunks = nil
	return v
}

func splitLinesForDiff(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// computeLineDiff performs exact Longest Common Subsequence diff for up to 1500x1500 line matrices,
// and gracefully falls back to prefix/suffix anchored diff for ultra-large files to bound memory.
func computeLineDiff(a, b []string) []DiffLine {
	m, n := len(a), len(b)
	if m == 0 && n == 0 {
		return []DiffLine{}
	}

	// Trim common prefix and suffix first to shrink DP work dramatically.
	prefix := 0
	for prefix < m && prefix < n && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < (m-prefix) && suffix < (n-prefix) && a[m-1-suffix] == b[n-1-suffix] {
		suffix++
	}

	var out []DiffLine
	for i := 0; i < prefix; i++ {
		out = append(out, DiffLine{Op: "EQUAL", OldLine: i + 1, NewLine: i + 1, Text: a[i]})
	}

	midA := a[prefix : m-suffix]
	midB := b[prefix : n-suffix]
	ma, mb := len(midA), len(midB)

	if ma == 0 {
		for j := 0; j < mb; j++ {
			out = append(out, DiffLine{Op: "ADDED", NewLine: prefix + j + 1, Text: midB[j]})
		}
	} else if mb == 0 {
		for i := 0; i < ma; i++ {
			out = append(out, DiffLine{Op: "REMOVED", OldLine: prefix + i + 1, Text: midA[i]})
		}
	} else if ma*mb <= 2_250_000 {
		// Exact LCS DP table.
		dp := make([][]int, ma+1)
		for i := range dp {
			dp[i] = make([]int, mb+1)
		}
		for i := ma - 1; i >= 0; i-- {
			for j := mb - 1; j >= 0; j-- {
				if midA[i] == midB[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < ma && j < mb {
			if midA[i] == midB[j] {
				out = append(out, DiffLine{Op: "EQUAL", OldLine: prefix + i + 1, NewLine: prefix + j + 1, Text: midA[i]})
				i++
				j++
			} else if dp[i+1][j] >= dp[i][j+1] {
				out = append(out, DiffLine{Op: "REMOVED", OldLine: prefix + i + 1, Text: midA[i]})
				i++
			} else {
				out = append(out, DiffLine{Op: "ADDED", NewLine: prefix + j + 1, Text: midB[j]})
				j++
			}
		}
		for ; i < ma; i++ {
			out = append(out, DiffLine{Op: "REMOVED", OldLine: prefix + i + 1, Text: midA[i]})
		}
		for ; j < mb; j++ {
			out = append(out, DiffLine{Op: "ADDED", NewLine: prefix + j + 1, Text: midB[j]})
		}
	} else {
		// Large-file bounded fallback after common prefix/suffix trimming.
		for i := 0; i < ma; i++ {
			out = append(out, DiffLine{Op: "REMOVED", OldLine: prefix + i + 1, Text: midA[i]})
		}
		for j := 0; j < mb; j++ {
			out = append(out, DiffLine{Op: "ADDED", NewLine: prefix + j + 1, Text: midB[j]})
		}
	}

	for s := 0; s < suffix; s++ {
		oi := m - suffix + s
		ni := n - suffix + s
		out = append(out, DiffLine{Op: "EQUAL", OldLine: oi + 1, NewLine: ni + 1, Text: a[oi]})
	}
	return out
}

func computeChunkDiff(fromChunks, toChunks []ChunkSnapshot) []ChunkDiff {
	keyOf := func(c ChunkSnapshot, occ map[string]int) string {
		base := strings.TrimSpace(c.SourceLocator)
		if base == "" {
			base = fmt.Sprintf("chunk#%d", c.ChunkIndex)
		}
		n := occ[base]
		occ[base] = n + 1
		if n == 0 {
			return base
		}
		return fmt.Sprintf("%s#%d", base, n+1)
	}

	fromMap := map[string]ChunkSnapshot{}
	fromOrder := make([]string, 0, len(fromChunks))
	fromOcc := map[string]int{}
	for _, c := range fromChunks {
		k := keyOf(c, fromOcc)
		fromMap[k] = c
		fromOrder = append(fromOrder, k)
	}

	toMap := map[string]ChunkSnapshot{}
	toOrder := make([]string, 0, len(toChunks))
	toOcc := map[string]int{}
	for _, c := range toChunks {
		k := keyOf(c, toOcc)
		toMap[k] = c
		toOrder = append(toOrder, k)
	}

	seen := map[string]bool{}
	out := make([]ChunkDiff, 0, len(fromOrder)+len(toOrder))

	// Emit chunks in destination order first, then any removed chunks in original order.
	for _, k := range toOrder {
		seen[k] = true
		after := toMap[k]
		before, existed := fromMap[k]
		if !existed {
			out = append(out, ChunkDiff{
				Status:        "ADDED",
				SourceLocator: after.SourceLocator,
				PageNumber:    after.PageNumber,
				AfterContent:  after.Content,
			})
			continue
		}
		if strings.TrimSpace(before.Content) == strings.TrimSpace(after.Content) {
			out = append(out, ChunkDiff{
				Status:        "UNCHANGED",
				SourceLocator: after.SourceLocator,
				PageNumber:    after.PageNumber,
				BeforeContent: before.Content,
				AfterContent:  after.Content,
			})
		} else {
			out = append(out, ChunkDiff{
				Status:        "MODIFIED",
				SourceLocator: after.SourceLocator,
				PageNumber:    after.PageNumber,
				BeforeContent: before.Content,
				AfterContent:  after.Content,
			})
		}
	}
	for _, k := range fromOrder {
		if seen[k] {
			continue
		}
		before := fromMap[k]
		out = append(out, ChunkDiff{
			Status:        "REMOVED",
			SourceLocator: before.SourceLocator,
			PageNumber:    before.PageNumber,
			BeforeContent: before.Content,
		})
	}
	return out
}

// GetDocumentUnchecked fetches one Media Set document metadata record under PG 19 Tenant RLS
// without filtering by caller markings, so dual-gate callers can return 403 MEDIA_REFERENCE_ACCESS_DENIED
// instead of 404 when the document exists but caller markings are insufficient.
func (s *Store) GetDocumentUnchecked(ctx context.Context, ontology, docID string) (*Document, error) {
	orgID := tenant.OrgFrom(ctx)
	var d Document
	var metaRaw []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, media_set_id, ontology, filename, logical_doc_key, version_num, content_type, file_ext,
       byte_size, sha256, object_type, object_pk, markings, page_count, chunk_count, embedding_mode,
       status, error_message, metadata, uploaded_by, (raw_content IS NOT NULL) AS has_raw, created_at, updated_at
FROM media.document
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, ontology, docID,
		).Scan(&d.ID, &d.OrgID, &d.MediaSetID, &d.Ontology, &d.Filename, &d.LogicalDocKey, &d.VersionNum,
			&d.ContentType, &d.FileExt, &d.ByteSize, &d.SHA256, &d.ObjectType, &d.ObjectPK, &d.Markings,
			&d.PageCount, &d.ChunkCount, &d.EmbeddingMode, &d.Status, &d.ErrorMessage, &metaRaw,
			&d.UploadedBy, &d.HasRawContent, &d.CreatedAt, &d.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q not found", docID)
	}
	if err != nil {
		return nil, err
	}
	if len(metaRaw) > 0 {
		_ = json.Unmarshal(metaRaw, &d.Metadata)
	}
	return &d, nil
}

// GetDocument fetches one Media Set document metadata record if visible under callerMarks.
func (s *Store) GetDocument(ctx context.Context, ontology, docID string, callerMarks []string) (*Document, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	var d Document
	var metaRaw []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, media_set_id, ontology, filename, logical_doc_key, version_num, content_type, file_ext,
       byte_size, sha256, object_type, object_pk, markings, page_count, chunk_count, embedding_mode,
       status, error_message, metadata, uploaded_by, (raw_content IS NOT NULL) AS has_raw, created_at, updated_at
FROM media.document
WHERE org_id = $1 AND ontology = $2 AND id = $3 AND `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$4::text[]")+``,
			orgID, ontology, docID, normMarks,
		).Scan(&d.ID, &d.OrgID, &d.MediaSetID, &d.Ontology, &d.Filename, &d.LogicalDocKey, &d.VersionNum,
			&d.ContentType, &d.FileExt, &d.ByteSize, &d.SHA256, &d.ObjectType, &d.ObjectPK, &d.Markings,
			&d.PageCount, &d.ChunkCount, &d.EmbeddingMode, &d.Status, &d.ErrorMessage, &metaRaw,
			&d.UploadedBy, &d.HasRawContent, &d.CreatedAt, &d.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q not found", docID)
	}
	if err != nil {
		return nil, err
	}
	if len(metaRaw) > 0 {
		_ = json.Unmarshal(metaRaw, &d.Metadata)
	}
	return &d, nil
}

// GetDocumentContent returns the raw uploaded bytes of a document (for preview streaming and Vision LLM input)
// enforcing PG 19 Tenant RLS and CBAC Markings.
func (s *Store) GetDocumentContent(ctx context.Context, ontology, docID string, callerMarks []string) (*DocumentContent, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	var out DocumentContent
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, filename, content_type, file_ext, raw_content
FROM media.document
WHERE org_id = $1 AND ontology = $2 AND id = $3 AND `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$4::text[]")+``,
			orgID, ontology, docID, normMarks,
		).Scan(&out.DocumentID, &out.Filename, &out.ContentType, &out.FileExt, &out.Data)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q not found", docID)
	}
	if err != nil {
		return nil, err
	}
	if len(out.Data) == 0 {
		// Fall back to latest version's text_snapshot for legacy pre-backfill text documents.
		vers, verr := s.ListDocumentVersions(ctx, ontology, docID, callerMarks)
		if verr == nil && len(vers) > 0 {
			full, ferr := s.getDocumentVersionWithBody(ctx, ontology, docID, vers[0].VersionNum, callerMarks)
			if ferr == nil && full != nil && full.TextSnapshot != "" {
				out.Data = []byte(full.TextSnapshot)
				if out.ContentType == "" || out.ContentType == "application/octet-stream" {
					out.ContentType = "text/plain; charset=utf-8"
				}
			}
		}
	}
	return &out, nil
}

// ListDocumentVersions returns all immutable revision headers of a document (newest version first).
func (s *Store) ListDocumentVersions(ctx context.Context, ontology, docID string, callerMarks []string) ([]DocumentVersion, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	out := []DocumentVersion{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT v.id, v.org_id, v.media_set_id, v.document_id, v.ontology, v.logical_doc_key, v.version_num,
       v.filename, v.content_type, v.file_ext, v.byte_size, v.sha256, v.page_count, v.chunk_count,
       v.change_summary, v.uploaded_by, v.created_at
FROM media.document_version v
JOIN media.document d ON d.id = v.document_id AND d.org_id = v.org_id
WHERE v.org_id = $1 AND v.ontology = $2 AND v.document_id = $3 AND `+authz.DualModeMarkingsSQL("COALESCE(d.markings, '{}'::text[])", "$4::text[]")+`
ORDER BY v.version_num DESC`, orgID, ontology, docID, normMarks)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v DocumentVersion
			if err := rows.Scan(&v.ID, &v.OrgID, &v.MediaSetID, &v.DocumentID, &v.Ontology, &v.LogicalDocKey, &v.VersionNum,
				&v.Filename, &v.ContentType, &v.FileExt, &v.ByteSize, &v.SHA256, &v.PageCount, &v.ChunkCount,
				&v.ChangeSummary, &v.UploadedBy, &v.CreatedAt); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Store) getDocumentVersionWithBody(ctx context.Context, ontology, docID string, versionNum int, callerMarks []string) (*DocumentVersion, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	var v DocumentVersion
	var chunksRaw []byte
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT v.id, v.org_id, v.media_set_id, v.document_id, v.ontology, v.logical_doc_key, v.version_num,
       v.filename, v.content_type, v.file_ext, v.byte_size, v.sha256, v.page_count, v.chunk_count,
       v.text_snapshot, v.chunks_snapshot, v.change_summary, v.uploaded_by, v.created_at
FROM media.document_version v
JOIN media.document d ON d.id = v.document_id AND d.org_id = v.org_id
WHERE v.org_id = $1 AND v.ontology = $2 AND v.document_id = $3 AND v.version_num = $4 AND `+authz.DualModeMarkingsSQL("COALESCE(d.markings, '{}'::text[])", "$5::text[]")+``,
			orgID, ontology, docID, versionNum, normMarks,
		).Scan(&v.ID, &v.OrgID, &v.MediaSetID, &v.DocumentID, &v.Ontology, &v.LogicalDocKey, &v.VersionNum,
			&v.Filename, &v.ContentType, &v.FileExt, &v.ByteSize, &v.SHA256, &v.PageCount, &v.ChunkCount,
			&v.TextSnapshot, &chunksRaw, &v.ChangeSummary, &v.UploadedBy, &v.CreatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "DOCUMENT_VERSION_NOT_FOUND", "document %q version v%d not found", docID, versionNum)
	}
	if err != nil {
		return nil, err
	}
	if len(chunksRaw) > 0 {
		_ = json.Unmarshal(chunksRaw, &v.Chunks)
	}
	return &v, nil
}

// DiffDocumentVersions computes line-level and section/page-level Diff between fromVersion and toVersion.
// When fromVersion or toVersion are <= 0, defaults to comparing the two most recent versions.
func (s *Store) DiffDocumentVersions(ctx context.Context, ontology, docID string, fromVersion, toVersion int, callerMarks []string) (*DocumentDiffResult, error) {
	vers, err := s.ListDocumentVersions(ctx, ontology, docID, callerMarks)
	if err != nil {
		return nil, err
	}
	if len(vers) == 0 {
		return nil, apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q has no recorded versions", docID)
	}
	if toVersion <= 0 {
		toVersion = vers[0].VersionNum
	}
	if fromVersion <= 0 {
		if len(vers) >= 2 {
			fromVersion = vers[1].VersionNum
		} else {
			fromVersion = vers[0].VersionNum
		}
	}
	fromSnap, err := s.getDocumentVersionWithBody(ctx, ontology, docID, fromVersion, callerMarks)
	if err != nil {
		return nil, err
	}
	toSnap, err := s.getDocumentVersionWithBody(ctx, ontology, docID, toVersion, callerMarks)
	if err != nil {
		return nil, err
	}
	return ComputeDocumentDiff(fromSnap, toSnap), nil
}
