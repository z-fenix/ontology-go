package media

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestExtractMarkdownAndExcelAndCSV(t *testing.T) {
	md := `# Engine Maintenance SOP
## EGT Overheat Troubleshooting
When exhaust gas temperature exceeds 650C on CFM56-7B engines, immediately inspect fuel nozzles and schedule borescope inspection.

## Hydraulic Leak Check
Inspect green system reservoir pressure before dispatch.`

	res, err := ExtractDocument("cfm56-sop.md", "text/markdown", []byte(md))
	if err != nil {
		t.Fatalf("ExtractDocument md: %v", err)
	}
	if len(res.Chunks) < 2 {
		t.Fatalf("expected >=2 chunks from markdown sections, got %d", len(res.Chunks))
	}
	if !strings.Contains(res.Chunks[0].SourceLocator, "EGT Overheat") && !strings.Contains(res.Chunks[1].SourceLocator, "EGT Overheat") {
		t.Fatalf("expected markdown heading in SourceLocator, got %+v", res.Chunks)
	}

	// Build a real in-memory XLSX workbook using excelize
	wb := excelize.NewFile()
	sheet := wb.GetSheetName(0)
	_ = wb.SetSheetRow(sheet, "A1", &[]string{"PartNumber", "Description", "LeadTimeDays"})
	_ = wb.SetSheetRow(sheet, "A2", &[]string{"CFM-NOZZLE-01", "Fuel Nozzle Assembly", "14"})
	_ = wb.SetSheetRow(sheet, "A3", &[]string{"HYD-SEAL-09", "Hydraulic Actuator Seal", "5"})
	var buf bytes.Buffer
	if err := wb.Write(&buf); err != nil {
		t.Fatalf("write xlsx: %v", err)
	}
	xres, err := ExtractDocument("parts-catalog.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", buf.Bytes())
	if err != nil {
		t.Fatalf("ExtractDocument xlsx: %v", err)
	}
	if len(xres.Chunks) != 1 || xres.Chunks[0].SheetName != sheet || xres.Chunks[0].RowRange == "" {
		t.Fatalf("unexpected xlsx chunks: %+v", xres.Chunks)
	}
	if !strings.Contains(xres.Chunks[0].Content, "Fuel Nozzle Assembly") {
		t.Fatalf("missing row content in xlsx chunk: %s", xres.Chunks[0].Content)
	}

	// CSV extraction
	csvData := "orderId,supplier,status\nORD-1,Shenzhen-Precision,AT_RISK\nORD-2,Shanghai-Chip,ON_TRACK\n"
	cres, err := ExtractDocument("orders.csv", "text/csv", []byte(csvData))
	if err != nil || len(cres.Chunks) != 1 || !strings.Contains(cres.Chunks[0].Content, "Shenzhen-Precision") {
		t.Fatalf("ExtractDocument csv failed: err=%v res=%+v", err, cres)
	}
}

func TestExtractRealPDF(t *testing.T) {
	pdfBytes := buildMinimalSinglePagePDF("CFM56-7B EGT overheat limit is 650C. Replace fuel nozzle immediately.")
	res, err := ExtractDocument("manual.pdf", "application/pdf", pdfBytes)
	if err != nil {
		t.Fatalf("ExtractDocument pdf: %v", err)
	}
	if res.PageCount != 1 || len(res.Chunks) == 0 {
		t.Fatalf("unexpected pdf extraction result: %+v", res)
	}
	if res.Chunks[0].PageNumber != 1 || res.Chunks[0].SourceLocator != "第 1 页" {
		t.Fatalf("unexpected pdf locator: %+v", res.Chunks[0])
	}
	if !strings.Contains(res.Chunks[0].Content, "CFM56-7B") {
		t.Fatalf("expected extracted PDF text to contain CFM56-7B, got %q", res.Chunks[0].Content)
	}
}

func TestEmbedderRouterExplicitModeAndSemanticSimilarity(t *testing.T) {
	// Live mode without provider MUST return explicit error (503) — never silent fallback!
	router := &EmbedderRouter{DefaultMode: EmbeddingModeLive, Dim: 1024}
	if _, _, err := router.Resolve(""); err == nil {
		t.Fatalf("expected explicit 503 error when live embedder is not configured")
	}

	// Explicit opt-in deterministic mode succeeds and ranks matching technical text higher!
	emb, mode, err := router.Resolve(EmbeddingModeDeterministic)
	if err != nil || mode != EmbeddingModeDeterministic {
		t.Fatalf("deterministic resolve failed: mode=%q err=%v", mode, err)
	}
	vecs, err := emb.Embed(context.Background(), []string{
		"发动机排气温度 EGT 超过 650 度 燃油喷嘴检查",
		"当发动机 EGT 排气温度超过 650 摄氏度时，请立即停飞并检查燃油喷嘴与高压涡轮叶片。",
		"员工差旅报销标准与财务季度预算审批流程说明。",
	})
	if err != nil || len(vecs) != 3 {
		t.Fatalf("Embed failed: err=%v len=%d", err, len(vecs))
	}
	simRelevant := cosine(vecs[0], vecs[1])
	simUnrelated := cosine(vecs[0], vecs[2])
	if simRelevant <= simUnrelated {
		t.Fatalf("expected relevant doc similarity (%.4f) > unrelated (%.4f)", simRelevant, simUnrelated)
	}
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// buildMinimalSinglePagePDF constructs a valid single-page PDF 1.4 binary containing plain ASCII text.
func buildMinimalSinglePagePDF(text string) []byte {
	stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET\n", strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(text))
	objs := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n",
		"4 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n",
		fmt.Sprintf("5 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), stream),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, obj := range objs {
		offsets[i+1] = b.Len()
		b.WriteString(obj)
	}
	xrefPos := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefPos)
	return b.Bytes()
}
