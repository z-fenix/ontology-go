package indexer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Parquet physical types (parquet.thrift Type).
const (
	ParquetBoolean           int32 = 0
	ParquetInt32             int32 = 1
	ParquetInt64             int32 = 2
	ParquetInt96             int32 = 3
	ParquetFloat             int32 = 4
	ParquetDouble            int32 = 5
	ParquetByteArray         int32 = 6
	ParquetFixedLenByteArray int32 = 7
)

// Parquet compression codecs (parquet.thrift CompressionCodec).
const (
	ParquetUncompressed int32 = 0
	ParquetSnappy       int32 = 1
	ParquetGzip         int32 = 2
)

// Parquet encodings & page types.
const (
	parquetEncPlain           int32 = 0
	parquetEncPlainDictionary int32 = 2
	parquetEncRLE             int32 = 3
	parquetEncRLEDictionary   int32 = 8

	parquetPageData       int32 = 0
	parquetPageDictionary int32 = 2
	parquetPageDataV2     int32 = 3

	parquetRepRequired int32 = 0
	parquetRepOptional int32 = 1

	parquetConvUTF8            int32 = 0
	parquetConvDecimal         int32 = 5
	parquetConvDate            int32 = 6
	parquetConvTimestampMillis int32 = 9
	parquetConvTimestampMicros int32 = 10
)

// ParquetObjectReader abstracts S3 or local filesystem listing and fetching of .parquet files.
type ParquetObjectReader interface {
	ListObjects(ctx context.Context, prefix string) ([]string, error)
	GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error)
}

// LocalParquetDir implements ParquetObjectReader over a local directory for CLI / tests.
type LocalParquetDir struct {
	Root string
}

