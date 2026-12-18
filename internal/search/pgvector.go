package search

import (
	"context"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"

	"github.com/acme/ontology/internal/tenant"
)

const DefaultPgVectorDim = 1024

// PgVectorDoc is one object row prepared for built-in PostgreSQL pgvector indexing.
type PgVectorDoc struct {
	PK            string
	PropertyName  string
	SourceText    string
	Vector        []float32
	EmbeddingMode string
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

// UpsertObjects writes or updates object embeddings in obj_vector.object_embedding under tenant RLS.
func (p *PgVectorSink) UpsertObjects(ctx context.Context, ontology, objectType string, docs []PgVectorDoc) error {
	if p == nil || p.DB == nil || len(docs) == 0 {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, p.DB, func(tx pgx.Tx) error {
		for _, d := range docs {
			prop := d.PropertyName
			if prop == "" {
				prop = "_default"
			}
			mode := d.EmbeddingMode
			if mode != "deterministic" {
				mode = "live"
			}
			var vecArg any
			if len(d.Vector) > 0 {
				vecArg = pgvector.NewVector(p.fitDim(d.Vector))
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO obj_vector.object_embedding
  (org_id, ontology, object_type, pk, property_name, source_text, embedding, embedding_mode, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (org_id, ontology, object_type, pk, property_name) DO UPDATE SET
  source_text = EXCLUDED.source_text,
  embedding = COALESCE(EXCLUDED.embedding, obj_vector.object_embedding.embedding),
  embedding_mode = EXCLUDED.embedding_mode,
  updated_at = now()`,
				orgID, ontology, objectType, d.PK, prop, d.SourceText, vecArg, mode,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// CountIndexed reports how many object embeddings currently exist for (org, ontology, objectType).
func (p *PgVectorSink) CountIndexed(ctx context.Context, ontology, objectType string) (int, error) {
	if p == nil || p.DB == nil {
		return 0, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var n int
	err := tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT count(*) FROM obj_vector.object_embedding
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND embedding IS NOT NULL`,
			orgID, ontology, objectType).Scan(&n)
	})
	return n, err
}

// SearchSemantic runs HNSW cosine k-NN search over obj_vector.object_embedding.
func (p *PgVectorSink) SearchSemantic(ctx context.Context, ontology, objectType string, queryVec []float32, limit int) ([]Hit, error) {
	if p == nil || p.DB == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	orgID := tenant.OrgFrom(ctx)
	qv := pgvector.NewVector(p.fitDim(queryVec))
	var hits []Hit
	err := tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT pk, GREATEST(0.0, 1.0 - (embedding <=> $1)) AS score
FROM obj_vector.object_embedding
WHERE org_id = $2 AND ontology = $3 AND object_type = $4 AND embedding IS NOT NULL
ORDER BY embedding <=> $1 ASC
LIMIT $5`, qv, orgID, ontology, objectType, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h Hit
			if err := rows.Scan(&h.ID, &h.Score); err != nil {
				return err
			}
			hits = append(hits, h)
		}
		return rows.Err()
	})
	return hits, err
}

// SearchText runs PostgreSQL tsvector + ILIKE search over obj_vector.object_embedding.
func (p *PgVectorSink) SearchText(ctx context.Context, ontology, objectType, queryText string, limit int) ([]Hit, error) {
	if p == nil || p.DB == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	orgID := tenant.OrgFrom(ctx)
	likePat := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(queryText)) + "%"
	var hits []Hit
	err := tenant.WithReadTx(ctx, p.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT pk,
       (ts_rank_cd(tsv, plainto_tsquery('simple', $1)) + CASE WHEN source_text ILIKE $5 ESCAPE '\' THEN 0.5 ELSE 0.0 END) AS score
FROM obj_vector.object_embedding
WHERE org_id = $2 AND ontology = $3 AND object_type = $4
  AND (tsv @@ plainto_tsquery('simple', $1) OR source_text ILIKE $5 ESCAPE '\')
ORDER BY score DESC, pk ASC
LIMIT $6`, queryText, orgID, ontology, objectType, likePat, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h Hit
			if err := rows.Scan(&h.ID, &h.Score); err != nil {
				return err
			}
			hits = append(hits, h)
		}
		return rows.Err()
	})
	return hits, err
}

// SearchHybrid combines PostgreSQL tsvector full-text hits and pgvector HNSW k-NN hits via RRF.
func (p *PgVectorSink) SearchHybrid(ctx context.Context, ontology, objectType, queryText string, queryVec []float32, textWeight, vecWeight float64, limit int) ([]Hit, error) {
	fetch := limit * 3
	if fetch < 30 {
		fetch = 30
	}
	vecHits, err := p.SearchSemantic(ctx, ontology, objectType, queryVec, fetch)
	if err != nil {
		return nil, err
	}
	txtHits, err := p.SearchText(ctx, ontology, objectType, queryText, fetch)
	if err != nil {
		return nil, err
	}
	const rrfK = 60.0
	scores := map[string]float64{}
	for i, h := range vecHits {
		scores[h.ID] += vecWeight / (rrfK + float64(i+1))
	}
	for i, h := range txtHits {
		scores[h.ID] += textWeight / (rrfK + float64(i+1))
	}
	out := make([]Hit, 0, len(scores))
	for pk, sc := range scores {
		out = append(out, Hit{ID: pk, Score: sc})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
