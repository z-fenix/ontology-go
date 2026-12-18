package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func TestExtractImageAndScannedPDF(t *testing.T) {
	// Generate a real 32x16 PNG image in memory.
	img := image.NewRGBA(image.Rect(0, 0, 32, 16))
	img.Set(0, 0, color.RGBA{R: 30, G: 100, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	res, err := ExtractDocument("hydraulic-leak-photo.png", "image/png", buf.Bytes())
	if err != nil {
		t.Fatalf("ExtractDocument png: %v", err)
	}
	if !res.IsImage || res.ImageWidth != 32 || res.ImageHeight != 16 || !res.NeedsVisionOCR {
		t.Fatalf("unexpected image extraction result: %+v", res)
	}
	if len(res.Chunks) != 1 || res.Chunks[0].PageNumber != 1 {
		t.Fatalf("unexpected image chunks: %+v", res.Chunks)
	}

	// Corrupted PNG bytes must be rejected explicitly.
	if _, err := ExtractDocument("corrupt.png", "image/png", []byte("not-a-real-png")); err == nil {
		t.Fatalf("expected error for corrupted png bytes")
	}

	// Scanned PDF with 0 text streams must ingest with NeedsVisionOCR=true rather than failing.
	scannedPDF := buildEmptySinglePagePDF()
	pres, err := ExtractDocument("scanned-logbook.pdf", "application/pdf", scannedPDF)
	if err != nil {
		t.Fatalf("ExtractDocument scanned pdf: %v", err)
	}
	if !pres.NeedsVisionOCR || pres.PageCount != 1 || len(pres.Chunks) != 1 {
		t.Fatalf("expected scanned pdf placeholder chunk, got %+v", pres)
	}
}

func TestComputeDocumentDiffLinesAndChunks(t *testing.T) {
	v1 := &DocumentVersion{
		DocumentID:    "doc_1",
		LogicalDocKey: "sop-hydraulic.md",
		VersionNum:    1,
		SHA256:        "aaa111",
		TextSnapshot:  "# Hydraulic Inspection SOP\nLine A: Check pressure 3000 PSI.\nLine B: Replace green pump seal.\nLine C: Sign off logbook.",
		Chunks: []ChunkSnapshot{
			{ChunkIndex: 0, PageNumber: 1, SourceLocator: "Hydraulic Inspection SOP", Content: "Check pressure 3000 PSI."},
			{ChunkIndex: 1, PageNumber: 2, SourceLocator: "Sign-off Checklist", Content: "Sign off logbook."},
		},
	}
	v2 := &DocumentVersion{
		DocumentID:    "doc_1",
		LogicalDocKey: "sop-hydraulic.md",
		VersionNum:    2,
		SHA256:        "bbb222",
		TextSnapshot:  "# Hydraulic Inspection SOP\nLine A: Check pressure 3200 PSI.\nLine B: Replace green pump seal.\nLine C: Sign off logbook.\nLine D: Attach borescope photo.",
		Chunks: []ChunkSnapshot{
			{ChunkIndex: 0, PageNumber: 1, SourceLocator: "Hydraulic Inspection SOP", Content: "Check pressure 3200 PSI."},
			{ChunkIndex: 1, PageNumber: 2, SourceLocator: "Sign-off Checklist", Content: "Sign off logbook."},
			{ChunkIndex: 2, PageNumber: 3, SourceLocator: "Photo Attachment", Content: "Attach borescope photo."},
		},
	}

	diff := ComputeDocumentDiff(v1, v2)
	if diff.Identical {
		t.Fatalf("expected versions to differ")
	}
	if diff.Stats.AddedLines != 2 || diff.Stats.RemovedLines != 1 || diff.Stats.UnchangedLines != 3 {
		t.Fatalf("unexpected line diff stats: %+v lines=%+v", diff.Stats, diff.Lines)
	}
	if diff.Stats.ModifiedChunks != 1 || diff.Stats.AddedChunks != 1 || diff.Stats.UnchangedChunks != 1 {
		t.Fatalf("unexpected chunk diff stats: %+v chunks=%+v", diff.Stats, diff.Chunks)
	}
}

func TestVisionExtractorStrictLive503AndReplayAndMockLive(t *testing.T) {
	minP, maxP := 1.0, 5.0
	compiled := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", DisplayName: "维修工单", PrimaryKey: "workOrderId"},
		},
		ActionTypes: map[string]*spec.ActionType{
			"createWorkOrder": {
				APIName:     "createWorkOrder",
				DisplayName: "创建维修工单",
				ParamOrder:  []string{"aircraft", "summary", "priority", "estimatedCost"},
				Parameters: map[string]*spec.ActionParam{
					"aircraft":      {APIName: "aircraft", DisplayName: "飞机", Type: spec.ParamType{Kind: spec.KindObjectRef, ObjectType: "Aircraft"}, Required: true},
					"summary":       {APIName: "summary", DisplayName: "故障摘要", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}, Required: true},
					"priority":      {APIName: "priority", DisplayName: "优先级", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TInteger}, Required: true, Constraints: spec.Constraints{Min: &minP, Max: &maxP}},
					"estimatedCost": {APIName: "estimatedCost", DisplayName: "预估费用", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDouble}, Required: false},
				},
				Rules: []spec.Rule{{Kind: spec.RuleCreate, ObjectType: "WorkOrder"}},
			},
		},
	}

	doc := &Document{ID: "doc_insp", Filename: "inspection-9V-SKA.md", FileExt: ".md", PageCount: 2}
	chunks := []ChunkRecord{
		{
			ChunkIndex:    0,
			PageNumber:    1,
			SourceLocator: "第 1 页 · 缺陷报告",
			Content:       "# 绿系统液压管路渗漏排查\n机号：9V-SKA\n优先级：1\n预估费用：42500.5",
		},
	}

	// 1. Live mode without API key MUST strictly return HTTP 503 VISION_PROVIDER_NOT_CONFIGURED!
	unconfigured := &VisionExtractor{Provider: "openai"}
	_, err := unconfigured.Extract(context.Background(), compiled, doc, chunks, nil, ExtractDraftRequest{
		DocumentID:       doc.ID,
		TargetActionType: "createWorkOrder",
		ProviderMode:     VisionModeLive,
	})
	if err == nil {
		t.Fatalf("expected 503 error when live Vision LLM is unconfigured")
	}
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VISION_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 VISION_PROVIDER_NOT_CONFIGURED, got %T %v", err, err)
	}

	// 2. Explicit replay mode extracts structured fields + page-level citations deterministically.
	out, err := unconfigured.Extract(context.Background(), compiled, doc, chunks, nil, ExtractDraftRequest{
		DocumentID:       doc.ID,
		TargetActionType: "createWorkOrder",
		ProviderMode:     VisionModeReplay,
	})
	if err != nil {
		t.Fatalf("replay Extract failed: %v", err)
	}
	if out.ProviderMode != VisionModeReplay || out.TargetObjectType != "WorkOrder" {
		t.Fatalf("unexpected replay metadata: %+v", out)
	}
	if out.Fields["aircraft"] != "9V-SKA" {
		t.Fatalf("expected aircraft=9V-SKA, got %#v", out.Fields["aircraft"])
	}
	if out.Fields["priority"] != int64(1) {
		t.Fatalf("expected priority=1, got %#v", out.Fields["priority"])
	}
	if out.Fields["estimatedCost"] != 42500.5 {
		t.Fatalf("expected estimatedCost=42500.5, got %#v", out.Fields["estimatedCost"])
	}
	if len(out.Citations) < 3 {
		t.Fatalf("expected >=3 field citations, got %+v", out.Citations)
	}

	// 3. Configured live OpenAI-compatible Vision endpoint transmits Base64 image_url and parses structured JSON.
	var sawImageURL bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		if strings.Contains(string(b), "data:image/png;base64,") {
			sawImageURL = true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"content": `{"fields":{"aircraft":"9V-SKB","summary":"主起落架刹车磨损","priority":2,"estimatedCost":38000},"citations":[{"field":"aircraft","value":"9V-SKB","pageNumber":1,"sourceLocator":"Image Header","quote":"Tail: 9V-SKB","confidence":0.98}],"warnings":[]}`,
					},
				},
			},
		})
	}))
	defer srv.Close()

	liveExec := &VisionExtractor{
		Provider:  "openai",
		BaseURL:   srv.URL,
		APIKeyRef: "sk-test-key",
		Model:     "gpt-4o-mini",
		HTTP:      srv.Client(),
	}
	imgDoc := &Document{ID: "doc_img", Filename: "brake-scan.png", FileExt: ".png", ContentType: "image/png", PageCount: 1}
	liveOut, err := liveExec.Extract(context.Background(), compiled, imgDoc, chunks, []byte{0x89, 0x50, 0x4e, 0x47}, ExtractDraftRequest{
		DocumentID:       imgDoc.ID,
		TargetActionType: "createWorkOrder",
		ProviderMode:     VisionModeLive,
	})
	if err != nil {
		t.Fatalf("live Extract failed: %v", err)
	}
	if !sawImageURL {
		t.Fatalf("expected live OpenAI Vision request to embed Base64 data:image/png;base64 URI")
	}
	if liveOut.ProviderMode != VisionModeLive || liveOut.Fields["aircraft"] != "9V-SKB" || liveOut.Fields["priority"] != int64(2) {
		t.Fatalf("unexpected live Vision output: %+v", liveOut)
	}
}

