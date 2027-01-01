package indexer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ParquetObjectReader abstracts S3 or local filesystem listing and fetching of .parquet files.
type ParquetObjectReader interface {
	ListObjects(ctx context.Context, prefix string) ([]string, error)
	GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error)
}

// ParquetRangeReader is an optional zero-row metadata capability implemented by *attachment.S3Client,
// *attachment.MemBlobStorage, and LocalParquetDir so Schema Drift inspection only fetches the trailing
// Parquet Footer FileMetaData bytes via HTTP Range GET without scanning row groups.
type ParquetRangeReader interface {
	HeadObject(ctx context.Context, key string) (size int64, exists bool, err error)
	GetObjectRange(ctx context.Context, key string, start, end int64) ([]byte, error)
}

// ParquetVersionReader is what incremental_files needs of a storage: to tell from the listing alone which files have
// changed. *attachment.S3Client and LocalParquetDir implement it.
type ParquetVersionReader interface {
	ListObjectInfo(ctx context.Context, prefix string) ([]attachment.ObjectInfo, error)
}

// LocalParquetDir implements ParquetObjectReader over a local directory for CLI / tests.
type LocalParquetDir struct {
	Root string
}

func (d LocalParquetDir) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	infos, err := d.ListObjectInfo(ctx, prefix)
	keys := make([]string, len(infos))
	for i, info := range infos {
		keys[i] = info.Key
	}
	return keys, err
}

func (d LocalParquetDir) ListObjectInfo(_ context.Context, prefix string) ([]attachment.ObjectInfo, error) {
	var out []attachment.ObjectInfo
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
			out = append(out, attachment.ObjectInfo{Key: rel, Size: info.Size(), Version: info.ModTime().UTC().Format(time.RFC3339Nano)})
		}
		return nil
	})
	slices.SortFunc(out, func(a, b attachment.ObjectInfo) int { return strings.Compare(a.Key, b.Key) })
	return out, err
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

func (d LocalParquetDir) HeadObject(_ context.Context, key string) (int64, bool, error) {
	p := filepath.Join(d.Root, filepath.FromSlash(key))
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return info.Size(), true, nil
}