func (d LocalParquetDir) ListObjects(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	err := filepath.Walk(d.Root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, rerr := filepath.Rel(d.Root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, prefix) {
			keys = append(keys, rel)
		}
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

func (d LocalParquetDir) GetObject(_ context.Context, key string, maxBytes int64) ([]byte, error) {
	p := filepath.Join(d.Root, filepath.FromSlash(key))
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && int64(len(b)) > maxBytes {
		return nil, fmt.Errorf("parquet file %q exceeds maxBytes %d", key, maxBytes)
	}
	return b, nil
}

// ParquetSource reads Apache Parquet datasets from S3 (or S3-compatible MinIO/RustFS/R2) into
// Ontology object and link tables (Spec M3). Datasource.Table maps to "<BasePrefix>/<tablePath>"
// (either a directory prefix of part-*.parquet files or a single <table>.parquet object).
type ParquetSource struct {
	Storage      ParquetObjectReader // *attachment.S3Client satisfies this directly
	BasePrefix   string
	MaxFileBytes int64
}

// NewS3ParquetSource constructs a ParquetSource backed by a pure-Go SigV4 S3Client.
func NewS3ParquetSource(s3 *attachment.S3Client, prefix string) *ParquetSource {
	return &ParquetSource{Storage: s3, BasePrefix: strings.Trim(prefix, "/")}
}

func (s *ParquetSource) maxBytes() int64 {
	if s.MaxFileBytes > 0 {
		return s.MaxFileBytes
	}
	return 256 << 20 // 256 MiB per parquet part file
}

func (s *ParquetSource) resolveKeys(ctx context.Context, table string) ([]string, error) {
	if s.Storage == nil {
		return nil, errors.New("parquet source has no storage reader configured")
	}
	tbl := strings.TrimPrefix(strings.TrimSpace(table), "public.")
	tbl = strings.Trim(tbl, "/")
	prefix := tbl
	if s.BasePrefix != "" {
		if tbl != "" {
			prefix = s.BasePrefix + "/" + tbl
		} else {
			prefix = s.BasePrefix
		}
	}
	all, err := s.Storage.ListObjects(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, k := range all {
		if !strings.HasSuffix(strings.ToLower(k), ".parquet") {
			continue
		}
		if k == prefix || k == prefix+".parquet" || strings.HasPrefix(k, strings.TrimRight(prefix, "/")+"/") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *ParquetSource) loadTableRecords(ctx context.Context, table string, wantCols []string) ([]map[string]any, error) {
	keys, err := s.resolveKeys(ctx, table)
	if err != nil {
		return nil, err
	}
	var all []map[string]any
	for _, key := range keys {
		data, err := s.Storage.GetObject(ctx, key, s.maxBytes())
		if err != nil {
			return nil, fmt.Errorf("read parquet object %q: %w", key, err)
		}
		rows, err := ReadParquetBytes(data, wantCols)
		if err != nil {
			return nil, fmt.Errorf("decode parquet object %q: %w", key, err)
		}
		all = append(all, rows...)
	}
	return all, nil
}

func (s *ParquetSource) loadPlanRows(ctx context.Context, p *sourcePlan) ([]objstore.SourceRow, error) {
	want := make([]string, 0, len(p.columns)+1)
	for _, c := range p.columns {
		want = append(want, c.col)
	}
	if p.tsCol != "" {
		want = append(want, p.tsCol)
	}
	recs, err := s.loadTableRecords(ctx, p.table, want)
	if err != nil {
		return nil, err
	}
	// Deduplicate by PK (latest timestamp wins across partitioned Parquet files).
	byPK := make(map[string]objstore.SourceRow, len(recs))
	for _, rec := range recs {
		ts := time.Now().UTC()
		if p.tsCol != "" && rec[p.tsCol] != nil {
			tv, err := normalize(spec.TTimestamp, rec[p.tsCol])
			if err != nil {
				return nil, fmt.Errorf("parquet column %s: %w", p.tsCol, err)
			}
			ts = tv.(time.Time)
		}
		sr, err := rowFromColumns(p, rec, ts)
		if err != nil {
			return nil, err
		}
		if prev, exists := byPK[sr.PK]; !exists || !sr.TS.Before(prev.TS) {
			byPK[sr.PK] = sr
		}
	}
	out := make([]objstore.SourceRow, 0, len(byPK))
	for _, sr := range byPK {
		out = append(out, sr)
	}
	return out, nil
}

// ReadChanges reads Parquet rows newer than (afterTS, afterPK) sorted by (TS, PK).
func (s *ParquetSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.loadPlanRows(ctx, p)
	if err != nil {
		return nil, err
	}
	var filtered []objstore.SourceRow
	for _, r := range rows {
		if afterTS != nil {
			if r.TS.Before(*afterTS) || (r.TS.Equal(*afterTS) && r.PK <= afterPK) {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if !filtered[i].TS.Equal(filtered[j].TS) {
			return filtered[i].TS.Before(filtered[j].TS)
		}
		return filtered[i].PK < filtered[j].PK
	})
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, nil
}

// ReadPage reads one page of a full Parquet snapshot ordered by PK.
func (s *ParquetSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.loadPlanRows(ctx, p)
	if err != nil {
		return nil, err
	}
	var filtered []objstore.SourceRow
	for _, r := range rows {
		if r.PK > afterPK {
			filtered = append(filtered, r)
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].PK < filtered[j].PK })
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, nil
}

// ReadJoinPairs reads non-null (from, to) join-table pairs from Parquet files.
func (s *ParquetSource) ReadJoinPairs(ctx context.Context, jt *spec.JoinTable) ([]string, []string, error) {
	recs, err := s.loadTableRecords(ctx, jt.Table, []string{jt.FromColumn, jt.ToColumn})
	if err != nil {
		return nil, nil, err
	}
	var from, to []string
	for _, r := range recs {
		fv, tv := r[jt.FromColumn], r[jt.ToColumn]
		if fv != nil && tv != nil {
			from = append(from, fmt.Sprint(fv))
			to = append(to, fmt.Sprint(tv))
		}
	}
	return from, to, nil
}

// ---------- Pure-Go Apache Parquet (PAR1 + Thrift Compact Protocol) Reader ----------

type parquetSchemaElem struct {
	physType      int32
	hasPhysType   bool
	typeLength    int32
	repetition    int32
	name          string
	numChildren   int32
	convertedType int32
	hasConverted  bool
	scale         int32
	precision     int32
}

type parquetColMeta struct {
	physType       int32
	path           []string
	codec          int32
	numValues      int64
	dataPageOffset int64
	dictPageOffset int64
	hasDictOffset  bool
}

type parquetRowGroup struct {
	columns []parquetColMeta
	numRows int64
}

type parquetFileMeta struct {
	version   int32
	schema    []parquetSchemaElem
	numRows   int64
	rowGroups []parquetRowGroup
}

type parquetLeafSpec struct {
	name          string
	physType      int32
	typeLength    int32
	maxDefLevel   int
	convertedType int32
	hasConverted  bool
	scale         int32
}

// ReadParquetBytes decodes an in-memory Apache Parquet ("PAR1") file into row maps.
// When wantCols is non-empty, only those top-level columns are decoded (columnar projection!).
func ReadParquetBytes(data []byte, wantCols []string) ([]map[string]any, error) {
	if len(data) < 12 || string(data[:4]) != "PAR1" || string(data[len(data)-4:]) != "PAR1" {
		return nil, errors.New("parquet: missing PAR1 magic bytes")
	}
	footerLen := int(binary.LittleEndian.Uint32(data[len(data)-8 : len(data)-4]))
	if footerLen <= 0 || 8+footerLen > len(data)-4 {
		return nil, fmt.Errorf("parquet: invalid footer length %d", footerLen)
	}
	footerBytes := data[len(data)-8-footerLen : len(data)-8]
	meta, err := decodeParquetFooter(footerBytes)
	if err != nil {
		return nil, err
	}
	leaves := extractParquetLeaves(meta.schema)
	leafByName := make(map[string]parquetLeafSpec, len(leaves))
	for _, l := range leaves {
		leafByName[l.name] = l
	}

	var wantSet map[string]bool
	if len(wantCols) > 0 {
		wantSet = make(map[string]bool, len(wantCols))
		for _, c := range wantCols {
			wantSet[c] = true
		}
	}

	var out []map[string]any
	for _, rg := range meta.rowGroups {
		colValues := map[string][]any{}
		nRows := int(rg.numRows)
		for idx, col := range rg.columns {
			colName := ""
			if len(col.path) > 0 {
				colName = col.path[len(col.path)-1]
			} else if idx < len(leaves) {
				colName = leaves[idx].name
			}
			if colName == "" || (wantSet != nil && !wantSet[colName]) {
				continue
			}
			leaf, ok := leafByName[colName]
			if !ok {
				leaf = parquetLeafSpec{name: colName, physType: col.physType}
			}
			vals, err := readParquetColumnChunk(data, col, leaf)
			if err != nil {
				return nil, fmt.Errorf("parquet column %q: %w", colName, err)
			}
			colValues[colName] = vals
			if nRows == 0 && len(vals) > 0 {
				nRows = len(vals)
			}
		}
		for r := 0; r < nRows; r++ {
			row := make(map[string]any, len(colValues))
			for k, vals := range colValues {
				if r < len(vals) {
					row[k] = vals[r]
				} else {
					row[k] = nil
				}
			}
			out = append(out, row)
		}
	}
	return out, nil
}

func extractParquetLeaves(schema []parquetSchemaElem) []parquetLeafSpec {
	if len(schema) <= 1 {
		return nil
	}
	var out []parquetLeafSpec
	var walk func(idx, count, defLevel int) int
	walk = func(idx, count, defLevel int) int {
		pos := idx
		for i := 0; i < count && pos < len(schema); i++ {
			el := schema[pos]
			pos++
			nextDef := defLevel
			if el.repetition == parquetRepOptional {
				nextDef++
			}
			if el.numChildren > 0 && !el.hasPhysType {
				pos = walk(pos, int(el.numChildren), nextDef)
			} else {
				out = append(out, parquetLeafSpec{
					name:          el.name,
					physType:      el.physType,
					typeLength:    el.typeLength,
					maxDefLevel:   nextDef,
					convertedType: el.convertedType,
					hasConverted:  el.hasConverted,
					scale:         el.scale,
				})
			}
		}
		return pos
	}
	rootChildren := int(schema[0].numChildren)
	if rootChildren <= 0 {
		rootChildren = len(schema) - 1
	}
	walk(1, rootChildren, 0)
	return out
}

type parquetPageHeader struct {
	pageType       int32
	uncompressedSz int32
	compressedSz   int32
	// DataPage v1
	numValues int32
	encoding  int32
	// DataPage v2
	defByteLen   int32
	repByteLen   int32
	isCompressed bool
}

func readParquetColumnChunk(file []byte, col parquetColMeta, leaf parquetLeafSpec) ([]any, error) {
	startOff := col.dataPageOffset
	if col.hasDictOffset && col.dictPageOffset > 0 && (startOff == 0 || col.dictPageOffset < startOff) {
		startOff = col.dictPageOffset
	}
	if startOff < 4 || int(startOff) >= len(file) {
		return nil, fmt.Errorf("invalid column page offset %d", startOff)
	}
	pos := int(startOff)
	var dict []any
	out := make([]any, 0, int(col.numValues))

	for int64(len(out)) < col.numValues && pos < len(file)-8 {
		ph, consumed, err := decodeParquetPageHeader(file[pos:])
		if err != nil {
			return nil, err
		}
		pos += consumed
		if ph.compressedSz < 0 || pos+int(ph.compressedSz) > len(file) {
			return nil, errors.New("truncated parquet page payload")
		}
		rawPage := file[pos : pos+int(ph.compressedSz)]
		pos += int(ph.compressedSz)

		switch ph.pageType {
		case parquetPageDictionary:
			uncomp, err := decompressParquetPage(col.codec, rawPage, int(ph.uncompressedSz))
			if err != nil {
				return nil, err
			}
			vals, _, err := decodeParquetPlainValues(uncomp, leaf, int(ph.numValues))
			if err != nil {
				return nil, err
			}
			dict = vals

		case parquetPageData:
			uncomp, err := decompressParquetPage(col.codec, rawPage, int(ph.uncompressedSz))
			if err != nil {
				return nil, err
			}
			vals, err := decodeParquetDataPageV1(uncomp, ph, leaf, dict)
			if err != nil {
				return nil, err
			}
			out = append(out, vals...)

		case parquetPageDataV2:
			vals, err := decodeParquetDataPageV2(rawPage, col.codec, ph, leaf, dict)
			if err != nil {
				return nil, err
			}
			out = append(out, vals...)
		}
	}
	return out, nil
}

func decompressParquetPage(codec int32, src []byte, uncompressedSize int) ([]byte, error) {
	switch codec {
	case ParquetUncompressed:
		return src, nil
	case ParquetSnappy:
		return snappyDecode(src)
	case ParquetGzip:
		gr, err := gzip.NewReader(bytes.NewReader(src))
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		return io.ReadAll(io.LimitReader(gr, int64(uncompressedSize)+1024))
	default:
		return nil, fmt.Errorf("unsupported parquet compression codec %d", codec)
	}
}

func decodeParquetDataPageV1(buf []byte, ph parquetPageHeader, leaf parquetLeafSpec, dict []any) ([]any, error) {
	n := int(ph.numValues)
	pos := 0
	var defLevels []int
	if leaf.maxDefLevel > 0 {
		if pos+4 > len(buf) {
			return nil, errors.New("truncated RLE definition level length")
		}
		defByteLen := int(binary.LittleEndian.Uint32(buf[pos : pos+4]))
		pos += 4
		if defByteLen < 0 || pos+defByteLen > len(buf) {
			return nil, errors.New("truncated RLE definition levels")
		}
		bw := bitWidthForMax(leaf.maxDefLevel)
		levels, _, err := decodeRLEHybrid(buf[pos:pos+defByteLen], bw, n)
		if err != nil {
			return nil, err
		}
		defLevels = levels
		pos += defByteLen
	}
	return decodeParquetValuesWithDefs(buf[pos:], ph.encoding, leaf, dict, n, defLevels)
}

func decodeParquetDataPageV2(raw []byte, codec int32, ph parquetPageHeader, leaf parquetLeafSpec, dict []any) ([]any, error) {
	n := int(ph.numValues)
	repLen := int(ph.repByteLen)
	defLen := int(ph.defByteLen)
	if repLen < 0 || defLen < 0 || repLen+defLen > len(raw) {
		return nil, errors.New("invalid DataPageV2 level lengths")
	}
	var defLevels []int
	if leaf.maxDefLevel > 0 {
		bw := bitWidthForMax(leaf.maxDefLevel)
		levels, _, err := decodeRLEHybrid(raw[repLen:repLen+defLen], bw, n)
		if err != nil {
			return nil, err
		}
		defLevels = levels
	}
	valBytes := raw[repLen+defLen:]
	if ph.isCompressed && codec != ParquetUncompressed && len(valBytes) > 0 {
		uncompSz := int(ph.uncompressedSz) - repLen - defLen
		if uncompSz < 0 {
			uncompSz = len(valBytes) * 4
		}
		var err error
		valBytes, err = decompressParquetPage(codec, valBytes, uncompSz)
		if err != nil {
			return nil, err
		}
	}
	return decodeParquetValuesWithDefs(valBytes, ph.encoding, leaf, dict, n, defLevels)
}

func decodeParquetValuesWithDefs(valBuf []byte, encoding int32, leaf parquetLeafSpec, dict []any, totalCount int, defLevels []int) ([]any, error) {
	nonNull := totalCount
	if len(defLevels) > 0 {
		nonNull = 0
		for _, dl := range defLevels {
			if dl >= leaf.maxDefLevel {
				nonNull++
			}
		}
	}
	var nonNullVals []any
	switch encoding {
	case parquetEncPlain:
		var err error
		nonNullVals, _, err = decodeParquetPlainValues(valBuf, leaf, nonNull)
		if err != nil {
			return nil, err
		}
	case parquetEncPlainDictionary, parquetEncRLEDictionary:
		if nonNull > 0 {
			if len(valBuf) < 1 {
				return nil, errors.New("empty dictionary data page")
			}
			bw := int(valBuf[0])
			idxs, _, err := decodeRLEHybrid(valBuf[1:], bw, nonNull)
			if err != nil {
				return nil, err
			}
			nonNullVals = make([]any, nonNull)
			for i, idx := range idxs {
				if idx < 0 || idx >= len(dict) {
					return nil, fmt.Errorf("dictionary index %d out of range %d", idx, len(dict))
				}
				nonNullVals[i] = dict[idx]
			}
		}
	default:
		return nil, fmt.Errorf("unsupported parquet value encoding %d", encoding)
	}

	if len(defLevels) == 0 {
		return nonNullVals, nil
	}
	out := make([]any, totalCount)
	vi := 0
	for i, dl := range defLevels {
		if dl >= leaf.maxDefLevel {
			out[i] = nonNullVals[vi]
			vi++
		} else {
			out[i] = nil
		}
	}
	return out, nil
}

func decodeParquetPlainValues(buf []byte, leaf parquetLeafSpec, count int) ([]any, int, error) {
	out := make([]any, count)
	pos := 0
	switch leaf.physType {
	case ParquetBoolean:
		byteCount := (count + 7) / 8
		if pos+byteCount > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			out[i] = ((buf[pos+i/8] >> uint(i%8)) & 1) == 1
		}
		pos += byteCount

	case ParquetInt32:
		if pos+count*4 > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			v := int32(binary.LittleEndian.Uint32(buf[pos : pos+4]))
			pos += 4
			if leaf.hasConverted && leaf.convertedType == parquetConvDate {
				out[i] = time.Unix(int64(v)*86400, 0).UTC().Format(time.DateOnly)
			} else if leaf.hasConverted && leaf.convertedType == parquetConvDecimal {
				out[i] = formatScaledDecimal(big.NewInt(int64(v)), int(leaf.scale))
			} else {
				out[i] = int64(v)
			}
		}

	case ParquetInt64:
		if pos+count*8 > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			v := int64(binary.LittleEndian.Uint64(buf[pos : pos+8]))
			pos += 8
			switch {
			case leaf.hasConverted && leaf.convertedType == parquetConvTimestampMillis:
				out[i] = time.UnixMilli(v).UTC()
			case leaf.hasConverted && leaf.convertedType == parquetConvTimestampMicros:
				out[i] = time.UnixMicro(v).UTC()
			case leaf.hasConverted && leaf.convertedType == parquetConvDecimal:
				out[i] = formatScaledDecimal(big.NewInt(v), int(leaf.scale))
			default:
				out[i] = v
			}
		}

	case ParquetInt96:
		if pos+count*12 > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			nanos := int64(binary.LittleEndian.Uint64(buf[pos : pos+8]))
			julianDay := int64(binary.LittleEndian.Uint32(buf[pos+8 : pos+12]))
			pos += 12
			sec := (julianDay - 2440588) * 86400
			out[i] = time.Unix(sec, nanos).UTC()
		}

	case ParquetFloat:
		if pos+count*4 > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			bits := binary.LittleEndian.Uint32(buf[pos : pos+4])
			pos += 4
			out[i] = float64(math.Float32frombits(bits))
		}

	case ParquetDouble:
		if pos+count*8 > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			bits := binary.LittleEndian.Uint64(buf[pos : pos+8])
			pos += 8
			out[i] = math.Float64frombits(bits)
		}

	case ParquetByteArray:
		for i := 0; i < count; i++ {
			if pos+4 > len(buf) {
				return nil, 0, io.ErrUnexpectedEOF
			}
			l := int(binary.LittleEndian.Uint32(buf[pos : pos+4]))
			pos += 4
			if l < 0 || pos+l > len(buf) {
				return nil, 0, io.ErrUnexpectedEOF
			}
			raw := buf[pos : pos+l]
			pos += l
			if leaf.hasConverted && leaf.convertedType == parquetConvDecimal {
				out[i] = formatTwosComplementDecimal(raw, int(leaf.scale))
			} else {
				out[i] = string(raw)
			}
		}

	case ParquetFixedLenByteArray:
		fl := int(leaf.typeLength)
		if fl <= 0 || pos+count*fl > len(buf) {
			return nil, 0, io.ErrUnexpectedEOF
		}
		for i := 0; i < count; i++ {
			raw := buf[pos : pos+fl]
			pos += fl
			if leaf.hasConverted && leaf.convertedType == parquetConvDecimal {
				out[i] = formatTwosComplementDecimal(raw, int(leaf.scale))
			} else {
				out[i] = string(raw)
			}
		}

	default:
		return nil, 0, fmt.Errorf("unsupported parquet physical type %d", leaf.physType)
	}
	return out, pos, nil
}

