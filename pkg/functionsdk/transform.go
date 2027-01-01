package functionsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/parquet-go/parquet-go"
)

// TransformRequest is passed to single- or multi-input batch pipeline @transform handlers.
type TransformRequest struct {
	Ref       string                      `json:"ref"`
	Mode      string                      `json:"mode"` // JSON_BATCH | S3_PARQUET
	Ontology  string                      `json:"ontology"`
	Params    map[string]any              `json:"params"`
	Rows      []map[string]any            `json:"rows"`
	Inputs    map[string][]map[string]any `json:"inputs"`
	InputURL  string                      `json:"inputUrl"`
	InputURLs map[string]string           `json:"inputUrls"`
	OutputURL string                      `json:"outputUrl"`

	http *http.Client
}

// Input returns the decoded rows for a named upstream input alias (or nil if absent).
func (r *TransformRequest) Input(alias string) []map[string]any {
	if r == nil || r.Inputs == nil {
		return nil
	}
	return r.Inputs[alias]
}

// DownloadInput fetches raw S3_PARQUET input bytes for alias (or primary InputURL when alias is empty).
func (r *TransformRequest) DownloadInput(ctx context.Context, alias string) ([]byte, error) {
	target := r.InputURL
	if strings.TrimSpace(alias) != "" {
		target = r.InputURLs[alias]
	}
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("inputUrl is empty (mode=%s, alias=%q)", r.Mode, alias)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	cli := r.http
	if cli == nil {
		cli = http.DefaultClient
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("download input parquet HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return io.ReadAll(resp.Body)
}

// UploadOutput writes raw Parquet bytes to the presigned S3 OutputURL.
func (r *TransformRequest) UploadOutput(ctx context.Context, parquetBytes []byte) error {
	if strings.TrimSpace(r.OutputURL) == "" {
		return fmt.Errorf("outputUrl is empty (mode=%s)", r.Mode)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.OutputURL, bytes.NewReader(parquetBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.ContentLength = int64(len(parquetBytes))
	cli := r.http
	if cli == nil {
		cli = http.DefaultClient
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("upload output parquet HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// TransformFunc implements a row-based batch pipeline transform (compatible with both JSON_BATCH and S3_PARQUET).
type TransformFunc func(ctx context.Context, req *TransformRequest) ([]map[string]any, error)

// RawParquetTransformFunc implements a raw S3_PARQUET batch pipeline transform returning rowsWritten.
type RawParquetTransformFunc func(ctx context.Context, req *TransformRequest) (int64, error)

// RegisterTransform registers a single- or multi-input batch pipeline transform exposed at POST /transforms/{ref}.
func (s *Server) RegisterTransform(ref, description string, fn TransformFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs["transform:"+ref] = regEntry{kind: "transform", desc: description, transform: fn}
}

// RegisterRawParquetTransform registers a raw S3_PARQUET pipeline transform exposed at POST /transforms/{ref}.
func (s *Server) RegisterRawParquetTransform(ref, description string, fn RawParquetTransformFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs["transform:"+ref] = regEntry{kind: "transform", desc: description, rawTransform: fn}
}

func (s *Server) handleTransform(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.opts.Token != "" && r.Header.Get("Authorization") != "Bearer "+s.opts.Token {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"errorCode": "UNAUTHORIZED", "message": "invalid runtime token"})
		return
	}
	if s.sem != nil {
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		default:
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "RUNTIME_BUSY", "message": "max concurrency reached"})
			return
		}
	}

	rawRef := strings.TrimPrefix(r.URL.Path, "/transforms/")
	ref, err := url.PathUnescape(rawRef)
	if err != nil || ref == "" || strings.Contains(ref, "/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "TRANSFORM_NOT_FOUND", "message": "invalid transform ref"})
		return
	}

	var wire TransformRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 32<<20))
	dec.UseNumber()
	if err := dec.Decode(&wire); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_REQUEST", "message": err.Error()})
		return
	}
	wire.Ref = ref
	wire.Mode = strings.ToUpper(strings.TrimSpace(wire.Mode))
	if wire.Mode == "" {
		wire.Mode = "JSON_BATCH"
	}
	if wire.Params == nil {
		wire.Params = map[string]any{}
	}
	if wire.Inputs == nil {
		wire.Inputs = map[string][]map[string]any{}
	}
	if wire.InputURLs == nil {
		wire.InputURLs = map[string]string{}
	}
	if len(wire.Inputs) == 0 && len(wire.Rows) > 0 {
		wire.Inputs["input"] = wire.Rows
	} else if len(wire.Rows) == 0 && len(wire.Inputs) > 0 {
		keys := make([]string, 0, len(wire.Inputs))
		for k := range wire.Inputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		wire.Rows = wire.Inputs[keys[0]]
	}
	if len(wire.InputURLs) == 0 && wire.InputURL != "" {
		wire.InputURLs["input"] = wire.InputURL
	} else if wire.InputURL == "" && len(wire.InputURLs) > 0 {
		keys := make([]string, 0, len(wire.InputURLs))
		for k := range wire.InputURLs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		wire.InputURL = wire.InputURLs[keys[0]]
	}
	wire.http = s.client

	s.mu.RLock()
	entry, ok := s.regs["transform:"+ref]
	s.mu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"errorCode": "TRANSFORM_NOT_REGISTERED",
			"message":   fmt.Sprintf("transform %q is not registered", ref),
		})
		return
	}

	if wire.Mode == "S3_PARQUET" {
		if entry.rawTransform != nil {
			written, err := entry.rawTransform(r.Context(), &wire)
			if err != nil {
				writeFuncErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"rowsWritten": written})
			return
		}
		// Transparent pure-Go parquet-go row bridge for single- and multi-input S3_PARQUET transforms.
		aliases := make([]string, 0, len(wire.InputURLs))
		for alias := range wire.InputURLs {
			aliases = append(aliases, alias)
		}
		sort.Strings(aliases)
		for idx, alias := range aliases {
			rawBytes, derr := wire.DownloadInput(r.Context(), alias)
			if derr != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"errorCode": "PARQUET_DOWNLOAD_FAILED", "message": derr.Error()})
				return
			}
			decoded, perr := decodeTransformParquet(rawBytes)
			if perr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "PARQUET_DECODE_FAILED", "message": perr.Error()})
				return
			}
			wire.Inputs[alias] = decoded
			if idx == 0 {
				wire.Rows = decoded
			}
		}
		outRows, err := entry.transform(r.Context(), &wire)
		if err != nil {
			writeFuncErr(w, err)
			return
		}
		encoded, err := encodeTransformParquet(outRows)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "PARQUET_ENCODE_FAILED", "message": err.Error()})
			return
		}
		if err := wire.UploadOutput(r.Context(), encoded); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"errorCode": "PARQUET_UPLOAD_FAILED", "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rowsWritten": len(outRows)})
		return
	}

	if entry.transform == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"errorCode": "RAW_PARQUET_ONLY",
			"message":   fmt.Sprintf("transform %q is registered for raw S3_PARQUET mode only", ref),
		})
		return
	}
	outRows, err := entry.transform(r.Context(), &wire)
	if err != nil {
		writeFuncErr(w, err)
		return
	}
	if outRows == nil {
		outRows = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rows": outRows})
}

