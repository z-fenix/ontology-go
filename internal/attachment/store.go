package attachment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Attachment lifecycle statuses.
const (
	StatusStaging = "STAGING"
	StatusBound   = "BOUND"
	StatusDeleted = "DELETED"
)

// Defaults.
const (
	DefaultStagingTTL  = 24 * time.Hour
	DefaultPresignTTL  = 15 * time.Minute
	DefaultMaxFileSize = 100 << 20 // 100 MiB
)

// Record represents a row in edits.attachment.
type Record struct {
	OrgID           string     `json:"orgId,omitempty"`
	AttachmentID    string     `json:"attachmentId"`
	Ontology        string     `json:"ontology"`
	S3Key           string     `json:"-"`
	Filename        string     `json:"filename"`
	ContentType     string     `json:"contentType"`
	SizeBytes       int64      `json:"sizeBytes"`
	SHA256          string     `json:"sha256,omitempty"`
	Status          string     `json:"status"`
	UploaderID      string     `json:"uploaderId"`
	Markings        []string   `json:"markings,omitempty"`
	BoundObjectType string     `json:"boundObjectType,omitempty"`
	BoundObjectPK   string     `json:"boundObjectPk,omitempty"`
	BoundProperty   string     `json:"boundProperty,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	BoundAt         *time.Time `json:"boundAt,omitempty"`
	ExpiresAt       time.Time  `json:"expiresAt"`
}

// UploadRequest initiates a two-phase attachment upload.
type UploadRequest struct {
	Filename    string   `json:"filename"`
	ContentType string   `json:"contentType,omitempty"`
	SizeBytes   int64    `json:"sizeBytes,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	Markings    []string `json:"markings,omitempty"`
}

// UploadResponse returns the staging attachment ID and presigned PUT details.
type UploadResponse struct {
	AttachmentID string            `json:"attachmentId"`
	UploadURL    string            `json:"uploadUrl"`
	Method       string            `json:"method"`
	Headers      map[string]string `json:"headers,omitempty"`
	ExpiresAt    time.Time         `json:"expiresAt"`
}

