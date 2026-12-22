package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPRerankerReordersAndAuthenticates(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"index": 2, "relevance_score": 0.94},
				{"index": 0, "score": 0.61},
				{"index": 1, "relevance_score": 0.12},
			},
		})
	}))
	defer srv.Close()

	r := &HTTPReranker{
		URL:    srv.URL + "/v1/rerank",
		APIKey: "secret-rerank-token",
		Model:  "bge-reranker-v2-m3",
	}
	res, err := r.Rerank(context.Background(), "hydraulic pump failure", []string{"doc A", "doc B", "doc C"}, 2)
	if err != nil {
		t.Fatalf("Rerank failed: %v", err)
	}
	if gotAuth != "Bearer secret-rerank-token" {
		t.Fatalf("Authorization = %q, want Bearer token", gotAuth)
	}
	if gotBody["model"] != "bge-reranker-v2-m3" || gotBody["query"] != "hydraulic pump failure" {
		t.Fatalf("unexpected request body: %v", gotBody)
	}
	if len(res) != 2 || res[0].Index != 2 || res[0].Score != 0.94 || res[1].Index != 0 || res[1].Score != 0.61 {
		t.Fatalf("unexpected rerank results: %+v", res)
	}
}

func TestHTTPRerankerErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model overloaded", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	r := &HTTPReranker{URL: srv.URL}
	_, err := r.Rerank(context.Background(), "test", []string{"a"}, 1)
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("expected 429 error, got %v", err)
	}
}

func TestNewHTTPRerankerFromEnv(t *testing.T) {
	t.Setenv("ONTO_RERANK_URL", "")
	if got := NewHTTPRerankerFromEnv(); got != nil {
		t.Fatalf("expected untyped nil Reranker interface when ONTO_RERANK_URL is empty, got %#v", got)
	}

	t.Setenv("ONTO_RERANK_URL", "https://rerank.example.test/v1/rerank")
	t.Setenv("ONTO_RERANK_API_KEY", "k-123")
	t.Setenv("ONTO_RERANK_MODEL", "rerank-english-v3.0")
	t.Setenv("ONTO_RERANK_TIMEOUT", "7s")
	raw := NewHTTPRerankerFromEnv()
	got, ok := raw.(*HTTPReranker)
	if !ok || got == nil {
		t.Fatalf("expected *HTTPReranker, got %#v", raw)
	}
	if got.URL != "https://rerank.example.test/v1/rerank" || got.APIKey != "k-123" || got.Model != "rerank-english-v3.0" {
		t.Fatalf("unexpected config: %+v", got)
	}
	if got.Client == nil || got.Client.Timeout != 7*time.Second {
		t.Fatalf("unexpected timeout: %+v", got.Client)
	}
}
