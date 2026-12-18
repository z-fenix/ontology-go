// Package media implements governed Media Sets document ingestion (.pdf, .xlsx, .csv, .md, .txt),
// page/sheet-attributed chunking, and PostgreSQL pgvector HNSW semantic/hybrid RAG retrieval.
package media

import (
	"bytes"
	"encoding/csv"
	"fmt"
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

// ExtractedChunk is one traceable text segment produced from a document.
type ExtractedChunk struct {
	ChunkIndex    int    `json:"chunkIndex"`
	Content       string `json:"content"`
	TokenEstimate int    `json:"tokenEstimate"`
	PageNumber    int    `json:"pageNumber,omitempty"`
	SheetName     string `json:"sheetName,omitempty"`
	RowRange      string `json:"rowRange,omitempty"`
	SourceLocator string `json:"sourceLocator"`
}

// ExtractionResult captures extracted metadata and ordered traceable chunks.
type ExtractionResult struct {
	FileExt   string
	PageCount int
	Chunks    []ExtractedChunk
}

// ExtractDocument parses .pdf, .xlsx, .csv, .md, .txt, .json, or .yaml bytes into traceable chunks.
func ExtractDocument(filename, contentType string, data []byte) (*ExtractionResult, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("document %q is empty", filename)
	}
	if len(data) > MaxDocumentBytes {
		return nil, fmt.Errorf("document %q exceeds maximum allowed size (%d bytes)", filename, MaxDocumentBytes)
	}
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(filename)))
	if ext == "" {
		switch {
		case strings.Contains(contentType, "pdf"):
			ext = ".pdf"
		case strings.Contains(contentType, "spreadsheetml"):
			ext = ".xlsx"
		case strings.Contains(contentType, "csv"):
			ext = ".csv"
		case strings.Contains(contentType, "markdown"):
			ext = ".md"
		default:
			ext = ".txt"
		}
	}

	switch ext {
	case ".pdf":
		return extractPDF(data)
	case ".xlsx":
		return extractXLSX(data)
	case ".csv":
		return extractCSV(data)
	case ".md", ".markdown", ".txt", ".json", ".yaml", ".yml", ".log":
		return extractPlainText(ext, string(data))
	default:
		return nil, fmt.Errorf("unsupported document format %q (supported: .pdf, .xlsx, .csv, .md, .txt, .json, .yaml)", ext)
	}
}

func extractPDF(data []byte) (*ExtractionResult, error) {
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
		parts := splitRunesWithOverlap(text, DefaultChunkRunes, DefaultOverlapRunes)
		for _, part := range parts {
			res.Chunks = append(res.Chunks, ExtractedChunk{
				ChunkIndex:    idx,
				Content:       part,
				TokenEstimate: estimateTokens(part),
				PageNumber:    p,
				SourceLocator: fmt.Sprintf("第 %d 页", p),
			})
			idx++
		}
	}
	if len(res.Chunks) == 0 {
		return nil, fmt.Errorf("no extractable text found in pdf (%d pages); scanned image-only PDFs require OCR", numPages)
	}
	return res, nil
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
	return res, nil
}

func extractPlainText(ext, raw string) (*ExtractionResult, error) {
	text := normalizeWhitespace(raw)
	if text == "" {
		return nil, fmt.Errorf("document contains no extractable text")
	}
	// Preserve section headings when chunking Markdown documents.
	sections := splitMarkdownSections(text)
	res := &ExtractionResult{FileExt: ext, PageCount: len(sections)}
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
