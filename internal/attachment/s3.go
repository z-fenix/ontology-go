// Package attachment implements two-phase S3-compatible attachment staging, binding,
// authorization-gated presigned downloads, 24h orphan cleanup, and text extraction.
package attachment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// PresignedRequest describes a time-limited direct HTTP upload or download URL.
type PresignedRequest struct {
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

// BlobStorage abstracts an S3-compatible object store.
type BlobStorage interface {
	PresignPut(key, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error)
	PresignGet(key, filename, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error)
	PutObject(ctx context.Context, key, contentType string, data []byte) error
	GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error)
	HeadObject(ctx context.Context, key string) (size int64, exists bool, err error)
	DeleteObject(ctx context.Context, key string) error
}

// StreamBlobStorage extends BlobStorage with constant-memory streaming uploads (S3 Multipart Upload).
type StreamBlobStorage interface {
	BlobStorage
	PutStream(ctx context.Context, key, contentType string, r io.Reader) (int64, error)
}

// S3Client wraps the official AWS SDK for Go v2 S3 client and presigner.
// Compatible with AWS S3, MinIO, RustFS, Ceph RGW, and Cloudflare R2.
type S3Client struct {
	Endpoint        string // e.g. http://rustfs:9000 or https://s3.ap-southeast-1.amazonaws.com
	PublicEndpoint  string // optional browser-reachable endpoint for SigV4 presigned URLs (e.g. http://127.0.0.1:9000)
	Region          string // default "us-east-1"
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	PathStyle       bool // true for MinIO / RustFS / custom endpoints by default
	HTTP            *http.Client

	once        sync.Once
	sdk         *s3.Client
	sdkErr      error
	presignOnce sync.Once
	presignSDK  *s3.Client
	presignErr  error
}

func (c *S3Client) region() string {
	if c.Region != "" {
		return c.Region
	}
	return "us-east-1"
}

func (c *S3Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *S3Client) newSDKClient(endpoint string) (*s3.Client, error) {
	if c.Bucket == "" {
		return nil, errors.New("S3 bucket is not configured")
	}
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep != "" {
		if u, err := url.Parse(ep); err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("invalid S3 endpoint %q", endpoint)
		}
	}
	var creds aws.CredentialsProvider = aws.AnonymousCredentials{}
	if c.AccessKeyID != "" && c.SecretAccessKey != "" {
		creds = credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, c.SessionToken)
	}
	usePathStyle := c.PathStyle || strings.Contains(ep, "localhost") || strings.Contains(ep, "127.0.0.1")
	opts := s3.Options{
		Region:       c.region(),
		Credentials:  creds,
		HTTPClient:   c.httpClient(),
		UsePathStyle: usePathStyle,
	}
	if ep != "" {
		opts.BaseEndpoint = aws.String(ep)
	}
	return s3.New(opts), nil
}

func (c *S3Client) client() (*s3.Client, error) {
	c.once.Do(func() {
		c.sdk, c.sdkErr = c.newSDKClient(c.Endpoint)
	})
	return c.sdk, c.sdkErr
}

func (c *S3Client) presignClient() (*s3.Client, error) {
	if strings.TrimSpace(c.PublicEndpoint) == "" {
		return c.client()
	}
	c.presignOnce.Do(func() {
		c.presignSDK, c.presignErr = c.newSDKClient(c.PublicEndpoint)
	})
	return c.presignSDK, c.presignErr
}

// EnsureBucket creates c.Bucket when it does not already exist (idempotent).
func (c *S3Client) EnsureBucket(ctx context.Context) error {
	cli, err := c.client()
	if err != nil {
		return err
	}
	_, err = cli.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(c.Bucket)})
	if err == nil {
		return nil
	}
	_, err = cli.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(c.Bucket)})
	if err != nil {
		var owned *types.BucketAlreadyOwnedByYou
		var exists *types.BucketAlreadyExists
		if errors.As(err, &owned) || errors.As(err, &exists) {
			return nil
		}
		var re *smithyhttp.ResponseError
		if errors.As(err, &re) && re.HTTPStatusCode() == http.StatusConflict {
			return nil
		}
		return err
	}
	return nil
}

