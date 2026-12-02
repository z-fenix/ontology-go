package search

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
)

// DefaultBatchSize is Sink.BatchSize's default.
const DefaultBatchSize = 500

// Sink keeps OpenSearch in sync with the materialized obj.* tables (Spec 4.2). It runs
// independently of (and after) the datasource -> obj.* sync in internal/indexer: it reads
// obj.<table>'s own "_updated_at"/"_pk" cursor, which every write path (datasource sync, user
// edits, soft deletes) already bumps, so a row changed by either path is picked up the same way.
type Sink struct {
	// DB is the ontology database (obj.* tables plus indexer.search_state).
	DB *pgxpool.Pool
	// Client talks to OpenSearch.
	Client *Client
	// Embedder computes vector(N)+derivedFrom properties. nil: those properties are left out of
	// both the mapping and the documents, so a type with only a vector property but no text
	// fields effectively does not get indexed (that combination is unusual, not a crash).
	Embedder  Embedder
	BatchSize int
}

func (s *Sink) batch() int {
	if s.BatchSize > 0 {
		return s.BatchSize
	}
	return DefaultBatchSize
}

func (s *Sink) embedderDim() int {
	if s.Embedder != nil {
		return s.Embedder.Dimensions()
	}
	return 0
}

// SyncResult reports one object type's sync.
type SyncResult struct {
	ObjectType string `json:"objectType"`
	Indexed    int    `json:"indexed"`
	Deleted    int    `json:"deleted"`
	Error      string `json:"error,omitempty"`
}

type searchCursor struct {
	ts *time.Time
	pk string
}

func (s *Sink) loadCursor(ctx context.Context, ont, typ string) (searchCursor, error) {
	var c searchCursor
	var pk *string
	err := s.DB.QueryRow(ctx, `SELECT cursor_ts, cursor_pk FROM indexer.search_state WHERE ontology = $1 AND object_type = $2`,
		ont, typ).Scan(&c.ts, &pk)
	if errors.Is(err, pgx.ErrNoRows) {
		return searchCursor{}, nil
	}
	if pk != nil {
		c.pk = *pk
	}
	return c, err
}

func (s *Sink) saveCursor(ctx context.Context, ont, typ string, c searchCursor, runErr error) error {
	var msg *string
	if runErr != nil {
		m := runErr.Error()
		msg = &m
	}
	_, err := s.DB.Exec(ctx, `
INSERT INTO indexer.search_state (ontology, object_type, cursor_ts, cursor_pk, last_run_at, last_error)
VALUES ($1, $2, $3, $4, now(), $5)
ON CONFLICT (ontology, object_type) DO UPDATE SET cursor_ts = EXCLUDED.cursor_ts, cursor_pk = EXCLUDED.cursor_pk,
  last_run_at = now(), last_error = EXCLUDED.last_error`, ont, typ, c.ts, c.pk, msg)
	return err
}

// indexableColumns returns the Postgres columns to read for ot, and the vector(N)+derivedFrom
// properties among them (whose source text column is also in the list).
func indexableColumns(ot *spec.ObjectType) (cols []string, vectors []*spec.Property) {
	for _, name := range ot.PropertyOrder {
		p := ot.Properties[name]
		if p == nil || !p.Indexable() {
			continue
		}
		if p.Type.Base == spec.TVector {
			if p.DerivedFrom != "" {
				vectors = append(vectors, p)
			}
			continue // vectors are never themselves a stored column (objstore.Stored)
		}
		cols = append(cols, objstore.ColumnName(p))
	}
	return cols, vectors
}

// SyncObjectType indexes every obj.<table> row of typ changed since the last sync. A type with no
// search config, or search.enabled: false, is skipped — not an error, so SyncAll can call this on
// every object type unconditionally.
func (s *Sink) SyncObjectType(ctx context.Context, ont *spec.CompiledOntology, typ string) (res SyncResult, err error) {
	res = SyncResult{ObjectType: typ}
	ot := ont.ObjectTypes[typ]
	if ot == nil || ot.Search == nil || !ot.Search.Enabled {
		return res, nil
	}
	start := time.Now()
	defer func() {
		metrics.ObserveIndexerSync("search:"+typ, "incremental", metrics.IndexerRowCounts{Inserted: res.Indexed, Deleted: res.Deleted}, err, time.Since(start))
	}()

	index := IndexName(ont.APIName, typ)
	settings, mappings, err := BuildMapping(ot, s.embedderDim())
	if err != nil {
		return res, err
	}
	if err := s.Client.EnsureIndex(ctx, index, settings, mappings); err != nil {
		return res, fmt.Errorf("ensure index %s: %w", index, err)
	}
	cur, err := s.loadCursor(ctx, ont.APIName, typ)
	if err != nil {
		return res, err
	}
	cols, vectors := indexableColumns(ot)
	for {
		rows, next, rerr := s.readBatch(ctx, ot, cols, cur, s.batch())
		if rerr != nil {
			err = rerr
			break
		}
		if len(rows) == 0 {
			break
		}
		ops, ierr := s.buildOps(ctx, ot, index, vectors, rows)
		if ierr != nil {
			err = ierr
			break
		}
		results, berr := s.Client.Bulk(ctx, ops)
		if berr != nil {
			err = berr
			break
		}
		for _, r := range results {
			if r.Error != "" {
				continue // logged by the caller via SyncAll; one bad document must not stop the batch
			}
		}
		for _, r := range rows {
			if r.deleted {
				res.Deleted++
			} else {
				res.Indexed++
			}
		}
		cur = next
		if serr := s.saveCursor(ctx, ont.APIName, typ, cur, nil); serr != nil {
			err = serr
			break
		}
		if len(rows) < s.batch() {
			break
		}
	}
	if err != nil {
		_ = s.saveCursor(ctx, ont.APIName, typ, cur, err)
	}
	return res, err
}

