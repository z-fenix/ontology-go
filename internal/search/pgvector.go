package search

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"

	"github.com/acme/ontology/internal/tenant"
)

const DefaultPgVectorDim = 1024

// IndexModeText is the index of searches without embeddings. The other modes are those of the embedder.
const IndexModeText = "text"

// defaultIndexProperty names the one entry an object has per mode, made from all its searchable text.
const defaultIndexProperty = "_default"

// PgVectorIndex names one built-in index: the objects of a type in the tenant of the context, embedded in one way.
type PgVectorIndex struct {
	Ontology   string
	ObjectType string
	Mode       string // embedding mode, or IndexModeText
}

// PgVectorDoc is one object prepared for indexing.
type PgVectorDoc struct {
	PK         string
	SourceText string
	Vector     []float32 // nil in the text index, or when the text could not be embedded
}

// IndexedDoc tells what an index holds for an object.
type IndexedDoc struct {
	TextHash  string // TextHash of the text
	HasVector bool
}

// TextHash identifies a source text.
func TextHash(text string) string {
	sum := md5.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

// KeyFilter is a statement that selects the primary keys of the objects a search may return, as column pk. It is
// part of the search statement, so that a page is only short when there are no more matches.
type KeyFilter struct {
	SQL  string
	Args []any
}

// PgVectorSink stores and searches object embeddings directly in PostgreSQL obj_vector.object_embedding
// (vector(1024) + HNSW + tsvector) with strict multi-tenant PG 19 RLS — zero external OpenSearch required.
type PgVectorSink struct {
	DB  *pgxpool.Pool
	Dim int
}

// NewPgVectorSink builds a PgVectorSink backed by pool.
func NewPgVectorSink(pool *pgxpool.Pool, dim int) *PgVectorSink {
	if dim <= 0 {
		dim = DefaultPgVectorDim
	}
	return &PgVectorSink{DB: pool, Dim: dim}
}

func (p *PgVectorSink) fitDim(v []float32) []float32 {
	dim := p.Dim
	if dim <= 0 {
		dim = DefaultPgVectorDim
	}
	if len(v) == dim {
		return v
	}
	out := make([]float32, dim)
	copy(out, v)
	return out
}

// Upsert writes entries of an index under the default property name (_default).
func (p *PgVectorSink) Upsert(ctx context.Context, ix PgVectorIndex, docs []PgVectorDoc) error {
	return p.UpsertForProperty(ctx, ix, defaultIndexProperty, docs)
}

// UpsertForProperty writes entries of an index for a specific property name (or _default).
func (p *PgVectorSink) UpsertForProperty(ctx context.Context, ix PgVectorIndex, propName string, docs []PgVectorDoc) error {
	if len(docs) == 0 {
		return nil
	}
	propName = strings.TrimSpace(propName)
	if propName == "" {
		propName = defaultIndexProperty
	}
	return tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		batch := &pgx.Batch{}
		for _, d := range docs {
			var vec any
			if len(d.Vector) > 0 {
				vec = pgvector.NewVector(p.fitDim(d.Vector))
			}
			batch.Queue(`
INSERT INTO obj_vector.object_embedding
  (org_id, ontology, object_type, embedding_mode, pk, property_name, source_text, embedding, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (org_id, ontology, object_type, embedding_mode, pk, property_name) DO UPDATE SET
  source_text = EXCLUDED.source_text, embedding = EXCLUDED.embedding, updated_at = now()`,
				tenant.OrgFrom(ctx), ix.Ontology, ix.ObjectType, ix.Mode, d.PK, propName, d.SourceText, vec)
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

// Delete removes entries of an index.
func (p *PgVectorSink) Delete(ctx context.Context, ix PgVectorIndex, pks []string) error {
	if len(pks) == 0 {
		return nil
	}
	return tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
DELETE FROM obj_vector.object_embedding
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND embedding_mode = $4 AND pk = ANY($5)`,
			tenant.OrgFrom(ctx), ix.Ontology, ix.ObjectType, ix.Mode, pks)
		return err
	})
}

// Indexed returns what an index holds for the given objects.
func (p *PgVectorSink) Indexed(ctx context.Context, ix PgVectorIndex, pks []string) (map[string]IndexedDoc, error) {
	out := map[string]IndexedDoc{}
	err := tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT pk, md5(source_text), embedding IS NOT NULL FROM obj_vector.object_embedding
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND embedding_mode = $4 AND pk = ANY($5)`,
			tenant.OrgFrom(ctx), ix.Ontology, ix.ObjectType, ix.Mode, pks)
		if err != nil {
			return err
		}
		var pk string
		var d IndexedDoc
		_, err = pgx.ForEachRow(rows, []any{&pk, &d.TextHash, &d.HasVector}, func() error {
			out[pk] = d
			return nil
		})
		return err
	})
	return out, err
}