func (d LocalParquetDir) GetObjectRange(_ context.Context, key string, start, end int64) ([]byte, error) {
	if start < 0 || end < start {
		return nil, fmt.Errorf("invalid parquet byte range [%d, %d]", start, end)
	}
	p := filepath.Join(d.Root, filepath.FromSlash(key))
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	buf := make([]byte, end-start+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

// ParquetSource reads Apache Parquet datasets from S3 (or S3-compatible MinIO/RustFS/R2) into
// Ontology object and link tables using parquet-go. Datasource.Table maps to "<BasePrefix>/<tablePath>"
// (either a directory prefix of part-*.parquet files or a single <table>.parquet object).
type ParquetSource struct {
	Storage      ParquetObjectReader // *attachment.S3Client satisfies this directly
	BasePrefix   string
	MaxFileBytes int64
}

// NewS3ParquetSource constructs a ParquetSource backed by an AWS SDK v2 S3Client.
func NewS3ParquetSource(s3 *attachment.S3Client, prefix string) *ParquetSource {
	return &ParquetSource{Storage: s3, BasePrefix: strings.Trim(prefix, "/")}
}

func (s *ParquetSource) maxBytes() int64 {
	if s.MaxFileBytes > 0 {
		return s.MaxFileBytes
	}
	return 256 << 20 // 256 MiB per parquet part file
}

// tablePrefix is what the keys of the files of a table start with.
func (s *ParquetSource) tablePrefix(table string) string {
	tbl := strings.TrimPrefix(strings.TrimSpace(table), "public.")
	tbl = strings.Trim(tbl, "/")
	switch {
	case s.BasePrefix == "":
		return tbl
	case tbl == "":
		return s.BasePrefix
	}
	return s.BasePrefix + "/" + tbl
}

// isTableFile reports whether key is one of the Parquet files of the table with prefix.
func isTableFile(key, prefix string) bool {
	return strings.HasSuffix(strings.ToLower(key), ".parquet") &&
		(key == prefix || key == prefix+".parquet" || strings.HasPrefix(key, strings.TrimRight(prefix, "/")+"/"))
}

func (s *ParquetSource) resolveKeys(ctx context.Context, table string) ([]string, error) {
	if s.Storage == nil {
		return nil, errors.New("parquet source has no storage reader configured")
	}
	prefix := s.tablePrefix(table)
	all, err := s.Storage.ListObjects(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, k := range all {
		if isTableFile(k, prefix) {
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
		rows, err := s.loadFileRecords(ctx, key, wantCols)
		if err != nil {
			return nil, err
		}
		all = append(all, rows...)
	}
	return all, nil
}

func (s *ParquetSource) loadFileRecords(ctx context.Context, key string, wantCols []string) ([]map[string]any, error) {
	data, err := s.Storage.GetObject(ctx, key, s.maxBytes())
	if err != nil {
		return nil, fmt.Errorf("read parquet object %q: %w", key, err)
	}
	rows, err := ReadParquetBytes(data, wantCols)
	if err != nil {
		return nil, fmt.Errorf("decode parquet object %q: %w", key, err)
	}
	return rows, nil
}

func (s *ParquetSource) loadPlanRows(ctx context.Context, p *sourcePlan) ([]objstore.SourceRow, error) {
	recs, err := s.loadTableRecords(ctx, p.table, p.fileColumns())
	if err != nil {
		return nil, err
	}
	return parquetPlanRows(p, recs)
}

// parquetPlanRows returns one row for each object: that with the latest timestamp, or else the last one.
func parquetPlanRows(p *sourcePlan, recs []map[string]any) ([]objstore.SourceRow, error) {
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

func (s *ParquetSource) openFiles(ctx context.Context, p *sourcePlan) (*fileSet, error) {
	storage, ok := s.Storage.(ParquetVersionReader)
	if !ok {
		return nil, fmt.Errorf("the parquet storage %T cannot tell which files have changed", s.Storage)
	}
	prefix := s.tablePrefix(p.table)
	objects, err := storage.ListObjectInfo(ctx, prefix)
	if err != nil {
		return nil, err
	}
	set := &fileSet{
		close: func() {},
		stream: func(ctx context.Context, f *sourceFile, batchSize int, onBatch func([]objstore.SourceRow) error) error {
			data, err := s.Storage.GetObject(ctx, f.key, s.maxBytes())
			if err != nil {
				return fmt.Errorf("read parquet object %q: %w", f.key, err)
			}
			return StreamParquetBytes(data, p.fileColumns(), batchSize, func(recs []map[string]any) error {
				rows, err := parquetPlanRows(p, recs)
				if err != nil {
					return err
				}
				return onBatch(rows)
			})
		},
		load: func(ctx context.Context, f sourceFile) ([]objstore.SourceRow, error) {
			recs, err := s.loadFileRecords(ctx, f.key, p.fileColumns())
			if err != nil {
				return nil, err
			}
			return parquetPlanRows(p, recs)
		},
	}
	for _, obj := range objects {
		if isTableFile(obj.Key, prefix) {
			set.files = append(set.files, sourceFile{key: obj.Key, size: obj.Size, fingerprint: fileFingerprint(p, obj.Size, obj.Version)})
		}
	}
	return set, nil
}

func (s *ParquetSource) rowsAreDated(p *sourcePlan) bool { return p.tsCol != "" }

// ReadLinks reads every Parquet row of a join table that names both ends of a link.
func (s *ParquetSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	want := []string{p.FromColumn, p.ToColumn}
	for _, c := range p.columns {
		want = append(want, c.col)
	}
	recs, err := s.loadTableRecords(ctx, p.Table, want)
	if err != nil {
		return nil, err
	}
	// Files written before a column was added lack it, but a column no file has is a mistake in the mapping.
	for _, col := range want {
		if len(recs) > 0 && !slices.ContainsFunc(recs, func(r map[string]any) bool { _, ok := r[col]; return ok }) {
			return nil, fmt.Errorf("read %s: no parquet file has a column %q", p.Table, col)
		}
	}
	var out []objstore.LinkRow
	for _, rec := range recs {
		f, t := rec[p.FromColumn], rec[p.ToColumn]
		if f == nil || t == nil {
			continue
		}
		vals := make([]any, len(p.columns))
		for i, c := range p.columns {
			vals[i] = rec[c.col]
		}
		r, err := p.row(fmt.Sprint(f), fmt.Sprint(t), vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// StreamParquetBytes streams an Apache Parquet file in bounded chunks of batchSize row maps
// without holding the entire decoded row slice in memory.
func StreamParquetBytes(data []byte, wantCols []string, batchSize int, onBatch func([]map[string]any) error) error {
	if batchSize <= 0 {
		batchSize = 5000
	}
	f, err := parquet.OpenFile(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Errorf("open parquet: %w", err)
	}
	var want map[string]bool
	if len(wantCols) > 0 {
		want = make(map[string]bool, len(wantCols))
		for _, c := range wantCols {
			want[c] = true
		}
	}
	reader := parquet.NewReader(f)
	defer reader.Close()

	buf := make([]map[string]any, 0, min(batchSize, int(f.NumRows())))
	for {
		row := map[string]any{}
		err := reader.Read(&row)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read parquet row: %w", err)
		}
		if want != nil {
			projected := make(map[string]any, len(want))
			for k, v := range row {
				if want[k] {
					projected[k] = v
				}
			}
			row = projected
		}
		buf = append(buf, row)
		if len(buf) >= batchSize {
			if err := onBatch(buf); err != nil {
				return err
			}
			buf = buf[:0]
		}
	}
	if len(buf) > 0 {
		return onBatch(buf)
	}
	return nil
}

// ReadParquetBytes decodes an Apache Parquet file into row maps using parquet-go, optionally projecting
// only columns in wantCols (when non-empty).
func ReadParquetBytes(data []byte, wantCols []string) ([]map[string]any, error) {
	var out []map[string]any
	err := StreamParquetBytes(data, wantCols, 5000, func(batch []map[string]any) error {
		out = append(out, batch...)
		return nil
	})
	return out, err
}
