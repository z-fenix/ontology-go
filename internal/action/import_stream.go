package action

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxAsyncImportFileBytes caps uploaded Excel/CSV file size for asynchronous streaming import jobs at 64 MiB.
	MaxAsyncImportFileBytes = 64 << 20
	// MaxAsyncImportRows caps total non-empty data rows for asynchronous streaming import jobs at 100,000.
	MaxAsyncImportRows = 100000
	// DefaultImportJobChunkSize is the default execution chunk size for asynchronous streaming import jobs.
	DefaultImportJobChunkSize = 500
	// MaxImportJobChunkSize caps per-chunk progress flush size for import jobs.
	MaxImportJobChunkSize = 1000
)

var importDiagnosticHeaders = map[string]bool{
	"_row":           true,
	"_error":         true,
	"_row_number":    true,
	"_error_code":    true,
	"_error_message": true,
}

type streamedImportInput struct {
	ActionType       string
	Sheet            string
	HeaderRow        int
	ColumnMapping    map[string]string
	Defaults         map[string]any
	Atomic           bool
	ChunkSize        int
	NotifyOnComplete bool
	Filename         string
	TempPath         string
	FileSize         int64
	Cleanup          func()
}

// parseStreamingImportMultipart streams the multipart file part directly to a temporary file on disk
// via r.MultipartReader() so 64 MiB uploads never allocate multiple full file buffers in memory.
func parseStreamingImportMultipart(w http.ResponseWriter, r *http.Request, maxBytes int64, requireAction bool) (*streamedImportInput, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(4<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, apperr.BadRequest("INVALID_MULTIPART", "failed to read multipart import stream: %v", err)
	}
	in := &streamedImportInput{
		HeaderRow:        1,
		Defaults:         map[string]any{},
		ChunkSize:        DefaultImportJobChunkSize,
		NotifyOnComplete: true,
		Cleanup:          func() {},
	}
	cleanup := func() {
		if in.TempPath != "" {
			_ = os.Remove(in.TempPath)
			in.TempPath = ""
		}
	}
	in.Cleanup = cleanup

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			cleanup()
			return nil, apperr.BadRequest("INVALID_MULTIPART", "failed to parse multipart part: %v", err)
		}
		name := part.FormName()
		if name == "file" {
			if in.TempPath != "" {
				_ = part.Close()
				continue
			}
			in.Filename = part.FileName()
			tmp, cerr := os.CreateTemp("", "onto-import-*"+filepath.Ext(in.Filename))
			if cerr != nil {
				_ = part.Close()
				cleanup()
				return nil, apperr.New(http.StatusInternalServerError, "IMPORT_TEMP_FILE_FAILED", "create temp import file: %v", cerr)
			}
			in.TempPath = tmp.Name()
			written, werr := io.Copy(tmp, io.LimitReader(part, maxBytes+1))
			closeErr := tmp.Close()
			_ = part.Close()
			if werr != nil {
				cleanup()
				return nil, apperr.BadRequest("READ_FILE_FAILED", "failed to stream uploaded file: %v", werr)
			}
			if closeErr != nil {
				cleanup()
				return nil, apperr.New(http.StatusInternalServerError, "IMPORT_TEMP_FILE_FAILED", "close temp import file: %v", closeErr)
			}
			if written == 0 {
				cleanup()
				return nil, apperr.BadRequest("EMPTY_FILE", "uploaded file is empty")
			}
			if written > maxBytes {
				cleanup()
				return nil, apperr.BadRequest("FILE_TOO_LARGE", "uploaded file exceeds maximum size of %d bytes", maxBytes)
			}
			in.FileSize = written
			continue
		}

		rawVal, rerr := io.ReadAll(io.LimitReader(part, 1<<20))
		_ = part.Close()
		if rerr != nil {
			cleanup()
			return nil, apperr.BadRequest("INVALID_MULTIPART", "failed to read form field %q: %v", name, rerr)
		}
		val := strings.TrimSpace(string(rawVal))
		switch name {
		case "actionType":
			in.ActionType = val
		case "sheet":
			in.Sheet = val
		case "headerRow":
			if val != "" {
				n, perr := strconv.Atoi(val)
				if perr != nil || n < 1 {
					cleanup()
					return nil, apperr.BadRequest("INVALID_HEADER_ROW", "headerRow must be a positive 1-based integer")
				}
				in.HeaderRow = n
			}
		case "columnMapping":
			if val != "" {
				var colMap map[string]string
				if jerr := json.Unmarshal([]byte(val), &colMap); jerr != nil {
					cleanup()
					return nil, apperr.BadRequest("INVALID_COLUMN_MAPPING", "columnMapping must be a JSON object mapping source headers to action parameters: %v", jerr)
				}
				in.ColumnMapping = colMap
			}
		case "defaults":
			if val != "" {
				defaults := map[string]any{}
				dec := json.NewDecoder(strings.NewReader(val))
				dec.UseNumber()
				if derr := dec.Decode(&defaults); derr != nil {
					cleanup()
					return nil, apperr.BadRequest("INVALID_DEFAULTS", "defaults must be a JSON object: %v", derr)
				}
				in.Defaults = defaults
			}
		case "atomic":
			if val != "" {
				b, berr := strconv.ParseBool(strings.ToLower(val))
				if berr != nil {
					cleanup()
					return nil, apperr.BadRequest("INVALID_ATOMIC_FLAG", "atomic must be true or false")
				}
				in.Atomic = b
			}
		case "chunkSize":
			if val != "" {
				n, perr := strconv.Atoi(val)
				if perr != nil || n < 1 || n > MaxImportJobChunkSize {
					cleanup()
					return nil, apperr.BadRequest("INVALID_CHUNK_SIZE", "chunkSize must be between 1 and %d", MaxImportJobChunkSize)
				}
				in.ChunkSize = n
			}
		case "notifyOnComplete":
			if val != "" {
				b, berr := strconv.ParseBool(strings.ToLower(val))
				if berr != nil {
					cleanup()
					return nil, apperr.BadRequest("INVALID_NOTIFY_FLAG", "notifyOnComplete must be true or false")
				}
				in.NotifyOnComplete = b
			}
		}
	}

	if in.TempPath == "" {
		cleanup()
		return nil, apperr.BadRequest("MISSING_FILE", "multipart field 'file' (.xlsx or .csv) is required")
	}
	if requireAction && in.ActionType == "" {
		cleanup()
		return nil, apperr.BadRequest("MISSING_ACTION_TYPE", "form field 'actionType' is required")
	}
	return in, nil
}

