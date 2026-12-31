//go:build integration

package media

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

type stubS3Fetcher struct {
	objects []S3ObjectSummary
	bodies  map[string][]byte
}

func (f *stubS3Fetcher) ListObjects(_ context.Context, _ MediaS3WatchConfig, _ int) ([]S3ObjectSummary, error) {
	return append([]S3ObjectSummary(nil), f.objects...), nil
}

func (f *stubS3Fetcher) GetObject(_ context.Context, _ MediaS3WatchConfig, key string, _ int64) ([]byte, string, error) {
	return append([]byte(nil), f.bodies[key]...), "text/plain", nil
}

func TestIntegrationMediaSetRedactionPolicyAndS3WatchIncrementalStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	orgA := "media-watch-a-" + suffix
	orgB := "media-watch-b-" + suffix
	for _, org := range []string{orgA, orgB} {
		if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1) ON CONFLICT DO NOTHING`, org); err != nil {
			t.Fatalf("seed org %s: %v", org, err)
		}
	}
	t.Cleanup(func() {
		c := context.Background()
		for _, org := range []string{orgA, orgB} {
			_, _ = pool.Exec(c, `DELETE FROM media.s3_watch_cursor WHERE org_id = $1`, org)
			_, _ = pool.Exec(c, `DELETE FROM media.chunk WHERE org_id = $1`, org)
			_, _ = pool.Exec(c, `DELETE FROM media.document_version WHERE org_id = $1`, org)
			_, _ = pool.Exec(c, `DELETE FROM media.document WHERE org_id = $1`, org)
			_, _ = pool.Exec(c, `DELETE FROM media.media_set WHERE org_id = $1`, org)
			_, _ = pool.Exec(c, `DELETE FROM iam.organization WHERE id = $1`, org)
		}
	})

	fetcher := &stubS3Fetcher{
		objects: []S3ObjectSummary{
			{Key: "incoming/patient-1.txt", ETag: "etag-v1", Size: 120},
		},
		bodies: map[string][]byte{
			"incoming/patient-1.txt": []byte("Turbine inspection report for 13812345678 and ID 11010519900101123X email tech@plant.local"),
		},
	}

	st := NewStore(pool, &EmbedderRouter{DefaultMode: EmbeddingModeDeterministic, Dim: DefaultEmbeddingDim})
	st.S3Fetcher = fetcher

	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	ms, err := st.CreateMediaSet(ctxA, "mro", "alice", nil, CreateMediaSetRequest{
		APIName:     "inspections_watch",
		DisplayName: "Inspections S3 Watch",
		S3Watch: &MediaS3WatchConfig{
			Enabled:             true,
			Bucket:              "plant-docs",
			Prefix:              "incoming/",
			PollIntervalSeconds: 30,
			EmbeddingMode:       EmbeddingModeDeterministic,
		},
		RedactionPolicy: &MediaRedactionPolicy{
			BuiltInDetectors: []string{DetectorCNIDCard, DetectorPhone, DetectorEmail},
		},
	})
	if err != nil {
		t.Fatalf("CreateMediaSet failed: %v", err)
	}

	// Pass 1: ingests new S3 object and triggers callback once.
	callbacks := 0
	res1, err := st.SyncS3WatchOnce(ctxA, "mro", ms.ID, "alice", nil, func(_ context.Context, doc *Document, _ []byte) error {
		callbacks++
		return nil
	})
	if err != nil {
		t.Fatalf("SyncS3WatchOnce pass 1 failed: %v", err)
	}
	if res1.IngestedCount != 1 || res1.SkippedCount != 0 || callbacks != 1 {
		t.Fatalf("unexpected pass 1 result: %+v callbacks=%d", res1, callbacks)
	}

	// Verify PII was scrubbed BEFORE chunking/indexing and RAG search returns redacted text only.
	searchRes, err := st.SearchChunks(ctxA, SearchRequest{
		Ontology:      "mro",
		MediaSetID:    ms.ID,
		Query:         "Turbine inspection",
		Mode:          "keyword",
		EmbeddingMode: EmbeddingModeDeterministic,
	}, nil)
	if err != nil || len(searchRes.Hits) == 0 {
		t.Fatalf("SearchChunks expected hit, got %+v err=%v", searchRes, err)
	}
	hitText := searchRes.Hits[0].Content
	if strings.Contains(hitText, "13812345678") || strings.Contains(hitText, "11010519900101123X") || strings.Contains(hitText, "tech@plant.local") {
		t.Fatalf("PII leaked into indexed/RAG chunk: %q", hitText)
	}
	if !strings.Contains(hitText, "[REDACTED:PHONE]") || !strings.Contains(hitText, "[REDACTED:CN_ID_CARD]") || !strings.Contains(hitText, "[REDACTED:EMAIL]") {
		t.Fatalf("expected deterministic redaction markers in chunk: %q", hitText)
	}

	// Pass 2 with identical ETag & size: skipped incrementally!
	res2, err := st.SyncS3WatchOnce(ctxA, "mro", ms.ID, "alice", nil, func(_ context.Context, _ *Document, _ []byte) error {
		callbacks++
		return nil
	})
	if err != nil {
		t.Fatalf("SyncS3WatchOnce pass 2 failed: %v", err)
	}
	if res2.IngestedCount != 0 || res2.SkippedCount != 1 || callbacks != 1 {
		t.Fatalf("expected pass 2 skip, got %+v callbacks=%d", res2, callbacks)
	}

	// Pass 3 with updated ETag: re-ingests as v2!
	fetcher.objects[0].ETag = "etag-v2"
	fetcher.objects[0].Size = 140
	fetcher.bodies["incoming/patient-1.txt"] = []byte("Updated turbine inspection note contact 13900001111")
	res3, err := st.SyncS3WatchOnce(ctxA, "mro", ms.ID, "alice", nil, nil)
	if err != nil || res3.IngestedCount != 1 {
		t.Fatalf("expected pass 3 re-ingest on ETag change, got %+v err=%v", res3, err)
	}

	// Verify strict RLS tenant isolation on cursors.
	cursorsA, err := st.ListS3WatchCursors(ctxA, "mro", ms.ID, 50)
	if err != nil || len(cursorsA) != 1 || cursorsA[0].ETag != "etag-v2" {
		t.Fatalf("orgA expected 1 cursor at etag-v2, got %+v err=%v", cursorsA, err)
	}
	if _, err := st.ListS3WatchCursors(ctxB, "mro", ms.ID, 50); err == nil {
		t.Fatal("orgB must not see orgA MediaSet or cursors under strict RLS")
	}
}
