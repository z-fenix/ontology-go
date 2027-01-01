package query

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/signintech/gopdf"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/query/fonts"
	"github.com/acme/ontology/internal/tenant"
)

const ReportPDFAuditChannel = "report_pdf"

// ExportLiveReportPDFRequest holds optional runtime parameters and governance justification for PDF export.
type ExportLiveReportPDFRequest struct {
	Parameters    map[string]any `json:"parameters,omitempty"`
	Justification string         `json:"justification,omitempty"`
}

// RenderLiveReportRequest holds optional runtime parameters for POST /reports/{reportId}/render.
type RenderLiveReportRequest struct {
	Parameters map[string]any `json:"parameters,omitempty"`
}

// LiveReportPDFOutcome carries the generated PDF bytes plus governance metadata.
type LiveReportPDFOutcome struct {
	ExportID        string
	Watermark       string
	WatermarkDigest string
	Filename        string
	Bytes           []byte
	Evaluated       *EvaluatedLiveReport
}

// ExportLiveReportPDF evaluates a LiveReport live under the caller's permissions, enforces
// HTTP 428 justification on sensitive content, and renders a multi-page CJK watermarked PDF in pure Go.
func (s *Service) ExportLiveReportPDF(ctx context.Context, c Caller, reportID, justification string) (*LiveReportPDFOutcome, error) {
	return s.ExportLiveReportPDFWithParams(ctx, c, reportID, nil, justification)
}

// ExportLiveReportPDFWithParams evaluates a parameterized LiveReport live and renders a watermarked PDF.
func (s *Service) ExportLiveReportPDFWithParams(ctx context.Context, c Caller, reportID string, params map[string]any, justification string) (*LiveReportPDFOutcome, error) {
	evaluated, err := s.EvaluateLiveReportWithParams(ctx, c, reportID, params)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	pol, err := s.exportStore().GetExportPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}
	requires428 := pol.ExportRequire428OnSensitive &&
		(sensitivityRank(evaluated.Sensitivity) >= sensitivityRank("CONFIDENTIAL") || len(evaluated.MarkingsSeen) > 0)
	just := strings.TrimSpace(justification)
	if requires428 && len([]rune(just)) < MinExportJustificationLen {
		return nil, apperr.New(http.StatusPreconditionRequired, "EXPORT_JUSTIFICATION_REQUIRED",
			"exporting sensitive live report PDF (%s) requires X-Onto-Checkpoint-Justification (>= %d characters)",
			evaluated.Title, MinExportJustificationLen)
	}

	exportID := "pdf_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	now := time.Now().UTC()
	digestInput := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%s",
		orgID, evaluated.Ontology, evaluated.ReportID, c.ID, exportID, evaluated.TotalRows, now.Format(time.RFC3339Nano))
	sum := sha256.Sum256([]byte(digestInput))
	digestHex := hex.EncodeToString(sum[:])
	watermark := fmt.Sprintf("actor=%s | org=%s | report=%s | exportId=%s | ts=%s | sha256=%s",
		c.ID, orgID, evaluated.ReportID, exportID, now.Format(time.RFC3339), digestHex[:16])

	pdfBytes, err := renderLiveReportPDF(evaluated, watermark, digestHex)
	if err != nil {
		return nil, fmt.Errorf("render report pdf: %w", err)
	}

	safeName := sanitizeFilename(evaluated.Title)
	if safeName == "" {
		safeName = evaluated.ReportID
	}
	return &LiveReportPDFOutcome{
		ExportID:        exportID,
		Watermark:       watermark,
		WatermarkDigest: digestHex,
		Filename:        fmt.Sprintf("%s_%s.pdf", safeName, now.Format("20060102_150405")),
		Bytes:           pdfBytes,
		Evaluated:       evaluated,
	}, nil
}

func sanitizeFilename(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' {
			b.WriteByte('_')
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "_")
}