// IndexedExcept returns up to limit indexed objects that keys does not select.
func (p *PgVectorSink) IndexedExcept(ctx context.Context, ix PgVectorIndex, keys KeyFilter, limit int) (pks []string, err error) {
	s := &statement{args: append([]any(nil), keys.Args...)}
	sql := `SELECT e.pk ` + p.from(ctx, s, ix) + ` AND NOT ` + keys.selects() + ` LIMIT ` + s.arg(limit)
	err = p.search(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, s.args...)
		if err != nil {
			return err
		}
		pks, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return pks, err
}

// Lock waits until no other process has the lock of the index, and returns the function that gives it up.
func (p *PgVectorSink) Lock(ctx context.Context, ix PgVectorIndex) (unlock func(), err error) {
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	key := strings.Join([]string{"search-index", tenant.OrgFrom(ctx), ix.Ontology, ix.ObjectType, ix.Mode}, "/")
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }, nil
}

// SettledChange returns a position in the change log before which nothing is missing. Changes are numbered before
// they are committed, so the numbers of the last minute may still have gaps that get filled.
func (p *PgVectorSink) SettledChange(ctx context.Context, ontology string) (id int64, err error) {
	err = tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT COALESCE((SELECT id FROM edits.outbox
                 WHERE org_id = $1 AND ontology = $2 AND created_at < now() - interval '1 minute'
                 ORDER BY id DESC LIMIT 1), 0)`, tenant.OrgFrom(ctx), ontology).Scan(&id)
	})
	return id, err
}

// ChangedObjects reads up to limit changes of a type after position after. It returns the objects they name and the
// position of the last one; more says that there may be further changes.
func (p *PgVectorSink) ChangedObjects(ctx context.Context, ontology, objectType string, after int64, limit int) (pks []string, last int64, more bool, err error) {
	last = after
	n := 0
	err = tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, aggregate_id FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND id > $3 AND aggregate = $4 AND event_type = 'ObjectEdited'
ORDER BY id LIMIT $5`, tenant.OrgFrom(ctx), ontology, after, objectType, limit)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		var pk string
		_, err = pgx.ForEachRow(rows, []any{&last, &pk}, func() error {
			n++
			if !seen[pk] {
				seen[pk] = true
				pks = append(pks, pk)
			}
			return nil
		})
		return err
	})
	return pks, last, n == limit, err
}

// statement numbers the arguments of a search: those of the filter come first, as its SQL refers to them.
type statement struct{ args []any }

func (s *statement) arg(v any) string {
	s.args = append(s.args, v)
	return fmt.Sprintf("$%d", len(s.args))
}

// selects is the condition that f selects the object of index entry e.
func (f KeyFilter) selects() string {
	return `EXISTS (SELECT 1 FROM (` + f.SQL + `) selected WHERE selected.pk = e.pk)`
}

func (p *PgVectorSink) from(ctx context.Context, s *statement, ix PgVectorIndex) string {
	return fmt.Sprintf(`FROM obj_vector.object_embedding e
WHERE e.org_id = %s AND e.ontology = %s AND e.object_type = %s AND e.embedding_mode = %s`,
		s.arg(tenant.OrgFrom(ctx)), s.arg(ix.Ontology), s.arg(ix.ObjectType), s.arg(ix.Mode))
}