func formatTwosComplementDecimal(b []byte, scale int) string {
	if len(b) == 0 {
		return "0"
	}
	neg := (b[0] & 0x80) != 0
	n := new(big.Int).SetBytes(b)
	if neg {
		twoPow := new(big.Int).Lsh(big.NewInt(1), uint(len(b)*8))
		n.Sub(n, twoPow)
	}
	return formatScaledDecimal(n, scale)
}

func formatScaledDecimal(n *big.Int, scale int) string {
	s := n.String()
	if scale <= 0 {
		return s
	}
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	for len(s) <= scale {
		s = "0" + s
	}
	cut := len(s) - scale
	res := s[:cut] + "." + s[cut:]
	if neg {
		return "-" + res
	}
	return res
}

func bitWidthForMax(maxVal int) int {
	bw := 0
	for v := maxVal; v > 0; v >>= 1 {
		bw++
	}
	return bw
}

func decodeRLEHybrid(buf []byte, bitWidth, count int) ([]int, int, error) {
	out := make([]int, 0, count)
	if bitWidth == 0 {
		for i := 0; i < count; i++ {
			out = append(out, 0)
		}
		return out, 0, nil
	}
	pos := 0
	byteWidth := (bitWidth + 7) / 8
	mask := (uint64(1) << uint(bitWidth)) - 1
	for len(out) < count && pos < len(buf) {
		hdr, n := binary.Uvarint(buf[pos:])
		if n <= 0 {
			return nil, 0, errors.New("corrupt parquet RLE header")
		}
		pos += n
		if (hdr & 1) == 0 {
			runLen := int(hdr >> 1)
			if pos+byteWidth > len(buf) {
				return nil, 0, io.ErrUnexpectedEOF
			}
			var val uint64
			for b := 0; b < byteWidth; b++ {
				val |= uint64(buf[pos+b]) << uint(8*b)
			}
			pos += byteWidth
			for i := 0; i < runLen && len(out) < count; i++ {
				out = append(out, int(val))
			}
		} else {
			groups := int(hdr >> 1)
			totalBytes := groups * bitWidth
			if pos+totalBytes > len(buf) {
				return nil, 0, io.ErrUnexpectedEOF
			}
			chunk := buf[pos : pos+totalBytes]
			pos += totalBytes
			bitPos := 0
			numVals := groups * 8
			for i := 0; i < numVals && len(out) < count; i++ {
				var v uint64
				for bit := 0; bit < bitWidth; bit++ {
					bIdx := (bitPos + bit) / 8
					bOff := uint((bitPos + bit) % 8)
					if ((chunk[bIdx] >> bOff) & 1) == 1 {
						v |= 1 << uint(bit)
					}
				}
				bitPos += bitWidth
				out = append(out, int(v&mask))
			}
		}
	}
	if len(out) < count {
		return nil, 0, io.ErrUnexpectedEOF
	}
	return out, pos, nil
}