type streamedTabularMeta struct {
	Filename      string
	Format        string
	Sheets        []string
	SelectedSheet string
	HeaderRow     int
	Headers       []string
	keepIndices   []int
}

func detectXLSXFromFile(tempPath, filename string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	if ext == ".xlsx" || ext == ".xlsm" {
		return true
	}
	if ext == ".csv" || ext == ".tsv" || ext == ".txt" {
		return false
	}
	f, err := os.Open(tempPath)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	return n == 4 && magic[0] == 'P' && magic[1] == 'K' && magic[2] == 0x03 && magic[3] == 0x04
}

func normalizeImportHeaders(rawHeaders []string, headerRow int) ([]string, []int, error) {
	headers := make([]string, 0, len(rawHeaders))
	keepIndices := make([]int, 0, len(rawHeaders))
	seenHeader := map[string]int{}
	nonEmptyHeaders := 0
	for i, h := range rawHeaders {
		clean := strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
		// Automatically strip diagnostic columns added by previous error CSV exports so users can
		// fix invalid rows in-place and directly re-upload without deleting diagnostic columns.
		if importDiagnosticHeaders[strings.ToLower(clean)] {
			continue
		}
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
		headers = append(headers, clean)
		keepIndices = append(keepIndices, i)
	}
	if nonEmptyHeaders == 0 {
		return nil, nil, apperr.BadRequest("EMPTY_HEADERS", "header row %d contains no column names", headerRow)
	}
	return headers, keepIndices, nil
}