func renderLiveReportPDF(ev *EvaluatedLiveReport, watermark, digestHex string) ([]byte, error) {
	if ev.Preview {
		return nil, missingReportParams(ev.MissingParameters) // a preview is for the screen only
	}
	fontBytes, err := fonts.CJKRegularTTF()
	if err != nil {
		return nil, fmt.Errorf("load embedded CJK font: %w", err)
	}

	const (
		pageW   = 595.28 // A4 width in pt
		pageH   = 841.89 // A4 height in pt
		marginL = 40.0
		marginR = 40.0
		marginT = 46.0
		marginB = 52.0
		bodyW   = pageW - marginL - marginR
	)

	pdf := &gopdf.GoPdf{}
	pdf.Start(gopdf.Config{PageSize: gopdf.Rect{W: pageW, H: pageH}})
	if err := pdf.AddTTFFontData("cjk", fontBytes); err != nil {
		return nil, fmt.Errorf("register CJK font: %w", err)
	}

	pageNum := 0
	var curY float64

	drawPageChrome := func() {
		pageNum++
		// Subtle diagonal watermark across page center (tamper-evident).
		pdf.SetTextColor(218, 224, 232)
		_ = pdf.SetFont("cjk", "", 11)
		pdf.Rotate(24, pageW/2, pageH/2)
		pdf.SetXY(60, pageH/2)
		_ = pdf.Cell(nil, fmt.Sprintf("CONFIDENTIAL · %s · %s · %s", ev.Actor, ev.OrgID, digestHex[:12]))
		pdf.RotateReset()

		// Top hairline header.
		pdf.SetTextColor(100, 116, 139)
		_ = pdf.SetFont("cjk", "", 8)
		pdf.SetXY(marginL, 20)
		_ = pdf.Cell(nil, fmt.Sprintf("Ontology Live Report · %s · Branch: %s", ev.Ontology, ev.Branch))

		// Footer tamper-evident governance watermark + page index.
		pdf.SetStrokeColor(226, 232, 240)
		pdf.SetLineWidth(0.5)
		pdf.Line(marginL, pageH-34, pageW-marginR, pageH-34)
		pdf.SetTextColor(100, 116, 139)
		_ = pdf.SetFont("cjk", "", 7.5)
		pdf.SetXY(marginL, pageH-26)
		_ = pdf.Cell(nil, clipRunes(watermark, 92))
		pdf.SetXY(pageW-marginR-48, pageH-26)
		_ = pdf.Cell(nil, fmt.Sprintf("Page %d", pageNum))

		pdf.SetTextColor(15, 23, 42)
		curY = marginT
	}

	newPage := func() {
		pdf.AddPage()
		drawPageChrome()
	}

	ensureSpace := func(needed float64) {
		if curY+needed > pageH-marginB {
			newPage()
		}
	}

	writeWrapped := func(text string, fontSize float64, lineH float64, r, g, b uint8) {
		_ = pdf.SetFont("cjk", "", fontSize)
		pdf.SetTextColor(r, g, b)
		paragraphs := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		for _, para := range paragraphs {
			if strings.TrimSpace(para) == "" {
				curY += lineH * 0.5
				continue
			}
			lines, err := pdf.SplitTextWithWordWrap(para, bodyW-8)
			if err != nil || len(lines) == 0 {
				lines = []string{para}
			}
			for _, ln := range lines {
				ensureSpace(lineH)
				pdf.SetXY(marginL, curY)
				_ = pdf.Cell(nil, ln)
				curY += lineH
			}
		}
	}

	newPage()

	// Title banner.
	pdf.SetFillColor(241, 245, 249)
	pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 74, "F")
	pdf.SetTextColor(15, 23, 42)
	_ = pdf.SetFont("cjk", "", 17)
	pdf.SetXY(marginL+12, curY+10)
	_ = pdf.Cell(nil, clipRunes(ev.Title, 44))

	if ev.Description != "" {
		_ = pdf.SetFont("cjk", "", 9.5)
		pdf.SetTextColor(71, 85, 105)
		pdf.SetXY(marginL+12, curY+34)
		_ = pdf.Cell(nil, clipRunes(ev.Description, 78))
	}

	metaLine := fmt.Sprintf("Actor: %s  |  Org: %s  |  Ontology: %s (v%d)  |  UTC: %s  |  Sensitivity: %s",
		ev.Actor, ev.OrgID, ev.Ontology, ev.OntologyVersion, ev.EvaluatedAt.Format(time.RFC3339), ev.Sensitivity)
	_ = pdf.SetFont("cjk", "", 8)
	pdf.SetTextColor(71, 85, 105)
	pdf.SetXY(marginL+12, curY+54)
	_ = pdf.Cell(nil, clipRunes(metaLine, 104))
	curY += 86

	if len(ev.MarkingsSeen) > 0 || len(ev.RedactedColumns) > 0 {
		ensureSpace(22)
		notice := fmt.Sprintf("Governance Notice — Markings: [%s] · Redacted Columns Stripped: [%s]",
			strings.Join(ev.MarkingsSeen, ", "), strings.Join(ev.RedactedColumns, ", "))
		writeWrapped(notice, 8.5, 13, 180, 83, 9)
		curY += 6
	}

	for idx, sec := range ev.Sections {
		ensureSpace(44)
		// Section heading.
		pdf.SetStrokeColor(203, 213, 225)
		pdf.SetLineWidth(0.6)
		pdf.Line(marginL, curY, pageW-marginR, curY)
		curY += 8
		heading := sec.Title
		if heading == "" {
			heading = fmt.Sprintf("Section %d (%s)", idx+1, sec.Kind)
		}
		writeWrapped(fmt.Sprintf("%d. %s", idx+1, heading), 12.5, 18, 15, 23, 42)
		curY += 3

		if sec.Error != "" {
			writeWrapped("Evaluation notice: "+sec.Error, 9, 14, 185, 28, 28)
			curY += 8
			continue
		}

		switch sec.Kind {
		case "markdown":
			writeWrapped(sec.Markdown, 9.5, 14.5, 51, 65, 85)
			curY += 8

		case "kpi":
			ensureSpace(46)
			pdf.SetFillColor(239, 246, 255)
			pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 38, "F")
			valStr := "—"
			if sec.MetricValue != nil {
				if math.Mod(*sec.MetricValue, 1) == 0 {
					valStr = fmt.Sprintf("%.0f", *sec.MetricValue)
				} else {
					valStr = fmt.Sprintf("%.2f", *sec.MetricValue)
				}
				if sec.Unit != "" {
					valStr += " " + sec.Unit
				}
			}
			_ = pdf.SetFont("cjk", "", 16)
			pdf.SetTextColor(29, 78, 216)
			pdf.SetXY(marginL+12, curY+9)
			_ = pdf.Cell(nil, valStr)
			_ = pdf.SetFont("cjk", "", 8.5)
			pdf.SetTextColor(100, 116, 139)
			pdf.SetXY(marginL+200, curY+14)
			_ = pdf.Cell(nil, fmt.Sprintf("Source: %s", sec.ObjectType))
			curY += 48

		case "aggregation":
			if len(sec.Buckets) == 0 {
				writeWrapped("(No matching records)", 9, 14, 100, 116, 139)
			} else {
				maxVal := 0.0
				for _, b := range sec.Buckets {
					if b.Value > maxVal {
						maxVal = b.Value
					}
				}
				for _, b := range sec.Buckets {
					ensureSpace(18)
					_ = pdf.SetFont("cjk", "", 9)
					pdf.SetTextColor(30, 41, 59)
					pdf.SetXY(marginL+4, curY+2)
					_ = pdf.Cell(nil, clipRunes(b.Key, 24))
					barW := 0.0
					if maxVal > 0 {
						barW = (b.Value / maxVal) * 230.0
					}
					if barW < 2 && b.Value > 0 {
						barW = 2
					}
					pdf.SetFillColor(59, 130, 246)
					pdf.RectFromUpperLeftWithStyle(marginL+175, curY+3, barW, 9, "F")
					valText := fmt.Sprintf("%.2f", b.Value)
					if math.Mod(b.Value, 1) == 0 {
						valText = fmt.Sprintf("%.0f", b.Value)
					}
					if sec.Unit != "" {
						valText += " " + sec.Unit
					}
					pdf.SetXY(marginL+415, curY+2)
					_ = pdf.Cell(nil, valText)
					curY += 17
				}
			}
			curY += 8

		case "table":
			cols := sec.Columns
			if len(cols) > 6 {
				cols = cols[:6]
			}
			if len(cols) == 0 || len(sec.Rows) == 0 {
				writeWrapped("(No visible rows)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			colW := bodyW / float64(len(cols))
			ensureSpace(22)
			pdf.SetFillColor(241, 245, 249)
			pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 18, "F")
			_ = pdf.SetFont("cjk", "", 8.5)
			pdf.SetTextColor(30, 41, 59)
			for ci, col := range cols {
				pdf.SetXY(marginL+float64(ci)*colW+4, curY+4)
				_ = pdf.Cell(nil, clipRunes(col, 14))
			}
			curY += 20
			for ri, row := range sec.Rows {
				if ri >= 60 {
					writeWrapped(fmt.Sprintf("... (%d additional rows truncated in PDF preview)", len(sec.Rows)-ri), 8, 13, 100, 116, 139)
					break
				}
				ensureSpace(16)
				if ri%2 == 1 {
					pdf.SetFillColor(248, 250, 252)
					pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 15, "F")
				}
				_ = pdf.SetFont("cjk", "", 8)
				pdf.SetTextColor(51, 65, 85)
				for ci, col := range cols {
					val := ""
					if v, ok := row[col]; ok && v != nil {
						val = fmt.Sprint(v)
					}
					pdf.SetXY(marginL+float64(ci)*colW+4, curY+3)
					_ = pdf.Cell(nil, clipRunes(val, 16))
				}
				curY += 16
			}
			curY += 8

		case "chart":
			if len(sec.Buckets) == 0 {
				writeWrapped("(No matching records)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			ct := strings.ToLower(strings.TrimSpace(sec.ChartType))
			if ct == "" {
				ct = "bar"
			}
			palette := [][3]uint8{
				{16, 185, 129}, {59, 130, 246}, {245, 158, 11}, {139, 92, 246}, {239, 68, 68}, {6, 182, 212},
			}
			maxVal := 0.0
			sumVal := 0.0
			for _, b := range sec.Buckets {
				if b.Value > maxVal {
					maxVal = b.Value
				}
				if b.Value > 0 {
					sumVal += b.Value
				}
			}
			switch ct {
			case "line":
				ensureSpace(110)
				boxX, boxY, boxW, boxH := marginL+24, curY+8, bodyW-44, 72.0
				pdf.SetStrokeColor(203, 213, 225)
				pdf.SetLineWidth(0.7)
				pdf.Line(boxX, boxY, boxX, boxY+boxH)
				pdf.Line(boxX, boxY+boxH, boxX+boxW, boxY+boxH)
				n := len(sec.Buckets)
				stepX := boxW
				if n > 1 {
					stepX = boxW / float64(n-1)
				}
				pdf.SetStrokeColor(16, 185, 129)
				pdf.SetLineWidth(1.5)
				var prevX, prevY float64
				for bi, b := range sec.Buckets {
					px := boxX + float64(bi)*stepX
					ratio := 0.0
					if maxVal > 0 {
						ratio = b.Value / maxVal
					}
					py := boxY + boxH - ratio*(boxH-8)
					if bi > 0 {
						pdf.Line(prevX, prevY, px, py)
					}
					pdf.SetFillColor(16, 185, 129)
					pdf.RectFromUpperLeftWithStyle(px-2.2, py-2.2, 4.4, 4.4, "F")
					prevX, prevY = px, py
				}
				_ = pdf.SetFont("cjk", "", 7.5)
				pdf.SetTextColor(71, 85, 105)
				for bi, b := range sec.Buckets {
					if bi >= 6 {
						break
					}
					px := boxX + float64(bi)*stepX
					pdf.SetXY(px-14, boxY+boxH+4)
					_ = pdf.Cell(nil, clipRunes(b.Key, 10))
				}
				curY += 102
			case "pie":
				ensureSpace(40 + float64(len(sec.Buckets))*14)
				barX := marginL
				for bi, b := range sec.Buckets {
					if sumVal <= 0 || b.Value <= 0 {
						continue
					}
					segW := (b.Value / sumVal) * bodyW
					col := palette[bi%len(palette)]
					pdf.SetFillColor(col[0], col[1], col[2])
					pdf.RectFromUpperLeftWithStyle(barX, curY+2, segW, 14, "F")
					barX += segW
				}
				curY += 22
				for bi, b := range sec.Buckets {
					ensureSpace(14)
					col := palette[bi%len(palette)]
					pdf.SetFillColor(col[0], col[1], col[2])
					pdf.RectFromUpperLeftWithStyle(marginL+4, curY+3, 7, 7, "F")
					pct := 0.0
					if sumVal > 0 {
						pct = (b.Value / sumVal) * 100
					}
					_ = pdf.SetFont("cjk", "", 8.5)
					pdf.SetTextColor(30, 41, 59)
					pdf.SetXY(marginL+16, curY+1)
					_ = pdf.Cell(nil, fmt.Sprintf("%s: %.2f (%.1f%%)", clipRunes(b.Key, 28), b.Value, pct))
					curY += 14
				}
			default: // bar
				for bi, b := range sec.Buckets {
					ensureSpace(18)
					_ = pdf.SetFont("cjk", "", 9)
					pdf.SetTextColor(30, 41, 59)
					pdf.SetXY(marginL+4, curY+2)
					_ = pdf.Cell(nil, clipRunes(b.Key, 24))
					barW := 0.0
					if maxVal > 0 {
						barW = (b.Value / maxVal) * 230.0
					}
					if barW < 2 && b.Value > 0 {
						barW = 2
					}
					col := palette[bi%len(palette)]
					pdf.SetFillColor(col[0], col[1], col[2])
					pdf.RectFromUpperLeftWithStyle(marginL+175, curY+3, barW, 9, "F")
					valText := fmt.Sprintf("%.2f", b.Value)
					if math.Mod(b.Value, 1) == 0 {
						valText = fmt.Sprintf("%.0f", b.Value)
					}
					if sec.Unit != "" {
						valText += " " + sec.Unit
					}
					pdf.SetXY(marginL+415, curY+2)
					_ = pdf.Cell(nil, valText)
					curY += 17
				}
			}
			curY += 8

		case "process_summary":
			if sec.ProcessSummary == nil {
				writeWrapped("(No process mining summary available)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			ps := sec.ProcessSummary
			ensureSpace(44)
			pdf.SetFillColor(236, 253, 245)
			pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 34, "F")
			_ = pdf.SetFont("cjk", "", 9.5)
			pdf.SetTextColor(6, 95, 70)
			pdf.SetXY(marginL+10, curY+11)
			_ = pdf.Cell(nil, fmt.Sprintf("Cases: %d  |  SLA Breaches: %d  |  Avg Cycle: %.1fs  |  State: %s",
				ps.TotalCases, ps.SLABreachCases, ps.AvgCycleSeconds, ps.StateProperty))
			curY += 42
			for _, edge := range ps.Bottlenecks {
				ensureSpace(16)
				_ = pdf.SetFont("cjk", "", 8.5)
				pdf.SetTextColor(30, 41, 59)
				pdf.SetXY(marginL+6, curY+2)
				_ = pdf.Cell(nil, clipRunes(fmt.Sprintf("%s -> %s  (%d transitions · P90 %.1fs · SLA breaches: %d)",
					edge.From, edge.To, edge.TransitionCount, edge.P90Seconds, edge.SLABreachCount), 92))
				curY += 15
			}
			curY += 8

		case "graph_summary":
			summary := fmt.Sprintf("Graph View: %s  |  Nodes: %d  |  Edges: %d",
				sec.GraphViewName, sec.GraphNodeCount, sec.GraphEdgeCount)
			writeWrapped(summary, 9.5, 15, 51, 65, 85)
			curY += 8

		case "timeseries":
			if len(sec.TimeSeriesPoints) == 0 {
				writeWrapped("(No telemetry points in window)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			if sec.TimeSeriesStats != nil {
				st := sec.TimeSeriesStats
				ensureSpace(32)
				pdf.SetFillColor(239, 246, 255)
				pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 24, "F")
				_ = pdf.SetFont("cjk", "", 8.5)
				pdf.SetTextColor(29, 78, 216)
				pdf.SetXY(marginL+10, curY+7)
				unitSuffix := ""
				if sec.Unit != "" {
					unitSuffix = " " + sec.Unit
				}
				_ = pdf.Cell(nil, fmt.Sprintf("Points: %d  |  Min: %.2f%s  |  Avg: %.2f%s  |  Max: %.2f%s  |  Latest: %.2f%s",
					st.Count, st.Min, unitSuffix, st.Avg, unitSuffix, st.Max, unitSuffix, st.Latest, unitSuffix))
				curY += 30
			}
			ensureSpace(96)
			boxX, boxY, boxW, boxH := marginL+20, curY+6, bodyW-40, 70.0
			pdf.SetStrokeColor(203, 213, 225)
			pdf.SetLineWidth(0.7)
			pdf.Line(boxX, boxY, boxX, boxY+boxH)
			pdf.Line(boxX, boxY+boxH, boxX+boxW, boxY+boxH)
			pts := sec.TimeSeriesPoints
			minV, maxV := pts[0].Value, pts[0].Value
			for _, pt := range pts {
				if pt.Value < minV {
					minV = pt.Value
				}
				if pt.Value > maxV {
					maxV = pt.Value
				}
			}
			span := maxV - minV
			if span == 0 {
				span = 1
			}
			stepX := boxW
			if len(pts) > 1 {
				stepX = boxW / float64(len(pts)-1)
			}
			pdf.SetStrokeColor(37, 99, 235)
			pdf.SetLineWidth(1.4)
			var prevX, prevY float64
			for pi, pt := range pts {
				px := boxX + float64(pi)*stepX
				py := boxY + boxH - ((pt.Value-minV)/span)*(boxH-10) - 4
				if pi > 0 {
					pdf.Line(prevX, prevY, px, py)
				}
				pdf.SetFillColor(37, 99, 235)
				pdf.RectFromUpperLeftWithStyle(px-1.8, py-1.8, 3.6, 3.6, "F")
				prevX, prevY = px, py
			}
			curY += 90

		case "spatial_map":
			if len(sec.SpatialFeatures) == 0 {
				writeWrapped("(No visible geospatial features)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			ensureSpace(120)
			boxX, boxY, boxW, boxH := marginL+12, curY+4, bodyW-24, 88.0
			pdf.SetFillColor(248, 250, 252)
			pdf.RectFromUpperLeftWithStyle(boxX, boxY, boxW, boxH, "F")
			pdf.SetStrokeColor(203, 213, 225)
			pdf.SetLineWidth(0.6)
			pdf.RectFromUpperLeftWithStyle(boxX, boxY, boxW, boxH, "D")
			minLat, maxLat := sec.SpatialFeatures[0].Lat, sec.SpatialFeatures[0].Lat
			minLon, maxLon := sec.SpatialFeatures[0].Lon, sec.SpatialFeatures[0].Lon
			for _, f := range sec.SpatialFeatures {
				if f.Lat < minLat {
					minLat = f.Lat
				}
				if f.Lat > maxLat {
					maxLat = f.Lat
				}
				if f.Lon < minLon {
					minLon = f.Lon
				}
				if f.Lon > maxLon {
					maxLon = f.Lon
				}
			}
			latSpan := maxLat - minLat
			if latSpan == 0 {
				latSpan = 1
			}
			lonSpan := maxLon - minLon
			if lonSpan == 0 {
				lonSpan = 1
			}
			_ = pdf.SetFont("cjk", "", 7)
			for fi, f := range sec.SpatialFeatures {
				px := boxX + 14 + ((f.Lon-minLon)/lonSpan)*(boxW-28)
				py := boxY + boxH - 12 - ((f.Lat-minLat)/latSpan)*(boxH-24)
				pdf.SetFillColor(16, 185, 129)
				pdf.RectFromUpperLeftWithStyle(px-2.5, py-2.5, 5, 5, "F")
				if fi < 8 {
					pdf.SetTextColor(30, 41, 59)
					pdf.SetXY(px+4, py-4)
					_ = pdf.Cell(nil, clipRunes(f.Title, 14))
				}
			}
			curY += boxH + 10
			writeWrapped(fmt.Sprintf("Plotted %d visible geospatial features (Lat %.3f..%.3f, Lon %.3f..%.3f)",
				len(sec.SpatialFeatures), minLat, maxLat, minLon, maxLon), 8, 13, 100, 116, 139)
			curY += 6

		case "quiver_card":
			if sec.QuiverCard == nil {
				writeWrapped("(Quiver card unavailable)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			qc := sec.QuiverCard
			writeWrapped(fmt.Sprintf("Quiver Board: %s (%s) · Card: %s", qc.BoardName, qc.BoardID, qc.CardTitle), 8.5, 13, 71, 85, 105)
			if qc.MetricValue != nil {
				ensureSpace(34)
				pdf.SetFillColor(238, 242, 255)
				pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 28, "F")
				_ = pdf.SetFont("cjk", "", 13)
				pdf.SetTextColor(67, 56, 202)
				pdf.SetXY(marginL+10, curY+7)
				valText := fmt.Sprintf("%.2f", *qc.MetricValue)
				if math.Mod(*qc.MetricValue, 1) == 0 {
					valText = fmt.Sprintf("%.0f", *qc.MetricValue)
				}
				if qc.Unit != "" {
					valText += " " + qc.Unit
				}
				_ = pdf.Cell(nil, valText)
				curY += 34
			} else if len(qc.Buckets) > 0 {
				maxVal := 0.0
				for _, b := range qc.Buckets {
					if b.Value > maxVal {
						maxVal = b.Value
					}
				}
				for _, b := range qc.Buckets {
					ensureSpace(16)
					_ = pdf.SetFont("cjk", "", 8.5)
					pdf.SetTextColor(30, 41, 59)
					pdf.SetXY(marginL+4, curY+2)
					_ = pdf.Cell(nil, clipRunes(b.Key, 24))
					barW := 0.0
					if maxVal > 0 {
						barW = (b.Value / maxVal) * 220.0
					}
					if barW < 2 && b.Value > 0 {
						barW = 2
					}
					pdf.SetFillColor(99, 102, 241)
					pdf.RectFromUpperLeftWithStyle(marginL+175, curY+3, barW, 8, "F")
					pdf.SetXY(marginL+405, curY+2)
					_ = pdf.Cell(nil, fmt.Sprintf("%.2f", b.Value))
					curY += 15
				}
			}
			curY += 8

		case "scenario_summary":
			if sec.ScenarioSummary == nil {
				writeWrapped("(No scenario delta summary available)", 9, 14, 100, 116, 139)
				curY += 8
				continue
			}
			ss := sec.ScenarioSummary
			ensureSpace(38)
			pdf.SetFillColor(245, 243, 255)
			pdf.RectFromUpperLeftWithStyle(marginL, curY, bodyW, 28, "F")
			_ = pdf.SetFont("cjk", "", 9)
			pdf.SetTextColor(91, 33, 182)
			pdf.SetXY(marginL+10, curY+9)
			_ = pdf.Cell(nil, clipRunes(fmt.Sprintf("Scenario: %s (%s)  |  +%d Created  |  ~%d Modified  |  -%d Deleted",
				ss.Title, ss.Status, ss.CreatedCount, ss.ModifiedCount, ss.DeletedCount), 95))
			curY += 34
			for _, ch := range ss.SampleChanges {
				ensureSpace(15)
				_ = pdf.SetFont("cjk", "", 8)
				pdf.SetTextColor(51, 65, 85)
				pdf.SetXY(marginL+6, curY+2)
				_ = pdf.Cell(nil, clipRunes(fmt.Sprintf("[%s] %s:%s  fields: %s",
					ch.Op, ch.ObjectType, ch.PK, strings.Join(ch.ChangedFields, ", ")), 95))
				curY += 14
			}
			curY += 8
		}
	}

	var buf bytes.Buffer
	if _, err := pdf.WriteTo(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// ---------- HTTP Handlers for Live Reports & Watermarked PDF Export ----------

func (h *Handler) listLiveReports(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := h.Service.ListLiveReports(r.Context(), c, LiveReportFilter{
		Search:     q.Get("q"),
		Visibility: q.Get("visibility"),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) createLiveReport(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateLiveReportRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.CreateLiveReport(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) getLiveReport(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	rec, err := h.Service.GetLiveReport(r.Context(), c, chi.URLParam(r, "reportId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) updateLiveReport(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req UpdateLiveReportRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.UpdateLiveReport(r.Context(), c, chi.URLParam(r, "reportId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) deleteLiveReport(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteLiveReport(r.Context(), c, chi.URLParam(r, "reportId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listLiveReportShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	shares, err := h.Service.ListLiveReportShares(r.Context(), c, chi.URLParam(r, "reportId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) replaceLiveReportShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		Shares     []LiveReportShare `json:"shares"`
		Visibility string            `json:"visibility,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	shares, err := h.Service.ReplaceLiveReportShares(r.Context(), c, chi.URLParam(r, "reportId"), body.Shares, body.Visibility)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) renderLiveReport(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	reportID := chi.URLParam(r, "reportId")
	var req RenderLiveReportRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ev, err := h.Service.PreviewLiveReport(r.Context(), c, reportID, req.Parameters)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "RENDER_LIVE_REPORT",
		ObjectPK:       reportID,
		Sensitivity:    ev.Sensitivity,
		Markings:       ev.MarkingsSeen,
		RedactedFields: ev.RedactedColumns,
		ReturnedCount:  ev.TotalRows,
		SamplePKs:      ev.SamplePKs,
		Outcome:        "ALLOWED",
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ev)
}

func (h *Handler) exportLiveReportPDF(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	reportID := chi.URLParam(r, "reportId")
	var req ExportLiveReportPDFRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	just := strings.TrimSpace(req.Justification)
	if just == "" {
		just = audit.JustificationFromHeaders(r.Header)
	}
	outcome, err := h.Service.ExportLiveReportPDFWithParams(r.Context(), c, reportID, req.Parameters, just)
	if err != nil {
		h.recordDeniedRead(r, c, "EXPORT_REPORT_PDF", "", reportID, err)
		httpx.WriteError(w, r, err)
		return
	}
	// Fail-closed read audit BEFORE emitting a single PDF byte!
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:        ReportPDFAuditChannel,
		Operation:      "EXPORT_REPORT_PDF",
		ObjectPK:       reportID,
		Sensitivity:    outcome.Evaluated.Sensitivity,
		Markings:       outcome.Evaluated.MarkingsSeen,
		RedactedFields: outcome.Evaluated.RedactedColumns,
		ReturnedCount:  outcome.Evaluated.TotalRows,
		SamplePKs:      outcome.Evaluated.SamplePKs,
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"exportId":        outcome.ExportID,
			"watermarkDigest": outcome.WatermarkDigest,
			"justification":   just,
		},
	}) {
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", outcome.Filename))
	w.Header().Set(HeaderExportID, outcome.ExportID)
	w.Header().Set(HeaderExportWatermark, outcome.Watermark)
	w.Header().Set(HeaderExportRowCount, fmt.Sprintf("%d", outcome.Evaluated.TotalRows))
	if len(outcome.Evaluated.RedactedColumns) > 0 {
		w.Header().Set(HeaderExportRedacted, strings.Join(outcome.Evaluated.RedactedColumns, ","))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(outcome.Bytes)
}
