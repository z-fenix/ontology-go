package media

import (
	"context"
	"encoding/binary"
	"hash/fnv"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/webhook"
)

const (
	// DefaultEmbeddingDim matches media.chunk.embedding vector(1024) and obj_vector.object_embedding vector(1024).
	DefaultEmbeddingDim = 1024

	// EmbeddingModeLive requires a configured live Embedding API provider (returns 503 if unconfigured).
	EmbeddingModeLive = "live"
	// EmbeddingModeDeterministic is an explicit opt-in offline/test mode producing deterministic L2-normalized token vectors.
	EmbeddingModeDeterministic = "deterministic"
	// EmbeddingModeHeader lets API callers explicitly opt in to deterministic mode per request.
	EmbeddingModeHeader = "X-Embedding-Mode"
)

// EmbedderRouter explicitly separates live Embedding API calls from deterministic test vectors.
// It NEVER silently falls back from live to deterministic: missing live configuration returns 503.
type EmbedderRouter struct {
	Live        search.Embedder
	DefaultMode string // live (default) | deterministic
	Dim         int
}

// NewEmbedderRouterFromEnv builds an EmbedderRouter from ONTO_EMBEDDING_* (or legacy ONTO_EMBEDDER_*),
// resolving vault:// or env:// API keys through secretProv when provided.
func NewEmbedderRouterFromEnv(secretProv webhook.SecretProvider) *EmbedderRouter {
	dim := DefaultEmbeddingDim
	for _, k := range []string{"ONTO_EMBEDDING_DIM", "ONTO_EMBEDDER_DIMENSIONS"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				dim = n
				break
			}
		}
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_EMBEDDING_MODE")))
	if mode != EmbeddingModeDeterministic {
		mode = EmbeddingModeLive
	}

	url := firstNonEmptyEnv("ONTO_EMBEDDING_URL", "ONTO_EMBEDDER_URL")
	apiKey := firstNonEmptyEnv("ONTO_EMBEDDING_API_KEY", "ONTO_EMBEDDER_API_KEY")
	model := firstNonEmptyEnv("ONTO_EMBEDDING_MODEL", "ONTO_EMBEDDER_MODEL")
	if model == "" {
		model = "text-embedding-3-small"
	}

	var live search.Embedder
	if url != "" {
		live = &secretAwareOpenAIEmbedder{
			URL:        url,
			APIKeyRef:  apiKey,
			Model:      model,
			Dim:        dim,
			SecretProv: secretProv,
		}
	}
	return &EmbedderRouter{
		Live:        live,
		DefaultMode: mode,
		Dim:         dim,
	}
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// Dimensions returns the target vector width (default 1024).
func (r *EmbedderRouter) Dimensions() int {
	if r != nil && r.Dim > 0 {
		return r.Dim
	}
	return DefaultEmbeddingDim
}

// Resolve selects the embedder for requestedMode (from X-Embedding-Mode header or request field).
// Returns 503 EMBEDDING_PROVIDER_NOT_CONFIGURED if live mode is selected without a configured live provider.
func (r *EmbedderRouter) Resolve(requestedMode string) (search.Embedder, string, error) {
	mode := strings.ToLower(strings.TrimSpace(requestedMode))
	if mode == "" {
		if r != nil && r.DefaultMode != "" {
			mode = r.DefaultMode
		} else {
			mode = EmbeddingModeLive
		}
	}
	switch mode {
	case EmbeddingModeDeterministic:
		return &DeterministicTokenEmbedder{Dim: r.Dimensions()}, EmbeddingModeDeterministic, nil
	case EmbeddingModeLive:
		if r == nil || r.Live == nil {
			return nil, EmbeddingModeLive, apperr.New(
				http.StatusServiceUnavailable,
				"EMBEDDING_PROVIDER_NOT_CONFIGURED",
				"live embedding provider is not configured (set ONTO_EMBEDDING_URL/ONTO_EMBEDDING_API_KEY, or explicitly opt in with X-Embedding-Mode: deterministic)",
			)
		}
		return r.Live, EmbeddingModeLive, nil
	default:
		return nil, "", apperr.BadRequest("INVALID_EMBEDDING_MODE", "embedding mode must be 'live' or 'deterministic'; got %q", requestedMode)
	}
}

// secretAwareOpenAIEmbedder resolves vault:// or env:// API key references per-tenant before calling OpenAI embeddings.
type secretAwareOpenAIEmbedder struct {
	URL        string
	APIKeyRef  string
	Model      string
	Dim        int
	SecretProv webhook.SecretProvider
}

