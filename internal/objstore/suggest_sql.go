package objstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// SuggestSQLQuery parameterizes a security-trimmed PostgreSQL prefix + pg_trgm autocomplete lookup.
type SuggestSQLQuery struct {
	ObjectType string
	Prefix     string
	Fields     []string // caller-permitted string properties on ObjectType
	Where      *Where
	Fuzzy      bool
	Limit      int
	Vis        VisMap
}

// SuggestSQLHit holds one candidate object and its SQL prefix/trigram relevance score.
type SuggestSQLHit struct {
	Object *Object
	Score  float64
}

// SuggestObjectsSQL executes a security-trimmed prefix / pg_trgm fuzzy suggestion query on a
// materialized PG object table, automatically enforcing tenant RLS, dual-mode CBAC Markings,
// RestrictedView predicates, OpenFGA VisMap, and active X-Onto-Scenario CoW overlays.
func (s *Store) SuggestObjectsSQL(ctx context.Context, ont *spec.CompiledOntology, q SuggestSQLQuery) ([]SuggestSQLHit, error) {
	if ont == nil || strings.TrimSpace(q.Prefix) == "" {
		return nil, nil
	}
	m, err := meta(ont, q.ObjectType)
	if err != nil {
		return nil, err
	}
	if !m.ot.HasMaterializedTable() {
		return nil, fmt.Errorf("%w: suggest SQL requires materialized object type %s", ErrUnsupported, q.ObjectType)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}

	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ScenarioOverlayFromContext(ctx)
	rel, err := b.relationFrom(m)
	if err != nil {
		return nil, err
	}
	alias := b.alias()
	acc, err := b.accessCond(m, alias)
	if err != nil {
		return nil, err
	}

	selList, scanFn, err := b.selectObjectList(m, alias)
	if err != nil {
		return nil, err
	}

	prefix := strings.TrimSpace(q.Prefix)
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
	prefixPat := b.raw(escaped+"%", "::text")
	containsPat := b.raw("%"+escaped+"%", "::text")
	rawPrefix := b.raw(prefix, "::text")
	useTrgm := q.Fuzzy && len([]rune(prefix)) >= 3

	matchOr := []string{
		fmt.Sprintf(`%s ILIKE %s ESCAPE '\'`, ident(alias, "_pk"), prefixPat),
	}
	scoreCases := []string{
		fmt.Sprintf(`CASE WHEN lower(%s) = lower(%s) THEN 1.0 WHEN %s ILIKE %s ESCAPE '\' THEN 0.90 ELSE 0.0 END`,
			ident(alias, "_pk"), rawPrefix, ident(alias, "_pk"), prefixPat),
	}

	for _, fname := range q.Fields {
		colExpr, prop, perr := b.propExpr(m, alias, fname)
		if perr != nil || prop == nil || prop.Type.Base != spec.TString || prop.Cipher != nil {
			continue
		}
		txt := fmt.Sprintf("COALESCE((%s)::text, '')", colExpr)
		isTitle := fname == m.ot.TitleProperty
		exactBoost := "0.95"
		prefixBoost := "0.85"
		containsBoost := "0.60"
		if isTitle {
			exactBoost = "1.0"
			prefixBoost = "0.92"
			containsBoost = "0.70"
		}
		matchOr = append(matchOr, fmt.Sprintf(`%s ILIKE %s ESCAPE '\'`, txt, containsPat))
		if useTrgm {
			matchOr = append(matchOr, fmt.Sprintf(`word_similarity(%s, %s) >= 0.25`, rawPrefix, txt))
			scoreCases = append(scoreCases, fmt.Sprintf(
				`GREATEST(CASE WHEN lower(%s) = lower(%s) THEN %s WHEN %s ILIKE %s ESCAPE '\' THEN %s WHEN %s ILIKE %s ESCAPE '\' THEN %s ELSE 0.0 END, word_similarity(%s, %s)::double precision * 0.65)`,
				txt, rawPrefix, exactBoost, txt, prefixPat, prefixBoost, txt, containsPat, containsBoost, rawPrefix, txt,
			))
		} else {
			scoreCases = append(scoreCases, fmt.Sprintf(
				`CASE WHEN lower(%s) = lower(%s) THEN %s WHEN %s ILIKE %s ESCAPE '\' THEN %s WHEN %s ILIKE %s ESCAPE '\' THEN %s ELSE 0.0 END`,
				txt, rawPrefix, exactBoost, txt, prefixPat, prefixBoost, txt, containsPat, containsBoost,
			))
		}
	}

	scoreExpr := scoreCases[0]
	if len(scoreCases) > 1 {
		scoreExpr = "GREATEST(" + strings.Join(scoreCases, ", ") + ")"
	}

	whereParts := []string{
		fmt.Sprintf("NOT %s", ident(alias, "_deleted")),
		"(" + acc + ")",
		"(" + strings.Join(matchOr, " OR ") + ")",
	}
	if q.Where != nil {
		wSQL, werr := b.cond(m, alias, q.Where, 0)
		if werr != nil {
			return nil, werr
		}
		whereParts = append(whereParts, "("+wSQL+")")
	}

	limArg := b.raw(limit, "::int")
	sqlStr := fmt.Sprintf(
		`SELECT %s, (%s)::double precision AS "_suggest_score" FROM %s %s WHERE %s ORDER BY "_suggest_score" DESC, %s ASC LIMIT %s`,
		selList, scoreExpr, rel, ident(alias), strings.Join(whereParts, " AND "), ident(alias, "_pk"), limArg,
	)

	var hits []SuggestSQLHit
	err = s.withReadDB(ctx, func(db DB) error {
		rows, qerr := db.Query(ctx, sqlStr, b.args...)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var score float64
			obj, serr := scanFn(func(dest ...any) error {
				dest = append(dest, &score)
				return rows.Scan(dest...)
			})
			if serr != nil {
				return serr
			}
			hits = append(hits, SuggestSQLHit{Object: obj, Score: score})
		}
		return rows.Err()
	})
	return hits, err
}
