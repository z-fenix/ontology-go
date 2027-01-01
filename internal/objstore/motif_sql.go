package objstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// MotifSQLHop declares one materialized hop in a single-SQL multi-hop motif pushdown query.
type MotifSQLHop struct {
	FromType  string
	ToType    string
	NavName   string // concrete LinkType navigation name on FromType
	LinkType  string
	NodeWhere *Where
	EdgeWhere *Where
}

// MotifSQLQuery parameterizes a security-trimmed PostgreSQL multi-hop JOIN motif search.
type MotifSQLQuery struct {
	StartType   string
	SeedPKs     []string // optional restriction on hop-0 PKs
	StartWhere  *Where
	Hops        []MotifSQLHop
	AllowCycles bool
	Limit       int
	Vis         VisMap
}

// MotifSQLPathRow holds the ordered object PKs (length = len(Hops)+1) for one matched motif path.
type MotifSQLPathRow struct {
	PKs []string
}

// MatchMotifsSQL compiles and executes a single parameterized security-trimmed PostgreSQL multi-hop
// JOIN query across materialized ObjectTypes and LinkTypes, automatically fusing active X-Onto-Scenario
// CoW overlays, dual-mode CBAC markings, RestrictedView predicates, OpenFGA VisMap, and cycle avoidance.
func (s *Store) MatchMotifsSQL(ctx context.Context, ont *spec.CompiledOntology, q MotifSQLQuery) ([]MotifSQLPathRow, bool, error) {
	if ont == nil || len(q.Hops) == 0 {
		return nil, false, fmt.Errorf("%w: motif query requires at least one hop", ErrInvalidQuery)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}

	b := newBuilder(ctx, ont, q.Vis)
	b.overlay = ScenarioOverlayFromContext(ctx)

	startMeta, err := meta(ont, q.StartType)
	if err != nil {
		return nil, false, err
	}
	if !startMeta.ot.HasMaterializedTable() {
		return nil, false, fmt.Errorf("%w: motif SQL pushdown requires materialized start type %s", ErrUnsupported, q.StartType)
	}

	startRel, err := b.relationFrom(startMeta)
	if err != nil {
		return nil, false, err
	}
	startAlias := b.alias()
	startAcc, err := b.accessCond(startMeta, startAlias)
	if err != nil {
		return nil, false, err
	}

	nodeAliases := []string{startAlias}
	nodeTypes := []string{startMeta.ot.APIName}
	fromClauses := []string{fmt.Sprintf("%s %s", startRel, ident(startAlias))}
	whereConds := []string{
		fmt.Sprintf("NOT %s", ident(startAlias, "_deleted")),
		"(" + startAcc + ")",
	}

	if len(q.SeedPKs) > 0 {
		whereConds = append(whereConds, fmt.Sprintf("%s = ANY(%s)", ident(startAlias, "_pk"), b.raw(q.SeedPKs, "::text[]")))
	}
	if q.StartWhere != nil {
		sw, serr := b.cond(startMeta, startAlias, q.StartWhere, 0)
		if serr != nil {
			return nil, false, serr
		}
		whereConds = append(whereConds, "("+sw+")")
	}

	prevMeta := startMeta
	prevAlias := startAlias
	for i, hop := range q.Hops {
		rl, rerr := resolveLink(ont, prevMeta.ot.APIName, hop.NavName)
		if rerr != nil {
			return nil, false, rerr
		}
		if rl.lt == nil || rl.lt.IsCrossOntology() || rl.lt.IsVirtual() {
			return nil, false, fmt.Errorf("%w: hop %d link %q is not a local materialized link", ErrUnsupported, i, hop.NavName)
		}
		if rl.lt.ViaObjectType != nil {
			viaOT := ont.ObjectTypes[rl.lt.ViaObjectType.ObjectType]
			if viaOT == nil || !viaOT.HasMaterializedTable() {
				return nil, false, fmt.Errorf("%w: hop %d viaObjectType is not materialized", ErrUnsupported, i)
			}
		}
		tgtMeta, merr := meta(ont, hop.ToType)
		if merr != nil {
			return nil, false, merr
		}
		if !tgtMeta.ot.HasMaterializedTable() {
			return nil, false, fmt.Errorf("%w: hop %d target %s is not materialized", ErrUnsupported, i, hop.ToType)
		}
		tgtRel, ferr := b.relationFrom(tgtMeta)
		if ferr != nil {
			return nil, false, ferr
		}
		tgtAlias := b.alias()
		tgtAcc, aerr := b.accessCond(tgtMeta, tgtAlias)
		if aerr != nil {
			return nil, false, aerr
		}

		extraFrom, joinWhere, _, _, jerr := b.linkJoinCondWithEdge(prevMeta, prevAlias, rl, tgtMeta, tgtAlias, hop.EdgeWhere)
		if jerr != nil {
			return nil, false, jerr
		}
		if extraFrom != "" {
			fromClauses = append(fromClauses, extraFrom)
		}
		fromClauses = append(fromClauses, fmt.Sprintf("%s %s", tgtRel, ident(tgtAlias)))
		whereConds = append(whereConds,
			"("+joinWhere+")",
			fmt.Sprintf("NOT %s", ident(tgtAlias, "_deleted")),
			"("+tgtAcc+")",
		)

		if hop.NodeWhere != nil {
			nw, nerr := b.cond(tgtMeta, tgtAlias, hop.NodeWhere, 0)
			if nerr != nil {
				return nil, false, nerr
			}
			whereConds = append(whereConds, "("+nw+")")
		}

		if !q.AllowCycles {
			for prevIdx, prevTyp := range nodeTypes {
				if prevTyp == tgtMeta.ot.APIName {
					whereConds = append(whereConds, fmt.Sprintf("%s <> %s", ident(nodeAliases[prevIdx], "_pk"), ident(tgtAlias, "_pk")))
				}
			}
		}

		nodeAliases = append(nodeAliases, tgtAlias)
		nodeTypes = append(nodeTypes, tgtMeta.ot.APIName)
		prevMeta = tgtMeta
		prevAlias = tgtAlias
	}

	selectCols := make([]string, len(nodeAliases))
	orderCols := make([]string, len(nodeAliases))
	for i, al := range nodeAliases {
		selectCols[i] = fmt.Sprintf(`%s AS "pk_%d"`, ident(al, "_pk"), i)
		orderCols[i] = fmt.Sprintf(`"pk_%d" ASC`, i)
	}
	limArg := b.raw(limit+1, "::int")
	sqlStr := fmt.Sprintf(
		"SELECT DISTINCT %s FROM %s WHERE %s ORDER BY %s LIMIT %s",
		strings.Join(selectCols, ", "),
		strings.Join(fromClauses, ", "),
		strings.Join(whereConds, " AND "),
		strings.Join(orderCols, ", "),
		limArg,
	)

	var out []MotifSQLPathRow
	err = s.withReadDB(ctx, func(db DB) error {
		rows, qerr := db.Query(ctx, sqlStr, b.args...)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		ncols := len(nodeAliases)
		for rows.Next() {
			pks := make([]string, ncols)
			dest := make([]any, ncols)
			for i := range pks {
				dest[i] = &pks[i]
			}
			if serr := rows.Scan(dest...); serr != nil {
				return serr
			}
			out = append(out, MotifSQLPathRow{PKs: pks})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	return out, truncated, nil
}
