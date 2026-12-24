package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/webhook"
)

const (
	// DefaultASRModel is the default model name sent to an OpenAI-compatible transcription API.
	DefaultASRModel = "whisper-1"
	// DefaultASRTimeout bounds a single remote audio transcription HTTP call.
	DefaultASRTimeout = 90 * time.Second
)

// ErrAudioNotConfigured is returned fail-closed (HTTP 503) when an audio file is uploaded
// while ONTO_ASR_URL is not configured.
var ErrAudioNotConfigured = apperr.New(
	http.StatusServiceUnavailable,
	"ASR_NOT_CONFIGURED",
	"audio transcription service is not configured; set ONTO_ASR_URL to enable .mp3/.wav/.m4a/.ogg ingestion",
)

// IsAudioExt reports whether ext is a supported audio transcription file extension.
func IsAudioExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".mp3", ".wav", ".m4a", ".ogg":
		return true
	default:
		return false
	}
}

// Transcriber converts supported audio files into timestamped ExtractionResult chunks.
type Transcriber interface {
	Configured() bool
	Transcribe(ctx context.Context, filename, contentType string, data []byte) (*ExtractionResult, error)
}

// HTTPTranscriber calls an OpenAI-compatible POST /v1/audio/transcriptions endpoint
// (response_format=verbose_json), strictly governed by the active tenant's egress policy.
type HTTPTranscriber struct {
	BaseURL    string
	APIKeyRef  string
	Model      string
	SecretProv webhook.SecretProvider
	Egress     *secrets.EgressStore
	// HTTPClient is optional (used in unit tests). When nil, Egress.Client is used when Egress != nil.
	HTTPClient *http.Client
}

// NewTranscriberFromEnv builds an optional HTTPTranscriber from ONTO_ASR_URL, ONTO_ASR_API_KEY,
// and ONTO_ASR_MODEL. When ONTO_ASR_URL is empty, Configured() returns false and audio uploads fail closed with 503.
func NewTranscriberFromEnv(secretProv webhook.SecretProvider, egress *secrets.EgressStore) *HTTPTranscriber {
	model := strings.TrimSpace(os.Getenv("ONTO_ASR_MODEL"))
	if model == "" {
		model = DefaultASRModel
	}
	return &HTTPTranscriber{
		BaseURL:    strings.TrimSpace(os.Getenv("ONTO_ASR_URL")),
		APIKeyRef:  strings.TrimSpace(os.Getenv("ONTO_ASR_API_KEY")),
		Model:      model,
		SecretProv: secretProv,
		Egress:     egress,
	}
}

// Configured reports whether ONTO_ASR_URL is configured.
func (t *HTTPTranscriber) Configured() bool {
	return t != nil && strings.TrimSpace(t.BaseURL) != ""
}

func (t *HTTPTranscriber) endpointURL() string {
	base := strings.TrimRight(strings.TrimSpace(t.BaseURL), "/")
	if strings.HasSuffix(base, "/audio/transcriptions") {
		return base
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/audio/transcriptions"
	}
	return base + "/v1/audio/transcriptions"
}