// PresignPut produces an AWS SigV4 presigned PUT URL via aws-sdk-go-v2/service/s3.
func (c *S3Client) PresignPut(key, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error) {
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return PresignedRequest{}, errors.New("S3 credentials are not configured")
	}
	cli, err := c.presignClient()
	if err != nil {
		return PresignedRequest{}, err
	}
	if expires <= 0 {
		expires = 15 * time.Minute
	}
	cleanKey := strings.TrimLeft(key, "/")
	in := &s3.PutObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
	}
	if contentType != "" {
		in.ContentType = aws.String(contentType)
	}
	presigner := s3.NewPresignClient(cli)
	signed, err := presigner.PresignPutObject(context.Background(), in, s3.WithPresignExpires(expires))
	if err != nil {
		return PresignedRequest{}, err
	}
	hdrs := map[string]string{}
	if contentType != "" {
		hdrs["Content-Type"] = contentType
	}
	for k, vs := range signed.SignedHeader {
		if !strings.EqualFold(k, "host") && len(vs) > 0 {
			hdrs[k] = vs[0]
		}
	}
	return PresignedRequest{
		URL:       signed.URL,
		Method:    signed.Method,
		Headers:   hdrs,
		ExpiresAt: now.UTC().Add(expires),
	}, nil
}

// PresignGet produces an AWS SigV4 presigned GET URL with Content-Disposition attachment headers.
func (c *S3Client) PresignGet(key, filename, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error) {
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return PresignedRequest{}, errors.New("S3 credentials are not configured")
	}
	cli, err := c.presignClient()
	if err != nil {
		return PresignedRequest{}, err
	}
	if expires <= 0 {
		expires = 15 * time.Minute
	}
	cleanKey := strings.TrimLeft(key, "/")
	in := &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
	}
	if filename != "" {
		safe := strings.ReplaceAll(strings.ReplaceAll(filename, `"`, "_"), "\n", "_")
		in.ResponseContentDisposition = aws.String(fmt.Sprintf(`attachment; filename="%s"`, safe))
	}
	if contentType != "" {
		in.ResponseContentType = aws.String(contentType)
	}
	presigner := s3.NewPresignClient(cli)
	signed, err := presigner.PresignGetObject(context.Background(), in, s3.WithPresignExpires(expires))
	if err != nil {
		return PresignedRequest{}, err
	}
	return PresignedRequest{
		URL:       signed.URL,
		Method:    signed.Method,
		ExpiresAt: now.UTC().Add(expires),
	}, nil
}

func isS3NotFound(err error) bool {
	var nsk *types.NoSuchKey
	var nf *types.NotFound
	if errors.As(err, &nsk) || errors.As(err, &nf) {
		return true
	}
	var re *smithyhttp.ResponseError
	if errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound {
		return true
	}
	return false
}

// PutObject uploads raw bytes directly to S3 under key.
func (c *S3Client) PutObject(ctx context.Context, key, contentType string, data []byte) error {
	cli, err := c.client()
	if err != nil {
		return err
	}
	cleanKey := strings.TrimLeft(key, "/")
	in := &s3.PutObjectInput{
		Bucket:        aws.String(c.Bucket),
		Key:           aws.String(cleanKey),
		Body:          bytes.NewReader(data),
		ContentLength: aws.Int64(int64(len(data))),
	}
	if contentType != "" {
		in.ContentType = aws.String(contentType)
	}
	_, err = cli.PutObject(ctx, in)
	if err != nil {
		var noBucket *types.NoSuchBucket
		if errors.As(err, &noBucket) {
			if berr := c.EnsureBucket(ctx); berr == nil {
				in.Body = bytes.NewReader(data)
				_, err = cli.PutObject(ctx, in)
			}
		}
	}
	return err
}