func (e *secretAwareOpenAIEmbedder) Dimensions() int { return e.Dim }

func (e *secretAwareOpenAIEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	key := e.APIKeyRef
	if e.SecretProv != nil && (strings.HasPrefix(key, "vault://") || strings.HasPrefix(key, "env://")) {
		resolved, err := e.SecretProv.Secret(ctx, key)
		if err != nil {
			return nil, err
		}
		key = resolved
	}
	client := &search.OpenAIEmbedder{
		URL:    e.URL,
		APIKey: key,
		Model:  e.Model,
		Dim:    e.Dim,
	}
	return client.Embed(ctx, texts)
}

// DeterministicTokenEmbedder projects English word tokens and CJK character bigrams/unigrams into
// a fixed-dimension L2-normalized vector via signed feature hashing (Weinberger hashing trick).
// It is 100% deterministic offline and produces genuinely meaningful lexical/semantic overlap scores
// for testing and offline development when explicitly opted into via X-Embedding-Mode: deterministic.
type DeterministicTokenEmbedder struct {
	Dim int
}

// Dimensions implements search.Embedder.
func (d *DeterministicTokenEmbedder) Dimensions() int {
	if d != nil && d.Dim > 0 {
		return d.Dim
	}
	return DefaultEmbeddingDim
}

// Embed implements search.Embedder.
func (d *DeterministicTokenEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	dim := d.Dimensions()
	out := make([][]float32, len(texts))
	for i, text := range texts {
		out[i] = hashTokenVector(text, dim)
	}
	return out, nil
}

func hashTokenVector(text string, dim int) []float32 {
	vec := make([]float64, dim)
	features := extractWeightedFeatures(text)
	for feat, weight := range features {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feat))
		sum := h.Sum64()
		idx := int(sum % uint64(dim))
		sign := 1.0
		if (sum>>63)&1 == 1 {
			sign = -1.0
		}
		vec[idx] += sign * weight
		// Secondary hash projection reduces collision variance.
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], sum^0x9e3779b97f4a7c15)
		h2 := fnv.New64a()
		_, _ = h2.Write(buf[:])
		sum2 := h2.Sum64()
		idx2 := int(sum2 % uint64(dim))
		sign2 := 1.0
		if (sum2>>63)&1 == 1 {
			sign2 = -1.0
		}
		vec[idx2] += sign2 * weight * 0.5
	}
	var norm float64
	for _, v := range vec {
		norm += v * v
	}
	out := make([]float32, dim)
	if norm == 0 {
		out[0] = 1.0
		return out
	}
	inv := 1.0 / math.Sqrt(norm)
	for i, v := range vec {
		out[i] = float32(v * inv)
	}
	return out
}

func extractWeightedFeatures(text string) map[string]float64 {
	counts := map[string]float64{}
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return counts
	}
	var wordBuf []rune
	var cjkRunes []rune
	flushWord := func() {
		if len(wordBuf) == 0 {
			return
		}
		w := string(wordBuf)
		counts["w:"+w] += 1.5
		if len(wordBuf) >= 4 {
			for i := 0; i <= len(wordBuf)-3; i++ {
				counts["g3:"+string(wordBuf[i:i+3])] += 0.4
			}
		}
		wordBuf = wordBuf[:0]
	}
	for _, r := range lower {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			counts["c1:"+string(r)] += 1.0
			cjkRunes = append(cjkRunes, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			if len(cjkRunes) > 0 {
				addCJKGrams(counts, cjkRunes)
				cjkRunes = cjkRunes[:0]
			}
			wordBuf = append(wordBuf, r)
		default:
			flushWord()
			if len(cjkRunes) > 0 {
				addCJKGrams(counts, cjkRunes)
				cjkRunes = cjkRunes[:0]
			}
		}
	}
	flushWord()
	if len(cjkRunes) > 0 {
		addCJKGrams(counts, cjkRunes)
	}
	// Sublinear TF scaling: 1 + log(tf)
	for k, v := range counts {
		counts[k] = 1.0 + math.Log(v)
	}
	return counts
}

func addCJKGrams(counts map[string]float64, runes []rune) {
	for i := 0; i+1 < len(runes); i++ {
		counts["c2:"+string(runes[i:i+2])] += 2.0
	}
	for i := 0; i+2 < len(runes); i++ {
		counts["c3:"+string(runes[i:i+3])] += 1.5
	}
}