func decodeTransformParquet(data []byte) ([]map[string]any, error) {
	f, err := parquet.OpenFile(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open parquet: %w", err)
	}
	reader := parquet.NewReader(f)
	defer reader.Close()

	out := make([]map[string]any, 0, int(f.NumRows()))
	for {
		row := map[string]any{}
		err := reader.Read(&row)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read parquet row: %w", err)
		}
		out = append(out, row)
	}
	return out, nil
}

type parquetColPlan struct {
	name     string
	kind     string // bool | int64 | float64 | string
	colIndex int
}

func encodeTransformParquet(rows []map[string]any) ([]byte, error) {
	colSet := map[string]bool{}
	var cols []string
	for _, r := range rows {
		for k := range r {
			if k != "" && !colSet[k] {
				colSet[k] = true
				cols = append(cols, k)
			}
		}
	}
	sort.Strings(cols)
	if len(cols) == 0 {
		cols = []string{"_empty"}
	}

	group := parquet.Group{}
	colKinds := make(map[string]string, len(cols))
	for _, col := range cols {
		kind := inferTransformColKind(col, rows)
		colKinds[col] = kind
		switch kind {
		case "bool":
			group[col] = parquet.Optional(parquet.Leaf(parquet.BooleanType))
		case "int64":
			group[col] = parquet.Optional(parquet.Leaf(parquet.Int64Type))
		case "float64":
			group[col] = parquet.Optional(parquet.Leaf(parquet.DoubleType))
		default:
			group[col] = parquet.Optional(parquet.String())
		}
	}
	schema := parquet.NewSchema("onto_transform_out", group)

	plans := make([]parquetColPlan, 0, len(cols))
	for idx, lc := range schema.Columns() {
		if len(lc) == 0 {
			continue
		}
		name := lc[len(lc)-1]
		plans = append(plans, parquetColPlan{name: name, kind: colKinds[name], colIndex: idx})
	}

	var buf bytes.Buffer
	cfg, err := parquet.NewWriterConfig(
		schema,
		parquet.Compression(&parquet.Zstd),
	)
	if err != nil {
		return nil, err
	}
	w := parquet.NewWriter(&buf, cfg)
	if len(rows) > 0 {
		pqRows := make([]parquet.Row, len(rows))
		for ri, r := range rows {
			vals := make([]parquet.Value, len(plans))
			for _, p := range plans {
				v, ok := r[p.name]
				if !ok || v == nil {
					vals[p.colIndex] = parquet.NullValue().Level(0, 0, p.colIndex)
					continue
				}
				typed, valid := coerceParquetCell(v, p.kind)
				if !valid {
					vals[p.colIndex] = parquet.NullValue().Level(0, 0, p.colIndex)
					continue
				}
				vals[p.colIndex] = parquet.ValueOf(typed).Level(0, 1, p.colIndex)
			}
			pqRows[ri] = parquet.Row(vals)
		}
		if _, err := w.WriteRows(pqRows); err != nil {
			_ = w.Close()
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func inferTransformColKind(col string, rows []map[string]any) string {
	var seen string
	for _, r := range rows {
		v, ok := r[col]
		if !ok || v == nil {
			continue
		}
		var k string
		switch x := v.(type) {
		case bool:
			k = "bool"
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32:
			k = "int64"
		case float32, float64:
			k = "float64"
		case json.Number:
			if _, err := x.Int64(); err == nil {
				k = "int64"
			} else {
				k = "float64"
			}
		default:
			k = "string"
		}
		if seen == "" {
			seen = k
		} else if seen != k {
			if (seen == "int64" && k == "float64") || (seen == "float64" && k == "int64") {
				seen = "float64"
			} else {
				return "string"
			}
		}
	}
	if seen == "" {
		return "string"
	}
	return seen
}

func coerceParquetCell(v any, kind string) (any, bool) {
	switch kind {
	case "bool":
		if b, ok := v.(bool); ok {
			return b, true
		}
		return false, false
	case "int64":
		switch x := v.(type) {
		case int:
			return int64(x), true
		case int8:
			return int64(x), true
		case int16:
			return int64(x), true
		case int32:
			return int64(x), true
		case int64:
			return x, true
		case uint:
			return int64(x), true
		case uint8:
			return int64(x), true
		case uint16:
			return int64(x), true
		case uint32:
			return int64(x), true
		case float64:
			return int64(x), true
		case float32:
			return int64(x), true
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n, true
			}
			if f, err := x.Float64(); err == nil {
				return int64(f), true
			}
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				return n, true
			}
		}
		return nil, false
	case "float64":
		switch x := v.(type) {
		case float64:
			return x, true
		case float32:
			return float64(x), true
		case int:
			return float64(x), true
		case int32:
			return float64(x), true
		case int64:
			return float64(x), true
		case json.Number:
			if f, err := x.Float64(); err == nil {
				return f, true
			}
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
				return f, true
			}
		}
		return nil, false
	default:
		switch x := v.(type) {
		case string:
			return x, true
		case []byte:
			return string(x), true
		case json.Number:
			return x.String(), true
		default:
			if b, err := json.Marshal(x); err == nil {
				return string(b), true
			}
			return fmt.Sprint(x), true
		}
	}
}