// ---------- Thrift Compact Protocol Decoder & Encoder ----------

const (
	tCompactStop   byte = 0
	tCompactTrue   byte = 1
	tCompactFalse  byte = 2
	tCompactByte   byte = 3
	tCompactI16    byte = 4
	tCompactI32    byte = 5
	tCompactI64    byte = 6
	tCompactDouble byte = 7
	tCompactBinary byte = 8
	tCompactList   byte = 9
	tCompactSet    byte = 10
	tCompactMap    byte = 11
	tCompactStruct byte = 12
)

type thriftCompactReader struct {
	b   []byte
	pos int
	err error
}

func (r *thriftCompactReader) readByte() byte {
	if r.err != nil {
		return 0
	}
	if r.pos >= len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := r.b[r.pos]
	r.pos++
	return v
}

func (r *thriftCompactReader) readUvarint() uint64 {
	if r.err != nil {
		return 0
	}
	u, n := binary.Uvarint(r.b[r.pos:])
	if n <= 0 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	r.pos += n
	return u
}

func (r *thriftCompactReader) readZigZag() int64 {
	u := r.readUvarint()
	return int64(u>>1) ^ -int64(u&1)
}

func (r *thriftCompactReader) readString() string {
	l := int(r.readUvarint())
	if r.err != nil || l < 0 || r.pos+l > len(r.b) {
		r.err = io.ErrUnexpectedEOF
		return ""
	}
	s := string(r.b[r.pos : r.pos+l])
	r.pos += l
	return s
}

