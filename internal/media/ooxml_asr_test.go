package media

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func buildSampleDOCX(t *testing.T, bodyInnerXML string) []byte {
	t.Helper()
	docXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>` + bodyInnerXML + `</w:body>
</w:document>`
	return buildTestZip(t, map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`,
		"word/document.xml":   docXML,
	})
}

func buildSamplePPTX(t *testing.T, slides map[string]string) []byte {
	t.Helper()
	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"></Types>`,
	}
	for k, v := range slides {
		files[k] = v
	}
	return buildTestZip(t, files)
}

func TestExtractDOCXHeadingsParagraphsAndTables(t *testing.T) {
	body := `
    <w:p>
      <w:pPr><w:pStyle w:val="Heading1"/></w:pPr>
      <w:r><w:t>CFM56 Inspection Bulletin</w:t></w:r>
    </w:p>
    <w:p>
      <w:r><w:t>Inspect high-pressure turbine blades when EGT exceeds </w:t></w:r>
      <w:r><w:t>660C for 3 consecutive cycles.</w:t></w:r>
    </w:p>
    <w:tbl>
      <w:tr>
        <w:tc><w:p><w:r><w:t>Stage</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>Limit</w:t></w:r></w:p></w:tc>
      </w:tr>
      <w:tr>
        <w:tc><w:p><w:r><w:t>HPT</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>660C</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
    <w:p>
      <w:pPr><w:pStyle w:val="Heading2"/></w:pPr>
      <w:r><w:t>Sign-Off Checklist</w:t></w:r>
    </w:p>
    <w:p>
      <w:r><w:t>Record borescope photos in Maintenance Log.</w:t></w:r>
    </w:p>`
	data := buildSampleDOCX(t, body)

	res, err := ExtractDocument("cfm56-bulletin.docx", "", data)
	if err != nil {
		t.Fatalf("ExtractDocument(.docx): %v", err)
	}
	if res.FileExt != ".docx" {
		t.Fatalf("FileExt = %q, want .docx", res.FileExt)
	}
	if res.PageCount != 2 {
		t.Fatalf("PageCount (sections) = %d, want 2", res.PageCount)
	}
	if !strings.Contains(res.FullText, "# CFM56 Inspection Bulletin") {
		t.Errorf("missing Heading1 in FullText:\n%s", res.FullText)
	}
	if !strings.Contains(res.FullText, "| Stage | Limit |\n| --- | --- |\n| HPT | 660C |") {
		t.Errorf("missing Markdown table in FullText:\n%s", res.FullText)
	}
	if !strings.Contains(res.FullText, "## Sign-Off Checklist") {
		t.Errorf("missing Heading2 in FullText:\n%s", res.FullText)
	}
	if len(res.Chunks) != 2 {
		t.Fatalf("expected 2 section chunks, got %d: %+v", len(res.Chunks), res.Chunks)
	}
	if res.Chunks[0].SourceLocator != "CFM56 Inspection Bulletin" {
		t.Errorf("chunk[0] locator = %q, want heading", res.Chunks[0].SourceLocator)
	}
	if res.Chunks[1].SourceLocator != "Sign-Off Checklist" {
		t.Errorf("chunk[1] locator = %q, want heading", res.Chunks[1].SourceLocator)
	}

	// Verify content-type sniffing when filename omits extension.
	sniffed, err := ExtractDocument("bulletin-upload", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", data)
	if err != nil || sniffed.FileExt != ".docx" {
		t.Fatalf("expected MIME sniffed .docx, got res=%+v err=%v", sniffed, err)
	}
}

func TestExtractPPTXSlidesTablesAndSpeakerNotes(t *testing.T) {
	slide1 := `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree>
    <p:sp>
      <p:nvSpPr><p:nvPr><p:ph type="ctrTitle"/></p:nvPr></p:nvSpPr>
      <p:txBody><a:p><a:r><a:t>Q4 Supply Chain Risk Review</a:t></a:r></a:p></p:txBody>
    </p:sp>
    <p:sp>
      <p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr>
      <p:txBody><a:p><a:r><a:t>Port congestion impacts 7nm MCU lead time.</a:t></a:r></a:p></p:txBody>
    </p:sp>
  </p:spTree></p:cSld>
</p:sld>`
	slide1Rels := `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide" Target="../notesSlides/notesSlide1.xml"/>
</Relationships>`
	notes1 := `<?xml version="1.0" encoding="UTF-8"?>
<p:notes xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree>
    <p:sp>
      <p:nvSpPr><p:nvPr><p:ph type="sldNum"/></p:nvPr></p:nvSpPr>
      <p:txBody><a:p><a:r><a:t>1</a:t></a:r></a:p></p:txBody>
    </p:sp>
    <p:sp>
      <p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr>
      <p:txBody><a:p><a:r><a:t>Escalate air-freight rerouting if delay exceeds 48h.</a:t></a:r></a:p></p:txBody>
    </p:sp>
  </p:spTree></p:cSld>
</p:notes>`
	slide2 := `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree>
    <p:sp>
      <p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>
      <p:txBody><a:p><a:r><a:t>Carrier SLA Matrix</a:t></a:r></a:p></p:txBody>
    </p:sp>
    <p:graphicFrame><a:graphic><a:graphicData>
      <a:tbl>
        <a:tr><a:tc><a:txBody><a:p><a:r><a:t>Carrier</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>Mode</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
        <a:tr><a:tc><a:txBody><a:p><a:r><a:t>DHL Express</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>AIR</a:t></a:r></a:p></a:txBody></a:tc></a:tr>
      </a:tbl>
    </a:graphicData></a:graphic></p:graphicFrame>
  </p:spTree></p:cSld>
</p:sld>`
	slide10 := `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree>
    <p:sp>
      <p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>
      <p:txBody><a:p><a:r><a:t>Appendix Action Plan</a:t></a:r></a:p></p:txBody>
    </p:sp>
  </p:spTree></p:cSld>
</p:sld>`

	data := buildSamplePPTX(t, map[string]string{
		"ppt/slides/slide10.xml":           slide10,
		"ppt/slides/slide2.xml":            slide2,
		"ppt/slides/slide1.xml":            slide1,
		"ppt/slides/_rels/slide1.xml.rels": slide1Rels,
		"ppt/notesSlides/notesSlide1.xml":  notes1,
	})

	res, err := ExtractDocument("q4-review.pptx", "", data)
	if err != nil {
		t.Fatalf("ExtractDocument(.pptx): %v", err)
	}
	if res.FileExt != ".pptx" || res.PageCount != 3 {
		t.Fatalf("got FileExt=%q PageCount=%d, want .pptx and 3", res.FileExt, res.PageCount)
	}
	if len(res.Chunks) != 3 {
		t.Fatalf("expected 3 slide chunks sorted numerically, got %d", len(res.Chunks))
	}
	// Verify numeric sorting (1 -> 2 -> 10, not 1 -> 10 -> 2).
	if res.Chunks[0].PageNumber != 1 || res.Chunks[1].PageNumber != 2 || res.Chunks[2].PageNumber != 10 {
		t.Fatalf("unexpected slide page order: %d, %d, %d", res.Chunks[0].PageNumber, res.Chunks[1].PageNumber, res.Chunks[2].PageNumber)
	}
	if !strings.Contains(res.Chunks[0].Content, "# Q4 Supply Chain Risk Review") ||
		!strings.Contains(res.Chunks[0].Content, "[Speaker Notes]") ||
		!strings.Contains(res.Chunks[0].Content, "Escalate air-freight rerouting") {
		t.Errorf("slide 1 missing title or speaker notes:\n%s", res.Chunks[0].Content)
	}
	if !strings.Contains(res.Chunks[1].Content, "| Carrier | Mode |\n| --- | --- |\n| DHL Express | AIR |") {
		t.Errorf("slide 2 missing Markdown table:\n%s", res.Chunks[1].Content)
	}
}

func TestExtractOOXMLInvalidArchives(t *testing.T) {
	if _, err := ExtractDocument("bad.docx", "", []byte("not-a-zip")); err == nil {
		t.Fatal("expected error on corrupt docx")
	}
	emptyZip := buildTestZip(t, map[string]string{"readme.txt": "hello"})
	if _, err := ExtractDocument("missing-doc.docx", "", emptyZip); err == nil {
		t.Fatal("expected error when word/document.xml is missing")
	}
	if _, err := ExtractDocument("missing-slides.pptx", "", emptyZip); err == nil {
		t.Fatal("expected error when pptx has no slides")
	}
}

func TestASRTranscriberFailClosedAndEgressAndVerboseJSON(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")

	// 1. Fail-closed 503 ASR_NOT_CONFIGURED when ONTO_ASR_URL is unset.
	unconfigured := &HTTPTranscriber{}
	if unconfigured.Configured() {
		t.Fatal("expected unconfigured transcriber")
	}
	_, err := unconfigured.Transcribe(ctx, "briefing.mp3", "audio/mpeg", []byte("ID3fake"))
	if err == nil {
		t.Fatal("expected 503 ASR_NOT_CONFIGURED")
	}
	ae := apperr.As(err)
	if ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "ASR_NOT_CONFIGURED" {
		t.Fatalf("got status=%d code=%q, want 503 ASR_NOT_CONFIGURED", ae.HTTPStatus, ae.Code)
	}
	// Direct ExtractDocument on audio also fails closed with 503 ASR_NOT_CONFIGURED.
	if _, derr := ExtractDocument("briefing.wav", "audio/wav", []byte("RIFFfake")); !errors.Is(derr, ErrAudioNotConfigured) {
		t.Fatalf("expected ErrAudioNotConfigured from ExtractDocument, got %v", derr)
	}

	// 2. Mock OpenAI-compatible HTTP ASR server.
	var gotAuth, gotModel, gotFormat, gotFilename string
	var gotPayloadLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotModel = r.FormValue("model")
		gotFormat = r.FormValue("response_format")
		f, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		gotFilename = hdr.Filename
		b, _ := io.ReadAll(f)
		gotPayloadLen = len(b)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "Engine two vibration spiked during climb. Maintenance team requested borescope.",
			"language": "en",
			"duration": 42.6,
			"segments": []map[string]any{
				{"id": 0, "start": 12.0, "end": 24.4, "text": "Engine two vibration spiked during climb."},
				{"id": 1, "start": 25.0, "end": 42.6, "text": "Maintenance team requested borescope."},
			},
		})
	}))
	defer srv.Close()

	// 2a. Tenant egress allowlist blocks the ASR host when not allowed.
	blockedEgress := secrets.NewEgressStore(nil)
	blocked := &HTTPTranscriber{
		BaseURL: srv.URL,
		Model:   "whisper-1",
		Egress:  blockedEgress,
	}
	if _, err := blocked.Transcribe(ctx, "cockpit-call.mp3", "audio/mpeg", []byte("audio-bytes")); err == nil {
		t.Fatal("expected egress denial when ASR host is not allowlisted")
	} else if ae := apperr.As(err); ae.HTTPStatus != http.StatusForbidden || ae.Code != "EGRESS_DENIED" {
		t.Fatalf("got status=%d code=%q, want 403 EGRESS_DENIED", ae.HTTPStatus, ae.Code)
	}

	// 2b. When operator/tenant egress allowlists the host, transcription succeeds with timestamped chunks.
	u, _ := url.Parse(srv.URL)
	allowedEgress := secrets.NewEgressStore(nil, u.Host)
	okASR := &HTTPTranscriber{
		BaseURL:   srv.URL,
		APIKeyRef: "sk-asr-test-token",
		Model:     "whisper-large-v3",
		Egress:    allowedEgress,
	}
	res, err := okASR.Transcribe(ctx, "cockpit-call.m4a", "audio/mp4", []byte("fake-m4a-payload"))
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if gotAuth != "Bearer sk-asr-test-token" || gotModel != "whisper-large-v3" || gotFormat != "verbose_json" || gotFilename != "cockpit-call.m4a" || gotPayloadLen != len("fake-m4a-payload") {
		t.Fatalf("unexpected ASR request: auth=%q model=%q format=%q file=%q len=%d", gotAuth, gotModel, gotFormat, gotFilename, gotPayloadLen)
	}
	if !res.IsAudio || res.FileExt != ".m4a" || res.AudioLanguage != "en" || res.AudioModel != "whisper-large-v3" {
		t.Fatalf("unexpected audio metadata: %+v", res)
	}
	if len(res.Chunks) != 1 {
		t.Fatalf("expected 1 grouped chunk, got %d", len(res.Chunks))
	}
	if res.Chunks[0].SourceLocator != "[00:12 - 00:43]" {
		t.Errorf("SourceLocator = %q, want [00:12 - 00:43]", res.Chunks[0].SourceLocator)
	}
	if !strings.Contains(res.Chunks[0].Content, "[00:12 - 00:24] Engine two vibration spiked during climb.") ||
		!strings.Contains(res.Chunks[0].Content, "[00:25 - 00:43] Maintenance team requested borescope.") {
		t.Errorf("unexpected timestamped chunk content:\n%s", res.Chunks[0].Content)
	}

	// 3. Upstream HTTP 500 surfaces clean 502 ASR_UPSTREAM_ERROR.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "asr worker overloaded", http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	fu, _ := url.Parse(failSrv.URL)
	failASR := &HTTPTranscriber{BaseURL: failSrv.URL, Egress: secrets.NewEgressStore(nil, fu.Host)}
	if _, err := failASR.Transcribe(ctx, "call.ogg", "audio/ogg", []byte("ogg-bytes")); err == nil {
		t.Fatal("expected upstream error")
	} else if ae := apperr.As(err); ae.HTTPStatus != http.StatusBadGateway || ae.Code != "ASR_UPSTREAM_ERROR" {
		t.Fatalf("got status=%d code=%q, want 502 ASR_UPSTREAM_ERROR", ae.HTTPStatus, ae.Code)
	}
}