type asrSegment struct {
	ID    int     `json:"id"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

type asrVerboseResponse struct {
	Text     string       `json:"text"`
	Language string       `json:"language"`
	Duration float64      `json:"duration"`
	Segments []asrSegment `json:"segments"`
}

// Transcribe sends the audio file to the configured OpenAI-compatible ASR endpoint and builds
// timestamp-attributed chunks ([MM:SS - MM:SS]) for Media Set pgvector RAG indexing.
func (t *HTTPTranscriber) Transcribe(ctx context.Context, filename, contentType string, data []byte) (*ExtractionResult, error) {
	if !t.Configured() {
		return nil, ErrAudioNotConfigured
	}
	if len(data) == 0 {
		return nil, apperr.BadRequest("DOCUMENT_EXTRACT_FAILED", "audio file %q is empty", filename)
	}
	if len(data) > MaxDocumentBytes {
		return nil, apperr.BadRequest("DOCUMENT_EXTRACT_FAILED", "audio file %q exceeds maximum allowed size (%d bytes)", filename, MaxDocumentBytes)
	}

	ext := resolveFileExt(filename, contentType)
	if !IsAudioExt(ext) {
		return nil, apperr.BadRequest("DOCUMENT_EXTRACT_FAILED", "unsupported audio format %q", ext)
	}

	endpoint := t.endpointURL()
	if t.Egress != nil {
		check, err := t.Egress.CheckURL(ctx, endpoint)
		if err != nil {
			return nil, apperr.New(http.StatusInternalServerError, "EGRESS_CHECK_FAILED", "check egress policy for ASR endpoint: %v", err)
		}
		if !check.Allowed {
			return nil, apperr.New(http.StatusForbidden, "EGRESS_DENIED", "ASR endpoint %q blocked by tenant egress policy (%s): %s", check.Host, check.Mode, check.Reason)
		}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	uploadName := filepath.Base(strings.TrimSpace(filename))
	if uploadName == "" || uploadName == "." || uploadName == "/" {
		uploadName = "audio" + ext
	}
	fw, err := mw.CreateFormFile("file", uploadName)
	if err != nil {
		return nil, fmt.Errorf("create ASR multipart file: %w", err)
	}
	if _, err := fw.Write(data); err != nil {
		return nil, fmt.Errorf("write ASR audio payload: %w", err)
	}
	model := strings.TrimSpace(t.Model)
	if model == "" {
		model = DefaultASRModel
	}
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("response_format", "verbose_json")
	_ = mw.WriteField("timestamp_granularities[]", "segment")
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("close ASR multipart body: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "ASR_REQUEST_FAILED", "build ASR request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	apiKey := strings.TrimSpace(t.APIKeyRef)
	if apiKey != "" && t.SecretProv != nil && (strings.HasPrefix(apiKey, "vault://") || strings.HasPrefix(apiKey, "env://") || strings.HasPrefix(apiKey, "secret://")) {
		resolved, rerr := t.SecretProv.Secret(ctx, apiKey)
		if rerr != nil {
			return nil, apperr.New(http.StatusBadGateway, "ASR_AUTH_RESOLVE_FAILED", "resolve ONTO_ASR_API_KEY: %v", rerr)
		}
		apiKey = strings.TrimSpace(resolved)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	client := t.HTTPClient
	if client == nil {
		if t.Egress != nil {
			client = t.Egress.Client(DefaultASRTimeout)
		} else {
			client = &http.Client{Timeout: DefaultASRTimeout}
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		var denied *secrets.EgressDenied
		if errors.As(err, &denied) {
			return nil, apperr.New(http.StatusForbidden, "EGRESS_DENIED", "%s", denied.Error())
		}
		return nil, apperr.New(http.StatusBadGateway, "ASR_UPSTREAM_ERROR", "ASR transcription request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "ASR_UPSTREAM_ERROR", "read ASR response: %v", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(respBytes))
		if len(snippet) > 300 {
			snippet = snippet[:300] + "..."
		}
		return nil, apperr.New(http.StatusBadGateway, "ASR_UPSTREAM_ERROR", "ASR endpoint returned HTTP %d: %s", resp.StatusCode, snippet)
	}

	var parsed asrVerboseResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "ASR_INVALID_RESPONSE", "decode ASR verbose_json response: %v", err)
	}

	return buildAudioExtractionResult(ext, model, &parsed)
}

func buildAudioExtractionResult(ext, model string, parsed *asrVerboseResponse) (*ExtractionResult, error) {
	type cleanedSeg struct {
		start float64
		end   float64
		text  string
	}
	var segs []cleanedSeg
	for _, s := range parsed.Segments {
		txt := strings.TrimSpace(s.Text)
		if txt == "" {
			continue
		}
		start := math.Max(0, s.Start)
		end := math.Max(start, s.End)
		segs = append(segs, cleanedSeg{start: start, end: end, text: txt})
	}

	duration := parsed.Duration
	if duration <= 0 && len(segs) > 0 {
		duration = segs[len(segs)-1].end
	}

	res := &ExtractionResult{
		FileExt:          ext,
		IsAudio:          true,
		AudioDurationSec: duration,
		AudioLanguage:    strings.TrimSpace(parsed.Language),
		AudioModel:       model,
	}

	if len(segs) == 0 {
		plain := normalizeWhitespace(parsed.Text)
		if plain == "" {
			return nil, apperr.New(http.StatusBadGateway, "ASR_EMPTY_TRANSCRIPT", "ASR service returned an empty transcript")
		}
		span := fmt.Sprintf("[%s - %s]", formatAudioTimestamp(0), formatAudioTimestamp(duration))
		parts := splitRunesWithOverlap(plain, DefaultChunkRunes, DefaultOverlapRunes)
		for idx, part := range parts {
			locator := span
			if len(parts) > 1 {
				locator = fmt.Sprintf("%s (#%d)", span, idx+1)
			}
			line := fmt.Sprintf("%s %s", span, part)
			res.Chunks = append(res.Chunks, ExtractedChunk{
				ChunkIndex:    idx,
				Content:       line,
				TokenEstimate: estimateTokens(line),
				PageNumber:    idx + 1,
				SourceLocator: locator,
			})
		}
		res.PageCount = len(res.Chunks)
		res.FullText = fmt.Sprintf("%s %s", span, plain)
		return res, nil
	}

	// Group consecutive timed segments into RAG chunks up to DefaultChunkRunes while keeping exact segment timestamps.
	var fullLines []string
	var curLines []string
	curRunes := 0
	chunkStart := segs[0].start
	chunkEnd := segs[0].end
	chunkIdx := 0

	flush := func() {
		if len(curLines) == 0 {
			return
		}
		content := strings.Join(curLines, "\n")
		locator := fmt.Sprintf("[%s - %s]", formatAudioTimestamp(chunkStart), formatAudioTimestamp(chunkEnd))
		res.Chunks = append(res.Chunks, ExtractedChunk{
			ChunkIndex:    chunkIdx,
			Content:       content,
			TokenEstimate: estimateTokens(content),
			PageNumber:    chunkIdx + 1,
			SourceLocator: locator,
		})
		chunkIdx++
		curLines = nil
		curRunes = 0
	}

	for _, s := range segs {
		line := fmt.Sprintf("[%s - %s] %s", formatAudioTimestamp(s.start), formatAudioTimestamp(s.end), s.text)
		fullLines = append(fullLines, line)
		lineRunes := utf8.RuneCountInString(line)
		if len(curLines) > 0 && curRunes+lineRunes+1 > DefaultChunkRunes {
			flush()
			chunkStart = s.start
		}
		if len(curLines) == 0 {
			chunkStart = s.start
		}
		chunkEnd = s.end
		curLines = append(curLines, line)
		curRunes += lineRunes + 1
	}
	flush()

	res.PageCount = len(res.Chunks)
	res.FullText = strings.Join(fullLines, "\n")
	return res, nil
}

// formatAudioTimestamp renders seconds as MM:SS (or HH:MM:SS for audio >= 1 hour).
func formatAudioTimestamp(sec float64) string {
	if sec < 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		sec = 0
	}
	total := int(math.Floor(sec + 0.5))
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}