func (r *thriftCompactReader) readFieldHeader(lastID int16) (fieldID int16, fieldType byte) {
	b := r.readByte()
	if r.err != nil || b == tCompactStop {
		return 0, tCompactStop
	}
	delta := int16((b >> 4) & 0x0f)
	fieldType = b & 0x0f
	if delta == 0 {
		fieldID = int16(r.readZigZag())
	} else {
		fieldID = lastID + delta
	}
	return fieldID, fieldType
}

func (r *thriftCompactReader) readListHeader() (count int, elemType byte) {
	b := r.readByte()
	if r.err != nil {
		return 0, 0
	}
	elemType = b & 0x0f
	hi := int((b >> 4) & 0x0f)
	if hi == 15 {
		count = int(r.readUvarint())
	} else {
		count = hi
	}
	return count, elemType
}

func (r *thriftCompactReader) skip(typ byte) {
	if r.err != nil {
		return
	}
	switch typ {
	case tCompactTrue, tCompactFalse:
	case tCompactByte:
		_ = r.readByte()
	case tCompactI16, tCompactI32, tCompactI64:
		_ = r.readZigZag()
	case tCompactDouble:
		if r.pos+8 > len(r.b) {
			r.err = io.ErrUnexpectedEOF
			return
		}
		r.pos += 8
	case tCompactBinary:
		_ = r.readString()
	case tCompactList, tCompactSet:
		cnt, et := r.readListHeader()
		for i := 0; i < cnt && r.err == nil; i++ {
			if et == tCompactTrue || et == tCompactFalse {
				_ = r.readByte()
			} else {
				r.skip(et)
			}
		}
	case tCompactMap:
		cnt := int(r.readUvarint())
		if cnt == 0 || r.err != nil {
			return
		}
		kv := r.readByte()
		kt, vt := (kv>>4)&0x0f, kv&0x0f
		for i := 0; i < cnt && r.err == nil; i++ {
			if kt == tCompactTrue || kt == tCompactFalse {
				_ = r.readByte()
			} else {
				r.skip(kt)
			}
			if vt == tCompactTrue || vt == tCompactFalse {
				_ = r.readByte()
			} else {
				r.skip(vt)
			}
		}
	case tCompactStruct:
		var last int16
		for r.err == nil {
			fid, ft := r.readFieldHeader(last)
			if ft == tCompactStop {
				break
			}
			last = fid
			r.skip(ft)
		}
	default:
		r.err = fmt.Errorf("unknown thrift compact type %d", typ)
	}
}

