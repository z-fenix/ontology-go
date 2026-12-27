package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/acme/ontology/pipeline-runner/engine"
)

// execute runs a pipeline from where its last run ended.
func (s *Server) execute(ctx context.Context, req engine.JobRequest) (*engine.RunResult, error) {
	var err error
	if req.Progress, err = s.loadProgress(ctx, req); err != nil {
		return nil, fmt.Errorf("load the rows that were read before: %w", err)
	}
	return s.Engine.Execute(ctx, req)
}

// loadProgress returns what the last run of a pipeline recorded, or nil if there was none.
func (s *Server) loadProgress(ctx context.Context, req engine.JobRequest) (*engine.Progress, error) {
	if s.PGDSN == "" || req.Definition.ID == "" || strings.TrimSpace(req.Definition.WatermarkValue) == "" {
		return nil, nil
	}
	db, err := sql.Open("pgx", s.PGDSN)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// One snapshot, so that the rows belong to the watermark.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	org := req.OrgID
	if org == "" {
		org = "default"
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.current_org_id', $1, true)`, org); err != nil {
		return nil, err
	}
	p := &engine.Progress{Rows: map[string][]string{}}
	err = tx.QueryRowContext(ctx, `SELECT watermark_rows_at, watermark_rows_lookback FROM pipeline.definition WHERE id = $1`,
		req.Definition.ID).Scan(&p.Watermark, &p.Lookback)
	if errors.Is(err, sql.ErrNoRows) || err == nil && p.Watermark != req.Definition.WatermarkValue {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT node_id, replace(digest::text, '-', '') FROM pipeline.watermark_row WHERE pipeline_id = $1`, req.Definition.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var node, digest string
		if err := rows.Scan(&node, &digest); err != nil {
			return nil, err
		}
		p.Rows[node] = append(p.Rows[node], digest)
	}
	return p, rows.Err()
}

// saveProgress moves the watermark of a pipeline to where a run ended. A watermark that an operator changed while the
// run was under way stays as they set it.
func saveProgress(ctx context.Context, tx *sql.Tx, req engine.JobRequest, p *engine.Progress) error {
	if p == nil || p.Watermark == "" {
		return nil
	}
	pipeline := req.Definition.ID
	res, err := tx.ExecContext(ctx, `UPDATE pipeline.definition
SET watermark_value = $2, watermark_rows_at = $2, watermark_rows_lookback = $3, updated_at = now()
WHERE id = $1 AND watermark_value = $4`, pipeline, p.Watermark, p.Lookback, req.Definition.WatermarkValue)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	nodes := []string{}
	for node := range p.Rows {
		nodes = append(nodes, node)
	}
	slices.Sort(nodes)
	for _, node := range nodes { // most rows of a look-back are still the same
		digests := p.Rows[node]
		if digests == nil {
			digests = []string{}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM pipeline.watermark_row AS w WHERE pipeline_id = $1 AND node_id = $2
  AND NOT EXISTS (SELECT 1 FROM unnest($3::text[]) AS d(digest) WHERE d.digest::uuid = w.digest)`, pipeline, node, digests); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO pipeline.watermark_row (org_id, pipeline_id, node_id, digest)
SELECT org_id, id, $2, unnest($3::text[])::uuid FROM pipeline.definition WHERE id = $1 ON CONFLICT DO NOTHING`, pipeline, node, digests); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM pipeline.watermark_row WHERE pipeline_id = $1 AND node_id <> ALL($2::text[])`, pipeline, nodes)
	return err
}
