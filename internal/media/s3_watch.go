package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const (
	defaultS3WatchPollSeconds = 60
	minS3WatchPollSeconds     = 10
	maxS3WatchPollSeconds     = 86400
	defaultS3WatchMaxObjects  = 200
)

// MediaS3WatchConfig configures incremental prefix ingestion from an S3-compatible bucket.
type MediaS3WatchConfig struct {
	Enabled             bool   `json:"enabled"`
	Connector           string `json:"connector,omitempty"`
	Endpoint            string `json:"endpoint,omitempty"`
	Bucket              string `json:"bucket"`
	Prefix              string `json:"prefix,omitempty"`
	Region              string `json:"region,omitempty"`
	PathStyle           *bool  `json:"pathStyle,omitempty"`
	AccessKeySecretRef  string `json:"accessKeySecretRef,omitempty"`
	SecretKeySecretRef  string `json:"secretKeySecretRef,omitempty"`
	PollIntervalSeconds int    `json:"pollIntervalSeconds,omitempty"`
	EmbeddingMode       string `json:"embeddingMode,omitempty"`
}

// UpdateMediaSetPolicyRequest updates mutable metadata, s3Watch, and redactionPolicy on a MediaSet.
type UpdateMediaSetPolicyRequest struct {
	DisplayName     *string               `json:"displayName,omitempty"`
	Description     *string               `json:"description,omitempty"`
	S3Watch         *MediaS3WatchConfig   `json:"s3Watch,omitempty"`
	ClearS3Watch    bool                  `json:"clearS3Watch,omitempty"`
	RedactionPolicy *MediaRedactionPolicy `json:"redactionPolicy,omitempty"`
	ClearRedaction  bool                  `json:"clearRedactionPolicy,omitempty"`
}

// S3WatchCursor records the last ingested (etag, byte_size) snapshot of one S3 object key.
type S3WatchCursor struct {
	ID         string    `json:"id"`
	OrgID      string    `json:"orgId"`
	Ontology   string    `json:"ontology"`
	MediaSetID string    `json:"mediaSetId"`
	ObjectKey  string    `json:"objectKey"`
	ETag       string    `json:"etag"`
	ByteSize   int64     `json:"byteSize"`
	DocumentID string    `json:"documentId,omitempty"`
	LastSeenAt time.Time `json:"lastSeenAt"`
}

// S3WatchSyncResult summarizes one incremental S3 prefix sync pass.
type S3WatchSyncResult struct {
	MediaSetID        string   `json:"mediaSetId"`
	Ontology          string   `json:"ontology"`
	Bucket            string   `json:"bucket"`
	Prefix            string   `json:"prefix"`
	ScannedObjects    int      `json:"scannedObjects"`
	IngestedCount     int      `json:"ingestedCount"`
	SkippedCount      int      `json:"skippedCount"`
	ErrorCount        int      `json:"errorCount"`
	IngestedDocuments []string `json:"ingestedDocuments,omitempty"`
	Errors            []string `json:"errors,omitempty"`
}

// S3ObjectSummary describes one object returned by S3 ListObjectsV2.
type S3ObjectSummary struct {
	Key         string
	ETag        string
	Size        int64
	ContentType string
}

// S3WatchFetcher abstracts S3 listing and object reads (backed by aws-sdk-go-v2/service/s3 in production).
type S3WatchFetcher interface {
	ListObjects(ctx context.Context, cfg MediaS3WatchConfig, maxKeys int) ([]S3ObjectSummary, error)
	GetObject(ctx context.Context, cfg MediaS3WatchConfig, key string, maxBytes int64) ([]byte, string, error)
}

