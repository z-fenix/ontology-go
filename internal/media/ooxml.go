package media

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const maxOOXMLPartBytes = MaxDocumentBytes * 2

var pptxSlidePathRe = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)

// extractDOCX parses a Word OpenXML (.docx) archive using only the Go standard library
// (archive/zip + encoding/xml), extracting headings, paragraphs, and Markdown tables in document order.
func extractDOCX(data []byte) (*ExtractionResult, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("parse docx zip: %w", err)
	}
	var docFile *zip.File
	for _, f := range zr.File {
		if normalizeZipPath(f.Name) == "word/document.xml" {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return nil, fmt.Errorf("docx archive missing word/document.xml")
	}
	rawXML, err := readZipFileLimited(docFile, maxOOXMLPartBytes)
	if err != nil {
		return nil, fmt.Errorf("read word/document.xml: %w", err)
	}

	blocks, err := parseDOCXDocumentXML(rawXML)
	if err != nil {
		return nil, fmt.Errorf("parse word/document.xml: %w", err)
	}
	fullText := normalizeWhitespace(strings.Join(blocks, "\n\n"))
	if fullText == "" {
		return nil, fmt.Errorf("docx document contains no extractable text")
	}

	sections := splitMarkdownSections(fullText)
	res := &ExtractionResult{
		FileExt:   ".docx",
		PageCount: len(sections),
		FullText:  fullText,
	}
	idx := 0
	for sIdx, sec := range sections {
		parts := splitRunesWithOverlap(sec.body, DefaultChunkRunes, DefaultOverlapRunes)
		for pIdx, part := range parts {
			locator := fmt.Sprintf("Section %d", sIdx+1)
			if sec.heading != "" {
				locator = sec.heading
				if len(parts) > 1 {
					locator = fmt.Sprintf("%s (#%d)", sec.heading, pIdx+1)
				}
			} else if len(parts) > 1 {
				locator = fmt.Sprintf("Section %d (#%d)", sIdx+1, pIdx+1)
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

func parseDOCXDocumentXML(rawXML []byte) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	var blocks []string

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if se.Name.Local != "body" {
			continue
		}
		// Walk direct children of <w:body> in document order.
		for {
			ctok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			switch t := ctok.(type) {
			case xml.EndElement:
				if t.Name.Local == "body" {
					return blocks, nil
				}
			case xml.StartElement:
				switch t.Name.Local {
				case "p":
					para, err := decodeDOCXParagraph(dec)
					if err != nil {
						return nil, err
					}
					if para != "" {
						blocks = append(blocks, para)
					}
				case "tbl":
					tbl, err := decodeDOCXTable(dec)
					if err != nil {
						return nil, err
					}
					if tbl != "" {
						blocks = append(blocks, tbl)
					}
				default:
					if err := dec.Skip(); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return blocks, nil
}

func decodeDOCXParagraph(dec *xml.Decoder) (string, error) {
	var textBuf strings.Builder
	headingLevel := 0
	depth := 1
	inText := false

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "pStyle":
				if v := xmlAttr(t.Attr, "val"); v != "" {
					if lvl := docxStyleHeadingLevel(v); lvl > 0 && headingLevel == 0 {
						headingLevel = lvl
					}
				}
			case "outlineLvl":
				if v := xmlAttr(t.Attr, "val"); v != "" {
					if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 && n <= 5 && headingLevel == 0 {
						headingLevel = n + 1
					}
				}
			case "t":
				inText = true
			case "tab":
				textBuf.WriteString("\t")
			case "br", "cr":
				textBuf.WriteString("\n")
			}
		case xml.CharData:
			if inText {
				textBuf.Write(t)
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inText = false
			}
			depth--
		}
	}
	text := strings.TrimSpace(textBuf.String())
	if text == "" {
		return "", nil
	}
	if headingLevel > 0 {
		if headingLevel > 6 {
			headingLevel = 6
		}
		// Keep headings single-line for clean Markdown section detection.
		oneLine := strings.Join(strings.Fields(text), " ")
		return strings.Repeat("#", headingLevel) + " " + oneLine, nil
	}
	return text, nil
}

func decodeDOCXTable(dec *xml.Decoder) (string, error) {
	var rows [][]string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "tr" {
				row, err := decodeDOCXTableRow(dec)
				if err != nil {
					return "", err
				}
				depth--
				if len(row) > 0 {
					rows = append(rows, row)
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return formatMarkdownTable(rows), nil
}

func decodeDOCXTableRow(dec *xml.Decoder) ([]string, error) {
	var cells []string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "tc" {
				cell, err := decodeDOCXTableCell(dec)
				if err != nil {
					return nil, err
				}
				depth--
				cells = append(cells, cell)
			}
		case xml.EndElement:
			depth--
		}
	}
	return cells, nil
}

func decodeDOCXTableCell(dec *xml.Decoder) (string, error) {
	var paras []string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "p" {
				p, err := decodeDOCXParagraph(dec)
				if err != nil {
					return "", err
				}
				depth--
				// Strip leading Markdown heading markers inside table cells.
				p = strings.TrimSpace(strings.TrimLeft(p, "#"))
				if p != "" {
					paras = append(paras, p)
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return strings.Join(paras, " "), nil
}

func docxStyleHeadingLevel(style string) int {
	s := strings.ToLower(strings.TrimSpace(style))
	if s == "" {
		return 0
	}
	if s == "title" {
		return 1
	}
	if s == "subtitle" {
		return 2
	}
	for _, prefix := range []string{"heading", "heading ", "标题", "标题 "} {
		if strings.HasPrefix(s, prefix) {
			rest := strings.TrimSpace(strings.TrimPrefix(s, prefix))
			if n, err := strconv.Atoi(rest); err == nil && n >= 1 && n <= 6 {
				return n
			}
		}
	}
	if len(s) == 1 && s[0] >= '1' && s[0] <= '6' {
		return int(s[0] - '0')
	}
	return 0
}

// extractPPTX parses a PowerPoint OpenXML (.pptx) archive using only the Go standard library,
// extracting slide titles, body text, Markdown tables, and speaker notes per slide with PageNumber = N.
func extractPPTX(data []byte) (*ExtractionResult, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("parse pptx zip: %w", err)
	}
	files := make(map[string]*zip.File, len(zr.File))
	type slideEntry struct {
		num  int
		path string
		file *zip.File
	}
	var slides []slideEntry
	for _, f := range zr.File {
		norm := normalizeZipPath(f.Name)
		files[norm] = f
		if m := pptxSlidePathRe.FindStringSubmatch(norm); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				slides = append(slides, slideEntry{num: n, path: norm, file: f})
			}
		}
	}
	if len(slides) == 0 {
		return nil, fmt.Errorf("pptx archive contains no slides (ppt/slides/slideN.xml)")
	}
	sort.Slice(slides, func(i, j int) bool { return slides[i].num < slides[j].num })

	res := &ExtractionResult{
		FileExt:   ".pptx",
		PageCount: len(slides),
	}
	var fullParts []string
	chunkIdx := 0

	for _, sl := range slides {
		rawSlide, err := readZipFileLimited(sl.file, maxOOXMLPartBytes)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", sl.path, err)
		}
		slideBlocks, err := parsePPTXSlideXML(rawSlide, false)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", sl.path, err)
		}

		notesPath := resolvePPTXNotesPath(files, sl.num)
		if notesPath != "" {
			if nf := files[notesPath]; nf != nil {
				if rawNotes, nerr := readZipFileLimited(nf, maxOOXMLPartBytes); nerr == nil {
					if noteBlocks, perr := parsePPTXSlideXML(rawNotes, true); perr == nil && len(noteBlocks) > 0 {
						slideBlocks = append(slideBlocks, "[Speaker Notes]\n"+strings.Join(noteBlocks, "\n"))
					}
				}
			}
		}

		slideText := normalizeWhitespace(strings.Join(slideBlocks, "\n\n"))
		if slideText == "" {
			continue
		}
		fullParts = append(fullParts, fmt.Sprintf("[Slide %d]\n%s", sl.num, slideText))
		parts := splitRunesWithOverlap(slideText, DefaultChunkRunes, DefaultOverlapRunes)
		for partIdx, part := range parts {
			locator := fmt.Sprintf("Slide %d", sl.num)
			if len(parts) > 1 {
				locator = fmt.Sprintf("Slide %d (#%d)", sl.num, partIdx+1)
			}
			res.Chunks = append(res.Chunks, ExtractedChunk{
				ChunkIndex:    chunkIdx,
				Content:       part,
				TokenEstimate: estimateTokens(part),
				PageNumber:    sl.num,
				SourceLocator: locator,
			})
			chunkIdx++
		}
	}

	if len(res.Chunks) == 0 {
		return nil, fmt.Errorf("pptx presentation contains no extractable text")
	}
	res.FullText = strings.Join(fullParts, "\n\n")
	return res, nil
}

