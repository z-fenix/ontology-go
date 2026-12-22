package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// RerankResult represents one scored document returned by a Reranker.
type RerankResult struct {
	Index int     `json:"index"`
	Score float64 `json:"relevance_score"`
}

// Reranker re-scores candidate documents against a natural-language query.
type Reranker interface {
	Rerank(ctx context.Context, query string, docs []string, topN int) ([]RerankResult, error)
}

// HTTPReranker calls any standard Cohere / Jina / BGE-Reranker / vLLM compatible HTTP /rerank endpoint.
type HTTPReranker struct {
	URL    string
	APIKey string
	Model  string
	Client *http.Client
}

// NewHTTPRerankerFromEnv configures an HTTPReranker from ONTO_RERANK_* environment variables.
// Returns an untyped nil Reranker interface when ONTO_RERANK_URL is unset so callers fail closed
// with 503 RERANK_NOT_CONFIGURED without risking a typed-nil interface value.
func NewHTTPRerankerFromEnv() Reranker {
	u := strings.TrimSpace(os.Getenv("ONTO_RERANK_URL"))
	if u == "" {
		return nil
	}
	timeout := 15 * time.Second
	if raw := strings.TrimSpace(os.Getenv("ONTO_RERANK_TIMEOUT")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			timeout = d
		}
	}
	return &HTTPReranker{
		URL:    u,
		APIKey: strings.TrimSpace(os.Getenv("ONTO_RERANK_API_KEY")),
		Model:  strings.TrimSpace(os.Getenv("ONTO_RERANK_MODEL")),
		Client: &http.Client{Timeout: timeout},
	}
}

func (r *HTTPReranker) Rerank(ctx context.Context, query string, docs []string, topN int) ([]RerankResult, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	if topN <= 0 || topN > len(docs) {
		topN = len(docs)
	}
	payload := map[string]any{
		"query":     query,
		"documents": docs,
		"top_n":     topN,
	}
	if r.Model != "" {
		payload["model"] = r.Model
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if r.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.APIKey)
	}
	cli := r.Client
	if cli == nil {
		cli = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read rerank response: %w", err)
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rerank provider returned %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Results []struct {
			Index          int      `json:"index"`
			RelevanceScore *float64 `json:"relevance_score"`
			Score          *float64 `json:"score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode rerank response: %w", err)
	}
	out := make([]RerankResult, 0, len(parsed.Results))
	for _, item := range parsed.Results {
		if item.Index < 0 || item.Index >= len(docs) {
			continue
		}
		sc := 0.0
		if item.RelevanceScore != nil {
			sc = *item.RelevanceScore
		} else if item.Score != nil {
			sc = *item.Score
		}
		out = append(out, RerankResult{Index: item.Index, Score: sc})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Index < out[j].Index
	})
	if len(out) > topN {
		out = out[:topN]
	}
	return out, nil
}