// ValidateS3WatchConfig validates s3Watch configuration and normalizes defaults.
func ValidateS3WatchConfig(cfg *MediaS3WatchConfig) error {
	if cfg == nil {
		return nil
	}
	cfg.Connector = strings.TrimSpace(cfg.Connector)
	cfg.Endpoint = strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	cfg.Prefix = strings.TrimLeft(strings.TrimSpace(cfg.Prefix), "/")
	cfg.Region = strings.TrimSpace(cfg.Region)
	cfg.AccessKeySecretRef = strings.TrimSpace(cfg.AccessKeySecretRef)
	cfg.SecretKeySecretRef = strings.TrimSpace(cfg.SecretKeySecretRef)
	cfg.EmbeddingMode = strings.TrimSpace(cfg.EmbeddingMode)

	if cfg.Enabled && cfg.Bucket == "" {
		return apperr.BadRequest("INVALID_S3_WATCH", "s3Watch.bucket is required when s3Watch.enabled is true")
	}
	if cfg.Endpoint != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return apperr.BadRequest("INVALID_S3_WATCH_ENDPOINT", "s3Watch.endpoint must be a valid http/https URL")
		}
	}
	if (cfg.AccessKeySecretRef == "") != (cfg.SecretKeySecretRef == "") {
		return apperr.BadRequest("INVALID_S3_WATCH_SECRETS", "s3Watch.accessKeySecretRef and secretKeySecretRef must be configured together")
	}
	if cfg.PollIntervalSeconds == 0 {
		cfg.PollIntervalSeconds = defaultS3WatchPollSeconds
	}
	if cfg.PollIntervalSeconds < minS3WatchPollSeconds || cfg.PollIntervalSeconds > maxS3WatchPollSeconds {
		return apperr.BadRequest("INVALID_S3_WATCH_INTERVAL", "s3Watch.pollIntervalSeconds must be between %d and %d", minS3WatchPollSeconds, maxS3WatchPollSeconds)
	}
	return nil
}

func (s *Store) buildS3WatchClient(ctx context.Context, ontology string, cfg MediaS3WatchConfig) (*s3.Client, MediaS3WatchConfig, error) {
	resolved := cfg
	var connAuthSecretRef string
	if resolved.Connector != "" && s.OntologyProvider != nil {
		if ont, err := s.OntologyProvider(ctx, ontology); err == nil && ont != nil {
			if conn, ok := ont.Connectors[resolved.Connector]; ok {
				if resolved.Endpoint == "" && strings.TrimSpace(conn.BaseURL) != "" {
					resolved.Endpoint = strings.TrimRight(strings.TrimSpace(conn.BaseURL), "/")
				}
				if resolved.Region == "" && strings.TrimSpace(conn.Region) != "" {
					resolved.Region = strings.TrimSpace(conn.Region)
				}
				if resolved.Bucket == "" && strings.TrimSpace(conn.Bucket) != "" {
					resolved.Bucket = strings.TrimSpace(conn.Bucket)
				}
				if resolved.Prefix == "" && strings.TrimSpace(conn.Prefix) != "" {
					resolved.Prefix = strings.TrimLeft(strings.TrimSpace(conn.Prefix), "/")
				}
				connAuthSecretRef = strings.TrimSpace(conn.AuthSecretRef)
			}
		}
	}
	if resolved.Bucket == "" {
		return nil, resolved, apperr.BadRequest("INVALID_S3_WATCH", "s3Watch.bucket is required")
	}
	if resolved.Region == "" {
		resolved.Region = "us-east-1"
	}

	// Enforce tenant outbound egress allowlist strictly before dialing S3.
	targetURL := resolved.Endpoint
	if targetURL == "" {
		targetURL = fmt.Sprintf("https://s3.%s.amazonaws.com", resolved.Region)
	}
	if s.Egress != nil {
		if err := s.Egress.AllowURL(ctx, targetURL); err != nil {
			return nil, resolved, err
		}
	}

	var creds aws.CredentialsProvider = aws.AnonymousCredentials{}
	if resolved.AccessKeySecretRef != "" && resolved.SecretKeySecretRef != "" {
		if s.Secrets == nil {
			return nil, resolved, apperr.New(http.StatusServiceUnavailable, "SECRETS_UNAVAILABLE", "tenant secret provider is not configured for s3Watch credentials")
		}
		ak, err := s.Secrets.OrganizationSecret(ctx, resolved.AccessKeySecretRef)
		if err != nil {
			return nil, resolved, apperr.New(http.StatusBadGateway, "S3_WATCH_SECRET_FAILED", "resolve accessKeySecretRef: %v", err)
		}
		sk, err := s.Secrets.OrganizationSecret(ctx, resolved.SecretKeySecretRef)
		if err != nil {
			return nil, resolved, apperr.New(http.StatusBadGateway, "S3_WATCH_SECRET_FAILED", "resolve secretKeySecretRef: %v", err)
		}
		creds = credentials.NewStaticCredentialsProvider(strings.TrimSpace(ak), strings.TrimSpace(sk), "")
	} else if connAuthSecretRef != "" {
		if s.Secrets == nil {
			return nil, resolved, apperr.New(http.StatusServiceUnavailable, "SECRETS_UNAVAILABLE", "tenant secret provider is not configured for connector authSecretRef")
		}
		rawAuth, err := s.Secrets.OrganizationSecret(ctx, connAuthSecretRef)
		if err != nil {
			return nil, resolved, apperr.New(http.StatusBadGateway, "S3_WATCH_SECRET_FAILED", "resolve connector authSecretRef: %v", err)
		}
		var pair struct {
			AccessKeyID     string `json:"accessKeyId"`
			SecretAccessKey string `json:"secretAccessKey"`
		}
		if json.Unmarshal([]byte(rawAuth), &pair) == nil && pair.AccessKeyID != "" && pair.SecretAccessKey != "" {
			creds = credentials.NewStaticCredentialsProvider(strings.TrimSpace(pair.AccessKeyID), strings.TrimSpace(pair.SecretAccessKey), "")
		} else if ak, sk, ok := strings.Cut(strings.TrimSpace(rawAuth), ":"); ok && ak != "" && sk != "" {
			creds = credentials.NewStaticCredentialsProvider(strings.TrimSpace(ak), strings.TrimSpace(sk), "")
		}
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	if s.Egress != nil {
		httpClient = s.Egress.Client(30 * time.Second)
	}

	pathStyle := resolved.Endpoint != ""
	if resolved.PathStyle != nil {
		pathStyle = *resolved.PathStyle
	}
	awsCfg := aws.Config{
		Region:      resolved.Region,
		Credentials: creds,
		HTTPClient:  httpClient,
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.UsePathStyle = pathStyle
		if resolved.Endpoint != "" {
			o.BaseEndpoint = aws.String(resolved.Endpoint)
		}
	})
	return client, resolved, nil
}