// PutStream uploads an arbitrarily large reader to S3 using constant-memory 5 MiB Multipart Upload
// (falling back to single PutObject when the entire payload fits in < 5 MiB).
func (c *S3Client) PutStream(ctx context.Context, key, contentType string, r io.Reader) (int64, error) {
	const partSize = 5 * 1024 * 1024 // 5 MiB minimum S3 multipart chunk
	cli, err := c.client()
	if err != nil {
		return 0, err
	}
	cleanKey := strings.TrimLeft(key, "/")
	buf := make([]byte, partSize)

	readChunk := func() ([]byte, bool, error) {
		n, rerr := io.ReadFull(r, buf)
		if rerr == io.EOF {
			return nil, true, nil
		}
		if rerr == io.ErrUnexpectedEOF {
			return buf[:n], true, nil
		}
		if rerr != nil {
			return nil, false, rerr
		}
		return buf[:n], false, nil
	}

	first, eof, err := readChunk()
	if err != nil {
		return 0, err
	}
	if eof {
		// Entire stream fits in a single PutObject call (< 5 MiB).
		if err := c.PutObject(ctx, cleanKey, contentType, first); err != nil {
			return 0, err
		}
		return int64(len(first)), nil
	}

	createIn := &s3.CreateMultipartUploadInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
	}
	if contentType != "" {
		createIn.ContentType = aws.String(contentType)
	}
	created, err := cli.CreateMultipartUpload(ctx, createIn)
	if err != nil {
		var noBucket *types.NoSuchBucket
		if errors.As(err, &noBucket) {
			if berr := c.EnsureBucket(ctx); berr == nil {
				created, err = cli.CreateMultipartUpload(ctx, createIn)
			}
		}
	}
	if err != nil {
		return 0, fmt.Errorf("create S3 multipart upload: %w", err)
	}
	uploadID := aws.ToString(created.UploadId)
	abort := func() {
		_, _ = cli.AbortMultipartUpload(context.WithoutCancel(ctx), &s3.AbortMultipartUploadInput{
			Bucket:   aws.String(c.Bucket),
			Key:      aws.String(cleanKey),
			UploadId: aws.String(uploadID),
		})
	}

	var parts []types.CompletedPart
	var totalBytes int64
	var partNum int32 = 1
	chunk := first
	for {
		if len(chunk) > 0 {
			upOut, uerr := cli.UploadPart(ctx, &s3.UploadPartInput{
				Bucket:        aws.String(c.Bucket),
				Key:           aws.String(cleanKey),
				UploadId:      aws.String(uploadID),
				PartNumber:    aws.Int32(partNum),
				Body:          bytes.NewReader(chunk),
				ContentLength: aws.Int64(int64(len(chunk))),
			})
			if uerr != nil {
				abort()
				return totalBytes, fmt.Errorf("upload S3 part %d: %w", partNum, uerr)
			}
			parts = append(parts, types.CompletedPart{
				ETag:       upOut.ETag,
				PartNumber: aws.Int32(partNum),
			})
			totalBytes += int64(len(chunk))
			partNum++
		}
		if eof {
			break
		}
		chunk, eof, err = readChunk()
		if err != nil {
			abort()
			return totalBytes, err
		}
	}

	_, err = cli.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(c.Bucket),
		Key:      aws.String(cleanKey),
		UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{
			Parts: parts,
		},
	})
	if err != nil {
		abort()
		return totalBytes, fmt.Errorf("complete S3 multipart upload: %w", err)
	}
	return totalBytes, nil
}

// GetObject downloads an S3 object up to maxBytes.
func (c *S3Client) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	cli, err := c.client()
	if err != nil {
		return nil, err
	}
	cleanKey := strings.TrimLeft(key, "/")
	out, err := cli.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil, fmt.Errorf("S3 object %q not found", key)
		}
		return nil, err
	}
	defer out.Body.Close()
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	data, err := io.ReadAll(io.LimitReader(out.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("S3 object %q exceeds maximum read size (%d bytes)", key, maxBytes)
	}
	return data, nil
}

// GetObjectRange downloads an inclusive byte range [start, end] of an S3 object via HTTP Range GET.
// Used for zero-row metadata inspection (e.g. reading only Apache Parquet Footer FileMetaData).
func (c *S3Client) GetObjectRange(ctx context.Context, key string, start, end int64) ([]byte, error) {
	if start < 0 || end < start {
		return nil, fmt.Errorf("invalid S3 byte range [%d, %d]", start, end)
	}
	cli, err := c.client()
	if err != nil {
		return nil, err
	}
	cleanKey := strings.TrimLeft(key, "/")
	rangeHdr := fmt.Sprintf("bytes=%d-%d", start, end)
	out, err := cli.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
		Range:  aws.String(rangeHdr),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil, fmt.Errorf("S3 object %q not found", key)
		}
		return nil, err
	}
	defer out.Body.Close()
	want := end - start + 1
	return io.ReadAll(io.LimitReader(out.Body, want))
}

// HeadObject checks whether key exists in S3 and returns its byte length.
func (c *S3Client) HeadObject(ctx context.Context, key string) (int64, bool, error) {
	cli, err := c.client()
	if err != nil {
		return 0, false, err
	}
	cleanKey := strings.TrimLeft(key, "/")
	out, err := cli.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
	})
	if err != nil {
		if isS3NotFound(err) {
			return 0, false, nil
		}
		return 0, false, err
	}
	var size int64
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	return size, true, nil
}

// DeleteObject deletes key from S3 (idempotent when key does not exist).
func (c *S3Client) DeleteObject(ctx context.Context, key string) error {
	cli, err := c.client()
	if err != nil {
		return err
	}
	cleanKey := strings.TrimLeft(key, "/")
	_, err = cli.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(cleanKey),
	})
	if err != nil && !isS3NotFound(err) {
		return err
	}
	return nil
}

// ListObjects returns sorted keys under prefix via S3 ListObjectsV2 pagination.
func (c *S3Client) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	err := c.EachObject(ctx, prefix, func(key string, _ int64) { keys = append(keys, key) })
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	return keys, nil
}

// ObjectInfo describes an object without its content. Version differs whenever the content does.
type ObjectInfo struct {
	Key     string
	Size    int64
	Version string
}

