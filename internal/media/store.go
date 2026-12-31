package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var validMediaSetNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,63}$`)

// MediaSet is a governed collection of unstructured documents bound to an ontology.
type MediaSet struct {
	ID                 string                `json:"id"`
	OrgID              string                `json:"orgId"`
	Ontology           string                `json:"ontology"`
	APIName            string                `json:"apiName"`
	DisplayName        string                `json:"displayName"`
	Description        string                `json:"description,omitempty"`
	Markings           []string              `json:"markings,omitempty"`
	EmbeddingDim       int                   `json:"embeddingDim"`
	DocumentCount      int                   `json:"documentCount"`
	ChunkCount         int                   `json:"chunkCount"`
	S3Watch            *MediaS3WatchConfig   `json:"s3Watch,omitempty"`
	RedactionPolicy    *MediaRedactionPolicy `json:"redactionPolicy,omitempty"`
	S3WatchCursorCount int                   `json:"s3WatchCursorCount,omitempty"`
	CreatedBy          string                `json:"createdBy,omitempty"`
	CreatedAt          time.Time             `json:"createdAt"`
	UpdatedAt          time.Time             `json:"updatedAt"`
}

// CreateMediaSetRequest creates a MediaSet in the active tenant & ontology.
type CreateMediaSetRequest struct {
	APIName         string                `json:"apiName"`
	DisplayName     string                `json:"displayName,omitempty"`
	Description     string                `json:"description,omitempty"`
	Markings        []string              `json:"markings,omitempty"`
	S3Watch         *MediaS3WatchConfig   `json:"s3Watch,omitempty"`
	RedactionPolicy *MediaRedactionPolicy `json:"redactionPolicy,omitempty"`
}

// Document represents one ingested file inside a MediaSet (always pointing at the latest version).
type Document struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"orgId"`
	MediaSetID    string         `json:"mediaSetId"`
	Ontology      string         `json:"ontology"`
	Filename      string         `json:"filename"`
	LogicalDocKey string         `json:"logicalDocKey,omitempty"`
	VersionNum    int            `json:"versionNum"`
	ContentType   string         `json:"contentType"`
	FileExt       string         `json:"fileExt"`
	ByteSize      int64          `json:"byteSize"`
	SHA256        string         `json:"sha256"`
	ObjectType    string         `json:"objectType,omitempty"`
	ObjectPK      string         `json:"objectPk,omitempty"`
	Markings      []string       `json:"markings,omitempty"`
	PageCount     int            `json:"pageCount"`
	ChunkCount    int            `json:"chunkCount"`
	EmbeddingMode string         `json:"embeddingMode"`
	Status        string         `json:"status"`
	ErrorMessage  string         `json:"errorMessage,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	UploadedBy    string         `json:"uploadedBy,omitempty"`
	HasRawContent bool           `json:"hasRawContent,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// ChunkRecord is one persisted chunk row (without raw vector bytes).
