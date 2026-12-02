package search

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFakeEmbedderIsDeterministicAndNormalized(t *testing.T) {
	e := FakeEmbedder{Dim: 16}
	vecs, err := e.Embed(context.Background(), []string{"check brakes", "check brakes", "replace tire"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 3 || len(vecs[0]) != 16 {
		t.Fatalf("vecs = %v", vecs)
	}
	if !floatSliceEqual(vecs[0], vecs[1]) {
		t.Error("identical text must produce identical vectors")
	}
	if floatSliceEqual(vecs[0], vecs[2]) {
		t.Error("different text must not produce identical vectors")
	}
	var norm float64
	for _, f := range vecs[0] {
		norm += float64(f) * float64(f)
	}
	if math.Abs(math.Sqrt(norm)-1) > 1e-6 {
		t.Errorf("||v|| = %v, want 1", math.Sqrt(norm))
	}
}

func TestFakeEmbedderCaseAndWhitespaceInsensitive(t *testing.T) {
	e := FakeEmbedder{}
	vecs, _ := e.Embed(context.Background(), []string{"Check Brakes", "  check brakes  "})
	if !floatSliceEqual(vecs[0], vecs[1]) {
		t.Error("embedding should be case/whitespace insensitive, matching how it will be queried")
	}
}

func TestFakeEmbedderDefaultDimension(t *testing.T) {
	if (FakeEmbedder{}).Dimensions() != 8 {
		t.Error("default dimension should be 8")
	}
}

func floatSliceEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOpenAIEmbedderRequestAndResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "text-embedding-3-small" {
			t.Errorf("body = %v", body)
		}
		inputs, _ := body["input"].([]any)
		resp := map[string]any{"data": []map[string]any{}}
		for i := range inputs {
			resp["data"] = append(resp["data"].([]map[string]any), map[string]any{"index": i, "embedding": []float64{0.1, 0.2, 0.3}})
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	e := &OpenAIEmbedder{URL: srv.URL, APIKey: "sk-test", Model: "text-embedding-3-small", Dim: 3}
	vecs, err := e.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 || len(vecs[0]) != 3 {
		t.Fatalf("vecs = %v", vecs)
	}
	if e.Dimensions() != 3 {
		t.Errorf("Dimensions() = %d", e.Dimensions())
	}
}

func TestOpenAIEmbedderDimensionMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2]}]}`))
	}))
	defer srv.Close()
	e := &OpenAIEmbedder{URL: srv.URL, Dim: 5}
	if _, err := e.Embed(context.Background(), []string{"a"}); err == nil {
		t.Fatal("a 2-dim response against Dim=5 must fail")
	}
}

func TestOpenAIEmbedderEmptyInput(t *testing.T) {
	e := &OpenAIEmbedder{URL: "http://127.0.0.1:1"} // unreachable: must not even be called
	vecs, err := e.Embed(context.Background(), nil)
	if err != nil || vecs != nil {
		t.Errorf("vecs=%v err=%v", vecs, err)
	}
}

func TestOpenAIEmbedderHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer srv.Close()
	e := &OpenAIEmbedder{URL: srv.URL}
	if _, err := e.Embed(context.Background(), []string{"a"}); err == nil {
		t.Fatal("expected an error")
	}
}