// ListObjectInfo describes the objects under prefix, sorted by their keys.
func (c *S3Client) ListObjectInfo(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	err := c.eachObject(ctx, prefix, func(obj types.Object) {
		out = append(out, ObjectInfo{Key: *obj.Key, Size: aws.ToInt64(obj.Size),
			Version: aws.ToString(obj.ETag) + " " + aws.ToTime(obj.LastModified).UTC().Format(time.RFC3339Nano)})
	})
	slices.SortFunc(out, func(a, b ObjectInfo) int { return strings.Compare(a.Key, b.Key) })
	return out, err
}

// EachObject calls fn with the key and the size of every object under prefix.
func (c *S3Client) EachObject(ctx context.Context, prefix string, fn func(key string, size int64)) error {
	return c.eachObject(ctx, prefix, func(obj types.Object) { fn(*obj.Key, aws.ToInt64(obj.Size)) })
}

// EachObjectWithMeta calls fn with the key, size, and last-modified timestamp of every object under prefix.
func (c *S3Client) EachObjectWithMeta(ctx context.Context, prefix string, fn func(key string, size int64, lastModified time.Time)) error {
	return c.eachObject(ctx, prefix, func(obj types.Object) {
		fn(*obj.Key, aws.ToInt64(obj.Size), aws.ToTime(obj.LastModified))
	})
}

func (c *S3Client) eachObject(ctx context.Context, prefix string, fn func(types.Object)) error {
	cli, err := c.client()
	if err != nil {
		return err
	}
	in := &s3.ListObjectsV2Input{
		Bucket: aws.String(c.Bucket),
	}
	if prefix != "" {
		in.Prefix = aws.String(prefix)
	}
	paginator := s3.NewListObjectsV2Paginator(cli, in)
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			if obj.Key != nil {
				fn(obj)
			}
		}
	}
	return nil
}

// MemBlobStorage is an in-memory BlobStorage for unit tests and local single-binary dev mode.
type MemBlobStorage struct {
	BaseURL string
	mu      sync.Mutex
	blobs   map[string][]byte
}

func NewMemBlobStorage(baseURL string) *MemBlobStorage {
	if baseURL == "" {
		baseURL = "http://s3.local/onto-attachments"
	}
	return &MemBlobStorage{BaseURL: strings.TrimRight(baseURL, "/"), blobs: map[string][]byte{}}
}

func (m *MemBlobStorage) PutBytes(key string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.blobs[key] = cp
}

func (m *MemBlobStorage) Has(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.blobs[key]
	return ok
}

func (m *MemBlobStorage) PresignPut(key, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error) {
	hdrs := map[string]string{}
	if contentType != "" {
		hdrs["Content-Type"] = contentType
	}
	return PresignedRequest{
		URL:       m.BaseURL + "/" + key + "?presigned=put",
		Method:    http.MethodPut,
		Headers:   hdrs,
		ExpiresAt: now.UTC().Add(expires),
	}, nil
}

func (m *MemBlobStorage) PresignGet(key, filename, _ string, expires time.Duration, now time.Time) (PresignedRequest, error) {
	q := "?presigned=get"
	if filename != "" {
		q += "&filename=" + url.QueryEscape(filename)
	}
	return PresignedRequest{
		URL:       m.BaseURL + "/" + key + q,
		Method:    http.MethodGet,
		ExpiresAt: now.UTC().Add(expires),
	}, nil
}

func (m *MemBlobStorage) PutObject(_ context.Context, key, _ string, data []byte) error {
	m.PutBytes(key, data)
	return nil
}

func (m *MemBlobStorage) PutStream(_ context.Context, key, _ string, r io.Reader) (int64, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	m.PutBytes(key, data)
	return int64(len(data)), nil
}

func (m *MemBlobStorage) GetObject(_ context.Context, key string, maxBytes int64) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[key]
	if !ok {
		return nil, fmt.Errorf("blob %q not found", key)
	}
	if maxBytes > 0 && int64(len(b)) > maxBytes {
		return nil, fmt.Errorf("blob %q exceeds maxBytes %d", key, maxBytes)
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp, nil
}

func (m *MemBlobStorage) GetObjectRange(_ context.Context, key string, start, end int64) ([]byte, error) {
	if start < 0 || end < start {
		return nil, fmt.Errorf("invalid blob byte range [%d, %d]", start, end)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[key]
	if !ok {
		return nil, fmt.Errorf("blob %q not found", key)
	}
	if start >= int64(len(b)) {
		return nil, io.EOF
	}
	if end >= int64(len(b)) {
		end = int64(len(b)) - 1
	}
	cp := make([]byte, end-start+1)
	copy(cp, b[start:end+1])
	return cp, nil
}

func (m *MemBlobStorage) HeadObject(_ context.Context, key string) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[key]
	return int64(len(b)), ok, nil
}

func (m *MemBlobStorage) DeleteObject(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blobs, key)
	return nil
}
