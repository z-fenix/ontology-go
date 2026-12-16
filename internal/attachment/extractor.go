package attachment

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

// TextExtractor extracts indexable plain text from BOUND attachments for vector(N) derivedFrom (Spec M3).
// Plain-text formats (.txt, .md, .csv, .json, .yaml, .xml, .html, .log, or text/*) are decoded directly;
// binary formats (.pdf, .docx, images) are forwarded to ExtractorURL (ONTO_TEXT_EXTRACTOR_URL) when set.
type TextExtractor struct {
	Store        MetadataStore
	Blobs        BlobStorage
	ExtractorURL string
	APIKey       string
	MaxBytes     int64
	HTTP         *http.Client
}

func isDirectTextFormat(filename, contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.HasPrefix(ct, "text/") || strings.Contains(ct, "application/json") ||
		strings.Contains(ct, "application/xml") || strings.Contains(ct, "application/yaml") {
		return true
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".txt", ".md", ".markdown", ".csv", ".tsv", ".json", ".yaml", ".yml", ".log", ".xml", ".html":
		return true
	}
	return false
}

// ExtractAttachmentText satisfies search.AttachmentTextReader.
func (e *TextExtractor) ExtractAttachmentText(ctx context.Context, ontology, attachmentID string) (string, error) {
	if e == nil || e.Store == nil || e.Blobs == nil || attachmentID == "" {
		return "", nil
	}
	rec, err := e.Store.Get(ctx, ontology, attachmentID)
	if err != nil || rec == nil || rec.Status != StatusBound {
		return "", err
	}
	maxBytes := e.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 16 << 20 // 16 MiB
	}
	raw, err := e.Blobs.GetObject(ctx, rec.S3Key, maxBytes)
	if err != nil {
		return "", err
	}
	if isDirectTextFormat(rec.Filename, rec.ContentType) {
		if !utf8.Valid(raw) {
			return strings.ToValidUTF8(string(raw), " "), nil
		}
		return strings.TrimSpace(string(raw)), nil
	}
	if strings.TrimSpace(e.ExtractorURL) == "" {
		return "", nil
	}
	return e.callExternalExtractor(ctx, rec, raw)
}

func (e *TextExtractor) callExternalExtractor(ctx context.Context, rec *Record, raw []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.ExtractorURL, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	ct := rec.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Accept", "application/json, text/plain")
	req.Header.Set("X-Attachment-Id", rec.AttachmentID)
	req.Header.Set("X-Filename", rec.Filename)
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	client := e.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("text extractor request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("text extractor returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		var parsed struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", fmt.Errorf("decode text extractor JSON: %w", err)
		}
		return strings.TrimSpace(parsed.Text), nil
	}
	return strings.TrimSpace(string(body)), nil
}
