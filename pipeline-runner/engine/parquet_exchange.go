package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/compress"
	"github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// S3ExchangeConfig configures presigned temporary S3 Parquet staging for large PYTHON @transform nodes.
type S3ExchangeConfig struct {
	Endpoint  string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	PathStyle bool
	Prefix    string // default "pipeline-exchange"
}

// ParquetExchanger stages large Python node batches via presigned S3 Parquet GET/PUT URLs and cleans up automatically.
type ParquetExchanger struct {
	cfg     S3ExchangeConfig
	client  *s3.Client
	presign *s3.PresignClient
}

// NewParquetExchanger initializes an S3 presigned Parquet exchanger when Bucket & Endpoint are configured.
func NewParquetExchanger(cfg S3ExchangeConfig) *ParquetExchanger {
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil
	}
	if strings.TrimSpace(cfg.Region) == "" {
		cfg.Region = "us-east-1"
	}
	if strings.TrimSpace(cfg.Prefix) == "" {
		cfg.Prefix = "pipeline-exchange"
	}
	awsCfg := aws.Config{
		Region:      cfg.Region,
		Credentials: credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
	}
	cli := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
		o.UsePathStyle = cfg.PathStyle
	})
	return &ParquetExchanger{
		cfg:     cfg,
		client:  cli,
		presign: s3.NewPresignClient(cli),
	}
}

// NamedTableInput carries one named upstream table passed into a single- or multi-input @transform node.
type NamedTableInput struct {
	NodeID  string
	Alias   string
	Columns []string
	Rows    []map[string]any
}

// Exchange writes inRows to a temporary S3 Parquet object, calls POST /transforms/<ref> with
// presigned inputUrl/outputUrl, reads the transformed Parquet output back, and deletes both temporary objects.
func (p *ParquetExchanger) Exchange(
	ctx context.Context,
	cli *http.Client,
	target PythonTarget,
	req JobRequest,
	n *PipelineNode,
	inCols []string,
	inRows []map[string]any,
) ([]map[string]any, []string, error) {
	return p.ExchangeMulti(ctx, cli, target, req, n, []NamedTableInput{
		{NodeID: "input", Alias: "input", Columns: inCols, Rows: inRows},
	})
}

// ExchangeMulti uploads 1..N named upstream tables as temporary S3 Parquet objects, invokes
// POST /transforms/<ref> with presigned inputUrls (plus inputUrl for primary/single-input compatibility)
// and outputUrl, decodes the transformed output Parquet, and deletes all temporary S3 objects.
func (p *ParquetExchanger) ExchangeMulti(
	ctx context.Context,
	cli *http.Client,
	target PythonTarget,
	req JobRequest,
	n *PipelineNode,
	inputs []NamedTableInput,
) ([]map[string]any, []string, error) {
	if len(inputs) == 0 {
		return []map[string]any{}, nil, nil
	}
	baseKey := fmt.Sprintf("%s/%s/%s-%d", strings.Trim(p.cfg.Prefix, "/"), req.RunID, sanitizeViewIdent(n.ID), time.Now().UnixNano())
	outKey := baseKey + "-out.parquet"
	var uploadedKeys []string
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, k := range uploadedKeys {
			_, _ = p.client.DeleteObject(cleanCtx, &s3.DeleteObjectInput{Bucket: aws.String(p.cfg.Bucket), Key: aws.String(k)})
		}
		_, _ = p.client.DeleteObject(cleanCtx, &s3.DeleteObjectInput{Bucket: aws.String(p.cfg.Bucket), Key: aws.String(outKey)})
	}()

	inputURLs := make(map[string]string, len(inputs))
	primaryInputURL := ""
	for idx, inp := range inputs {
		alias := strings.TrimSpace(inp.Alias)
		if alias == "" {
			alias = fmt.Sprintf("input_%d", idx)
		}
		inBytes, err := encodeRowsToParquet(inp.Columns, inp.Rows)
		if err != nil {
			return nil, nil, fmt.Errorf("encode input parquet for transform node input %q: %w", alias, err)
		}
		inKey := fmt.Sprintf("%s-in-%s.parquet", baseKey, sanitizeViewIdent(alias))
		if _, err := p.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      aws.String(p.cfg.Bucket),
			Key:         aws.String(inKey),
			Body:        bytes.NewReader(inBytes),
			ContentType: aws.String("application/octet-stream"),
		}); err != nil {
			return nil, nil, fmt.Errorf("upload transform input parquet %q: %w", alias, err)
		}
		uploadedKeys = append(uploadedKeys, inKey)
		getPresigned, err := p.presign.PresignGetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String(p.cfg.Bucket),
			Key:    aws.String(inKey),
		}, s3.WithPresignExpires(15*time.Minute))
		if err != nil {
			return nil, nil, fmt.Errorf("presign transform inputUrl %q: %w", alias, err)
		}
		inputURLs[alias] = getPresigned.URL
		if idx == 0 {
			primaryInputURL = getPresigned.URL
		}
	}

	putPresigned, err := p.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(p.cfg.Bucket),
		Key:    aws.String(outKey),
	}, s3.WithPresignExpires(15*time.Minute))
	if err != nil {
		return nil, nil, fmt.Errorf("presign transform outputUrl: %w", err)
	}

	payload := map[string]any{
		"ref":       n.Config.FunctionRef,
		"mode":      "S3_PARQUET",
		"ontology":  req.Ontology,
		"params":    n.Config.Params,
		"inputUrl":  primaryInputURL,
		"inputUrls": inputURLs,
		"outputUrl": putPresigned.URL,
	}
	raw, _ := json.Marshal(payload)
	endpoint := strings.TrimRight(target.BaseURL, "/") + "/transforms/" + url.PathEscape(n.Config.FunctionRef)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if target.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+target.Token)
	}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return nil, nil, fmt.Errorf("call S3_PARQUET transform %s/%s: %w", n.Config.RuntimeName, n.Config.FunctionRef, err)
	}
	respBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if rerr != nil {
		return nil, nil, rerr
	}
	if resp.StatusCode >= 400 {
		return nil, nil, NewAPIError(http.StatusBadGateway, "PYTHON_TRANSFORM_FAILED",
			"S3_PARQUET transform %s returned HTTP %d: %s", n.Config.FunctionRef, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	outObj, err := p.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(p.cfg.Bucket),
		Key:    aws.String(outKey),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("download transform output parquet: %w", err)
	}
	defer outObj.Body.Close()
	outBytes, err := io.ReadAll(outObj.Body)
	if err != nil {
		return nil, nil, err
	}
	return decodeParquetToRows(ctx, outBytes)
}