// streamTabularFile iterates CSV (via encoding/csv.Reader.Read) or XLSX (via excelize.Rows cursor)
// strictly row-by-row so memory stays bounded well below 128 MiB even at 64 MiB / 100,000 rows.
func streamTabularFile(
	tempPath, filename, requestedSheet string,
	headerRow, maxRows int,
	onHeader func(meta *streamedTabularMeta) error,
	onRow func(rowNum int, cells []string) error,
) (*streamedTabularMeta, int, error) {
	if headerRow < 1 {
		headerRow = 1
	}
	meta := &streamedTabularMeta{
		Filename:  filename,
		HeaderRow: headerRow,
	}

	var dataCount int
	processRow := func(rowNum int, raw []string) error {
		if rowNum < headerRow {
			return nil
		}
		if rowNum == headerRow {
			headers, keep, err := normalizeImportHeaders(raw, headerRow)
			if err != nil {
				return err
			}
			meta.Headers = headers
			meta.keepIndices = keep
			if onHeader != nil {
				return onHeader(meta)
			}
			return nil
		}
		allBlank := true
		cells := make([]string, len(meta.keepIndices))
		for outIdx, srcIdx := range meta.keepIndices {
			if srcIdx < len(raw) {
				v := strings.TrimSpace(raw[srcIdx])
				cells[outIdx] = v
				if v != "" {
					allBlank = false
				}
			}
		}
		if allBlank {
			return nil
		}
		dataCount++
		if maxRows > 0 && dataCount > maxRows {
			return apperr.BadRequest("IMPORT_ROW_LIMIT_EXCEEDED",
				"bulk import exceeds maximum allowed limit of %d data rows", maxRows).
				WithDetails(map[string]any{"maxRows": maxRows})
		}
		if onRow != nil {
			return onRow(rowNum, cells)
		}
		return nil
	}

	if detectXLSXFromFile(tempPath, filename) {
		meta.Format = "xlsx"
		xl, err := excelize.OpenFile(tempPath)
		if err != nil {
			return nil, 0, apperr.BadRequest("INVALID_XLSX", "failed to open Excel workbook: %v", err)
		}
		defer xl.Close()

		sheets := xl.GetSheetList()
		if len(sheets) == 0 {
			return nil, 0, apperr.BadRequest("EMPTY_WORKBOOK", "Excel workbook contains no sheets")
		}
		meta.Sheets = sheets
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
				return nil, 0, apperr.BadRequest("SHEET_NOT_FOUND", "sheet %q does not exist in workbook", requestedSheet)
			}
		}
		meta.SelectedSheet = selected

		rows, err := xl.Rows(selected)
		if err != nil {
			return nil, 0, apperr.BadRequest("INVALID_XLSX", "failed to stream sheet %q: %v", selected, err)
		}
		defer rows.Close()

		rowNum := 0
		for rows.Next() {
			rowNum++
			cols, cerr := rows.Columns()
			if cerr != nil {
				return nil, 0, apperr.BadRequest("INVALID_XLSX", "failed to read row %d in sheet %q: %v", rowNum, selected, cerr)
			}
			if err := processRow(rowNum, cols); err != nil {
				return nil, 0, err
			}
		}
		if err := rows.Error(); err != nil {
			return nil, 0, apperr.BadRequest("INVALID_XLSX", "failed streaming sheet %q: %v", selected, err)
		}
		if rowNum < headerRow {
			return nil, 0, apperr.BadRequest("INVALID_HEADER_ROW", "file has %d rows, fewer than headerRow=%d", rowNum, headerRow)
		}
		return meta, dataCount, nil
	}

	meta.Format = "csv"
	meta.Sheets = []string{}
	f, err := os.Open(tempPath)
	if err != nil {
		return nil, 0, apperr.BadRequest("READ_FILE_FAILED", "failed to open CSV stream: %v", err)
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 64*1024)
	// Strip UTF-8 BOM if present at the start of the stream.
	if bom, err := br.Peek(3); err == nil && len(bom) == 3 && bom[0] == 0xEF && bom[1] == 0xBB && bom[2] == 0xBF {
		_, _ = br.Discard(3)
	}
	cr := csv.NewReader(br)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	cr.ReuseRecord = false

	rowNum := 0
	for {
		rec, rerr := cr.Read()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, 0, apperr.BadRequest("INVALID_CSV", "failed to parse CSV file at row %d: %v", rowNum+1, rerr)
		}
		rowNum++
		if err := processRow(rowNum, rec); err != nil {
			return nil, 0, err
		}
	}
	if rowNum < headerRow {
		return nil, 0, apperr.BadRequest("INVALID_HEADER_ROW", "file has %d rows, fewer than headerRow=%d", rowNum, headerRow)
	}
	return meta, dataCount, nil
}