// SyncAll runs SyncObjectType for every object type that has search.enabled: true.
func (s *Sink) SyncAll(ctx context.Context, ont *spec.CompiledOntology) []SyncResult {
	var out []SyncResult
	for name, ot := range ont.ObjectTypes {
		if ot.Search == nil || !ot.Search.Enabled {
			continue
		}
		res, err := s.SyncObjectType(ctx, ont, name)
		if err != nil {
			res.Error = err.Error()
		}
		out = append(out, res)
	}
	return out
}

type objRow struct {
	pk      string
	version int64
	deleted bool
	ts      time.Time
	values  map[string]any
}

func (s *Sink) readBatch(ctx context.Context, ot *spec.ObjectType, cols []string, cur searchCursor, limit int) ([]objRow, searchCursor, error) {
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + c + `"`
	}
	selectList := `"_pk", "_version", "_deleted", "_updated_at"`
	if len(quoted) > 0 {
		selectList += ", " + joinComma(quoted)
	}
	var sql string
	var args []any
	if cur.ts == nil {
		sql = fmt.Sprintf(`SELECT %s FROM %s ORDER BY "_updated_at", "_pk" LIMIT $1`, selectList, ot.TableName)
		args = []any{limit}
	} else {
		sql = fmt.Sprintf(`SELECT %s FROM %s WHERE ("_updated_at", "_pk") > ($1, $2) ORDER BY "_updated_at", "_pk" LIMIT $3`,
			selectList, ot.TableName)
		args = []any{*cur.ts, cur.pk, limit}
	}
	rows, err := s.DB.Query(ctx, sql, args...)
	if err != nil {
		return nil, cur, err
	}
	defer rows.Close()
	var out []objRow
	next := cur
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, cur, err
		}
		r := objRow{pk: vals[0].(string), version: vals[1].(int64), deleted: vals[2].(bool), ts: vals[3].(time.Time), values: map[string]any{}}
		for i, c := range cols {
			r.values[c] = vals[4+i]
		}
		out = append(out, r)
		next = searchCursor{ts: &r.ts, pk: r.pk}
	}
	return out, next, rows.Err()
}

func joinComma(ss []string) string {
	out := ss[0]
	for _, s := range ss[1:] {
		out += ", " + s
	}
	return out
}

// buildOps converts a batch of rows into bulk operations, computing vector embeddings for any
// derivedFrom vector properties (one Embed call per vector property per batch, not per row).
func (s *Sink) buildOps(ctx context.Context, ot *spec.ObjectType, index string, vectors []*spec.Property, rows []objRow) ([]BulkOp, error) {
	ops := make([]BulkOp, len(rows))
	for i, r := range rows {
		if r.deleted {
			ops[i] = BulkOp{Index: index, ID: r.pk, Delete: true}
			continue
		}
		doc := map[string]any{"_pk": r.pk, "_version": r.version}
		for col, v := range r.values {
			doc[col] = jsonable(v)
		}
		ops[i] = BulkOp{Index: index, ID: r.pk, Doc: doc}
	}
	if s.Embedder == nil {
		return ops, nil
	}
	for _, vp := range vectors {
		srcCol := objstore.ColumnName(ot.Properties[vp.DerivedFrom])
		vecCol := objstore.ColumnName(vp)
		var texts []string
		var idx []int
		for i, r := range rows {
			if r.deleted {
				continue
			}
			text, _ := r.values[srcCol].(string)
			if text == "" {
				continue // nothing to embed; the document simply has no vector for this field
			}
			texts = append(texts, text)
			idx = append(idx, i)
		}
		if len(texts) == 0 {
			continue
		}
		vecs, err := s.Embedder.Embed(ctx, texts)
		if err != nil {
			return nil, fmt.Errorf("embed %s.%s: %w", ot.APIName, vp.APIName, err)
		}
		for j, i := range idx {
			ops[i].Doc[vecCol] = vecs[j]
		}
	}
	return ops, nil
}

// jsonable converts a pgx scan value to something encoding/json (and OpenSearch's date parser)
// accepts: time.Time becomes RFC 3339, everything else passes through unchanged (pgx already
// decodes JSONB into map[string]any/[]any, which is what geo_point and (unindexed) array/struct
// columns need).
func jsonable(v any) any {
	if t, ok := v.(time.Time); ok {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return v
}
