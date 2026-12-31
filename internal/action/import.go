package action

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/decimal"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

const (
	// MaxImportFileBytes caps uploaded Excel/CSV file size at 16 MiB.
	MaxImportFileBytes = 16 << 20
	// MaxImportRows caps rows per controlled bulk import request at 10,000.
	MaxImportRows = 10000
	// MaxImportPreviewRows caps the detailed row sample returned in preview responses.
	MaxImportPreviewRows = 50
)

// ImportRowError describes one failed row during preview validation or bulk commit.
type ImportRowError struct {
	RowNumber int    `json:"rowNumber"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

// ImportPreviewRow shows one parsed and validated row in /import/preview.
type ImportPreviewRow struct {
	RowNumber    int               `json:"rowNumber"`
	Raw          map[string]string `json:"raw"`
	Parameters   map[string]any    `json:"parameters"`
	Valid        bool              `json:"valid"`
	ErrorCode    string            `json:"errorCode,omitempty"`
	ErrorMessage string            `json:"errorMessage,omitempty"`
}

// ImportPreviewResponse returns sheet/header metadata, auto-suggested column mapping,
// row-by-row validation counts, preview sample, and RFC 4180 error CSV for invalid rows.
type ImportPreviewResponse struct {
	ActionType       string             `json:"actionType"`
	Filename         string             `json:"filename"`
	Format           string             `json:"format"` // xlsx | csv
	Sheets           []string           `json:"sheets"`
	SelectedSheet    string             `json:"selectedSheet,omitempty"`
	HeaderRow        int                `json:"headerRow"`
	Headers          []string           `json:"headers"`
	SuggestedMapping map[string]string  `json:"suggestedMapping"` // sourceHeader -> actionParam
	AppliedMapping   map[string]string  `json:"appliedMapping"`   // sourceHeader -> actionParam
	TotalRows        int                `json:"totalRows"`
	ValidRows        int                `json:"validRows"`
	InvalidRows      int                `json:"invalidRows"`
	PreviewRows      []ImportPreviewRow `json:"previewRows"`
	RowErrors        []ImportRowError   `json:"rowErrors"`
	ErrorCSV         string             `json:"errorCsv,omitempty"`
}

// ImportCommitRowResult records the outcome of one row during /import/commit.
type ImportCommitRowResult struct {
	RowNumber int           `json:"rowNumber"`
	Result    *ApplyResult  `json:"result,omitempty"`
	Error     *apperr.Error `json:"error,omitempty"`
}

// ImportCommitResponse summarizes a controlled Excel/CSV bulk commit executed through Engine.Apply.
type ImportCommitResponse struct {
	ActionType      string                  `json:"actionType"`
	Atomic          bool                    `json:"atomic"`
	ScenarioID      string                  `json:"scenarioId,omitempty"`
	TotalRows       int                     `json:"totalRows"`
	Committed       int                     `json:"committed"`
	PendingApproval int                     `json:"pendingApproval"`
	Failed          int                     `json:"failed"`
	Results         []ImportCommitRowResult `json:"results"`
	RowErrors       []ImportRowError        `json:"rowErrors"`
	ErrorCSV        string                  `json:"errorCsv,omitempty"`
}

type parsedTabularFile struct {
	Filename      string
	Format        string
	Sheets        []string
	SelectedSheet string
	HeaderRow     int
	Headers       []string
	DataRows      []parsedDataRow
}

type parsedDataRow struct {
	RowNumber int
	Cells     []string
}

type importFormInput struct {
	ActionType    string
	Sheet         string
	HeaderRow     int
	ColumnMapping map[string]string // sourceHeader -> actionParam
	Defaults      map[string]any
	Atomic        bool
	Filename      string
	FileBytes     []byte
}

func parseImportMultipart(w http.ResponseWriter, r *http.Request) (*importFormInput, error) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxImportFileBytes+(2<<20))
	if err := r.ParseMultipartForm(MaxImportFileBytes); err != nil {
		return nil, apperr.BadRequest("INVALID_MULTIPART", "failed to parse multipart import form: %v", err)
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		return nil, apperr.BadRequest("MISSING_FILE", "multipart field 'file' (.xlsx or .csv) is required")
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, MaxImportFileBytes+1))
	if err != nil {
		return nil, apperr.BadRequest("READ_FILE_FAILED", "failed to read uploaded file: %v", err)
	}
	if len(data) == 0 {
		return nil, apperr.BadRequest("EMPTY_FILE", "uploaded file is empty")
	}
	if len(data) > MaxImportFileBytes {
		return nil, apperr.BadRequest("FILE_TOO_LARGE", "uploaded file exceeds maximum size of %d bytes", MaxImportFileBytes)
	}

	actionType := strings.TrimSpace(r.FormValue("actionType"))
	if actionType == "" {
		return nil, apperr.BadRequest("MISSING_ACTION_TYPE", "form field 'actionType' is required")
	}

	headerRow := 1
	if rawHR := strings.TrimSpace(r.FormValue("headerRow")); rawHR != "" {
		n, perr := strconv.Atoi(rawHR)
		if perr != nil || n < 1 {
			return nil, apperr.BadRequest("INVALID_HEADER_ROW", "headerRow must be a positive 1-based integer")
		}
		headerRow = n
	}

	var colMap map[string]string
	if rawMap := strings.TrimSpace(r.FormValue("columnMapping")); rawMap != "" {
		if err := json.Unmarshal([]byte(rawMap), &colMap); err != nil {
			return nil, apperr.BadRequest("INVALID_COLUMN_MAPPING", "columnMapping must be a JSON object mapping source headers to action parameters: %v", err)
		}
	}

	defaults := map[string]any{}
	if rawDef := strings.TrimSpace(r.FormValue("defaults")); rawDef != "" {
		dec := json.NewDecoder(strings.NewReader(rawDef))
		dec.UseNumber()
		if err := dec.Decode(&defaults); err != nil {
			return nil, apperr.BadRequest("INVALID_DEFAULTS", "defaults must be a JSON object: %v", err)
		}
	}

	atomicMode := false
	if rawAtomic := strings.ToLower(strings.TrimSpace(r.FormValue("atomic"))); rawAtomic != "" {
		b, berr := strconv.ParseBool(rawAtomic)
		if berr != nil {
			return nil, apperr.BadRequest("INVALID_ATOMIC_FLAG", "atomic must be true or false")
		}
		atomicMode = b
	}

	return &importFormInput{
		ActionType:    actionType,
		Sheet:         strings.TrimSpace(r.FormValue("sheet")),
		HeaderRow:     headerRow,
		ColumnMapping: colMap,
		Defaults:      defaults,
		Atomic:        atomicMode,
		Filename:      hdr.Filename,
		FileBytes:     data,
	}, nil
}

func isXLSXFile(filename string, data []byte) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	if ext == ".xlsx" || ext == ".xlsm" {
		return true
	}
	if ext == ".csv" || ext == ".tsv" || ext == ".txt" {
		return false
	}
	return len(data) >= 4 && data[0] == 'P' && data[1] == 'K' && data[2] == 0x03 && data[3] == 0x04
}

func parseImportTabular(filename string, data []byte, requestedSheet string, headerRow int) (*parsedTabularFile, error) {
	if headerRow < 1 {
		headerRow = 1
	}
	out := &parsedTabularFile{
		Filename:  filename,
		HeaderRow: headerRow,
	}

	var allRows [][]string
	if isXLSXFile(filename, data) {
		out.Format = "xlsx"
		xl, err := excelize.OpenReader(bytes.NewReader(data))
		if err != nil {
			return nil, apperr.BadRequest("INVALID_XLSX", "failed to open Excel workbook: %v", err)
		}
		defer xl.Close()

		sheets := xl.GetSheetList()
		if len(sheets) == 0 {
			return nil, apperr.BadRequest("EMPTY_WORKBOOK", "Excel workbook contains no sheets")
		}
		out.Sheets = sheets
		selected := sheets[0]
		if requestedSheet != "" {
			found := false
			for _, s := range sheets {
				if s == requestedSheet {
					selected = s
					found = true
					break
				}
			}
			if !found {
				return nil, apperr.BadRequest("SHEET_NOT_FOUND", "sheet %q does not exist in workbook", requestedSheet)
			}
		}
		out.SelectedSheet = selected
		rows, err := xl.GetRows(selected)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_XLSX", "failed to read sheet %q: %v", selected, err)
		}
		allRows = rows
	} else {
		out.Format = "csv"
		out.Sheets = []string{}
		cleanData := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF}) // Strip UTF-8 BOM if present
		cr := csv.NewReader(bytes.NewReader(cleanData))
		cr.FieldsPerRecord = -1
		cr.LazyQuotes = true
		rows, err := cr.ReadAll()
		if err != nil {
			return nil, apperr.BadRequest("INVALID_CSV", "failed to parse CSV file: %v", err)
		}
		allRows = rows
	}

	if len(allRows) < headerRow {
		return nil, apperr.BadRequest("INVALID_HEADER_ROW", "file has %d rows, fewer than headerRow=%d", len(allRows), headerRow)
	}

	rawHeaders := allRows[headerRow-1]
	headers := make([]string, len(rawHeaders))
	seenHeader := map[string]int{}
	nonEmptyHeaders := 0
	for i, h := range rawHeaders {
		clean := strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
		if clean == "" {
			clean = fmt.Sprintf("Column_%d", i+1)
		} else {
			nonEmptyHeaders++
		}
		if count := seenHeader[clean]; count > 0 {
			seenHeader[clean] = count + 1
			clean = fmt.Sprintf("%s_%d", clean, count+1)
		} else {
			seenHeader[clean] = 1
		}
		headers[i] = clean
	}
	if nonEmptyHeaders == 0 {
		return nil, apperr.BadRequest("EMPTY_HEADERS", "header row %d contains no column names", headerRow)
	}
	out.Headers = headers

	dataRows := make([]parsedDataRow, 0, len(allRows)-headerRow)
	for idx := headerRow; idx < len(allRows); idx++ {
		raw := allRows[idx]
		allBlank := true
		cells := make([]string, len(headers))
		for c := 0; c < len(headers); c++ {
			if c < len(raw) {
				v := strings.TrimSpace(raw[c])
				cells[c] = v
				if v != "" {
					allBlank = false
				}
			}
		}
		if allBlank {
			continue
		}
		dataRows = append(dataRows, parsedDataRow{
			RowNumber: idx + 1, // 1-based row number matching Excel/CSV line index
			Cells:     cells,
		})
		if len(dataRows) > MaxImportRows {
			return nil, apperr.BadRequest("IMPORT_ROW_LIMIT_EXCEEDED",
				"bulk import exceeds maximum allowed limit of %d data rows", MaxImportRows).
				WithDetails(map[string]any{"maxRows": MaxImportRows})
		}
	}
	out.DataRows = dataRows
	return out, nil
}

func normalizeMappingKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func suggestColumnMapping(headers []string, at *spec.ActionType) map[string]string {
	suggested := make(map[string]string, len(headers))
	if at == nil {
		return suggested
	}
	exactParam := map[string]string{}
	normParam := map[string]string{}
	for _, name := range at.ParamOrder {
		p := at.Parameters[name]
		exactParam[strings.ToLower(name)] = name
		normParam[normalizeMappingKey(name)] = name
		if p != nil {
			if p.DisplayName != "" {
				normParam[normalizeMappingKey(p.DisplayName)] = name
			}
			for _, loc := range p.I18n {
				if loc.DisplayName != "" {
					normParam[normalizeMappingKey(loc.DisplayName)] = name
				}
			}
		}
	}

	usedParams := map[string]bool{}
	for _, h := range headers {
		if target, ok := exactParam[strings.ToLower(strings.TrimSpace(h))]; ok && !usedParams[target] {
			suggested[h] = target
			usedParams[target] = true
			continue
		}
		if target, ok := normParam[normalizeMappingKey(h)]; ok && !usedParams[target] {
			suggested[h] = target
			usedParams[target] = true
		}
	}
	return suggested
}

func coerceImportCell(p *spec.ActionParam, raw string) (any, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	switch p.Type.Kind {
	case spec.KindObjectRef:
		if p.Type.Interface != "" {
			if strings.HasPrefix(s, "{") {
				var m map[string]any
				if err := json.Unmarshal([]byte(s), &m); err != nil {
					return nil, fmt.Errorf("invalid interface object reference JSON %q: %v", s, err)
				}
				return m, nil
			}
			if typ, pk, ok := strings.Cut(s, "/"); ok && typ != "" && pk != "" {
				return map[string]any{"type": strings.TrimSpace(typ), "pk": strings.TrimSpace(pk)}, nil
			}
			return nil, fmt.Errorf("interface reference must be 'Type/PK' or JSON {\"type\",\"pk\"}, got %q", s)
		}
		return s, nil

	case spec.KindObjectRefList:
		if strings.HasPrefix(s, "[") {
			var arr []any
			if err := json.Unmarshal([]byte(s), &arr); err != nil {
				return nil, fmt.Errorf("invalid objectRefList JSON %q: %v", s, err)
			}
			return arr, nil
		}
		sep := ","
		if strings.Contains(s, ";") && !strings.Contains(s, ",") {
			sep = ";"
		}
		parts := strings.Split(s, sep)
		arr := make([]any, 0, len(parts))
		for _, part := range parts {
			if item := strings.TrimSpace(part); item != "" {
				if p.Type.Interface != "" {
					if typ, pk, ok := strings.Cut(item, "/"); ok && typ != "" && pk != "" {
						arr = append(arr, map[string]any{"type": strings.TrimSpace(typ), "pk": strings.TrimSpace(pk)})
						continue
					}
					return nil, fmt.Errorf("interface list item must be 'Type/PK', got %q", item)
				}
				arr = append(arr, item)
			}
		}
		return arr, nil
	}

	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		clean := strings.ReplaceAll(s, ",", "")
		if n, err := strconv.ParseInt(clean, 10, 64); err == nil {
			return n, nil
		}
		if f, err := strconv.ParseFloat(clean, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && math.Abs(f) < 1<<53 {
			return int64(f), nil
		}
		return nil, fmt.Errorf("expected integer, got %q", s)
	case spec.TDecimal:
		n, err := decimal.Number(strings.ReplaceAll(s, ",", ""))
		if err != nil {
			return nil, err
		}
		return n, nil
	case spec.TDouble:
		clean := strings.ReplaceAll(s, ",", "")
		f, err := strconv.ParseFloat(clean, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("expected number, got %q", s)
		}
		return f, nil
	case spec.TBoolean:
		switch strings.ToLower(s) {
		case "true", "1", "yes", "y", "on", "是":
			return true, nil
		case "false", "0", "no", "n", "off", "否":
			return false, nil
		default:
			return nil, fmt.Errorf("expected boolean (true/false), got %q", s)
		}
	case spec.TGeoPoint:
		if strings.HasPrefix(s, "{") {
			var m map[string]any
			if err := json.Unmarshal([]byte(s), &m); err != nil {
				return nil, fmt.Errorf("invalid geoPoint JSON %q: %v", s, err)
			}
			return m, nil
		}
		latStr, lonStr, ok := strings.Cut(s, ",")
		if !ok {
			return nil, fmt.Errorf("expected geoPoint 'lat,lon' or JSON, got %q", s)
		}
		lat, err1 := strconv.ParseFloat(strings.TrimSpace(latStr), 64)
		lon, err2 := strconv.ParseFloat(strings.TrimSpace(lonStr), 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("invalid geoPoint coordinates %q", s)
		}
		return map[string]any{"lat": lat, "lon": lon}, nil
	case spec.TGeoShape:
		gs, err := objstore.ParseGeoShapeValue(s)
		if err != nil {
			return nil, fmt.Errorf("invalid geoshape GeoJSON %q: %v", s, err)
		}
		return gs.ToMap(), nil
	case spec.TStruct:
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			return nil, fmt.Errorf("expected struct JSON object, got %q", s)
		}
		return m, nil
	default:
		return s, nil
	}
}

func buildRowParameters(
	headers []string,
	cells []string,
	mapping map[string]string,
	defaults map[string]any,
	at *spec.ActionType,
) (map[string]string, map[string]any, error) {
	rawMap := make(map[string]string, len(headers))
	for i, h := range headers {
		if i < len(cells) {
			rawMap[h] = cells[i]
		} else {
			rawMap[h] = ""
		}
	}
	params := make(map[string]any, len(defaults)+len(mapping))
	for k, v := range defaults {
		if _, exists := at.Parameters[k]; exists && v != nil {
			params[k] = v
		}
	}
	for i, h := range headers {
		targetParam := strings.TrimSpace(mapping[h])
		if targetParam == "" {
			continue
		}
		p, ok := at.Parameters[targetParam]
		if !ok {
			return rawMap, params, apperr.BadRequest("UNKNOWN_PARAMETER", "column %q is mapped to unknown action parameter %q", h, targetParam)
		}
		cellVal := ""
		if i < len(cells) {
			cellVal = cells[i]
		}
		if strings.TrimSpace(cellVal) == "" {
			continue
		}
		coerced, err := coerceImportCell(p, cellVal)
		if err != nil {
			return rawMap, params, apperr.BadRequest("INVALID_PARAMETER", "column %q -> parameter %q: %v", h, targetParam, err)
		}
		if coerced != nil {
			params[targetParam] = coerced
		}
	}
	return rawMap, params, nil
}

func buildImportErrorCSV(headers []string, failedRows []parsedDataRow, errs []ImportRowError) string {
	if len(failedRows) == 0 {
		return ""
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	outHeader := make([]string, 0, len(headers)+2)
	outHeader = append(outHeader, headers...)
	outHeader = append(outHeader, "_row", "_error")
	_ = w.Write(outHeader)

	errByRow := make(map[int]ImportRowError, len(errs))
	for _, e := range errs {
		errByRow[e.RowNumber] = e
	}
	for _, row := range failedRows {
		re := errByRow[row.RowNumber]
		rec := make([]string, 0, len(headers)+2)
		for i := range headers {
			if i < len(row.Cells) {
				rec = append(rec, row.Cells[i])
			} else {
				rec = append(rec, "")
			}
		}
		msg := re.Message
		if re.Code != "" {
			msg = re.Code + ": " + msg
		}
		rec = append(rec, strconv.Itoa(row.RowNumber), msg)
		_ = w.Write(rec)
	}
	w.Flush()
	return buf.String()
}

func resolveEffectiveMapping(headers []string, requested map[string]string, suggested map[string]string) map[string]string {
	if len(requested) == 0 {
		cp := make(map[string]string, len(suggested))
		for k, v := range suggested {
			cp[k] = v
		}
		return cp
	}
	headerSet := make(map[string]bool, len(headers))
	for _, h := range headers {
		headerSet[h] = true
	}
	out := make(map[string]string, len(requested))
	keys := make([]string, 0, len(requested))
	for k := range requested {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if headerSet[k] && strings.TrimSpace(requested[k]) != "" {
			out[k] = strings.TrimSpace(requested[k])
		}
	}
	return out
}

// importPreview serves POST /api/v1/ontologies/{ont}/import/preview.
// Streams files up to 64 MiB / 100,000 rows so large CSV/XLSX imports can be previewed and mapped
// before submitting an asynchronous import job (while /import/commit remains capped at 10,000 sync rows).
func (h *Handler) importPreview(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	allowAsyncPreview := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("async")), "true")
	previewMaxBytes := int64(MaxImportFileBytes)
	previewMaxRows := MaxImportRows
	if allowAsyncPreview {
		previewMaxBytes = MaxAsyncImportFileBytes
		previewMaxRows = MaxAsyncImportRows
	}
	in, err := parseStreamingImportMultipart(w, r, previewMaxBytes, true)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defer in.Cleanup()

	ctx := r.Context()
	ont, err := h.Engine.resolveOntology(actorCtx(ctx, actor), nil)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	at, ok := ont.ActionTypes[in.ActionType]
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ACTION_TYPE_NOT_FOUND", "action type %q not found", in.ActionType))
		return
	}

	scenarioID := strings.TrimSpace(r.Header.Get(ScenarioHeader))
	var (
		suggested      map[string]string
		applied        map[string]string
		previewRows    = make([]ImportPreviewRow, 0, MaxImportPreviewRows)
		rowErrors      = make([]ImportRowError, 0)
		failedDataRows = make([]parsedDataRow, 0)
		validCount     = 0
		streamMeta     *streamedTabularMeta
	)

	// For files over MaxImportRows (10,000) in async preview mode, validate only the preview window
	// synchronously to keep preview latency sub-second while streaming all rows up to 100,000.
	meta, totalRows, err := streamTabularFile(
		in.TempPath, in.Filename, in.Sheet, in.HeaderRow, previewMaxRows,
		func(m *streamedTabularMeta) error {
			streamMeta = m
			suggested = suggestColumnMapping(m.Headers, at)
			applied = resolveEffectiveMapping(m.Headers, in.ColumnMapping, suggested)
			return nil
		},
		func(rowNum int, cells []string) error {
			if len(previewRows) >= MaxImportPreviewRows && validCount+len(rowErrors) >= MaxImportRows {
				// Beyond the sync validation threshold, count remaining rows via coercion only.
				if _, _, berr := buildRowParameters(streamMeta.Headers, cells, applied, in.Defaults, at); berr != nil {
					ae := apperr.As(berr)
					rowErrors = append(rowErrors, ImportRowError{RowNumber: rowNum, Code: ae.Code, Message: ae.Message})
					if len(failedDataRows) < 2000 {
						failedDataRows = append(failedDataRows, parsedDataRow{RowNumber: rowNum, Cells: cells})
					}
				} else {
					validCount++
				}
				return nil
			}
			rawMap, params, berr := buildRowParameters(streamMeta.Headers, cells, applied, in.Defaults, at)
			var rowErr *apperr.Error
			if berr != nil {
				rowErr = apperr.As(berr)
			} else {
				_, verr := h.Engine.Apply(ctx, ApplyRequest{
					ActionType:  in.ActionType,
					Parameters:  params,
					ScenarioID:  scenarioID,
					Actor:       actor,
					Mode:        ModeValidate,
					CausalDepth: causalDepthHeader(r, actor),
				})
				if verr != nil {
					rowErr = apperr.As(verr)
				}
			}

			if rowErr != nil {
				rowErrors = append(rowErrors, ImportRowError{
					RowNumber: rowNum,
					Code:      rowErr.Code,
					Message:   rowErr.Message,
				})
				if len(failedDataRows) < 2000 {
					failedDataRows = append(failedDataRows, parsedDataRow{RowNumber: rowNum, Cells: cells})
				}
			} else {
				validCount++
			}

			if len(previewRows) < MaxImportPreviewRows {
				pr := ImportPreviewRow{
					RowNumber:  rowNum,
					Raw:        rawMap,
					Parameters: params,
					Valid:      rowErr == nil,
				}
				if rowErr != nil {
					pr.ErrorCode = rowErr.Code
					pr.ErrorMessage = rowErr.Message
				}
				previewRows = append(previewRows, pr)
			}
			return nil
		},
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	httpx.WriteJSON(w, http.StatusOK, ImportPreviewResponse{
		ActionType:       in.ActionType,
		Filename:         meta.Filename,
		Format:           meta.Format,
		Sheets:           meta.Sheets,
		SelectedSheet:    meta.SelectedSheet,
		HeaderRow:        meta.HeaderRow,
		Headers:          meta.Headers,
		SuggestedMapping: suggested,
		AppliedMapping:   applied,
		TotalRows:        totalRows,
		ValidRows:        validCount,
		InvalidRows:      len(rowErrors),
		PreviewRows:      previewRows,
		RowErrors:        rowErrors,
		ErrorCSV:         buildImportErrorCSV(meta.Headers, failedDataRows, rowErrors),
	})
}

// importCommit serves POST /api/v1/ontologies/{ont}/import/commit.
// Every imported row executes strictly through Engine.Apply (or Engine.ApplyBatchAtomic when atomic=true),
// preserving OpenFGA, CBAC Markings, CoW Scenarios, multi-stage Approvals, Code Rules, and immutable audit logs.
func (h *Handler) importCommit(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	in, err := parseImportMultipart(w, r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx := r.Context()
	ont, err := h.Engine.resolveOntology(actorCtx(ctx, actor), nil)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	at, ok := ont.ActionTypes[in.ActionType]
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ACTION_TYPE_NOT_FOUND", "action type %q not found", in.ActionType))
		return
	}

	parsed, err := parseImportTabular(in.Filename, in.FileBytes, in.Sheet, in.HeaderRow)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(parsed.DataRows) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("EMPTY_IMPORT", "file contains no data rows to import"))
		return
	}
	if wait := h.Limiter.AllowContext(ctx, actor, in.ActionType, len(parsed.DataRows)); wait > 0 {
		httpx.WriteError(w, r, RateLimited(w, wait))
		return
	}

	suggested := suggestColumnMapping(parsed.Headers, at)
	applied := resolveEffectiveMapping(parsed.Headers, in.ColumnMapping, suggested)
	scenarioID := strings.TrimSpace(r.Header.Get(ScenarioHeader))
	baseIdempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	causalDepth := causalDepthHeader(r, actor)

	if in.Atomic {
		reqs := make([]ApplyRequest, 0, len(parsed.DataRows))
		rowErrors := make([]ImportRowError, 0)
		failedDataRows := make([]parsedDataRow, 0)
		for _, row := range parsed.DataRows {
			_, params, berr := buildRowParameters(parsed.Headers, row.Cells, applied, in.Defaults, at)
			if berr != nil {
				ae := apperr.As(berr)
				rowErrors = append(rowErrors, ImportRowError{RowNumber: row.RowNumber, Code: ae.Code, Message: ae.Message})
				failedDataRows = append(failedDataRows, row)
				continue
			}
			reqs = append(reqs, ApplyRequest{
				ActionType:  in.ActionType,
				Parameters:  params,
				ScenarioID:  scenarioID,
				Actor:       actor,
				Mode:        ModeApply,
				CausalDepth: causalDepth,
			})
		}
		if len(rowErrors) > 0 {
			errCSV := buildImportErrorCSV(parsed.Headers, failedDataRows, rowErrors)
			httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "IMPORT_VALIDATION_FAILED",
				"atomic import aborted: %d row(s) failed parameter parsing", len(rowErrors)).
				WithDetails(map[string]any{
					"rowErrors": rowErrors,
					"errorCsv":  errCSV,
				}))
			return
		}
		results, err := h.Engine.ApplyBatchAtomic(ctx, reqs)
		if err != nil {
			ae := apperr.As(err)
			if batchIdx, ok := ae.Details["batchIndex"].(int); ok && batchIdx >= 0 && batchIdx < len(parsed.DataRows) {
				row := parsed.DataRows[batchIdx]
				re := []ImportRowError{{RowNumber: row.RowNumber, Code: ae.Code, Message: ae.Message}}
				errCSV := buildImportErrorCSV(parsed.Headers, []parsedDataRow{row}, re)
				details := map[string]any{
					"rowErrors": re,
					"errorCsv":  errCSV,
				}
				for k, v := range ae.Details {
					details[k] = v
				}
				httpx.WriteError(w, r, apperr.New(ae.HTTPStatus, ae.Code, "%s", ae.Message).WithDetails(details))
				return
			}
			httpx.WriteError(w, r, err)
			return
		}
		outResults := make([]ImportCommitRowResult, len(results))
		committed := 0
		pendingApproval := 0
		for i, res := range results {
			outResults[i] = ImportCommitRowResult{RowNumber: parsed.DataRows[i].RowNumber, Result: res}
			if res != nil && res.Status == StatusPendingApproval {
				pendingApproval++
			} else {
				committed++
			}
		}
		httpx.WriteJSON(w, http.StatusOK, ImportCommitResponse{
			ActionType:      in.ActionType,
			Atomic:          true,
			ScenarioID:      scenarioID,
			TotalRows:       len(parsed.DataRows),
			Committed:       committed,
			PendingApproval: pendingApproval,
			Failed:          0,
			Results:         outResults,
			RowErrors:       []ImportRowError{},
		})
		return
	}

	results := make([]ImportCommitRowResult, 0, len(parsed.DataRows))
	rowErrors := make([]ImportRowError, 0)
	failedDataRows := make([]parsedDataRow, 0)
	committed := 0
	pendingApproval := 0

	for _, row := range parsed.DataRows {
		_, params, berr := buildRowParameters(parsed.Headers, row.Cells, applied, in.Defaults, at)
		if berr != nil {
			ae := apperr.As(berr)
			results = append(results, ImportCommitRowResult{RowNumber: row.RowNumber, Error: ae})
			rowErrors = append(rowErrors, ImportRowError{RowNumber: row.RowNumber, Code: ae.Code, Message: ae.Message})
			failedDataRows = append(failedDataRows, row)
			continue
		}
		idemKey := ""
		if baseIdempotencyKey != "" {
			idemKey = fmt.Sprintf("%s:row:%d", baseIdempotencyKey, row.RowNumber)
		}
		res, aerr := h.Engine.Apply(ctx, ApplyRequest{
			ActionType:     in.ActionType,
			Parameters:     params,
			IdempotencyKey: idemKey,
			ScenarioID:     scenarioID,
			Actor:          actor,
			Mode:           ModeApply,
			CausalDepth:    causalDepth,
		})
		if aerr != nil {
			ae := apperr.As(aerr)
			results = append(results, ImportCommitRowResult{RowNumber: row.RowNumber, Error: ae})
			rowErrors = append(rowErrors, ImportRowError{RowNumber: row.RowNumber, Code: ae.Code, Message: ae.Message})
			failedDataRows = append(failedDataRows, row)
			continue
		}
		results = append(results, ImportCommitRowResult{RowNumber: row.RowNumber, Result: res})
		if res != nil && res.Status == StatusPendingApproval {
			pendingApproval++
		} else {
			committed++
		}
	}

	httpx.WriteJSON(w, http.StatusOK, ImportCommitResponse{
		ActionType:      in.ActionType,
		Atomic:          false,
		ScenarioID:      scenarioID,
		TotalRows:       len(parsed.DataRows),
		Committed:       committed,
		PendingApproval: pendingApproval,
		Failed:          len(rowErrors),
		Results:         results,
		RowErrors:       rowErrors,
		ErrorCSV:        buildImportErrorCSV(parsed.Headers, failedDataRows, rowErrors),
	})
}
