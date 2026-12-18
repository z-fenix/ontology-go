package pipeline

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/tenant"
)

// lookback is how far below its watermark a run looks for rows that were written late: a duration for timestamp and
// date columns, an amount for numeric ones. Within the look-back, pipeline.watermark_row lists the source rows already
// processed and pipeline.watermark_object the newest row written to each object.
type lookback struct {
	text     string // as a number; seconds for a duration
	amount   float64
	duration bool
}

var (
	reLookback      = regexp.MustCompile(`^(\d{1,15}(?:\.\d{1,9})?)([smhd]?)$`)
	lookbackSeconds = map[string]float64{"s": 1, "m": 60, "h": 3600, "d": 86400}
)

func parseLookback(s string) (lookback, error) {
	if s = strings.TrimSpace(s); s == "" {
		return lookback{}, nil
	}
	m := reLookback.FindStringSubmatch(s)
	if m == nil {
		return lookback{}, fmt.Errorf("watermarkLookback %q is neither a duration such as 90m, 24h or 7d nor a number", s)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return lookback{}, err
	}
	if m[2] == "" {
		return lookback{text: m[1], amount: n}, nil
	}
	n *= lookbackSeconds[m[2]]
	return lookback{text: strconv.FormatFloat(n, 'f', -1, 64), amount: n, duration: true}, nil
}

func (l lookback) on() bool { return l.amount > 0 }

// covers reports whether what was recorded with l is complete for o.
func (l lookback) covers(o lookback) bool {
	return !o.on() || l.duration == o.duration && l.amount >= o.amount
}

// before returns the SQL expression for the start of the look-back from value. The types work out so that an index
// on the column that the result is compared with stays usable.
func (l lookback) before(value string) string {
	switch {
	case l.duration:
		return fmt.Sprintf("%s - interval '%s seconds'", value, l.text)
	case strings.Contains(l.text, "."):
		return fmt.Sprintf("%s - %s::numeric", value, l.text)
	}
	return fmt.Sprintf("%s - %s::bigint", value, l.text)
}

// fitsError explains an error of a query that applies the look-back to a column of another kind.
func (l lookback) fitsError(err error) error {
	var pgErr *pgconn.PgError
	if l.on() && errors.As(err, &pgErr) && pgErr.Code == "42883" { // undefined_function: no such operator
		return fmt.Errorf("watermarkLookback needs a duration such as 24h for a timestamp or date column, and a number for a numeric one: %w", err)
	}
	return err
}

// check reports a look-back that does not fit the watermark column of a source.
func (l lookback) check(ctx context.Context, tx pgx.Tx, sources []incrementalSource) error {
	if !l.on() {
		return nil
	}
	for _, src := range sources {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SELECT %s FROM (SELECT %s FROM %s WHERE false) AS t(x)`,
			l.before("x"), src.column, src.from)); err != nil {
			return l.fitsError(err)
		}
	}
	return nil
}

// recorded sets what is known about the rows up to the watermark: those that the last run recorded, with the watermark
// it ended at and the look-back it had.
func (wm *Watermark) recorded(at, lookback string) error {
	had, err := parseLookback(lookback)
	if err != nil {
		return err
	}
	wm.RowsKnown = wm.Value != "" && at == wm.Value
	wm.LookbackKnown = wm.RowsKnown && had.covers(wm.Lookback)
	return nil
}

// written keeps track of which row each object was last written from, so that a late row does not replace newer data.
type written struct {
	pipelineID string
	lookback   lookback
	last       string // the watermark the run ends at
	typ        string // type of the watermark column in the result
}

// forget drops what was recorded about objects.
func (w written) forget(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `DELETE FROM pipeline.watermark_object WHERE pipeline_id = $1`, w.pipelineID)
	return err
}

// newest returns the rows that are not older than the last one written to their object, and records those within
// the look-back. Rows come oldest first.
func (w written) newest(ctx context.Context, tx pgx.Tx, out *output, b rowBatch) ([]map[string]any, error) {
	pks, values := make([]string, 0, len(b.rows)), make([]string, 0, len(b.rows))
	for i, row := range b.rows {
		if b.values[i] != "" {
			pks, values = append(pks, out.pk(row)), append(values, b.values[i])
		}
	}
	res, err := tx.Query(ctx, fmt.Sprintf(`
WITH given AS (
  SELECT pk, max(value::%[1]s) AS value FROM unnest($3::text[], $4::text[]) AS g(pk, value) GROUP BY pk
), recorded AS (
  INSERT INTO pipeline.watermark_object AS o (org_id, pipeline_id, pk, value)
  SELECT $1, $2, pk, to_jsonb(value) #>> '{}' FROM given WHERE value >= %[2]s
  ON CONFLICT (pipeline_id, pk) DO UPDATE SET value = EXCLUDED.value WHERE o.value::%[1]s < EXCLUDED.value::%[1]s
)
SELECT pk FROM given JOIN pipeline.watermark_object AS o USING (pk)
WHERE o.pipeline_id = $2 AND o.value::%[1]s > given.value`, w.typ, w.lookback.before("$5::text::"+w.typ)),
		tenant.OrgFrom(ctx), w.pipelineID, pks, values, w.last)
	if err != nil {
		return nil, err
	}
	stale := map[string]bool{}
	var pk string
	if _, err := pgx.ForEachRow(res, []any{&pk}, func() error { stale[pk] = true; return nil }); err != nil {
		return nil, w.lookback.fitsError(err)
	}
	if len(stale) == 0 {
		return b.rows, nil
	}
	rows := make([]map[string]any, 0, len(b.rows))
	for i, row := range b.rows {
		if b.values[i] == "" || !stale[out.pk(row)] {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// prune drops the objects that no late row can belong to any more.
func (w written) prune(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM pipeline.watermark_object WHERE pipeline_id = $1 AND value::%s < %s`,
		w.typ, w.lookback.before("$2::text::"+w.typ)), w.pipelineID, w.last)
	return err
}