type ChunkRecord struct {
	ID            string         `json:"id"`
	MediaSetID    string         `json:"mediaSetId"`
	DocumentID    string         `json:"documentId"`
	ChunkIndex    int            `json:"chunkIndex"`
	Content       string         `json:"content"`
	TokenEstimate int            `json:"tokenEstimate"`
	PageNumber    int            `json:"pageNumber,omitempty"`
	SheetName     string         `json:"sheetName,omitempty"`
	RowRange      string         `json:"rowRange,omitempty"`
	SourceLocator string         `json:"sourceLocator"`
	BBoxes        []CitationBBox `json:"bboxes,omitempty"`
	ObjectType    string         `json:"objectType,omitempty"`
	ObjectPK      string         `json:"objectPk,omitempty"`
	Markings      []string       `json:"markings,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
}

// IngestDocumentRequest carries a document upload and optional ontology object binding / version metadata.
type IngestDocumentRequest struct {
	Ontology      string
	MediaSetID    string
	Filename      string
	LogicalDocKey string
	ChangeSummary string
	ContentType   string
	Data          []byte
	ObjectType    string
	ObjectPK      string
	Markings      []string
	EmbeddingMode string
	Metadata      map[string]any
	UploadedBy    string
	CallerMarks   []string
}

// SearchRequest queries Media Set chunks via hybrid (pgvector + tsvector RRF), semantic, or keyword search.
type SearchRequest struct {
	Ontology      string   `json:"ontology,omitempty"`
	Query         string   `json:"query"`
	MediaSetID    string   `json:"mediaSetId,omitempty"`
	ObjectType    string   `json:"objectType,omitempty"`
	ObjectPK      string   `json:"objectPk,omitempty"`
	Mode          string   `json:"mode,omitempty"`          // hybrid (default) | semantic | keyword
	EmbeddingMode string   `json:"embeddingMode,omitempty"` // live | deterministic
	TopK          int      `json:"topK,omitempty"`
	CallerMarks   []string `json:"-"`
}

// ChunkHit is one ranked RAG retrieval result with traceable citation metadata.
type ChunkHit struct {
	ChunkID       string         `json:"chunkId"`
	MediaSetID    string         `json:"mediaSetId"`
	MediaSetName  string         `json:"mediaSetName"`
	DocumentID    string         `json:"documentId"`
	Filename      string         `json:"filename"`
	ChunkIndex    int            `json:"chunkIndex"`
	Content       string         `json:"content"`
	PageNumber    int            `json:"pageNumber,omitempty"`
	SheetName     string         `json:"sheetName,omitempty"`
	RowRange      string         `json:"rowRange,omitempty"`
	SourceLocator string         `json:"sourceLocator"`
	BBoxes        []CitationBBox `json:"bboxes,omitempty"`
	Citation      string         `json:"citation"`
	ObjectType    string         `json:"objectType,omitempty"`
	ObjectPK      string         `json:"objectPk,omitempty"`
	Markings      []string       `json:"markings,omitempty"`
	Score         float64        `json:"score"`
	VectorScore   float64        `json:"vectorScore,omitempty"`
	TextScore     float64        `json:"textScore,omitempty"`
}

// SearchResponse is returned by POST .../media-sets/search and search_media_chunks.
type SearchResponse struct {
	Query         string     `json:"query"`
	Mode          string     `json:"mode"`
	EmbeddingMode string     `json:"embeddingMode,omitempty"`
	Hits          []ChunkHit `json:"hits"`
}

// ObjectVisibilityCheck verifies whether the caller can view a bound ontology object (OpenFGA + Restricted View + Markings).
type ObjectVisibilityCheck func(ctx context.Context, objectType, objectPK string) (bool, error)

// Store manages Media Sets, Documents, and PgVector Chunks in PostgreSQL with strict PG 19 RLS.
type Store struct {
	Pool             *pgxpool.Pool
	Embedder         *EmbedderRouter
	Transcriber      Transcriber
	Secrets          *secrets.Provider
	Egress           *secrets.EgressStore
	S3Fetcher        S3WatchFetcher
	OntologyProvider func(ctx context.Context, ontology string) (*spec.CompiledOntology, error)
}

// NewStore builds a Media Set store.
func NewStore(pool *pgxpool.Pool, embedder *EmbedderRouter) *Store {
	if embedder == nil {
		embedder = &EmbedderRouter{DefaultMode: EmbeddingModeLive, Dim: DefaultEmbeddingDim}
	}
	return &Store{Pool: pool, Embedder: embedder}
}

// CreateMediaSet creates a new Media Set for the active tenant and ontology.
func (s *Store) CreateMediaSet(ctx context.Context, ontology, actor string, callerMarks []string, req CreateMediaSetRequest) (*MediaSet, error) {
	req.APIName = strings.TrimSpace(req.APIName)
	if !validMediaSetNameRe.MatchString(req.APIName) {
		return nil, apperr.BadRequest("INVALID_MEDIA_SET_NAME", "apiName %q must match %s", req.APIName, validMediaSetNameRe.String())
	}
	marks := authz.NormalizeMarkings(req.Markings)
	if len(marks) > 0 && !authz.SatisfiesMarkings(callerMarks, marks) {
		return nil, apperr.New(http.StatusForbidden, "MARKING_NOT_HELD", "caller must hold markings %v to assign them to a media set", marks)
	}
	if marks == nil {
		marks = []string{}
	}
	if err := ValidateS3WatchConfig(req.S3Watch); err != nil {
		return nil, err
	}
	if err := ValidateRedactionPolicy(req.RedactionPolicy); err != nil {
		return nil, err
	}
	var s3JSON, redJSON any
	if req.S3Watch != nil {
		b, _ := json.Marshal(req.S3Watch)
		s3JSON = string(b)
	}
	if req.RedactionPolicy != nil {
		b, _ := json.Marshal(req.RedactionPolicy)
		redJSON = string(b)
	}
	display := strings.TrimSpace(req.DisplayName)
	if display == "" {
		display = req.APIName
	}
	orgID := tenant.OrgFrom(ctx)
	id := "ms_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	dim := s.Embedder.Dimensions()
	var out MediaSet
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var outS3Raw, outRedRaw []byte
		if err := tx.QueryRow(ctx, `
INSERT INTO media.media_set (id, org_id, ontology, api_name, display_name, description, markings, embedding_dim, s3_watch, redaction_policy, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10::jsonb, $11)
RETURNING id, org_id, ontology, api_name, display_name, description, markings, embedding_dim, s3_watch, redaction_policy, created_by, created_at, updated_at`,
			id, orgID, ontology, req.APIName, display, strings.TrimSpace(req.Description), marks, dim, s3JSON, redJSON, actor,
		).Scan(&out.ID, &out.OrgID, &out.Ontology, &out.APIName, &out.DisplayName, &out.Description,
			&out.Markings, &out.EmbeddingDim, &outS3Raw, &outRedRaw, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		unmarshalMediaSetPolicies(&out, outS3Raw, outRedRaw)
		return nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return nil, apperr.New(http.StatusConflict, "MEDIA_SET_EXISTS", "media set %q already exists in ontology %q", req.APIName, ontology)
		}
		return nil, err
	}
	return &out, nil
}

// ListMediaSets returns all Media Sets in the active tenant & ontology visible under callerMarks.
func (s *Store) ListMediaSets(ctx context.Context, ontology string, callerMarks []string) ([]MediaSet, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	out := []MediaSet{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT ms.id, ms.org_id, ms.ontology, ms.api_name, ms.display_name, ms.description, ms.markings, ms.embedding_dim,
       ms.s3_watch, ms.redaction_policy, ms.created_by, ms.created_at, ms.updated_at,
       COALESCE((SELECT count(*) FROM media.document d WHERE d.media_set_id = ms.id AND d.org_id = ms.org_id), 0) AS doc_count,
       COALESCE((SELECT count(*) FROM media.chunk c WHERE c.media_set_id = ms.id AND c.org_id = ms.org_id), 0) AS chunk_count,
       COALESCE((SELECT count(*) FROM media.s3_watch_cursor w WHERE w.media_set_id = ms.id AND w.org_id = ms.org_id), 0) AS cursor_count
FROM media.media_set ms
WHERE ms.org_id = $1 AND ms.ontology = $2 AND `+authz.DualModeMarkingsSQL("COALESCE(ms.markings, '{}'::text[])", "$3::text[]")+`
ORDER BY ms.created_at DESC`, orgID, ontology, normMarks)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ms MediaSet
			var s3Raw, redRaw []byte
			if err := rows.Scan(&ms.ID, &ms.OrgID, &ms.Ontology, &ms.APIName, &ms.DisplayName, &ms.Description,
				&ms.Markings, &ms.EmbeddingDim, &s3Raw, &redRaw, &ms.CreatedBy, &ms.CreatedAt, &ms.UpdatedAt,
				&ms.DocumentCount, &ms.ChunkCount, &ms.S3WatchCursorCount); err != nil {
				return err
			}
			unmarshalMediaSetPolicies(&ms, s3Raw, redRaw)
			out = append(out, ms)
		}
		return rows.Err()
	})
	return out, err
}