// search runs fn with plans made for the actual arguments. A plan for any filter and any marking, which PostgreSQL
// switches to after a few executions, compares all objects of the type.
func (p *PgVectorSink) search(ctx context.Context, fn func(pgx.Tx) error) error {
	return tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode = force_custom_plan`); err != nil {
			return err
		}
		return fn(tx)
	})
}

func queryHits(ctx context.Context, tx pgx.Tx, sql string, args []any) ([]Hit, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (h Hit, err error) {
		err = row.Scan(&h.ID, &h.Score)
		return h, err
	})
}

// Semantic returns the limit objects that filter selects whose embeddings are nearest to queryVec, best first.
func (p *PgVectorSink) Semantic(ctx context.Context, ix PgVectorIndex, queryVec []float32, filter KeyFilter, limit int) (hits []Hit, err error) {
	s := &statement{args: append([]any(nil), filter.Args...)}
	from := p.from(ctx, s, ix) + ` AND ` + filter.selects()
	distance := `(e.embedding <=> ` + s.arg(pgvector.NewVector(p.fitDim(queryVec))) + `)`
	sqlBase := `SELECT e.pk, GREATEST(0.0, 1.0 - ` + distance + `) ` + from + ` AND e.embedding IS NOT NULL`
	top := ` LIMIT ` + s.arg(limit)
	err = p.search(ctx, func(tx pgx.Tx) error {
		// The HNSW index covers all types and tenants and knows no filter, so it has to be read until enough of its
		// hits qualify.
		if _, err := tx.Exec(ctx, `SELECT set_config('hnsw.iterative_scan', 'strict_order', true), set_config('hnsw.ef_search', $1, true)`,
			fmt.Sprint(min(max(limit, 40), 1000))); err != nil {
			return err
		}
		if hits, err = queryHits(ctx, tx, sqlBase+` ORDER BY `+distance+top, s.args); err != nil || len(hits) >= limit {
			return err
		}
		// It gives up after hnsw.max_scan_tuples. Then few objects qualify: compare all of those ("+ 0" keeps
		// PostgreSQL from using the index).
		hits, err = queryHits(ctx, tx, sqlBase+` ORDER BY `+distance+` + 0, e.pk`+top, s.args)
		return err
	})
	return hits, err
}

// Text returns the limit best objects that filter selects whose text matches queryText, best first.
func (p *PgVectorSink) Text(ctx context.Context, ix PgVectorIndex, queryText string, filter KeyFilter, limit int) (hits []Hit, err error) {
	s := &statement{args: append([]any(nil), filter.Args...)}
	from := p.from(ctx, s, ix) + ` AND ` + filter.selects()
	words := `plainto_tsquery('simple', ` + s.arg(queryText) + `)`
	part := `e.source_text ILIKE ` + s.arg("%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(queryText))+"%") + ` ESCAPE '\'`
	sql := `SELECT e.pk, (ts_rank_cd(e.tsv, ` + words + `) + CASE WHEN ` + part + ` THEN 0.5 ELSE 0.0 END) AS score ` + from +
		` AND (e.tsv @@ ` + words + ` OR ` + part + `) ORDER BY score DESC, e.pk LIMIT ` + s.arg(limit)
	err = p.search(ctx, func(tx pgx.Tx) error {
		hits, err = queryHits(ctx, tx, sql, s.args)
		return err
	})
	return hits, err
}

// Hybrid fuses the limit best full-text and the limit best nearest-neighbour hits by reciprocal rank. more says that
// a larger limit may find further objects.
func (p *PgVectorSink) Hybrid(ctx context.Context, ix PgVectorIndex, queryText string, queryVec []float32, filter KeyFilter, textWeight, vecWeight float64, limit int) (hits []Hit, more bool, err error) {
	vecHits, err := p.Semantic(ctx, ix, queryVec, filter, limit)
	if err != nil {
		return nil, false, err
	}
	txtHits, err := p.Text(ctx, ix, queryText, filter, limit)
	if err != nil {
		return nil, false, err
	}
	const rrfK = 60.0
	scores := map[string]float64{}
	for i, h := range vecHits {
		scores[h.ID] += vecWeight / (rrfK + float64(i+1))
	}
	for i, h := range txtHits {
		scores[h.ID] += textWeight / (rrfK + float64(i+1))
	}
	for pk, sc := range scores {
		hits = append(hits, Hit{ID: pk, Score: sc})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	return hits, len(vecHits) == limit || len(txtHits) == limit, nil
}
