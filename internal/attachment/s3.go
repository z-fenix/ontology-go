// Package attachment implements two-phase S3-compatible attachment staging, binding,
// authorization-gated presigned downloads, 24h orphan cleanup, and text extraction (Spec M3).
package attachment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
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
	GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error)
	HeadObject(ctx context.Context, key string) (size int64, exists bool, err error)
	DeleteObject(ctx context.Context, key string) error
}

// S3Client speaks AWS Signature Version 4 (SigV4) over standard library net/http (zero AWS SDK bloat).
// Compatible with AWS S3, MinIO, RustFS, Ceph RGW, and Cloudflare R2.
type S3Client struct {
	Endpoint        string // e.g. https://s3.ap-southeast-1.amazonaws.com or http://localhost:9000
	Region          string // default "us-east-1"
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	PathStyle       bool // true for MinIO / custom endpoints by default
	HTTP            *http.Client
}

func (c *S3Client) region() string {
	if c.Region != "" {
		return c.Region
	}
	return "us-east-1"
}

func (c *S3Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *S3Client) objectURL(key string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(c.Endpoint, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid S3 endpoint %q", c.Endpoint)
	}
	cleanKey := strings.TrimLeft(key, "/")
	if c.PathStyle || strings.HasPrefix(u.Host, "localhost") || strings.HasPrefix(u.Host, "127.0.0.1") {
		u.Path = strings.TrimRight(u.Path, "/") + "/" + c.Bucket + "/" + cleanKey
	} else {
		u.Host = c.Bucket + "." + u.Host
		u.Path = strings.TrimRight(u.Path, "/") + "/" + cleanKey
	}
	return u, nil
}

// PresignPut produces an AWS SigV4 presigned PUT URL using query-string authentication.
func (c *S3Client) PresignPut(key, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return PresignedRequest{}, err
	}
	headers := map[string]string{}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	signed, err := c.presignURL(http.MethodPut, u, nil, headers, expires, now.UTC())
	if err != nil {
		return PresignedRequest{}, err
	}
	return PresignedRequest{
		URL:       signed,
		Method:    http.MethodPut,
		Headers:   headers,
		ExpiresAt: now.UTC().Add(expires),
	}, nil
}

// PresignGet produces an AWS SigV4 presigned GET URL with Content-Disposition filename attachment headers.
func (c *S3Client) PresignGet(key, filename, contentType string, expires time.Duration, now time.Time) (PresignedRequest, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return PresignedRequest{}, err
	}
	q := url.Values{}
	if filename != "" {
		safe := strings.ReplaceAll(strings.ReplaceAll(filename, `"`, "_"), "\n", "_")
		q.Set("response-content-disposition", fmt.Sprintf(`attachment; filename="%s"`, safe))
	}
	if contentType != "" {
		q.Set("response-content-type", contentType)
	}
	signed, err := c.presignURL(http.MethodGet, u, q, nil, expires, now.UTC())
	if err != nil {
		return PresignedRequest{}, err
	}
	return PresignedRequest{
		URL:       signed,
		Method:    http.MethodGet,
		ExpiresAt: now.UTC().Add(expires),
	}, nil
}