func resolvePPTXNotesPath(files map[string]*zip.File, slideNum int) string {
	relsPath := fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", slideNum)
	if rf := files[relsPath]; rf != nil {
		if raw, err := readZipFileLimited(rf, 1<<20); err == nil {
			var rels struct {
				Relationships []struct {
					Type   string `xml:"Type,attr"`
					Target string `xml:"Target,attr"`
				} `xml:"Relationship"`
			}
			if xml.Unmarshal(raw, &rels) == nil {
				for _, rel := range rels.Relationships {
					if strings.HasSuffix(rel.Type, "/notesSlide") && strings.TrimSpace(rel.Target) != "" {
						resolved := normalizeZipPath(path.Join("ppt/slides", rel.Target))
						if _, ok := files[resolved]; ok {
							return resolved
						}
					}
				}
			}
		}
	}
	fallback := fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", slideNum)
	if _, ok := files[fallback]; ok {
		return fallback
	}
	return ""
}

func parsePPTXSlideXML(rawXML []byte, isNotes bool) ([]string, error) {
	dec := xml.NewDecoder(bytes.NewReader(rawXML))
	var blocks []string

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "sp":
			shapeText, err := decodePPTXShape(dec, isNotes)
			if err != nil {
				return nil, err
			}
			if shapeText != "" {
				blocks = append(blocks, shapeText)
			}
		case "tbl":
			tblText, err := decodePPTXTable(dec)
			if err != nil {
				return nil, err
			}
			if tblText != "" {
				blocks = append(blocks, tblText)
			}
		}
	}
	return blocks, nil
}