// createImportActionJob serves POST /api/v1/ontologies/{ont}/actions/{action}/import/jobs.
// Streams up to 64 MiB / 100,000 CSV or XLSX rows into a durable, resumable edits.action_job
// executing in 500-row chunks while honoring X-Onto-Scenario and X-Onto-Purpose.
func (h *Handler) createImportActionJob(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.JobStore == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ACTION_JOBS_UNAVAILABLE", "async action job store is not configured"))
		return
	}
	actionName := strings.TrimSpace(chi.URLParam(r, "action"))
	in, err := parseStreamingImportMultipart(w, r, MaxAsyncImportFileBytes, actionName == "")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	defer in.Cleanup()
	if actionName == "" {
		actionName = in.ActionType
	}
	ctx := r.Context()
	ont, err := h.Engine.resolveOntology(actorCtx(ctx, actor), nil)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	at, exists := ont.ActionTypes[actionName]
	if !exists {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ACTION_TYPE_NOT_FOUND", "action type %q not found", actionName))
		return
	}

	scenarioID := strings.TrimSpace(r.Header.Get(ScenarioHeader))
	if scenarioID != "" {
		// Validate Scenario accessibility/state upfront before enqueuing a 100k-row job.
		if _, serr := h.Engine.loadScenarioForApply(actorCtx(ctx, actor), ont, ApplyRequest{
			ScenarioID: scenarioID,
			Actor:      actor,
			Mode:       ModeApply,
		}); serr != nil {
			httpx.WriteError(w, r, serr)
			return
		}
	}

	var (
		applied    map[string]string
		streamMeta *streamedTabularMeta
	)
	items := make([]map[string]any, 0, 1024)
	rowNumbers := make([]int, 0, 1024)
	rawRows := make([][]string, 0, 1024)
	preParseErrors := map[int]ImportRowError{}

	meta, totalRows, err := streamTabularFile(
		in.TempPath, in.Filename, in.Sheet, in.HeaderRow, MaxAsyncImportRows,
		func(m *streamedTabularMeta) error {
			streamMeta = m
			suggested := suggestColumnMapping(m.Headers, at)
			applied = resolveEffectiveMapping(m.Headers, in.ColumnMapping, suggested)
			return nil
		},
		func(rowNum int, cells []string) error {
			idx := len(items)
			_, params, berr := buildRowParameters(streamMeta.Headers, cells, applied, in.Defaults, at)
			if berr != nil {
				ae := apperr.As(berr)
				preParseErrors[idx] = ImportRowError{
					RowNumber: rowNum,
					Code:      ae.Code,
					Message:   ae.Message,
				}
				params = map[string]any{}
			}
			items = append(items, params)
			rowNumbers = append(rowNumbers, rowNum)
			rawRows = append(rawRows, cells)
			return nil
		},
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if totalRows == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("EMPTY_IMPORT", "file contains no data rows to import"))
		return
	}

	mode := ActionJobModeChunked
	if in.Atomic {
		mode = ActionJobModeAtomic
	}
	chunkSize := in.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultImportJobChunkSize
	}

	job, err := h.JobStore.CreateJob(ctx, actionJobStored{
		Job: ActionJob{
			Ontology:       ont.APIName,
			Branch:         tenant.BranchFrom(ctx),
			ActionType:     actionName,
			ActorID:        actor.ID,
			Mode:           mode,
			ChunkSize:      chunkSize,
			Status:         ActionJobStatusQueued,
			TotalItems:     len(items),
			ImportFilename: meta.Filename,
			SourceFormat:   meta.Format,
			ScenarioID:     scenarioID,
		},
		Actor: actor,
		Payload: actionJobPayload{
			Items:            items,
			OntologyVersion:  &ont.Version,
			NotifyOnComplete: in.NotifyOnComplete,
			SourceHeaders:    meta.Headers,
			RowNumbers:       rowNumbers,
			RawRows:          rawRows,
			PreParseErrors:   preParseErrors,
		},
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.JobWorker != nil {
		h.JobWorker.Trigger(ctx, tenant.OrgFrom(ctx), ont.APIName, job.ID)
	}
	httpx.WriteJSON(w, http.StatusAccepted, job)
}

// formatImportJobErrorsCSV renders a re-uploadable RFC 4180 CSV containing all original source
// headers plus diagnostic columns (_row_number, _error_code, _error_message).
func formatImportJobErrorsCSV(headers []string, rowNumbers []int, rawRows [][]string, rows []jobErrorRow) string {
	if len(rows) == 0 {
		return ""
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	outHdr := make([]string, 0, len(headers)+3)
	outHdr = append(outHdr, headers...)
	outHdr = append(outHdr, "_row_number", "_error_code", "_error_message")
	_ = cw.Write(outHdr)
	for _, r := range rows {
		rec := make([]string, 0, len(headers)+3)
		var raw []string
		if r.Index >= 0 && r.Index < len(rawRows) {
			raw = rawRows[r.Index]
		}
		for i := range headers {
			if i < len(raw) {
				rec = append(rec, raw[i])
			} else {
				rec = append(rec, "")
			}
		}
		rowNum := r.Index + 2
		if r.Index >= 0 && r.Index < len(rowNumbers) && rowNumbers[r.Index] > 0 {
			rowNum = rowNumbers[r.Index]
		}
		rec = append(rec, strconv.Itoa(rowNum), r.Code, r.Message)
		_ = cw.Write(rec)
	}
	cw.Flush()
	return buf.String()
}

// parseImportJobErrorsCSV parses either standard 4-column job errors CSV or rich import errors CSV
// (mapping _row_number back to item index via rowNumbers when resuming an interrupted worker).
func parseAnyActionJobErrorsCSV(text string, payload actionJobPayload) ([]jobErrorRow, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil || len(records) <= 1 {
		return nil, err
	}
	hdr := records[0]
	if len(hdr) == 4 && hdr[0] == "item_index" && hdr[1] == "object_ref" {
		return parseActionJobErrorsCSV(text)
	}
	rowIdxCol, codeCol, msgCol := -1, -1, -1
	for i, col := range hdr {
		switch strings.ToLower(strings.TrimSpace(col)) {
		case "_row_number":
			rowIdxCol = i
		case "_error_code":
			codeCol = i
		case "_error_message":
			msgCol = i
		}
	}
	if rowIdxCol < 0 || codeCol < 0 || msgCol < 0 {
		return parseActionJobErrorsCSV(text)
	}
	indexByRowNum := map[int]int{}
	for idx, rn := range payload.RowNumbers {
		indexByRowNum[rn] = idx
	}
	out := make([]jobErrorRow, 0, len(records)-1)
	for _, rec := range records[1:] {
		if rowIdxCol >= len(rec) || codeCol >= len(rec) || msgCol >= len(rec) {
			continue
		}
		rn, perr := strconv.Atoi(strings.TrimSpace(rec[rowIdxCol]))
		if perr != nil {
			continue
		}
		idx, ok := indexByRowNum[rn]
		if !ok {
			idx = rn - 2
			if idx < 0 {
				idx = 0
			}
		}
		ref := ""
		if idx >= 0 && idx < len(payload.Items) {
			ref = summarizeJobItemRef(payload.Items[idx])
		}
		out = append(out, jobErrorRow{
			Index:     idx,
			ObjectRef: ref,
			Code:      rec[codeCol],
			Message:   rec[msgCol],
		})
	}
	return out, nil
}