func decodeParquetFooter(b []byte) (*parquetFileMeta, error) {
	r := &thriftCompactReader{b: b}
	var fm parquetFileMeta
	var last int16
	for r.err == nil {
		fid, ft := r.readFieldHeader(last)
		if ft == tCompactStop {
			break
		}
		last = fid
		switch {
		case fid == 1 && ft == tCompactI32:
			fm.version = int32(r.readZigZag())
		case fid == 2 && ft == tCompactList:
			cnt, _ := r.readListHeader()
			fm.schema = make([]parquetSchemaElem, cnt)
			for i := 0; i < cnt && r.err == nil; i++ {
				fm.schema[i] = readSchemaElement(r)
			}
		case fid == 3 && ft == tCompactI64:
			fm.numRows = r.readZigZag()
		case fid == 4 && ft == tCompactList:
			cnt, _ := r.readListHeader()
			fm.rowGroups = make([]parquetRowGroup, cnt)
			for i := 0; i < cnt && r.err == nil; i++ {
				fm.rowGroups[i] = readRowGroup(r)
			}
		default:
			r.skip(ft)
		}
	}
	if r.err != nil {
		return nil, fmt.Errorf("parquet footer: %w", r.err)
	}
	return &fm, nil
}

func readSchemaElement(r *thriftCompactReader) parquetSchemaElem {
	var el parquetSchemaElem
	var last int16
	for r.err == nil {
		fid, ft := r.readFieldHeader(last)
		if ft == tCompactStop {
			break
		}
		last = fid
		switch {
		case fid == 1 && ft == tCompactI32:
			el.physType = int32(r.readZigZag())
			el.hasPhysType = true
		case fid == 2 && ft == tCompactI32:
			el.typeLength = int32(r.readZigZag())
		case fid == 3 && ft == tCompactI32:
			el.repetition = int32(r.readZigZag())
		case fid == 4 && ft == tCompactBinary:
			el.name = r.readString()
		case fid == 5 && ft == tCompactI32:
			el.numChildren = int32(r.readZigZag())
		case fid == 6 && ft == tCompactI32:
			el.convertedType = int32(r.readZigZag())
			el.hasConverted = true
		case fid == 7 && ft == tCompactI32:
			el.scale = int32(r.readZigZag())
		case fid == 8 && ft == tCompactI32:
			el.precision = int32(r.readZigZag())
		default:
			r.skip(ft)
		}
	}
	return el
}

func readRowGroup(r *thriftCompactReader) parquetRowGroup {
	var rg parquetRowGroup
	var last int16
	for r.err == nil {
		fid, ft := r.readFieldHeader(last)
		if ft == tCompactStop {
			break
		}
		last = fid
		switch {
		case fid == 1 && ft == tCompactList:
			cnt, _ := r.readListHeader()
			rg.columns = make([]parquetColMeta, cnt)
			for i := 0; i < cnt && r.err == nil; i++ {
				rg.columns[i] = readColumnChunk(r)
			}
		case fid == 3 && ft == tCompactI64:
			rg.numRows = r.readZigZag()
		default:
			r.skip(ft)
		}
	}
	return rg
}

func readColumnChunk(r *thriftCompactReader) parquetColMeta {
	var cm parquetColMeta
	var fileOff int64
	var last int16
	for r.err == nil {
		fid, ft := r.readFieldHeader(last)
		if ft == tCompactStop {
			break
		}
		last = fid
		switch {
		case fid == 2 && ft == tCompactI64:
			fileOff = r.readZigZag()
		case fid == 3 && ft == tCompactStruct:
			cm = readColumnMetaData(r)
		default:
			r.skip(ft)
		}
	}
	if cm.dataPageOffset == 0 && fileOff > 0 {
		cm.dataPageOffset = fileOff
	}
	return cm
}

func readColumnMetaData(r *thriftCompactReader) parquetColMeta {
	var cm parquetColMeta
	var last int16
	for r.err == nil {
		fid, ft := r.readFieldHeader(last)
		if ft == tCompactStop {
			break
		}
		last = fid
		switch {
		case fid == 1 && ft == tCompactI32:
			cm.physType = int32(r.readZigZag())
		case fid == 3 && ft == tCompactList:
			cnt, _ := r.readListHeader()
			cm.path = make([]string, cnt)
			for i := 0; i < cnt && r.err == nil; i++ {
				cm.path[i] = r.readString()
			}
		case fid == 4 && ft == tCompactI32:
			cm.codec = int32(r.readZigZag())
		case fid == 5 && ft == tCompactI64:
			cm.numValues = r.readZigZag()
		case fid == 9 && ft == tCompactI64:
			cm.dataPageOffset = r.readZigZag()
		case fid == 11 && ft == tCompactI64:
			cm.dictPageOffset = r.readZigZag()
			cm.hasDictOffset = true
		default:
			r.skip(ft)
		}
	}
	return cm
}