func (c *S3Client) presignURL(method string, u *url.URL, extraQuery url.Values, signHeaders map[string]string, expires time.Duration, t time.Time) (string, error) {
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return "", fmt.Errorf("S3 credentials are not configured")
	}
	sec := int(expires.Seconds())
	if sec <= 0 {
		sec = 900
	}
	if sec > 604800 {
		sec = 604800
	}
	amzDate := t.Format("20060102T150405Z")
	dateStamp := t.Format("20060102")
	scope := dateStamp + "/" + c.region() + "/s3/aws4_request"

	hdrs := map[string]string{"host": u.Host}
	for k, v := range signHeaders {
		hdrs[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	var signedNames []string
	for k := range hdrs {
		signedNames = append(signedNames, k)
	}
	sort.Strings(signedNames)
	var canonicalHeaders strings.Builder
	for _, k := range signedNames {
		canonicalHeaders.WriteString(k)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(hdrs[k])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeadersStr := strings.Join(signedNames, ";")

	q := url.Values{}
	for k, vs := range extraQuery {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", c.AccessKeyID+"/"+scope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.Itoa(sec))
	q.Set("X-Amz-SignedHeaders", signedHeadersStr)
	if c.SessionToken != "" {
		q.Set("X-Amz-Security-Token", c.SessionToken)
	}

	canonicalReq := strings.Join([]string{
		method,
		awsEscapePath(u.Path),
		awsCanonicalQuery(q),
		canonicalHeaders.String(),
		signedHeadersStr,
		"UNSIGNED-PAYLOAD",
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalReq)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(c.signingKey(dateStamp), []byte(stringToSign)))
	out := *u
	out.RawQuery = awsCanonicalQuery(q) + "&X-Amz-Signature=" + sig
	return out.String(), nil
}

func (c *S3Client) doSigned(ctx context.Context, method string, u *url.URL, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256Hex(body)
	req.Header.Set("Host", u.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if c.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", c.SessionToken)
	}

	if c.AccessKeyID != "" && c.SecretAccessKey != "" {
		scope := dateStamp + "/" + c.region() + "/s3/aws4_request"
		signedHeaders := "host;x-amz-content-sha256;x-amz-date"
		canonicalHeaders := "host:" + u.Host + "\nx-amz-content-sha256:" + payloadHash + "\nx-amz-date:" + amzDate + "\n"
		if c.SessionToken != "" {
			signedHeaders += ";x-amz-security-token"
			canonicalHeaders += "x-amz-security-token:" + c.SessionToken + "\n"
		}
		canonicalReq := strings.Join([]string{
			method,
			awsEscapePath(u.Path),
			awsCanonicalQuery(u.Query()),
			canonicalHeaders,
			signedHeaders,
			payloadHash,
		}, "\n")
		stringToSign := strings.Join([]string{
			"AWS4-HMAC-SHA256",
			amzDate,
			scope,
			sha256Hex([]byte(canonicalReq)),
		}, "\n")
		sig := hex.EncodeToString(hmacSHA256(c.signingKey(dateStamp), []byte(stringToSign)))
		req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
			c.AccessKeyID, scope, signedHeaders, sig))
	}
	return c.client().Do(req)
}

func (c *S3Client) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return nil, err
	}
	resp, err := c.doSigned(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("S3 object %q not found", key)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("S3 GET %q returned HTTP %d: %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("S3 object %q exceeds maximum read size (%d bytes)", key, maxBytes)
	}
	return data, nil
}

func (c *S3Client) HeadObject(ctx context.Context, key string) (int64, bool, error) {
	u, err := c.objectURL(key)
	if err != nil {
		return 0, false, err
	}
	resp, err := c.doSigned(ctx, http.MethodHead, u, nil)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, false, fmt.Errorf("S3 HEAD %q returned HTTP %d", key, resp.StatusCode)
	}
	return resp.ContentLength, true, nil
}

func (c *S3Client) DeleteObject(ctx context.Context, key string) error {
	u, err := c.objectURL(key)
	if err != nil {
		return err
	}
	resp, err := c.doSigned(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return nil
	}
	return fmt.Errorf("S3 DELETE %q returned HTTP %d", key, resp.StatusCode)
}

// ListObjects returns keys under prefix (via S3 ListObjectsV2), used by both orphan inspection and S3 Parquet sync.
func (c *S3Client) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	var contToken string
	for {
		u, err := url.Parse(strings.TrimRight(c.Endpoint, "/"))
		if err != nil {
			return nil, err
		}
		if c.PathStyle || strings.HasPrefix(u.Host, "localhost") || strings.HasPrefix(u.Host, "127.0.0.1") {
			u.Path = strings.TrimRight(u.Path, "/") + "/" + c.Bucket
		} else {
			u.Host = c.Bucket + "." + u.Host
			if u.Path == "" {
				u.Path = "/"
			}
		}
		q := url.Values{"list-type": []string{"2"}}
		if prefix != "" {
			q.Set("prefix", prefix)
		}
		if contToken != "" {
			q.Set("continuation-token", contToken)
		}
		u.RawQuery = q.Encode()
		resp, err := c.doSigned(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("S3 ListObjectsV2 returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var parsed struct {
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
			Contents              []struct {
				Key string `xml:"Key"`
			} `xml:"Contents"`
		}
		if err := xml.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("decode ListObjectsV2 XML: %w", err)
		}
		for _, item := range parsed.Contents {
			keys = append(keys, item.Key)
		}
		if !parsed.IsTruncated || parsed.NextContinuationToken == "" {
			break
		}
		contToken = parsed.NextContinuationToken
	}
	sort.Strings(keys)
	return keys, nil
}

func (c *S3Client) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+c.SecretAccessKey), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(c.region()))
	kService := hmacSHA256(kRegion, []byte("s3"))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func awsEscape(s string, encodeSlash bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') ||
			ch == '_' || ch == '-' || ch == '~' || ch == '.' || (ch == '/' && !encodeSlash) {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

func awsEscapePath(p string) string {
	if p == "" {
		return "/"
	}
	return awsEscape(p, false)
}

func awsCanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for k, vs := range q {
		ek := awsEscape(k, true)
		for _, v := range vs {
			pairs = append(pairs, kv{ek, awsEscape(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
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
