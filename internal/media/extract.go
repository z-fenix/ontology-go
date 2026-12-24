// Package media implements governed Media Sets document ingestion (.pdf, .docx, .pptx, .xlsx, .csv,
// .md, .txt, images, and optional ASR-transcribed audio), page/slide/sheet/timestamp-attributed chunking,
// and PostgreSQL pgvector HNSW semantic/hybrid RAG retrieval.
package media

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"github.com/xuri/excelize/v2"
)

const (
	DefaultChunkRunes   = 800
	DefaultOverlapRunes = 140
	MaxDocumentBytes    = 25 << 20 // 25 MiB per uploaded document
)

// CitationBBox represents a normalized [0,1] top-left origin bounding box on a document page
// for coordinate-level PDF.js and image citation highlighting.
type CitationBBox struct {
	Page int     `json:"page"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	W    float64 `json:"w"`
	H    float64 `json:"h"`
}

// ExtractedChunk is one traceable text segment produced from a document.
type ExtractedChunk struct {
	ChunkIndex    int            `json:"chunkIndex"`
	Content       string         `json:"content"`
	TokenEstimate int            `json:"tokenEstimate"`
	PageNumber    int            `json:"pageNumber,omitempty"`
	SheetName     string         `json:"sheetName,omitempty"`
	RowRange      string         `json:"rowRange,omitempty"`
	SourceLocator string         `json:"sourceLocator"`
	BBoxes        []CitationBBox `json:"bboxes,omitempty"`
}

// ExtractionResult captures extracted metadata, clean full text snapshot, and ordered traceable chunks.
type ExtractionResult struct {
	FileExt          string
	PageCount        int
	FullText         string
	Chunks           []ExtractedChunk
	IsImage          bool
	ImageWidth       int
	ImageHeight      int
	NeedsVisionOCR   bool
	IsAudio          bool
	AudioDurationSec float64
	AudioLanguage    string
	AudioModel       string
}

// IsImageExt reports whether ext is a supported multimodal image file extension.
func IsImageExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	default:
		return false
	}
}

func resolveFileExt(filename, contentType string) string {
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(filename)))
	if ext != "" {
		return ext
	}
	ctLower := strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case strings.Contains(ctLower, "pdf"):
		return ".pdf"
	case strings.Contains(ctLower, "wordprocessingml") || strings.Contains(ctLower, "msword"):
		return ".docx"
	case strings.Contains(ctLower, "presentationml") || strings.Contains(ctLower, "powerpoint"):
		return ".pptx"
	case strings.Contains(ctLower, "audio/mpeg") || strings.Contains(ctLower, "audio/mp3"):
		return ".mp3"
	case strings.Contains(ctLower, "audio/wav") || strings.Contains(ctLower, "audio/x-wav") || strings.Contains(ctLower, "audio/wave"):
		return ".wav"
	case strings.Contains(ctLower, "audio/mp4") || strings.Contains(ctLower, "audio/m4a") || strings.Contains(ctLower, "audio/x-m4a"):
		return ".m4a"
	case strings.Contains(ctLower, "audio/ogg") || strings.Contains(ctLower, "application/ogg"):
		return ".ogg"
	case strings.Contains(ctLower, "png"):
		return ".png"
	case strings.Contains(ctLower, "jpeg") || strings.Contains(ctLower, "jpg"):
		return ".jpg"
	case strings.Contains(ctLower, "webp"):
		return ".webp"
	case strings.Contains(ctLower, "spreadsheetml"):
		return ".xlsx"
	case strings.Contains(ctLower, "csv"):
		return ".csv"
	case strings.Contains(ctLower, "markdown"):
		return ".md"
	default:
		return ".txt"
	}
}

// ExtractDocument parses .pdf, .docx, .pptx, .xlsx, .csv, .md, .txt, .json, .yaml, or multimodal images
// (.png, .jpg, .webp) into a clean full-text snapshot and ordered traceable chunks.
// Audio formats (.mp3, .wav, .m4a, .ogg) require a configured Transcriber via Store.IngestDocument.
func ExtractDocument(filename, contentType string, data []byte) (*ExtractionResult, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("document %q is empty", filename)
	}
	if len(data) > MaxDocumentBytes {
		return nil, fmt.Errorf("document %q exceeds maximum allowed size (%d bytes)", filename, MaxDocumentBytes)
	}
	ext := resolveFileExt(filename, contentType)

	switch ext {
	case ".pdf":
		return extractPDF(filename, data)
	case ".docx":
		return extractDOCX(data)
	case ".pptx":
		return extractPPTX(data)
	case ".mp3", ".wav", ".m4a", ".ogg":
		return nil, ErrAudioNotConfigured
	case ".png", ".jpg", ".jpeg", ".webp":
		return extractImage(filename, ext, data)
	case ".xlsx":
		return extractXLSX(data)
	case ".csv":
		return extractCSV(data)
	case ".md", ".markdown", ".txt", ".json", ".yaml", ".yml", ".log":
		return extractPlainText(ext, string(data))
	default:
		return nil, fmt.Errorf("unsupported document format %q (supported: .pdf, .docx, .pptx, .png, .jpg, .webp, .xlsx, .csv, .md, .txt, .json, .yaml, .mp3, .wav, .m4a, .ogg)", ext)
	}
}

func extractImage(filename, ext string, data []byte) (*ExtractionResult, error) {
	width, height := 0, 0
	if ext == ".webp" {
		if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
			return nil, fmt.Errorf("invalid webp image header in %q", filename)
		}
	} else {
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("decode image %q: %w", filename, err)
		}
		width, height = cfg.Width, cfg.Height
	}
	dimLabel := "unknown dimensions"
	if width > 0 && height > 0 {
		dimLabel = fmt.Sprintf("%dx%d", width, height)
	}
	desc := fmt.Sprintf("[Multimodal Image Asset] File: %s | Format: %s | Resolution: %s | Size: %d bytes\nVisual document stored for Multimodal Vision LLM structured extraction.",
		filename, strings.ToUpper(strings.TrimPrefix(ext, ".")), dimLabel, len(data))
	return &ExtractionResult{
		FileExt:        ext,
		PageCount:      1,
		FullText:       desc,
		IsImage:        true,
		ImageWidth:     width,
		ImageHeight:    height,
		NeedsVisionOCR: true,
		Chunks: []ExtractedChunk{
			{
				ChunkIndex:    0,
				Content:       desc,
				TokenEstimate: estimateTokens(desc),
				PageNumber:    1,
				SourceLocator: "视觉页面 1 (Image)",
			},
		},
	}, nil
}

func extractPDF(filename string, data []byte) (*ExtractionResult, error) {
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("parse pdf: %w", err)
	}
	numPages := r.NumPage()
	if numPages <= 0 {
		return nil, fmt.Errorf("pdf contains 0 pages")
	}
	res := &ExtractionResult{FileExt: ".pdf", PageCount: numPages}
	idx := 0
	var pageTexts []string
	for p := 1; p <= numPages; p++ {
		page := r.Page(p)
		if page.V.IsNull() {
			continue
		}
		text, err := page.GetPlainText(nil)
		if err != nil {
			continue
		}
		text = normalizeWhitespace(text)
		if text == "" {
			continue
		}
		pageTexts = append(pageTexts, fmt.Sprintf("[Page %d]\n%s", p, text))
		pageBBox := computePDFPageTextBBox(page, p)
		parts := splitRunesWithOverlap(text, DefaultChunkRunes, DefaultOverlapRunes)
		for partIdx, part := range parts {
			var bboxes []CitationBBox
			if pageBBox != nil {
				bboxes = []CitationBBox{sliceVerticalBBox(*pageBBox, partIdx, len(parts))}
			}
			res.Chunks = append(res.Chunks, ExtractedChunk{
				ChunkIndex:    idx,
				Content:       part,
				TokenEstimate: estimateTokens(part),
				PageNumber:    p,
				SourceLocator: fmt.Sprintf("第 %d 页", p),
				BBoxes:        bboxes,
			})
			idx++
		}
	}
	if len(res.Chunks) == 0 {
		// Scanned image-only PDF: preserve raw PDF binary so Multimodal Vision LLM can extract structured fields.
		res.NeedsVisionOCR = true
		placeholder := fmt.Sprintf("[Scanned PDF Asset] File: %s | Pages: %d | Size: %d bytes\nNo embedded text layer detected; ready for Multimodal Vision LLM extraction.",
			filename, numPages, len(data))
		res.FullText = placeholder
		res.Chunks = []ExtractedChunk{
			{
				ChunkIndex:    0,
				Content:       placeholder,
				TokenEstimate: estimateTokens(placeholder),
				PageNumber:    1,
				SourceLocator: "第 1 页 (扫描影像)",
			},
		}
		return res, nil
	}
	res.FullText = strings.Join(pageTexts, "\n\n")
	return res, nil
}

func pdfPageDimensions(page pdf.Page) (w, h float64) {
	w, h = 612.0, 792.0 // US Letter default when MediaBox is absent
	if page.V.IsNull() {
		return w, h
	}
	mb := page.V.Key("MediaBox")
	if mb.Kind() == pdf.Array && mb.Len() == 4 {
		x0 := mb.Index(0).Float64()
		y0 := mb.Index(1).Float64()
		x1 := mb.Index(2).Float64()
		y1 := mb.Index(3).Float64()
		if x1-x0 > 10 && y1-y0 > 10 {
			return x1 - x0, y1 - y0
		}
	}
	return w, h
}

func computePDFPageTextBBox(page pdf.Page, pageNum int) *CitationBBox {
	content := page.Content()
	if len(content.Text) == 0 {
		return nil
	}
	pageW, pageH := pdfPageDimensions(page)
	minX, minY := 1e9, 1e9
	maxX, maxY := -1e9, -1e9
	found := false
	for _, t := range content.Text {
		if strings.TrimSpace(t.S) == "" {
			continue
		}
		x0 := t.X
		x1 := t.X + t.W
		if t.W <= 0 {
			x1 = t.X + t.FontSize*0.6*float64(len([]rune(t.S)))
		}
		y0 := t.Y
		y1 := t.Y + t.FontSize
		if t.FontSize <= 0 {
			y1 = t.Y + 12
		}
		if x0 < minX {
			minX = x0
		}
		if x1 > maxX {
			maxX = x1
		}
		if y0 < minY {
			minY = y0
		}
		if y1 > maxY {
			maxY = y1
		}
		found = true
	}
	if !found || maxX <= minX || maxY <= minY {
		return nil
	}
	// Convert PDF bottom-left coordinates into normalized [0,1] top-left coordinates.
	nx := clamp01(minX / pageW)
	ny := clamp01(1.0 - (maxY / pageH))
	nw := clamp01((maxX - minX) / pageW)
	nh := clamp01((maxY - minY) / pageH)
	if nx+nw > 1.0 {
		nw = 1.0 - nx
	}
	if ny+nh > 1.0 {
		nh = 1.0 - ny
	}
	if nw < 0.01 || nh < 0.01 {
		return nil
	}
	return &CitationBBox{Page: pageNum, X: round4(nx), Y: round4(ny), W: round4(nw), H: round4(nh)}
}

func sliceVerticalBBox(box CitationBBox, idx, total int) CitationBBox {
	if total <= 1 {
		return box
	}
	bandH := box.H / float64(total)
	return CitationBBox{
		Page: box.Page,
		X:    box.X,
		Y:    round4(clamp01(box.Y + bandH*float64(idx))),
		W:    box.W,
		H:    round4(clamp01(bandH)),
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round4(v float64) float64 {
	return float64(int(v*10000+0.5)) / 10000.0
}

func extractXLSX(data []byte) (*ExtractionResult, error) {
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse xlsx: %w", err)
	}
	defer func() { _ = f.Close() }()

	sheets := f.GetSheetList()
	res := &ExtractionResult{FileExt: ".xlsx", PageCount: len(sheets)}
	idx := 0
	for _, sheet := range sheets {
		rows, err := f.GetRows(sheet)
		if err != nil || len(rows) == 0 {
			continue
		}
		header := formatTableRow(rows[0])
		const batchSize = 20
		startRow := 1
		if len(rows) > 1 {
			startRow = 2
		}
		for i := startRow - 1; i < len(rows); i += batchSize {
			end := i + batchSize
			if end > len(rows) {
				end = len(rows)
			}
			var sb strings.Builder
			if header != "" && i > 0 {
				sb.WriteString("Headers: ")
				sb.WriteString(header)
				sb.WriteString("\n")
			}
			for rIdx := i; rIdx < end; rIdx++ {
				line := formatTableRow(rows[rIdx])
				if line != "" {
					fmt.Fprintf(&sb, "Row %d: %s\n", rIdx+1, line)
				}
			}
			content := strings.TrimSpace(sb.String())
			if content == "" {
				continue
			}
			rowRange := fmt.Sprintf("R%d-R%d", i+1, end)
			res.Chunks = append(res.Chunks, ExtractedChunk{
				ChunkIndex:    idx,
				Content:       content,
				TokenEstimate: estimateTokens(content),
				SheetName:     sheet,
				RowRange:      rowRange,
				SourceLocator: fmt.Sprintf("%s %s", sheet, rowRange),
			})
			idx++
		}
	}
	if len(res.Chunks) == 0 {
		return nil, fmt.Errorf("no non-empty rows found in xlsx workbook")
	}
	var allParts []string
	for _, c := range res.Chunks {
		allParts = append(allParts, fmt.Sprintf("[%s]\n%s", c.SourceLocator, c.Content))
	}
	res.FullText = strings.Join(allParts, "\n\n")
	return res, nil
}

func extractCSV(data []byte) (*ExtractionResult, error) {
	cr := csv.NewReader(bytes.NewReader(data))
	cr.FieldsPerRecord = -1
	var rows [][]string
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse csv: %w", err)
		}
		rows = append(rows, rec)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("csv file is empty")
	}
	res := &ExtractionResult{FileExt: ".csv", PageCount: 1}
	header := formatTableRow(rows[0])
	const batchSize = 25
	idx := 0
	for i := 0; i < len(rows); i += batchSize {
		end := i + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		var sb strings.Builder
		if header != "" && i > 0 {
			sb.WriteString("Headers: ")
			sb.WriteString(header)
			sb.WriteString("\n")
		}
		for rIdx := i; rIdx < end; rIdx++ {
			line := formatTableRow(rows[rIdx])
			if line != "" {
				fmt.Fprintf(&sb, "Row %d: %s\n", rIdx+1, line)
			}
		}
		content := strings.TrimSpace(sb.String())
		if content == "" {
			continue
		}
		rowRange := fmt.Sprintf("R%d-R%d", i+1, end)
		res.Chunks = append(res.Chunks, ExtractedChunk{
			ChunkIndex:    idx,
			Content:       content,
			TokenEstimate: estimateTokens(content),
			SheetName:     "CSV",
			RowRange:      rowRange,
			SourceLocator: fmt.Sprintf("CSV %s", rowRange),
		})
		idx++
	}
	var csvLines []string
	for rIdx, row := range rows {
		if line := formatTableRow(row); line != "" {
			csvLines = append(csvLines, fmt.Sprintf("Row %d: %s", rIdx+1, line))
		}
	}
	res.FullText = strings.Join(csvLines, "\n")
	return res, nil
}

func extractPlainText(ext, raw string) (*ExtractionResult, error) {
	text := normalizeWhitespace(raw)
	if text == "" {
		return nil, fmt.Errorf("document contains no extractable text")
	}
	// Preserve section headings when chunking Markdown documents.
	sections := splitMarkdownSections(text)
	res := &ExtractionResult{FileExt: ext, PageCount: len(sections), FullText: text}
	idx := 0
	for sIdx, sec := range sections {
		parts := splitRunesWithOverlap(sec.body, DefaultChunkRunes, DefaultOverlapRunes)
		for pIdx, part := range parts {
			locator := fmt.Sprintf("段落 %d", sIdx+1)
			if sec.heading != "" {
				locator = sec.heading
				if len(parts) > 1 {
					locator = fmt.Sprintf("%s (#%d)", sec.heading, pIdx+1)
				}
			}
			res.Chunks = append(res.Chunks, ExtractedChunk{
				ChunkIndex:    idx,
				Content:       part,
				TokenEstimate: estimateTokens(part),
				PageNumber:    sIdx + 1,
				SourceLocator: locator,
			})
			idx++
		}
	}
	return res, nil
}

type textSection struct {
	heading string
	body    string
}

func splitMarkdownSections(text string) []textSection {
	lines := strings.Split(text, "\n")
	var out []textSection
	curHeading := ""
	var buf []string
	flush := func() {
		body := strings.TrimSpace(strings.Join(buf, "\n"))
		if body != "" {
			out = append(out, textSection{heading: curHeading, body: body})
		}
		buf = nil
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			flush()
			curHeading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			buf = append(buf, trimmed)
			continue
		}
		buf = append(buf, line)
	}
	flush()
	if len(out) == 0 {
		out = append(out, textSection{heading: "", body: text})
	}
	return out
}

func splitRunesWithOverlap(text string, chunkRunes, overlapRunes int) []string {
	if chunkRunes <= 0 {
		chunkRunes = DefaultChunkRunes
	}
	if overlapRunes < 0 || overlapRunes >= chunkRunes {
		overlapRunes = chunkRunes / 5
	}
	runes := []rune(strings.TrimSpace(text))
	if len(runes) == 0 {
		return nil
	}
	if len(runes) <= chunkRunes {
		return []string{string(runes)}
	}
	var out []string
	step := chunkRunes - overlapRunes
	for start := 0; start < len(runes); start += step {
		end := start + chunkRunes
		if end > len(runes) {
			end = len(runes)
		}
		// Prefer splitting on a newline or sentence boundary near the end of the window.
		if end < len(runes) {
			best := end
			for i := end; i > start+chunkRunes/2; i-- {
				r := runes[i-1]
				if r == '\n' || r == '。' || r == '.' || r == '!' || r == '?' || r == ';' {
					best = i
					break
				}
			}
			end = best
		}
		seg := strings.TrimSpace(string(runes[start:end]))
		if seg != "" {
			out = append(out, seg)
		}
		if end >= len(runes) {
			break
		}
	}
	return out
}

func formatTableRow(cells []string) string {
	cleaned := make([]string, 0, len(cells))
	nonEmpty := false
	for _, c := range cells {
		v := strings.TrimSpace(c)
		if v != "" {
			nonEmpty = true
		}
		cleaned = append(cleaned, v)
	}
	if !nonEmpty {
		return ""
	}
	return strings.Join(cleaned, " | ")
}

func normalizeWhitespace(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\x00", "")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	blank := false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			if !blank {
				out = append(out, "")
				blank = true
			}
			continue
		}
		blank = false
		out = append(out, t)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func estimateTokens(s string) int {
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return 0
	}
	return (n + 2) / 3
}