// DownloadResponse returns the verified metadata and presigned GET URL.
type DownloadResponse struct {
	AttachmentID string    `json:"attachmentId"`
	Filename     string    `json:"filename"`
	ContentType  string    `json:"contentType"`
	SizeBytes    int64     `json:"sizeBytes"`
	DownloadURL  string    `json:"downloadUrl"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

// MetadataStore persists attachment lifecycle state.
type MetadataStore interface {
	SaveStaging(ctx context.Context, rec Record) error
	Get(ctx context.Context, ontology, id string) (*Record, error)
	Bind(ctx context.Context, ontology, id, objectType, objectPK, property string, markings []string, now time.Time) error
	ListExpiredStaging(ctx context.Context, now time.Time, limit int) ([]Record, error)
	MarkDeleted(ctx context.Context, id string) error
}

// Manager coordinates two-phase attachment staging, action binding, download presigning, and orphan GC.
type Manager struct {
	Store        MetadataStore
	Blobs        BlobStorage
	StagingTTL   time.Duration
	PresignTTL   time.Duration
	MaxFileSize  int64
	ExtractorURL string
	ExtractorKey string
	Now          func() time.Time
}

// FromEnv constructs a Manager backed by PGStore and S3Client when ONTO_S3_ENDPOINT and ONTO_S3_BUCKET are set.
func FromEnv(db objstore.DB) *Manager {
	s3 := S3FromEnv()
	if s3 == nil || db == nil {
		return nil
	}
	return &Manager{
		Store:        &PGStore{DB: db},
		Blobs:        s3,
		ExtractorURL: os.Getenv("ONTO_TEXT_EXTRACTOR_URL"),
		ExtractorKey: os.Getenv("ONTO_TEXT_EXTRACTOR_API_KEY"),
	}
}

// S3FromEnv returns the object store that ONTO_S3_* name, nil if they name none.
func S3FromEnv() *S3Client {
	endpoint := strings.TrimSpace(os.Getenv("ONTO_S3_ENDPOINT"))
	bucket := strings.TrimSpace(os.Getenv("ONTO_S3_BUCKET"))
	if endpoint == "" || bucket == "" {
		return nil
	}
	return &S3Client{
		Endpoint:        endpoint,
		PublicEndpoint:  strings.TrimSpace(os.Getenv("ONTO_S3_PUBLIC_ENDPOINT")),
		Region:          os.Getenv("ONTO_S3_REGION"),
		Bucket:          bucket,
		AccessKeyID:     os.Getenv("ONTO_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("ONTO_S3_SECRET_KEY"),
		SessionToken:    os.Getenv("ONTO_S3_SESSION_TOKEN"),
		PathStyle:       os.Getenv("ONTO_S3_PATH_STYLE") != "false",
	}
}

// ExtractText extracts plain text from an attachment (allowing STAGING records when allowStaging is true, e.g. in Scenarios).
func (m *Manager) ExtractText(ctx context.Context, ontology, attachmentID string, allowStaging bool) (string, error) {
	if m == nil || m.Store == nil || m.Blobs == nil || attachmentID == "" {
		return "", nil
	}
	rec, err := m.Store.Get(ctx, ontology, attachmentID)
	if err != nil || rec == nil {
		return "", err
	}
	if rec.Status != StatusBound && !(allowStaging && rec.Status == StatusStaging) {
		return "", nil
	}
	raw, err := m.Blobs.GetObject(ctx, rec.S3Key, 16<<20)
	if err != nil {
		return "", err
	}
	if isDirectTextFormat(rec.Filename, rec.ContentType) {
		return strings.TrimSpace(strings.ToValidUTF8(string(raw), " ")), nil
	}
	if strings.TrimSpace(m.ExtractorURL) == "" {
		return "", nil
	}
	ext := &TextExtractor{Store: m.Store, Blobs: m.Blobs, ExtractorURL: m.ExtractorURL, APIKey: m.ExtractorKey}
	return ext.callExternalExtractor(ctx, rec, raw)
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func newAttachmentID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "att-" + hex.EncodeToString(b[:])
}

func sanitizeFilename(name string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "" || base == "." || base == "/" {
		return "file"
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' {
			return '_'
		}
		return r
	}, base)
}

// InitiateUpload creates a 24h STAGING record and returns a presigned S3 PUT URL under staging/{uploader}/{id}/{filename}.
func (m *Manager) InitiateUpload(ctx context.Context, ontology, uploaderID string, req UploadRequest) (*UploadResponse, error) {
	if m == nil || m.Store == nil || m.Blobs == nil {
		return nil, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachment storage is not configured")
	}
	if strings.TrimSpace(req.Filename) == "" {
		return nil, apperr.BadRequest("INVALID_FILENAME", "filename is required")
	}
	maxSize := m.MaxFileSize
	if maxSize <= 0 {
		maxSize = DefaultMaxFileSize
	}
	if req.SizeBytes < 0 || req.SizeBytes > maxSize {
		return nil, apperr.BadRequest("ATTACHMENT_TOO_LARGE", "sizeBytes %d is outside allowed range [0, %d]", req.SizeBytes, maxSize)
	}
	ct := strings.TrimSpace(req.ContentType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	now := m.now()
	stagingTTL := m.StagingTTL
	if stagingTTL <= 0 {
		stagingTTL = DefaultStagingTTL
	}
	presignTTL := m.PresignTTL
	if presignTTL <= 0 {
		presignTTL = DefaultPresignTTL
	}
	orgID := tenant.OrgFrom(ctx)
	id := newAttachmentID()
	cleanName := sanitizeFilename(req.Filename)
	s3Key := fmt.Sprintf("%s/%s/staging/%s/%s/%s", orgID, ontology, uploaderID, id, cleanName)
	rec := Record{
		OrgID:        orgID,
		AttachmentID: id,
		Ontology:     ontology,
		S3Key:        s3Key,
		Filename:     cleanName,
		ContentType:  ct,
		SizeBytes:    req.SizeBytes,
		SHA256:       strings.TrimSpace(req.SHA256),
		Status:       StatusStaging,
		UploaderID:   uploaderID,
		Markings:     authz.NormalizeMarkings(req.Markings),
		CreatedAt:    now,
		ExpiresAt:    now.Add(stagingTTL),
	}
	ps, err := m.Blobs.PresignPut(s3Key, ct, presignTTL, now)
	if err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "INTERNAL", "presign upload failed").Wrap(err)
	}
	if err := m.Store.SaveStaging(ctx, rec); err != nil {
		return nil, err
	}
	return &UploadResponse{
		AttachmentID: id,
		UploadURL:    ps.URL,
		Method:       ps.Method,
		Headers:      ps.Headers,
		ExpiresAt:    ps.ExpiresAt,
	}, nil
}

// StageDirect uploads raw document bytes directly to S3 and creates a STAGING record owned by uploaderID.
// Used by Document-to-Object Extraction Pipelines to bind source provenance attachments into Action commits.
func (m *Manager) StageDirect(
	ctx context.Context,
	ontology, uploaderID, filename, contentType string,
	data []byte,
	markings []string,
) (*Record, error) {
	if m == nil || m.Store == nil || m.Blobs == nil {
		return nil, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachment storage is not configured")
	}
	if strings.TrimSpace(filename) == "" {
		return nil, apperr.BadRequest("INVALID_FILENAME", "filename is required")
	}
	maxSize := m.MaxFileSize
	if maxSize <= 0 {
		maxSize = DefaultMaxFileSize
	}
	if int64(len(data)) > maxSize {
		return nil, apperr.BadRequest("ATTACHMENT_TOO_LARGE", "attachment size %d exceeds maximum %d", len(data), maxSize)
	}
	ct := strings.TrimSpace(contentType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	now := m.now()
	stagingTTL := m.StagingTTL
	if stagingTTL <= 0 {
		stagingTTL = DefaultStagingTTL
	}
	orgID := tenant.OrgFrom(ctx)
	id := newAttachmentID()
	cleanName := sanitizeFilename(filename)
	s3Key := fmt.Sprintf("%s/%s/staging/%s/%s/%s", orgID, ontology, uploaderID, id, cleanName)
	if err := m.Blobs.PutObject(ctx, s3Key, ct, data); err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "ATTACHMENT_UPLOAD_FAILED", "stage attachment blob failed").Wrap(err)
	}
	sum := sha256.Sum256(data)
	rec := Record{
		OrgID:        orgID,
		AttachmentID: id,
		Ontology:     ontology,
		S3Key:        s3Key,
		Filename:     cleanName,
		ContentType:  ct,
		SizeBytes:    int64(len(data)),
		SHA256:       hex.EncodeToString(sum[:]),
		Status:       StatusStaging,
		UploaderID:   uploaderID,
		Markings:     authz.NormalizeMarkings(markings),
		CreatedAt:    now,
		ExpiresAt:    now.Add(stagingTTL),
	}
	if err := m.Store.SaveStaging(ctx, rec); err != nil {
		_ = m.Blobs.DeleteObject(ctx, s3Key)
		return nil, err
	}
	return &rec, nil
}

// ValidateEdits checks every attachment property written in edits before commit (also used inside Scenarios,
// where binding is deferred until Scenario Commit).
func (m *Manager) ValidateEdits(ctx context.Context, ont *spec.CompiledOntology, actorID string, edits []objstore.Edit) error {
	_, err := m.collectBindings(ctx, ont, actorID, edits)
	return err
}

// BindEdits validates and transitions STAGING attachments referenced in edits to BOUND(type, pk, prop).
// When m is nil (attachment store unconfigured), legacy bare string attachment IDs continue to work unchanged.
func (m *Manager) BindEdits(ctx context.Context, ont *spec.CompiledOntology, actorID string, edits []objstore.Edit) error {
	if m == nil || m.Store == nil {
		return nil
	}
	bindings, err := m.collectBindings(ctx, ont, actorID, edits)
	if err != nil {
		return err
	}
	now := m.now()
	for _, b := range bindings {
		if b.alreadyBound {
			continue
		}
		if err := m.Store.Bind(ctx, ont.APIName, b.id, b.objectType, b.objectPK, b.property, b.markings, now); err != nil {
			return err
		}
	}
	return nil
}

type pendingBind struct {
	id           string
	objectType   string
	objectPK     string
	property     string
	markings     []string
	alreadyBound bool
}

func (m *Manager) collectBindings(ctx context.Context, ont *spec.CompiledOntology, actorID string, edits []objstore.Edit) ([]pendingBind, error) {
	if m == nil || m.Store == nil {
		return nil, nil
	}
	now := m.now()
	var out []pendingBind
	for _, ed := range edits {
		if ed.Op != objstore.OpCreate && ed.Op != objstore.OpModify {
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			continue
		}
		for prop, val := range ed.Changes {
			p := ot.Properties[prop]
			if p == nil || p.Type.Base != spec.TAttachment || val == nil {
				continue
			}
			attID, _ := val.(string)
			if attID == "" {
				continue
			}
			rec, err := m.Store.Get(ctx, ont.APIName, attID)
			if err != nil {
				return nil, err
			}
			if rec == nil || rec.Status == StatusDeleted {
				return nil, apperr.New(http.StatusUnprocessableEntity, "ATTACHMENT_NOT_FOUND",
					"attachment %q for %s.%s was not uploaded or has expired", attID, ed.Ref, prop)
			}
			switch rec.Status {
			case StatusStaging:
				if !now.Before(rec.ExpiresAt) {
					return nil, apperr.New(http.StatusUnprocessableEntity, "ATTACHMENT_EXPIRED",
						"staging attachment %q has expired", attID)
				}
				if actorID != "" && rec.UploaderID != actorID {
					return nil, apperr.New(http.StatusForbidden, "ATTACHMENT_ACCESS_DENIED",
						"staging attachment %q belongs to another uploader", attID)
				}
				out = append(out, pendingBind{
					id:         attID,
					objectType: ed.Ref.Type,
					objectPK:   ed.Ref.PK,
					property:   prop,
					markings:   authz.UnionMarkings(ot.Markings, p.Markings, ed.Markings),
				})
			case StatusBound:
				if rec.BoundObjectType != ed.Ref.Type || rec.BoundObjectPK != ed.Ref.PK || rec.BoundProperty != prop {
					return nil, apperr.New(http.StatusConflict, "ATTACHMENT_ALREADY_BOUND",
						"attachment %q is already bound to %s/%s.%s", attID, rec.BoundObjectType, rec.BoundObjectPK, rec.BoundProperty)
				}
				out = append(out, pendingBind{id: attID, objectType: ed.Ref.Type, objectPK: ed.Ref.PK, property: prop, alreadyBound: true})
			}
		}
	}
	return out, nil
}

// PresignDownload builds a presigned GET URL for an already-authorized Record.
func (m *Manager) PresignDownload(rec *Record) (*DownloadResponse, error) {
	if m == nil || m.Blobs == nil {
		return nil, apperr.New(http.StatusNotImplemented, "ATTACHMENTS_NOT_CONFIGURED", "attachment storage is not configured")
	}
	ttl := m.PresignTTL
	if ttl <= 0 {
		ttl = DefaultPresignTTL
	}
	ps, err := m.Blobs.PresignGet(rec.S3Key, rec.Filename, rec.ContentType, ttl, m.now())
	if err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "INTERNAL", "presign download failed").Wrap(err)
	}
	return &DownloadResponse{
		AttachmentID: rec.AttachmentID,
		Filename:     rec.Filename,
		ContentType:  rec.ContentType,
		SizeBytes:    rec.SizeBytes,
		DownloadURL:  ps.URL,
		ExpiresAt:    ps.ExpiresAt,
	}, nil
}

// SweepOrphans deletes expired STAGING blobs from S3 and marks their metadata rows DELETED.
func (m *Manager) SweepOrphans(ctx context.Context, limit int) (int, error) {
	if m == nil || m.Store == nil || m.Blobs == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 200
	}
	expired, err := m.Store.ListExpiredStaging(ctx, m.now(), limit)
	if err != nil {
		return 0, err
	}
	swept := 0
	for _, rec := range expired {
		if err := m.Blobs.DeleteObject(ctx, rec.S3Key); err != nil {
			return swept, err
		}
		if err := m.Store.MarkDeleted(ctx, rec.AttachmentID); err != nil {
			return swept, err
		}
		swept++
	}
	return swept, nil
}

// PGStore persists attachment records in edits.attachment (migration 000013).
type PGStore struct {
	DB objstore.DB
}

func (s *PGStore) SaveStaging(ctx context.Context, rec Record) error {
	orgID := rec.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	markings := authz.NormalizeMarkings(rec.Markings)
	if markings == nil {
		markings = []string{}
	}
	_, err := s.DB.Exec(ctx, `
INSERT INTO edits.attachment (org_id, attachment_id, ontology, s3_key, filename, content_type, size_bytes, sha256, status, uploader_id, markings, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		orgID, rec.AttachmentID, rec.Ontology, rec.S3Key, rec.Filename, rec.ContentType, rec.SizeBytes, rec.SHA256,
		rec.Status, rec.UploaderID, markings, rec.CreatedAt, rec.ExpiresAt)
	return err
}