func decodeParquetPageHeader(b []byte) (parquetPageHeader, int, error) {
	r := &thriftCompactReader{b: b}
	ph := parquetPageHeader{isCompressed: true}
	var last int16
	for r.err == nil {
		fid, ft := r.readFieldHeader(last)
		if ft == tCompactStop {
			break
		}
		last = fid
		switch {
		case fid == 1 && ft == tCompactI32:
			ph.pageType = int32(r.readZigZag())
		case fid == 2 && ft == tCompactI32:
			ph.uncompressedSz = int32(r.readZigZag())
		case fid == 3 && ft == tCompactI32:
			ph.compressedSz = int32(r.readZigZag())
		case fid == 5 && ft == tCompactStruct: // DataPageHeader v1
			var sub int16
			for r.err == nil {
				sf, st := r.readFieldHeader(sub)
				if st == tCompactStop {
					break
				}
				sub = sf
				switch {
				case sf == 1 && st == tCompactI32:
					ph.numValues = int32(r.readZigZag())
				case sf == 2 && st == tCompactI32:
					ph.encoding = int32(r.readZigZag())
				default:
					r.skip(st)
				}
			}
		case fid == 7 && ft == tCompactStruct: // DictionaryPageHeader
			var sub int16
			for r.err == nil {
				sf, st := r.readFieldHeader(sub)
				if st == tCompactStop {
					break
				}
				sub = sf
				switch {
				case sf == 1 && st == tCompactI32:
					ph.numValues = int32(r.readZigZag())
				case sf == 2 && st == tCompactI32:
					ph.encoding = int32(r.readZigZag())
				default:
					r.skip(st)
				}
			}
		case fid == 8 && ft == tCompactStruct: // DataPageHeaderV2
			var sub int16
			for r.err == nil {
				sf, st := r.readFieldHeader(sub)
				if st == tCompactStop {
					break
				}
				sub = sf
				switch {
				case sf == 1 && st == tCompactI32:
					ph.numValues = int32(r.readZigZag())
				case sf == 4 && st == tCompactI32:
					ph.encoding = int32(r.readZigZag())
				case sf == 5 && st == tCompactI32:
					ph.defByteLen = int32(r.readZigZag())
				case sf == 6 && st == tCompactI32:
					ph.repByteLen = int32(r.readZigZag())
				case sf == 7 && (st == tCompactTrue || st == tCompactFalse):
					ph.isCompressed = st == tCompactTrue
				default:
					r.skip(st)
				}
			}
		default:
			r.skip(ft)
		}
	}
	if r.err != nil {
		return parquetPageHeader{}, 0, fmt.Errorf("parquet page header: %w", r.err)
	}
	return ph, r.pos, nil
}

// ---------- Pure-Go Parquet Writer (for binary round-trip tests & local fixtures) ----------

// ParquetColumnDef defines one column for WriteParquetBytes.
type ParquetColumnDef struct {
	Name        string
	PhysType    int32 // ParquetByteArray, ParquetInt64, ParquetInt32, ParquetDouble, ParquetBoolean
	Optional    bool
	TimestampMs bool
}

