package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
)

// Embedder turns text into a fixed-size vector for a vector(N)+derivedFrom property. Swappable so
// tests and environments without a real embedding provider can run deterministically.
type Embedder interface {
	// Embed returns one vector per input text, same order, length == Dimensions().
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	// Dimensions is the vector length this embedder produces; must match the property's
	// vector(N) declaration, checked once when the index is created.
	Dimensions() int
}

// OpenAIEmbedder calls an OpenAI-compatible POST /v1/embeddings endpoint (OpenAI itself, or any
// of the many services — vLLM, Ollama's /v1 shim, Azure OpenAI, local providers — that mirror its
// request/response shape).
type OpenAIEmbedder struct {
	// URL is the embeddings endpoint, e.g. https://api.openai.com/v1/embeddings.
	URL string
	// APIKey, if set, is sent as "Authorization: Bearer <APIKey>".
	APIKey string
	Model  string
	// Dim is the expected vector length (required: the response does not have to restate it).
	Dim int
	// Client defaults to a client with obs.Transport (tracing).
	Client *http.Client
}

func (e *OpenAIEmbedder) client() *http.Client {
	if e.Client != nil {
		return e.Client
	}
	e.Client = &http.Client{Transport: obs.Transport(nil), Timeout: 30 * time.Second}
	return e.Client
}

// Dimensions implements Embedder.
func (e *OpenAIEmbedder) Dimensions() int { return e.Dim }

// Embed implements Embedder.
func (e *OpenAIEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	start := time.Now()
	out, err := e.embed(ctx, texts)
	metrics.ObserveEmbedding(err, time.Since(start))
	return out, err
}

func (e *OpenAIEmbedder) embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(map[string]any{"model": e.Model, "input": texts})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	resp, err := e.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("embeddings: request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embeddings: HTTP %d: %s", resp.StatusCode, truncate(string(raw), 2048))
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("embeddings: invalid response: %w", err)
	}
	out := make([][]float32, len(texts))
	for _, d := range parsed.Data {
		if d.Index < 0 || d.Index >= len(out) {
			continue
		}
		if e.Dim > 0 && len(d.Embedding) != e.Dim {
			return nil, fmt.Errorf("embeddings: provider returned a %d-dimensional vector, expected %d", len(d.Embedding), e.Dim)
		}
		out[d.Index] = d.Embedding
	}
	for i, v := range out {
		if v == nil {
			return nil, fmt.Errorf("embeddings: provider returned no vector for input %d", i)
		}
	}
	return out, nil
}

// FakeEmbedder produces a deterministic vector from a hash of the text, for tests and demos
// without a real embedding provider. It is not semantically meaningful: do not use it to judge
// relevance, only to exercise the index/query plumbing end to end.
type FakeEmbedder struct {
	Dim int
}

// Dimensions implements Embedder.
func (f FakeEmbedder) Dimensions() int {
	if f.Dim > 0 {
		return f.Dim
	}
	return 8
}

// Embed implements Embedder.
func (f FakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	dim := f.Dimensions()
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = fakeVector(t, dim)
	}
	return out, nil
}

// fakeVector hashes t with SHA-256, repeats the digest to fill dim floats in [-1, 1), and
// L2-normalizes the result so cosine similarity behaves like a real embedding's would (closer
// for repeated/overlapping text, bounded magnitude) even though the direction carries no
// semantic meaning.
func fakeVector(t string, dim int) []float32 {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(t))))
	v := make([]float32, dim)
	var norm float64
	for i := range v {
		b := sum[i%len(sum)]
		f := float64(b)/127.5 - 1
		v[i] = float32(f)
		norm += f * f
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		return v
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / norm)
	}
	return v
}
