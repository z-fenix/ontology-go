//go:build integration

package media

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// TestIntegrationMediaOOXMLAndAudioTranscriptionRoundTrip verifies live PostgreSQL 19 ingestion,
// chunking, version diffing, and RAG search for .docx, .pptx, and ASR-transcribed .mp3 files,
// as well as fail-closed 503 ASR_NOT_CONFIGURED when ONTO_ASR_URL is unset.
func TestIntegrationMediaOOXMLAndAudioTranscriptionRoundTrip(t *testing.T) {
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
	ont := "media_ooxml_asr_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	store := NewStore(pool, &EmbedderRouter{DefaultMode: EmbeddingModeDeterministic, Dim: DefaultEmbeddingDim})

	set, err := store.CreateMediaSet(ctx, ont, "alice", nil, CreateMediaSetRequest{APIName: "multimodal_docs"})
	if err != nil {
		t.Fatalf("create media set: %v", err)
	}
	defer func() { _ = store.DeleteMediaSet(ctx, ont, set.ID) }()

	// 1. Fail-closed 503 ASR_NOT_CONFIGURED before configuring a transcriber.
	_, err = store.IngestDocument(ctx, IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    set.ID,
		Filename:      "shift-handover.mp3",
		ContentType:   "audio/mpeg",
		Data:          []byte("ID3mock"),
		EmbeddingMode: EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err == nil {
		t.Fatal("expected 503 ASR_NOT_CONFIGURED for unconfigured audio upload")
	}
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "ASR_NOT_CONFIGURED" {
		t.Fatalf("got status=%d code=%q, want 503 ASR_NOT_CONFIGURED", ae.HTTPStatus, ae.Code)
	}

	// 2. Ingest .docx v1 & v2 and verify chunk search + version diff.
	docxV1 := buildSampleDOCX(t, `
		<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Turbine Limit Policy</w:t></w:r></w:p>
		<w:p><w:r><w:t>Standard operating threshold is 650C.</w:t></w:r></w:p>`)
	doc1, err := store.IngestDocument(ctx, IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    set.ID,
		Filename:      "turbine-policy.docx",
		LogicalDocKey: "turbine-policy.docx",
		Data:          docxV1,
		EmbeddingMode: EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest docx v1: %v", err)
	}
	if doc1.FileExt != ".docx" || doc1.VersionNum != 1 {
		t.Fatalf("unexpected docx v1: %+v", doc1)
	}

	docxV2 := buildSampleDOCX(t, `
		<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Turbine Limit Policy</w:t></w:r></w:p>
		<w:p><w:r><w:t>Updated operating threshold is 665C with mandatory borescope.</w:t></w:r></w:p>`)
	doc2, err := store.IngestDocument(ctx, IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    set.ID,
		Filename:      "turbine-policy.docx",
		LogicalDocKey: "turbine-policy.docx",
		ChangeSummary: "Raised EGT threshold to 665C",
		Data:          docxV2,
		EmbeddingMode: EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil || doc2.VersionNum != 2 {
		t.Fatalf("ingest docx v2: doc=%+v err=%v", doc2, err)
	}
	diff, err := store.DiffDocumentVersions(ctx, ont, doc2.ID, 1, 2, nil)
	if err != nil {
		t.Fatalf("diff docx v1->v2: %v", err)
	}
	if diff.Stats.AddedLines == 0 && diff.Stats.RemovedLines == 0 {
		t.Fatalf("expected non-empty diff between docx v1 and v2: %+v", diff)
	}

	// 3. Ingest .pptx with slide 2 speaker notes and verify PageNumber=2 & RAG search.
	pptxData := buildSamplePPTX(t, map[string]string{
		"ppt/slides/slide1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>Executive Summary</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:sld>`,
		"ppt/slides/slide2.xml": `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>Shenzhen Wafer Contingency</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:sld>`,
		"ppt/notesSlides/notesSlide2.xml": `<?xml version="1.0" encoding="UTF-8"?>
<p:notes xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>Activate Osaka backup foundry within 24 hours.</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:notes>`,
	})
	pptxDoc, err := store.IngestDocument(ctx, IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    set.ID,
		Filename:      "contingency-deck.pptx",
		Data:          pptxData,
		EmbeddingMode: EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest pptx: %v", err)
	}
	if pptxDoc.PageCount != 2 {
		t.Fatalf("pptx PageCount = %d, want 2", pptxDoc.PageCount)
	}
	pptxSearch, err := store.SearchChunks(ctx, SearchRequest{
		Ontology:      ont,
		Query:         "Osaka backup foundry",
		Mode:          "keyword",
		EmbeddingMode: EmbeddingModeDeterministic,
	}, nil)
	if err != nil || len(pptxSearch.Hits) == 0 || pptxSearch.Hits[0].PageNumber != 2 {
		t.Fatalf("expected slide 2 speaker-notes RAG hit, got hits=%+v err=%v", pptxSearch, err)
	}

	// 4. Configure mock OpenAI-compatible HTTP ASR server and ingest .mp3 with timestamp chunks.
	asrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "Hydraulics pressure drop detected on Bay 4 valve.",
			"language": "en",
			"duration": 35.0,
			"segments": []map[string]any{
				{"id": 0, "start": 12.0, "end": 35.0, "text": "Hydraulics pressure drop detected on Bay 4 valve."},
			},
		})
	}))
	defer asrSrv.Close()
	u, _ := url.Parse(asrSrv.URL)
	store.Transcriber = &HTTPTranscriber{
		BaseURL: asrSrv.URL,
		Model:   "whisper-1",
		Egress:  secrets.NewEgressStore(nil, u.Host),
	}

	audioDoc, err := store.IngestDocument(ctx, IngestDocumentRequest{
		Ontology:      ont,
		MediaSetID:    set.ID,
		Filename:      "shift-handover.mp3",
		ContentType:   "audio/mpeg",
		Data:          []byte("ID3mock-audio"),
		EmbeddingMode: EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest mp3 via mock ASR: %v", err)
	}
	if audioDoc.FileExt != ".mp3" || audioDoc.Metadata["isAudio"] != true {
		t.Fatalf("expected audio metadata on ingested document, got %+v", audioDoc)
	}
	audioSearch, err := store.SearchChunks(ctx, SearchRequest{
		Ontology:      ont,
		Query:         "Hydraulics pressure drop Bay 4",
		Mode:          "keyword",
		EmbeddingMode: EmbeddingModeDeterministic,
	}, nil)
	if err != nil || len(audioSearch.Hits) == 0 {
		t.Fatalf("expected audio transcript RAG hit, got res=%+v err=%v", audioSearch, err)
	}
	if !strings.Contains(audioSearch.Hits[0].SourceLocator, "[00:12 - 00:35]") {
		t.Errorf("expected timestamped SourceLocator [00:12 - 00:35], got %q", audioSearch.Hits[0].SourceLocator)
	}
}