// GetMediaSet loads one Media Set by id or api_name for the active tenant and ontology.
func (s *Store) GetMediaSet(ctx context.Context, ontology, mediaSetID string) (*MediaSet, error) {
	orgID := tenant.OrgFrom(ctx)
	var ms MediaSet
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var s3Raw, redRaw []byte
		err := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, api_name, display_name, description, markings, embedding_dim,
       s3_watch, redaction_policy, created_by, created_at, updated_at,
       COALESCE((SELECT count(*) FROM media.s3_watch_cursor w WHERE w.media_set_id = media.media_set.id AND w.org_id = media.media_set.org_id), 0) AS cursor_count
FROM media.media_set
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)`,
			orgID, ontology, mediaSetID).Scan(
			&ms.ID, &ms.OrgID, &ms.Ontology, &ms.APIName, &ms.DisplayName, &ms.Description,
			&ms.Markings, &ms.EmbeddingDim, &s3Raw, &redRaw, &ms.CreatedBy, &ms.CreatedAt, &ms.UpdatedAt, &ms.S3WatchCursorCount)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", mediaSetID)
		}
		if err != nil {
			return err
		}
		unmarshalMediaSetPolicies(&ms, s3Raw, redRaw)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &ms, nil
}

// DeleteMediaSet deletes a Media Set and cascades to its documents and chunks unless any document is still
// referenced by an active object's `mediaReference` property (409 MEDIA_DOCUMENT_REFERENCED).
func (s *Store) DeleteMediaSet(ctx context.Context, ontology, mediaSetID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var resolvedID string
		if err := tx.QueryRow(ctx, `
