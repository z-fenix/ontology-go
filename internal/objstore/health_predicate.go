package objstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

// CountCrossObjectInvariantViolations evaluates a declarative HC006 cross-object conservation
// invariant (LINK_CARDINALITY, AGGREGATE_EQUALITY, or PROPERTY_COMPARISON) completely inside PostgreSQL via LEFT JOIN
// + GROUP BY + HAVING pushdown. Supports foreignKey, joinTable, viaObjectType, and same-database
// materialized cross-ontology links.
func CountCrossObjectInvariantViolations(
	ctx context.Context,
	tx pgx.Tx,
	ont *spec.CompiledOntology,
	otName string,
	chk spec.CrossObjectInvariantCheck,
) (total int64, violations int64, samplePKs []string, err error) {
	if tx == nil || ont == nil {
		return 0, 0, nil, fmt.Errorf("cross-object invariant evaluation requires tx and compiled ontology")
	}
	srcMeta, err := meta(ont, otName)
	if err != nil {
		return 0, 0, nil, err
	}

	// Resolve navigation by navigation apiName on otName or by LinkType apiName.
	nav, ok := ont.Navigate(otName, chk.Link)
	if !ok {
		if lt := ont.LinkTypes[chk.Link]; lt != nil {
			if lt.From.ObjectType == otName {
				nav = &spec.Navigation{Link: lt, FromSide: true, Target: lt.To.ObjectType, TargetOntology: lt.TargetOntology, Many: lt.From.Cardinality == spec.CardMany}
				ok = true
			} else if !lt.IsCrossOntology() && lt.To.ObjectType == otName {
				nav = &spec.Navigation{Link: lt, FromSide: false, Target: lt.From.ObjectType, Many: lt.To.Cardinality == spec.CardMany}
				ok = true
			}
		}
	}
	if !ok || nav == nil || nav.Link == nil {
		return 0, 0, nil, fmt.Errorf("%w: cross-object invariant link %q not found on %s", ErrInvalidQuery, chk.Link, otName)
	}
	lt := nav.Link

	var tgtMeta *tableMeta
	if nav.TargetOntology != "" {
		imp := ont.ImportedObjectTypes[nav.TargetOntology+"."+nav.Target]
		if imp == nil {
			return 0, 0, nil, fmt.Errorf("%w: imported objectType %s.%s not available", ErrUnknownType, nav.TargetOntology, nav.Target)
		}
		if imp.IsVirtualTable {
			return 0, 0, nil, fmt.Errorf("%w: imported objectType %s.%s is virtual", ErrUnsupported, nav.TargetOntology, nav.Target)
		}
		tgtMeta, err = metaFromImported(imp)
		if err != nil {
			return 0, 0, nil, err
		}
	} else {
		tgtMeta, err = meta(ont, nav.Target)
		if err != nil {
			return 0, 0, nil, err
		}
	}

	b := newBuilder(ctx, ont, nil)
	srcAlias := b.alias()
	tgtAlias := b.alias()

	srcFrom, err := b.relationFrom(srcMeta)
	if err != nil {
		return 0, 0, nil, err
	}
	tgtFrom, err := b.relationFrom(tgtMeta)
	if err != nil {
		return 0, 0, nil, err
	}

	srcWhereParts := []string{b.orgCond(srcMeta, srcAlias) + fmt.Sprintf("NOT %s", ident(srcAlias, "_deleted"))}
	if len(chk.Where) > 0 {
		raw, merr := json.Marshal(chk.Where)
		if merr != nil {
			return 0, 0, nil, merr
		}
		var w Where
		if uerr := json.Unmarshal(raw, &w); uerr != nil {
			return 0, 0, nil, uerr
		}
		predSQL, cerr := b.cond(srcMeta, srcAlias, &w, 0)
		if cerr != nil {
			return 0, 0, nil, cerr
		}
		srcWhereParts = append(srcWhereParts, fmt.Sprintf("COALESCE((%s), FALSE)", predSQL))
	}

	tgtOnParts := []string{b.orgCond(tgtMeta, tgtAlias) + fmt.Sprintf("NOT %s", ident(tgtAlias, "_deleted"))}
	if len(chk.TargetWhere) > 0 {
		raw, merr := json.Marshal(chk.TargetWhere)
		if merr != nil {
			return 0, 0, nil, merr
		}
		var tw Where
		if uerr := json.Unmarshal(raw, &tw); uerr != nil {
			return 0, 0, nil, uerr
		}
		tPredSQL, cerr := b.cond(tgtMeta, tgtAlias, &tw, 0)
		if cerr != nil {
			return 0, 0, nil, cerr
		}
		tgtOnParts = append(tgtOnParts, fmt.Sprintf("COALESCE((%s), FALSE)", tPredSQL))
	}

	var joinSQL string
	switch {
	case lt.ForeignKey != nil:
		if lt.ForeignKey.On == otName {
			fkProp := srcMeta.ot.Properties[lt.ForeignKey.Property]
			if fkProp == nil {
				return 0, 0, nil, fmt.Errorf("%w: foreignKey property %q not found on %s", ErrInvalidQuery, lt.ForeignKey.Property, otName)
			}
			fkCol := ident(srcAlias, ColumnName(fkProp))
			tgtOnParts = append(tgtOnParts, fmt.Sprintf("%s = (%s)::text", ident(tgtAlias, "_pk"), fkCol))
		} else {
			fkProp := tgtMeta.ot.Properties[lt.ForeignKey.Property]
			if fkProp == nil {
				return 0, 0, nil, fmt.Errorf("%w: foreignKey property %q not found on %s", ErrInvalidQuery, lt.ForeignKey.Property, tgtMeta.ot.APIName)
			}
			fkCol := ident(tgtAlias, ColumnName(fkProp))
			tgtOnParts = append(tgtOnParts, fmt.Sprintf("(%s)::text = %s", fkCol, ident(srcAlias, "_pk")))
		}
		joinSQL = fmt.Sprintf("LEFT JOIN %s %s ON %s", tgtFrom, ident(tgtAlias), strings.Join(tgtOnParts, " AND "))

	case lt.JoinTable != nil:
		jtAlias := b.alias()
		jtIdent := b.linkRelationFrom(lt)
		srcSideCol, tgtSideCol := "from_pk", "to_pk"
		if !nav.FromSide {
			srcSideCol, tgtSideCol = "to_pk", "from_pk"
		}
		jtOrg := ""
		if b.orgID != "" {
			jtOrg = fmt.Sprintf("%s = %s AND ", ident(jtAlias, "_org_id"), b.raw(b.orgID, "::text"))
		}
		tgtOnParts = append(tgtOnParts, fmt.Sprintf("%s = %s", ident(tgtAlias, "_pk"), ident(jtAlias, tgtSideCol)))
		joinSQL = fmt.Sprintf(
			"LEFT JOIN %s %s ON %sNOT %s AND %s = %s LEFT JOIN %s %s ON %s",
			jtIdent, ident(jtAlias), jtOrg, ident(jtAlias, "_deleted"),
			ident(jtAlias, srcSideCol), ident(srcAlias, "_pk"),
			tgtFrom, ident(tgtAlias), strings.Join(tgtOnParts, " AND "),
		)

	case lt.ViaObjectType != nil:
		viaMeta, verr := meta(ont, lt.ViaObjectType.ObjectType)
		if verr != nil {
			return 0, 0, nil, verr
		}
		viaFrom, verr := b.relationFrom(viaMeta)
		if verr != nil {
			return 0, 0, nil, verr
		}
		viaAlias := b.alias()
		fromProp := viaMeta.ot.Properties[lt.ViaObjectType.FromProperty]
		toProp := viaMeta.ot.Properties[lt.ViaObjectType.ToProperty]
		if fromProp == nil || toProp == nil {
			return 0, 0, nil, fmt.Errorf("%w: viaObjectType %s missing link properties", ErrInvalidQuery, viaMeta.ot.APIName)
		}
		srcViaCol, tgtViaCol := ColumnName(fromProp), ColumnName(toProp)
		if !nav.FromSide {
			srcViaCol, tgtViaCol = ColumnName(toProp), ColumnName(fromProp)
		}
		tgtOnParts = append(tgtOnParts, fmt.Sprintf("%s = (%s)::text", ident(tgtAlias, "_pk"), ident(viaAlias, tgtViaCol)))
		joinSQL = fmt.Sprintf(
			"LEFT JOIN %s %s ON %sNOT %s AND (%s)::text = %s LEFT JOIN %s %s ON %s",
			viaFrom, ident(viaAlias), b.orgCond(viaMeta, viaAlias), ident(viaAlias, "_deleted"),
			ident(viaAlias, srcViaCol), ident(srcAlias, "_pk"),
			tgtFrom, ident(tgtAlias), strings.Join(tgtOnParts, " AND "),
		)
	default:
		return 0, 0, nil, fmt.Errorf("%w: unsupported link implementation for %s", ErrUnsupported, lt.APIName)
	}

	var groupByCols []string
	groupByCols = append(groupByCols, ident(srcAlias, "_pk"))
	var violExpr string

	switch strings.ToUpper(strings.TrimSpace(chk.Kind)) {
	case "LINK_CARDINALITY":
		cntExpr := fmt.Sprintf("COUNT(DISTINCT %s)", ident(tgtAlias, "_pk"))
		var conds []string
		if chk.MinCount != nil {
			conds = append(conds, fmt.Sprintf("%s < %s", cntExpr, b.raw(*chk.MinCount, "::bigint")))
		}
		if chk.MaxCount != nil {
			conds = append(conds, fmt.Sprintf("%s > %s", cntExpr, b.raw(*chk.MaxCount, "::bigint")))
		}
		if len(conds) == 0 {
			return 0, 0, nil, fmt.Errorf("%w: LINK_CARDINALITY requires minCount or maxCount", ErrInvalidQuery)
		}
		violExpr = "(" + strings.Join(conds, " OR ") + ")"

	case "AGGREGATE_EQUALITY":
		srcProp := srcMeta.ot.Properties[chk.SourceProperty]
		if srcProp == nil {
			return 0, 0, nil, fmt.Errorf("%w: sourceProperty %q not found on %s", ErrInvalidQuery, chk.SourceProperty, otName)
		}
		srcCol := ident(srcAlias, ColumnName(srcProp))
		groupByCols = append(groupByCols, srcCol)
		tol := 0.0
		if chk.Tolerance != nil && *chk.Tolerance > 0 {
			tol = *chk.Tolerance
		}
		tolArg := b.raw(tol, "::numeric")
		agg := strings.ToLower(strings.TrimSpace(chk.Aggregate))
		switch agg {
		case "count":
			aggExpr := fmt.Sprintf("COUNT(DISTINCT %s)::numeric", ident(tgtAlias, "_pk"))
			violExpr = fmt.Sprintf("ABS(COALESCE((%s)::numeric, 0) - (%s)) > %s", srcCol, aggExpr, tolArg)
		case "sum":
			tgtProp := tgtMeta.ot.Properties[chk.TargetProperty]
			if tgtProp == nil {
				return 0, 0, nil, fmt.Errorf("%w: targetProperty %q not found on %s", ErrInvalidQuery, chk.TargetProperty, tgtMeta.ot.APIName)
			}
			tgtCol := ident(tgtAlias, ColumnName(tgtProp))
			aggExpr := fmt.Sprintf("COALESCE(SUM((%s)::numeric), 0)", tgtCol)
			violExpr = fmt.Sprintf("ABS(COALESCE((%s)::numeric, 0) - (%s)) > %s", srcCol, aggExpr, tolArg)
		case "min", "max":
			tgtProp := tgtMeta.ot.Properties[chk.TargetProperty]
			if tgtProp == nil {
				return 0, 0, nil, fmt.Errorf("%w: targetProperty %q not found on %s", ErrInvalidQuery, chk.TargetProperty, tgtMeta.ot.APIName)
			}
			tgtCol := ident(tgtAlias, ColumnName(tgtProp))
			fn := strings.ToUpper(agg)
			aggExpr := fmt.Sprintf("%s((%s)::numeric)", fn, tgtCol)
			violExpr = fmt.Sprintf(
				"((%s IS NOT NULL AND %s IS NULL) OR (%s IS NULL AND %s IS NOT NULL) OR ABS(COALESCE((%s)::numeric, 0) - COALESCE(%s, 0)) > %s)",
				srcCol, aggExpr, srcCol, aggExpr, srcCol, aggExpr, tolArg,
			)
		default:
			return 0, 0, nil, fmt.Errorf("%w: unsupported aggregate %q", ErrInvalidQuery, chk.Aggregate)
		}
	case "PROPERTY_COMPARISON":
		srcProp := srcMeta.ot.Properties[chk.SourceProperty]
		if srcProp == nil {
			return 0, 0, nil, fmt.Errorf("%w: sourceProperty %q not found on %s", ErrInvalidQuery, chk.SourceProperty, otName)
		}
		tgtProp := tgtMeta.ot.Properties[chk.TargetProperty]
		if tgtProp == nil {
			return 0, 0, nil, fmt.Errorf("%w: targetProperty %q not found on %s", ErrInvalidQuery, chk.TargetProperty, tgtMeta.ot.APIName)
		}
		sqlOp, ok := map[string]string{
			"==": "=",
			"!=": "<>",
			"<":  "<",
			"<=": "<=",
			">":  ">",
			">=": ">=",
		}[strings.TrimSpace(chk.Operator)]
		if !ok {
			return 0, 0, nil, fmt.Errorf("%w: unsupported PROPERTY_COMPARISON operator %q", ErrInvalidQuery, chk.Operator)
		}
		srcCol := ident(srcAlias, ColumnName(srcProp))
		tgtCol := ident(tgtAlias, ColumnName(tgtProp))
		groupByCols = append(groupByCols, srcCol)
		lhs, rhs := srcCol, tgtCol
		switch {
		case isHealthNumericBase(srcProp.Type.Base) && isHealthNumericBase(tgtProp.Type.Base):
			lhs = fmt.Sprintf("(%s)::numeric", srcCol)
			rhs = fmt.Sprintf("(%s)::numeric", tgtCol)
		case (srcProp.Type.Base == spec.TDate || srcProp.Type.Base == spec.TTimestamp) &&
			(tgtProp.Type.Base == spec.TDate || tgtProp.Type.Base == spec.TTimestamp):
			lhs = fmt.Sprintf("(%s)::timestamptz", srcCol)
			rhs = fmt.Sprintf("(%s)::timestamptz", tgtCol)
		}
		violExpr = fmt.Sprintf(
			"COALESCE(BOOL_OR(%s IS NOT NULL AND %s IS NOT NULL AND %s IS NOT NULL AND NOT (%s %s %s)), FALSE)",
			ident(tgtAlias, "_pk"), srcCol, tgtCol, lhs, sqlOp, rhs,
		)
	default:
		return 0, 0, nil, fmt.Errorf("%w: unsupported crossObjectInvariant kind %q", ErrInvalidQuery, chk.Kind)
	}

	cteSQL := fmt.Sprintf(
		`WITH evaluated AS (
  SELECT %s AS pk, (%s) AS violated
  FROM %s %s
  %s
  WHERE %s
  GROUP BY %s
)`,
		ident(srcAlias, "_pk"),
		violExpr,
		srcFrom, ident(srcAlias),
		joinSQL,
		strings.Join(srcWhereParts, " AND "),
		strings.Join(groupByCols, ", "),
	)

	countSQL := cteSQL + ` SELECT COUNT(*), COUNT(*) FILTER (WHERE violated) FROM evaluated`
	if err := tx.QueryRow(ctx, countSQL, b.args...).Scan(&total, &violations); err != nil {
		return 0, 0, nil, err
	}
	if violations > 0 {
		sampleSQL := cteSQL + ` SELECT pk FROM evaluated WHERE violated ORDER BY pk LIMIT 10`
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

func isHealthNumericBase(b spec.BaseType) bool {
	switch b {
	case spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal:
		return true
	}
	return false
}