func buildEmptySinglePagePDF() []byte {
	objs := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>\nendobj\n",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, obj := range objs {
		offsets[i+1] = b.Len()
		b.WriteString(obj)
	}
	xrefPos := b.Len()
	b.WriteString("xref\n0 4\n0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		b.WriteString(strings.Repeat("0", 10-len(string(rune('0')))))
		// use fmt-free exact 10-digit offset
		s := []byte("0000000000")
		v := offsets[i]
		for pos := 9; pos >= 0 && v > 0; pos-- {
			s[pos] = byte('0' + v%10)
			v /= 10
		}
		b.Reset()
		break
	}
	// Rebuild cleanly using proper offsets.
	b.Reset()
	b.WriteString("%PDF-1.4\n")
	for i, obj := range objs {
		offsets[i+1] = b.Len()
		b.WriteString(obj)
	}
	xrefPos = b.Len()
	b.WriteString("xref\n0 4\n0000000000 65535 f \n")
	for i := 1; i <= len(objs); i++ {
		s := []byte("0000000000")
		v := offsets[i]
		for pos := 9; pos >= 0 && v > 0; pos-- {
			s[pos] = byte('0' + v%10)
			v /= 10
		}
		b.Write(s)
		b.WriteString(" 00000 n \n")
	}
	b.WriteString("trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n")
	var xrefStr []byte
	v := xrefPos
	if v == 0 {
		xrefStr = []byte{'0'}
	} else {
		for v > 0 {
			xrefStr = append([]byte{byte('0' + v%10)}, xrefStr...)
			v /= 10
		}
	}
	b.Write(xrefStr)
	b.WriteString("\n%%EOF\n")
	return b.Bytes()
}