SELECT id FROM media.media_set
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)`,
			orgID, ontology, mediaSetID).Scan(&resolvedID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", mediaSetID)
			}
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id FROM media.document
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3`, orgID, ontology, resolvedID)
		if err != nil {
			return err
		}
		var docIDs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			docIDs = append(docIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(docIDs) > 0 {
			if err := s.checkDocumentsNotReferenced(ctx, tx, orgID, ontology, docIDs); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `DELETE FROM media.media_set WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, ontology, resolvedID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", mediaSetID)
		}
		return nil
	})
}

// IngestDocument extracts text, chunks with page/sheet locators, computes embeddings (live or explicit deterministic),
// and persists media.document + media.chunk rows with pgvector(1024) HNSW indexing.
func (s *Store) IngestDocument(ctx context.Context, req IngestDocumentRequest) (*Document, error) {
	req.Filename = strings.TrimSpace(req.Filename)
	if req.Filename == "" {
		return nil, apperr.BadRequest("INVALID_FILENAME", "filename is required")
	}

	isAudio := IsAudioExt(resolveFileExt(req.Filename, req.ContentType))
	if isAudio && (s.Transcriber == nil || !s.Transcriber.Configured()) {
		return nil, ErrAudioNotConfigured
	}

	emb, effectiveMode, err := s.Embedder.Resolve(req.EmbeddingMode)
	if err != nil {
		return nil, err
	}

	var extracted *ExtractionResult
	if isAudio {
		extracted, err = s.Transcriber.Transcribe(ctx, req.Filename, req.ContentType, req.Data)
		if err != nil {
			return nil, err
		}
	} else {
		extracted, err = ExtractDocument(req.Filename, req.ContentType, req.Data)
		if err != nil {
			var ae *apperr.Error
			if errors.As(err, &ae) {
				return nil, ae
			}
			return nil, apperr.BadRequest("DOCUMENT_EXTRACT_FAILED", "%v", err)
		}
	}

	// Load MediaSet redactionPolicy before embedding so PII is deterministically scrubbed
	// prior to vector/full-text indexing and chunk persistence (raw file stays Markings/428-governed).
	var msRedactionPolicy *MediaRedactionPolicy
	if msInfo, msErr := s.GetMediaSet(ctx, req.Ontology, req.MediaSetID); msErr == nil && msInfo != nil {
		msRedactionPolicy = msInfo.RedactionPolicy
	}
	piiRedactedCount := 0
	if !msRedactionPolicy.IsEmpty() {
		extracted.Chunks, piiRedactedCount = RedactChunks(extracted.Chunks, msRedactionPolicy)
	}

	// Embed chunks in batches of 32.
	texts := make([]string, len(extracted.Chunks))
	for i, c := range extracted.Chunks {
		texts[i] = c.Content
	}
	vectors := make([][]float32, len(texts))
	const batchSize = 32
	for i := 0; i < len(texts); i += batchSize {
		end := i + batchSize
		if end > len(texts) {
			end = len(texts)
		}
		vecs, eerr := emb.Embed(ctx, texts[i:end])
		if eerr != nil {
			return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "failed to embed document chunks: %v", eerr)
		}
		for j, v := range vecs {
			vectors[i+j] = padOrTrimVector(v, s.Embedder.Dimensions())
		}
	}

	sum := sha256.Sum256(req.Data)
	digest := hex.EncodeToString(sum[:])
	orgID := tenant.OrgFrom(ctx)
	logicalKey := strings.TrimSpace(req.LogicalDocKey)
	if logicalKey == "" {
		logicalKey = req.Filename
	}
	metaMap := map[string]any{}
	for k, v := range req.Metadata {
		metaMap[k] = v
	}
	if extracted.IsImage {
		metaMap["isImage"] = true
		if extracted.ImageWidth > 0 && extracted.ImageHeight > 0 {
			metaMap["imageWidth"] = extracted.ImageWidth
			metaMap["imageHeight"] = extracted.ImageHeight
		}
	}
	if extracted.NeedsVisionOCR {
		metaMap["needsVisionOCR"] = true
	}
	if extracted.IsAudio {
		metaMap["isAudio"] = true
		if extracted.AudioDurationSec > 0 {
			metaMap["audioDurationSec"] = extracted.AudioDurationSec
		}
		if extracted.AudioLanguage != "" {
			metaMap["audioLanguage"] = extracted.AudioLanguage
		}
		if extracted.AudioModel != "" {
			metaMap["asrModel"] = extracted.AudioModel
		}
	}
	if piiRedactedCount > 0 {
		metaMap["piiRedactedCount"] = piiRedactedCount
	}
	metaJSON := []byte("{}")
	if len(metaMap) > 0 {
		if b, merr := json.Marshal(metaMap); merr == nil {
			metaJSON = b
		}
	}
	ct := strings.TrimSpace(req.ContentType)
	if ct == "" {
		ct = inferContentType(extracted.FileExt)
	}
	// Preserve raw bytes (up to 10 MiB) for inline browser preview and Vision LLM multimodal inference.
	const maxInlineRawBytes = 10 << 20
	var rawContent []byte
	if len(req.Data) <= maxInlineRawBytes {
		rawContent = req.Data
	}

	chunkSnaps := make([]ChunkSnapshot, len(extracted.Chunks))
	for i, ch := range extracted.Chunks {
		chunkSnaps[i] = ChunkSnapshot{
			ChunkIndex:    ch.ChunkIndex,
			PageNumber:    ch.PageNumber,
			SourceLocator: ch.SourceLocator,
			Content:       ch.Content,
		}
	}
	chunksSnapJSON, _ := json.Marshal(chunkSnaps)

	var out Document
	var outMetaRaw []byte
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var resolvedMSID string
		var msMarks []string
		err := tx.QueryRow(ctx, `
SELECT id, markings FROM media.media_set
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)`,
			orgID, req.Ontology, req.MediaSetID).Scan(&resolvedMSID, &msMarks)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", req.MediaSetID)
		}
		if err != nil {
			return err
		}
		effectiveMarks := authz.UnionMarkings(msMarks, req.Markings)
		if len(effectiveMarks) > 0 && !authz.SatisfiesMarkings(req.CallerMarks, effectiveMarks) {
			return apperr.New(http.StatusForbidden, "MARKING_NOT_HELD", "caller lacks required markings %v", effectiveMarks)
		}
		if effectiveMarks == nil {
			effectiveMarks = []string{}
		}

		// Check if a logical document with the same logical_doc_key already exists in this Media Set.
		var existingDocID string
		var existingVer int
		err = tx.QueryRow(ctx, `
SELECT id, version_num FROM media.document
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3 AND logical_doc_key = $4
ORDER BY version_num DESC LIMIT 1`,
			orgID, req.Ontology, resolvedMSID, logicalKey).Scan(&existingDocID, &existingVer)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		var docID string
		versionNum := 1
		if existingDocID != "" {
			docID = existingDocID
			versionNum = existingVer + 1
			// Update document head to latest revision and refresh indexed chunks.
			if err := tx.QueryRow(ctx, `
UPDATE media.document
SET filename = $4, content_type = $5, file_ext = $6, byte_size = $7, sha256 = $8,
    object_type = COALESCE(NULLIF($9, ''), object_type),
    object_pk = COALESCE(NULLIF($10, ''), object_pk),
    markings = $11, page_count = $12, chunk_count = $13, embedding_mode = $14,
    status = 'INDEXED', error_message = '', metadata = $15::jsonb, uploaded_by = $16,
    version_num = $17, raw_content = $18, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING id, org_id, media_set_id, ontology, filename, logical_doc_key, version_num, content_type, file_ext,
          byte_size, sha256, object_type, object_pk, markings, page_count, chunk_count, embedding_mode,
          status, error_message, metadata, uploaded_by, (raw_content IS NOT NULL), created_at, updated_at`,
				orgID, req.Ontology, docID, req.Filename, ct, extracted.FileExt, int64(len(req.Data)), digest,
				strings.TrimSpace(req.ObjectType), strings.TrimSpace(req.ObjectPK), effectiveMarks,
				extracted.PageCount, len(extracted.Chunks), effectiveMode, string(metaJSON), req.UploadedBy,
				versionNum, rawContent,
			).Scan(&out.ID, &out.OrgID, &out.MediaSetID, &out.Ontology, &out.Filename, &out.LogicalDocKey, &out.VersionNum,
				&out.ContentType, &out.FileExt, &out.ByteSize, &out.SHA256, &out.ObjectType, &out.ObjectPK, &out.Markings,
				&out.PageCount, &out.ChunkCount, &out.EmbeddingMode, &out.Status, &out.ErrorMessage, &outMetaRaw,
				&out.UploadedBy, &out.HasRawContent, &out.CreatedAt, &out.UpdatedAt); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM media.chunk WHERE org_id = $1 AND document_id = $2`, orgID, docID); err != nil {
				return err
			}
		} else {
			docID = "doc_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
			if err := tx.QueryRow(ctx, `
INSERT INTO media.document
  (id, org_id, media_set_id, ontology, filename, logical_doc_key, version_num, content_type, file_ext,
   byte_size, sha256, object_type, object_pk, markings, page_count, chunk_count, embedding_mode, status,
   metadata, uploaded_by, raw_content)
VALUES ($1, $2, $3, $4, $5, $6, 1, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, 'INDEXED', $17::jsonb, $18, $19)
RETURNING id, org_id, media_set_id, ontology, filename, logical_doc_key, version_num, content_type, file_ext,
          byte_size, sha256, object_type, object_pk, markings, page_count, chunk_count, embedding_mode,
          status, error_message, metadata, uploaded_by, (raw_content IS NOT NULL), created_at, updated_at`,
				docID, orgID, resolvedMSID, req.Ontology, req.Filename, logicalKey, ct, extracted.FileExt,
				int64(len(req.Data)), digest, strings.TrimSpace(req.ObjectType), strings.TrimSpace(req.ObjectPK),
				effectiveMarks, extracted.PageCount, len(extracted.Chunks), effectiveMode, string(metaJSON),
				req.UploadedBy, rawContent,
			).Scan(&out.ID, &out.OrgID, &out.MediaSetID, &out.Ontology, &out.Filename, &out.LogicalDocKey, &out.VersionNum,
				&out.ContentType, &out.FileExt, &out.ByteSize, &out.SHA256, &out.ObjectType, &out.ObjectPK, &out.Markings,
				&out.PageCount, &out.ChunkCount, &out.EmbeddingMode, &out.Status, &out.ErrorMessage, &outMetaRaw,
				&out.UploadedBy, &out.HasRawContent, &out.CreatedAt, &out.UpdatedAt); err != nil {
				return err
			}
		}

		// Record immutable version snapshot for cross-version timeline and Diff.
		verID := "dver_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		changeSummary := strings.TrimSpace(req.ChangeSummary)
		if changeSummary == "" {
			if versionNum == 1 {
				changeSummary = "Initial upload"
			} else {
				changeSummary = fmt.Sprintf("Revision v%d", versionNum)
			}
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO media.document_version
  (id, org_id, media_set_id, document_id, ontology, logical_doc_key, version_num, filename,
   content_type, file_ext, byte_size, sha256, page_count, chunk_count, text_snapshot,
   chunks_snapshot, change_summary, uploaded_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16::jsonb, $17, $18)`,
			verID, orgID, resolvedMSID, docID, req.Ontology, logicalKey, versionNum, req.Filename,
			ct, extracted.FileExt, int64(len(req.Data)), digest, extracted.PageCount, len(extracted.Chunks),
			extracted.FullText, string(chunksSnapJSON), changeSummary, req.UploadedBy,
		); err != nil {
			return err
		}

		for i, ch := range extracted.Chunks {
			cid := "chk_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
			vec := pgvector.NewVector(vectors[i])
			bboxJSON := []byte("[]")
			if len(ch.BBoxes) > 0 {
				if b, berr := json.Marshal(ch.BBoxes); berr == nil {
					bboxJSON = b
				}
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO media.chunk
  (id, org_id, media_set_id, document_id, ontology, chunk_index, content, token_estimate,
   page_number, sheet_name, row_range, source_locator, bbox_json, object_type, object_pk, markings, embedding)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15, $16, $17)`,
				cid, orgID, resolvedMSID, docID, req.Ontology, ch.ChunkIndex, ch.Content, ch.TokenEstimate,
				ch.PageNumber, ch.SheetName, ch.RowRange, ch.SourceLocator, string(bboxJSON),
				out.ObjectType, out.ObjectPK, effectiveMarks, vec,
			); err != nil {
				return err
			}
		}
		_, _ = tx.Exec(ctx, `UPDATE media.media_set SET updated_at = now() WHERE id = $1 AND org_id = $2`, resolvedMSID, orgID)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(outMetaRaw) > 0 {
		_ = json.Unmarshal(outMetaRaw, &out.Metadata)
	}
	return &out, nil
}