// WriteParquetBytes serializes rows into a standard Apache Parquet v1 ("PAR1") binary file.
func WriteParquetBytes(cols []ParquetColumnDef, rows []map[string]any, codec int32) ([]byte, error) {
	var file bytes.Buffer
	file.WriteString("PAR1")

	type writtenChunk struct {
		col            ParquetColumnDef
		dataPageOffset int64
		uncompSz       int64
		compSz         int64
	}
	chunks := make([]writtenChunk, 0, len(cols))

	for _, col := range cols {
		var pagePayload bytes.Buffer
		if col.Optional {
			var rleBuf bytes.Buffer
			// Bit-pack or RLE 1-bit definition levels (1 = present, 0 = null)
			groups := (len(rows) + 7) / 8
			var hdr [10]byte
			hn := binary.PutUvarint(hdr[:], uint64((groups<<1)|1))
			rleBuf.Write(hdr[:hn])
			packed := make([]byte, groups)
			for i, r := range rows {
				if r[col.Name] != nil {
					packed[i/8] |= 1 << uint(i%8)
				}
			}
			rleBuf.Write(packed)
			_ = binary.Write(&pagePayload, binary.LittleEndian, uint32(rleBuf.Len()))
			pagePayload.Write(rleBuf.Bytes())
		}

		// Encode PLAIN non-null values
		var boolBits []bool
		for _, r := range rows {
			v := r[col.Name]
			if v == nil {
				if !col.Optional {
					return nil, fmt.Errorf("parquet column %q is REQUIRED but row has nil", col.Name)
				}
				continue
			}
			switch col.PhysType {
			case ParquetBoolean:
				boolBits = append(boolBits, v.(bool))
			case ParquetInt32:
				n, err := toInt(v)
				if err != nil {
					return nil, err
				}
				_ = binary.Write(&pagePayload, binary.LittleEndian, int32(n))
			case ParquetInt64:
				var n int64
				if t, ok := v.(time.Time); ok {
					n = t.UTC().UnixMilli()
				} else {
					var err error
					n, err = toInt(v)
					if err != nil {
						return nil, err
					}
				}
				_ = binary.Write(&pagePayload, binary.LittleEndian, n)
			case ParquetDouble:
				f, err := toFloat(v)
				if err != nil {
					return nil, err
				}
				_ = binary.Write(&pagePayload, binary.LittleEndian, math.Float64bits(f))
			case ParquetByteArray:
				s := fmt.Sprint(v)
				_ = binary.Write(&pagePayload, binary.LittleEndian, uint32(len(s)))
				pagePayload.WriteString(s)
			default:
				return nil, fmt.Errorf("unsupported write physical type %d", col.PhysType)
			}
		}
		if col.PhysType == ParquetBoolean && len(boolBits) > 0 {
			bBytes := make([]byte, (len(boolBits)+7)/8)
			for i, b := range boolBits {
				if b {
					bBytes[i/8] |= 1 << uint(i%8)
				}
			}
			pagePayload.Write(bBytes)
		}

		uncomp := pagePayload.Bytes()
		var comp []byte
		switch codec {
		case ParquetUncompressed:
			comp = uncomp
		case ParquetSnappy:
			comp = snappyEncodeLiteral(uncomp)
		case ParquetGzip:
			var gb bytes.Buffer
			gw := gzip.NewWriter(&gb)
			_, _ = gw.Write(uncomp)
			_ = gw.Close()
			comp = gb.Bytes()
		default:
			return nil, fmt.Errorf("unsupported parquet codec %d", codec)
		}

		dataOff := int64(file.Len())
		var ph thriftCompactWriter
		ph.writeI32(1, parquetPageData)
		ph.writeI32(2, int32(len(uncomp)))
		ph.writeI32(3, int32(len(comp)))
		ph.beginStruct(5) // DataPageHeader
		ph.writeI32(1, int32(len(rows)))
		ph.writeI32(2, parquetEncPlain)
		ph.writeI32(3, parquetEncRLE)
		ph.writeI32(4, parquetEncRLE)
		ph.endStruct()
		ph.endStruct()

		phBytes := ph.buf.Bytes()
		file.Write(phBytes)
		file.Write(comp)
		chunks = append(chunks, writtenChunk{
			col:            col,
			dataPageOffset: dataOff,
			uncompSz:       int64(len(phBytes) + len(uncomp)),
			compSz:         int64(len(phBytes) + len(comp)),
		})
	}

	// Write FileMetaData footer in Thrift Compact Protocol
	var fw thriftCompactWriter
	fw.writeI32(1, 1) // version = 1
	fw.writeListHeader(2, len(cols)+1, tCompactStruct)
	// Root schema element
	fw.pushStruct()
	fw.writeString(4, "schema")
	fw.writeI32(5, int32(len(cols)))
	fw.endStruct()
	for _, col := range cols {
		fw.pushStruct()
		fw.writeI32(1, col.PhysType)
		rep := parquetRepRequired
		if col.Optional {
			rep = parquetRepOptional
		}
		fw.writeI32(3, rep)
		fw.writeString(4, col.Name)
		if col.PhysType == ParquetByteArray {
			fw.writeI32(6, parquetConvUTF8)
		} else if col.TimestampMs {
			fw.writeI32(6, parquetConvTimestampMillis)
		}
		fw.endStruct()
	}

	fw.writeI64(3, int64(len(rows)))
	fw.writeListHeader(4, 1, tCompactStruct) // 1 RowGroup
	fw.pushStruct()
	fw.writeListHeader(1, len(chunks), tCompactStruct)
	var totalBytes int64
	for _, ch := range chunks {
		totalBytes += ch.uncompSz
		fw.pushStruct() // ColumnChunk
		fw.writeI64(2, ch.dataPageOffset)
		fw.beginStruct(3) // ColumnMetaData
		fw.writeI32(1, ch.col.PhysType)
		fw.writeListHeader(2, 2, tCompactI32)
		fw.writeRawZigZag(int64(parquetEncPlain))
		fw.writeRawZigZag(int64(parquetEncRLE))
		fw.writeListHeader(3, 1, tCompactBinary)
		fw.writeRawString(ch.col.Name)
		fw.writeI32(4, codec)
		fw.writeI64(5, int64(len(rows)))
		fw.writeI64(6, ch.uncompSz)
		fw.writeI64(7, ch.compSz)
		fw.writeI64(9, ch.dataPageOffset)
		fw.endStruct() // end ColumnMetaData
		fw.endStruct() // end ColumnChunk
	}
	fw.writeI64(2, totalBytes)
	fw.writeI64(3, int64(len(rows)))
	fw.endStruct() // end RowGroup
	fw.endStruct() // end FileMetaData

	footer := fw.buf.Bytes()
	file.Write(footer)
	_ = binary.Write(&file, binary.LittleEndian, uint32(len(footer)))
	file.WriteString("PAR1")
	return file.Bytes(), nil
}

type thriftCompactWriter struct {
	buf   bytes.Buffer
	stack []int16
	last  int16
}

func (w *thriftCompactWriter) writeFieldHeader(id int16, typ byte) {
	delta := id - w.last
	if delta > 0 && delta <= 15 {
		w.buf.WriteByte(byte(delta<<4) | typ)
	} else {
		w.buf.WriteByte(typ)
		w.writeRawZigZag(int64(id))
	}
	w.last = id
}

func (w *thriftCompactWriter) pushStruct() {
	w.stack = append(w.stack, w.last)
	w.last = 0
}

func (w *thriftCompactWriter) beginStruct(id int16) {
	w.writeFieldHeader(id, tCompactStruct)
	w.pushStruct()
}

func (w *thriftCompactWriter) endStruct() {
	w.buf.WriteByte(tCompactStop)
	if len(w.stack) > 0 {
		w.last = w.stack[len(w.stack)-1]
		w.stack = w.stack[:len(w.stack)-1]
	}
}

func (w *thriftCompactWriter) writeRawZigZag(v int64) {
	writeZigZagVarint(&w.buf, v)
}

func (w *thriftCompactWriter) writeRawUvarint(v uint64) {
	var tmp [10]byte
	n := binary.PutUvarint(tmp[:], v)
	w.buf.Write(tmp[:n])
}

func (w *thriftCompactWriter) writeRawString(s string) {
	w.writeRawUvarint(uint64(len(s)))
	w.buf.WriteString(s)
}

func (w *thriftCompactWriter) writeI32(id int16, v int32) {
	w.writeFieldHeader(id, tCompactI32)
	w.writeRawZigZag(int64(v))
}

func (w *thriftCompactWriter) writeI64(id int16, v int64) {
	w.writeFieldHeader(id, tCompactI64)
	w.writeRawZigZag(v)
}

func (w *thriftCompactWriter) writeString(id int16, s string) {
	w.writeFieldHeader(id, tCompactBinary)
	w.writeRawString(s)
}

func (w *thriftCompactWriter) writeListHeader(id int16, count int, elemType byte) {
	w.writeFieldHeader(id, tCompactList)
	if count < 15 {
		w.buf.WriteByte(byte(count<<4) | elemType)
	} else {
		w.buf.WriteByte(0xf0 | elemType)
		w.writeRawUvarint(uint64(count))
	}
}
