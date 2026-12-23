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

// TestIntegrationMediaBBoxPersistenceAndCitationRoundTrip proves that PDF coordinate bounding boxes
// extracted during document ingest are persisted in media.chunk.bbox_json, returned in RAG chunk hits,
// and preserved in media.extraction_draft.citation_bboxes under strict PostgreSQL RLS.
func TestIntegrationMediaBBoxPersistenceAndCitationRoundTrip(t *testing.T) {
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
	store := NewStore(pool, &EmbedderRouter{DefaultMode: EmbeddingModeDeterministic, Dim: DefaultEmbeddingDim})
	ont := "media_bbox_" + strconv.FormatInt(time.Now().UnixNano(), 36)

	set, err := store.CreateMediaSet(ctx, ont, "alice", nil, CreateMediaSetRequest{APIName: "manuals"})
	if err != nil {
		t.Fatalf("create media set: %v", err)
	}
	defer func() { _ = store.DeleteMediaSet(ctx, ont, set.ID) }()

	pdfBytes := buildMinimalSinglePagePDF("CFM56 EGT Limit 650C Inspection Procedure")
	doc, err := store.IngestDocument(ctx, IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    set.ID,
		Filename:      "cfm56-egt.pdf",
		Data:          pdfBytes,
		EmbeddingMode: EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest pdf: %v", err)
	}

	chunks, err := store.ListChunks(ctx, ont, doc.ID, nil)
	if err != nil {
		t.Fatalf("list chunks: %v", err)
	}
	if len(chunks) == 0 || len(chunks[0].BBoxes) == 0 {
		t.Fatalf("expected persisted normalized bboxes on PDF chunk, got %+v", chunks)
	}
	b := chunks[0].BBoxes[0]
	if b.Page != 1 || b.X < 0 || b.X > 1 || b.Y < 0 || b.Y > 1 || b.W <= 0 || b.H <= 0 {
		t.Fatalf("invalid normalized bbox persisted: %+v", b)
	}

	searchRes, err := store.SearchChunks(ctx, SearchRequest{
		Ontology:      ont,
		Query:         "CFM56 EGT 650C",
		Mode:          "keyword",
		EmbeddingMode: EmbeddingModeDeterministic,
	}, nil)
	if err != nil {
		t.Fatalf("search chunks: %v", err)
	}
	if len(searchRes.Hits) == 0 || len(searchRes.Hits[0].BBoxes) == 0 {
		t.Fatalf("expected bbox provenance in RAG search hit, got %+v", searchRes.Hits)
	}

	draft, err := store.CreateExtractionDraft(ctx, ExtractionDraft{
		Ontology:         ont,
		MediaSetID:       set.ID,
		DocumentID:       doc.ID,
		DocumentVersion:  1,
		TargetObjectType: "WorkOrder",
		TargetActionType: "createWorkOrder",
		ProviderMode:     "replay",
		ExtractedFields:  map[string]any{"summary": "CFM56 EGT inspection"},
		FieldCitations: []FieldCitation{{
			Field:         "summary",
			Value:         "CFM56 EGT inspection",
			PageNumber:    1,
			SourceLocator: "page 1",
			Quote:         "CFM56 EGT Limit 650C",
			Confidence:    0.92,
			BBoxes:        []CitationBBox{{Page: 1, X: 0.12, Y: 0.11, W: 0.42, H: 0.04}},
		}},
		CreatedBy: "alice",
	})
	if err != nil {
		t.Fatalf("create extraction draft with citation_bboxes: %v", err)
	}
	loaded, err := store.GetExtractionDraft(ctx, ont, draft.ID)
	if err != nil {
		t.Fatalf("get extraction draft: %v", err)
	}
	if len(loaded.CitationBBoxes["summary"]) != 1 || loaded.CitationBBoxes["summary"][0].Page != 1 {
		t.Fatalf("expected citation_bboxes round-trip for summary, got %+v", loaded.CitationBBoxes)
	}
}
