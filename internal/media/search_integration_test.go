//go:build integration

package media

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// fixedEmbedder gives every text the same vector.
type fixedEmbedder struct{}

func (fixedEmbedder) Dimensions() int { return DefaultEmbeddingDim }
func (fixedEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = make([]float32, DefaultEmbeddingDim)
		out[i][0] = 1
	}
	return out, nil
}

// The distance between vectors of different embedders means nothing, so a semantic search finds only documents
// embedded the way the query is. Requires ONTO_TEST_DSN with migrations applied.
func TestSemanticSearchComparesVectorsOfOneEmbedder(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ctx := tenant.WithOrg(context.Background(), "default")
	store := NewStore(pool, &EmbedderRouter{Live: fixedEmbedder{}, DefaultMode: EmbeddingModeLive, Dim: DefaultEmbeddingDim})
	ont := "media_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	set, err := store.CreateMediaSet(ctx, ont, "alice", nil, CreateMediaSetRequest{APIName: "manuals"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.DeleteMediaSet(ctx, ont, set.ID) }()
	for mode, name := range map[string]string{EmbeddingModeLive: "embedded.txt", EmbeddingModeDeterministic: "hashed.txt"} {
		if _, err := store.IngestDocument(ctx, IngestDocumentRequest{Ontology: ont, MediaSetID: set.ID, Filename: name,
			Data: []byte("Borescope inspection of " + name), EmbeddingMode: mode, UploadedBy: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	find := func(mode, embedding, query string) (names []string) {
		t.Helper()
		res, err := store.SearchChunks(ctx, SearchRequest{Ontology: ont, Query: query, Mode: mode, EmbeddingMode: embedding}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range res.Hits {
			names = append(names, h.Filename)
		}
		return names
	}
	if got := find("semantic", "", "borescope"); len(got) != 1 || got[0] != "embedded.txt" {
		t.Errorf("live search found %v, want only embedded.txt", got)
	}
	if got := find("semantic", EmbeddingModeDeterministic, "borescope"); len(got) != 1 || got[0] != "hashed.txt" {
		t.Errorf("deterministic search found %v, want only hashed.txt", got)
	}
	if got := find("hybrid", "", "Borescope inspection"); len(got) != 2 {
		t.Errorf("hybrid search found %v, want both by their words", got)
	}
}