func (s *PGStore) Get(ctx context.Context, ontology, id string) (*Record, error) {
	orgID := tenant.OrgFrom(ctx)
	var rec Record
	var bType, bPK, bProp *string
	var markings []string
	err := s.DB.QueryRow(ctx, `
SELECT org_id, attachment_id, ontology, s3_key, filename, content_type, size_bytes, sha256, status, uploader_id,
       markings, bound_object_type, bound_object_pk, bound_property, created_at, bound_at, expires_at
FROM edits.attachment WHERE org_id = $1 AND ontology = $2 AND attachment_id = $3`, orgID, ontology, id).Scan(
		&rec.OrgID, &rec.AttachmentID, &rec.Ontology, &rec.S3Key, &rec.Filename, &rec.ContentType, &rec.SizeBytes, &rec.SHA256,
		&rec.Status, &rec.UploaderID, &markings, &bType, &bPK, &bProp, &rec.CreatedAt, &rec.BoundAt, &rec.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.Markings = authz.NormalizeMarkings(markings)
	if bType != nil {
		rec.BoundObjectType = *bType
	}
	if bPK != nil {
		rec.BoundObjectPK = *bPK
	}
	if bProp != nil {
		rec.BoundProperty = *bProp
	}
	return &rec, nil
}

func (s *PGStore) Bind(ctx context.Context, ontology, id, objectType, objectPK, property string, markings []string, now time.Time) error {
	orgID := tenant.OrgFrom(ctx)
	extra := authz.NormalizeMarkings(markings)
	if extra == nil {
		extra = []string{}
	}
	tag, err := s.DB.Exec(ctx, `
UPDATE edits.attachment
SET status = 'BOUND', bound_object_type = $4, bound_object_pk = $5, bound_property = $6, bound_at = $7,
    markings = COALESCE((SELECT array_agg(DISTINCT m ORDER BY m) FROM unnest(markings || $8::text[]) AS m), '{}'::text[])
WHERE org_id = $1 AND ontology = $2 AND attachment_id = $3 AND status = 'STAGING'`,
		orgID, ontology, id, objectType, objectPK, property, now, extra)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.New(http.StatusConflict, "ATTACHMENT_STATE_CONFLICT", "attachment %q could not be bound", id)
	}
	return nil
}

