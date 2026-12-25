package objstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
)

// CountHealthPredicateViolations evaluates a declarative Data Health invariant (Where) against live
// objects of otName inside tx using the parameterized objstore.Where SQL compiler (zero raw SQL
// concatenation). Returns total live row count, violating row count, and up to 10 sample primary keys.
func CountHealthPredicateViolations(
	ctx context.Context,
	tx pgx.Tx,
	ont *spec.CompiledOntology,
	otName string,
	invariant *Where,
) (total int64, violations int64, samplePKs []string, err error) {
	if tx == nil || ont == nil {
		return 0, 0, nil, fmt.Errorf("health predicate evaluation requires tx and compiled ontology")
	}
	if invariant == nil {
		return 0, 0, nil, fmt.Errorf("%w: customPredicate where is required", ErrInvalidQuery)
	}
	m, err := meta(ont, otName)
	if err != nil {
		return 0, 0, nil, err
	}
	b := newBuilder(ctx, ont, nil)
	alias := b.alias()
	fromSQL, err := b.relationFrom(m)
	if err != nil {
		return 0, 0, nil, err
	}
	predSQL, err := b.cond(m, alias, invariant, 0)
	if err != nil {
		return 0, 0, nil, err
	}
	liveCond := b.orgCond(m, alias) + fmt.Sprintf("NOT %s", ident(alias, "_deleted"))
	violCond := fmt.Sprintf("NOT COALESCE((%s), FALSE)", predSQL)

	countSQL := fmt.Sprintf(
		`SELECT COUNT(*), COUNT(*) FILTER (WHERE %s) FROM %s %s WHERE %s`,
		violCond, fromSQL, ident(alias), liveCond,
	)
	if err := tx.QueryRow(ctx, countSQL, b.args...).Scan(&total, &violations); err != nil {
		return 0, 0, nil, err
	}
	if violations > 0 {
		sampleSQL := fmt.Sprintf(
			`SELECT %s FROM %s %s WHERE %s AND (%s) ORDER BY %s LIMIT 10`,
			ident(alias, "_pk"), fromSQL, ident(alias), liveCond, violCond, ident(alias, "_pk"),
		)
		rows, serr := tx.Query(ctx, sampleSQL, b.args...)
		if serr == nil {
			for rows.Next() {
				var pk string
				if rows.Scan(&pk) == nil {
					samplePKs = append(samplePKs, pk)
				}
			}
			rows.Close()
		}
	}
	return total, violations, samplePKs, nil
}