func encodeRowsToParquet(cols []string, rows []map[string]any) ([]byte, error) {
	if len(cols) == 0 && len(rows) > 0 {
		for k := range rows[0] {
			cols = append(cols, k)
		}
		sort.Strings(cols)
	}
	fields := make([]arrow.Field, 0, len(cols))
	types := make([]string, 0, len(cols))
	for _, c := range cols {
		t := inferDuckDBColType(c, rows)
		types = append(types, t)
		var dt arrow.DataType
		switch t {
		case "BOOLEAN":
			dt = arrow.FixedWidthTypes.Boolean
		case "BIGINT":
			dt = arrow.PrimitiveTypes.Int64
		case "DOUBLE":
			dt = arrow.PrimitiveTypes.Float64
		default:
			dt = arrow.BinaryTypes.String
		}
		fields = append(fields, arrow.Field{Name: c, Type: dt, Nullable: true})
	}
	sc := arrow.NewSchema(fields, nil)
	rb := array.NewRecordBuilder(memory.DefaultAllocator, sc)
	defer rb.Release()
	for i, c := range cols {
		b := rb.Field(i)
		for _, r := range rows {
			v := r[c]
			if v == nil {
				b.AppendNull()
				continue
			}
			switch tb := b.(type) {
			case *array.BooleanBuilder:
				if bv, ok := v.(bool); ok {
					tb.Append(bv)
				} else {
					tb.AppendNull()
				}
			case *array.Int64Builder:
				switch x := v.(type) {
				case int:
					tb.Append(int64(x))
				case int64:
					tb.Append(x)
				case float64:
					tb.Append(int64(x))
				default:
					tb.AppendNull()
				}
			case *array.Float64Builder:
				switch x := v.(type) {
				case float64:
					tb.Append(x)
				case int:
					tb.Append(float64(x))
				case int64:
					tb.Append(float64(x))
				default:
					tb.AppendNull()
				}
			case *array.StringBuilder:
				tb.Append(fmt.Sprint(v))
			default:
				b.AppendNull()
			}
		}
	}
	rec := rb.NewRecord()
	defer rec.Release()

	var buf bytes.Buffer
	props := parquet.NewWriterProperties(parquet.WithCompression(compress.Codecs.Zstd))
	w, err := pqarrow.NewFileWriter(sc, &buf, props, pqarrow.DefaultWriterProps())
	if err != nil {
		return nil, err
	}
	if err := w.Write(rec); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeParquetToRows(ctx context.Context, raw []byte) ([]map[string]any, []string, error) {
	pf, err := file.NewParquetReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("open output parquet: %w", err)
	}
	defer pf.Close()
	fr, err := pqarrow.NewFileReader(pf, pqarrow.ArrowReadProperties{}, memory.DefaultAllocator)
	if err != nil {
		return nil, nil, err
	}
	tbl, err := fr.ReadTable(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tbl.Release()
	sc := tbl.Schema()
	cols := make([]string, sc.NumFields())
	for i := 0; i < sc.NumFields(); i++ {
		cols[i] = sc.Field(i).Name
	}
	tr := array.NewTableReader(tbl, 4096)
	defer tr.Release()
	out := []map[string]any{}
	for tr.Next() {
		rec := tr.Record()
		nRows := int(rec.NumRows())
		for rIdx := 0; rIdx < nRows; rIdx++ {
			m := make(map[string]any, len(cols))
			for cIdx, name := range cols {
				col := rec.Column(cIdx)
				if col.IsNull(rIdx) {
					m[name] = nil
					continue
				}
				switch a := col.(type) {
				case *array.Boolean:
					m[name] = a.Value(rIdx)
				case *array.Int32:
					m[name] = int64(a.Value(rIdx))
				case *array.Int64:
					m[name] = a.Value(rIdx)
				case *array.Float32:
					m[name] = float64(a.Value(rIdx))
				case *array.Float64:
					m[name] = a.Value(rIdx)
				case *array.String:
					m[name] = a.Value(rIdx)
				case *array.LargeString:
					m[name] = a.Value(rIdx)
				default:
					m[name] = col.ValueStr(rIdx)
				}
			}
			out = append(out, m)
		}
	}
	return out, cols, nil
}