type awsS3WatchFetcher struct {
	store    *Store
	ontology string
}

func (f *awsS3WatchFetcher) ListObjects(ctx context.Context, cfg MediaS3WatchConfig, maxKeys int) ([]S3ObjectSummary, error) {
	client, resolved, err := f.store.buildS3WatchClient(ctx, f.ontology, cfg)
	if err != nil {
		return nil, err
	}
	if maxKeys <= 0 {
		maxKeys = defaultS3WatchMaxObjects
	}
	var out []S3ObjectSummary
	var token *string
	for len(out) < maxKeys {
		remaining := int32(maxKeys - len(out))
		if remaining > 1000 {
			remaining = 1000
		}
		resp, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(resolved.Bucket),
			Prefix:            aws.String(resolved.Prefix),
			ContinuationToken: token,
			MaxKeys:           aws.Int32(remaining),
		})
		if err != nil {
			return nil, apperr.New(http.StatusBadGateway, "S3_WATCH_LIST_FAILED", "list S3 objects in %s/%s: %v", resolved.Bucket, resolved.Prefix, err)
		}
		for _, obj := range resp.Contents {
			key := aws.ToString(obj.Key)
			if key == "" || strings.HasSuffix(key, "/") {
				continue
			}
			etag := strings.Trim(aws.ToString(obj.ETag), `"`)
			out = append(out, S3ObjectSummary{
				Key:  key,
				ETag: etag,
				Size: aws.ToInt64(obj.Size),
			})
			if len(out) >= maxKeys {
				break
			}
		}
		if !aws.ToBool(resp.IsTruncated) || resp.NextContinuationToken == nil {
			break
		}
		token = resp.NextContinuationToken
	}
	return out, nil
}