// ListDocuments returns documents in a Media Set (optionally filtered by bound objectType/objectPK).
func (s *Store) ListDocuments(ctx context.Context, ontology, mediaSetID, objectType, objectPK string, callerMarks []string) ([]Document, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	out := []Document{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT d.id, d.org_id, d.media_set_id, d.ontology, d.filename, d.logical_doc_key, d.version_num,
       d.content_type, d.file_ext, d.byte_size, d.sha256, d.object_type, d.object_pk, d.markings,
       d.page_count, d.chunk_count, d.embedding_mode, d.status, d.error_message,
       d.metadata, d.uploaded_by, (d.raw_content IS NOT NULL), d.created_at, d.updated_at
FROM media.document d
JOIN media.media_set ms ON ms.id = d.media_set_id AND ms.org_id = d.org_id
WHERE d.org_id = $1 AND d.ontology = $2
  AND ($3 = '' OR d.media_set_id = $3 OR ms.api_name = $3)
  AND ($4 = '' OR d.object_type = $4)
  AND ($5 = '' OR d.object_pk = $5)
  AND `+authz.DualModeMarkingsSQL("COALESCE(d.markings, '{}'::text[])", "$6::text[]")+`
ORDER BY d.updated_at DESC, d.created_at DESC`, orgID, ontology, mediaSetID, objectType, objectPK, normMarks)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d Document
			var metaRaw []byte
			if err := rows.Scan(&d.ID, &d.OrgID, &d.MediaSetID, &d.Ontology, &d.Filename, &d.LogicalDocKey, &d.VersionNum,
				&d.ContentType, &d.FileExt, &d.ByteSize, &d.SHA256, &d.ObjectType, &d.ObjectPK, &d.Markings,
				&d.PageCount, &d.ChunkCount, &d.EmbeddingMode, &d.Status, &d.ErrorMessage, &metaRaw,
				&d.UploadedBy, &d.HasRawContent, &d.CreatedAt, &d.UpdatedAt); err != nil {
				return err
			}
			if len(metaRaw) > 0 {
				_ = json.Unmarshal(metaRaw, &d.Metadata)
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// ListChunks returns ordered chunks for a document if visible under callerMarks.
func (s *Store) ListChunks(ctx context.Context, ontology, documentID string, callerMarks []string) ([]ChunkRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(callerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	out := []ChunkRecord{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, media_set_id, document_id, chunk_index, content, token_estimate,
       page_number, sheet_name, row_range, source_locator, bbox_json, object_type, object_pk, markings, created_at
FROM media.chunk
WHERE org_id = $1 AND ontology = $2 AND document_id = $3 AND `+authz.DualModeMarkingsSQL("COALESCE(markings, '{}'::text[])", "$4::text[]")+`
ORDER BY chunk_index ASC`, orgID, ontology, documentID, normMarks)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c ChunkRecord
			var bboxRaw []byte
			if err := rows.Scan(&c.ID, &c.MediaSetID, &c.DocumentID, &c.ChunkIndex, &c.Content, &c.TokenEstimate,
				&c.PageNumber, &c.SheetName, &c.RowRange, &c.SourceLocator, &bboxRaw, &c.ObjectType, &c.ObjectPK, &c.Markings, &c.CreatedAt); err != nil {
				return err
			}
			if len(bboxRaw) > 0 {
				_ = json.Unmarshal(bboxRaw, &c.BBoxes)
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// DeleteDocument removes one document and cascades to its chunks unless an active ontology object still
// references it via a `mediaReference` property (409 MEDIA_DOCUMENT_REFERENCED).
func (s *Store) DeleteDocument(ctx context.Context, ontology, docID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM media.document WHERE org_id = $1 AND ontology = $2 AND id = $3)`,
			orgID, ontology, docID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q not found", docID)
		}
		if err := s.checkDocumentsNotReferenced(ctx, tx, orgID, ontology, []string{docID}); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM media.document WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, docID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "document %q not found", docID)
		}
		return nil
	})
}

func (s *Store) resolveOntologyForRefCheck(ctx context.Context, tx pgx.Tx, orgID, ontology string) (*spec.CompiledOntology, error) {
	if s.OntologyProvider != nil {
		if ont, err := s.OntologyProvider(ctx, ontology); err == nil && ont != nil {
			return ont, nil
		}
	}
	var raw []byte
	err := tx.QueryRow(ctx, `
SELECT v.compiled
FROM oms.ontology o
JOIN oms.ontology_version v
  ON v.org_id = o.org_id AND v.ontology = o.api_name AND v.branch = 'main' AND v.version = o.active_version
WHERE o.api_name = $2 AND o.org_id IN ($1, 'default')
ORDER BY CASE WHEN o.org_id = $1 THEN 0 ELSE 1 END
LIMIT 1`, orgID, ontology).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var ont spec.CompiledOntology
	if err := json.Unmarshal(raw, &ont); err != nil {
		return nil, err
	}
	return &ont, nil
}

func (s *Store) checkDocumentsNotReferenced(ctx context.Context, tx pgx.Tx, orgID, ontology string, docIDs []string) error {
	if len(docIDs) == 0 {
		return nil
	}
	ont, err := s.resolveOntologyForRefCheck(ctx, tx, orgID, ontology)
	if err != nil || ont == nil {
		return err
	}
	for _, ot := range ont.ObjectTypes {
		if ot == nil || !ot.HasMaterializedTable() || strings.TrimSpace(ot.TableName) == "" {
			continue
		}
		var refProps []*spec.Property
		for _, pn := range ot.PropertyOrder {
			pr := ot.Properties[pn]
			if pr == nil || pr.IsDerived() {
				continue
			}
			if pr.Type.Base == spec.TMediaReference || (pr.Type.Base == spec.TArray && pr.Type.Elem != nil && pr.Type.Elem.Base == spec.TMediaReference) {
				refProps = append(refProps, pr)
			}
		}
		if len(refProps) == 0 {
			continue
		}
		var regclass *string
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1)::text`, ot.TableName).Scan(&regclass); err != nil || regclass == nil {
			continue
		}
		tblParts := strings.SplitN(ot.TableName, ".", 2)
		var tblIdent string
		if len(tblParts) == 2 {
			tblIdent = pgx.Identifier{tblParts[0], tblParts[1]}.Sanitize()
		} else {
			tblIdent = pgx.Identifier{"obj", ot.TableName}.Sanitize()
		}
		for _, pr := range refProps {
			colIdent := pgx.Identifier{spec.ToSnake(pr.APIName)}.Sanitize()
			var hitPK, hitDocID string
			var q string
			if pr.Type.Base == spec.TMediaReference {
				q = fmt.Sprintf(`
SELECT "_pk", %[2]s->>'documentId'
FROM %[1]s
WHERE "_org_id" = $1 AND NOT "_deleted"
  AND %[2]s IS NOT NULL
  AND %[2]s->>'documentId' = ANY($2)
  AND COALESCE((%[2]s->>'_erased')::boolean, false) = false
LIMIT 1`, tblIdent, colIdent)
			} else {
				q = fmt.Sprintf(`
SELECT "_pk", elem->>'documentId'
FROM %[1]s, jsonb_array_elements(%[2]s) elem
WHERE "_org_id" = $1 AND NOT "_deleted"
  AND %[2]s IS NOT NULL
  AND elem->>'documentId' = ANY($2)
  AND COALESCE((elem->>'_erased')::boolean, false) = false
LIMIT 1`, tblIdent, colIdent)
			}
			err := tx.QueryRow(ctx, q, orgID, docIDs).Scan(&hitPK, &hitDocID)
			if err == nil && hitPK != "" {
				return apperr.Conflict("MEDIA_DOCUMENT_REFERENCED",
					"media document %q is still referenced by active object %s/%s.%s; unbind via action or run compliance erasure first",
					hitDocID, ot.APIName, hitPK, pr.APIName).WithDetails(map[string]any{
					"documentId": hitDocID,
					"objectType": ot.APIName,
					"pk":         hitPK,
					"property":   pr.APIName,
				})
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
	}
	return nil
}

// SearchChunks runs permission-filtered pgvector HNSW semantic, keyword, or hybrid RRF search
// across Media Set chunks, enforcing PG 19 Tenant RLS, CBAC Markings, and bound-object visibility.
func (s *Store) SearchChunks(ctx context.Context, req SearchRequest, checkVisible ObjectVisibilityCheck) (*SearchResponse, error) {
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		return nil, apperr.BadRequest("INVALID_QUERY", "query must not be empty")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "hybrid"
	}
	if mode != "hybrid" && mode != "semantic" && mode != "keyword" {
		return nil, apperr.BadRequest("INVALID_SEARCH_MODE", "mode must be hybrid, semantic, or keyword")
	}
	topK := req.TopK
	if topK <= 0 {
		topK = 8
	}
	if topK > 50 {
		topK = 50
	}

	var qVec pgvector.Vector
	effectiveEmbMode := ""
	if mode == "hybrid" || mode == "semantic" {
		emb, em, err := s.Embedder.Resolve(req.EmbeddingMode)
		if err != nil {
			return nil, err
		}
		effectiveEmbMode = em
		vecs, err := emb.Embed(ctx, []string{req.Query})
		if err != nil {
			return nil, apperr.New(http.StatusBadGateway, "EMBEDDING_FAILED", "failed to embed query: %v", err)
		}
		qVec = pgvector.NewVector(padOrTrimVector(vecs[0], s.Embedder.Dimensions()))
	}

	orgID := tenant.OrgFrom(ctx)
	normMarks := authz.NormalizeMarkings(req.CallerMarks)
	if normMarks == nil {
		normMarks = []string{}
	}
	fetchLimit := topK * 4
	if fetchLimit < 30 {
		fetchLimit = 30
	}

	type rawHit struct {
		hit ChunkHit
	}
	byID := map[string]*ChunkHit{}
	vecRank := map[string]int{}
	txtRank := map[string]int{}

	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if mode == "hybrid" || mode == "semantic" {
			// The HNSW index knows no filter: read it until enough of its hits qualify.
			if _, err := tx.Exec(ctx, `SET LOCAL hnsw.iterative_scan = strict_order`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `
SELECT c.id, c.media_set_id, ms.api_name, c.document_id, d.filename, c.chunk_index, c.content,
       c.page_number, c.sheet_name, c.row_range, c.source_locator, c.bbox_json, c.object_type, c.object_pk, c.markings,
       GREATEST(0.0, 1.0 - (c.embedding <=> $1)) AS vec_score
FROM media.chunk c
JOIN media.document d ON d.id = c.document_id AND d.org_id = c.org_id
JOIN media.media_set ms ON ms.id = c.media_set_id AND ms.org_id = c.org_id
WHERE c.org_id = $2 AND c.ontology = $3
  AND ($4 = '' OR c.media_set_id = $4 OR ms.api_name = $4)
  AND ($5 = '' OR c.object_type = $5)
  AND ($6 = '' OR c.object_pk = $6)
  AND `+authz.DualModeMarkingsSQL("COALESCE(c.markings, '{}'::text[])", "$7::text[]")+`
  AND c.embedding IS NOT NULL AND d.embedding_mode = $9
ORDER BY c.embedding <=> $1 ASC
LIMIT $8`, qVec, orgID, req.Ontology, req.MediaSetID, req.ObjectType, req.ObjectPK, normMarks, fetchLimit, effectiveEmbMode)
			if err != nil {
				return err
			}
			defer rows.Close()
			rank := 0
			for rows.Next() {
				var h ChunkHit
				var bboxRaw []byte
				if err := rows.Scan(&h.ChunkID, &h.MediaSetID, &h.MediaSetName, &h.DocumentID, &h.Filename, &h.ChunkIndex, &h.Content,
					&h.PageNumber, &h.SheetName, &h.RowRange, &h.SourceLocator, &bboxRaw, &h.ObjectType, &h.ObjectPK, &h.Markings, &h.VectorScore); err != nil {
					return err
				}
				if len(bboxRaw) > 0 {
					_ = json.Unmarshal(bboxRaw, &h.BBoxes)
				}
				h.Citation = formatCitation(h.Filename, h.SourceLocator)
				rank++
				vecRank[h.ChunkID] = rank
				cp := h
				byID[h.ChunkID] = &cp
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		if mode == "hybrid" || mode == "keyword" {
			likePat := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(req.Query) + "%"
			rows, err := tx.Query(ctx, `
SELECT c.id, c.media_set_id, ms.api_name, c.document_id, d.filename, c.chunk_index, c.content,
       c.page_number, c.sheet_name, c.row_range, c.source_locator, c.bbox_json, c.object_type, c.object_pk, c.markings,
       (ts_rank_cd(c.tsv, plainto_tsquery('simple', $1)) + CASE WHEN c.content ILIKE $8 ESCAPE '\' THEN 0.5 ELSE 0.0 END) AS txt_score
FROM media.chunk c
JOIN media.document d ON d.id = c.document_id AND d.org_id = c.org_id
JOIN media.media_set ms ON ms.id = c.media_set_id AND ms.org_id = c.org_id
WHERE c.org_id = $2 AND c.ontology = $3
  AND ($4 = '' OR c.media_set_id = $4 OR ms.api_name = $4)
  AND ($5 = '' OR c.object_type = $5)
  AND ($6 = '' OR c.object_pk = $6)
  AND `+authz.DualModeMarkingsSQL("COALESCE(c.markings, '{}'::text[])", "$7::text[]")+`
  AND (c.tsv @@ plainto_tsquery('simple', $1) OR c.content ILIKE $8 ESCAPE '\')
ORDER BY txt_score DESC, c.chunk_index ASC
LIMIT $9`, req.Query, orgID, req.Ontology, req.MediaSetID, req.ObjectType, req.ObjectPK, normMarks, likePat, fetchLimit)
			if err != nil {
				return err
			}
			defer rows.Close()
			rank := 0
			for rows.Next() {
				var h ChunkHit
				var bboxRaw []byte
				if err := rows.Scan(&h.ChunkID, &h.MediaSetID, &h.MediaSetName, &h.DocumentID, &h.Filename, &h.ChunkIndex, &h.Content,
					&h.PageNumber, &h.SheetName, &h.RowRange, &h.SourceLocator, &bboxRaw, &h.ObjectType, &h.ObjectPK, &h.Markings, &h.TextScore); err != nil {
					return err
				}
				if len(bboxRaw) > 0 {
					_ = json.Unmarshal(bboxRaw, &h.BBoxes)
				}
				h.Citation = formatCitation(h.Filename, h.SourceLocator)
				rank++
				txtRank[h.ChunkID] = rank
				if existing, ok := byID[h.ChunkID]; ok {
					existing.TextScore = h.TextScore
				} else {
					cp := h
					byID[h.ChunkID] = &cp
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Score fusion (pure vector, pure text, or weighted cosine + RRF for hybrid).
	const rrfK = 60.0
	candidates := make([]ChunkHit, 0, len(byID))
	for id, h := range byID {
		switch mode {
		case "semantic":
			h.Score = h.VectorScore
		case "keyword":
			h.Score = h.TextScore
		default:
			var rrf float64
			if vr, ok := vecRank[id]; ok {
				rrf += 1.0 / (rrfK + float64(vr))
			}
			if tr, ok := txtRank[id]; ok {
				rrf += 1.0 / (rrfK + float64(tr))
			}
			// Combine normalized RRF with cosine similarity so UI scores are intuitive in [0, 1].
			h.Score = rrf*30.0*0.5 + h.VectorScore*0.5
			if h.TextScore > 0 {
				h.Score += 0.15
			}
			if h.Score > 1.0 {
				h.Score = 1.0
			}
		}
		candidates = append(candidates, *h)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Score != candidates[j].Score {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].ChunkID < candidates[j].ChunkID
	})

	// Enforce bound ontology object visibility (OpenFGA + Restricted View + Markings) and
	// defensive MediaSet PII redaction on every returned RAG snippet.
	visCache := map[string]bool{}
	polCache := map[string]*MediaRedactionPolicy{}
	hits := make([]ChunkHit, 0, topK)
	for _, cand := range candidates {
		if cand.ObjectType != "" && cand.ObjectPK != "" && checkVisible != nil {
			key := cand.ObjectType + "\x00" + cand.ObjectPK
			allowed, cached := visCache[key]
			if !cached {
				var verr error
				allowed, verr = checkVisible(ctx, cand.ObjectType, cand.ObjectPK)
				if verr != nil {
					return nil, verr
				}
				visCache[key] = allowed
			}
			if !allowed {
				continue
			}
		}
		if cand.MediaSetID != "" {
			pol, cached := polCache[cand.MediaSetID]
			if !cached {
				if msInfo, merr := s.GetMediaSet(ctx, req.Ontology, cand.MediaSetID); merr == nil && msInfo != nil {
					pol = msInfo.RedactionPolicy
				}
				polCache[cand.MediaSetID] = pol
			}
			if !pol.IsEmpty() {
				cand.Content, _ = RedactText(cand.Content, pol)
			}
		}
		hits = append(hits, cand)
		if len(hits) >= topK {
			break
		}
	}

	return &SearchResponse{
		Query:         req.Query,
		Mode:          mode,
		EmbeddingMode: effectiveEmbMode,
		Hits:          hits,
	}, nil
}

func formatCitation(filename, locator string) string {
	if locator == "" {
		return "[" + filename + "]"
	}
	return fmt.Sprintf("[%s · %s]", filename, locator)
}

func inferContentType(ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".pdf":
		return "application/pdf"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt", ".log":
		return "text/plain; charset=utf-8"
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".m4a":
		return "audio/mp4"
	case ".ogg":
		return "audio/ogg"
	default:
		return "application/octet-stream"
	}
}

func padOrTrimVector(v []float32, dim int) []float32 {
	if len(v) == dim {
		return v
	}
	out := make([]float32, dim)
	copy(out, v)
	return out
}