func (s *PGStore) ListExpiredStaging(ctx context.Context, now time.Time, limit int) ([]Record, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if explicitOrg := tenant.OrgFromExplicit(ctx); explicitOrg != "" {
		rows, err = s.DB.Query(ctx, `
SELECT org_id, attachment_id, ontology, s3_key, filename, content_type, size_bytes, sha256, status, uploader_id, markings, created_at, expires_at
FROM edits.attachment
WHERE org_id = $1 AND status = 'STAGING' AND expires_at <= $2
ORDER BY expires_at ASC LIMIT $3`, explicitOrg, now, limit)
	} else {
		rows, err = s.DB.Query(ctx, `
SELECT org_id, attachment_id, ontology, s3_key, filename, content_type, size_bytes, sha256, status, uploader_id, markings, created_at, expires_at
FROM edits.attachment
WHERE status = 'STAGING' AND expires_at <= $1
ORDER BY expires_at ASC LIMIT $2`, now, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var markings []string
		if err := rows.Scan(&r.OrgID, &r.AttachmentID, &r.Ontology, &r.S3Key, &r.Filename, &r.ContentType, &r.SizeBytes, &r.SHA256,
			&r.Status, &r.UploaderID, &markings, &r.CreatedAt, &r.ExpiresAt); err != nil {
			return nil, err
		}
		r.Markings = authz.NormalizeMarkings(markings)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PGStore) MarkDeleted(ctx context.Context, id string) error {
	if explicitOrg := tenant.OrgFromExplicit(ctx); explicitOrg != "" {
		_, err := s.DB.Exec(ctx, `UPDATE edits.attachment SET status = 'DELETED' WHERE org_id = $1 AND attachment_id = $2`, explicitOrg, id)
		return err
	}
	_, err := s.DB.Exec(ctx, `UPDATE edits.attachment SET status = 'DELETED' WHERE attachment_id = $1`, id)
	return err
}

// MemStore is an in-memory MetadataStore for unit tests.
type MemStore struct {
	mu    sync.Mutex
	items map[string]Record
}

func NewMemStore() *MemStore {
	return &MemStore{items: map[string]Record{}}
}

func (s *MemStore) SaveStaging(ctx context.Context, rec Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.OrgID == "" {
		rec.OrgID = tenant.OrgFrom(ctx)
	}
	rec.Markings = authz.NormalizeMarkings(rec.Markings)
	s.items[rec.AttachmentID] = rec
	return nil
}

func (s *MemStore) Get(ctx context.Context, ontology, id string) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.items[id]
	if !ok || rec.Ontology != ontology || rec.OrgID != tenant.OrgFrom(ctx) {
		return nil, nil
	}
	cp := rec
	cp.Markings = append([]string(nil), rec.Markings...)
	return &cp, nil
}

func (s *MemStore) Bind(ctx context.Context, ontology, id, objectType, objectPK, property string, markings []string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.items[id]
	if !ok || rec.Ontology != ontology || rec.OrgID != tenant.OrgFrom(ctx) || rec.Status != StatusStaging {
		return apperr.New(http.StatusConflict, "ATTACHMENT_STATE_CONFLICT", "attachment %q could not be bound", id)
	}
	rec.Status = StatusBound
	rec.BoundObjectType = objectType
	rec.BoundObjectPK = objectPK
	rec.BoundProperty = property
	rec.Markings = authz.UnionMarkings(rec.Markings, markings)
	t := now.UTC()
	rec.BoundAt = &t
	s.items[id] = rec
	return nil
}

func (s *MemStore) ListExpiredStaging(ctx context.Context, now time.Time, limit int) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	explicitOrg := tenant.OrgFromExplicit(ctx)
	var out []Record
	for _, rec := range s.items {
		if explicitOrg != "" && rec.OrgID != explicitOrg {
			continue
		}
		if rec.Status == StatusStaging && !now.Before(rec.ExpiresAt) {
			out = append(out, rec)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *MemStore) MarkDeleted(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec, ok := s.items[id]; ok {
		if explicitOrg := tenant.OrgFromExplicit(ctx); explicitOrg != "" && rec.OrgID != explicitOrg {
			return nil
		}
		rec.Status = StatusDeleted
		s.items[id] = rec
	}
	return nil
}