func (f *awsS3WatchFetcher) GetObject(ctx context.Context, cfg MediaS3WatchConfig, key string, maxBytes int64) ([]byte, string, error) {
	client, resolved, err := f.store.buildS3WatchClient(ctx, f.ontology, cfg)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(resolved.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, "", apperr.New(http.StatusBadGateway, "S3_WATCH_GET_FAILED", "get S3 object %s/%s: %v", resolved.Bucket, key, err)
	}
	defer resp.Body.Close()
	limit := maxBytes
	if limit <= 0 {
		limit = MaxDocumentBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", apperr.New(http.StatusBadGateway, "S3_WATCH_READ_FAILED", "read S3 object %s: %v", key, err)
	}
	if int64(len(data)) > limit {
		return nil, "", apperr.BadRequest("DOCUMENT_TOO_LARGE", "S3 object %q exceeds maximum document size %d bytes", key, limit)
	}
	return data, aws.ToString(resp.ContentType), nil
}

// UpdateMediaSetPolicy updates displayName, description, s3Watch, and redactionPolicy on an existing MediaSet.
func (s *Store) UpdateMediaSetPolicy(ctx context.Context, ontology, mediaSetID string, req UpdateMediaSetPolicyRequest) (*MediaSet, error) {
	if req.S3Watch != nil {
		if err := ValidateS3WatchConfig(req.S3Watch); err != nil {
			return nil, err
		}
	}
	if req.RedactionPolicy != nil {
		if err := ValidateRedactionPolicy(req.RedactionPolicy); err != nil {
			return nil, err
		}
	}
	orgID := tenant.OrgFrom(ctx)
	var out MediaSet
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var curDisplay, curDesc string
		var curS3Raw, curRedRaw []byte
		var resolvedID string
		err := tx.QueryRow(ctx, `
SELECT id, display_name, description, s3_watch, redaction_policy
FROM media.media_set
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)
FOR UPDATE`, orgID, ontology, mediaSetID).Scan(&resolvedID, &curDisplay, &curDesc, &curS3Raw, &curRedRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", mediaSetID)
		}
		if err != nil {
			return err
		}
		if req.DisplayName != nil {
			if trimmed := strings.TrimSpace(*req.DisplayName); trimmed != "" {
				curDisplay = trimmed
			}
		}
		if req.Description != nil {
			curDesc = strings.TrimSpace(*req.Description)
		}

		var s3Param any
		if req.ClearS3Watch {
			s3Param = nil
		} else if req.S3Watch != nil {
			b, _ := json.Marshal(req.S3Watch)
			s3Param = string(b)
		} else if len(curS3Raw) > 0 {
			s3Param = string(curS3Raw)
		}

		var redParam any
		if req.ClearRedaction {
			redParam = nil
		} else if req.RedactionPolicy != nil {
			b, _ := json.Marshal(req.RedactionPolicy)
			redParam = string(b)
		} else if len(curRedRaw) > 0 {
			redParam = string(curRedRaw)
		}

		var outS3Raw, outRedRaw []byte
		err = tx.QueryRow(ctx, `
UPDATE media.media_set
SET display_name = $4,
    description = $5,
    s3_watch = $6::jsonb,
    redaction_policy = $7::jsonb,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING id, org_id, ontology, api_name, display_name, description, markings, embedding_dim,
          s3_watch, redaction_policy, created_by, created_at, updated_at`,
			orgID, ontology, resolvedID, curDisplay, curDesc, s3Param, redParam,
		).Scan(&out.ID, &out.OrgID, &out.Ontology, &out.APIName, &out.DisplayName, &out.Description,
			&out.Markings, &out.EmbeddingDim, &outS3Raw, &outRedRaw, &out.CreatedBy, &out.CreatedAt, &out.UpdatedAt)
		if err != nil {
			return err
		}
		unmarshalMediaSetPolicies(&out, outS3Raw, outRedRaw)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ListS3WatchCursors lists tracked S3 object ingestion cursors for a MediaSet.
func (s *Store) ListS3WatchCursors(ctx context.Context, ontology, mediaSetID string, limit int) ([]S3WatchCursor, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	orgID := tenant.OrgFrom(ctx)
	out := []S3WatchCursor{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var resolvedID string
		err := tx.QueryRow(ctx, `
SELECT id FROM media.media_set
WHERE org_id = $1 AND ontology = $2 AND (id = $3 OR api_name = $3)`,
			orgID, ontology, mediaSetID).Scan(&resolvedID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "MEDIA_SET_NOT_FOUND", "media set %q not found", mediaSetID)
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, media_set_id, object_key, etag, byte_size, document_id, last_seen_at
FROM media.s3_watch_cursor
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3
ORDER BY last_seen_at DESC, object_key ASC
LIMIT $4`, orgID, ontology, resolvedID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c S3WatchCursor
			if err := rows.Scan(&c.ID, &c.OrgID, &c.Ontology, &c.MediaSetID, &c.ObjectKey, &c.ETag, &c.ByteSize, &c.DocumentID, &c.LastSeenAt); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// SyncS3WatchOnce lists the MediaSet's configured S3 prefix, compares (object_key, etag, byte_size)
// against media.s3_watch_cursor, ingests only new or updated files, updates cursors, and invokes
// onIngested so triggerOnIngest SINGLE/SUBGRAPH extraction pipelines run automatically.
func (s *Store) SyncS3WatchOnce(
	ctx context.Context,
	ontology, mediaSetID, actor string,
	callerMarks []string,
	onIngested func(ctx context.Context, doc *Document, raw []byte) error,
) (*S3WatchSyncResult, error) {
	ms, err := s.GetMediaSet(ctx, ontology, mediaSetID)
	if err != nil {
		return nil, err
	}
	if ms.S3Watch == nil || !ms.S3Watch.Enabled {
		return nil, apperr.BadRequest("S3_WATCH_NOT_ENABLED", "media set %q does not have s3Watch enabled", ms.APIName)
	}
	if err := ValidateS3WatchConfig(ms.S3Watch); err != nil {
		return nil, err
	}

	fetcher := s.S3Fetcher
	if fetcher == nil {
		fetcher = &awsS3WatchFetcher{store: s, ontology: ontology}
	}
	objects, err := fetcher.ListObjects(ctx, *ms.S3Watch, defaultS3WatchMaxObjects)
	if err != nil {
		return nil, err
	}

	orgID := tenant.OrgFrom(ctx)
	existing := map[string]S3WatchCursor{}
	if err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, object_key, etag, byte_size, document_id
FROM media.s3_watch_cursor
WHERE org_id = $1 AND ontology = $2 AND media_set_id = $3`, orgID, ontology, ms.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c S3WatchCursor
			if err := rows.Scan(&c.ID, &c.ObjectKey, &c.ETag, &c.ByteSize, &c.DocumentID); err != nil {
				return err
			}
			existing[c.ObjectKey] = c
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}

	res := &S3WatchSyncResult{
		MediaSetID:     ms.ID,
		Ontology:       ontology,
		Bucket:         ms.S3Watch.Bucket,
		Prefix:         ms.S3Watch.Prefix,
		ScannedObjects: len(objects),
	}
	if actor == "" {
		actor = "s3-watch"
	}

	for _, obj := range objects {
		if prev, ok := existing[obj.Key]; ok && prev.ETag == obj.ETag && prev.ByteSize == obj.Size && prev.DocumentID != "" {
			res.SkippedCount++
			continue
		}
		raw, ct, gerr := fetcher.GetObject(ctx, *ms.S3Watch, obj.Key, MaxDocumentBytes)
		if gerr != nil {
			res.ErrorCount++
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", obj.Key, gerr))
			continue
		}
		filename := path.Base(obj.Key)
		if filename == "" || filename == "." || filename == "/" {
			filename = obj.Key
		}
		doc, ierr := s.IngestDocument(ctx, IngestDocumentRequest{
			Ontology:      ontology,
			MediaSetID:    ms.ID,
			Filename:      filename,
			LogicalDocKey: obj.Key,
			ChangeSummary: fmt.Sprintf("s3Watch incremental sync (etag=%s)", obj.ETag),
			ContentType:   ct,
			Data:          raw,
			Markings:      ms.Markings,
			EmbeddingMode: ms.S3Watch.EmbeddingMode,
			Metadata: map[string]any{
				"source":      "s3_watch",
				"s3Bucket":    ms.S3Watch.Bucket,
				"s3ObjectKey": obj.Key,
				"s3Etag":      obj.ETag,
			},
			UploadedBy:  actor,
			CallerMarks: callerMarks,
		})
		if ierr != nil {
			res.ErrorCount++
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", obj.Key, ierr))
			continue
		}

		// Record cursor in PG under strict RLS.
		cursorID := "s3cur_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		if cerr := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
INSERT INTO media.s3_watch_cursor (id, org_id, ontology, media_set_id, object_key, etag, byte_size, document_id, last_seen_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (org_id, media_set_id, object_key)
DO UPDATE SET etag = EXCLUDED.etag, byte_size = EXCLUDED.byte_size, document_id = EXCLUDED.document_id, last_seen_at = now()`,
				cursorID, orgID, ontology, ms.ID, obj.Key, obj.ETag, obj.Size, doc.ID)
			return err
		}); cerr != nil {
			res.ErrorCount++
			res.Errors = append(res.Errors, fmt.Sprintf("%s cursor: %v", obj.Key, cerr))
			continue
		}

		res.IngestedCount++
		res.IngestedDocuments = append(res.IngestedDocuments, doc.ID)
		if onIngested != nil {
			if perr := onIngested(ctx, doc, raw); perr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s pipeline: %v", obj.Key, perr))
			}
		}
	}
	return res, nil
}

// ListAllEnabledS3WatchMediaSets enumerates active s3Watch MediaSets across all tenants
// (for the background poller in query-service; runs with admin/unscoped query per org).
func (s *Store) ListAllEnabledS3WatchMediaSets(ctx context.Context) ([]MediaSet, error) {
	orgs := []string{}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM iam.organization WHERE status = 'ACTIVE' ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		orgs = append(orgs, id)
	}
	rows.Close()

	var out []MediaSet
	for _, orgID := range orgs {
		orgCtx := tenant.WithOrg(ctx, orgID)
		_ = tenant.WithReadTx(orgCtx, s.Pool, func(tx pgx.Tx) error {
			mrows, err := tx.Query(orgCtx, `
SELECT id, org_id, ontology, api_name, display_name, description, markings, embedding_dim,
       s3_watch, redaction_policy, created_by, created_at, updated_at
FROM media.media_set
WHERE org_id = $1 AND s3_watch IS NOT NULL AND COALESCE((s3_watch->>'enabled')::boolean, false) = true`, orgID)
			if err != nil {
				return err
			}
			defer mrows.Close()
			for mrows.Next() {
				var ms MediaSet
				var s3Raw, redRaw []byte
				if err := mrows.Scan(&ms.ID, &ms.OrgID, &ms.Ontology, &ms.APIName, &ms.DisplayName, &ms.Description,
					&ms.Markings, &ms.EmbeddingDim, &s3Raw, &redRaw, &ms.CreatedBy, &ms.CreatedAt, &ms.UpdatedAt); err != nil {
					return err
				}
				unmarshalMediaSetPolicies(&ms, s3Raw, redRaw)
				out = append(out, ms)
			}
			return mrows.Err()
		})
	}
	return out, nil
}

func unmarshalMediaSetPolicies(ms *MediaSet, s3Raw, redRaw []byte) {
	if len(s3Raw) > 0 && string(s3Raw) != "null" {
		var cfg MediaS3WatchConfig
		if json.Unmarshal(s3Raw, &cfg) == nil {
			ms.S3Watch = &cfg
		}
	}
	if len(redRaw) > 0 && string(redRaw) != "null" {
		var pol MediaRedactionPolicy
		if json.Unmarshal(redRaw, &pol) == nil {
			ms.RedactionPolicy = &pol
		}
	}
}