func decodePPTXShape(dec *xml.Decoder, isNotes bool) (string, error) {
	placeholderType := ""
	var paragraphs []string
	depth := 1

	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "ph":
				if ph := strings.ToLower(strings.TrimSpace(xmlAttr(t.Attr, "type"))); ph != "" {
					placeholderType = ph
				}
			case "p":
				p, err := decodeDrawingMLParagraph(dec)
				if err != nil {
					return "", err
				}
				depth--
				if p != "" {
					paragraphs = append(paragraphs, p)
				}
			}
		case xml.EndElement:
			depth--
		}
	}

	if len(paragraphs) == 0 {
		return "", nil
	}
	// Skip slide-number, header, footer, date-time chrome shapes in notes slides.
	if isNotes {
		switch placeholderType {
		case "sldnum", "sldimg", "hdr", "ftr", "dt":
			return "", nil
		}
	}
	joined := strings.TrimSpace(strings.Join(paragraphs, "\n"))
	if joined == "" {
		return "", nil
	}
	if !isNotes {
		switch placeholderType {
		case "title", "ctrtitle":
			return "# " + strings.Join(strings.Fields(joined), " "), nil
		case "subtitle":
			return "## " + strings.Join(strings.Fields(joined), " "), nil
		}
	}
	return joined, nil
}

func decodeDrawingMLParagraph(dec *xml.Decoder) (string, error) {
	var buf strings.Builder
	depth := 1
	inText := false
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "t":
				inText = true
			case "br":
				buf.WriteString("\n")
			case "tab":
				buf.WriteString("\t")
			}
		case xml.CharData:
			if inText {
				buf.Write(t)
			}
		case xml.EndElement:
			if t.Name.Local == "t" {
				inText = false
			}
			depth--
		}
	}
	return strings.TrimSpace(buf.String()), nil
}

func decodePPTXTable(dec *xml.Decoder) (string, error) {
	var rows [][]string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "tr" {
				row, err := decodePPTXTableRow(dec)
				if err != nil {
					return "", err
				}
				depth--
				if len(row) > 0 {
					rows = append(rows, row)
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return formatMarkdownTable(rows), nil
}

func decodePPTXTableRow(dec *xml.Decoder) ([]string, error) {
	var cells []string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "tc" {
				cell, err := decodePPTXTableCell(dec)
				if err != nil {
					return nil, err
				}
				depth--
				cells = append(cells, cell)
			}
		case xml.EndElement:
			depth--
		}
	}
	return cells, nil
}

func decodePPTXTableCell(dec *xml.Decoder) (string, error) {
	var paras []string
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if t.Name.Local == "p" {
				p, err := decodeDrawingMLParagraph(dec)
				if err != nil {
					return "", err
				}
				depth--
				if p != "" {
					paras = append(paras, p)
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	return strings.Join(paras, " "), nil
}

func formatMarkdownTable(rows [][]string) string {
	if len(rows) == 0 {
		return ""
	}
	maxCols := 0
	for _, r := range rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	if maxCols == 0 {
		return ""
	}
	cleanCell := func(s string) string {
		s = strings.Join(strings.Fields(s), " ")
		return strings.ReplaceAll(s, "|", `\|`)
	}
	formatRow := func(r []string) string {
		padded := make([]string, maxCols)
		for i := 0; i < maxCols; i++ {
			if i < len(r) {
				padded[i] = cleanCell(r[i])
			}
		}
		return "| " + strings.Join(padded, " | ") + " |"
	}
	var sb strings.Builder
	sb.WriteString(formatRow(rows[0]))
	sb.WriteString("\n|")
	for i := 0; i < maxCols; i++ {
		sb.WriteString(" --- |")
	}
	for _, r := range rows[1:] {
		sb.WriteString("\n")
		sb.WriteString(formatRow(r))
	}
	return sb.String()
}

func xmlAttr(attrs []xml.Attr, localName string) string {
	for _, a := range attrs {
		if a.Name.Local == localName {
			return a.Value
		}
	}
	return ""
}

func normalizeZipPath(name string) string {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	return strings.TrimPrefix(cleaned, "/")
}

func readZipFileLimited(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("archive entry %q exceeds uncompressed size limit (%d bytes)", f.Name, limit)
	}
	return data, nil
}
